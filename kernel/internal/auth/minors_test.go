package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

// N1 (re-review): a session held by the rule of contract 0100 §4 proves the password again before it enrols, when
// no enrolment code and no mail apply. A session that just passed the password is not asked again.
func TestHeldSessionReentersPassword(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOptional)
	tok, _, err := s.Login(ctx, "own@x.id", "rahasia-123", "pt_alpha")
	if err != nil {
		t.Fatal(err)
	}
	s.TwoFactor = func() any { return TwoFactorOwners }
	resolveCookie(s, tok) // held
	p, _ := s.PendingSession(ctx, tok)
	if p == nil {
		t.Fatal("not held")
	}
	if _, err := s.EnrolProof(ctx, p, "", "", "", "10.1.1.1"); !errors.Is(err, ErrPasswordRequired) {
		t.Fatalf("held, no password: %v", err)
	}
	if _, err := s.EnrolProof(ctx, p, "", "", "salah-sekali", "10.1.1.1"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("held, wrong password: %v", err)
	}
	if r, _ := s.DB.Query(ctx, "select fails from rk_auth_throttle where key = $1", "a:"+emailKey("own@x.id")); len(r.Rows) == 0 || toInt64(r.Rows[0][0]) != 1 {
		t.Fatalf("the wrong password did not count on the account: %v", r.Rows)
	}
	if sent, err := s.EnrolProof(ctx, p, "", "", "rahasia-123", "10.1.1.1"); err != nil || sent != nil {
		t.Fatalf("held, right password: %v", err)
	}
	if _, err := s.BeginEnrol(ctx, ids["own@x.id"], "own@x.id"); err != nil {
		t.Fatal(err)
	}
	// a fresh password sign-in is not asked twice
	c.add(time.Minute)
	res, _ := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	p2, _ := s.PendingSession(ctx, res.Token)
	if sent, err := s.EnrolProof(ctx, p2, "", "", "", ""); err != nil || sent != nil {
		t.Fatalf("fresh pending session: %v", err)
	}
}

// N3 (re-review): wrong tries carrying one rk_known count on its own key; after 5 the cookie stops passing locks, so
// 200 wrong tries from 200 addresses with the cookie end in a lock.
func TestStolenKnownCookieLocks(t *testing.T) {
	ctx, s, _, ids := tfEnv(t, TwoFactorOff)
	u, _ := LoadUser(ctx, s.DB, ids["kasir@x.id"], "")
	req := httptest.NewRequest("POST", "/auth/login", nil)
	req.AddCookie(s.KnownCookie(ctx, u))
	known := s.KnownUser(req)
	try := func(pw, ip string) error {
		_, err := s.SignIn(ctx, SignIn{Email: "kasir@x.id", Password: pw, IP: ip, KnownUser: known})
		return err
	}
	answers := map[string]int{}
	for i := 0; i < 200; i++ {
		err := try("salah", fmt.Sprintf("2001:db8:%x::1", i))
		_, limited := tooMany(err)
		answers[map[bool]string{true: "429", false: "401"}[limited]]++
	}
	if answers["401"] > knownLockAfter+accountLockAfter {
		t.Fatalf("a stolen cookie guessed %d times: %v", answers["401"], answers)
	}
	if _, ok := tooMany(try("rahasia-123", "2001:db8:ffff::1")); !ok {
		t.Fatal("the right password got in after 200 wrong tries with the cookie")
	}
	// the owner unlocks; a full sign-in clears the cookie's key
	UnlockAccount(ctx, s.DB, "kasir@x.id", s.now())
	s.DB.Query(ctx, "delete from rk_auth_throttle where key like 'k:%'")
	if err := try("rahasia-123", "2001:db8:fffe::1"); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_auth_throttle where key like 'k:%'"); r.Rows[0][0].(int64) != 0 {
		t.Fatal("a full sign-in left the known-browser key")
	}
}

// N4 (re-review): at most 3 enrolment code mails per account and hour, whatever the sessions; wrong mailed codes count
// on the account key.
func TestEnrolMailsPerAccount(t *testing.T) {
	ctx, s, c, _ := tfEnv(t, TwoFactorOwners)
	mails := 0
	s.MailCode = func(context.Context, string, string, string) error { mails++; return nil }
	ask := func() error {
		res, err := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
		if err != nil {
			return err
		}
		p, _ := s.PendingSession(ctx, res.Token)
		_, err = s.EnrolProof(ctx, p, "", "", "", "")
		return err
	}
	for i := 0; i < mailCodesPerHour; i++ {
		if err := ask(); err != nil {
			t.Fatalf("mail %d: %v", i+1, err)
		}
	}
	if _, ok := tooMany(ask()); !ok || mails != mailCodesPerHour {
		t.Fatalf("a 4th mail in the hour: %d mails", mails)
	}
	c.add(mailWindow + time.Second)
	if err := ask(); err != nil || mails != mailCodesPerHour+1 {
		t.Fatalf("after the hour: %v, %d mails", err, mails)
	}
	res, _ := s.SignIn(ctx, SignIn{Email: "own@x.id", Password: "rahasia-123"})
	p, _ := s.PendingSession(ctx, res.Token)
	s.EnrolProof(ctx, p, "", "", "", "")
	s.EnrolProof(ctx, p, "", "999999", "", "")
	if r, _ := s.DB.Query(ctx, "select fails from rk_auth_throttle where key = $1", "a:"+emailKey("own@x.id")); len(r.Rows) == 0 || toInt64(r.Rows[0][0]) < 1 {
		t.Fatalf("a wrong mailed code did not count on the account: %v", r.Rows)
	}
}

// N5 (re-review): past the cap, address and pair rows go first, then rows with one failure; an account key with two or
// more failures or with lock memory is never evicted.
func TestPruneThrottleKeepsAccountCounts(t *testing.T) {
	ctx, s, c, _ := tfEnv(t, TwoFactorOff)
	now := c.now()
	old := now.Add(-time.Hour)
	if _, err := s.DB.Query(ctx, `insert into rk_auth_throttle (key, fails, last_fail_at)
		select 'i:2001:db8:' || g || '::/64', 1, $1::timestamptz from generate_series(1, $2) g`, now, ThrottleMaxRows-10); err != nil {
		t.Fatal(err)
	}
	keep := []string{"a:nine", "a:memory"}
	s.DB.Query(ctx, "insert into rk_auth_throttle (key, fails, last_fail_at) values ('a:nine', 9, $1)", old)
	s.DB.Query(ctx, "insert into rk_auth_throttle (key, fails, last_fail_at, locks, last_lock_at) values ('a:memory', 0, $1, 3, $1)", old)
	for i := 0; i < 30; i++ {
		s.DB.Query(ctx, "insert into rk_auth_throttle (key, fails, last_fail_at) values ($1, 1, $2)", fmt.Sprintf("a:junk%d", i), old)
	}
	if err := PruneThrottle(ctx, s.DB, now); err != nil {
		t.Fatal(err)
	}
	r, _ := s.DB.Query(ctx, "select count(*), count(*) filter (where key like 'a:junk%'), count(*) filter (where key like 'i:%') from rk_auth_throttle")
	if r.Rows[0][0].(int64) != ThrottleMaxRows || r.Rows[0][1].(int64) != 30 || r.Rows[0][2].(int64) != ThrottleMaxRows-32 {
		t.Fatalf("after the cap: total, junk accounts, addresses = %v", r.Rows[0])
	}
	for _, k := range keep {
		if r, _ := s.DB.Query(ctx, "select 1 from rk_auth_throttle where key = $1", k); len(r.Rows) != 1 {
			t.Fatalf("%s evicted", k)
		}
	}
	// with only account rows left, junk with one failure goes before anything with a real count
	s.DB.Query(ctx, "delete from rk_auth_throttle where key like 'i:%'")
	if _, err := s.DB.Query(ctx, `insert into rk_auth_throttle (key, fails, last_fail_at)
		select 'a:fill' || g, 2, $1::timestamptz from generate_series(1, $2) g`, now, ThrottleMaxRows); err != nil {
		t.Fatal(err)
	}
	PruneThrottle(ctx, s.DB, now)
	r, _ = s.DB.Query(ctx, "select count(*) filter (where key like 'a:junk%'), count(*) filter (where key like 'a:fill%') from rk_auth_throttle")
	if r.Rows[0][0].(int64) != 0 || r.Rows[0][1].(int64) != ThrottleMaxRows {
		t.Fatalf("junk %v, counted %v", r.Rows[0][0], r.Rows[0][1])
	}
	for _, k := range keep {
		if r, _ := s.DB.Query(ctx, "select 1 from rk_auth_throttle where key = $1", k); len(r.Rows) != 1 {
			t.Fatalf("%s evicted", k)
		}
	}
}
