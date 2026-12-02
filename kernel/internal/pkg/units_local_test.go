package pkg_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

// TestUnitsDetachedLocal: a detached entry carries no signed field; source local alone marks it unsigned, so it loads
// only with AllowUnsigned and Lock.Unsigned counts it.
func TestUnitsDetachedLocal(t *testing.T) {
	pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := pkgtest.PutUnsigned(t, c, srcUnit(t))
	u.Signed = nil // what ParseLock reads back for a detached entry
	l := &pkg.Lock{Lock: 1, Detached: map[string]pkg.DetachedUnit{name: {LockUnit: u, DetachedAt: time.Now().UTC(), Models: []string{"lead"}}}}
	back, err := pkg.ParseLock(l.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pkg.Units(back, c, pkg.UnitsOpts{})
	wantCode(t, err, pkg.CodeUnsigned)
	units, err := pkg.Units(back, c, pkg.UnitsOpts{AllowUnsigned: true})
	if err != nil || len(units) != 1 || !units[0].Detached {
		t.Fatalf("units %+v err %v", units, err)
	}
	if got := back.Unsigned(); len(got) != 1 || got[0] != name {
		t.Errorf("Unsigned() = %v", got)
	}
}

// TestUnitsToleratesMissing: with Missing set, a unit not in the cache is left out and listed; a tampered unit still
// refuses the load.
func TestUnitsToleratesMissing(t *testing.T) {
	c, l, name := unitsFixture(t)
	gone := l.Units[name]
	gone.Version = "1.0.1"
	l.Units["zzz"] = gone
	var missing []string
	units, err := pkg.Units(l, c, pkg.UnitsOpts{Missing: &missing})
	if err != nil || len(units) != 1 || units[0].Name != name {
		t.Fatalf("units %+v err %v", units, err)
	}
	if len(missing) != 1 || missing[0] != "zzz@1.0.1" {
		t.Fatalf("missing %v", missing)
	}
	// tampered is never tolerated
	u := l.Units[name]
	fn := filepath.Join(c.UnitDir(name, u.Version, u.Tree), "unit", "models", "lead.rk")
	os.Chmod(filepath.Dir(fn), 0o755)
	os.Chmod(fn, 0o644)
	if err := os.WriteFile(fn, []byte("name: lead\nfields: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = pkg.Units(l, c, pkg.UnitsOpts{Missing: &missing})
	wantCode(t, err, pkg.CodeTampered)
}
