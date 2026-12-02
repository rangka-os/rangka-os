package server

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §5: a change-set sandbox loads packages as LoadRegistry does: its own lock and system.rk keys, and the
// server's read-only cache, resolved against the configured site rather than the sandbox copy.
func TestSitePackagesSandboxKeys(t *testing.T) {
	s := pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := s.Put(t, c, pipaUnit(t))
	t.Cleanup(pkg.SetKeysForTest(nil, nil)) // the signer is trusted only through a site key from here on
	apps, site := copyCatalogue(t, t.TempDir())
	writeLock(t, site, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}})
	cfg := Config{AppsDir: apps, SiteDir: site, Schemas: schema.Embedded(), PackagesDir: c.Dir}
	if _, err := cfg.sitePackages(site); pkg.CodeOf(err) == "" {
		t.Fatalf("an untrusted signer loaded: %v", err)
	}
	sandbox := filepath.Join(t.TempDir(), "site", "kopi-senja")
	os.MkdirAll(filepath.Dir(sandbox), 0o755)
	if err := exec.Command("cp", "-r", site, sandbox).Run(); err != nil {
		t.Fatal(err)
	}
	sys, err := os.ReadFile(filepath.Join(sandbox, "system.rk"))
	if err != nil {
		t.Fatal(err)
	}
	pub := base64.StdEncoding.EncodeToString(s.Priv.Public().(ed25519.PublicKey))
	sys = append(sys, []byte("packages:\n  keys:\n    - {id: rk-test, pub: \""+pub+"\"}\n")...)
	if err := os.WriteFile(filepath.Join(sandbox, "system.rk"), sys, 0o644); err != nil {
		t.Fatal(err)
	}
	units, err := cfg.sitePackages(sandbox)
	if err != nil || len(units) != 1 || units[0].Name != "pipa" || !strings.HasPrefix(units[0].Dir, c.Dir) {
		t.Fatalf("sandbox units: %+v, %v", units, err)
	}
}

// Contract 0004 §7 step 3: the purge backup is a whole-installation archive that reads back; one that cannot be
// written is an error, so nothing is dropped.
func TestPurgeBackupVerifies(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	apps := filepath.Join(dir, "apps")
	if err := exec.Command("cp", "-r", testdb.Catalogue("apps"), apps).Run(); err != nil {
		t.Fatal(err)
	}
	site := filepath.Join(dir, "site")
	os.MkdirAll(site, 0o755)
	reg, err := LoadRegistry(Config{AppsDir: apps, SiteDir: site, Schemas: schema.Embedded()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MigrateWith(ctx, db, reg, store.MigrateOpts{Source: "test"}); err != nil {
		t.Fatal(err)
	}
	opts := func() backup.Options { return backup.Options{SiteDir: site, AppsDir: apps, Version: "test"} }
	path, err := PurgeBackup(db, opts, filepath.Join(dir, "backups"))(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "-pre-purge.tar.gz") {
		t.Fatalf("path %s", path)
	}
	if m, err := backup.Verify(path); err != nil || m.Org != "" {
		t.Fatalf("verify: %+v %v", m, err)
	}
	blocked := filepath.Join(dir, "file")
	os.WriteFile(blocked, []byte("x"), 0o644)
	if _, err := PurgeBackup(db, opts, filepath.Join(blocked, "backups"))(ctx); err == nil {
		t.Fatal("a backup into an unwritable dir succeeded")
	}
}
