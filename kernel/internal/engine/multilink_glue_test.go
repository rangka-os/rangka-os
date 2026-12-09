package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0115 with the other contracts of the wave: a multilink to a tree model read by descendant_of /
// ancestor_of (0112 §4), a multilink on a single model and in settings (0112 §5, §6), required_if on a multilink (0111
// §5), a flow's delete step and the join rows (0117 §2), and a changed flow and a message reading a multilink (0116).

func multilinkTreeFix(t *testing.T) *treeFix {
	t.Helper()
	files := map[string]string{}
	for k, v := range treeFiles {
		files[k] = v
	}
	files["toko/models/promo.rk"] = unitHead + `model.json
name: promo
label: {id: Promo}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true}
  - {name: kategori_promo, type: multilink, to: kategori, label: {id: Kategori}, required_if: "nama == 'wajib'"}
permissions:
  - {role: staff, read: true, create: true, write: true, delete: true}
`
	files["toko/models/pengaturan_label.rk"] = unitHead + `model.json
name: pengaturan_label
label: {id: Pengaturan label}
single: true
fields:
  - {name: unggulan, type: multilink, to: kategori, label: {id: Kategori unggulan}}
permissions:
  - {role: staff, read: true, create: true, write: true}
`
	dir := writeUnitApp(t, files)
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
	return &treeFix{e: e, ctx: ctx, reg: reg, url: url, staff: Actor{Org: "a", ID: "staf@a.test", UserName: "staf", Roles: []string{"staff"}, Human: true}}
}

// descendant_of(multilink, root) is true when one of the records the list holds is below root; ancestor_of likewise.
func TestMultilinkToTreeModel(t *testing.T) {
	f := multilinkTreeFix(t)
	a := f.staff
	n := f.tree3(t, a)
	f.create(t, a, "promo", map[string]any{"nama": "Kopi pagi", "kategori_promo": []any{n["kopi"]}})
	f.create(t, a, "promo", map[string]any{"nama": "Roti dan teh", "kategori_promo": []any{n["roti"], n["teh"]}})
	f.create(t, a, "promo", map[string]any{"nama": "Roti saja", "kategori_promo": []any{n["roti"]}})
	f.create(t, a, "promo", map[string]any{"nama": "Tanpa kategori"})
	eq(t, "below Minuman", f.names(t, a, "promo", ListOpts{Filter: "descendant_of(kategori_promo, '" + n["minuman"] + "')"}), "Kopi pagi", "Roti dan teh")
	eq(t, "below Semua", f.names(t, a, "promo", ListOpts{Filter: "descendant_of(kategori_promo, '" + n["semua"] + "')"}), "Kopi pagi", "Roti dan teh", "Roti saja")
	eq(t, "above Kopi", f.names(t, a, "promo", ListOpts{Filter: "ancestor_of(kategori_promo, '" + n["kopi"] + "')"}))
	eq(t, "has and descendant_of", f.names(t, a, "promo", ListOpts{Filter: "kategori_promo.has('" + n["roti"] + "') && !descendant_of(kategori_promo, '" + n["minuman"] + "')"}), "Roti saja")
}

// required_if makes a multilink required when its condition holds: an empty list is missing, as for required.
func TestMultilinkRequiredIf(t *testing.T) {
	f := multilinkTreeFix(t)
	a := f.staff
	n := f.tree3(t, a)
	_, err := f.e.Create(f.ctx, a, "promo", map[string]any{"nama": "wajib", "kategori_promo": []any{}})
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Errors) != 1 || ve.Errors[0].Field != "kategori_promo" || ve.Errors[0].Code != "required" {
		t.Fatalf("an empty multilink under required_if = %v", err)
	}
	f.create(t, a, "promo", map[string]any{"nama": "wajib", "kategori_promo": []any{n["kopi"]}})
	f.create(t, a, "promo", map[string]any{"nama": "bebas", "kategori_promo": []any{}})
}

// A single model's multilink saves and reads like any record's, starts empty, and settings.<model>.<field> reads it.
func TestMultilinkOnSingleModel(t *testing.T) {
	f := multilinkTreeFix(t)
	a := f.staff
	n := f.tree3(t, a)
	rec, saved, err := f.e.Single(f.ctx, a, "pengaturan_label")
	if err != nil || saved || !reflect.DeepEqual(rec["unggulan"], []any{}) {
		t.Fatalf("unsaved single = %v %v %v", rec["unggulan"], saved, err)
	}
	if _, _, err := f.e.PutSingle(f.ctx, a, "pengaturan_label", map[string]any{"unggulan": []any{n["teh"], n["kopi"]}}); err != nil {
		t.Fatal(err)
	}
	rec, saved, err = f.e.Single(f.ctx, a, "pengaturan_label")
	if err != nil || !saved || !reflect.DeepEqual(rec["unggulan"], []any{n["teh"], n["kopi"]}) {
		t.Fatalf("saved single = %v %v %v", rec["unggulan"], saved, err)
	}
	f.create(t, a, "barang", map[string]any{"nama": "Kopi susu", "kategori": n["kopi"]})
	f.create(t, a, "barang", map[string]any{"nama": "Roti tawar", "kategori": n["roti"]})
	eq(t, "items in a featured category", f.names(t, a, "barang", ListOpts{Filter: "settings.pengaturan_label.unggulan.has(kategori)"}), "Kopi susu")
	if err := f.e.Delete(f.ctx, a, "kategori", n["teh"]); err == nil {
		t.Fatal("a category the settings hold (restrict) was deleted")
	}
}

// A flow's delete step treats a multilink as a delete by hand does: the deleted holder's join rows go, a restrict
// multilink refuses, a set_null one takes the deleted record out of every list.
func TestFlowDeleteStepMultilink(t *testing.T) {
	files := map[string]string{}
	for k, v := range multilinkFiles {
		files[k] = v
	}
	files["crm/flows/hapus_catatan.rk"] = flowHead + "name: hapus_catatan\nlabel: {id: Hapus catatan}\nsteps:\n" +
		"  - {find: ml_note, where: \"title == event.title\", as: c}\n  - {delete: c}\n"
	files["crm/flows/hapus_label.rk"] = flowHead + "name: hapus_label\nlabel: {id: Hapus label}\nsteps:\n" +
		"  - {find: ml_tag, where: \"tag_name == event.tag\", as: l}\n  - {delete: l}\n"
	files["crm/flows/hapus_pelanggan_ml.rk"] = flowHead + "name: hapus_pelanggan_ml\nlabel: {id: Hapus pelanggan}\nsteps:\n" +
		"  - {find: customer, where: \"customer_name == event.nama\", as: p}\n  - {delete: p}\n"
	e, owner := approvalSetupFiles(t, files, "")
	ctx := context.Background()
	mk := func(model string, in map[string]any) string {
		res, err := e.Create(ctx, owner, model, in)
		if err != nil {
			t.Fatal(err)
		}
		return str(res.Record["name"])
	}
	kopi := mk("ml_tag", map[string]any{"tag_name": "Kopi"})
	ani, budi := mk("customer", map[string]any{"customer_name": "Ani"}), mk("customer", map[string]any{"customer_name": "Budi"})
	note := mk("ml_note", map[string]any{"title": "Kopi pagi", "tags": []any{kopi}, "watchers": []any{ani, budi}})
	joinRows := func(table, parent string) int64 {
		res, err := e.DB.Query(pg.WithOrg(ctx, owner.Org), "select count(*) from "+table+" where org_id = $1 and parent = $2", owner.Org, parent)
		if err != nil {
			t.Fatal(err)
		}
		return toInt(res.Rows[0][0])
	}

	_, err := e.RunFlow(ctx, owner, "hapus_label", map[string]any{"tag": "Kopi"})
	if le := linked(t, err); blocker(le, "ml_note", "linked") == nil {
		t.Fatalf("a flow deleting a tag in use = %+v", le)
	}
	if _, err := e.RunFlow(ctx, owner, "hapus_pelanggan_ml", map[string]any{"nama": "Ani"}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.Get(ctx, owner, "ml_note", note); err != nil || !reflect.DeepEqual(got["watchers"], []any{budi}) {
		t.Fatalf("after a flow deleted a watcher: %v %v", got["watchers"], err)
	}
	if joinRows(meta.JoinTable("ml_note", "tags"), note) != 1 {
		t.Fatal("the note's tag row is missing before its delete")
	}
	if _, err := e.RunFlow(ctx, owner, "hapus_catatan", map[string]any{"title": "Kopi pagi"}); err != nil {
		t.Fatal(err)
	}
	if joinRows(meta.JoinTable("ml_note", "tags"), note) != 0 || joinRows(meta.JoinTable("ml_note", "watchers"), note) != 0 {
		t.Fatal("a flow-deleted note left its join rows")
	}
	if _, err := e.RunFlow(ctx, owner, "hapus_label", map[string]any{"tag": "Kopi"}); err != nil {
		t.Fatalf("a flow deleting a tag no longer in use: %v", err)
	}
}

// A changed flow watching a multilink fires when its list changes (not when it is saved again unchanged), reads
// before.<multilink> as a list, and a message renders the names joined with commas.
func TestChangedFlowMultilinkAndMessage(t *testing.T) {
	files := map[string]string{}
	for k, v := range multilinkFiles {
		files[k] = v
	}
	files["crm/messages/note_tags.rk"] = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json\n" +
		"name: note_tags\nmodel: ml_note\nchannel: in_app\nsubject: 'Label {record.title}'\nbody: '{record.tags} ({size(record.tags)})'\n"
	files["crm/flows/note_tags_changed.rk"] = flowHead + `name: note_tags_changed
on: ml_note.changed
fields: [tags]
steps:
  - {notify: owner, channel: in_app, template: "{before.tags.join('+')} -> {event.tags.join('+')} [{event.changed.join(',')}]"}
  - {notify: owner, message: note_tags}
`
	e, owner := approvalSetupFiles(t, files, "")
	ctx := context.Background()
	mk := func(model string, in map[string]any) string {
		res, err := e.Create(ctx, owner, model, in)
		if err != nil {
			t.Fatal(err)
		}
		return str(res.Record["name"])
	}
	kopi, teh := mk("ml_tag", map[string]any{"tag_name": "Kopi"}), mk("ml_tag", map[string]any{"tag_name": "Teh"})
	note := mk("ml_note", map[string]any{"title": "Pagi", "tags": []any{kopi}})
	if _, err := e.Update(ctx, owner, "ml_note", note, map[string]any{"title": "Pagi", "tags": []any{kopi}}); err != nil {
		t.Fatal(err)
	}
	if got := notifyAudits(t, e, owner, "notify.in_app"); len(got) != 0 {
		t.Fatalf("an unchanged list fired the flow: %+v", got)
	}
	if _, err := e.Update(ctx, owner, "ml_note", note, map[string]any{"tags": []any{kopi, teh}}); err != nil {
		t.Fatal(err)
	}
	got := notifyAudits(t, e, owner, "notify.in_app")
	texts := map[string]bool{}
	for _, x := range got {
		texts[x.Summary] = true
	}
	if len(got) != 2 || !texts[kopi+" -> "+kopi+"+"+teh+" [tags]"] || !texts[kopi+", "+teh+" (2)"] {
		t.Fatalf("audits %+v", got)
	}
}
