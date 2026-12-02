package meta_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0004 §3, §7: units load from the package cache through rangka.lock, beside the directory units.

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

var pipelineFiles = map[string]string{
	"module.rk":      "name: pipeline\nversion: 1.0.0\ntitle: {id: Pipa, en: Pipeline}\nrequires: {rangka: '>=0.5'}\n",
	"models/lead.rk": "name: lead\nlabel: {id: Prospek}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n",
	"models/deal.rk": "name: deal\nlabel: {id: Peluang}\nfields:\n  - {name: lead, type: link, to: lead, label: {id: Prospek}}\n",
}

const baseConfig = "locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"

const pipelineConfig = baseConfig + "modules: {pipeline: ^1.0}\n"

type pkgSite struct {
	apps, modules, site string
	cache               *pkg.Cache
	lock                *pkg.Lock
	signer              *pkgtest.Signer
}

// newPkgSite lays out empty apps and modules directories, a site with config, and a cache holding pipeline 1.0.0.
// detached puts pipeline in the lock's detached set instead of its units.
func newPkgSite(t *testing.T, config string, detached bool) *pkgSite {
	t.Helper()
	root := t.TempDir()
	ps := &pkgSite{apps: filepath.Join(root, "apps"), modules: filepath.Join(root, "modules"), site: filepath.Join(root, "site")}
	for _, d := range []string{ps.apps, ps.modules} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFiles(t, ps.site, map[string]string{"config.rk": config})
	src := t.TempDir()
	writeFiles(t, src, pipelineFiles)
	s := pkgtest.Keys(t)
	ps.signer = s
	ps.cache = pkgtest.NewCache(t)
	name, u := s.Put(t, ps.cache, src)
	ps.lock = &pkg.Lock{Lock: 1}
	if detached {
		ps.lock.Detached = map[string]pkg.DetachedUnit{name: {LockUnit: u, DetachedAt: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC), Models: []string{"deal", "lead"}}}
	} else {
		ps.lock.Units = map[string]pkg.LockUnit{name: u}
	}
	return ps
}

func (ps *pkgSite) validate(t *testing.T) (*meta.Registry, *meta.Report) {
	t.Helper()
	units, err := pkg.Units(ps.lock, ps.cache, pkg.UnitsOpts{})
	if err != nil {
		t.Fatalf("units: %v", err)
	}
	return meta.ValidateOpts(meta.Options{AppsDir: ps.apps, ModulesDir: ps.modules, SiteDir: ps.site, Packages: units}, nil, schema.Embedded())
}

func errorsOf(rep *meta.Report) []meta.Item {
	var out []meta.Item
	for _, it := range rep.All() {
		if it.Level == "error" {
			out = append(out, it)
		}
	}
	return out
}

func findItem(rep *meta.Report, level, code string) *meta.Item {
	for _, it := range rep.All() {
		if it.Level == level && it.Code == code {
			return &it
		}
	}
	return nil
}

func TestLoadPackageUnit(t *testing.T) {
	ps := newPkgSite(t, pipelineConfig, false)
	reg, rep := ps.validate(t)
	if errs := errorsOf(rep); len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	if reg.Model("lead") == nil {
		t.Fatal("lead is not installed")
	}
	a := reg.App["pipeline"]
	if a == nil || a.Source != "index" || a.Kind != meta.KindModule || a.Version != "1.0.0" || a.Tree == "" || a.Key != "rk-test" || a.Detached {
		t.Fatalf("pipeline: %+v", a)
	}
	if !strings.HasSuffix(filepath.ToSlash(a.Dir), "/unit") || !strings.HasPrefix(a.Dir, ps.cache.Dir) {
		t.Errorf("dir %s is not the cache's unit folder", a.Dir)
	}
	if reg.Docs["modules/pipeline/models/lead.rk"] == nil || reg.Docs["modules/pipeline/module.rk"] == nil {
		t.Errorf("docs keys: %v", keysOf(reg.Docs))
	}
	if !reg.IsPackage("pipeline") || reg.IsPackage("site") {
		t.Error("IsPackage")
	}
}

func keysOf[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// An item on a package file is reported under the unit's prefix, the way a directory unit's file is.
func TestPackageItemPaths(t *testing.T) {
	ps := newPkgSite(t, pipelineConfig, false)
	src := t.TempDir()
	files := map[string]string{}
	for k, v := range pipelineFiles {
		files[k] = v
	}
	files["models/lead.rk"] = "name: lead\nlabel: {id: Prospek}\nfields:\n  - {name: title, type: nonsense, label: {id: Judul}}\n"
	writeFiles(t, src, files)
	s := pkgtest.Keys(t)
	name, u := s.Put(t, ps.cache, src)
	ps.lock.Units[name] = u
	_, rep := ps.validate(t)
	var got []string
	for _, it := range errorsOf(rep) {
		got = append(got, it.File)
	}
	if len(got) == 0 {
		t.Fatal("no error on the bad field")
	}
	for _, f := range got {
		if f != "../modules/pipeline/models/lead.rk" {
			t.Errorf("item file %q, want ../modules/pipeline/models/lead.rk", f)
		}
	}
}

func TestPackageShadowed(t *testing.T) {
	ps := newPkgSite(t, pipelineConfig, false)
	writeFiles(t, filepath.Join(ps.modules, "pipeline"), pipelineFiles)
	reg, rep := ps.validate(t)
	it := findItem(rep, "error", "package_shadowed")
	if it == nil {
		t.Fatalf("no package_shadowed: %v", rep.All())
	}
	if it.File != "../modules/pipeline/module.rk" {
		t.Errorf("package_shadowed on %q", it.File)
	}
	if a := reg.App["pipeline"]; a == nil || a.Source != "index" {
		t.Errorf("the package unit should win: %+v", a)
	}
	if n := len(errorsOf(rep)); n != 1 {
		t.Errorf("want only package_shadowed, got %v", errorsOf(rep))
	}
}

func TestDetachedNotInstalled(t *testing.T) {
	ps := newPkgSite(t, pipelineConfig, true) // naming it is an error (TestDetachedInConfigErrors), and it stays out
	reg, _ := ps.validate(t)
	if reg.IsInstalled("pipeline") || reg.Model("lead") != nil {
		t.Fatal("a detached unit is installed")
	}
	if a := reg.App["pipeline"]; a == nil || !a.Detached {
		t.Fatalf("pipeline: %+v", a)
	}
	if got := reg.DetachedModels(); got["lead"] != "pipeline" || got["deal"] != "pipeline" || len(got) != 2 {
		t.Errorf("DetachedModels: %v", got)
	}
	// with no config.apps, config.modules or plan every unit is installed, but never a detached one
	ps2 := newPkgSite(t, baseConfig, true)
	reg, rep := ps2.validate(t)
	if reg.IsInstalled("pipeline") {
		t.Error("the default install took a detached unit")
	}
	if errs := errorsOf(rep); len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
}

func TestDetachedOverlayWarns(t *testing.T) {
	ps := newPkgSite(t, baseConfig+"numbering: {lead: 'LEAD-{#####}'}\n", true)
	writeFiles(t, ps.site, map[string]string{
		"custom/lead.rk":   "model: lead\nfields:\n  - {name: x_sumber, type: data, label: {id: Sumber}}\n",
		"layouts/utama.rk": "name: utama\nhome: model:lead\n",
	})
	_, rep := ps.validate(t)
	if errs := errorsOf(rep); len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	want := map[string]bool{"../site/custom/lead.rk": false, "../site/config.rk": false, "../site/layouts/utama.rk": false}
	for _, it := range rep.All() {
		if it.Code == "detached_model" && it.Level == "warn" {
			if _, ok := want[it.File]; ok {
				want[it.File] = true
			}
		}
	}
	for f, ok := range want {
		if !ok {
			t.Errorf("no detached_model warning on %s: %v", f, rep.All())
		}
	}
}

func TestDetachedCompanyModelErrors(t *testing.T) {
	ps := newPkgSite(t, baseConfig, true)
	writeFiles(t, ps.site, map[string]string{
		"models/x_visit.rk": "name: x_visit\nlabel: {id: Kunjungan}\nfields:\n  - {name: lead, type: link, to: lead, label: {id: Prospek}}\n",
	})
	_, rep := ps.validate(t)
	it := findItem(rep, "error", "uses_uninstalled_model")
	if it == nil || it.File != "../site/models/x_visit.rk" {
		t.Fatalf("want uses_uninstalled_model on the company model: %v", rep.All())
	}
	if findItem(rep, "warn", "detached_model") != nil {
		t.Error("a company model is not dormant")
	}
}

// add stores another unit built from files in the site's cache, locked as an installed or a detached unit.
func (ps *pkgSite) add(t *testing.T, files map[string]string, detached bool) {
	t.Helper()
	src := t.TempDir()
	writeFiles(t, src, files)
	name, u := ps.signer.Put(t, ps.cache, src)
	if detached {
		if ps.lock.Detached == nil {
			ps.lock.Detached = map[string]pkg.DetachedUnit{}
		}
		ps.lock.Detached[name] = pkg.DetachedUnit{LockUnit: u, DetachedAt: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC), Models: []string{}}
		return
	}
	if ps.lock.Units == nil {
		ps.lock.Units = map[string]pkg.LockUnit{}
	}
	ps.lock.Units[name] = u
}

func itemsAt(rep *meta.Report, level, code, file, where string) []meta.Item {
	var out []meta.Item
	for _, it := range rep.All() {
		if it.Level == level && it.Code == code && it.File == file && it.Where == where {
			out = append(out, it)
		}
	}
	return out
}

const detachedNamed = `is detached (uninstalled, data kept); reinstall it before naming it`

// Naming a detached unit in config.modules, config.apps or a plan is an error, not a silent no-op (contract 0004 §7).
func TestDetachedInConfigErrors(t *testing.T) {
	cfg := baseConfig + "plan: dasar\napps: [kasir]\nmodules: {pipeline: ^1.0}\n"
	ps := newPkgSite(t, cfg, true)
	ps.add(t, map[string]string{"app.rk": "name: kasir\nversion: 1.0.0\ntitle: {id: Kasir}\nrequires: {rangka: '>=0.5'}\nmodules: {}\n"}, true)
	writeFiles(t, ps.site, map[string]string{
		"features.rk": "plans:\n  - name: dasar\n    label: {id: Dasar}\n    apps: [kasir]\n    modules: [pipeline]\n",
	})
	_, rep := ps.validate(t)
	for _, c := range []struct{ code, file, where string }{
		{"unknown_module", "../site/config.rk", "modules/pipeline"},
		{"unknown_app", "../site/config.rk", "apps/0"},
		{"unknown_app", "../site/features.rk", "plans/0/apps/0"},
		{"unknown_module", "../site/features.rk", "plans/0/modules/0"},
	} {
		got := itemsAt(rep, "error", c.code, c.file, c.where)
		if len(got) != 1 || !strings.Contains(got[0].Message, detachedNamed) {
			t.Errorf("%s %s %s: %v\nall: %v", c.code, c.file, c.where, got, rep.All())
		}
	}
}

// A unit that requires, or an app that brings, a detached module is an error at that key.
func TestRequiresDetachedErrors(t *testing.T) {
	ps := newPkgSite(t, baseConfig, true)
	writeFiles(t, filepath.Join(ps.modules, "visits"), map[string]string{
		"module.rk": "name: visits\nversion: 1.0.0\ntitle: {id: Kunjungan}\nrequires: {rangka: '>=0.5', pipeline: ^1.0}\n",
	})
	writeFiles(t, filepath.Join(ps.apps, "sales"), map[string]string{
		"app.rk": "name: sales\nversion: 1.0.0\ntitle: {id: Penjualan}\nmodules: {pipeline: ^1.0}\n",
	})
	_, rep := ps.validate(t)
	for _, c := range []struct{ file, where string }{
		{"../modules/visits/module.rk", "requires/pipeline"},
		{"sales/app.rk", "modules/pipeline"},
	} {
		got := itemsAt(rep, "error", "unknown_module", c.file, c.where)
		if len(got) != 1 || !strings.Contains(got[0].Message, detachedNamed) {
			t.Errorf("%s %s: %v\nall: %v", c.file, c.where, got, rep.All())
		}
	}
	// the detached unit's own files are not judged against itself
	for _, it := range errorsOf(rep) {
		if strings.Contains(it.File, "pipeline") {
			t.Errorf("error on the detached unit: %v", it)
		}
	}
}

// Every testdata site validates the same with Packages nil and with an empty, non-nil Packages.
func TestNoPackagesUnchanged(t *testing.T) {
	cases := []meta.Options{
		{AppsDir: "../../testdata/broken-apps"},
		{AppsDir: "../../testdata/broken-apps", SiteDir: "../../testdata/broken-site", ConnectorsDir: "../../testdata/broken-connectors"},
		{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/broken-company-connector/site", ConnectorsDir: "../../testdata/broken-company-connector/connectors"},
		{AppsDir: "../../testdata/broken-modules-apps/apps", SiteDir: "../../testdata/broken-modules-apps/site"},
		{AppsDir: "../../testdata/config-modules/apps", SiteDir: "../../testdata/config-modules/site"},
		{AppsDir: "../../testdata/broken-config-modules/apps", SiteDir: "../../testdata/broken-config-modules/site"},
		{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/broken-site-module"},
		{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/site-module"},
		{AppsDir: "../../testdata/catalogue-v0/apps", SiteDir: "../../testdata/catalogue-v0/sites/kopi-senja"},
	}
	for _, o := range cases {
		if _, err := os.Stat(o.AppsDir); err != nil {
			t.Fatalf("fixture: %v", err)
		}
		_, a := meta.ValidateOpts(o, nil, schema.Embedded())
		o.Packages = []meta.PackageUnit{}
		reg, b := meta.ValidateOpts(o, nil, schema.Embedded())
		if !reflect.DeepEqual(a.All(), b.All()) {
			t.Errorf("%s %s: items differ:\n%v\n%v", o.AppsDir, o.SiteDir, a.All(), b.All())
		}
		for _, u := range reg.Apps {
			if u.Kind != meta.KindSite && u.Source != "directory" {
				t.Errorf("%s: %s source %q", o.AppsDir, u.Name, u.Source)
			}
		}
		if len(reg.DetachedModels()) != 0 {
			t.Errorf("detached models without packages")
		}
	}
}
