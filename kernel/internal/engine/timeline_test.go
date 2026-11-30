package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// timelineAll pages through a's timeline of model/name with limit, following next, and returns every entry.
func timelineAll(t *testing.T, e *Engine, a Actor, model, name string, limit int) (all []TimelineEntry, pages int) {
	t.Helper()
	before := ""
	for {
		p, err := e.Timeline(context.Background(), a, model, name, TimelineOpts{Limit: limit, Before: before})
		if err != nil {
			t.Fatalf("timeline page %d: %v", pages, err)
		}
		pages++
		all = append(all, p.Data...)
		if p.Next == nil {
			return all, pages
		}
		if *p.Next == before {
			t.Fatalf("page %d did not move on", pages)
		}
		before = *p.Next
		if pages > 10000 {
			t.Fatal("paging never ends")
		}
	}
}

func timelineIDs(es []TimelineEntry) string {
	ids := make([]string, len(es))
	for i, x := range es {
		ids[i] = x.ID
	}
	return strings.Join(ids, ",")
}

// The merge (contract 0105 §4): a source that may hold more than it read bounds the page, the next page starts below
// the bound, and nothing is skipped or repeated.
func TestMergeTimelineBound(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	en := func(id string, s, src int, key string) TimelineEntry {
		return TimelineEntry{ID: id, pos: store.TimelinePos{At: at(s), Src: src, Key: key}}
	}
	rec := &store.TimelineRecord{Org: "o", Model: "m", Name: "N-1", RID: "00000000-0000-0000-0000-000000000001"}
	comments := tlSource{entries: []TimelineEntry{en("c:a", 10, store.TLComment, "5"), en("c:b", 8, store.TLComment, "4")}}
	// versions read two rows (one hidden, at 9) and may hold more below 9
	f := store.TimelinePos{At: at(9), Src: store.TLVersion, Key: "7"}
	versions := tlSource{entries: []TimelineEntry{en("v:8", 9, store.TLVersion, "8")}, frontier: &f}
	p := mergeTimeline(rec, []tlSource{comments, versions}, 10)
	if timelineIDs(p.Data) != "c:a,v:8" || p.Next == nil {
		t.Fatalf("page: %s next %v", timelineIDs(p.Data), p.Next)
	}
	pos, err := decodeTimelineCursor(rec, *p.Next)
	if err != nil || !pos.At.Equal(at(9)) || pos.Src != store.TLVersion || pos.Key != "7" {
		t.Fatalf("next is the bound: %+v %v", pos, err)
	}
	// a full page continues below its last entry
	p = mergeTimeline(rec, []tlSource{comments, versions}, 1)
	if timelineIDs(p.Data) != "c:a" || p.Next == nil {
		t.Fatalf("full page: %s", timelineIDs(p.Data))
	}
	if pos, _ := decodeTimelineCursor(rec, *p.Next); pos == nil || pos.Key != "5" || pos.Src != store.TLComment {
		t.Fatalf("full page next: %+v", pos)
	}
	// every source read to its end: no next
	if p := mergeTimeline(rec, []tlSource{comments}, 10); p.Next != nil || len(p.Data) != 2 {
		t.Fatalf("last page: %+v", p)
	}
	// ties sort by source, then key
	tie := tlSource{entries: []TimelineEntry{en("n:1", 5, store.TLNotice, "1"), en("v:3", 5, store.TLVersion, "3"), en("ar:apr_B", 5, store.TLApprovalRequested, "apr_B"),
		en("ar:apr_A", 5, store.TLApprovalRequested, "apr_A")}}
	if got := timelineIDs(mergeTimeline(rec, []tlSource{tie}, 10).Data); got != "n:1,ar:apr_B,ar:apr_A,v:3" {
		t.Fatalf("tie order: %s", got)
	}
}

// A cursor is checked: its shape, its source's key, and the record it was made for (contract 0105 §4).
func TestTimelineCursorChecked(t *testing.T) {
	a := &store.TimelineRecord{Org: "o", Model: "deal", Name: "DEAL-1", RID: "00000000-0000-0000-0000-00000000000a"}
	b := &store.TimelineRecord{Org: "o", Model: "deal", Name: "DEAL-1", RID: "00000000-0000-0000-0000-00000000000b"}
	good := encodeTimelineCursor(a, store.TimelinePos{At: time.Now(), Src: store.TLApprovalDecided, Key: "apr_ABC234"})
	if _, err := decodeTimelineCursor(a, good); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeTimelineCursor(b, good); err == nil {
		t.Fatal("a cursor of another incarnation of the name is accepted")
	}
	for _, bad := range []string{"x", "MQ", good + "A", strings.Repeat("A", 300),
		encodeTimelineCursor(a, store.TimelinePos{At: time.Now(), Src: store.TLVersion, Key: "apr_X"}),
		encodeTimelineCursor(a, store.TimelinePos{At: time.Now(), Src: store.TLApprovalDecided, Key: "apr_x'; drop"}),
		encodeTimelineCursor(a, store.TimelinePos{At: time.Now(), Src: 9, Key: "1"}),
		encodeTimelineCursor(a, store.TimelinePos{At: time.Now(), Src: store.TLComment, Key: "-4"}),
	} {
		if _, err := decodeTimelineCursor(a, bad); err == nil {
			t.Errorf("cursor %q accepted", bad)
		}
	}
}

// One list from every source of a record, newest first: versions and status changes, comments, the approval request
// and its decision, attachments; paging with any limit gives the same list, and the draft's entries follow the
// record to its number. An attachment or approval of an earlier record of the name is never listed.
func TestTimelineMergesSources(t *testing.T) {
	e, owner := approvalSetup(t, managerPolicy)
	ctx := context.Background()
	draft, res := heldInvoice(t, e)
	if _, err := e.AddComment(ctx, rep, "sales_invoice", draft, "tolong dicek ya", CommentOpts{}); err != nil {
		t.Fatal(err)
	}
	rid, err := store.RecordRID(ctx, e.DB, owner.Org, "sales_invoice", draft)
	if err != nil || rid == "" {
		t.Fatalf("rid %q %v", rid, err)
	}
	att := &store.Attachment{Org: owner.Org, Model: "sales_invoice", Record: draft, Filename: "nota.pdf", ContentType: "application/pdf", Size: 10,
		SHA256: strings.Repeat("a", 64), CreatedBy: rep.ID, RID: rid}
	if err := store.InsertAttachment(ctx, e.DB, att); err != nil {
		t.Fatal(err)
	}
	// rows written before the record had a uid: one from before its creation (an earlier record of the name), one after
	if _, err := e.DB.Exec(ctx, `insert into rk_attachments (id, org_id, model, record, filename, content_type, size, sha256, created_by, created_at)
		values ('att_old', $1, 'sales_invoice', $2, 'lama.pdf', 'application/pdf', 1, $3, 'x', now() - interval '1 day'),
		       ('att_norid', $1, 'sales_invoice', $2, 'baru.pdf', 'application/pdf', 1, $3, 'x', now() + interval '1 second'),
		       ('att_other', $1, 'sales_invoice', $2, 'lain.pdf', 'application/pdf', 1, $3, 'x', now())`, owner.Org, draft, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec(ctx, `update rk_attachments set rid = gen_random_uuid() where id = 'att_other'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec(ctx, `insert into rk_approvals (id, org_id, model, name, verb, policy, approvers, state, snapshot, requested_by, requester, requested_at)
		values ('apr_OLD', $1, 'sales_invoice', $2, 'submit', 'manager', '{sales_manager}', 'rejected', 'x', 'x', '{}', now() - interval '1 day')`, owner.Org, draft); err != nil {
		t.Fatal(err)
	}
	d, err := e.Approve(ctx, mgr, res.Approvals[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	num := str(d.Record["name"])
	if _, err := e.AddComment(ctx, owner, "sales_invoice", num, "sudah disetujui", CommentOpts{}); err != nil {
		t.Fatal(err)
	}

	full, pages := timelineAll(t, e, owner, "sales_invoice", num, 100)
	if pages != 1 {
		t.Fatalf("%d pages for a short timeline", pages)
	}
	kinds := map[string]int{}
	for i, x := range full {
		kinds[x.Kind]++
		if i > 0 && x.pos.At.After(full[i-1].pos.At) {
			t.Fatalf("not newest first at %d: %s after %s", i, x.ID, full[i-1].ID)
		}
		switch x.ID {
		case "a:att_old", "a:att_other", "ar:apr_OLD", "ad:apr_OLD":
			t.Fatalf("an earlier incarnation's row is listed: %s", x.ID)
		}
	}
	ids := timelineIDs(full)
	for _, want := range []string{"a:" + att.ID, "a:att_norid", "ar:" + res.Approvals[0].ID, "ad:" + res.Approvals[0].ID} {
		if !strings.Contains(ids, want) {
			t.Fatalf("%s missing from %s", want, ids)
		}
	}
	if kinds["comment"] != 2 || kinds["approval"] != 2 || kinds["attachment"] != 2 || kinds["status"] != 1 || kinds["version"] < 1 {
		t.Fatalf("kinds %v in %s", kinds, ids)
	}
	for _, x := range full {
		switch {
		case x.Kind == "status" && (x.Status.Op != "submitted" || x.Version == nil || x.Version.Op != "submitted"):
			t.Fatalf("status entry: %+v", x)
		case x.ID == "ad:"+res.Approvals[0].ID && (x.Approval.Event != "approved" || x.Approval.By != mgr.ID || x.Approval.Label != "Persetujuan manajer"):
			t.Fatalf("decision entry: %+v", x.Approval)
		case x.ID == "ar:"+res.Approvals[0].ID && (x.Approval.Event != "requested" || x.Approval.By != rep.ID || x.Approval.State != "approved"):
			t.Fatalf("request entry: %+v", x.Approval)
		case x.Kind == "comment" && x.Comment.Record != num:
			t.Fatalf("the draft's comment did not follow the number: %+v", x.Comment)
		case x.Kind == "attachment" && x.Attachment.URL != "/api/v1/attachments/"+x.Attachment.ID:
			t.Fatalf("attachment entry: %+v", x.Attachment)
		}
	}
	for _, limit := range []int{1, 2, 3, 5} {
		got, _ := timelineAll(t, e, owner, "sales_invoice", num, limit)
		if timelineIDs(got) != ids {
			t.Fatalf("limit %d:\n%s\nwant\n%s", limit, timelineIDs(got), ids)
		}
	}
	// the API shape: no internal position leaks into JSON, entries carry their payload only
	b, _ := json.Marshal(full[0])
	if strings.Contains(string(b), "pos") || strings.Contains(string(b), rid) {
		t.Fatalf("entry JSON: %s", b)
	}
	// the timeline is gated like GET: the draft name is gone, a child model has none
	if _, err := e.Timeline(ctx, owner, "sales_invoice", draft, TimelineOpts{}); !IsNotFound(err) {
		t.Fatalf("draft name: %v", err)
	}
	if _, err := e.Timeline(ctx, owner, "sales_invoice_item", "x", TimelineOpts{}); !IsNotFound(err) {
		t.Fatalf("child model: %v", err)
	}
	if _, err := e.Timeline(ctx, owner, "sales_invoice", num, TimelineOpts{Before: "garbage"}); err == nil {
		t.Fatal("a bad cursor is accepted")
	}
}

// Versions keep 0101's masking in the timeline: an update of a hidden field alone is not there for a rep, and a flood
// of such versions costs a bounded read per page and few pages (contract 0105 §4).
func TestTimelineVersionMaskingAndFlood(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Teh", "price": 8000, "cost": 2000})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"cost": 2500}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"price": 9000}); err != nil {
		t.Fatal(err)
	}
	repView, _ := timelineAll(t, e, rep, "produk", name, 10)
	ownerView, _ := timelineAll(t, e, owner, "produk", name, 10)
	if len(repView) != 2 || len(ownerView) != 3 {
		t.Fatalf("rep sees %d, owner %d versions", len(repView), len(ownerView))
	}
	for _, x := range repView {
		if fieldOf(*x.Version, "cost") != nil {
			t.Fatalf("rep sees cost: %+v", x.Version.Fields)
		}
	}
	rid, err := store.RecordRID(ctx, e.DB, owner.Org, "produk", name)
	if err != nil {
		t.Fatal(err)
	}
	const flood = 5000
	vs := make([]store.NewVersion, flood)
	for i := range vs {
		vs[i] = store.NewVersion{Model: "produk", RID: rid, Name: name, Op: "updated", Actor: owner.ID, ActorKind: "system",
			Changes: json.RawMessage(fmt.Sprintf(`{"fields":{"cost":{"old":%d,"new":%d}}}`, i, i+1))}
	}
	if err := store.WriteVersions(ctx, e.DB, owner.Org, vs); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	p, err := e.Timeline(ctx, rep, "produk", name, TimelineOpts{Limit: 5})
	if took := time.Since(start); err != nil || len(p.Data) != 0 || p.Next == nil || took > 3*time.Second {
		t.Fatalf("rep's first page: %+v %v in %v", p, err, took)
	}
	got, pages := timelineAll(t, e, rep, "produk", name, 5)
	if len(got) != 2 || pages > flood/historyReadRows+3 {
		t.Fatalf("rep: %d entries after %d pages", len(got), pages)
	}
	if o, _ := e.Timeline(ctx, owner, "produk", name, TimelineOpts{Limit: 5}); len(o.Data) != 5 || o.Next == nil {
		t.Fatalf("owner's page: %d entries", len(o.Data))
	}
}
