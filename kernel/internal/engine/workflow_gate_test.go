package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// wfModel is the contract 0107 §1 example, with grants for staff, checker and manager, and a note hidden from
// checkers (catatan_internal).
const wfModel = unitHead + `model.json
name: pembayaran
label: {id: Pembayaran}
is_submittable: true
fields:
  - {name: total, type: currency, label: {id: Total}}
  - {name: catatan, type: text, label: {id: Catatan}}
  - {name: catatan_periksa, type: text, label: {id: Catatan periksa}}
  - {name: catatan_internal, type: text, label: {id: Catatan internal}, hidden_for: [checker]}
  - {name: tgl_rencana_bayar, type: date, label: {id: Tanggal rencana bayar}}
  - {name: alasan_tolak, type: text, label: {id: Alasan tolak}}
  - name: state
    type: select
    label: {id: Tahap}
    options:
      - {value: draft, label: {id: Draft}}
      - {value: diperiksa, label: {id: Diperiksa}}
      - {value: disetujui, label: {id: Disetujui}}
      - {value: dibayar, label: {id: Dibayar}}
      - {value: batal, label: {id: Batal}}
permissions:
  - {role: staff, read: true, create: true, write: true}
  - {role: checker, read: true, create: true, write: true}
  - {role: manager, read: true, create: true, write: true, submit: true, cancel: true}
workflow:
  field: state
  initial: draft
  states:
    - {name: draft, label: Draft, docstatus: 0, editable_by: [creator, staff]}
    - {name: diperiksa, label: Diperiksa, docstatus: 0, editable_by: [checker], editable: [catatan_periksa]}
    - {name: disetujui, label: Disetujui, docstatus: 1, editable: [tgl_rencana_bayar]}
    - {name: dibayar, label: Dibayar, docstatus: 1}
    - {name: batal, label: Batal, docstatus: 2}
  transitions:
    - {name: ajukan, label: Ajukan, from: [draft], to: diperiksa, roles: [creator, staff]}
    - {name: tolak, label: Tolak, from: [diperiksa], to: draft, roles: [checker], fields: [alasan_tolak], require: [alasan_tolak]}
    - name: setujui
      label: Setujui
      from: [diperiksa]
      to: disetujui
      roles: [manager]
      if: "total > 0"
      approve: {when: "total > 10000000", approvers: [direktur], label: Persetujuan direktur}
    - {name: lunas, label: Lunas, from: [disetujui], to: dibayar, auto: true}
    - {name: batalkan, label: Batalkan, from: [disetujui], to: batal, roles: [manager]}
`

type wfFixture struct {
	e                *Engine
	ctx              context.Context
	staff, checker   Actor
	manager, creator Actor
	owner            Actor // the organisation's owner role: unrestricted by grants, narrowed by a workflow
}

func setupWorkflow(t *testing.T) *wfFixture { return setupWorkflowModel(t, wfModel) }

func setupWorkflowModel(t *testing.T, model string) *wfFixture {
	t.Helper()
	dir := writeUnitApp(t, map[string]string{
		"keu/app.rk":               unitHead + "app.json\nname: keu\nversion: 1.0.0\ntitle: {id: Keuangan}\n",
		"keu/models/pembayaran.rk": model,
	})
	reg, rep := meta.Validate(dir, "", nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("fixture: %v", rep.All())
	}
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := store.Migrate(ctx, db, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	e := New(db, reg)
	e.Now = FixedNow
	actor := func(id string, roles ...string) Actor {
		return Actor{Org: "wf", ID: id, UserName: id, Roles: roles, Human: true}
	}
	return &wfFixture{e: e, ctx: ctx, staff: actor("staf@wf.test", "staff"), checker: actor("cek@wf.test", "checker"),
		manager: actor("mgr@wf.test", "manager"), creator: actor("buat@wf.test", "manager"), owner: actor("pemilik@wf.test", "owner")}
}

// create makes a draft as a and returns its name.
func (f *wfFixture) create(t *testing.T, a Actor, in map[string]any) string {
	t.Helper()
	res, err := f.e.Create(f.ctx, a, "pembayaran", in)
	if err != nil {
		t.Fatal(err)
	}
	return str(res.Record["name"])
}

// force moves a record to state (with its docstatus) behind the engine's back: transitions come in Task 4.
func (f *wfFixture) force(t *testing.T, name, state string, docstatus int) {
	t.Helper()
	if _, err := f.e.DB.Exec(f.ctx, "update r_pembayaran set state = $2, docstatus = $3 where org_id = 'wf' and name = $1", name, state, docstatus); err != nil {
		t.Fatal(err)
	}
}

func wantWfStatus(t *testing.T, err error, status int, code string) *StatusError {
	t.Helper()
	var se *StatusError
	if !errors.As(err, &se) || se.Status != status || se.Code != code {
		t.Fatalf("want %d %s, got %v (%#v)", status, code, err, se)
	}
	return se
}

func TestCreateSetsInitialState(t *testing.T) {
	f := setupWorkflow(t)
	res, err := f.e.Create(f.ctx, f.staff, "pembayaran", map[string]any{"total": 100})
	if err != nil {
		t.Fatal(err)
	}
	if res.Record["state"] != "draft" {
		t.Fatalf("state = %v, want draft", res.Record["state"])
	}
	if _, err := f.e.Create(f.ctx, f.staff, "pembayaran", map[string]any{"total": 100, "state": "draft"}); err != nil {
		t.Fatalf("sending initial must pass: %v", err)
	}
	_, err = f.e.Create(f.ctx, f.staff, "pembayaran", map[string]any{"total": 100, "state": "diperiksa"})
	wantWfStatus(t, err, 422, "state_field_locked")
}

func TestStateFieldLockedEverywhere(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})

	_, err := f.e.Update(f.ctx, f.staff, "pembayaran", name, map[string]any{"state": "diperiksa"})
	wantWfStatus(t, err, 422, "state_field_locked")
	if _, err := f.e.Update(f.ctx, f.staff, "pembayaran", name, map[string]any{"state": "draft", "catatan": "sama"}); err != nil {
		t.Fatalf("an unchanged state must pass: %v", err)
	}

	_, err = f.e.CreateMany(f.ctx, f.staff, "pembayaran", []map[string]any{{"total": 1}, {"total": 2, "state": "dibayar"}}, ManyOpts{})
	wantWfStatus(t, err, 422, "state_field_locked")

	hook := func(fn func(h *HookCtx) error) error {
		return f.e.run(f.ctx, Actor{Org: "wf", ID: "system", System: true}, func(o *op) error { return fn(&HookCtx{op: o}) })
	}
	err = hook(func(h *HookCtx) error {
		_, err := h.Update("pembayaran", name, map[string]any{"state": "diperiksa"})
		return err
	})
	wantWfStatus(t, err, 422, "state_field_locked")
	err = hook(func(h *HookCtx) error {
		_, _, err := h.Create("pembayaran", map[string]any{"state": "dibayar"})
		return err
	})
	wantWfStatus(t, err, 422, "state_field_locked")

	f.force(t, name, "disetujui", 1)
	err = hook(func(h *HookCtx) error {
		_, err := h.SetSubmitted("pembayaran", name, map[string]any{"state": "dibayar"})
		return err
	})
	wantWfStatus(t, err, 422, "state_field_locked")
	err = hook(func(h *HookCtx) error {
		_, err := h.setSubmitted("pembayaran", name, map[string]any{"state": "dibayar"}, []string{"state"})
		return err
	})
	wantWfStatus(t, err, 422, "state_field_locked")

	// the transition core's own write passes both gates
	err = f.e.run(f.ctx, f.staff, func(o *op) error {
		o.inTransition = true
		m, _ := o.model("pembayaran")
		cur := store.Record{"state": "draft"}
		if err := o.workflowSaveGate(m, cur, store.Record{"state": "diperiksa"}); err != nil {
			return err
		}
		return o.workflowCreateGate(m, store.Record{"state": "diperiksa"})
	})
	if err != nil {
		t.Fatalf("inTransition: %v", err)
	}
}

func TestStateLockedEditableBy(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	// draft: editable_by [creator, staff]; creator is whoever created the record
	if _, err := f.e.Update(f.ctx, f.staff, "pembayaran", name, map[string]any{"catatan": "a"}); err != nil {
		t.Fatalf("staff in draft: %v", err)
	}
	_, err := f.e.Update(f.ctx, f.checker, "pembayaran", name, map[string]any{"catatan": "b"})
	wantWfStatus(t, err, 403, "state_locked")
	mine := f.create(t, f.creator, map[string]any{"total": 100})
	if _, err := f.e.Update(f.ctx, f.creator, "pembayaran", mine, map[string]any{"catatan": "c"}); err != nil {
		t.Fatalf("the creator in draft: %v", err)
	}
	_, err = f.e.Update(f.ctx, f.manager, "pembayaran", mine, map[string]any{"catatan": "d"})
	wantWfStatus(t, err, 403, "state_locked")

	f.force(t, name, "diperiksa", 0)
	_, err = f.e.Update(f.ctx, f.staff, "pembayaran", name, map[string]any{"catatan_periksa": "x"})
	se := wantWfStatus(t, err, 403, "state_locked")
	if len(se.Detail) != 1 || se.Detail["state"] != "diperiksa" {
		t.Fatalf("detail = %v", se.Detail)
	}
	if _, err := f.e.Update(f.ctx, f.checker, "pembayaran", name, map[string]any{"catatan_periksa": "oke"}); err != nil {
		t.Fatalf("checker saving catatan_periksa: %v", err)
	}
	_, err = f.e.Update(f.ctx, f.checker, "pembayaran", name, map[string]any{"total": 500})
	se = wantWfStatus(t, err, 403, "state_locked")
	if len(se.Detail) != 2 || se.Detail["state"] != "diperiksa" || se.Detail["field"] != "total" {
		t.Fatalf("detail = %v", se.Detail)
	}
}

func TestStateLockedHiddenFieldUnnamed(t *testing.T) {
	f := setupWorkflow(t)
	// a client save keeps a hidden field's stored value, so the gate is driven directly: a write of
	// catatan_internal (hidden from checkers) in diperiksa must not name the field
	err := f.e.run(f.ctx, f.checker, func(o *op) error {
		m, _ := o.model("pembayaran")
		cur := store.Record{"state": "diperiksa", "catatan_internal": "lama"}
		next := store.Record{"state": "diperiksa", "catatan_internal": "baru"}
		return o.workflowSaveGate(m, cur, next)
	})
	se := wantWfStatus(t, err, 403, "state_locked")
	if _, named := se.Detail["field"]; named || se.Detail["state"] != "diperiksa" {
		t.Fatalf("detail = %v", se.Detail)
	}
	if strings.Contains(se.Msg, "catatan_internal") || strings.Contains(se.Msg, "Catatan internal") {
		t.Fatalf("message names the hidden field: %q", se.Msg)
	}
}

func TestSubmittedEditable(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	f.force(t, name, "disetujui", 1)
	res, err := f.e.Update(f.ctx, f.manager, "pembayaran", name, map[string]any{"tgl_rencana_bayar": "2026-12-20"})
	if err != nil {
		t.Fatalf("editable on a submitted state: %v", err)
	}
	if res.Record["tgl_rencana_bayar"] != "2026-12-20" || toInt(res.Record["docstatus"]) != 1 {
		t.Fatalf("record = %v", res.Record)
	}
	_, err = f.e.Update(f.ctx, f.manager, "pembayaran", name, map[string]any{"catatan": "x"})
	wantWfStatus(t, err, 409, "immutable")

	f.force(t, name, "dibayar", 1) // no editable: immutable as before
	_, err = f.e.Update(f.ctx, f.manager, "pembayaran", name, map[string]any{"tgl_rencana_bayar": "2026-12-21"})
	wantWfStatus(t, err, 409, "immutable")
}

func TestSubmittedEditableRuntimeMoneyCheck(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	f.force(t, name, "disetujui", 1)
	// a later model edit makes tgl_rencana_bayar a money field without the validator seeing it
	f.e.Reg().Model("pembayaran").Field("tgl_rencana_bayar").Raw["money"] = true
	_, err := f.e.Update(f.ctx, f.manager, "pembayaran", name, map[string]any{"tgl_rencana_bayar": "2026-12-20"})
	wantWfStatus(t, err, 409, "immutable")
}

// creator is the workflow's pseudo-role for whoever created the record; owner is the organisation's owner role,
// which a workflow narrows like any other (contract 0107 §1).
func TestStateLockedOrgOwner(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 100})
	// draft lists [creator, staff]: an owner who did not create the record is refused
	_, err := f.e.Update(f.ctx, f.owner, "pembayaran", name, map[string]any{"catatan": "a"})
	wantWfStatus(t, err, 403, "state_locked")
	// an owner who created it passes as creator
	own := f.create(t, f.owner, map[string]any{"total": 100})
	if _, err := f.e.Update(f.ctx, f.owner, "pembayaran", own, map[string]any{"catatan": "b"}); err != nil {
		t.Fatalf("the owner as creator in draft: %v", err)
	}
	// diperiksa lists [checker]: the owner is refused, creator or not
	f.force(t, own, "diperiksa", 0)
	_, err = f.e.Update(f.ctx, f.owner, "pembayaran", own, map[string]any{"catatan_periksa": "c"})
	se := wantWfStatus(t, err, 403, "state_locked")
	if se.Detail["state"] != "diperiksa" {
		t.Fatalf("detail = %v", se.Detail)
	}

	// a draft that lists owner lets the org owner save a record someone else created
	g := setupWorkflowModel(t, strings.Replace(wfModel, "editable_by: [creator, staff]}", "editable_by: [owner, staff]}", 1))
	other := g.create(t, g.staff, map[string]any{"total": 100})
	if _, err := g.e.Update(g.ctx, g.owner, "pembayaran", other, map[string]any{"catatan": "d"}); err != nil {
		t.Fatalf("owner listed in draft: %v", err)
	}
	// and owner no longer means the creator: a manager who created the record is refused there
	mine := g.create(t, g.creator, map[string]any{"total": 100})
	_, err = g.e.Update(g.ctx, g.creator, "pembayaran", mine, map[string]any{"catatan": "e"})
	wantWfStatus(t, err, 403, "state_locked")
}
