// Package pkgtest builds and signs .rkpkg packages for other packages' tests.
package pkgtest

import (
	"crypto/ed25519"
	"crypto/rand"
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
	m, files, err := pkg.Build(srcDir, pkg.Built{Repo: "rangka-os/rangka-apps", Commit: "test", At: BuiltAt})
	if err != nil {
		t.Fatalf("build %s: %v", srcDir, err)
	}
	m.Built.Tag = m.Name + "-v" + m.Version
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
