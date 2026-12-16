package sso

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// LDAPSettings is one organisation's rk_org_ldap row (contract 0153 §1): directory sign-in by search-then-bind. The
// sealed service password never leaves the kernel; answers carry BindPasswordSet only.
type LDAPSettings struct {
	Org          string     `json:"org"`
	Enabled      bool       `json:"enabled"`
	Label        string     `json:"label"`
	URL          string     `json:"url"`
	StartTLS     bool       `json:"start_tls"`
	CACert       string     `json:"ca_cert"`
	BindDN       string     `json:"bind_dn"`
	UserBase     string     `json:"user_base"`
	UserAttr     string     `json:"user_attr"`
	UserFilter   string     `json:"user_filter"`
	AttrID       string     `json:"attr_id"`
	AttrEmail    string     `json:"attr_email"`
	AttrName     string     `json:"attr_name"`
	AttrGroups   string     `json:"attr_groups"`
	GroupBase    string     `json:"group_base"`
	Nested       bool       `json:"nested"`
	RoleMap      []RoleRule `json:"role_map"`
	RequireGroup bool       `json:"require_group"`
	JIT          bool       `json:"jit"`
	JITRole      string     `json:"jit_role"`
	Domains      []string   `json:"domains"`
	Required     bool       `json:"required"`
	UpdatedBy    string     `json:"updated_by"`
	UpdatedAt    time.Time  `json:"updated_at"`

	BindPasswordSet bool `json:"bind_password_set"`

	// the sealed service password (contract 0092 §3 sealing, AAD LDAPPasswordAAD); empty when none is stored
	PasswordCT, PasswordNonce []byte `json:"-"`
	PasswordDEK               string `json:"-"`
	// BindPassword is the opened service password, filled by the caller for a connection only
	BindPassword string `json:"-"`
}

// LDAPPasswordAAD binds a sealed service password to its organisation's row.
func LDAPPasswordAAD(org string) string { return "rk_org_ldap|" + org }

// LDAPIssuer is the rk_identities issuer of a directory identity (contract 0153 §4.1): the organisation and the
// search base, so another organisation's directory, or another tree, never finds the link, while another domain
// controller of the same directory keeps it.
func LDAPIssuer(org, userBase string) string {
	return "ldap:" + org + ":" + strings.ToLower(strings.TrimSpace(userBase))
}

// LDAPLabel is the default button text after "Masuk dengan ".
const LDAPLabel = "LDAP"

// ButtonLabel is the sign-in button text: the owner's label, else LDAP (never the organisation's name).
func (s *LDAPSettings) ButtonLabel() string {
	if s.Label != "" {
		return s.Label
	}
	return LDAPLabel
}

const ldapCols = `org_id, enabled, label, url, start_tls, ca_cert, bind_dn, user_base, user_attr, user_filter, attr_id,
	attr_email, attr_name, attr_groups, group_base, nested, role_map::text, require_group, jit, jit_role, domains, required,
	bind_password_ct, bind_password_nonce, bind_password_dek, updated_by, updated_at`

// LoadLDAP reads org's directory settings; ErrNotFound when it has none.
func LoadLDAP(ctx context.Context, q pg.Querier, org string) (*LDAPSettings, error) {
	res, err := q.Query(ctx, "select "+ldapCols+" from rk_org_ldap where org_id = $1", org)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	r := res.Rows[0]
	s := &LDAPSettings{Org: r[0].(string), Enabled: r[1].(bool), Label: r[2].(string), URL: r[3].(string), StartTLS: r[4].(bool),
		CACert: r[5].(string), BindDN: r[6].(string), UserBase: r[7].(string), UserAttr: r[8].(string), UserFilter: r[9].(string),
		AttrID: r[10].(string), AttrEmail: r[11].(string), AttrName: r[12].(string), AttrGroups: r[13].(string),
		GroupBase: r[14].(string), Nested: r[15].(bool), RequireGroup: r[17].(bool), JIT: r[18].(bool), JITRole: r[19].(string),
		Domains: strs(r[20]), Required: r[21].(bool), PasswordDEK: r[24].(string), UpdatedBy: r[25].(string)}
	s.PasswordCT, _ = r[22].([]byte)
	s.PasswordNonce, _ = r[23].([]byte)
	s.BindPasswordSet = len(s.PasswordCT) > 0
	s.UpdatedAt, _ = r[26].(time.Time)
	if txt, _ := r[16].(string); txt != "" {
		if err := json.Unmarshal([]byte(txt), &s.RoleMap); err != nil {
			return nil, fmt.Errorf("sso: ldap role_map of %s: %w", org, err)
		}
	}
	if s.RoleMap == nil {
		s.RoleMap = []RoleRule{}
	}
	return s, nil
}

// SaveLDAP writes s (insert or replace), the sealed password included.
func SaveLDAP(ctx context.Context, q pg.Querier, s *LDAPSettings, now time.Time) error {
	rm := s.RoleMap
	if rm == nil {
		rm = []RoleRule{}
	}
	var ct, nonce any
	if len(s.PasswordCT) > 0 {
		ct, nonce = s.PasswordCT, s.PasswordNonce
	}
	_, err := q.Query(ctx, `insert into rk_org_ldap (org_id, enabled, label, url, start_tls, ca_cert, bind_dn, user_base, user_attr,
		user_filter, attr_id, attr_email, attr_name, attr_groups, group_base, nested, role_map, require_group, jit, jit_role, domains,
		required, bind_password_ct, bind_password_nonce, bind_password_dek, updated_by, updated_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17::jsonb, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27)
		on conflict (org_id) do update set enabled = excluded.enabled, label = excluded.label, url = excluded.url,
		start_tls = excluded.start_tls, ca_cert = excluded.ca_cert, bind_dn = excluded.bind_dn, user_base = excluded.user_base,
		user_attr = excluded.user_attr, user_filter = excluded.user_filter, attr_id = excluded.attr_id,
		attr_email = excluded.attr_email, attr_name = excluded.attr_name, attr_groups = excluded.attr_groups,
		group_base = excluded.group_base, nested = excluded.nested, role_map = excluded.role_map,
		require_group = excluded.require_group, jit = excluded.jit, jit_role = excluded.jit_role, domains = excluded.domains,
		required = excluded.required, bind_password_ct = excluded.bind_password_ct,
		bind_password_nonce = excluded.bind_password_nonce, bind_password_dek = excluded.bind_password_dek,
		updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		s.Org, s.Enabled, s.Label, s.URL, s.StartTLS, s.CACert, s.BindDN, s.UserBase, s.UserAttr, s.UserFilter, s.AttrID,
		s.AttrEmail, s.AttrName, s.AttrGroups, s.GroupBase, s.Nested, pg.JSON{V: rm}, s.RequireGroup, s.JIT, s.JITRole,
		pg.Array(nonNil(s.Domains)), s.Required, ct, nonce, s.PasswordDEK, s.UpdatedBy, now)
	return err
}

// Limits of the directory settings (contract 0153 §1, Limits).
const (
	MaxLDAPRoleRules = 100
	maxLDAPFilter    = 1024
	maxLDAPDN        = 1024
	maxLDAPCACert    = 16 << 10
)

var ldapAttr = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9-]{0,63}|[0-9]+(?:\.[0-9]+){1,31})$`)

// Normalize trims and checks s. roleOK reports whether a role exists (owner is refused whatever it says);
// allowPlaintext is the operator's RANGKA_LDAP_PLAINTEXT=dev.
func (s *LDAPSettings) Normalize(roleOK func(string) bool, allowPlaintext bool) error {
	tr := strings.TrimSpace
	s.Label, s.URL, s.CACert, s.BindDN, s.UserBase = tr(s.Label), tr(s.URL), tr(s.CACert), tr(s.BindDN), tr(s.UserBase)
	s.UserAttr, s.UserFilter, s.AttrID, s.AttrEmail, s.AttrName = tr(s.UserAttr), tr(s.UserFilter), tr(s.AttrID), tr(s.AttrEmail), tr(s.AttrName)
	s.AttrGroups, s.GroupBase = tr(s.AttrGroups), tr(s.GroupBase)
	if len([]rune(s.Label)) > 60 {
		return &FieldError{"label", "Label paling banyak 60 karakter."}
	}
	if s.URL != "" {
		u, err := ParseLDAPURL(s.URL)
		if err != nil {
			return &FieldError{"url", "Alamat server harus ldaps://host[:port] atau ldap://host[:port]."}
		}
		s.URL = u.String()
		if u.Scheme == "ldaps" {
			s.StartTLS = false
		} else if !s.StartTLS && !allowPlaintext {
			return &FieldError{"url", "Pakai ldaps:// atau StartTLS."}
		}
	}
	if s.CACert != "" {
		if len(s.CACert) > maxLDAPCACert {
			return &FieldError{"ca_cert", "Sertifikat CA paling besar 16 KiB."}
		}
		if _, err := certPool(s.CACert); err != nil {
			return &FieldError{"ca_cert", "Sertifikat CA tidak bisa dibaca. Tempel sertifikat X.509 (PEM)."}
		}
	}
	dn := func(field, v string, required bool) error {
		if v == "" {
			if required {
				return &FieldError{field, "Wajib diisi."}
			}
			return nil
		}
		if len(v) > maxLDAPDN {
			return &FieldError{field, "DN terlalu panjang."}
		}
		if _, err := ldap.ParseDN(v); err != nil {
			return &FieldError{field, "DN tidak valid, contoh: ou=people,dc=contoh,dc=co,dc=id."}
		}
		return nil
	}
	if err := dn("bind_dn", s.BindDN, false); err != nil {
		return err
	}
	if err := dn("user_base", s.UserBase, false); err != nil {
		return err
	}
	if err := dn("group_base", s.GroupBase, false); err != nil {
		return err
	}
	if s.UserAttr == "" {
		s.UserAttr = "uid"
	}
	if s.AttrEmail == "" {
		s.AttrEmail = "mail"
	}
	for _, a := range []struct{ field, v string }{{"user_attr", s.UserAttr}, {"attr_id", s.AttrID}, {"attr_email", s.AttrEmail},
		{"attr_name", s.AttrName}, {"attr_groups", s.AttrGroups}} {
		if a.v != "" && !ldapAttr.MatchString(a.v) {
			return &FieldError{a.field, fmt.Sprintf(`Nama atribut "%s" tidak valid.`, a.v)}
		}
	}
	if s.UserFilter != "" {
		if len(s.UserFilter) > maxLDAPFilter || !strings.HasPrefix(s.UserFilter, "(") {
			return &FieldError{"user_filter", "Filter harus diawali ( dan paling panjang 1024 karakter."}
		}
		if _, err := ldap.CompileFilter(s.UserFilter); err != nil {
			return &FieldError{"user_filter", "Filter LDAP tidak valid (RFC 4515)."}
		}
	}
	if s.Nested && s.GroupBase == "" {
		return &FieldError{"nested", "Grup bertingkat butuh base grup."}
	}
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
	if len(rules) > MaxLDAPRoleRules {
		return &FieldError{"role_map", fmt.Sprintf("Paling banyak %d baris grup.", MaxLDAPRoleRules)}
	}
	s.RoleMap = rules
	if s.RequireGroup && len(s.RoleMap) == 0 {
		return &FieldError{"require_group", "Isi minimal satu baris grup → peran dulu."}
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
	if s.Enabled {
		switch {
		case s.URL == "":
			return &FieldError{"url", "Alamat server wajib diisi."}
		case s.BindDN == "":
			return &FieldError{"bind_dn", "Akun layanan wajib diisi."}
		case !s.BindPasswordSet:
			return &FieldError{"bind_password", "Kata sandi akun layanan wajib diisi."}
		case s.UserBase == "":
			return &FieldError{"user_base", "Base pengguna wajib diisi."}
		}
	}
	if s.Required && !s.Enabled {
		return &FieldError{"required", "Aktifkan masuk dengan LDAP dulu sebelum mewajibkannya."}
	}
	return nil
}

// ParseLDAPURL reads ldaps://host[:port] or ldap://host[:port] (nothing else: no path, query, user or fragment).
func ParseLDAPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "ldaps" && u.Scheme != "ldap") || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("sso: not an ldap URL")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("sso: bad port")
		}
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// hostPort is the URL's host and port, the scheme's default port when none is given.
func hostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "ldaps" {
		return net.JoinHostPort(u.Hostname(), "636")
	}
	return net.JoinHostPort(u.Hostname(), "389")
}

// certPool reads one or more PEM certificates.
func certPool(text string) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	rest, n := []byte(text), 0
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("sso: %s in CA certificates", blk.Type)
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, err
		}
		pool.AddCert(c)
		n++
	}
	if n == 0 || strings.TrimSpace(string(rest)) != "" {
		return nil, fmt.Errorf("sso: no PEM certificate")
	}
	return pool, nil
}

// DomainOK reports whether email's domain is one of the settings' domains (none configured: false).
func (s *LDAPSettings) DomainOK(email string) bool {
	return (&Settings{Domains: s.Domains}).DomainOK(email)
}
