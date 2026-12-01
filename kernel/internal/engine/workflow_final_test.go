package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0107: the fixes from the whole-branch review (final fix wave).

func wantDeniedAction(t *testing.T, err error, action string) {
	t.Helper()
	var pe *PermissionError
	if !errors.As(err, &pe) || pe.Action != action {
		t.Fatalf("want permission_denied %s, got %v", action, err)
	}
}

// Fix 1: the submit grant's if: holds on the record with the transition's values applied (computes included), as the
// write grant does. submit skips its own grant check under the transition's overlay, so the transition checks it.
func TestTransitionSubmitGrantIfAfterValues(t *testing.T) {
	model := strings.NewReplacer(
		"  - {name: total, type: currency, label: {id: Total}}\n",
		"  - {name: jumlah, type: float, label: {id: Jumlah}}\n  - {name: total, type: currency, label: {id: Total}, compute: \"jumlah * 1000.0\"}\n",
		"{role: manager, read: true, create: true, write: true, submit: true, cancel: true}",
		"{role: manager, read: true, create: true, write: true, cancel: true}\n  - {role: manager, submit: true, if: \"total <= 5000000\"}",
	).Replace(wfModel)
	f := setupWorkflowFiles(t, model, nil, func(r *meta.Registry) {
		r.Models["pembayaran"].Workflow.Transition("setujui").Fields = []string{"jumlah"}
	})
	name := f.create(t, f.staff, map[string]any{"jumlah": 100})
	f.transition(t, f.staff, name, "ajukan", nil)
	_, err := f.e.Transition(f.ctx, f.manager, "pembayaran", name, "setujui", map[string]any{"jumlah": 6000})
	wantDeniedAction(t, err, "submit")
	if got := f.get(t, name); got["state"] != "diperiksa" || toInt(got["docstatus"]) != 0 || toInt(got["total"]) != 100000 {
		t.Fatalf("stored = %v", got)
	}
	// within the limit it runs
	if rec := f.transition(t, f.manager, name, "setujui", map[string]any{"jumlah": 200}); rec["state"] != "disetujui" {
		t.Fatalf("record = %v", rec)
	}
}

// discountModel adds a discount a money compute reads; disetujui is made to leave it editable after validation (the
// validator now refuses that, which is the point of fix 2's other half).
const discountFields = "  - {name: catatan, type: text, label: {id: Catatan}}\n" +
	"  - {name: diskon_pct, type: float, label: {id: Diskon}}\n" +
	"  - {name: grand_total, type: currency, label: {id: Grand total}, compute: \"total - total * diskon_pct / 100.0\"}\n"

func discountFixture(t *testing.T) *wfFixture {
	model := strings.Replace(wfModel, "  - {name: catatan, type: text, label: {id: Catatan}}\n", discountFields, 1)
	return setupWorkflowFiles(t, model, nil, func(r *meta.Registry) {
		r.Models["pembayaran"].WorkflowState("disetujui").Editable = []string{"tgl_rencana_bayar", "diskon_pct"}
	})
}

// Fix 2: a plain save of a submitted editable state may not move money through a recompute. A field a money compute
// reads is sensitive, so it is not editable there.
func TestSubmittedEditableMoneyRecompute(t *testing.T) {
	f := discountFixture(t)
	name := str(f.transition(t, f.manager, f.diperiksa(t, 1000), "setujui", nil)["name"])
	_, err := f.e.Update(f.ctx, f.manager, "pembayaran", name, map[string]any{"diskon_pct": 10})
	wantWfStatus(t, err, 409, "immutable")
	if got := f.get(t, name); toInt(got["grand_total"]) != 1000 {
		t.Fatalf("stored = %v", got)
	}
}

// Fix 2: after prepare, no money field of a submitted state's record may differ from the stored one, whatever the
// save changed (here a stale stored total the recompute would correct).
func TestSubmittedEditableMoneyAfterPrepare(t *testing.T) {
	f := discountFixture(t)
	name := str(f.transition(t, f.manager, f.diperiksa(t, 1000), "setujui", nil)["name"])
	if _, err := f.e.DB.Exec(f.ctx, "update r_pembayaran set grand_total = 900 where org_id = 'wf' and name = $1", name); err != nil {
		t.Fatal(err)
	}
	_, err := f.e.Update(f.ctx, f.manager, "pembayaran", name, map[string]any{"tgl_rencana_bayar": "2026-12-20"})
	wantWfStatus(t, err, 409, "immutable")
	if got := f.get(t, name); toInt(got["grand_total"]) != 900 || str(got["tgl_rencana_bayar"]) != "" {
		t.Fatalf("stored = %v", got)
	}
}

// Fix 3: transition values pass the client-write checks of a save: set_once and attachment ownership.
func TestTransitionValuesClientChecks(t *testing.T) {
	model := strings.Replace(wfModel, "  - {name: alasan_tolak, type: text, label: {id: Alasan tolak}}\n",
		"  - {name: alasan_tolak, type: text, label: {id: Alasan tolak}}\n  - {name: no_ref, type: data, label: {id: No ref}, set_once: true}\n  - {name: bukti, type: image, label: {id: Bukti}}\n", 1)
	f := setupWorkflowFiles(t, model, nil, func(r *meta.Registry) {
		r.Models["pembayaran"].Workflow.Transition("tolak").Fields = []string{"alasan_tolak", "no_ref", "bukti"}
	})
	name := f.create(t, f.staff, map[string]any{"total": 100, "no_ref": "REF-1"})
	f.transition(t, f.staff, name, "ajukan", nil)
	_, err := f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", map[string]any{"alasan_tolak": "x", "no_ref": "REF-2"})
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Errors) != 1 || ve.Errors[0].Code != "set_once" {
		t.Fatalf("set_once: want 422 set_once, got %v", err)
	}
	_, err = f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", map[string]any{"alasan_tolak": "x", "bukti": "att-orang-lain"})
	if !errors.As(err, &ve) || len(ve.Errors) != 1 || ve.Errors[0].Code != "attachment" {
		t.Fatalf("attachment: want 422 attachment, got %v", err)
	}
	if got := f.get(t, name); got["state"] != "diperiksa" || got["no_ref"] != "REF-1" || str(got["bukti"]) != "" {
		t.Fatalf("stored = %v", got)
	}
}

func auditorActor() Actor {
	return Actor{Org: "wf", ID: "audit@wf.test", UserName: "audit@wf.test", Roles: []string{"auditor"}, Human: true}
}

// noState fails when err names a state (its name or label) to a caller the workflow field is hidden from.
func noState(t *testing.T, se *StatusError, names ...string) {
	t.Helper()
	if _, ok := se.Detail["state"]; ok {
		t.Fatalf("detail names the state: %v", se.Detail)
	}
	for _, n := range names {
		if strings.Contains(se.Msg, n) {
			t.Fatalf("message names %q: %q", n, se.Msg)
		}
	}
}

// Fix 4: the workflow field hidden from the caller (contract 0027): no refusal and no listing names the state.
func TestHiddenStateUnnamed(t *testing.T) {
	f := setupWorkflow(t)
	aud := auditorActor()
	// state_locked: diperiksa is editable by checkers only
	name := f.diperiksa(t, 100)
	_, err := f.e.Update(f.ctx, aud, "pembayaran", name, map[string]any{"catatan_periksa": "x"})
	noState(t, wantWfStatus(t, err, 403, "state_locked"), "Diperiksa", "diperiksa")
	// immutable on a submitted state
	approved := str(f.transition(t, f.manager, name, "setujui", nil)["name"])
	_, err = f.e.Update(f.ctx, aud, "pembayaran", approved, map[string]any{"catatan": "x"})
	noState(t, wantWfStatus(t, err, 409, "immutable"), "Disetujui", "disetujui")
	// a stranded value
	stranded := f.create(t, f.staff, map[string]any{"total": 1})
	f.force(t, stranded, "kuno", 0)
	_, err = f.e.Update(f.ctx, aud, "pembayaran", stranded, map[string]any{"catatan": "x"})
	noState(t, wantWfStatus(t, err, 403, "state_locked"), "kuno")
	// a caller who sees the field still gets the state
	_, err = f.e.Update(f.ctx, f.staff, "pembayaran", stranded, map[string]any{"catatan": "x"})
	if se := wantWfStatus(t, err, 403, "state_locked"); se.Detail["state"] != "kuno" || strings.Contains(se.Msg, "tunggu") {
		t.Fatalf("staff: %v %q", se.Detail, se.Msg)
	}
	// Transitions: the auditor created this draft, so may run ajukan, but is not told where it goes
	own := f.create(t, aud, map[string]any{"total": 1})
	list, err := f.e.Transitions(f.ctx, aud, "pembayaran", own)
	if err != nil || len(list) != 1 || list[0].Name != "ajukan" || list[0].To != "" {
		t.Fatalf("auditor transitions = %+v %v", list, err)
	}
	if list, _ := f.e.Transitions(f.ctx, f.staff, "pembayaran", own); len(list) != 1 || list[0].To != "diperiksa" {
		t.Fatalf("staff transitions = %+v", list)
	}
}

// Fix 4: transition_condition does not name a require field hidden from the caller.
func TestTransitionConditionHiddenRequire(t *testing.T) {
	model := strings.Replace(wfModel, "  - {name: alasan_tolak, type: text, label: {id: Alasan tolak}}\n",
		"  - {name: alasan_tolak, type: text, label: {id: Alasan tolak}, hidden_for: [checker]}\n", 1)
	f := setupWorkflowModel(t, model)
	name := f.diperiksa(t, 100)
	_, err := f.e.Transition(f.ctx, f.checker, "pembayaran", name, "tolak", nil)
	se := wantWfStatus(t, err, 422, "transition_condition")
	if _, ok := se.Detail["field"]; ok || strings.Contains(se.Msg, "Alasan tolak") || strings.Contains(se.Msg, "alasan_tolak") {
		t.Fatalf("names the hidden field: %v %q", se.Detail, se.Msg)
	}
}

// Fix 7: a transition answers with the warnings of the save or the verb it runs.
func TestTransitionCarriesWarnings(t *testing.T) {
	model := strings.Replace(wfModel, "workflow:\n", `rules:
  - {name: catatan_kosong, on: save, check: "catatan != ''", level: warn, message: {id: Catatan sebaiknya diisi}}
workflow:
`, 1)
	f := setupWorkflowModel(t, model)
	name := f.create(t, f.staff, map[string]any{"total": 100, "catatan": "ada"})
	if _, err := f.e.DB.Exec(f.ctx, "update r_pembayaran set catatan = '' where org_id = 'wf' and name = $1", name); err != nil {
		t.Fatal(err)
	}
	res, err := f.e.Transition(f.ctx, f.staff, "pembayaran", name, "ajukan", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Rule != "catatan_kosong" {
		t.Fatalf("warnings = %+v", res.Warnings)
	}
}

// Fix 9: approving a held transition re-runs it as the requester with the saved roles, but their grants are checked
// again: a requester who lost the submit or the write grant since cannot move the record, and nothing is kept.
func TestTransitionApprovalRequesterLostGrant(t *testing.T) {
	for _, lose := range []string{"submit", "write"} {
		t.Run(lose, func(t *testing.T) {
			f := setupWorkflowModel(t, withDirektur(wfModel))
			name := f.diperiksa(t, 20000000)
			held := f.heldSetujui(t, name, 1)
			m := f.e.Reg().Model("pembayaran")
			for _, gv := range meta.AsList(m.Raw["permissions"]) {
				if g := meta.AsMap(gv); meta.Str(g, "role") == "manager" {
					g[lose] = false
				}
			}
			f.e.permCache.Delete(m)
			_, err := f.e.Approve(f.ctx, direktur(), held[0].ID)
			wantDeniedAction(t, err, lose)
			if got := f.get(t, name); got["state"] != "diperiksa" || toInt(got["docstatus"]) != 0 {
				t.Fatalf("stored = %v", got)
			}
			if ap := f.approval(t, held[0].ID); ap.State != "pending" || ap.UsedAt != nil {
				t.Fatalf("request = %s used %v, want pending (rolled back)", ap.State, ap.UsedAt)
			}
			if n := len(f.transitions(t, name)); n != 1 {
				t.Fatalf("history transitions = %d, want 1 (ajukan)", n)
			}
		})
	}
}
