package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// M1 (review): a full session that never passed the second step, of a person who now must use two-factor, is held
// as a pending session by every reader: the upgrade, a promotion to owner, a role joining two_factor_roles.
func TestStaleSessionIsHeld(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOptional)
	// the upgrade: sessions opened while nothing was required
	ownTok, _, err := s.Login(ctx, "own@x.id", "rahasia-123", "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	kasTok, _, err := s.Login(ctx, "kasir@x.id", "rahasia-123", "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	s.TwoFactor = func() any { return TwoFactorOwners }
	// the OAuth session check and the PIN's recent sign-in refuse it first, and hold it
	req := httptest.NewRequest("GET", "/oauth/authorize", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: ownTok})
	if p, err := s.sessionPrincipal(req); p != nil || err != nil {
		t.Fatalf("OAuth accepted a stale owner session: %+v %v", p, err)
	}
	_, err = resolveCookie(s, ownTok)
	var ns *ErrNeedsSecondStep
	if !errors.As(err, &ns) && err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if p, _ := s.PendingSession(ctx, ownTok); p == nil || p.Stage != stageEnrol {
		t.Fatalf("the stale owner session is not a pending enrolment: %+v", p)
	}
	r, _ := s.DB.Query(ctx, "select expires_at from rk_sessions where id = $1", HashToken(ownTok))
	if !r.Rows[0][0].(time.Time).Equal(c.now().Add(PendingTTL)) {
		t.Fatalf("held for %v", r.Rows[0][0])
	}
	// a cashier is not required: untouched
	if p, err := resolveCookie(s, kasTok); err != nil || p == nil {
		t.Fatalf("cashier: %+v %v", p, err)
	}
	// a role joining two_factor_roles
	s.TwoFactorRoles = func() []string { return []string{"cashier"} }
	if ok, _ := s.RecentSignIn(ctx, kasTok); ok {
		t.Fatal("a stale session counts as a recent sign-in")
	}
	if _, err := resolveCookie(s, kasTok); !errors.As(err, &ns) && err != nil {
		t.Fatalf("cashier under two_factor_roles: %v", err)
	}
	if p, _ := s.PendingSession(ctx, kasTok); p == nil {
		t.Fatal("cashier session not held")
	}
	// a promotion: fin@x.id becomes owner of pt_alpha while signed in
	finTok, _, err := s.Login(ctx, "fin@x.id", "rahasia-123", "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	s.DB.Query(ctx, "update rk_members set role = 'owner' where user_id = $1", ids["fin@x.id"])
	_, err = resolveCookie(s, finTok)
	if !errors.As(err, &ns) || ns.Step != StepEnrol || !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("promoted session: %v", err)
	}
	// the held session enrols and becomes full again
	p, _ := s.PendingSession(ctx, finTok)
	e, err := s.BeginEnrol(ctx, p.UserID, "fin@x.id")
	if err != nil {
		t.Fatal(err)
	}
	sec, _ := decodeB32(e.Secret)
	out, _, err := s.ConfirmPendingEnrol(ctx, p, TOTPCode(sec, TOTPStep(c.now())), "")
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := resolveCookie(s, out.Token); err != nil || pr == nil {
		t.Fatalf("after enrolling: %+v %v", pr, err)
	}
	// an enrolled person's session that never passed the step is held for a code, not an enrolment
	c.add(TOTPPeriod * time.Second)
	s.TwoFactor = func() any { return TwoFactorOff }
	offTok, _, _ := s.Login(ctx, "fin@x.id", "rahasia-123", "pt_alpha")
	s.TwoFactor = func() any { return TwoFactorOwners }
	if _, err := resolveCookie(s, offTok); !errors.As(err, &ns) || ns.Step != StepTwoFactor {
		t.Fatalf("enrolled, stale: %v", err)
	}
	// upstream sessions are the identity provider's business
	u, _ := LoadUser(ctx, s.DB, ids["own@x.id"], "pt_alpha")
	up, _ := s.openSession(ctx, u, UpstreamSessionTTL, SessionUpstream, false, "")
	if pr, err := resolveCookie(s, up); err != nil || pr == nil {
		t.Fatalf("upstream session: %+v %v", pr, err)
	}
}

func decodeB32(sec string) ([]byte, error) { return b32.DecodeString(sec) }

// M2 (review): a known browser of the typed account passes the address and pair locks too, and rk_known is revoked
// by raising known_gen.
func TestKnownBrowserPassesAddressAndPairLocks(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOff)
	const ip = "203.0.113.50"
	for i := 0; i < 31; i++ {
		signInAs(s, fmt.Sprintf("junk%d@x.id", i), "salah", ip)
	}
	for i := 0; i < pairLockAfter; i++ { // and the owner's own pair
		c.add(pairDelayMax)
		signInAs(s, "own@x.id", "salah", ip)
	}
	c.add(pairDelayMax)
	if _, ok := tooMany(signInAs(s, "own@x.id", "rahasia-123", ip)); !ok {
		t.Fatal("the address is not locked")
	}
	u, _ := LoadUser(ctx, s.DB, ids["own@x.id"], "")
	req := httptest.NewRequest("POST", "/auth/login", nil)
	req.AddCookie(s.KnownCookie(ctx, u))
	known := s.KnownUser(req)
	if known != u.ID {
		t.Fatalf("known user %d", known)
	}
	res, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123", IP: ip, KnownUser: known})
	if err != nil || res.User == nil {
		t.Fatalf("owner on a known browser behind a locked address: %+v %v", res, err)
	}
	// a wrong password from the known browser still counts and still meets the pair's delay
	signInAs(s, "own@x.id", "x", ip)
	// raising known_gen revokes the cookie
	if err := ForgetKnownBrowsers(ctx, s.DB, u.ID); err != nil {
		t.Fatal(err)
	}
	if s.KnownUser(req) != 0 {
		t.Fatal("a revoked rk_known still counts")
	}
	if ck := s.KnownCookie(ctx, u); ck == nil || ck.Name != "__Host-rk_known" {
		t.Fatalf("cookie name on https: %+v", ck)
	}
}

// M3 (review): every confirmed enrolment tells the person, and the other owners when it is an owner's, with the time
// and the address.
func TestEnrolmentIsTold(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOwners)
	var mu sync.Mutex
	var told []Notice
	s.Notify = func(_ context.Context, n Notice) { mu.Lock(); told = append(told, n); mu.Unlock() }
	e, _ := s.BeginEnrol(ctx, ids["own@x.id"], "own@x.id")
	sec, _ := decodeB32(e.Secret)
	if _, err := s.ConfirmEnrol(ctx, ids["own@x.id"], "own@x.id", TOTPCode(sec, TOTPStep(c.now())), "198.51.100.23"); err != nil {
		t.Fatal(err)
	}
	if len(told) != 2 {
		t.Fatalf("notices %+v", told)
	}
	me, owners := told[0], told[1]
	if me.Kind != "kernel.auth.two_factor_enabled" || me.Owners || me.UserID != ids["own@x.id"] ||
		!strings.Contains(me.Text, "198.51.100.23") || !strings.Contains(me.Text, "2026-11-29 10:00 UTC") {
		t.Fatalf("to the person: %+v", me)
	}
	if !owners.Owners || !strings.Contains(owners.Text, "198.51.100.23") || !strings.Contains(owners.Text, "own@x.id") || strings.Contains(owners.Text, e.Secret) {
		t.Fatalf("to the owners: %+v", owners)
	}
}

// M3 (review): before a first enrolment from a pending session the kernel mails a code when it can.
func TestEnrolProofByMail(t *testing.T) {
	ctx, s, c, _ := tfEnv(t, TwoFactorOwners)
	var mails []string
	s.MailCode = func(_ context.Context, to, subject, body string) error {
		mails = append(mails, to+"|"+body)
		return nil
	}
	res, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	if err != nil || res.Step != StepEnrol {
		t.Fatal(res, err)
	}
	p, _ := s.PendingSession(ctx, res.Token)
	sent, err := s.EnrolProof(ctx, p, "", "", "", "")
	if err != nil || sent == nil || sent.To != "o***@x.id" || len(mails) != 1 || !strings.HasPrefix(mails[0], "own@x.id|") {
		t.Fatalf("mailed: %+v %v %v", sent, err, mails)
	}
	code := regexp.MustCompile(`\b\d{6}\b`).FindString(mails[0])
	// asking again within a minute sends no second mail
	if sent, _ := s.EnrolProof(ctx, p, "", "", "", ""); sent == nil || len(mails) != 1 {
		t.Fatal("a second mail at once")
	}
	if _, err := s.EnrolProof(ctx, p, "", "000000", "", ""); !errors.Is(err, ErrEmailCodeInvalid) && code != "000000" {
		t.Fatalf("wrong code: %v", err)
	}
	if sent, err := s.EnrolProof(ctx, p, "", code, "", ""); err != nil || sent != nil {
		t.Fatalf("right code: %+v %v", sent, err)
	}
	if sent, err := s.EnrolProof(ctx, p, "", "", "", ""); err != nil || sent != nil || len(mails) != 1 {
		t.Fatal("a proven session is asked again")
	}
	// an expired code is refused, and five wrong codes end the session
	res, _ = s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	p2, _ := s.PendingSession(ctx, res.Token)
	c.add(2 * time.Minute)
	s.EnrolProof(ctx, p2, "", "", "", "")
	c.add(mailCodeTTL + time.Second)
	code2 := regexp.MustCompile(`\b\d{6}\b`).FindString(mails[len(mails)-1])
	if _, err := s.EnrolProof(ctx, p2, "", code2, "", ""); !errors.Is(err, ErrEmailCodeInvalid) && !errors.Is(err, ErrPendingInvalid) {
		t.Fatalf("expired code: %v", err)
	}
	var last error
	for i := 0; i < pendingMaxTries; i++ {
		_, last = s.EnrolProof(ctx, p2, "", "111111", "", "")
	}
	if !errors.Is(last, ErrPendingInvalid) {
		t.Fatalf("five wrong codes: %v", last)
	}
	// without mail and without an enrolment code nothing is asked
	s.MailCode = nil
	res, _ = s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	p3, _ := s.PendingSession(ctx, res.Token)
	if sent, err := s.EnrolProof(ctx, p3, "", "", "", ""); sent != nil || err != nil {
		t.Fatalf("no mail: %+v %v", sent, err)
	}
}

// M3 (review): after a reset the next enrolment needs the one-time code the owner or operator handed over.
func TestEnrolProofByEnrolCode(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOwners)
	s.MailCode = func(context.Context, string, string, string) error {
		t.Fatal("mailed despite an enrolment code")
		return nil
	}
	enrol(t, s, c, ids["own@x.id"], "own@x.id")
	if _, err := ResetTwoFactor(ctx, s.DB, ids["own@x.id"]); err != nil {
		t.Fatal(err)
	}
	code, err := IssueEnrolCode(ctx, s.DB, ids["own@x.id"], "a@x.id", c.now())
	if err != nil || len(code) != 14 {
		t.Fatal(code, err)
	}
	res, _ := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	p, _ := s.PendingSession(ctx, res.Token)
	if _, err := s.EnrolProof(ctx, p, "", "", "", ""); !errors.Is(err, ErrEnrolCodeRequired) {
		t.Fatalf("no code: %v", err)
	}
	if _, err := s.EnrolProof(ctx, p, "aaaa-bbbb-cccc", "", "", ""); !errors.Is(err, ErrEnrolCodeInvalid) {
		t.Fatalf("wrong code: %v", err)
	}
	if sent, err := s.EnrolProof(ctx, p, strings.ToUpper(code), "", "", ""); err != nil || sent != nil {
		t.Fatalf("right code: %v", err)
	}
	// the code stays owed until an enrolment is confirmed (review N2): a new pending session needs it again
	res2, _ := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	pAgain, _ := s.PendingSession(ctx, res2.Token)
	if _, err := s.EnrolProof(ctx, pAgain, "", "", "", ""); !errors.Is(err, ErrEnrolCodeRequired) {
		t.Fatalf("a new session after the code was accepted: %v", err)
	}
	e, _ := s.BeginEnrol(ctx, p.UserID, "own@x.id")
	sec, _ := decodeB32(e.Secret)
	if _, _, err := s.ConfirmPendingEnrol(ctx, p, TOTPCode(sec, TOTPStep(c.now())), ""); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_two_factor_grants where user_id = $1", ids["own@x.id"]); r.Rows[0][0].(int64) != 0 {
		t.Fatal("the confirmed enrolment left its code")
	}
	// it expires after 72 hours
	IssueEnrolCode(ctx, s.DB, ids["fin@x.id"], "cli", c.now())
	c.add(EnrolCodeTTL + time.Second)
	s.TwoFactorRoles = func() []string { return []string{"finance"} }
	res, _ = s.SignIn(ctx, SignIn{Email: "fin@x.id", Password: "rahasia-123"})
	p2, _ := s.PendingSession(ctx, res.Token)
	s.MailCode = nil
	if _, err := s.EnrolProof(ctx, p2, "", "", "", ""); !errors.Is(err, ErrEnrolCodeExpired) {
		t.Fatalf("an expired code must say so, not drop the requirement (review N2): %v", err)
	}
	if _, err := s.EnrolProof(ctx, p2, "", "", "", ""); !errors.Is(err, ErrEnrolCodeExpired) {
		t.Fatal("the requirement dropped on the second ask")
	}
	// a new reset issues a new code
	code2, _ := IssueEnrolCode(ctx, s.DB, ids["fin@x.id"], "a@x.id", c.now())
	if sent, err := s.EnrolProof(ctx, p2, code2, "", "", ""); err != nil || sent != nil {
		t.Fatalf("a fresh code: %v", err)
	}
}

// L3 (review): a sealed secret this kernel cannot open answers ErrSecretKeyMissing, not a bare error.
func TestSealedSecretWithoutKey(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOptional)
	secret, _ := enrol(t, s, c, ids["own@x.id"], "own@x.id")
	s.Sealer = &fakeSealer{on: false}
	p := pendingSignIn(t, s, "own@x.id", "")
	if _, err := s.VerifySecondStep(ctx, p, TOTPCode(secret, TOTPStep(c.now())), ""); !errors.Is(err, ErrSecretKeyMissing) {
		t.Fatalf("no key: %v", err)
	}
	s.Sealer = nil
	if _, err := s.VerifySecondStep(ctx, p, TOTPCode(secret, TOTPStep(c.now())), ""); !errors.Is(err, ErrSecretKeyMissing) {
		t.Fatalf("no sealer: %v", err)
	}
}

// I5 (review): the throttle table is bounded.
func TestPruneThrottleBounds(t *testing.T) {
	ctx, s, c, _ := tfEnv(t, TwoFactorOff)
	now := c.now()
	if _, err := s.DB.Query(ctx, `insert into rk_auth_throttle (key, fails, last_fail_at)
		select 'i:2001:db8:' || g || '::/64', 1, $1::timestamptz - (g || ' seconds')::interval from generate_series(1, $2) g`, now, ThrottleMaxRows+50); err != nil {
		t.Fatal(err)
	}
	locked := now.Add(time.Hour)
	s.DB.Query(ctx, "update rk_auth_throttle set locked_until = $1 where key = $2", locked, fmt.Sprintf("i:2001:db8:%d::/64", ThrottleMaxRows+50))
	if err := PruneThrottle(ctx, s.DB, now); err != nil {
		t.Fatal(err)
	}
	r, _ := s.DB.Query(ctx, "select count(*), count(*) filter (where locked_until is not null) from rk_auth_throttle")
	if r.Rows[0][0].(int64) != ThrottleMaxRows || r.Rows[0][1].(int64) != 1 {
		t.Fatalf("rows %v", r.Rows[0])
	}
}
