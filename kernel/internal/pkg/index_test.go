package pkg_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

// catalog is an index and its archives served over TLS, counting every request.
type catalog struct {
	t     *testing.T
	s     *pkgtest.Signer
	srv   *httptest.Server
	mu    sync.Mutex
	files map[string][]byte // URL path → body
	hits  map[string]int
	idx   pkg.Index
}

func newCatalog(t *testing.T, s *pkgtest.Signer) *catalog {
	t.Helper()
	c := &catalog{t: t, s: s, files: map[string][]byte{}, hits: map[string]int{},
		idx: pkg.Index{Serial: 412, GeneratedAt: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC), Units: map[string]pkg.IndexUnit{}}}
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits[r.URL.Path]++
		b, ok := c.files[r.URL.Path]
		c.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *catalog) requests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.hits {
		n += v
	}
	return n
}

func (c *catalog) hit(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[path]
}

func (c *catalog) serve(path string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[path] = b
}

func (c *catalog) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hits = map[string]int{}
}

// add serves p's archive and lists it in the index.
func (c *catalog) add(p *pkg.Package, archive []byte) pkg.IndexVersion {
	m := p.Manifest
	name := "/" + m.Name + "-" + m.Version + ".rkpkg"
	c.mu.Lock()
	c.files[name] = archive
	c.mu.Unlock()
	v := indexVersion(p, archive, c.srv.URL+name)
	u := c.idx.Units[m.Name]
	u.Kind = m.Kind
	u.Versions = append(u.Versions, v)
	c.idx.Units[m.Name] = u
	return v
}

func indexVersion(p *pkg.Package, archive []byte, url string) pkg.IndexVersion {
	m := p.Manifest
	return pkg.IndexVersion{Version: m.Version, URL: url, SHA256: p.SHA256, Size: int64(len(archive)), Tree: m.Tree,
		Rangka: m.Rangka, Requires: m.Requires, Signatures: p.Signatures}
}

// publish serves the current index and its signature.
func (c *catalog) publish() {
	body, sig := signIndex(c.t, c.s, &c.idx, pkg.IndexPrefix)
	c.mu.Lock()
	c.files["/index.json"], c.files["/index.sig"] = body, sig
	c.mu.Unlock()
}

func (c *catalog) sources(cache *pkg.Cache) *pkg.Sources {
	return &pkg.Sources{Cache: cache, IndexURL: c.srv.URL + "/index.json", Client: c.srv.Client()}
}

func signIndex(t testing.TB, s *pkgtest.Signer, idx *pkg.Index, prefix string) (body, sig []byte) {
	t.Helper()
	body, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	sig, err = json.Marshal([]pkg.Signature{pkg.Sign(prefix, body, s.KeyID, s.Priv)})
	if err != nil {
		t.Fatal(err)
	}
	return body, sig
}

// noBundle makes bundle.Packages() empty for the test.
func noBundle(t *testing.T) {
	t.Cleanup(pkg.SetBundled(func() (map[string][]byte, []byte, []byte) { return nil, nil, nil }))
}

func TestParseIndexSignature(t *testing.T) {
	s := pkgtest.Keys(t)
	idx := &pkg.Index{Serial: 7, Units: map[string]pkg.IndexUnit{"crm": {Kind: "app", Versions: []pkg.IndexVersion{{
		Version: "0.2.0", URL: "https://example.test/crm-0.2.0.rkpkg", SHA256: strings.Repeat("a", 64), Size: 10,
		Tree: "sha256:" + strings.Repeat("b", 64), Requires: map[string]string{"contacts": "^1.3"}}}}}}
	body, sig := signIndex(t, s, idx, pkg.IndexPrefix)
	got, err := pkg.ParseIndex(body, sig, nil)
	if err != nil {
		t.Fatalf("valid index: %v", err)
	}
	if got.Serial != 7 || got.Units["crm"].Versions[0].Requires["contacts"] != "^1.3" {
		t.Fatalf("parsed %+v", got)
	}
	changed := bytes.Replace(body, []byte(`"serial":7`), []byte(`"serial":8`), 1)
	_, err = pkg.ParseIndex(changed, sig, nil)
	wantCode(t, err, pkg.CodeBadSignature)
	_, psig := signIndex(t, s, idx, pkg.PackagePrefix)
	_, err = pkg.ParseIndex(body, psig, nil)
	wantCode(t, err, pkg.CodeBadSignature)
	// A version whose range the kernel cannot read is skipped (logged); the rest of the index stays usable.
	bad := *idx
	bad.Units = map[string]pkg.IndexUnit{"crm": {Kind: "app", Versions: []pkg.IndexVersion{idx.Units["crm"].Versions[0]}}}
	bad.Units["crm"].Versions[0].Requires = map[string]string{"contacts": "~1.3"}
	good := idx.Units["crm"].Versions[0]
	good.Version = "0.3.0"
	u := bad.Units["crm"]
	u.Versions = append(u.Versions, good)
	bad.Units["crm"] = u
	bb, bs := signIndex(t, s, &bad, pkg.IndexPrefix)
	parsed, err := pkg.ParseIndex(bb, bs, nil)
	if err != nil {
		t.Fatalf("an unsupported range must skip its version, not refuse the index: %v", err)
	}
	if vs := parsed.Units["crm"].Versions; len(vs) != 1 || vs[0].Version != "0.3.0" {
		t.Fatalf("versions after skipping: %+v", vs)
	}
	// A private catalogue key from system.rk verifies too.
	k, priv := newKey(t, "site-1")
	_, err = pkg.ParseIndex(body, sigBy(t, body, "site-1", priv), []pkg.Key{k})
	if err != nil {
		t.Fatalf("extra key: %v", err)
	}
}

func sigBy(t testing.TB, body []byte, id string, priv []byte) []byte {
	t.Helper()
	b, err := json.Marshal([]pkg.Signature{pkg.Sign(pkg.IndexPrefix, body, id, priv)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRefreshSerialReplay(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	cat := newCatalog(t, s)
	cat.publish()
	src := cat.sources(newCache(t))
	idx, err := src.Refresh(context.Background())
	if err != nil || idx.Serial != 412 {
		t.Fatalf("Refresh 412: %v", err)
	}
	stateDir := src.IndexDir()
	if filepath.Dir(stateDir) != filepath.Join(src.Cache.Dir, "index") || len(filepath.Base(stateDir)) != 12 {
		t.Fatalf("index state dir %s", stateDir)
	}
	serial := filepath.Join(stateDir, "serial")
	// The body and its signature are one file, replaced in one rename.
	names := dirNames(t, stateDir)
	if strings.Join(names, ",") != ".lock,current.json,serial" {
		t.Fatalf("index folder holds %v", names)
	}
	if b, err := os.ReadFile(serial); err != nil || strings.TrimSpace(string(b)) != "412" {
		t.Fatalf("serial file %q, %v", b, err)
	}
	cat.idx.Serial = 411
	cat.publish()
	_, err = src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeTampered)
	if got, err := src.Index(); err != nil || got.Serial != 412 {
		t.Fatalf("cached index after replay: %v", err)
	}
	cat.idx.Serial = 412
	cat.publish()
	if _, err := src.Refresh(context.Background()); err != nil {
		t.Fatalf("412 again: %v", err)
	}
	if b, _ := os.ReadFile(serial); strings.TrimSpace(string(b)) != "412" {
		t.Fatalf("serial file %q", b)
	}
}

func TestRefreshHTTPSOnly(t *testing.T) {
	pkgtest.Keys(t)
	noBundle(t)
	hits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer plain.Close()
	src := &pkg.Sources{Cache: newCache(t), IndexURL: plain.URL + "/index.json", Client: plain.Client()}
	_, err := src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeFetch)
	if hits != 0 {
		t.Fatalf("%d requests to an http:// index", hits)
	}
}

func TestRefreshSizeCap(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	cat := newCatalog(t, s)
	cat.publish()
	cat.serve("/index.json", bytes.Repeat([]byte(" "), 4<<20+1))
	src := cat.sources(newCache(t))
	_, err := src.Refresh(context.Background())
	pe := wantCode(t, err, pkg.CodeFetch)
	if !strings.Contains(pe.Msg, "lebih dari") {
		t.Fatalf("message %q", pe.Msg)
	}
	if _, err := os.Stat(filepath.Join(src.IndexDir(), "serial")); err == nil {
		t.Fatal("serial stored for a refused index")
	}
}

func TestRefreshUnreachable(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	cat := newCatalog(t, s)
	src := cat.sources(newCache(t))
	cat.srv.Close()
	_, err := src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeFetch)
	// A 404 is unavailable too.
	cat2 := newCatalog(t, s)
	_, err = cat2.sources(newCache(t)).Refresh(context.Background())
	wantCode(t, err, pkg.CodeFetch)
}

func TestRefreshRequestOnly(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	cat := newCatalog(t, s)
	cat.publish()
	src := cat.sources(newCache(t))
	src.RequestOnly = true
	_, err := src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeFetch)
	if cat.requests() != 0 {
		t.Fatal("request-only refresh made a request")
	}
}

func TestEnsureOrder(t *testing.T) {
	s := pkgtest.Keys(t)
	p1, a1 := crmPackage(t, s, "0.1.0")
	p2, a2 := crmPackage(t, s, "0.2.0")
	p3, a3 := crmPackage(t, s, "0.3.0")
	cat := newCatalog(t, s)
	cat.add(p1, a1)
	cat.add(p2, a2)
	cat.add(p3, a3)
	cat.publish()
	t.Cleanup(pkg.SetOfficialIndexURL(cat.srv.URL + "/index.json")) // the bundle belongs to this (official) catalogue

	// The bundle carries 0.1.0 and an index listing only it.
	bidx := pkg.Index{Serial: 400, Units: map[string]pkg.IndexUnit{"crm": {Kind: "module",
		Versions: []pkg.IndexVersion{indexVersion(p1, a1, cat.srv.URL+"/crm-0.1.0.rkpkg")}}}}
	bbody, bsig := signIndex(t, s, &bidx, pkg.IndexPrefix)
	t.Cleanup(pkg.SetBundled(func() (map[string][]byte, []byte, []byte) {
		return map[string][]byte{"crm-0.1.0.rkpkg": a1}, bbody, bsig
	}))

	cache := newCache(t)
	if _, err := cache.Put(p3, a3); err != nil {
		t.Fatal(err)
	}
	src := cat.sources(cache)
	ctx := context.Background()

	m, u, err := src.Ensure(ctx, "crm", "0.3.0")
	if err != nil || m.Version != "0.3.0" || u.Tree != p3.Manifest.Tree || u.Source != pkg.SourceIndex || u.Key != s.KeyID ||
		u.Manifest != p3.Manifest.Digest {
		t.Fatalf("cached 0.3.0: %+v, %v", u, err)
	}
	if n := cat.requests(); n != 0 {
		t.Fatalf("cached version made %d requests", n)
	}

	m, u, err = src.Ensure(ctx, "crm", "0.1.0")
	if err != nil || m.Version != "0.1.0" || u.Source != pkg.SourceBundled || u.Kind != "module" || u.Tree != p1.Manifest.Tree ||
		u.Manifest != p1.Manifest.Digest {
		t.Fatalf("bundled 0.1.0: %+v, %v", u, err)
	}
	if n := cat.requests(); n != 0 {
		t.Fatalf("bundled version made %d requests", n)
	}
	if _, _, err := cache.Check("crm", u); err != nil {
		t.Fatalf("bundled version not cached: %v", err)
	}

	m, u, err = src.Ensure(ctx, "crm", "0.2.0")
	if err != nil || m.Version != "0.2.0" || u.Source != pkg.SourceIndex || u.Tree != p2.Manifest.Tree ||
		u.Manifest != p2.Manifest.Digest || u.Key != s.KeyID {
		t.Fatalf("index 0.2.0: %+v, %v", u, err)
	}
	if cat.hit("/crm-0.2.0.rkpkg") != 1 || cat.hit("/index.json") != 1 || cat.hit("/index.sig") != 1 {
		t.Fatalf("hits: archive %d, index %d", cat.hit("/crm-0.2.0.rkpkg"), cat.hit("/index.json"))
	}
	if _, _, err := cache.Check("crm", u); err != nil {
		t.Fatalf("downloaded version not cached: %v", err)
	}
	sum := sha256.Sum256(a2)
	ar := filepath.Join(cache.Dir, "archives", "crm-0.2.0-"+hex.EncodeToString(sum[:])[:12]+".rkpkg")
	if _, err := os.Stat(ar); err != nil {
		t.Fatalf("archive not stored: %v", err)
	}

	// Again: now from the cache, no request.
	cat.reset()
	if _, u, err := src.Ensure(ctx, "crm", "0.2.0"); err != nil || u.Source != pkg.SourceIndex {
		t.Fatalf("second Ensure: %+v, %v", u, err)
	}
	if n := cat.requests(); n != 0 {
		t.Fatalf("second Ensure made %d requests", n)
	}

	// Every returned entry is a valid lock entry.
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{"crm": u}}
	if err := l.Validate(); err != nil {
		t.Fatalf("lock entry from Ensure: %v", err)
	}

	// Not anywhere, online: package_missing after one refresh.
	_, _, err = src.Ensure(ctx, "crm", "9.9.9")
	wantCode(t, err, pkg.CodeMissing)
}

func TestEnsureOffline(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	p, a := crmPackage(t, s, "0.2.0")
	cat := newCatalog(t, s)
	cat.add(p, a)
	cat.publish()
	src := cat.sources(newCache(t))
	src.Offline = true
	_, _, err := src.Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeNotCached)
	if n := cat.requests(); n != 0 {
		t.Fatalf("offline Ensure made %d requests", n)
	}
	// Request-only is offline too.
	src.Offline, src.RequestOnly = false, true
	_, _, err = src.Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeNotCached)
	if n := cat.requests(); n != 0 {
		t.Fatalf("request-only Ensure made %d requests", n)
	}
}

func TestEnsureArchiveShaMismatch(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	p, a := crmPackage(t, s, "0.2.0")
	_, other := crmPackage(t, s, "0.1.0")
	cat := newCatalog(t, s)
	cat.add(p, a)
	cat.serve("/crm-0.2.0.rkpkg", other)
	cat.publish()
	cache := newCache(t)
	src := cat.sources(cache)
	_, _, err := src.Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeTampered)
	// The index was fetched by this call: no second try.
	if n := cat.hit("/crm-0.2.0.rkpkg"); n != 1 {
		t.Fatalf("archive fetched %d times, want 1", n)
	}
	// With an index cached before: one refresh and one retry, then the same refusal.
	cat.reset()
	_, _, err = src.Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeTampered)
	if cat.hit("/crm-0.2.0.rkpkg") != 2 || cat.hit("/index.json") != 1 {
		t.Fatalf("archive fetched %d times, index %d; want 2 and 1", cat.hit("/crm-0.2.0.rkpkg"), cat.hit("/index.json"))
	}
	if _, err := os.Stat(filepath.Join(cache.Dir, "units", "crm", "0.2.0-"+tree12(p.Manifest.Tree))); err == nil {
		t.Fatal("tampered archive was cached")
	}
}

func TestIndexURLFor(t *testing.T) {
	t.Setenv("RANGKA_PACKAGE_INDEX", "")
	if got, _ := pkg.IndexURLFor(""); got != pkg.DefaultIndexURL {
		t.Fatalf("default = %s", got)
	}
	if got, _ := pkg.IndexURLFor("https://site.test/index.json"); got != "https://site.test/index.json" {
		t.Fatalf("system.rk = %s", got)
	}
	t.Setenv("RANGKA_PACKAGE_INDEX", "https://env.test/index.json")
	if got, _ := pkg.IndexURLFor("https://site.test/index.json"); got != "https://env.test/index.json" {
		t.Fatalf("env = %s", got)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// bundleIndex makes the bundle carry an index with this serial (and the given archives).
func bundleIndex(t *testing.T, s *pkgtest.Signer, idx pkg.Index, files map[string][]byte) {
	t.Helper()
	body, sig := signIndex(t, s, &idx, pkg.IndexPrefix)
	t.Cleanup(pkg.SetBundled(func() (map[string][]byte, []byte, []byte) { return files, body, sig }))
}

// The bundled index's serial is a floor too, and Index() prefers whichever of cached and bundled is newer.
func TestRefreshBundledFloor(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	cat := newCatalog(t, s)
	t.Cleanup(pkg.SetOfficialIndexURL(cat.srv.URL + "/index.json")) // the bundled index is this catalogue's
	cat.publish()                                                   // serial 412
	src := cat.sources(newCache(t))
	if _, err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	bundleIndex(t, s, pkg.Index{Serial: 500, Units: map[string]pkg.IndexUnit{}}, nil)
	if idx, err := src.Index(); err != nil || idx.Serial != 500 {
		t.Fatalf("Index() = %v, %v; want the bundled 500", idx, err)
	}
	_, err := src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeTampered)

	// A first fetch on a fresh cache is held to the bundled serial as well.
	_, err = cat.sources(newCache(t)).Refresh(context.Background())
	wantCode(t, err, pkg.CodeTampered)
}

// A corrupt (or torn) cached index is logged and skipped: the bundled one is used, and the serial floor stays.
func TestIndexCorruptFallsBack(t *testing.T) {
	s := pkgtest.Keys(t)
	p1, a1 := crmPackage(t, s, "0.1.0")
	noBundle(t)
	cat := newCatalog(t, s)
	t.Cleanup(pkg.SetOfficialIndexURL(cat.srv.URL + "/index.json")) // the bundled index is this catalogue's
	cat.publish()
	cache := newCache(t)
	src := cat.sources(cache)
	if _, err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cur := filepath.Join(src.IndexDir(), "current.json")
	os.Chmod(cur, 0o644)
	if err := os.WriteFile(cur, []byte(`{"sig": [], "body": "dG9ybg`), 0o644); err != nil {
		t.Fatal(err)
	}
	bidx := pkg.Index{Serial: 400, Units: map[string]pkg.IndexUnit{"crm": {Kind: "module",
		Versions: []pkg.IndexVersion{indexVersion(p1, a1, cat.srv.URL+"/crm-0.1.0.rkpkg")}}}}
	bundleIndex(t, s, bidx, map[string][]byte{"crm-0.1.0.rkpkg": a1})
	idx, err := src.Index()
	if err != nil || idx.Serial != 400 {
		t.Fatalf("Index() with a corrupt cache = %v, %v; want the bundled 400", idx, err)
	}
	src.Offline = true
	if _, u, err := src.Ensure(context.Background(), "crm", "0.1.0"); err != nil || u.Source != pkg.SourceBundled {
		t.Fatalf("Ensure with a corrupt cached index: %+v, %v", u, err)
	}
	src.Offline = false
	cat.idx.Serial = 411
	cat.publish()
	_, err = src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeTampered) // the serial file still holds 412
	cat.idx.Serial = 413
	cat.publish()
	if idx, err := src.Refresh(context.Background()); err != nil || idx.Serial != 413 {
		t.Fatalf("Refresh 413 repairs the cache: %v", err)
	}
	if idx, err := src.Index(); err != nil || idx.Serial != 413 {
		t.Fatalf("Index() after repair: %v", err)
	}
}

func TestRefreshRedirectToHTTP(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	var mu sync.Mutex
	hits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer plain.Close()
	cat := newCatalog(t, s)
	redir := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/index.json", http.StatusFound))
	defer redir.Close()
	src := &pkg.Sources{Cache: newCache(t), IndexURL: redir.URL + "/index.json", Client: cat.srv.Client()}
	src.Client = redir.Client()
	_, err := src.Refresh(context.Background())
	wantCode(t, err, pkg.CodeFetch)
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("%d requests followed to http://", hits)
	}
}

// The cached index lists an archive the catalogue has since re-packed (same tree, other bytes): Ensure refreshes
// once and downloads the archive the new index lists.
func TestEnsureRefreshesOnArchiveChange(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: crm\nversion: 0.2.0\n")
	write(t, dir, "models/lead.rk", "name: lead\nfields:\n  title: {type: data}\n")
	f := buildFixture(t, s, dir)
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	old, repacked := b.Bytes(), f.pack(t)
	if bytes.Equal(old, repacked) {
		t.Fatal("repacked archive has the same bytes")
	}
	pOld, err := f.read(t, old)
	if err != nil {
		t.Fatal(err)
	}
	pNew, err := f.read(t, repacked)
	if err != nil {
		t.Fatal(err)
	}
	cat := newCatalog(t, s)
	cat.add(pOld, old)
	cat.publish()
	src := cat.sources(newCache(t))
	if _, err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cat.idx.Serial = 413
	cat.idx.Units = map[string]pkg.IndexUnit{}
	cat.add(pNew, repacked)
	cat.publish()
	cat.reset()
	_, u, err := src.Ensure(context.Background(), "crm", "0.2.0")
	if err != nil || u.Tree != pNew.Manifest.Tree {
		t.Fatalf("Ensure after a re-pack: %v", err)
	}
	if cat.hit("/index.json") != 1 || cat.hit("/crm-0.2.0.rkpkg") != 2 {
		t.Fatalf("hits: index %d, archive %d", cat.hit("/index.json"), cat.hit("/crm-0.2.0.rkpkg"))
	}
}

// Serial state is per index URL: a private catalogue is not held to the official bundled serial, and switching
// back to the official index still is.
func TestRefreshPrivateCatalogue(t *testing.T) {
	s := pkgtest.Keys(t)
	bundleIndex(t, s, pkg.Index{Serial: 500, Units: map[string]pkg.IndexUnit{}}, nil)
	cat := newCatalog(t, s)
	cat.idx.Serial = 3
	cat.publish()
	cache := newCache(t)
	priv := cat.sources(cache)
	if idx, err := priv.Refresh(context.Background()); err != nil || idx.Serial != 3 {
		t.Fatalf("private catalogue at 3: %v", err)
	}
	if idx, err := priv.Index(); err != nil || idx.Serial != 3 {
		t.Fatalf("Index() of the private catalogue = %v, %v; want its own 3", idx, err)
	}

	// Switch to the official index (served here by a second catalogue): the bundled 500 is the floor and is
	// preferred, and the private catalogue's cached index is not used.
	off := newCatalog(t, s)
	off.idx.Serial = 412
	off.publish()
	t.Cleanup(pkg.SetOfficialIndexURL(off.srv.URL + "/index.json"))
	official := off.sources(cache)
	if official.IndexDir() == priv.IndexDir() {
		t.Fatal("official and private index share state")
	}
	if idx, err := official.Index(); err != nil || idx.Serial != 500 {
		t.Fatalf("Index() of the official URL = %v, %v; want the bundled 500", idx, err)
	}
	_, err := official.Refresh(context.Background())
	wantCode(t, err, pkg.CodeTampered)
	off.idx.Serial = 501
	off.publish()
	if idx, err := official.Refresh(context.Background()); err != nil || idx.Serial != 501 {
		t.Fatalf("official 501: %v", err)
	}
	// The private catalogue still has its own state.
	if idx, err := priv.Index(); err != nil || idx.Serial != 3 {
		t.Fatalf("private Index() after official refresh = %v, %v", idx, err)
	}
}

// The official floor applies when the effective URL is the official one (tested through the floor helper, since
// tests never reach github.com).
func TestOfficialFloor(t *testing.T) {
	s := pkgtest.Keys(t)
	bundleIndex(t, s, pkg.Index{Serial: 500, Units: map[string]pkg.IndexUnit{}}, nil)
	src := &pkg.Sources{Cache: newCache(t), IndexURL: pkg.DefaultIndexURL}
	if n, err := pkg.Floor(src); err != nil || n != 500 {
		t.Fatalf("official floor = %d, %v; want 500", n, err)
	}
	src.IndexURL = "https://private.test/index.json"
	if n, err := pkg.Floor(src); err != nil || n != 0 {
		t.Fatalf("private floor = %d, %v; want 0", n, err)
	}
	src.IndexURL = "" // empty means the official URL
	if n, err := pkg.Floor(src); err != nil || n != 500 {
		t.Fatalf("empty URL floor = %d, %v; want 500", n, err)
	}
}

// A refresh that fails during the retry keeps the original refusal.
func TestEnsureRetryRefreshFails(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	p, a := crmPackage(t, s, "0.2.0")
	_, other := crmPackage(t, s, "0.1.0")
	cat := newCatalog(t, s)
	cat.add(p, a)
	cat.publish()
	src := cat.sources(newCache(t))
	if _, err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	cat.serve("/crm-0.2.0.rkpkg", other)
	cat.mu.Lock()
	delete(cat.files, "/index.json")
	cat.mu.Unlock()
	_, _, err := src.Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeTampered)
}

// Ranges inside a downloaded package's manifest stay strict.
func TestEnsureManifestRangeStrict(t *testing.T) {
	s := pkgtest.Keys(t)
	noBundle(t)
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: crm\nversion: 0.2.0\nrequires: {contacts: ~1.0}\n")
	f := buildFixture(t, s, dir)
	if f.m.Requires["contacts"] != "~1.0" {
		t.Fatalf("requires %v", f.m.Requires)
	}
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	p, err := f.read(t, b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	cat := newCatalog(t, s)
	cat.add(p, b.Bytes())
	u := cat.idx.Units["crm"]
	u.Versions[0].Requires = map[string]string{"contacts": "^1.0"}
	cat.idx.Units["crm"] = u
	cat.publish()
	_, _, err = cat.sources(newCache(t)).Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeTampered)
}
