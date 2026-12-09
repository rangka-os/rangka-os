// Package pkgtest builds and signs .rkpkg packages for other packages' tests.
package pkgtest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// Catalog is a signed index and its archives served over TLS, counting requests, for tests of code that plans
// against an index (contract 0004 §2).
type Catalog struct {
	t     testing.TB
	s     *Signer
	Srv   *httptest.Server
	mu    sync.Mutex
	files map[string][]byte
	hits  int
	Index pkg.Index
}

// NewCatalog starts an empty catalogue at serial 1.
func (s *Signer) NewCatalog(t testing.TB) *Catalog {
	t.Helper()
	c := &Catalog{t: t, s: s, files: map[string][]byte{}, Index: pkg.Index{Serial: 1, GeneratedAt: BuiltAt, Units: map[string]pkg.IndexUnit{}}}
	c.Srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits++
		b, ok := c.files[r.URL.Path]
		c.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(c.Srv.Close)
	return c
}

// URL is the catalogue's index.json URL.
func (c *Catalog) URL() string { return c.Srv.URL + "/index.json" }

// Requests is how many requests the catalogue has answered.
func (c *Catalog) Requests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

// Add builds srcDir (edit may change the manifest before signing), serves the archive and lists it in the index.
func (c *Catalog) Add(srcDir string, edit func(*pkg.Manifest)) *pkg.Manifest {
	c.t.Helper()
	fn, m := c.s.buildFile(c.t, srcDir, c.t.TempDir(), edit)
	b, err := os.ReadFile(fn)
	if err != nil {
		c.t.Fatal(err)
	}
	p, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Kind: m.Kind, Version: m.Version, Tree: m.Tree}})
	if err != nil {
		c.t.Fatalf("read %s: %v", fn, err)
	}
	path := "/" + m.Name + "-" + m.Version + ".rkpkg"
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[path] = b
	u := c.Index.Units[m.Name]
	u.Kind = m.Kind
	u.Versions = append(u.Versions, pkg.IndexVersion{Version: m.Version, URL: c.Srv.URL + path, SHA256: p.SHA256,
		Size: int64(len(b)), Tree: m.Tree, Rangka: p.Manifest.Rangka, Requires: p.Manifest.Requires, Signatures: p.Signatures})
	c.Index.Units[m.Name] = u
	return p.Manifest
}

// Yank marks name@version yanked in the index (Publish to serve it).
func (c *Catalog) Yank(name, version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.Index.Units[name]
	for i := range u.Versions {
		if u.Versions[i].Version == version {
			u.Versions[i].Yanked = true
		}
	}
	c.Index.Units[name] = u
}

// Publish signs and serves the current index.
func (c *Catalog) Publish() {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	body, err := json.Marshal(c.Index)
	if err != nil {
		c.t.Fatal(err)
	}
	sig, err := json.Marshal([]pkg.Signature{pkg.Sign(pkg.IndexPrefix, body, c.s.KeyID, c.s.Priv)})
	if err != nil {
		c.t.Fatal(err)
	}
	c.files["/index.json"], c.files["/index.sig"] = body, sig
}

// Sources reads this catalogue into cache, trusting its TLS certificate.
func (c *Catalog) Sources(cache *pkg.Cache) *pkg.Sources {
	return &pkg.Sources{Cache: cache, IndexURL: c.URL(), Client: c.Srv.Client()}
}

// Bundle makes this catalogue the official index and its archives and current index the bundled packages, until
// the test ends (pkg.SetBundleForTest), so Ensure answers source bundled for every version it lists.
func (c *Catalog) Bundle() {
	c.t.Helper()
	c.mu.Lock()
	files := map[string][]byte{}
	for p, b := range c.files {
		if strings.HasSuffix(p, ".rkpkg") {
			files[strings.TrimPrefix(p, "/")] = b
		}
	}
	body, sig := c.files["/index.json"], c.files["/index.sig"]
	c.mu.Unlock()
	if body == nil {
		c.t.Fatal("pkgtest: Bundle before Publish")
	}
	c.t.Cleanup(pkg.SetBundleForTest(files, body, sig, c.URL()))
}
