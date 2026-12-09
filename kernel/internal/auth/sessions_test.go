package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	uaChromeAndroid = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"
	uaFirefoxWin    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0"
)

// resolveFrom resolves the session cookie tok as a request from ip with the browser ua.
func resolveFrom(s *Service, tok, ip, ua string) (*Principal, error) {
	req := httptest.NewRequest("GET", "/api/v1/meta", nil)
	req.RemoteAddr = ip + ":40000"
	req.Header.Set("User-Agent", ua)
	if tok != "" {
		req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	}
	return s.Resolve(req)
}

func signIn(t *testing.T, s *Service, email, org string) string {
	t.Helper()
	res, err := s.SignIn(t.Context(), SignIn{Email: email, Password: "rahasia-123", Org: org})
	if err != nil || res.Step != "" {
		t.Fatalf("sign-in of %s: %+v %v", email, res, err)
	}
	return res.Token
}

func sessionRow(t *testing.T, s *Service, tok string) (ip, ua string, seen *time.Time) {
	t.Helper()
	r, err := s.DB.Query(t.Context(), "select ip, user_agent, last_seen_at from rk_sessions where id = $1", HashToken(tok))
	if err != nil || len(r.Rows) != 1 {
		t.Fatalf("session row: %v", err)
	}
	return r.Rows[0][0].(string), r.Rows[0][1].(string), timePtr(r.Rows[0][2])
}

// Contract 0114 §1, §2: a session records where it was opened and last used, at most once a minute unless the
// address or browser changed, and the person's list shows every session of the account that has not expired.
func TestSessionsRecordedAndListed(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOff)
	own := ids["own@x.id"]
	first := signIn(t, s, "own@x.id", "pt_alpha")
	s.NoteSession(ctx, first, "203.0.113.7", uaChromeAndroid)
	if ip, ua, seen := sessionRow(t, s, first); ip != "203.0.113.7" || ua != uaChromeAndroid || seen == nil || !seen.Equal(c.now()) {
		t.Fatalf("noted: %q %q %v", ip, ua, seen)
	}
	c.add(time.Hour)
	second := signIn(t, s, "own@x.id", "pt_alpha")
	if _, err := resolveFrom(s, second, "198.51.100.9", uaFirefoxWin); err != nil {
		t.Fatal(err)
	}
	ip, _, seen := sessionRow(t, s, second)
	if ip != "198.51.100.9" || seen == nil || !seen.Equal(c.now()) {
		t.Fatalf("first request: %q %v", ip, seen)
	}
	// 30 seconds later, same address and browser: nothing written
	c.add(30 * time.Second)
	resolveFrom(s, second, "198.51.100.9", uaFirefoxWin)
	if _, _, again := sessionRow(t, s, second); !again.Equal(*seen) {
		t.Fatalf("written within the minute: %v", again)
	}
	// a new address is written at once
	resolveFrom(s, second, "198.51.100.10", uaFirefoxWin)
	if ip, _, again := sessionRow(t, s, second); ip != "198.51.100.10" || !again.Equal(c.now()) {
		t.Fatalf("new address: %q %v", ip, again)
	}
	// a minute on, the same address writes last_seen_at again
	c.add(61 * time.Second)
	resolveFrom(s, second, "198.51.100.10", uaFirefoxWin)
	if _, _, again := sessionRow(t, s, second); !again.Equal(c.now()) {
		t.Fatalf("after a minute: %v", again)
	}
	// an expired session, a pending one and a PIN session on a paired device
	if _, err := s.DB.Query(ctx, "insert into rk_sessions (id, user_id, org_id, created_at, expires_at) values ('gone', $1, 'pt_alpha', $2, $3)",
		own, c.now().Add(-48*time.Hour), c.now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Query(ctx, "insert into rk_sessions (id, user_id, org_id, created_at, expires_at, stage) values ('0000pending00000x', $1, 'pt_alpha', $2, $3, 'two_factor')",
		own, c.now().Add(-5*time.Minute), c.now().Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Query(ctx, `insert into rk_devices (id, org_id, outlet, code, name, kind, token_hash) values ('dev_kasir1', 'pt_alpha', 'OUT-01', 'K1', 'Kasir depan', 'browser', 'h-k1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Query(ctx, "insert into rk_sessions (id, user_id, org_id, created_at, expires_at, method, device_id) values ('1111pin000000000x', $1, 'pt_alpha', $2, $3, 'pin', 'dev_kasir1')",
		own, c.now().Add(-time.Minute), c.now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	list, err := s.Sessions(ctx, own, HashToken(first))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 {
		t.Fatalf("want 4 sessions, got %+v", list)
	}
	if !list[0].Current || list[0].ID != HashToken(first)[:SessionRefLen] || list[0].Browser != "Chrome" || list[0].OS != "Android" || list[0].IP != "203.0.113.7" ||
		list[0].Org.ID != "pt_alpha" || list[0].Org.Name != "PT Alpha" || list[0].Method != SessionPassword {
		t.Fatalf("current first: %+v", list[0])
	}
	if list[1].Current || list[1].Browser != "Firefox" || list[1].OS != "Windows" {
		t.Fatalf("most recent next: %+v", list[1])
	}
	var pending, pin bool
	for _, si := range list {
		if si.Pending && si.ID == "0000pending00000" {
			pending = true
		}
		if si.Device != nil && si.Device.ID == "dev_kasir1" && si.Device.Name == "Kasir depan" && si.Method == SessionPin {
			pin = true
		}
		if strings.HasPrefix(si.ID, "gone") {
			t.Fatal("an expired session is listed")
		}
	}
	if !pending || !pin {
		t.Fatalf("pending %v, pin %v: %+v", pending, pin, list)
	}
	// another organisation's session of the same account is listed with its name
	a := signIn(t, s, "a@x.id", "pt_beta")
	al, err := s.Sessions(ctx, ids["a@x.id"], "")
	if err != nil || len(al) != 1 || al[0].Org.ID != "pt_beta" || al[0].Org.Name != "PT Beta" || al[0].Current {
		t.Fatalf("other org: %+v %v", al, err)
	}
	_ = a
	if n, err := s.OpenSessionCounts(ctx, []int64{own, ids["a@x.id"], ids["kasir@x.id"]}); err != nil || n[own] != 3 || n[ids["a@x.id"]] != 1 || n[ids["kasir@x.id"]] != 0 {
		t.Fatalf("open counts (the pending one and the expired one do not count): %v %v", n, err)
	}
}

// Contract 0114 §2, §3: ending one session, the others, and every session of an account (the owner's route).
func TestEndSessions(t *testing.T) {
	ctx, s, _, ids := tfEnv(t, TwoFactorOff)
	own, kasir := ids["own@x.id"], ids["kasir@x.id"]
	u := &User{ID: own, Email: "own@x.id", Org: "pt_alpha", Roles: []string{"owner"}}
	t1, t2, t3 := signIn(t, s, "own@x.id", "pt_alpha"), signIn(t, s, "own@x.id", "pt_alpha"), signIn(t, s, "own@x.id", "pt_alpha")
	k1 := signIn(t, s, "kasir@x.id", "pt_alpha")
	// another account's session, a malformed id and an unknown one are not found
	for _, ref := range []string{HashToken(k1)[:SessionRefLen], "nope", strings.Repeat("0", SessionRefLen), HashToken(t1)} {
		if _, _, err := s.EndSession(ctx, u, ref, HashToken(t1)); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("%q: %v", ref, err)
		}
	}
	method, cur, err := s.EndSession(ctx, u, HashToken(t2)[:SessionRefLen], HashToken(t1))
	if err != nil || cur || method != SessionPassword {
		t.Fatalf("end one: %q %v %v", method, cur, err)
	}
	if p, _ := resolveCookie(s, t2); p != nil {
		t.Fatal("the ended session still resolves")
	}
	if p, _ := resolveCookie(s, k1); p == nil {
		t.Fatal("another account's session ended")
	}
	if _, cur, err := s.EndSession(ctx, u, HashToken(t3)[:SessionRefLen], HashToken(t3)); err != nil || !cur {
		t.Fatalf("ending this one says so: %v %v", cur, err)
	}
	t4, t5 := signIn(t, s, "own@x.id", "pt_alpha"), signIn(t, s, "own@x.id", "pt_alpha")
	n, err := s.EndOtherSessions(ctx, u, HashToken(t1))
	if err != nil || n != 2 {
		t.Fatalf("end others: %d %v", n, err)
	}
	if p, _ := resolveCookie(s, t1); p == nil {
		t.Fatal("this session ended with the others")
	}
	for _, tok := range []string{t4, t5} {
		if p, _ := resolveCookie(s, tok); p != nil {
			t.Fatal("another session survived")
		}
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_audit where kind in ('auth.session_ended', 'auth.sessions_ended') and actor = 'own@x.id'"); r.Rows[0][0].(int64) != 3 {
		t.Fatalf("audit: %v", r.Rows)
	}

	// every session of a@x.id, in both of its organisations; its known browsers forgotten; its token kept
	a := ids["a@x.id"]
	signIn(t, s, "a@x.id", "pt_alpha")
	signIn(t, s, "a@x.id", "pt_beta")
	tok, _, err := s.CreateToken(ctx, &User{ID: a, Email: "a@x.id", Org: "pt_alpha", Roles: []string{"owner"}}, "laptop", 0)
	if err != nil {
		t.Fatal(err)
	}
	gen := func() int64 {
		r, _ := s.DB.Query(ctx, "select known_gen from rk_users where id = $1", a)
		return toInt64(r.Rows[0][0])
	}
	before := gen()
	if n, err := s.EndAllSessions(ctx, a); err != nil || n != 2 {
		t.Fatalf("end all: %d %v", n, err)
	}
	if gen() != before+1 {
		t.Fatal("known browsers not forgotten")
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if p, err := s.Resolve(req); err != nil || p == nil {
		t.Fatalf("the API token must keep working: %v", err)
	}
	var told []Notice
	s.Notify = func(_ context.Context, n Notice) { told = append(told, n) }
	s.NoticeSessionsEnded(ctx, kasir, "Bu Sari")
	if len(told) != 1 || told[0].Kind != "kernel.auth.sessions_ended" || told[0].UserID != kasir || !strings.Contains(told[0].Text, "Bu Sari") {
		t.Fatalf("notice %+v", told)
	}
}

// Contract 0114 §4: the credential check an open event stream makes every heartbeat.
func TestStillValid(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOff)
	tok := signIn(t, s, "kasir@x.id", "pt_alpha")
	p, err := resolveFrom(s, tok, "10.1.2.3", "")
	if err != nil || p == nil {
		t.Fatal(err)
	}
	if !s.StillValid(ctx, p, "10.1.2.3") {
		t.Fatal("a live session is not valid")
	}
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"cashier": {"10.0.0.0/8"}}, nil, "own@x.id", nil, ""); err != nil {
		t.Fatal(err)
	}
	if !s.StillValid(ctx, p, "10.1.2.3") || s.StillValid(ctx, p, "203.0.113.7") {
		t.Fatal("the address check")
	}
	c.add(25 * time.Hour)
	if s.StillValid(ctx, p, "10.1.2.3") {
		t.Fatal("an expired session is valid")
	}
	c.add(-25 * time.Hour)
	if _, err := s.DB.Query(ctx, "update rk_sessions set stage = 'two_factor' where id = $1", HashToken(tok)); err != nil {
		t.Fatal(err)
	}
	if s.StillValid(ctx, p, "10.1.2.3") {
		t.Fatal("a pending session is valid")
	}
	s.Logout(ctx, tok)
	if s.StillValid(ctx, p, "10.1.2.3") {
		t.Fatal("an ended session is valid")
	}
	tk, id, err := s.CreateToken(ctx, &User{ID: ids["own@x.id"], Email: "own@x.id", Org: "pt_alpha", Roles: []string{"owner"}}, "x", 0)
	if err != nil || tk == "" {
		t.Fatal(err)
	}
	tp := &Principal{User: &User{ID: ids["own@x.id"], Org: "pt_alpha", Roles: []string{"owner"}}, Via: "token", TokenID: id}
	if !s.StillValid(ctx, tp, "203.0.113.7") {
		t.Fatal("a live token is not valid")
	}
	s.DB.Query(ctx, "delete from rk_tokens where id = $1", id)
	if s.StillValid(ctx, tp, "203.0.113.7") {
		t.Fatal("a deleted token is valid")
	}
}

func TestParseUserAgent(t *testing.T) {
	for _, c := range []struct{ ua, browser, os string }{
		{uaChromeAndroid, "Chrome", "Android"},
		{uaFirefoxWin, "Firefox", "Windows"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1", "Safari", "iPhone"},
		{"Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/131.0 Mobile/15E148 Safari/604.1", "Chrome", "iPad"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15", "Safari", "macOS"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0", "Edge", "Windows"},
		{"Mozilla/5.0 (Linux; Android 14; SM-A546E) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/26.0 Chrome/122.0.0.0 Mobile Safari/537.36", "Samsung Internet", "Android"},
		{"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 OPR/115.0.0.0", "Opera", "Linux"},
		{"Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36", "Chrome", "ChromeOS"},
		{"curl/8.5.0", "curl", ""},
		{"", "", ""},
		{"rangka-cloud/1.0", "", ""},
	} {
		if b, o := ParseUserAgent(c.ua); b != c.browser || o != c.os {
			t.Errorf("%q: %q %q, want %q %q", c.ua, b, o, c.browser, c.os)
		}
	}
}
