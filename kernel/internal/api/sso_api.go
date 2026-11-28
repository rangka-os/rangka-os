package api

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Identity settings of an organisation (contract 0096 §1): its owner, with a browser session, sets SAML sign-in,
// SSO required and SCIM tokens. No token of any scope reaches these routes.

const msgSSOForbidden = "Hanya pemilik usaha yang bisa mengatur SSO, lewat browser."

func (s *Server) ssoGuard(w http.ResponseWriter, c *caller) bool {
	if c.p.Via != "session" || !isOwner(c) || c.actor.Org == "" {
		writeError(w, http.StatusForbidden, "forbidden", msgSSOForbidden)
		return false
	}
	return true
}

func (s *Server) roleOK(r string) bool { return s.Engine.Reg().Roles[r] != nil }

// ssoView is what GET /api/v1/sso answers.
func (s *Server) ssoView(r *http.Request, org string) (map[string]any, error) {
	ctx, base := r.Context(), s.samlBase()
	st, err := sso.Load(ctx, s.DB, org)
	saved := err == nil
	if errors.Is(err, sso.ErrNotFound) {
		st, err = &sso.Settings{Org: org, IDPCerts: []string{}, Domains: []string{}, RoleMap: []sso.RoleRule{}}, nil
	}
	if err != nil {
		return nil, err
	}
	res, err := s.DB.Query(ctx, `select id, name, created_by, created_at, last_used_at, expires_at from rk_scim_tokens where org_id = $1 order by id`, org)
	if err != nil {
		return nil, err
	}
	tokens := []map[string]any{}
	for _, row := range res.Rows {
		tokens = append(tokens, map[string]any{"id": row[0], "name": row[1], "created_by": row[2], "created_at": row[3], "last_used_at": row[4], "expires_at": row[5]})
	}
	reg := s.Engine.Reg()
	names := []string{}
	for n := range reg.Roles {
		if n != "owner" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	roles := []map[string]any{}
	for _, n := range names {
		label := meta.LabelOf(meta.AsMap(reg.Roles[n].Data)["label"]).Text()
		if label == "" {
			label = n
		}
		roles = append(roles, map[string]any{"name": n, "label": label})
	}
	return map[string]any{
		"saved":    saved,
		"settings": st,
		"sp": map[string]any{"entity_id": sso.EntityID(base, org), "acs_url": sso.ACSURL(base, org), "metadata_url": sso.EntityID(base, org),
			"login_url": sso.LoginURL(base, org), "certificate": st.SPCertPEM, "certificate_regenerated_at": st.SPKeyRegeneratedAt},
		"scim":  map[string]any{"url": sso.SCIMURL(base), "tokens": tokens},
		"roles": roles,
	}, nil
}

// getSSO is GET /api/v1/sso.
func (s *Server) getSSO(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	v, err := s.ssoView(r, c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// putSSO is PUT /api/v1/sso: replaces the settings, keeping the SP key pair.
func (s *Server) putSSO(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	var in sso.Settings
	if err := readJSON(r, &in); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_request", "Isi permintaan harus JSON yang valid.")
		return
	}
	org, ctx := c.actor.Org, r.Context()
	old, err := sso.Load(ctx, s.DB, org)
	if err != nil && !errors.Is(err, sso.ErrNotFound) {
		fail(w, err)
		return
	}
	in.Org = org
	if old != nil {
		in.SPKeyPEM, in.SPCertPEM = old.SPKeyPEM, old.SPCertPEM
	}
	if err := in.Normalize(s.roleOK); err != nil {
		var fe *sso.FieldError
		if errors.As(err, &fe) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "bad_request", "message": fe.Message, "field": fe.Field}})
			return
		}
		fail(w, err)
		return
	}
	in.UpdatedBy = c.actor.ID
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := sso.Save(ctx, tx, &in, s.samlNow()); err != nil {
		fail(w, err)
		return
	}
	turnedOn := in.Enabled && in.SSORequired && (old == nil || !old.Enabled || !old.SSORequired)
	ended := int64(0)
	if turnedOn {
		// password and sign-in-link sessions of the organisation's non-owners end at once (contract 0096 §4)
		res, err := tx.Query(ctx, `delete from rk_sessions x using rk_members m where x.org_id = $1 and x.method in ('password', 'link')
			and m.org_id = x.org_id and m.user_id = x.user_id and m.role <> 'owner' returning 1`, org)
		if err != nil {
			fail(w, err)
			return
		}
		ended = int64(len(res.Rows))
	}
	data := map[string]any{"changed": ssoChanged(old, &in), "enabled": in.Enabled, "sso_required": in.SSORequired, "jit": in.JIT}
	if turnedOn {
		data["sessions_ended"] = ended
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, "sso.updated", "org/"+org, "identity settings changed", data); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	v, err := s.ssoView(r, org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// ssoChanged names the settings that differ (never their values: certificates stay out of the audit).
func ssoChanged(a, b *sso.Settings) []string {
	if a == nil {
		a = &sso.Settings{}
	}
	eq := func(x, y []string) bool { return sameSet(x, y) && len(x) == len(y) }
	out := []string{}
	add := func(k string, same bool) {
		if !same {
			out = append(out, k)
		}
	}
	add("enabled", a.Enabled == b.Enabled)
	add("label", a.Label == b.Label)
	add("idp_entity_id", a.IDPEntityID == b.IDPEntityID)
	add("idp_sso_url", a.IDPSSOURL == b.IDPSSOURL)
	add("idp_certs", eq(a.IDPCerts, b.IDPCerts))
	add("metadata_url", a.MetadataURL == b.MetadataURL)
	add("attr_email", a.AttrEmail == b.AttrEmail)
	add("attr_name", a.AttrName == b.AttrName)
	add("attr_groups", a.AttrGroups == b.AttrGroups)
	add("role_map", len(a.RoleMap) == len(b.RoleMap) && func() bool {
		for i := range a.RoleMap {
			if a.RoleMap[i] != b.RoleMap[i] {
				return false
			}
		}
		return true
	}())
	add("jit", a.JIT == b.JIT)
	add("jit_role", a.JITRole == b.JITRole)
	add("domains", eq(a.Domains, b.Domains))
	add("sso_required", a.SSORequired == b.SSORequired)
	add("scim_role", a.SCIMRole == b.SCIMRole)
	return out
}

// deleteSSO is DELETE /api/v1/sso: the settings and the SCIM tokens go; identity links stay.
func (s *Server) deleteSSO(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	org, ctx := c.actor.Org, r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{"delete from rk_org_sso where org_id = $1", "delete from rk_scim_tokens where org_id = $1", "delete from rk_saml_requests where org_id = $1"} {
		if _, err := tx.Query(ctx, q, org); err != nil {
			fail(w, err)
			return
		}
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, "sso.removed", "org/"+org, "identity settings removed", nil); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ackSPKey is POST /api/v1/sso/sp-key/ack: the owner gave the provider the SP certificate the kernel regenerated
// (contract 0096 §1); the Console notice goes away. 204 also when there was nothing to acknowledge.
func (s *Server) ackSPKey(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	org, ctx := c.actor.Org, r.Context()
	done, err := sso.AckSPKey(ctx, s.DB, org)
	if err != nil {
		fail(w, err)
		return
	}
	if done {
		store.Audit(ctx, s.DB, org, c.actor.ID, "sso.sp_key_acknowledged", "org/"+org, "new SP certificate given to the identity provider", nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

// postSSOMetadata is POST /api/v1/sso/metadata {xml} | {url}: reads a provider's metadata for the form; saves nothing.
func (s *Server) postSSOMetadata(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	var body struct{ XML, URL string }
	r.Body = http.MaxBytesReader(w, r.Body, sso.MaxMetadata+4096)
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_request", "Isi permintaan harus JSON yang valid (metadata paling besar 1 MiB).")
		return
	}
	data := []byte(body.XML)
	if body.URL != "" {
		client := s.MetadataHTTP
		if client == nil {
			client = &http.Client{Transport: connectors.Egress{}.PublicTransport()}
		}
		b, err := sso.FetchMetadata(r.Context(), client, body.URL)
		if err != nil {
			metadataFail(w, err)
			return
		}
		data = b
	}
	info, err := sso.ParseMetadata(data)
	if err != nil {
		metadataFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func metadataFail(w http.ResponseWriter, err error) {
	var me *sso.ErrMetadata
	if errors.As(err, &me) {
		writeError(w, http.StatusUnprocessableEntity, "bad_metadata", me.Message)
		return
	}
	fail(w, err)
}

// SCIMTokenPrefix starts every SCIM token (contract 0096 §5.1); the rest of the kernel does not know it.
const SCIMTokenPrefix = "rks_"

// postSCIMToken is POST /api/v1/sso/scim-tokens {name, expires_in_days?}: the value is shown once.
func (s *Server) postSCIMToken(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	var body struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"expires_in_days"`
	}
	if err := readJSON(r, &body); err != nil || body.ExpiresInDays < 0 || len([]rune(body.Name)) > 80 {
		writeError(w, http.StatusUnprocessableEntity, "bad_request", "Nama token paling banyak 80 karakter dan masa berlaku tidak boleh negatif.")
		return
	}
	org, ctx := c.actor.Org, r.Context()
	if _, err := sso.Load(ctx, s.DB, org); errors.Is(err, sso.ErrNotFound) {
		writeError(w, http.StatusConflict, "sso_not_configured", "Simpan pengaturan SSO dulu sebelum membuat token SCIM.")
		return
	} else if err != nil {
		fail(w, err)
		return
	}
	tok := auth.RandomToken(SCIMTokenPrefix, 32)
	var exp any
	if body.ExpiresInDays > 0 {
		exp = s.samlNow().Add(time.Duration(body.ExpiresInDays) * 24 * time.Hour)
	}
	res, err := s.DB.Query(ctx, "insert into rk_scim_tokens (org_id, name, token_hash, created_by, expires_at) values ($1, $2, $3, $4, $5) returning id",
		org, body.Name, auth.HashToken(tok), c.actor.ID, exp)
	if err != nil {
		fail(w, err)
		return
	}
	id := res.Rows[0][0].(int64)
	store.Audit(ctx, s.DB, org, c.actor.ID, "sso.scim_token_created", "scim_token/"+strconv.FormatInt(id, 10), "SCIM token created", map[string]any{"name": body.Name})
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": body.Name, "token": tok, "expires_at": exp})
}

// deleteSCIMToken is DELETE /api/v1/sso/scim-tokens/{id}.
func (s *Server) deleteSCIMToken(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "Token tidak ditemukan.")
		return
	}
	org, ctx := c.actor.Org, r.Context()
	res, err := s.DB.Query(ctx, "delete from rk_scim_tokens where id = $1 and org_id = $2 returning 1", id, org)
	if err != nil {
		fail(w, err)
		return
	}
	if len(res.Rows) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "Token tidak ditemukan.")
		return
	}
	store.Audit(ctx, s.DB, org, c.actor.ID, "sso.scim_token_revoked", "scim_token/"+strconv.FormatInt(id, 10), "SCIM token revoked", nil)
	w.WriteHeader(http.StatusNoContent)
}
