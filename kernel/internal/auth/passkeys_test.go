package auth

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth/passkeytest"
)

const pkOrigin = "https://kopi.example"

// pkEnv is tfEnv with passkeys on (issuer https://kopi.example, relying party id kopi.example).
func pkEnv(t *testing.T, mode string, roles ...string) (context.Context, *Service, *clock, map[string]int64) {
	t.Helper()
	ctx, s, c, ids := tfEnv(t, mode, roles...)
	s.Passkeys = func() bool { return true }
	s.Log = t.Logf // the library's reason for a refusal
	return ctx, s, c, ids
}

// addPasskey registers a passkey of authenticator a on the account for the session sessionID and returns it.
func addPasskey(t *testing.T, s *Service, uid int64, sessionID string, a *passkeytest.Authenticator, name string) *PasskeyInfo {
	t.Helper()
	o, err := s.BeginPasskeyRegistration(t.Context(), uid, sessionID, a.Origin)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := a.Create(optionsJSON(t, o))
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.FinishPasskeyRegistration(t.Context(), uid, sessionID, o.Challenge, answer, name, "10.0.0.9")
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func optionsJSON(t *testing.T, o *PasskeyOptions) []byte {
	t.Helper()
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// passkeySignIn signs in with authenticator a (discoverable, no account named).
func passkeySignIn(t *testing.T, s *Service, a *passkeytest.Authenticator, org string) (*SignInResult, error) {
	t.Helper()
	o, err := s.BeginPasskeySignIn(t.Context(), a.Origin)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := a.Get(optionsJSON(t, o))
	if err != nil {
		t.Fatal(err)
	}
	return s.FinishPasskeySignIn(t.Context(), PasskeySignIn{Token: o.Challenge, Answer: answer, Org: org, IP: "10.0.0.9"})
}

// Registration ("none" attestation, user verified, discoverable) and a sign-in without a password that opens a full
// session counting as two-factor; several passkeys per account; listing; the record round-trips through jsonb.
func TestPasskeyRegisterAndSignIn(t *testing.T) {
	ctx, s, _, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["kasir@x.id"]
	phone := passkeytest.New(pkOrigin)
	info := addPasskey(t, s, uid, "sess-1", phone, "  HP\x07 kasir  ")
	if info.Name != "HP kasir" || info.ID == "" {
		t.Fatalf("stored %+v", info)
	}
	// the stored record is the verified one: "none" attestation, user verified, the handle is random, not the email
	r, _ := s.DB.Query(ctx, "select credential->>'attestationFormat', (credential->'flags'->>'userVerified')::boolean, sign_count from rk_passkeys where id = $1", info.ID)
	if r.Rows[0][0] != "none" || r.Rows[0][1] != true || r.Rows[0][2].(int64) != 0 {
		t.Fatalf("record %v", r.Rows[0])
	}
	h, _ := s.DB.Query(ctx, "select length(passkey_handle) from rk_users where id = $1", uid)
	if toInt64(h.Rows[0][0]) != 32 || strings.Contains(string(phone.Creds[0].Handle), "kasir") {
		t.Fatalf("user handle %v", h.Rows[0][0])
	}
	if n := countRows(t, s, "select count(*) from rk_audit where kind = 'auth.passkey_added'"); n != 1 {
		t.Errorf("auth.passkey_added audits %d", n)
	}

	res, err := passkeySignIn(t, s, phone, "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	if res.User == nil || res.User.ID != uid || res.User.Org != "pt_alpha" || res.Step != "" {
		t.Fatalf("sign-in %+v", res)
	}
	m, _ := s.DB.Query(ctx, "select method, two_factor, passkey_id from rk_sessions where id = $1", HashToken(res.Token))
	if m.Rows[0][0] != SessionPasskey || m.Rows[0][1] != true || m.Rows[0][2] != info.ID {
		t.Fatalf("session %v", m.Rows[0])
	}
	if p, err := resolveCookie(s, res.Token); err != nil || p == nil || p.User.ID != uid || !p.Human() {
		t.Fatalf("resolve %+v %v", p, err)
	}
	if c, _ := s.DB.Query(ctx, "select sign_count, last_used_at is not null from rk_passkeys where id = $1", info.ID); c.Rows[0][0].(int64) != 1 || c.Rows[0][1] != true {
		t.Fatalf("counter after use %v", c.Rows[0])
	}

	// a second passkey on a laptop; the phone's passkey is excluded, so the phone cannot register itself twice
	laptop := passkeytest.New(pkOrigin)
	addPasskey(t, s, uid, "sess-1", laptop, "Laptop")
	o, err := s.BeginPasskeyRegistration(ctx, uid, "sess-1", pkOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := phone.Create(optionsJSON(t, o)); err == nil {
		t.Error("the options do not exclude the passkeys the account has")
	}
	list, err := s.ListPasskeys(ctx, uid)
	// the clock is frozen, so both have one created_at and the list's tie-break (the random id) decides the order
	byName := map[string]PasskeyInfo{}
	for _, p := range list {
		byName[p.Name] = p
	}
	if err != nil || len(list) != 2 || byName["HP kasir"].LastUsedAt == nil || byName["Laptop"].ID == "" || byName["Laptop"].LastUsedAt != nil {
		t.Fatalf("list %+v %v", list, err)
	}
	if res, err := passkeySignIn(t, s, laptop, ""); err != nil || res.User.ID != uid {
		t.Fatalf("laptop sign-in %+v %v", res, err)
	}
}

func countRows(t *testing.T, s *Service, q string, args ...any) int64 {
	t.Helper()
	r, err := s.DB.Query(t.Context(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	return toInt64(r.Rows[0][0])
}

// The origin and relying party id are checked, at the start (the request's Origin) and in the signed answer.
func TestPasskeyOriginAndRPID(t *testing.T) {
	ctx, s, _, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["kasir@x.id"]
	if _, err := s.BeginPasskeySignIn(ctx, "https://evil.example"); !errors.Is(err, ErrPasskeyOrigin) {
		t.Errorf("a ceremony begun from another origin: %v", err)
	}
	if _, err := s.BeginPasskeyRegistration(ctx, uid, "s", "https://kopi.example.evil.example"); !errors.Is(err, ErrPasskeyOrigin) {
		t.Errorf("registration from another origin: %v", err)
	}
	// RANGKA_PASSKEY_ORIGINS: only on the relying party's host or below it
	s.PasskeyOrigins = []string{"https://app.kopi.example", "https://evil.example"}
	if !s.PasskeyOriginAllowed("https://app.kopi.example") || s.PasskeyOriginAllowed("https://evil.example") || s.PasskeyOriginAllowed("http://kopi.example") {
		t.Error("extra origins")
	}
	phone := passkeytest.New(pkOrigin)
	addPasskey(t, s, uid, "s", phone, "HP")

	// an answer signed for another origin (a phishing page relaying the challenge)
	o, _ := s.BeginPasskeySignIn(ctx, pkOrigin)
	answer, _ := phone.Assert(phone.Creds[0], passkeytest.Challenge(optionsJSON(t, o)), "https://evil.example")
	if _, err := s.FinishPasskeySignIn(ctx, PasskeySignIn{Token: o.Challenge, Answer: answer, IP: "10.0.0.1"}); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("an answer for another origin: %v", err)
	}
	// an assertion made for another relying party id
	c := phone.Creds[0]
	c.RPID = "evil.example"
	o, _ = s.BeginPasskeySignIn(ctx, pkOrigin)
	answer, _ = phone.Assert(c, passkeytest.Challenge(optionsJSON(t, o)), pkOrigin)
	if _, err := s.FinishPasskeySignIn(ctx, PasskeySignIn{Token: o.Challenge, Answer: answer, IP: "10.0.0.1"}); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("an answer for another relying party: %v", err)
	}
	c.RPID = "kopi.example"
	// a signature by another key
	o, _ = s.BeginPasskeySignIn(ctx, pkOrigin)
	answer, _ = phone.Forged(c, passkeytest.Challenge(optionsJSON(t, o)))
	if _, err := s.FinishPasskeySignIn(ctx, PasskeySignIn{Token: o.Challenge, Answer: answer, IP: "10.0.0.1"}); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("a forged signature: %v", err)
	}
	// failures count on the address key alone: nobody guesses a passkey, and no account is locked by them
	if n := countRows(t, s, "select fails from rk_auth_throttle where key = $1", "i:"+AddressKey("10.0.0.1")); n != 3 {
		t.Errorf("address key fails %d", n)
	}
	if n := countRows(t, s, "select count(*) from rk_auth_throttle where key like 'a:%' or key like 'p:%'"); n != 0 {
		t.Errorf("account or pair keys counted: %d", n)
	}
	// the localhost rule: any port of localhost when the issuer is localhost, never another host
	s.Issuer = "http://localhost:8080"
	if !s.PasskeyOriginAllowed("http://localhost:43123") || s.PasskeyOriginAllowed("http://127.0.0.1:43123") {
		t.Error("localhost origins")
	}
	// an issuer that is an IP address cannot be a relying party
	s.Issuer = "http://127.0.0.1:8080"
	if _, err := s.BeginPasskeySignIn(ctx, "http://127.0.0.1:8080"); !errors.Is(err, ErrPasskeysUnavailable) || s.PasskeysAvailable() {
		t.Errorf("IP issuer: %v", err)
	}
}

// User verification is required to register and to sign in without a password; a second step after the password
// accepts a passkey that only proved presence.
func TestPasskeyUserVerification(t *testing.T) {
	ctx, s, _, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["own@x.id"]
	key := passkeytest.New(pkOrigin)
	key.UV = false
	o, _ := s.BeginPasskeyRegistration(ctx, uid, "s", pkOrigin)
	answer, _ := key.Create(optionsJSON(t, o))
	if _, err := s.FinishPasskeyRegistration(ctx, uid, "s", o.Challenge, answer, "Kunci", ""); !errors.Is(err, ErrPasskeyInvalid) {
		t.Fatalf("a registration without user verification: %v", err)
	}
	key = passkeytest.New(pkOrigin)
	addPasskey(t, s, uid, "s", key, "Kunci")
	key.UV = false
	if _, err := passkeySignIn(t, s, key, ""); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("a sign-in without user verification: %v", err)
	}
	// after the password, presence is enough
	p := pendingSignIn(t, s, "own@x.id", "10.0.0.2")
	o, err := s.BeginPasskeySecondStep(ctx, p, pkOrigin)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ = key.Get(optionsJSON(t, o))
	if res, err := s.VerifyPasskeySecondStep(ctx, p, o.Challenge, answer, "10.0.0.2"); err != nil || res.User == nil {
		t.Fatalf("second step without UV: %+v %v", res, err)
	}
}

// The sign counter only moves forward: a copy of the key whose counter is behind is refused as cloned (audited, the
// person told); an authenticator that keeps no counter (0 and 0, synced passkeys) is accepted every time.
func TestPasskeySignCounter(t *testing.T) {
	_, s, _, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["kasir@x.id"]
	var told []Notice
	s.Notify = func(_ context.Context, n Notice) { told = append(told, n) }
	phone := passkeytest.New(pkOrigin)
	addPasskey(t, s, uid, "s", phone, "HP")
	clone := phone.Copy()
	for range 2 {
		if _, err := passkeySignIn(t, s, phone, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := passkeySignIn(t, s, clone, ""); !errors.Is(err, ErrPasskeyCloned) { // its counter says 1, the kernel has 2
		t.Errorf("a cloned authenticator: %v", err)
	}
	if n := countRows(t, s, "select count(*) from rk_audit where kind = 'auth.passkey_cloned'"); n != 1 {
		t.Errorf("auth.passkey_cloned audits %d", n)
	}
	if !slices.ContainsFunc(told, func(n Notice) bool { return n.Kind == "kernel.auth.passkey_cloned" && n.UserID == uid }) {
		t.Errorf("the person was not told: %+v", told)
	}
	if n := countRows(t, s, "select sign_count from rk_passkeys where user_id = $1", uid); n != 2 {
		t.Errorf("the refused answer moved the counter: %d", n)
	}
	synced := passkeytest.New(pkOrigin)
	synced.NoCounter, synced.Synced = true, true
	info := addPasskey(t, s, ids["fin@x.id"], "s", synced, "Pengelola sandi")
	if !info.Synced {
		t.Error("a synced passkey is not marked")
	}
	for range 3 {
		if _, err := passkeySignIn(t, s, synced, ""); err != nil {
			t.Fatalf("a passkey without a counter: %v", err)
		}
	}
}

// A challenge is used once, belongs to its ceremony and session, and lasts PasskeyChallengeTTL.
func TestPasskeyChallengeOnceAndExpiry(t *testing.T) {
	ctx, s, c, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["kasir@x.id"]
	phone := passkeytest.New(pkOrigin)
	addPasskey(t, s, uid, "s", phone, "HP")
	o, _ := s.BeginPasskeySignIn(ctx, pkOrigin)
	answer, _ := phone.Get(optionsJSON(t, o))
	if _, err := s.FinishPasskeySignIn(ctx, PasskeySignIn{Token: o.Challenge, Answer: answer}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishPasskeySignIn(ctx, PasskeySignIn{Token: o.Challenge, Answer: answer}); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("a replayed answer: %v", err)
	}
	o, _ = s.BeginPasskeySignIn(ctx, pkOrigin)
	answer, _ = phone.Get(optionsJSON(t, o))
	c.add(PasskeyChallengeTTL + time.Second)
	if _, err := s.FinishPasskeySignIn(ctx, PasskeySignIn{Token: o.Challenge, Answer: answer}); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("an expired challenge: %v", err)
	}
	// a registration challenge of one session is no good for another
	o, _ = s.BeginPasskeyRegistration(ctx, uid, "sess-a", pkOrigin)
	answer, _ = passkeytest.New(pkOrigin).Create(optionsJSON(t, o))
	if _, err := s.FinishPasskeyRegistration(ctx, uid, "sess-b", o.Challenge, answer, "x", ""); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("another session's challenge: %v", err)
	}
	// nor a sign-in challenge for a registration
	o, _ = s.BeginPasskeySignIn(ctx, pkOrigin)
	if _, err := s.FinishPasskeyRegistration(ctx, uid, "", o.Challenge, answer, "x", ""); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("a sign-in challenge used to register: %v", err)
	}
}

// A passkey is a second factor (contract 0127 §3): a password sign-in of a person with one asks for the second step
// (methods list it), it can be answered with the passkey, and it satisfies "must use two-factor"; the pending
// enrolment can add one instead of TOTP; under auth.passkeys false it counts for nothing.
func TestPasskeyAsSecondFactor(t *testing.T) {
	ctx, s, _, ids := pkEnv(t, TwoFactorOwners)
	uid := ids["own@x.id"]
	// the owner must enrol: a passkey instead of the authenticator app
	res, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", Org: "pt_alpha", IP: "10.0.0.3"})
	if err != nil || res.Step != StepEnrol {
		t.Fatalf("sign-in %+v %v", res, err)
	}
	p, _ := s.PendingSession(ctx, res.Token)
	if sent, err := s.EnrolProof(ctx, p, "", "", "", "10.0.0.3"); err != nil || sent != nil {
		t.Fatalf("proof %v %v", sent, err)
	}
	phone := passkeytest.New(pkOrigin)
	o, err := s.BeginPasskeyRegistration(ctx, uid, p.SessionID(), pkOrigin)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := phone.Create(optionsJSON(t, o))
	full, info, err := s.ConfirmPendingPasskey(ctx, p, o.Challenge, answer, "HP pemilik", "10.0.0.3")
	if err != nil || full.User == nil || info.Name != "HP pemilik" {
		t.Fatalf("enrolment with a passkey: %+v %+v %v", full, info, err)
	}
	if r, _ := s.DB.Query(ctx, "select two_factor, passkey_id from rk_sessions where id = $1", HashToken(full.Token)); r.Rows[0][0] != true || r.Rows[0][1] != info.ID {
		t.Fatalf("enrolled session %v", r.Rows[0])
	}
	st, _ := s.TwoFactorOf(ctx, uid)
	if st.Enabled || !st.Passkey || !st.Required {
		t.Fatalf("status %+v", st)
	}
	// the next password sign-in asks for the second step, with the passkey
	res, err = s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", Org: "pt_alpha", IP: "10.0.0.3"})
	if err != nil || res.Step != StepTwoFactor || !slices.Equal(res.Methods, []string{MethodPasskey}) {
		t.Fatalf("second sign-in %+v %v", res, err)
	}
	p, _ = s.PendingSession(ctx, res.Token)
	// a code cannot answer it (there is no TOTP), five wrong passkeys end it
	if _, err := s.VerifySecondStep(ctx, p, "123456", "10.0.0.3"); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Errorf("a TOTP code without TOTP: %v", err)
	}
	o, _ = s.BeginPasskeySecondStep(ctx, p, pkOrigin)
	answer, _ = phone.Get(optionsJSON(t, o))
	done, err := s.VerifyPasskeySecondStep(ctx, p, o.Challenge, answer, "10.0.0.3")
	if err != nil || done.User == nil || done.Token == res.Token {
		t.Fatalf("second step %+v %v", done, err)
	}
	if n := countRows(t, s, "select count(*) from rk_audit where kind = 'auth.login' and data->>'two_factor' = 'passkey'"); n != 1 {
		t.Errorf("auth.login with the passkey audited %d times", n)
	}
	// a refused passkey counts on the pending session's tries
	res, _ = s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", Org: "pt_alpha", IP: "10.0.0.4"})
	p, _ = s.PendingSession(ctx, res.Token)
	for i := range pendingMaxTries {
		o, _ = s.BeginPasskeySecondStep(ctx, p, pkOrigin)
		answer, _ = phone.Forged(phone.Creds[0], passkeytest.Challenge(optionsJSON(t, o)))
		_, err = s.VerifyPasskeySecondStep(ctx, p, o.Challenge, answer, "10.0.1."+strconv.Itoa(i)) // each from its own address: the pair delay is not what this checks
		if i < pendingMaxTries-1 && !errors.Is(err, ErrPasskeyInvalid) {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	if !errors.Is(err, ErrPendingInvalid) {
		t.Errorf("the 5th refused passkey: %v", err)
	}
	// a held session of a person who has a passkey is held for the second step, with the methods
	tok, err := s.startSession(ctx, &User{ID: uid, Org: "pt_alpha", Email: "own@x.id"}, time.Hour, SessionPassword, false, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var ns *ErrNeedsSecondStep
	if _, err := resolveCookie(s, tok); !errors.As(err, &ns) || ns.Step != StepTwoFactor || !slices.Equal(ns.Methods, []string{MethodPasskey}) {
		t.Errorf("held session %v", err)
	}
	// passkeys off: they count for nothing, the owner must enrol TOTP again
	s.Passkeys = func() bool { return false }
	res, _ = s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", Org: "pt_alpha", IP: "10.0.0.5"})
	if res.Step != StepEnrol {
		t.Errorf("passkeys off: step %q", res.Step)
	}
	if _, err := s.BeginPasskeySignIn(ctx, pkOrigin); !errors.Is(err, ErrPasskeysOff) {
		t.Errorf("passkeys off: %v", err)
	}
}

// Removing: the last second factor of a person who must use two-factor stays; another one goes with the sessions it
// opened; TOTP may be turned off while a passkey remains; the owner's reset takes every passkey.
func TestPasskeyRemoveAndReset(t *testing.T) {
	ctx, s, c, ids := pkEnv(t, TwoFactorOwners)
	uid := ids["own@x.id"]
	u := &User{ID: uid, Email: "own@x.id", Org: "pt_alpha"}
	phone, laptop := passkeytest.New(pkOrigin), passkeytest.New(pkOrigin)
	a := addPasskey(t, s, uid, "s", phone, "HP")
	b := addPasskey(t, s, uid, "s", laptop, "Laptop")
	res, err := passkeySignIn(t, s, phone, "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	other, err := passkeySignIn(t, s, laptop, "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemovePasskey(ctx, u, a.ID, "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if p, _ := resolveCookie(s, res.Token); p != nil {
		t.Error("the session the removed passkey opened still works")
	}
	if p, err := resolveCookie(s, other.Token); err != nil || p == nil {
		t.Errorf("the other passkey's session ended: %v", err)
	}
	if err := s.RemovePasskey(ctx, u, b.ID, ""); !errors.Is(err, ErrTwoFactorRequired) {
		t.Errorf("the last second factor of an owner: %v", err)
	}
	if err := s.RemovePasskey(ctx, u, "nope", ""); !errors.Is(err, ErrPasskeyNotFound) {
		t.Errorf("an unknown passkey: %v", err)
	}
	// TOTP on top; then TOTP may go (the passkey stays), and the passkey may go once TOTP is back
	secret, _ := enrol(t, s, c, uid, "own@x.id")
	if err := s.DisableTwoFactor(ctx, u, TOTPCode(secret, TOTPStep(c.now())), ""); err != nil {
		t.Fatalf("TOTP off while a passkey stays: %v", err)
	}
	if err := s.RemovePasskey(ctx, u, b.ID, ""); !errors.Is(err, ErrTwoFactorRequired) {
		t.Errorf("the last passkey after TOTP went: %v", err)
	}
	// someone who need not use two-factor removes their last one
	k := addPasskey(t, s, ids["kasir@x.id"], "s", passkeytest.New(pkOrigin), "HP")
	if err := s.RemovePasskey(ctx, &User{ID: ids["kasir@x.id"], Email: "kasir@x.id"}, k.ID, ""); err != nil {
		t.Errorf("a cashier's last passkey: %v", err)
	}
	// the reset of contract 0100 §7 takes the passkeys too
	had, err := ResetTwoFactor(ctx, s.DB, uid)
	if err != nil || !had {
		t.Fatalf("reset %v %v", had, err)
	}
	if n := countRows(t, s, "select count(*) from rk_passkeys where user_id = $1", uid); n != 0 {
		t.Errorf("passkeys after a reset: %d", n)
	}
	if _, err := passkeySignIn(t, s, laptop, ""); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("a passkey removed by the reset signs in: %v", err)
	}
}

// The limit per account, and the organisation rules of a passkey sign-in: auth.password does not apply, the IP
// allowlist does.
func TestPasskeyLimitsAndOrgRules(t *testing.T) {
	ctx, s, _, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["kasir@x.id"]
	phone := passkeytest.New(pkOrigin)
	addPasskey(t, s, uid, "s", phone, "HP")
	for i := 1; i < MaxPasskeys; i++ {
		if _, err := s.DB.Query(ctx, "insert into rk_passkeys (id, user_id, name, credential) values ($1, $2, 'x', '{}')", "fake"+string(rune('a'+i)), uid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.BeginPasskeyRegistration(ctx, uid, "s", pkOrigin); !errors.Is(err, ErrPasskeyLimit) {
		t.Errorf("past the limit: %v", err)
	}
	s.DB.Query(ctx, "delete from rk_passkeys where id like 'fake%'")
	// auth.password false leaves passkeys alone (contract 0042 §6)
	s.Password = func() any { return false }
	if _, err := passkeySignIn(t, s, phone, "pt_alpha"); err != nil {
		t.Errorf("auth.password false: %v", err)
	}
	// the cashier role is limited to another network
	if _, err := s.DB.Query(ctx, "insert into rk_ip_allowlist (org_id, role, ranges) values ('pt_alpha', 'cashier', '{192.168.1.0/24}')"); err != nil {
		t.Fatal(err)
	}
	s.ForgetAllowlist("pt_alpha")
	var na *ErrIPNotAllowed
	if _, err := passkeySignIn(t, s, phone, "pt_alpha"); !errors.As(err, &na) {
		t.Errorf("outside the allowlist: %v", err)
	}
}
