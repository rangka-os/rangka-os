package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

// Contract 0004 §7: a rollback never drops a locked unit's tables, even when the metadata does not load. The keep
// set then comes from the lock: the cached manifests' models, else a detached entry's own models; an unreadable lock
// refuses the rollback.

func rollbackTableGone(e *cliEnv, table string) bool {
	e.t.Helper()
	db, err := (&common{db: e.url}).pool(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	r, err := db.Query(e.ctx, "select to_regclass($1) is null", table)
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Rows[0][0].(bool)
}

func TestMigrateRollbackKeepsLockedTablesWhenRegistryFails(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	// metadata that does not load: a model with an unknown field type
	writeCLI(t, filepath.Join(e.site, "models", "rusak.rk"), "name: rusak\nlabel: {id: Rusak}\nfields:\n  - {name: x, type: nope, label: {id: X}}\n")
	code := e.run(cmdMigrate, "--rollback", "1", "--allow-destructive")
	if code == 0 {
		t.Fatalf("rollback with broken metadata: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if rollbackTableGone(e, "r_lead") || rollbackTableGone(e, "r_deal") {
		t.Fatal("a locked unit's table was dropped")
	}
}

func TestMigrateRollbackKeepsDetachedFromLockModels(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	// detach pipeline in the lock by hand and remove it from the cache: the registry fails with package_missing, and
	// only the lock's own models list says what to keep
	l, err := pkg.ReadLock(e.site, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := l.Units["pipeline"]
	delete(l.Units, "pipeline")
	l.Detached = map[string]pkg.DetachedUnit{"pipeline": {LockUnit: u, DetachedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Models: []string{"deal", "lead"}}}
	writeCLI(t, filepath.Join(e.site, pkg.LockFile), string(l.Bytes()))
	writeCLI(t, filepath.Join(e.site, "config.rk"), cliBaseCfg)
	dir := filepath.Join(e.cache.Dir, "units", "pipeline")
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	code := e.run(cmdMigrate, "--rollback", "1", "--allow-destructive")
	if code == 0 {
		t.Fatalf("rollback with a missing detached unit: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if rollbackTableGone(e, "r_lead") {
		t.Fatal("r_lead was dropped")
	}
}

func TestMigrateRollbackRefusesUnreadableLock(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	writeCLI(t, filepath.Join(e.site, pkg.LockFile), "lock: 1\nunits: [rusak\n")
	code := e.run(cmdMigrate, "--rollback", "1", "--allow-destructive")
	if code == 0 {
		t.Fatalf("rollback with an unreadable lock: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if rollbackTableGone(e, "r_lead") {
		t.Fatal("r_lead was dropped")
	}
}
