package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// SAML 2.0 sign-in per organisation (contract 0096 §2, §3): each organisation is its own service provider at
// /auth/saml/{org}/. Start stores a one-use request bound to the browser; the ACS consumes it, lets the library
// validate the response, resolves the person inside the organisation only, and opens a session pinned to it.

const (
	samlCookie     = "rk_saml"
	samlRequestTTL = 10 * time.Minute
	samlMaxForm    = 2 << 20 // base64 of a 1 MiB response, plus RelayState
)

var (
	samlIPRate  = ratelimit.Rate{RPS: 1, Burst: 60} // an office behind one NAT signs in at once
	samlOrgRate = ratelimit.Rate{RPS: 5, Burst: 50}
	// samlStartRate bounds the one-use requests one address starts (GET /login, POST /link): each is a row for 10 min
	samlStartRate = ratelimit.Rate{RPS: 1, Burst: 60}
	// samlLinkFailRate is the wrong passwords confirming a link (POST /link): 5 per 15 minutes per account and 10 per
	// 15 minutes per address, like the cashier PIN lock (5 wrong, 15 minutes). Only a wrong password costs a try.
	samlLinkFailUserRate = ratelimit.Rate{RPS: 5.0 / (15 * 60), Burst: 5}
	samlLinkFailIPRate   = ratelimit.Rate{RPS: 10.0 / (15 * 60), Burst: 10}
)

// samlFail is a refused SAML sign-in: what the person sees (contract 0096 §8) and a reason for the operator's log
// that carries no value from the message.
type samlFail struct {
	status        int
	code, message string
	reason        string
}

func (e *samlFail) Error() string { return e.code + ": " + e.reason }

const (
	msgSSOUnavailable   = "Masuk dengan SSO belum diaktifkan untuk usaha ini."
	msgSSOInvalid       = "Masuk dengan SSO belum berhasil. Coba lagi."
	msgSSOLinkRequired  = "Akunmu sudah ada. Masuk dulu dengan cara biasa, lalu hubungkan SSO."
	msgSSONotMember     = "Kamu belum terdaftar di usaha ini. Minta pemilik usaha menambahkanmu."
	msgSSOConflict      = "Akun SSO ini sudah terhubung ke akun lain."
	msgSSOLinkSignIn    = "Masuk dulu sebagai anggota usaha ini untuk menghubungkan SSO."
	msgSSOLinkReauth    = "Konfirmasi kata sandimu (atau masuk lagi dengan kata sandi) untuk menghubungkan SSO."
	msgSSORateLimited   = "Terlalu banyak percobaan. Coba lagi sebentar."
	msgSSOLinkTooMany   = "Terlalu banyak kata sandi salah. Coba lagi 15 menit lagi."
	msgSSOInternal      = "Terjadi kesalahan. Coba lagi."
	msgSSOInvalidState  = "Sesi masuk sudah habis. Mulai lagi."
	samlAuditActorOfIdP = "saml"
)

func failUnavailable(reason string) *samlFail {
	return &samlFail{http.StatusNotFound, "sso_unavailable", msgSSOUnavailable, reason}
}
func failInvalid(reason string) *samlFail {
	return &samlFail{http.StatusUnauthorized, "sso_invalid", msgSSOInvalid, reason}
}
func failState(reason string) *samlFail {
	return &samlFail{http.StatusBadRequest, "invalid_state", msgSSOInvalidState, reason}
}
func failInternal(err error) *samlFail {
	return &samlFail{http.StatusInternalServerError, "internal", msgSSOInternal, err.Error()}
}

func (s *Server) samlBase() string { return s.Auth.Issuer }

func (s *Server) samlNow() time.Time {
	if s.Auth != nil && s.Auth.Now != nil {
		return s.Auth.Now()
	}
	return time.Now()
}

// samlSettings loads org's settings; enabled requires the settings to be on.
func (s *Server) samlSettings(ctx context.Context, org string, enabled bool) (*sso.Settings, *samlFail) {
	st, err := sso.Load(ctx, s.DB, org)
	if errors.Is(err, sso.ErrNotFound) {
		return nil, failUnavailable("no settings")
	}
	if err != nil {
		return nil, failInternal(err)
	}
	if enabled && !st.Enabled {
		return nil, failUnavailable("settings disabled")
	}
	return st, nil
}

// samlRefuse answers a refused sign-in on the sign-in page, logs the reason and audits it in the organisation.
func (s *Server) samlRefuse(w http.ResponseWriter, r *http.Request, org string, f *samlFail) {
	if s.Log != nil {
		s.Log("saml %s: %s (%s)", org, f.code, f.reason)
	}
	if org != "" && f.code != "sso_unavailable" && f.code != "rate_limited" {
		store.Audit(r.Context(), s.DB, org, samlAuditActorOfIdP, "auth.sso_failed", "org/"+org, f.code,
			map[string]any{"via": "saml", "code": f.code, "reason": f.reason})
	}
	s.Auth.SignInError(w, r, f.status, f.code, f.message)
}

// samlMetadata is GET /auth/saml/{org}/metadata: the organisation's SP metadata, public once settings exist.
func (s *Server) samlMetadata(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	st, f := s.samlSettings(r.Context(), org, false)
	if f != nil {
		s.Auth.SignInError(w, r, f.status, f.code, f.message)
		return
	}
	b, err := st.Metadata(s.samlBase(), s.samlNow())
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}

func (s *Server) samlBindCookie(r *http.Request, org, value string, maxAge int) *http.Cookie {
	secure := strings.HasPrefix(s.Auth.Issuer, "https://") || r.TLS != nil
	same := http.SameSiteLaxMode
	if secure {
		same = http.SameSiteNoneMode // the ACS is a cross-site POST from the provider
	}
	return &http.Cookie{Name: samlCookie, Value: value, Path: "/auth/saml/" + org + "/", HttpOnly: true, Secure: secure, SameSite: same, MaxAge: maxAge}
}

// samlLogin is GET /auth/saml/{org}/login?to=<path> (contract 0096 §2.1).
func (s *Server) samlLogin(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	to, f := s.samlBegin(w, r, org, nil)
	if f != nil {
		s.samlRefuse(w, r, org, f)
		return
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// samlLink is POST /auth/saml/{org}/link {to, password?}: a signed-in member asks to link their account to the
// provider (contract 0096 §3.2). It is a POST so a cross-site page cannot start it (the session cookie is
// SameSite=Lax), and it answers {location} for the page to navigate to. The session must prove control of the
// account itself: a password, sign-in-link or upstream session (never a SAML session, which another organisation's
// provider vouched for) opened in the last linkFreshness, or the account's password in the body. An owner always
// confirms with the password.
func (s *Server) samlLink(w http.ResponseWriter, r *http.Request) {
	org, ctx := r.PathValue("org"), r.Context()
	p, err := s.Auth.Resolve(r)
	ck, cerr := r.Cookie(auth.CookieName)
	if err != nil || p == nil || p.Via != "session" || p.User == nil || cerr != nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", msgSSOLinkSignIn)
		return
	}
	if p.Impersonation != nil { // contract 0152 §4.3: the member's sign-in methods are theirs alone
		writeError(w, http.StatusForbidden, "impersonation_forbidden", msgImpForbidden)
		return
	}
	method, created, err := s.Auth.SessionMethod(ctx, ck.Value)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", msgSSOLinkSignIn)
		return
	}
	if method != auth.SessionPassword && method != auth.SessionLink && method != auth.SessionUpstream {
		writeError(w, http.StatusForbidden, "reauth_required", msgSSOLinkReauth)
		return
	}
	m, err := loadMembership(ctx, s.DB, org, p.User.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if !m.member {
		writeError(w, http.StatusForbidden, "no_membership", msgSSOLinkSignIn)
		return
	}
	var body struct {
		To       string `json:"to"`
		Password string `json:"password"`
	}
	readJSON(r, &body)
	confirmed := false
	if body.Password != "" {
		// wrong passwords are limited per account and per address (checked before, charged after a wrong one), so a
		// stolen session cookie cannot be used to guess the account's password
		userKey, ipKey := "linkfail:user:"+strconv.FormatInt(p.User.ID, 10), "linkfail:ip:"+s.clientKey(r)
		okU, retryU := s.samlLimiter().Free(userKey, samlLinkFailUserRate)
		okI, retryI := s.samlLimiter().Free(ipKey, samlLinkFailIPRate)
		if !okU || !okI {
			store.Audit(ctx, s.DB, org, p.User.Email, "auth.sso_link_refused", "user/"+p.User.Email, "too many wrong passwords confirming an SSO link", map[string]any{"code": "too_many_attempts"})
			w.Header().Set("Retry-After", strconv.Itoa((&ratelimit.Refused{RetryAfter: max(retryU, retryI)}).RetrySeconds()))
			writeError(w, http.StatusTooManyRequests, "too_many_attempts", msgSSOLinkTooMany)
			return
		}
		ok, err := s.Auth.CheckOwnPassword(ctx, p.User.ID, body.Password)
		if err != nil {
			fail(w, err)
			return
		}
		if !ok {
			_, _ = s.samlLimiter().Wait(ctx, userKey, samlLinkFailUserRate) // charge only; Free gated the try
			_, _ = s.samlLimiter().Wait(ctx, ipKey, samlLinkFailIPRate)
			store.Audit(ctx, s.DB, org, p.User.Email, "auth.sso_link_refused", "user/"+p.User.Email, "wrong password confirming an SSO link", map[string]any{"code": "bad_login"})
			writeError(w, http.StatusUnauthorized, "bad_login", auth.ErrBadLogin.Error())
			return
		}
		confirmed = true
	}
	fresh := s.samlNow().Sub(created) <= linkFreshness
	if !confirmed && (m.role == "owner" || !fresh) {
		writeError(w, http.StatusForbidden, "reauth_required", msgSSOLinkReauth)
		return
	}
	q := r.URL.Query()
	q.Set("to", body.To)
	r.URL.RawQuery = q.Encode()
	to, f := s.samlBegin(w, r, org, p.User.ID)
	if f != nil {
		writeError(w, f.status, f.code, f.message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"location": to})
}

// linkFreshness is how recent a non-SAML sign-in must be to link an account without typing the password again.
const linkFreshness = 10 * time.Minute

// samlBegin stores a one-use request bound to this browser (cookie set on w) and returns the provider URL.
func (s *Server) samlBegin(w http.ResponseWriter, r *http.Request, org string, linkUser any) (string, *samlFail) {
	ctx := r.Context()
	if _, err := s.samlLimiter().Wait(ctx, "start:"+s.clientKey(r), samlStartRate); err != nil {
		return "", &samlFail{http.StatusTooManyRequests, "rate_limited", msgSSORateLimited, "per-address start limit"}
	}
	st, f := s.samlSettings(ctx, org, true)
	if f != nil {
		return "", f
	}
	now := s.samlNow()
	relay, browser := auth.RandomToken("", 32), auth.RandomToken("", 32)
	id, to, err := st.AuthnRequest(s.samlBase(), now, relay)
	if err != nil {
		return "", failInternal(err)
	}
	if _, err := s.DB.Query(ctx, "delete from rk_saml_requests where expires_at < $1", now); err != nil {
		return "", failInternal(err)
	}
	if _, err := s.DB.Query(ctx, `insert into rk_saml_requests (request_id, org_id, relay_hash, browser_hash, to_path, link_user, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7)`, id, org, auth.HashToken(relay), auth.HashToken(browser), auth.SafePath(r.URL.Query().Get("to")),
		linkUser, now.Add(samlRequestTTL)); err != nil {
		return "", failInternal(err)
	}
	http.SetCookie(w, s.samlBindCookie(r, org, browser, int(samlRequestTTL.Seconds())))
	w.Header().Set("Cache-Control", "no-store")
	return to.String(), nil
}

// samlACS is POST /auth/saml/{org}/acs (contract 0096 §2.2).
func (s *Server) samlACS(w http.ResponseWriter, r *http.Request) {
	org, ctx := r.PathValue("org"), r.Context()
	if _, err := s.samlLimiter().Wait(ctx, "ip:"+s.clientKey(r), samlIPRate); err != nil {
		s.samlRefuse(w, r, org, &samlFail{http.StatusTooManyRequests, "rate_limited", msgSSORateLimited, "per-address limit"})
		return
	}
	// the binding cookie is single use like the request: cleared whatever the outcome
	http.SetCookie(w, s.samlBindCookie(r, org, "", -1))
	r.Body = http.MaxBytesReader(w, r.Body, samlMaxForm)
	if err := r.ParseForm(); err != nil {
		s.samlRefuse(w, r, org, failInvalid("form unreadable or too large"))
		return
	}
	u, ttl, to, f := s.samlConsume(r, org)
	if f != nil {
		s.samlRefuse(w, r, org, f)
		return
	}
	// a session that came with the request ends first: the new sign-in never reuses a value (session fixation)
	if c, err := r.Cookie(auth.CookieName); err == nil && c.Value != "" {
		s.Auth.Logout(ctx, c.Value)
	}
	tok, err := s.Auth.OpenSAMLSession(ctx, u, ttl)
	if err != nil {
		s.samlRefuse(w, r, org, failInternal(err))
		return
	}
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login", "user/"+u.Email, "signed in with SSO", map[string]any{"via": "saml"})
	http.SetCookie(w, s.Auth.SessionCookie(tok, int(ttl.Seconds())))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) samlLimiter() *ratelimit.Limiter { return &s.samlLim }

// samlConsume is the ACS from the request row to the person: one-use request bound to this browser, the response
// validated by the library, the person resolved in org.
func (s *Server) samlConsume(r *http.Request, org string) (*auth.User, time.Duration, string, *samlFail) {
	ctx := r.Context()
	relay := r.PostForm.Get("RelayState")
	if relay == "" {
		return nil, 0, "", failState("no RelayState (unsolicited responses are refused)")
	}
	bind, err := r.Cookie(samlCookie)
	if err != nil || bind.Value == "" {
		return nil, 0, "", failState("no browser-binding cookie")
	}
	res, err := s.DB.Query(ctx, `delete from rk_saml_requests where org_id = $1 and relay_hash = $2 and browser_hash = $3
		returning request_id, to_path, coalesce(link_user, 0), expires_at`, org, auth.HashToken(relay), auth.HashToken(bind.Value))
	if err != nil {
		return nil, 0, "", failInternal(err)
	}
	if len(res.Rows) == 0 {
		return nil, 0, "", failState("request unknown, used, or for another organisation or browser")
	}
	row := res.Rows[0]
	reqID, to, linkUser := row[0].(string), row[1].(string), row[2].(int64)
	now := s.samlNow()
	if exp, _ := row[3].(time.Time); !now.Before(exp) {
		return nil, 0, "", failState("request expired")
	}
	// the organisation's bucket counts only responses its provider signed: checked here, charged after the library
	// accepted the response, so junk from strangers (even posted to requests they started) never uses it up; the
	// per-address limit and the one-use request bound the parsing they cost (contract 0096 §2.2)
	orgKey := "org:" + org
	if ok, _ := s.samlLimiter().Free(orgKey, samlOrgRate); !ok {
		return nil, 0, "", &samlFail{http.StatusTooManyRequests, "rate_limited", msgSSORateLimited, "per-organisation limit"}
	}
	st, f := s.samlSettings(ctx, org, true)
	if f != nil {
		return nil, 0, "", f
	}
	id, err := st.ParseResponse(s.samlBase(), now, r.PostForm.Get("SAMLResponse"), reqID, &sso.ReplayCache{Ctx: ctx, Q: s.DB, Org: org, Now: now})
	var ie *sso.ErrInvalid
	if errors.As(err, &ie) {
		return nil, 0, "", failInvalid(ie.Reason)
	}
	if err != nil {
		return nil, 0, "", failInternal(err)
	}
	if _, err := s.samlLimiter().Wait(ctx, orgKey, samlOrgRate); err != nil {
		return nil, 0, "", &samlFail{http.StatusTooManyRequests, "rate_limited", msgSSORateLimited, "per-organisation limit"}
	}
	u, f := s.samlResolve(ctx, st, id, linkUser)
	if f != nil {
		return nil, 0, "", f
	}
	ttl := auth.SAMLSessionTTL
	if id.SessionNotOnOrAfter != nil {
		if d := id.SessionNotOnOrAfter.Sub(now); d < ttl {
			ttl = d
		}
		if ttl <= 0 {
			return nil, 0, "", failInvalid("provider session already over")
		}
	}
	return u, ttl, auth.SafePath(to), nil
}

// samlResolve finds the person of a verified assertion inside st.Org (contract 0096 §3.1–§3.4).
func (s *Server) samlResolve(ctx context.Context, st *sso.Settings, id *sso.Identity, linkUser int64) (*auth.User, *samlFail) {
	org, issuer := st.Org, sso.Issuer(st.Org, st.IDPEntityID)
	audit := func(uid int64, rule string) {
		var email string
		if res, err := s.DB.Query(ctx, "select email from rk_users where id = $1", uid); err == nil && len(res.Rows) > 0 {
			email = res.Rows[0][0].(string)
		}
		store.Audit(ctx, s.DB, org, email, "auth.identity_linked", "user/"+email, "linked to SSO", map[string]any{"via": "saml", "rule": rule})
	}
	// link links uid unless the account already has another subject at this issuer
	link := func(uid int64, rule string) *samlFail {
		res, err := s.DB.Query(ctx, "select 1 from rk_identities where issuer = $1 and user_id = $2 limit 1", issuer, uid)
		if err != nil {
			return failInternal(err)
		}
		if len(res.Rows) > 0 {
			return &samlFail{http.StatusForbidden, "sso_link_required", msgSSOLinkRequired, "account already linked to another subject at this provider"}
		}
		if err := auth.LinkIdentity(ctx, s.DB, issuer, id.NameID, uid); errors.Is(err, auth.ErrConflict) {
			return &samlFail{http.StatusConflict, "sso_identity_conflict", msgSSOConflict, "subject linked to another account meanwhile"}
		} else if err != nil {
			return failInternal(err)
		}
		audit(uid, rule)
		return nil
	}
	uid, err := auth.UserByIdentity(ctx, s.DB, issuer, id.NameID)
	switch {
	case err == nil:
		// 1. known link; a link request for another account is a conflict
		if linkUser != 0 && linkUser != uid {
			return nil, &samlFail{http.StatusConflict, "sso_identity_conflict", msgSSOConflict, "subject linked to another account"}
		}
	case !errors.Is(err, store.ErrNotFound):
		return nil, failInternal(err)
	case linkUser != 0:
		// 2. a signed-in member asked to link
		if m, err := loadMembership(ctx, s.DB, org, linkUser); err != nil {
			return nil, failInternal(err)
		} else if !m.member {
			return nil, &samlFail{http.StatusForbidden, "no_membership", auth.ErrNoMembership.Error(), "linking account left the organisation"}
		}
		if f := link(linkUser, "explicit"); f != nil {
			return nil, f
		}
		uid = linkUser
	default:
		found, f := s.samlMatch(ctx, st, id)
		if f != nil {
			return nil, f
		}
		switch {
		case found.uid != 0:
			if f := link(found.uid, found.rule); f != nil {
				return nil, f
			}
			uid = found.uid
		case found.exists:
			return nil, &samlFail{http.StatusForbidden, "sso_link_required", msgSSOLinkRequired, found.why}
		case st.JIT && id.Email != "" && st.DomainOK(id.Email):
			u, f := s.samlCreate(ctx, st, id, issuer)
			if f != nil {
				return nil, f
			}
			uid = u
		default:
			return nil, &samlFail{http.StatusForbidden, "sso_not_member", msgSSONotMember, "no account for this subject"}
		}
	}
	m, err := loadMembership(ctx, s.DB, org, uid)
	if err != nil {
		return nil, failInternal(err)
	}
	if !m.member {
		return nil, &samlFail{http.StatusForbidden, "no_membership", auth.ErrNoMembership.Error(), "linked account has no membership"}
	}
	if st.AttrGroups != "" && len(st.RoleMap) > 0 && m.role != "owner" {
		if role := st.RoleFor(id.Groups); role != "" && role != m.role && s.checkRole(role) == nil {
			if err := s.samlSetRole(ctx, org, uid, m.role, role); err != nil {
				return nil, failInternal(err)
			}
		}
	}
	if name := strings.TrimSpace(id.Name); name != "" {
		s.DB.Query(ctx, "update rk_users set full_name = $1 where id = $2 and full_name = ''", name, uid)
	}
	u, err := auth.LoadUser(ctx, s.DB, uid, org)
	if errors.Is(err, auth.ErrNoMembership) {
		return nil, &samlFail{http.StatusForbidden, "no_membership", auth.ErrNoMembership.Error(), "membership removed meanwhile"}
	}
	if err != nil {
		return nil, failInternal(err)
	}
	return u, nil
}

// samlFound is the outcome of matching an unlinked subject: an account to link (uid, by rule), or an existing
// account that may not be linked automatically (exists, why).
type samlFound struct {
	uid       int64
	rule, why string
	exists    bool
}

// samlMatch applies rules 3 and 4 of contract 0096 §3.1: a person this organisation's SCIM provisioned, then an
// e-mail in the configured domains whose account belongs to this organisation alone.
func (s *Server) samlMatch(ctx context.Context, st *sso.Settings, id *sso.Identity) (samlFound, *samlFail) {
	org := st.Org
	res, err := s.DB.Query(ctx, `select x.user_id from rk_scim_users x join rk_members m on m.org_id = x.org_id and m.user_id = x.user_id
		where x.org_id = $1 and x.active and m.role <> 'owner' and (lower(x.user_name) = lower($2) or ($3 <> '' and lower(x.user_name) = $3))
		order by x.user_id limit 1`, org, id.NameID, id.Email)
	if err != nil {
		return samlFound{}, failInternal(err)
	}
	if len(res.Rows) > 0 {
		// like rule 4: an account another organisation also holds is never linked by what this provider says
		uid := res.Rows[0][0].(int64)
		el, err := s.DB.Query(ctx, "select 1 from rk_members where user_id = $1 and org_id <> $2 limit 1", uid, org)
		if err != nil {
			return samlFound{}, failInternal(err)
		}
		if len(el.Rows) > 0 {
			return samlFound{exists: true, why: "SCIM-provisioned account has a membership in another organisation"}, nil
		}
		return samlFound{uid: uid, rule: "scim"}, nil
	}
	if id.Email == "" {
		return samlFound{}, nil
	}
	res, err = s.DB.Query(ctx, `select u.id, exists (select 1 from rk_members m where m.user_id = u.id and m.org_id = $2),
		exists (select 1 from rk_members m where m.user_id = u.id and m.org_id <> $2),
		exists (select 1 from rk_members m where m.user_id = u.id and m.org_id = $2 and m.role = 'owner') from rk_users u where u.email = $1`, id.Email, org)
	if err != nil {
		return samlFound{}, failInternal(err)
	}
	if len(res.Rows) == 0 {
		return samlFound{}, nil
	}
	uid, here, elsewhere, owner := res.Rows[0][0].(int64), res.Rows[0][1].(bool), res.Rows[0][2].(bool), res.Rows[0][3].(bool)
	switch {
	case here && owner:
		// an owner is the break-glass way in: linked only explicitly, with the password (contract 0096 §3.1)
		return samlFound{exists: true, why: "owners are never linked by e-mail"}, nil
	case !here && !st.JIT:
		return samlFound{}, &samlFail{http.StatusForbidden, "sso_not_member", msgSSONotMember, "account is not a member here"}
	case !here:
		return samlFound{exists: true, why: "account exists but is not a member here"}, nil
	case !st.DomainOK(id.Email):
		return samlFound{exists: true, why: "e-mail domain not in the configured domains"}, nil
	case elsewhere:
		return samlFound{exists: true, why: "account has a membership in another organisation"}, nil
	}
	return samlFound{uid: uid, rule: "email"}, nil
}

// samlCreate makes a member from a first sign-in (jit, contract 0096 §3.4) through the checked member write.
func (s *Server) samlCreate(ctx context.Context, st *sso.Settings, id *sso.Identity, issuer string) (int64, *samlFail) {
	role := st.RoleFor(id.Groups)
	if role == "" {
		role = st.JITRole
	}
	if err := s.checkRole(role); err != nil {
		return 0, failInternal(fmt.Errorf("jit role %q unusable", role))
	}
	var uid int64
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		var err error
		uid, _, err = s.writeMember(ctx, tx, st.Org, memberInput{Email: id.Email, Name: id.Name, Role: role,
			actor: samlAuditActorOfIdP, via: "saml", note: "member created at first SSO sign-in",
			link: &memberLink{issuer: issuer, upstream: "saml", subject: id.NameID}})
		return err
	})
	var me *memberError
	var pe *plan.Error
	switch {
	case errors.As(err, &pe):
		return 0, &samlFail{http.StatusForbidden, pe.Code, pe.Msg, "plan limit"}
	case errors.As(err, &me):
		return 0, &samlFail{http.StatusForbidden, "sso_link_required", msgSSOLinkRequired, "member write refused: " + me.code}
	case err != nil:
		return 0, failInternal(err)
	}
	s.syncMemberRecord(ctx, st.Org, uid)
	return uid, nil
}

// samlSetRole writes a role the provider's groups give (contract 0096 §3.3) as a member change: revoke the person's
// sessions and tokens here, clear the cashier PIN, audit. Owners never reach it.
func (s *Server) samlSetRole(ctx context.Context, org string, uid int64, from, to string) error {
	err := s.memberTx(ctx, func(tx *pg.Tx) error {
		res, err := tx.Query(ctx, "update rk_members set role = $3 where org_id = $1 and user_id = $2 and role <> 'owner' returning 1", org, uid, to)
		if err != nil || len(res.Rows) == 0 {
			return err
		}
		if err := s.Auth.RevokeMember(ctx, tx, uid, org); err != nil {
			return err
		}
		if err := auth.ClearPIN(ctx, tx, org, uid); err != nil {
			return err
		}
		res, err = tx.Query(ctx, "select email from rk_users where id = $1", uid)
		if err != nil {
			return err
		}
		email := res.Rows[0][0].(string)
		return store.Audit(ctx, tx, org, samlAuditActorOfIdP, "member.upsert", "user/"+email, "role from SSO groups",
			map[string]any{"via": "saml", "role": to, "previous_role": from, "revoked": true})
	})
	if err == nil {
		s.syncMemberRecord(ctx, org, uid)
	}
	return err
}
