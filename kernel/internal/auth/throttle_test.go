package auth

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func signInAs(s *Service, email, pw, ip string) error {
	_, err := s.SignIn(context.Background(), SignIn{Email: email, Password: pw, IP: ip})
	return err
}

func tooMany(err error) (*ErrTooManyAttempts, bool) {
	var tm *ErrTooManyAttempts
	return tm, errors.As(err, &tm)
}

// A brute force from one address is slowed after 3 failures and locked at the 5th; while locked even the right
// password is refused; when the lock ends the right password signs in and clears the count (contract 0099 §3).
func TestBruteForceIsThrottled(t *testing.T) {
	_, s, c, _ := tfEnv(t, TwoFactorOff)
	const ip = "198.51.100.7"
	for i := 1; i <= 3; i++ {
		if err := signInAs(s, "kasir@x.id", fmt.Sprintf("tebakan-%d", i), ip); !errors.Is(err, ErrBadLogin) {
			t.Fatalf("guess %d: %v", i, err)
		}
	}
	// the 4th try straight away waits
	err := signInAs(s, "kasir@x.id", "tebakan-4", ip)
	tm, ok := tooMany(err)
	if !ok || tm.RetrySeconds() != 1 || err.Error() != TooManyAttemptsMessage {
		t.Fatalf("4th guess at once: %v", err)
	}
	c.add(time.Second)
	if err := signInAs(s, "kasir@x.id", "tebakan-4", ip); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("4th guess after the delay: %v", err)
	}
	if _, ok := tooMany(signInAs(s, "kasir@x.id", "tebakan-5", ip)); !ok {
		t.Fatal("no delay after the 4th failure")
	}
	c.add(2 * time.Second)
	if err := signInAs(s, "kasir@x.id", "tebakan-5", ip); !errors.Is(err, ErrBadLogin) { // the 5th failure locks
		t.Fatalf("5th guess: %v", err)
	}
	c.add(time.Minute)
	err = signInAs(s, "kasir@x.id", "rahasia-123", ip)
	if tm, ok := tooMany(err); !ok || tm.RetryAfter != lockBase-time.Minute {
		t.Fatalf("right password while locked: %v", err)
	}
	// a burst of parallel guesses on a locked pair compares nothing and counts nothing
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); signInAs(s, "kasir@x.id", "x", ip) }()
	}
	wg.Wait()
	c.add(lockBase)
	if err := signInAs(s, "kasir@x.id", "rahasia-123", ip); err != nil {
		t.Fatalf("after the lock: %v", err)
	}
	r, _ := s.DB.Query(t.Context(), "select count(*) from rk_auth_throttle where key not like 'i:%'")
	if r.Rows[0][0].(int64) != 0 {
		t.Fatal("a full sign-in left the pair or account count")
	}
	// the next lock of a key that locked before lasts twice as long
	for i := 0; i < pairLockAfter; i++ {
		c.add(pairDelayMax)
		signInAs(s, "fin@x.id", "salah", ip)
	}
	c.add(pairDelayMax)
	for i := 0; i < pairLockAfter; i++ {
		c.add(lockBase + pairDelayMax)
		signInAs(s, "fin@x.id", "salah", ip)
	}
	r, _ = s.DB.Query(t.Context(), "select locks, locked_until from rk_auth_throttle where key like 'p:%'")
	if r.Rows[0][0].(int64) != 2 || !r.Rows[0][1].(time.Time).Equal(c.now().Add(2*lockBase)) {
		t.Fatalf("second lock: %v", r.Rows[0])
	}
}

// Parallel guesses cannot pass the limit: each takes its place before the password is compared.
func TestThrottleHoldsUnderParallelTries(t *testing.T) {
	_, s, _, _ := tfEnv(t, TwoFactorOff)
	var wg sync.WaitGroup
	var mu sync.Mutex
	compared := 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := signInAs(s, "kasir@x.id", "salah", "198.51.100.8"); errors.Is(err, ErrBadLogin) {
				mu.Lock()
				compared++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if compared > pairDelayAfter {
		t.Fatalf("%d guesses were compared at once; the pair allows %d before its delay", compared, pairDelayAfter)
	}
}

// An unknown email is delayed and locked exactly like a real account, with the same error, message and wait.
func TestUnknownAndLockedAccountsAnswerTheSame(t *testing.T) {
	_, s, c, _ := tfEnv(t, TwoFactorOff)
	type step struct {
		err  string
		wait time.Duration
	}
	run := func(email string) []step {
		out := []step{}
		for i := 0; i < 12; i++ {
			err := signInAs(s, email, "salah", "203.0.113.5")
			st := step{err: fmt.Sprintf("%T %v", err, err)}
			if tm, ok := tooMany(err); ok {
				st.wait = tm.RetryAfter
			}
			out = append(out, st)
			c.add(500 * time.Millisecond)
		}
		return out
	}
	start := c.now()
	real := run("kasir@x.id")
	c.t = start // the same clock for both runs
	unknown := run("tidak-ada@x.id")
	if fmt.Sprint(real) != fmt.Sprint(unknown) {
		t.Fatalf("answers differ:\nreal    %v\nunknown %v", real, unknown)
	}
	if _, ok := tooMany(signInAs(s, "tidak-ada@x.id", "salah", "203.0.113.5")); !ok {
		t.Fatal("the unknown email was never limited")
	}
	// the refused path never reads rk_users: the same answer for an email that exists and one that does not
	locked := signInAs(s, "kasir@x.id", "rahasia-123", "203.0.113.5")
	ghost := signInAs(s, "tidak-ada@x.id", "rahasia-123", "203.0.113.5")
	if fmt.Sprintf("%T %v", locked, locked) != fmt.Sprintf("%T %v", ghost, ghost) {
		t.Fatalf("locked %v / unknown %v", locked, ghost)
	}
}

// From one address, the pair locks long before the account can: the account key never locks, and the person signs
// in from elsewhere. A spread attack locks the account; a known browser still gets in (contract 0099 §3).
func TestAddressLockActsBeforeAccountLock(t *testing.T) {
	_, s, c, ids := tfEnv(t, TwoFactorOff)
	const attacker = "192.0.2.66"
	for i := 0; i < 60; i++ {
		c.add(pairDelayMax)
		signInAs(s, "own@x.id", "salah", attacker)
		if i%10 == 9 {
			c.add(lockMax) // every lock ends, and the attacker tries again
		}
	}
	r, _ := s.DB.Query(t.Context(), "select fails, locked_until from rk_auth_throttle where key = $1", "a:"+emailKey("own@x.id"))
	if r.Rows[0][0].(int64) > pairLockAfter || r.Rows[0][1] != nil {
		t.Fatalf("one address moved the account key to %v (locked %v)", r.Rows[0][0], r.Rows[0][1])
	}
	if err := signInAs(s, "own@x.id", "rahasia-123", "192.0.2.10"); err != nil {
		t.Fatalf("the owner from another address: %v", err)
	}
	// a spread attack: 10 addresses, one failure each, lock the account
	for i := 0; i < accountLockAfter; i++ {
		signInAs(s, "own@x.id", "salah", fmt.Sprintf("10.9.0.%d", i+1))
	}
	if _, ok := tooMany(signInAs(s, "own@x.id", "rahasia-123", "192.0.2.10")); !ok {
		t.Fatal("ten addresses did not lock the account")
	}
	// the owner's usual browser carries rk_known and skips the account key
	res, err := s.SignIn(t.Context(), SignIn{Email: "own@x.id", Password: "rahasia-123", IP: "192.0.2.10", KnownUser: ids["own@x.id"]})
	if err != nil || res.User == nil {
		t.Fatalf("known browser: %+v %v", res, err)
	}
	// a known-browser cookie of another account does not help
	for i := 0; i < accountLockAfter; i++ {
		signInAs(s, "fin@x.id", "salah", fmt.Sprintf("10.8.0.%d", i+1))
	}
	_, err = s.SignIn(t.Context(), SignIn{Email: "fin@x.id", Password: "rahasia-123", IP: "192.0.2.10", KnownUser: ids["own@x.id"]})
	if _, ok := tooMany(err); !ok {
		t.Fatalf("someone else's known browser skipped the lock: %v", err)
	}
	// owner unlock clears it
	if was, err := UnlockAccount(t.Context(), s.DB, "fin@x.id", c.now()); err != nil || !was {
		t.Fatal(was, err)
	}
	if err := signInAs(s, "fin@x.id", "rahasia-123", "192.0.2.10"); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
}

// A spray from one address over many accounts locks the address (30 failures in 15 minutes).
func TestAddressLock(t *testing.T) {
	_, s, c, _ := tfEnv(t, TwoFactorOff)
	const ip = "2001:db8:1:2:3:4:5:6"
	for i := 0; i < addressLockAfter; i++ {
		if err := signInAs(s, fmt.Sprintf("orang%d@x.id", i), "salah", ip); !errors.Is(err, ErrBadLogin) {
			t.Fatalf("spray %d: %v", i, err)
		}
	}
	// the same /64
	if _, ok := tooMany(signInAs(s, "kasir@x.id", "rahasia-123", "2001:db8:1:2:ffff::1")); !ok {
		t.Fatal("the /64 is not locked")
	}
	if err := signInAs(s, "kasir@x.id", "rahasia-123", "2001:db8:1:3::1"); err != nil {
		t.Fatalf("another /64: %v", err)
	}
	if err := UnlockAddress(t.Context(), s.DB, ip); err != nil {
		t.Fatal(err)
	}
	if err := signInAs(s, "kasir@x.id", "rahasia-123", ip); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	c.add(time.Hour)
}

// The lock of an existing account tells the person; an unknown email tells nobody.
func TestLockNotice(t *testing.T) {
	_, s, c, ids := tfEnv(t, TwoFactorOff)
	var mu sync.Mutex
	var told []Notice
	done := make(chan struct{}, 4)
	s.Notify = func(_ context.Context, n Notice) {
		mu.Lock()
		told = append(told, n)
		mu.Unlock()
		done <- struct{}{}
	}
	for i := 0; i < pairLockAfter; i++ {
		c.add(pairDelayMax)
		signInAs(s, "kasir@x.id", "salah", "198.51.100.9")
		signInAs(s, "hantu@x.id", "salah", "198.51.100.9")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("no notice")
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0].UserID != ids["kasir@x.id"] || told[0].Kind != "kernel.auth.locked" {
		t.Fatalf("notices %+v", told)
	}
	r, _ := s.DB.Query(t.Context(), "select target, data->>'key' from rk_audit where kind = 'auth.locked' order by target")
	if len(r.Rows) != 2 || r.Rows[0][0] != "user/hantu@x.id" || r.Rows[1][0] != "user/kasir@x.id" || r.Rows[1][1] != keyPair {
		t.Fatalf("audit %v", r.Rows)
	}
}

func TestKnownCookie(t *testing.T) {
	ctx, s, _, ids := tfEnv(t, TwoFactorOff)
	u, _ := LoadUser(ctx, s.DB, ids["own@x.id"], "")
	ck := s.KnownCookie(ctx, u)
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.MaxAge != int(KnownTTL.Seconds()) {
		t.Fatalf("cookie %+v", ck)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(ck)
	if s.KnownUser(req) != u.ID {
		t.Fatal("known user")
	}
	// it is not an access token
	if _, err := s.VerifyJWT(ck.Value); err == nil {
		t.Fatal("rk_known verified as an access token")
	}
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: KnownCookieName, Value: "x.y.z"})
	if s.KnownUser(req) != 0 {
		t.Fatal("a forged cookie")
	}
}

func TestPasswordPolicyRules(t *testing.T) {
	_, s, _, _ := tfEnv(t, TwoFactorOff)
	ctx := t.Context()
	if err := s.CheckNewPassword(ctx, "pendek-11ch"); !errors.Is(err, ErrWeakPassword) || err.Error() != "Kata sandi minimal 12 karakter." {
		t.Fatalf("11 characters: %v", err)
	}
	if err := s.CheckNewPassword(ctx, "duabelas-12c"); err != nil {
		t.Fatalf("12 characters: %v", err)
	}
	if err := s.CheckNewPassword(ctx, "ééééééééééé"); !errors.Is(err, ErrWeakPassword) { // 11 runes, 22 bytes
		t.Fatalf("counted in bytes: %v", err)
	}
	if err := s.CheckNewPassword(ctx, strings.Repeat("a", 73)); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("73 bytes: %v", err)
	}
	s.PasswordMin = func() int { return 4 } // clamped to 8
	if s.MinPasswordLength() != 8 {
		t.Fatal(s.MinPasswordLength())
	}
	s.PasswordMin = func() int { return 99 }
	if s.MinPasswordLength() != 64 {
		t.Fatal(s.MinPasswordLength())
	}
}

// The online check sends only a 5-character prefix with Add-Padding, ignores padding rows and fails open.
func TestBreachCheckOnline(t *testing.T) {
	const pw = "password123456"
	var gotPath, gotPad string
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotPad = r.URL.Path, r.Header.Get("Add-Padding")
		w.WriteHeader(status)
		fmt.Fprintf(w, "0018A45C4D1DEF81644B54AB7F969B88D65:1\r\n%s:0\r\n", sha1Hex("padding-only")[5:])
		if r.URL.Path == "/range/"+sha1Hex(pw)[:5] {
			fmt.Fprintf(w, "%s:42\r\n", sha1Hex(pw)[5:])
		}
	}))
	defer srv.Close()
	var logs []string
	b := &BreachCheck{Online: true, Endpoint: srv.URL + "/range/", Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
	if !b.Breached(t.Context(), pw) {
		t.Fatal("a listed password passed")
	}
	if gotPath != "/range/"+sha1Hex(pw)[:5] || gotPad != "true" {
		t.Fatalf("request %s padding %q", gotPath, gotPad)
	}
	if b.Breached(t.Context(), "sesuatu-yang-unik-sekali") {
		t.Fatal("an unlisted password was refused")
	}
	// a padding row (count 0) never matches, even when its suffix does
	if b.Breached(t.Context(), "padding-only") {
		t.Fatal("a padding row matched")
	}
	status = 503
	if b.Breached(t.Context(), pw) {
		t.Fatal("an error must fail open")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "breached-password check unavailable") || strings.Contains(logs[0], pw) || strings.Contains(logs[0], sha1Hex(pw)) {
		t.Fatalf("logs %q", logs)
	}
	// through the policy, with the service up
	status = 200
	_, s, _, _ := tfEnv(t, TwoFactorOff)
	s.Breach = func() *BreachCheck { return &BreachCheck{Online: true, Endpoint: srv.URL + "/range/"} }
	if err := s.CheckNewPassword(t.Context(), pw); !errors.Is(err, ErrBreachedPassword) {
		t.Fatalf("policy: %v", err)
	}
	// unreachable: fail open
	srv.Close()
	if err := s.CheckNewPassword(t.Context(), pw); err != nil {
		t.Fatalf("unreachable service: %v", err)
	}
}

// The offline list is searched on disk: sorted SHA-1 lines, upper or lower case, with or without counts.
func TestBreachCheckList(t *testing.T) {
	words := []string{"rahasia-123456", "kopisenja2026", "password123456"}
	for i := 0; i < 2000; i++ {
		words = append(words, fmt.Sprintf("isian-%05d-acak", i))
	}
	lines := []string{}
	for i, w := range words {
		h := sha1Hex(w)
		if i%2 == 0 {
			h = strings.ToLower(h)
		}
		if i%3 == 0 {
			h += fmt.Sprintf(":%d", i+1)
		}
		lines = append(lines, h)
	}
	sort.Slice(lines, func(i, j int) bool { return strings.ToUpper(lines[i][:40]) < strings.ToUpper(lines[j][:40]) })
	p := filepath.Join(t.TempDir(), "pwned.txt")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &BreachCheck{List: p}
	for _, w := range words {
		if !b.Breached(t.Context(), w) {
			t.Fatalf("%q not found", w)
		}
	}
	for _, w := range []string{"tidak-ada-di-daftar", "", "isian-99999-acak"} {
		if b.Breached(t.Context(), w) {
			t.Fatalf("%q found", w)
		}
	}
	var logs []string
	missing := &BreachCheck{List: filepath.Join(t.TempDir(), "nope.txt"), Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }}
	if missing.Breached(t.Context(), "rahasia-123456") || len(logs) != 1 {
		t.Fatalf("a missing list: %v", logs)
	}
}

// The password a sign-in link sets meets the policy.
func TestSigninLinkPasswordPolicy(t *testing.T) {
	ctx, s, _, _ := tfEnv(t, TwoFactorOff)
	uid, _, err := UpsertMember(ctx, s.DB, "baru@x.id", "Baru", "pt_alpha", "cashier", nil)
	if err != nil {
		t.Fatal(err)
	}
	link, _ := s.CreateSigninLink(ctx, s.DB, uid, "pt_alpha", "a@x.id")
	if _, err := s.UseSigninLink(ctx, link, "pendek-123", ""); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("short: %v", err)
	}
	s.Breach = func() *BreachCheck { return &BreachCheck{List: writeList(t, "kopisenja2026x")} }
	if _, err := s.UseSigninLink(ctx, link, "kopisenja2026x", ""); !errors.Is(err, ErrBreachedPassword) {
		t.Fatalf("breached: %v", err)
	}
	res, err := s.UseSigninLink(ctx, link, "kata-sandi-baru-yang-panjang", "")
	if err != nil || res.User == nil {
		t.Fatalf("good password: %+v %v", res, err)
	}
}

func writeList(t *testing.T, pws ...string) string {
	t.Helper()
	hs := []string{}
	for _, p := range pws {
		hs = append(hs, sha1Hex(p))
	}
	sort.Strings(hs)
	p := filepath.Join(t.TempDir(), "list.txt")
	os.WriteFile(p, []byte(strings.Join(hs, "\n")+"\n"), 0o600)
	return p
}

// Changing the password checks the current one under the throttle and ends the other sessions.
func TestChangePassword(t *testing.T) {
	ctx, s, _, _ := tfEnv(t, TwoFactorOff)
	keep, u, err := s.Login(ctx, "kasir@x.id", "rahasia-123", "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := s.Login(ctx, "kasir@x.id", "rahasia-123", "pt_alpha")
	if err := s.ChangePassword(ctx, u, "salah", "kata-sandi-baru-1", "", keep); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("wrong current: %v", err)
	}
	if err := s.ChangePassword(ctx, u, "rahasia-123", "pendek", "", keep); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("short: %v", err)
	}
	if err := s.ChangePassword(ctx, u, "rahasia-123", "kata-sandi-baru-1", "", keep); err != nil {
		t.Fatal(err)
	}
	if p, _ := resolveCookie(s, keep); p == nil {
		t.Fatal("the asking session ended")
	}
	if p, _ := resolveCookie(s, other); p != nil {
		t.Fatal("another session survived")
	}
	if _, _, err := s.Login(ctx, "kasir@x.id", "kata-sandi-baru-1", ""); err != nil {
		t.Fatal(err)
	}
}

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}
