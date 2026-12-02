package pkg_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

var built = pkg.Built{Repo: "rangka-os/rangka-apps", Tag: "pipeline-v1.0.0", Commit: "abc123", At: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)}

// srcUnit writes a small module source tree and returns its directory.
func srcUnit(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "module.rk", "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/module.json\n"+
		"name: pipeline\nversion: 1.0.0\ntitle: {id: Pipa, en: Pipeline}\nrequires: {rangka: '>=0.5', contacts: ^1.0}\nhooks: [stock.post_moves]\n")
	write(t, dir, "models/lead.rk", "name: lead\nfields:\n  title: {type: data}\n")
	write(t, dir, "models/deal.rk", "name: deal\nfields:\n  amount: {type: currency}\n")
	write(t, dir, "flows/notify.rk", "name: notify\n")
	write(t, dir, "print/deal.html", "<p>{{ name }}</p>\n")
	write(t, dir, "README.md", "# Pipeline\n")
	write(t, dir, "data_steps.rk", "data_steps:\n  - {id: lead_title, since: 1.0.0, rename_field: {model: lead, from: subject, to: title}}\n")
	return dir
}

func write(t testing.TB, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture is a built, signed package's parts, ready to be packed whole or bent.
type fixture struct {
	s     *pkgtest.Signer
	m     *pkg.Manifest
	mb    []byte
	sigs  []pkg.Signature
	files map[string][]byte
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	s := pkgtest.Keys(t)
	return buildFixture(t, s, srcUnit(t))
}

func buildFixture(t testing.TB, s *pkgtest.Signer, dir string) *fixture {
	t.Helper()
	m, files, err := pkg.Build(dir, built)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	f := &fixture{s: s, m: m, files: files}
	f.resign()
	return f
}

// resign recomputes the manifest bytes and signs them with the fixture's key.
func (f *fixture) resign() {
	f.mb = f.m.Bytes()
	f.sigs = []pkg.Signature{pkg.Sign(pkg.PackagePrefix, f.mb, f.s.KeyID, f.s.Priv)}
}

// pack writes f.mb, f.sigs and every file in f.files (sorted) with no consistency checks, so a test can pack a
// package that pkg.Pack would refuse.
func (f *fixture) pack(t testing.TB) []byte {
	t.Helper()
	entries := f.head(t)
	names := make([]string, 0, len(f.files))
	for n := range f.files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		entries = append(entries, reg(n, f.files[n]))
	}
	return gzTar(t, entries)
}

// opts expects exactly the fixture's current manifest.
func (f *fixture) opts() pkg.ReadOpts {
	return pkg.ReadOpts{Expect: pkg.Expect{Name: f.m.Name, Kind: f.m.Kind, Version: f.m.Version, Tree: f.m.Tree}}
}

func (f *fixture) read(t testing.TB, b []byte) (*pkg.Package, error) {
	t.Helper()
	return pkg.Read(bytes.NewReader(b), f.opts())
}

// head returns the two leading entries (manifest, signatures) as raw entries.
func (f *fixture) head(t testing.TB) []entry {
	t.Helper()
	sb, err := json.Marshal(f.sigs)
	if err != nil {
		t.Fatal(err)
	}
	return []entry{reg("rkpkg/manifest.json", f.mb), reg("rkpkg/signatures.json", sb)}
}

type entry struct {
	hdr  tar.Header
	body []byte
}

func reg(name string, body []byte) entry {
	return entry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}, body: body}
}

func typed(name string, flag byte) entry {
	h := tar.Header{Name: name, Typeflag: flag, Mode: 0o644}
	switch flag {
	case tar.TypeSymlink, tar.TypeLink:
		h.Linkname = "/etc/passwd"
	}
	return entry{hdr: h}
}

// gzTar writes entries as a gzip'd tar, with no checks: it can emit any bad entry on purpose.
func gzTar(t testing.TB, entries []entry) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := e.hdr
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("header %q: %v", h.Name, err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// fileEntries returns the fixture's files as entries in manifest order.
func (f *fixture) fileEntries() []entry {
	var out []entry
	for _, mf := range f.m.Files {
		out = append(out, reg(mf.Path, f.files[mf.Path]))
	}
	return out
}

func wantCode(t testing.TB, err error, code string) *pkg.Error {
	t.Helper()
	var pe *pkg.Error
	if !errors.As(err, &pe) {
		t.Fatalf("want %s, got %v", code, err)
	}
	if pe.Code != code {
		t.Fatalf("want %s, got %s (%v)", code, pe.Code, pe)
	}
	return pe
}

func newKey(t testing.TB, id string) (pkg.Key, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pkg.Key{ID: id, Pub: pub}, priv
}
