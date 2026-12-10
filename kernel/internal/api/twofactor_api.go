package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Two-factor sign-in (contract 0100) and login protection (contract 0099): the second step of a sign-in, enrolment,
// Pengaturan → Keamanan, the owner's reset and unlock.

const (
	msgSecurityForbidden = "Hanya orang yang masuk lewat browser yang bisa mengubah keamanan akunnya."
	msgResetOwnAccount   = "Pakai kode pemulihan untuk akunmu sendiri, atau minta operator server meresetnya."
	msgResetElsewhere    = "Akun ini juga anggota usaha lain. Hanya pemilik semua usahanya atau operator server yang bisa mereset verifikasi dua langkahnya."
	msgUnlockElsewhere   = "Akun ini juga anggota usaha lain. Hanya pemilik semua usahanya atau operator server yang bisa membuka kuncinya."
)

// ClientIP is the client address of r: the connection's, or the right-most untrusted X-Forwarded-For hop behind a
// trusted proxy (RANGKA_TRUSTED_PROXIES).
func (s *Server) ClientIP(r *http.Request) string { return s.proxies.clientIP(r, s.Log) }

func sessionCookie(r *http.Request) string {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		return c.Value
	}
	return ""
}

// POST /auth/two-factor/verify {code}: the second step of a pending sign-in.
func (s *Server) verifyTwoFactor(w http.ResponseWriter, r *http.Request) {
	var body struct{ Code string }
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	p, err := s.Auth.PendingFromRequest(r)
	if err != nil {
		fail(w, err)
		return
	}
	res, err := s.Auth.VerifySecondStep(r.Context(), p, body.Code, s.ClientIP(r))
	if signInError(w, err) {
		return
	}
	var extra map[string]any
	if res.RecoveryLeft >= 0 {
		extra = map[string]any{"recovery_left": res.RecoveryLeft}
	}
	writeSignIn(w, r, s.Auth, res, extra)
}

// enrolCaller is who enrols: a pending session that must enrol, or a person signed in fully with a browser session.
type enrolCaller struct {
	pending *auth.Pending
	user    *auth.User
	email   string
	id      int64
}

// enrolCaller resolves the caller of the enrolment routes; it has answered when it returns nil.
func (s *Server) enrolCaller(w http.ResponseWriter, r *http.Request) *enrolCaller {
	p, err := s.Auth.PendingFromRequest(r)
	if err != nil {
		fail(w, err)
		return nil
	}
	if p != nil {
		if p.Stage != "enrol" {
			writeError(w, 401, "two_factor_expired", auth.ErrPendingInvalid.Error())
			return nil
		}
		res, err := s.DB.Query(r.Context(), "select email from rk_users where id = $1", p.UserID)
		if err != nil || len(res.Rows) == 0 {
			writeError(w, 401, "two_factor_expired", auth.ErrPendingInvalid.Error())
			return nil
		}
		return &enrolCaller{pending: p, email: res.Rows[0][0].(string), id: p.UserID}
	}
	pr, err := s.principal(r)
	if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
		fail(w, err)
		return nil
	}
	if pr == nil || pr.User == nil || pr.User.ID == 0 {
		writeError(w, 401, "unauthenticated", auth.ErrUnauthenticated.Error())
		return nil
	}
	if !pr.Human() {
		writeError(w, 403, "forbidden", msgSecurityForbidden)
		return nil
	}
	return &enrolCaller{user: pr.User, email: pr.User.Email, id: pr.User.ID}
}

func twoFactorError(w http.ResponseWriter, err error) {
	var tm *auth.ErrTooManyAttempts
	switch {
	case errors.As(err, &tm):
		w.Header().Set("Retry-After", strconv.Itoa(tm.RetrySeconds()))
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", err.Error())
	case errors.Is(err, auth.ErrTwoFactorOff):
		writeError(w, 403, "two_factor_off", err.Error())
	case errors.Is(err, auth.ErrTwoFactorEnabled):
		writeError(w, 409, "two_factor_enabled", err.Error())
	case errors.Is(err, auth.ErrTwoFactorNotSet):
		writeError(w, 409, "two_factor_not_set", err.Error())
	case errors.Is(err, auth.ErrNoEnrolment):
		writeError(w, 409, "no_enrolment", err.Error())
	case errors.Is(err, auth.ErrTwoFactorRequired):
		writeError(w, 403, "two_factor_required", err.Error())
	case errors.Is(err, auth.ErrTwoFactorInvalid):
		writeError(w, 422, "two_factor_invalid", err.Error())
	case errors.Is(err, auth.ErrPendingInvalid):
		writeError(w, 401, "two_factor_expired", err.Error())
	case errors.Is(err, auth.ErrBadLogin):
		writeError(w, 401, "bad_login", err.Error())
	case errors.Is(err, auth.ErrNoPassword):
		writeError(w, 409, "no_password", err.Error())
	case errors.Is(err, auth.ErrWeakPassword):
		writeError(w, 422, "weak_password", err.Error())
	case errors.Is(err, auth.ErrBreachedPassword):
		writeError(w, 422, "breached_password", err.Error())
	case errors.Is(err, auth.ErrEnrolCodeRequired):
		writeError(w, 403, "enrol_code_required", err.Error())
	case errors.Is(err, auth.ErrEnrolCodeInvalid):
		writeError(w, 422, "enrol_code_invalid", err.Error())
	case errors.Is(err, auth.ErrEmailCodeInvalid):
		writeError(w, 422, "email_code_invalid", err.Error())
	case errors.Is(err, auth.ErrSecretKeyMissing): // the fixed text; the detail is in the log (review N6)
		writeError(w, 503, "two_factor_key_missing", auth.ErrSecretKeyMissing.Error())
	case errors.Is(err, auth.ErrEnrolCodeExpired):
		writeError(w, 403, "enrol_code_expired", err.Error())
	case errors.Is(err, auth.ErrPasswordRequired):
		writeError(w, 403, "password_required", err.Error())
	case errors.Is(err, auth.ErrMailUnavailable):
		writeError(w, http.StatusBadGateway, "mail_unavailable", err.Error())
	default:
		fail(w, err)
	}
}

// POST /auth/two-factor/enrol {password, enrol_code, email_code}: a new TOTP secret waiting for its first code. From a
// full session the current password is needed (a stolen session must not bind its own phone); from a pending session
// the proof of contract 0100 §3: the enrolment code handed over after a reset, else a code mailed to the account
// (202 {step: "email_code", to} when it was just sent).
func (s *Server) enrolTwoFactor(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password  string
		EnrolCode string `json:"enrol_code"`
		EmailCode string `json:"email_code"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	c := s.enrolCaller(w, r)
	if c == nil {
		return
	}
	if c.user != nil {
		if err := s.Auth.CheckCurrentPassword(r.Context(), c.user, body.Password, s.ClientIP(r)); err != nil {
			twoFactorError(w, err)
			return
		}
	} else {
		sent, err := s.Auth.EnrolProof(r.Context(), c.pending, body.EnrolCode, body.EmailCode, body.Password, s.ClientIP(r))
		if err != nil {
			twoFactorError(w, err)
			return
		}
		if sent != nil {
			writeJSON(w, http.StatusAccepted, map[string]any{"step": "email_code", "to": sent.To})
			return
		}
	}
	e, err := s.Auth.BeginEnrol(r.Context(), c.id, c.email)
	if err != nil {
		twoFactorError(w, err)
		return
	}
	writeJSON(w, 200, e)
}

// POST /auth/two-factor/confirm {code}: turns two-factor on with the first code and answers the recovery codes; from
// a pending session it also makes the session full.
func (s *Server) confirmTwoFactor(w http.ResponseWriter, r *http.Request) {
	var body struct{ Code string }
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	c := s.enrolCaller(w, r)
	if c == nil {
		return
	}
	if c.pending != nil {
		res, codes, err := s.Auth.ConfirmPendingEnrol(r.Context(), c.pending, body.Code, s.ClientIP(r))
		if err != nil {
			twoFactorError(w, err)
			return
		}
		writeSignIn(w, r, s.Auth, res, map[string]any{"recovery_codes": codes})
		return
	}
	codes, err := s.Auth.ConfirmEnrol(r.Context(), c.id, c.email, body.Code, s.ClientIP(r))
	if err != nil {
		twoFactorError(w, err)
		return
	}
	if err := s.Auth.MarkSessionTwoFactor(r.Context(), sessionCookie(r)); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"recovery_codes": codes})
}

// securityGuard admits a person signed in fully with a browser session.
func securityGuard(w http.ResponseWriter, c *caller) bool {
	if !c.p.Human() || c.p.User == nil || c.p.User.ID == 0 {
		writeError(w, 403, "forbidden", msgSecurityForbidden)
		return false
	}
	return true
}

// GET /api/v1/me/security: the caller's two-factor state and password rules.
func (s *Server) getSecurity(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	tf, err := s.Auth.TwoFactorOf(r.Context(), c.p.User.ID)
	if err != nil {
		fail(w, err)
		return
	}
	res, err := s.DB.Query(r.Context(), "select password_hash is not null from rk_users where id = $1", c.p.User.ID)
	if err != nil {
		fail(w, err)
		return
	}
	hasPw := len(res.Rows) > 0 && res.Rows[0][0].(bool)
	b := s.Auth.Breach != nil && s.Auth.Breach() != nil
	restricted, err := s.Auth.Restricted(r.Context(), c.p.User)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"two_factor": tf, "password": map[string]any{"min_length": s.Auth.MinPasswordLength(), "can_change": hasPw, "breached_check": b},
		"network":  map[string]any{"restricted": restricted, "address": s.ClientIP(r)}, // contract 0114 §6
		"passkeys": s.passkeyState()})                                                  // contract 0127 §5
}

// DELETE /api/v1/me/two-factor {code}: turns two-factor off (403 two_factor_required when the person must use it).
func (s *Server) deleteMyTwoFactor(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	var body struct{ Code string }
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	if err := s.Auth.DisableTwoFactor(r.Context(), c.p.User, body.Code, s.ClientIP(r)); err != nil {
		twoFactorError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/me/two-factor/recovery-codes {code}: new recovery codes, with a current TOTP code.
func (s *Server) renewRecoveryCodes(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	var body struct{ Code string }
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	codes, err := s.Auth.RenewRecoveryCodes(r.Context(), c.p.User, body.Code, s.ClientIP(r))
	if err != nil {
		twoFactorError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"recovery_codes": codes})
}

// POST /api/v1/me/password {current, password}: contract 0099 §6.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	var body struct{ Current, Password string }
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	if err := s.Auth.ChangePassword(r.Context(), c.p.User, body.Current, body.Password, s.ClientIP(r), sessionCookie(r)); err != nil {
		twoFactorError(w, err)
		return
	}
	// the change revoked every rk_known of the account; this browser gets a new one
	if k := s.Auth.KnownCookie(r.Context(), c.p.User); k != nil {
		http.SetCookie(w, k)
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/me/sign-out-everywhere: ends every session of the caller, this one too, and revokes their rk_known
// cookies (contract 0099 §3).
func (s *Server) signOutEverywhere(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	if err := s.Auth.SignOutEverywhere(r.Context(), c.p.User); err != nil {
		fail(w, err)
		return
	}
	http.SetCookie(w, s.Auth.SessionCookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

// memberOfCaller loads the email of user_id when it is a member of the caller's organisation; it has answered 404
// when it returns "".
func (s *Server) memberOfCaller(w http.ResponseWriter, r *http.Request, c *caller) (int64, string) {
	id, err := strconv.ParseInt(r.PathValue("user_id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", msgMemberNotFound)
		return 0, ""
	}
	res, err := s.DB.Query(r.Context(), `select u.email from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 and m.user_id = $2`,
		c.actor.Org, id)
	if err != nil {
		fail(w, err)
		return 0, ""
	}
	if len(res.Rows) == 0 {
		writeError(w, http.StatusNotFound, "not_found", msgMemberNotFound)
		return 0, ""
	}
	return id, res.Rows[0][0].(string)
}

// ownerGuard admits an owner signed in fully with a browser session.
func ownerGuard(w http.ResponseWriter, c *caller) bool {
	if !c.p.Human() || !isOwner(c) || c.actor.Org == "" {
		writeError(w, http.StatusForbidden, "forbidden", msgTeamForbidden)
		return false
	}
	return true
}

// DELETE /api/v1/members/{user_id}/two-factor: an owner resets a member's two-factor (contract 0100 §7).
func (s *Server) resetMemberTwoFactor(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerGuard(w, c) {
		return
	}
	id, email := s.memberOfCaller(w, r, c)
	if email == "" {
		return
	}
	ctx := r.Context()
	if id == c.p.User.ID {
		writeError(w, http.StatusForbidden, "forbidden", msgResetOwnAccount)
		return
	}
	if !s.memberOnlyMine(w, r, c, id, "two_factor_reset_elsewhere", msgResetElsewhere) {
		return
	}
	had, err := auth.ResetTwoFactor(ctx, s.DB, id)
	if err != nil {
		fail(w, err)
		return
	}
	// every organisation's devices of the account go with its sessions, also those of personal tokens (contract 0098)
	if err := store.DeletePushForUser(pg.WithOrg(ctx, ""), s.DB, id, c.actor.ID, "verifikasi dua langkah direset: perangkat push dihapus"); err != nil {
		fail(w, err)
		return
	}
	// the next enrolment needs this code, which the owner hands over (contract 0100 §3, §7)
	code, err := auth.IssueEnrolCode(ctx, s.DB, id, c.actor.ID, s.Auth.Clock())
	if err != nil {
		fail(w, err)
		return
	}
	store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "auth.two_factor_reset", "user/"+email, "two-factor sign-in reset by an owner",
		map[string]any{"had_two_factor": had})
	s.Auth.NoticeTwoFactorReset(ctx, id, ownerName(c))
	writeJSON(w, http.StatusOK, map[string]any{"enrol_code": code, "expires_in": int(auth.EnrolCodeTTL.Seconds())})
}

// memberOnlyMine refuses (403 code) an account that is a member of an organisation where the caller is not an owner:
// an owner of one business must not weaken or unlock another business's member (contracts 0099 §3, 0100 §7). It has
// answered when it returns false.
func (s *Server) memberOnlyMine(w http.ResponseWriter, r *http.Request, c *caller, id int64, code, msg string) bool {
	res, err := s.DB.Query(r.Context(), `select 1 from rk_members m where m.user_id = $1 and m.org_id <> $2 and not exists (
		select 1 from rk_members o where o.org_id = m.org_id and o.user_id = $3 and o.role = 'owner') limit 1`, id, c.actor.Org, c.p.User.ID)
	if err != nil {
		fail(w, err)
		return false
	}
	if len(res.Rows) > 0 {
		writeError(w, http.StatusForbidden, code, msg)
		return false
	}
	return true
}

func ownerName(c *caller) string {
	if n := strings.TrimSpace(c.p.User.FullName); n != "" {
		return n
	}
	return c.p.User.Email
}

// DELETE /api/v1/members/{user_id}/lock: an owner unlocks a member's account (contract 0099 §3).
func (s *Server) unlockMember(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerGuard(w, c) {
		return
	}
	id, email := s.memberOfCaller(w, r, c)
	if email == "" {
		return
	}
	if !s.memberOnlyMine(w, r, c, id, "unlock_elsewhere", msgUnlockElsewhere) {
		return
	}
	ctx := r.Context()
	was, err := auth.UnlockAccount(ctx, s.DB, email, s.Auth.Clock())
	if err != nil {
		fail(w, err)
		return
	}
	store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "auth.unlocked", "user/"+email, "sign-in unlocked by an owner", map[string]any{"was_locked": was})
	w.WriteHeader(http.StatusNoContent)
}
