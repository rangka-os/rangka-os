package server

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// rawEvents streams /api/v1/events for u and sends every event as {event, data}.
func rawEvents(t *testing.T, u *env) <-chan map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", u.ts.URL+"/api/v1/events", nil)
	res, err := (&http.Client{Jar: u.jar}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	ch := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(res.Body)
		ev := ""
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				ev = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				var m map[string]any
				json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m)
				ch <- map[string]any{"event": ev, "data": m}
			}
		}
	}()
	return ch
}

// waitEvent returns the first event of kind whose data passes ok, failing after 10 s.
func waitEvent(t *testing.T, ch <-chan map[string]any, kind string, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case m := <-ch:
			d, _ := m["data"].(map[string]any)
			if m["event"] == kind && (ok == nil || ok(d)) {
				return d
			}
		case <-deadline:
			t.Fatalf("no %s event", kind)
		}
	}
}

// noEvent fails when an event of kind arrives within d.
func noEvent(t *testing.T, ch <-chan map[string]any, kind string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case m := <-ch:
			if m["event"] == kind {
				t.Fatalf("unexpected %s event: %v", kind, m["data"])
			}
		case <-deadline:
			return
		}
	}
}

func timelineOf(t *testing.T, u *env, model, name, q string) (entries []map[string]any, next any) {
	t.Helper()
	r := u.must(200, "GET", "/api/v1/r/"+model+"/"+name+"/timeline"+q, nil).JSON
	for _, x := range r["data"].([]any) {
		entries = append(entries, x.(map[string]any))
	}
	return entries, r["next"]
}

func rowsAsMaps(j map[string]any) []map[string]any {
	var out []map[string]any
	l, _ := j["data"].([]any)
	for _, x := range l {
		out = append(out, x.(map[string]any))
	}
	return out
}

func tlKind(entries []map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, x := range entries {
		if x["kind"] == kind {
			out = append(out, x)
		}
	}
	return out
}

// Contract 0105 over HTTP and SSE: notices in the timeline are the caller's own only; approving a held invoice
// reaches another viewer as a record event naming the draft it was (was) and an approval event, a comment as a
// content-free timeline event, and a member who cannot read the record gets neither; MCP reads the same list.
func TestTimelineAPI(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	draft := rep.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 4}}}).JSON["name"].(string)
	apID := get(rep.must(202, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{"force": true}).JSON, "approval", "id").(string)

	// notices: the manager and the owner each see their own request notice, the requester none
	mgrTL, _ := timelineOf(t, mgr, "sales_invoice", draft, "")
	ownerTL, _ := timelineOf(t, owner, "sales_invoice", draft, "")
	repTL, _ := timelineOf(t, rep, "sales_invoice", draft, "")
	mn, on := tlKind(mgrTL, "notice"), tlKind(ownerTL, "notice")
	if len(mn) != 1 || len(on) != 1 || len(tlKind(repTL, "notice")) != 0 {
		t.Fatalf("notices: manager %v owner %v rep %v", mn, on, tlKind(repTL, "notice"))
	}
	mInbox, _ := inbox(t, mgr, "")
	if get(mn[0], "notice", "id") != get(mInbox[0].(map[string]any), "id") || get(mn[0], "notice", "id") == get(on[0], "notice", "id") ||
		get(mn[0], "notice", "title") != draft+" menunggu persetujuanmu" || get(mn[0], "notice", "mail") != nil {
		t.Fatalf("manager's notice entry %v, inbox %v, owner's %v", mn[0], mInbox[0], on[0])
	}
	for _, x := range append(mgrTL, ownerTL...) { // never another member's notice, never recipients
		b, _ := json.Marshal(x)
		if strings.Contains(string(b), "rep2@") || strings.Contains(string(b), `"to"`) {
			t.Fatalf("entry leaks recipients: %s", b)
		}
	}
	if len(tlKind(repTL, "approval")) != 1 || get(tlKind(repTL, "approval")[0], "approval", "event") != "requested" {
		t.Fatalf("rep's approval entries: %v", tlKind(repTL, "approval"))
	}
	// the record's read rule gates the whole list, as GET does
	if st := rep2.do("GET", "/api/v1/r/sales_invoice/"+draft, nil).Status; rep2.do("GET", "/api/v1/r/sales_invoice/"+draft+"/timeline", nil).Status != st {
		t.Fatalf("rep2: GET %d, timeline differs", st)
	}
	if r := rep.do("GET", "/api/v1/r/sales_invoice/"+draft+"/timeline?before=bm9wZQ", nil); r.Status != 400 {
		t.Fatalf("forged cursor: %d %s", r.Status, r.Body)
	}

	// another session watches; the manager approves
	watch := rawEvents(t, rep)
	time.Sleep(200 * time.Millisecond) // the stream is subscribed before the write
	d := mgr.must(200, "POST", "/api/v1/approvals/"+apID+"/approve", nil).JSON
	num := get(d, "record", "name").(string)
	waitEvent(t, watch, "approval", func(m map[string]any) bool { return m["id"] == apID && m["state"] == "approved" })
	rv := waitEvent(t, watch, "record", func(m map[string]any) bool { return m["op"] == "submitted" })
	if rv["name"] != num || rv["was"] != draft {
		t.Fatalf("record event: %v (number %s, draft %s)", rv, num, draft)
	}
	repTL, _ = timelineOf(t, rep, "sales_invoice", num, "")
	var decided, decidedNotice bool
	for _, x := range repTL {
		if x["id"] == "ad:"+apID && get(x, "approval", "event") == "approved" && get(x, "approval", "by") == "manager@kopisenja.id" {
			decided = true
		}
		if x["kind"] == "notice" && get(x, "notice", "kind") == "kernel.approval.decided" {
			decidedNotice = true
		}
	}
	if !decided || !decidedNotice || len(tlKind(repTL, "status")) != 1 {
		t.Fatalf("rep's timeline after the approval: %v", repTL)
	}

	// a comment: a content-free timeline event to readers
	ownerWatch := rawEvents(t, owner)
	time.Sleep(200 * time.Millisecond)
	rep.must(201, "POST", "/api/v1/r/sales_invoice/"+num+"/comments", map[string]any{"body": "terima kasih"})
	tv := waitEvent(t, ownerWatch, "timeline", func(m map[string]any) bool { return m["name"] == num })
	if len(tv) != 2 || tv["model"] != "sales_invoice" {
		t.Fatalf("timeline event carries more than the record: %v", tv)
	}
	// paging over HTTP gives the same list
	full, next := timelineOf(t, owner, "sales_invoice", num, "?limit=100")
	if next != nil {
		t.Fatalf("one page expected, next %v", next)
	}
	var paged []map[string]any
	q := "?limit=2"
	for i := 0; i < 50; i++ {
		p, nx := timelineOf(t, owner, "sales_invoice", num, q)
		paged = append(paged, p...)
		if nx == nil {
			break
		}
		q = "?limit=2&before=" + nx.(string)
	}
	if len(paged) != len(full) {
		t.Fatalf("paged %d entries, one page %d", len(paged), len(full))
	}
	for i := range full {
		if paged[i]["id"] != full[i]["id"] {
			t.Fatalf("entry %d: %v vs %v", i, paged[i]["id"], full[i]["id"])
		}
	}
	// MCP reads the same list for the same caller, the caller's own notices included
	tl := call(mgr, "rangka_record_timeline", map[string]any{"model": "sales_invoice", "name": num, "limit": 100})
	mcpNotices := 0
	for _, x := range tl["data"].([]any) {
		if x.(map[string]any)["kind"] == "notice" {
			mcpNotices++
		}
	}
	if len(tl["data"].([]any)) == 0 || mcpNotices == 0 {
		t.Fatalf("MCP timeline: %v", tl)
	}
	// a token minted for the member API or the host's secrets holds no inbox: no notice entries over REST or MCP, and
	// rangka_notices reads nothing (review L3)
	if ownTL, _ := timelineOf(t, owner, "sales_invoice", num, ""); len(tlKind(ownTL, "notice")) == 0 {
		t.Fatalf("owner holds no notice on %s, so the scoped-token checks below would prove nothing", num)
	}
	for _, scope := range []string{auth.ScopeMembersWrite, "secrets:host"} {
		tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "host-" + scope, "scopes": []any{scope}}).JSON["token"].(string)
		h := &env{t: t, ts: e.ts, token: tok}
		r := h.do("GET", "/api/v1/r/sales_invoice/"+num+"/timeline", nil)
		if scope == auth.ScopeMembersWrite { // records are out of this token's reach altogether (scope_limited)
			if r.Status != 403 {
				t.Fatalf("%s token: timeline answered %d, want 403", scope, r.Status)
			}
			continue
		}
		if r.Status != 200 { // the host's token reads records: it must get the timeline, without the owner's notices
			t.Fatalf("%s token: timeline answered %d, want 200 without notices", scope, r.Status)
		}
		if n := len(tlKind(rowsAsMaps(r.JSON), "notice")); n != 0 {
			t.Fatalf("%s token: %d notice entries over REST", scope, n)
		}
		for _, tool := range []string{"rangka_record_timeline", "rangka_notices"} {
			r := h.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call",
				"params": map[string]any{"name": tool, "arguments": map[string]any{"model": "sales_invoice", "name": num}}})
			if r.Status != 200 || strings.Contains(string(r.Body), `"isError":true`) {
				t.Fatalf("%s token: %s answered %d %s, want a result without notices", scope, tool, r.Status, r.Body)
			}
			if strings.Contains(string(r.Body), `\"kind\":\"notice\"`) || strings.Contains(string(r.Body), "ntc_") {
				t.Fatalf("%s token: %s reads the owner's notices: %s", scope, tool, r.Body)
			}
		}
	}
	_ = e
}

// A member who may not read a record gets none of its timeline events (the record event's filter).
func TestTimelineEventFiltered(t *testing.T) {
	_, owner, _, rep, rep2 := approvalEnv(t, nil)
	// DEAL-00011 is rep's (USR-003): rep2 may not read it
	if st := rep2.do("GET", "/api/v1/r/deal/DEAL-00011", nil).Status; st != 403 {
		t.Fatalf("rep2 reads DEAL-00011: %d", st)
	}
	other, mine := rawEvents(t, rep2), rawEvents(t, owner)
	time.Sleep(200 * time.Millisecond)
	rep.must(201, "POST", dealPath, map[string]any{"body": "cek stok"})
	waitEvent(t, mine, "timeline", func(m map[string]any) bool { return m["name"] == "DEAL-00011" })
	// an attachment too, and it is in the timeline with its record's uid
	att := rep.upload("/api/v1/r/deal/DEAL-00011/attachments", "foto.png", []byte("\x89PNG\r\n\x1a\nxx")).JSON
	waitEvent(t, mine, "timeline", func(m map[string]any) bool { return m["name"] == "DEAL-00011" })
	noEvent(t, other, "timeline", 700*time.Millisecond)
	tl, _ := timelineOf(t, owner, "deal", "DEAL-00011", "")
	if a := tlKind(tl, "attachment"); len(a) != 1 || get(a[0], "attachment", "id") != att["id"] || get(a[0], "attachment", "filename") != "foto.png" {
		t.Fatalf("attachment entries: %v", a)
	}
	if c := tlKind(tl, "comment"); len(c) != 1 || get(c[0], "comment", "body") != "cek stok" {
		t.Fatalf("comment entries: %v", c)
	}
}
