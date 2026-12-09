package pkg_test

import (
	"bytes"
	"crypto/ed25519"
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

// lockOf is the lock entry for a package read from the index.
func lockOf(p *pkg.Package) pkg.LockUnit {
	return pkg.LockUnit{Kind: p.Manifest.Kind, Version: p.Manifest.Version, Tree: p.Manifest.Tree,
		Manifest: p.Manifest.Digest, Source: "index", Key: p.KeyID}
}

// age sets fn's times an hour and a minute back, past the GC grace period.
func age(t *testing.T, fn string) {
	t.Helper()
	old := time.Now().Add(-61 * time.Minute)
	if err := os.Chtimes(fn, old, old); err != nil {
		t.Fatal(err)
	}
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
	m, _, err := c.Check("crm", lockOf(p))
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
	if _, _, err := c.Check("crm", lockOf(p)); pkg.CodeOf(err) != pkg.CodeMissing {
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
	c := newCache(t)
	dir, err := c.Put(p, archive)
	if err != nil {
		t.Fatal(err)
	}
	if m, _, err := c.Check("crm", lockOf(p)); err != nil || m.Name != "crm" {
		t.Fatalf("intact: %v", err)
	}
	other := lockOf(p)
	other.Version = "0.3.0"
	if _, _, err := c.Check("crm", other); pkg.CodeOf(err) != pkg.CodeMissing {
		t.Fatalf("missing dir: %v", err)
	}
	if _, _, err := c.Check("../crm", lockOf(p)); err == nil {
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
	wantCode(t, mustErr(c.Check("crm", lockOf(p))), pkg.CodeTampered)

	// A file swapped for a symlink is package_tampered.
	os.Remove(lead)
	if err := os.Symlink("/etc/hostname", lead); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(c.Check("crm", lockOf(p))), pkg.CodeTampered)

	// Put repairs a tampered unit with a verified copy.
	if _, err := c.Put(p, archive); err != nil {
		t.Fatalf("repair Put: %v", err)
	}
	if _, _, err := c.Check("crm", lockOf(p)); err != nil {
		t.Fatalf("after repair: %v", err)
	}
	// The tampered copy is kept aside for inspection, not deleted.
	q, _ := filepath.Glob(filepath.Join(c.Dir, "units", "crm", ".tampered-*"))
	if len(q) != 1 {
		t.Fatalf("quarantined copies: %v", q)
	}
	if fi, err := os.Lstat(filepath.Join(q[0], "unit", "models", "lead.rk")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("quarantine does not hold the tampered copy: %v", err)
	}

	// A unit without its .ok marker is package_missing (an extract that never finished).
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, ".ok")); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(c.Check("crm", lockOf(p))), pkg.CodeMissing)
}

func mustErr(_ *pkg.Manifest, _ string, err error) error { return err }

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
	// A unit just put (crm 0.3.0, perhaps by a plan still being built) is not collected yet.
	p3, a3 := crmPackage(t, s, "0.3.0")
	d3, err := c.Put(p3, a3)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := c.GC([]*pkg.Lock{live, nil, detached}, pkg.GCOpts{})
	if err != nil || len(removed) != 0 {
		t.Fatalf("GC of fresh entries removed %v (%v)", removed, err)
	}
	age(t, d1)
	age(t, filepath.Join(c.Dir, "archives", "crm-0.1.0-"+p1.SHA256[:12]+".rkpkg"))
	removed, err = c.GC([]*pkg.Lock{live, nil, detached}, pkg.GCOpts{})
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
	for _, d := range []string{d2, dp, d3} {
		if _, err := os.Lstat(d); err != nil {
			t.Errorf("kept unit removed: %v", err)
		}
	}
	if _, _, err := c.Check("crm", lockOf(p2)); err != nil {
		t.Errorf("crm 0.2.0 after GC: %v", err)
	}
	ar2 := filepath.Join(c.Dir, "archives", "crm-0.2.0-"+strings.TrimPrefix(p2.SHA256, "sha256:")[:12]+".rkpkg")
	if _, err := os.Lstat(ar2); err != nil {
		t.Errorf("crm 0.2.0 archive removed: %v", err)
	}
	// Nothing left to collect.
	if again, err := c.GC([]*pkg.Lock{live, detached}, pkg.GCOpts{}); err != nil || len(again) != 0 {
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

// Editing a manifest field outside the file list (hooks here) keeps the tree but breaks the signature.
func TestCacheCheckManifestEdited(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	c := newCache(t)
	dir, err := c.Put(p, archive)
	if err != nil {
		t.Fatal(err)
	}
	// The lock's kind and key must match too.
	u := lockOf(p)
	u.Kind = "app"
	wantCode(t, mustErr(c.Check("crm", u)), pkg.CodeTampered)
	// A lock naming a key that did not sign passes on another trusted signer, which Check reports.
	u = lockOf(p)
	u.Key = "rk-other"
	if _, key, err := c.Check("crm", u); err != nil || key != s.KeyID {
		t.Fatalf("lock key not among signers: key %q, %v", key, err)
	}
	// A lock entry with no key accepts any trusted signer.
	u.Key = ""
	if _, key, err := c.Check("crm", u); err != nil || key != s.KeyID {
		t.Fatalf("no key in lock: key %q, %v", key, err)
	}

	m := *p.Manifest
	m.Hooks = []string{"stock.post_moves"}
	mf := filepath.Join(dir, "rkpkg", "manifest.json")
	os.Chmod(filepath.Dir(mf), 0o755)
	os.Chmod(mf, 0o644)
	if err := os.WriteFile(mf, m.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, mustErr(c.Check("crm", lockOf(p))), pkg.CodeTampered)
}

func TestCacheUnsignedLocal(t *testing.T) {
	s := pkgtest.Keys(t)
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: notes\nversion: 0.1.0\n")
	f := buildFixture(t, s, dir)
	f.sigs = nil
	b := f.pack(t)
	p, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: pkg.Expect{Name: "notes", Local: true}, AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	c := newCache(t)
	if _, err := c.Put(p, b); err != nil {
		t.Fatalf("Put unsigned: %v", err)
	}
	no := false
	local := pkg.LockUnit{Kind: "module", Version: "0.1.0", Tree: p.Manifest.Tree, Source: "local", Signed: &no}
	if _, _, err := c.Check("notes", local); err != nil {
		t.Fatalf("Check local unsigned: %v", err)
	}
	// The same unit locked as an index package must be signed.
	index := local
	index.Source, index.Signed = "index", nil
	wantCode(t, mustErr(c.Check("notes", index)), pkg.CodeTampered)
}

func TestCacheGCRefusesSymlinks(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.1.0")
	outside := newCache(t)
	victim, err := outside.Put(p, archive)
	if err != nil {
		t.Fatal(err)
	}
	age(t, victim)
	keep := []*pkg.Lock{{Lock: 1, Units: map[string]pkg.LockUnit{"other": {Kind: "app", Version: "1.0.0", Tree: tree("9"), Source: "index"}}}}
	for _, sub := range []string{"units", "archives"} {
		c := newCache(t)
		if err := os.Symlink(filepath.Join(outside.Dir, sub), filepath.Join(c.Dir, sub)); err != nil {
			t.Fatal(err)
		}
		_, err := c.GC(keep, pkg.GCOpts{})
		wantCode(t, err, pkg.CodeTampered)
	}
	root := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(outside.Dir, root); err != nil {
		t.Fatal(err)
	}
	_, err = pkg.NewCache(root).GC(keep, pkg.GCOpts{})
	wantCode(t, err, pkg.CodeTampered)
	if _, _, err := outside.Check("crm", lockOf(p)); err != nil {
		t.Fatalf("GC reached outside the cache: %v", err)
	}
}

func TestCacheGCEmptyKeep(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.1.0")
	c := newCache(t)
	d, err := c.Put(p, archive)
	if err != nil {
		t.Fatal(err)
	}
	age(t, d)
	for _, keep := range [][]*pkg.Lock{nil, {nil}, {{Lock: 1}}} {
		if removed, err := c.GC(keep, pkg.GCOpts{}); err == nil || len(removed) != 0 {
			t.Fatalf("GC with an empty keep set = %v, %v", removed, err)
		}
	}
	removed, err := c.GC(nil, pkg.GCOpts{All: true})
	if err != nil || len(removed) != 1 {
		t.Fatalf("GC All = %v, %v", removed, err)
	}
}

// Key rotation (§1, §2): A is revoked and the package re-signed by B only. Re-signing changes the archive, not the
// tree, so Put refreshes the cached signatures without quarantining the unit, and a lock still naming A passes,
// with B reported so the caller can rewrite the lock's key.
func TestCacheKeyRotation(t *testing.T) {
	ka, privA := newKey(t, "rk-a")
	kb, privB := newKey(t, "rk-b")
	t.Cleanup(pkg.SetKeysForTest([]pkg.Key{ka, kb}, nil))
	s := &pkgtest.Signer{KeyID: "rk-a", Priv: privA}
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: crm\nversion: 0.2.0\n")
	write(t, dir, "models/lead.rk", "name: lead\nfields:\n  title: {type: data}\n")
	f := buildFixture(t, s, dir)
	var a bytes.Buffer
	if err := pkg.Pack(&a, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	pa, err := f.read(t, a.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	c := newCache(t)
	unit, err := c.Put(pa, a.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	lockA := lockOf(pa)
	if lockA.Key != "rk-a" {
		t.Fatalf("signed by %q", lockA.Key)
	}

	t.Cleanup(pkg.SetKeysForTest([]pkg.Key{ka, kb}, []string{"rk-a"}))
	wantCode(t, mustErr(c.Check("crm", lockA)), pkg.CodeRevokedKey)

	sigsB := []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, "rk-b", privB)}
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, sigsB, f.files); err != nil {
		t.Fatal(err)
	}
	pb, err := f.read(t, b.Bytes())
	if err != nil {
		t.Fatalf("read re-signed: %v", err)
	}
	if pb.Manifest.Tree != pa.Manifest.Tree || pb.SHA256 == pa.SHA256 {
		t.Fatal("re-signing must keep the tree and change the archive")
	}
	if got, err := c.Put(pb, b.Bytes()); err != nil || got != unit {
		t.Fatalf("Put re-signed: %s, %v", got, err)
	}
	entries, err := os.ReadDir(filepath.Join(c.Dir, "units", "crm"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tampered-") {
			t.Fatalf("healthy unit quarantined: %s", e.Name())
		}
	}
	m, key, err := c.Check("crm", lockA)
	if err != nil || key != "rk-b" || m.Tree != pa.Manifest.Tree {
		t.Fatalf("Check with lock key rk-a after re-sign: key %q, %v", key, err)
	}
	if fi, err := os.Lstat(filepath.Join(unit, "rkpkg", "signatures.json")); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("signatures.json after refresh: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(unit, "rkpkg")); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("rkpkg folder after refresh: %v", err)
	}
}

// The lock pins the manifest bytes too: a cached unit whose manifest is another one (same tree) is tampered.
func TestCacheCheckManifestPin(t *testing.T) {
	s := pkgtest.Keys(t)
	p, archive := crmPackage(t, s, "0.2.0")
	if !strings.HasPrefix(p.Manifest.Digest, "sha256:") || len(p.Manifest.Digest) != 71 {
		t.Fatalf("digest %q", p.Manifest.Digest)
	}
	c := newCache(t)
	if _, err := c.Put(p, archive); err != nil {
		t.Fatal(err)
	}
	u := lockOf(p)
	u.Manifest = tree("e")
	wantCode(t, mustErr(c.Check("crm", u)), pkg.CodeTampered)
	u.Manifest = "md5:abc"
	wantCode(t, mustErr(c.Check("crm", u)), pkg.CodeMismatch)
}

// Two differently signed manifests of the same tree (requires changed here): Put refuses the second instead of
// swapping it under locks that pin the first.
func TestCachePutSameTreeOtherManifest(t *testing.T) {
	s := pkgtest.Keys(t)
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: crm\nversion: 0.2.0\n")
	write(t, dir, "models/lead.rk", "name: lead\nfields:\n  title: {type: data}\n")
	f := buildFixture(t, s, dir)
	var a bytes.Buffer
	if err := pkg.Pack(&a, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	pa, err := f.read(t, a.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	c := newCache(t)
	if _, err := c.Put(pa, a.Bytes()); err != nil {
		t.Fatal(err)
	}
	f.m.Requires = map[string]string{"contacts": "^1.0"}
	f.resign()
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	pb, err := f.read(t, b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if pb.Manifest.Tree != pa.Manifest.Tree || pb.Manifest.Digest == pa.Manifest.Digest {
		t.Fatal("want same tree, other manifest")
	}
	_, err = c.Put(pb, b.Bytes())
	wantCode(t, err, pkg.CodeMismatch)
	if _, key, err := c.Check("crm", lockOf(pa)); err != nil || key != s.KeyID {
		t.Fatalf("original unit after refused Put: %v", err)
	}
}

// TestCacheResign: key rotation re-signs a cached unit in place (contract 0004 §1 step 4). Only signatures that
// verify the stored manifest bytes under a trusted, unrevoked key are written; the same signatures again write
// nothing; a tampered unit is refused.
func TestCacheResign(t *testing.T) {
	s := pkgtest.Keys(t)
	c := newCache(t)
	p, b := crmPackage(t, s, "1.0.0")
	if _, err := c.Put(p, b); err != nil {
		t.Fatal(err)
	}
	u := lockOf(p)
	kb, privB := newKey(t, "rk-b")
	pubA := s.Priv.Public().(ed25519.PublicKey)
	t.Cleanup(pkg.SetKeysForTest([]pkg.Key{{ID: s.KeyID, Pub: pubA}, kb}, []string{s.KeyID}))
	if _, _, err := c.Check("crm", u); pkg.CodeOf(err) != pkg.CodeRevokedKey {
		t.Fatalf("check with the signer revoked: %v", err)
	}
	// a signature over other bytes is refused and writes nothing
	bad := pkg.Sign(pkg.PackagePrefix, append([]byte("x"), p.ManifestBytes...), "rk-b", privB)
	if _, _, err := c.Resign("crm", u, []pkg.Signature{bad}); pkg.CodeOf(err) != pkg.CodeBadSignature {
		t.Fatalf("resign with a bad signature: %v", err)
	}
	good := pkg.Sign(pkg.PackagePrefix, p.ManifestBytes, "rk-b", privB)
	key, changed, err := c.Resign("crm", u, []pkg.Signature{good})
	if err != nil || key != "rk-b" || !changed {
		t.Fatalf("resign: key %q changed %v err %v", key, changed, err)
	}
	if _, key, err := c.Check("crm", u); err != nil || key != "rk-b" {
		t.Fatalf("check after resign: key %q err %v", key, err)
	}
	if _, changed, err := c.Resign("crm", u, []pkg.Signature{good}); err != nil || changed {
		t.Fatalf("resign again: changed %v err %v", changed, err)
	}
	// a tampered file: refused, nothing re-signed
	dir := c.UnitDir("crm", u.Version, u.Tree)
	fn := filepath.Join(dir, "unit", "models", "lead.rk")
	os.Chmod(filepath.Dir(fn), 0o755)
	os.Chmod(fn, 0o644)
	os.WriteFile(fn, []byte("name: lead\n"), 0o644)
	if _, _, err := c.Resign("crm", u, []pkg.Signature{good}); pkg.CodeOf(err) != pkg.CodeTampered {
		t.Fatalf("resign of a tampered unit: %v", err)
	}
}

// TestPutNeverDowngradesSigned: an unsigned package (dev mode) with the same manifest as a cached signed unit, its
// signatures stripped, is refused; the cached unit keeps its signatures and still verifies.
func TestPutNeverDowngradesSigned(t *testing.T) {
	s := pkgtest.Keys(t)
	c := newCache(t)
	p, b := crmPackage(t, s, "1.0.0")
	if _, err := c.Put(p, b); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := pkg.Pack(&buf, p.ManifestBytes, nil, p.Files); err != nil {
		t.Fatal(err)
	}
	up, err := pkg.Read(bytes.NewReader(buf.Bytes()), pkg.ReadOpts{Expect: pkg.Expect{Name: "crm", Local: true}, AllowUnsigned: true})
	if err != nil || up.Signed {
		t.Fatalf("stripped package: %v", err)
	}
	if _, err := c.Put(up, buf.Bytes()); pkg.CodeOf(err) != pkg.CodeMismatch {
		t.Fatalf("unsigned put over a signed unit: %v", err)
	}
	if _, key, err := c.Check("crm", lockOf(p)); err != nil || key != s.KeyID {
		t.Fatalf("signed unit after the refusal: key %q err %v", key, err)
	}
}
