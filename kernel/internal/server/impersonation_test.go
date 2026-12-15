package server

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// impersonationEnv is Kopi Senja with the owner signed in and a sales rep (USR-002, who owns DEAL-00012 but not
// DEAL-00011) of its own.
func impersonationEnv(t *testing.T, internal string) (e *env, rep *env, repID string) {
	t.Helper()
	e = newEnvCfg(t, false, func(dir string) (string, string) {
		for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites")} {
			if err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).Run(); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
	}, func(c *Config) { c.InternalToken = internal })
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@saga.co.id", "Rani", "rangka-demo", "kopi-senja", "sales_rep", "USR-002"); err != nil {
		t.Fatal(err)
	}
	e.login()
	rep = e.userEnv("rep@saga.co.id", "rangka-demo")
	return e, rep, uidOf(t, e, "rep@saga.co.id")
}

func (e *env) scalarOf(q string, args ...any) any {
	e.t.Helper()
	res, err := e.s.DB.Query(context.Background(), q, args...)
	if err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	if len(res.Rows) == 0 {
		return nil
	}
	return res.Rows[0][0]
}

func startAs(t *testing.T, e *env, uid string, writes bool) string {
	t.Helper()
	r := e.must(201, "POST", "/api/v1/impersonations", map[string]any{"user_id": atoi(t, uid), "reason": "Rani tidak melihat tombol Ajukan", "minutes": 30, "writes": writes})
	return get(r.JSON, "impersonation", "id").(string)
}

func atoi(t *testing.T, s string) int64 {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			t.Fatalf("not a number: %q", s)
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// The acceptance of rangka-os#383: viewing as a member is read only by default; writes are refused and audited; the
// member's rights are the limit; the owner's identity is in every audit entry; the member is told.
func TestImpersonationReadOnlyByDefault(t *testing.T) {
	e, rep, repID := impersonationEnv(t, "")
	id := startAs(t, e, repID, false)

	me := e.must(200, "GET", "/auth/me", nil).JSON
	if get(me, "user", "email") != "rep@saga.co.id" || get(me, "impersonation", "by_email") != "ceo@saga.co.id" || get(me, "impersonation", "writes") != false ||
		get(me, "impersonation", "by_kind") != "owner" || len(me["orgs"].([]any)) != 1 {
		t.Fatalf("me: %v", me)
	}
	// the member's rights, nothing more: their own deal reads, another rep's does not, the owner's pages do not
	e.must(200, "GET", "/api/v1/r/deal/DEAL-00012", nil)
	if r := e.must(403, "GET", "/api/v1/r/deal/DEAL-00011", nil); errCode(r) != "permission_denied" {
		t.Fatalf("other rep's deal: %s", r.Body)
	}
	e.must(403, "GET", "/api/v1/team", nil)
	// writes are refused, with the code the app shows
	for _, w := range []struct{ m, p string }{
		{"PATCH", "/api/v1/r/deal/DEAL-00012"}, {"POST", "/api/v1/r/deal/DEAL-00012/comments"}, {"PUT", "/api/v1/me/locale"}, {"POST", "/api/v1/notices/read"},
	} {
		if r := e.must(403, w.m, w.p, map[string]any{"contact_person": "Pak Budi", "body": "x"}); errCode(r) != "impersonation_read_only" {
			t.Fatalf("%s %s: %s", w.m, w.p, r.Body)
		}
	}
	if v := e.scalarOf("select contact_person from r_deal where name = 'DEAL-00012'"); v != "Ibu Rina" {
		t.Fatalf("the deal changed: %v", v)
	}
	// the member's account, credentials and tokens are never reachable, nor is another impersonation (no chain)
	for _, w := range []struct{ m, p string }{
		{"POST", "/api/v1/impersonations"}, {"GET", "/api/v1/me/sessions"}, {"GET", "/api/v1/me/security"}, {"POST", "/api/v1/tokens"},
		{"POST", "/auth/org"}, {"POST", "/api/v1/me/password"}, {"PUT", "/auth/pin"}, {"POST", "/api/v1/ai/chat"},
	} {
		r := e.do(w.m, w.p, map[string]any{"user_id": 1, "reason": "x", "name": "t", "org": "kopi-senja"})
		if r.Status != 403 || !strings.HasPrefix(errCode(r), "impersonation_") {
			t.Fatalf("%s %s = %d %s", w.m, w.p, r.Status, r.Body)
		}
	}
	// the refusals are counted on the impersonation
	if res, err := e.s.Auth.Impersonations(context.Background(), "kopi-senja", 0, true, 10); err != nil || len(res) != 1 || res[0].Refused < 10 {
		t.Fatalf("active: %v %v", res, err)
	}
	// every refusal is audited, with the owner behind it
	if n := e.scalarOf(`select count(*) from rk_audit where kind = 'impersonation.refused' and actor = 'rep@saga.co.id' and data->'impersonation'->>'by' = 'ceo@saga.co.id'
		and data->'impersonation'->>'id' = $1`, id); n.(int64) < 10 {
		t.Fatalf("refusals audited: %v", n)
	}
	// the audit log filtered by the owner finds what was done as the member
	if n := e.scalarOf(`select count(*) from rk_audit where kind = 'impersonation.started' and actor = 'ceo@saga.co.id' and target = 'user/rep@saga.co.id'`); n.(int64) != 1 {
		t.Fatalf("started: %v", n)
	}
	if n := e.scalarOf(`select count(*) from rk_notices n join rk_users u on u.id = n.user_id where u.email = 'rep@saga.co.id' and n.kind = 'kernel.auth.impersonation_started'`); n.(int64) != 1 {
		t.Fatalf("notice: %v", n)
	}
	// the member keeps working: their own session is untouched and their activity not stamped by the view
	rep.must(200, "GET", "/api/v1/r/deal/DEAL-00012", nil)
	if got := rep.must(200, "GET", "/api/v1/me/impersonations", nil).JSON["data"].([]any); len(got) != 1 || get(got, 0, "by_email") != "ceo@saga.co.id" || get(got, 0, "active") != true {
		t.Fatalf("member's list: %v", got)
	}

	// ending it gives the owner back their own session
	e.must(204, "DELETE", "/api/v1/impersonation", nil)
	if me := e.must(200, "GET", "/auth/me", nil).JSON; get(me, "user", "email") != "ceo@saga.co.id" || me["impersonation"] != nil {
		t.Fatalf("after end: %v", me)
	}
	e.must(200, "GET", "/api/v1/team", nil)
	e.must(404, "DELETE", "/api/v1/impersonation", nil)
	if n := e.scalarOf(`select count(*) from rk_audit where kind = 'impersonation.ended' and data->>'end_reason' = 'ended'`); n.(int64) != 1 {
		t.Fatalf("ended: %v", n)
	}
	if n := e.scalarOf(`select count(*) from rk_notices n join rk_users u on u.id = n.user_id where u.email = 'rep@saga.co.id' and n.kind = 'kernel.auth.impersonation_ended'`); n.(int64) != 1 {
		t.Fatalf("end notice: %v", n)
	}
	list := e.must(200, "GET", "/api/v1/impersonations", nil).JSON["data"].([]any)
	if len(list) != 1 || get(list, 0, "active") != false || get(list, 0, "end_reason") != "ended" || get(list, 0, "refused").(float64) < 10 {
		t.Fatalf("history: %v", list)
	}
}

// Who may start, and as whom: an owner with a browser session, never as themselves or another owner, never from a
// token, never as a non-owner.
func TestImpersonationWhoAndWhom(t *testing.T) {
	e, rep, repID := impersonationEnv(t, "")
	ceoID := uidOf(t, e, "ceo@saga.co.id")
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "owner2@saga.co.id", "Dua", "rangka-demo", "kopi-senja", "owner", ""); err != nil {
		t.Fatal(err)
	}
	body := func(uid string) map[string]any { return map[string]any{"user_id": atoi(t, uid), "reason": "cek"} }
	if r := e.must(403, "POST", "/api/v1/impersonations", body(ceoID)); errCode(r) != "impersonation_target" {
		t.Fatalf("self: %s", r.Body)
	}
	if r := e.must(403, "POST", "/api/v1/impersonations", body(uidOf(t, e, "owner2@saga.co.id"))); errCode(r) != "impersonation_target" {
		t.Fatalf("another owner: %s", r.Body)
	}
	e.must(404, "POST", "/api/v1/impersonations", map[string]any{"user_id": 999999, "reason": "cek"})
	if r := e.must(400, "POST", "/api/v1/impersonations", map[string]any{"user_id": atoi(t, repID), "reason": "  "}); errCode(r) != "invalid" {
		t.Fatalf("no reason: %s", r.Body)
	}
	e.must(400, "POST", "/api/v1/impersonations", map[string]any{"user_id": atoi(t, repID), "reason": "cek", "minutes": 600})
	if r := rep.must(403, "POST", "/api/v1/impersonations", body(ceoID)); errCode(r) != "owner_only" && errCode(r) != "impersonation_target" {
		t.Fatalf("rep: %s", r.Body)
	}
	rep.must(403, "GET", "/api/v1/impersonations", nil)
	// an API token of the owner cannot start one
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "cli"}).JSON["token"].(string)
	api := &env{t: t, s: e.s, ts: e.ts, token: tok}
	if r := api.must(403, "POST", "/api/v1/impersonations", body(repID)); errCode(r) != "impersonation_needs_session" {
		t.Fatalf("token: %s", r.Body)
	}
}

// Writes asked for explicitly go through within the member's rights, each audited, the record history naming the
// owner behind it; approvals, change sets and settings stay refused.
func TestImpersonationWritesAudited(t *testing.T) {
	e, _, repID := impersonationEnv(t, "")
	id := startAs(t, e, repID, true)
	e.must(200, "PATCH", "/api/v1/r/deal/DEAL-00012", map[string]any{"contact_person": "Pak Budi"})
	// no escalation with writes either: another rep's deal stays out of reach
	if r := e.do("PATCH", "/api/v1/r/deal/DEAL-00011", map[string]any{"contact_person": "Pak Budi"}); r.Status != 403 || errCode(r) != "permission_denied" {
		t.Fatalf("other deal: %d %s", r.Status, r.Body)
	}
	for _, w := range []struct{ m, p string }{{"POST", "/api/v1/changesets"}, {"POST", "/api/v1/approvals/x/approve"}, {"PUT", "/api/v1/me/appearance"}, {"POST", "/api/v1/tokens"}} {
		if r := e.do(w.m, w.p, map[string]any{}); r.Status != 403 || errCode(r) != "impersonation_forbidden" {
			t.Fatalf("%s %s = %d %s", w.m, w.p, r.Status, r.Body)
		}
	}
	if v := e.scalarOf(`select impersonator from rk_record_versions where model = 'deal' and name = 'DEAL-00012' order by id desc limit 1`); v != "ceo@saga.co.id" {
		t.Fatalf("version impersonator: %v", v)
	}
	vs := e.must(200, "GET", "/api/v1/r/deal/DEAL-00012/versions", nil).JSON["data"].([]any)
	if get(vs, 0, "actor") != "rep@saga.co.id" || get(vs, 0, "impersonator") != "ceo@saga.co.id" {
		t.Fatalf("versions: %v", vs[0])
	}
	if n := e.scalarOf(`select count(*) from rk_audit where kind = 'impersonation.write' and data->>'path' = '/api/v1/r/deal/DEAL-00012' and data->>'status' = '200'
		and data->'impersonation'->>'by' = 'ceo@saga.co.id'`); n.(int64) != 1 {
		t.Fatalf("write audited: %v", n)
	}
	// the record's own audit entry carries the impersonation too
	if n := e.scalarOf(`select count(*) from rk_audit where kind like 'record.%' and target like 'deal/DEAL-00012%' and data->'impersonation'->>'id' = $1`, id); n.(int64) < 1 {
		t.Fatalf("record audit: %v", n)
	}
	if n := e.scalarOf(`select write_count from rk_impersonations where id = $1`, id); n.(int64) != 2 { // both PATCHes passed the guard: the second was refused by the member's rights
		t.Fatalf("write_count: %v", n)
	}
}

// Time-boxed: an expired impersonation ends by itself and the session is the owner's again; so does one whose member
// became an owner; and an open event stream of it ends.
func TestImpersonationExpiresAndEnds(t *testing.T) {
	e, _, repID := impersonationEnv(t, "")
	id := startAs(t, e, repID, false)
	e.must(200, "GET", "/api/v1/r/deal/DEAL-00012", nil)
	if _, err := e.s.DB.Exec(context.Background(), "update rk_impersonations set expires_at = started_at - interval '1 minute' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if me := e.must(200, "GET", "/auth/me", nil).JSON; get(me, "user", "email") != "ceo@saga.co.id" || me["impersonation"] != nil {
		t.Fatalf("after expiry: %v", me)
	}
	if v := e.scalarOf("select end_reason from rk_impersonations where id = $1", id); v != "expired" {
		t.Fatalf("end reason: %v", v)
	}
	// an event stream opened while viewing as the member stops at its next check (contract 0114 §4)
	if e.s.Auth.StillValid(context.Background(), &auth.Principal{Impersonation: &auth.Impersonation{ID: id}}, "127.0.0.1") {
		t.Fatal("the stream of an ended impersonation is still valid")
	}

	id2 := startAs(t, e, repID, false)
	if _, err := e.s.DB.Exec(context.Background(), "update rk_members set role = 'owner' where user_id = $1", atoi(t, repID)); err != nil {
		t.Fatal(err)
	}
	if me := e.must(200, "GET", "/auth/me", nil).JSON; get(me, "user", "email") != "ceo@saga.co.id" {
		t.Fatalf("after role change: %v", me)
	}
	if v := e.scalarOf("select end_reason from rk_impersonations where id = $1", id2); v != "member_changed" {
		t.Fatalf("end reason: %v", v)
	}
	if _, err := e.s.DB.Exec(context.Background(), "update rk_members set role = 'sales_rep' where user_id = $1", atoi(t, repID)); err != nil {
		t.Fatal(err)
	}
	// signing out ends it too
	id3 := startAs(t, e, repID, false)
	e.must(204, "POST", "/auth/logout", nil)
	if v := e.scalarOf("select end_reason from rk_impersonations where id = $1", id3); v != "signed_out" {
		t.Fatalf("end reason: %v", v)
	}
}

// MCP from a session that views as a member: read tools only.
func TestImpersonationMCPReadOnly(t *testing.T) {
	e, _, repID := impersonationEnv(t, "")
	startAs(t, e, repID, true)
	list := e.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}).JSON
	tools := get(list, "result", "tools").([]any)
	for _, tl := range tools {
		if get(tl, "annotations", "readOnlyHint") != true {
			t.Fatalf("a write tool is listed: %v", get(tl, "name"))
		}
	}
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	call := e.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "rangka_comment_add",
		"arguments": map[string]any{"model": "deal", "name": "DEAL-00012", "body": "x"}}}).JSON
	if get(call, "error", "data", "code") != "impersonation_read_only" {
		t.Fatalf("write tool: %v", call)
	}
	read := e.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "rangka_get_record",
		"arguments": map[string]any{"model": "deal", "name": "DEAL-00011"}}}).JSON
	if get(read, "result", "isError") != true { // the member's rights: another rep's deal is refused
		t.Fatalf("read as member: %v", read)
	}
}

// Support under the owner's grant: the host asks with its internal token, the support person's browser trades the
// one-time code for a session of the member, the grant bounds writes and time, and revoking it ends the session.
func TestSupportImpersonation(t *testing.T) {
	e, rep, _ := impersonationEnv(t, "rahasia-internal")
	host := func(method, path string, body any) *resp {
		h := &env{t: t, s: e.s, ts: e.ts, hdr: http.Header{"X-Rangka-Internal": {"rahasia-internal"}}}
		h.jar, _ = cookiejar.New(nil)
		return h.do(method, path, body)
	}
	start := map[string]any{"org": "kopi-senja", "grant": "sg_none", "email": "rep@saga.co.id", "by_email": "dukungan@zafdoz.ai", "by_name": "Sari", "reason": "tiket #42"}
	if r := host("POST", "/_rangka/impersonations", start); r.Status != 403 || errCode(r) != "support_not_granted" {
		t.Fatalf("without a grant: %d %s", r.Status, r.Body)
	}
	rep.must(403, "POST", "/api/v1/support-grants", map[string]any{"hours": 2})
	g := e.must(201, "POST", "/api/v1/support-grants", map[string]any{"hours": 2, "note": "tiket #42"}).JSON
	start["grant"] = get(g, "grant", "id")
	if r := host("GET", "/_rangka/support-grants?org=kopi-senja", nil); r.Status != 200 || len(r.JSON["data"].([]any)) != 1 {
		t.Fatalf("host grants: %d %s", r.Status, r.Body)
	}
	// the public never reaches the host's endpoints
	if r := e.do("POST", "/_rangka/impersonations", start); r.Status != 404 {
		t.Fatalf("public: %d", r.Status)
	}
	start["writes"] = true
	if r := host("POST", "/_rangka/impersonations", start); r.Status != 403 || errCode(r) != "support_writes_not_granted" {
		t.Fatalf("writes beyond the grant: %d %s", r.Status, r.Body)
	}
	start["writes"] = false
	start["email"] = "ceo@saga.co.id"
	if r := host("POST", "/_rangka/impersonations", start); r.Status != 403 || errCode(r) != "impersonation_target" {
		t.Fatalf("the owner: %d %s", r.Status, r.Body)
	}
	start["email"] = "rep@saga.co.id"
	r := host("POST", "/_rangka/impersonations", start)
	if r.Status != 201 || !strings.Contains(r.JSON["link"].(string), "#/masuk/dukungan?k=") {
		t.Fatalf("start: %d %s", r.Status, r.Body)
	}
	code, impID := r.JSON["code"].(string), get(r.JSON, "impersonation", "id").(string)

	sup := &env{t: t, s: e.s, ts: e.ts}
	sup.jar, _ = cookiejar.New(nil)
	sup.must(200, "POST", "/auth/impersonation", map[string]any{"code": code})
	if r := sup.must(401, "POST", "/auth/impersonation", map[string]any{"code": code}); errCode(r) != "impersonation_code_invalid" {
		t.Fatalf("code reused: %s", r.Body)
	}
	me := sup.must(200, "GET", "/auth/me", nil).JSON
	if get(me, "user", "email") != "rep@saga.co.id" || get(me, "impersonation", "by_kind") != "support" || get(me, "impersonation", "by_email") != "dukungan@zafdoz.ai" {
		t.Fatalf("support me: %v", me)
	}
	sup.must(200, "GET", "/api/v1/r/deal/DEAL-00012", nil)
	sup.must(403, "GET", "/api/v1/r/deal/DEAL-00011", nil)
	if r := sup.must(403, "PATCH", "/api/v1/r/deal/DEAL-00012", map[string]any{"contact_person": "x"}); errCode(r) != "impersonation_read_only" {
		t.Fatalf("support write: %s", r.Body)
	}
	// the member's own session list does not show the support session; the owner and the member are told
	if s := rep.must(200, "GET", "/api/v1/me/sessions", nil).JSON["sessions"].([]any); len(s) != 1 {
		t.Fatalf("member sessions: %v", s)
	}
	if n := e.scalarOf(`select count(*) from rk_notices n join rk_users u on u.id = n.user_id where u.email = 'ceo@saga.co.id' and n.kind = 'kernel.auth.impersonation_started'`); n.(int64) != 1 {
		t.Fatalf("owner notice: %v", n)
	}
	if n := e.scalarOf(`select count(*) from rk_audit where kind = 'impersonation.started' and actor = 'dukungan@zafdoz.ai' and data->>'grant' = $1`, start["grant"]); n.(int64) != 1 {
		t.Fatalf("support started: %v", n)
	}
	// the owner sees it and revoking the grant ends the session
	if l := e.must(200, "GET", "/api/v1/impersonations?active=true", nil).JSON["data"].([]any); len(l) != 1 || get(l, 0, "id") != impID {
		t.Fatalf("owner list: %v", l)
	}
	e.must(204, "DELETE", "/api/v1/support-grants/"+start["grant"].(string), nil)
	sup.must(401, "GET", "/auth/me", nil)
	if v := e.scalarOf("select end_reason from rk_impersonations where id = $1", impID); v != "grant_revoked" {
		t.Fatalf("end reason: %v", v)
	}
	if r := host("POST", "/_rangka/impersonations", start); r.Status != 403 || errCode(r) != "support_not_granted" {
		t.Fatalf("after revoke: %d %s", r.Status, r.Body)
	}
}
