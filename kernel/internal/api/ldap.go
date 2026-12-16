package api

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strings"
	"unicode"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// LDAP / Active Directory sign-in per organisation (contract 0153 §2–§5): a JSON sign-in with the directory user name
// and password, checked under the login throttle by search-then-bind over TLS, resolved like a SAML sign-in, and
// opened like a password sign-in (IP allowlist, second step).

var (
	// ldapIPRate bounds directory sign-in and link requests per client address before the throttle reads anything
	ldapIPRate = ratelimit.Rate{RPS: 1, Burst: 30}
	// ldapTestRate bounds the owner's connection test per organisation
	ldapTestRate = ratelimit.Rate{RPS: 1, Burst: 10}
)

const (
	msgLDAPUnavailable = "Direktori perusahaan tidak bisa dihubungi. Coba lagi nanti."
	msgJSONOnly        = "Kirim sebagai JSON."
	ldapMaxBody        = 16 << 10
	ldapMaxUser        = 256
	ldapMaxPassword    = 1024
)

func (s *Server) ldapRoutes(mux *http.ServeMux) {
	a := s.authed
	mux.HandleFunc("POST /auth/ldap/{org}/login", s.ldapLogin)
	mux.HandleFunc("POST /auth/ldap/{org}/link", s.ldapLink)
	mux.HandleFunc("GET /api/v1/sso/ldap", a(s.getLDAP))
	mux.HandleFunc("PUT /api/v1/sso/ldap", a(s.putLDAP))
	mux.HandleFunc("DELETE /api/v1/sso/ldap", a(s.deleteLDAP))
	mux.HandleFunc("POST /api/v1/sso/ldap/test", a(s.testLDAP))
}

// isJSONRequest reports whether r says it carries JSON: a cross-site HTML form cannot send that without a CORS preflight,
// so a sign-in route that insists on it cannot be posted by another site (no login CSRF).
func isJSONRequest(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// ldapUsable reports whether a typed user name may be sent to the directory at all.
func ldapUsable(username, password string) bool {
	if username == "" || len([]rune(username)) > ldapMaxUser || password == "" || len(password) > ldapMaxPassword {
		return false
	}
	for _, r := range username {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ldapSettings loads org's enabled directory settings with the service password opened; a refusal is answered.
func (s *Server) ldapSettings(w http.ResponseWriter, ctx context.Context, org string) (*sso.LDAPSettings, bool) {
	st, err := sso.LoadLDAP(ctx, s.DB, org)
	if errors.Is(err, sso.ErrNotFound) || (err == nil && !st.Enabled) {
		writeError(w, http.StatusNotFound, "sso_unavailable", msgSSOUnavailable)
		return nil, false
	}
	if err == nil {
		var sb bool
		if sb, err = store.IsSandbox(ctx, s.DB, org); err == nil && sb {
			writeError(w, http.StatusNotFound, "sso_unavailable", msgSSOUnavailable)
			return nil, false
		}
	}
	if err == nil {
		err = s.ldapOpenPassword(ctx, st)
	}
	if err != nil {
		if s.Log != nil {
			s.Log("ldap %s: settings: %v", org, err)
		}
		writeError(w, http.StatusServiceUnavailable, "ldap_unavailable", msgLDAPUnavailable)
		return nil, false
	}
	return st, true
}

// ldapOpenPassword fills st.BindPassword from its sealed form.
func (s *Server) ldapOpenPassword(ctx context.Context, st *sso.LDAPSettings) error {
	if len(st.PasswordCT) == 0 {
		return nil
	}
	pw, err := s.Secrets.Open(ctx, s.DB, st.Org, st.PasswordDEK, st.PasswordCT, st.PasswordNonce, sso.LDAPPasswordAAD(st.Org))
	if err != nil {
		return err
	}
	st.BindPassword = string(pw)
	return nil
}

// ldapPerson is the directory entry as a person to resolve under st's rules.
func ldapPerson(st *sso.LDAPSettings, e *sso.LDAPEntry, linkUser int64) idpPerson {
	return idpPerson{org: st.Org, issuer: sso.LDAPIssuer(st.Org, st.UserBase), via: "ldap", subject: e.Subject, email: e.Email,
		name: e.Name, linkUser: linkUser, role: st.RoleFor(e.Groups), mapRoles: len(st.RoleMap) > 0, requireGroup: st.RequireGroup,
		jit: st.JIT, jitRole: st.JITRole, domainOK: st.DomainOK}
}

// ldapRefuse answers a refused directory sign-in, logs the reason and audits it in the organisation.
func (s *Server) ldapRefuse(w http.ResponseWriter, ctx context.Context, org, actor string, f *samlFail) {
	if s.Log != nil {
		s.Log("ldap %s: %s (%s)", org, f.code, f.reason)
	}
	store.Audit(ctx, s.DB, org, actor, "auth.sso_failed", "org/"+org, f.code, map[string]any{"via": "ldap", "code": f.code, "reason": f.reason})
	writeError(w, f.status, f.code, f.message)
}

// ldapBind checks username and password against st's directory under the login throttle (contract 0153 §2 steps
// 4–7) and answers every refusal itself; it returns the entry on success. A disabled Active Directory account
// deprovisions the member the directory is linked to (contract 0153 §5) and answers like a wrong password.
func (s *Server) ldapBind(w http.ResponseWriter, r *http.Request, st *sso.LDAPSettings, username, password string) (*sso.LDAPEntry, bool) {
	ctx, org := r.Context(), st.Org
	account := auth.DirectoryAccount(org, username)
	var entry *sso.LDAPEntry
	var disabled *sso.LDAPDisabled
	err := s.Auth.DirectoryCheck(ctx, account, s.ClientIP(r), func() (bool, error) {
		e, err := st.Authenticate(ctx, s.LDAP, username, password)
		switch {
		case err == nil:
			entry = e
			return true, nil
		case errors.Is(err, sso.ErrLDAPBadLogin), errors.As(err, &disabled):
			return false, nil
		}
		return false, err
	})
	if disabled != nil {
		if uid, lerr := auth.UserByIdentity(ctx, s.DB, sso.LDAPIssuer(org, st.UserBase), disabled.Entry.Subject); lerr == nil {
			if derr := s.idpDeprovision(ctx, org, uid, "ldap", "directory account disabled"); derr != nil && s.Log != nil {
				s.Log("ldap %s: deprovision: %v", org, derr)
			}
		}
	}
	var le *sso.LDAPError
	switch {
	case err == nil:
		return entry, true
	case errors.Is(err, auth.ErrBadLogin):
		why := "wrong user name or password"
		if disabled != nil {
			why = "directory account disabled"
		}
		store.Audit(ctx, s.DB, org, account, "auth.login_failed", "user/"+account, why, map[string]any{"via": "ldap"})
	case errors.As(err, &le):
		s.ldapRefuse(w, ctx, org, account, &samlFail{http.StatusServiceUnavailable, "ldap_unavailable", msgLDAPUnavailable, le.Step})
		return nil, false
	}
	signInError(w, err)
	return nil, false
}

// ldapLogin is POST /auth/ldap/{org}/login {username, password, to?} (contract 0153 §2).
func (s *Server) ldapLogin(w http.ResponseWriter, r *http.Request) {
	org, ctx := r.PathValue("org"), r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !isJSONRequest(r) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", msgJSONOnly)
		return
	}
	if _, err := s.ldapLim.Wait(ctx, "login:"+s.clientKey(r), ldapIPRate); err != nil {
		writeError(w, http.StatusTooManyRequests, "rate_limited", msgSSORateLimited)
		return
	}
	st, ok := s.ldapSettings(w, ctx, org)
	if !ok {
		return
	}
	var body struct{ Username, Password, To string }
	r.Body = http.MaxBytesReader(w, r.Body, ldapMaxBody)
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", msgJSONOnly)
		return
	}
	username := strings.TrimSpace(body.Username)
	if !ldapUsable(username, body.Password) {
		writeError(w, http.StatusUnauthorized, "bad_login", auth.ErrBadLogin.Error())
		return
	}
	entry, ok := s.ldapBind(w, r, st, username, body.Password)
	if !ok {
		return
	}
	account := auth.DirectoryAccount(org, username)
	u, f := s.idpResolve(ctx, ldapPerson(st, entry, 0))
	if f != nil {
		s.ldapRefuse(w, ctx, org, account, f)
		return
	}
	// a session that came with the request ends first: the new sign-in never reuses a value (session fixation)
	if c, err := r.Cookie(auth.CookieName); err == nil && c.Value != "" {
		s.Auth.Logout(ctx, c.Value)
	}
	res, err := s.Auth.OpenDirectorySignIn(ctx, u, account, s.ClientIP(r))
	if signInError(w, err) {
		return
	}
	writeSignIn(w, r, s.Auth, res, map[string]any{"location": auth.SafePath(body.To)})
}

// ldapLink is POST /auth/ldap/{org}/link {username, directory_password, password?}: a signed-in member links their
// account to their directory entry (contract 0153 §4.3).
func (s *Server) ldapLink(w http.ResponseWriter, r *http.Request) {
	org, ctx := r.PathValue("org"), r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !isJSONRequest(r) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", msgJSONOnly)
		return
	}
	if _, err := s.ldapLim.Wait(ctx, "login:"+s.clientKey(r), ldapIPRate); err != nil {
		writeError(w, http.StatusTooManyRequests, "rate_limited", msgSSORateLimited)
		return
	}
	var body struct {
		Username          string `json:"username"`
		DirectoryPassword string `json:"directory_password"`
		Password          string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, ldapMaxBody)
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", msgJSONOnly)
		return
	}
	st, ok := s.ldapSettings(w, ctx, org)
	if !ok {
		return
	}
	u, ok := s.linkGuard(w, r, org, body.Password)
	if !ok {
		return
	}
	username := strings.TrimSpace(body.Username)
	if !ldapUsable(username, body.DirectoryPassword) {
		writeError(w, http.StatusUnauthorized, "bad_login", auth.ErrBadLogin.Error())
		return
	}
	entry, ok := s.ldapBind(w, r, st, username, body.DirectoryPassword)
	if !ok {
		return
	}
	if _, f := s.idpResolve(ctx, ldapPerson(st, entry, u.ID)); f != nil {
		s.ldapRefuse(w, ctx, org, u.Email, f)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
