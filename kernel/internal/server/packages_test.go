package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §3, §4: the kernel loads locked units from the package cache and refuses to start on a tampered one.

func writeTree(t *testing.T, dir string, files map[string]string) {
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

// pipaUnit writes a small module "pipa" with one model and returns its source directory.
func pipaUnit(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	writeTree(t, src, map[string]string{
		"module.rk":            "name: pipa\nversion: 1.0.0\ntitle: {id: Pipa, en: Pipe}\nrequires: {rangka: '>=0.5'}\n",
		"models/pipa_tahap.rk": "name: pipa_tahap\nlabel: {id: Tahap}\nfields:\n  - {name: judul, type: data, label: {id: Judul}}\n",
	})
	return src
}

// writeLock writes l as <site>/rangka.lock.
func writeLock(t *testing.T, site string, l *pkg.Lock) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(site, pkg.LockFile), l.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyCatalogue copies the v0 catalogue apps and site into dir.
func copyCatalogue(t *testing.T, dir string) (apps, site string) {
	t.Helper()
	for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites")} {
		if err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).Run(); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
}

func TestLoadRegistryPackages(t *testing.T) {
	s := pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := s.Put(t, c, pipaUnit(t))
	apps, site := copyCatalogue(t, t.TempDir())
	writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
	cfg := Config{AppsDir: apps, SiteDir: site, Schemas: schema.Embedded(), PackagesDir: c.Dir}
	reg, err := LoadRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a := reg.App["pipa"]; a == nil || a.Source != "index" {
		t.Fatalf("pipa: %+v", a)
	}
}

// TestUnitsTampered (server half): a changed cached file refuses the start with package_tampered.
func TestLoadRegistryPackageTampered(t *testing.T) {
	s := pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := s.Put(t, c, pipaUnit(t))
	apps, site := copyCatalogue(t, t.TempDir())
	writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
	fn := filepath.Join(c.UnitDir(name, u.Version, u.Tree), "unit", "models", "pipa_tahap.rk")
	os.Chmod(filepath.Dir(fn), 0o755)
	os.Chmod(fn, 0o644)
	if err := os.WriteFile(fn, []byte("name: pipa_tahap\nfields: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadRegistry(Config{AppsDir: apps, SiteDir: site, Schemas: schema.Embedded(), PackagesDir: c.Dir})
	if err == nil || !strings.Contains(err.Error(), "package_tampered") {
		t.Fatalf("want package_tampered, got %v", err)
	}
}

func TestLoadRegistryUnsignedGate(t *testing.T) {
	pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := pkgtest.PutUnsigned(t, c, pipaUnit(t))
	apps, site := copyCatalogue(t, t.TempDir())
	writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
	base := Config{AppsDir: apps, SiteDir: site, Schemas: schema.Embedded(), PackagesDir: c.Dir}
	for _, tc := range []struct {
		allow       bool
		target      string
		requestOnly bool
		ok          bool
	}{
		{false, "dev", false, false},
		{true, "docker", false, false},
		{true, "desktop", true, false},
		{true, "desktop", false, true},
		{true, "dev", false, true},
	} {
		cfg := base
		cfg.AllowUnsignedPackages, cfg.DeployTarget, cfg.RequestOnly = tc.allow, tc.target, tc.requestOnly
		_, err := LoadRegistry(cfg)
		if tc.ok && err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "package_unsigned")) {
			t.Errorf("%+v: want package_unsigned, got %v", tc, err)
		}
	}
}

func TestCatalogueSource(t *testing.T) {
	s := pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := s.Put(t, c, pipaUnit(t))
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		apps, site := copyCatalogue(t, dir)
		writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
		return apps, site
	}, func(cfg *Config) { cfg.PackagesDir = c.Dir })
	e.login()
	cat := e.must(200, "GET", "/api/v1/catalogue", nil).JSON
	if p := catalogueEntry(t, cat["modules"], "pipa"); p["source"] != "index" {
		t.Errorf("pipa: %v", p)
	}
	if crm := catalogueEntry(t, cat["apps"], "crm"); crm["source"] != "directory" {
		t.Errorf("crm: %v", crm)
	}
}

func TestStatusUnsignedPackages(t *testing.T) {
	pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := pkgtest.PutUnsigned(t, c, pipaUnit(t))
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		apps, site := copyCatalogue(t, dir)
		writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
		return apps, site
	}, func(cfg *Config) {
		cfg.PackagesDir, cfg.AllowUnsignedPackages, cfg.DeployTarget = c.Dir, true, "desktop"
	})
	e.login()
	st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
	if got := get(st, "packages", "unsigned", 0); got != "pipa" {
		t.Errorf("packages: %v", st["packages"])
	}
	if y, ok := get(st, "packages", "yanked").([]any); !ok || len(y) != 0 {
		t.Errorf("yanked: %v", st["packages"])
	}
}

// TestCatalogueProposeRefusesPackageUnit: Katalog "Lepas" never edits config.rk for a package unit, which would drop
// it from the selection without detaching it; it points to Paket (uninstall) instead.
func TestCatalogueProposeRefusesPackageUnit(t *testing.T) {
	s := pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := s.Put(t, c, pipaUnit(t))
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		apps, site := copyCatalogue(t, dir)
		writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
		return apps, site
	}, func(cfg *Config) { cfg.PackagesDir = c.Dir })
	e.login()
	r := e.do("POST", "/api/v1/catalogue/propose", map[string]any{"remove": []string{"pipa"}})
	if r.Status != 422 || get(r.JSON, "error", "code") != "catalogue_package_unit" ||
		!strings.Contains(string(r.Body), "Paket") || !strings.Contains(string(r.Body), "rangka uninstall pipa") {
		t.Fatalf("remove pipa: %d %s", r.Status, r.Body)
	}
	if n := len(e.must(200, "GET", "/api/v1/changesets", nil).JSON["data"].([]any)); n != 0 {
		t.Errorf("the refusal proposed %d change set(s)", n)
	}
}
