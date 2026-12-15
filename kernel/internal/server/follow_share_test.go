package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Follow, tags and share a record with a person (contract 0151). DEAL-00011 belongs to USR-003 (rep, "Sari"); sales
// reps read and write only their own deals, so rep2 ("Budi") may not read it, the sales manager and the owner may.
// ACT-00043 is Sari's activity on that deal.

const deal11 = "/api/v1/r/deal/DEAL-00011"

// mcpTry calls a tool and answers its result, or the error text when the tool failed.
func mcpTry(e *env, name string, args map[string]any) (map[string]any, string) {
	e.t.Helper()
	res := rpc(e, 9, "tools/call", map[string]any{"name": name, "arguments": args})
	text, _ := get(res, "content", 0, "text").(string)
	if res["isError"] == true {
		return nil, text
	}
	var out map[string]any
	json.Unmarshal([]byte(text), &out)
	return out, ""
}

func recNames(r *resp) map[string]bool {
	out := map[string]bool{}
	for _, x := range rowsOf(r) {
		out[x.(map[string]any)["name"].(string)] = true
	}
	return out
}

// A share opens exactly the shared record: its read and comments, then its write; never the list, search, aggregate,
// pivot, export, Terkait, history, timeline, attachments, prints or the records it links, over REST and MCP. Revoking
// closes it on the next request; a member leaving loses it.
func TestShareExactRecord(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, ownActivities)
	clock(e)
	rep2ID := userID(t, e, "rep2@kopisenja.id")
	assertDenied(t, rep2.do("GET", deal11, nil), "deal", "read")
	before := map[string]any{}
	for _, p := range []string{"/api/v1/aggregate/deal?fn=count,sum:value", "/api/v1/pivot/deal?rows=stage&values=count"} {
		before[p] = string(rep2.must(200, "GET", p, nil).Body)
	}
	listBefore := recNames(rep2.must(200, "GET", "/api/v1/r/deal?limit=200", nil))

	// who may share: the rep writes her own deal; rep2 and a stranger id are refused with one answer
	if r := rep.do("POST", deal11+"/shares", map[string]any{"user": 987654, "access": "read"}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "share_refused" {
		t.Fatalf("stranger: %d %s", r.Status, r.Body)
	}
	if r := rep.do("POST", deal11+"/shares", map[string]any{"user": rep2ID, "access": "admin"}); r.Status != 422 {
		t.Fatalf("bad access: %d %s", r.Status, r.Body)
	}
	sh := rep.must(201, "POST", deal11+"/shares", map[string]any{"user": rep2ID, "access": "read"}).JSON
	id := sh["id"].(string)
	if !strings.HasPrefix(id, "shr_") || sh["access"] != "read" || get(sh, "user", "name") != "Budi" || get(sh, "shared_by", "name") != "Sari" || sh["can_revoke"] != true {
		t.Fatalf("share: %v", sh)
	}
	ns := noticesOfKind(t, rep2, "kernel.share.granted")
	if len(ns) != 1 || ns[0]["title"] != "Sari membagikan DEAL-00011 denganmu" || ns[0]["text"] != "Kamu bisa melihat DEAL-00011." || ns[0]["link"] != "/app/#/r/deal/DEAL-00011" {
		t.Fatalf("share notice: %v", ns)
	}
	if a := auditKinds(t, e, "share.granted"); len(a) != 1 || a[0]["target"] != "deal/DEAL-00011" {
		t.Fatalf("audit: %v", a)
	}

	// the record itself, its comments, its follow and tags; the shares list shows the holder only their own
	rec := rep2.must(200, "GET", deal11, nil).JSON
	if rec["deal_name"] != "Paket catering kantor Desember" {
		t.Fatalf("shared record: %v", rec)
	}
	rep2.must(200, "GET", deal11+"/comments", nil)
	rep2.must(201, "POST", deal11+"/comments", map[string]any{"body": "Saya bantu cek."})
	rep2.must(200, "GET", deal11+"/tags", nil)
	if l := rep2.must(200, "GET", deal11+"/shares", nil).JSON; len(l["data"].([]any)) != 0 || l["can_share"] != false || l["mine"] != "read" || l["mine_id"] != id {
		t.Fatalf("holder's shares view: %v", l)
	}
	if r := rep2.do("POST", deal11+"/shares", map[string]any{"user": userID(t, e, "manager@kopisenja.id"), "access": "read"}); r.Status != 403 {
		t.Fatalf("a holder re-shares: %d %s", r.Status, r.Body)
	}
	assertDenied(t, rep2.do("PATCH", deal11, map[string]any{"notes": "x"}), "deal", "write")
	if r := rep2.do("PUT", deal11+"/tags", map[string]any{"tags": []any{"vip"}}); r.Status != 403 {
		t.Fatalf("read share tags: %d %s", r.Status, r.Body)
	}

	// nothing else: no set reads, nothing linked, no history, timeline, attachments, print or Terkait
	if got := recNames(rep2.must(200, "GET", "/api/v1/r/deal?limit=200", nil)); got["DEAL-00011"] || len(got) != len(listBefore) {
		t.Fatalf("list after share: %v (before %v)", got, listBefore)
	}
	if got := recNames(rep2.must(200, "GET", "/api/v1/r/deal?q=catering", nil)); got["DEAL-00011"] {
		t.Fatalf("search finds the shared record: %v", got)
	}
	for p, b := range before {
		if got := string(rep2.must(200, "GET", p, nil).Body); got != b {
			t.Fatalf("%s changed by the share:\n%s\n%s", p, b, got)
		}
	}
	if r := rep2.do("GET", "/api/v1/export/r/deal?format=csv", nil); r.Status == 200 && strings.Contains(string(r.Body), "DEAL-00011") {
		t.Fatalf("export has the shared record")
	}
	for _, p := range []string{"/links", "/versions", "/timeline", "/attachments", "/print"} {
		if r := rep2.do("GET", deal11+p, nil); r.Status != 403 {
			t.Fatalf("%s through a share: %d %s", p, r.Status, r.Body)
		}
	}
	assertDenied(t, rep2.do("GET", "/api/v1/r/activity/ACT-00043", nil), "activity", "read") // links the shared deal
	if got := recNames(rep2.must(200, "GET", "/api/v1/r/activity?filter="+urlq("deal == 'DEAL-00011'"), nil)); len(got) != 0 {
		t.Fatalf("activities of the shared deal: %v", got)
	}
	assertDenied(t, rep2.do("GET", "/api/v1/r/deal/DEAL-00012", nil), "deal", "read") // another deal
	assertDenied(t, rep2.do("DELETE", deal11, nil), "deal", "delete")

	// MCP: the record, and none of the rest
	tok := rep2.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	m := &env{t: t, ts: e.ts, token: tok}
	if r, msg := mcpTry(m, "rangka_get_record", map[string]any{"model": "deal", "name": "DEAL-00011"}); r == nil || r["deal_name"] != "Paket catering kantor Desember" {
		t.Fatalf("MCP get through a share: %v %s", r, msg)
	}
	if r, _ := mcpTry(m, "rangka_query", map[string]any{"model": "deal", "limit": 200}); strings.Contains(jsonText(r), "DEAL-00011") {
		t.Fatalf("MCP query has the shared deal: %v", r)
	}
	if r, _ := mcpTry(m, "rangka_pivot", map[string]any{"model": "deal", "rows": []any{"stage"}, "values": []any{"sum:value"}}); strings.Contains(jsonText(r), "28000000") {
		t.Fatalf("MCP pivot sums the shared deal: %v", r)
	}
	for _, tool := range []string{"rangka_links", "rangka_record_versions", "rangka_record_timeline"} {
		if r, _ := mcpTry(m, tool, map[string]any{"model": "deal", "name": "DEAL-00011"}); r != nil {
			t.Fatalf("%s through a share: %v", tool, r)
		}
	}
	if r, _ := mcpTry(m, "rangka_shared", map[string]any{}); len(r["data"].([]any)) != 1 || get(r, "data", 0, "record") != "DEAL-00011" ||
		get(r, "data", 0, "title") != "Paket catering kantor Desember" {
		t.Fatalf("rangka_shared: %v", r)
	}
	if l := rep2.must(200, "GET", "/api/v1/shared", nil).JSON; len(l["data"].([]any)) != 1 || get(l, "data", 0, "access") != "read" {
		t.Fatalf("shared with me: %v", l)
	}

	// write: the same person's access changes (200), and the record can be changed, nothing else
	if r := rep.must(200, "POST", deal11+"/shares", map[string]any{"user": rep2ID, "access": "write"}).JSON; r["id"] != id || r["access"] != "write" {
		t.Fatalf("access changed: %v", r)
	}
	if got := rep2.must(200, "PATCH", deal11, map[string]any{"notes": "Dicek Budi"}).JSON; got["notes"] != "Dicek Budi" {
		t.Fatalf("write through a share: %v", got)
	}
	rep2.must(200, "PUT", deal11+"/tags", map[string]any{"tags": []any{"Dibantu"}})
	assertDenied(t, rep2.do("PATCH", "/api/v1/r/deal/DEAL-00012", map[string]any{"notes": "x"}), "deal", "write")
	assertDenied(t, rep2.do("DELETE", deal11, nil), "deal", "delete")

	// RLS (a plain database role, as a hosted install connects): another organisation's session sees no share, follow
	// or tag row, and cannot write one into this organisation
	rep2.must(200, "PUT", deal11+"/follow", nil)
	plain := plainPool(t, e)
	for org, want := range map[string]int64{"org-lain": 0, "kopi-senja": 1} {
		ctx := pg.WithOrg(context.Background(), org)
		for _, tbl := range []string{"rk_shares", "rk_record_tags", "rk_follows"} {
			res, err := plain.Query(ctx, "select count(*) from "+tbl)
			if err != nil || res.Rows[0][0].(int64) != want {
				t.Fatalf("%s seen from %s: %v %v", tbl, org, res, err)
			}
		}
	}
	if _, err := plain.Exec(pg.WithOrg(context.Background(), "org-lain"), `insert into rk_shares (id, org_id, model, record, user_id, access, shared_by)
		values ('shr_x', 'kopi-senja', 'deal', 'DEAL-00012', $1, 'write', 'x')`, rep2ID); err == nil {
		t.Fatalf("another org wrote a share into kopi-senja")
	}

	// revoke: the next request is refused, the row stays as a record of who had access
	rv := rep.must(200, "DELETE", deal11+"/shares/"+id, nil).JSON
	if rv["revoked_at"] == nil {
		t.Fatalf("revoked: %v", rv)
	}
	assertDenied(t, rep2.do("GET", deal11, nil), "deal", "read")
	if r, _ := mcpTry(m, "rangka_get_record", map[string]any{"model": "deal", "name": "DEAL-00011"}); r != nil {
		t.Fatalf("MCP after revoke: %v", r)
	}
	rep.must(409, "DELETE", deal11+"/shares/"+id, nil)
	res, _ := e.s.DB.Query(context.Background(), "select revoked_by from rk_shares where id = $1", id)
	if len(res.Rows) != 1 || res.Rows[0][0] != "rep@kopisenja.id" {
		t.Fatalf("revoked row: %v", res.Rows)
	}

	// the holder gives it back; a member who leaves loses theirs
	id2 := owner.must(201, "POST", deal11+"/shares", map[string]any{"user": rep2ID, "access": "read"}).JSON["id"].(string)
	rep2.must(200, "DELETE", deal11+"/shares/"+id2, nil)
	owner.must(201, "POST", deal11+"/shares", map[string]any{"user": rep2ID, "access": "read"})
	mgr.must(200, "GET", deal11+"/shares", nil)
	if err := auth.RemoveMember(context.Background(), e.s.DB, "kopi-senja", rep2ID); err != nil {
		t.Fatal(err)
	}
	res, _ = e.s.DB.Query(context.Background(), "select count(*) from rk_shares where user_id = $1 and revoked_at is null", rep2ID)
	if res.Rows[0][0].(int64) != 0 {
		t.Fatalf("a leaving member keeps a share")
	}
}

// ownActivities lets sales reps read only their own activities, so Sari's activity on her deal is closed to Budi.
func ownActivities(apps, _ string) {
	p := filepath.Join(apps, "crm", "models", "activity.rk")
	b, _ := os.ReadFile(p)
	b = append(b, []byte("permissions:\n  - {role: sales_rep, read: true, create: true, write: true, if: owner == user.name}\n  - {role: sales_manager, read: true, create: true, write: true}\n")...)
	os.WriteFile(p, b, 0o644)
}

// plainPool connects as a fresh NOSUPERUSER role with rights on every table, so row-level security applies.
func plainPool(t *testing.T, e *env) *pg.Pool {
	t.Helper()
	ctx := context.Background()
	b := make([]byte, 4)
	rand.Read(b)
	role, pass := "rk_fs_"+hex.EncodeToString(b), "pw"+hex.EncodeToString(b)
	for _, s := range []string{"create role " + role + " login password '" + pass + "'", "grant usage on schema public to " + role,
		"grant all on all tables in schema public to " + role, "grant all on all sequences in schema public to " + role} {
		if _, err := e.s.DB.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(e.s.DB.Config().ConnString())
	u.User = url.UserPassword(role, pass)
	p, err := pg.NewPool(ctx, u.String(), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		e.s.DB.Exec(context.Background(), "drop owned by "+role)
		e.s.DB.Exec(context.Background(), "drop role if exists "+role)
	})
	return p
}

func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }

func urlq(s string) string {
	r := strings.NewReplacer(" ", "%20", "'", "%27", "=", "%3D")
	return r.Replace(s)
}

// A share of an invoice opens its own rows, never another invoice's: outlet staff of OUT-01 read an OUT-02 invoice
// shared with them, with its items, and still not the other OUT-02 invoice or its rows.
func TestShareChildRows(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	staffID := userID(t, owner, "staff@example.test")
	mk := func() string {
		return owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-02",
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 3}}}).JSON["name"].(string)
	}
	a, b := mk(), mk()
	assertDenied(t, staff.do("GET", "/api/v1/r/sales_invoice/"+a, nil), "sales_invoice", "read")
	owner.must(201, "POST", "/api/v1/r/sales_invoice/"+a+"/shares", map[string]any{"user": staffID, "access": "read"})
	got := staff.must(200, "GET", "/api/v1/r/sales_invoice/"+a, nil).JSON
	if items, _ := got["items"].([]any); len(items) != 1 {
		t.Fatalf("shared invoice rows: %v", got)
	}
	assertDenied(t, staff.do("GET", "/api/v1/r/sales_invoice/"+b, nil), "sales_invoice", "read")
	if l := recNames(staff.must(200, "GET", "/api/v1/r/sales_invoice?limit=200&children=1", nil)); l[a] || l[b] {
		t.Fatalf("list with children: %v", l)
	}
	if r := staff.do("GET", "/api/v1/r/sales_invoice_item", nil); r.Status == 200 && strings.Contains(string(r.Body), a) {
		t.Fatalf("child model list: %s", r.Body)
	}
	// filters that walk rows see none of the shared invoice's
	if l := recNames(staff.must(200, "GET", "/api/v1/r/sales_invoice?filter="+urlq("items.exists(i, i.qty == 3)"), nil)); l[a] || l[b] {
		t.Fatalf("filter over rows: %v", l)
	}
}

// Follow: a follower hears of changes and comments by others, never of their own, never twice when mentioned, and not
// after losing read access; at most 20 followers.
func TestFollowNotices(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	clock(e)
	if st := mgr.must(200, "PUT", deal11+"/follow", nil).JSON; st["following"] != true || st["followers"] != float64(1) {
		t.Fatalf("follow: %v", st)
	}
	owner.must(200, "PUT", deal11+"/follow", nil)
	rep.must(200, "PUT", deal11+"/follow", nil)
	assertDenied(t, rep2.do("PUT", deal11+"/follow", nil), "deal", "read")

	rep.must(200, "PATCH", deal11, map[string]any{"notes": "Harga final"})
	ns := noticesOfKind(t, mgr, "kernel.follow.changed")
	if len(ns) != 1 || ns[0]["title"] != "Sari mengubah DEAL-00011" || ns[0]["text"] != "Buka DEAL-00011 untuk melihat perubahannya." || ns[0]["link"] != "/app/#/r/deal/DEAL-00011" {
		t.Fatalf("change notice: %v", ns)
	}
	if strings.Contains(jsonText(ns), "Harga final") {
		t.Fatalf("a change notice carries a value")
	}
	if ns := noticesOfKind(t, rep, "kernel.follow.changed"); len(ns) != 0 {
		t.Fatalf("the writer was told: %v", ns)
	}

	// a comment mentioning the manager: the mention for him, the follow notice for the owner, nothing for the author
	mgrID := userID(t, e, "manager@kopisenja.id")
	rep.must(201, "POST", deal11+"/comments", map[string]any{"body": "Tolong cek @[Manajer](user:" + itoa(int(mgrID)) + ")"})
	if ns := noticesOfKind(t, mgr, "kernel.follow.commented"); len(ns) != 0 {
		t.Fatalf("mentioned follower told twice: %v", ns)
	}
	ns = noticesOfKind(t, owner, "kernel.follow.commented")
	if len(ns) != 1 || ns[0]["title"] != "Sari berkomentar di DEAL-00011" || !strings.Contains(ns[0]["text"].(string), "Tolong cek @Manajer") {
		t.Fatalf("comment notice: %v", ns)
	}
	if ns := noticesOfKind(t, rep, "kernel.follow.commented"); len(ns) != 0 {
		t.Fatalf("the author was told: %v", ns)
	}

	// rep2 follows through a share; after the revoke she hears nothing more
	rep2ID := userID(t, e, "rep2@kopisenja.id")
	sid := rep.must(201, "POST", deal11+"/shares", map[string]any{"user": rep2ID, "access": "read"}).JSON["id"].(string)
	rep2.must(200, "PUT", deal11+"/follow", nil)
	mgr.must(200, "PATCH", deal11, map[string]any{"notes": "Disetujui"})
	if ns := noticesOfKind(t, rep2, "kernel.follow.changed"); len(ns) != 1 || ns[0]["title"] != "Manajer mengubah DEAL-00011" {
		t.Fatalf("share holder's notice: %v", ns)
	}
	rep.must(200, "DELETE", deal11+"/shares/"+sid, nil)
	mgr.must(200, "PATCH", deal11, map[string]any{"notes": "Dikirim"})
	if ns := noticesOfKind(t, rep2, "kernel.follow.changed"); len(ns) != 1 {
		t.Fatalf("told after losing access: %v", ns)
	}
	if st := mgr.must(200, "DELETE", deal11+"/follow", nil).JSON; st["following"] != false {
		t.Fatalf("unfollow: %v", st)
	}

	// the cap: 20 followers
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if _, err := e.s.DB.Exec(ctx, "insert into rk_follows (org_id, model, record, user_id) values ('kopi-senja', 'deal', 'DEAL-00012', $1)", int64(900000+i)); err != nil {
			t.Fatal(err)
		}
	}
	if r := mgr.do("PUT", "/api/v1/r/deal/DEAL-00012/follow", nil); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "too_many_followers" {
		t.Fatalf("21st follower: %d %s", r.Status, r.Body)
	}
}

// Tags: normalised, limited, write-gated; tag= filters the list, the aggregate (count and sum), the pivot, the export
// and MCP queries; tags=1 adds the page's tags; GET /tags suggests the organisation's.
func TestTagsFilter(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	clock(e)
	got := rep.must(200, "PUT", deal11+"/tags", map[string]any{"tags": []any{" VIP ", "garansi   1", "vip"}}).JSON
	if jsonText(got["data"]) != `["garansi 1","vip"]` || got["can_edit"] != true {
		t.Fatalf("tags: %v", got)
	}
	for _, c := range []struct {
		tags []any
		code string
	}{{[]any{"a/b"}, "bad_tag"}, {[]any{strings.Repeat("x", 33)}, "bad_tag"}, {[]any{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11"}, "too_many_tags"}} {
		if r := rep.do("PUT", deal11+"/tags", map[string]any{"tags": c.tags}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != c.code {
			t.Fatalf("%v: %d %s", c.tags, r.Status, r.Body)
		}
	}
	assertDenied(t, rep2.do("PUT", deal11+"/tags", map[string]any{"tags": []any{"x"}}), "deal", "read")
	assertDenied(t, rep2.do("GET", deal11+"/tags", nil), "deal", "read")
	owner.must(200, "PUT", "/api/v1/r/deal/DEAL-00012/tags", map[string]any{"tags": []any{"garansi 1"}})
	if a := auditKinds(t, e, "tags.changed"); len(a) != 2 {
		t.Fatalf("audit: %v", a)
	}

	// the list, its tags and the filter
	if l := recNames(mgr.must(200, "GET", "/api/v1/r/deal?tag=vip", nil)); len(l) != 1 || !l["DEAL-00011"] {
		t.Fatalf("tag=vip: %v", l)
	}
	if l := recNames(mgr.must(200, "GET", "/api/v1/r/deal?tag=garansi%201", nil)); len(l) != 2 {
		t.Fatalf("tag=garansi 1: %v", l)
	}
	if l := recNames(mgr.must(200, "GET", "/api/v1/r/deal?tag=vip,garansi%201", nil)); len(l) != 1 || !l["DEAL-00011"] {
		t.Fatalf("both tags: %v", l)
	}
	mgr.must(400, "GET", "/api/v1/r/deal?tag=a/b", nil)
	lt := mgr.must(200, "GET", "/api/v1/r/deal?tag=garansi%201&tags=1", nil).JSON
	if jsonText(get(lt, "tags", "DEAL-00011")) != `["garansi 1","vip"]` || jsonText(get(lt, "tags", "DEAL-00012")) != `["garansi 1"]` {
		t.Fatalf("tags=1: %v", lt["tags"])
	}
	if _, has := mgr.must(200, "GET", "/api/v1/r/deal", nil).JSON["tags"]; has {
		t.Fatalf("a list without tags=1 answers as before")
	}

	// aggregates count and sum only the tagged records
	agg := mgr.must(200, "GET", "/api/v1/aggregate/deal?tag=vip&fn=count,sum:value", nil).JSON
	if jsonText(agg["values"]) != `{"count":1,"sum:value":28000000}` {
		t.Fatalf("aggregate tag=vip: %v", agg)
	}
	agg = mgr.must(200, "GET", "/api/v1/aggregate/deal?tag=garansi%201&fn=count,sum:value&group=stage", nil).JSON
	if jsonText(agg["values"]) != `{"count":2,"sum:value":40500000}` || len(agg["groups"].([]any)) != 2 {
		t.Fatalf("aggregate tag=garansi 1: %v", agg)
	}
	piv := mgr.must(200, "GET", "/api/v1/pivot/deal?rows=stage&values=sum:value&tag=vip", nil).JSON
	if !strings.Contains(jsonText(piv), "28000000") || strings.Contains(jsonText(piv), "12500000") {
		t.Fatalf("pivot tag=vip: %v", piv)
	}
	exp := mgr.must(200, "GET", "/api/v1/export/r/deal?format=csv&tag=vip", nil)
	if !strings.Contains(string(exp.Body), "DEAL-00011") || strings.Contains(string(exp.Body), "DEAL-00012") {
		t.Fatalf("export tag=vip:\n%s", exp.Body)
	}
	tok := mgr.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	m := &env{t: t, ts: e.ts, token: tok}
	if r := call(m, "rangka_query", map[string]any{"model": "deal", "tag": "vip"}); r["total"] != float64(1) {
		t.Fatalf("MCP query tag: %v", r)
	}
	call(m, "rangka_tags_set", map[string]any{"model": "deal", "name": "DEAL-00012", "tags": []any{}})
	if l := recNames(mgr.must(200, "GET", "/api/v1/r/deal?tag=garansi%201", nil)); len(l) != 1 {
		t.Fatalf("after clearing DEAL-00012: %v", l)
	}
	if r := call(m, "rangka_follow", map[string]any{"model": "deal", "name": "DEAL-00012", "follow": true}); r["following"] != true {
		t.Fatalf("MCP follow: %v", r)
	}

	// suggestions: the organisation's tags on models the caller may read
	if s := mgr.must(200, "GET", "/api/v1/tags", nil).JSON; jsonText(s["data"]) != `["garansi 1","vip"]` {
		t.Fatalf("tags: %v", s)
	}
	if s := mgr.must(200, "GET", "/api/v1/tags?model=deal&q=gar", nil).JSON; jsonText(s["data"]) != `["garansi 1"]` {
		t.Fatalf("tags q: %v", s)
	}
}

// Submit renames, merges and deletes carry or drop follows, tags and shares.
func TestFollowShareLifecycle(t *testing.T) {
	e, owner, mgr, _, rep2 := approvalEnv(t, nil)
	clock(e)
	rep2ID := userID(t, e, "rep2@kopisenja.id")
	draft := owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	mgr.must(200, "PUT", "/api/v1/r/sales_invoice/"+draft+"/follow", nil)
	owner.must(200, "PUT", "/api/v1/r/sales_invoice/"+draft+"/tags", map[string]any{"tags": []any{"vip"}})
	owner.must(201, "POST", "/api/v1/r/sales_invoice/"+draft+"/shares", map[string]any{"user": rep2ID, "access": "read"})
	named := owner.must(200, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{"force": true}).JSON["name"].(string)
	if named == draft {
		t.Fatalf("not renamed")
	}
	ctx := context.Background()
	for _, tbl := range []string{"rk_follows", "rk_record_tags", "rk_shares"} {
		res, _ := e.s.DB.Query(ctx, "select count(*) from "+tbl+" where record = $1", named)
		if res.Rows[0][0].(int64) != 1 {
			t.Fatalf("%s did not follow the submit to %s", tbl, named)
		}
	}
	if ns := noticesOfKind(t, mgr, "kernel.follow.changed"); len(ns) != 1 || ns[0]["title"] != "Dede Kurniawan mengajukan "+named {
		t.Fatalf("submit notice: %v", ns)
	}

	// a deleted record takes its rows with it
	lead := owner.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Coba", "phone": "+6281200000001"}).JSON["name"].(string)
	owner.must(200, "PUT", "/api/v1/r/lead/"+lead+"/tags", map[string]any{"tags": []any{"vip"}})
	owner.must(200, "PUT", "/api/v1/r/lead/"+lead+"/follow", nil)
	owner.must(201, "POST", "/api/v1/r/lead/"+lead+"/shares", map[string]any{"user": rep2ID, "access": "write"})
	owner.must(204, "DELETE", "/api/v1/r/lead/"+lead, nil)
	for _, tbl := range []string{"rk_follows", "rk_record_tags", "rk_shares"} {
		res, _ := e.s.DB.Query(ctx, "select count(*) from "+tbl+" where record = $1", lead)
		if res.Rows[0][0].(int64) != 0 {
			t.Fatalf("%s kept rows of a deleted record", tbl)
		}
	}
	_ = rep2
}
