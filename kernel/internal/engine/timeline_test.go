package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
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
	key := testCursorKey
	enc := func(p store.TimelinePos) string { return encodeTimelineCursor(key, rec, p) }
	comments := tlSource{entries: []TimelineEntry{en("c:a", 10, store.TLComment, "5"), en("c:b", 8, store.TLComment, "4")}}
	// versions read two rows (one hidden, at 9) and may hold more below 9
	f := store.TimelinePos{At: at(9), Src: store.TLVersion, Key: "7"}
	versions := tlSource{entries: []TimelineEntry{en("v:8", 9, store.TLVersion, "8")}, frontier: &f}
	p := mergeTimeline(enc, []tlSource{comments, versions}, 10)
	if timelineIDs(p.Data) != "c:a,v:8" || p.Next == nil {
		t.Fatalf("page: %s next %v", timelineIDs(p.Data), p.Next)
	}
	pos, err := decodeTimelineCursor(key, rec, *p.Next)
	if err != nil || !pos.At.Equal(at(9)) || pos.Src != store.TLVersion || pos.Key != "7" {
		t.Fatalf("next is the bound: %+v %v", pos, err)
	}
	// a full page continues below its last entry
	p = mergeTimeline(enc, []tlSource{comments, versions}, 1)
	if timelineIDs(p.Data) != "c:a" || p.Next == nil {
		t.Fatalf("full page: %s", timelineIDs(p.Data))
	}
	if pos, _ := decodeTimelineCursor(key, rec, *p.Next); pos == nil || pos.Key != "5" || pos.Src != store.TLComment {
		t.Fatalf("full page next: %+v", pos)
	}
	// every source read to its end: no next
	if p := mergeTimeline(enc, []tlSource{comments}, 10); p.Next != nil || len(p.Data) != 2 {
		t.Fatalf("last page: %+v", p)
	}
	// ties sort by source, then key
	tie := tlSource{entries: []TimelineEntry{en("n:1", 5, store.TLNotice, "1"), en("v:3", 5, store.TLVersion, "3"), en("ar:apr_B", 5, store.TLApprovalRequested, "apr_B"),
		en("ar:apr_A", 5, store.TLApprovalRequested, "apr_A")}}
	if got := timelineIDs(mergeTimeline(enc, []tlSource{tie}, 10).Data); got != "n:1,ar:apr_B,ar:apr_A,v:3" {
		t.Fatalf("tie order: %s", got)
	}
}

var testCursorKey = []byte("0123456789abcdef0123456789abcdef")

// A cursor is sealed and checked: opaque (no time or key readable), refused under another key, org or model, for
// another incarnation, or with a bad shape inside the seal; a cursor made while the record had no uid still works once
// it has one (contract 0105 §4, review L2 and L4).
func TestTimelineCursorChecked(t *testing.T) {
	key := testCursorKey
	a := &store.TimelineRecord{Org: "o", Model: "deal", Name: "DEAL-1", RID: "00000000-0000-0000-0000-00000000000a"}
	b := &store.TimelineRecord{Org: "o", Model: "deal", Name: "DEAL-1", RID: "00000000-0000-0000-0000-00000000000b"}
	at := time.Date(2026, 11, 30, 10, 11, 12, 345678000, time.UTC)
	good := encodeTimelineCursor(key, a, store.TimelinePos{At: at, Src: store.TLApprovalDecided, Key: "apr_ABC234"})
	if p, err := decodeTimelineCursor(key, a, good); err != nil || !p.At.Equal(at) || p.Key != "apr_ABC234" {
		t.Fatalf("round trip: %+v %v", p, err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(good)
	for _, leak := range []string{"apr_ABC234", strconv.FormatInt(at.UnixMicro(), 10)} {
		if strings.Contains(string(raw), leak) || strings.Contains(good, leak) {
			t.Fatalf("the cursor shows %q", leak)
		}
	}
	if encodeTimelineCursor(key, a, store.TimelinePos{At: at, Src: store.TLApprovalDecided, Key: "apr_ABC234"}) == good {
		t.Fatal("two cursors of one position are the same bytes (no nonce)")
	}
	other := []byte("fedcba9876543210fedcba9876543210")
	if _, err := decodeTimelineCursor(other, a, good); err == nil {
		t.Fatal("a cursor sealed with another key is accepted")
	}
	if _, err := decodeTimelineCursor(key, b, good); err == nil {
		t.Fatal("a cursor of another incarnation of the name is accepted")
	}
	if _, err := decodeTimelineCursor(key, &store.TimelineRecord{Org: "o2", Model: "deal", Name: "DEAL-1", RID: a.RID}, good); err == nil {
		t.Fatal("a cursor of another org is accepted")
	}
	tampered := []byte(raw)
	tampered[len(tampered)-1] ^= 1
	for _, bad := range []string{"x", "MQ", good + "A", strings.Repeat("A", 500), base64.RawURLEncoding.EncodeToString(tampered),
		base64.RawURLEncoding.EncodeToString([]byte("1.1.1.5.abc")),
		encodeTimelineCursor(key, a, store.TimelinePos{At: at, Src: store.TLVersion, Key: "apr_X"}),
		encodeTimelineCursor(key, a, store.TimelinePos{At: at, Src: store.TLApprovalDecided, Key: "apr_x'; drop"}),
		encodeTimelineCursor(key, a, store.TimelinePos{At: at, Src: 9, Key: "1"}),
		encodeTimelineCursor(key, a, store.TimelinePos{At: at, Src: store.TLComment, Key: "-4"}),
	} {
		if _, err := decodeTimelineCursor(key, a, bad); err == nil {
			t.Errorf("cursor %q accepted", bad)
		}
	}
	// L4: made before the record had a uid, used after it got one
	before := &store.TimelineRecord{Org: "o", Model: "deal", Name: "DEAL-1"}
	old := encodeTimelineCursor(key, before, store.TimelinePos{At: at, Src: store.TLComment, Key: "7"})
	if p, err := decodeTimelineCursor(key, a, old); err != nil || p.Key != "7" {
		t.Fatalf("a name-tagged cursor after the uid: %+v %v", p, err)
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
	// limit 1 over the flood: the version source reads fixed-size batches, so one request makes at most
	// historyReadRows / timelineVersionBatch + 1 version queries, never one per two rows (review M1)
	q0 := timelineVersionQueries.Load()
	if _, err := e.Timeline(ctx, rep, "produk", name, TimelineOpts{Limit: 1}); err != nil {
		t.Fatal(err)
	}
	if q := timelineVersionQueries.Load() - q0; q > historyReadRows/timelineVersionBatch+1 {
		t.Fatalf("limit 1 made %d version queries", q)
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

// Review L1: rows without a uid of a deleted record get its uid at the delete, and a draft's at its submit, so a later
// record that takes the name lists none of them, even one created (as a draft) before them.
func TestTimelineReusedNameAfterDelete(t *testing.T) {
	e, owner := approvalSetup(t, "")
	ctx := context.Background()
	legacy := func(name, apr, att string, model string) {
		t.Helper()
		if _, err := e.DB.Exec(ctx, `insert into rk_approvals (id, org_id, model, name, verb, policy, approvers, state, snapshot, requested_by, requester, reason)
			values ($1, $2, $3, $4, 'submit', 'manager', '{sales_manager}', 'rejected', 'x', 'x', '{}', 'harga salah')`, apr, owner.Org, model, name); err != nil {
			t.Fatal(err)
		}
		if _, err := e.DB.Exec(ctx, `insert into rk_attachments (id, org_id, model, record, filename, content_type, size, sha256, created_by)
			values ($1, $2, $3, $4, 'lama.pdf', 'application/pdf', 1, $5, 'x')`, att, owner.Org, model, name, strings.Repeat("c", 64)); err != nil {
			t.Fatal(err)
		}
	}
	a, err := e.Create(ctx, owner, "deal", map[string]any{"deal_name": "Lama", "customer": "CUST-0012"})
	if err != nil {
		t.Fatal(err)
	}
	name := str(a.Record["name"])
	ridA, _ := store.RecordRID(ctx, e.DB, owner.Org, "deal", name)
	legacy(name, "apr_LEGACY", "att_legacy", "deal")
	if err := e.Delete(ctx, owner, "deal", name); err != nil {
		t.Fatal(err)
	}
	if r, err := e.DB.Query(ctx, "select rid::text from rk_approvals where id = 'apr_LEGACY'"); err != nil || len(r.Rows) != 1 || str(r.Rows[0][0]) != ridA {
		t.Fatalf("approval: %v %v, want %s", r, err, ridA)
	}
	// the attachment row went into Sampah with the record (contract 0104 §3); a restore puts it back under the record's
	// uid, and the next delete takes it into Sampah again
	if r, err := e.DB.Query(ctx, "select 1 from rk_attachments where id = 'att_legacy'"); err != nil || len(r.Rows) != 0 {
		t.Fatalf("the deleted record's attachment row stayed in rk_attachments: %v %v", r, err)
	}
	if _, err := e.Restore(ctx, owner, "deal", ridA); err != nil {
		t.Fatal(err)
	}
	if r, err := e.DB.Query(ctx, "select rid::text from rk_attachments where id = 'att_legacy'"); err != nil || len(r.Rows) != 1 || str(r.Rows[0][0]) != ridA {
		t.Fatalf("restored attachment: %v %v, want %s", r, err, ridA)
	}
	if err := e.Delete(ctx, owner, "deal", name); err != nil {
		t.Fatal(err)
	}
	// the name taken again by a record created before those rows (a draft numbered by a submit later)
	if err := e.run(ctx, owner, func(o *op) error {
		_, err := o.create("deal", map[string]any{"name": name, "deal_name": "Baru", "customer": "CUST-0012"}, CreateOpts{KeepName: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec(ctx, "update r_deal set created_at = now() - interval '2 days' where org_id = $1 and name = $2", owner.Org, name); err != nil {
		t.Fatal(err)
	}
	got, _ := timelineAll(t, e, owner, "deal", name, 50)
	if ids := timelineIDs(got); strings.Contains(ids, "LEGACY") || strings.Contains(ids, "legacy") {
		t.Fatalf("the deleted record's rows show on the new one: %s", ids)
	}

	// a submit's rename stamps the draft's rows without a uid
	draft := newInvoice(t, e, owner)
	legacy(draft, "apr_DRAFTROW", "att_draftrow", "sales_invoice")
	sub, err := e.Submit(ctx, owner, "sales_invoice", draft, true)
	if err != nil || sub.Held {
		t.Fatalf("submit: %v held %v", err, sub != nil && sub.Held)
	}
	num := str(sub.Record["name"])
	ridD, _ := store.RecordRID(ctx, e.DB, owner.Org, "sales_invoice", num)
	for _, q := range []string{"select rid::text, name from rk_approvals where id = 'apr_DRAFTROW'", "select rid::text, record from rk_attachments where id = 'att_draftrow'"} {
		if r, err := e.DB.Query(ctx, q); err != nil || str(r.Rows[0][0]) != ridD || str(r.Rows[0][1]) != num {
			t.Fatalf("%s: %v %v, want %s %s", q, r, err, ridD, num)
		}
	}
}
