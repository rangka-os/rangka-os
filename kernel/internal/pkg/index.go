package pkg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/bundle"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// DefaultIndexURL is the official index: a rolling GitHub Release named "index" in rangka-os/rangka-apps (§2).
const DefaultIndexURL = "https://github.com/rangka-os/rangka-apps/releases/download/index/index.json"

// officialIndexURL is the index the bundled index belongs to; tests point it at a local server.
var officialIndexURL = DefaultIndexURL

// Download caps (§2, §8): enforced while reading, so a hostile server cannot make the kernel buffer more.
const (
	MaxIndex     = 4 << 20
	MaxIndexSig  = 64 << 10
	FetchTimeout = 30 * time.Second
)

// Index is index.json: every published version of every official unit, signed as a whole (index.sig).
type Index struct {
	Serial      int64                `json:"serial"`
	GeneratedAt time.Time            `json:"generated_at"`
	Units       map[string]IndexUnit `json:"units"`
}

// IndexUnit is one unit's entry in the index.
type IndexUnit struct {
	Kind     string         `json:"kind"`
	Versions []IndexVersion `json:"versions"`
}

// IndexVersion is one published version. SHA256 is the archive's (download integrity); Tree is what a lock pins.
type IndexVersion struct {
	Version    string            `json:"version"`
	URL        string            `json:"url"`
	SHA256     string            `json:"sha256"`
	Size       int64             `json:"size"`
	Tree       string            `json:"tree"`
	Rangka     string            `json:"rangka,omitempty"`
	Requires   map[string]string `json:"requires,omitempty"`
	Yanked     bool              `json:"yanked,omitempty"`
	Signatures []Signature       `json:"signatures"`
}

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseIndex verifies index.sig over IndexPrefix || body and parses body. sig is a JSON array of signatures, like
// rkpkg/signatures.json, so key rotations overlap. A signature error keeps its code (package_unsigned,
// package_bad_signature, package_revoked_key); a signed index that does not parse or holds an entry that is not
// well formed is package_tampered.
func ParseIndex(body, sig []byte, extra []Key) (*Index, error) {
	var sigs []Signature
	if err := json.Unmarshal(sig, &sigs); err != nil {
		return nil, errf(CodeBadSignature, "index.sig", "tanda tangan indeks rusak: %v", err)
	}
	if _, err := VerifySigs(IndexPrefix, body, sigs, extra); err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return nil, &Error{Code: pe.Code, Path: "index.json", Msg: "indeks paket: " + pe.Msg}
		}
		return nil, err
	}
	var idx Index
	if err := json.Unmarshal(body, &idx); err != nil {
		return nil, errf(CodeTampered, "index.json", "indeks paket tidak terbaca: %v", err)
	}
	if err := idx.check(); err != nil {
		return nil, err
	}
	return &idx, nil
}

// check refuses an index entry whose fields could not be used safely (names and versions become paths), and drops
// (with a log line) a version whose rangka or requires range this kernel does not understand.
func (idx *Index) check() error {
	if idx.Serial < 1 {
		return errf(CodeTampered, "index.json", "serial indeks harus bilangan positif")
	}
	for name, u := range idx.Units {
		if !nameRe.MatchString(name) || (u.Kind != "module" && u.Kind != "app") {
			return errf(CodeTampered, "index.json", "unit indeks tidak sah: %q (%q)", name, u.Kind)
		}
		seen := map[string]bool{}
		kept := u.Versions[:0:0]
		for _, v := range u.Versions {
			if !versionRe.MatchString(v.Version) || seen[v.Version] || !sha256Re.MatchString(v.SHA256) ||
				!treeRe.MatchString(v.Tree) || v.Size < 0 {
				return errf(CodeTampered, "index.json", "versi indeks tidak sah: %s %q", name, v.Version)
			}
			seen[v.Version] = true
			if err := checkRanges(v.Rangka, v.Requires); err != nil {
				// A newer range syntax in one entry must not hide every other package: skip just this version.
				slog.Warn("package index: version skipped", "unit", name, "version", v.Version, "reason", err.Error())
				continue
			}
			kept = append(kept, v)
		}
		u.Versions = kept
		idx.Units[name] = u
	}
	return nil
}

// checkRanges refuses a rangka range or a requires entry this kernel does not understand (CheckRange).
func checkRanges(rangka string, requires map[string]string) error {
	if rangka != "" && CheckRange(rangka) != nil {
		return fmt.Errorf("rentang rangka %q tidak didukung", rangka)
	}
	for dep, r := range requires {
		if dep == "rangka" {
			continue
		}
		if !nameRe.MatchString(dep) || CheckRange(r) != nil {
			return fmt.Errorf("kebutuhan %s %q tidak didukung", dep, r)
		}
	}
	return nil
}

// Find returns the entry of name@version, or nil.
func (idx *Index) Find(name, version string) (kind string, v *IndexVersion) {
	if idx == nil {
		return "", nil
	}
	u, ok := idx.Units[name]
	if !ok {
		return "", nil
	}
	for i := range u.Versions {
		if u.Versions[i].Version == version {
			return u.Kind, &u.Versions[i]
		}
	}
	return "", nil
}

// IndexURLFor is where the index comes from: RANGKA_PACKAGE_INDEX, else system.rk packages.index, else
// DefaultIndexURL, normalised (NormalizeIndexURL). A URL that does not normalise is an error naming its source.
func IndexURLFor(systemIndex string) (string, error) {
	raw, from := DefaultIndexURL, ""
	if u := strings.TrimSpace(os.Getenv("RANGKA_PACKAGE_INDEX")); u != "" {
		raw, from = u, "RANGKA_PACKAGE_INDEX"
	} else if u := strings.TrimSpace(systemIndex); u != "" {
		raw, from = u, "system.rk packages.index"
	}
	n, err := NormalizeIndexURL(raw)
	if err != nil {
		return "", errf(CodeFetch, from, "%v", err)
	}
	return n, nil
}

// SiteIndexURL is IndexURLFor with system.rk packages.index read from siteDir.
func SiteIndexURL(siteDir string) (string, error) {
	sys := ""
	if siteDir != "" {
		if fn := rk.Find(siteDir, "system"); fn != "" {
			d, err := rk.Load(fn)
			if err != nil {
				return "", fmt.Errorf("system.rk tidak terbaca: %w", err)
			}
			sys = meta.Str(meta.AsMap(meta.AsMap(d.Data)["packages"]), "index")
		}
	}
	return IndexURLFor(sys)
}

// NormalizeIndexURL gives an index URL one spelling, so the official index cannot be named in a way that escapes its
// serial floor or gets a second state folder: surrounding space trimmed, scheme and host lower-cased, a trailing dot
// dropped from the host, the default port dropped, and the path cleaned (path.Clean: repeated and trailing slashes).
// A query, a fragment (even an empty one), user info, a missing host, a scheme other than https or http, any
// percent-escape and any "." or ".." path segment is refused: an index is a plain file URL with one spelling, and
// Refresh downloads https only.
func NormalizeIndexURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return "", fmt.Errorf("alamat indeks paket tidak sah: %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme != "https" && scheme != "http":
		return "", fmt.Errorf("alamat indeks paket harus https: %q", raw)
	case u.Host == "" || u.Opaque != "":
		return "", fmt.Errorf("alamat indeks paket tanpa host: %q", raw)
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "?"):
		return "", fmt.Errorf("alamat indeks paket tidak boleh memuat ?query: %q", raw)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "", fmt.Errorf("alamat indeks paket tidak boleh memuat #fragmen: %q", raw)
	case u.User != nil:
		return "", fmt.Errorf("alamat indeks paket tidak boleh memuat nama pengguna atau sandi")
	case strings.Contains(raw, "%"):
		return "", fmt.Errorf("alamat indeks paket tidak boleh memuat %%-escape: %q", raw)
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("alamat indeks paket tidak boleh memuat segmen . atau ..: %q", raw)
		}
	}
	host, port := strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), u.Port()
	if host == "" {
		return "", fmt.Errorf("alamat indeks paket tanpa host: %q", raw)
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") { // IPv6 literal
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	p := ""
	if u.Path != "" {
		p = path.Clean(u.Path)
	}
	out := url.URL{Scheme: scheme, Host: host, Path: p}
	return out.String(), nil
}

// bundled returns the bundled .rkpkg files, index.json and index.sig; tests replace it.
var bundled = func() (files map[string][]byte, index, sig []byte) {
	f, idx := bundle.Packages()
	return f, idx, bundle.PackagesIndexSig()
}

// Sources finds packages: the cache, then the bundle, then the network (§2). Every method runs synchronously in
// the caller's request or command; nothing is left running.
type Sources struct {
	Cache    *Cache
	IndexURL string       // IndexURLFor(system.rk packages.index)
	Client   *http.Client // nil = a client with FetchTimeout; a client without a timeout gets FetchTimeout
	Offline  bool         // --offline: never the network
	Extra    []Key        // system.rk packages.keys
	// RequestOnly is --request-only / serverless (§11): Refresh answers package_fetch_unavailable and Ensure never
	// uses the network (package_not_cached). Task 8 maps both to 409.
	RequestOnly bool
}

// cache is s.Cache trusting s.Extra too, so a private catalogue's packages re-verify on Check.
func (s *Sources) cache() *Cache {
	c := *s.Cache
	c.Keys = append(append([]Key(nil), s.Cache.Keys...), s.Extra...)
	return &c
}

func (s *Sources) offline() bool { return s.Offline || s.RequestOnly }

// url is the effective index URL: IndexURL, else DefaultIndexURL, normalised. A URL that does not normalise is
// returned as given (it is never the official one); Refresh refuses it.
func (s *Sources) url() string {
	raw := s.IndexURL
	if raw == "" {
		raw = DefaultIndexURL
	}
	if n, err := NormalizeIndexURL(raw); err == nil {
		return n
	}
	return raw
}

// official reports whether the effective URL is the official index, the only one the bundled index belongs to.
func (s *Sources) official() bool {
	off, err := NormalizeIndexURL(officialIndexURL)
	return err == nil && s.url() == off
}

// IndexDir is <cache>/index/<sha12 of the index URL>: each index URL keeps its own cached index and serial, so a
// private catalogue (system.rk packages.index) and the official index never share a floor.
func (s *Sources) IndexDir() string {
	sum := sha256.Sum256([]byte(s.url()))
	return filepath.Join(s.Cache.Dir, "index", hex.EncodeToString(sum[:])[:12])
}

func (s *Sources) indexDir() string { return s.IndexDir() }

// client copies s.Client (never mutating the caller's), adds the timeout when it has none, and refuses a redirect
// to anything but https.
func (s *Sources) client() *http.Client {
	c := &http.Client{}
	if s.Client != nil {
		cp := *s.Client
		c = &cp
	}
	if c.Timeout == 0 {
		c.Timeout = FetchTimeout
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errf(CodeFetch, req.URL.Redacted(), "pengalihan ke alamat bukan https ditolak")
		}
		if len(via) >= 10 {
			return errf(CodeFetch, req.URL.Redacted(), "terlalu banyak pengalihan")
		}
		return nil
	}
	return c
}

// get downloads rawURL (https only), refusing a body over max while reading it. Any failure to reach the server
// or a non-200 answer is package_fetch_unavailable (502).
func (s *Sources) get(ctx context.Context, rawURL string, max int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errf(CodeFetch, rawURL, "hanya alamat https yang boleh diunduh")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errf(CodeFetch, u.Redacted(), "permintaan tidak sah: %v", err)
	}
	resp, err := s.client().Do(req)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return nil, pe
		}
		return nil, errf(CodeFetch, u.Redacted(), "tidak bisa dihubungi: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errf(CodeFetch, u.Redacted(), "server menjawab %s", resp.Status)
	}
	if resp.ContentLength > max {
		return nil, errf(CodeFetch, u.Redacted(), "unduhan lebih dari %d byte", max)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, errf(CodeFetch, u.Redacted(), "unduhan terputus: %v", err)
	}
	if int64(len(b)) > max {
		return nil, errf(CodeFetch, u.Redacted(), "unduhan lebih dari %d byte", max)
	}
	return b, nil
}

// sigURL is index.sig beside index.json: <base>.json → <base>.sig, any other URL gets ".sig" appended.
func sigURL(indexURL string) string {
	u, err := url.Parse(indexURL)
	if err != nil {
		return indexURL + ".sig"
	}
	u.Path = strings.TrimSuffix(u.Path, ".json") + ".sig"
	return u.String()
}

// currentFile holds the accepted index and its signature as one file, so a reader never sees a body from one
// refresh with the signature of another: {"sig": <index.sig as served>, "body": <index.json bytes, base64>}.
const currentFile = "current.json"

type storedIndex struct {
	URL  string          `json:"url"`
	Sig  json.RawMessage `json:"sig"`
	Body []byte          `json:"body"`
}

// Refresh downloads index.json and index.sig, verifies them, refuses a serial lower than the floor (package_tampered:
// an old index replayed to freeze updates) and stores the index, with its signature, in <cache>/index/current.json
// and the serial in <cache>/index/serial, each in one rename. The floor is the highest of the serial file, the
// cached index and the bundled index. An index that cannot be reached is package_fetch_unavailable.
func (s *Sources) Refresh(ctx context.Context) (*Index, error) {
	if s.RequestOnly {
		return nil, errf(CodeFetch, "", "mode request-only tidak mengunduh indeks paket")
	}
	if s.Offline {
		return nil, errf(CodeFetch, "", "mode offline tidak mengunduh indeks paket")
	}
	if s.Cache == nil {
		return nil, errors.New("pkg: Sources tanpa cache")
	}
	iu := s.IndexURL
	if iu == "" {
		iu = DefaultIndexURL
	}
	iu, err := NormalizeIndexURL(iu)
	if err != nil {
		return nil, errf(CodeFetch, "", "%v", err)
	}
	body, err := s.get(ctx, iu, MaxIndex)
	if err != nil {
		return nil, err
	}
	sig, err := s.get(ctx, sigURL(iu), MaxIndexSig)
	if err != nil {
		return nil, err
	}
	idx, err := ParseIndex(body, sig, s.Extra)
	if err != nil {
		return nil, err
	}
	stored, err := json.Marshal(storedIndex{URL: iu, Sig: json.RawMessage(sig), Body: body})
	if err != nil {
		return nil, errf(CodeBadSignature, "index.sig", "tanda tangan indeks tidak bisa disimpan: %v", err)
	}
	dir := s.indexDir()
	if err := mkdirReal(s.Cache.Dir, filepath.Dir(dir), dir); err != nil {
		return nil, err
	}
	unlock, err := lockFile(filepath.Join(dir, ".lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	floor, err := s.floor()
	if err != nil {
		return nil, err
	}
	if idx.Serial < floor {
		return nil, errf(CodeTampered, "index.json", "serial indeks %d lebih rendah dari yang pernah diterima (%d)", idx.Serial, floor)
	}
	if err := replaceFile(dir, currentFile, stored); err != nil {
		return nil, err
	}
	if err := replaceFile(dir, "serial", []byte(strconv.FormatInt(idx.Serial, 10)+"\n")); err != nil {
		return nil, err
	}
	return idx, nil
}

// floor is the lowest serial Refresh accepts for this index URL: the highest of its serial file, its cached index
// and, for the official URL only, the bundled index (each counted only when it verifies).
func (s *Sources) floor() (int64, error) {
	n, err := s.serial()
	if err != nil {
		return 0, err
	}
	if c, err := s.cachedIndex(); err == nil && c != nil && c.Serial > n {
		n = c.Serial
	}
	if !s.official() {
		return n, nil
	}
	if b, err := s.bundledIndex(); err == nil && b != nil && b.Serial > n {
		n = b.Serial
	}
	return n, nil
}

// serial is the highest index serial accepted, 0 when none.
func (s *Sources) serial() (int64, error) {
	b, err := readRegular(s.indexDir(), "serial", 64)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, errf(CodeTampered, "index/serial", "serial indeks tidak terbaca: %v", err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n < 0 {
		return 0, errf(CodeTampered, "index/serial", "serial indeks rusak")
	}
	return n, nil
}

// cachedIndex reads and verifies <cache>/index/current.json; nil, nil when there is none.
func (s *Sources) cachedIndex() (*Index, error) {
	if s.Cache == nil {
		return nil, nil
	}
	b, err := readRegular(s.indexDir(), currentFile, 2*MaxIndex+MaxIndexSig)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errf(CodeTampered, "index/"+currentFile, "indeks di cache tidak terbaca: %v", err)
	}
	var st storedIndex
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, errf(CodeTampered, "index/"+currentFile, "indeks di cache rusak: %v", err)
	}
	if st.URL != s.url() {
		return nil, errf(CodeTampered, "index/"+currentFile, "indeks di cache milik %s, bukan %s", st.URL, s.url())
	}
	return ParseIndex(st.Body, st.Sig, s.Extra)
}

// Index returns the cached index of this URL or, for the official URL only, the bundled one when its serial is
// higher; nil when neither exists. A cached index that does not verify (corrupt, edited, or another URL's) is
// logged and skipped, so the bundle still serves; the serial floor is unaffected, because the serial file is kept
// apart.
func (s *Sources) Index() (*Index, error) {
	c, err := s.cachedIndex()
	if err != nil {
		slog.Warn("package index: cached index skipped", "code", CodeOf(err), "reason", fmt.Sprint(err))
		c = nil
	}
	if !s.official() {
		return c, nil
	}
	b, err := s.bundledIndex()
	if err != nil {
		slog.Warn("package index: bundled index skipped", "code", CodeOf(err), "reason", fmt.Sprint(err))
		b = nil
	}
	if c == nil || (b != nil && b.Serial > c.Serial) {
		return b, nil
	}
	return c, nil
}

func (s *Sources) bundledIndex() (*Index, error) {
	_, body, sig := bundled()
	if len(body) == 0 {
		return nil, nil
	}
	return ParseIndex(body, sig, s.Extra)
}

// Ensure makes name@version available in the cache and returns its manifest and lock entry: from the cache, else
// the bundle, else the network. Offline (or request-only) and found in neither: package_not_cached. Online and
// found nowhere, even after refreshing the index: package_missing. The lock entry's key is the key that verified.
func (s *Sources) Ensure(ctx context.Context, name, version string) (*Manifest, LockUnit, error) {
	if s.Cache == nil {
		return nil, LockUnit{}, errors.New("pkg: Sources tanpa cache")
	}
	if !nameRe.MatchString(name) || !versionRe.MatchString(version) {
		return nil, LockUnit{}, errf(CodeMismatch, name, "nama atau versi paket tidak sah (%q %q)", name, version)
	}
	idx, err := s.Index()
	if err != nil {
		return nil, LockUnit{}, err
	}
	kind, entry := idx.Find(name, version)
	bfiles, _, _ := bundled()
	barchive, inBundle := bfiles[name+"-"+version+".rkpkg"]
	// The bundle's entry: the bundled index (which describes the bundled archives), else the current one.
	bkind, bentry := kind, entry
	if inBundle {
		if bidx, err := s.bundledIndex(); err == nil {
			if k, e := bidx.Find(name, version); e != nil {
				bkind, bentry = k, e
			}
		}
	}
	// The bundle carries official builds. Under a private catalogue a bundled name@version stands in only when its tree
	// is the private entry's tree; otherwise the private catalogue's own archive is the one meant.
	if inBundle && !s.official() && (entry == nil || bentry == nil || bentry.Tree != entry.Tree) {
		inBundle = false
	}
	source := SourceIndex
	if inBundle {
		source = SourceBundled
	}

	// 1. The cache.
	m, key, cacheErr := s.fromCache(name, version, kind, entry)
	if cacheErr == nil {
		return m, LockUnit{Kind: m.Kind, Version: version, Tree: m.Tree, Manifest: m.Digest, Source: source, Key: key}, nil
	}

	// 2. The bundle.
	if inBundle {
		if bentry != nil {
			m, u, err := s.put(name, bkind, bentry, barchive, SourceBundled)
			if err == nil {
				return m, u, nil
			}
			if s.offline() {
				return nil, LockUnit{}, err
			}
		}
	}

	// 3. The network.
	if s.offline() {
		if c := CodeOf(cacheErr); c == CodeTampered || c == CodeRevokedKey {
			return nil, LockUnit{}, cacheErr
		}
		return nil, LockUnit{}, errf(CodeNotCached, name, "paket %s %s tidak ada di cache atau bundel, dan unduhan tidak diizinkan", name, version)
	}
	refreshed := false
	if entry == nil {
		if idx, err = s.Refresh(ctx); err != nil {
			return nil, LockUnit{}, err
		}
		refreshed = true
		if kind, entry = idx.Find(name, version); entry == nil {
			return nil, LockUnit{}, errf(CodeMissing, name, "paket %s %s tidak ada di cache, bundel, maupun indeks", name, version)
		}
	}
	for {
		archive, err := s.get(ctx, entry.URL, MaxArchive)
		if err != nil {
			return nil, LockUnit{}, err
		}
		derr := checkArchive(name, entry, archive)
		if derr == nil {
			return s.put(name, kind, entry, archive, SourceIndex)
		}
		if refreshed {
			return nil, LockUnit{}, derr
		}
		// The archive changed since this index (re-signed or re-packed): refresh once and try what it lists now.
		// A refresh that fails keeps the original refusal.
		if idx, err = s.Refresh(ctx); err != nil {
			return nil, LockUnit{}, derr
		}
		refreshed = true
		if kind, entry = idx.Find(name, version); entry == nil {
			return nil, LockUnit{}, errf(CodeMissing, name, "paket %s %s tidak ada lagi di indeks", name, version)
		}
	}
}

// checkArchive compares archive bytes with the index entry's sha256 and size (package_tampered).
func checkArchive(name string, entry *IndexVersion, archive []byte) error {
	sum := sha256.Sum256(archive)
	if hex.EncodeToString(sum[:]) != entry.SHA256 || (entry.Size > 0 && int64(len(archive)) != entry.Size) {
		return errf(CodeTampered, name, "arsip %s %s tidak cocok dengan sha256 atau ukuran di indeks", name, entry.Version)
	}
	return nil
}

// fromCache checks the cached unit. With an index entry the entry's tree is the anchor; without one (no index at
// all, offline) each cached folder of this version is tried, trusting only what Check verifies.
func (s *Sources) fromCache(name, version, kind string, entry *IndexVersion) (*Manifest, string, error) {
	if entry != nil {
		return s.cache().Check(name, LockUnit{Kind: kind, Version: version, Tree: entry.Tree})
	}
	dirs, err := os.ReadDir(filepath.Join(s.Cache.Dir, "units", name))
	if err != nil {
		return nil, "", errf(CodeMissing, name, "paket %s %s tidak ada di cache", name, version)
	}
	last := error(errf(CodeMissing, name, "paket %s %s tidak ada di cache", name, version))
	for _, d := range dirs {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), version+"-") {
			continue
		}
		mb, err := readRegular(filepath.Join(s.Cache.Dir, "units", name, d.Name()), manifestPath, MaxManifest)
		if err != nil {
			continue
		}
		m, err := ParseManifest(mb)
		if err != nil {
			continue
		}
		got, key, err := s.cache().Check(name, LockUnit{Kind: m.Kind, Version: version, Tree: m.Tree})
		if err == nil {
			return got, key, nil
		}
		last = err
	}
	return nil, "", last
}

// put checks archive against its index entry (size and sha256 for a download; the bundle's own index for a bundled
// one), reads and verifies it against the entry's kind, version and tree, and stores it in the cache.
func (s *Sources) put(name, kind string, entry *IndexVersion, archive []byte, source string) (*Manifest, LockUnit, error) {
	if err := checkArchive(name, entry, archive); err != nil {
		return nil, LockUnit{}, err
	}
	p, err := Read(bytes.NewReader(archive), ReadOpts{
		Expect: Expect{Name: name, Kind: kind, Version: entry.Version, Tree: entry.Tree},
		Extra:  s.Extra,
	})
	if err != nil {
		return nil, LockUnit{}, err
	}
	if err := checkRanges(p.Manifest.Rangka, p.Manifest.Requires); err != nil {
		return nil, LockUnit{}, errf(CodeTampered, name, "manifes %s %s: %v", name, entry.Version, err)
	}
	if _, err := s.cache().Put(p, archive); err != nil {
		return nil, LockUnit{}, fmt.Errorf("paket %s %s tidak bisa disimpan di cache: %w", name, entry.Version, err)
	}
	m := p.Manifest
	return m, LockUnit{Kind: m.Kind, Version: m.Version, Tree: m.Tree, Manifest: ManifestDigest(p.ManifestBytes),
		Source: source, Key: p.KeyID}, nil
}

// Versions lists name's published versions, newest first: the current index's (Index), plus, under the official
// index, the bundled index's versions the current one does not list, so a version the binary carries can be matched
// even when a cached index has dropped it. It never uses the network. kind is "" when no index lists name.
func (s *Sources) Versions(name string) (kind string, vs []IndexVersion, err error) {
	idx, err := s.Index()
	if err != nil {
		return "", nil, err
	}
	seen := map[string]bool{}
	add := func(x *Index) {
		if x == nil {
			return
		}
		u, ok := x.Units[name]
		if !ok {
			return
		}
		if kind == "" {
			kind = u.Kind
		}
		for _, v := range u.Versions {
			if !seen[v.Version] && u.Kind == kind {
				seen[v.Version] = true
				vs = append(vs, v)
			}
		}
	}
	add(idx)
	if s.official() {
		if b, berr := s.bundledIndex(); berr == nil {
			add(b)
		}
	}
	sort.SliceStable(vs, func(i, j int) bool { return compareVersions(vs[i].Version, vs[j].Version) > 0 })
	return kind, vs, nil
}
