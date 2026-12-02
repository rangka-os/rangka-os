package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

// Contract 0004 §8: sandbox, numbering, user and plan load a dev site's unsigned local units under
// --allow-unsigned-packages, like validate; outside dev mode the flag is refused, and migrate keeps no such flag.

// unsignedLockSite lays out apps, a site locking the unsigned local unit catatan, and its cache.
func unsignedLockSite(t *testing.T) (apps, site, cache string) {
	t.Helper()
	pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := pkgtest.PutUnsigned(t, c, cliUnit(t, "catatan", "0.1.0"))
	root := t.TempDir()
	apps, site = filepath.Join(root, "apps"), filepath.Join(root, "toko")
	os.MkdirAll(apps, 0o755)
	writeCLI(t, filepath.Join(site, "config.rk"), cliBaseCfg)
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}}
	writeCLI(t, filepath.Join(site, pkg.LockFile), string(l.Bytes()))
	return apps, site, c.Dir
}

func TestRegistryAllowUnsigned(t *testing.T) {
	t.Setenv("RANGKA_DEPLOY_TARGET", "")
	t.Setenv("RANGKA_REQUEST_ONLY", "")
	apps, site, cache := unsignedLockSite(t)
	c := common{apps: apps, site: site, packages: cache}
	if _, err := c.registry(); err == nil || !strings.Contains(err.Error(), "package_unsigned") {
		t.Fatalf("without the flag: %v", err)
	}
	c.allowUnsigned = true
	reg, err := c.registry()
	if err != nil || reg.App["catatan"] == nil {
		t.Fatalf("with the flag: %v", err)
	}
	t.Setenv("RANGKA_DEPLOY_TARGET", "docker")
	if _, err := c.registry(); err == nil || !strings.Contains(err.Error(), "dev atau desktop") {
		t.Fatalf("on docker: %v", err)
	}
	t.Setenv("RANGKA_DEPLOY_TARGET", "desktop")
	t.Setenv("RANGKA_REQUEST_ONLY", "1")
	if _, err := c.registry(); err == nil {
		t.Fatal("request-only accepted an unsigned lock")
	}
}

func TestUnsignedFlagParsed(t *testing.T) {
	na, err := parseNumberingArgs([]string{"set", "toko", "sales_invoice", "10", "--allow-unsigned-packages"})
	if err != nil || !na.c.allowUnsigned {
		t.Errorf("numbering: %+v %v", na, err)
	}
	pa, err := parsePlanArgs([]string{"show", "--allow-unsigned-packages"})
	if err != nil || !pa.c.allowUnsigned {
		t.Errorf("plan: %+v %v", pa, err)
	}
	ua, err := parseUserArgs([]string{"remove", "a@b.id", "--org", "toko", "--packages", "/c", "--allow-unsigned-packages"})
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	if c := ua.common(); !c.allowUnsigned || c.packages != "/c" {
		t.Errorf("user common: %+v", c)
	}
}

// TestSandboxAllowUnsigned: the flag parses (no usage error, exit 2) and the registry loads; the run then stops at
// the missing database.
func TestSandboxAllowUnsigned(t *testing.T) {
	t.Setenv("RANGKA_DEPLOY_TARGET", "")
	t.Setenv("RANGKA_REQUEST_ONLY", "")
	t.Setenv("DATABASE_URL", "")
	apps, site, cache := unsignedLockSite(t)
	if code := cmdSandbox([]string{"create", "--apps", apps, "--site", site, "--packages", cache, "--allow-unsigned-packages"}); code != 1 {
		t.Fatalf("sandbox create --allow-unsigned-packages: exit %d, want 1 (no database)", code)
	}
}
