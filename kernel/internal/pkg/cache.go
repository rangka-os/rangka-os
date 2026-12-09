package pkg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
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
	Dir  string
	Keys []Key // system.rk packages.keys, trusted in addition to the compiled keys when Check re-verifies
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

// checkKey refuses a name, kind, version or tree that is not valid (the last three are used as path elements).
func checkKey(name string, u LockUnit) error {
	if !nameRe.MatchString(name) || !versionRe.MatchString(u.Version) || !treeRe.MatchString(u.Tree) ||
		(u.Kind != "module" && u.Kind != "app") || (u.Manifest != "" && !treeRe.MatchString(u.Manifest)) {
		return errf(CodeMismatch, name, "nama, jenis, versi, tree atau manifes paket tidak sah (%q %q %q %q %q)", name, u.Kind, u.Version, u.Tree, u.Manifest)
	}
	return nil
}

// unsignedLocal reports whether u is a dev-mode entry, whose signature is not checked. Source local alone decides:
// a units entry with source local is always recorded signed: false (checkSigned), and a detached entry carries no
// signed field at all.
func unsignedLocal(u LockUnit) bool {
	return u.Source == SourceLocal
}

// unitOf is the lock entry that describes p as it was read: an unsigned package is a local one.
func unitOf(p *Package) LockUnit {
	m := p.Manifest
	u := LockUnit{Kind: m.Kind, Version: m.Version, Tree: m.Tree, Manifest: ManifestDigest(p.ManifestBytes),
		Source: SourceIndex, Key: p.KeyID}
	if !p.Signed {
		no := false
		u.Source, u.Key, u.Signed = SourceLocal, "", &no
	}
	return u
}

// Put stores a verified package: the unit is extracted into a temp folder beside its target, verified against
// the manifest, made read-only and renamed into place; the archive is stored next to it. archive must be the
// bytes p was read from.
//
//   - A unit already complete with p's manifest and signatures is left alone (nothing is written).
//   - A unit whose manifest is byte-equal to p's and whose files are intact, but whose signatures differ (p is a
//     re-signed archive, key rotation), gets p's signatures.json in one rename; it is not quarantined.
//   - A unit holding another validly signed manifest for the same tree is package_mismatch: locks pin the manifest.
//   - A broken one (an extract that never finished, a tampered file, a manifest that no longer verifies) is
//     quarantined and replaced by the verified copy.
//
// A failure leaves no partial unit.
func (c *Cache) Put(p *Package, archive []byte) (string, error) {
	m := p.Manifest
	if m == nil {
		return "", errf(CodeMismatch, "", "paket tanpa manifes")
	}
	u := unitOf(p)
	if err := checkKey(m.Name, u); err != nil {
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
	if _, _, err := c.Check(m.Name, u); err == nil && sameRkpkg(dst, p) {
		return dst, c.putArchive(m.Name, m.Version, p.SHA256, archive)
	}

	unlock, err := lockFile(filepath.Join(nameDir, ".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	sweep(nameDir)
	_, _, why := c.Check(m.Name, u) // another Put may have finished meanwhile
	stored, serr := readRegular(dst, manifestPath, MaxManifest)
	sameManifest := serr == nil && bytes.Equal(stored, p.ManifestBytes)
	if !p.Signed && hasSignatures(dst) {
		// An unsigned package (dev mode) never replaces a signed unit, nor strips its signatures: a lock may pin
		// it, and a signed unit downgraded to unsigned would no longer load (§8).
		return "", errf(CodeMismatch, m.Name, "cache sudah memuat %s %s yang bertanda tangan; paket tanpa tanda tangan tidak menggantikannya", m.Name, m.Version)
	}
	switch {
	case why == nil && sameRkpkg(dst, p):
	case sameManifest && intact(dst, p.Manifest):
		// The same signed manifest with other signatures: a re-signed archive (key rotation, §1). Only
		// signatures.json is replaced, in one rename; the unit is not quarantined.
		if err := rewriteSigs(dst, p); err != nil {
			return "", err
		}
	case serr == nil && !sameManifest && c.signed(dst, stored):
		// Another validly signed manifest of the same tree (other requires, hooks, ...): swapping it would change
		// the metadata under every lock that pins the cached one.
		return "", errf(CodeMismatch, m.Name, "cache sudah memuat %s %s dengan manifes bertanda tangan lain untuk tree yang sama", m.Name, m.Version)
	default:
		if err := extractUnit(nameDir, dst, p, why); err != nil {
			return "", err
		}
	}
	return dst, c.putArchive(m.Name, m.Version, p.SHA256, archive)
}

// Resign replaces the signatures of the cached unit u with sigs, in place and without a download (contract 0004 §1
// rotation step 4: the index carries each version's signatures, so a unit signed only by a key revoked since is
// re-signed by the new key; the tree does not change). sigs must verify the stored manifest bytes under a trusted,
// unrevoked key; the stored manifest must be the one u pins (when u names one), and the unit's files must be intact.
// It returns the key that verified and whether signatures.json was rewritten (false when it already held sigs).
func (c *Cache) Resign(name string, u LockUnit, sigs []Signature) (key string, changed bool, err error) {
	if err := checkKey(name, u); err != nil {
		return "", false, err
	}
	dst := c.UnitDir(name, u.Version, u.Tree)
	nameDir := filepath.Dir(dst)
	if fi, err := os.Lstat(nameDir); err != nil || !fi.IsDir() {
		return "", false, errf(CodeMissing, name, "paket %s %s tidak ada di cache", name, u.Version)
	}
	unlock, err := lockFile(filepath.Join(nameDir, ".lock"))
	if err != nil {
		return "", false, err
	}
	defer unlock()
	if fi, err := os.Lstat(filepath.Join(dst, okMarker)); err != nil || !fi.Mode().IsRegular() {
		return "", false, errf(CodeMissing, name, "paket %s %s tidak ada di cache", name, u.Version)
	}
	mb, err := readRegular(dst, manifestPath, MaxManifest)
	if err != nil {
		return "", false, errf(CodeTampered, manifestPath, "manifes di cache tidak terbaca: %v", err)
	}
	if u.Manifest != "" && ManifestDigest(mb) != u.Manifest {
		return "", false, errf(CodeTampered, manifestPath, "manifes di cache bukan manifes yang dikunci lock (%s)", u.Manifest)
	}
	m, err := ParseManifest(mb)
	if err != nil {
		return "", false, errf(CodeTampered, manifestPath, "manifes di cache rusak: %v", err)
	}
	if m.Name != name || m.Kind != u.Kind || m.Version != u.Version || m.Tree != u.Tree {
		return "", false, errf(CodeTampered, name, "manifes di cache berisi %s %s %s %s", m.Name, m.Kind, m.Version, m.Tree)
	}
	if key, err = VerifySigs(PackagePrefix, mb, sigs, c.Keys); err != nil {
		return "", false, err
	}
	if err := VerifyDir(dst, m); err != nil {
		return "", false, err
	}
	p := &Package{Manifest: m, ManifestBytes: mb, Signatures: sigs}
	if sameRkpkg(dst, p) {
		return key, false, nil
	}
	if err := rewriteSigs(dst, p); err != nil {
		return "", false, err
	}
	return key, true, nil
}

// hasSignatures reports whether dst holds a signatures.json naming at least one signature, valid or not. An
// unreadable one counts as signed, so in doubt nothing is downgraded.
func hasSignatures(dst string) bool {
	for _, fn := range []string{dst, filepath.Join(dst, "rkpkg"), filepath.Join(dst, filepath.FromSlash(signaturesPath))} {
		if _, err := os.Lstat(fn); errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	sb, err := readRegular(dst, signaturesPath, MaxManifest)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	var sigs []Signature
	if json.Unmarshal(sb, &sigs) != nil {
		return true
	}
	return len(sigs) > 0
}

// signed reports whether dst's stored signatures verify mb under a trusted, unrevoked key.
func (c *Cache) signed(dst string, mb []byte) bool {
	_, err := c.checkSigs(dst, mb, "")
	return err == nil
}

// sameRkpkg reports whether dst's stored manifest and signatures are exactly p's.
func sameRkpkg(dst string, p *Package) bool {
	sb, err := json.Marshal(p.Signatures)
	if err != nil {
		return false
	}
	mb, err := readRegular(dst, manifestPath, MaxManifest)
	if err != nil || !bytes.Equal(mb, p.ManifestBytes) {
		return false
	}
	got, err := readRegular(dst, signaturesPath, MaxManifest)
	return err == nil && bytes.Equal(got, sb)
}

// intact reports whether dst is a finished unit (a real folder with its .ok marker) whose files match m exactly.
func intact(dst string, m *Manifest) bool {
	fi, err := os.Lstat(dst)
	if err != nil || !fi.IsDir() {
		return false
	}
	ok, err := os.Lstat(filepath.Join(dst, okMarker))
	if err != nil || !ok.Mode().IsRegular() {
		return false
	}
	return VerifyDir(dst, m) == nil
}

// rewriteSigs replaces dst/rkpkg/signatures.json with p's in one rename and makes rkpkg/ read-only again. The
// caller holds the name lock and found dst's manifest byte-equal to p's and its files intact. Temp leftovers of an
// earlier interrupted rewrite are removed first.
func rewriteSigs(dst string, p *Package) (err error) {
	dir := filepath.Join(dst, "rkpkg")
	if fi, lerr := os.Lstat(dir); lerr != nil || !fi.IsDir() {
		return errf(CodeTampered, dir, "folder rkpkg di cache bukan folder biasa")
	}
	sb, err := json.Marshal(p.Signatures)
	if err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	defer func() {
		if cerr := os.Chmod(dir, 0o555); cerr != nil && err == nil {
			err = fmt.Errorf("folder rkpkg tidak bisa dikembalikan hanya-baca: %w", cerr)
		}
	}()
	if entries, rerr := os.ReadDir(dir); rerr == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), tmpPrefix) {
				os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	return replaceFile(dir, "signatures.json", sb)
}

// replaceFile writes dir/name (0444) through a temp file in dir and a rename.
func replaceFile(dir, name string, b []byte) error {
	f, err := os.CreateTemp(dir, tmpPrefix)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if err := errors.Join(werr, cerr, os.Chmod(f.Name(), 0o444)); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// extractUnit writes p into a fresh temp folder in nameDir and renames it to dst. The caller holds the name lock
// and found dst failing Check with why. A dst that exists is quarantined as .tampered-<unix nanoseconds>, kept for
// inspection, and the replacement is logged.
func extractUnit(nameDir, dst string, p *Package, why error) error {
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
	// dst exists and the caller found it broken: quarantine it and put the verified copy in.
	q := filepath.Join(nameDir, fmt.Sprintf(".tampered-%d", time.Now().UnixNano()))
	if err := os.Rename(dst, q); err != nil {
		removeTree(tmp)
		return fmt.Errorf("unit lama di cache tidak bisa dipindahkan: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		removeTree(tmp)
		return fmt.Errorf("unit tidak bisa dipasang di cache: %w", err)
	}
	slog.Warn("package cache: unit replaced by a verified copy", "code", CodeOf(why), "unit", dst,
		"quarantine", q, "reason", fmt.Sprint(why))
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

// Check re-verifies the cached unit that lock entry u names, as every registry load does: the folder and its .ok
// marker exist; the stored manifest's signature verifies under a trusted, unrevoked key, unless u is an unsigned
// local entry; the manifest names this unit, kind, version and tree; and every file is Lstat'ed and hashed again
// (VerifyDir). It returns the manifest and the key that verified: u.Key when that key still verifies, else another
// trusted signer (a key rotation re-signs without changing the tree, §1), which the caller writes into the lock.
// A unit that is not there, or never finished extracting, is package_missing; a unit signed only by keys revoked
// since is package_revoked_key; any other difference is package_tampered.
func (c *Cache) Check(name string, u LockUnit) (*Manifest, string, error) {
	if err := checkKey(name, u); err != nil {
		return nil, "", err
	}
	version, tree := u.Version, u.Tree
	dir := c.UnitDir(name, version, tree)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", errf(CodeMissing, name, "paket %s %s tidak ada di cache", name, version)
	}
	if err != nil || !fi.IsDir() {
		return nil, "", errf(CodeTampered, name, "unit di cache bukan folder biasa")
	}
	ok, err := os.Lstat(filepath.Join(dir, okMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", errf(CodeMissing, name, "paket %s %s belum selesai dibuka di cache", name, version)
	}
	if err != nil || !ok.Mode().IsRegular() {
		return nil, "", errf(CodeTampered, name, "penanda .ok bukan berkas biasa")
	}
	mb, err := readRegular(dir, manifestPath, MaxManifest)
	if err != nil {
		return nil, "", errf(CodeTampered, manifestPath, "manifes di cache tidak terbaca: %v", err)
	}
	if u.Manifest != "" && ManifestDigest(mb) != u.Manifest {
		return nil, "", errf(CodeTampered, manifestPath, "manifes di cache bukan manifes yang dikunci lock (%s)", u.Manifest)
	}
	var key string
	if !unsignedLocal(u) {
		if key, err = c.checkSigs(dir, mb, u.Key); err != nil {
			return nil, "", err
		}
	}
	m, err := ParseManifest(mb)
	if err != nil {
		return nil, "", errf(CodeTampered, manifestPath, "manifes di cache rusak: %v", err)
	}
	if m.Name != name || m.Kind != u.Kind || m.Version != version || m.Tree != tree {
		return nil, "", errf(CodeTampered, name, "manifes di cache berisi %s %s %s %s", m.Name, m.Kind, m.Version, m.Tree)
	}
	if err := VerifyDir(dir, m); err != nil {
		return nil, "", err
	}
	return m, key, nil
}

// checkSigs verifies the stored manifest bytes against the stored signatures and returns the key that verified.
// Any trusted, unrevoked key counts (§1: several signatures let rotations overlap). The lock's key, when it names
// one and it still verifies, is preferred, so a lock that is still right is not rewritten; otherwise the current
// signer is returned and the caller rewrites the lock's key. Only revoked signers is package_revoked_key; any other
// failure is package_tampered.
func (c *Cache) checkSigs(dir string, mb []byte, prefer string) (string, error) {
	sb, err := readRegular(dir, signaturesPath, MaxManifest)
	if err != nil {
		return "", errf(CodeTampered, signaturesPath, "tanda tangan di cache tidak terbaca: %v", err)
	}
	var sigs []Signature
	dec := json.NewDecoder(bytes.NewReader(sb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sigs); err != nil {
		return "", errf(CodeTampered, signaturesPath, "tanda tangan di cache rusak: %v", err)
	}
	if prefer != "" {
		var only []Signature
		for _, s := range sigs {
			if s.KeyID == prefer {
				only = append(only, s)
			}
		}
		if len(only) > 0 {
			if k, err := VerifySigs(PackagePrefix, mb, only, c.Keys); err == nil {
				return k, nil
			}
		}
	}
	k, err := VerifySigs(PackagePrefix, mb, sigs, c.Keys)
	if err != nil {
		if CodeOf(err) == CodeRevokedKey {
			return "", err
		}
		return "", errf(CodeTampered, manifestPath, "tanda tangan manifes di cache tidak sah: %v", err)
	}
	return k, nil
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

// GCOpts are GC's options.
type GCOpts struct {
	All bool // allow an empty keep set, which removes every unit and archive
}

// GC removes every unit folder and archive that no entry (unit or detached) of any lock in keep refers to, and
// temp leftovers. Anything modified within staleAfter is left alone, so a unit or archive a concurrent Put has just
// written survives. It returns the removed paths, relative to the cache and slash-separated, sorted.
//
// keep must cover every site that uses this cache (sibling sites, a Cloud region's tenants): the current lock and
// the previous locks of the last 20 applied package change sets of each (contract 0004 §4). A keep set with no
// unit and no detached entry is refused unless o.All is set. The cache folder, units/ and archives/ must be real
// folders: a symlink is package_tampered, so GC never deletes outside the cache.
func (c *Cache) GC(keep []*Lock, o GCOpts) ([]string, error) {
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
	if len(units) == 0 && !o.All {
		return nil, fmt.Errorf("gc cache paket: daftar lock yang dipertahankan kosong; tanpa opsi semua, tidak ada yang dihapus")
	}
	for _, d := range []string{c.Dir, filepath.Join(c.Dir, "units"), filepath.Join(c.Dir, "archives")} {
		fi, err := os.Lstat(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !fi.IsDir() {
			return nil, errf(CodeTampered, d, "folder cache bukan folder biasa")
		}
	}
	var removed []string
	cutoff := time.Now().Add(-staleAfter)
	old := func(e fs.DirEntry) bool {
		fi, err := e.Info()
		return err == nil && fi.ModTime().Before(cutoff)
	}
	stale := func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), tmpPrefix) && old(e) }

	names, err := os.ReadDir(filepath.Join(c.Dir, "units"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, n := range names {
		if !n.IsDir() || !nameRe.MatchString(n.Name()) {
			continue
		}
		nameDir := filepath.Join(c.Dir, "units", n.Name())
		got, err := c.gcName(nameDir, n.Name(), units, stale, old)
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
		if !ok || !a.Type().IsRegular() || versions[nv] || !old(a) {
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
func (c *Cache) gcName(nameDir, name string, keep map[string]bool, stale, old func(fs.DirEntry) bool) ([]string, error) {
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
		case strings.HasPrefix(n, ".") || keep[name+"/"+n] || !old(e):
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
