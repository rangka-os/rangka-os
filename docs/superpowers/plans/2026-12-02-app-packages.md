# App packages (0004) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** modules and apps install, upgrade, uninstall, reinstall, roll back and purge as signed `.rkpkg` packages
pinned in `<site>/rangka.lock` and loaded read-only from a content-addressed cache. Every operation is one owner-approved
change set whose preview shows the unit diff, DDL, data steps and every overlay conflict. Forked projects adopt with
`rangka install --adopt`.

**Architecture:**
- **`kernel/internal/pkg`** (new) holds everything that touches package bytes: the archive reader, manifest, keys and
  ed25519 verification (Task 2); the cache and the lock (Task 3); the index, the bundled fallback and the resolver
  (Task 4). It imports `meta` (for `Satisfies` and the shared types), never the other way round.
- **Loader.** `meta.Options` gains `Packages []meta.PackageUnit`, built by `pkg.Units(lock, cache)`. Package units load
  with the same prefixes as directory units (`modules/<n>`, `apps/<n>`), so change-set paths and validator items do not
  change shape. Detached units load but are never installed (Task 5).
- **Store.** `MigrateWith` protects the tables of detached models, applies declared data steps, and gains a purge
  primitive (Task 6).
- **Change sets.** No new machinery: a package operation is ops on `rangka.lock` and `config.rk`. `changeset` gains
  the lock's risk, `package_read_only`, `PackagesDiff` in the preview, apply re-checks, revert validation and purge
  (Task 7).
- **`kernel/internal/packages`** (new) is the one `Planner` behind REST, MCP, the CLI and the Console (Tasks 8–11).

**Tech stack:** Go (kernel; standard library `crypto/ed25519`, `archive/tar`, `compress/gzip`), Postgres, Python 3
(`tools/rangka_validate.py`, schemas only), plain JS + React UMD (`web/console`), Playwright
(`web/console/test_console.py`).

**Spec:** `docs/contracts/0004-app-packages-and-upgrades.md`. Read it before every task: the error codes, keys and
rules below come from it.

**Branch:** `feat/app-packages`, from `origin/main` @ `00b54357`. Worktree:
`/home/dedekrnwan/Documents/works/rangka/rangka-os-p0-packages`.

## Global Constraints

- **Error codes**, exactly as in the contract's table:
  - verifier: `package_unsigned`, `package_bad_signature`, `package_revoked_key`, `package_tampered`,
    `package_mismatch`, `package_bad_entry`;
  - loader and change sets: `package_shadowed`, `package_read_only`, `package_missing`, `hook_unavailable`,
    `kernel_too_old`;
  - sources: `package_not_cached`, `package_fetch_unavailable`, `package_yanked`;
  - purge: `purge_needs_operator`, `purge_irreversible`;
  - warnings: `detached_model`, `overlay_field_changed`.
- **Pooling (0040).** Transaction-scoped locks (`pg_*_xact_*` advisory locks, row locks) and `set_config(…, true)`
  only; no session state. No goroutine outlives a request: fetch, verify, extract and backup run inside the request or
  command that asked for them, and there is no background index refresh.
- **Request-only gates** (`--request-only`, serverless):
  - plan only from the cache or the bundle, never the network: 409 `package_not_cached`;
  - refresh and fetch: 409 `package_fetch_unavailable`;
  - purge apply: 409 `purge_needs_operator`;
  - an unsigned (`source: local, signed: false`) lock is never accepted;
  - the kernel still never migrates at start (0040 §2).
- **Crypto.** Use Go's standard library `crypto/ed25519`. Add no new dependency unless it is unavoidable; `go.mod`
  must not change.
- **Validators.** `tools/rangka_validate.py` loads no packages. The Go-only items (`package_shadowed`,
  `detached_model`, `package_missing`, `hook_unavailable`, `kernel_too_old`) appear only when `meta.Options.Packages`
  is not empty, so every `compare-python` fixture (none has a lock) stays identical. Schema changes go into
  `schema/0.5/` and are copied with `make sync-schemas`; both validators read them.
- **Copy.** UI strings and API messages are Indonesian, e.g. "Berkas paket hanya-baca; ubah model lewat
  custom/<model>.rk". Code, comments and docs are English.
- **Naming.** Never name third-party ERP products in code, comments, commits or PR text.
- **Commits** end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Test Postgres.** Use a new unique folder under
  `/tmp/claude-1000/-home-dedekrnwan-Documents-works-rangka/2118806c-4893-424e-8259-bb51ee335d0f/scratchpad`, started
  with `-c unix_socket_directories=''` on TCP 127.0.0.1. Set
  `RANGKA_TEST_DATABASE_URL=postgres://rangka@127.0.0.1:PORT/postgres?sslmode=disable` and
  `RANGKA_WORKSPACE=/home/dedekrnwan/Documents/works/rangka`. Stop and remove it when done.
- **Known failures.** `internal/rk TestDumpRoundTrip` is a known failure. Chromium PDF tests are flaky.
  `TestScheduledFlowRunsForEveryOrg` and `TestRIDBackfillTransactionPooling` are known failures under load.
- **Verification before each commit:**
  - `go vet ./...`, `gofmt -l .` (empty), `go mod tidy` (no diff);
  - `make compare-python` in `kernel/` when a validator or schema changes, with rangka-ai's venv python (it has
    `jsonschema`);
  - `node --test web/app/test/*.test.js` (glob form, not the directory form) when anything under `web/` changes.

## Review Focus

1. **Nothing escapes the cache directory, and nothing is unpacked before the signature is checked.** A `../` path, an
   absolute path, a symlink or hardlink entry, a case collision or a gzip bomb is refused with `package_bad_entry`
   before any file is written, and a package with a bad signature writes nothing. *(Task 2 tests
   `TestReadRefusesEntries`, `TestReadSignatureBeforeFiles`; Task 3 test `TestCachePutNoPartialDir`.)*
2. **Detached tables survive every migrate.** `rangka migrate --allow-destructive` with a detached unit renames and
   drops nothing of its tables, even after 30 days. *(Task 6 test `TestPlanStepsKeepsDetachedTables`.)*
3. **Only new errors are conflicts.** An overlay error that already exists on the live site is not reported as an
   upgrade conflict, and a new one blocks approval; a revert that would break an overlay added after the upgrade is
   refused. *(Task 7 tests `TestPackagesConflictsOnlyNew`, `TestRevertRefusedOnNewConflict`.)*
4. **Two upgrades at once.** Two plans built from the same lock: the second apply fails with `stale_base`, and the lock
   on disk is the first one's. *(Task 7 test `TestPackagePlansRaceStaleBase`.)*
5. **Purge loses nothing it should not.** A failed backup drops nothing; only the detached unit's `r_<model>` and
   `_del_*` tables are dropped; revert answers `purge_irreversible`; request-only answers `purge_needs_operator`.
   *(Task 7 tests `TestPurgeBackupFailsDropsNothing`, `TestPurgeDropsOnlyDetached`; Task 8 test
   `TestRequestOnlyPackageGates`.)*

---

### Task 1: Schemas — `lock.json`, `rkpkg-manifest.json`, `system.rk packages`, change-set source

**Files:**
- Create: `schema/0.5/lock.json` and `schema/0.5/rkpkg-manifest.json`, then run `make sync-schemas` in `kernel/` to copy
  them to `kernel/internal/schema/0.5/`.
- Modify: `schema/0.5/system.json` (add `packages: {keys: [{id, pub}], index}`; the object has
  `additionalProperties: false`).
- Modify: `schema/0.5/changeset.json` (`source` enum gains `"package"`; `preview` documents `packages`).
- Modify: `kernel/internal/schema/schema.go`. The embed line `//go:embed 0.5/*.json 0.4/app.json` (:24) already
  picks the new files up, and `Embedded()` (:52) registers every file in `0.5/`. Only the doc comment on `Kinds()`
  (:131) changes: `lock` and `rkpkg-manifest` are data schemas, not `.rk` kinds.
- Test: `kernel/internal/schema/packages_test.go`.

**Interfaces:**
- Produces two schemas, used through the existing `(*schema.Set).Validate(kind string, doc …)`:
  - `lock`: `{lock: 1, index?: {url, serial}, units?: {<name>: {kind, version, tree, source, key?, signed?}},
    detached?: {<name>: {kind, version, tree, source?, key?, detached_at, models}}}`. `kind` is `module|app`; `source`
    is `bundled|index|local`; `tree` matches `^sha256:[0-9a-f]{64}$`; names match `^[a-z][a-z0-9_]*$`; every object
    has `additionalProperties: false`.
  - `rkpkg-manifest`: the contract §1 table, `format` const `1`, `files` items `{path, sha256, size}`, `data_steps`
    items `{id, since}` plus exactly one of `rename_field {model, from, to}`, `rename_model {from, to}`,
    `copy_field {model, from, to}`.

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestLockSchemaValid` | the contract §3 example (parsed with `rk.LoadBytes`) validates with no errors |
  | `TestLockSchemaRefuses` | `lock: 2`, `source: git`, a `tree` without `sha256:`, an unknown key under a unit, a detached entry without `models`: each gives one error naming its path |
  | `TestManifestSchemaValid` | a full manifest with all three data-step kinds validates |
  | `TestManifestSchemaRefuses` | `format: 2`; a data step with two kinds; a data step with `sql`; a `files` item without `sha256` |
  | `TestSystemPackagesKey` | `system.rk` with `packages: {keys: [{id: rk-site-1, pub: <base64>}], index: https://…}` validates; `packages: {mirror: x}` gives `additionalProperties` |
  | `TestChangesetSourcePackage` | a change set with `source: package` validates |
  | `TestPackageSchemasEmbedded` | `schema.Embedded().Has("lock")` and `.Has("rkpkg-manifest")` |

- [ ] **Step 2: Run them.** Run `cd kernel && go test ./internal/schema -run 'Lock|Manifest|SystemPackages|ChangesetSourcePackage|PackageSchemas' -count=1`.
  Expected: FAIL (no such kinds).
- [ ] **Step 3: Implement.** Write both schemas in the house style of `schema/0.5/import.json` (`$schema`, `$id`,
  `title`, `description`, `additionalProperties: false`, descriptions naming contract 0004). `make sync-schemas`.
- [ ] **Step 4: Verify.** Run the tests, `go test ./internal/schema ./internal/meta -count=1`, and
  `make compare-python`. Expected: PASS and identical.
- [ ] **Step 5: Commit** with message `schema: rangka.lock, rkpkg manifest, system packages key (0004 §1, §3)`.

### Task 2: Package verifier

**Files:**
- Create: `kernel/internal/pkg/errors.go`, `manifest.go`, `keys.go`, `archive.go`, `verify.go`, `build.go`.
- Create: `kernel/internal/meta/package.go` (the data-step types, shared with Task 5 and Task 6).
- Create: `kernel/internal/pkg/pkgtest/pkgtest.go` (test helpers for other packages' tests).
- Test: `kernel/internal/pkg/archive_test.go`, `verify_test.go`, `build_test.go`.

**Interfaces:**

```go
// meta/package.go
type DataStep struct {
	ID          string     `json:"id"`
	Since       string     `json:"since"` // the version that introduced the step
	RenameField *FieldMove `json:"rename_field,omitempty"`
	RenameModel *ModelMove `json:"rename_model,omitempty"`
	CopyField   *FieldMove `json:"copy_field,omitempty"`
}
type FieldMove struct {
	Model string `json:"model"`
	From  string `json:"from"`
	To    string `json:"to"`
}
type ModelMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// pkg/errors.go
type Error struct {
	Code string // one of the Code* constants
	Msg  string // Indonesian, for people
	Path string // archive path or unit name, when there is one
}
func (e *Error) Error() string
const (
	CodeUnsigned     = "package_unsigned"
	CodeBadSignature = "package_bad_signature"
	CodeRevokedKey   = "package_revoked_key"
	CodeTampered     = "package_tampered"
	CodeMismatch     = "package_mismatch"
	CodeBadEntry     = "package_bad_entry"
	CodeMissing      = "package_missing"
	CodeNotCached    = "package_not_cached"
	CodeFetch        = "package_fetch_unavailable"
	CodeYanked       = "package_yanked"
)

// pkg/manifest.go
const Format = 1
type Manifest struct {
	Format    int               `json:"format"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"` // meta.KindModule or meta.KindApp
	Version   string            `json:"version"`
	Rangka    string            `json:"rangka,omitempty"`
	Schema    string            `json:"schema"`
	Requires  map[string]string `json:"requires,omitempty"`
	Hooks     []string          `json:"hooks,omitempty"`
	Models    []string          `json:"models,omitempty"`
	DataSteps []meta.DataStep   `json:"data_steps,omitempty"`
	Files     []File            `json:"files"`
	Tree      string            `json:"tree"`
	Built     Built             `json:"built"`
	Changelog map[string]string `json:"changelog,omitempty"`
}
type File struct {
	Path   string `json:"path"` // relative to the archive root, e.g. unit/models/lead.rk
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}
type Built struct {
	Repo   string    `json:"repo"`
	Tag    string    `json:"tag"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}
func ParseManifest(b []byte) (*Manifest, error)
func (m *Manifest) Bytes() []byte    // canonical JSON: the bytes that are signed and packed
func TreeHash(files []File) string   // "sha256:" + hex over sorted "path\x00sha256\n"

// pkg/keys.go
const (
	PackagePrefix = "rangka-rkpkg-v1\x00"
	IndexPrefix   = "rangka-index-v1\x00"
)
type Key struct {
	ID  string
	Pub ed25519.PublicKey
}
var Trusted = []Key{ /* rk-2026-1 (key A, Actions), rk-2026-2 (key B, offline) */ }
var Revoked = []string{}
type Signature struct {
	KeyID string `json:"key_id"`
	Sig   string `json:"sig"` // base64 std
}
// SetKeysForTest swaps Trusted and Revoked; it panics unless testing.Testing(). restore undoes it.
func SetKeysForTest(trusted []Key, revoked []string) (restore func())
func Sign(prefix string, msg []byte, keyID string, priv ed25519.PrivateKey) Signature
// VerifySigs returns the key that verified, or package_unsigned / package_bad_signature / package_revoked_key.
func VerifySigs(prefix string, msg []byte, sigs []Signature, extra []Key) (keyID string, err error)

// pkg/archive.go
const (
	MaxArchive    = 8 << 20
	MaxUnpacked   = 32 << 20
	MaxFile       = 2 << 20
	MaxEntries    = 2000
	MaxManifest   = 256 << 10
	MaxDepth      = 6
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
type ReadOpts struct {
	Extra         []Key // system.rk packages.keys
	AllowUnsigned bool  // CLI dev mode only (§8)
}
func Read(r io.Reader, o ReadOpts) (*Package, error)
func checkPath(p string, seen map[string]string) error // package_bad_entry

// pkg/verify.go
// Expect checks the manifest against the request and the index entry (package_mismatch).
func (p *Package) Expect(name, kind, version, tree string) error
// VerifyDir re-checks an extracted unit: Lstat every file (regular, manifest size), re-hash, compare tree.
func VerifyDir(dir string, m *Manifest) error

// pkg/build.go
func Build(srcDir string, b Built) (*Manifest, map[string][]byte, error)
func Pack(w io.Writer, m *Manifest, sigs []Signature, files map[string][]byte) error

// pkg/pkgtest/pkgtest.go
type Signer struct {
	KeyID string
	Priv  ed25519.PrivateKey
}
func Keys(t testing.TB) *Signer // a fresh trusted test key via pkg.SetKeysForTest, restored on cleanup
func (s *Signer) BuildFile(t testing.TB, srcDir, outDir string) (path string, m *pkg.Manifest)
```

**Steps:**

- [ ] **Step 1: Write the failing tests.** Build fixtures in `t.TempDir()` with `pkgtest.Keys` and a tar writer that
  can emit bad entries on purpose.

  | Test | Expectation |
  |---|---|
  | `TestTreeHashStable` | the same files in two orders give the same `tree`; changing one byte changes it |
  | `TestBuildPackRead` | `Build` → `Pack` → `Read` round-trips: `KeyID == s.KeyID`, `Signed`, `Files` equal the source, `Manifest.Tree == TreeHash(Files)` |
  | `TestReadSignatureBeforeFiles` | a package whose manifest signature is bad and whose second file is a symlink returns `package_bad_signature` (the signature is checked first), and the reader stops after entry 2 |
  | `TestReadUnknownKey` | signed by an untrusted key: `package_unsigned` |
  | `TestReadRevokedKey` | signed only by a key in `Revoked`: `package_revoked_key`; signed by it and by a trusted key: accepted with the trusted key's id |
  | `TestReadTampered` | a file changed after signing: `package_tampered` with `Path`; manifest changed: `package_bad_signature`; an extra file: `package_tampered`; a manifest file missing: `package_tampered` |
  | `TestReadRefusesEntries` | each gives `package_bad_entry` with `Path`: symlink, hardlink, char device, FIFO, `unit/../x`, `/etc/x`, `unit\x.rk`, `unit/a:b.rk`, `unit/Lead.rk`, `unit/lead.rk` + `unit/LEAD.rk`, depth 7, `unit/scripts/a.rk`, `unit/models/a.js`, `unit/a.svg`, `unit/x/a.rk` (folder not in §1) |
  | `TestReadCaps` | an archive over 8 MiB, a file over 2 MiB, 2001 entries, a manifest over 256 KiB: each `package_bad_entry` |
  | `TestReadGzipBomb` | a 100 KiB gzip that inflates past 32 MiB: `package_bad_entry`, and the reader read at most `MaxUnpacked+1` bytes |
  | `TestReadOrder` | the manifest not first, or signatures not second: `package_bad_entry` |
  | `TestExpectMismatch` | name, kind, version or tree differing from the request: `package_mismatch`; `unit/module.rk` whose `name` differs from the manifest: `package_mismatch` |
  | `TestReadUnsigned` | no signatures: `package_unsigned`; with `AllowUnsigned`: accepted, `Signed == false`, `KeyID == ""` |
  | `TestVerifyDir` | an extracted dir passes; a changed byte, a file replaced by a symlink, a missing file: each `package_tampered` |
  | `TestSetKeysForTestPanicsOutsideTests` | covered by reading `testing.Testing()`; assert `restore` puts `Trusted` back |

- [ ] **Step 2: Run them.** Run `go test ./internal/pkg/... -count=1`. Expected: FAIL (package does not exist).
- [ ] **Step 3: Implement.**
  - `Read`: wrap the reader in `io.LimitReader(MaxArchive+1)` and a SHA-256 tee; gzip, then `tar.Reader`. Entry 1
    must be `rkpkg/manifest.json`, entry 2 `rkpkg/signatures.json`. Call `VerifySigs(PackagePrefix, manifestBytes, …)`
    before reading entry 3. Then for each entry: `checkPath`, type check, a per-file `io.LimitReader(MaxFile+1)`, a
    running unpacked total, the hash against the manifest. At the end, every manifest file must have been seen.
  - `checkPath` enforces contract §8 exactly; `seen` maps `strings.ToLower(p)` to `p` for the case check.
  - `Build` walks `srcDir` with the same path rules (so an author sees the refusal at build time), reads `name`,
    `version`, `rangka`, `requires` or `modules`, `hooks` from the unit file, lists `models/`, and reads
    `data_steps` from `<srcDir>/data_steps.rk` when present.
  - Keys A and B: put placeholder public keys generated now in `keys.go` with a comment that the real halves are
    pasted from the custody ceremony (contract §1) before the first release; the test suite always swaps them.
- [ ] **Step 4: Verify.** Run the tests, then `go vet ./internal/pkg/...`. Expected: PASS.
- [ ] **Step 5: Commit** with message `pkg: rkpkg archive reader, manifest and ed25519 verification (0004 §1, §8)`.

### Task 3: Cache and lock

**Files:**
- Create: `kernel/internal/pkg/cache.go`, `kernel/internal/pkg/lock.go`.
- Test: `kernel/internal/pkg/cache_test.go`, `kernel/internal/pkg/lock_test.go`, golden
  `kernel/internal/pkg/testdata/lock.golden`.

**Interfaces:**

```go
// pkg/lock.go
type Lock struct {
	Lock     int
	Index    LockIndex
	Units    map[string]LockUnit
	Detached map[string]DetachedUnit
}
type LockIndex struct {
	URL    string
	Serial int64
}
type LockUnit struct {
	Kind, Version, Tree string
	Source              string // bundled | index | local
	Key                 string
	Signed              *bool  // nil = signed; false only for source local
}
type DetachedUnit struct {
	LockUnit
	DetachedAt time.Time
	Models     []string
}
const LockFile = "rangka.lock"
func ReadLock(siteDir string, set *schema.Set) (*Lock, error) // no file → &Lock{Lock: 1}, nil
func ParseLock(b []byte, set *schema.Set) (*Lock, error)      // schema-checked
func (l *Lock) Bytes() []byte                                 // header comment, fixed key order, units sorted
func (l *Lock) Clone() *Lock
func (l *Lock) Unsigned() []string                            // names with Signed == false

// pkg/cache.go
type Cache struct {
	Dir string
}
func DefaultDir(siteDir string) string // $RANGKA_PACKAGES, else <parent of site>/.rangka/packages
func NewCache(dir string) *Cache
func (c *Cache) UnitDir(name, version, tree string) string // units/<name>/<version>-<tree12>
func (c *Cache) Put(p *Package, archive []byte) (string, error)
func (c *Cache) Check(name, version, tree string) (*Manifest, error) // package_missing | package_tampered
func (c *Cache) GC(keep []*Lock) ([]string, error)
```

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestLockGolden` | `ParseLock(golden).Bytes()` equals the golden byte for byte; a lock built in code with units in reverse order gives the same bytes |
  | `TestLockMissingFile` | `ReadLock` of a site without the file: `Lock == 1`, no units, nil error |
  | `TestLockSchemaError` | `source: git`: the error names `units/crm/source` |
  | `TestCachePut` | `Put` creates `units/crm/0.2.0-<tree12>/` with dirs `0555`, files `0444`, a `.ok` marker, and the archive at `archives/crm-0.2.0-<sha12>.rkpkg` `0444` |
  | `TestCachePutIdempotent` | a second `Put` of the same package returns the same dir and writes nothing (mtime unchanged) |
  | `TestCachePutNoPartialDir` | `Put` that fails halfway (inject a write error through an unexported `createHook`) leaves no `units/crm/…` dir and no temp dir |
  | `TestCachePutConcurrent` | two goroutines in the test `Put` the same package: both succeed, one dir |
  | `TestCacheCheck` | an intact unit returns its manifest; a file made writable and changed: `package_tampered`; a missing dir: `package_missing`; a dir without `.ok`: `package_missing` |
  | `TestCacheGC` | with locks naming crm 0.2.0 only, crm 0.1.0's unit dir and archive are removed, crm 0.2.0's stay, and a detached entry's tree is kept |

- [ ] **Step 2: Run them.** Run `go test ./internal/pkg -run 'Lock|Cache' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `Put` follows `bundle.extractFrom` (`kernel/internal/bundle/bundle.go:102-157`): `os.MkdirTemp` beside the target,
    write each file with `os.OpenFile(…, O_WRONLY|O_CREATE|O_EXCL|syscall.O_NOFOLLOW, 0o644)`, `VerifyDir`, chmod files
    `0444` then dirs `0555`, write `.ok`, `os.Rename`. Guard with a lock file (`flock` on `units/<name>/.lock`, as
    `writeMarker` does) so concurrent puts wait. A rename that loses to an existing complete dir removes the temp and
    returns the existing one.
  - `Bytes` writes YAML by hand in the contract §3 shape (flow maps per unit), via `rk.Scalar` for values.
- [ ] **Step 4: Verify.** Run the tests. Expected: PASS.
- [ ] **Step 5: Commit** with message `pkg: read-only package cache and rangka.lock (0004 §3, §4)`.

### Task 4: Sources and resolver

**Files:**
- Create: `kernel/internal/pkg/index.go`, `kernel/internal/pkg/resolve.go`.
- Modify: `kernel/internal/bundle/bundle.go` (add `Packages()`), `kernel/scripts/bundle-assets.sh` (copy the pinned
  `.rkpkg` files and `index.json` into `internal/bundle/files/packages/`), `.goreleaser.yaml` (run the script with the
  packages step before the build; read the pin from `kernel/packages.pin`).
- Create: `kernel/packages.pin` (one line per official unit: `name version sha256`).
- Modify: `kernel/internal/meta/version.go` (export `CompareVersions`).
- Test: `kernel/internal/pkg/index_test.go`, `kernel/internal/pkg/resolve_test.go`, `kernel/internal/meta/version_test.go`.

**Interfaces:**

```go
// meta/version.go
func CompareVersions(a, b string) int // -1, 0, 1; unreadable versions sort first

// bundle/bundle.go
// Packages lists the bundled .rkpkg files and the bundled index.json; empty when the build bundled none.
func Packages() (files map[string][]byte, index []byte)

// pkg/index.go
const DefaultIndexURL = "https://github.com/rangka-os/rangka-apps/releases/download/index/index.json"
type Index struct {
	Serial      int64                `json:"serial"`
	GeneratedAt time.Time            `json:"generated_at"`
	Units       map[string]IndexUnit `json:"units"`
}
type IndexUnit struct {
	Kind     string         `json:"kind"`
	Versions []IndexVersion `json:"versions"`
}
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
func ParseIndex(body, sig []byte, extra []Key) (*Index, error) // IndexPrefix signature
type Sources struct {
	Cache    *Cache
	IndexURL string       // RANGKA_PACKAGE_INDEX, else system.rk packages.index, else DefaultIndexURL
	Client   *http.Client // 30 s timeout; https only
	Offline  bool         // --offline, and always in request-only mode
	Extra    []Key
}
// Refresh downloads, verifies and stores the index; a lower serial is package_tampered; unreachable is package_fetch_unavailable.
func (s *Sources) Refresh(ctx context.Context) (*Index, error)
// Index returns the cached index, else the bundled one (nil when neither exists).
func (s *Sources) Index() (*Index, error)
// Ensure makes name@version available in the cache: cache, then bundle, then the network.
// Offline and not found: package_not_cached. Online and not found anywhere: package_missing.
func (s *Sources) Ensure(ctx context.Context, name, version string) (*Manifest, LockUnit, error)

// pkg/resolve.go
type Want struct {
	Name  string
	Range string // "" = the highest version that fits every requirer
}
type Resolution struct {
	Units   map[string]LockUnit // the closure, with versions picked
	Yanked  []string            // already-locked yanked versions kept (warning)
}
// Resolve picks versions for wants plus their requires closure, keeping locked versions that still fit.
// A fresh pick of a yanked version is package_yanked; a range no version meets is package_missing.
func Resolve(idx *Index, cur *Lock, wants []Want, kernel string) (*Resolution, error)
```

**Steps:**

- [ ] **Step 1: Write the failing tests.** Serve an index and archives from `httptest.NewTLSServer`, with
  `Sources.Client = srv.Client()`.

  | Test | Expectation |
  |---|---|
  | `TestCompareVersions` | `1.10.0 > 1.9.0`, `2.0.0 > 1.99.9`, equal is 0 |
  | `TestParseIndexSignature` | a valid `index.sig` parses; a changed body: `package_bad_signature`; signed with `PackagePrefix` instead of `IndexPrefix`: `package_bad_signature` |
  | `TestRefreshSerialReplay` | serial 412 accepted and stored in `index/serial`; a later 411: `package_tampered`; 412 again: accepted |
  | `TestRefreshHTTPSOnly` | an `http://` URL: `package_fetch_unavailable`, no request made |
  | `TestRefreshSizeCap` | an index body over its cap (4 MiB): refused while reading |
  | `TestRefreshUnreachable` | a closed server: `package_fetch_unavailable` |
  | `TestEnsureOrder` | a version in the cache makes no request; one only in `bundle.Packages()` (through an unexported `bundled` hook) is put into the cache with `source: bundled`; one only on the server is downloaded with `source: index`, its archive `sha256` checked |
  | `TestEnsureOffline` | `Offline` and not cached or bundled: `package_not_cached`, no request |
  | `TestEnsureArchiveShaMismatch` | the server's archive differs from the index `sha256`: `package_tampered` |
  | `TestResolveClosure` | `install crm` picks crm 0.2.0 plus contacts `^1.3` → 1.3.0 |
  | `TestResolveKeepsLocked` | contacts locked at 1.3.0 and still fitting stays 1.3.0 when crm is added |
  | `TestResolveYanked` | the only fitting version is yanked: `package_yanked`; an already-locked yanked version stays, listed in `Yanked` |
  | `TestResolveKernelRange` | versions whose `rangka` does not cover `kernel` are skipped; none left: `package_missing` with "butuh kernel" in the message |

- [ ] **Step 2: Run them.** Run `go test ./internal/pkg ./internal/meta -run 'Index|Refresh|Ensure|Resolve|CompareVersions' -count=1`.
  Expected: FAIL.
- [ ] **Step 3: Implement.** `Refresh` and `Ensure` are synchronous (no goroutines). Write the cached index files with
  the same temp-and-rename pattern. `bundle-assets.sh` reads `packages.pin`, downloads each archive and the index once
  per release build, checks `sha256`, and copies them in; `clean` removes them.
- [ ] **Step 4: Verify.** Run the tests and `go test ./internal/bundle -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** with message `pkg: signed index, bundled fallback and resolver (0004 §2)`.

### Task 5: Loader integration

**Files:**
- Modify: `kernel/internal/meta/package.go` (add `PackageUnit`).
- Modify: `kernel/internal/meta/registry.go`: `Options` (:126) gains `Packages`; `LoadOpts` (:150-169) appends package
  units after directory units, reports `package_shadowed`, and loads detached units; `resolveInstalled` (:522) never
  installs a detached unit; add `(*Registry).DetachedModels()`.
- Modify: `kernel/internal/meta/types.go` (`App` at :203 gains `Source`, `Tree`, `Key`, `Detached`, `DataSteps`).
- Modify: `kernel/internal/meta/validate_compose.go` (`uninstalledModels` at :67: a model of a detached unit named by an
  overlay, a layout entry or a `numbering` key gives the warning `detached_model`; company models, company flows and
  site dashboards stay `uses_uninstalled_model`).
- Create: `kernel/internal/pkg/units.go` (`Units`).
- Modify: `kernel/internal/server/server.go` (`LoadRegistry` at :99 builds `Packages`; `Config` gains `PackagesDir`,
  `AllowUnsignedPackages`), `kernel/cmd/rangka/common.go` (`--packages`, default `pkg.DefaultDir(site)`; `registry()`
  at :36 passes `Packages`), `kernel/cmd/rangka/serve.go` (:60-67: `RANGKA_PACKAGES`, `--allow-unsigned-packages`,
  refused unless `--deploy dev|desktop`), `kernel/internal/api/catalogue.go:134` (`"source": a.Source`, default
  `directory`), `kernel/internal/api/system.go` (`Status` reports `packages.unsigned` and `packages.yanked`).
- Test: `kernel/internal/meta/packages_test.go`, `kernel/internal/pkg/units_test.go`,
  `kernel/cmd/rangka/serve_test.go` (unsigned refusal).

**Interfaces:**

```go
// meta/package.go
type PackageUnit struct {
	Name, Kind, Version, Tree string
	Dir                       string // the cache's .../unit directory (read-only)
	Source, Key               string
	Detached                  bool
	DataSteps                 []DataStep
	Hooks                     []string
	Rangka                    string
}

// meta/registry.go
type Options struct {
	AppsDir, SiteDir, ConnectorsDir, ModulesDir string
	Packages                                    []PackageUnit
}
func (r *Registry) DetachedModels() map[string]string // model → unit, for detached units only
func (r *Registry) IsPackage(unit string) bool

// meta/types.go App gains
	Source    string // directory | bundled | index | local
	Tree      string
	Key       string
	Detached  bool
	DataSteps []DataStep

// pkg/units.go
// Units checks every locked and detached tree in the cache (VerifyDir) and returns them for the loader.
func Units(l *Lock, c *Cache) ([]meta.PackageUnit, error)
```

**Steps:**

- [ ] **Step 1: Write the failing tests.** Build packages with `pkgtest` into a temp cache.

  | Test | Expectation |
  |---|---|
  | `TestLoadPackageUnit` | a site whose `config.modules` names `pipeline`, with pipeline only in `Packages`: `reg.Model("lead") != nil`, `reg.App["pipeline"].Source == "index"`, docs keyed `modules/pipeline/models/lead.rk` |
  | `TestPackageShadowed` | pipeline both in `Packages` and in `ModulesDir`: error `package_shadowed` on the directory unit's file |
  | `TestDetachedNotInstalled` | pipeline detached and named in `config.modules`: not installed, `reg.Model("lead") == nil`, `DetachedModels()["lead"] == "pipeline"` |
  | `TestDetachedOverlayWarns` | `custom/lead.rk` on a detached model: warning `detached_model`, no error |
  | `TestDetachedCompanyModelErrors` | a company model linking `to: lead`: error `uses_uninstalled_model` |
  | `TestUnitsTampered` | a cached file changed: `Units` returns `package_tampered`, and `server.LoadRegistry` returns an error containing it |
  | `TestCatalogueSource` | `GET /api/v1/catalogue` reports `"source": "index"` for a package unit and `"directory"` for the rest |
  | `TestServeRefusesUnsignedLock` | a lock with `signed: false`: `serve` fails without `--allow-unsigned-packages`, and with it on `--deploy docker`; it starts with `--deploy desktop` and `/system/status` carries the warning |
  | `TestNoPackagesUnchanged` | every existing `testdata/` site loads with `Packages == nil` exactly as before (same `rep.All()`) |

- [ ] **Step 2: Run them.** Run `go test ./internal/meta ./internal/pkg ./internal/api ./cmd/rangka -run 'Package|Detached|Units|CatalogueSource|Unsigned|NoPackages' -count=1`.
  Expected: FAIL.
- [ ] **Step 3: Implement.**
  - In `LoadOpts`, a package unit is a `unit{name, dir, stem, prefix}` with `dir = p.Dir`; build the `App` exactly as
    for a directory unit, then set the package fields. Before appending, a directory unit with the same name is
    reported `package_shadowed` and the package unit wins.
  - `relItems` (`changeset/actions.go:354`) and `Report.rel` must map a package unit's cache path to its prefix; add
    the mapping in `Report` (a `prefixes map[dir]prefix` the loader fills).
  - `Units` refuses `source: local, signed: false` entries unless the caller allows them; the server allows them only
    with `AllowUnsignedPackages` and `DeployTarget` `dev` or `desktop`, and never when `RequestOnly`.
- [ ] **Step 4: Verify.** Run the tests, `go test ./internal/meta ./internal/server ./internal/api -count=1`, and
  `make compare-python`. Expected: PASS and identical.
- [ ] **Step 5: Commit** with message `meta: load package units, detached units, package_shadowed (0004 §3, §7)`.

### Task 6: DDL safety, data steps and the purge primitive

**Files:**
- Modify: `kernel/internal/store/ddl.go`: `PlanSteps` (:348-463) takes a `keep` set; `MigrateOpts` (:521) gains `Keep`
  and `DataSteps`; `MigrateWith` (:539) fills `Keep` from the registry and applies data steps first.
- Modify: `kernel/internal/store/system.sql` (add `rk_package_steps`).
- Create: `kernel/internal/store/packages.go` (data steps and purge).
- Modify: callers of `PlanSteps` (`changeset/actions.go:472`, `store/ddl.go:467`, `:557`).
- Test: `kernel/internal/store/packages_test.go`, additions to `kernel/internal/store/migrate_test.go`.

**Interfaces:**

```go
// store/ddl.go
func PlanSteps(desired []Table, live *Live, now time.Time, allowDestructive bool, keep map[string]bool) (steps []Step, notes []string)
type MigrateOpts struct {
	// existing fields …
	Keep map[string]bool // extra tables to keep; MigrateWith always adds KeepTables(reg)
}
// KeepTables is the set of r_<model> tables of the registry's detached models (contract 0004 §7).
func KeepTables(reg *meta.Registry) map[string]bool

// store/packages.go
type PendingStep struct {
	Unit string
	Step meta.DataStep
}
// PendingDataSteps lists the installed package units' data steps not yet in rk_package_steps, in version then id order.
func PendingDataSteps(ctx context.Context, q pg.Querier, reg *meta.Registry) ([]PendingStep, error)
// DataStepSQL is the forward and reverse SQL of one step and its risk (medium).
func DataStepSQL(s meta.DataStep, live *Live) (Step, error)
// PurgeTables drops r_<model> and every _del_*_r_<model> twin for each model, in the caller's transaction.
func PurgeTables(ctx context.Context, tx pg.Querier, models []string) (dropped []string, err error)
```

`rk_package_steps (unit text, step_id text, applied_at timestamptz not null default now(), reverse_sql text not null,
primary key (unit, step_id))`, with no `org_id` (installation-wide, like `rk_migrations`).

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestPlanStepsKeepsDetachedTables` | `r_lead` not in `desired`, in `keep`, `allowDestructive=true`, `now` 40 days later: no step touches `r_lead`, and a note says it is kept for a detached unit |
  | `TestPlanStepsKeepIgnoresOthers` | `r_old` not in `keep` with `allowDestructive=true`: renamed to `_del_…` as today |
  | `TestMigrateWithKeepsDetached` | (testdb) a registry with pipeline detached; `MigrateWith(AllowDestructive: true)`: `r_lead` keeps its rows and name |
  | `TestDataStepRenameField` | pipeline 2.0.0 declares `rename_field {model: deal, from: amount, to: value}`: after migrate the column `value` holds the old `amount` data, there is no `amount` column, one `rk_package_steps` row with the reverse `alter … rename column value to amount` |
  | `TestDataStepRenameModel` | `rename_model {from: activity, to: task}`: `r_activity` becomes `r_task` with its rows and RLS policies |
  | `TestDataStepCopyField` | `copy_field {model: deal, from: stage, to: stage_name}` on a new field: values copied in the migration transaction |
  | `TestDataStepOnce` | running migrate twice applies each step once |
  | `TestDataStepRiskMedium` | `DataStepSQL(...).Risk == "medium"` and `Destructive == false` |
  | `TestPurgeTables` | drops `r_lead` and `_del_20261101_r_lead`, leaves `r_deal`; returns both dropped names |

- [ ] **Step 2: Run them.** Run `go test ./internal/store -run 'Keep|DataStep|Purge' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - In `PlanSteps`, skip a `gone` table (`:440-461`) whose name is in `keep`, adding a note instead; the column loop
    never sees it because it is not desired.
  - In `migrate`, inside the existing transaction and before `Introspect`: run each pending data step's SQL, insert its
    `rk_package_steps` row, then plan as usual. The steps appear in `MigrateResult.Statements` (so preview and dry run
    show them).
  - `PurgeTables` uses `pg.QuoteIdent` and checks every name against `TableName(model)` or its soft-delete pattern.
- [ ] **Step 4: Verify.** Run `go test ./internal/store ./internal/changeset -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** with message `store: keep detached tables, package data steps, purge primitive (0004 §6.4, §7)`.

### Task 7: Change-set integration

**Files:**
- Modify: `kernel/internal/changeset/risk.go` (`Layer` at :13-25: `rangka.lock` is 5; `AssessWith` at :105-200:
  `case p == "rangka.lock": a.raise("high", "changes installed packages")`).
- Modify: `kernel/internal/changeset/service.go`: `roots.file` (:221-250) refuses package units' files with
  `package_read_only`; `sandbox` (:425-473) leaves the cache in place; `Service` (:160) gains `Packages`, `Backup`,
  `RequestOnly`, `KernelVersion`, `Hooks`; `Preview` (:59) gains `Packages *PackagesDiff`.
- Modify: `kernel/internal/changeset/actions.go`: `check` (:383-407) loads the sandbox's lock through `s.Packages`;
  `preview` (:507-595) fills `PackagesDiff`; `Apply` (:825-980) re-checks and runs purge; `Revert` (:1143) validates the
  restored state and refuses an applied purge.
- Create: `kernel/internal/changeset/packages.go`.
- Create: `kernel/internal/backup/verify.go` (`Verify`).
- Modify: `kernel/internal/server/server.go` (wire `Packages`, `Backup`, `Hooks`, `KernelVersion`, `RequestOnly`).
- Test: `kernel/internal/changeset/packages_test.go`, `kernel/internal/backup/verify_test.go`.

**Interfaces:**

```go
// changeset/packages.go
type PackagesDiff struct {
	Units     []UnitChange     `json:"units"`
	Steps     []store.Step     `json:"steps"`
	DataSteps []meta.DataStep  `json:"data_steps"`
	Conflicts []meta.Item      `json:"conflicts"`
	Changed   []meta.Item      `json:"changed"`
	Dormant   []meta.Item      `json:"dormant"`
	Rows      map[string]int64 `json:"rows"`
	Risks     []string         `json:"risks"`
}
type UnitChange struct {
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	From      string            `json:"from,omitempty"`
	To        string            `json:"to,omitempty"`
	Change    string            `json:"change"` // install | upgrade | uninstall | reattach | purge
	Source    string            `json:"source,omitempty"`
	Key       string            `json:"key,omitempty"`
	Changelog map[string]string `json:"changelog,omitempty"`
}
// PackageUnits loads a site's lock and returns the loader's units (pkg.ReadLock + pkg.Units); set by the server.
type PackageUnits func(siteDir string) ([]meta.PackageUnit, error)
// conflicts returns the after-report's site-file errors whose (file, where, code) is not in the live report.
func conflicts(live, after []meta.Item, units []UnitChange) []meta.Item
// fieldChanges returns overlay_field_changed warnings: overlay-named fields whose type, options, to or required changed.
func fieldChanges(before, after *meta.Registry) []meta.Item
// purgedUnits are units in the before lock's detached set and in neither set of the after lock.
func purgedUnits(before, after []byte) []string
func (s *Service) packagesDiff(ctx context.Context, cs *ChangeSet, after *meta.Registry, v *Validation) (*PackagesDiff, error)
func (s *Service) applyChecks(after *meta.Registry) error // package_missing, package_tampered, hook_unavailable, kernel_too_old
func (s *Service) purge(ctx context.Context, cs *ChangeSet, units []string) (backupPath string, err error)

// changeset.Service gains
	Packages      PackageUnits                           // nil = no packages (every existing test)
	Backup        func(ctx context.Context) (string, error) // whole-installation backup, verified; returns the path
	RequestOnly   bool
	KernelVersion string
	Hooks         func(name string) bool

// backup/verify.go
// Verify reads an archive back and checks every file against its manifest's sums.
func Verify(path string) (*Manifest, error)
```

**Steps:**

- [ ] **Step 1: Write the failing tests.** Use an in-repo app fixture plus `pkgtest` packages (pipeline 1.0.0, 1.1.0,
  2.0.0) in a temp cache, a testdb, and a `Service` whose `Reload` reloads a registry from the dirs.

  | Test | Expectation |
  |---|---|
  | `TestLockIsLayer5High` | `Layer("rangka.lock") == 5`; any op on it assesses high with "changes installed packages" |
  | `TestPackageReadOnly` | proposing a `patch` of `modules/pipeline/models/lead.rk` while pipeline is a package: 422 `package_read_only` with the Indonesian message; the same path for a directory unit is accepted |
  | `TestPackagesConflictsOnlyNew` | a live site already has an `unknown_field` in `custom/x.rk`; upgrading pipeline to 2.0.0 adds `custom/deal.rk labels/amount unknown_field`: `Conflicts` has only the second, with `unit` and `1.0.0→2.0.0`, and the status is `invalid` |
  | `TestOverlayFieldChanged` | a label overlay on `value`, which 1.1.0 retypes `data`→`currency`: `Changed` has `overlay_field_changed`, status `previewed` |
  | `TestPackagesDiffUnitsAndSteps` | upgrade 1.0.0→1.1.0: `Units` is one `upgrade` with the changelog; `Steps` has the medium retype; no `Destructive` step |
  | `TestDataStepsInPreview` | upgrade to 2.0.0 lists `rename_field` in `DataSteps` |
  | `TestApplyRechecksCache` | approve, then remove the cached 1.1.0 dir: apply answers 409 `package_missing` and the lock on disk is unchanged |
  | `TestApplyHookUnavailable` | a package naming hook `crm.unknown`: validate reports `hook_unavailable`; apply (forced past validate in the test) answers 409 `hook_unavailable` |
  | `TestApplyKernelTooOld` | a package with `rangka: ^9.0`: `kernel_too_old` |
  | `TestPackagePlansRaceStaleBase` | two upgrade change sets built from the same lock, both approved: the first applies, the second answers 409 `stale_base`, and the lock is the first one's |
  | `TestRevertRestoresLock` | revert of an applied upgrade restores the old lock bytes and `config.rk`, and the registry reports 1.0.0 |
  | `TestRevertRefusedOnNewConflict` | after upgrading to 1.1.0, an applied overlay change set uses a field new in 1.1.0; reverting the upgrade is refused 422 with that overlay's `unknown_field` in the detail |
  | `TestUninstallDetaches` | uninstall moves pipeline to `detached` with its models; `Dormant` lists `custom/lead.rk` as `detached_model`; `Rows["lead"]` is the row count |
  | `TestUninstallBlockedByCompanyModel` | a company model links `to: lead`: `invalid` with `uses_uninstalled_model` on that file |
  | `TestPurgeBackupFailsDropsNothing` | `Backup` returns an error: apply fails, `r_lead` still exists, the lock still has the detached entry |
  | `TestPurgeDropsOnlyDetached` | purge of detached pipeline drops `r_lead`, `r_deal`, `r_activity` and their `_del_` twins, keeps every other table, writes an audit row `package.purged`, deletes the dormant overlays, and `Preview.Reversible == false` |
  | `TestPurgeRefusedWhenLinked` | an installed model links to `lead`: apply refused with `uses_uninstalled_model` |
  | `TestPurgeIrreversible` | revert of an applied purge: 409 `purge_irreversible`, the message names the backup path |
  | `TestPurgeRequestOnly` | `RequestOnly`: apply of a purge answers 409 `purge_needs_operator` |
  | `TestBackupVerify` | `backup.Verify` of a fresh archive passes; a truncated archive fails |

- [ ] **Step 2: Run them.** Run `go test ./internal/changeset ./internal/backup -run 'Lock|Package|Overlay|DataSteps|Apply|Revert|Uninstall|Purge|BackupVerify' -count=1`.
  Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `roots.file` gets a `pkgs map[string]bool` (units the live registry loads as packages); `Service.live()` fills it.
    The sandbox's roots carry the same set, so a sandbox op cannot write into the cache either.
  - `check`: after `sandbox`, call `s.Packages(r.site)` and pass the result as `meta.Options.Packages`. An error from
    it becomes a validation error with its code (`package_missing`, `package_tampered`).
  - `preview`: when an op touches `rangka.lock`, compute the live report once (validate the live dirs), call
    `packagesDiff`, and put its `Conflicts` into `v.Errors` so the status is `invalid`. `Rows` uses the existing
    `removedRows` (`actions.go:290`) path. `Steps` uses `store.PlanSteps(..., false, store.KeepTables(after))`.
  - `Apply`: after the re-check and the risk re-assessment (`:903-924`), call `applyChecks`. When `purgedUnits` is not
    empty: refuse in request-only mode, call `s.Backup`, then in one transaction `store.PurgeTables` and the audit
    row, then write the files and `Reload`.
  - `Revert`: re-validate the restored file set in a sandbox; new conflicts refuse it (422, the items in `Detail`).
    A change set whose ops purged a unit answers `purge_irreversible`.
- [ ] **Step 4: Verify.** Run `go test ./internal/changeset ./internal/backup ./internal/server -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** with message `changeset: package locks as change sets, plan diff, re-checks, purge (0004 §5–§7)`.

### Task 8: Planner, REST, MCP and request-only gates

**Files:**
- Create: `kernel/internal/packages/planner.go`.
- Create: `kernel/internal/api/packages.go`.
- Modify: `kernel/internal/api/server.go` (routes beside the catalogue at :288-289).
- Modify: `kernel/internal/mcp/mcp.go` (tool `rangka_packages` in the tool list and dispatch; add it to
  `assistantTools` at :272).
- Modify: `kernel/internal/server/requestonly.go` and `kernel/internal/server/server.go` (build the `Planner` with
  `Sources.Offline = cfg.RequestOnly`).
- Test: `kernel/internal/packages/planner_test.go`, `kernel/internal/server/packages_api_test.go`,
  `kernel/internal/mcp/packages_test.go`.

**Interfaces:**

```go
// packages/planner.go
type Planner struct {
	Changes     *changeset.Service
	Sources     *pkg.Sources
	Schemas     *schema.Set
	SiteDir     string
	Kernel      string // this kernel's version, for rangka ranges
	RequestOnly bool
	Reg         func() *meta.Registry
}
type Request struct {
	Install   []string `json:"install,omitempty"`
	Upgrade   []string `json:"upgrade,omitempty"` // empty slice (not nil) = every unit
	Uninstall []string `json:"uninstall,omitempty"`
	To        string   `json:"to,omitempty"`       // with one upgrade name: move its config range (0032 §8)
	Offline   bool     `json:"-"`
}
type Status struct {
	Installed []InstalledUnit `json:"installed"`
	Detached  []DetachedUnit  `json:"detached"`
	Updates   []Update        `json:"updates"`
	Index     IndexStatus     `json:"index"`
}
type InstalledUnit struct {
	Name, Kind, Version, Source, Key, Check string
	InstalledBy                             string `json:"installed_by,omitempty"`
}
type DetachedUnit struct {
	Name, Kind, Version string
	DetachedAt          time.Time
	Rows                map[string]int64
}
type Update struct {
	Name, From, To string
	Major          bool
	Changelog      map[string]string
}
type IndexStatus struct {
	URL         string    `json:"url"`
	Serial      int64     `json:"serial"`
	RefreshedAt time.Time `json:"refreshed_at"`
	Offline     bool      `json:"offline"`
	RequestOnly bool      `json:"request_only"`
}
func (p *Planner) Status(ctx context.Context) (*Status, error)
// Plan builds the ops, then ProposeFrom(…, "package"), Validate and (when validated) Preview.
func (p *Planner) Plan(ctx context.Context, a changeset.Actor, r Request) (*changeset.ChangeSet, error)
func (p *Planner) Purge(ctx context.Context, a changeset.Actor, name, confirm string) (*changeset.ChangeSet, error)
func (p *Planner) Refresh(ctx context.Context) (*pkg.Index, error) // package_fetch_unavailable in request-only mode
func (p *Planner) DetachedRows(ctx context.Context, a engine.Actor, model string, limit, offset int) ([]store.Record, int64, error)
```

REST, all under `a(...)`:
- `GET /api/v1/packages` → `Status`;
- `POST /api/v1/packages/plan` → 201 change set;
- `POST /api/v1/packages/refresh` → `{serial, refreshed_at}`;
- `POST /api/v1/packages/purge` `{name, confirm}` → 201 change set; `confirm != name` is 422 `bad_request`;
- `GET /api/v1/packages/detached/{model}?limit=&offset=&format=csv` → owner only.

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestPlanInstall` | `Plan{Install: [pipeline]}`: ops are a `replace` of `rangka.lock` with `base` and a `config.rk` patch adding `pipeline` to `config.modules`; `source == "package"`; status `previewed`; risk high |
  | `TestPlanUpgradeAll` | `Upgrade: []` bumps every unit that has a fitting newer version, and touches no `config.rk` |
  | `TestPlanUpgradeTo` | `Upgrade: [pipeline], To: "^2.0"` also patches the range in `config.modules` |
  | `TestPlanUninstall` | the units no other installed unit needs move to `detached` with their `models`; `config.rk` loses the name |
  | `TestPlanReinstall` | `Install` of a detached unit moves it back to `units`, `UnitChange.Change == "reattach"` |
  | `TestPlanYanked` | install of a yanked-only version: 422 `package_yanked` |
  | `TestRESTPackages` | `GET /packages` for a person with `meta.changesets.propose` lists installed, detached, updates and index; without it, 403 |
  | `TestRESTPlanAssistantForbidden` | an assistant token (`Via ai`): `POST /packages/plan` is 403 `ai_forbidden`; `GET /packages` is 200 |
  | `TestRESTPurgeConfirm` | `confirm` differs: 422; a non-owner: 403; the owner with `confirm == name`: 201, change set `previewed` |
  | `TestRESTDetachedRows` | owner: 200 with paged rows of `lead` and `X-Total-Count`; `format=csv` gives a CSV; another role: 403 |
  | `TestRequestOnlyPackageGates` | a request-only server: plan of an uncached version is 409 `package_not_cached` with no outbound request; `refresh` is 409 `package_fetch_unavailable`; plan of a cached version is 201 |
  | `TestMCPPackages` | `rangka_packages` returns the same as `GET /packages` for a person and for the assistant; there is no MCP tool that plans |

- [ ] **Step 2: Run them.** Run `go test ./internal/packages ./internal/server ./internal/mcp -run 'Plan|REST|RequestOnlyPackage|MCPPackages' -count=1`.
  Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `Plan`: read the live lock (`pkg.ReadLock`) and its file hash for `base`; `Resolve`; `Sources.Ensure` each new
    version (offline in request-only mode); build the new lock and its `Bytes()`; build the `config.rk` patch the way
    `catalogueOps` (`api/catalogue_propose.go`) does; title `Pasang <title>`, `Perbarui <title> <from> → <to>`,
    `Lepas <title>`, `Pasang lagi <title>`, `Hapus data <title>`.
  - Handlers follow `proposeCatalogue` (`api/catalogue_propose.go:24`): `mayReadCatalogue` for reading and planning,
    `ai_forbidden` for `c.p.Via == "ai"` on writes, errors through `csFail`, and `*pkg.Error` mapped to its status
    from the contract table.
- [ ] **Step 4: Verify.** Run `go test ./internal/packages ./internal/api ./internal/server ./internal/mcp -count=1`.
  Expected: PASS.
- [ ] **Step 5: Commit** with message `packages: planner, REST, MCP rangka_packages, request-only gates (0004 §5, §11)`.

### Task 9: CLI

**Files:**
- Create: `kernel/cmd/rangka/packages.go`.
- Modify: `kernel/cmd/rangka/main.go` (usage at :13-46 and the dispatch at :49-81: `install`, `upgrade`, `uninstall`,
  `rollback`, `purge`, `packages`, `package`).
- Test: `kernel/cmd/rangka/packages_test.go`.

**Interfaces:**

```go
func cmdInstall(args []string) int   // install <name…> [--offline] [--allow-unsigned <dir|file.rkpkg>] [--adopt] (Task 10)
func cmdUpgrade(args []string) int   // upgrade [name…] [--to <range>] [--offline]
func cmdUninstall(args []string) int // uninstall <name…>
func cmdRollback(args []string) int  // rollback: prints the last applied package change set and its Console link; reverting needs a person (mayApprove), so the owner presses Kembalikan there
func cmdPurge(args []string) int     // purge <name> --confirm <name> | purge --changeset <id> (operator apply of an owner-approved purge)
func cmdPackages(args []string) int  // packages list|verify [--refresh-signatures]|fetch [--all] [name@version…]|gc
func cmdPackage(args []string) int   // package build <srcdir> [--out dir] | package sign <file.rkpkg> --key-file <f> --key-id <id>
// planAndPrint runs Planner.Plan as the CLI actor and prints the plan and the Console link; it never approves.
func planAndPrint(ctx context.Context, p *packages.Planner, r packages.Request, out io.Writer) (exit int)
func consoleLink(reg *meta.Registry, id string) string // auth.issuer (or http://localhost:8080) + "/console/#/changesets/" + id
```

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestCLIInstallStopsAtPreviewed` | `rangka install pipeline` against a testdb: exit 0, output has the unit diff, "Setujui di Console:" and a link ending `/console/#/changesets/<id>`; the change set is `previewed`; the lock on disk is unchanged |
  | `TestCLIHasNoYes` | `rangka install pipeline --yes`: exit 2, "flag provided but not defined" |
  | `TestCLIUpgradeConflictExit` | an upgrade with conflicts prints each `file where: message` and exits 1 |
  | `TestCLIPurgeConfirm` | `rangka purge pipeline` without `--confirm`: exit 2; `--confirm crm`: exit 2 |
  | `TestCLIPurgeChangeset` | `rangka purge --changeset <id>` of an approved purge applies it (backup written to `RANGKA_BACKUP_DIR`); of an unapproved one: exit 1 `not_approved` |
  | `TestCLIRollbackPrintsLink` | after an applied upgrade, `rangka rollback` prints its id and Console link and changes nothing; the change set is still `applied` |
  | `TestCLIAllowUnsigned` | `rangka install --allow-unsigned ./dir` on `--deploy dev`: lock entry `source: local, signed: false`; on `--deploy docker`: exit 1 |
  | `TestCLIPackageBuildSign` | `package build` then `package sign` produce a file that `pkg.Read` accepts with the test key |
  | `TestCLIPackagesVerify` | `packages verify` exits 0 on an intact cache and 1 with `package_tampered` after a change |
  | `TestCLIPackagesGC` | `packages gc` removes an unreferenced version and prints it |

- [ ] **Step 2: Run them.** Run `go test ./cmd/rangka -run 'CLI' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Each command builds the same `server.Config`-derived `changeset.Service` and `Planner` as
  `serve` (without HTTP). Planning acts as `changeset.Actor{ID: "cli", Org: <org>}`, with no role and `Human: false`,
  so it can never approve or revert (`mayApprove`, `changeset/actions.go:651`, needs a person). `purge --changeset`
  applies an owner-approved purge as `changeset.Actor{Kind: "system", ID: "operator", Org: <org>, Roles: []string{"owner"}}`:
  `Apply` needs an approver role but not a person (`isApprover`, `actions.go:639`), and the approval itself came from
  the owner in the Console.
- [ ] **Step 4: Verify.** Run `go test ./cmd/rangka -count=1`. Expected: PASS (except known failures).
- [ ] **Step 5: Commit** with message `cli: install, upgrade, uninstall, rollback, purge, packages, package (0004 §5)`.

### Task 10: `rangka install --adopt`

**Files:**
- Create: `kernel/internal/packages/adopt.go`.
- Modify: `kernel/cmd/rangka/packages.go` (`--adopt` on `install`).
- Test: `kernel/internal/packages/adopt_test.go`.

**Interfaces:**

```go
type AdoptReport struct {
	Adopted []AdoptedUnit `json:"adopted"` // tree equals an official version
	Edited  []EditedUnit  `json:"edited"`  // stays a directory unit
}
type AdoptedUnit struct {
	Name, Kind, Version, Tree string
}
type EditedUnit struct {
	Name    string
	Nearest string     // the official version sharing the most file hashes
	Files   []FileDiff // per file: added, removed or changed, with a unified diff for changed .rk files
}
type FileDiff struct {
	Path   string
	Change string // added | removed | changed
	Diff   string
}
// Adopt computes each directory unit's tree, matches the index and the bundle, and proposes one change set:
// a replace of rangka.lock plus a delete op for every file of each adopted copy. It stops at previewed.
func (p *Planner) Adopt(ctx context.Context, a changeset.Actor) (*AdoptReport, *changeset.ChangeSet, error)
func TreeOfDir(dir string) (string, []pkg.File, error)
```

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestAdoptCleanCopy` | `modules/contacts` byte-equal to contacts 1.0.0: report lists it as adopted; the change set has a lock replace adding contacts 1.0.0 and a `delete` op per file; after approve and apply the directory is gone, `reg.App["contacts"].Source == "bundled"`, and `config.rk` is unchanged |
  | `TestAdoptEditedCopy` | one model changed: listed in `Edited` with `Nearest == "1.0.0"` and that file's diff; no op touches it |
  | `TestAdoptNothing` | no matching unit: no change set, report empty, exit 0 |
  | `TestAdoptNoShadowAfter` | the sandbox validates with no `package_shadowed` (the copy is deleted in the same change set) |

- [ ] **Step 2: Run them.** Run `go test ./internal/packages -run Adopt -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** `TreeOfDir` uses the same path rules and `TreeHash` as `pkg.Build`, with paths prefixed
  `unit/`. `package_read_only` only guards units the live lock pins, so deleting the copy's files is allowed.
- [ ] **Step 4: Verify.** Run `go test ./internal/packages ./cmd/rangka -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** with message `packages: rangka install --adopt for forked projects (0004 §10)`.

### Task 11: Console — "Paket" and "Rencana paket"

**Files:**
- Modify: `web/console/console.js`: nav entry `{ id: "packages", label: "Paket", icon: "store", group: "Lapis 5 · Aplikasi" }`
  after Katalog (:216); new `PackagesScreen` beside `CatalogueScreen` (:785-851); the screen switch (:1200); a
  `PackagePlanPanel` on the change-set page; a source column and "Versi baru tersedia" badge in `CatalogueScreen`.
- Modify: `web/console/api.js` (`packages`, `packagesPlan`, `packagesRefresh`, `packagesPurge`, `packagesDetached`
  beside `catalogueChange` at :391, and the demo backend at :342).
- Modify: `web/console/build_demo.py` (a `build_packages()` beside `build_catalogue` at :660, and a demo upgrade change
  set with conflicts).
- Modify: `web/console/test_console.py` (a section after the catalogue checks at :183-194).

**Interfaces:**
- `api.packages() → Promise<Status>`, `api.packagesPlan(body) → Promise<ChangeSet>`, `api.packagesRefresh()`,
  `api.packagesPurge(name, confirm)`, `api.packagesDetached(model, {limit, offset})`.
- `PackagePlanPanel({ plan })` renders `preview.packages`; it renders nothing when `plan` is absent.

**Steps:**

- [ ] **Step 1: Write the failing checks** in `test_console.py` (demo mode, widths 1280 and 400):
  1. `#/packages` shows the tables "Terpasang", "Pembaruan" and "Dilepas", and the index line.
  2. "Perbarui" on pipeline opens the change-set page with "Rencana paket": the unit diff `1.0.0 → 2.0.0`, a DDL step
     tagged "sedang", a data step, and a conflict group `custom/deal.rk` with "Buka di Ubah".
  3. "Hapus data" asks for the unit name; the button stays disabled until it matches, and the dialog says
     "Cadangan diambil dulu".
  4. With the demo flag `request_only`, "Muat ulang indeks" and "Hapus data" are disabled with the reason shown.
  5. Katalog shows the source column and a "Versi baru tersedia" badge on pipeline.
- [ ] **Step 2: Run them.** Run `python3 web/console/build_demo.py && python3 web/console/test_console.py`. Expected:
  FAIL.
- [ ] **Step 3: Implement**, following `CatalogueScreen`'s structure and the existing `R.*` components. Each action
  calls the API and navigates to `/changesets/<id>`.
- [ ] **Step 4: Verify.** Run the same commands, then `node --test web/app/test/*.test.js`. Expected: all pass.
- [ ] **Step 5: Commit** with message `console: Paket screen and Rencana paket panel (0004 §9)`.

### Task 12: Acceptance tests, fixtures and docs

**Files:**
- Create: `kernel/testdata/packages/src/pipeline-1.0.0/`, `pipeline-1.1.0/`, `pipeline-2.0.0/`, `contacts-1.0.0/`
  (unit sources; 1.1.0 widens `deal.value` from `data` to `currency`; 2.0.0 removes `deal.amount`, retypes
  `deal.stage` from select to data, and declares one `rename_field`), plus a site
  `kernel/testdata/packages/site/` with `config.rk` and `custom/`.
- Create: `kernel/internal/server/packages_upgrade_test.go`, `kernel/internal/server/packages_reattach_test.go`.
- Modify: `kernel/cmd/rangka/packages_test.go` (an end-to-end CLI run).
- Modify: `docs/contracts/0004-app-packages-and-upgrades.md` status line, to "implemented in rangka-os (<date>)", and
  `docs/contracts.md` (the `/packages` routes in the REST table).

**Steps:**

- [ ] **Step 1: Write the failing scenarios** (testdb, packages built and signed at test time with `pkgtest.Keys`).
  - `TestUpgradeOverlayOnChangedField`:
    1. `custom/deal.rk` has `labels: {amount: …}` and `options: {stage: [...]}`. Plan pipeline 2.0.0: status
       `invalid`; `preview.packages.conflicts` contains `custom/deal.rk labels/amount unknown_field` and
       `custom/deal.rk options/stage not_select`; the lock on disk and `/api/v1/meta`'s version are unchanged; apply
       answers 409 `not_approved`.
    2. With only a label overlay on `value`, plan 1.1.0: `overlay_field_changed` in `changed`; approve and apply; the
       overlay label is in `/meta`, a record's `x_` value is unchanged, and the DDL step is `medium`, not destructive.
    3. Revert: the lock is 1.0.0 again, the added column stays, and the registry reports 1.0.0.
  - `TestUninstallReinstallKeepsRecords`:
    1. Install pipeline; create `LEAD-0001` with an `x_` overlay field value; uninstall; apply.
    2. `r_lead` exists with the same row count; `GET /api/v1/r/lead` is 404; `custom/lead.rk` is on disk; validation
       shows `detached_model`.
    3. `store.MigrateWith(AllowDestructive: true)` renames nothing to `_del_`.
    4. Reinstall and apply: `GET /api/v1/r/lead/LEAD-0001` returns the record with its `x_` value; the next lead is
       `LEAD-0002`.
  - `TestCLIEndToEnd`: `rangka install pipeline` prints the link; approving through the REST API as the owner and
    applying gives the lock with pipeline 1.0.0.
- [ ] **Step 2: Run them.** Run `go test ./internal/server ./cmd/rangka -run 'UpgradeOverlay|UninstallReinstall|CLIEndToEnd' -count=1`.
  Expected: FAIL before the fixtures, PASS after.
- [ ] **Step 3: Full verification.**
  - `go test -count=1 -timeout 30m ./...` in `kernel/`: everything passes except the known failures.
  - `make compare-python`: identical.
  - `node --test web/app/test/*.test.js` and `python3 web/console/test_console.py`: pass.
- [ ] **Step 4: Commit** with message `packages: acceptance tests, fixtures and docs (0004)`.

---

## After the plan

- Security review (archive reader, cache permissions, key handling), then fix rounds until APPROVED, then a PR with
  `Closes #392`.
- Out of this repository, tracked as follow-ups of #392:
  - **rangka-apps:** a release workflow that runs `rangka package build` and signs with key A per tag (the GitHub
    Actions environment with a required reviewer), publishes `<name>-v<version>` releases, and updates the rolling
    `index` release with a higher `serial`. Generate key B offline now and send its public half for `keys.go`.
  - **rangka-cloud:** the shared read-only package store per region, the release job running
    `rangka packages fetch --all`, the purge one-off (`rangka purge --changeset <id>`), and the per-tenant adopt run.
  - **`npm create`:** write `rangka.lock` (from the bundled index) instead of copying modules and apps.
