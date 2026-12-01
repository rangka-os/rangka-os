package engine

import (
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
	if err := f.pay(t, name); err == nil {
		t.Fatal("flow ran without an auto transition from the state")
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
