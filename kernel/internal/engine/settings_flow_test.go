package engine

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0112 §6: settings is a global of every expression, flows included. A flow step reading
// settings.<model>.<field> sees the organisation's single record (its defaults while it is not saved), as rules and
// computes do; it used to pass validation and fail at run time with "undeclared reference to 'settings'".

const settingsFlowCatatan = unitHead + `model.json
name: catatan
label: {id: Catatan}
fields:
  - {name: judul, type: data, label: {id: Judul}}
  - {name: batas, type: currency, label: {id: Batas}}
  - {name: diskon, type: percent, label: {id: Diskon}}
permissions:
  - {role: staff, read: true, create: true, write: true}
`

const settingsFlow = unitHead + `flow.json
name: barang_dicatat
label: {id: Barang dicatat}
on: barang.created
steps:
  - create: catatan
    if: "settings.pengaturan_toko.diskon_standar > 0"
    set:
      judul: "settings.pengaturan_toko.nama_toko + ' / ' + event.nama"
      batas: settings.pengaturan_toko.batas_nilai
      diskon: settings.pengaturan_toko.diskon_standar
`

func setupSettingsFlow(t *testing.T) *treeFix {
	t.Helper()
	files := map[string]string{"toko/models/catatan.rk": settingsFlowCatatan, "toko/flows/barang_dicatat.rk": settingsFlow}
	for k, v := range treeFiles {
		files[k] = v
	}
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

func TestFlowReadsSettings(t *testing.T) {
	f := setupSettingsFlow(t)
	a := f.staff
	notes := func(org string) []map[string]any {
		t.Helper()
		rows, _, err := f.e.List(f.ctx, f.as(org), "catatan", ListOpts{Limit: 50, Sort: "judul"})
		if err != nil {
			t.Fatal(err)
		}
		out := []map[string]any{}
		for _, r := range rows {
			out = append(out, r)
		}
		return out
	}
	// not saved yet: the flow reads the settings' defaults (nama_toko empty, diskon_standar 5)
	f.create(t, a, "barang", map[string]any{"nama": "Satu", "nilai_stok": 1000})
	got := notes("a")
	if len(got) != 1 || got[0]["judul"] != " / Satu" || numText(got[0]["diskon"]) != "5" || numText(got[0]["batas"]) != "0" {
		t.Fatalf("flow over the settings' defaults made %v", got)
	}
	// saved: the flow reads the saved record, in the same organisation only
	if _, _, err := f.e.PutSingle(f.ctx, a, "pengaturan_toko", map[string]any{"nama_toko": "Toko A", "batas_nilai": 250000, "diskon_standar": 10}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.e.PutSingle(f.ctx, f.as("b"), "pengaturan_toko", map[string]any{"nama_toko": "Toko B", "diskon_standar": 0}); err != nil {
		t.Fatal(err)
	}
	f.create(t, a, "barang", map[string]any{"nama": "Dua", "nilai_stok": 1000})
	got = notes("a")
	if len(got) != 2 || got[1]["judul"] != "Toko A / Dua" || numText(got[1]["batas"]) != "250000" || numText(got[1]["diskon"]) != "10" {
		t.Fatalf("flow over the saved settings made %v", got)
	}
	// org b's diskon_standar is 0: the step's if: reads b's settings and skips the step
	f.create(t, f.as("b"), "barang", map[string]any{"nama": "Tiga", "nilai_stok": 1000})
	if got := notes("b"); len(got) != 0 {
		t.Fatalf("org b's flow should skip the step on its own settings, made %v", got)
	}
}
