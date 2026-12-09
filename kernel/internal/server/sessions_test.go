package server

import (
	"bufio"
	"context"
	"net/http"
	"net/http/cookiejar"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// sseStream opens /api/v1/events for u and reports, on the returned channel, whether a session_end frame came before
// the stream closed (one value, sent when it closes).
func sseStream(t *testing.T, u *env) <-chan bool {
	t.Helper()
	req, _ := http.NewRequest("GET", u.ts.URL+"/api/v1/events", nil)
	for k, v := range u.hdr {
		req.Header[k] = v
	}
	if u.token != "" {
		req.Header.Set("Authorization", "Bearer "+u.token)
	}
	res, err := (&http.Client{Jar: u.jar}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("events: %d", res.StatusCode)
	}
	t.Cleanup(func() { res.Body.Close() })
	out := make(chan bool, 1)
	opened := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(res.Body)
		saw, first := false, true
		for sc.Scan() {
			if first {
				close(opened)
				first = false
			}
			if strings.HasPrefix(sc.Text(), "event: session_end") {
				saw = true
			}
		}
		out <- saw
	}()
	select {
	case <-opened:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not open")
	}
	// the hub registers the subscriber before it writes ": connected"; nothing more to wait for
	return out
}

func waitClosed(t *testing.T, ch <-chan bool, what string) {
	t.Helper()
	select {
	case saw := <-ch:
		if !saw {
			t.Fatalf("%s: the stream closed without a session_end frame", what)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the stream is still open", what)
	}
}

func stillOpen(t *testing.T, ch <-chan bool, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s: the stream closed", what)
	case <-time.After(300 * time.Millisecond):
	}
}

// sessionsEnv is Kopi Senja with the owner signed in and a sales rep (rep@saga.co.id) of its own.
func sessionsEnv(t *testing.T) (e *env, rep *env) {
	t.Helper()
	e = newEnv(t, false, nil)
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@saga.co.id", "Rani", "rangka-demo", "kopi-senja", "sales_rep", ""); err != nil {
		t.Fatal(err)
	}
	e.login()
	return e, e.userEnv("rep@saga.co.id", "rangka-demo")
}

// The acceptance of rangka-os#382 (contract 0114 §4): a revoked session gets 401 on its next request and its open
// event stream closes, whichever way it was revoked; other sessions and streams go on.
func TestRevokedSessionGets401AndStreamCloses(t *testing.T) {
	e, rep := sessionsEnv(t)
	phone := e.userEnv("rep@saga.co.id", "rangka-demo") // the rep's lost phone
	phone.hdr = http.Header{"User-Agent": {"Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/131.0 Mobile Safari/537.36"}}
	phone.must(200, "GET", "/api/v1/meta", nil)

	// 1. the rep ends the phone's session from the laptop
	list := rep.must(200, "GET", "/api/v1/me/sessions", nil).JSON["sessions"].([]any)
	if len(list) != 2 || get(list, 0, "current") != true || get(list, 1, "current") != false || get(list, 1, "browser") != "Chrome" || get(list, 1, "os") != "Android" ||
		get(list, 1, "ip") != "127.0.0.1" || get(list, 0, "org", "id") != "kopi-senja" {
		t.Fatalf("sessions: %v", list)
	}
	phoneStream, laptopStream := sseStream(t, phone), sseStream(t, rep)
	rep.must(404, "DELETE", "/api/v1/me/sessions/0123456789abcdef", nil)
	rep.must(204, "DELETE", "/api/v1/me/sessions/"+get(list, 1, "id").(string), nil)
	waitClosed(t, phoneStream, "ended by the person")
	if r := phone.must(401, "GET", "/api/v1/meta", nil); get(r.JSON, "error", "code") != "unauthenticated" {
		t.Fatalf("after the end: %s", r.Body)
	}
	stillOpen(t, laptopStream, "the laptop")
	rep.must(200, "GET", "/api/v1/meta", nil)

	// 2. the owner ends every session of the rep (the laptop and a new phone session)
	phone2 := e.userEnv("rep@saga.co.id", "rangka-demo")
	p2Stream := sseStream(t, phone2)
	if r := e.must(200, "GET", "/api/v1/team", nil).JSON; !memberHas(r, "rep@saga.co.id", "sessions", 2.0) {
		t.Fatalf("team sessions: %v", r)
	}
	ownerStream := sseStream(t, e)
	ended := e.must(200, "DELETE", "/api/v1/members/"+uidOf(t, e, "rep@saga.co.id")+"/sessions", nil).JSON
	if ended["ended"] != 2.0 {
		t.Fatalf("ended: %v", ended)
	}
	waitClosed(t, laptopStream, "the owner's end, laptop")
	waitClosed(t, p2Stream, "the owner's end, phone")
	rep.must(401, "GET", "/api/v1/meta", nil)
	phone2.must(401, "GET", "/api/v1/meta", nil)
	stillOpen(t, ownerStream, "the owner")
	res, err := e.s.DB.Query(t.Context(), "select count(*) from rk_notices n join rk_users u on u.id = n.user_id where u.email = 'rep@saga.co.id' and n.kind = 'kernel.auth.sessions_ended'")
	if err != nil || res.Rows[0][0].(int64) != 1 {
		t.Fatalf("notice: %v %v", res, err)
	}
	if res, _ := e.s.DB.Query(t.Context(), "select count(*) from rk_audit where kind = 'auth.member_sessions_ended' and actor = 'ceo@saga.co.id' and target = 'user/rep@saga.co.id'"); res.Rows[0][0].(int64) != 1 {
		t.Fatal("not audited")
	}
	// the owner's own account: Keamanan, not this route
	e.must(403, "DELETE", "/api/v1/members/"+uidOf(t, e, "ceo@saga.co.id")+"/sessions", nil)

	// 3. signing out everywhere closes the person's own streams, and ending the others keeps this one
	a, b := e.userEnv("rep@saga.co.id", "rangka-demo"), e.userEnv("rep@saga.co.id", "rangka-demo")
	as, bs := sseStream(t, a), sseStream(t, b)
	if r := a.must(200, "POST", "/api/v1/me/sessions/end-others", nil).JSON; r["ended"] != 1.0 {
		t.Fatalf("end-others: %v", r)
	}
	waitClosed(t, bs, "end-others")
	stillOpen(t, as, "end-others keeps this one")
	a.must(204, "POST", "/api/v1/me/sign-out-everywhere", nil)
	waitClosed(t, as, "sign out everywhere")
	a.must(401, "GET", "/api/v1/meta", nil)

	// 4. ending this session from the list clears its cookie
	c := e.userEnv("rep@saga.co.id", "rangka-demo")
	me := c.must(200, "GET", "/api/v1/me/sessions", nil).JSON["sessions"].([]any)
	r := c.must(204, "DELETE", "/api/v1/me/sessions/"+get(me, 0, "id").(string), nil)
	if !strings.Contains(r.Header.Get("Set-Cookie"), auth.CookieName+"=;") {
		t.Fatalf("cookie not cleared: %q", r.Header.Get("Set-Cookie"))
	}

	// 5. a revoked API token closes its stream too
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "laporan"}).JSON
	te := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), token: tok["token"].(string)}
	ts := sseStream(t, te)
	if _, err := e.s.DB.Query(t.Context(), "delete from rk_tokens where name = 'laporan'"); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, ts, "a deleted token")
	te.must(401, "GET", "/api/v1/meta", nil)
}

// Contract 0114 §2, §3: who reaches the session routes.
func TestSessionRoutesGuards(t *testing.T) {
	e, rep := sessionsEnv(t)
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "x"}).JSON["token"].(string)
	te := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), token: tok}
	te.must(403, "GET", "/api/v1/me/sessions", nil)
	te.must(403, "POST", "/api/v1/me/sessions/end-others", nil)
	te.must(403, "DELETE", "/api/v1/members/"+uidOf(t, e, "rep@saga.co.id")+"/sessions", nil)
	te.must(403, "GET", "/api/v1/ip-allowlist", nil)
	te.must(403, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{}})
	// a member who is not an owner
	rep.must(403, "DELETE", "/api/v1/members/"+uidOf(t, e, "ceo@saga.co.id")+"/sessions", nil)
	rep.must(403, "GET", "/api/v1/ip-allowlist", nil)
	rep.must(200, "GET", "/api/v1/me/sessions", nil)
	// no session: 401
	anon := &env{t: t, s: e.s, ts: e.ts, jar: newJar()}
	anon.must(401, "GET", "/api/v1/me/sessions", nil)
	// someone outside the organisation is not found
	e.must(404, "DELETE", "/api/v1/members/999999/sessions", nil)
}

// Contract 0114 §5 over HTTP behind a trusted proxy: the owner's routes, the 422s and the lockout check, then 403
// ip_not_allowed over REST, MCP, SSE, password sign-in and switching organisation; the operator's CLI clears it.
func TestIPAllowlistHTTP(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e, _ := sessionsEnv(t)
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	e.hdr = office
	v := e.must(200, "GET", "/api/v1/ip-allowlist", nil).JSON
	if v["address"] != "10.20.30.40" || len(v["roles"].([]any)) != 0 {
		t.Fatalf("empty list: %v", v)
	}
	put := func(status int, roles map[string]any) *resp {
		return e.must(status, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": roles})
	}
	if r := put(422, map[string]any{"sales_rep": []any{"kantor"}}); get(r.JSON, "error", "code") != "bad_ip_range" || get(r.JSON, "error", "entry") != "kantor" {
		t.Fatalf("bad range: %s", r.Body)
	}
	if r := put(422, map[string]any{"bukan_peran": []any{"10.0.0.0/8"}}); get(r.JSON, "error", "code") != "unknown_role" {
		t.Fatalf("unknown role: %s", r.Body)
	}
	many := []any{}
	for i := 0; i <= auth.MaxRangesPerRole; i++ {
		many = append(many, "10.0.0."+itoa(i))
	}
	if r := put(422, map[string]any{"sales_rep": many}); get(r.JSON, "error", "code") != "too_many_ranges" {
		t.Fatalf("too many: %s", r.Body)
	}
	if r := put(409, map[string]any{"owner": []any{"192.168.0.0/16"}}); get(r.JSON, "error", "code") != "ip_allowlist_locks_out" || get(r.JSON, "error", "address") != "10.20.30.40" {
		t.Fatalf("lockout: %s", r.Body)
	}
	v = put(200, map[string]any{"owner": []any{"10.0.0.0/8"}, "sales_rep": []any{"10.20.0.0/16", "10.20.30.40"}}).JSON
	if get(v, "roles", 0, "role") != "owner" || get(v, "roles", 1, "ranges", 1) != "10.20.30.40" || get(v, "roles", 1, "updated_by") != "ceo@saga.co.id" {
		t.Fatalf("saved: %v", v)
	}
	if sec := e.must(200, "GET", "/api/v1/me/security", nil).JSON; get(sec, "network", "restricted") != true || get(sec, "network", "address") != "10.20.30.40" {
		t.Fatalf("security: %v", sec)
	}
	if st := e.must(200, "GET", "/api/v1/system/status", nil).JSON; get(st, "capabilities", "auth", "ip_allowlist") != true {
		t.Fatalf("status: %v", get(st, "capabilities", "auth"))
	}

	// the rep: from the office everything works; at home REST, MCP and sign-in answer 403 ip_not_allowed
	rep := &env{t: t, s: e.s, ts: e.ts, hdr: office}
	rep.jar, _ = cookiejar.New(nil)
	rep.must(200, "POST", "/auth/login", map[string]any{"email": "rep@saga.co.id", "password": "rangka-demo"})
	rep.must(200, "GET", "/api/v1/meta", nil)
	rep.hdr = home
	if r := rep.must(403, "GET", "/api/v1/meta", nil); get(r.JSON, "error", "code") != "ip_not_allowed" || get(r.JSON, "error", "address") != "203.0.113.7" ||
		!strings.Contains(get(r.JSON, "error", "message").(string), "203.0.113.7") {
		t.Fatalf("REST at home: %s", r.Body)
	}
	rep.must(403, "GET", "/auth/me", nil)
	homeLogin := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), hdr: home}
	if r := homeLogin.must(403, "POST", "/auth/login", map[string]any{"email": "rep@saga.co.id", "password": "rangka-demo"}); get(r.JSON, "error", "code") != "ip_not_allowed" {
		t.Fatalf("sign-in at home: %s", r.Body)
	}
	if homeLogin.cookieNamed(auth.CookieName) != nil {
		t.Fatal("a session cookie was set")
	}
	homeLogin.must(401, "POST", "/auth/login", map[string]any{"email": "rep@saga.co.id", "password": "salah-sekali"})
	rep.hdr = office
	tok := rep.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "rep"}).JSON["token"].(string)
	repTok := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), token: tok, hdr: home}
	if r := repTok.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); r.Status != 403 || r.JSON["error"] != "ip_not_allowed" {
		t.Fatalf("MCP at home: %d %s", r.Status, r.Body)
	}
	repTok.hdr = office
	repTok.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})

	// an open stream: the next heartbeat checks the address the stream was opened from; the list now leaves it out
	e.s.Hub.Heartbeat = 50 * time.Millisecond
	stream := sseStream(t, rep) // opened under the short heartbeat, from the office
	put(200, map[string]any{"owner": []any{"10.0.0.0/8"}, "sales_rep": []any{"192.168.0.0/16"}})
	waitClosed(t, stream, "the list changed under an open stream")
	rep.must(403, "GET", "/api/v1/meta", nil)

	// an owner limited at home is refused too; the operator clears the list from the server
	e.hdr = home
	e.must(403, "GET", "/api/v1/meta", nil)
	// (what `rangka ip-allowlist clear` runs, on its own Service; this kernel's 5 s copy is dropped here)
	if _, err := (&auth.Service{DB: e.s.DB}).ClearAllowlist(t.Context(), "kopi-senja", "", "cli"); err != nil {
		t.Fatal(err)
	}
	e.s.Auth.ForgetAllowlist("kopi-senja")
	e.must(200, "GET", "/api/v1/meta", nil)
	rep.hdr = home
	rep.must(200, "GET", "/api/v1/meta", nil)
}

func memberHas(team map[string]any, email, key string, want any) bool {
	for _, m := range team["members"].([]any) {
		mm := m.(map[string]any)
		if mm["email"] == email {
			return mm[key] == want
		}
	}
	return false
}

func uidOf(t *testing.T, e *env, email string) string {
	return strconv.FormatInt(userID(t, e, email), 10)
}

// Contract 0114 §5.2 over contract 0113's routes: a sales rep limited to the office network reaches the assignments
// of a record, Tugas saya, the assigned_to=me list and the MCP task tools from the office only.
func TestIPAllowlistCoversAssignments(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e, owner, mgr, rep, _ := approvalEnv(t, nil)
	clock(e)
	mgrID := userID(t, e, "manager@kopisenja.id")
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	owner.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"sales_rep": []any{"10.20.0.0/16"}}})

	rep.hdr = office
	id := get(rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}}).JSON, "data", 0, "id").(string)
	tok := rep.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	repTok := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), token: tok, hdr: office}
	repTok.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "rangka_tasks", "arguments": map[string]any{}}})

	rep.hdr = home
	for _, rt := range [][2]string{{"GET", dealTasks}, {"GET", dealTasks + "/assignable"}, {"POST", dealTasks}, {"PATCH", dealTasks + "/" + id},
		{"POST", dealTasks + "/" + id + "/cancel"}, {"GET", "/api/v1/assignments"}, {"GET", "/api/v1/r/deal?assigned_to=me"},
		{"GET", "/api/v1/aggregate/deal?assigned_to=me"}} {
		var body any
		if rt[0] != "GET" {
			body = map[string]any{"assignees": []any{mgrID}, "note": "dari rumah"}
		}
		if r := rep.do(rt[0], rt[1], body); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("%s %s at home: %d %s", rt[0], rt[1], r.Status, r.Body)
		}
	}
	repTok.hdr = home
	if r := repTok.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "rangka_assign", "arguments": map[string]any{"model": "deal", "name": "DEAL-00011", "assignees": []any{mgrID}}}}); r.Status != 403 || r.JSON["error"] != "ip_not_allowed" {
		t.Fatalf("MCP rangka_assign at home: %d %s", r.Status, r.Body)
	}
	// the assignment is untouched; the manager, whose role has no list, works from anywhere
	mgr.hdr = home
	if l := tasksOf(t, mgr, ""); len(l["data"].([]any)) != 1 || get(l, "data", 0, "id") != id || get(l, "data", 0, "note") != nil && get(l, "data", 0, "note") != "" {
		t.Fatalf("manager's tasks: %v", l)
	}
	rep.hdr = office
	rep.must(200, "GET", "/api/v1/assignments", nil)
}
