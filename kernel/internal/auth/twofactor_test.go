package auth

import (
	"context"
	"encoding/base32"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1, the last six digits of each eight-digit vector.
func TestTOTPCodeRFC6238(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, c := range []struct {
		unix int64
		want string
	}{{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"}, {1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"}} {
		if got := TOTPCode(secret, TOTPStep(time.Unix(c.unix, 0))); got != c.want {
			t.Errorf("T=%d: %s, want %s", c.unix, got, c.want)
		}
	}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeSealer stands in for the secrets store: it marks what it sealed so a test can see a secret never sits raw.
type fakeSealer struct{ on bool }

func (f *fakeSealer) CanSeal() bool { return f.on }
func (f *fakeSealer) SealKernel(_ context.Context, aad string, plain []byte) ([]byte, []byte, string, error) {
	out := append([]byte("sealed:"+aad+":"), plain...)
	return out, []byte("n"), "dek1", nil
}
func (f *fakeSealer) OpenKernel(_ context.Context, keyID string, ct, nonce []byte, aad string) ([]byte, error) {
	p := []byte("sealed:" + aad + ":")
	if keyID != "dek1" || len(ct) < len(p) || string(ct[:len(p)]) != string(p) {
		return nil, errors.New("does not open")
	}
	return ct[len(p):], nil
}

// tfEnv: pt_alpha has own@x.id (owner), kasir@x.id (cashier) and fin@x.id (finance), all "rahasia-123"; a@x.id
// (orgEnv) is owner of pt_alpha and sales_rep of pt_beta. The clock is fixed and moves only when the test says so.
func tfEnv(t *testing.T, mode string, roles ...string) (context.Context, *Service, *clock, map[string]int64) {
	t.Helper()
	ctx, s, a := orgEnv(t)
	// fast hashes here; restored after, since the PIN concurrency tests depend on the real cost's timing
	cost := BcryptCost
	BcryptCost = 4
	t.Cleanup(func() { BcryptCost = cost })
	ids := map[string]int64{"a@x.id": a}
	for _, u := range []struct{ email, role string }{{"own@x.id", "owner"}, {"kasir@x.id", "cashier"}, {"fin@x.id", "finance"}} {
		id, err := EnsureUser(ctx, s.DB, u.email, u.email, "rahasia-123", "pt_alpha", u.role, "")
		if err != nil {
			t.Fatal(err)
		}
		ids[u.email] = id
	}
	c := &clock{t: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
	s.Now = c.now
	s.Issuer = "https://kopi.example"
	s.DefaultOrg = "pt_alpha"
	s.TwoFactor = func() any { return mode }
	s.TwoFactorRoles = func() []string { return roles }
	s.Sealer = &fakeSealer{on: true}
	return ctx, s, c, ids
}

// enrol turns two-factor on for the account and returns its secret and recovery codes; the clock then moves one
// step, so the confirming code is not the next one asked for.
func enrol(t *testing.T, s *Service, c *clock, uid int64, email string) ([]byte, []string) {
	t.Helper()
	e, err := s.BeginEnrol(t.Context(), uid, email)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(e.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(e.URI, "otpauth://totp/Rangka:") || !strings.Contains(e.URI, "secret="+e.Secret) || !strings.HasPrefix(e.QR, "data:image/png;base64,") {
		t.Fatalf("enrolment %+v", e)
	}
	codes, err := s.ConfirmEnrol(t.Context(), uid, email, TOTPCode(secret, TOTPStep(c.now())), "")
	if err != nil {
		t.Fatal(err)
	}
	c.add(TOTPPeriod * time.Second)
	return secret, codes
}

// pendingSignIn signs email in with the password and returns the pending session it must answer.
func pendingSignIn(t *testing.T, s *Service, email, ip string) *Pending {
	t.Helper()
	res, err := s.SignIn(t.Context(), SignIn{Email: email, Password: "rahasia-123", Org: "pt_alpha", IP: ip})
	if err != nil || res.Step != StepTwoFactor || res.User != nil {
		t.Fatalf("sign-in of %s: %+v %v", email, res, err)
	}
	p, err := s.PendingSession(t.Context(), res.Token)
	if err != nil || p == nil {
		t.Fatalf("pending session: %v", err)
	}
	return p
}

func resolveCookie(s *Service, tok string) (*Principal, error) {
	req := httptest.NewRequest("GET", "/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	return s.Resolve(req)
}

func TestTOTPDriftWindow(t *testing.T) {
	_, s, c, ids := tfEnv(t, TwoFactorOptional)
	secret, _ := enrol(t, s, c, ids["own@x.id"], "own@x.id")
	now := TOTPStep(c.now())
	for _, d := range []int64{-1, 0, 1} {
		p := pendingSignIn(t, s, "own@x.id", "")
		c.add(2 * TOTPPeriod * time.Second) // each try a fresh step, so no code is a replay
		now += 2
		if _, err := s.VerifySecondStep(t.Context(), p, TOTPCode(secret, now+d), ""); err != nil {
			t.Fatalf("drift %+d steps: %v", d, err)
		}
	}
	for _, d := range []int64{-2, 2} {
		c.add(4 * TOTPPeriod * time.Second)
		now += 4
		p := pendingSignIn(t, s, "own@x.id", "")
		if _, err := s.VerifySecondStep(t.Context(), p, TOTPCode(secret, now+d), ""); !errors.Is(err, ErrTwoFactorInvalid) {
			t.Fatalf("drift %+d steps accepted: %v", d, err)
		}
	}
}

func TestTOTPReplayRefused(t *testing.T) {
	_, s, c, ids := tfEnv(t, TwoFactorOptional)
	secret, _ := enrol(t, s, c, ids["own@x.id"], "own@x.id")
	code := TOTPCode(secret, TOTPStep(c.now()))
	res, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), code, "")
	if err != nil || res.User == nil || res.User.Email != "own@x.id" {
		t.Fatalf("first use: %+v %v", res, err)
	}
	// the same code again, still inside its window
	if _, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), code, ""); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Fatalf("replayed code: %v", err)
	}
	// the previous step's code is inside the drift window but older than the accepted one
	if _, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), TOTPCode(secret, TOTPStep(c.now())-1), ""); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Fatalf("older step after a newer one: %v", err)
	}
	// two requests racing with one fresh code: exactly one wins
	c.add(TOTPPeriod * time.Second)
	fresh := TOTPCode(secret, TOTPStep(c.now()))
	p1, p2 := pendingSignIn(t, s, "own@x.id", ""), pendingSignIn(t, s, "own@x.id", "")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, p := range []*Pending{p1, p2} {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = s.VerifySecondStep(t.Context(), p, fresh, "") }()
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("racing uses of one code: %v / %v", errs[0], errs[1])
	}
	// the confirming code of an enrolment does not sign in either
	_, s2, c2, ids2 := tfEnv(t, TwoFactorOptional)
	e, _ := s2.BeginEnrol(t.Context(), ids2["fin@x.id"], "fin@x.id")
	sec, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(e.Secret)
	first := TOTPCode(sec, TOTPStep(c2.now()))
	if _, err := s2.ConfirmEnrol(t.Context(), ids2["fin@x.id"], "fin@x.id", first, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.VerifySecondStep(t.Context(), pendingSignIn(t, s2, "fin@x.id", ""), first, ""); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Fatalf("the enrolment's code signed in: %v", err)
	}
}

func TestRecoveryCodesWorkOnce(t *testing.T) {
	_, s, c, ids := tfEnv(t, TwoFactorOptional)
	_, codes := enrol(t, s, c, ids["own@x.id"], "own@x.id")
	if len(codes) != RecoveryCodes {
		t.Fatalf("%d recovery codes", len(codes))
	}
	seen := map[string]bool{}
	for _, cd := range codes {
		if len(cd) != 19 || strings.Count(cd, "-") != 3 || seen[cd] || strings.ContainsAny(cd, "01ilo") {
			t.Fatalf("recovery code %q", cd)
		}
		seen[cd] = true
	}
	// stored hashed only
	res, err := s.DB.Query(t.Context(), "select code_hash from rk_two_factor_recovery where user_id = $1", ids["own@x.id"])
	if err != nil || len(res.Rows) != RecoveryCodes {
		t.Fatalf("rows %v %v", res, err)
	}
	for _, r := range res.Rows {
		if seen[r[0].(string)] || len(r[0].(string)) != 64 {
			t.Fatalf("a recovery code is stored as %q", r[0])
		}
	}
	// typed upper case with spaces instead of dashes still works, once
	typed := strings.ToUpper(strings.ReplaceAll(codes[3], "-", " "))
	out, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), typed, "")
	if err != nil || out.RecoveryLeft != RecoveryCodes-1 {
		t.Fatalf("recovery sign-in: %+v %v", out, err)
	}
	if _, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), codes[3], ""); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Fatalf("a used recovery code worked again: %v", err)
	}
	// new codes void the old ones
	c.add(TOTPPeriod * time.Second)
	u, _ := LoadUser(t.Context(), s.DB, ids["own@x.id"], "pt_alpha")
	secret, _, _, _ := s.loadSecret(t.Context(), u.ID, false)
	fresh, err := s.RenewRecoveryCodes(t.Context(), u, TOTPCode(secret, TOTPStep(c.now())), "")
	if err != nil || len(fresh) != RecoveryCodes {
		t.Fatalf("renew: %v", err)
	}
	if _, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), codes[0], ""); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Fatalf("an old code works after renewal: %v", err)
	}
	if _, err := s.VerifySecondStep(t.Context(), pendingSignIn(t, s, "own@x.id", ""), fresh[0], ""); err != nil {
		t.Fatalf("a new code: %v", err)
	}
}

func TestTOTPSecretSealedAtRest(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOptional)
	uid := ids["own@x.id"]
	secret, _ := enrol(t, s, c, uid, "own@x.id")
	res, _ := s.DB.Query(ctx, "select secret, key_id from rk_two_factor where user_id = $1", uid)
	if res.Rows[0][1] != "dek1" || !strings.HasPrefix(string(res.Rows[0][0].([]byte)), "sealed:rk_two_factor|") {
		t.Fatalf("stored %q under %q", res.Rows[0][0], res.Rows[0][1])
	}
	// a kernel without a KEK keeps it unsealed, and seals it at its next use once a KEK is there
	s.Sealer = &fakeSealer{on: false}
	kid := ids["kasir@x.id"]
	sec2, _ := enrol(t, s, c, kid, "kasir@x.id")
	res, _ = s.DB.Query(ctx, "select secret, key_id from rk_two_factor where user_id = $1", kid)
	if res.Rows[0][1] != "" || string(res.Rows[0][0].([]byte)) != string(sec2) {
		t.Fatalf("unsealed: %q %q", res.Rows[0][0], res.Rows[0][1])
	}
	s.Sealer = &fakeSealer{on: true}
	if _, err := s.VerifySecondStep(ctx, pendingSignIn(t, s, "kasir@x.id", ""), TOTPCode(sec2, TOTPStep(c.now())), ""); err != nil {
		t.Fatal(err)
	}
	res, _ = s.DB.Query(ctx, "select key_id from rk_two_factor where user_id = $1", kid)
	if res.Rows[0][0] != "dek1" {
		t.Fatal("not sealed at its next use")
	}
	if _, err := s.VerifySecondStep(ctx, pendingSignIn(t, s, "own@x.id", ""), TOTPCode(secret, TOTPStep(c.now())), ""); err != nil {
		t.Fatal(err)
	}
}

// A pending session opens nothing but its second step.
func TestPendingSessionIsNoSession(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOptional)
	enrol(t, s, c, ids["a@x.id"], "a@x.id")
	res, err := s.SignIn(ctx, SignIn{Email: "a@x.id", Password: "rahasia-123", Org: "pt_alpha"})
	if err != nil || res.Step != StepTwoFactor {
		t.Fatalf("%+v %v", res, err)
	}
	var ns *ErrNeedsSecondStep
	if p, err := resolveCookie(s, res.Token); p != nil || !errors.As(err, &ns) || ns.Step != StepTwoFactor || !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("Resolve accepted a pending session, or gave no step: %+v %v", p, err)
	}
	req := httptest.NewRequest("GET", "/oauth/authorize", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: res.Token})
	if p, _ := s.sessionPrincipal(req); p != nil {
		t.Fatal("the OAuth session check accepted a pending session")
	}
	if _, err := s.SwitchOrg(ctx, res.Token, "pt_beta"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("SwitchOrg with a pending session: %v", err)
	}
	if ok, _ := s.RecentSignIn(ctx, res.Token); ok {
		t.Fatal("a pending session counts as a recent sign-in")
	}
	r, _ := s.DB.Query(ctx, "select signed_in_at is null, expires_at from rk_sessions s join rk_users u on u.id = s.user_id where s.id = $1", HashToken(res.Token))
	if !r.Rows[0][0].(bool) || !r.Rows[0][1].(time.Time).Equal(c.now().Add(PendingTTL)) {
		t.Fatalf("pending session marks the first sign-in or lasts %v", r.Rows[0][1])
	}
	// it expires
	c.add(PendingTTL + time.Second)
	if p, _ := s.PendingSession(ctx, res.Token); p != nil {
		t.Fatal("a pending session outlived PendingTTL")
	}
}

// The 5th wrong code ends the pending session; a right one makes a new token, not the pending one.
func TestPendingSessionTriesAndNewToken(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOptional)
	secret, _ := enrol(t, s, c, ids["own@x.id"], "own@x.id")
	p := pendingSignIn(t, s, "own@x.id", "10.0.0.9")
	for i := 1; i <= pendingMaxTries; i++ {
		c.add(2 * time.Minute) // past the pair's delays
		_, err := s.VerifySecondStep(ctx, p, "000000", "10.0.0.9")
		if i < pendingMaxTries && !errors.Is(err, ErrTwoFactorInvalid) || i == pendingMaxTries && !errors.Is(err, ErrPendingInvalid) {
			t.Fatalf("wrong code %d: %v", i, err)
		}
	}
	if r, _ := s.DB.Query(ctx, "select 1 from rk_sessions where id = $1", p.id); len(r.Rows) != 0 {
		t.Fatal("the pending session survived 5 wrong codes")
	}
	// the wrong codes count on the throttle: the pair locked at its 5th failure
	c.add(TOTPPeriod * time.Second)
	if _, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", IP: "10.0.0.9"}); err == nil {
		t.Fatal("wrong codes did not count on the throttle")
	}
	c.add(lockBase + time.Second)
	res, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", IP: "10.0.0.9"})
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := s.PendingSession(ctx, res.Token)
	out, err := s.VerifySecondStep(ctx, p2, TOTPCode(secret, TOTPStep(c.now())), "10.0.0.9")
	if err != nil || out.Token == res.Token || out.User == nil {
		t.Fatalf("promotion: %+v %v", out, err)
	}
	if pr, err := resolveCookie(s, out.Token); err != nil || pr == nil || pr.User.Email != "own@x.id" {
		t.Fatalf("full session: %+v %v", pr, err)
	}
	if pr, _ := resolveCookie(s, res.Token); pr != nil {
		t.Fatal("the pending token became the full session")
	}
	r, _ := s.DB.Query(ctx, "select two_factor from rk_sessions where id = $1", HashToken(out.Token))
	if !r.Rows[0][0].(bool) {
		t.Fatal("the session does not record its second step")
	}
}

// Which roles must use it, by auth.two_factor and auth.two_factor_roles (contract 0100 §1).
func TestTwoFactorPerRole(t *testing.T) {
	cases := []struct {
		mode  string
		roles []string
		want  map[string]string // email → step of a password sign-in by a person who has not enrolled
	}{
		{TwoFactorOff, []string{"finance"}, map[string]string{"own@x.id": "", "kasir@x.id": "", "fin@x.id": ""}},
		{TwoFactorOptional, nil, map[string]string{"own@x.id": "", "kasir@x.id": "", "fin@x.id": ""}},
		{TwoFactorOptional, []string{"finance"}, map[string]string{"own@x.id": "", "kasir@x.id": "", "fin@x.id": StepEnrol}},
		{TwoFactorOwners, nil, map[string]string{"own@x.id": StepEnrol, "kasir@x.id": "", "fin@x.id": ""}},
		{TwoFactorOwners, []string{"finance"}, map[string]string{"own@x.id": StepEnrol, "kasir@x.id": "", "fin@x.id": StepEnrol}},
		{TwoFactorEveryone, nil, map[string]string{"own@x.id": StepEnrol, "kasir@x.id": StepEnrol, "fin@x.id": StepEnrol}},
		{"", nil, map[string]string{"own@x.id": StepEnrol, "kasir@x.id": ""}}, // absent: owners
	}
	for _, cs := range cases {
		t.Run(cs.mode+"/"+strings.Join(cs.roles, ","), func(t *testing.T) {
			_, s, _, _ := tfEnv(t, cs.mode, cs.roles...)
			if cs.mode == "" {
				s.TwoFactor = func() any { return nil }
			}
			for email, want := range cs.want {
				res, err := s.SignIn(t.Context(), SignIn{Email: email, Password: "rahasia-123", Org: "pt_alpha"})
				if err != nil || res.Step != want || (want == "") != (res.User != nil) {
					t.Fatalf("%s: step %q user %v err %v, want step %q", email, res.Step, res.User, err, want)
				}
			}
		})
	}
	// an account must use it when any membership has such a role: a@x.id is owner in pt_alpha, sales_rep in pt_beta
	_, s, _, ids := tfEnv(t, TwoFactorOwners)
	if res, err := s.SignIn(t.Context(), SignIn{Email: "a@x.id", Password: "rahasia-123", Org: "pt_beta"}); err != nil || res.Step != StepEnrol {
		t.Fatalf("owner elsewhere signing in to pt_beta: %+v %v", res, err)
	}
	// under off, an enrolled person is not asked
	_, s, c, ids := tfEnv(t, TwoFactorOptional)
	enrol(t, s, c, ids["kasir@x.id"], "kasir@x.id")
	s.TwoFactor = func() any { return TwoFactorOff }
	if res, err := s.SignIn(t.Context(), SignIn{Email: "kasir@x.id", Password: "rahasia-123"}); err != nil || res.Step != "" {
		t.Fatalf("off asked an enrolled person: %+v %v", res, err)
	}
	if _, err := s.BeginEnrol(t.Context(), ids["fin@x.id"], "fin@x.id"); !errors.Is(err, ErrTwoFactorOff) {
		t.Fatalf("enrolment under off: %v", err)
	}
	// a person who must use it cannot turn it off
	s.TwoFactor = func() any { return TwoFactorEveryone }
	u, _ := LoadUser(t.Context(), s.DB, ids["kasir@x.id"], "pt_alpha")
	if err := s.DisableTwoFactor(t.Context(), u, "123456", ""); !errors.Is(err, ErrTwoFactorRequired) {
		t.Fatalf("disable while required: %v", err)
	}
}

// Every path that ends in a password session meets the second step; upstream sign-in does not (contract 0100 §2).
func TestTwoFactorCoversEverySignInPath(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOwners)
	secret, _ := enrol(t, s, c, ids["a@x.id"], "a@x.id")

	// password (Login, and a system session)
	if _, _, err := s.Login(ctx, "a@x.id", "rahasia-123", "pt_alpha"); !errorsAsStep(err, StepTwoFactor) {
		t.Fatalf("password: %v", err)
	}
	if _, _, err := s.LoginAs(ctx, "a@x.id", "rahasia-123", "pt_alpha", true); !errorsAsStep(err, StepTwoFactor) {
		t.Fatalf("system session: %v", err)
	}
	if n := fullSessions(t, s); n != 0 {
		t.Fatalf("%d full sessions before any second step", n)
	}

	// the kernel's OAuth form: no code before the second step, then the code form continues the request
	s.Clients = func() []Client {
		return []Client{{ID: "omilo", Label: "Omilo", RedirectURIs: []string{"https://omilo.example/cb"}, Scopes: []string{"openid"}}}
	}
	w := postAuthorize(s, "a@x.id", "rahasia-123")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `name="otp"`) || strings.Contains(w.Header().Get("Location"), "code=") {
		t.Fatalf("authorize with a password: %d %s", w.Code, w.Header().Get("Location"))
	}
	var pending *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == CookieName {
			pending = ck
		}
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_oauth_codes"); r.Rows[0][0].(int64) != 0 {
		t.Fatal("a code was issued before the second step")
	}
	f := url.Values{"otp": {"000000"}, "response_type": {"code"}, "client_id": {"omilo"}, "redirect_uri": {"https://omilo.example/cb"},
		"scope": {"openid"}, "code_challenge": {"abc"}, "code_challenge_method": {"S256"}}
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/oauth/authorize", strings.NewReader(f.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(pending)
		w := httptest.NewRecorder()
		s.Authorize(w, r)
		return w
	}
	if w := post(); w.Code != 401 || !strings.Contains(w.Body.String(), `name="otp"`) {
		t.Fatalf("wrong otp: %d", w.Code)
	}
	f.Set("otp", TOTPCode(secret, TOTPStep(c.now())))
	if w := post(); w.Code != http.StatusFound || !strings.Contains(w.Header().Get("Location"), "code=") {
		t.Fatalf("right otp: %d %s", w.Code, w.Body)
	}

	// switching into an organisation where the role must use it needs a session that passed the second step
	_, s2, _, _ := tfEnv(t, TwoFactorOptional, "sales_rep")
	tok, _, err := s2.Login(ctx, "a@x.id", "rahasia-123", "pt_alpha")
	if err == nil {
		t.Fatal("a@x.id is sales_rep in pt_beta, which two_factor_roles names: the sign-in must ask")
	}
	s2.TwoFactorRoles = func() []string { return nil }
	tok, _, err = s2.Login(ctx, "a@x.id", "rahasia-123", "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	s2.TwoFactorRoles = func() []string { return []string{"sales_rep"} } // the setting changes while the session lives
	if _, err := s2.SwitchOrg(ctx, tok, "pt_beta"); !errors.Is(err, ErrSwitchNeedsTwoFactor) {
		t.Fatalf("switch without the second step: %v", err)
	}

	// upstream sign-in: the identity provider owns the second factor
	e := newUpEnv(t, testSecret, newRSAKey(t, "rsa-1"))
	e.s.TwoFactor = func() any { return TwoFactorEveryone }
	e.member("dewi@kopi.id", "sub-dewi")
	if w := e.signIn("sub-dewi", "dewi@kopi.id", true, nil); w.Code != 302 || w.Header().Get("Location") != "/app/#/r/sales_order" {
		t.Fatalf("upstream under everyone: %d %s", w.Code, w.Body)
	}
}

func errorsAsStep(err error, step string) bool {
	var ss *ErrSecondStep
	return errors.As(err, &ss) && ss.Step == step && ss.Token != ""
}

func fullSessions(t *testing.T, s *Service) int {
	t.Helper()
	res, err := s.DB.Query(t.Context(), "select count(*) from rk_sessions where stage = ''")
	if err != nil {
		t.Fatal(err)
	}
	return int(res.Rows[0][0].(int64))
}

// A sign-in link cannot be a way around the second step: for a person who must use it, it opens enrolment.
func TestSigninLinkCannotBypassTwoFactor(t *testing.T) {
	ctx, s, c, _ := tfEnv(t, TwoFactorOptional, "finance")
	uid, _, err := UpsertMember(ctx, s.DB, "baru@x.id", "Baru", "pt_alpha", "finance", nil)
	if err != nil {
		t.Fatal(err)
	}
	link, err := s.CreateSigninLink(ctx, s.DB, uid, "pt_alpha", "a@x.id")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.UseSigninLink(ctx, link, "kopi-pagi-panjang", "")
	if err != nil || res.Step != StepEnrol || res.User != nil {
		t.Fatalf("link of a finance member: %+v %v", res, err)
	}
	if p, _ := resolveCookie(s, res.Token); p != nil {
		t.Fatal("the link opened a full session")
	}
	// the pending session can only enrol: confirming makes it full
	p, _ := s.PendingSession(ctx, res.Token)
	e, err := s.BeginEnrol(ctx, p.UserID, "baru@x.id")
	if err != nil {
		t.Fatal(err)
	}
	sec, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(e.Secret)
	if _, _, err := s.ConfirmPendingEnrol(ctx, p, "000000", ""); !errors.Is(err, ErrTwoFactorInvalid) {
		t.Fatalf("wrong first code: %v", err)
	}
	out, codes, err := s.ConfirmPendingEnrol(ctx, p, TOTPCode(sec, TOTPStep(c.now())), "")
	if err != nil || len(codes) != RecoveryCodes || out.User == nil {
		t.Fatalf("confirm: %+v %v", out, err)
	}
	if pr, _ := resolveCookie(s, out.Token); pr == nil || pr.User.Email != "baru@x.id" {
		t.Fatal("not signed in after enrolment")
	}
	// a pending two_factor session cannot be turned into a full one by the enrolment routes
	c.add(TOTPPeriod * time.Second)
	again, err := s.SignIn(ctx, SignIn{Email: "baru@x.id", Password: "kopi-pagi-panjang"})
	if err != nil || again.Step != StepTwoFactor {
		t.Fatalf("second sign-in: %+v %v", again, err)
	}
	pend, _ := s.PendingSession(ctx, again.Token)
	if _, _, err := s.ConfirmPendingEnrol(ctx, pend, TOTPCode(sec, TOTPStep(c.now())), ""); !errors.Is(err, ErrPendingInvalid) {
		t.Fatalf("enrol route with a two_factor pending session: %v", err)
	}
}

// An owner's reset removes the secret and the codes and ends the person's sessions.
func TestResetTwoFactor(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOwners)
	secret, _ := enrol(t, s, c, ids["own@x.id"], "own@x.id")
	out, err := s.VerifySecondStep(ctx, pendingSignIn(t, s, "own@x.id", ""), TOTPCode(secret, TOTPStep(c.now())), "")
	if err != nil {
		t.Fatal(err)
	}
	var told []Notice
	s.Notify = func(_ context.Context, n Notice) { told = append(told, n) }
	had, err := ResetTwoFactor(ctx, s.DB, ids["own@x.id"])
	if err != nil || !had {
		t.Fatal(had, err)
	}
	s.NoticeTwoFactorReset(ctx, ids["own@x.id"], "Andi")
	if pr, _ := resolveCookie(s, out.Token); pr != nil {
		t.Fatal("the person's session survived the reset")
	}
	if on, _ := TwoFactorEnabled(ctx, s.DB, ids["own@x.id"]); on {
		t.Fatal("still enabled")
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_two_factor_recovery where user_id = $1", ids["own@x.id"]); r.Rows[0][0].(int64) != 0 {
		t.Fatal("recovery codes survived")
	}
	if len(told) != 1 || told[0].Kind != "kernel.auth.two_factor_reset" || !strings.Contains(told[0].Text, "Andi") {
		t.Fatalf("notice %+v", told)
	}
	// they must enrol again
	if res, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"}); err != nil || res.Step != StepEnrol {
		t.Fatalf("after reset: %+v %v", res, err)
	}
}
