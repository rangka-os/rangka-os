package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Passkeys (contract 0127): signing in without a password, a passkey as the second step of a password sign-in,
// adding one (from Pengaturan → Keamanan, or instead of the authenticator app when the person must enrol), listing and
// removing them.

// passkeyBodyMax bounds a passkey route's body: an attestation with a certificate chain fits many times over.
const passkeyBodyMax = 128 << 10

// passkeyBody is the body of a passkey route: the ceremony token, the browser's answer (the PublicKeyCredential as
// JSON), and the rest per route.
type passkeyBody struct {
	Challenge  string          `json:"challenge_id"`
	Credential json.RawMessage `json:"credential"`
	Name       string          `json:"name"`
	Org        string          `json:"org"`
	Password   string          `json:"password"`
	EnrolCode  string          `json:"enrol_code"`
	EmailCode  string          `json:"email_code"`
}

func readPasskeyBody(w http.ResponseWriter, r *http.Request) (*passkeyBody, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, passkeyBodyMax+1))
	if err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return nil, false
	}
	if len(raw) > passkeyBodyMax {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "Jawaban passkey terlalu besar.")
		return nil, false
	}
	var b passkeyBody
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &b); err != nil {
			writeError(w, 400, "bad_json", err.Error())
			return nil, false
		}
	}
	return &b, true
}

// passkeyError answers the refusals of the passkey routes; invalid is the status of a passkey that does not verify
// (401 at sign-in, 422 when adding one). Others go to the sign-in and two-factor answers.
func passkeyError(w http.ResponseWriter, err error, invalid int) {
	switch {
	case errors.Is(err, auth.ErrPasskeysOff):
		writeError(w, 403, "passkeys_off", err.Error())
	case errors.Is(err, auth.ErrPasskeysUnavailable):
		writeError(w, 409, "passkeys_unavailable", err.Error())
	case errors.Is(err, auth.ErrPasskeyOrigin):
		writeError(w, 403, "passkey_origin", err.Error())
	case errors.Is(err, auth.ErrPasskeyInvalid):
		writeError(w, invalid, "passkey_invalid", err.Error())
	case errors.Is(err, auth.ErrPasskeyCloned):
		writeError(w, invalid, "passkey_cloned", err.Error())
	case errors.Is(err, auth.ErrPasskeyChallenge):
		writeError(w, 409, "passkey_expired", err.Error())
	case errors.Is(err, auth.ErrPasskeyLimit):
		writeError(w, 409, "passkey_limit", err.Error())
	case errors.Is(err, auth.ErrPasskeyExists):
		writeError(w, 409, "passkey_exists", err.Error())
	case errors.Is(err, auth.ErrPasskeyNotFound):
		writeError(w, 404, "not_found", err.Error())
	case errors.Is(err, auth.ErrNoPasskeys):
		writeError(w, 409, "no_passkeys", err.Error())
	case errors.Is(err, auth.ErrRecentSignInNeeded):
		writeError(w, 403, "recent_sign_in_required", err.Error())
	case errors.Is(err, auth.ErrNoMembership), errors.Is(err, auth.ErrPendingInvalid):
		signInError(w, err)
	default:
		var pd *auth.ErrPasswordDisabled
		var na *auth.ErrIPNotAllowed
		if errors.As(err, &pd) || errors.As(err, &na) {
			signInError(w, err)
			return
		}
		twoFactorError(w, err)
	}
}

// POST /auth/passkey/sign-in/options: a sign-in without a password begins (contract 0127 §4).
func (s *Server) passkeySignInOptions(w http.ResponseWriter, r *http.Request) {
	o, err := s.Auth.BeginPasskeySignIn(r.Context(), r.Header.Get("Origin"))
	if err != nil {
		passkeyError(w, err, 401)
		return
	}
	writeJSON(w, 200, o)
}

// POST /auth/passkey/sign-in {challenge_id, credential, org}: a full session, as POST /auth/login answers.
func (s *Server) passkeySignIn(w http.ResponseWriter, r *http.Request) {
	b, ok := readPasskeyBody(w, r)
	if !ok {
		return
	}
	org := b.Org
	if org == "" {
		// the last organisation of this browser, as a password sign-in prefers it; never the ruang coba (0052 §3)
		if c, err := r.Cookie(orgCookie); err == nil {
			if sb, err := store.IsSandbox(r.Context(), s.DB, c.Value); err == nil && !sb {
				org = c.Value
			}
		}
	}
	res, err := s.Auth.FinishPasskeySignIn(r.Context(), auth.PasskeySignIn{Token: b.Challenge, Answer: b.Credential, Org: org, IP: s.ClientIP(r)})
	if err != nil {
		passkeyError(w, err, 401)
		return
	}
	writeSignIn(w, r, s.Auth, res, nil)
}

// POST /auth/two-factor/passkey/options: the second step of a pending sign-in, with a passkey (contract 0127 §3).
func (s *Server) passkeySecondStepOptions(w http.ResponseWriter, r *http.Request) {
	p, err := s.Auth.PendingFromRequest(r)
	if err != nil {
		fail(w, err)
		return
	}
	if p == nil {
		writeError(w, 401, "two_factor_expired", auth.ErrPendingInvalid.Error())
		return
	}
	o, err := s.Auth.BeginPasskeySecondStep(r.Context(), p, r.Header.Get("Origin"))
	if err != nil {
		passkeyError(w, err, 401)
		return
	}
	writeJSON(w, 200, o)
}

// POST /auth/two-factor/passkey {challenge_id, credential}: the pending session becomes a full one.
func (s *Server) passkeySecondStep(w http.ResponseWriter, r *http.Request) {
	b, ok := readPasskeyBody(w, r)
	if !ok {
		return
	}
	p, err := s.Auth.PendingFromRequest(r)
	if err != nil {
		fail(w, err)
		return
	}
	if p == nil {
		writeError(w, 401, "two_factor_expired", auth.ErrPendingInvalid.Error())
		return
	}
	res, err := s.Auth.VerifyPasskeySecondStep(r.Context(), p, b.Challenge, b.Credential, s.ClientIP(r))
	if err != nil {
		passkeyError(w, err, 401)
		return
	}
	writeSignIn(w, r, s.Auth, res, nil)
}

// POST /auth/passkey/register/options {password | enrol_code | email_code}: adding a passkey begins. From a full
// browser session the current password is needed (an account without one: a sign-in in the last 15 minutes); from
// the pending enrolment of a person who must use two-factor, the proof of contract 0100 §5a (202 {step: "email_code"}
// when a code was just mailed).
func (s *Server) passkeyRegisterOptions(w http.ResponseWriter, r *http.Request) {
	b, ok := readPasskeyBody(w, r)
	if !ok {
		return
	}
	c := s.enrolCaller(w, r)
	if c == nil {
		return
	}
	ctx := r.Context()
	session := ""
	if c.pending != nil {
		if !s.Auth.PasskeysAvailable() { // before any proof is asked or mailed
			passkeyError(w, passkeyGate(s.Auth), 401)
			return
		}
		sent, err := s.Auth.EnrolProof(ctx, c.pending, b.EnrolCode, b.EmailCode, b.Password, s.ClientIP(r))
		if err != nil {
			twoFactorError(w, err)
			return
		}
		if sent != nil {
			writeJSON(w, http.StatusAccepted, map[string]any{"step": "email_code", "to": sent.To})
			return
		}
		session = c.pending.SessionID()
	} else {
		if err := s.Auth.CheckRecentOrPassword(ctx, c.user, b.Password, sessionCookie(r), s.ClientIP(r)); err != nil {
			passkeyError(w, err, 422)
			return
		}
		session = auth.HashToken(sessionCookie(r))
	}
	o, err := s.Auth.BeginPasskeyRegistration(ctx, c.id, session, r.Header.Get("Origin"))
	if err != nil {
		passkeyError(w, err, 422)
		return
	}
	writeJSON(w, 200, o)
}

// passkeyState is what Keamanan needs to offer passkeys: on (auth.passkeys), available (an issuer with a host name) and
// the relying party id, so the page can tell when it is opened on another host (an IP address, another name).
func (s *Server) passkeyState() map[string]any {
	out := map[string]any{"on": s.Auth.PasskeysOn(), "available": s.Auth.PasskeysAvailable()}
	if rp, err := s.Auth.PasskeyRPID(); err == nil {
		out["rp_id"] = rp
	}
	return out
}

// passkeyGate is the reason passkeys cannot be used here.
func passkeyGate(a *auth.Service) error {
	if !a.PasskeysOn() {
		return auth.ErrPasskeysOff
	}
	return auth.ErrPasskeysUnavailable
}

// POST /auth/passkey/register {challenge_id, credential, name}: the passkey is stored. From the pending enrolment the
// session becomes full ({user, passkey}); from a full session the answer is {passkey}, and the session counts as having
// passed a second step from now on (contract 0100 §4).
func (s *Server) passkeyRegister(w http.ResponseWriter, r *http.Request) {
	b, ok := readPasskeyBody(w, r)
	if !ok {
		return
	}
	c := s.enrolCaller(w, r)
	if c == nil {
		return
	}
	ctx := r.Context()
	if c.pending != nil {
		res, info, err := s.Auth.ConfirmPendingPasskey(ctx, c.pending, b.Challenge, b.Credential, b.Name, s.ClientIP(r))
		if err != nil {
			passkeyError(w, err, 422)
			return
		}
		writeSignIn(w, r, s.Auth, res, map[string]any{"passkey": info})
		return
	}
	info, err := s.Auth.FinishPasskeyRegistration(ctx, c.id, auth.HashToken(sessionCookie(r)), b.Challenge, b.Credential, b.Name, s.ClientIP(r))
	if err != nil {
		passkeyError(w, err, 422)
		return
	}
	if err := s.Auth.MarkSessionTwoFactor(ctx, sessionCookie(r)); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"passkey": info})
}

// GET /api/v1/me/passkeys: the caller's passkeys.
func (s *Server) listMyPasskeys(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	list, err := s.Auth.ListPasskeys(r.Context(), c.p.User.ID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"available": s.Auth.PasskeysAvailable(), "max": auth.MaxPasskeys, "passkeys": list})
}

// DELETE /api/v1/me/passkeys/{id} {password}: removes one, and ends the sessions it opened. 403 two_factor_required
// when it is the last second factor of a person who must use one.
func (s *Server) deleteMyPasskey(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	b, ok := readPasskeyBody(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if err := s.Auth.CheckRecentOrPassword(ctx, c.p.User, b.Password, sessionCookie(r), s.ClientIP(r)); err != nil {
		passkeyError(w, err, 422)
		return
	}
	if err := s.Auth.RemovePasskey(ctx, c.p.User, r.PathValue("id"), s.ClientIP(r)); err != nil {
		passkeyError(w, err, 422)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
