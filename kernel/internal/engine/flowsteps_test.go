package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// flowStepFiles are the flows and the model of the contract 0117 tests, on top of relApps (toko).
var flowStepFiles = map[string]string{
	"models/draf.rk": `name: draf
label: {id: Draf}
naming: DRF-{####}
trash: false
fields:
  - {name: nama, type: data, label: {id: Nama}}
`,
	"flows/hapus_pelanggan.rk": `name: hapus_pelanggan
label: {id: Hapus pelanggan}
steps:
  - {find: pelanggan, where: "nama == event.nama", as: p}
  - {delete: p}
  - {return: "p == null"}
`,
	"flows/hapus_alamat.rk": `name: hapus_alamat
label: {id: Hapus alamat}
steps:
  - {find: alamat, where: "jalan == event.jalan", as: a}
  - {delete: a}
`,
	"flows/hapus_draf.rk": `name: hapus_draf
label: {id: Hapus draf}
steps:
  - {find: draf, where: "nama == event.nama", as: d}
  - {delete: d}
`,
	"flows/pelanggan_ubah.rk": `name: pelanggan_ubah
label: {id: Pelanggan diubah}
on: pelanggan.updated
if: event.keterangan == 'hapus'
steps:
  - {find: pelanggan, where: "name == event.name", as: p}
  - {delete: p}
`,
	"flows/hitung.rk": `name: hitung
label: {id: Hitung}
steps:
  - {set: {a: "1 + 2", b: "'x'", k: "7"}}
  - {set: {a: "b", b: "a"}}
  - {set: {c: "a + string(b)"}}
  - if: c == 'x3'
    then:
      - {return: {a: a, b: b, c: c, k: k}}
  - {create: pelanggan, set: {nama: "'tidak boleh dibuat'"}}
`,
	"flows/buat_pelanggan.rk": `name: buat_pelanggan
label: {id: Buat pelanggan}
if: event.nama != ''
steps:
  - {create: pelanggan, set: {nama: event.nama}, as: p}
  - {return: p.name}
`,
	"flows/pelanggan_baru.rk": `name: pelanggan_baru
label: {id: Pelanggan baru dengan alamat}
steps:
  - {run_flow: buat_pelanggan, with: {nama: event.nama}, as: kode}
  - {create: alamat, set: {pelanggan: kode, outlet: "'OUT-01'", jalan: "'Jl. Baru'"}}
  - {run_flow: buat_pelanggan, with: {nama: "''"}, as: kosong}
  - {return: {kode: kode, kosong: kosong}}
`,
	"flows/ulang.rk": `name: ulang
label: {id: Ulang}
steps:
  - {create: memo, set: {nama: "'level ' + string(event.lvl)"}}
  - {set: {dalam: event.lvl}}
  - {run_flow: ulang, if: "event.lvl < event.sampai", with: {lvl: event.lvl + 1, sampai: event.sampai}, as: dalam}
  - {return: dalam}
`,
	"flows/tanpa_henti.rk": `name: tanpa_henti
label: {id: Tanpa henti}
steps:
  - {create: memo, set: {nama: "'putaran'"}}
  - {run_flow: tanpa_henti}
`,
	"flows/jalankan.rk": `name: jalankan
label: {id: Jalankan}
steps:
  - {run_flow: sasaran}
`,
	"flows/sasaran.rk": `name: sasaran
label: {id: Sasaran}
steps:
  - {create: memo, set: {nama: "'sasaran'"}}
`,
}

func flowStepSetup(t *testing.T) *relEnv {
	t.Helper()
	return relSetupWith(t, flowStepFiles)
}

func (r *relEnv) count(model string) int64 {
	r.t.Helper()
	res, err := r.e.DB.Query(pg.WithOrg(r.ctx, "toko"), "select count(*) from r_"+model+" where org_id = 'toko'")
	if err != nil {
		r.t.Fatal(err)
	}
	return toInt(res.Rows[0][0])
}

// delete: the record goes to Sampah, its links' on_delete applies (an address cascades into Sampah tied to it, a note's
// link is emptied), the variable is null afterwards, and restoring the customer brings the address back.
func TestFlowDeleteStepGoesThroughSampah(t *testing.T) {
	r := flowStepSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "jalan": "Jl. Satu"})
	c := r.create(r.owner, "catatan", map[string]any{"pelanggan": p, "outlet": "OUT-01"})

	res, err := r.e.RunFlow(r.ctx, r.owner, "hapus_pelanggan", map[string]any{"nama": "Bu Sari"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Deleted, []string{"pelanggan/" + p}) || res.Returned != true {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(strings.Join(res.Steps, "|"), "2: delete pelanggan "+p) {
		t.Errorf("steps = %v", res.Steps)
	}
	if r.exists("pelanggan", p) || r.exists("alamat", a) {
		t.Fatal("the customer or its cascaded address is still there")
	}
	got, err := r.e.Get(r.ctx, r.owner, "catatan", c)
	if err != nil || got["pelanggan"] != nil && got["pelanggan"] != "" {
		t.Fatalf("set_null link = %v, %v", got["pelanggan"], err)
	}
	puid := trashUID(t, r.e, r.owner, "pelanggan", p)
	page, err := r.e.TrashList(r.ctx, r.owner, TrashQuery{Model: "alamat"})
	if err != nil || len(page.Data) != 1 || page.Data[0].CascadeOf == nil || page.Data[0].CascadeOf.UID != puid {
		t.Fatalf("the cascaded address is not in Sampah tied to the customer: %+v, %v", page, err)
	}
	if _, err := r.e.Restore(r.ctx, r.owner, "pelanggan", puid); err != nil {
		t.Fatal(err)
	}
	if !r.exists("pelanggan", p) || !r.exists("alamat", a) {
		t.Fatal("restoring the customer did not bring it and its address back")
	}
}

// delete: a restrict link refuses as a delete by hand does, and the whole run rolls back.
func TestFlowDeleteStepRestrict(t *testing.T) {
	r := flowStepSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	r.create(r.owner, "faktur", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	_, err := r.e.RunFlow(r.ctx, r.owner, "hapus_pelanggan", map[string]any{"nama": "Bu Sari"})
	if le := linked(t, err); blocker(le, "faktur", "linked") == nil {
		t.Fatalf("refusal = %+v", le)
	}
	if !r.exists("pelanggan", p) || trashCount(t, r.e, "pelanggan", p) != 0 {
		t.Fatal("a refused flow delete removed the customer")
	}
}

// delete: the flow's actor needs the delete grant, as by hand (staf may not delete addresses; kasir may, in its
// outlet only).
func TestFlowDeleteStepAuthorized(t *testing.T) {
	r := flowStepSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-02", "jalan": "Jl. Dua"})
	_, err := r.e.RunFlow(r.ctx, r.staf, "hapus_alamat", map[string]any{"jalan": "Jl. Dua"})
	var pe *PermissionError
	if !errors.As(err, &pe) || pe.Action != "delete" {
		t.Fatalf("staf deleting through a flow = %v, want a delete permission error", err)
	}
	if !r.exists("alamat", a) {
		t.Fatal("a denied flow delete removed the address")
	}
	if _, err := r.e.RunFlow(r.ctx, r.owner, "hapus_alamat", map[string]any{"jalan": "Jl. Dua"}); err != nil {
		t.Fatal(err)
	}
	if r.exists("alamat", a) || trashCount(t, r.e, "alamat", a) != 1 {
		t.Fatal("the owner's flow delete did not move the address to Sampah")
	}
}

// delete: a record whose model keeps no bin is deleted for good; its attachment rows go in the transaction and its
// blobs are handed to DropAttachments after the commit (only then).
func TestFlowDeleteStepWithoutBin(t *testing.T) {
	r := flowStepSetup(t)
	var dropped []store.Attachment
	r.e.DropAttachments = func(_ context.Context, org string, atts []store.Attachment) {
		if org == "toko" {
			dropped = append(dropped, atts...)
		}
	}
	d := r.create(r.owner, "draf", map[string]any{"nama": "coret"})
	if err := store.InsertAttachment(pg.WithOrg(r.ctx, "toko"), r.e.DB, &store.Attachment{Org: "toko", Model: "draf", Record: d, Filename: "a.txt", ContentType: "text/plain", Size: 1, SHA256: "ab12"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.RunFlow(r.ctx, r.owner, "hapus_draf", map[string]any{"nama": "coret"}); err != nil {
		t.Fatal(err)
	}
	if r.exists("draf", d) || trashCount(t, r.e, "draf", d) != 0 {
		t.Fatal("a model without a bin kept the record or binned it")
	}
	left, err := store.ListAttachments(pg.WithOrg(r.ctx, "toko"), r.e.DB, "toko", "draf", d)
	if err != nil || len(left) != 0 {
		t.Fatalf("attachment rows left: %v, %v", left, err)
	}
	if len(dropped) != 1 || dropped[0].SHA256 != "ab12" {
		t.Fatalf("blobs handed over = %+v", dropped)
	}
}

// delete: a flow started by a save may not delete the record being saved; the save fails and nothing changes.
func TestFlowDeleteStepEventRecord(t *testing.T) {
	r := flowStepSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	_, err := r.e.Update(r.ctx, r.owner, "pelanggan", p, map[string]any{"keterangan": "hapus"})
	if statusCode(err) != "flow_delete_event_record" {
		t.Fatalf("deleting the saved record = %v", err)
	}
	if !r.exists("pelanggan", p) {
		t.Fatal("the record was deleted")
	}
}

// delete: the record's assignments (contract 0113) go with it, as a delete by hand removes them, and the deleted
// customer's cascaded address takes its own along; a record the flow does not touch keeps its assignment.
func TestFlowDeleteStepRemovesAssignments(t *testing.T) {
	r := flowStepSetup(t)
	ctx := pg.WithOrg(r.ctx, "toko")
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "jalan": "Jl. Satu"})
	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	for _, rec := range [][2]string{{"pelanggan", p}, {"alamat", a}, {"pelanggan", q}} {
		if _, err := store.InsertAssignment(ctx, r.e.DB, &store.Assignment{Org: "toko", Model: rec[0], Record: rec[1], Assignee: 1, AssignedBy: r.owner.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.e.RunFlow(r.ctx, r.owner, "hapus_pelanggan", map[string]any{"nama": "Bu Sari"}); err != nil {
		t.Fatal(err)
	}
	for _, rec := range [][2]string{{"pelanggan", p}, {"alamat", a}} {
		left, err := store.RecordAssignments(ctx, r.e.DB, "toko", rec[0], rec[1], 10)
		if err != nil || len(left) != 0 {
			t.Fatalf("%s %s assignments after the flow delete = %+v, %v", rec[0], rec[1], left, err)
		}
	}
	if kept, err := store.RecordAssignments(ctx, r.e.DB, "toko", "pelanggan", q, 10); err != nil || len(kept) != 1 {
		t.Fatalf("the untouched customer's assignment = %+v, %v", kept, err)
	}
}

// set: variables of the run, every expression against the variables before the step (a swap); return ends the flow
// with an object and the steps after it never run.
func TestFlowSetAndReturn(t *testing.T) {
	r := flowStepSetup(t)
	res, err := r.e.RunFlow(r.ctx, r.owner, "hitung", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": "x", "b": int64(3), "c": "x3", "k": int64(7)}
	if !reflect.DeepEqual(res.Returned, want) {
		t.Fatalf("returned %#v, want %#v", res.Returned, want)
	}
	if len(res.Created) != 0 || r.count("pelanggan") != 0 {
		t.Fatalf("a step after return ran: %v", res.Created)
	}
	if got := strings.Join(res.Steps, "|"); !strings.Contains(got, "1: set 3 variable(s)") || !strings.Contains(got, "4.then.1: return") {
		t.Errorf("steps = %s", got)
	}
}

// run_flow: the other flow runs in the same unit with with: as its event, its return value lands in as:, its writes
// are in the caller's result; its if: false skips it and as: is null.
func TestFlowRunFlow(t *testing.T) {
	r := flowStepSetup(t)
	res, err := r.e.RunFlow(r.ctx, r.owner, "pelanggan_baru", map[string]any{"nama": "Pak Budi"})
	if err != nil {
		t.Fatal(err)
	}
	ret, _ := res.Returned.(map[string]any)
	kode, _ := ret["kode"].(string)
	if kode == "" || ret["kosong"] != nil {
		t.Fatalf("returned = %#v", res.Returned)
	}
	if len(res.Created) != 2 || res.Created[0] != "pelanggan/"+kode || !strings.HasPrefix(res.Created[1], "alamat/") {
		t.Fatalf("created = %v", res.Created)
	}
	steps := strings.Join(res.Steps, "|")
	for _, s := range []string{"1: run_flow buat_pelanggan", "1.buat_pelanggan.1: create pelanggan " + kode, "1.buat_pelanggan.2: return", "3: run_flow buat_pelanggan skipped"} {
		if !strings.Contains(steps, s) {
			t.Errorf("steps %s lack %q", steps, s)
		}
	}
	got, err := r.e.Get(r.ctx, r.owner, "pelanggan", kode)
	if err != nil || got["nama"] != "Pak Budi" {
		t.Fatalf("the sub-flow's record = %v, %v", got, err)
	}
}

// run_flow recursion: a flow may run itself while its condition holds (here 3 levels below it), and one that never
// stops fails at MaxFlowDepth with 422 flow_depth, rolling back everything it wrote.
func TestFlowRunFlowRecursionLimit(t *testing.T) {
	r := flowStepSetup(t)
	res, err := r.e.RunFlow(r.ctx, r.owner, "ulang", map[string]any{"lvl": 0, "sampai": 3})
	if err != nil {
		t.Fatal(err)
	}
	if toInt(res.Returned) != 3 || len(res.Created) != 4 || r.count("memo") != 4 {
		t.Fatalf("bounded recursion: returned %v, created %v, memos %d", res.Returned, res.Created, r.count("memo"))
	}
	if !strings.Contains(strings.Join(res.Steps, "|"), "3.ulang.3.ulang.3.ulang.1: create memo") {
		t.Errorf("steps = %v", res.Steps)
	}
	// exactly at the limit: the top flow and MaxFlowDepth nested runs
	if _, err := r.e.RunFlow(r.ctx, r.owner, "ulang", map[string]any{"lvl": 0, "sampai": MaxFlowDepth}); err != nil {
		t.Fatalf("recursion %d deep: %v", MaxFlowDepth, err)
	}
	// one level more is refused
	before := r.count("memo")
	_, err = r.e.RunFlow(r.ctx, r.owner, "ulang", map[string]any{"lvl": 0, "sampai": MaxFlowDepth + 1})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != "flow_depth" || se.Status != 422 {
		t.Fatalf("recursion %d deep = %v, want 422 flow_depth", MaxFlowDepth+1, err)
	}
	_, err = r.e.RunFlow(r.ctx, r.owner, "tanpa_henti", nil)
	if statusCode(err) != "flow_depth" {
		t.Fatalf("a flow that runs itself without end = %v", err)
	}
	if r.count("memo") != before {
		t.Fatalf("a refused recursion kept %d memo(s)", r.count("memo")-before)
	}
}

// run_flow at run time refuses what the validator reports, for a registry built otherwise: a target with on:, with
// idempotency:, or one that waits or asks for approval.
func TestFlowRunFlowRefusals(t *testing.T) {
	r := flowStepSetup(t)
	target := r.e.Reg().Flows["sasaran"]
	steps, key := target.Steps, target.Idempotency
	t.Cleanup(func() { target.Steps, target.Idempotency, target.On = steps, key, "" })

	target.On = "pelanggan.created" // its steps would trust an event this flow wrote
	if _, err := r.e.RunFlow(r.ctx, r.owner, "jalankan", nil); err == nil || !strings.Contains(err.Error(), "starts on pelanggan.created") {
		t.Fatalf("a target with on: = %v", err)
	}
	target.On = ""
	target.Idempotency = "event.id"
	if _, err := r.e.RunFlow(r.ctx, r.owner, "jalankan", nil); err == nil || !strings.Contains(err.Error(), "idempotency") {
		t.Fatalf("a target with idempotency = %v", err)
	}
	target.Idempotency = ""
	for _, pause := range []map[string]any{{"wait": "1m"}, {"approve": map[string]any{"approvers": []any{"owner"}}}} {
		target.Steps = append(append([]map[string]any{}, steps...), pause)
		_, err := r.e.RunFlow(r.ctx, r.owner, "jalankan", nil)
		if err == nil || !strings.Contains(err.Error(), "only allowed at the top level") {
			t.Fatalf("a target with %v = %v", pause, err)
		}
	}
	if r.count("memo") != 0 {
		t.Fatal("a refused run_flow kept what the target wrote")
	}
	target.Steps = steps
	if _, err := r.e.RunFlow(r.ctx, r.owner, "jalankan", nil); err != nil || r.count("memo") != 1 {
		t.Fatalf("run_flow of a plain flow = %v, %d memo(s)", err, r.count("memo"))
	}
}

// delete: a <model>.changed flow (contract 0116 §1) may not delete the record being saved either; the save fails and
// nothing changes.
func TestFlowDeleteStepChangedEventRecord(t *testing.T) {
	files := map[string]string{}
	for k, v := range flowStepFiles {
		if k != "flows/pelanggan_ubah.rk" {
			files[k] = v
		}
	}
	files["flows/pelanggan_berubah.rk"] = `name: pelanggan_berubah
label: {id: Pelanggan berubah}
on: pelanggan.changed
fields: [keterangan]
if: event.keterangan == 'hapus'
steps:
  - {find: pelanggan, where: "name == event.name", as: p}
  - {delete: p}
`
	r := relSetupWith(t, files)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	_, err := r.e.Update(r.ctx, r.owner, "pelanggan", p, map[string]any{"keterangan": "hapus"})
	if statusCode(err) != "flow_delete_event_record" {
		t.Fatalf("a changed flow deleting the saved record = %v", err)
	}
	if !r.exists("pelanggan", p) {
		t.Fatal("the record was deleted")
	}
}
