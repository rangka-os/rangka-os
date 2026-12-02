package pkg_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

// crmPackage builds, signs, packs and reads a small crm module at version.
func crmPackage(t *testing.T, s *pkgtest.Signer, version string) (*pkg.Package, []byte) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: crm\nversion: "+version+"\ntitle: {id: CRM, en: CRM}\n")
	write(t, dir, "models/lead.rk", "name: lead\nfields:\n  title: {type: data}\n")
	write(t, dir, "models/deal.rk", "name: deal\nfields:\n  amount: {type: currency}\n")
	write(t, dir, "print/deal.html", "<p>"+version+"</p>\n")
	f := buildFixture(t, s, dir)
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	p, err := f.read(t, b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return p, b.Bytes()
}

// newCache returns a cache in a temp folder whose read-only folders are made writable again on cleanup, so the
// test's TempDir can be removed.
func newCache(t *testing.T) *pkg.Cache {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		filepath.WalkDir(dir, func(fn string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(fn, 0o755)
			}
			return nil
		})
	})
	return pkg.NewCache(dir)
}

func tree12(tree string) string { return strings.TrimPrefix(tree, "sha256:")[:12] }

func TestCachePut(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	c := newCache(t)
	dir, err := c.Put(p, archive)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	want := filepath.Join(c.Dir, "units", "crm", "0.2.0-"+tree12(p.Manifest.Tree))
	if dir != want || c.UnitDir("crm", "0.2.0", p.Manifest.Tree) != want {
		t.Fatalf("dir = %s, want %s", dir, want)
	}
	files := 0
	err = filepath.WalkDir(dir, func(fn string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(fn)
		if err != nil {
			return err
		}
		switch {
		case fi.IsDir():
			if fi.Mode().Perm() != 0o555 {
				t.Errorf("%s: mode %v, want 0555", fn, fi.Mode().Perm())
			}
		case fi.Mode().IsRegular():
			files++
			if fi.Mode().Perm() != 0o444 {
				t.Errorf("%s: mode %v, want 0444", fn, fi.Mode().Perm())
			}
		default:
			t.Errorf("%s: not a regular file or folder", fn)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// unit files + manifest + signatures + .ok
	if want := len(p.Manifest.Files) + 3; files != want {
		t.Errorf("%d files, want %d", files, want)
	}
	if fi, err := os.Lstat(filepath.Join(dir, ".ok")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf(".ok marker: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "rkpkg", "manifest.json"))
	if err != nil || !bytes.Equal(got, p.ManifestBytes) {
		t.Errorf("manifest not stored as signed: %v", err)
	}
	ar := filepath.Join(c.Dir, "archives", "crm-0.2.0-"+strings.TrimPrefix(p.SHA256, "sha256:")[:12]+".rkpkg")
	fi, err := os.Lstat(ar)
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if fi.Mode().Perm() != 0o444 {
		t.Errorf("archive mode %v", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(ar); !bytes.Equal(b, archive) {
		t.Error("archive bytes differ")
	}
	m, err := c.Check("crm", "0.2.0", p.Manifest.Tree)
	if err != nil || m.Tree != p.Manifest.Tree {
		t.Fatalf("Check after Put: %v", err)
	}
}

func TestCachePutRefusesOtherArchive(t *testing.T) {
	s := pkgtest.Keys(t)
	p, _ := crmPackage(t, s, "0.2.0")
	_, other := crmPackage(t, s, "0.1.0")
	c := newCache(t)
	if _, err := c.Put(p, other); err == nil {
		t.Fatal("Put accepted archive bytes that are not the package's")
	}
	assertNoUnitDirs(t, c)
}

func TestCachePutIdempotent(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	c := newCache(t)
	dir, err := c.Put(p, archive)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	stamp := func(fn string) {
		if err := os.Chtimes(fn, old, old); err != nil {
			t.Fatal(err)
		}
	}
	ok := filepath.Join(dir, ".ok")
	ar := filepath.Join(c.Dir, "archives", "crm-0.2.0-"+strings.TrimPrefix(p.SHA256, "sha256:")[:12]+".rkpkg")
	for _, fn := range []string{ok, ar, dir} {
		stamp(fn)
	}
	dir2, err := c.Put(p, archive)
	if err != nil || dir2 != dir {
		t.Fatalf("second Put = %s, %v", dir2, err)
	}
	for _, fn := range []string{ok, ar, dir} {
		fi, err := os.Lstat(fn)
		if err != nil || !fi.ModTime().Equal(old) {
			t.Errorf("%s rewritten (%v)", fn, err)
		}
	}
}

func assertNoUnitDirs(t *testing.T, c *pkg.Cache) {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(c.Dir, "units", "crm"))
	for _, e := range entries {
		if e.Name() != ".lock" {
			t.Errorf("left behind: units/crm/%s", e.Name())
		}
	}
	entries, _ = os.ReadDir(filepath.Join(c.Dir, "archives"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("left behind: archives/%s", e.Name())
		}
	}
}

func TestCachePutNoPartialDir(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	c := newCache(t)
	n := 0
	boom := errors.New("disk full")
	defer pkg.SetCreateHook(func(rel string) error {
		n++
		if n == 4 {
			return boom
		}
		return nil
	})()
	if _, err := c.Put(p, archive); !errors.Is(err, boom) {
		t.Fatalf("Put = %v, want the injected error", err)
	}
	if n != 4 {
		t.Fatalf("hook ran %d times", n)
	}
	assertNoUnitDirs(t, c)
	if _, err := c.Check("crm", "0.2.0", p.Manifest.Tree); pkg.CodeOf(err) != pkg.CodeMissing {
		t.Fatalf("Check = %v, want package_missing", err)
	}
}

func TestCachePutConcurrent(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	c := newCache(t)
	var wg sync.WaitGroup
	dirs := make([]string, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dirs[i], errs[i] = c.Put(p, archive)
		}()
	}
	wg.Wait()
	for i := range 2 {
		if errs[i] != nil {
			t.Fatalf("Put %d: %v", i, errs[i])
		}
	}
	if dirs[0] != dirs[1] {
		t.Fatalf("dirs differ: %s %s", dirs[0], dirs[1])
	}
	entries, _ := os.ReadDir(filepath.Join(c.Dir, "units", "crm"))
	var names []string
	for _, e := range entries {
		if e.Name() != ".lock" {
			names = append(names, e.Name())
		}
	}
	if len(names) != 1 {
		t.Fatalf("units/crm holds %v", names)
	}
}

func TestCacheCheck(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	tr := p.Manifest.Tree
	c := newCache(t)
	dir, err := c.Put(p, archive)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := c.Check("crm", "0.2.0", tr); err != nil || m.Name != "crm" {
		t.Fatalf("intact: %v", err)
	}
	if _, err := c.Check("crm", "0.3.0", tr); pkg.CodeOf(err) != pkg.CodeMissing {
		t.Fatalf("missing dir: %v", err)
	}
	if _, err := c.Check("../crm", "0.2.0", tr); err == nil {
		t.Fatal("a bad name was accepted")
	}

	// A changed file is package_tampered.
	lead := filepath.Join(dir, "unit", "models", "lead.rk")
	if err := os.Chmod(filepath.Dir(lead), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lead, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lead, []byte("name: lead\nfields: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(c.Check("crm", "0.2.0", tr)), pkg.CodeTampered)

	// A file swapped for a symlink is package_tampered.
	os.Remove(lead)
	if err := os.Symlink("/etc/hostname", lead); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(c.Check("crm", "0.2.0", tr)), pkg.CodeTampered)

	// Put repairs a tampered unit with a verified copy.
	if _, err := c.Put(p, archive); err != nil {
		t.Fatalf("repair Put: %v", err)
	}
	if _, err := c.Check("crm", "0.2.0", tr); err != nil {
		t.Fatalf("after repair: %v", err)
	}

	// A unit without its .ok marker is package_missing (an extract that never finished).
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, ".ok")); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(c.Check("crm", "0.2.0", tr)), pkg.CodeMissing)
}

func mustErr(_ *pkg.Manifest, err error) error { return err }

func TestCacheGC(t *testing.T) {
	s := pkgtest.Keys(t)
	p1, a1 := crmPackage(t, s, "0.1.0")
	p2, a2 := crmPackage(t, s, "0.2.0")
	c := newCache(t)
	d1, err := c.Put(p1, a1)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := c.Put(p2, a2)
	if err != nil {
		t.Fatal(err)
	}
	pipeDir := t.TempDir()
	write(t, pipeDir, "module.rk", "name: pipeline\nversion: 1.1.0\n")
	fp := buildFixture(t, s, pipeDir)
	var pb bytes.Buffer
	if err := pkg.Pack(&pb, fp.mb, fp.sigs, fp.files); err != nil {
		t.Fatal(err)
	}
	pp, err := fp.read(t, pb.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	dp, err := c.Put(pp, pb.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	live := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{
		"crm": {Kind: "module", Version: "0.2.0", Tree: p2.Manifest.Tree, Source: "index", Key: s.KeyID},
	}}
	detached := &pkg.Lock{Lock: 1, Detached: map[string]pkg.DetachedUnit{
		"pipeline": {LockUnit: pkg.LockUnit{Kind: "module", Version: "1.1.0", Tree: pp.Manifest.Tree}, Models: []string{}},
	}}
	removed, err := c.GC([]*pkg.Lock{live, nil, detached})
	if err != nil {
		t.Fatal(err)
	}
	ar1 := "archives/crm-0.1.0-" + strings.TrimPrefix(p1.SHA256, "sha256:")[:12] + ".rkpkg"
	want := []string{ar1, "units/crm/0.1.0-" + tree12(p1.Manifest.Tree)}
	if strings.Join(removed, ",") != strings.Join(want, ",") {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	if _, err := os.Lstat(d1); !os.IsNotExist(err) {
		t.Errorf("crm 0.1.0 still there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(c.Dir, ar1)); !os.IsNotExist(err) {
		t.Errorf("crm 0.1.0 archive still there: %v", err)
	}
	for _, d := range []string{d2, dp} {
		if _, err := os.Lstat(d); err != nil {
			t.Errorf("kept unit removed: %v", err)
		}
	}
	if _, err := c.Check("crm", "0.2.0", p2.Manifest.Tree); err != nil {
		t.Errorf("crm 0.2.0 after GC: %v", err)
	}
	ar2 := filepath.Join(c.Dir, "archives", "crm-0.2.0-"+strings.TrimPrefix(p2.SHA256, "sha256:")[:12]+".rkpkg")
	if _, err := os.Lstat(ar2); err != nil {
		t.Errorf("crm 0.2.0 archive removed: %v", err)
	}
	// Nothing left to collect.
	if again, err := c.GC([]*pkg.Lock{live, detached}); err != nil || len(again) != 0 {
		t.Errorf("second GC = %v, %v", again, err)
	}
}

func TestDefaultDir(t *testing.T) {
	t.Setenv("RANGKA_PACKAGES", "")
	site := filepath.Join(t.TempDir(), "site")
	if got, want := pkg.DefaultDir(site), filepath.Join(filepath.Dir(site), ".rangka", "packages"); got != want {
		t.Fatalf("DefaultDir = %s, want %s", got, want)
	}
	t.Setenv("RANGKA_PACKAGES", "/srv/packages")
	if got := pkg.DefaultDir(site); got != "/srv/packages" {
		t.Fatalf("DefaultDir with RANGKA_PACKAGES = %s", got)
	}
}
