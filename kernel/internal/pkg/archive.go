package pkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
)

// Caps (contract 0004 §8). MaxUnpacked counts decompressed bytes, so a gzip bomb stops at the cap.
const (
	MaxArchive  = 8 << 20
	MaxUnpacked = 32 << 20
	MaxFile     = 2 << 20
	MaxEntries  = 2000
	MaxManifest = 256 << 10
	MaxDepth    = 6
)

const (
	manifestPath   = "rkpkg/manifest.json"
	signaturesPath = "rkpkg/signatures.json"
)

// Package is a verified archive held in memory (the caps bound it).
type Package struct {
	Manifest      *Manifest
	ManifestBytes []byte
	Signatures    []Signature
	KeyID         string // "" when unsigned and allowed
	Signed        bool
	Files         map[string][]byte // archive path → content
	SHA256        string            // of the archive bytes
}

// ReadOpts are the reader's options. Expect is required: Read refuses a package that does not match it.
type ReadOpts struct {
	Expect        Expect // what the caller asked for (request, index entry, lock)
	Extra         []Key  // system.rk packages.keys
	AllowUnsigned bool   // CLI dev mode only (§8)
}

type stats struct {
	entries  int
	unpacked int64
}

// Read reads and verifies a .rkpkg archive. The signature over the manifest is checked before any unit entry is
// opened; then every unit file is hashed while it streams and compared with the manifest, and finally the package
// is checked against o.Expect (package_mismatch). Nothing is written to disk.
func Read(r io.Reader, o ReadOpts) (*Package, error) {
	p, _, err := read(r, o)
	return p, err
}

// errCap is returned by a capReader once its cap is passed; read turns it into package_bad_entry.
var errCap = errors.New("cap exceeded")

// capReader passes at most max+1 bytes through and then fails, so a reader above it cannot be fed more.
type capReader struct {
	r    io.Reader
	n    int64
	max  int64
	over bool
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.n > c.max {
		c.over = true
		return 0, errCap
	}
	if left := c.max + 1 - c.n; int64(len(p)) > left {
		p = p[:left]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.max {
		c.over = true
		return n, errCap
	}
	return n, err
}

func read(r io.Reader, o ReadOpts) (p *Package, st stats, err error) {
	sum := sha256.New()
	raw := &capReader{r: r, max: MaxArchive}
	un := &capReader{max: MaxUnpacked}
	defer func() {
		st.unpacked = un.n
		if err == nil {
			return
		}
		p = nil
		switch {
		case raw.over:
			err = errf(CodeBadEntry, "", "arsip paket lebih dari %d byte", MaxArchive)
		case un.over:
			err = errf(CodeBadEntry, "", "isi paket lebih dari %d byte setelah dibuka", MaxUnpacked)
		case CodeOf(err) == "":
			err = errf(CodeBadEntry, "", "arsip paket rusak: %v", err)
		}
	}()

	zr, err := gzip.NewReader(io.TeeReader(raw, sum))
	if err != nil {
		return nil, st, err
	}
	un.r = zr
	tr := tar.NewReader(un)
	next := func() (*tar.Header, error) {
		h, err := tr.Next()
		if err != nil {
			return nil, err
		}
		st.entries++
		if st.entries > MaxEntries {
			return nil, errf(CodeBadEntry, h.Name, "arsip berisi lebih dari %d entri", MaxEntries)
		}
		for k := range h.PAXRecords {
			if strings.HasPrefix(k, "GNU.sparse.") {
				return nil, errf(CodeBadEntry, h.Name, "entri sparse ditolak")
			}
		}
		return h, nil
	}
	// head reads one of the two leading entries, which must come first and in this order.
	head := func(want string) ([]byte, error) {
		h, err := next()
		if err == io.EOF {
			return nil, errf(CodeBadEntry, want, "arsip harus diawali %s dan %s", manifestPath, signaturesPath)
		}
		if err != nil {
			return nil, err
		}
		if h.Name != want || h.Typeflag != tar.TypeReg {
			return nil, errf(CodeBadEntry, h.Name, "entri ini harus %s, berkas biasa", want)
		}
		if h.Size > MaxManifest {
			return nil, errf(CodeBadEntry, want, "lebih dari %d byte", MaxManifest)
		}
		b, err := io.ReadAll(io.LimitReader(tr, MaxManifest+1))
		if err != nil {
			return nil, err
		}
		if len(b) > MaxManifest {
			return nil, errf(CodeBadEntry, want, "lebih dari %d byte", MaxManifest)
		}
		return b, nil
	}

	mb, err := head(manifestPath)
	if err != nil {
		return nil, st, err
	}
	sb, err := head(signaturesPath)
	if err != nil {
		return nil, st, err
	}
	var sigs []Signature
	dec := json.NewDecoder(bytes.NewReader(sb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sigs); err != nil {
		return nil, st, errf(CodeBadEntry, signaturesPath, "daftar tanda tangan tidak terbaca: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, st, errf(CodeBadEntry, signaturesPath, "ada data setelah daftar tanda tangan")
	}
	// The signature, before one byte of the unit is read.
	keyID, err := VerifySigs(PackagePrefix, mb, sigs, o.Extra)
	if err != nil && !(o.AllowUnsigned && CodeOf(err) == CodeUnsigned) {
		return nil, st, err
	}
	m, err := ParseManifest(mb)
	if err != nil {
		return nil, st, err
	}

	want := make(map[string]File, len(m.Files))
	for _, f := range m.Files {
		want[f.Path] = f
	}
	dirs := parentDirs(m.Files)
	files := make(map[string][]byte, len(m.Files))
	seen := map[string]string{}
	for {
		h, err := next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, st, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			name := strings.TrimSuffix(h.Name, "/")
			if err := checkPath(name, true, seen); err != nil {
				err.(*Error).Path = h.Name
				return nil, st, err
			}
			if h.Size != 0 {
				return nil, st, errf(CodeBadEntry, h.Name, "entri folder tidak boleh berisi data")
			}
			if !dirs[name] {
				return nil, st, errf(CodeTampered, h.Name, "folder tidak memuat berkas manifes mana pun")
			}
			continue
		case tar.TypeReg:
		default:
			return nil, st, errf(CodeBadEntry, h.Name, "jenis entri ditolak; hanya berkas biasa dan folder")
		}
		if err := checkPath(h.Name, false, seen); err != nil {
			return nil, st, err
		}
		mf, ok := want[h.Name]
		if !ok {
			return nil, st, errf(CodeTampered, h.Name, "berkas tidak tercantum di manifes")
		}
		if h.Size > MaxFile {
			return nil, st, errf(CodeBadEntry, h.Name, "berkas lebih dari %d byte", MaxFile)
		}
		if h.Size != mf.Size {
			return nil, st, errf(CodeTampered, h.Name, "ukuran berkas tidak cocok dengan manifes")
		}
		fh := sha256.New()
		b, err := io.ReadAll(io.TeeReader(io.LimitReader(tr, MaxFile+1), fh))
		if err != nil {
			return nil, st, err
		}
		if len(b) > MaxFile {
			return nil, st, errf(CodeBadEntry, h.Name, "berkas lebih dari %d byte", MaxFile)
		}
		if int64(len(b)) != mf.Size || hex.EncodeToString(fh.Sum(nil)) != mf.SHA256 {
			return nil, st, errf(CodeTampered, h.Name, "isi berkas tidak cocok dengan manifes")
		}
		files[h.Name] = b
	}
	for _, f := range m.Files {
		if _, ok := files[f.Path]; !ok {
			return nil, st, errf(CodeTampered, f.Path, "berkas di manifes tidak ada di arsip")
		}
	}
	// Read to the end: the gzip checksum is checked, trailing data is counted against the caps, and the archive
	// hash covers every byte.
	if _, err := io.Copy(io.Discard, un); err != nil {
		return nil, st, err
	}
	if _, err := io.Copy(io.Discard, io.TeeReader(raw, sum)); err != nil {
		return nil, st, err
	}
	p = &Package{
		Manifest: m, ManifestBytes: mb, Signatures: sigs, KeyID: keyID, Signed: keyID != "", Files: files,
		SHA256: hex.EncodeToString(sum.Sum(nil)),
	}
	if err := p.Expect(o.Expect); err != nil {
		return nil, st, err
	}
	return p, st, nil
}

// parentDirs returns every folder that holds a manifest file, "unit" included.
func parentDirs(files []File) map[string]bool {
	dirs := map[string]bool{}
	for _, f := range files {
		for d := path.Dir(f.Path); d != "." && d != "/" && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return dirs
}

var elemRe = regexp.MustCompile(`^[a-z0-9_.-]+$`)

// unitFiles are the only files allowed directly under unit/ (contract 0004 §1).
var unitFiles = map[string]bool{"module.rk": true, "app.rk": true, "README.md": true, "CHANGELOG.md": true}

// unitFolders are the only folders allowed directly under unit/ (contract 0004 §1).
var unitFolders = map[string]bool{"models": true, "flows": true, "dashboards": true, "roles": true, "imports": true,
	"print": true, "processes": true, "screens": true, "portal": true, "defaults": true, "skills": true,
	"patches": true, // contract 0134 §1
	"tests":   true} // contract 0137 §1, Decisions 10: a unit's tests ship in its package

// exts are the only file extensions allowed (contract 0004 §8).
var exts = map[string]bool{".rk": true, ".html": true, ".md": true, ".json": true, ".xml": true, ".txt": true}

// checkPath enforces contract 0004 §8 on one unit entry path. isDir says whether the entry is a folder (from the
// tar type, never from the path); a trailing "/" is refused either way, so a file cannot pass as a folder. seen maps
// strings.ToLower(path) to the path already accepted, so duplicates and case collisions are refused. Every refusal
// is a *Error with package_bad_entry naming p.
func checkPath(p string, isDir bool, seen map[string]string) error {
	bad := func(why string, a ...any) error { return errf(CodeBadEntry, p, why, a...) }
	if p == "" || strings.ContainsAny(p, "\\:\x00") || strings.Contains(p, "..") || strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return bad("jalur berkas tidak aman")
	}
	parts := strings.Split(p, "/")
	if len(parts) > MaxDepth {
		return bad("jalur lebih dalam dari %d tingkat", MaxDepth)
	}
	if parts[0] != "unit" {
		return bad("entri harus berada di dalam unit/")
	}
	top := len(parts) == 2 && !isDir
	for _, e := range parts {
		if !elemRe.MatchString(e) && !(top && unitFiles[e]) {
			return bad("nama hanya boleh huruf kecil, angka, _ . -")
		}
		if e == "scripts" {
			return bad("folder scripts/ tidak diizinkan")
		}
	}
	switch {
	case len(parts) == 1:
		if !isDir {
			return bad("unit harus folder")
		}
	case top:
		if !unitFiles[parts[1]] {
			return bad("berkas ini tidak diizinkan langsung di unit/")
		}
	default:
		if !unitFolders[parts[1]] {
			return bad("folder unit/%s tidak diizinkan", parts[1])
		}
	}
	if !isDir && !exts[path.Ext(p)] {
		return bad("ekstensi berkas tidak diizinkan")
	}
	key := strings.ToLower(p)
	if prev, ok := seen[key]; ok {
		return bad("bentrok dengan %s (hanya beda huruf besar/kecil, atau ganda)", prev)
	}
	seen[key] = p
	return nil
}
