package changeset

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §5–§7: package operations are change sets on rangka.lock.

const pkgCfg = "locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"

func cfgWith(rng string) string { return pkgCfg + "modules: {pipeline: '" + rng + "'}\n" }

const stageSelect = "  - name: stage\n    type: select\n    label: {id: Tahap}\n    options:\n      - {value: baru, label: {id: Baru}}\n      - {value: menang, label: {id: Menang}}\n"

// pipelineFiles returns the source of a pipeline version used by these tests:
//   - 1.0.0: lead, deal (title, amount currency, value data, stage select), activity;
//   - 1.1.0: value becomes a select (no DDL) and deal gains source (a new column);
//   - 2.0.0: data steps rename amount to total and activity to task, and copy stage into the new stage_name; stage
//     becomes data.
func pipelineFiles(version string) map[string]string {
	mod := func(extra string) string {
		return "name: pipeline\nversion: " + version + "\ntitle: {id: Pipa, en: Pipeline}\nrequires: {rangka: '>=0.4'}\n" + extra
	}
	lead := "name: lead\nlabel: {id: Prospek}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n"
	activity := "name: activity\nlabel: {id: Kegiatan}\nfields:\n  - {name: subject, type: data, label: {id: Hal}}\n"
	head := "name: deal\nlabel: {id: Peluang}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n"
	valueSelect := "  - name: value\n    type: select\n    label: {id: Nilai}\n    options:\n      - {value: kecil, label: {id: Kecil}}\n      - {value: besar, label: {id: Besar}}\n"
	files := map[string]string{"module.rk": mod(""), "models/lead.rk": lead, "models/activity.rk": activity}
	switch version {
	case "1.0.0":
		files["models/deal.rk"] = head + "  - {name: amount, type: currency, label: {id: Jumlah}}\n  - {name: value, type: data, label: {id: Nilai}}\n" + stageSelect
	case "2.0.0":
		files["models/deal.rk"] = head + "  - {name: total, type: currency, label: {id: Jumlah}}\n" + valueSelect +
			"  - {name: source, type: data, label: {id: Sumber}}\n  - {name: stage, type: data, label: {id: Tahap}}\n" +
			"  - {name: stage_name, type: data, label: {id: Nama tahap}}\n"
		delete(files, "models/activity.rk")
		files["models/task.rk"] = strings.Replace(activity, "name: activity", "name: task", 1)
		files["data_steps.rk"] = "data_steps:\n" +
			"  - {id: deal-amount-total, since: 2.0.0, rename_field: {model: deal, from: amount, to: total}}\n" +
			"  - {id: activity-task, since: 2.0.0, rename_model: {from: activity, to: task}}\n" +
			"  - {id: deal-stage-name, since: 2.0.0, copy_field: {model: deal, from: stage, to: stage_name}}\n"
	default: // 1.1.0 and the variants below
		files["models/deal.rk"] = head + "  - {name: amount, type: currency, label: {id: Jumlah}}\n" + valueSelect +
			"  - {name: source, type: data, label: {id: Sumber}}\n" + stageSelect
	}
	switch version {
	case "1.2.0":
		files["module.rk"] = mod("hooks: [crm.unknown]\n")
	case "1.3.0":
		files["module.rk"] = strings.Replace(mod(""), "'>=0.4'", "'^9.0'", 1)
	}
	return files
}

type pkgEnv struct {
	t                   *testing.T
	ctx                 context.Context
	db                  *pg.Pool
	apps, modules, site string
	cache               *pkg.Cache
	signer              *pkgtest.Signer
	units               map[string]pkg.LockUnit // version → lock entry of pipeline
	svc                 *Service
	cur                 atomic.Pointer[meta.Registry]
	lenient             bool // the registry is kept even when it has errors (a site that already has some)
	backups             int
	backupErr           error
}

var owner = Actor{ID: "pemilik@toko.id", Org: "o1", Roles: []string{"owner"}, Human: true, Kind: "user"}

// newPkgEnv lays out a site that locks pipeline 1.0.0 (or, with dir, has it as a directory unit and no lock), a
// cache holding pipeline 1.0.0, 1.1.0 and 2.0.0, a test database migrated to it, and a Service over them.
func newPkgEnv(t *testing.T, dir bool, siteFiles map[string]string) *pkgEnv {
	t.Helper()
	return newPkgEnvAt(t, testdb.New(t), dir, siteFiles)
}

// ownerURL is a fresh database owned by, and connected as, a NOSUPERUSER NOBYPASSRLS role: row-level security binds
// every query, as on a hosted install (contract 0010 §4).
func ownerURL(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	admin, err := pg.NewPool(ctx, os.Getenv("RANGKA_TEST_DATABASE_URL"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	role := "rk_owner_" + strings.ToLower(store.RandomName(8))
	if _, err := admin.Exec(ctx, "create role "+role+" login nosuperuser nobypassrls"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Exec(context.Background(), "drop role if exists "+role) })
	u, err := url.Parse(testdb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "alter database "+pg.QuoteIdent(strings.TrimPrefix(u.Path, "/"))+" owner to "+role); err != nil {
		t.Fatal(err)
	}
	u.User = url.User(role)
	return u.String()
}

func newPkgEnvAt(t *testing.T, dbURL string, dir bool, siteFiles map[string]string) *pkgEnv {
	t.Helper()
	ctx := context.Background()
	db, err := pg.NewPool(ctx, dbURL, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	root := t.TempDir()
	e := &pkgEnv{t: t, ctx: ctx, db: db, apps: filepath.Join(root, "apps"), modules: filepath.Join(root, "modules"),
		site: filepath.Join(root, "site"), units: map[string]pkg.LockUnit{}}
	for _, d := range []string{e.apps, e.modules} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.signer = pkgtest.Keys(t)
	e.cache = pkgtest.NewCache(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		e.put(v)
	}
	files := map[string]string{"config.rk": cfgWith("^1.0")}
	if dir {
		for rel, body := range pipelineFiles("1.0.0") {
			writeTestFile(t, filepath.Join(e.modules, "pipeline", rel), body)
		}
	} else {
		files["rangka.lock"] = e.lock(map[string]string{"pipeline": "1.0.0"}, nil)
	}
	for k, v := range siteFiles {
		files[k] = v
	}
	for rel, body := range files {
		writeTestFile(t, filepath.Join(e.site, rel), body)
	}
	e.svc = &Service{DB: db, AppsDir: e.apps, SiteDir: e.site, ModulesDir: e.modules, Schemas: schema.Embedded(),
		Reg: e.cur.Load, Reload: e.reload, KernelVersion: "0.5.0",
		Packages: func(site string) ([]meta.PackageUnit, error) {
			units, _, err := pkg.SitePackages(site, e.cache.Dir, nil, pkg.UnitsOpts{})
			return units, err
		},
		Hooks: func(name string) bool { return name == "crm.mark_won" },
		Backup: func(context.Context) (string, error) {
			if e.backupErr != nil {
				return "", e.backupErr
			}
			e.backups++
			p := filepath.Join(root, fmt.Sprintf("backups/rangka-all-%d-purge.tar.gz", e.backups))
			writeTestFile(t, p, "archive")
			return p, nil
		}}
	if err := e.reload(ctx); err != nil {
		t.Fatal(err)
	}
	return e
}

func writeTestFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// put builds, signs and caches a pipeline version.
func (e *pkgEnv) put(version string) pkg.LockUnit {
	e.t.Helper()
	src := e.t.TempDir()
	for rel, body := range pipelineFiles(version) {
		writeTestFile(e.t, filepath.Join(src, rel), body)
	}
	_, u := e.signer.PutWith(e.t, e.cache, src, func(m *pkg.Manifest) {
		m.Changelog = map[string]string{"id": "Perubahan " + version, "en": "Changes " + version}
	})
	e.units[version] = u
	return u
}

// lock is the text of a lock with pipeline installed at units[name] and detached at detached[name].
func (e *pkgEnv) lock(units, detached map[string]string) string {
	l := &pkg.Lock{Lock: 1}
	for n, v := range units {
		if l.Units == nil {
			l.Units = map[string]pkg.LockUnit{}
		}
		l.Units[n] = e.units[v]
	}
	for n, v := range detached {
		if l.Detached == nil {
			l.Detached = map[string]pkg.DetachedUnit{}
		}
		l.Detached[n] = pkg.DetachedUnit{LockUnit: e.units[v], DetachedAt: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC), Models: []string{"activity", "deal", "lead"}}
	}
	if err := l.Validate(); err != nil {
		e.t.Fatal(err)
	}
	return string(l.Bytes())
}

// load validates the live dirs the way the server's LoadRegistry does.
func (e *pkgEnv) load() (*meta.Registry, *meta.Report, error) {
	units, err := e.svc.Packages(e.site)
	if err != nil {
		return nil, nil, err
	}
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: e.apps, SiteDir: e.site, ModulesDir: e.modules, Packages: units}, nil, schema.Embedded())
	return reg, rep, nil
}

func (e *pkgEnv) reload(ctx context.Context) error {
	reg, rep, err := e.load()
	if err != nil {
		return err
	}
	if rep.Errors() > 0 && !e.lenient {
		return fmt.Errorf("metadata errors: %v", rep.All())
	}
	if _, err := store.MigrateWith(pg.WithOrg(ctx, ""), e.db, reg, store.MigrateOpts{Source: "changeset"}); err != nil {
		return err
	}
	e.cur.Store(reg)
	return nil
}

func (e *pkgEnv) read(rel string) string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.site, rel))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func op(kind, path, content, base string) map[string]any {
	m := map[string]any{"op": kind, "path": path}
	if content != "" {
		m["content"] = content
	}
	if base != "" {
		m["base"] = base
	}
	return m
}

func (e *pkgEnv) lockOp(content string) map[string]any {
	return op("replace", "rangka.lock", content, store.FileHash(e.read("rangka.lock")))
}

func (e *pkgEnv) propose(title string, ops ...map[string]any) *ChangeSet {
	e.t.Helper()
	list := make([]any, len(ops))
	for i, o := range ops {
		list[i] = o
	}
	cs, err := e.svc.ProposeFrom(e.ctx, owner, map[string]any{"title": title, "ops": list}, "package")
	if err != nil {
		e.t.Fatalf("propose %s: %v", title, err)
	}
	return cs
}

// upgrade proposes moving pipeline to version, with config naming rng.
func (e *pkgEnv) upgrade(version, rng string) *ChangeSet {
	e.t.Helper()
	ops := []map[string]any{e.lockOp(e.lock(map[string]string{"pipeline": version}, nil))}
	if rng != "" {
		ops = append(ops, op("replace", "config.rk", cfgWith(rng), ""))
	}
	return e.propose("Perbarui pipeline ke "+version, ops...)
}

func (e *pkgEnv) preview(cs *ChangeSet) (*ChangeSet, error) {
	e.t.Helper()
	got, err := e.svc.Preview(e.ctx, owner, cs.ID)
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) && ce.Code == "invalid" {
			got, _ = e.svc.Get(e.ctx, owner.Org, cs.ID)
		}
	}
	return got, err
}

func (e *pkgEnv) mustPreview(cs *ChangeSet) *ChangeSet {
	e.t.Helper()
	got, err := e.preview(cs)
	if err != nil {
		e.t.Fatalf("preview: %v (%+v)", err, validationOf(got))
	}
	return got
}

func validationOf(cs *ChangeSet) any {
	if cs == nil {
		return nil
	}
	return cs.Validation
}

func (e *pkgEnv) approve(cs *ChangeSet) {
	e.t.Helper()
	e.mustPreview(cs)
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		e.t.Fatalf("approve: %v", err)
	}
}

func (e *pkgEnv) apply(cs *ChangeSet) {
	e.t.Helper()
	e.approve(cs)
	if _, err := e.svc.Apply(e.ctx, owner, cs.ID); err != nil {
		e.t.Fatalf("apply: %v", err)
	}
}

var operator = Actor{ID: "operator", Kind: "operator"}

// applyPurge approves a purge change set as the org owner and applies it as the operator (the CLI's path).
func (e *pkgEnv) applyPurge(cs *ChangeSet) {
	e.t.Helper()
	e.approve(cs)
	if _, err := e.svc.ApplyPurge(e.ctx, operator, cs.ID); err != nil {
		e.t.Fatalf("apply purge: %v", err)
	}
}

func wantCode(t *testing.T, err error, status int, code string) *Error {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != code || ce.Status != status {
		t.Fatalf("want %d %s, got %v (%#v)", status, code, err, ce)
	}
	return ce
}

func hasItem(items []meta.Item, file, where, code string) bool {
	for _, it := range items {
		if it.File == file && (where == "" || it.Where == where) && it.Code == code {
			return true
		}
	}
	return false
}

func (e *pkgEnv) tableExists(name string) bool {
	r, err := e.db.Query(e.ctx, "select count(*) from pg_tables where schemaname = current_schema() and tablename = $1", name)
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Rows[0][0].(int64) == 1
}

func (e *pkgEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// ---------- §5 risk and read-only package files

func TestLockIsLayer5High(t *testing.T) {
	if Layer("rangka.lock") != 5 {
		t.Fatalf("Layer(rangka.lock) = %d", Layer("rangka.lock"))
	}
	files := map[string]map[string]any{"rangka.lock": {"lock": 1, "units": map[string]any{}}}
	before := func(p string) (map[string]any, bool) { m, ok := files[p]; return m, ok }
	for _, kind := range []string{"replace", "create", "patch", "delete"} {
		a := AssessWith([]Op{{Op: kind, Path: "rangka.lock"}}, before, before, Env{})
		if a.Risk != "high" || len(a.Layers) != 1 || a.Layers[0] != 5 {
			t.Errorf("%s: %s %v %v", kind, a.Risk, a.Layers, a.Reasons)
		}
		if kind != "delete" && !strings.Contains(strings.Join(a.Reasons, "; "), "changes installed packages") {
			t.Errorf("%s: reasons %v", kind, a.Reasons)
		}
	}
}

func TestPackageReadOnly(t *testing.T) {
	patch := op("patch", "modules/pipeline/models/lead.rk", "", "")
	patch["patch"] = []any{map[string]any{"op": "replace", "path": "/label/id", "value": "Calon"}}
	body := map[string]any{"title": "Ubah lead", "ops": []any{patch}}

	e := newPkgEnv(t, false, nil)
	_, err := e.svc.Propose(e.ctx, owner, body)
	ce := wantCode(t, err, 422, "package_read_only")
	if !strings.Contains(ce.Msg, "Berkas paket hanya-baca; ubah model lewat custom/lead.rk") {
		t.Errorf("message: %s", ce.Msg)
	}

	d := newPkgEnv(t, true, nil)
	if _, err := d.svc.Propose(d.ctx, owner, body); err != nil {
		t.Fatalf("a directory unit's file is refused: %v", err)
	}
}

// ---------- §6 the upgrade plan

func TestPackagesConflictsOnlyNew(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	e.lenient = true
	writeTestFile(t, filepath.Join(e.site, "custom/lead.rk"), "model: lead\nlabels: {nope: {id: Tidak ada}}\n")
	writeTestFile(t, filepath.Join(e.site, "custom/deal.rk"), "model: deal\nlabels: {amount: {id: Nilai kontrak}}\n")
	if err := e.reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	cs, err := e.preview(e.upgrade("2.0.0", "^2.0"))
	wantCode(t, err, 409, "invalid")
	if cs.Status != "invalid" || cs.Preview == nil || cs.Preview.Packages == nil {
		t.Fatalf("status %s, preview %+v", cs.Status, cs.Preview)
	}
	c := cs.Preview.Packages.Conflicts
	if len(c) != 1 || c[0].File != "custom/deal.rk" || c[0].Where != "labels/amount" || c[0].Code != "unknown_field" {
		t.Fatalf("conflicts: %+v", c)
	}
	if c[0].Unit != "pipeline" || c[0].Change != "1.0.0→2.0.0" || !strings.Contains(c[0].Message, "pipeline 2.0.0") {
		t.Errorf("conflict: %+v", c[0])
	}
	if !hasItem(cs.Validation.Errors, "custom/deal.rk", "labels/amount", "unknown_field") {
		t.Errorf("errors: %+v", cs.Validation.Errors)
	}
}

func TestOverlayFieldChanged(t *testing.T) {
	e := newPkgEnv(t, false, map[string]string{"custom/deal.rk": "model: deal\nlabels: {value: {id: Nilai kontrak}}\n"})
	cs := e.mustPreview(e.upgrade("1.1.0", ""))
	if cs.Status != "previewed" {
		t.Fatalf("status %s", cs.Status)
	}
	if !hasItem(cs.Preview.Packages.Changed, "custom/deal.rk", "labels/value", "overlay_field_changed") {
		t.Fatalf("changed: %+v", cs.Preview.Packages.Changed)
	}
	for _, it := range cs.Preview.Packages.Changed {
		if it.Level != "warn" {
			t.Errorf("not a warning: %+v", it)
		}
	}
}

func TestPackagesDiffUnitsAndSteps(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	cs := e.mustPreview(e.upgrade("1.1.0", ""))
	d := cs.Preview.Packages
	if d == nil || len(d.Units) != 1 {
		t.Fatalf("packages: %+v", d)
	}
	u := d.Units[0]
	if u.Name != "pipeline" || u.Kind != "module" || u.From != "1.0.0" || u.To != "1.1.0" || u.Change != "upgrade" ||
		u.Source != "index" || u.Key != "rk-test" || u.Changelog["id"] != "Perubahan 1.1.0" {
		t.Fatalf("unit: %+v", u)
	}
	added := false
	for _, st := range d.Steps {
		if st.Destructive {
			t.Errorf("destructive step: %+v", st)
		}
		added = added || (strings.Contains(st.SQL, `"r_deal"`) && strings.Contains(st.SQL, `add column "source"`))
	}
	if !added {
		t.Errorf("no step adds deal.source: %+v", d.Steps)
	}
	if cs.Risk != "high" || len(d.Risks) == 0 {
		t.Errorf("risk %s, risks %v", cs.Risk, d.Risks)
	}
}

func TestDataStepsInPreview(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	cs := e.mustPreview(e.upgrade("2.0.0", "^2.0"))
	d := cs.Preview.Packages
	found := false
	for _, s := range d.DataSteps {
		found = found || (s.RenameField != nil && s.RenameField.Model == "deal" && s.RenameField.From == "amount" && s.RenameField.To == "total")
	}
	if !found {
		t.Fatalf("data steps: %+v", d.DataSteps)
	}
	renamed, addsTotal := false, false
	for _, st := range d.Steps {
		renamed = renamed || strings.Contains(st.SQL, `rename column "amount" to "total"`)
		addsTotal = addsTotal || strings.Contains(st.SQL, `add column "total"`)
	}
	if !renamed || addsTotal {
		t.Errorf("steps are not planned after the rename: %+v", d.Steps)
	}
}

func TestSiteKeyAndLockIsHighWithNotice(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	pub := base64.StdEncoding.EncodeToString(e.signer.Priv.Public().(ed25519.PublicKey))
	sys := "db: {driver: postgres, url: '${DATABASE_URL}'}\npackages:\n  keys:\n    - {id: toko-2026, pub: \"" + pub + "\"}\n"
	cs := e.propose("Kunci baru dan pembaruan", op("create", "system.rk", sys, ""), e.lockOp(e.lock(map[string]string{"pipeline": "1.1.0"}, nil)))
	cs = e.mustPreview(cs)
	if cs.Risk != "high" {
		t.Fatalf("risk %s", cs.Risk)
	}
	joined := strings.Join(cs.Preview.Packages.Risks, "; ") + strings.Join(cs.Preview.Notes, "; ")
	if !strings.Contains(joined, "kunci tepercaya baru") || !strings.Contains(joined, "toko-2026") {
		t.Fatalf("no notice of the new key: risks %v notes %v", cs.Preview.Packages.Risks, cs.Preview.Notes)
	}
}

// ---------- §5 apply re-checks

func TestApplyRechecksCache(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	before := e.read("rangka.lock")
	cs := e.upgrade("1.1.0", "")
	e.approve(cs)
	u := e.units["1.1.0"]
	dir := e.cache.UnitDir("pipeline", u.Version, u.Tree)
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.Apply(e.ctx, owner, cs.ID)
	wantCode(t, err, 409, "package_missing")
	if e.read("rangka.lock") != before {
		t.Fatal("the lock on disk changed")
	}
}

// forceApproved moves a change set to approved without its validation, so apply's own re-checks are what refuse it.
func (e *pkgEnv) forceApproved(cs *ChangeSet) {
	e.exec("update rk_changesets set status = 'approved' where id = $1", cs.ID)
}

func TestApplyHookUnavailable(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	e.put("1.2.0")
	cs := e.upgrade("1.2.0", "")
	got, err := e.svc.Validate(e.ctx, owner, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "invalid" || !hasItem(got.Validation.Errors, "rangka.lock", "", "hook_unavailable") {
		t.Fatalf("validate: %s %+v", got.Status, got.Validation.Errors)
	}
	e.forceApproved(cs)
	_, err = e.svc.Apply(e.ctx, owner, cs.ID)
	wantCode(t, err, 409, "hook_unavailable")
}

func TestApplyKernelTooOld(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	e.put("1.3.0")
	cs := e.upgrade("1.3.0", "")
	got, err := e.svc.Validate(e.ctx, owner, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "invalid" || !hasItem(got.Validation.Errors, "rangka.lock", "", "kernel_too_old") {
		t.Fatalf("validate: %s %+v", got.Status, got.Validation.Errors)
	}
	e.forceApproved(cs)
	_, err = e.svc.Apply(e.ctx, owner, cs.ID)
	wantCode(t, err, 409, "kernel_too_old")
}

func TestPackagePlansRaceStaleBase(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	first := e.upgrade("1.1.0", "")
	second := e.upgrade("2.0.0", "^2.0")
	e.approve(first)
	e.approve(second)
	if _, err := e.svc.Apply(e.ctx, owner, first.ID); err != nil {
		t.Fatal(err)
	}
	want := e.read("rangka.lock")
	_, err := e.svc.Apply(e.ctx, owner, second.ID)
	wantCode(t, err, 409, "stale_base")
	if e.read("rangka.lock") != want || !strings.Contains(want, "version: 1.1.0") {
		t.Fatalf("lock: %s", e.read("rangka.lock"))
	}
}

// A lock op proposed without a base is pinned to the lock it was proposed against.
func TestLockOpPinnedToBase(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	cs := e.propose("Tanpa base", op("replace", "rangka.lock", e.lock(map[string]string{"pipeline": "1.1.0"}, nil), ""))
	if cs.Ops[0].Base != store.FileHash(e.read("rangka.lock")) {
		t.Fatalf("base %q", cs.Ops[0].Base)
	}
}

// ---------- §5 revert

func TestRevertRestoresLock(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	lock0, cfg0 := e.read("rangka.lock"), e.read("config.rk")
	cs := e.upgrade("1.1.0", "^1.1")
	e.apply(cs)
	if v := e.cur.Load().App["pipeline"].Version; v != "1.1.0" {
		t.Fatalf("after apply: %s", v)
	}
	if _, err := e.svc.Revert(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	if e.read("rangka.lock") != lock0 || e.read("config.rk") != cfg0 {
		t.Fatal("lock or config not restored")
	}
	if v := e.cur.Load().App["pipeline"].Version; v != "1.0.0" {
		t.Fatalf("after revert: %s", v)
	}
}

func TestRevertReversesDataSteps(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	e.exec("insert into r_deal (org_id, name, title, amount) values ('o1', 'D-1', 'Toko Maju', 1500)")
	cs := e.upgrade("2.0.0", "^2.0")
	e.apply(cs)
	if _, err := e.svc.Revert(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	r, err := e.db.Query(e.ctx, "select amount::text from r_deal where name = 'D-1'")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Rows) != 1 || fmt.Sprint(r.Rows[0][0]) != "1500" {
		t.Fatalf("amount after revert: %v", r.Rows)
	}
	n, err := e.db.Query(e.ctx, "select count(*) from rk_package_steps where unit = 'pipeline' and step_id <> 'deal-stage-name'")
	if err != nil {
		t.Fatal(err)
	}
	if n.Rows[0][0].(int64) != 0 {
		t.Fatalf("the step is still recorded: %v", n.Rows)
	}
}

func TestRevertRefusedOnNewConflict(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	up := e.upgrade("1.1.0", "")
	e.apply(up)
	ov := e.propose("Label sumber", op("create", "custom/deal.rk", "model: deal\nlabels: {source: {id: Asal prospek}}\n", ""))
	e.apply(ov)
	_, err := e.svc.Revert(e.ctx, owner, up.ID)
	ce := wantCode(t, err, 422, "revert_conflicts")
	items, _ := ce.Detail.(map[string]any)["conflicts"].([]meta.Item)
	if !hasItem(items, "custom/deal.rk", "labels/source", "unknown_field") {
		t.Fatalf("detail: %+v", ce.Detail)
	}
	if !strings.Contains(e.read("rangka.lock"), "version: 1.1.0") {
		t.Fatal("the lock was restored anyway")
	}
}

// ---------- §7 uninstall

func (e *pkgEnv) uninstall() *ChangeSet {
	return e.propose("Lepas pipeline", e.lockOp(e.lock(nil, map[string]string{"pipeline": "1.0.0"})), op("replace", "config.rk", pkgCfg, ""))
}

func TestUninstallDetaches(t *testing.T) {
	e := newPkgEnv(t, false, map[string]string{"custom/lead.rk": "model: lead\nlabels: {title: {id: Nama prospek}}\n"})
	e.exec("insert into r_lead (org_id, name, title) values ('o1', 'L-1', 'a'), ('o1', 'L-2', 'b')")
	cs := e.mustPreview(e.uninstall())
	d := cs.Preview.Packages
	if len(d.Units) != 1 || d.Units[0].Change != "uninstall" || d.Units[0].From != "1.0.0" {
		t.Fatalf("units: %+v", d.Units)
	}
	if !hasItem(d.Dormant, "custom/lead.rk", "", "detached_model") {
		t.Fatalf("dormant: %+v", d.Dormant)
	}
	if d.Rows["lead"] != 2 {
		t.Fatalf("rows: %v", d.Rows)
	}
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Apply(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	if !e.tableExists("r_lead") || e.cur.Load().Model("lead") != nil || !e.cur.Load().App["pipeline"].Detached {
		t.Fatal("uninstall did not detach")
	}
}

func TestUninstallBlockedByCompanyModel(t *testing.T) {
	e := newPkgEnv(t, false, map[string]string{
		"models/x_visit.rk": "name: x_visit\nlabel: {id: Kunjungan}\nfields:\n  - {name: lead, type: link, to: lead, label: {id: Prospek}}\n"})
	cs, err := e.preview(e.uninstall())
	wantCode(t, err, 409, "invalid")
	if cs.Status != "invalid" || !hasItem(cs.Validation.Errors, "models/x_visit.rk", "", "uses_uninstalled_model") {
		t.Fatalf("status %s errors %+v", cs.Status, cs.Validation.Errors)
	}
	if !hasItem(cs.Preview.Packages.Conflicts, "models/x_visit.rk", "", "uses_uninstalled_model") {
		t.Fatalf("conflicts: %+v", cs.Preview.Packages.Conflicts)
	}
}

// ---------- §7 purge

// detachedEnv is a site whose pipeline was installed (its tables exist, lead has a row) and is now detached, with a
// dormant overlay and a soft-deleted twin of r_lead.
func detachedEnv(t *testing.T) *pkgEnv {
	return detach(t, newPkgEnv(t, false, nil))
}

func detach(t *testing.T, e *pkgEnv) *pkgEnv {
	e.exec("insert into r_lead (org_id, name, title) values ('o1', 'L-1', 'a')")
	e.exec("create table _del_20261101_r_lead (org_id text, name text)")
	e.exec("create table r_leader (org_id text, name text)")
	writeTestFile(t, filepath.Join(e.site, "rangka.lock"), e.lock(nil, map[string]string{"pipeline": "1.0.0"}))
	writeTestFile(t, filepath.Join(e.site, "config.rk"), pkgCfg)
	writeTestFile(t, filepath.Join(e.site, "custom/lead.rk"), "model: lead\nlabels: {title: {id: Nama prospek}}\n")
	if err := e.reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *pkgEnv) purgeCS() *ChangeSet {
	return e.propose("Hapus data pipeline", e.lockOp(e.lock(nil, nil)), op("delete", "custom/lead.rk", "", ""))
}

func (e *pkgEnv) tables() map[string]bool {
	r, err := e.db.Query(e.ctx, "select tablename::text from pg_tables where schemaname = current_schema()")
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]bool{}
	for _, row := range r.Rows {
		out[row[0].(string)] = true
	}
	return out
}

func TestPurgeDropsOnlyDetached(t *testing.T) {
	e := detachedEnv(t)
	e.exec("insert into rk_attachments (id, org_id, model, record, filename, content_type, size, sha256) values ('a1', 'o1', 'lead', 'L-1', 'x.txt', 'text/plain', 1, 'abc')")
	before := e.tables()
	cs := e.mustPreview(e.purgeCS())
	if cs.Preview.Reversible || cs.Risk != "high" {
		t.Fatalf("reversible %v risk %s", cs.Preview.Reversible, cs.Risk)
	}
	if u := cs.Preview.Packages.Units; len(u) != 1 || u[0].Change != "purge" || cs.Preview.Packages.Rows["lead"] != 1 {
		t.Fatalf("units %+v rows %v", u, cs.Preview.Packages.Rows)
	}
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ApplyPurge(e.ctx, operator, cs.ID); err != nil {
		t.Fatal(err)
	}
	after := e.tables()
	gone := []string{"r_lead", "r_deal", "r_activity", "_del_20261101_r_lead"}
	for _, tb := range gone {
		if after[tb] {
			t.Errorf("%s survived", tb)
		}
		delete(before, tb)
	}
	for tb := range before {
		if !after[tb] {
			t.Errorf("%s was dropped", tb)
		}
	}
	r, err := e.db.Query(e.ctx, "select count(*) from rk_audit where kind = 'package.purged' and target = 'pipeline'")
	if err != nil {
		t.Fatal(err)
	}
	if r.Rows[0][0].(int64) != 1 {
		t.Fatal("no package.purged audit row")
	}
	b, err := e.db.Query(e.ctx, "select data->>'backup' from rk_audit where kind = 'package.purged'")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(fmt.Sprint(b.Rows[0][0]), "rangka-all-1-purge.tar.gz") {
		t.Fatalf("audit backup: %v", b.Rows)
	}
	a, err := e.db.Query(e.ctx, "select count(*) from rk_attachments where model = 'lead'")
	if err != nil {
		t.Fatal(err)
	}
	if a.Rows[0][0].(int64) != 0 {
		t.Fatal("the purged model's attachment rows are left")
	}
	if _, err := os.Stat(filepath.Join(e.site, "custom/lead.rk")); !os.IsNotExist(err) {
		t.Fatal("the dormant overlay is still there")
	}
	if e.backups != 1 {
		t.Fatalf("%d backups", e.backups)
	}
}

func TestPurgeBackupFailsDropsNothing(t *testing.T) {
	e := detachedEnv(t)
	e.backupErr = errors.New("disk full")
	cs := e.purgeCS()
	e.approve(cs)
	if _, err := e.svc.ApplyPurge(e.ctx, operator, cs.ID); err == nil {
		t.Fatal("apply succeeded without a backup")
	}
	if !e.tableExists("r_lead") || !strings.Contains(e.read("rangka.lock"), "detached:") {
		t.Fatal("a failed backup dropped something")
	}
}

func TestPurgeRefusedWhenLinked(t *testing.T) {
	e := detachedEnv(t)
	cs := e.purgeCS()
	e.approve(cs)
	// an installed model that links to lead appears after the approval (the operator edited the site)
	writeTestFile(t, filepath.Join(e.site, "models/x_visit.rk"),
		"name: x_visit\nlabel: {id: Kunjungan}\nfields:\n  - {name: lead, type: link, to: lead, label: {id: Prospek}}\n")
	reg, _, err := e.load()
	if err != nil {
		t.Fatal(err)
	}
	e.cur.Store(reg)
	_, err = e.svc.ApplyPurge(e.ctx, operator, cs.ID)
	ce := wantCode(t, err, 409, "uses_uninstalled_model")
	if !strings.Contains(fmt.Sprint(ce.Detail), "x_visit.lead") {
		t.Errorf("detail: %+v", ce.Detail)
	}
	if !e.tableExists("r_lead") || e.backups != 0 {
		t.Fatal("a refused purge dropped or backed up")
	}
}

func TestPurgeIrreversible(t *testing.T) {
	e := detachedEnv(t)
	cs := e.purgeCS()
	e.applyPurge(cs)
	_, err := e.svc.Revert(e.ctx, owner, cs.ID)
	ce := wantCode(t, err, 409, "purge_irreversible")
	if !strings.Contains(ce.Msg, "rangka-all-1-purge.tar.gz") {
		t.Fatalf("message does not name the backup: %s", ce.Msg)
	}
}

// Owner decision, 2 Dec 2026: an org owner approves a purge; only an operator applies it, from the CLI.
func TestPurgeApplyNeedsOperator(t *testing.T) {
	e := detachedEnv(t)
	cs := e.purgeCS()
	got := e.mustPreview(cs)
	if len(got.ApprovableBy) != 1 || got.ApprovableBy[0] != "owner" {
		t.Fatalf("approvable by %v", got.ApprovableBy)
	}
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatalf("the org owner cannot approve: %v", err)
	}
	for _, ro := range []bool{false, true} {
		e.svc.RequestOnly = ro
		_, err := e.svc.Apply(e.ctx, owner, cs.ID)
		wantCode(t, err, 409, "purge_needs_operator")
	}
	_, err := e.svc.ApplyPurge(e.ctx, owner, cs.ID)
	wantCode(t, err, 409, "purge_needs_operator")
	if !e.tableExists("r_lead") || e.backups != 0 {
		t.Fatal("a refused purge touched something")
	}
	// the operator applies it, and an ordinary change set is not the operator's to apply
	if _, err := e.svc.ApplyPurge(e.ctx, operator, cs.ID); err != nil {
		t.Fatal(err)
	}
	if e.tableExists("r_lead") {
		t.Fatal("not purged")
	}
	ov := e.propose("Label", op("create", "custom/x.rk", "model: x\n", ""))
	_, err = e.svc.ApplyPurge(e.ctx, operator, ov.ID)
	wantCode(t, err, 409, "bad_status")
}

// Review fix 1: the purge deletes kernel rows of every org, whatever org the caller's context carries, on a role that
// row-level security binds.
func TestPurgeAllOrgsUnderRLS(t *testing.T) {
	e := detach(t, newPkgEnvAt(t, ownerURL(t), false, nil))
	for _, org := range []string{"o1", "o2"} {
		e.exec(`insert into rk_portal_links (id, org_id, page, model, record, token_hash, expires_at, created_by)
			values ($1, $2, 'p', 'lead', 'L-1', $3, now() + interval '1 day', 'x')`, "pl_"+org, org, []byte(org))
	}
	cs := e.purgeCS()
	e.approve(cs)
	if _, err := e.svc.ApplyPurge(pg.WithOrg(e.ctx, "o1"), operator, cs.ID); err != nil {
		t.Fatal(err)
	}
	r, err := e.db.Query(e.ctx, "select count(*) from rk_portal_links where model = 'lead'")
	if err != nil {
		t.Fatal(err)
	}
	if n := r.Rows[0][0].(int64); n != 0 {
		t.Fatalf("%d portal link rows of lead are left", n)
	}
}

// Review fix 1: a revert's rename_model reverse moves the kernel rows of every org back.
func TestRevertAllOrgsUnderRLS(t *testing.T) {
	e := newPkgEnvAt(t, ownerURL(t), false, nil)
	for _, org := range []string{"o1", "o2"} { // rk_portal_links is the model-keyed kernel table row-level security binds
		e.exec(`insert into rk_portal_links (id, org_id, page, model, record, token_hash, expires_at, created_by)
			values ($1, $2, 'p', 'activity', 'A-1', $3, now() + interval '1 day', 'x')`, "pl_"+org, org, []byte(org))
	}
	cs := e.upgrade("2.0.0", "^2.0")
	e.apply(cs)
	if n := e.scalar("select count(*) from rk_portal_links where model = 'task'").(int64); n != 2 {
		t.Fatalf("%d of 2 portal link rows moved to task on upgrade", n)
	}
	if _, err := e.svc.Revert(pg.WithOrg(e.ctx, "o1"), owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.scalar("select count(*) from rk_portal_links where model = 'activity'").(int64); n != 2 {
		t.Fatalf("%d of 2 portal link rows moved back to activity", n)
	}
}

// Review fix 2: a revert keeps copy_field steps (their target column and values stay) and the upgrade can run again.
func TestRevertKeepsCopies(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	e.exec("insert into r_deal (org_id, name, title, stage) values ('o1', 'D-1', 'Toko Maju', 'menang')")
	cs := e.upgrade("2.0.0", "^2.0")
	e.apply(cs)
	if _, err := e.svc.Revert(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	if v := e.scalar("select stage_name from r_deal where name = 'D-1'"); fmt.Sprint(v) != "menang" {
		t.Fatalf("stage_name after revert: %v", v)
	}
	if v := e.scalar("select string_agg(step_id, ',') from rk_package_steps"); fmt.Sprint(v) != "deal-stage-name" {
		t.Fatalf("recorded steps after revert: %v", v)
	}
	again := e.upgrade("2.0.0", "^2.0")
	e.apply(again)
	if v := e.cur.Load().App["pipeline"].Version; v != "2.0.0" {
		t.Fatalf("re-upgrade: %s", v)
	}
}

// Review fix 3: an apply whose reload fails after the migration ran puts the data steps back with the files.
func TestFailedApplyUndoesDataSteps(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	lock0 := e.read("rangka.lock")
	fail := true
	e.svc.Reload = func(ctx context.Context) error {
		err := e.reload(ctx)
		if err == nil && fail {
			fail = false
			return errors.New("seeding failed")
		}
		return err
	}
	cs := e.upgrade("2.0.0", "^2.0")
	e.approve(cs)
	_, err := e.svc.Apply(e.ctx, owner, cs.ID)
	wantCode(t, err, 500, "apply_failed")
	if e.read("rangka.lock") != lock0 {
		t.Fatal("lock not restored")
	}
	if !e.columnExists("r_deal", "amount") || e.columnExists("r_deal", "total") || !e.tableExists("r_activity") {
		t.Fatal("the renames were not undone")
	}
	if v := e.scalar("select count(*) from rk_package_steps where step_id <> 'deal-stage-name'"); v.(int64) != 0 {
		t.Fatalf("%v rename rows left", v)
	}
}

// A failed apply whose data steps cannot be put back says so in the change set's note, instead of dropping the error.
func TestFailedApplyUndoFailureInNote(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	fail := true
	e.svc.Reload = func(ctx context.Context) error {
		err := e.reload(ctx)
		if err == nil && fail {
			fail = false
			// a column named like the rename's source makes the reverse rename (total back to amount) fail
			e.exec("alter table r_deal add column amount numeric")
			return errors.New("seeding failed")
		}
		return err
	}
	cs := e.upgrade("2.0.0", "^2.0")
	e.approve(cs)
	_, err := e.svc.Apply(e.ctx, owner, cs.ID)
	ce := wantCode(t, err, 500, "apply_failed")
	if !strings.Contains(ce.Msg, "undoing the data steps failed") || !strings.Contains(ce.Msg, "Langkah data pipeline tidak bisa dibalik") {
		t.Fatalf("message: %s", ce.Msg)
	}
	got, gerr := e.svc.Get(e.ctx, "o1", cs.ID)
	if gerr != nil {
		t.Fatal(gerr)
	}
	last := got.History[len(got.History)-1]
	if got.Status != "failed" || !strings.Contains(last.Note, "undoing the data steps failed") {
		t.Fatalf("status %s, last note %q", got.Status, last.Note)
	}
}

// Review fix 3: a revert whose file write fails restores the files and reloads, which runs the undone steps again.
func TestRevertWriteFailsRestores(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	cs := e.upgrade("2.0.0", "^2.0")
	e.apply(cs)
	if err := os.Chmod(e.site, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.site, 0o755) })
	_, err := e.svc.Revert(e.ctx, owner, cs.ID)
	wantCode(t, err, 500, "revert_failed")
	os.Chmod(e.site, 0o755)
	if !strings.Contains(e.read("rangka.lock"), "version: 2.0.0") {
		t.Fatal("the lock changed")
	}
	if !e.columnExists("r_deal", "total") || !e.tableExists("r_task") {
		t.Fatal("the database does not match the 2.0.0 files again")
	}
}

// Review fix 4: the assistant cannot propose a raw lock op.
func TestAssistantLockForbidden(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	ai := owner
	ai.Assistant, ai.Kind = true, "ai"
	_, err := e.svc.Propose(e.ctx, ai, map[string]any{"title": "Perbarui pipeline", "ops": []any{e.lockOp(e.lock(map[string]string{"pipeline": "1.1.0"}, nil))}})
	wantCode(t, err, 403, "ai_forbidden_path")
}

// Review minor 5: the kernel-dependent checks judge only change sets that touch the lock.
func TestKernelChecksOnlyForLockChanges(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	e.svc.KernelVersion = "0.3.0" // the locked pipeline wants >=0.4
	ov := e.propose("Label", op("create", "custom/deal.rk", "model: deal\nlabels: {title: {id: Judul peluang}}\n", ""))
	got, err := e.svc.Validate(e.ctx, owner, ov.ID)
	if err != nil || got.Status != "validated" {
		t.Fatalf("an overlay change is blocked: %v %+v", err, got.Validation)
	}
	up, err := e.svc.Validate(e.ctx, owner, e.upgrade("1.1.0", "").ID)
	if err != nil || !hasItem(up.Validation.Errors, "rangka.lock", "", "kernel_too_old") {
		t.Fatalf("upgrade: %v %+v", err, up.Validation)
	}
}

// Review minor 9: a raw lock op may not drop an installed unit without detaching it.
func TestLockDropsInstalledUnitRefused(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	cs := e.propose("Hapus paket", e.lockOp(e.lock(nil, nil)), op("replace", "config.rk", pkgCfg, ""))
	got, err := e.svc.Validate(e.ctx, owner, cs.ID)
	if err != nil || got.Status != "invalid" || !hasItem(got.Validation.Errors, "rangka.lock", "units/pipeline", "bad_lock") {
		t.Fatalf("%v %+v", err, got.Validation)
	}
}

func (e *pkgEnv) scalar(sql string) any {
	e.t.Helper()
	r, err := e.db.Query(e.ctx, sql)
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Rows[0][0]
}

func (e *pkgEnv) columnExists(table, col string) bool {
	return e.scalar(fmt.Sprintf(`select count(*) from information_schema.columns where table_schema = current_schema()
		and table_name = '%s' and column_name = '%s'`, table, col)).(int64) == 1
}

// Review minor 6: an error the live site has once excuses one occurrence, not two.
func TestConflictsCount(t *testing.T) {
	it := meta.Item{Level: "error", File: "custom/deal.rk", Where: "labels/amount", Code: "unknown_field"}
	if got := conflicts([]meta.Item{it}, []meta.Item{it, it}, nil, nil); len(got) != 1 {
		t.Fatalf("conflicts: %+v", got)
	}
	if got := conflicts([]meta.Item{it}, []meta.Item{it}, nil, nil); len(got) != 0 {
		t.Fatalf("conflicts: %+v", got)
	}
}

// ---------- pure helpers

func TestPurgedUnits(t *testing.T) {
	e := &pkgEnv{t: t, units: map[string]pkg.LockUnit{"1.0.0": {Kind: "module", Version: "1.0.0", Tree: "sha256:" + strings.Repeat("a", 64),
		Manifest: "sha256:" + strings.Repeat("b", 64), Source: "index", Key: "rk-test"}}}
	det := e.lock(nil, map[string]string{"pipeline": "1.0.0"})
	if got := purgedUnits([]byte(det), []byte(e.lock(nil, nil))); len(got) != 1 || got[0] != "pipeline" {
		t.Fatalf("purge: %v", got)
	}
	if got := purgedUnits([]byte(det), []byte(e.lock(map[string]string{"pipeline": "1.0.0"}, nil))); len(got) != 0 {
		t.Fatalf("reattach is no purge: %v", got)
	}
	if got := purgedUnits(nil, []byte(det)); len(got) != 0 {
		t.Fatalf("no lock before: %v", got)
	}
}

// Discard removes a change set only while it is proposed (the package planner's clean-up after a broken preview).
func TestDiscardOnlyProposed(t *testing.T) {
	e := newPkgEnv(t, false, nil)
	cs := e.upgrade("1.1.0", "")
	kept := e.mustPreview(e.upgrade("1.1.0", ""))
	if err := e.svc.Discard(e.ctx, owner, kept.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Discard(e.ctx, Actor{ID: "x", Org: "o2"}, cs.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(e.ctx, owner.Org, cs.ID); err != nil {
		t.Fatalf("another org discarded it: %v", err)
	}
	if err := e.svc.Discard(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Get(e.ctx, owner.Org, cs.ID); err == nil {
		t.Fatal("a proposed change set survived Discard")
	}
	if _, err := e.svc.Get(e.ctx, owner.Org, kept.ID); err != nil {
		t.Fatalf("a previewed change set was discarded: %v", err)
	}
}

// Contract 0126 §6: an override (and a check, contract 0111) on a field the upgrade changes still applies and is
// reported as overlay_field_changed, naming what changed; a field the upgrade leaves alone is not reported.
func TestOverlayOverridesFieldChanged(t *testing.T) {
	e := newPkgEnv(t, false, map[string]string{"custom/deal.rk": "model: deal\noverrides: {value: {required: true, help: {id: Wajib}}}\nchecks: {title: {max_length: 80}}\n"})
	cs := e.mustPreview(e.upgrade("1.1.0", ""))
	if cs.Status != "previewed" {
		t.Fatalf("status %s: %+v", cs.Status, cs.Preview.Packages.Conflicts)
	}
	var found *meta.Item
	for i, it := range cs.Preview.Packages.Changed {
		if it.File == "custom/deal.rk" && it.Where == "overrides/value" && it.Code == "overlay_field_changed" {
			found = &cs.Preview.Packages.Changed[i]
		}
		if it.Where == "checks/title" {
			t.Errorf("an unchanged field is reported: %+v", it)
		}
	}
	if found == nil || found.Level != "warn" || !strings.Contains(found.Message, "(type, options)") {
		t.Fatalf("changed: %+v", cs.Preview.Packages.Changed)
	}
}
