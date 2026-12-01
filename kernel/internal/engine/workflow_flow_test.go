package engine

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0107 §5: the transition: flow step and the no-chain rule, on the §1 example (wfModel).

const payEntryModel = unitHead + `model.json
name: payment_entry
label: {id: Entri bayar}
is_submittable: true
fields:
  - {name: against, type: data, label: {id: Terhadap}}
permissions:
  - {role: manager, read: true, create: true, write: true, submit: true}
`

const wfLogModel = unitHead + `model.json
name: wf_log
label: {id: Log tahap}
fields:
  - {name: ke, type: data}
  - {name: lewat, type: data}
permissions:
  - {role: manager, read: true, create: true}
  - {role: staff, read: true, create: true}
`

// settleFlow moves the document to its paid state when a payment entry is submitted; step is the transition: body.
func settleFlow(step string) string {
	return unitHead + `flow.json
name: settle
label: {id: Lunasi}
on: payment_entry.submitted
steps:
  - transition: ` + step + "\n"
}

func (f *wfFixture) logs(t *testing.T) []store.Record {
	t.Helper()
	l, _, err := f.e.List(f.ctx, Actor{Org: "wf", ID: "system", System: true}, "wf_log", ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// approved makes a document and takes it to disetujui.
func (f *wfFixture) approved(t *testing.T) string {
	t.Helper()
	name := f.diperiksa(t, 100)
	return str(f.transition(t, f.manager, name, "setujui", nil)["name"]) // submitting names the document
}

func (f *wfFixture) pay(t *testing.T, against string) error {
	t.Helper()
	res, err := f.e.Create(f.ctx, f.manager, "payment_entry", map[string]any{"against": against})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.e.Submit(f.ctx, f.manager, "payment_entry", str(res.Record["name"]), false)
	return err
}

func TestFlowRunsAutoTransition(t *testing.T) {
	f := setupWorkflowFiles(t, wfModel, map[string]string{
		"keu/models/payment_entry.rk": payEntryModel,
		"keu/flows/settle.rk":         settleFlow("{model: pembayaran, name: event.record.against, to: dibayar}"),
	}, nil)
	name := f.approved(t)
	if err := f.pay(t, name); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, name); got["state"] != "dibayar" {
		t.Fatalf("state = %v, want dibayar", got["state"])
	}
	h := f.transitions(t, name)
	if last := h[len(h)-1]; last.Transition == nil || last.Transition.Name != "lunas" {
		t.Fatalf("history = %+v", h)
	}
}

func TestFlowRefusesManualTransition(t *testing.T) {
	f := setupWorkflowFiles(t, wfModel, map[string]string{
		"keu/models/payment_entry.rk": payEntryModel,
		"keu/flows/settle.rk":         settleFlow("{model: pembayaran, name: event.record.against, transition: lunas}"),
	}, func(r *meta.Registry) {
		// the validator refuses this flow; the kernel must too
		r.Flows["settle"].Steps[0]["transition"].(map[string]any)["transition"] = "batalkan"
	})
	name := f.approved(t)
	err := f.pay(t, name)
	wantWfStatus(t, err, 403, "transition_forbidden")
	if got := f.get(t, name); got["state"] != "disetujui" {
		t.Fatalf("state = %v", got["state"])
	}
	l, _, err := f.e.List(f.ctx, f.manager, "payment_entry", ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 1 || toInt(l[0]["docstatus"]) != 0 { // the draft stands; its submit rolled back
		t.Fatalf("payment submit did not roll back: %v", l)
	}
}

func TestFlowTransitionToNeedsOne(t *testing.T) {
	f := setupWorkflowFiles(t, wfModel, map[string]string{
		"keu/models/payment_entry.rk": payEntryModel,
		"keu/flows/settle.rk":         settleFlow("{model: pembayaran, name: event.record.against, to: dibayar}"),
	}, nil)
	name := f.diperiksa(t, 100) // diperiksa: no auto transition from here to dibayar
	wantWfStatus(t, f.pay(t, name), 400, "bad_request")
}

func TestFlowTransitionToAmbiguous(t *testing.T) {
	model := strings.Replace(wfModel, "    - {name: batalkan,",
		"    - {name: lunas_lain, label: Lunas lain, from: [disetujui], to: dibayar, auto: true}\n    - {name: batalkan,", 1)
	f := setupWorkflowFiles(t, model, map[string]string{
		"keu/models/payment_entry.rk": payEntryModel,
		"keu/flows/settle.rk":         settleFlow("{model: pembayaran, name: event.record.against, to: dibayar}"),
	}, nil)
	name := f.approved(t)
	wantWfStatus(t, f.pay(t, name), 400, "bad_request")
	if got := f.get(t, name); got["state"] != "disetujui" {
		t.Fatalf("state = %v", got["state"])
	}
}

func TestFlowTransitionHeld(t *testing.T) {
	model := strings.Replace(wfModel, "to: dibayar, auto: true}", "to: dibayar, auto: true, approve: {when: \"total > 0\", approvers: [direktur]}}", 1)
	f := setupWorkflowFiles(t, model, map[string]string{
		"keu/models/payment_entry.rk": payEntryModel,
		"keu/models/wf_log.rk":        wfLogModel,
		"keu/flows/settle.rk": unitHead + `flow.json
name: settle
label: {id: Lunasi}
on: payment_entry.submitted
steps:
  - transition: {model: pembayaran, name: event.record.against, to: dibayar}
  - {create: wf_log, set: {ke: "'sesudah'"}}
`,
	}, nil)
	name := f.approved(t)
	if err := f.pay(t, name); err != nil {
		t.Fatalf("the submit must succeed while the transition is held: %v", err)
	}
	if got := f.get(t, name); got["state"] != "disetujui" {
		t.Fatalf("state = %v, want disetujui", got["state"])
	}
	sys := Actor{Org: "wf", ID: "system", System: true}
	held, _, err := f.e.ListApprovals(f.ctx, sys, store.ApprovalFilter{State: "pending", Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].Args["system"] != true {
		t.Fatalf("pending = %+v, want one with system=true", held)
	}
	if n := len(f.logs(t)); n != 1 {
		t.Fatalf("step after the transition ran %d times, want 1", n)
	}
}

func TestFlowTransitionNoChain(t *testing.T) {
	f := setupWorkflowFiles(t, wfModel, map[string]string{
		"keu/models/payment_entry.rk": payEntryModel,
		"keu/models/wf_log.rk":        wfLogModel,
		"keu/flows/settle.rk":         settleFlow("{model: pembayaran, name: event.record.against, to: dibayar}"),
		"keu/flows/catat.rk": unitHead + `flow.json
name: catat
label: {id: Catat}
on: pembayaran.transitioned
steps:
  - {create: wf_log, set: {ke: event.to, lewat: event.transition}}
`,
	}, nil)
	name := f.diperiksa(t, 100) // a person's ajukan: the logging flow runs
	if n := len(f.logs(t)); n != 1 {
		t.Fatalf("logs after ajukan = %d, want 1", n)
	}
	name = str(f.transition(t, f.manager, name, "setujui", nil)["name"])
	if n := len(f.logs(t)); n != 2 {
		t.Fatalf("logs after setujui = %d, want 2", n)
	}
	if err := f.pay(t, name); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, name); got["state"] != "dibayar" {
		t.Fatalf("state = %v", got["state"])
	}
	if n := len(f.logs(t)); n != 2 { // the flow's own transition starts no flow
		t.Fatalf("logs after the flow's lunas = %d, want 2", n)
	}
}
