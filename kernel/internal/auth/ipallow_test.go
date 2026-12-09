package auth

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseIPRange(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7",
		" 10.0.0.0/8 ":       "10.0.0.0/8",
		"10.1.2.3/8":         "10.0.0.0/8",
		"192.168.1.0/24":     "192.168.1.0/24",
		"0.0.0.0/0":          "0.0.0.0/0",
		"2001:db8::/32":      "2001:db8::/32",
		"2001:db8::1":        "2001:db8::1",
		"2001:db8:0:0::7/64": "2001:db8::/64",
		"::ffff:10.0.0.1":    "10.0.0.1",
		"::ffff:10.0.0.0/8":  "10.0.0.0/8",
		"1.2.3.4/32":         "1.2.3.4/32",
	} {
		got, err := ParseIPRange(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "kantor", "10.0.0", "10.0.0.256", "010.0.0.1", "10.0.0.0/33", "10.0.0.0/-1", "10.0.0.0/+8", "10.0.0.0/8/8",
		"10.0.0.0/255.0.0.0", "fe80::1%eth0", "2001:db8::/129", "10.0.0.0/", "http://10.0.0.1", strings.Repeat("1", 70)} {
		var e *ErrBadIPRange
		if _, err := ParseIPRange(bad); !errors.As(err, &e) || e.Entry != bad {
			t.Errorf("%q: want ErrBadIPRange, got %v", bad, err)
		}
	}
	got, err := NormaliseRanges([]string{"10.1.0.0/16", "10.1.2.3/16", "198.51.100.7"})
	if err != nil || len(got) != 2 || got[0] != "10.1.0.0/16" || got[1] != "198.51.100.7" {
		t.Fatalf("duplicates after masking: %v %v", got, err)
	}
}

// Contract 0114 §5.2: every restricted role must allow the address; a role without a list has no limit.
func TestAllowedFor(t *testing.T) {
	list := map[string][]string{"owner": {"10.0.0.0/8"}, "finance": {"10.8.0.0/16", "198.51.100.7"}, "cashier": {}}
	for _, c := range []struct {
		roles []string
		ip    string
		ok    bool
	}{
		{[]string{"owner"}, "10.9.9.9", true},
		{[]string{"owner"}, "203.0.113.7", false},
		{[]string{"owner"}, "::ffff:10.0.0.1", true},
		{[]string{"owner"}, "not-an-ip", false},
		{[]string{"cashier"}, "203.0.113.7", true},
		{[]string{"sales_rep"}, "203.0.113.7", true},
		{[]string{"finance"}, "198.51.100.7", true},
		{[]string{"owner", "finance"}, "10.8.1.1", true},
		{[]string{"owner", "finance"}, "10.9.1.1", false},
		{[]string{"owner", "finance"}, "198.51.100.7", false},
		{nil, "203.0.113.7", true},
	} {
		if got := AllowedFor(list, c.roles, c.ip); got != c.ok {
			t.Errorf("%v from %s: %v, want %v", c.roles, c.ip, got, c.ok)
		}
	}
	if !AddressInRanges([]string{"2001:db8::/32"}, "2001:db8::5") || AddressInRanges([]string{"2001:db8::/32"}, "2001:db9::5") {
		t.Fatal("IPv6 ranges")
	}
}

// Contract 0114 §5.1: saving a list (unknown roles, bad entries, too many, no locking yourself out, audit, cache).
func TestSetAllowlist(t *testing.T) {
	ctx, s, _, ids := tfEnv(t, TwoFactorOff)
	roles := map[string]bool{"owner": true, "cashier": true, "finance": true}
	roleOK := func(r string) bool { return roles[r] }
	own := &User{ID: ids["own@x.id"], Email: "own@x.id", Org: "pt_alpha", Roles: []string{"owner"}}
	var unknown *ErrUnknownAllowlistRole
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"kurir": {"10.0.0.0/8"}}, roleOK, "own@x.id", own, "10.0.0.1"); !errors.As(err, &unknown) || unknown.Role != "kurir" {
		t.Fatalf("unknown role: %v", err)
	}
	var bad *ErrBadIPRange
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"cashier": {"10.0.0.0/8", "kantor"}}, roleOK, "own@x.id", own, "10.0.0.1"); !errors.As(err, &bad) || bad.Entry != "kantor" {
		t.Fatalf("bad range: %v", err)
	}
	many := make([]string, MaxRangesPerRole+1)
	for i := range many {
		many[i] = fmt.Sprintf("10.0.0.%d", i)
	}
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"cashier": many}, roleOK, "own@x.id", own, "10.0.0.1"); !errors.Is(err, ErrTooManyRanges) {
		t.Fatalf("too many: %v", err)
	}
	var locks *ErrAllowlistLocksOut
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"owner": {"10.0.0.0/8"}}, roleOK, "own@x.id", own, "203.0.113.7"); !errors.As(err, &locks) ||
		locks.Address != "203.0.113.7" || locks.Role != "owner" {
		t.Fatalf("lockout: %v", err)
	}
	if l, _ := Allowlist(ctx, s.DB, "pt_alpha"); len(l) != 0 {
		t.Fatalf("a refused list was stored: %v", l)
	}
	got, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"owner": {"10.1.2.3/8"}, "cashier": {"198.51.100.7", "198.51.100.7"}, "finance": {}}, roleOK, "own@x.id", own, "10.0.0.1")
	if err != nil || len(got) != 2 || got["owner"][0] != "10.0.0.0/8" || len(got["cashier"]) != 1 {
		t.Fatalf("saved: %v %v", got, err)
	}
	// a cached list is forgotten by the instance that saved
	if err := s.CheckAddress(ctx, &User{Org: "pt_alpha", Roles: []string{"cashier"}}, "198.51.100.7"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"owner": {"10.0.0.0/8"}, "cashier": {"198.51.100.8"}}, roleOK, "own@x.id", own, "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	var na *ErrIPNotAllowed
	if err := s.CheckAddress(ctx, &User{Org: "pt_alpha", Roles: []string{"cashier"}}, "198.51.100.7"); !errors.As(err, &na) || !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("the saved list applies at once: %v", err)
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_audit where kind = 'auth.ip_allowlist_changed' and actor = 'own@x.id'"); r.Rows[0][0].(int64) != 2 {
		t.Fatalf("audit: %v", r.Rows)
	}
	// the operator clears one role, then all
	if n, err := s.ClearAllowlist(ctx, "pt_alpha", "cashier", "cli"); err != nil || n != 1 {
		t.Fatalf("clear one: %d %v", n, err)
	}
	if l, _ := Allowlist(ctx, s.DB, "pt_alpha"); len(l) != 1 || l["owner"] == nil {
		t.Fatalf("after clearing cashier: %v", l)
	}
	if n, err := s.ClearAllowlist(ctx, "pt_alpha", "", "cli"); err != nil || n != 1 {
		t.Fatalf("clear all: %d %v", n, err)
	}
	if ok, _ := s.Restricted(ctx, own); ok {
		t.Fatal("still restricted")
	}
}

// Contract 0114 §5.2: which credentials the list limits, password sign-in and switching organisation.
func TestAllowlistEnforced(t *testing.T) {
	ctx, s, c, ids := tfEnv(t, TwoFactorOff)
	if _, err := s.SetAllowlist(ctx, "pt_alpha", map[string][]string{"cashier": {"10.0.0.0/8"}, "owner": {"10.0.0.0/8"}}, nil, "own@x.id", nil, ""); err != nil {
		t.Fatal(err)
	}
	kasir := signIn(t, s, "kasir@x.id", "pt_alpha") // SignIn without an address: nothing checked here, the requests are
	if p, err := resolveFrom(s, kasir, "10.2.3.4", ""); err != nil || p == nil {
		t.Fatalf("inside: %v", err)
	}
	var na *ErrIPNotAllowed
	if p, err := resolveFrom(s, kasir, "203.0.113.7", ""); p != nil || !errors.As(err, &na) || na.Address != "203.0.113.7" {
		t.Fatalf("outside: %v %v", p, err)
	}
	// finance has no list
	fin := signIn(t, s, "fin@x.id", "pt_alpha")
	if p, err := resolveFrom(s, fin, "203.0.113.7", ""); err != nil || p == nil {
		t.Fatalf("an unlimited role: %v", err)
	}
	// an API token of a limited member
	ku := &User{ID: ids["kasir@x.id"], Email: "kasir@x.id", Org: "pt_alpha", Roles: []string{"cashier"}}
	tok, _, err := s.CreateToken(ctx, ku, "x", 0)
	if err != nil {
		t.Fatal(err)
	}
	bearer := func(tok, ip string) error {
		req := httptest.NewRequest("GET", "/api/v1/meta", nil)
		req.RemoteAddr = ip + ":1"
		req.Header.Set("Authorization", "Bearer "+tok)
		_, err := s.Resolve(req)
		return err
	}
	if err := bearer(tok, "203.0.113.7"); !errors.As(err, &na) {
		t.Fatalf("token outside: %v", err)
	}
	if err := bearer(tok, "10.0.0.5"); err != nil {
		t.Fatalf("token inside: %v", err)
	}
	// an OIDC access token is limited; the chat relay's per-chat token is not
	s.Issuer = "https://kopi.example"
	oidc, err := s.SignJWT(ctx, map[string]any{"iss": s.Issuer, "sub": "x", "uid": ids["kasir@x.id"], "iat": c.now().Unix(), "exp": c.now().Add(time.Hour).Unix(),
		"scope": "rangka.mcp", "org": "pt_alpha", "typ": "access"})
	if err != nil {
		t.Fatal(err)
	}
	if err := bearer(oidc, "203.0.113.7"); !errors.As(err, &na) {
		t.Fatalf("OIDC outside: %v", err)
	}
	chat, err := s.MintAssistantToken(ctx, ku, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := bearer(chat, "127.0.0.1"); err != nil {
		t.Fatalf("the chat token is not limited: %v", err)
	}
	// dev-open's principal is not limited (the default org's owner, whose role has a list)
	s.DevOpen = true
	if p, err := resolveFrom(s, "", "203.0.113.7", ""); err != nil || p == nil || p.Via != "dev" {
		t.Fatalf("dev-open: %v %v", p, err)
	}
	s.DevOpen = false
	// a password sign-in from outside opens no session and is audited
	before := fullSessions(t, s)
	if _, err := s.SignIn(ctx, SignIn{Email: "kasir@x.id", Password: "rahasia-123", Org: "pt_alpha", IP: "203.0.113.7"}); !errors.As(err, &na) {
		t.Fatalf("sign-in outside: %v", err)
	}
	if fullSessions(t, s) != before {
		t.Fatal("a session was opened")
	}
	if r, _ := s.DB.Query(ctx, "select count(*) from rk_audit where kind = 'auth.login_failed' and actor = 'kasir@x.id' and summary like 'address not in%'"); r.Rows[0][0].(int64) != 1 {
		t.Fatal("not audited")
	}
	if res, err := s.SignIn(ctx, SignIn{Email: "kasir@x.id", Password: "rahasia-123", Org: "pt_alpha", IP: "10.0.0.9"}); err != nil || res.Token == "" {
		t.Fatalf("sign-in inside: %v", err)
	}
	// a wrong password from outside is still bad_login, never the address answer
	if _, err := s.SignIn(ctx, SignIn{Email: "kasir@x.id", Password: "salah-salah", Org: "pt_alpha", IP: "203.0.113.7"}); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	// switching into an organisation whose list refuses the address: a@x.id is sales_rep in pt_beta
	if _, err := s.SetAllowlist(ctx, "pt_beta", map[string][]string{"sales_rep": {"10.0.0.0/8"}}, nil, "cli", nil, ""); err != nil {
		t.Fatal(err)
	}
	s.SetAllowlist(ctx, "pt_alpha", nil, nil, "cli", nil, "")
	a := signIn(t, s, "a@x.id", "pt_alpha")
	if _, err := s.SwitchOrgFrom(ctx, a, "pt_beta", "203.0.113.7"); !errors.As(err, &na) {
		t.Fatalf("switch outside: %v", err)
	}
	if u, err := s.SwitchOrgFrom(ctx, a, "pt_beta", "10.3.3.3"); err != nil || u.Org != "pt_beta" {
		t.Fatalf("switch inside: %v", err)
	}
}
