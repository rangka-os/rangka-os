package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §4: a backup carries the lock, not the packages. rangka restore resolves the package cache against
// the live configuration (not the restored copy of the site), and a locked unit missing from it does not fail the
// restore: it is listed with rangka packages fetch.

// backupCLI backs up e's database and site into an archive and returns its path.
func backupCLI(t *testing.T, e *cliEnv) string {
	t.Helper()
	db, err := pg.NewPool(e.ctx, e.url, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(e.ctx, "insert into r_lead (org_id, name, title) values ('toko', 'L-1', 'Toko Maju')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	archive := filepath.Join(t.TempDir(), "toko.tar.gz")
	if code := e.run(cmdBackup, "--out", archive); code != 0 {
		t.Fatalf("backup: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	return archive
}

// restoreCLI restores archive into a new database with args; it returns the exit code and that database's url.
func restoreCLI(t *testing.T, e *cliEnv, archive string, args ...string) (int, string) {
	t.Helper()
	url := testdb.New(t)
	e.stdout.Reset()
	e.stderr.Reset()
	cmdOut, cmdErr = &e.stdout, &e.stderr
	defer func() { cmdOut, cmdErr = nil, nil }()
	all := append([]string{archive, "--db", url, "--apps", e.apps, "--into", filepath.Join(t.TempDir(), "into")}, args...)
	return cmdRestore(all), url
}

func leadRows(t *testing.T, e *cliEnv, url string) int64 {
	t.Helper()
	db, err := pg.NewPool(e.ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, err := db.Query(e.ctx, "select count(*) from r_lead")
	if err != nil {
		t.Fatal(err)
	}
	return r.Rows[0][0].(int64)
}

// TestRestoreLockedSiteLiveCache: the default cache is <parent of the live site>/.rangka/packages, not one beside
// the restored copy; the locked unit loads from it and its rows come back.
func TestRestoreLockedSiteLiveCache(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	archive := backupCLI(t, e)
	if err := os.MkdirAll(filepath.Join(e.root, ".rangka"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(e.cache.Dir, filepath.Join(e.root, ".rangka", "packages")); err != nil {
		t.Fatal(err)
	}
	code, url := restoreCLI(t, e, archive, "--site", e.site)
	if code != 0 {
		t.Fatalf("restore: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if strings.Contains(e.stdout.String(), "packages fetch") {
		t.Errorf("a unit in the live cache is reported missing:\n%s", e.stdout.String())
	}
	if n := leadRows(t, e, url); n != 1 {
		t.Fatalf("r_lead rows after restore: %d", n)
	}
}

// TestRestoreLockedSiteMissingPackage: with the unit missing from the cache the restore still succeeds, keeps its
// rows, and prints name@version and rangka packages fetch.
func TestRestoreLockedSiteMissingPackage(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	archive := backupCLI(t, e)
	code, url := restoreCLI(t, e, archive, "--packages", t.TempDir())
	out := e.stdout.String()
	if code != 0 {
		t.Fatalf("restore: exit %d\n%s%s", code, out, e.stderr.String())
	}
	if !strings.Contains(out, "pipeline@1.0.0") || !strings.Contains(out, "rangka packages fetch") {
		t.Errorf("restore output does not list the missing unit:\n%s", out)
	}
	if n := leadRows(t, e, url); n != 1 {
		t.Fatalf("r_lead rows after restore: %d", n)
	}
}
