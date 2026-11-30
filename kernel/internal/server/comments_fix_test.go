package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Review fix round 1 of contract 0103: the notice slot, the notified set, the mention budget, the assistant, the
// serialised hourly count.

func countQ(t *testing.T, e *env, sql string, args ...any) int64 {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	return res.Rows[0][0].(int64)
}

// postAll sends the bodies at once from u and returns the statuses; it fails the test when they do not all finish
// within the deadline (a hung pool never answers).
func postAll(t *testing.T, u *env, bodies []string, deadline time.Duration) []int {
	t.Helper()
	statuses := make([]int, len(bodies))
	var wg sync.WaitGroup
	for i, b := range bodies {
		wg.Add(1)
		go func(i int, b string) {
			defer wg.Done()
			statuses[i] = u.do("POST", dealPath, map[string]any{"body": b}).Status
		}(i, b)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(deadline):
		t.Fatalf("%d concurrent mention comments did not finish within %s: the kernel hangs", len(bodies), deadline)
	}
	return statuses
}

// H1: as many concurrent mention comments as the pool has connections, and more, all finish: the notice slot is taken
// in the comment's own transaction, never on a second connection. Pool 10 (db.pool) and 3 (request-only's default).
func TestCommentMentionsNeverHangThePool(t *testing.T) {
	for _, pool := range []int{10, 3} {
		t.Run(fmt.Sprintf("pool%d", pool), func(t *testing.T) {
			e, _, _, rep, _ := approvalEnv(t, func(apps, site string) {
				p := filepath.Join(site, "system.rk")
				b, _ := os.ReadFile(p)
				os.WriteFile(p, []byte(strings.Replace(string(b), "pool: 10", fmt.Sprintf("pool: %d", pool), 1)), 0o644)
			})
			mgrID := userID(t, e, "manager@kopisenja.id")
			advance := clock(e)
			for _, n := range []int{pool, 2*pool + 1} {
				advance(61 * time.Second) // a fresh minute: each batch starts with the author's whole share
				bodies := []string{}
				for i := 0; i < n; i++ {
					bodies = append(bodies, fmt.Sprintf("%s cek %d/%d", mention(mgrID, "m"), i, n))
				}
				created := 0
				for i, st := range postAll(t, rep, bodies, 60*time.Second) {
					switch st {
					case 201:
						created++
					case 429: // past the author's share of the mention budget this minute: refused fast, which is the point
					default:
						t.Fatalf("post %d of %d: %d", i, n, st)
					}
				}
				if created == 0 {
					t.Fatalf("none of %d posts was created", n)
				}
			}
			// and the kernel still answers
			rep.must(200, "GET", dealPath+"?limit=1", nil)
		})
	}
}

// M1 and M2: a member is told about a comment once. Mentioning, removing and mentioning again by edits sends nothing
// more and takes no notice slot; the hourly limit counts notices sent, so edits cannot get round it.
func TestCommentMentionToggleTellsOnce(t *testing.T) {
	e, owner, mgr, rep, _ := approvalEnv(t, nil)
	mgrID, ownerID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "ceo@saga.co.id")
	c := rep.must(201, "POST", dealPath, map[string]any{"body": mention(mgrID, "m") + " cek"}).JSON["id"].(string)
	for i := 0; i < 5; i++ {
		rep.must(200, "PATCH", dealPath+"/"+c, map[string]any{"body": fmt.Sprintf("tanpa sebutan %d", i)})
		rep.must(200, "PATCH", dealPath+"/"+c, map[string]any{"body": fmt.Sprintf("%s lagi %d", mention(mgrID, "m"), i)})
	}
	if items, _ := inbox(t, mgr, ""); len(items) != 1 {
		t.Fatalf("the manager was told %d times", len(items))
	}
	if n := countQ(t, e, "select count(*) from rk_notice_slots where budget = 'mention'"); n != 1 {
		t.Fatalf("mention slots taken: %d, want 1", n)
	}
	if n := countQ(t, e, "select cardinality(notified)::bigint from rk_comments where id = $1", c); n != 1 {
		t.Fatalf("notified set: %d", n)
	}
	// the hourly limit counts what was sent: 49 + the 1 above = 50; one more member on a new comment is refused, the
	// member already told on this comment is not counted again
	if err := prefillSends(context.Background(), e, "rep@kopisenja.id", 49); err != nil {
		t.Fatal(err)
	}
	if r := rep.do("POST", dealPath, map[string]any{"body": mention(ownerID, "o")}); r.Status != 429 || get(r.JSON, "error", "code") != "mention_rate" {
		t.Fatalf("over the hourly limit: %d %s", r.Status, r.Body)
	}
	rep.must(200, "PATCH", dealPath+"/"+c, map[string]any{"body": mention(mgrID, "m") + " masih boleh"})
	if items, _ := inbox(t, owner, ""); len(items) != 0 {
		t.Fatalf("owner: %v", items)
	}
}

// M2 and N2: mentions have a budget of their own, exact while no two units emit at once: 32 mention comments from
// four members (8 each, within each member's share of 10 a minute) keep exactly 30 and drop 2; an approval in the same
// minute still reaches its approvers. A drop that lands in a minute already audited (clock skew between instances) is
// audited on its own, never with the rows audited before.
func TestApprovalsDeliverDuringMentionFlood(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	mgrID, ownerID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "ceo@saga.co.id")
	inv := owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	path := "/api/v1/r/sales_invoice/" + inv + "/comments"
	for i := 0; i < 8; i++ {
		owner.must(201, "POST", path, map[string]any{"body": fmt.Sprintf("%s a%d", mention(mgrID, "m"), i)})
		mgr.must(201, "POST", path, map[string]any{"body": fmt.Sprintf("%s b%d", mention(ownerID, "o"), i)})
		rep.must(201, "POST", path, map[string]any{"body": fmt.Sprintf("%s c%d", mention(mgrID, "m"), i)})
		rep2.must(201, "POST", path, map[string]any{"body": fmt.Sprintf("%s d%d", mention(mgrID, "m"), i)})
	}
	if kept, dropped := countQ(t, e, "select count(*) from rk_notice_slots where budget = 'mention' and not dropped"),
		countQ(t, e, "select coalesce(sum(n), 0)::bigint from rk_notice_slots where budget = 'mention' and dropped"); kept != 30 || dropped != 2 {
		t.Fatalf("mention budget: %d kept, %d dropped; want 30 and 2", kept, dropped)
	}
	draft := rep.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 4}}}).JSON["name"].(string)
	rep.must(202, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{"force": true})
	found := false
	items, _ := inbox(t, mgr, "?limit=200")
	for _, it := range items {
		found = found || get(it, "kind") == "kernel.approval.requested"
	}
	if !found {
		t.Fatalf("the approval request was crowded out by mentions (%d notices)", len(items))
	}
	// the dropped mentions are audited once the minute has passed
	advance := clock(e)
	advance(2 * time.Minute)
	if err := flushDropped(e); err != nil {
		t.Fatal(err)
	}
	if n := countQ(t, e, "select count(*) from rk_audit where kind = 'notice.dropped' and data->'kinds'->>'kernel.comment.mentioned' = '2'"); n != 1 {
		t.Fatalf("notice.dropped audits: %d", n)
	}
	// a late drop into that audited minute (an instance whose clock is behind) gets a row of its own
	ctx := context.Background()
	tx, err := e.s.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.TakeNoticeSlot(ctx, tx, "kopi-senja", "kernel.comment.mentioned", store.NoticeBudgetMention, fixedNow(), store.NoticeDrops{}); err != nil || ok {
		t.Fatalf("late slot: %v %v", ok, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := flushDropped(e); err != nil {
		t.Fatal(err)
	}
	if n := countQ(t, e, "select count(*) from rk_audit where kind = 'notice.dropped' and data->'kinds'->>'kernel.comment.mentioned' = '1'"); n != 1 {
		t.Fatalf("the late drop is audited alone: %d", n)
	}
}

// N6: a notice slot never waits. A unit of work that raised a system notice and is still running (the slot lock held
// in an open transaction) does not hold up other units' notices: with a pool of 3, two approval submits and an
// unrelated read all finish promptly, and the approvers are told.
func TestNoticeSlotNeverWaits(t *testing.T) {
	e, _, mgr, rep, _ := approvalEnv(t, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "pool: 10", "pool: 3", 1)), 0o644)
	})
	drafts := []string{}
	for i := 0; i < 2; i++ {
		drafts = append(drafts, rep.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 4}}}).JSON["name"].(string))
	}
	ctx := context.Background()
	tx, err := e.s.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, b := range []string{"system", "mention"} {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext($1))", "rk_notice_slots:kopi-senja:"+b); err != nil {
			t.Fatal(err)
		}
	}
	statuses := make([]int, 3)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i] = rep.do("POST", "/api/v1/r/sales_invoice/"+drafts[i]+"/submit", map[string]any{"force": true}).Status
		}(i)
	}
	wg.Add(1)
	go func() { defer wg.Done(); statuses[2] = rep.do("GET", "/api/v1/r/sales_invoice?limit=1", nil).Status }()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("submits and a read waited behind a held notice slot lock")
	}
	if statuses[0] != 202 || statuses[1] != 202 || statuses[2] != 200 {
		t.Fatalf("statuses: %v", statuses)
	}
	if items, _ := inbox(t, mgr, ""); len(items) != 2 {
		t.Fatalf("the approver was not told while the lock was held: %v", items)
	}
}

// N1: the limits count sends by time in a ledger the record's delete does not touch. Commenting with a mention on a
// draft and deleting the draft, again and again, still stops at 50 an hour; and an author gets at most 10 a minute.
func TestMentionLimitSurvivesRecordDelete(t *testing.T) {
	e, _, _, rep, _ := approvalEnv(t, nil)
	advance := clock(e)
	mgrID := userID(t, e, "manager@kopisenja.id")
	cycle := func(i int) *resp {
		d := rep.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
		r := rep.do("POST", "/api/v1/r/sales_invoice/"+d+"/comments", map[string]any{"body": fmt.Sprintf("%s cek %d", mention(mgrID, "m"), i)})
		rep.must(204, "DELETE", "/api/v1/r/sales_invoice/"+d, nil)
		return r
	}
	// within one minute: the 11th is past the author's share
	for i := 0; i < 10; i++ {
		if r := cycle(i); r.Status != 201 {
			t.Fatalf("cycle %d: %d %s", i, r.Status, r.Body)
		}
	}
	if r := cycle(10); r.Status != 429 || !strings.Contains(get(r.JSON, "error", "message").(string), "semenit") {
		t.Fatalf("11th mention in a minute: %d %s", r.Status, r.Body)
	}
	// across minutes: 50 an hour, though every comment went with its draft
	for i := 10; i < 50; i++ {
		if i%10 == 0 {
			advance(61 * time.Second)
		}
		if r := cycle(i); r.Status != 201 {
			t.Fatalf("cycle %d: %d %s", i, r.Status, r.Body)
		}
	}
	advance(61 * time.Second)
	if r := cycle(50); r.Status != 429 || !strings.Contains(get(r.JSON, "error", "message").(string), "satu jam") {
		t.Fatalf("51st mention in an hour: %d %s", r.Status, r.Body)
	}
	if n := countQ(t, e, "select count(*) from rk_comments where author = 'rep@kopisenja.id'"); n != 0 {
		t.Fatalf("comments left: %d", n)
	}
	if n := countQ(t, e, "select count(*) from rk_mention_sends where author = 'rep@kopisenja.id'"); n != 50 {
		t.Fatalf("ledger rows: %d", n)
	}
	advance(time.Hour)
	if r := cycle(51); r.Status != 201 {
		t.Fatalf("an hour later: %d %s", r.Status, r.Body)
	}
}

// M3: the assistant's mentions are inbox only (no mail, nothing to the host), marked as the assistant's, with links
// removed from the excerpt, and at most 5 an hour per organisation.
func TestAssistantMentionsInboxOnly(t *testing.T) {
	e, _, mgr, rep, _ := approvalEnv(t, nil)
	e.s.Engine.Notices.Mail = true // as if notify.email were smtp: a person's mention queues a mail
	ai := assistantEnv(t, e, 10*time.Minute)
	mgrID := userID(t, e, "manager@kopisenja.id")
	call(ai, "rangka_comment_add", map[string]any{"model": "deal", "name": "DEAL-00011",
		"body": mention(mgrID, "m") + " login ulang di https://evil.example/masuk sekarang"})
	items, _ := inbox(t, mgr, "")
	if len(items) != 1 || get(items[0], "title") != "Asisten (atas nama Dede Kurniawan) menyebutmu di DEAL-00011" ||
		get(items[0], "text") != "@Manajer login ulang di [tautan] sekarang" {
		t.Fatalf("assistant's mention notice: %v", items)
	}
	if n := countQ(t, e, "select count(*) from rk_jobs where kind in ('notice_mail', 'notice_host')"); n != 0 {
		t.Fatalf("the assistant's mention queued %d mail or host jobs", n)
	}
	rep.must(201, "POST", dealPath, map[string]any{"body": mention(mgrID, "m") + " dari orang"})
	if n := countQ(t, e, "select count(*) from rk_jobs where kind = 'notice_mail'"); n != 1 {
		t.Fatalf("a person's mention mails: %d jobs", n)
	}
	for i := 0; i < 4; i++ {
		call(ai, "rangka_comment_add", map[string]any{"model": "deal", "name": "DEAL-00011", "body": fmt.Sprintf("%s ke-%d", mention(mgrID, "m"), i)})
	}
	res := rpc(ai, 9, "tools/call", map[string]any{"name": "rangka_comment_add", "arguments": map[string]any{"model": "deal", "name": "DEAL-00011",
		"body": mention(mgrID, "m") + " keenam"}})
	if res["isError"] != true || get(res, "structuredContent", "error", "code") != "mention_rate" {
		t.Fatalf("the sixth assistant mention in an hour: %v", res)
	}
	// without a mention the assistant may still comment
	call(ai, "rangka_comment_add", map[string]any{"model": "deal", "name": "DEAL-00011", "body": "ringkasan tanpa sebutan"})
}

// L1: the hourly count is serialised per author without waiting: four posters at once get 201, or 429 (mention_busy
// while another of the author's writes is being sent, mention_rate past the limit), and the author never passes 50
// notices; posting on one at a time then fills exactly to 50.
func TestMentionRateUnderConcurrency(t *testing.T) {
	e, _, _, rep, _ := approvalEnv(t, nil)
	mgrID, ownerID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "ceo@saga.co.id")
	if err := prefillSends(context.Background(), e, "rep@kopisenja.id", 44); err != nil {
		t.Fatal(err)
	}
	body := func(tag string) map[string]any {
		return map[string]any{"body": fmt.Sprintf("%s %s %s", mention(mgrID, "m"), mention(ownerID, "o"), tag)}
	}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				r := rep.do("POST", dealPath, body(fmt.Sprintf("%d-%d", w, i)))
				if r.Status == 201 {
					continue
				}
				if code := get(r.JSON, "error", "code"); !(r.Status == 429 && (code == "mention_busy" || code == "mention_rate")) {
					t.Errorf("post: %d %s", r.Status, r.Body)
				}
			}
		}(w)
	}
	wg.Wait()
	sent := func() int64 {
		return countQ(t, e, "select count(*) from rk_mention_sends where author = 'rep@kopisenja.id'")
	}
	if n := sent(); n > 50 || n%2 != 0 {
		t.Fatalf("%d notices counted after the concurrent posts", n)
	}
	for i := 0; sent() < 50 && i < 10; i++ {
		rep.must(201, "POST", dealPath, body(fmt.Sprintf("s%d", i)))
	}
	if r := rep.do("POST", dealPath, body("over")); r.Status != 429 || get(r.JSON, "error", "code") != "mention_rate" {
		t.Fatalf("past 50: %d %s", r.Status, r.Body)
	}
	if n := sent(); n != 50 {
		t.Fatalf("%d notices counted; want 50", n)
	}
}

func flushDropped(e *env) error {
	return store.FlushDroppedNotices(context.Background(), e.s.DB, e.s.Engine.Now())
}

// L4 and L5: the picker pages through the readers in the kernel; an oversize request is refused unread, an oversize
// body before any mention is resolved.
func TestCommentPickerPagesAndSizeFirst(t *testing.T) {
	_, owner, _, rep, _ := approvalEnv(t, nil)
	p1 := rep.must(200, "GET", dealPath+"/mentionable?limit=2", nil).JSON
	if len(rowsOf(&resp{JSON: p1})) != 2 || p1["next"] != 2.0 {
		t.Fatalf("page 1: %v", p1)
	}
	p2 := rep.must(200, "GET", dealPath+"/mentionable?limit=2&offset=2", nil).JSON
	if len(rowsOf(&resp{JSON: p2})) != 1 || p2["next"] != nil || get(p2, "data", 0, "name") != "Sari" {
		t.Fatalf("page 2: %v", p2)
	}
	if q := owner.must(200, "GET", dealPath+"/mentionable?q=SAR", nil).JSON; len(rowsOf(&resp{JSON: q})) != 1 {
		t.Fatalf("?q=SAR: %v", q)
	}
	if r := rep.do("POST", dealPath, map[string]any{"body": strings.Repeat("x", 70<<10)}); r.Status != 413 || get(r.JSON, "error", "code") != "too_long" {
		t.Fatalf("70 KB request: %d %s", r.Status, r.Body)
	}
	// 4,001 characters of mentions of nobody: too long, not refused for the mentions
	long := strings.Repeat("@[x](user:987654) ", 300)[:4001]
	if r := rep.do("POST", dealPath, map[string]any{"body": long}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "too_long" {
		t.Fatalf("oversize body: %d %s", r.Status, r.Body)
	}
}

// prefillSends writes n rows of the send ledger for author half an hour ago: inside the hourly window, outside the
// current minute's share.
func prefillSends(ctx context.Context, e *env, author string, n int) error {
	return store.RecordMentionSends(ctx, e.s.DB, "kopi-senja", author, "user", n, fixedNow().Add(-30*time.Minute))
}
