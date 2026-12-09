package server

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Assignments and Tugas saya (contract 0113). DEAL-00011 belongs to USR-003 (rep, "Sari"): sales reps read only their
// own deals, so rep2 ("Budi") may not read it, the sales manager and the owner may. The clock is fixedNow (30 Oct 2026,
// Asia/Jakarta).

const dealTasks = "/api/v1/r/deal/DEAL-00011/assignments"

func tasksOf(t *testing.T, u *env, q string) map[string]any {
	t.Helper()
	return u.must(200, "GET", "/api/v1/assignments"+q, nil).JSON
}

func noticesOfKind(t *testing.T, u *env, kind string) []map[string]any {
	t.Helper()
	items, _ := inbox(t, u, "?limit=200")
	out := []map[string]any{}
	for _, it := range items {
		if m := it.(map[string]any); m["kind"] == kind {
			out = append(out, m)
		}
	}
	return out
}

func TestAssignmentsFlow(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	clock(e)
	mgrID, repID, rep2ID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "rep@kopisenja.id"), userID(t, e, "rep2@kopisenja.id")

	// rep hands her deal to the manager, due in three days
	res := rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}, "due_on": "2026-11-02", "note": "  Cek harga\r\nsebelum kirim  "}).JSON
	if res["created"] != float64(1) || len(res["data"].([]any)) != 1 {
		t.Fatalf("assign: %v", res)
	}
	a := get(res, "data", 0).(map[string]any)
	id := a["id"].(string)
	if !strings.HasPrefix(id, "asg_") || a["state"] != "open" || a["due_on"] != "2026-11-02" || a["overdue"] != false || a["note"] != "Cek harga\nsebelum kirim" ||
		get(a, "assignee", "id") != float64(mgrID) || get(a, "assignee", "name") != "Manajer" || get(a, "assigned_by", "id") != "rep@kopisenja.id" ||
		get(a, "assigned_by", "name") != "Sari" || get(a, "assigned_by", "kind") != "user" || a["can_done"] != true || a["can_cancel"] != true || a["can_edit"] != true ||
		a["closed_by"] != nil {
		t.Fatalf("assignment: %v", a)
	}
	// the manager is told, with the due date and note and nothing else of the record
	ns := noticesOfKind(t, mgr, "kernel.assignment.assigned")
	if len(ns) != 1 || ns[0]["title"] != "Sari menugaskanmu di DEAL-00011" || ns[0]["text"] != "Tenggat 2 Nov 2026. Cek harga sebelum kirim" ||
		ns[0]["link"] != "/app/#/r/deal/DEAL-00011" || ns[0]["severity"] != "info" {
		t.Fatalf("assigned notice: %v", ns)
	}
	// assigning again changes nothing and tells nobody again
	again := rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}}).JSON
	if again["created"] != float64(0) || get(again, "data", 0, "id") != id || get(again, "data", 0, "due_on") != "2026-11-02" {
		t.Fatalf("assign again: %v", again)
	}
	if ns := noticesOfKind(t, mgr, "kernel.assignment.assigned"); len(ns) != 1 {
		t.Fatalf("told twice: %v", ns)
	}
	// assigning oneself is allowed and tells nobody
	self := rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{repID}}).JSON
	selfID := get(self, "data", 0, "id").(string)
	if ns := noticesOfKind(t, rep, "kernel.assignment.assigned"); len(ns) != 0 {
		t.Fatalf("told about one's own task: %v", ns)
	}

	// read permission on the record decides, for the caller and for each assignee (one answer that names nobody)
	assertDenied(t, rep2.do("GET", dealTasks, nil), "deal", "read")
	assertDenied(t, rep2.do("POST", dealTasks, map[string]any{"assignees": []any{rep2ID}}), "deal", "read")
	assertDenied(t, rep2.do("GET", dealTasks+"/assignable", nil), "deal", "read")
	var answers []string
	for _, who := range []int64{rep2ID, 987654} {
		r := rep.do("POST", dealTasks, map[string]any{"assignees": []any{mgrID, who}})
		if r.Status != 422 || get(r.JSON, "errors", 0, "code") != "assignee_refused" {
			t.Fatalf("assign %d: %d %s", who, r.Status, r.Body)
		}
		answers = append(answers, string(r.Body))
	}
	if answers[0] != answers[1] || strings.Contains(answers[0], "Budi") {
		t.Fatalf("refusals differ or name someone: %v", answers)
	}
	names := []string{}
	for _, m := range rowsOf(rep.must(200, "GET", dealTasks+"/assignable", nil)) {
		names = append(names, get(m, "name").(string))
	}
	if strings.Join(names, ",") != "Dede Kurniawan,Manajer,Sari" {
		t.Fatalf("assignable: %v", names)
	}

	// input rules
	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"assignees": []any{}}, "required"},
		{map[string]any{"assignees": []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}}, "too_many_assignees"},
		{map[string]any{"assignees": []any{mgrID}, "due_on": "2026-10-29"}, "due_in_past"},
		{map[string]any{"assignees": []any{mgrID}, "due_on": "30/10/2026"}, "invalid"},
		{map[string]any{"assignees": []any{mgrID}, "note": strings.Repeat("a", 501)}, "too_long"},
	} {
		if r := owner.do("POST", dealTasks, c.body); r.Status != 422 || get(r.JSON, "errors", 0, "code") != c.code {
			t.Fatalf("%v: %d %s", c.body, r.Status, r.Body)
		}
	}
	if r := owner.do("POST", dealTasks, map[string]any{"assignees": []any{mgrID}, "note": strings.Repeat("a", 20000)}); r.Status != 413 {
		t.Fatalf("large request: %d", r.Status)
	}
	owner.must(404, "GET", "/api/v1/r/deal/DEAL-99999/assignments", nil)
	owner.must(404, "POST", dealTasks+"/asg_nope/done", nil)

	// Tugas saya: the manager's own, with what they may do
	mine := tasksOf(t, mgr, "")
	if len(mine["data"].([]any)) != 1 || mine["open"] != float64(1) || mine["overdue"] != float64(0) || mine["next"] != nil ||
		get(mine, "data", 0, "id") != id || get(mine, "data", 0, "can_done") != true || get(mine, "data", 0, "can_cancel") != false {
		t.Fatalf("manager's tasks: %v", mine)
	}
	if r := mgr.do("PATCH", dealTasks+"/"+id, map[string]any{"note": "x"}); r.Status != 403 || get(r.JSON, "error", "code") != "not_assigner" {
		t.Fatalf("assignee edits: %d %s", r.Status, r.Body)
	}
	if r := mgr.do("POST", dealTasks+"/"+id+"/cancel", nil); r.Status != 403 || get(r.JSON, "error", "code") != "not_assigner" {
		t.Fatalf("assignee cancels: %d %s", r.Status, r.Body)
	}
	if r := owner.do("POST", dealTasks+"/"+selfID+"/done", nil); r.Status != 200 { // the owner may close any
		t.Fatalf("owner closes: %d %s", r.Status, r.Body)
	}
	if r := rep2.do("GET", "/api/v1/assignments", nil); r.Status != 200 || len(rowsOf(r)) != 0 {
		t.Fatalf("rep2's tasks: %d %s", r.Status, r.Body)
	}

	// the assigner edits; a changed due date must not be in the past
	ed := rep.must(200, "PATCH", dealTasks+"/"+id, map[string]any{"due_on": "2026-11-05", "note": "Cek harga"}).JSON
	if ed["due_on"] != "2026-11-05" || ed["note"] != "Cek harga" {
		t.Fatalf("edited: %v", ed)
	}
	if r := rep.do("PATCH", dealTasks+"/"+id, map[string]any{"due_on": "2026-10-01"}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "due_in_past" {
		t.Fatalf("past due: %d %s", r.Status, r.Body)
	}

	// the list filter: only the caller's open assignments
	l := mgr.must(200, "GET", "/api/v1/r/deal?assigned_to=me", nil)
	if len(rowsOf(l)) != 1 || get(rowsOf(l)[0], "name") != "DEAL-00011" || l.JSON["total"] != float64(1) {
		t.Fatalf("assigned_to=me: %s", l.Body)
	}
	if agg := mgr.must(200, "GET", "/api/v1/aggregate/deal?assigned_to=me", nil).JSON; agg["count"] != float64(1) {
		t.Fatalf("aggregate assigned_to=me: %v", agg)
	}
	if r := mgr.do("GET", "/api/v1/r/deal?assigned_to=rep@kopisenja.id", nil); r.Status != 400 {
		t.Fatalf("assigned_to someone else: %d %s", r.Status, r.Body)
	}
	if r := owner.must(200, "GET", "/api/v1/r/deal?assigned_to=me", nil); len(rowsOf(r)) != 0 {
		t.Fatalf("owner has no tasks: %s", r.Body)
	}

	// done: it leaves the manager's open tasks and the list filter
	done := mgr.must(200, "POST", dealTasks+"/"+id+"/done", nil).JSON
	if done["state"] != "done" || get(done, "closed_by", "id") != "manager@kopisenja.id" || get(done, "closed_by", "name") != "Manajer" || done["can_done"] != false {
		t.Fatalf("done: %v", done)
	}
	if r := mgr.do("POST", dealTasks+"/"+id+"/done", nil); r.Status != 409 || get(r.JSON, "error", "code") != "closed" {
		t.Fatalf("done twice: %d %s", r.Status, r.Body)
	}
	if mine := tasksOf(t, mgr, ""); len(mine["data"].([]any)) != 0 || mine["open"] != float64(0) {
		t.Fatalf("after done: %v", mine)
	}
	if closed := tasksOf(t, mgr, "?state=closed"); len(closed["data"].([]any)) != 1 || get(closed, "data", 0, "state") != "done" {
		t.Fatalf("closed tasks: %v", closed)
	}
	if r := mgr.must(200, "GET", "/api/v1/r/deal?assigned_to=me", nil); len(rowsOf(r)) != 0 {
		t.Fatalf("a done task still filters: %s", r.Body)
	}
	mgr.must(400, "GET", "/api/v1/assignments?state=x", nil)
	// the record's list: open first, then closed
	rl := owner.must(200, "GET", dealTasks, nil)
	if len(rowsOf(rl)) != 2 {
		t.Fatalf("record's assignments: %s", rl.Body)
	}
	// a new assignment after a done one is a new row
	if r := rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}}).JSON; r["created"] != float64(1) || get(r, "data", 0, "id") == id {
		t.Fatalf("reassign after done: %v", r)
	}
	// the assigner cancels: it leaves the assignee's open tasks, and a cancelled one cannot be done
	reopen := get(rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}}).JSON, "data", 0, "id").(string)
	if c := rep.must(200, "POST", dealTasks+"/"+reopen+"/cancel", nil).JSON; c["state"] != "cancelled" || get(c, "closed_by", "id") != "rep@kopisenja.id" {
		t.Fatalf("cancelled: %v", c)
	}
	if r := mgr.do("POST", dealTasks+"/"+reopen+"/done", nil); r.Status != 409 || get(r.JSON, "error", "code") != "closed" {
		t.Fatalf("done after cancel: %d %s", r.Status, r.Body)
	}
	if mine := tasksOf(t, mgr, ""); mine["open"] != float64(0) {
		t.Fatalf("after cancel: %v", mine)
	}
	// audits never hold the note
	for _, k := range []string{"assignment.added", "assignment.edited", "assignment.done", "assignment.cancelled"} {
		as := auditKinds(t, e, k)
		if len(as) == 0 {
			t.Fatalf("no %s audit", k)
		}
		for _, au := range as {
			if _, has := au["data"].(map[string]any)["note"]; has || au["target"] != "deal/DEAL-00011" {
				t.Fatalf("%s audit: %v", k, au)
			}
		}
	}
	// a token minted for the member API is not a person
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "tim", "scopes": []any{auth.ScopeMembersWrite}}).JSON["token"].(string)
	if r := (&env{t: t, ts: e.ts, token: tok}).do("GET", "/api/v1/assignments", nil); r.Status != 403 || get(r.JSON, "error", "code") != "scope_limited" {
		t.Fatalf("members:write token: %d %s", r.Status, r.Body)
	}
}

// Contract 0113 §5: an assignment past its due date tells the assignee once per due date, through the chores; Tugas saya
// puts overdue ones first.
func TestAssignmentOverdue(t *testing.T) {
	e, owner, mgr, rep, _ := approvalEnv(t, nil)
	advance := clock(e)
	mgrID := userID(t, e, "manager@kopisenja.id")
	ctx := pg.WithOrg(context.Background(), "")
	run := func() int {
		t.Helper()
		n, err := e.s.Engine.OverdueAssignments(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	id := get(rep.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}, "due_on": "2026-10-31", "note": "Telepon pelanggan"}).JSON, "data", 0, "id").(string)
	inv := owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	owner.must(201, "POST", "/api/v1/r/sales_invoice/"+inv+"/assignments", map[string]any{"assignees": []any{mgrID}})
	if n := run(); n != 0 {
		t.Fatalf("nothing is overdue yet: %d", n)
	}
	advance(24 * time.Hour) // 31 Oct: due today, not overdue
	if n := run(); n != 0 {
		t.Fatalf("due today is not overdue: %d", n)
	}
	advance(24 * time.Hour) // 1 Nov
	if n := run(); n != 1 {
		t.Fatalf("overdue run: %d", n)
	}
	if n := run(); n != 0 {
		t.Fatalf("told twice: %d", n)
	}
	ns := noticesOfKind(t, mgr, "kernel.assignment.overdue")
	if len(ns) != 1 || ns[0]["title"] != "Tugas di DEAL-00011 lewat tenggat" || ns[0]["text"] != "Tenggatnya 31 Okt 2026. Telepon pelanggan" || ns[0]["severity"] != "warn" {
		t.Fatalf("overdue notice: %v", ns)
	}
	mine := tasksOf(t, mgr, "")
	if mine["open"] != float64(2) || mine["overdue"] != float64(1) || get(mine, "data", 0, "id") != id || get(mine, "data", 0, "overdue") != true ||
		get(mine, "data", 1, "overdue") != false {
		t.Fatalf("overdue first: %v", mine)
	}
	// a new due date tells again once it passes
	rep.must(200, "PATCH", dealTasks+"/"+id, map[string]any{"due_on": "2026-11-03"})
	if n := run(); n != 0 {
		t.Fatalf("after a new date: %d", n)
	}
	advance(3 * 24 * time.Hour) // 4 Nov
	if n := run(); n != 1 {
		t.Fatalf("the new date passed: %d", n)
	}
	if ns := noticesOfKind(t, mgr, "kernel.assignment.overdue"); len(ns) != 2 {
		t.Fatalf("overdue notices: %v", ns)
	}
	// a done task is never overdue
	mgr.must(200, "POST", dealTasks+"/"+id+"/done", nil)
	rep.must(200, "GET", dealTasks, nil)
	if mine := tasksOf(t, mgr, ""); mine["overdue"] != float64(0) {
		t.Fatalf("after done: %v", mine)
	}
	// both kinds are in the notice choices, mailed by default
	got := map[string]bool{}
	for _, k := range mgr.must(200, "GET", "/api/v1/notices/prefs", nil).JSON["kinds"].([]any) {
		if s := get(k, "kind").(string); strings.HasPrefix(s, "kernel.assignment.") && get(k, "mail") == true {
			got[s] = true
		}
	}
	if !got["kernel.assignment.assigned"] || !got["kernel.assignment.overdue"] {
		t.Fatalf("notice kinds: %v", got)
	}
}

// Contract 0113 §6: a submit moves a record's assignments to its number, a delete removes them, and a member who leaves
// has their open assignments cancelled.
func TestAssignmentLifecycle(t *testing.T) {
	e, owner, mgr, rep, _ := approvalEnv(t, nil)
	mgrID, repID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "rep@kopisenja.id")
	draft := rep.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	rep.must(201, "POST", "/api/v1/r/sales_invoice/"+draft+"/assignments", map[string]any{"assignees": []any{mgrID}, "note": "periksa"})
	number := rep.must(200, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{}).JSON["name"].(string)
	if number == draft {
		t.Fatalf("submit kept the draft name")
	}
	if l := owner.must(200, "GET", "/api/v1/r/sales_invoice/"+number+"/assignments", nil); len(rowsOf(l)) != 1 || get(rowsOf(l)[0], "record") != number {
		t.Fatalf("after submit: %s", l.Body)
	}
	if mine := tasksOf(t, mgr, ""); get(mine, "data", 0, "record") != number {
		t.Fatalf("Tugas saya after submit: %v", mine)
	}

	// a delete removes them
	d := owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	owner.must(201, "POST", "/api/v1/r/sales_invoice/"+d+"/assignments", map[string]any{"assignees": []any{mgrID}})
	owner.must(204, "DELETE", "/api/v1/r/sales_invoice/"+d, nil)
	if n := countQ(t, e, "select count(*) from rk_assignments where record = $1", d); n != 0 {
		t.Fatalf("a deleted record keeps %d assignments", n)
	}

	// a member who leaves: their open assignments are cancelled by the system
	owner.must(201, "POST", dealTasks, map[string]any{"assignees": []any{repID}})
	owner.must(204, "DELETE", "/api/v1/team/"+strconv.FormatInt(repID, 10), nil)
	if n := countQ(t, e, "select count(*) from rk_assignments where assignee = $1 and state = 'cancelled' and closed_by = 'system'", repID); n != 1 {
		t.Fatalf("cancelled on leaving: %d", n)
	}
}

// Contract 0113 §4: the rate per assigner and for the assistant.
func TestAssignmentRate(t *testing.T) {
	e, owner, mgr, _, _ := approvalEnv(t, nil)
	advance := clock(e)
	mgrID := userID(t, e, "manager@kopisenja.id")
	mk := func() string {
		return owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	}
	for i := 0; i < 10; i++ {
		owner.must(201, "POST", "/api/v1/r/sales_invoice/"+mk()+"/assignments", map[string]any{"assignees": []any{mgrID}})
	}
	inv := mk()
	if r := owner.do("POST", "/api/v1/r/sales_invoice/"+inv+"/assignments", map[string]any{"assignees": []any{mgrID}}); r.Status != 429 || get(r.JSON, "error", "code") != "assign_rate" {
		t.Fatalf("11th in a minute: %d %s", r.Status, r.Body)
	}
	// re-assigning someone who already has it adds nothing and is not counted
	mgr.must(201, "POST", dealTasks, map[string]any{"assignees": []any{mgrID}})
	advance(61 * time.Second)
	owner.must(201, "POST", "/api/v1/r/sales_invoice/"+inv+"/assignments", map[string]any{"assignees": []any{mgrID}})

	// the assistant: 5 an hour per organisation, inbox only
	ai := assistantEnv(t, e, 10*time.Minute)
	for i := 0; i < 5; i++ {
		r := call(ai, "rangka_assign", map[string]any{"model": "sales_invoice", "name": mk(), "assignees": []any{mgrID}, "note": "lihat contoh.com/masuk"})
		if get(r, "data", 0, "assigned_by", "kind") != "assistant" {
			t.Fatalf("assistant assignment: %v", r)
		}
	}
	res := rpc(ai, 9, "tools/call", map[string]any{"name": "rangka_assign", "arguments": map[string]any{"model": "sales_invoice", "name": mk(), "assignees": []any{mgrID}}})
	if res["isError"] != true || get(res, "structuredContent", "error", "code") != "assign_rate" {
		t.Fatalf("6th assistant assignment: %v", res)
	}
	var fromAI []map[string]any
	for _, n := range noticesOfKind(t, mgr, "kernel.assignment.assigned") {
		if strings.HasPrefix(n["title"].(string), "Asisten (atas nama ") {
			fromAI = append(fromAI, n)
		}
	}
	if len(fromAI) != 5 || strings.Contains(fromAI[0]["text"].(string), "contoh.com") {
		t.Fatalf("assistant notices: %v", fromAI)
	}
}

// Contract 0113 §7: the MCP tools, with a person's token, apply the same rules.
func TestAssignmentsMCP(t *testing.T) {
	e, _, mgr, rep, _ := approvalEnv(t, nil)
	mgrID := userID(t, e, "manager@kopisenja.id")
	tok := rep.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	pt := &env{t: t, ts: e.ts, token: tok}
	a := call(pt, "rangka_assign", map[string]any{"model": "deal", "name": "DEAL-00011", "assignees": []any{mgrID}, "due_on": "2026-12-01"})
	id := get(a, "data", 0, "id").(string)
	if get(a, "data", 0, "assigned_by", "kind") != "user" {
		t.Fatalf("a person's token assigns as the person: %v", a)
	}
	mtok := mgr.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	mt := &env{t: t, ts: e.ts, token: mtok}
	if l := call(mt, "rangka_tasks", map[string]any{}); len(l["data"].([]any)) != 1 || get(l, "data", 0, "id") != id {
		t.Fatalf("rangka_tasks: %v", l)
	}
	if d := call(mt, "rangka_task_done", map[string]any{"model": "deal", "name": "DEAL-00011", "id": id}); d["state"] != "done" {
		t.Fatalf("rangka_task_done: %v", d)
	}
	if l := call(mt, "rangka_tasks", map[string]any{}); len(l["data"].([]any)) != 0 {
		t.Fatalf("after done: %v", l)
	}
	res := rpc(pt, 9, "tools/call", map[string]any{"name": "rangka_assign", "arguments": map[string]any{"model": "deal", "name": "DEAL-00012", "assignees": []any{mgrID}}})
	if res["isError"] != true || get(res, "structuredContent", "error", "code") != "permission_denied" {
		t.Fatalf("rep's token on another rep's deal: %v", res)
	}
}

// Contract 0113 §2 with row scope (0010 §5): staff of OUT-01 cannot be assigned OUT-02's invoices, and see only their
// own tasks.
func TestAssignmentsRowScope(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	staffID := userID(t, owner, "staff@example.test")
	mk := func(outlet string) string {
		return owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": outlet,
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	}
	one, two := mk("OUT-01"), mk("OUT-02")
	if r := owner.do("POST", "/api/v1/r/sales_invoice/"+two+"/assignments", map[string]any{"assignees": []any{staffID}}); r.Status != 422 ||
		get(r.JSON, "errors", 0, "code") != "assignee_refused" {
		t.Fatalf("assign staff on OUT-02: %d %s", r.Status, r.Body)
	}
	owner.must(201, "POST", "/api/v1/r/sales_invoice/"+one+"/assignments", map[string]any{"assignees": []any{staffID}, "note": "hitung stok"})
	mine := staff.must(200, "GET", "/api/v1/assignments", nil).JSON
	if len(mine["data"].([]any)) != 1 || get(mine, "data", 0, "record") != one || get(mine, "data", 0, "can_cancel") != false {
		t.Fatalf("staff's tasks: %v", mine)
	}
	assertDenied(t, staff.do("GET", "/api/v1/r/sales_invoice/"+two+"/assignments", nil), "sales_invoice", "read")
}
