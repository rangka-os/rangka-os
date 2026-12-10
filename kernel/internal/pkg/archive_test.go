package pkg_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strconv"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

// add puts a file into the fixture and its manifest, then re-signs: a validly signed package whatever the content.
func (f *fixture) add(path string, body []byte) {
	sum := sha256.Sum256(body)
	f.files[path] = body
	f.m.Files = append(f.m.Files, pkg.File{Path: path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))})
	sort.Slice(f.m.Files, func(i, j int) bool { return f.m.Files[i].Path < f.m.Files[j].Path })
	f.m.Tree = pkg.TreeHash(f.m.Files)
	f.resign()
}

func TestReadSignatureBeforeFiles(t *testing.T) {
	f := newFixture(t)
	f.sigs[0].Sig = f.sigs[0].Sig[:10] + "AAAA" + f.sigs[0].Sig[14:]
	entries := append(f.head(t), f.fileEntries()[0], typed("unit/models/evil.rk", tar.TypeSymlink))
	p, n, _, err := pkg.ReadStats(bytes.NewReader(gzTar(t, entries)), f.opts())
	wantCode(t, err, pkg.CodeBadSignature)
	if p != nil {
		t.Fatal("package returned with a bad signature")
	}
	if n != 2 {
		t.Fatalf("reader opened %d entries, want 2 (the signature is checked before the unit)", n)
	}
}

func TestReadUnknownKey(t *testing.T) {
	f := newFixture(t)
	k, priv := newKey(t, "rk-stranger")
	f.sigs = []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, k.ID, priv)}
	_, err := f.read(t, f.pack(t))
	wantCode(t, err, pkg.CodeUnsigned)
}

func TestReadRevokedKey(t *testing.T) {
	f := newFixture(t)
	good, goodPriv := newKey(t, "rk-good")
	bad, badPriv := newKey(t, "rk-bad")
	restore := pkg.SetKeysForTest([]pkg.Key{good, bad}, []string{"rk-bad"})
	defer restore()

	f.sigs = []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, bad.ID, badPriv)}
	_, err := f.read(t, f.pack(t))
	wantCode(t, err, pkg.CodeRevokedKey)

	f.sigs = append(f.sigs, pkg.Sign(pkg.PackagePrefix, f.mb, good.ID, goodPriv))
	p, err := f.read(t, f.pack(t))
	if err != nil {
		t.Fatalf("revoked + trusted: %v", err)
	}
	if p.KeyID != "rk-good" {
		t.Fatalf("KeyID = %q, want rk-good", p.KeyID)
	}

	t.Run("re-listed under another id", func(t *testing.T) {
		// A site lists the revoked public key under a new id: still revoked, by fingerprint.
		o := f.opts()
		o.Extra = []pkg.Key{{ID: "rk-site-1", Pub: bad.Pub}}
		f.sigs = []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, "rk-site-1", badPriv)}
		_, err := pkg.Read(bytes.NewReader(f.pack(t)), o)
		wantCode(t, err, pkg.CodeRevokedKey)
	})
	t.Run("revoked by fingerprint", func(t *testing.T) {
		site, sitePriv := newKey(t, "rk-site-2")
		restore := pkg.SetKeysForTest([]pkg.Key{good}, []string{pkg.Fingerprint(site.Pub)})
		defer restore()
		o := f.opts()
		o.Extra = []pkg.Key{site}
		f.sigs = []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, site.ID, sitePriv)}
		_, err := pkg.Read(bytes.NewReader(f.pack(t)), o)
		wantCode(t, err, pkg.CodeRevokedKey)
	})
}

func TestReadIndexSignatureNotAPackageSignature(t *testing.T) {
	f := newFixture(t)
	f.sigs = []pkg.Signature{pkg.Sign(pkg.IndexPrefix, f.mb, f.s.KeyID, f.s.Priv)}
	_, err := f.read(t, f.pack(t))
	wantCode(t, err, pkg.CodeBadSignature)
}

func TestReadExtraKeys(t *testing.T) {
	f := newFixture(t)
	site, priv := newKey(t, "rk-site-1")
	f.sigs = []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, site.ID, priv)}
	b := f.pack(t)
	_, err := f.read(t, b)
	wantCode(t, err, pkg.CodeUnsigned)
	o := f.opts()
	o.Extra = []pkg.Key{site}
	p, err := pkg.Read(bytes.NewReader(b), o)
	if err != nil || p.KeyID != "rk-site-1" {
		t.Fatalf("extra key: %v %v", p, err)
	}
	// A malformed extra key is skipped, not a panic.
	o.Extra = []pkg.Key{{ID: "rk-site-1", Pub: []byte{1, 2, 3}}}
	_, err = pkg.Read(bytes.NewReader(b), o)
	wantCode(t, err, pkg.CodeUnsigned)
}

func TestReadTampered(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		f := newFixture(t)
		p := "unit/models/lead.rk"
		b := append([]byte(nil), f.files[p]...)
		b[0] ^= 1
		f.files[p] = b
		_, err := f.read(t, f.pack(t))
		if e := wantCode(t, err, pkg.CodeTampered); e.Path != p {
			t.Fatalf("Path = %q, want %q", e.Path, p)
		}
	})
	t.Run("file size", func(t *testing.T) {
		f := newFixture(t)
		p := "unit/models/lead.rk"
		f.files[p] = append(append([]byte(nil), f.files[p]...), '\n')
		_, err := f.read(t, f.pack(t))
		if e := wantCode(t, err, pkg.CodeTampered); e.Path != p {
			t.Fatalf("Path = %q, want %q", e.Path, p)
		}
	})
	t.Run("manifest", func(t *testing.T) {
		f := newFixture(t)
		f.m.Version = "1.0.1"
		f.mb = f.m.Bytes()
		_, err := f.read(t, f.pack(t))
		wantCode(t, err, pkg.CodeBadSignature)
	})
	t.Run("extra file", func(t *testing.T) {
		f := newFixture(t)
		f.files["unit/models/extra.rk"] = []byte("name: extra\n")
		_, err := f.read(t, f.pack(t))
		if e := wantCode(t, err, pkg.CodeTampered); e.Path != "unit/models/extra.rk" {
			t.Fatalf("Path = %q", e.Path)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		f := newFixture(t)
		delete(f.files, "unit/flows/notify.rk")
		_, err := f.read(t, f.pack(t))
		if e := wantCode(t, err, pkg.CodeTampered); e.Path != "unit/flows/notify.rk" {
			t.Fatalf("Path = %q", e.Path)
		}
	})
}

func TestReadRefusesEntries(t *testing.T) {
	cases := []struct {
		name    string
		entries []entry
		path    string
	}{
		{"symlink", []entry{typed("unit/models/x.rk", tar.TypeSymlink)}, "unit/models/x.rk"},
		{"hardlink", []entry{typed("unit/models/x.rk", tar.TypeLink)}, "unit/models/x.rk"},
		{"char device", []entry{typed("unit/models/x.rk", tar.TypeChar)}, "unit/models/x.rk"},
		{"block device", []entry{typed("unit/models/x.rk", tar.TypeBlock)}, "unit/models/x.rk"},
		{"fifo", []entry{typed("unit/models/x.rk", tar.TypeFifo)}, "unit/models/x.rk"},
		{"dotdot", []entry{reg("unit/../x", []byte("x"))}, "unit/../x"},
		{"absolute", []entry{reg("/etc/x", []byte("x"))}, "/etc/x"},
		{"backslash", []entry{reg(`unit\x.rk`, []byte("x"))}, `unit\x.rk`},
		{"colon", []entry{reg("unit/a:b.rk", []byte("x"))}, "unit/a:b.rk"},
		{"upper case", []entry{reg("unit/Lead.rk", []byte("x"))}, "unit/Lead.rk"},
		{"stray top-level file", []entry{reg("unit/lead.rk", []byte("x"))}, "unit/lead.rk"},
		{"case collision", []entry{reg("unit/lead.rk", []byte("x")), reg("unit/LEAD.rk", []byte("x"))}, "unit/lead.rk"},
		{"duplicate", []entry{reg("unit/models/lead.rk", []byte("x")), reg("unit/models/lead.rk", []byte("x"))}, ""},
		{"depth 7", []entry{reg("unit/models/a/b/c/d/e.rk", []byte("x"))}, "unit/models/a/b/c/d/e.rk"},
		{"scripts folder", []entry{reg("unit/scripts/a.rk", []byte("x"))}, "unit/scripts/a.rk"},
		{"nested scripts folder", []entry{reg("unit/models/scripts/a.rk", []byte("x"))}, "unit/models/scripts/a.rk"},
		{"js", []entry{reg("unit/models/a.js", []byte("x"))}, "unit/models/a.js"},
		{"svg", []entry{reg("unit/a.svg", []byte("x"))}, "unit/a.svg"},
		{"unknown folder", []entry{reg("unit/x/a.rk", []byte("x"))}, "unit/x/a.rk"},
		{"outside unit", []entry{reg("rkpkg/extra.json", []byte("x"))}, "rkpkg/extra.json"},
		{"dot path", []entry{reg("unit/./models/a.rk", []byte("x"))}, "unit/./models/a.rk"},
		{"unit as a file, no slash", []entry{reg("unit", []byte("x"))}, "unit"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			if c.name == "duplicate" { // the real file twice: the second copy is the bad entry
				c.entries = []entry{reg("unit/models/lead.rk", f.files["unit/models/lead.rk"])}
			}
			entries := append(f.head(t), c.entries...)
			entries = append(entries, f.fileEntries()...)
			_, err := f.read(t, gzTar(t, entries))
			e := wantCode(t, err, pkg.CodeBadEntry)
			want := c.path
			if c.name == "case collision" {
				want = e.Path // either entry may be named; it must name one
				if want != "unit/lead.rk" && want != "unit/LEAD.rk" {
					t.Fatalf("Path = %q", e.Path)
				}
			}
			if c.name == "duplicate" {
				want = "unit/models/lead.rk"
			}
			if e.Path != want {
				t.Fatalf("Path = %q, want %q", e.Path, want)
			}
		})
	}
}

func TestReadRefusesSparse(t *testing.T) {
	f := newFixture(t)
	// Write a GNU-format regular entry, then turn it into a GNU sparse entry ('S') and fix the checksum.
	one := gzTarRaw(t, append(f.head(t), entry{hdr: tar.Header{Name: "unit/models/s.rk", Typeflag: tar.TypeReg, Mode: 0o644, Format: tar.FormatGNU}}), "unit/models/s.rk")
	_, err := f.read(t, one)
	if e := wantCode(t, err, pkg.CodeBadEntry); e.Path != "unit/models/s.rk" {
		t.Fatalf("refused for another reason: %v", e)
	}
}

// gzTarRaw is gzTar with the header of entry name rewritten to type 'S' (GNU sparse).
func gzTarRaw(t testing.TB, entries []entry, name string) []byte {
	t.Helper()
	return gzTarPatched(t, entries, name, func(blk []byte) { blk[156] = tar.TypeGNUSparse })
}

// gzTarPatched writes entries as a plain tar, applies patch to the header block of entry name, fixes its checksum
// and gzips the result: it emits headers that tar.Writer refuses to write.
func gzTarPatched(t testing.TB, entries []entry, name string, patch func(blk []byte)) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for _, e := range entries {
		h := e.hdr
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write(e.body)
	}
	tw.Close()
	b := raw.Bytes()
	found := false
	for off := 0; off+512 <= len(b); off += 512 {
		if string(bytes.TrimRight(b[off:off+100], "\x00")) != name {
			continue
		}
		found = true
		blk := b[off : off+512]
		patch(blk)
		copy(blk[148:156], "        ")
		sum := 0
		for _, c := range blk {
			sum += int(c)
		}
		copy(blk[148:156], fmt.Sprintf("%06o\x00 ", sum))
	}
	if !found {
		t.Fatalf("no header named %q", name)
	}
	return gzipBytes(t, b)
}

// renamed returns a regular entry written as stand-in and renamed to name in the raw header (same length).
func renamed(t testing.TB, f *fixture, stand, name string, rest []entry) []byte {
	t.Helper()
	entries := append(f.head(t), reg(stand, []byte("x")))
	entries = append(entries, rest...)
	return gzTarPatched(t, entries, stand, func(blk []byte) { copy(blk[0:100], name) })
}

func gzipBytes(t testing.TB, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	zw.Write(b)
	zw.Close()
	return out.Bytes()
}

func TestReadCaps(t *testing.T) {
	t.Run("archive", func(t *testing.T) {
		f := newFixture(t)
		for i := 0; i < 5; i++ {
			b := make([]byte, pkg.MaxFile)
			rand.Read(b)
			f.add("unit/print/r"+strconv.Itoa(i)+".txt", b)
		}
		b := f.pack(t)
		if len(b) <= pkg.MaxArchive {
			t.Fatalf("fixture is only %d bytes", len(b))
		}
		_, err := f.read(t, b)
		wantCode(t, err, pkg.CodeBadEntry)
	})
	t.Run("file", func(t *testing.T) {
		f := newFixture(t)
		f.add("unit/print/big.txt", make([]byte, pkg.MaxFile+1))
		_, err := f.read(t, f.pack(t))
		wantCode(t, err, pkg.CodeBadEntry)
	})
	t.Run("file hidden by a small header", func(t *testing.T) {
		f := newFixture(t)
		f.add("unit/print/big.txt", make([]byte, pkg.MaxFile+1))
		// The manifest lies too; the reader must still not read past the cap.
		for i := range f.m.Files {
			if f.m.Files[i].Path == "unit/print/big.txt" {
				f.m.Files[i].Size = 10
			}
		}
		f.m.Tree = pkg.TreeHash(f.m.Files)
		f.resign()
		_, err := f.read(t, f.pack(t))
		if err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("entries", func(t *testing.T) {
		// 1000 files, each in its own folder with a folder entry: the manifest is within the entry cap, the
		// archive is not, so the streaming count must stop it.
		f := newFixture(t)
		var extra []entry
		for i := 0; i < 1000; i++ {
			dir := fmt.Sprintf("unit/models/d%04d/", i)
			body := []byte("name: a\n")
			sum := sha256.Sum256(body)
			f.files[dir+"a.rk"] = body
			f.m.Files = append(f.m.Files, pkg.File{Path: dir + "a.rk", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))})
			extra = append(extra, entry{hdr: tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}}, reg(dir+"a.rk", body))
		}
		sort.Slice(f.m.Files, func(i, j int) bool { return f.m.Files[i].Path < f.m.Files[j].Path })
		f.m.Tree = pkg.TreeHash(f.m.Files)
		f.resign()
		entries := append(f.head(t), f.fileEntries()...)
		entries = append(entries, extra...)
		if len(entries) <= pkg.MaxEntries {
			t.Fatalf("only %d entries", len(entries))
		}
		_, n, _, err := pkg.ReadStats(bytes.NewReader(gzTar(t, entries)), f.opts())
		wantCode(t, err, pkg.CodeBadEntry)
		if n > pkg.MaxEntries+1 {
			t.Fatalf("opened %d entries", n)
		}
	})
	t.Run("manifest", func(t *testing.T) {
		f := newFixture(t)
		entries := f.head(t)
		entries[0] = reg("rkpkg/manifest.json", bytes.Repeat([]byte(" "), pkg.MaxManifest+1))
		_, err := f.read(t, gzTar(t, entries))
		if e := wantCode(t, err, pkg.CodeBadEntry); e.Path != "rkpkg/manifest.json" {
			t.Fatalf("Path = %q", e.Path)
		}
	})
}

func TestReadGzipBomb(t *testing.T) {
	check := func(t *testing.T, f *fixture, b []byte) {
		t.Helper()
		if len(b) > 100<<10 {
			t.Fatalf("bomb is %d bytes, want at most 100 KiB", len(b))
		}
		_, _, unpacked, err := pkg.ReadStats(bytes.NewReader(b), f.opts())
		wantCode(t, err, pkg.CodeBadEntry)
		if unpacked > pkg.MaxUnpacked+1 {
			t.Fatalf("read %d decompressed bytes, cap is %d", unpacked, pkg.MaxUnpacked)
		}
	}
	t.Run("declared files", func(t *testing.T) {
		f := newFixture(t)
		for i := 0; i < 17; i++ {
			f.add(fmt.Sprintf("unit/print/z%02d.txt", i), make([]byte, pkg.MaxFile))
		}
		check(t, f, f.pack(t))
	})
	t.Run("stream", func(t *testing.T) {
		// A valid signed package whose gzip stream goes on past the tar end with 40 MiB of zeros: only the
		// decompressed byte count can stop it.
		f := newFixture(t)
		var raw bytes.Buffer
		zw := gzip.NewWriter(&raw)
		zr, err := gzip.NewReader(bytes.NewReader(f.pack(t)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(zw, zr); err != nil {
			t.Fatal(err)
		}
		zw.Write(make([]byte, 40<<20))
		zw.Close()
		b := raw.Bytes()
		if _, _, unpacked, err := pkg.ReadStats(bytes.NewReader(b), f.opts()); err == nil || unpacked != pkg.MaxUnpacked+1 {
			t.Fatalf("stream bomb: unpacked %d, err %v", unpacked, err)
		}
		check(t, f, b)
	})
}

func TestReadOrder(t *testing.T) {
	f := newFixture(t)
	h := f.head(t)
	files := f.fileEntries()
	cases := map[string][]entry{
		"signatures first":   append([]entry{h[1], h[0]}, files...),
		"unit file second":   append([]entry{h[0], files[0], h[1]}, files[1:]...),
		"unit file first":    append([]entry{files[0], h[0], h[1]}, files[1:]...),
		"manifest only":      {h[0]},
		"empty archive":      {},
		"manifest as a dir":  append([]entry{{hdr: tar.Header{Name: "rkpkg/manifest.json/", Typeflag: tar.TypeDir}}, h[1]}, files...),
		"signatures symlink": append([]entry{h[0], typed("rkpkg/signatures.json", tar.TypeSymlink)}, files...),
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := f.read(t, gzTar(t, entries))
			wantCode(t, err, pkg.CodeBadEntry)
		})
	}
	t.Run("not gzip", func(t *testing.T) {
		_, err := f.read(t, []byte("not a package"))
		wantCode(t, err, pkg.CodeBadEntry)
	})
}

func TestReadUnsigned(t *testing.T) {
	f := newFixture(t)
	f.sigs = nil
	b := f.pack(t)
	_, err := f.read(t, b)
	wantCode(t, err, pkg.CodeUnsigned)
	o := f.opts()
	o.AllowUnsigned = true
	p, err := pkg.Read(bytes.NewReader(b), o)
	if err != nil {
		t.Fatalf("allow unsigned: %v", err)
	}
	if p.Signed || p.KeyID != "" {
		t.Fatalf("Signed = %v, KeyID = %q", p.Signed, p.KeyID)
	}
	// AllowUnsigned does not excuse a bad signature.
	f.resign()
	f.sigs[0].Sig = "AAAA" + f.sigs[0].Sig[4:]
	_, err = pkg.Read(bytes.NewReader(f.pack(t)), o)
	wantCode(t, err, pkg.CodeBadSignature)
}

func TestReadRefusesFileAsFolder(t *testing.T) {
	// tar.Writer will not write a regular file named with a trailing slash, so the header is patched.
	for stand, name := range map[string]string{"unit/models/x.shX": "unit/models/x.sh/", "unitX": "unit/"} {
		f := newFixture(t)
		_, err := f.read(t, renamed(t, f, stand, name, f.fileEntries()))
		if e := wantCode(t, err, pkg.CodeBadEntry); e.Path != name {
			t.Errorf("%s: Path = %q", name, e.Path)
		}
	}
	// The same file named in a signed manifest is refused too.
	f := newFixture(t)
	f.add("unit/models/x.sh/", []byte("x"))
	_, err := f.read(t, renamed(t, f, "unit/models/x.shX", "unit/models/x.sh/", f.fileEntries()[:0]))
	wantCode(t, err, pkg.CodeBadEntry)
}

func TestReadRefusesGhostFolder(t *testing.T) {
	f := newFixture(t)
	ghost := entry{hdr: tar.Header{Name: "unit/models/ghost.rk/", Typeflag: tar.TypeDir, Mode: 0o755}}
	entries := append(f.head(t), ghost)
	_, err := f.read(t, gzTar(t, append(entries, f.fileEntries()...)))
	if e := wantCode(t, err, pkg.CodeTampered); e.Path != "unit/models/ghost.rk/" {
		t.Fatalf("Path = %q", e.Path)
	}
	// Folder entries that are parents of manifest files are fine.
	entries = append(f.head(t), entry{hdr: tar.Header{Name: "unit/", Typeflag: tar.TypeDir, Mode: 0o755}},
		entry{hdr: tar.Header{Name: "unit/models/", Typeflag: tar.TypeDir, Mode: 0o755}})
	if _, err := f.read(t, gzTar(t, append(entries, f.fileEntries()...))); err != nil {
		t.Fatalf("parent folders: %v", err)
	}
}

func TestParseManifestRefusesFolderPaths(t *testing.T) {
	for _, p := range []string{"unit/models/x.sh/", "unit/", "unit"} {
		f := newFixture(t)
		f.add(p, []byte("x"))
		_, err := pkg.ParseManifest(f.m.Bytes())
		if e := wantCode(t, err, pkg.CodeBadEntry); e.Path != p {
			t.Errorf("%q: Path = %q", p, e.Path)
		}
	}
}

// A path that is a file and also a folder of another file cannot be extracted; the manifest is refused.
func TestParseManifestRefusesFileAsParent(t *testing.T) {
	f := newFixture(t)
	f.add("unit/models/a.rk", []byte("name: a\n"))
	f.add("unit/models/a.rk/b.rk", []byte("name: b\n"))
	_, err := pkg.ParseManifest(f.m.Bytes())
	if e := wantCode(t, err, pkg.CodeBadEntry); e.Path != "unit/models/a.rk" {
		t.Errorf("Path = %q", e.Path)
	}
}

func TestReadExpectRequired(t *testing.T) {
	f := newFixture(t)
	b := f.pack(t)
	full := f.opts().Expect
	for name, e := range map[string]pkg.Expect{
		"none":                 {},
		"no kind":              {Name: full.Name, Version: full.Version, Tree: full.Tree},
		"no version":           {Name: full.Name, Kind: full.Kind, Tree: full.Tree},
		"no tree":              {Name: full.Name, Kind: full.Kind, Version: full.Version},
		"other name":           {Name: "crm", Kind: full.Kind, Version: full.Version, Tree: full.Tree},
		"local, no name":       {Local: true},
		"local, other version": {Name: full.Name, Version: "9.9.9", Local: true},
	} {
		_, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: e})
		if pkg.CodeOf(err) != pkg.CodeMismatch {
			t.Errorf("%s: want package_mismatch, got %v", name, err)
		}
	}
	if _, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: pkg.Expect{Name: "pipeline", Local: true}}); err != nil {
		t.Fatalf("local dev check: %v", err)
	}
}

func TestCheckPathCaseCollision(t *testing.T) {
	seen := map[string]string{}
	if err := pkg.CheckPath("unit/README.md", false, seen); err != nil {
		t.Fatalf("README.md: %v", err)
	}
	if err := pkg.CheckPath("unit/readme.md", false, seen); err == nil {
		t.Fatal("readme.md after README.md accepted")
	}
	for _, c := range []struct {
		p     string
		isDir bool
		ok    bool
	}{
		{"unit/models/a\x00.rk", false, false},
		{"unit/models", true, true},
		{"unit/models/", true, false},
		{"unit", true, true},
		{"unit", false, false},
		{"unit/", false, false},
		{"unit/models/x.sh/", false, false},
		{"unit/models/x.sh", true, true}, // a folder name has no extension rule; a ghost folder is refused by Read
		{"unit/models/a/b/c/d.rk", false, true},
		{"unit/module.rk", true, false},
		{"unit/patches/pisah_nama.rk", false, true}, // data patches (contract 0134 §1)
		{"unit/patches", true, true},
		{"unit/patches/a.js", false, false},
		{"unit/tests/posting_faktur.rk", false, true}, // app tests travel with the unit (contract 0137)
		{"unit/tests", true, true},
		{"unit/tests/day_one.py", false, false},
	} {
		err := pkg.CheckPath(c.p, c.isDir, map[string]string{})
		if (err == nil) != c.ok {
			t.Errorf("%q dir=%v: err %v", c.p, c.isDir, err)
		}
	}
	seen = map[string]string{"unit/models/lead.rk": "unit/models/LEAD.rk"}
	err := pkg.CheckPath("unit/models/lead.rk", false, seen)
	wantCode(t, err, pkg.CodeBadEntry)
}
