package engine

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0107 §3, §5: running a transition on the §1 example (wfModel in workflow_gate_test.go).

// transition runs a transition as a and returns the record.
func (f *wfFixture) transition(t *testing.T, a Actor, name, tr string, values map[string]any) store.Record {
	t.Helper()
	res, err := f.e.Transition(f.ctx, a, "pembayaran", name, tr, values)
	if err != nil {
		t.Fatalf("%s: %v", tr, err)
	}
	return res.Record
}

// get reads a record as a kernel actor.
func (f *wfFixture) get(t *testing.T, name string) store.Record {
	t.Helper()
	rec, err := f.e.Get(f.ctx, Actor{Org: "wf", ID: "system", System: true}, "pembayaran", name)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// hook runs fn as a hook of a unit of work by a.
func (f *wfFixture) hook(a Actor, fn func(h *HookCtx) error) error {
	return f.e.run(f.ctx, a, func(o *op) error { return fn(&HookCtx{op: o}) })
}

// transitions are the history versions of name that carry a transition entry, oldest first.
func (f *wfFixture) transitions(t *testing.T, name string) []VersionItem {
	t.Helper()
	page, err := f.e.Versions(f.ctx, Actor{Org: "wf", ID: "system", System: true}, "pembayaran", name, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []VersionItem
	for i := len(page.Data) - 1; i >= 0; i-- {
		if page.Data[i].Transition != nil {
			out = append(out, page.Data[i])
		}
	}
	return out
}

// diperiksa makes a draft as the staff member and runs ajukan on it.
func (f *wfFixture) diperiksa(t *testing.T, total float64) string {
	t.Helper()
	name := f.create(t, f.staff, map[string]any{"total": total})
	f.transition(t, f.staff, name, "ajukan", nil)
	return name
}

func TestTransitionHappyPath(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.creator, map[string]any{"total": 100})
	rec := f.transition(t, f.creator, name, "ajukan", nil) // creator holds no staff role: the creator pseudo-role
	if rec["state"] != "diperiksa" || toInt(rec["docstatus"]) != 0 {
		t.Fatalf("record = %v", rec)
	}
	if got := f.get(t, name); got["state"] != "diperiksa" {
		t.Fatalf("stored state = %v", got["state"])
	}
	tr := f.transitions(t, name)
	if len(tr) != 1 {
		t.Fatalf("history transitions = %d, want 1", len(tr))
	}
	v := tr[0]
	if v.Op != "transitioned" || v.Transition.Name != "ajukan" || v.Transition.From != "draft" || v.Transition.To != "diperiksa" {
		t.Fatalf("history = %+v %+v", v, v.Transition)
	}
	if v.Actor != f.creator.ID {
		t.Fatalf("history actor = %s", v.Actor)
	}
}

func TestTransitionForbiddenRole(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 100)
	// the grants decide first: staff has no submit grant; the org owner has every grant but not the manager role
	_, err := f.e.Transition(f.ctx, f.staff, "pembayaran", name, "setujui", nil)
	var pe *PermissionError
	if !errors.As(err, &pe) || pe.Action != "submit" {
		t.Fatalf("staff: want permission_denied submit, got %v", err)
	}
	_, err = f.e.Transition(f.ctx, f.owner, "pembayaran", name, "setujui", nil)
	wantWfStatus(t, err, 403, "transition_forbidden")
	other := f.create(t, f.creator, map[string]any{"total": 1})
	_, err = f.e.Transition(f.ctx, f.manager, "pembayaran", other, "ajukan", nil) // not the creator, not staff
	wantWfStatus(t, err, 403, "transition_forbidden")
}

func TestTransitionWrongFrom(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	_, err := f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", nil)
	se := wantWfStatus(t, err, 409, "state_changed")
	if se.Detail["state"] != "draft" {
		t.Fatalf("detail = %v", se.Detail)
	}
}

func TestTransitionUnknown(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	_, err := f.e.Transition(f.ctx, f.staff, "pembayaran", name, "terbang", nil)
	wantWfStatus(t, err, 422, "unknown_transition")
}

func TestTransitionCondition(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 0)
	_, err := f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", nil)
	wantWfStatus(t, err, 422, "transition_condition")
	if got := f.get(t, name); got["state"] != "diperiksa" {
		t.Fatalf("state = %v", got["state"])
	}
}

func TestTransitionRequire(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 100)
	_, err := f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", nil)
	wantWfStatus(t, err, 422, "transition_condition")
	_, err = f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", map[string]any{"alasan_tolak": ""})
	wantWfStatus(t, err, 422, "transition_condition")
	before := len(f.transitions(t, name))
	rec := f.transition(t, f.checker, name, "tolak", map[string]any{"alasan_tolak": "kurang bukti"})
	if rec["state"] != "draft" || rec["alasan_tolak"] != "kurang bukti" {
		t.Fatalf("record = %v", rec)
	}
	got := f.get(t, name)
	if got["state"] != "draft" || got["alasan_tolak"] != "kurang bukti" {
		t.Fatalf("stored = %v", got)
	}
	tr := f.transitions(t, name)
	if len(tr) != before+1 {
		t.Fatalf("transitions %d → %d", before, len(tr))
	}
	// one write: the version carries both the state and the reason
	var fields []string
	for _, vf := range tr[len(tr)-1].Fields {
		fields = append(fields, vf.Field)
	}
	if strings.Join(fields, ",") != "alasan_tolak,state" {
		t.Fatalf("version fields = %v", fields)
	}
}

func TestTransitionExtraValues(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 100)
	_, err := f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", map[string]any{"alasan_tolak": "x", "total": 5})
	wantWfStatus(t, err, 422, "field_not_allowed")
	_, err = f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", map[string]any{"alasan_tolak": "x", "state": "dibayar"})
	wantWfStatus(t, err, 422, "field_not_allowed")
	if got := f.get(t, name); got["state"] != "diperiksa" || toInt(got["total"]) != 100 {
		t.Fatalf("stored = %v", got)
	}
}

// hookFixture is the workflow fixture with on_submit and on_cancel hooks that record the state they see.
func hookFixture(t *testing.T) (*wfFixture, *[]string) {
	var seen []string
	f := setupWorkflowFiles(t, wfModel, nil, func(r *meta.Registry) {
		m := r.Models["pembayaran"]
		m.OnSubmit, m.OnCancel = []string{"keu.tandai"}, []string{"keu.batal"}
	})
	f.e.Hooks["keu.tandai"] = func(h *HookCtx) (map[string]any, error) {
		seen = append(seen, "submit:"+str(h.Record["state"]))
		return nil, nil
	}
	f.e.Hooks["keu.batal"] = func(h *HookCtx) (map[string]any, error) {
		seen = append(seen, "cancel:"+str(h.Record["state"]))
		return nil, nil
	}
	return f, &seen
}

func TestTransitionSubmits(t *testing.T) {
	f, seen := hookFixture(t)
	name := f.diperiksa(t, 5000000)
	rec := f.transition(t, f.manager, name, "setujui", nil)
	newName := str(rec["name"])
	if toInt(rec["docstatus"]) != 1 || rec["state"] != "disetujui" {
		t.Fatalf("record = %v", rec)
	}
	if strings.HasPrefix(newName, "DRAFT-") || newName == name {
		t.Fatalf("not renamed: %s", newName)
	}
	if strings.Join(*seen, ",") != "submit:disetujui" {
		t.Fatalf("hooks saw %v", *seen)
	}
	got := f.get(t, newName)
	if toInt(got["docstatus"]) != 1 || got["state"] != "disetujui" {
		t.Fatalf("stored = %v", got)
	}
	tr := f.transitions(t, newName)
	if len(tr) != 2 || tr[1].Op != "submitted" || tr[1].Transition.From != "diperiksa" || tr[1].Transition.To != "disetujui" {
		t.Fatalf("history = %+v", tr)
	}
}

func TestTransitionCancels(t *testing.T) {
	f, seen := hookFixture(t)
	name := str(f.transition(t, f.manager, f.diperiksa(t, 100), "setujui", nil)["name"])
	rec := f.transition(t, f.manager, name, "batalkan", nil)
	if toInt(rec["docstatus"]) != 2 || rec["state"] != "batal" {
		t.Fatalf("record = %v", rec)
	}
	if strings.Join(*seen, ",") != "submit:disetujui,cancel:batal" {
		t.Fatalf("hooks saw %v", *seen)
	}
	if got := f.get(t, name); toInt(got["docstatus"]) != 2 || got["state"] != "batal" {
		t.Fatalf("stored = %v", got)
	}
	tr := f.transitions(t, name)
	if last := tr[len(tr)-1]; last.Op != "cancelled" || last.Transition.Name != "batalkan" {
		t.Fatalf("history = %+v", last)
	}
}

func TestTransitionSubmittedNarrow(t *testing.T) {
	// lunas may set catatan and, as a later model edit the validator never saw, total
	f := setupWorkflowFiles(t, wfModel, nil, func(r *meta.Registry) {
		r.Models["pembayaran"].Workflow.Transition("lunas").Fields = []string{"catatan", "total"}
	})
	name := str(f.transition(t, f.manager, f.diperiksa(t, 100), "setujui", nil)["name"])
	before := f.get(t, name)
	sys := Actor{Org: "wf", ID: "system", System: true}

	err := f.hook(sys, func(h *HookCtx) error {
		_, err := h.Transition("pembayaran", name, "lunas", map[string]any{"total": 5})
		return err
	})
	wantWfStatus(t, err, 409, "immutable")

	var rec store.Record
	err = f.hook(sys, func(h *HookCtx) error {
		var err error
		rec, err = h.Transition("pembayaran", name, "lunas", map[string]any{"catatan": "lunas transfer"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec["state"] != "dibayar" || toInt(rec["docstatus"]) != 1 {
		t.Fatalf("record = %v", rec)
	}
	after := f.get(t, name)
	for k, v := range before {
		switch k {
		case "state", "catatan", "modified_at", "status":
			continue
		}
		if str(after[k]) != str(v) {
			t.Fatalf("%s changed: %v → %v", k, v, after[k])
		}
	}
	if after["state"] != "dibayar" || after["catatan"] != "lunas transfer" {
		t.Fatalf("stored = %v", after)
	}
	tr := f.transitions(t, name)
	last := tr[len(tr)-1]
	var fields []string
	for _, vf := range last.Fields {
		fields = append(fields, vf.Field)
	}
	if last.Op != "transitioned" || last.Transition.Name != "lunas" || strings.Join(fields, ",") != "catatan,state" {
		t.Fatalf("history = %+v (%v)", last, fields)
	}
}

func TestTransitionAutoOnly(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 100)
	sys := Actor{Org: "wf", ID: "system", System: true}
	err := f.hook(sys, func(h *HookCtx) error {
		_, err := h.Transition("pembayaran", name, "setujui", nil)
		return err
	})
	wantWfStatus(t, err, 403, "transition_forbidden")
	// a hook running under a manager's request is still Go code: setujui is not auto
	err = f.hook(f.manager, func(h *HookCtx) error {
		_, err := h.Transition("pembayaran", name, "setujui", nil)
		return err
	})
	wantWfStatus(t, err, 403, "transition_forbidden")

	approved := str(f.transition(t, f.manager, name, "setujui", nil)["name"])
	_, err = f.e.Transition(f.ctx, f.manager, "pembayaran", approved, "lunas", nil)
	wantWfStatus(t, err, 403, "transition_forbidden")
	if got := f.get(t, approved); got["state"] != "disetujui" {
		t.Fatalf("state = %v", got["state"])
	}
}

func TestTransitionConcurrentOneWins(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = f.e.Transition(f.ctx, f.staff, "pembayaran", name, "ajukan", nil)
		}(i)
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		wantWfStatus(t, err, 409, "state_changed")
	}
	if ok != 1 {
		t.Fatalf("successes = %d (%v)", ok, errs)
	}
	if n := len(f.transitions(t, name)); n != 1 {
		t.Fatalf("history transitions = %d, want 1", n)
	}
}

func TestTransitionsAvailable(t *testing.T) {
	f := setupWorkflow(t)
	names := func(list []AvailableTransition) string {
		var out []string
		for _, x := range list {
			out = append(out, x.Name)
		}
		return strings.Join(out, ",")
	}
	draft := f.create(t, f.staff, map[string]any{"total": 100})
	list, err := f.e.Transitions(f.ctx, f.staff, "pembayaran", draft)
	if err != nil || names(list) != "ajukan" {
		t.Fatalf("staff in draft: %v %v", names(list), err)
	}
	if list[0].Label != "Ajukan" || list[0].To != "diperiksa" || list[0].Held {
		t.Fatalf("ajukan = %+v", list[0])
	}
	if list, _ := f.e.Transitions(f.ctx, f.manager, "pembayaran", draft); len(list) != 0 {
		t.Fatalf("manager in someone's draft: %v", names(list))
	}

	small := f.diperiksa(t, 100)
	list, err = f.e.Transitions(f.ctx, f.manager, "pembayaran", small)
	if err != nil || names(list) != "setujui" || list[0].Held {
		t.Fatalf("manager in diperiksa (small): %+v %v", list, err)
	}
	big := f.diperiksa(t, 20000000)
	list, err = f.e.Transitions(f.ctx, f.manager, "pembayaran", big)
	if err != nil || names(list) != "setujui" || !list[0].Held {
		t.Fatalf("manager in diperiksa (big): %+v %v", list, err)
	}
	list, err = f.e.Transitions(f.ctx, f.checker, "pembayaran", small)
	if err != nil || names(list) != "tolak" || strings.Join(list[0].Fields, ",") != "alasan_tolak" || strings.Join(list[0].Require, ",") != "alasan_tolak" {
		t.Fatalf("checker in diperiksa: %+v %v", list, err)
	}
	zero := f.diperiksa(t, 0) // setujui's if fails: left out
	if list, _ := f.e.Transitions(f.ctx, f.manager, "pembayaran", zero); len(list) != 0 {
		t.Fatalf("manager on a zero total: %v", names(list))
	}
}

func TestTransitionRowScope(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100, "outlet": "B"})
	out := Actor{Org: "wf", ID: "outlet@wf.test", UserName: "outlet@wf.test", Roles: []string{"outlet_staff"}, Outlets: []string{"A"}, Human: true}
	_, err := f.e.Transition(f.ctx, out, "pembayaran", name, "ajukan", nil)
	wantWfStatus(t, err, 404, "not_found")
	_, err = f.e.Transitions(f.ctx, out, "pembayaran", name)
	wantWfStatus(t, err, 404, "not_found")
	viewer := Actor{Org: "wf", ID: "lihat@wf.test", Roles: []string{"nobody"}, Human: true}
	_, err = f.e.Transition(f.ctx, viewer, "pembayaran", name, "ajukan", nil)
	wantWfStatus(t, err, 404, "not_found")
}

func TestTransitionEmitsEvent(t *testing.T) {
	files := map[string]string{
		"keu/models/wf_log.rk": unitHead + `model.json
name: wf_log
label: {id: Log tahap}
fields:
  - {name: dari, type: data}
  - {name: ke, type: data}
  - {name: lewat, type: data}
  - {name: dok, type: data}
permissions:
  - {role: staff, read: true, create: true}
`,
		// validated on updated (Task 6 adds transitioned to the validator), moved to transitioned below
		"keu/flows/catat_tahap.rk": unitHead + `flow.json
name: catat_tahap
label: {id: Catat tahap}
on: pembayaran.updated
if: "event.to == 'diperiksa'"
steps:
  - {create: wf_log, set: {dari: event.from, ke: event.to, lewat: event.transition, dok: event.before.state}}
`,
	}
	f := setupWorkflowFiles(t, wfModel, files, func(r *meta.Registry) { r.Flows["catat_tahap"].On = "pembayaran.transitioned" })
	logs := func() []store.Record {
		t.Helper()
		l, _, err := f.e.List(f.ctx, Actor{Org: "wf", ID: "system", System: true}, "wf_log", ListOpts{})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	name := f.diperiksa(t, 100)
	got := logs()
	if len(got) != 1 {
		t.Fatalf("flow ran %d times, want 1", len(got))
	}
	if l := got[0]; l["dari"] != "draft" || l["ke"] != "diperiksa" || l["lewat"] != "ajukan" || l["dok"] != "draft" {
		t.Fatalf("log = %v", l)
	}
	f.transition(t, f.checker, name, "tolak", map[string]any{"alasan_tolak": "x"}) // to draft: the flow's if: skips it
	if n := len(logs()); n != 1 {
		t.Fatalf("flow ran %d times after tolak, want 1", n)
	}
}

// A model approvals: policy on submit holds a transition into a submitted state like any submit (§3 Existing
// approvals): nothing moves.
func TestTransitionHeldBySubmitPolicy(t *testing.T) {
	model := strings.Replace(wfModel, "workflow:\n", `approvals:
  - name: direksi
    on: submit
    approvers: [direktur]
    label: {id: Persetujuan direksi}
workflow:
`, 1)
	f := setupWorkflowModel(t, model)
	name := f.diperiksa(t, 100)
	res, err := f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Held) != 1 || res.Held[0].State != "pending" {
		t.Fatalf("held = %+v", res.Held)
	}
	got := f.get(t, name)
	if got["state"] != "diperiksa" || toInt(got["docstatus"]) != 0 {
		t.Fatalf("stored = %v", got)
	}
	if n := len(f.transitions(t, name)); n != 1 {
		t.Fatalf("history transitions = %d, want 1 (ajukan)", n)
	}
}

// The history's transition entry follows the workflow field's visibility (contract 0027): an auditor, from whom the
// state is hidden, sees neither the entry nor the version of a transition that changed nothing else.
func TestTransitionHistoryHiddenState(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 100)
	auditor := Actor{Org: "wf", ID: "audit@wf.test", UserName: "audit@wf.test", Roles: []string{"auditor"}, Human: true}
	page, err := f.e.Versions(f.ctx, auditor, "pembayaran", name, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range page.Data {
		if v.Transition != nil || v.Op == "transitioned" {
			t.Fatalf("auditor sees %+v", v)
		}
	}
	if len(f.transitions(t, name)) != 1 {
		t.Fatal("the owner view must keep the entry")
	}
}

// Contract 0107 §3 step 3 (ruling): the model's grants decide first. A role a transition lists still needs write, and
// submit or cancel for a transition entering docstatus 1 or 2 (403 permission_denied).
func TestTransitionNeedsGrants(t *testing.T) {
	model := strings.NewReplacer(
		"{role: checker, read: true, create: true, write: true}", "{role: checker, read: true}",
		"{role: manager, read: true, create: true, write: true, submit: true, cancel: true}", "{role: manager, read: true, create: true, write: true, submit: true}",
		"{role: staff, read: true, create: true, write: true}", "{role: staff, read: true, create: true, write: true}\n  - {role: penyetuju, read: true, write: true}",
	).Replace(wfModel)
	model = strings.Replace(model, "roles: [manager]\n      if:", "roles: [manager, penyetuju]\n      if:", 1)
	f := setupWorkflowModel(t, model)
	wantDenied := func(err error, action string) {
		t.Helper()
		var pe *PermissionError
		if !errors.As(err, &pe) || pe.Action != action {
			t.Fatalf("want permission_denied %s, got %v", action, err)
		}
	}
	name := f.diperiksa(t, 100)
	_, err := f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", map[string]any{"alasan_tolak": "x"})
	wantDenied(err, "write")

	penyetuju := Actor{Org: "wf", ID: "setuju@wf.test", UserName: "setuju@wf.test", Roles: []string{"penyetuju"}, Human: true}
	_, err = f.e.Transition(f.ctx, penyetuju, "pembayaran", name, "setujui", nil)
	wantDenied(err, "submit")
	if got := f.get(t, name); got["state"] != "diperiksa" || toInt(got["docstatus"]) != 0 {
		t.Fatalf("stored = %v", got)
	}

	if list, err := f.e.Transitions(f.ctx, penyetuju, "pembayaran", name); err != nil || len(list) != 0 {
		t.Fatalf("Transitions without the submit grant: %+v %v", list, err)
	}
	approved := str(f.transition(t, f.manager, name, "setujui", nil)["name"])
	if list, err := f.e.Transitions(f.ctx, f.manager, "pembayaran", approved); err != nil || len(list) != 0 {
		t.Fatalf("Transitions without the cancel grant: %+v %v", list, err)
	}
	_, err = f.e.Transition(f.ctx, f.manager, "pembayaran", approved, "batalkan", nil) // manager has no cancel grant
	wantDenied(err, "cancel")
	// Go code is exempt: an auto transition from a hook needs no grant
	if err := f.hook(f.checker, func(h *HookCtx) error {
		_, err := h.Transition("pembayaran", approved, "lunas", nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Contract 0107 §2 (ruling): a plain submit or cancel of a workflow model is 409 transition_required, from the
// engine verbs and from a hook alike; the transition itself still submits and cancels.
func TestPlainVerbsNeedTransition(t *testing.T) {
	f := setupWorkflow(t)
	name := f.diperiksa(t, 100)
	_, err := f.e.Submit(f.ctx, f.manager, "pembayaran", name, false)
	wantWfStatus(t, err, 409, "transition_required")
	_, err = f.e.CreateAndSubmit(f.ctx, f.manager, "pembayaran", map[string]any{"total": 1}, false)
	wantWfStatus(t, err, 409, "transition_required")
	approved := str(f.transition(t, f.manager, name, "setujui", nil)["name"])
	_, err = f.e.Cancel(f.ctx, f.manager, "pembayaran", approved)
	wantWfStatus(t, err, 409, "transition_required")
	err = f.hook(Actor{Org: "wf", ID: "system", System: true}, func(h *HookCtx) error {
		_, err := h.op.cancel("pembayaran", approved)
		return err
	})
	wantWfStatus(t, err, 409, "transition_required")
	if got := f.get(t, approved); got["state"] != "disetujui" || toInt(got["docstatus"]) != 1 {
		t.Fatalf("stored = %v", got)
	}
}

// Review fix 1: a transition needs the record in the caller's write row scope (every filled scope field), on the
// stored record and with the values applied, like a save, a submit and a cancel. A Braga→Dago style record the caller
// can read (one field in scope) cannot be moved by them.
func TestTransitionWriteRowScope(t *testing.T) {
	model := strings.NewReplacer(
		"  - {name: outlet, type: data, label: {id: Outlet}}\n", "  - {name: outlet, type: data, label: {id: Outlet}}\n  - {name: tujuan, type: data, label: {id: Tujuan}}\n",
		"  - {role: outlet_staff, read: true, create: true, write: true}\n", "  - {role: outlet_staff, read: true, create: true, write: true}\n  - {role: transfer_staff, read: true, write: true, submit: true, cancel: true}\n",
	).Replace(wfModel)
	f := setupWorkflowFiles(t, model, map[string]string{
		"keu/roles/transfer_staff.rk": unitHead + "role.json\nname: transfer_staff\nlabel: {id: Staf transfer}\nscope: {field: [outlet, tujuan], from: user.outlets}\n",
	}, func(r *meta.Registry) {
		r.Models["pembayaran"].Workflow.Transition("tolak").Fields = []string{"alasan_tolak", "outlet"}
	})
	ts := Actor{Org: "wf", ID: "ts@wf.test", UserName: "ts@wf.test", Roles: []string{"transfer_staff", "staff", "checker", "manager"}, Outlets: []string{"A"}, Human: true}
	wantDenied := func(err error) {
		t.Helper()
		var pe *PermissionError
		if !errors.As(err, &pe) {
			t.Fatalf("want permission_denied, got %v", err)
		}
	}
	cross := f.create(t, f.staff, map[string]any{"total": 100, "outlet": "B", "tujuan": "A"})
	if _, err := f.e.Get(f.ctx, ts, "pembayaran", cross); err != nil {
		t.Fatalf("the caller must read the record: %v", err)
	}
	_, err := f.e.Transition(f.ctx, ts, "pembayaran", cross, "ajukan", nil)
	wantDenied(err)
	f.transition(t, f.staff, cross, "ajukan", nil)
	_, err = f.e.Transition(f.ctx, ts, "pembayaran", cross, "setujui", nil)
	wantDenied(err)
	approved := str(f.transition(t, f.manager, cross, "setujui", nil)["name"])
	_, err = f.e.Transition(f.ctx, ts, "pembayaran", approved, "batalkan", nil)
	wantDenied(err)
	if got := f.get(t, approved); got["state"] != "disetujui" {
		t.Fatalf("state = %v", got["state"])
	}

	// inside the scope it runs; values that hand the record out of the scope are refused
	own := f.create(t, f.staff, map[string]any{"total": 100, "outlet": "A", "tujuan": "A"})
	f.transition(t, ts, own, "ajukan", nil)
	_, err = f.e.Transition(f.ctx, ts, "pembayaran", own, "tolak", map[string]any{"alasan_tolak": "x", "outlet": "B"})
	wantDenied(err)
	if got := f.get(t, own); got["state"] != "diperiksa" || got["outlet"] != "A" {
		t.Fatalf("stored = %v", got)
	}
}

// Review fix 2: the write grant's if: holds on the record with the values applied too (the state kept at the one the
// record leaves, so a grant on that state does not refuse every transition out of it).
func TestTransitionWriteGrantIfAfterValues(t *testing.T) {
	model := strings.Replace(wfModel, "{role: checker, read: true, create: true, write: true}",
		`{role: checker, read: true, create: true, write: true, if: "state == 'diperiksa' && alasan_tolak != 'rahasia'"}`, 1)
	f := setupWorkflowModel(t, model)
	ok := f.diperiksa(t, 100)
	if rec := f.transition(t, f.checker, ok, "tolak", map[string]any{"alasan_tolak": "kurang"}); rec["state"] != "draft" {
		t.Fatalf("record = %v", rec)
	}
	refused := f.diperiksa(t, 100)
	_, err := f.e.Transition(f.ctx, f.checker, "pembayaran", refused, "tolak", map[string]any{"alasan_tolak": "rahasia"})
	var pe *PermissionError
	if !errors.As(err, &pe) || pe.Action != "write" {
		t.Fatalf("want permission_denied write, got %v", err)
	}
	if got := f.get(t, refused); got["state"] != "diperiksa" {
		t.Fatalf("state = %v", got["state"])
	}
}

// Review fix 3: the 1 → 1 write refuses a money field its recompute would change (a compute reading the state).
func TestTransitionNarrowRecomputeMoney(t *testing.T) {
	model := strings.Replace(wfModel, "  - {name: catatan, type: text, label: {id: Catatan}}\n",
		"  - {name: catatan, type: text, label: {id: Catatan}}\n  - {name: sisa, type: currency, label: {id: Sisa}, compute: \"state == 'dibayar' ? 0.0 : total\"}\n", 1)
	f := setupWorkflowModel(t, model)
	name := str(f.transition(t, f.manager, f.diperiksa(t, 100), "setujui", nil)["name"])
	err := f.hook(Actor{Org: "wf", ID: "system", System: true}, func(h *HookCtx) error {
		_, err := h.Transition("pembayaran", name, "lunas", nil)
		return err
	})
	wantWfStatus(t, err, 409, "immutable")
	if got := f.get(t, name); got["state"] != "disetujui" || toInt(got["sisa"]) != 100 {
		t.Fatalf("stored = %v", got)
	}
}

// Review fix 6: two setujui at once submit once. The loser waits on the row lock, then finds the draft renamed (404)
// or the state moved (409).
func TestTransitionConcurrentSubmitOneWins(t *testing.T) {
	f, seen := hookFixture(t)
	name := f.diperiksa(t, 100)
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", nil)
		}(i)
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, err := range errs {
		var se *StatusError
		switch {
		case err == nil:
			ok++
		case errors.As(err, &se) && (se.Code == "state_changed" || se.Code == "not_found"):
		default:
			t.Fatalf("loser: %v", err)
		}
	}
	if ok != 1 || len(*seen) != 1 {
		t.Fatalf("successes = %d, on_submit runs = %v (%v)", ok, *seen, errs)
	}
	list, _, err := f.e.List(f.ctx, Actor{Org: "wf", ID: "system", System: true}, "pembayaran", ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	submitted := 0
	var newName string
	for _, r := range list {
		if toInt(r["docstatus"]) == 1 {
			submitted++
			newName = str(r["name"])
		}
	}
	if submitted != 1 || len(list) != 1 {
		t.Fatalf("records = %v", list)
	}
	tr := f.transitions(t, newName)
	if len(tr) != 2 || tr[1].Op != "submitted" {
		t.Fatalf("history = %+v", tr)
	}
}
