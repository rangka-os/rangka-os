package packages_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §5: every package operation is one change set with source package, built by the Planner.

const baseCfg = "locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"

// unitFiles is the source of a test unit version:
//   - notes 1.0.0: model note;
//   - pipeline 1.0.0 (lead, deal), 1.1.0 (deal.source), 2.0.0 (deal.stage); every pipeline needs notes ^1.0;
//   - contacts 1.0.0 (contact), 1.1.0 (contact.phone);
//   - yanky 1.0.0, published yanked.
func unitFiles(name, version string) map[string]string {
	mod := func(requires string) string {
		return "name: " + name + "\nversion: " + version + "\ntitle: {id: " + strings.ToUpper(name[:1]) + name[1:] + "}\nrequires: {rangka: '>=0.4'" + requires + "}\n"
	}
	model := func(n string, fields ...string) string {
		s := "name: " + n + "\nlabel: {id: " + n + "}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n"
		for _, f := range fields {
			s += "  - {name: " + f + ", type: data, label: {id: " + f + "}}\n"
		}
		return s
	}
	switch name {
	case "notes":
		return map[string]string{"module.rk": mod(""), "models/note.rk": model("note")}
	case "pipeline":
		deal := model("deal")
		switch version {
		case "1.1.0":
			deal = model("deal", "source")
		case "2.0.0":
			deal = model("deal", "source", "stage")
		}
		return map[string]string{"module.rk": mod(", notes: '^1.0'"), "models/lead.rk": model("lead"), "models/deal.rk": deal}
	case "contacts":
		if version == "1.1.0" {
			return map[string]string{"module.rk": mod(""), "models/contact.rk": model("contact", "phone")}
		}
		return map[string]string{"module.rk": mod(""), "models/contact.rk": model("contact")}
	case "yanky":
		return map[string]string{"module.rk": mod(""), "models/yank_thing.rk": model("yank_thing")}
	}
	panic(name)
}

type env struct {
	t       *testing.T
	ctx     context.Context
	db      *pg.Pool
	site    string
	cache   *pkg.Cache
	cat     *pkgtest.Catalog
	units   map[string]pkg.LockUnit // name@version → lock entry
	svc     *changeset.Service
	planner *packages.Planner
	cur     atomic.Pointer[meta.Registry]
	apps    string
	modules string
}

var owner = changeset.Actor{ID: "pemilik@toko.id", Org: "o1", Roles: []string{"owner"}, Human: true, Kind: "user"}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newEnv publishes every test unit version in a catalogue, caches the ones the site locks, and lays out a site that
// locks units (name → version) and detached (name → version), with config.modules naming mods (name → range).
func newEnv(t *testing.T, units, detached, mods map[string]string) *env {
	t.Helper()
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	root := t.TempDir()
	e := &env{t: t, ctx: ctx, db: db, site: filepath.Join(root, "site"), apps: filepath.Join(root, "apps"),
		modules: filepath.Join(root, "modules"), units: map[string]pkg.LockUnit{}}
	os.MkdirAll(e.apps, 0o755)
	os.MkdirAll(e.modules, 0o755)
	s := pkgtest.Keys(t)
	e.cache = pkgtest.NewCache(t)
	e.cat = s.NewCatalog(t)
	for _, nv := range []string{"notes@1.0.0", "pipeline@1.0.0", "pipeline@1.1.0", "pipeline@2.0.0", "contacts@1.0.0", "contacts@1.1.0", "yanky@1.0.0"} {
		name, version, _ := strings.Cut(nv, "@")
		src := t.TempDir()
		for rel, body := range unitFiles(name, version) {
			write(t, filepath.Join(src, rel), body)
		}
		e.cat.Add(src, func(m *pkg.Manifest) {
			m.Changelog = map[string]string{"id": "Perubahan " + version, "en": "Changes " + version}
		})
	}
	e.cat.Yank("yanky", "1.0.0")
	e.cat.Publish()
	src := e.cat.Sources(e.cache)
	if _, err := src.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{}, Detached: map[string]pkg.DetachedUnit{}}
	for n, v := range units {
		l.Units[n] = e.ensure(n, v)
	}
	for n, v := range detached {
		models := map[string][]string{"pipeline": {"deal", "lead"}, "notes": {"note"}, "contacts": {"contact"}}[n]
		l.Detached[n] = pkg.DetachedUnit{LockUnit: e.ensure(n, v), DetachedAt: time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC), Models: models}
	}
	cfg := baseCfg
	if len(mods) > 0 {
		var parts []string
		for _, n := range sortedNames(mods) {
			parts = append(parts, n+": '"+mods[n]+"'")
		}
		cfg += "modules: {" + strings.Join(parts, ", ") + "}\n"
	}
	write(t, filepath.Join(e.site, "config.rk"), cfg)
	if len(l.Units)+len(l.Detached) > 0 {
		write(t, filepath.Join(e.site, pkg.LockFile), string(l.Bytes()))
	}
	e.svc = &changeset.Service{DB: db, AppsDir: e.apps, SiteDir: e.site, ModulesDir: e.modules, Schemas: schema.Embedded(),
		Reg: e.cur.Load, Reload: e.reload, KernelVersion: "0.5.0",
		Packages: func(site string) ([]meta.PackageUnit, error) {
			u, _, err := pkg.SitePackages(site, e.cache.Dir, nil, pkg.UnitsOpts{})
			return u, err
		}}
	if err := e.reload(ctx); err != nil {
		t.Fatal(err)
	}
	e.planner = &packages.Planner{Changes: e.svc, Sources: &pkg.Sources{Cache: e.cache, IndexURL: e.cat.URL(), Client: e.cat.Srv.Client()},
		Schemas: schema.Embedded(), SiteDir: e.site, Kernel: "0.5.0", Reg: e.cur.Load,
		Now: func() time.Time { return time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC) }}
	return e
}

func sortedNames(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (e *env) ensure(name, version string) pkg.LockUnit {
	e.t.Helper()
	if u, ok := e.units[name+"@"+version]; ok {
		return u
	}
	_, u, err := e.cat.Sources(e.cache).Ensure(e.ctx, name, version)
	if err != nil {
		e.t.Fatalf("ensure %s %s: %v", name, version, err)
	}
	e.units[name+"@"+version] = u
	return u
}

func (e *env) reload(ctx context.Context) error {
	units, _, err := pkg.SitePackages(e.site, e.cache.Dir, nil, pkg.UnitsOpts{})
	if err != nil {
		return err
	}
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: e.apps, SiteDir: e.site, ModulesDir: e.modules, Packages: units}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		return fmt.Errorf("metadata errors: %v", rep.All())
	}
	if _, err := store.MigrateWith(pg.WithOrg(ctx, ""), e.db, reg, store.MigrateOpts{Source: "test"}); err != nil {
		return err
	}
	e.cur.Store(reg)
	return nil
}

// lenientReload reloads after a test edited site files and fails on errors only.
func (e *env) lenientReload() {
	e.t.Helper()
	if err := e.reload(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) plan(r packages.Request) *changeset.ChangeSet {
	e.t.Helper()
	cs, err := e.planner.Plan(e.ctx, owner, r)
	if err != nil {
		e.t.Fatalf("plan %+v: %v", r, err)
	}
	return cs
}

// lockOf parses the lock a change set writes.
func lockOf(t *testing.T, cs *changeset.ChangeSet) (*pkg.Lock, changeset.Op) {
	t.Helper()
	for _, op := range cs.Ops {
		if op.Path == pkg.LockFile {
			l, err := pkg.ParseLock([]byte(op.Content), nil)
			if err != nil {
				t.Fatal(err)
			}
			return l, op
		}
	}
	t.Fatalf("no lock op in %+v", cs.Ops)
	return nil, changeset.Op{}
}

func configPatch(cs *changeset.ChangeSet) []map[string]any {
	for _, op := range cs.Ops {
		if op.Path == "config.rk" {
			return op.Patch
		}
	}
	return nil
}

func wantRefusal(t *testing.T, err error, status int, code string) {
	t.Helper()
	var ce *changeset.Error
	if !errors.As(err, &ce) || ce.Status != status || ce.Code != code {
		t.Fatalf("want %d %s, got %v (%#v)", status, code, err, ce)
	}
}

func (e *env) liveHash() string {
	b, err := os.ReadFile(filepath.Join(e.site, pkg.LockFile))
	if err != nil {
		e.t.Fatal(err)
	}
	return store.FileHash(string(b))
}

func TestPlanInstall(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, map[string]string{"contacts": "^1.0"})
	cs := e.plan(packages.Request{Install: []string{"pipeline"}})
	if cs.Source != "package" || cs.Status != "previewed" || cs.Risk != "high" || cs.Title != "Pasang Pipeline" {
		t.Fatalf("change set: source %s status %s risk %s title %q (%+v)", cs.Source, cs.Status, cs.Risk, cs.Title, cs.Validation)
	}
	if len(cs.Ops) != 2 {
		t.Fatalf("ops: %+v", cs.Ops)
	}
	l, op := lockOf(t, cs)
	if op.Op != "replace" || op.Base != e.liveHash() {
		t.Fatalf("lock op %s base %q, want replace with the live hash", op.Op, op.Base)
	}
	if l.Units["pipeline"].Version != "2.0.0" || l.Units["notes"].Version != "1.0.0" || l.Units["contacts"].Version != "1.0.0" {
		t.Fatalf("lock units: %+v", l.Units)
	}
	if l.Index.URL != e.cat.URL() || l.Index.Serial != 1 {
		t.Fatalf("lock index: %+v", l.Index)
	}
	p := configPatch(cs)
	if len(p) != 1 || p[0]["op"] != "add" || p[0]["path"] != "/modules/pipeline" || p[0]["value"] != "^2.0" {
		t.Fatalf("config patch: %+v", p)
	}
	if d := cs.Preview.Packages; d == nil || len(d.Units) != 2 || d.Units[1].Name != "pipeline" || d.Units[1].Change != "install" {
		t.Fatalf("packages diff: %+v", cs.Preview.Packages)
	}
	// installing it again before applying: the live site still lacks it, so it plans again; once applied it refuses
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Apply(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Install: []string{"pipeline"}})
	wantRefusal(t, err, 422, "bad_request")
}

// A site without a lock: the first install creates it.
func TestPlanInstallCreatesLock(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	cs := e.plan(packages.Request{Install: []string{"contacts"}})
	l, op := lockOf(t, cs)
	if op.Op != "create" || op.Base != "" || l.Units["contacts"].Version != "1.1.0" || cs.Status != "previewed" {
		t.Fatalf("op %s base %q units %+v status %s", op.Op, op.Base, l.Units, cs.Status)
	}
	p := configPatch(cs)
	if len(p) < 1 || p[len(p)-1]["path"] != "/modules" {
		t.Fatalf("config patch: %+v", p)
	}
}

func upgradeEnv(t *testing.T) *env {
	return newEnv(t, map[string]string{"contacts": "1.0.0", "pipeline": "1.0.0", "notes": "1.0.0"}, nil,
		map[string]string{"contacts": "^1.0", "pipeline": "^1.0"})
}

func TestPlanUpgradeAll(t *testing.T) {
	e := upgradeEnv(t)
	cs := e.plan(packages.Request{Upgrade: []string{}})
	l, _ := lockOf(t, cs)
	if l.Units["contacts"].Version != "1.1.0" || l.Units["pipeline"].Version != "1.1.0" || l.Units["notes"].Version != "1.0.0" {
		t.Fatalf("lock units: %+v", l.Units)
	}
	if len(cs.Ops) != 1 || configPatch(cs) != nil {
		t.Fatalf("an upgrade within range touched config.rk: %+v", cs.Ops)
	}
	if cs.Status != "previewed" || !strings.Contains(cs.Title, "Perbarui Pipeline 1.0.0 → 1.1.0") || !strings.Contains(cs.Title, "Perbarui Contacts 1.0.0 → 1.1.0") {
		t.Fatalf("status %s title %q", cs.Status, cs.Title)
	}
	// nothing newer within range after that: refused
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Apply(e.ctx, owner, cs.ID); err != nil {
		t.Fatal(err)
	}
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Upgrade: []string{}})
	wantRefusal(t, err, 422, "bad_request")
}

func TestPlanUpgradeTo(t *testing.T) {
	e := upgradeEnv(t)
	cs := e.plan(packages.Request{Upgrade: []string{"pipeline"}, To: "^2.0"})
	l, _ := lockOf(t, cs)
	if l.Units["pipeline"].Version != "2.0.0" || l.Units["contacts"].Version != "1.0.0" {
		t.Fatalf("lock units: %+v", l.Units)
	}
	p := configPatch(cs)
	if len(p) != 1 || p[0]["op"] != "replace" || p[0]["path"] != "/modules/pipeline" || p[0]["value"] != "^2.0" {
		t.Fatalf("config patch: %+v", p)
	}
	if cs.Status != "previewed" {
		t.Fatalf("status %s: %+v", cs.Status, cs.Validation)
	}
	// without to, the config range keeps pipeline on 1.x
	cs = e.plan(packages.Request{Upgrade: []string{"pipeline"}})
	if l, _ := lockOf(t, cs); l.Units["pipeline"].Version != "1.1.0" {
		t.Fatalf("upgrade within ^1.0 picked %s", l.Units["pipeline"].Version)
	}
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Upgrade: []string{"pipeline", "contacts"}, To: "^2.0"})
	wantRefusal(t, err, 422, "bad_request")
	_, err = e.planner.Plan(e.ctx, owner, packages.Request{Upgrade: []string{"pipeline"}, To: "~2.0"})
	wantRefusal(t, err, 422, "bad_request")
}

func TestPlanUninstall(t *testing.T) {
	e := upgradeEnv(t)
	cs := e.plan(packages.Request{Uninstall: []string{"pipeline"}})
	l, _ := lockOf(t, cs)
	if _, ok := l.Units["pipeline"]; ok || l.Units["contacts"].Version != "1.0.0" {
		t.Fatalf("units: %+v", l.Units)
	}
	if d := l.Detached["pipeline"]; d.Version != "1.0.0" || strings.Join(d.Models, ",") != "deal,lead" || !d.DetachedAt.Equal(time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("detached pipeline: %+v", d)
	}
	if d := l.Detached["notes"]; d.Version != "1.0.0" || strings.Join(d.Models, ",") != "note" {
		t.Fatalf("notes, needed only by pipeline, is not detached: %+v", l.Detached)
	}
	p := configPatch(cs)
	if len(p) != 1 || p[0]["op"] != "remove" || p[0]["path"] != "/modules/pipeline" {
		t.Fatalf("config patch: %+v", p)
	}
	if cs.Status != "previewed" || cs.Title != "Lepas Notes; Lepas Pipeline" {
		t.Fatalf("status %s title %q: %+v", cs.Status, cs.Title, cs.Validation)
	}
	if n := len(cs.Preview.Packages.Units); n != 2 || cs.Preview.Packages.Units[1].Change != "uninstall" {
		t.Fatalf("diff units: %+v", cs.Preview.Packages.Units)
	}
	// notes is only a dependency: it cannot be uninstalled on its own
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Uninstall: []string{"notes"}})
	wantRefusal(t, err, 422, "bad_request")
}

func TestPlanReinstall(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, map[string]string{"pipeline": "1.0.0", "notes": "1.0.0"},
		map[string]string{"contacts": "^1.0"})
	cs := e.plan(packages.Request{Install: []string{"pipeline"}})
	l, _ := lockOf(t, cs)
	if l.Units["pipeline"].Version != "1.0.0" || l.Units["notes"].Version != "1.0.0" || len(l.Detached) != 0 {
		t.Fatalf("lock: units %+v detached %+v", l.Units, l.Detached)
	}
	if cs.Status != "previewed" || cs.Title != "Pasang lagi Pipeline" {
		t.Fatalf("status %s title %q: %+v", cs.Status, cs.Title, cs.Validation)
	}
	var changes []string
	for _, u := range cs.Preview.Packages.Units {
		changes = append(changes, u.Name+":"+u.Change)
	}
	if strings.Join(changes, ",") != "notes:reattach,pipeline:reattach" {
		t.Fatalf("diff: %v", changes)
	}
	p := configPatch(cs)
	if len(p) != 1 || p[0]["path"] != "/modules/pipeline" || p[0]["value"] != "^1.0" {
		t.Fatalf("config patch: %+v", p)
	}
}

func TestPlanYanked(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, map[string]string{"contacts": "^1.0"})
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Install: []string{"yanky"}})
	wantRefusal(t, err, 422, pkg.CodeYanked)
}

func TestPlanRefusals(t *testing.T) {
	e := upgradeEnv(t)
	for _, r := range []packages.Request{
		{},
		{Install: []string{"contacts"}},
		{Uninstall: []string{"nope"}},
		{Upgrade: []string{"nope"}},
		{Install: []string{"yanky"}, Uninstall: []string{"yanky"}},
		{To: "^2.0"},
	} {
		_, err := e.planner.Plan(e.ctx, owner, r)
		var ce *changeset.Error
		if !errors.As(err, &ce) || ce.Status != 422 {
			t.Errorf("%+v: %v", r, err)
		}
	}
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Install: []string{"ghost"}})
	wantRefusal(t, err, 409, pkg.CodeMissing)
}

// Request-only (§11): a plan reads only the cache and the bundle; an uncached version is package_not_cached with no
// request, and refresh is package_fetch_unavailable (409).
func TestPlanRequestOnly(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, map[string]string{"contacts": "^1.0"})
	e.planner.RequestOnly = true
	before := e.cat.Requests()
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Upgrade: []string{"contacts"}})
	wantRefusal(t, err, 409, pkg.CodeNotCached)
	_, err = e.planner.Refresh(e.ctx)
	wantRefusal(t, err, 409, pkg.CodeFetch)
	if n := e.cat.Requests() - before; n != 0 {
		t.Fatalf("request-only made %d requests", n)
	}
	e.ensure("contacts", "1.1.0") // now cached
	before = e.cat.Requests()
	if cs := e.plan(packages.Request{Upgrade: []string{"contacts"}}); cs.Status != "previewed" {
		t.Fatalf("cached upgrade: %s", cs.Status)
	}
	if n := e.cat.Requests() - before; n != 0 {
		t.Fatalf("request-only made %d requests", n)
	}
}

func TestPlanPurge(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, map[string]string{"pipeline": "1.0.0", "notes": "1.0.0"},
		map[string]string{"contacts": "^1.0"})
	write(t, filepath.Join(e.site, "custom/lead.rk"), "model: lead\nlabels: {title: {id: Nama prospek}}\n")
	e.lenientReload()
	_, err := e.planner.Purge(e.ctx, owner, "pipeline", "pipelin")
	wantRefusal(t, err, 422, "bad_request")
	_, err = e.planner.Purge(e.ctx, owner, "contacts", "contacts")
	wantRefusal(t, err, 409, "purge_refused")
	cs, err := e.planner.Purge(e.ctx, owner, "pipeline", "pipeline")
	if err != nil {
		t.Fatal(err)
	}
	l, _ := lockOf(t, cs)
	if _, ok := l.Detached["pipeline"]; ok || l.Detached["notes"].Version != "1.0.0" {
		t.Fatalf("detached: %+v", l.Detached)
	}
	if len(cs.Ops) != 2 || cs.Ops[1].Op != "delete" || cs.Ops[1].Path != "custom/lead.rk" {
		t.Fatalf("ops: %+v", cs.Ops)
	}
	if cs.Status != "previewed" || cs.Title != "Hapus data Pipeline" || cs.Preview.Reversible {
		t.Fatalf("status %s title %q reversible %v", cs.Status, cs.Title, cs.Preview.Reversible)
	}
	// Console/REST apply stays refused: only the operator applies a purge
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Apply(e.ctx, owner, cs.ID)
	wantRefusal(t, err, 409, "purge_needs_operator")
}

func TestStatus(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0", "pipeline": "1.0.0", "notes": "1.0.0"}, nil,
		map[string]string{"contacts": "^1.0", "pipeline": "^1.0"})
	e.ensure("pipeline", "1.1.0")
	st, err := e.planner.Status(pg.WithOrg(e.ctx, "o1"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, u := range st.Installed {
		names = append(names, u.Name+"@"+u.Version+":"+u.Check)
	}
	if strings.Join(names, ",") != "contacts@1.0.0:ok,notes@1.0.0:ok,pipeline@1.0.0:ok" {
		t.Fatalf("installed: %v", names)
	}
	// installed_by is the registry's list (config, then the installed apps that bring the unit), always a list
	by := map[string][]string{}
	for _, u := range st.Installed {
		if u.InstalledBy == nil {
			t.Errorf("%s: installed_by is nil, want a list", u.Name)
		}
		by[u.Name] = u.InstalledBy
	}
	if !slices.Equal(by["contacts"], []string{"config"}) || !slices.Equal(by["pipeline"], []string{"config"}) || len(by["notes"]) != 0 {
		t.Fatalf("installed_by: %v", by)
	}
	if b, _ := json.Marshal(st.Installed[1]); !strings.Contains(string(b), `"installed_by":[]`) {
		t.Errorf("notes JSON: %s", b)
	}
	var ups []string
	for _, u := range st.Updates {
		ups = append(ups, fmt.Sprintf("%s %s→%s major=%v %s", u.Name, u.From, u.To, u.Major, u.Changelog["id"]))
	}
	want := "contacts 1.0.0→1.1.0 major=false ,pipeline 1.0.0→1.1.0 major=false Perubahan 1.1.0,pipeline 1.0.0→2.0.0 major=true "
	if strings.Join(ups, ",") != want {
		t.Fatalf("updates:\n%s\nwant\n%s", strings.Join(ups, ","), want)
	}
	if st.Index.URL != e.cat.URL() || st.Index.Serial != 1 || st.Index.RefreshedAt.IsZero() || st.Index.RequestOnly {
		t.Fatalf("index: %+v", st.Index)
	}
}

// ---------- fix round 1

// The config.rk patch is pinned to the config.rk it was planned against: a selection change made between plan and
// apply answers stale_base rather than being merged away.
func TestPlanConfigStaleBase(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, map[string]string{"contacts": "^1.0"})
	cs := e.plan(packages.Request{Install: []string{"pipeline"}})
	var cfgOp changeset.Op
	for _, op := range cs.Ops {
		if op.Path == "config.rk" {
			cfgOp = op
		}
	}
	b, _ := os.ReadFile(filepath.Join(e.site, "config.rk"))
	if cfgOp.Base != store.FileHash(string(b)) {
		t.Fatalf("config.rk op base %q", cfgOp.Base)
	}
	write(t, filepath.Join(e.site, "config.rk"), string(b)+"numbering: {contact: 'K-{#####}'}\n")
	_, err := e.svc.Approve(e.ctx, owner, cs.ID, "")
	if err == nil {
		_, err = e.svc.Apply(e.ctx, owner, cs.ID)
	}
	var ce *changeset.Error
	if !errors.As(err, &ce) || ce.Code != "stale_base" {
		t.Fatalf("want stale_base, got %v", err)
	}
}

func TestPlanMixedInstallUninstall(t *testing.T) {
	e := upgradeEnv(t)
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Install: []string{"yanky"}, Uninstall: []string{"pipeline"}})
	wantRefusal(t, err, 422, "bad_request")
}

func TestPlanNoConfig(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, nil)
	os.Remove(filepath.Join(e.site, "config.rk"))
	if err := e.reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Install: []string{"pipeline"}})
	wantRefusal(t, err, 422, "catalogue_no_config")
}

// A purge removes what would turn into errors once the unit is gone: overlays of its models, its app overlay and its
// numbering keys, so the change set is previewed and approvable. A layout entry that points at its models, or an
// overlay in a legacy extension (which a change set cannot delete), refuses the plan with the entries to clear.
func TestPlanPurgeReferences(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, map[string]string{"pipeline": "1.0.0", "notes": "1.0.0"},
		map[string]string{"contacts": "^1.0"})
	write(t, filepath.Join(e.site, "custom/lead.json"), `{"model": "lead", "labels": {"title": {"id": "Nama prospek"}}}`)
	write(t, filepath.Join(e.site, "custom/deal.rk"), "model: deal\nlabels: {title: {id: Nama peluang}}\n")
	write(t, filepath.Join(e.site, "custom/app.pipeline.rk"), "app: pipeline\nmenu_labels:\n  Pipeline: {id: Pipa kami}\n")
	b, _ := os.ReadFile(filepath.Join(e.site, "config.rk"))
	write(t, filepath.Join(e.site, "config.rk"), string(b)+"numbering: {lead: 'P-{#####}', contact: 'K-{#####}'}\n")
	write(t, filepath.Join(e.site, "layouts/utama.rk"), "name: utama\nlabel: {id: Utama}\nshell: top-nav\nnav:\n  top:\n    - {to: 'model:contact', label: {id: Kontak}}\n    - {to: 'model:deal', label: {id: Peluang}}\n  create: [contact, lead]\n")
	e.lenientReload()

	_, err := e.planner.Purge(e.ctx, owner, "pipeline", "pipeline")
	var ce *changeset.Error
	if !errors.As(err, &ce) || ce.Status != 422 || ce.Code != "purge_refused" ||
		!strings.Contains(ce.Msg, "layouts/utama.rk nav/top/1/to") || !strings.Contains(ce.Msg, "layouts/utama.rk nav/create/1") ||
		!strings.Contains(ce.Msg, "custom/lead.json") {
		t.Fatalf("references to clear first: %v", err)
	}
	if n, _ := e.svc.List(e.ctx, owner.Org, "", 50); len(n) != 0 {
		t.Fatalf("a refused purge proposed %d change set(s)", len(n))
	}
	write(t, filepath.Join(e.site, "layouts/utama.rk"), "name: utama\nlabel: {id: Utama}\nshell: top-nav\nnav:\n  top:\n    - {to: 'model:contact', label: {id: Kontak}}\n  create: [contact]\n")
	os.Remove(filepath.Join(e.site, "custom/lead.json"))
	write(t, filepath.Join(e.site, "custom/lead.rk"), "model: lead\nlabels: {title: {id: Nama prospek}}\n")
	e.lenientReload()

	cs, err := e.planner.Purge(e.ctx, owner, "pipeline", "pipeline")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, op := range cs.Ops {
		paths = append(paths, op.Op+" "+op.Path)
		if op.Path == "config.rk" && (len(op.Patch) != 1 || op.Patch[0]["path"] != "/numbering/lead" || op.Base == "") {
			t.Fatalf("config op: %+v", op)
		}
	}
	want := "replace rangka.lock,delete custom/app.pipeline.rk,delete custom/deal.rk,delete custom/lead.rk,patch config.rk"
	if strings.Join(paths, ",") != want {
		t.Fatalf("ops:\n%s\nwant\n%s", strings.Join(paths, ","), want)
	}
	if cs.Status != "previewed" {
		t.Fatalf("status %s: %+v", cs.Status, cs.Validation)
	}
	if _, err := e.svc.Approve(e.ctx, owner, cs.ID, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
}

// The service's cheap refusals come before any fetch: a read-only person's plan of an uncached version makes no
// request and leaves nothing in the cache.
func TestPlanRefusedBeforeFetch(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, map[string]string{"contacts": "^1.0"})
	e.svc.ReadOnly = func(string) string { return "Melewati batas orang di paket" }
	before := e.cat.Requests()
	_, err := e.planner.Plan(e.ctx, owner, packages.Request{Install: []string{"pipeline"}})
	wantRefusal(t, err, 403, "plan_read_only")
	_, err = e.planner.Purge(e.ctx, owner, "x", "x")
	wantRefusal(t, err, 403, "plan_read_only")
	if n := e.cat.Requests() - before; n != 0 {
		t.Fatalf("a refused plan made %d request(s)", n)
	}
}
