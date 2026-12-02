package pkg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Cache is the read-only package cache (contract 0004 §4):
//
//	archives/<name>-<version>-<sha12>.rkpkg              0444
//	units/<name>/<version>-<tree12>/{rkpkg/…, unit/…}    directories 0555, files 0444, marker .ok
//
// The cache lives outside Postgres; concurrent writers are kept apart with a file lock per unit name.
type Cache struct {
	Dir string
}

const okMarker = ".ok"

// tmpPrefix starts every temp entry the cache writes; GC and Put sweep old ones.
const tmpPrefix = ".tmp-"

// staleAfter is how old a temp entry must be before it is swept. No healthy extract takes this long.
var staleAfter = time.Hour

// createHook runs after each file is created during extraction and before it is written; tests make it fail.
var createHook = func(rel string) error { return nil }

var (
	nameRe    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$`)
	treeRe    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// DefaultDir is $RANGKA_PACKAGES, else <parent of the site>/.rangka/packages.
func DefaultDir(siteDir string) string {
	if d := os.Getenv("RANGKA_PACKAGES"); d != "" {
		return d
	}
	if abs, err := filepath.Abs(siteDir); err == nil {
		siteDir = abs
	}
	return filepath.Join(filepath.Dir(siteDir), ".rangka", "packages")
}

// NewCache returns the cache at dir. Nothing is created until Put.
func NewCache(dir string) *Cache { return &Cache{Dir: dir} }

// UnitDir is units/<name>/<version>-<tree12>, where tree12 is the first 12 hex digits of tree.
func (c *Cache) UnitDir(name, version, tree string) string {
	t := strings.TrimPrefix(tree, "sha256:")
	if len(t) > 12 {
		t = t[:12]
	}
	return filepath.Join(c.Dir, "units", name, version+"-"+t)
}

func (c *Cache) archivePath(name, version, sum string) string {
	return filepath.Join(c.Dir, "archives", name+"-"+version+"-"+sum[:12]+".rkpkg")
}

// checkKey refuses a name, version or tree that is not safe as a path element.
func checkKey(name, version, tree string) error {
	if !nameRe.MatchString(name) || !versionRe.MatchString(version) || !treeRe.MatchString(tree) {
		return errf(CodeMismatch, name, "nama, versi atau tree paket tidak sah (%q %q %q)", name, version, tree)
	}
	return nil
}

// Put stores a verified package: the unit is extracted into a temp folder beside its target, verified against
// the manifest, made read-only and renamed into place; the archive is stored next to it. archive must be the
// bytes p was read from. A unit already complete is left alone (nothing is written); a broken one (an extract
// that never finished, or a tampered copy) is replaced by the verified copy. A failure leaves no partial unit.
func (c *Cache) Put(p *Package, archive []byte) (string, error) {
	m := p.Manifest
	if m == nil {
		return "", errf(CodeMismatch, "", "paket tanpa manifes")
	}
	if err := checkKey(m.Name, m.Version, m.Tree); err != nil {
		return "", err
	}
	sum := sha256.Sum256(archive)
	if hex.EncodeToString(sum[:]) != p.SHA256 || len(p.SHA256) != 64 {
		return "", errf(CodeMismatch, m.Name, "arsip bukan arsip yang dibaca untuk paket ini")
	}
	nameDir := filepath.Join(c.Dir, "units", m.Name)
	if err := mkdirReal(c.Dir, filepath.Join(c.Dir, "units"), nameDir, filepath.Join(c.Dir, "archives")); err != nil {
		return "", err
	}
	dst := c.UnitDir(m.Name, m.Version, m.Tree)
	if _, err := c.Check(m.Name, m.Version, m.Tree); err == nil {
		return dst, c.putArchive(m.Name, m.Version, p.SHA256, archive)
	}

	unlock, err := lockFile(filepath.Join(nameDir, ".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	sweep(nameDir)
	if _, err := c.Check(m.Name, m.Version, m.Tree); err != nil { // another Put may have finished meanwhile
		if err := extractUnit(nameDir, dst, p); err != nil {
			return "", err
		}
	}
	return dst, c.putArchive(m.Name, m.Version, p.SHA256, archive)
}

// extractUnit writes p into a fresh temp folder in nameDir and renames it to dst. The caller holds the name lock.
func extractUnit(nameDir, dst string, p *Package) error {
	tmp, err := os.MkdirTemp(nameDir, tmpPrefix+p.Manifest.Version+"-")
	if err != nil {
		return err
	}
	if err := writeUnit(tmp, p); err != nil {
		removeTree(tmp)
		return err
	}
	if os.Rename(tmp, dst) == nil {
		return nil
	}
	// dst exists and the caller found it broken: move it aside, put the verified copy in, drop the old one.
	old := tmp + ".old"
	if err := os.Rename(dst, old); err != nil {
		removeTree(tmp)
		return fmt.Errorf("unit lama di cache tidak bisa dipindahkan: %w", err)
	}
	err = os.Rename(tmp, dst)
	removeTree(old)
	if err != nil {
		removeTree(tmp)
		return fmt.Errorf("unit tidak bisa dipasang di cache: %w", err)
	}
	return nil
}

// writeUnit writes the manifest, the signatures and every manifest file into dir (which the kernel just created),
// verifies the result, makes it read-only and writes the .ok marker.
func writeUnit(dir string, p *Package) error {
	sb, err := json.Marshal(p.Signatures)
	if err != nil {
		return err
	}
	if err := writeNew(dir, manifestPath, p.ManifestBytes); err != nil {
		return err
	}
	if err := writeNew(dir, signaturesPath, sb); err != nil {
		return err
	}
	for _, f := range p.Manifest.Files {
		b, ok := p.Files[f.Path]
		if !ok {
			return errf(CodeTampered, f.Path, "berkas di manifes tidak ada di paket")
		}
		if err := writeNew(dir, f.Path, b); err != nil {
			return err
		}
	}
	if err := VerifyDir(dir, p.Manifest); err != nil {
		return err
	}
	var dirs []string
	err = filepath.WalkDir(dir, func(fn string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			dirs = append(dirs, fn)
			return nil
		case d.Type().IsRegular():
			return os.Chmod(fn, 0o444)
		}
		return errf(CodeTampered, fn, "bukan berkas biasa")
	})
	if err != nil {
		return err
	}
	if err := writeNew(dir, okMarker, nil); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Join(dir, okMarker), 0o444); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- { // children before parents, the root last
		if err := os.Chmod(dirs[i], 0o555); err != nil {
			return err
		}
	}
	return nil
}

// writeNew creates root/rel (slash-separated) with O_EXCL|O_NOFOLLOW, creating its folders; every folder must be
// a real folder, never a symlink.
func writeNew(root, rel string, b []byte) error {
	cur := root
	if d := path.Dir(rel); d != "." {
		for _, el := range strings.Split(d, "/") {
			cur = filepath.Join(cur, el)
			if err := os.Mkdir(cur, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if fi, err := os.Lstat(cur); err != nil || !fi.IsDir() {
				return errf(CodeBadEntry, rel, "folder tujuan bukan folder biasa")
			}
		}
	}
	f, err := os.OpenFile(filepath.Join(root, filepath.FromSlash(rel)), os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o644)
	if err != nil {
		return err
	}
	if err := createHook(rel); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// putArchive stores the archive at archives/<name>-<version>-<sha12>.rkpkg (0444) through a temp file and a
// rename. An existing file with the same bytes is left alone.
func (c *Cache) putArchive(name, version, sum string, b []byte) error {
	fn := c.archivePath(name, version, sum)
	if fi, err := os.Lstat(fn); err == nil && fi.Mode().IsRegular() && fi.Size() == int64(len(b)) {
		if got, _, err := hashFile(fn, fi); err == nil && got == sum {
			return nil
		}
	}
	f, err := os.CreateTemp(filepath.Dir(fn), tmpPrefix)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if err := errors.Join(werr, cerr, os.Chmod(f.Name(), 0o444)); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), fn); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// Check re-verifies a cached unit, as every registry load does: the folder and its .ok marker exist, the stored
// manifest names this unit and tree, and every file is Lstat'ed and hashed again (VerifyDir). A unit that is not
// there, or never finished extracting, is package_missing; any other difference is package_tampered.
func (c *Cache) Check(name, version, tree string) (*Manifest, error) {
	if err := checkKey(name, version, tree); err != nil {
		return nil, err
	}
	dir := c.UnitDir(name, version, tree)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errf(CodeMissing, name, "paket %s %s tidak ada di cache", name, version)
	}
	if err != nil || !fi.IsDir() {
		return nil, errf(CodeTampered, name, "unit di cache bukan folder biasa")
	}
	ok, err := os.Lstat(filepath.Join(dir, okMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errf(CodeMissing, name, "paket %s %s belum selesai dibuka di cache", name, version)
	}
	if err != nil || !ok.Mode().IsRegular() {
		return nil, errf(CodeTampered, name, "penanda .ok bukan berkas biasa")
	}
	mb, err := readRegular(dir, manifestPath, MaxManifest)
	if err != nil {
		return nil, errf(CodeTampered, manifestPath, "manifes di cache tidak terbaca: %v", err)
	}
	m, err := ParseManifest(mb)
	if err != nil {
		return nil, errf(CodeTampered, manifestPath, "manifes di cache rusak: %v", err)
	}
	if m.Name != name || m.Version != version || m.Tree != tree {
		return nil, errf(CodeTampered, name, "manifes di cache berisi %s %s %s", m.Name, m.Version, m.Tree)
	}
	if err := VerifyDir(dir, m); err != nil {
		return nil, err
	}
	return m, nil
}

// readRegular reads root/rel, refusing a symlink at any element and anything larger than max.
func readRegular(root, rel string, max int64) ([]byte, error) {
	cur := root
	els := strings.Split(rel, "/")
	for _, el := range els[:len(els)-1] {
		cur = filepath.Join(cur, el)
		if fi, err := os.Lstat(cur); err != nil || !fi.IsDir() {
			return nil, fs.ErrInvalid
		}
	}
	fn := filepath.Join(cur, els[len(els)-1])
	li, err := os.Lstat(fn)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() || li.Size() > max {
		return nil, fs.ErrInvalid
	}
	f, err := os.Open(fn)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(li, fi) {
		return nil, fs.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, max))
}

// GC removes every unit folder and archive that no entry (unit or detached) of any lock in keep refers to, and
// temp leftovers older than staleAfter. It returns the removed paths, relative to the cache and slash-separated,
// sorted. The caller passes the current lock and the previous locks it must keep (contract 0004 §4).
func (c *Cache) GC(keep []*Lock) ([]string, error) {
	units := map[string]bool{}    // "<name>/<version>-<tree12>"
	versions := map[string]bool{} // "<name>-<version>"
	add := func(name string, u LockUnit) {
		units[name+"/"+filepath.Base(c.UnitDir(name, u.Version, u.Tree))] = true
		versions[name+"-"+u.Version] = true
	}
	for _, l := range keep {
		if l == nil {
			continue
		}
		for name, u := range l.Units {
			add(name, u)
		}
		for name, d := range l.Detached {
			add(name, d.LockUnit)
		}
	}
	var removed []string
	cutoff := time.Now().Add(-staleAfter)
	stale := func(e fs.DirEntry) bool {
		fi, err := e.Info()
		return strings.HasPrefix(e.Name(), tmpPrefix) && err == nil && fi.ModTime().Before(cutoff)
	}

	names, err := os.ReadDir(filepath.Join(c.Dir, "units"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, n := range names {
		if !n.IsDir() || !nameRe.MatchString(n.Name()) {
			continue
		}
		nameDir := filepath.Join(c.Dir, "units", n.Name())
		got, err := c.gcName(nameDir, n.Name(), units, stale)
		removed = append(removed, got...)
		if err != nil {
			return removed, err
		}
	}

	archives, err := os.ReadDir(filepath.Join(c.Dir, "archives"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return removed, err
	}
	for _, a := range archives {
		fn := a.Name()
		if stale(a) {
			if err := os.Remove(filepath.Join(c.Dir, "archives", fn)); err != nil {
				return removed, err
			}
			removed = append(removed, "archives/"+fn)
			continue
		}
		nv, ok := archiveKey(fn)
		if !ok || !a.Type().IsRegular() || versions[nv] {
			continue
		}
		if err := os.Remove(filepath.Join(c.Dir, "archives", fn)); err != nil {
			return removed, err
		}
		removed = append(removed, "archives/"+fn)
	}
	sort.Strings(removed)
	return removed, nil
}

// gcName removes the unkept unit folders of one name under its lock, so a concurrent Put is not cut short.
func (c *Cache) gcName(nameDir, name string, keep map[string]bool, stale func(fs.DirEntry) bool) ([]string, error) {
	unlock, err := lockFile(filepath.Join(nameDir, ".lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(nameDir)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, e := range entries {
		n := e.Name()
		switch {
		case stale(e):
		case strings.HasPrefix(n, ".") || keep[name+"/"+n]:
			continue
		}
		if err := removeTree(filepath.Join(nameDir, n)); err != nil {
			return removed, err
		}
		removed = append(removed, "units/"+name+"/"+n)
	}
	return removed, nil
}

// archiveKey returns "<name>-<version>" of an archive file name <name>-<version>-<sha12>.rkpkg.
func archiveKey(fn string) (string, bool) {
	base, ok := strings.CutSuffix(fn, ".rkpkg")
	if !ok || len(base) < 14 || base[len(base)-13] != '-' {
		return "", false
	}
	nv := base[:len(base)-13]
	name, version, ok := strings.Cut(nv, "-")
	if !ok || !nameRe.MatchString(name) || !versionRe.MatchString(version) {
		return "", false
	}
	return nv, true
}

// sweep removes temp leftovers in dir older than staleAfter (a Put that died mid-extract). Errors are ignored.
func sweep(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-staleAfter)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), tmpPrefix) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
			removeTree(filepath.Join(dir, e.Name()))
		}
	}
}

// removeTree removes dir even though its folders are read-only: each real folder is made writable first. A
// symlink is removed itself, never followed.
func removeTree(dir string) error {
	if fi, err := os.Lstat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	} else if !fi.IsDir() {
		return os.Remove(dir)
	}
	filepath.WalkDir(dir, func(fn string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(fn, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// mkdirReal creates each folder (0755) when missing and refuses one that is not a real folder.
func mkdirReal(dirs ...string) error {
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() {
			return errf(CodeTampered, d, "folder cache bukan folder biasa")
		}
	}
	return nil
}
