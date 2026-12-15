package server

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
)

// Auto-repeat on a record (contract 0144). The rep ("Sari", sales_rep) owns her invoices; the manager is a
// sales_manager; ceo@saga.co.id is the owner.

var wib, _ = time.LoadLocation("Asia/Jakarta")

// setClocks moves the business clock of the engine (today(), claims, notices).
func setClocks(e *env, at time.Time) {
	e.s.Engine.Now = func() time.Time { return at }
}

// schedTick ticks a scheduler of the test's own on the engine's business clock, for repeats and reminders only: the
// server's own loop keeps its frozen clock, and the catalogue's scheduled flows do not fill the notice budget of the
// minute.
func schedTick(e *env) {
	s := jobs.NewScheduler(e.s.Queue, wib)
	s.Repeats, s.Reminders = true, true
	s.SetNow(e.s.Engine.Now)
	s.Tick(context.Background())
}

// waitKind waits until every job of kind has finished and returns their ids.
func waitKind(t *testing.T, e *env, kind string) []int64 {
	t.Helper()
	for i := 0; i < 1200; i++ {
		if countQ(t, e, "select count(*) from rk_jobs where kind = $1 and state not in ('completed', 'discarded')", kind) == 0 {
			return jobByKind(t, e, kind)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s jobs did not finish", kind)
	return nil
}

func newInvoice(t *testing.T, u *env, posting, due string, items int) string {
	t.Helper()
	rows := []any{}
	for i := 0; i < items; i++ {
		rows = append(rows, map[string]any{"item": "BRG-0044", "qty": 1})
	}
	return u.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"posting_date": posting, "due_date": due, "items": rows}).JSON["name"].(string)
}

func repeatPath(name string) string { return "/api/v1/r/sales_invoice/" + name + "/repeat" }

// Acceptance (rangka-os#361): a monthly repeat over month ends. An invoice of 31 Jan 2027 repeats on 28 Feb 2027 and
// 31 Mar 2027, its posting and due dates moved with it and anchored to the 31st; a 2028 template gets 29 Feb. A rerun
// of a copy's job makes nothing twice, and each copy tells the owner.
func TestRepeatMonthEnds(t *testing.T) {
	e, _, _, rep, _ := approvalEnv(t, nil)
	ctx := context.Background()
	setClocks(e, time.Date(2027, 1, 31, 10, 0, 0, 0, wib))
	draft := newInvoice(t, rep, "2027-01-31", "2027-02-14", 1)
	tpl := rep.must(200, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{}).JSON["name"].(string)

	r := rep.must(201, "PUT", repeatPath(tpl), map[string]any{"frequency": "monthly", "start_on": "2027-01-31"}).JSON
	if r["next_on"] != "2027-02-28" || strings.Join(strs(r["upcoming"]), ",") != "2027-02-28,2027-03-31,2027-04-30" || r["submit"] != false ||
		r["notify"] != true || r["enabled"] != true || r["can_edit"] != true || r["mine"] != true || get(r, "owner", "name") != "Sari" ||
		r["timezone"] != "Asia/Jakarta" || !strings.HasPrefix(r["id"].(string), "rpt_") {
		t.Fatalf("repeat: %v", r)
	}
	id := r["id"].(string)
	if g := rep.must(200, "GET", repeatPath(tpl), nil).JSON; get(g, "data", "id") != id || g["can_create"] != true {
		t.Fatalf("get: %v", g)
	}

	tick := func(at time.Time) {
		setClocks(e, at)
		schedTick(e)
		waitKind(t, e, engine.RepeatJob)
	}
	copyAt := func(seq int) map[string]any {
		t.Helper()
		for _, run := range rowsOf(rep.must(200, "GET", repeatPath(tpl)+"/runs", nil)) {
			if get(run, "seq") == float64(seq) {
				if get(run, "state") != "made" {
					t.Fatalf("run %d: %v", seq, run)
				}
				return rep.must(200, "GET", "/api/v1/r/sales_invoice/"+get(run, "record").(string), nil).JSON
			}
		}
		res, _ := e.s.DB.Query(context.Background(), "select state, errors::text, coalesce(result::text, '') from rk_jobs where kind = 'repeat'")
		t.Fatalf("no run %d: %v", seq, res.Rows)
		return nil
	}
	tick(time.Date(2027, 2, 27, 23, 59, 0, 0, wib)) // not yet
	if n := len(jobByKind(t, e, engine.RepeatJob)); n != 0 {
		t.Fatalf("enqueued before 28 Feb: %d", n)
	}
	tick(time.Date(2027, 2, 28, 0, 0, 5, 0, wib))
	tick(time.Date(2027, 2, 28, 9, 0, 0, 0, wib)) // the same day: nothing more
	if n := len(jobByKind(t, e, engine.RepeatJob)); n != 1 {
		t.Fatalf("repeat jobs on 28 Feb: %d", n)
	}
	feb := copyAt(1)
	if feb["posting_date"] != "2027-02-28" || feb["due_date"] != "2027-03-14" || feb["docstatus"] != float64(0) || feb["customer"] != "CUST-0012" ||
		len(feb["items"].([]any)) != 1 || get(feb, "items", 0, "item") != "BRG-0044" || (feb["amended_from"] != nil && feb["amended_from"] != "") {
		t.Fatalf("28 Feb copy: %v", feb)
	}
	// the job again, and the engine directly: nothing twice
	before := countQ(t, e, "select count(*) from r_sales_invoice")
	res, err := e.s.Engine.RunRepeat(ctx, "kopi-senja", id, 1, "2027-02-28", false)
	if err != nil || res["done"] != true {
		t.Fatalf("rerun: %v %v", res, err)
	}
	if after := countQ(t, e, "select count(*) from r_sales_invoice"); after != before {
		t.Fatalf("a rerun made another copy: %d -> %d", before, after)
	}
	ns := noticesOfKind(t, rep, engine.RepeatMadeKind)
	if len(ns) != 1 || ns[0]["title"] != feb["name"].(string)+" dibuat otomatis" || ns[0]["text"] != "Salinan "+tpl+" untuk 28 Feb 2027." ||
		ns[0]["link"] != "/app/#/r/sales_invoice/"+feb["name"].(string) {
		t.Fatalf("made notice: %v", ns)
	}

	tick(time.Date(2027, 3, 31, 0, 0, 5, 0, wib))
	if mar := copyAt(2); mar["posting_date"] != "2027-03-31" || mar["due_date"] != "2027-04-14" {
		t.Fatalf("31 Mar copy: %v", mar)
	}
	g := rep.must(200, "GET", repeatPath(tpl), nil).JSON
	if get(g, "data", "next_on") != "2027-04-30" || get(g, "data", "last_result", "state") != "made" || get(g, "data", "last_result", "on") != "2027-03-31" {
		t.Fatalf("after March: %v", g)
	}
	if n := len(auditKinds(t, e, "repeat.run")); n != 2 {
		t.Fatalf("repeat.run entries: %d", n)
	}

	// a leap year: 31 Jan 2028 repeats on 29 Feb 2028, submitted
	setClocks(e, time.Date(2028, 1, 31, 10, 0, 0, 0, wib))
	leapDraft := newInvoice(t, rep, "2028-01-31", "2028-01-31", 1)
	leap := rep.must(200, "POST", "/api/v1/r/sales_invoice/"+leapDraft+"/submit", map[string]any{}).JSON["name"].(string)
	leapID := rep.must(201, "PUT", repeatPath(leap), map[string]any{"frequency": "monthly", "start_on": "2028-01-31", "submit": true, "notify": false}).JSON["id"].(string)
	setClocks(e, time.Date(2028, 2, 29, 0, 0, 5, 0, wib))
	schedTick(e)
	waitKind(t, e, engine.RepeatJob)
	runs := rowsOf(rep.must(200, "GET", repeatPath(leap)+"/runs", nil))
	if len(runs) != 1 || get(runs[0], "on") != "2028-02-29" || get(runs[0], "state") != "made" {
		t.Fatalf("leap runs: %v", runs)
	}
	c := rep.must(200, "GET", "/api/v1/r/sales_invoice/"+get(runs[0], "record").(string), nil).JSON
	if c["posting_date"] != "2028-02-29" || c["docstatus"] != float64(1) || strings.HasPrefix(c["name"].(string), "DRAFT-") {
		t.Fatalf("leap copy: %v", c)
	}
	if n := countQ(t, e, "select count(*) from rk_notices where kind = $1 and data->>'repeat' = $2", engine.RepeatMadeKind, leapID); n != 0 {
		t.Fatalf("notify off, still told: %d", n) // notify off
	}
}

// Who may set up, change and delete a repeat, and the input rules (contract 0144 §6, §8).
func TestRepeatRules(t *testing.T) {
	e, owner, mgr, rep, _ := approvalEnv(t, nil)
	setClocks(e, time.Date(2027, 1, 31, 10, 0, 0, 0, wib))
	tpl := newInvoice(t, rep, "2027-01-31", "2027-02-14", 1)
	p := repeatPath(tpl)
	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"frequency": "monthly"}, "required"},
		{map[string]any{"frequency": "fortnightly", "start_on": "2027-01-31"}, "invalid"},
		{map[string]any{"frequency": "monthly", "start_on": "31/01/2027"}, "invalid"},
		{map[string]any{"frequency": "monthly", "start_on": "2027-01-31", "end_on": "2027-02-27"}, "end_before_start"},
		{map[string]any{"frequency": "monthly", "start_on": "2026-01-31", "end_on": "2026-06-30"}, "end_passed"},
	} {
		if r := rep.do("PUT", p, c.body); r.Status != 422 || get(r.JSON, "errors", 0, "code") != c.code {
			t.Fatalf("%v: %d %s", c.body, r.Status, r.Body)
		}
	}
	if r := rep.do("PUT", p, map[string]any{"frequency": "monthly", "start_on": "2027-01-31", "every": 2}); r.Status != 400 {
		t.Fatalf("unknown key: %d", r.Status)
	}
	if r := rep.do("PUT", "/api/v1/r/deal/DEAL-00011/repeat", map[string]any{"frequency": "monthly", "start_on": "2027-01-31"}); r.Status != 422 ||
		get(r.JSON, "errors", 0, "code") != "not_submittable" {
		t.Fatalf("a deal: %d %s", r.Status, r.Body)
	}
	rep.must(404, "GET", repeatPath("INV-2027-99999"), nil)
	rep.must(404, "DELETE", p, nil) // no repeat yet

	// a start in the past makes copies from today on only
	r := rep.must(201, "PUT", p, map[string]any{"frequency": "monthly", "start_on": "2026-10-31", "end_on": "2027-12-31"}).JSON
	if r["next_on"] != "2027-01-31" || r["end_on"] != "2027-12-31" {
		t.Fatalf("past start: %v", r)
	}
	// another member may see it but not change or delete it
	if g := mgr.must(200, "GET", p, nil).JSON; get(g, "data", "can_edit") != false || get(g, "data", "mine") != false {
		t.Fatalf("manager sees: %v", g)
	}
	if r := mgr.do("PUT", p, map[string]any{"notify": false}); r.Status != 403 {
		t.Fatalf("manager changes: %d %s", r.Status, r.Body)
	}
	if r := mgr.do("DELETE", p, nil); r.Status != 403 {
		t.Fatalf("manager deletes: %d %s", r.Status, r.Body)
	}
	// a change keeps what was not sent; null clears the end
	ch := rep.must(200, "PUT", p, map[string]any{"start_on": "2027-01-31", "end_on": nil, "enabled": false}).JSON
	if ch["frequency"] != "monthly" || ch["end_on"] != nil || ch["enabled"] != false || ch["next_on"] != nil || len(strs(ch["upcoming"])) != 0 {
		t.Fatalf("change: %v", ch)
	}
	// the owner saves it and it becomes theirs
	ch = owner.must(200, "PUT", p, map[string]any{"enabled": true}).JSON
	if get(ch, "owner", "name") == "Sari" || ch["mine"] != true || ch["next_on"] != "2027-02-28" {
		t.Fatalf("taken over: %v", ch)
	}
	if l := rep.must(200, "GET", "/api/v1/repeats", nil); len(rowsOf(l)) != 0 {
		t.Fatalf("the rep still lists it: %s", l.Body)
	}
	if l := owner.must(200, "GET", "/api/v1/repeats", nil); len(rowsOf(l)) != 1 || get(rowsOf(l)[0], "record") != tpl {
		t.Fatalf("owner's list: %s", l.Body)
	}
	if n := len(auditKinds(t, e, "repeat.updated")); n != 2 {
		t.Fatalf("repeat.updated: %d", n)
	}
	// a cancelled record cannot be repeated
	sub := rep.must(200, "POST", "/api/v1/r/sales_invoice/"+newInvoice(t, rep, "2027-01-31", "2027-02-14", 1)+"/submit", map[string]any{}).JSON["name"].(string)
	rep.must(200, "POST", "/api/v1/r/sales_invoice/"+sub+"/cancel", map[string]any{})
	if r := rep.do("PUT", repeatPath(sub), map[string]any{"frequency": "monthly", "start_on": "2027-01-31"}); r.Status != 409 || errCode(r) != "cancelled" {
		t.Fatalf("cancelled: %d %s", r.Status, r.Body)
	}
	// the limit per owner
	repID := userID(t, e, "rep@kopisenja.id")
	for i := 0; i < engine.RepeatPerOwner; i++ {
		sqlOne(t, e, `insert into rk_repeats (id, org_id, model, record, owner, frequency, start_on) values ($1, 'kopi-senja', 'sales_invoice', $2, $3, 'monthly', '2027-01-31') returning 1`,
			"rpt_fill"+strconv.Itoa(i), "INV-FILL-"+strconv.Itoa(i), repID)
	}
	other := newInvoice(t, rep, "2027-01-31", "2027-02-14", 1)
	if r := rep.do("PUT", repeatPath(other), map[string]any{"frequency": "monthly", "start_on": "2027-01-31"}); r.Status != 409 || errCode(r) != "repeat_limit" {
		t.Fatalf("limit: %d %s", r.Status, r.Body)
	}
	owner.must(204, "DELETE", p, nil)
	if n := len(auditKinds(t, e, "repeat.deleted")); n != 1 {
		t.Fatalf("repeat.deleted: %d", n)
	}
}

// What a copy does when it cannot be made (contract 0144 §5), and the record's lifecycle (§7): a submit moves the
// repeat, a delete removes it, a member who leaves has theirs turned off; three failures in a row turn a repeat off;
// a cancelled template turns it off and tells the owner.
func TestRepeatOutcomesAndLifecycle(t *testing.T) {
	e, owner, _, rep, _ := approvalEnv(t, nil)
	setClocks(e, time.Date(2027, 1, 31, 10, 0, 0, 0, wib))

	// a draft with a repeat: the submit takes it to its number
	draft := newInvoice(t, rep, "2027-01-31", "2027-02-14", 1)
	rep.must(201, "PUT", repeatPath(draft), map[string]any{"frequency": "daily", "start_on": "2027-01-31"})
	number := rep.must(200, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{}).JSON["name"].(string)
	if g := rep.must(200, "GET", repeatPath(number), nil).JSON; get(g, "data", "record") != number {
		t.Fatalf("after submit: %v", g)
	}
	// the template is cancelled: the next copy is skipped, the repeat turned off, the owner told
	rep.must(200, "POST", "/api/v1/r/sales_invoice/"+number+"/cancel", map[string]any{})
	setClocks(e, time.Date(2027, 2, 1, 0, 0, 5, 0, wib))
	schedTick(e)
	waitKind(t, e, engine.RepeatJob)
	g := rep.must(200, "GET", repeatPath(number), nil).JSON
	if get(g, "data", "enabled") != false || get(g, "data", "last_result", "reason") != "source_cancelled" || get(g, "data", "next_on") != nil {
		t.Fatalf("cancelled template: %v", g)
	}
	ns := noticesOfKind(t, rep, engine.RepeatFailedKind)
	if len(ns) != 1 || ns[0]["title"] != "Salinan otomatis "+number+" gagal" || ns[0]["severity"] != "warn" ||
		ns[0]["text"] != "Dokumen sumbernya dibatalkan; pengulangan dimatikan." {
		t.Fatalf("failed notice: %v", ns)
	}

	// a copy refused three times in a row turns the repeat off (a customer that no longer exists)
	setClocks(e, time.Date(2027, 2, 1, 10, 0, 0, 0, wib))
	bad := newInvoice(t, rep, "2027-02-01", "2027-02-14", 1)
	rep.must(201, "PUT", repeatPath(bad), map[string]any{"frequency": "daily", "start_on": "2027-02-01"})
	sqlOne(t, e, "update r_sales_invoice set customer = 'CUST-9999' where name = $1 returning 1", bad)
	for d := 2; d <= 4; d++ {
		setClocks(e, time.Date(2027, 2, d, 0, 0, 5, 0, wib))
		schedTick(e)
		waitKind(t, e, engine.RepeatJob)
	}
	runs := rowsOf(rep.must(200, "GET", repeatPath(bad)+"/runs", nil))
	if len(runs) != 3 || get(runs[0], "state") != "failed" || get(runs[0], "reason") == "" {
		t.Fatalf("failed runs: %v", runs)
	}
	g = rep.must(200, "GET", repeatPath(bad), nil).JSON
	if get(g, "data", "enabled") != false || get(g, "data", "last_result", "reason") != "failing" {
		t.Fatalf("after three failures: %v", g)
	}

	// a delete removes the repeat and its runs
	setClocks(e, time.Date(2027, 2, 4, 10, 0, 0, 0, wib))
	gone := newInvoice(t, rep, "2027-02-04", "2027-02-14", 1)
	rep.must(201, "PUT", repeatPath(gone), map[string]any{"frequency": "weekly", "start_on": "2027-02-04"})
	rep.must(204, "DELETE", "/api/v1/r/sales_invoice/"+gone, nil)
	if n := countQ(t, e, "select count(*) from rk_repeats where record = $1", gone); n != 0 {
		t.Fatalf("a deleted record keeps its repeat")
	}

	// a member who leaves: their repeats are turned off
	live := newInvoice(t, rep, "2027-02-04", "2027-02-14", 1)
	rep.must(201, "PUT", repeatPath(live), map[string]any{"frequency": "weekly", "start_on": "2027-02-04"})
	owner.must(204, "DELETE", "/api/v1/team/"+strconv.FormatInt(userID(t, e, "rep@kopisenja.id"), 10), nil)
	g = owner.must(200, "GET", repeatPath(live), nil).JSON
	if get(g, "data", "enabled") != false || get(g, "data", "last_result", "reason") != "owner_left" {
		t.Fatalf("owner left: %v", g)
	}
}
