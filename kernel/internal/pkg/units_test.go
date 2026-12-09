package pkg_test

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

func unitsFixture(t *testing.T) (*pkg.Cache, *pkg.Lock, string) {
	t.Helper()
	s := pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	src := srcUnit(t)
	name, u := s.Put(t, c, src)
	return c, &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}}, name
}

func TestUnits(t *testing.T) {
	c, l, name := unitsFixture(t)
	units, err := pkg.Units(l, c, pkg.UnitsOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 {
		t.Fatalf("units: %+v", units)
	}
	u := units[0]
	lu := l.Units[name]
	if u.Name != "pipeline" || u.Kind != "module" || u.Version != "1.0.0" || u.Tree != lu.Tree || u.Source != "index" || u.Key != lu.Key || u.Detached {
		t.Errorf("unit: %+v", u)
	}
	if u.Dir != filepath.Join(c.UnitDir(name, lu.Version, lu.Tree), "unit") {
		t.Errorf("dir %s", u.Dir)
	}
	if len(u.DataSteps) != 1 || u.DataSteps[0].ID != "lead_title" || len(u.Hooks) != 1 || u.Rangka != ">=0.5" {
		t.Errorf("manifest fields: %+v", u)
	}
}

func TestUnitsDetached(t *testing.T) {
	c, l, name := unitsFixture(t)
	l.Detached = map[string]pkg.DetachedUnit{name: {LockUnit: l.Units[name], DetachedAt: time.Now().UTC(), Models: []string{"deal", "lead"}}}
	l.Units = nil
	units, err := pkg.Units(l, c, pkg.UnitsOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 || !units[0].Detached {
		t.Fatalf("units: %+v", units)
	}
}

func TestUnitsTampered(t *testing.T) {
	c, l, name := unitsFixture(t)
	u := l.Units[name]
	fn := filepath.Join(c.UnitDir(name, u.Version, u.Tree), "unit", "models", "lead.rk")
	dir := filepath.Dir(fn)
	os.Chmod(dir, 0o755)
	os.Chmod(fn, 0o644)
	if err := os.WriteFile(fn, []byte("name: lead\nfields: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := pkg.Units(l, c, pkg.UnitsOpts{})
	wantCode(t, err, pkg.CodeTampered)
}

func TestUnitsMissing(t *testing.T) {
	c, l, name := unitsFixture(t)
	u := l.Units[name]
	u.Version = "1.0.1"
	l.Units[name] = u
	_, err := pkg.Units(l, c, pkg.UnitsOpts{})
	wantCode(t, err, pkg.CodeMissing)
	// a detached unit is checked as well
	c2, l2, n2 := unitsFixture(t)
	du := l2.Units[n2]
	du.Version = "1.0.1"
	l2.Detached = map[string]pkg.DetachedUnit{n2: {LockUnit: du, DetachedAt: time.Now().UTC(), Models: []string{"lead"}}}
	l2.Units = nil
	_, err = pkg.Units(l2, c2, pkg.UnitsOpts{})
	wantCode(t, err, pkg.CodeMissing)
}

func TestUnitsUnsigned(t *testing.T) {
	pkgtest.Keys(t)
	c := pkgtest.NewCache(t)
	name, u := pkgtest.PutUnsigned(t, c, srcUnit(t))
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}}
	_, err := pkg.Units(l, c, pkg.UnitsOpts{})
	wantCode(t, err, pkg.CodeUnsigned)
	units, err := pkg.Units(l, c, pkg.UnitsOpts{AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 || units[0].Source != "local" || units[0].Key != "" {
		t.Fatalf("units: %+v", units)
	}
}

func TestSitePackages(t *testing.T) {
	c, l, _ := unitsFixture(t)
	site := t.TempDir()
	units, got, err := pkg.SitePackages(site, c.Dir, nil, pkg.UnitsOpts{})
	if err != nil || len(units) != 0 || got == nil {
		t.Fatalf("no lock: %v %v %v", units, got, err)
	}
	if err := os.WriteFile(filepath.Join(site, pkg.LockFile), l.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	units, got, err = pkg.SitePackages(site, c.Dir, nil, pkg.UnitsOpts{})
	if err != nil || len(units) != 1 || len(got.Units) != 1 {
		t.Fatalf("with lock: %v %v %v", units, got, err)
	}
}

func TestSitePackagesSiteKeys(t *testing.T) {
	// a private catalogue's key, trusted through system.rk packages.keys only
	pkgtest.Keys(t)
	priv := pkgtest.Keys(t)
	pub := priv.Priv.Public()
	c := pkgtest.NewCache(t)
	site := t.TempDir()
	// sign with priv, then trust only an unrelated key so priv is known only through system.rk
	name, u := priv.Put(t, c, srcUnit(t))
	pkgtest.Keys(t)
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{name: u}}
	if err := os.WriteFile(filepath.Join(site, pkg.LockFile), l.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pkg.SitePackages(site, c.Dir, nil, pkg.UnitsOpts{}); err == nil {
		t.Fatal("an untrusted signer loaded")
	}
	sys := "packages:\n  keys:\n    - {id: rk-test, pub: " + b64(pub) + "}\n"
	if err := os.WriteFile(filepath.Join(site, "system.rk"), []byte(sys), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pkg.SitePackages(site, c.Dir, nil, pkg.UnitsOpts{}); err != nil {
		t.Fatalf("site key: %v", err)
	}
}

func b64(pub any) string { return base64.StdEncoding.EncodeToString(pub.(ed25519.PublicKey)) }

// A name both in units and in detached is refused: a unit is installed or detached, never both.
func TestUnitsInBothSets(t *testing.T) {
	c, l, name := unitsFixture(t)
	l.Detached = map[string]pkg.DetachedUnit{name: {LockUnit: l.Units[name], DetachedAt: time.Now().UTC(), Models: []string{"lead"}}}
	_, err := pkg.Units(l, c, pkg.UnitsOpts{})
	wantCode(t, err, pkg.CodeMismatch)
}
