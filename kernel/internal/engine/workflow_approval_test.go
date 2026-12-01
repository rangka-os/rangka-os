package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0107 §3 step 6: a transition's approve: holds it as a 0007 request; approving re-runs it as the
// requester.

// direkturGrant lets the setujui approvers read what they approve (0007 S1).
func withDirektur(model string) string {
	return strings.Replace(model, "  - {role: viewer, read: true}\n", "  - {role: viewer, read: true}\n  - {role: direktur, read: true}\n", 1)
}

func direktur() Actor {
	return Actor{Org: "wf", ID: "dir@wf.test", UserName: "dir@wf.test", Roles: []string{"direktur"}, Human: true}
}

// approval reads a request as a kernel actor.
func (f *wfFixture) approval(t *testing.T, id string) *store.Approval {
	t.Helper()
	ap, err := f.e.GetApproval(f.ctx, Actor{Org: "wf", ID: "system", System: true}, id)
	if err != nil {
		t.Fatal(err)
	}
	return ap
}

// heldSetujui runs setujui as the manager and wants it held by n pending requests of verb transition:setujui.
func (f *wfFixture) heldSetujui(t *testing.T, name string, n int) []store.Approval {
	t.Helper()
	res, err := f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pending []store.Approval
	for _, ap := range res.Held {
		if ap.State == "pending" {
			pending = append(pending, ap)
		}
		if ap.Verb != "transition:setujui" {
			t.Fatalf("verb = %q, want transition:setujui", ap.Verb)
		}
		if _, ok := ap.Args["values"]; !ok || len(ap.Args) != 1 {
			t.Fatalf("args = %v, want {values}", ap.Args)
		}
	}
	if len(pending) != n {
		t.Fatalf("pending = %+v, want %d", res.Held, n)
	}
	if got := f.get(t, name); got["state"] != "diperiksa" || toInt(got["docstatus"]) != 0 {
		t.Fatalf("held record moved: %v", got)
	}
	return pending
}

func TestTransitionHeldAboveThreshold(t *testing.T) {
	f := setupWorkflowModel(t, withDirektur(wfModel))
	name := f.diperiksa(t, 20000000)
	held := f.heldSetujui(t, name, 1)
	if held[0].Policy != "transition:setujui" || held[0].Approvers[0] != "direktur" {
		t.Fatalf("request = %+v", held[0])
	}
	if n := len(f.transitions(t, name)); n != 1 {
		t.Fatalf("history transitions = %d, want 1 (ajukan)", n)
	}
	// a manager is no approver
	if _, err := f.e.Approve(f.ctx, f.manager, held[0].ID); err == nil {
		t.Fatal("manager approved")
	}
	d, err := f.e.Approve(f.ctx, direktur(), held[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Record["state"] != "disetujui" || toInt(d.Record["docstatus"]) != 1 {
		t.Fatalf("approved record = %v", d.Record)
	}
	now := str(d.Record["name"])
	got := f.get(t, now)
	if got["state"] != "disetujui" || toInt(got["docstatus"]) != 1 {
		t.Fatalf("stored = %v", got)
	}
	ap := f.approval(t, held[0].ID)
	if ap.State != "approved" || ap.UsedAt == nil || ap.DecidedBy != "dir@wf.test" {
		t.Fatalf("request after approve = %+v", ap)
	}
	tr := f.transitions(t, now)
	if len(tr) != 2 || tr[1].Transition.Name != "setujui" || tr[1].Actor != f.manager.ID {
		t.Fatalf("history = %+v (the re-run is the requester's)", tr)
	}
}

func TestTransitionNotHeldBelow(t *testing.T) {
	f := setupWorkflowModel(t, withDirektur(wfModel))
	name := f.diperiksa(t, 5000000)
	res, err := f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Held) != 0 || res.Record["state"] != "disetujui" || toInt(res.Record["docstatus"]) != 1 {
		t.Fatalf("result = %+v", res)
	}
}

func TestTransitionApprovalVoidedByEdit(t *testing.T) {
	f := setupWorkflowModel(t, withDirektur(wfModel))
	name := f.diperiksa(t, 20000000)
	held := f.heldSetujui(t, name, 1)
	if _, err := f.e.Update(f.ctx, f.checker, "pembayaran", name, map[string]any{"catatan_periksa": "cek lagi"}); err != nil {
		t.Fatal(err)
	}
	if ap := f.approval(t, held[0].ID); ap.State != "void" {
		t.Fatalf("request after edit = %s", ap.State)
	}
	_, err := f.e.Approve(f.ctx, direktur(), held[0].ID)
	wantWfStatus(t, err, 409, "approval_void")
	if got := f.get(t, name); got["state"] != "diperiksa" {
		t.Fatalf("stored = %v", got)
	}
}

func TestTransitionApprovalVoidsWhenStateMoved(t *testing.T) {
	f := setupWorkflowModel(t, withDirektur(wfModel))
	name := f.diperiksa(t, 20000000)
	held := f.heldSetujui(t, name, 1)
	f.transition(t, f.checker, name, "tolak", map[string]any{"alasan_tolak": "kurang"})
	if _, err := f.e.Approve(f.ctx, direktur(), held[0].ID); err == nil {
		t.Fatal("approved after the record moved")
	}
	ap := f.approval(t, held[0].ID)
	if ap.State != "void" || ap.Reason != "state_changed" {
		t.Fatalf("request = %s %q, want void state_changed", ap.State, ap.Reason)
	}
	if got := f.get(t, name); got["state"] != "draft" || toInt(got["docstatus"]) != 0 {
		t.Fatalf("stored = %v", got)
	}

	// the record moved behind the engine's back: found at approve time, 409 state_changed
	other := f.diperiksa(t, 20000000)
	held = f.heldSetujui(t, other, 1)
	f.force(t, other, "draft", 0)
	_, err := f.e.Approve(f.ctx, direktur(), held[0].ID)
	wantWfStatus(t, err, 409, "state_changed")
	ap = f.approval(t, held[0].ID)
	if ap.State != "void" || ap.Reason != "state_changed" {
		t.Fatalf("request = %s %q, want void state_changed", ap.State, ap.Reason)
	}
	if got := f.get(t, other); got["state"] != "draft" || toInt(got["docstatus"]) != 0 {
		t.Fatalf("stored = %v", got)
	}
}

const direksiSubmit = `approvals:
  - name: direksi
    on: submit
    when: "total > 0"
    approvers: [direktur]
    label: {id: Persetujuan direksi}
workflow:
`

// A model approvals: on submit holds a transition into a submitted state (§3 Existing approvals): the request is the
// transition's, bound to the stored record, so approving it re-runs the transition and completes.
func TestModelApprovalsStillHoldSubmit(t *testing.T) {
	f := setupWorkflowModel(t, withDirektur(strings.Replace(wfModel, "workflow:\n", direksiSubmit, 1)))
	name := f.diperiksa(t, 5000000) // below setujui's own threshold: only the model policy holds
	held := f.heldSetujui(t, name, 1)
	if held[0].Policy != "direksi" {
		t.Fatalf("policy = %q", held[0].Policy)
	}
	d, err := f.e.Approve(f.ctx, direktur(), held[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Record["state"] != "disetujui" || toInt(d.Record["docstatus"]) != 1 {
		t.Fatalf("approved record = %v", d.Record)
	}
	if got := f.get(t, str(d.Record["name"])); got["state"] != "disetujui" || toInt(got["docstatus"]) != 1 {
		t.Fatalf("stored = %v", got)
	}

	// both the transition's approve: and the model policy match: one call, two requests; the last approval runs it
	big := f.diperiksa(t, 20000000)
	held = f.heldSetujui(t, big, 2)
	d, err = f.e.Approve(f.ctx, direktur(), held[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Record != nil {
		t.Fatalf("ran with one request still pending: %v", d.Record)
	}
	if d, err = f.e.Approve(f.ctx, direktur(), held[1].ID); err != nil {
		t.Fatal(err)
	}
	if d.Record["state"] != "disetujui" || toInt(d.Record["docstatus"]) != 1 {
		t.Fatalf("approved record = %v", d.Record)
	}
	left, _, err := f.e.ListApprovals(f.ctx, Actor{Org: "wf", ID: "system", System: true}, store.ApprovalFilter{State: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("pending after approve = %+v", left)
	}
}

// A hook learns its transition was held: ErrTransitionHeld, with the unchanged record.
func TestHookTransitionHeld(t *testing.T) {
	f := setupWorkflowFiles(t, withDirektur(wfModel), nil, func(r *meta.Registry) {
		r.Model("pembayaran").Workflow.Transition("setujui").Auto = true
	})
	name := f.diperiksa(t, 20000000)
	var rec store.Record
	var herr error
	if err := f.hook(f.manager, func(h *HookCtx) error {
		rec, herr = h.Transition("pembayaran", name, "setujui", nil)
		return nil // the hook carries on: the request stays pending
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(herr, ErrTransitionHeld) {
		t.Fatalf("err = %v, want ErrTransitionHeld", herr)
	}
	if rec == nil || rec["state"] != "diperiksa" {
		t.Fatalf("record = %v", rec)
	}
	left, _, err := f.e.ListApprovals(f.ctx, Actor{Org: "wf", ID: "system", System: true}, store.ApprovalFilter{State: "pending", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].Verb != "transition:setujui" {
		t.Fatalf("pending = %+v", left)
	}
	// below the threshold the hook's transition runs and returns no error
	small := f.diperiksa(t, 100)
	if err := f.hook(f.manager, func(h *HookCtx) error {
		rec, herr = h.Transition("pembayaran", small, "setujui", nil)
		return herr
	}); err != nil {
		t.Fatal(err)
	}
	if rec["state"] != "disetujui" {
		t.Fatalf("record = %v", rec)
	}
}
