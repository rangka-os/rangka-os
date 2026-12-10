package server

import (
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Data patches (contract 0134) beside the flow steps (0117), overlay overrides (0126), personal fields (0128), the
// access log (0123), the error log (0131) and rename and merge (0124).

// A patch runs the 0117 steps a flow runs inside its transaction: set, if/else, delete and an early return. map writes
// its mapping's target, so it gets the own-models rule as create, update and delete do.
func TestDataPatchFlowSteps(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	keep := p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	p.create("toko-a", "contact", map[string]any{"nama": "hapus"})
	p.patch("contacts", "rapikan", "1.1.0", "  - {set: {kota_baru: \"'Bandung'\"}}\n"+
		"  - {find_all: contact, as: rows}\n"+
		"  - for_each: rows\n    as: c\n    do:\n"+
		"      - if: \"c.nama == 'hapus'\"\n        then:\n          - {delete: c}\n        else:\n          - {update: c, set: {kota: \"kota_baru\"}}\n"+
		"  - {return: \"'selesai'\"}\n"+
		"  - {create: contact, set: {nama: \"'sesudah return'\"}}\n")
	res, err := p.migrate()
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Patches) != 1 || res.Patches[0].Updated != 1 || res.Patches[0].Deleted != 1 || res.Patches[0].Created != 0 {
		t.Fatalf("patch run %+v", res.Patches)
	}
	if got := p.field("toko-a", "contact", keep, "kota"); got != "Bandung" {
		t.Errorf("kota %v", got)
	}
	if n, _ := store.Count(pg.WithOrg(p.ctx, "toko-a"), p.db, "toko-a", "contact"); n != 1 {
		t.Errorf("%d contacts, want the one kept (delete ran, the create after return did not)", n)
	}
	// a mapping of catatan onto contacts' contact: the patch of catatan may not write it through map either
	p.write(p.modules, "catatan/mappings/ke_kontak.rk", "name: ke_kontak\nsource: {connector: hubspot, trigger: contact_created}\ntarget: contact\n"+
		"fields:\n  nama: source.nama\n")
	p.patch("catatan", "lewat_map", "1.0.0", "  - {map: ke_kontak, from: \"{'nama': 'dari map'}\"}\n")
	var se *engine.StatusError
	if _, err := p.migrate(); !errors.As(err, &se) || se.Code != "patch_model" {
		t.Fatalf("a patch of catatan wrote a contact through map: %v", err)
	}
	if n, _ := store.Count(pg.WithOrg(p.ctx, "toko-a"), p.db, "toko-a", "contact"); n != 1 {
		t.Errorf("%d contacts after the refused map", n)
	}
}

// A patch writes through the merged model: an overlay's read_only override does not stop it (flows still write a
// read-only field), its default fills a record the patch creates, its personal flag marks the field the patch wrote,
// and its required override refuses a patch that leaves the field empty.
func TestDataPatchOverlayOverrides(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	a1 := p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	p.write(p.site, "custom/contact.rk", "model: contact\noverrides:\n"+
		"  panggilan: {read_only: true, personal: true}\n"+
		"  kota: {default: \"'Jakarta'\"}\n")
	p.patch("contacts", "isi_panggilan", "1.1.0", fillPanggilan+"  - {create: contact, set: {nama: \"'baru'\", panggilan: \"'Baru'\"}}\n")
	reg := p.reg()
	if f := reg.Model("contact").Field("panggilan"); f == nil || !f.ReadOnly || !f.IsPersonal() {
		t.Fatalf("the overlay's overrides are not merged: %+v", f)
	}
	res, err := p.migrate()
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Patches) != 1 || res.Patches[0].Updated != 1 || res.Patches[0].Created != 1 {
		t.Fatalf("patch run %+v", res.Patches)
	}
	if got := p.field("toko-a", "contact", a1, "panggilan"); got != "BUDI" {
		t.Errorf("the patch did not write the read-only field: %v", got)
	}
	if n := p.count("select count(*) from r_contact where org_id = 'toko-a' and nama = 'baru' and kota = 'Jakarta' and panggilan = 'Baru'"); n != 1 {
		t.Errorf("the overlay's default did not fill the patch's new record")
	}
	// the company makes kota required: a patch that creates a contact without one fails and records nothing
	p.write(p.site, "custom/contact.rk", "model: contact\noverrides:\n  kota: {required: true}\n")
	p.patch("contacts", "tanpa_kota", "1.1.0", "  - {create: contact, set: {nama: \"'tanpa kota'\"}}\n")
	var ve *engine.ValidationError
	if _, err := p.migrate(); !errors.As(err, &ve) {
		t.Fatalf("a patch left a required (overridden) field empty: %v", err)
	}
	if n := p.count("select count(*) from rk_data_patches where patch = 'tanpa_kota'"); n != 0 {
		t.Errorf("the refused patch was recorded")
	}
}

// Patch reads and writes of a sensitive model are the system's, not a person's reads: no access.* entry.
func TestDataPatchNotInAccessLog(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	p.write(p.site, "custom/contact.rk", "model: contact\nsensitive: true\n")
	if !p.reg().Model("contact").Sensitive {
		t.Fatal("contact is not sensitive")
	}
	p.patch("contacts", "isi_panggilan", "1.1.0", "  - {find: contact, where: \"nama == 'budi'\", as: one}\n"+fillPanggilan)
	if _, err := p.migrate(); err != nil {
		t.Fatal(err)
	}
	if n := p.count("select count(*) from rk_audit where org_id = 'toko-a' and kind like 'access.%'"); n != 0 {
		t.Errorf("%d access entries for a patch", n)
	}
	if n := p.count("select count(*) from rk_audit where org_id = 'toko-a' and kind = 'patch.applied'"); n != 1 {
		t.Errorf("patch.applied rows %d", n)
	}
}

// A migration a patch failed in lands in that org's error log, outside the rolled-back transaction: a flow entry
// named patch:<unit>/<name>, saying which migration rolled back. A dry run enters nothing.
func TestDataPatchFailureInErrorLog(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	p.seed("toko-b")
	p.create("toko-b", "contact", map[string]any{"nama": "rusak"})
	p.patch("contacts", "kosongkan", "1.1.0", "  - {find_all: contact, where: \"nama == 'rusak'\", as: rows}\n"+
		"  - for_each: rows\n    as: c\n    do:\n      - {update: c, set: {nama: \"''\"}}\n")
	if _, err := Migrate(pg.WithOrg(p.ctx, ""), p.db, p.reg(), store.MigrateOpts{DryRun: true, Source: "migrate"}, nil); err != nil {
		t.Fatal(err)
	}
	_, err := Migrate(pg.WithOrg(p.ctx, ""), p.db, p.reg(), store.MigrateOpts{Source: "changeset"}, nil)
	var pe *store.PatchError
	if !errors.As(err, &pe) || pe.Org != "toko-b" {
		t.Fatalf("migrate: %v", err)
	}
	r, qerr := p.db.Query(pg.WithOrg(p.ctx, ""), "select org_id, source, kind, code, message from rk_error_groups")
	if qerr != nil {
		t.Fatal(qerr)
	}
	if len(r.Rows) != 1 {
		t.Fatalf("error groups %v", r.Rows)
	}
	g := r.Rows[0]
	if g[0] != "toko-b" || g[1] != "flow" || g[2] != "patch:contacts/kosongkan" || g[3] != "validation_failed" ||
		!strings.Contains(g[4].(string), "migration (changeset) rolled back: data patch contacts/kosongkan in toko-b") {
		t.Errorf("error group %v", g)
	}
	if n := p.count("select count(*) from rk_errors where org_id = 'toko-b' and flow = 'patch:contacts/kosongkan' and actor = 'system'"); n != 1 {
		t.Errorf("occurrences %d", n)
	}
	if n := p.count("select count(*) from rk_data_patches"); n != 0 {
		t.Errorf("the failed patch was recorded")
	}
}

// A patch sees the records after a rename and a merge (contract 0124): it finds the surviving record by its new name,
// and the history versions it writes are that record's.
func TestDataPatchAfterRenameAndMerge(t *testing.T) {
	p := newPatchEnv(t)
	p.write(p.modules, "contacts/models/contact.rk", "name: contact\nlabel: {id: Kontak}\nnaming: KTK-{####}\nallow_rename: true\nfields:\n"+
		"  - {name: nama, type: data, label: {id: Nama}, required: true}\n"+
		"  - {name: panggilan, type: data, label: {id: Panggilan}}\n"+
		"  - {name: kota, type: data, label: {id: Kota}}\n")
	if _, err := p.migrate(); err != nil {
		t.Fatal(err)
	}
	p.seed("toko-a")
	a1 := p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	a2 := p.create("toko-a", "contact", map[string]any{"nama": "budi dobel"})
	e, sys := engine.New(p.db, p.reg()), engine.Actor{Org: "toko-a", ID: "system", System: true}
	ctx := pg.WithOrg(p.ctx, "toko-a")
	if _, err := e.Rename(ctx, sys, "contact", a1, "KTK-UTAMA", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rename(ctx, sys, "contact", a2, "KTK-UTAMA", true); err != nil {
		t.Fatal(err)
	}
	p.patch("contacts", "utama", "1.1.0", "  - {find: contact, where: \"name == 'KTK-UTAMA'\", as: c}\n  - {update: c, set: {panggilan: \"'Utama'\"}}\n")
	res, err := p.migrate()
	if err != nil || len(res.Patches) != 1 || res.Patches[0].Updated != 1 {
		t.Fatalf("patch run %+v (%v)", res, err)
	}
	if got := p.field("toko-a", "contact", "KTK-UTAMA", "panggilan"); got != "Utama" {
		t.Errorf("panggilan %v", got)
	}
	if n := p.count("select count(*) from rk_record_versions where org_id = 'toko-a' and model = 'contact' and name = 'KTK-UTAMA' and flow = 'patch:contacts/utama'"); n != 1 {
		t.Errorf("history versions of the merged record attributed to the patch: %d", n)
	}
	if n, _ := store.Count(ctx, p.db, "toko-a", "contact"); n != 1 {
		t.Errorf("%d contacts after the merge", n)
	}
}
