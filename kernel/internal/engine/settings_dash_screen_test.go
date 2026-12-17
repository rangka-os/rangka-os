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

// Contract 0163 §1: a dashboard widget's if: and a work screen's if: and set: read settings.<model>.<field>, the
// viewer's organisation's single record (its defaults while it is not saved), as rules, computes and flows do
// (contract 0112 §6). Both passed validation and failed at run time with "undeclared reference to 'settings'", so the
// widget and the screen were always hidden.

// The fixture is testdata/tree-single: dashboard ringkas_gudang (widget di_atas_batas, if: batas_nilai > 0) and work
// screen catat_barang (if: nama_toko != ”, set: diskon from diskon_standar); pengaturan_toko's defaults are 0 and ”.
func setupSettingsDash(t *testing.T) *treeFix {
	t.Helper()
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/tree-single/apps", SiteDir: "../../testdata/tree-single/site"}, nil, schema.Embedded())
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
	return &treeFix{e: e, ctx: ctx, reg: reg, url: url, staff: Actor{Org: "a", ID: "pemilik@a.test", UserName: "pemilik", Roles: []string{"owner"}, Human: true}}
}

func TestDashboardIfReadsSettings(t *testing.T) {
	f := setupSettingsDash(t)
	hidden := func(a Actor, w string) bool {
		t.Helper()
		d, _, err := f.e.Dashboard(f.ctx, a, "ringkas_gudang", 0)
		if err != nil {
			t.Fatal(err)
		}
		out := widgetOut(t, d, w)
		if out["error"] != nil {
			t.Fatalf("%s: %v", w, out)
		}
		return out["hidden"] == true
	}
	a, b := f.staff, f.as("b")
	f.create(t, a, "barang", map[string]any{"nama": "Satu", "nilai_stok": 1000})
	// not saved yet: the defaults (batas_nilai 0)
	if !hidden(a, "di_atas_batas") || hidden(a, "barang") {
		t.Fatal("over the settings' defaults: di_atas_batas must be hidden, barang shown")
	}
	if _, _, err := f.e.PutSingle(f.ctx, a, "pengaturan_toko", map[string]any{"batas_nilai": 250000}); err != nil {
		t.Fatal(err)
	}
	if hidden(a, "di_atas_batas") {
		t.Fatal("over org a's saved settings: di_atas_batas must be shown")
	}
	// org b reads its own settings, still the defaults
	if !hidden(b, "di_atas_batas") {
		t.Fatal("org b must read its own settings, not org a's")
	}
}

func TestScreenIfAndSetReadSettings(t *testing.T) {
	f := setupSettingsDash(t)
	a, b := f.staff, f.as("b")
	if f.e.ScreenAllowed(a, "catat_barang") != nil {
		t.Fatal("no shop name yet: the screen must not be offered")
	}
	if _, _, err := f.e.PutSingle(f.ctx, a, "pengaturan_toko", map[string]any{"nama_toko": "Toko A", "diskon_standar": 10}); err != nil {
		t.Fatal(err)
	}
	s := f.e.ScreenAllowed(a, "catat_barang")
	if s == nil {
		t.Fatal("org a has a shop name: the screen must be offered")
	}
	if f.e.ScreenAllowed(b, "catat_barang") != nil {
		t.Fatal("org b has no shop name: the screen must not be offered there")
	}
	set, err := f.e.ScreenSet(a, s)
	if err != nil {
		t.Fatal(err)
	}
	if numText(set["diskon"]) != "10" {
		t.Fatalf("set: diskon = %v, want org a's diskon_standar 10", set["diskon"])
	}
	set, err = f.e.ScreenSet(b, s)
	if err != nil {
		t.Fatal(err)
	}
	if numText(set["diskon"]) != "0" {
		t.Fatalf("org b's set: diskon = %v, want its default 0", set["diskon"])
	}
}
