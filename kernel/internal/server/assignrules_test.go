package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// Assignment rules (contract 0150). complaint is a model of the core app whose rules hand complaints to the outlet
// staff of the complaint's outlet in turn (round_robin) and ideas to whoever has the fewest open ones (least_open).
// outlet_staff reads only its outlets' records (row scope, 0010 §5).

const complaintModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: complaint
label: {id: Keluhan}
naming: KLH-{#####}
title_field: subject
fields:
  - {name: subject, type: data, label: {id: Perihal}, required: true}
  - name: kind
    type: select
    label: {id: Jenis}
    options:
      - {value: complaint, label: {id: Keluhan}}
      - {value: idea, label: {id: Saran}}
  - name: status
    type: select
    label: {id: Status}
    default: "'open'"
    options:
      - {value: open, label: {id: Terbuka}}
      - {value: closed, label: {id: Selesai}}
  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}
assign:
  - name: cs
    label: {id: Keluhan ke tim CS}
    if: kind == 'complaint' && status == 'open'
    role: outlet_staff
    unassign_if: status == 'closed'
    due_days: 2
  - name: ideas
    if: kind == 'idea'
    role: outlet_staff
    strategy: least_open
  - name: broken
    if: int(subject) > 0
    members: [nobody@example.test]
permissions:
  - {role: outlet_staff, read: true, create: true, write: true}
`

// complaintEnv is scopedEnv with the complaint model and outlet staff s1, s2 and s3 at OUT-01 and s4 at OUT-02 (staff
// itself, from scopedEnv, works at OUT-09, which no complaint names). It returns the owner and the four staff ids.
func complaintEnv(t *testing.T) (owner *env, ids []int64) {
	t.Helper()
	owner, _ = scopedEnv(t, []string{"OUT-09"}, func(apps, _ string) {
		if err := os.WriteFile(filepath.Join(apps, "core", "models", "complaint.rk"), []byte(complaintModel), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	ctx := context.Background()
	for i, out := range []string{"OUT-01", "OUT-01", "OUT-01", "OUT-02"} {
		email := fmt.Sprintf("s%d@example.test", i+1)
		id, err := auth.EnsureUser(ctx, owner.s.DB, email, fmt.Sprintf("Staf %d", i+1), "rahasia-123", "kopi-senja", "outlet_staff", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := auth.SetOutlets(ctx, owner.s.DB, "kopi-senja", id, []string{out}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return owner, ids
}

// ruleTasks are the open rule assignments of a complaint: assignee ids in order of creation.
func ruleTasks(t *testing.T, e *env, name string) []int64 {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select assignee from rk_assignments where model = 'complaint' and record = $1 and state = 'open' order by seq", name)
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for _, r := range res.Rows {
		out = append(out, r[0].(int64))
	}
	return out
}

func openCounts(t *testing.T, e *env) map[int64]int64 {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select assignee, count(*) from rk_assignments where model = 'complaint' and state = 'open' group by assignee")
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]int64{}
	for _, r := range res.Rows {
		out[r[0].(int64)] = r[1].(int64)
	}
	return out
}

func newComplaint(t *testing.T, u *env, kind, outlet string) string {
	t.Helper()
	return u.must(201, "POST", "/api/v1/r/complaint", map[string]any{"subject": "Kopi dingin", "kind": kind, "outlet": outlet}).JSON["name"].(string)
}

// Round robin is fair across the three staff of OUT-01, in turn order, and never picks the staff of another outlet;
// concurrent creates still give each the same number (the turn row is locked).
func TestAssignRulesRoundRobinFair(t *testing.T) {
	owner, ids := complaintEnv(t)
	clock(owner)
	var order []int64
	for i := 0; i < 9; i++ {
		n := newComplaint(t, owner, "complaint", "OUT-01")
		got := ruleTasks(t, owner, n)
		if len(got) != 1 {
			t.Fatalf("%s: rule assignments %v", n, got)
		}
		order = append(order, got[0])
	}
	for i, id := range order {
		if id != ids[i%3] {
			t.Fatalf("turn order %v, want s1 s2 s3 repeated (%v)", order, ids[:3])
		}
	}
	// twelve complaints created at once: each of the three gets four more
	var wg sync.WaitGroup
	errs := make(chan string, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := owner.do("POST", "/api/v1/r/complaint", map[string]any{"subject": "Antre lama", "kind": "complaint", "outlet": "OUT-01"}); r.Status != 201 {
				errs <- fmt.Sprintf("%d %s", r.Status, r.Body)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	c := openCounts(t, owner)
	if c[ids[0]] != 7 || c[ids[1]] != 7 || c[ids[2]] != 7 || c[ids[3]] != 0 {
		t.Fatalf("open per staff after 21 complaints at OUT-01: %v (ids %v)", c, ids)
	}

	// the assignment reads as the rule's: due in two days, the label as note, Tugas saya and the notice say so
	n := newComplaint(t, owner, "complaint", "OUT-02") // only s4 works there
	if got := ruleTasks(t, owner, n); len(got) != 1 || got[0] != ids[3] {
		t.Fatalf("OUT-02 complaint went to %v, want s4 %d", got, ids[3])
	}
	s4 := owner.userEnv("s4@example.test", "rahasia-123")
	l := owner.must(200, "GET", "/api/v1/r/complaint/"+n+"/assignments", nil).JSON
	a := get(l, "data", 0).(map[string]any)
	if get(a, "assigned_by", "id") != "rule:cs" || get(a, "assigned_by", "kind") != "rule" || get(a, "assigned_by", "name") != "Aturan Keluhan ke tim CS" ||
		a["due_on"] != "2026-11-01" || a["note"] != "Keluhan ke tim CS" || a["can_cancel"] != true {
		t.Fatalf("rule assignment: %v", a)
	}
	ns := noticesOfKind(t, s4, "kernel.assignment.assigned")
	if len(ns) != 1 || ns[0]["title"] != "Aturan Keluhan ke tim CS menugaskanmu di "+n {
		t.Fatalf("s4's notice: %v", ns)
	}
	if mine := tasksOf(t, s4, ""); len(mine["data"].([]any)) != 1 || get(mine, "data", 0, "can_done") != true || get(mine, "data", 0, "can_cancel") != false {
		t.Fatalf("s4's tasks: %v", mine)
	}
	// a slot of the auto budget, not the mention budget
	res, _ := owner.s.DB.Query(context.Background(), "select count(*) from rk_notice_slots where kind = 'kernel.assignment.assigned' and budget = 'auto'")
	if res.Rows[0][0].(int64) == 0 {
		t.Fatalf("rule notices take auto slots")
	}
}

// Outlet scope: nobody may read a complaint without an outlet, so nothing is assigned, the turn does not move and the
// skip is audited; an expression that fails counts as false and is audited.
func TestAssignRulesOutletScope(t *testing.T) {
	owner, ids := complaintEnv(t)
	clock(owner)
	n := owner.must(201, "POST", "/api/v1/r/complaint", map[string]any{"subject": "Tanpa outlet", "kind": "complaint"}).JSON["name"].(string)
	if got := ruleTasks(t, owner, n); len(got) != 0 {
		t.Fatalf("assigned without anyone in scope: %v", got)
	}
	if a := auditKinds(t, owner, "assignment.rule_skipped"); len(a) != 1 {
		t.Fatalf("rule_skipped audit: %v", a)
	}
	if a := auditKinds(t, owner, "assignment.rule_error"); len(a) == 0 {
		t.Fatalf("the broken rule's error is audited")
	}
	// the next complaint at OUT-01 still starts at s1
	if got := ruleTasks(t, owner, newComplaint(t, owner, "complaint", "OUT-01")); len(got) != 1 || got[0] != ids[0] {
		t.Fatalf("first OUT-01 pick %v, want s1", got)
	}
	// the ideas rule keeps a turn of its own
	if got := ruleTasks(t, owner, newComplaint(t, owner, "idea", "OUT-01")); len(got) != 1 {
		t.Fatalf("idea: %v", got)
	}
}

// Edge-triggered: a closed complaint loses the rule's open task (unassign_if), a reopened one is assigned again to the
// next in turn, an edit of a matching record assigns nothing new, and a task marked done stays done. least_open picks
// the staff with the fewest open tasks.
func TestAssignRulesLifecycle(t *testing.T) {
	owner, ids := complaintEnv(t)
	clock(owner)
	n := newComplaint(t, owner, "complaint", "OUT-01")
	if got := ruleTasks(t, owner, n); len(got) != 1 || got[0] != ids[0] {
		t.Fatalf("first: %v", got)
	}
	owner.must(200, "PATCH", "/api/v1/r/complaint/"+n, map[string]any{"subject": "Kopi dingin sekali"})
	if got := ruleTasks(t, owner, n); len(got) != 1 {
		t.Fatalf("an edit assigned again: %v", got)
	}
	owner.must(200, "PATCH", "/api/v1/r/complaint/"+n, map[string]any{"status": "closed"})
	if got := ruleTasks(t, owner, n); len(got) != 0 {
		t.Fatalf("closing kept the task: %v", got)
	}
	res, _ := owner.s.DB.Query(context.Background(), "select state, closed_by from rk_assignments where record = $1", n)
	if len(res.Rows) != 1 || res.Rows[0][0] != "cancelled" || res.Rows[0][1] != "system" {
		t.Fatalf("unassigned row: %v", res.Rows)
	}
	owner.must(200, "PATCH", "/api/v1/r/complaint/"+n, map[string]any{"status": "open"})
	got := ruleTasks(t, owner, n)
	if len(got) != 1 || got[0] != ids[1] {
		t.Fatalf("reopened goes to the next in turn: %v", got)
	}
	// done by the assignee, then an edit: nothing new
	id := get(owner.must(200, "GET", "/api/v1/r/complaint/"+n+"/assignments", nil).JSON, "data", 0, "id").(string)
	s2 := owner.userEnv("s2@example.test", "rahasia-123")
	s2.must(200, "POST", "/api/v1/r/complaint/"+n+"/assignments/"+id+"/done", nil)
	owner.must(200, "PATCH", "/api/v1/r/complaint/"+n, map[string]any{"subject": "Sudah dibalas"})
	if got := ruleTasks(t, owner, n); len(got) != 0 {
		t.Fatalf("an edit reopened a done task: %v", got)
	}

	// least_open: s1 has none open now, s2 none, s3 none; give s1 and s3 an idea each by hand, then the rule picks s2
	for _, who := range []int64{ids[0], ids[2]} {
		x := owner.must(201, "POST", "/api/v1/r/complaint", map[string]any{"subject": "Catatan", "outlet": "OUT-01"}).JSON["name"].(string)
		owner.must(201, "POST", "/api/v1/r/complaint/"+x+"/assignments", map[string]any{"assignees": []any{who}})
	}
	idea := newComplaint(t, owner, "idea", "OUT-01")
	if got := ruleTasks(t, owner, idea); len(got) != 1 || got[0] != ids[1] {
		t.Fatalf("least_open picked %v, want s2 %d", got, ids[1])
	}
	// an update that makes a saran a complaint starts the cs rule (if: became true)
	x := newComplaint(t, owner, "idea", "OUT-01")
	before := len(ruleTasks(t, owner, x))
	owner.must(200, "PATCH", "/api/v1/r/complaint/"+x, map[string]any{"kind": "complaint"})
	if got := ruleTasks(t, owner, x); len(got) != before+1 {
		t.Fatalf("kind changed to complaint: %v (before %d)", got, before)
	}
}
