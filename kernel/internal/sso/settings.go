// Package sso is the enterprise identity of an organisation (contract 0096): its SAML 2.0 settings and service
// provider, the provider's metadata, the assertion replay cache and the mapping from an assertion to a person.
// The HTTP routes live in package api, which owns the member writes; this package holds no handler.
package sso

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// ErrNotFound means the organisation has no identity settings.
var ErrNotFound = errors.New("sso: no settings")

// RoleRule maps a group the provider sends to a role of the organisation.
type RoleRule struct {
	Group string `json:"group"`
	Role  string `json:"role"`
}

// Settings is one organisation's rk_org_sso row (contract 0096 §1). The SP key pair is never sent to a client.
type Settings struct {
	Org         string     `json:"org"`
	Enabled     bool       `json:"enabled"`
	Label       string     `json:"label"`
	IDPEntityID string     `json:"idp_entity_id"`
	IDPSSOURL   string     `json:"idp_sso_url"`
	IDPCerts    []string   `json:"idp_certs"`
	MetadataURL string     `json:"metadata_url"`
	AttrEmail   string     `json:"attr_email"`
	AttrName    string     `json:"attr_name"`
	AttrGroups  string     `json:"attr_groups"`
	RoleMap     []RoleRule `json:"role_map"`
	// RequireGroup refuses a sign-in whose groups match no role_map row and ends a linked non-owner's membership
	// (contract 0153 §5)
	RequireGroup bool      `json:"require_group"`
	JIT          bool      `json:"jit"`
	JITRole      string    `json:"jit_role"`
	Domains      []string  `json:"domains"`
	SSORequired  bool      `json:"sso_required"`
	SCIMRole     string    `json:"scim_role"`
	UpdatedBy    string    `json:"updated_by"`
	UpdatedAt    time.Time `json:"updated_at"`

	SPKeyPEM  string `json:"-"`
	SPCertPEM string `json:"-"`
	// SPKeyRegeneratedAt is set when the kernel made a new pair because the stored one was missing (an organisation
	// restored from its archive), until the owner confirms the provider has the new certificate (contract 0096 §1).
	SPKeyRegeneratedAt *time.Time `json:"-"`
}

const cols = `org_id, enabled, label, idp_entity_id, idp_sso_url, idp_certs, metadata_url, attr_email, attr_name,
	attr_groups, role_map::text, jit, jit_role, domains, sso_required, scim_role, coalesce(k.key_pem, ''), coalesce(k.cert_pem, ''), updated_by, updated_at, k.regenerated_at,
	require_group`

// Load reads org's settings; ErrNotFound when it has none.
func Load(ctx context.Context, q pg.Querier, org string) (*Settings, error) {
	res, err := q.Query(ctx, "select "+cols+" from rk_org_sso left join rk_sso_keys k on k.sp_org = org_id where org_id = $1", org)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	r := res.Rows[0]
	s := &Settings{Org: r[0].(string), Enabled: r[1].(bool), Label: r[2].(string), IDPEntityID: r[3].(string),
		IDPSSOURL: r[4].(string), IDPCerts: strs(r[5]), MetadataURL: r[6].(string), AttrEmail: r[7].(string),
		AttrName: r[8].(string), AttrGroups: r[9].(string), JIT: r[11].(bool), JITRole: r[12].(string),
		Domains: strs(r[13]), SSORequired: r[14].(bool), SCIMRole: r[15].(string), SPKeyPEM: r[16].(string),
		SPCertPEM: r[17].(string), UpdatedBy: r[18].(string)}
	s.UpdatedAt, _ = r[19].(time.Time)
	s.RequireGroup, _ = r[21].(bool)
	if t, ok := r[20].(time.Time); ok {
		s.SPKeyRegeneratedAt = &t
	}
	if txt, _ := r[10].(string); txt != "" {
		if err := json.Unmarshal([]byte(txt), &s.RoleMap); err != nil {
			return nil, fmt.Errorf("sso: role_map of %s: %w", org, err)
		}
	}
	if s.RoleMap == nil {
		s.RoleMap = []RoleRule{}
	}
	if s.SPKeyPEM == "" || s.SPCertPEM == "" {
		// restored from an organisation archive, which leaves keys out: a new pair (the IdP gets the new certificate),
		// audited and flagged for the Console
		if err := ensureSPKey(ctx, q, s, time.Now(), true); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// ensureSPKey stores a key pair for s.Org unless one exists, and loads the stored one into s. regenerated says the
// settings already existed without a pair: the new pair replaces one the provider knew, so it is audited
// (sso.sp_key_regenerated) and flagged until the owner acknowledges it.
func ensureSPKey(ctx context.Context, q pg.Querier, s *Settings, now time.Time, regenerated bool) error {
	if s.SPKeyPEM == "" || s.SPCertPEM == "" {
		k, c, err := NewSPKey(s.Org, now)
		if err != nil {
			return err
		}
		s.SPKeyPEM, s.SPCertPEM = k, c
	}
	var flag any
	if regenerated {
		flag = now
	}
	res, err := q.Query(ctx, "insert into rk_sso_keys (sp_org, key_pem, cert_pem, regenerated_at) values ($1, $2, $3, $4) on conflict (sp_org) do nothing returning 1",
		s.Org, s.SPKeyPEM, s.SPCertPEM, flag)
	if err != nil {
		return err
	}
	if regenerated && len(res.Rows) > 0 {
		if err := store.Audit(ctx, q, s.Org, "system", "sso.sp_key_regenerated", "org/"+s.Org,
			"SP key pair regenerated: give the identity provider the new SP certificate", nil); err != nil {
			return err
		}
	}
	res, err = q.Query(ctx, "select key_pem, cert_pem, regenerated_at from rk_sso_keys where sp_org = $1", s.Org)
	if err != nil {
		return err
	}
	if len(res.Rows) > 0 {
		s.SPKeyPEM, s.SPCertPEM = res.Rows[0][0].(string), res.Rows[0][1].(string)
		s.SPKeyRegeneratedAt = nil
		if t, ok := res.Rows[0][2].(time.Time); ok {
			s.SPKeyRegeneratedAt = &t
		}
	}
	return nil
}

// AckSPKey clears the regenerated flag of org's pair once the owner gave the provider the new certificate; false
// when there was nothing to acknowledge.
func AckSPKey(ctx context.Context, q pg.Querier, org string) (bool, error) {
	res, err := q.Query(ctx, "update rk_sso_keys set regenerated_at = null where sp_org = $1 and regenerated_at is not null returning 1", org)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

func strs(v any) []string {
	out := []string{}
	if a, ok := v.([]any); ok {
		for _, x := range a {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// Save writes s (insert or replace). A row without an SP key pair gets one first.
func Save(ctx context.Context, q pg.Querier, s *Settings, now time.Time) error {
	if err := ensureSPKey(ctx, q, s, now, false); err != nil {
		return err
	}
	rm := s.RoleMap
	if rm == nil {
		rm = []RoleRule{}
	}
	_, err := q.Query(ctx, `insert into rk_org_sso (org_id, enabled, label, idp_entity_id, idp_sso_url, idp_certs, metadata_url,
		attr_email, attr_name, attr_groups, role_map, jit, jit_role, domains, sso_required, scim_role, updated_by, updated_at, require_group)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13, $14, $15, $16, $17, $18, $19)
		on conflict (org_id) do update set enabled = excluded.enabled, label = excluded.label, idp_entity_id = excluded.idp_entity_id,
		idp_sso_url = excluded.idp_sso_url, idp_certs = excluded.idp_certs, metadata_url = excluded.metadata_url,
		attr_email = excluded.attr_email, attr_name = excluded.attr_name, attr_groups = excluded.attr_groups,
		role_map = excluded.role_map, jit = excluded.jit, jit_role = excluded.jit_role, domains = excluded.domains,
		sso_required = excluded.sso_required, scim_role = excluded.scim_role, updated_by = excluded.updated_by,
		updated_at = excluded.updated_at, require_group = excluded.require_group`,
		s.Org, s.Enabled, s.Label, s.IDPEntityID, s.IDPSSOURL, pg.Array(nonNil(s.IDPCerts)), s.MetadataURL, s.AttrEmail,
		s.AttrName, s.AttrGroups, pg.JSON{V: rm}, s.JIT, s.JITRole, pg.Array(nonNil(s.Domains)), s.SSORequired, s.SCIMRole,
		s.UpdatedBy, now, s.RequireGroup)
	return err
}

func nonNil(a []string) []string {
	if a == nil {
		return []string{}
	}
	return a
}

// Required reports whether org refuses password sign-in to its non-owners (contract 0096 §4): SAML settings enabled
// with sso_required on, or directory settings enabled with required on (contract 0153 §1).
func Required(ctx context.Context, q pg.Querier, org string) (bool, error) {
	if org == "" {
		return false, nil
	}
	res, err := q.Query(ctx, `select 1 from rk_org_sso where org_id = $1 and enabled and sso_required
		union all select 1 from rk_org_ldap where org_id = $1 and enabled and required`, org)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// FieldError is a setting the owner must fix: the field name and the copy to show.
type FieldError struct{ Field, Message string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

var hostname = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// MaxCerts is how many provider certificates the settings keep (one current, the others for rotation).
const MaxCerts = 4

// Normalize trims and lower-cases what the kernel compares, then checks s. roleOK reports whether a role exists in
// the organisation's registry (owner is refused here, whatever roleOK says).
func (s *Settings) Normalize(roleOK func(string) bool) error {
	s.Label = strings.TrimSpace(s.Label)
	s.IDPEntityID = strings.TrimSpace(s.IDPEntityID)
	s.IDPSSOURL = strings.TrimSpace(s.IDPSSOURL)
	s.MetadataURL = strings.TrimSpace(s.MetadataURL)
	s.AttrEmail, s.AttrName, s.AttrGroups = strings.TrimSpace(s.AttrEmail), strings.TrimSpace(s.AttrName), strings.TrimSpace(s.AttrGroups)
	if len([]rune(s.Label)) > 60 {
		return &FieldError{"label", "Label paling banyak 60 karakter."}
	}
	if s.IDPSSOURL != "" && !SecureURL(s.IDPSSOURL) {
		return &FieldError{"idp_sso_url", "Alamat SSO penyedia harus https."}
	}
	if s.MetadataURL != "" && !SecureURL(s.MetadataURL) {
		return &FieldError{"metadata_url", "Alamat metadata harus https."}
	}
	certs := []string{}
	for _, c := range s.IDPCerts {
		if strings.TrimSpace(c) == "" {
			continue
		}
		norm, err := NormalizeCert(c)
		if err != nil {
			return &FieldError{"idp_certs", "Sertifikat penyedia tidak bisa dibaca. Tempel sertifikat X.509 (PEM)."}
		}
		certs = append(certs, norm)
	}
	if len(certs) > MaxCerts {
		return &FieldError{"idp_certs", fmt.Sprintf("Paling banyak %d sertifikat.", MaxCerts)}
	}
	s.IDPCerts = certs
	domains := []string{}
	for _, d := range s.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		if !hostname.MatchString(d) {
			return &FieldError{"domains", fmt.Sprintf(`Domain "%s" tidak valid.`, d)}
		}
		domains = append(domains, d)
	}
	s.Domains = domains
	role := func(field, r string) error {
		if r == "owner" || !roleOK(r) {
			return &FieldError{field, fmt.Sprintf(`Peran "%s" tidak ada di usaha ini atau tidak boleh dipakai.`, r)}
		}
		return nil
	}
	rules := []RoleRule{}
	for _, rr := range s.RoleMap {
		rr.Group, rr.Role = strings.TrimSpace(rr.Group), strings.TrimSpace(rr.Role)
		if rr.Group == "" && rr.Role == "" {
			continue
		}
		if rr.Group == "" {
			return &FieldError{"role_map", "Setiap baris grup harus punya nama grup."}
		}
		if err := role("role_map", rr.Role); err != nil {
			return err
		}
		rules = append(rules, rr)
	}
	s.RoleMap = rules
	if s.RequireGroup && (len(s.RoleMap) == 0 || s.AttrGroups == "") {
		return &FieldError{"require_group", "Isi atribut grup dan minimal satu baris grup → peran dulu."}
	}
	if s.JIT {
		if err := role("jit_role", s.JITRole); err != nil {
			return err
		}
		if len(s.Domains) == 0 {
			return &FieldError{"domains", "Buat anggota otomatis butuh minimal satu domain e-mail."}
		}
	} else if s.JITRole != "" {
		if err := role("jit_role", s.JITRole); err != nil {
			return err
		}
	}
	if s.SCIMRole != "" {
		if err := role("scim_role", s.SCIMRole); err != nil {
			return err
		}
	}
	if s.Enabled {
		switch {
		case s.IDPEntityID == "":
			return &FieldError{"idp_entity_id", "Entity ID penyedia wajib diisi."}
		case s.IDPSSOURL == "":
			return &FieldError{"idp_sso_url", "Alamat SSO penyedia wajib diisi."}
		case len(s.IDPCerts) == 0:
			return &FieldError{"idp_certs", "Minimal satu sertifikat penyedia."}
		}
	}
	if s.SSORequired && !s.Enabled {
		return &FieldError{"sso_required", "Aktifkan masuk dengan SSO dulu sebelum mewajibkannya."}
	}
	return nil
}

// SecureURL reports whether a provider URL may be used: https, or http on a loopback host (development, tests).
func SecureURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	}
	return false
}

// NormalizeCert reads a PEM certificate, or the bare base64 of one as metadata carries it, and returns it as PEM.
func NormalizeCert(text string) (string, error) {
	c, err := ParseCert(text)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})), nil
}

// ParseCert reads a PEM certificate or the bare base64 DER of one.
func ParseCert(text string) (*x509.Certificate, error) {
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "-----BEGIN") {
		text = "-----BEGIN CERTIFICATE-----\n" + strings.Join(strings.Fields(text), "\n") + "\n-----END CERTIFICATE-----\n"
	}
	blk, rest := pem.Decode([]byte(text))
	if blk == nil || blk.Type != "CERTIFICATE" || strings.TrimSpace(string(rest)) != "" {
		return nil, errors.New("sso: not one PEM certificate")
	}
	return x509.ParseCertificate(blk.Bytes)
}

// NewSPKey makes an organisation's SP key pair: RSA 2048 and a self-signed certificate valid 10 years.
func NewSPKey(org string, now time.Time) (keyPEM, certPEM string, err error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return "", "", err
	}
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "rangka-sp-" + org},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return "", "", err
	}
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return keyPEM, certPEM, nil
}

// spKey parses the stored SP key pair.
func (s *Settings) spKey() (*rsa.PrivateKey, *x509.Certificate, error) {
	kb, _ := pem.Decode([]byte(s.SPKeyPEM))
	if kb == nil {
		return nil, nil, errors.New("sso: SP key missing")
	}
	k, err := x509.ParsePKCS1PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	c, err := ParseCert(s.SPCertPEM)
	if err != nil {
		return nil, nil, err
	}
	return k, c, nil
}
