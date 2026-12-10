package changeset

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0134 §5: the preview rehearses the data patches a change set brings, leaves nothing behind, and refuses
// one that fails; the apply runs them once.

const patchPath = "modules/pipeline/patches/judul_besar.rk"

func patchText(name, steps string) string {
	return "name: " + name + "\nsince: 1.0.0\nlabel: {id: Judul prospek huruf besar}\nsteps:\n" + steps
}

const upperTitles = "  - {find_all: lead, where: \"title != title.upperAscii()\", as: rows}\n" +
	"  - for_each: rows\n    as: l\n    do:\n      - {update: l, set: {title: \"l.title.upperAscii()\"}}\n"

// patchEnv is newPkgEnv with pipeline as a directory unit, org o1 seeded (a member) and two leads in it.
func newPatchPkgEnv(t *testing.T) (*pkgEnv, []string) {
	t.Helper()
	e := newPkgEnv(t, true, nil)
	ctx := pg.WithOrg(e.ctx, "")
	if err := auth.EnsureOrg(ctx, e.db, "o1", "Toko"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.UpsertMember(ctx, e.db, owner.ID, "Pemilik", "o1", "sales_rep", nil); err != nil {
		t.Fatal(err)
	}
	en := engine.New(e.db, e.cur.Load())
	var names []string
	for _, title := range []string{"warung bu tini", "TOKO BESAR"} {
		res, err := en.Create(pg.WithOrg(e.ctx, "o1"), engine.Actor{Org: "o1", ID: "system", System: true}, "lead", map[string]any{"title": title})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, res.Record["name"].(string))
	}
	return e, names
}

func (e *pkgEnv) leadTitle(name string) string {
	e.t.Helper()
	r, err := e.db.Query(pg.WithOrg(e.ctx, "o1"), "select title from r_lead where org_id = 'o1' and name = $1", name)
	if err != nil || len(r.Rows) != 1 {
		e.t.Fatalf("lead %s: %v", name, err)
	}
	return r.Rows[0][0].(string)
}

func (e *pkgEnv) patchRows() int64 {
	e.t.Helper()
	r, err := e.db.Query(pg.WithOrg(e.ctx, ""), "select count(*) from rk_data_patches")
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Rows[0][0].(int64)
}

func TestPreviewRehearsesDataPatches(t *testing.T) {
	e, leads := newPatchPkgEnv(t)
	cs := e.propose("Judul prospek huruf besar", op("create", patchPath, patchText("judul_besar", upperTitles), ""))
	if cs.Risk != "high" {
		t.Errorf("a new data patch is %s risk, want high", cs.Risk)
	}
	got := e.mustPreview(cs)
	pv := got.Preview
	if pv == nil || len(pv.Patches) != 1 {
		t.Fatalf("preview patches %+v", pv)
	}
	r := pv.Patches[0]
	if r.Org != "o1" || r.Unit != "pipeline" || r.Name != "judul_besar" || r.File != patchPath || r.Updated != 1 || r.Created != 0 || !r.Ran || !r.Idempotent || r.Error != "" || r.Label["id"] != "Judul prospek huruf besar" {
		t.Fatalf("rehearsal %+v", r)
	}
	if len(r.Steps) == 0 || !strings.Contains(strings.Join(r.Steps, "\n"), "update lead") {
		t.Errorf("steps %v", r.Steps)
	}
	// the rehearsal left nothing: the lead, the record, the column set and the files
	if got := e.leadTitle(leads[0]); got != "warung bu tini" {
		t.Fatalf("the preview changed a lead: %q", got)
	}
	if n := e.patchRows(); n != 0 {
		t.Fatalf("the preview recorded %d patches", n)
	}
	// applied: the reload's migration runs it once and records it
	e.apply(cs)
	if got := e.leadTitle(leads[0]); got != "WARUNG BU TINI" {
		t.Fatalf("after apply: %q", got)
	}
	if n := e.patchRows(); n != 1 {
		t.Fatalf("after apply %d patch rows", n)
	}
	// a later change set does not see it pending
	cs2 := e.propose("Catatan", op("create", "modules/pipeline/patches/lain.rk", patchText("lain", "  - {find_all: lead, where: \"title == ''\", as: rows}\n"), ""))
	if got := e.mustPreview(cs2); len(got.Preview.Patches) != 1 || got.Preview.Patches[0].Name != "lain" {
		t.Fatalf("second preview %+v", got.Preview.Patches)
	}
}

// A patch that fails its rehearsal makes the change set invalid (patch_failed); a non-idempotent one warns.
func TestPreviewPatchFailureAndIdempotency(t *testing.T) {
	e, leads := newPatchPkgEnv(t)
	// a runtime failure the validators cannot see: a division by zero on the first lead it reads
	bad := "  - {find_all: lead, as: rows}\n  - for_each: rows\n    as: l\n    do:\n      - {update: l, set: {title: \"string(1 / (size(l.title) - size(l.title)))\"}}\n"
	cs := e.propose("Patch rusak", op("create", patchPath, patchText("judul_besar", bad), ""))
	got, err := e.preview(cs)
	wantCode(t, err, 409, "invalid")
	if got == nil || got.Status != "invalid" || got.Validation == nil {
		t.Fatalf("change set %+v", got)
	}
	found := false
	for _, it := range got.Validation.Errors {
		found = found || it.Code == "patch_failed" && it.File == patchPath && strings.Contains(it.Message, "judul_besar")
	}
	if !found {
		t.Fatalf("no patch_failed error: %+v", got.Validation.Errors)
	}
	if got.Preview == nil || len(got.Preview.Patches) != 1 || got.Preview.Patches[0].Error == "" {
		t.Fatalf("the failing patch is listed with its error: %+v", got.Preview)
	}
	if e.leadTitle(leads[0]) != "warung bu tini" || e.patchRows() != 0 {
		t.Fatal("a failed rehearsal left something behind")
	}
	// writes every lead every time: it runs, but a second run still writes, so the plan warns
	again := "  - {find_all: lead, as: rows}\n  - for_each: rows\n    as: l\n    do:\n      - {update: l, set: {title: \"l.title + '!'\"}}\n"
	cs2 := e.propose("Patch berulang", op("create", "modules/pipeline/patches/tambah_seru.rk", patchText("tambah_seru", again), ""))
	got = e.mustPreview(cs2)
	if len(got.Preview.Patches) != 1 || got.Preview.Patches[0].Idempotent || got.Preview.Patches[0].Updated != 2 {
		t.Fatalf("rehearsal %+v", got.Preview.Patches)
	}
	warned := false
	for _, it := range got.Validation.Warnings {
		warned = warned || it.Code == "patch_not_idempotent"
	}
	if !warned {
		t.Fatalf("no patch_not_idempotent warning: %+v", got.Validation.Warnings)
	}
}

// Nothing pending (no patches, or all recorded): the preview has no patches and no rehearsal runs.
func TestPreviewWithoutPatches(t *testing.T) {
	e, _ := newPatchPkgEnv(t)
	cs := e.propose("Dasbor", op("create", "modules/pipeline/dashboards/ringkas.rk", "name: ringkas\nlabel: {id: Ringkas}\nwidgets: []\n", ""))
	got, _ := e.preview(cs)
	if got != nil && got.Preview != nil && got.Preview.Patches != nil {
		t.Fatalf("patches without any: %+v", got.Preview.Patches)
	}
	if _, err := store.PendingPatches(pg.WithOrg(e.ctx, ""), e.db, e.cur.Load(), []string{"o1"}); err != nil {
		t.Fatal(err)
	}
}
