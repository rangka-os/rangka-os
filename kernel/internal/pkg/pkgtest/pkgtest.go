// Package pkgtest builds and signs .rkpkg packages for other packages' tests.
package pkgtest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

// Signer is a test signing key that the package verifier trusts for the length of one test.
type Signer struct {
	KeyID string
	Priv  ed25519.PrivateKey
}

// Keys makes a fresh key the only trusted one (pkg.SetKeysForTest) and restores the compiled keys on cleanup.
func Keys(t testing.TB) *Signer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &Signer{KeyID: "rk-test", Priv: priv}
	t.Cleanup(pkg.SetKeysForTest([]pkg.Key{{ID: s.KeyID, Pub: pub}}, nil))
	return s
}

// BuiltAt is the build time every test package records.
var BuiltAt = time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)

// BuildFile builds srcDir, signs it with s and writes outDir/<name>-<version>.rkpkg.
func (s *Signer) BuildFile(t testing.TB, srcDir, outDir string) (path string, m *pkg.Manifest) {
	t.Helper()
	return s.buildFile(t, srcDir, outDir, nil)
}

func (s *Signer) buildFile(t testing.TB, srcDir, outDir string, edit func(*pkg.Manifest)) (path string, m *pkg.Manifest) {
	t.Helper()
	m, files, err := pkg.Build(srcDir, pkg.Built{Repo: "rangka-os/rangka-apps", Commit: "test", At: BuiltAt})
	if err != nil {
		t.Fatalf("build %s: %v", srcDir, err)
	}
	m.Built.Tag = m.Name + "-v" + m.Version
	if edit != nil {
		edit(m)
	}
	mb := m.Bytes()
	sig := pkg.Sign(pkg.PackagePrefix, mb, s.KeyID, s.Priv)
	path = filepath.Join(outDir, m.Name+"-"+m.Version+".rkpkg")
	fh, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if err := pkg.Pack(fh, mb, []pkg.Signature{sig}, files); err != nil {
		t.Fatalf("pack %s: %v", path, err)
	}
	return path, m
}

// NewCache returns a cache in a temp folder whose read-only folders are made writable again on cleanup, so the
// test's TempDir can be removed.
func NewCache(t testing.TB) *pkg.Cache {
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

// Put builds srcDir, signs it with s, stores it in c and returns its lock entry (source index).
func (s *Signer) Put(t testing.TB, c *pkg.Cache, srcDir string) (name string, u pkg.LockUnit) {
	t.Helper()
	return s.PutWith(t, c, srcDir, nil)
}

// PutWith is Put with the built manifest edited before it is signed, for fields Build does not fill (changelog).
func (s *Signer) PutWith(t testing.TB, c *pkg.Cache, srcDir string, edit func(*pkg.Manifest)) (name string, u pkg.LockUnit) {
	t.Helper()
	fn, m := s.buildFile(t, srcDir, t.TempDir(), edit)
	return put(t, c, fn, pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Kind: m.Kind, Version: m.Version, Tree: m.Tree}})
}

// PutUnsigned builds srcDir without a signature, stores it in c and returns its lock entry (source local,
// signed: false), as the CLI's dev mode would.
func PutUnsigned(t testing.TB, c *pkg.Cache, srcDir string) (name string, u pkg.LockUnit) {
	t.Helper()
	m, files, err := pkg.Build(srcDir, pkg.Built{Repo: "local", Commit: "test", At: BuiltAt})
	if err != nil {
		t.Fatalf("build %s: %v", srcDir, err)
	}
	fn := filepath.Join(t.TempDir(), m.Name+"-"+m.Version+".rkpkg")
	fh, err := os.Create(fn)
	if err != nil {
		t.Fatal(err)
	}
	if err := pkg.Pack(fh, m.Bytes(), nil, files); err != nil {
		t.Fatalf("pack %s: %v", fn, err)
	}
	fh.Close()
	return put(t, c, fn, pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Local: true}, AllowUnsigned: true})
}

func put(t testing.TB, c *pkg.Cache, fn string, o pkg.ReadOpts) (string, pkg.LockUnit) {
	t.Helper()
	b, err := os.ReadFile(fn)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pkg.Read(bytes.NewReader(b), o)
	if err != nil {
		t.Fatalf("read %s: %v", fn, err)
	}
	if _, err := c.Put(p, b); err != nil {
		t.Fatalf("put %s: %v", fn, err)
	}
	m := p.Manifest
	u := pkg.LockUnit{Kind: m.Kind, Version: m.Version, Tree: m.Tree, Manifest: m.Digest, Source: pkg.SourceIndex, Key: p.KeyID}
	if !p.Signed {
		no := false
		u.Source, u.Key, u.Signed = pkg.SourceLocal, "", &no
	}
	return m.Name, u
}
