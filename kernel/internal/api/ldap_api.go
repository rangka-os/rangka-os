package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Directory settings of an organisation (contract 0153 §1): its owner, with a browser session, as for SAML.

const msgSecretKeyMissing = "Kernel belum punya kunci rahasia (RANGKA_MASTER_KEY), jadi kata sandi akun layanan tidak bisa disimpan."

// ssoRoles lists the organisation's roles a provider may give (never owner), for the Console's selects.
func (s *Server) ssoRoles() []map[string]any {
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
	return roles
}

// ldapView is what GET /api/v1/sso/ldap answers.
func (s *Server) ldapView(ctx context.Context, org string) (map[string]any, error) {
	st, err := sso.LoadLDAP(ctx, s.DB, org)
	saved := err == nil
	if errors.Is(err, sso.ErrNotFound) {
		st, err = &sso.LDAPSettings{Org: org, UserAttr: "uid", AttrEmail: "mail", AttrGroups: "memberOf", RoleMap: []sso.RoleRule{}, Domains: []string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"saved": saved, "settings": st, "roles": s.ssoRoles(), "plaintext_allowed": s.LDAP.AllowPlaintext,
		"login_url": "/auth/ldap/" + org + "/login"}, nil
}

// getLDAP is GET /api/v1/sso/ldap.
func (s *Server) getLDAP(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	v, err := s.ldapView(r.Context(), c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func fieldError(w http.ResponseWriter, fe *sso.FieldError) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "bad_request", "message": fe.Message, "field": fe.Field}})
}

// putLDAP is PUT /api/v1/sso/ldap: replaces the settings. bind_password is write-only: absent keeps the stored one,
// "" clears it, a value is sealed with the organisation's data key.
func (s *Server) putLDAP(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	var in struct {
		sso.LDAPSettings
		BindPassword *string `json:"bind_password"`
		AttrGroups   *string `json:"attr_groups"` // absent: memberOf; "": no group attribute
	}
	if err := readJSON(r, &in); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "bad_request", "Isi permintaan harus JSON yang valid.")
		return
	}
	org, ctx := c.actor.Org, r.Context()
	old, err := sso.LoadLDAP(ctx, s.DB, org)
	if err != nil && !errors.Is(err, sso.ErrNotFound) {
		fail(w, err)
		return
	}
	st := in.LDAPSettings
	st.AttrGroups = "memberOf"
	if in.AttrGroups != nil {
		st.AttrGroups = *in.AttrGroups
	}
	st.Org, st.PasswordCT, st.PasswordNonce, st.PasswordDEK = org, nil, nil, ""
	if old != nil {
		st.PasswordCT, st.PasswordNonce, st.PasswordDEK = old.PasswordCT, old.PasswordNonce, old.PasswordDEK
	}
	passwordChanged := false
	if in.BindPassword != nil {
		passwordChanged = true
		switch pw := *in.BindPassword; {
		case pw == "":
			st.PasswordCT, st.PasswordNonce, st.PasswordDEK = nil, nil, ""
		case len(pw) > ldapMaxPassword:
			fieldError(w, &sso.FieldError{Field: "bind_password", Message: "Kata sandi akun layanan terlalu panjang."})
			return
		default:
			ct, nonce, dek, err := s.Secrets.Seal(ctx, s.DB, org, []byte(pw), sso.LDAPPasswordAAD(org))
			if errors.Is(err, secrets.ErrKeyMissing) {
				writeError(w, http.StatusUnprocessableEntity, "secret_key_missing", msgSecretKeyMissing)
				return
			}
			if err != nil {
				fail(w, err)
				return
			}
			st.PasswordCT, st.PasswordNonce, st.PasswordDEK = ct, nonce, dek
		}
	}
	st.BindPasswordSet = len(st.PasswordCT) > 0
	if err := st.Normalize(s.roleOK, s.LDAP.AllowPlaintext); err != nil {
		var fe *sso.FieldError
		if errors.As(err, &fe) {
			fieldError(w, fe)
			return
		}
		fail(w, err)
		return
	}
	st.UpdatedBy = c.actor.ID
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := sso.SaveLDAP(ctx, tx, &st, s.samlNow()); err != nil {
		fail(w, err)
		return
	}
	turnedOn := st.Enabled && st.Required && (old == nil || !old.Enabled || !old.Required)
	changed := ldapChanged(old, &st)
	if passwordChanged {
		changed = append(changed, "bind_password")
	}
	data := map[string]any{"changed": changed, "enabled": st.Enabled, "required": st.Required, "jit": st.JIT}
	if turnedOn {
		n, err := endPasswordSessions(ctx, tx, org)
		if err != nil {
			fail(w, err)
			return
		}
		data["sessions_ended"] = n
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, "ldap.updated", "org/"+org, "directory settings changed", data); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	v, err := s.ldapView(ctx, org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// endPasswordSessions ends the password and sign-in-link sessions of org's non-owners when company sign-in becomes
// required (contract 0096 §4, 0153 §1) and returns how many ended.
func endPasswordSessions(ctx context.Context, tx *pg.Tx, org string) (int64, error) {
	res, err := tx.Query(ctx, `delete from rk_sessions x using rk_members m where x.org_id = $1 and x.method in ('password', 'link')
		and m.org_id = x.org_id and m.user_id = x.user_id and m.role <> 'owner' returning 1`, org)
	if err != nil {
		return 0, err
	}
	return int64(len(res.Rows)), nil
}

// ldapChanged names the settings that differ (never their values).
func ldapChanged(a, b *sso.LDAPSettings) []string {
	if a == nil {
		a = &sso.LDAPSettings{}
	}
	out := []string{}
	add := func(k string, same bool) {
		if !same {
			out = append(out, k)
		}
	}
	add("enabled", a.Enabled == b.Enabled)
	add("label", a.Label == b.Label)
	add("url", a.URL == b.URL)
	add("start_tls", a.StartTLS == b.StartTLS)
	add("ca_cert", a.CACert == b.CACert)
	add("bind_dn", a.BindDN == b.BindDN)
	add("user_base", a.UserBase == b.UserBase)
	add("user_attr", a.UserAttr == b.UserAttr)
	add("user_filter", a.UserFilter == b.UserFilter)
	add("attr_id", a.AttrID == b.AttrID)
	add("attr_email", a.AttrEmail == b.AttrEmail)
	add("attr_name", a.AttrName == b.AttrName)
	add("attr_groups", a.AttrGroups == b.AttrGroups)
	add("group_base", a.GroupBase == b.GroupBase)
	add("nested", a.Nested == b.Nested)
	add("role_map", sameRules(a.RoleMap, b.RoleMap))
	add("require_group", a.RequireGroup == b.RequireGroup)
	add("jit", a.JIT == b.JIT)
	add("jit_role", a.JITRole == b.JITRole)
	add("domains", sameSet(a.Domains, b.Domains) && len(a.Domains) == len(b.Domains))
	add("required", a.Required == b.Required)
	return out
}

func sameRules(a, b []sso.RoleRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// deleteLDAP is DELETE /api/v1/sso/ldap: the settings and the sealed password go; identity links stay.
func (s *Server) deleteLDAP(w http.ResponseWriter, r *http.Request, c *caller) {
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
	if _, err := tx.Query(ctx, "delete from rk_org_ldap where org_id = $1", org); err != nil {
		fail(w, err)
		return
	}
	if err := store.Audit(ctx, tx, org, c.actor.ID, "ldap.removed", "org/"+org, "directory settings removed", nil); err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ldapStepMessage is the owner's copy for a directory failure of the connection test.
func ldapStepMessage(step string) string {
	switch {
	case step == "cannot connect":
		return "Server direktori tidak bisa dihubungi. Periksa alamat, port dan jaringan."
	case step == "server certificate not trusted":
		return "Sertifikat server tidak dipercaya. Isi sertifikat CA perusahaanmu."
	case step == "server certificate for another host":
		return "Sertifikat server dibuat untuk nama host lain. Pakai nama host yang ada di sertifikat."
	case step == "TLS handshake failed":
		return "Koneksi TLS ke server gagal."
	case step == "service account bind refused" || step == "service account not set":
		return "Akun layanan ditolak server. Periksa DN dan kata sandinya."
	case strings.HasPrefix(step, "plaintext refused"):
		return "Koneksi tanpa enkripsi ditolak. Pakai ldaps:// atau StartTLS."
	case step == "user base not found":
		return "Base pengguna tidak ada di direktori."
	case step == "group base not found":
		return "Base grup tidak ada di direktori."
	case strings.HasPrefix(step, "entry has no "):
		return "Entri pengguna tidak punya atribut ID (" + strings.TrimPrefix(step, "entry has no ") + ")."
	}
	return "Direktori menolak permintaan (" + step + ")."
}

// testLDAP is POST /api/v1/sso/ldap/test {username?}: connect, bind as the service account and look the person up
// (contract 0153 §1). It never binds as the person and never signs in.
func (s *Server) testLDAP(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.ssoGuard(w, c) {
		return
	}
	org, ctx := c.actor.Org, r.Context()
	if _, err := s.ldapLim.Wait(ctx, "test:"+org, ldapTestRate); err != nil {
		writeError(w, http.StatusTooManyRequests, "rate_limited", msgSSORateLimited)
		return
	}
	var body struct{ Username string }
	readJSON(r, &body)
	st, err := sso.LoadLDAP(ctx, s.DB, org)
	if errors.Is(err, sso.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "Simpan pengaturan LDAP dulu.")
		return
	}
	if err == nil {
		err = s.ldapOpenPassword(ctx, st)
	}
	if err != nil {
		fail(w, err)
		return
	}
	username := strings.TrimSpace(body.Username)
	if len([]rune(username)) > ldapMaxUser {
		writeError(w, http.StatusUnprocessableEntity, "bad_request", "Nama pengguna terlalu panjang.")
		return
	}
	e, err := st.Lookup(ctx, s.LDAP, username)
	var le *sso.LDAPError
	switch {
	case errors.As(err, &le):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "ldap_unavailable", "message": ldapStepMessage(le.Step), "step": le.Step}})
		return
	case errors.Is(err, sso.ErrLDAPBadLogin):
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "found": false})
		return
	case err != nil:
		fail(w, err)
		return
	}
	out := map[string]any{"ok": true}
	if e != nil {
		out["found"] = true
		out["user"] = map[string]any{"dn": e.DN, "email": e.Email, "name": e.Name, "groups": e.Groups, "disabled": e.Disabled, "role": st.RoleFor(e.Groups)}
	}
	writeJSON(w, http.StatusOK, out)
}
