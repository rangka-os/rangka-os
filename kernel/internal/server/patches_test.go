package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0134: data patches run once per seeded org inside the migration, in order, recorded; a failure rolls the
// whole migration back.

const patchHead = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/patch.json\n"

type patchEnv struct {
	t                   *testing.T
	ctx                 context.Context
	db                  *pg.Pool
	apps, modules, site string
}

// newPatchEnv lays out modules contacts (contact; log_kontak, append_only) and catatan (note; requires contacts), app
// demo over both, a site installing demo, and a migrated test database.
func newPatchEnv(t *testing.T) *patchEnv {
	t.Helper()
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	root := t.TempDir()
	p := &patchEnv{t: t, ctx: ctx, db: db, apps: filepath.Join(root, "apps"), modules: filepath.Join(root, "modules"), site: filepath.Join(root, "site")}
	p.write(p.modules, "contacts/module.rk", "name: contacts\nversion: 1.1.0\ntitle: {id: Kontak}\nrequires: {rangka: '>=0.5'}\n")
	p.write(p.modules, "contacts/models/contact.rk", "name: contact\nlabel: {id: Kontak}\nnaming: KTK-{####}\nfields:\n"+
		"  - {name: nama, type: data, label: {id: Nama}, required: true}\n"+
		"  - {name: panggilan, type: data, label: {id: Panggilan}}\n"+
		"  - {name: kota, type: data, label: {id: Kota}}\n")
	p.write(p.modules, "contacts/models/log_kontak.rk", "name: log_kontak\nlabel: {id: Log kontak}\nappend_only: true\nnaming: LOG-{####}\nfields:\n"+
		"  - {name: catatan, type: data, label: {id: Catatan}}\n")
	p.write(p.modules, "catatan/module.rk", "name: catatan\nversion: 1.0.0\ntitle: {id: Catatan}\nrequires: {rangka: '>=0.5', contacts: ^1.0}\n")
	p.write(p.modules, "catatan/models/note.rk", "name: note\nlabel: {id: Catatan}\nnaming: NOTE-{####}\nfields:\n"+
		"  - {name: isi, type: data, label: {id: Isi}}\n")
	p.write(p.apps, "demo/app.rk", "name: demo\nversion: 1.0.0\ntitle: {id: Demo}\nrangka: '>=0.5'\nmodules: {contacts: ^1.0, catatan: ^1.0}\n")
	p.write(p.site, "config.rk", "locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\napps: [demo]\n")
	if _, err := p.migrate(); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *patchEnv) write(dir, rel, body string) {
	p.t.Helper()
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *patchEnv) patch(unit, name, since, steps string) {
	p.write(p.modules, unit+"/patches/"+name+".rk", patchHead+"name: "+name+"\nsince: "+since+"\nsteps:\n"+steps)
}

func (p *patchEnv) reg() *meta.Registry {
	p.t.Helper()
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: p.apps, SiteDir: p.site, ModulesDir: p.modules}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		p.t.Fatalf("metadata errors: %v", rep.All())
	}
	return reg
}

func (p *patchEnv) migrate() (*store.MigrateResult, error) {
	return store.MigrateWith(pg.WithOrg(p.ctx, ""), p.db, p.reg(), store.MigrateOpts{Source: "migrate"})
}

func (p *patchEnv) seed(org string) {
	p.t.Helper()
	if _, err := Seed(p.ctx, p.db, p.reg(), SeedOptions{Org: org, FixturesDir: p.t.TempDir(), Email: "pemilik@" + org + ".test", Password: "rangka-demo",
		RecordOptional: true, Now: fixedNow}); err != nil {
		p.t.Fatalf("seed %s: %v", org, err)
	}
}

func (p *patchEnv) create(org, model string, values map[string]any) string {
	p.t.Helper()
	res, err := engine.New(p.db, p.reg()).Create(pg.WithOrg(p.ctx, org), engine.Actor{Org: org, ID: "system", System: true}, model, values)
	if err != nil {
		p.t.Fatalf("create %s in %s: %v", model, org, err)
	}
	return res.Record["name"].(string)
}

func (p *patchEnv) field(org, model, name, field string) any {
	p.t.Helper()
	rec, err := engine.New(p.db, p.reg()).Get(pg.WithOrg(p.ctx, org), engine.Actor{Org: org, ID: "system", System: true}, model, name)
	if err != nil {
		p.t.Fatalf("get %s %s: %v", model, name, err)
	}
	return rec[field]
}

func (p *patchEnv) count(sql string, args ...any) int64 {
	p.t.Helper()
	r, err := p.db.Query(pg.WithOrg(p.ctx, ""), sql, args...)
	if err != nil {
		p.t.Fatal(err)
	}
	return r.Rows[0][0].(int64)
}

const fillPanggilan = "  - {find_all: contact, where: \"panggilan == ''\", as: rows}\n" +
	"  - for_each: rows\n    as: c\n    do:\n      - {update: c, set: {panggilan: \"c.nama.upperAscii()\"}}\n"

// A patch runs once per seeded org and is recorded; a second migrate skips it, even when its records changed back.
func TestDataPatchRunsOnceAndIsRecorded(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	p.seed("toko-b")
	a1 := p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	a2 := p.create("toko-a", "contact", map[string]any{"nama": "sari", "panggilan": "Sar"})
	b1 := p.create("toko-b", "contact", map[string]any{"nama": "joko"})
	p.patch("contacts", "isi_panggilan", "1.1.0", fillPanggilan)
	// pending: a dry run lists it once per org without running it, and a request-only kernel is not migrated
	dry, err := store.MigrateWith(pg.WithOrg(p.ctx, ""), p.db, p.reg(), store.MigrateOpts{DryRun: true})
	if err != nil || len(dry.Statements) != 0 || len(dry.Patches) != 2 || dry.Patches[0].Ran || dry.Patches[0].File != "modules/contacts/patches/isi_panggilan.rk" {
		t.Fatalf("dry run %+v (%v)", dry, err)
	}
	ro := &Server{DB: p.db, Cfg: Config{Logf: func(string, ...any) {}}}
	if err := ro.checkMigrated(p.ctx, p.reg()); err != nil || ro.migrated.ok {
		t.Fatalf("request-only with a pending patch: ok %v (%v)", ro.migrated.ok, err)
	}
	res, err := p.migrate()
	if err != nil {
		t.Fatal(err)
	}
	if err := ro.checkMigrated(p.ctx, p.reg()); err != nil || !ro.migrated.ok {
		t.Fatalf("request-only after the migrate: ok %v (%v)", ro.migrated.ok, err)
	}
	if len(res.Patches) != 2 || res.Patches[0].Org != "toko-a" || res.Patches[0].Updated != 1 || res.Patches[1].Org != "toko-b" || res.Patches[1].Updated != 1 || !res.Patches[0].Ran {
		t.Fatalf("patch runs %+v", res.Patches)
	}
	if got := p.field("toko-a", "contact", a1, "panggilan"); got != "BUDI" {
		t.Errorf("toko-a %s panggilan %v", a1, got)
	}
	if got := p.field("toko-a", "contact", a2, "panggilan"); got != "Sar" {
		t.Errorf("a record the patch did not select changed: %v", got)
	}
	if got := p.field("toko-b", "contact", b1, "panggilan"); got != "JOKO" {
		t.Errorf("toko-b %s panggilan %v", b1, got)
	}
	if n := p.count("select count(*) from rk_data_patches where unit = 'contacts' and patch = 'isi_panggilan' and updated = 1 and not baseline and since = '1.1.0' and hash <> ''"); n != 2 {
		t.Errorf("rk_data_patches rows %d, want 2", n)
	}
	if n := p.count("select count(*) from rk_audit where kind = 'patch.applied' and target = 'patch/contacts/isi_panggilan'"); n != 2 {
		t.Errorf("patch.applied audit rows %d", n)
	}
	if n := p.count("select count(*) from rk_record_versions where org_id = 'toko-a' and model = 'contact' and name = $1 and flow = 'patch:contacts/isi_panggilan'", a1); n != 1 {
		t.Errorf("history versions attributed to the patch: %d", n)
	}
	// the record goes back to empty: the patch does not run again, by its record
	if _, err := engine.New(p.db, p.reg()).Update(pg.WithOrg(p.ctx, "toko-a"), engine.Actor{Org: "toko-a", ID: "system", System: true}, "contact", a1, map[string]any{"panggilan": ""}); err != nil {
		t.Fatal(err)
	}
	res, err = p.migrate()
	if err != nil || len(res.Patches) != 0 {
		t.Fatalf("second migrate ran %+v (%v)", res.Patches, err)
	}
	if got := p.field("toko-a", "contact", a1, "panggilan"); got != "" {
		t.Errorf("the patch ran twice: %v", got)
	}
	// a dry run (and the request-only check) lists nothing pending now
	if res, err := store.MigrateWith(pg.WithOrg(p.ctx, ""), p.db, p.reg(), store.MigrateOpts{DryRun: true}); err != nil || len(res.Patches) != 0 {
		t.Fatalf("dry run patches %+v (%v)", res, err)
	}
}

// A failing patch rolls back the migration: the new column, an earlier patch's writes and an earlier org's, and
// nothing is recorded.
func TestDataPatchFailureRollsBack(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	p.seed("toko-b")
	a1 := p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	p.create("toko-b", "contact", map[string]any{"nama": "rusak"})
	migrations := p.count("select count(*) from rk_migrations")
	// the new version adds a column, a patch that works and a patch that empties a required field in toko-b only
	p.write(p.modules, "contacts/models/contact.rk", "name: contact\nlabel: {id: Kontak}\nnaming: KTK-{####}\nfields:\n"+
		"  - {name: nama, type: data, label: {id: Nama}, required: true}\n"+
		"  - {name: panggilan, type: data, label: {id: Panggilan}}\n"+
		"  - {name: kota, type: data, label: {id: Kota}}\n"+
		"  - {name: telepon, type: data, label: {id: Telepon}}\n")
	p.patch("contacts", "a_isi_panggilan", "1.1.0", fillPanggilan)
	p.patch("contacts", "b_kosongkan", "1.1.0", "  - {find_all: contact, where: \"nama == 'rusak'\", as: rows}\n"+
		"  - for_each: rows\n    as: c\n    do:\n      - {update: c, set: {nama: \"''\"}}\n")
	_, err := p.migrate()
	var pe *store.PatchError
	if !errors.As(err, &pe) || pe.Org != "toko-b" || pe.Unit != "contacts" || pe.Name != "b_kosongkan" {
		t.Fatalf("migrate: %v, want the toko-b b_kosongkan patch error", err)
	}
	if !strings.Contains(err.Error(), "data patch contacts/b_kosongkan in toko-b") {
		t.Errorf("the error names org, unit and patch: %v", err)
	}
	live, ierr := store.Introspect(pg.WithOrg(p.ctx, ""), p.db)
	if ierr != nil {
		t.Fatal(ierr)
	}
	if _, ok := live.Columns["r_contact"]["telepon"]; ok {
		t.Error("the schema step of the failed migration stayed")
	}
	if got := p.field("toko-a", "contact", a1, "panggilan"); got != "" {
		t.Errorf("toko-a's earlier patch write stayed: %v", got)
	}
	if n := p.count("select count(*) from rk_data_patches"); n != 0 {
		t.Errorf("%d patch rows recorded", n)
	}
	if n := p.count("select count(*) from rk_migrations"); n != migrations {
		t.Errorf("rk_migrations %d -> %d", migrations, n)
	}
	if n := p.count("select count(*) from rk_audit where kind = 'patch.applied'"); n != 0 {
		t.Errorf("%d patch audit rows", n)
	}
	// once fixed, the same migration goes through
	p.patch("contacts", "b_kosongkan", "1.1.0", "  - {find_all: contact, where: \"nama == 'rusak'\", as: rows}\n"+
		"  - for_each: rows\n    as: c\n    do:\n      - {update: c, set: {nama: \"'pulih'\"}}\n")
	res, err := p.migrate()
	if err != nil || len(res.Patches) != 4 {
		t.Fatalf("fixed migrate: %+v %v", res, err)
	}
}

// Units run after the units they require, then by since and name; an unseeded org waits and its seed records the
// patches as applied without running them.
func TestDataPatchOrderAndSeedBaseline(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	if _, err := store.PatchOrgs(p.ctx, p.db, nil); err != nil {
		t.Fatal(err)
	}
	// toko-c exists (config.rk orgs, a sync) but nobody is a member yet
	if _, err := p.db.Exec(pg.WithOrg(p.ctx, ""), "insert into rk_orgs (id, name) values ('toko-c', 'Toko C')"); err != nil {
		t.Fatal(err)
	}
	p.patch("catatan", "a_catatan", "1.0.0", "  - {create: note, set: {isi: \"'dari patch'\"}}\n")
	p.patch("contacts", "z_lama", "1.0.0", "  - {find_all: contact, as: rows}\n")
	p.patch("contacts", "b_baru", "1.1.0", "  - {find_all: contact, as: rows}\n")
	p.patch("contacts", "a_baru", "1.1.0", "  - {find_all: contact, as: rows}\n")
	res, err := p.migrate()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Patches {
		got = append(got, r.Org+":"+r.Unit+"/"+r.Name)
	}
	want := []string{"toko-a:contacts/z_lama", "toko-a:contacts/a_baru", "toko-a:contacts/b_baru", "toko-a:catatan/a_catatan"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("run order %v, want %v", got, want)
	}
	if n := p.count("select count(*) from rk_data_patches where org_id = 'toko-c'"); n != 0 {
		t.Fatalf("an unseeded org ran %d patches", n)
	}
	p.seed("toko-c")
	if n := p.count("select count(*) from rk_data_patches where org_id = 'toko-c' and baseline"); n != 4 {
		t.Fatalf("toko-c baseline rows %d, want 4", n)
	}
	if n, _ := store.Count(pg.WithOrg(p.ctx, "toko-c"), p.db, "toko-c", "note"); n != 0 {
		t.Fatalf("the baseline ran a patch: %d notes", n)
	}
	if res, err := p.migrate(); err != nil || len(res.Patches) != 0 {
		t.Fatalf("after the seed: %+v %v", res, err)
	}
	// a re-seed of a seeded org records nothing new
	p.patch("contacts", "c_lagi", "1.1.0", "  - {find_all: contact, as: rows}\n")
	p.seed("toko-a") // migrates first: c_lagi runs for toko-a and toko-c
	if n := p.count("select count(*) from rk_data_patches where patch = 'c_lagi' and not baseline"); n != 2 {
		t.Fatalf("c_lagi ran for %d orgs", n)
	}
}

// A patch never writes another unit's records or a ledger row (contract 0134 §3).
func TestDataPatchRefusals(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	p.create("toko-a", "contact", map[string]any{"nama": "budi"})
	p.patch("catatan", "ubah_kontak", "1.0.0", "  - {find_all: contact, as: rows}\n  - for_each: rows\n    as: c\n    do:\n      - {update: c, set: {kota: \"'Bandung'\"}}\n")
	var pm *engine.StatusError
	if _, err := p.migrate(); !errors.As(err, &pm) || pm.Code != "patch_model" {
		t.Fatalf("a patch of catatan updated a contact: %v", err)
	}
	os.Remove(filepath.Join(p.modules, "catatan/patches/ubah_kontak.rk"))
	p.patch("contacts", "tulis_log", "1.1.0", "  - {create: log_kontak, set: {catatan: \"'dari patch'\"}}\n")
	var se *engine.StatusError
	if _, err := p.migrate(); !errors.As(err, &se) || se.Code != "append_only" {
		t.Fatalf("a patch created an append_only row: %v", err)
	}
	if n, _ := store.Count(pg.WithOrg(p.ctx, "toko-a"), p.db, "toko-a", "log_kontak"); n != 0 {
		t.Fatalf("%d ledger rows", n)
	}
}

// In production the pre-migrate backup is written when only patches are pending; nothing pending, no backup.
func TestDataPatchProductionBackup(t *testing.T) {
	p := newPatchEnv(t)
	p.seed("toko-a")
	t.Setenv("RANGKA_ENV", "production")
	dir := t.TempDir()
	run := func() {
		t.Helper()
		before := PreMigrateBackup(p.db, backup.Options{SiteDir: p.site, AppsDir: p.apps, ModulesDir: p.modules, FilesDir: t.TempDir()}, dir)
		if _, err := store.MigrateWith(pg.WithOrg(p.ctx, ""), p.db, p.reg(), store.MigrateOpts{Source: "migrate", Before: before}); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("a migration with nothing to do backed up: %v", ents)
	}
	p.patch("contacts", "isi_panggilan", "1.1.0", fillPanggilan)
	run()
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || !strings.HasSuffix(ents[0].Name(), "-pre-migrate.tar.gz") {
		t.Fatalf("backups %v", ents)
	}
}
