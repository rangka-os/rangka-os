package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
)

func TestAICallbackURL(t *testing.T) {
	for _, c := range []struct{ flag, addr, want string }{
		{"", ":8080", "http://127.0.0.1:8080"},
		{"", "0.0.0.0:9000", "http://127.0.0.1:9000"},
		{"", "10.0.0.5:8080", "http://10.0.0.5:8080"},
		{"http://kernel:8080", ":8080", "http://kernel:8080"},
	} {
		if got := aiCallbackURL(c.flag, c.addr); got != c.want {
			t.Errorf("aiCallbackURL(%q, %q) = %q, want %q", c.flag, c.addr, got, c.want)
		}
	}
}

// Contract 0004 §8, §11: unsigned dev packages load only with --allow-unsigned-packages on deploy target dev or
// desktop, never request-only.
func TestServeRefusesUnsignedLock(t *testing.T) {
	apps, site, cacheDir := unsignedSite(t)
	base := []string{"--apps", apps, "--site", site, "--packages", cacheDir, "--db", "postgres://unused"}
	args := func(more ...string) []string { return append(append([]string{}, base...), more...) }

	// without the flag the config is fine, but the registry refuses the unsigned unit
	cfg, err := serveConfig(args("--deploy-target", "desktop"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.LoadRegistry(cfg); err == nil || !strings.Contains(err.Error(), "package_unsigned") {
		t.Fatalf("without the flag: %v", err)
	}
	// the flag is refused outright on another deploy target, and request-only
	for _, extra := range [][]string{
		{"--allow-unsigned-packages", "--deploy-target", "docker"},
		{"--allow-unsigned-packages", "--deploy-target", "desktop", "--request-only"},
	} {
		if _, err := serveConfig(args(extra...)); err == nil || !strings.Contains(err.Error(), "--allow-unsigned-packages") {
			t.Errorf("%v: want a refusal, got %v", extra, err)
		}
	}
	// desktop with the flag loads it (server TestStatusUnsignedPackages checks /system/status)
	cfg, err = serveConfig(args("--allow-unsigned-packages", "--deploy-target", "desktop"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := server.LoadRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a := reg.App["pipa"]; a == nil || a.Source != "local" {
		t.Fatalf("pipa: %+v", a)
	}
	// RANGKA_PACKAGES is the default cache
	t.Setenv("RANGKA_PACKAGES", cacheDir)
	cfg, err = serveConfig([]string{"--apps", apps, "--site", site, "--db", "postgres://unused", "--allow-unsigned-packages"})
	if err != nil || cfg.PackagesDir != cacheDir {
		t.Fatalf("RANGKA_PACKAGES: %q %v", cfg.PackagesDir, err)
	}
}

// unsignedSite lays out an empty apps directory and a site whose rangka.lock pins an unsigned local module "pipa"
// stored in a fresh cache.
func unsignedSite(t *testing.T) (apps, site, cacheDir string) {
	t.Helper()
	pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	src := t.TempDir()
	for rel, body := range map[string]string{
		"module.rk":            "name: pipa\nversion: 1.0.0\ntitle: {id: Pipa}\nrequires: {rangka: '>=0.5'}\n",
		"models/pipa_tahap.rk": "name: pipa_tahap\nlabel: {id: Tahap}\nfields:\n  - {name: judul, type: data, label: {id: Judul}}\n",
	} {
		p := filepath.Join(src, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, u := pkgtest.PutUnsigned(t, c, src)
	dir := t.TempDir()
	apps, site = filepath.Join(dir, "apps"), filepath.Join(dir, "site")
	os.MkdirAll(apps, 0o755)
	os.MkdirAll(site, 0o755)
	os.WriteFile(filepath.Join(site, "config.rk"), []byte("locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"), 0o644)
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}}
	if err := os.WriteFile(filepath.Join(site, pkg.LockFile), l.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return apps, site, c.Dir
}
