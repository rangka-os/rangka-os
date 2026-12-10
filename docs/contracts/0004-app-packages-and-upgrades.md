# 0004: App packages and upgrades

Status: implemented in rangka-os (3 Dec 2026; proposed 2 Dec 2026, accepted in principle 1 Nov 2026) · Owner of the change: rangka-os (kernel, schema,
Console) · Affects: rangka-apps (release workflow: build, sign and publish `.rkpkg` per tag), rangka-cloud (one shared
read-only package store per region), `npm create` (writes `rangka.lock` instead of copying units) · Builds on: 0001
(modules and apps), 0005 §2 (backup contents, `rangka.lock` included) and §3 (safe migrations), 0014 §5 (change-set
ops with a `base` hash), the change-set rules in `docs/contracts.md` ("Change set paths", approval and revert), 0016
(site company module), 0032 (free module composition: `config.modules`, ranges, §3 risk, §8 upgrades), 0036
(catalogue in the platform, §9 packages from the index), 0040 (request-only kernel, §5 pooling, §6 `rk_meta_version`),
0076 (module defaults) · Issue: rangka-os/rangka-os#392

## Context

- **A project is a copy.** `npm create @rangka-os` copies modules, apps and connectors into every project
  (`npm/create/index.js:1-6`), and `env.example` points `RANGKA_APPS` and `RANGKA_MODULES` at those copies. Rangka
  Cloud bakes one `rangka-apps` checkout into `/opt/catalogue`. Every installation is a fork: when CRM 0.2 ships, no
  installation can upgrade.
- **The loader only knows directories.** `meta.LoadOpts` (`kernel/internal/meta/registry.go:150`) builds one list of
  units from `ModulesDir` and `AppsDir`; `resolveInstalled` (`:522`) takes `config.apps`, `config.modules` or the
  plan's apps and follows `modules` and `requires`. The catalogue API reports `"source": "directory"` for every unit
  (`kernel/internal/api/catalogue.go:134`). There is no `install`, `upgrade` or `rollback` command.
- **The parts already exist.**
  - Change sets are file ops with an optional `base` hash (`kernel/internal/changeset/service.go:26-35`). Paths outside
    `apps/`, `modules/` and `connectors/` map to the site (`roots.file`, `service.go:221-250`), so `rangka.lock`
    already maps to `<site>/rangka.lock`.
  - `check` validates a sandbox copy (`changeset/actions.go:383`); `blockDestructive` (`:464`) keeps destructive DDL
    out of every change set; `Apply` (`:825`) re-assesses risk, writes, and calls `Reload` (`:942`), rolling the files
    back if it fails; `Revert` (`:1143`) restores the previous files.
  - The overlay validator (`meta/validate_ext.go:898`) and `uninstalledModels` (`meta/validate_compose.go:67`) report
    every way a company overlay can stop fitting a model.
  - `PlanSteps` (`store/ddl.go:348`) keeps a removed column or table and its data unless `allowDestructive` is set.
  - `bundle.extractFrom` (`kernel/internal/bundle/bundle.go:102-157`) already extracts into a temp dir, verifies,
    renames atomically and refuses symlinks.
  - Backups already archive `<site>/rangka.lock` (`backup/backup_test.go:423-465`).
- **A gap.** An operator's `rangka migrate --allow-destructive` today soft-deletes, and 30 days later drops, the tables
  of a module the site no longer installs (`store/ddl.go:440-461`). Uninstalling must never lose data by that path.
- **Packages carry no code.** Hooks are Go functions registered by name (`engine/engine.go:61`); a unit file only
  names them (`schema/0.5/module.json` `hooks`, validator `unknown_hook` at `meta/validate.go:449,458`). Print
  templates are Go `html/template`, which is data.

## Decision

The 1 Nov decisions stand: modules and apps are versioned, signed packages (§1); installations reference them through
`rangka.lock` and never copy them (§3, §4); `install`, `upgrade` and `rollback` show a plan and apply it as one change
set with owner approval (§5, §6); company changes live in overlays and are re-validated, never overwritten (§6);
official packages ship inside the binary for offline and desktop use (§2); Rangka Cloud runs the same commands per
tenant (§11). This contract makes each one concrete, and adds uninstall and purge (§7) and adoption of forked projects
(§10). No new change-set machinery is added: a package operation is a change set that edits `rangka.lock` and
`config.rk`.

### 1. Package format

A `.rkpkg` file is a gzip'd POSIX tar whose entries come in a fixed order:

```
rkpkg/manifest.json      first entry, at most 256 KiB
rkpkg/signatures.json    second entry
unit/module.rk | unit/app.rk
unit/models/… flows/… dashboards/… roles/… imports/… print/… processes/… screens/… portal/… defaults/… skills/… patches/… tests/…
unit/README.md, unit/CHANGELOG.md
```

The manifest and signatures come first, so the kernel checks the signature before it unpacks one byte of the unit.

**Manifest** (`schema/0.5/rkpkg-manifest.json`):

| Field | Meaning |
| --- | --- |
| `format` | `1` |
| `name`, `kind` (`module` or `app`), `version` | must equal the unit file's own `name` and `version`, and its file name |
| `rangka` | the kernel range, copied from the unit's `rangka:` key |
| `schema` | e.g. `"0.5"` |
| `requires` | a module's `requires`, or an app's `modules`: name → range. The resolver builds the closure without unpacking. |
| `hooks` | every hook name the unit references |
| `models` | the unit's model names, so uninstall and purge know its tables |
| `data_steps` | the declared data steps (§6.4), each with the version that introduced it |
| `files` | `[{path, sha256, size}]`, sorted by path |
| `tree` | `sha256:` over the sorted `path\0sha256\n` lines: the content checksum |
| `built` | `{repo, tag, commit, at}` |
| `changelog` | `{id, en}` |

- **Two checksums.** `tree` identifies the content, and it is what the lock pins. The archive's own `sha256` is only
  for download integrity and lives in the index. Re-signing for a key rotation changes the archive but not `tree`, so
  existing locks stay valid.
- **Signing.** ed25519 over `"rangka-rkpkg-v1\x00" || manifest.json bytes`. `signatures.json` is
  `[{key_id, sig}]` (signature in base64). A package is accepted when at least one signature verifies under a key that
  is trusted and not revoked. The domain prefix keeps a package signature from being reused as an index signature
  (§2 signs with `rangka-index-v1\x00`). Several signatures let rotations overlap.
- **Trusted keys** are compiled into the binary (`kernel/internal/pkg/keys.go`: `Trusted []Key{ID, Pub}` and
  `Revoked []string`). No environment variable changes them; tests replace them through a hook that only works under
  `go test`. A site may add keys for a private catalogue in `system.rk`:
  `packages: {keys: [{id, pub}], index: <url>}`. `system.rk` is layer 2, so this is high risk and owner-approved.
- **Key custody (owner decision, 2 Dec 2026).** Key A lives in a GitHub Actions environment of `rangka-os/rangka-apps`
  with a required reviewer, and signs every tag. Key B is generated now and kept offline; its public half is embedded
  from the first release that ships this contract, so a compromise of A is answered by a kernel release with no gap in
  trust.
- **Rotation.**
  1. Kernel release N trusts A and B.
  2. rangka-apps CI signs with A (and with B once B is brought online).
  3. A is never removed for being old: cached packages signed only by A must keep loading.
  4. On compromise: release N+1 lists A in `Revoked`, and rangka-apps re-signs every supported version with B. The
     index carries per-version `signatures`, so `rangka packages verify --refresh-signatures` re-signs cached packages
     in place without a new download (`tree` is unchanged).
  5. Later: a signed revocation list in the index, so a revocation needs no kernel release.

### 2. Index and sources

- **Index.** A rolling GitHub Release named `index` in `rangka-os/rangka-apps` holds `index.json` and `index.sig`
  (ed25519 over `"rangka-index-v1\x00" || index.json bytes`, the same key set as packages):

  ```json
  {"serial": 412, "generated_at": "2026-12-02T03:00:00Z",
   "units": {"crm": {"kind": "app", "versions": [
     {"version": "0.2.0", "url": "https://github.com/rangka-os/rangka-apps/releases/download/crm-v0.2.0/crm-0.2.0.rkpkg",
      "sha256": "…", "size": 41233, "tree": "sha256:…", "rangka": "^0.5", "requires": {"contacts": "^1.3"},
      "yanked": false, "signatures": [{"key_id": "rk-2026-1", "sig": "…"}]}]}}}
  ```

  Each version's archive is an asset of a release tagged `<name>-v<version>`.
- **Where the index comes from.** `RANGKA_PACKAGE_INDEX`, else `system.rk packages.index`, else the official URL above.
  - Downloads are https only, with a 30 s timeout and the size caps of §8 enforced while reading.
  - The kernel keeps the highest `serial` it has accepted in `.rangka/packages/index/<sha12(url)>/serial` and refuses a lower one
    as `package_tampered`, so an old index cannot be replayed to freeze updates. Serial state is kept per index URL. For the
    official index the floor is the highest of that file, the cached index and the bundled index, so a fresh install
    cannot be pushed below the binary's own index, and the kernel uses whichever of the cached and bundled index has
    the higher serial. A private catalogue (`packages.index`) has its own serials and never meets the bundled floor. A
    cached index that fails verification is logged and skipped (the bundled one is used for the official URL).
  - A version entry whose range the kernel cannot read is skipped with a log line, not the whole index, so a newer
    range form never freezes older kernels. Ranges inside a package's own manifest stay strict.
  - A pre-release kernel (`0.5.0-alpha.1`) is judged as its release (`0.5.0`) against a package's `rangka` range, and
    a development build (`dev`) satisfies every range. Build metadata (`+b1`) is ignored when matching.
  - An index that cannot be reached answers 502 `package_fetch_unavailable`. A plan then falls back to the cache and
    the bundle; a version found in neither is `package_missing`.
  - Trust is in the signatures, not the host: moving to `rangka-registry` later is a URL change.
  - The index is refreshed on demand only (Console "Muat ulang indeks", `rangka packages fetch`, Cloud's release job).
    There is no background refresh.
- **Bundled packages.** `kernel/scripts/bundle-assets.sh` copies the release's pinned official `.rkpkg` files and
  their `index.json` into `internal/bundle/files/packages/`; `bundle.Packages()` lists them.
  - Lookup order: cache, then bundled, then the network. `--offline` skips the network.
  - Version ranges are strict: an exact version, `=x.y.z`, `^x.y[.z]` or `>=x.y[.z]`. Anything else is refused, and a
    pre-release never satisfies a range unless pinned exactly.
  - Bundled packages are verified exactly like downloaded ones. Desktop and air-gapped installs work, and there is one
    trust path.
- **Yanked versions.** A fresh install or an upgrade refuses a yanked version (422 `package_yanked`). A lock that
  already pins one keeps working, with the warning `package_yanked` in validation and on `/system/status`.

### 3. `rangka.lock`

YAML at `<site>/rangka.lock` (change-set path `rangka.lock`), written whole by the kernel with a `replace` op that
carries `base`, and checked against `schema/0.5/lock.json`. It is already in backups (0005 §2), it maps to the site
root with no change to `roots.file`, and `base` makes two concurrent upgrades fail with `stale_base`.

```yaml
# rangka.lock — written by rangka; do not edit
lock: 1
index: {url: https://github.com/rangka-os/rangka-apps/releases/download/index/index.json, serial: 412}
units:
  contacts: {kind: module, version: 1.3.0, tree: "sha256:…", manifest: "sha256:…", source: bundled, key: rk-2026-1}
  crm:      {kind: app,    version: 0.2.0, tree: "sha256:…", manifest: "sha256:…", source: index,   key: rk-2026-1}
detached:
  pipeline: {kind: module, version: 1.1.0, tree: "sha256:…", manifest: "sha256:…", detached_at: "2026-12-02T03:00:00Z", models: [activity, deal, lead]}
```

- `source` is `bundled`, `index` or `local`. A `local` entry also has `signed: false` (§8 dev mode).
- `tree` pins the unit's files and `manifest` pins the exact manifest bytes (sha256). The tree alone does not cover
  `requires`, `hooks`, `models` or `data_steps`, so both are pinned: a re-signed archive keeps both, and a different
  signed manifest for the same tree is refused (`package_mismatch` on put, `package_tampered` at load).
- **The lock and `config.rk` have separate jobs.** The lock says which package versions are available to this site;
  `config.apps` and `config.modules` (0032) still say what is installed. The ranges of 0032 and 0036 stay as they are,
  and `assessConfig` (`changeset/risk.go:210`) keeps judging the difference in the installed set.
- **Directory units stay supported.** Units in `RANGKA_APPS` and `RANGKA_MODULES` keep loading as `source: directory`.
  A name that is both in the lock and on disk is the validator error `package_shadowed`: no silent forks.
- The lock is written in a fixed key order with units sorted by name, so the same state always gives the same bytes.

### 4. Package cache

The cache is `RANGKA_PACKAGES`, by default `<parent of the site>/.rangka/packages`:

```
archives/<name>-<version>-<sha12>.rkpkg              0444
units/<name>/<version>-<tree12>/{rkpkg/…, unit/…}    directories 0555, files 0444, marker .ok
index/<sha12(url)>/{current.json, serial}   per index URL; current.json holds body, signature and URL, replaced in one rename
```

- **Extraction** follows `bundle.extractFrom`: a temp directory beside the target, verify, make read-only, atomic
  rename, a lock file against a concurrent extract. Every file is created with `O_EXCL|O_NOFOLLOW`.
- **Every registry load re-verifies** each locked unit: every file is `Lstat`ed (a regular file of the manifest's
  size) and `tree` is hashed again. That is about 4 MB for the whole official set, a few milliseconds, inside 0040's
  start budget. A mismatch is `package_tampered` and the kernel refuses to start or reload.
- **The sandbox never copies the cache.** A change set's sandbox points at the same read-only directory.
- **Garbage collection.** `rangka packages gc` deletes only what no current lock entry, no detached entry and no
  previous lock of the last 20 applied package change sets refers to.
- **Restore.** A backup carries the lock, not the packages. If locked units are missing from the cache, restore still restores and verifies the data, prints metadata errors as warnings with the missing `name@version` list, and the next `rangka migrate` validates strictly. `rangka restore` reports any locked unit missing from the
  cache and the bundle; `rangka packages fetch` brings it back, verified against the lock's `tree`.
- **Rangka Cloud** keeps one shared read-only store per region for all tenants (EFS, or baked into the image).
  Packages are content-addressed and immutable, so sharing is safe; each tenant's site holds only its lock.

Rollback is then a matter of restoring the lock file: package data is never copied.

### 5. Commands as change sets

Every package operation is one change set with `source: "package"`: a `replace` of `rangka.lock`, plus a `config.rk`
patch when the selection changes. Its risk is always high, so only the owner approves it.

- **Risk** (`changeset/risk.go`): `Layer("rangka.lock")` is 5, and `AssessWith` raises
  `high, "changes installed packages"` for any op on `rangka.lock`.
- **Package files are read-only.** `roots.file` refuses `apps/<u>/…` and `modules/<u>/…` when `<u>` is a package unit:
  422 `package_read_only`, "Berkas paket hanya-baca; ubah model lewat custom/<model>.rk".
  - The guard uses the units the **live** lock pins, at propose and at apply, so a change set can never drop or detach
    a package unit and write a directory copy of it in the same step (no fork swap; tested).
  - The validation sandbox narrows it only for a unit the change set removes from the lock *and* whose files it only
    deletes (adopt, §10). Revert writes back the exact previous bytes under `stale_base`, so restoring a directory copy
    an adopt removed is allowed.
  - Dropping a unit from the lock is `bad_lock` unless it is detached, or a directory copy of it comes back in the same
    change set (the revert of an adopt).

| Command | `rangka.lock` | `config.rk` |
| --- | --- | --- |
| `rangka install crm` | adds the whole closure to `units` | adds `crm` to `config.apps` (`config.modules` for a module) |
| `rangka upgrade [crm]` | bumps every version that still fits the config ranges | none; with `--to 2.x`, also moves the range (0032 §8) |
| `rangka uninstall crm` | moves the units no other installed unit needs to `detached` | removes `crm` |
| reinstall (`install` of a detached unit) | moves it from `detached` back to `units`; a changed version goes through the upgrade checks (§6) | adds it back |
| `rangka rollback` | `Revert` of the last applied package change set: the previous lock and config. The CLI prints that change set's Console link; reverting needs a person, so the owner presses Kembalikan | |
| `rangka purge crm --confirm crm` | drops the `detached` entry (§7) | |

- **Apply re-checks**, before it writes: every locked tree is in the cache and verifies (`package_missing`,
  `package_tampered`); every manifest `hooks` entry is a hook this kernel registers in `engine.Hooks`
  (`hook_unavailable`); every `rangka` range covers this kernel (`kernel_too_old`). Then it runs the existing write and
  `Reload`.
- **Revert validates the restored state.** An overlay added after the upgrade may not fit the old version; the revert
  is then refused with `422 revert_conflicts` and the conflict list (the same items as §6.1).
- **An install is undone by uninstalling it.** Reverting an install change set would drop the unit from the lock
  without detaching it, so it is refused (`422 revert_conflicts` with the `bad_lock` item); the owner uninstalls
  instead, which keeps the tables.
- **Revert keeps data.** It restores the previous lock and config, and reverses only the upgrade's rename steps (in
  reverse order, through the recorded reverse statements). Columns the upgrade added stay, with their data;
  `copy_field` steps are not undone and stay recorded, so a later upgrade does not copy again. Revert never drops a
  table or a column.
- **A failed apply puts the data steps back.** If the reload after writing a lock change fails, the kernel reverses
  that change's data steps before restoring the old files and reloading, so the old models find their columns.
- **One service.** CLI, REST and Console all go through `packages.Planner`, which builds the ops and calls
  `changeset.Service.ProposeFrom`, `Validate` and `Preview`.
- **REST** (`/api/v1`):

  | Method | Path | Body / answer |
  | --- | --- | --- |
  | GET | `/packages` | `{installed, detached, updates, index: {url, serial, refreshed_at, offline, request_only}}` |
  | POST | `/packages/plan` | `{install?: [names], upgrade?: [names], uninstall?: [names], to?}` → 201, the previewed change set |
  | POST | `/packages/refresh` | fetch and verify the index → `{serial, refreshed_at}` |
  | POST | `/packages/purge` | `{name, confirm}` → 201, the previewed purge change set |
  | GET | `/packages/detached/{model}` | the owner's read-only, paged rows of a detached model (`?format=csv` exports) |

  Rollback uses the existing `POST /changesets/{id}/revert`. An empty `upgrade: []` means every unit.
- **Who.** Reading and planning need `meta.changesets.propose`, the catalogue's rule (0036 §3); `/packages/detached`
  and purge are owner only. The assistant reads only, through MCP `rangka_packages`; planning by the assistant is
  403 `ai_forbidden`.
- **No approval from the CLI (owner decision, 2 Dec 2026).** The CLI stops at `previewed`, prints the plan and the
  Console link to the change set, and exits. There is no `--yes`. The CLI applies only one thing: an owner-approved
  purge, for an operator (`rangka purge --changeset <id>`, §11). The owner approves in the Console; on desktop and
  dev, a `--dev-open` kernel already acts as the owner there. "High risk needs the owner" holds everywhere.

### 6. The upgrade plan

`Preview` gains `packages`:

```go
type PackagesDiff struct {
	Units     []UnitChange     `json:"units"`      // name, kind, from, to, change, source, key, changelog
	Steps     []store.Step     `json:"steps"`      // DDL with risk and destructive flag (PlanSteps, allowDestructive=false)
	DataSteps []meta.DataStep  `json:"data_steps"` // declared in manifests between from and to, not yet applied
	Conflicts []meta.Item      `json:"conflicts"`  // blocking: site-file errors that appear only after the change
	Changed   []meta.Item      `json:"changed"`    // warnings: overlay_field_changed
	Dormant   []meta.Item      `json:"dormant"`    // detached_model: overlays kept for detached models
	Rows      map[string]int64 `json:"rows"`       // per detached or purged model
	Risks     []string         `json:"risks"`
}
```

`change` is `install`, `upgrade`, `uninstall`, `reattach` or `purge`.

#### 6.1 Overlays are re-validated

`check` already validates the sandbox, which now loads the new lock.

- **Conflicts** are the sandbox's errors on site files (`custom/`, `models/`, `flows/`, `dashboards/`, `layouts/`,
  `processes/`, `config.rk`) whose `(file, where, code)` is not in the live report. Each keeps its validator code
  (`unknown_field`, `not_select`, `bad_option`, `duplicate_field`, `unknown_model`, `uses_uninstalled_model`) and gains
  `unit` and `from→to`. Example: `custom/deal.rk labels/amount: field "amount" no longer exists in pipeline 2.0.0.
  Remove or change this line in the overlay, then plan the upgrade again.`
- Any conflict makes the change set `invalid`, so it cannot be approved. There is one source of truth: the validator.

#### 6.2 `overlay_field_changed`

A warning, not a block: an overlay names a field whose definition changed between the two versions (`type`,
`options`, `to`, `required`) and the overlay still validates. It is computed by diffing the old and new model's
fields for each field an overlay names. The owner sees it in the plan and may approve.

#### 6.3 Destructive DDL

`blockDestructive` still refuses narrowing retypes (`destructive_migration`). A removed field keeps its column and data,
and the preview says so (`store/ddl.go:430`).

#### 6.4 Data steps

A package may declare only these, each with an `id` and the `since` version that introduced it:

- `{id, since, rename_field: {model, from, to}}` and `{id, since, rename_model: {from, to}}`: reversible renames,
  planned as `alter … rename` steps at medium risk;
- `{id, since, copy_field: {model, from, to}}`: an `update` inside the migration transaction, used with a new field
  instead of a retype.

Applied steps are recorded in `rk_package_steps (unit, step_id, applied_at, reverse_sql)`, so each runs once. There is
no raw SQL; anything else needs an operator.

### 7. Uninstall and purge

- **Uninstall detaches.** The unit moves to `lock.detached` and is still loaded from the cache, marked detached: never
  installed, but the validators know its models.
  - Its models leave `/meta`, REST, MCP and flows: the existing `Registry.Model()` gate (`meta/registry.go:55`) hides
    them.
  - The owner can read their rows, read-only, through `GET /api/v1/packages/detached/{model}` (paged, CSV export),
    using the cached model definition.
- **Company changes are kept.** In `uninstalledModels`, an overlay, a layout entry or a `numbering` key that names a
  detached model becomes the warning `detached_model`: it lies dormant and applies again on reinstall. Company models
  that link to a detached model, company flows on one and site dashboards over one stay errors
  (`uses_uninstalled_model`), and block the uninstall with the list of files to change first. Company work is never
  deleted, and nothing runs against a missing table.
- **The catalogue does not uninstall packages.** Katalog "Lepas" on a package unit is refused with 422 and points to
  Paket; only the planner's uninstall detaches. As a backstop, migrate also keeps the tables of any locked unit that is
  not installed, and a rollback refuses to drop a kept table or a column of one; if the registry cannot load, the
  rollback keeps the tables of every locked unit, and an unreadable lock refuses it.
- **Tables are protected.** The tables of the lock's detached models are never soft-deleted or dropped by migrate,
  even with `--allow-destructive`. This closes the gap at `store/ddl.go:440-461`.
- **Reinstall reattaches.** The tables still exist, so migrate only adds new columns. Rows, numbering counters and the
  company-field (`x_`) columns come back unchanged. Defaults (0076 §2) are not seeded again into tables with rows.
- **Purge is separate, explicit, and backed up.**
  1. The owner proposes "Hapus data <unit>" (`POST /packages/purge {name, confirm: name}`, or
     `rangka purge <unit> --confirm <unit>`). The change set drops the `detached` entry and deletes the dormant
     overlays. High risk; an owner approves it in the Console.
  1a. **Only an operator applies it.** Purge drops tables for every organisation on the installation, so it is not
     applied from the Console or REST: those answer 409 `purge_needs_operator` in every mode. The operator runs
     `rangka purge --changeset <id>` on the host (shell access is installation control); on Rangka Cloud the
     operations team runs it.
  2. Apply refuses unless the unit is detached and no installed model links to one of its models.
  3. Apply runs `backup.Write` of the whole installation into `BackupDir` (`RANGKA_BACKUP_DIR`, else
     `<site>/backups`) and reads the archive back. If the backup fails, nothing is dropped.
  4. In one transaction, outside any organisation scope, it drops `r_<model>` and its `_del_*` twins for each of the
     unit's models, deletes the `rk_attachments`, `rk_approvals` and `rk_portal_links` rows of those models, and writes
     an audit row naming the backup; then it writes the files. Attachment files on disk stay; the pre-purge backup
     holds them.
  5. The change set is marked `reversible: false`. `Revert` answers 409 `purge_irreversible`, naming the backup.

### 8. Security

- **Archive reader** (`kernel/internal/pkg/archive.go`):
  - only `TypeReg` and `TypeDir` entries; symlink, hardlink, device, FIFO and sparse entries are `package_bad_entry`;
  - every path satisfies `path.Clean(p) == p` and is not absolute, and contains no `..`, `\`, `:` or NUL;
  - each path element matches `^[a-z0-9_.-]+$`; depth at most 6; no two paths that differ only in letter case;
  - top-level folders are only those of §1; extensions are only `.rk .html .md .json .xml .txt`. Everything else is
    refused, `.js .go .wasm .sh .py .svg` and any `scripts/` folder included;
  - caps: archive at most 8 MiB, at most 32 MiB unpacked (counted after decompression, which stops gzip bombs), each
    file at most 2 MiB, at most 2000 entries.
- **Order of checks.** The signature first; then each file's hash, streamed, against the manifest. A file missing from
  the manifest, or a manifest file missing from the archive, is `package_tampered`. The manifest's `name`, `kind` and
  `version` must equal the unit file, the index entry and the request (`package_mismatch`), so a signed package cannot
  be swapped in under another name.
- Extraction writes only into kernel-created directories, with `O_EXCL|O_NOFOLLOW`; files are made read-only before
  the rename.
- **Dev mode.** `rangka install --allow-unsigned <dir | file.rkpkg>` is CLI only; the lock records
  `source: local, signed: false`. `rangka serve` refuses such a lock unless it starts with `--allow-unsigned-packages`
  and the deploy target is `dev` or `desktop`; `/system/status` then shows a warning. Request-only and Cloud never
  allow it.
- **Hooks are names.** Install checks the manifest's `hooks` against `engine.Hooks` (`hook_unavailable`). If scripts
  ever land, they need manifest `format: 2` and a contract of their own.

### 9. Console: "Paket" (Lapis 5, next to Katalog)

- **Tables.**
  - Terpasang: name, kind, version, source (bundled, index, local), signing key, check status, installed by.
  - Pembaruan: current and new version, the changelog, and a "major" tag when the upgrade needs a range change.
  - Dilepas: rows kept per model, detached since, and a link to the read-only rows.
  - One line on the index: last refresh, serial, and whether the kernel is offline or request-only.
- **Actions:** Pasang, Perbarui (one unit or all), Lepas, Pasang lagi, Hapus data, Kembalikan. Each opens the change-set
  page. Hapus data is owner only: the owner types the unit name, and the screen says plainly that a backup is taken
  first. In request-only mode Muat ulang indeks and Hapus data are disabled, with the reason shown.
- **Change-set page: panel "Rencana paket".** The unit diff; DDL steps with risk tags; data steps; conflicts grouped by
  file, with a link to the overlay source and "Buka di Ubah"; changed-field warnings; dormant overlays; rows kept.
- **Katalog** gains a source column and the "Versi baru tersedia" badge (0036 §9).

### 10. Adopting forked projects and Cloud tenants

`rangka install --adopt` (owner decision, 2 Dec 2026) moves existing copies into the lock.

- For each directory unit, the kernel computes its `tree` and looks it up in the index and the bundle.
- **A copy whose `tree` equals an official version** moves into the lock with that version, and its directory is
  removed, both in one change set: a `replace` of `rangka.lock` and a `delete` op for each file of the copy
  (`package_read_only` guards the units the live lock already pins, so a directory unit's files may still be
  deleted). The `config.rk` selection does not change.
- **An edited copy** stays a `directory` unit. The command prints, per file, the difference from the nearest official
  version (the same name, the highest version whose `tree` shares the most file hashes), so the owner can move the
  edits into `custom/` overlays first and adopt again.
- The adopt change set is high risk like any package change set; the CLI stops at `previewed` (§5).
- Only `.rk` files can be change-set ops, so the copy's other files (README, print templates, `data_steps.rk`) stay,
  inert, until the operator runs `rangka install --adopt --clean` after the change set is applied. It removes only
  files byte-equal to the package's own files, inside the unit folder, and keeps everything else. A later rollback of
  the adopt does not restore what `--clean` removed; the files remain in the package cache's `unit/` folder.
- Online, the nearest-version search scores cached and bundled versions first and fetches at most the 5 newest others.
- The copy already ran as a directory unit, so adopt records the package's data steps up to the adopted version as
  applied; later upgrades run only the steps above it. A rename source column that still holds data is left for the
  operator to merge.
- Rangka Cloud switches a tenant to the shared store once its adopt change set validates clean and is applied.

### 11. Pooling and request-only mode

- **Pooling (0040 §5).** Package code takes no session-level state: transaction-scoped locks only, `set_config(…,
  true)` only. A purge's drops, a data step's SQL and its `rk_package_steps` row run in the migration transaction. No
  goroutine outlives a request: fetch, verify and extract run inside the request or command that asked for them.
- **What runs where:**

| Action | `rangka serve` | `--request-only` / serverless | Rangka Cloud, per tenant |
| --- | --- | --- | --- |
| list; plan (propose, validate, preview) | yes | yes, from the cache or the bundle only, never the network (409 `package_not_cached`) | yes, through the tenant kernel's REST |
| refresh the index; fetch | yes | 409 `package_fetch_unavailable` | Cloud's release job runs `rangka packages fetch --all` into the shared store |
| apply install, upgrade, uninstall, reinstall, rollback | yes | yes, like any change set (tables and columns only); other instances see it through 0040 §6 `rk_meta_version` | yes, approved in the web app or the Console |
| purge | approve in Console; apply by operator CLI only (Console/REST apply: 409 `purge_needs_operator`) | 409 `purge_needs_operator` | Cloud runs `rangka purge --changeset <id>` as a one-off |
| unsigned dev packages | CLI only, with the flag, on deploy target dev or desktop | never | never |

- Until `rk_meta_version` (0040 §6) is built, another request-only instance sees an applied package change only after
  its next cold start. This contract does not build it.

### Error codes

| Code | Status | When |
| --- | --- | --- |
| `package_unsigned` | 422 | no signature, or no signature by a trusted key, and the package is not an allowed dev package |
| `package_bad_signature` | 422 | a signature by a trusted key does not verify |
| `package_revoked_key` | 422 | the only valid signatures are by revoked keys |
| `package_tampered` | 422; start or reload refused | a file's hash or size differs from the manifest, a file is missing or extra, a cached tree no longer hashes to the lock's `tree`, or the index's `serial` is lower than the last one accepted |
| `package_mismatch` | 422 | manifest `name`, `kind` or `version` differs from the unit file, the index entry or the request |
| `package_bad_entry` | 422 | an archive entry breaks §8 (type, path, extension, folder, case collision, size cap) |
| `package_shadowed` | validator error | a unit is both in the lock and in `RANGKA_APPS` or `RANGKA_MODULES` |
| `package_read_only` | 422 | an op writes into a package unit's files |
| `package_missing` | 409 on apply; validator error | a locked or planned version is not in the cache, the bundle or a reachable index |
| `package_not_cached` | 409 | request-only: the plan needs a version that is not in the cache or the bundle |
| `package_fetch_unavailable` | 409; 502 | request-only: refresh or fetch asked for (409); the index or an archive cannot be reached (502) |
| `package_yanked` | 422 on install or upgrade; warning on an existing lock | the version is yanked in the index |
| `hook_unavailable` | validator error; 409 on apply | a manifest hook is not registered in this kernel |
| `kernel_too_old` | validator error; 409 on apply | the package's `rangka` range does not cover this kernel |
| `purge_needs_operator` | 409 | purge apply asked for from the Console or REST (any mode); only `rangka purge --changeset` applies it |
| `purge_refused` | 422 | purge plan refused: the unit is not detached, or a layout or a non-`.rk` overlay still references its models (`references` lists them for the owner to clear) |
| `uses_uninstalled_model` | 409 | purge apply refused because an installed model links to one of the unit's models (`links` lists them) |
| `backup_failed` | 500 | the pre-purge backup could not be written or read back; nothing was dropped |
| `revert_conflicts` | 422 | the restored state of a revert breaks an overlay or other site file (conflict list) |
| `bad_lock` | 422 | a lock op that cannot be applied, e.g. it removes an installed unit without detaching it |
| `purge_irreversible` | 409 | revert of an applied purge; the message names the backup |
| `detached_model` | validator warning | an overlay, layout entry or `numbering` key names a detached model |
| `overlay_field_changed` | plan warning | an overlay names a field whose definition changed and still validates |

## Consequences

- Upgrading is a reviewed change set: the owner sees the unit diff, the DDL, the data steps and every overlay conflict
  before anything is written, and rollback restores two small files.
- Company work is never overwritten or deleted: overlays conflict loudly, go dormant on uninstall, and come back on
  reinstall; rows stay until an explicit, backed-up purge.
- An operator's `--allow-destructive` no longer reaches detached tables.
- Projects stop being forks once adopted. Directory units keep working, so app authors and forks that cannot adopt yet
  are not broken.
- One more trust root to guard: the signing keys (§1 custody). A compromise costs a kernel release.
- Request-only instances do not see a package change until `rk_meta_version` lands (§11).

## Tests

- **Fixtures.** `kernel/testdata/packages/src/pipeline-1.0.0`, `-1.1.0`, `-2.0.0` and `contacts-1.0.0`, built and
  signed at test time with a test key, and `kernel/testdata/packages/site` (`config.rk`, `custom/deal.rk`,
  `custom/lead.rk`). 1.1.0 turns `deal.value` into a select and adds `deal.probability`; 2.0.0 removes `deal.amount`,
  makes `deal.stage` data and renames `deal.source` to `origin` (`rename_field`).
- **Upgrade with an overlay on a changed field** (`internal/server/packages_upgrade_test.go`):
  1. `custom/deal.rk` has `labels: {amount: …}` and `options: {stage: [...]}`. Upgrading pipeline to 2.0.0 (which
     removes `amount` and retypes `stage` from select to data) gives `invalid`, with conflicts
     `custom/deal.rk labels/amount unknown_field` and `options/stage not_select`. The lock on disk and the `/meta`
     version do not change, and apply answers 409 `not_approved`.
  2. A label overlay on `value`, which 1.1.0 changes from `data` to `select` (no column change), gives
     `overlay_field_changed` as a warning. (`stage` cannot serve here: it must be a select before 2.0.0 for step 1's
     `not_select` to be new.) Approved and applied, the overlay label and an `x_` field's value survive.
     (A `data` to `currency` retype is destructive, so a package changes the type with a new field plus `copy_field`.)
  3. Revert restores the 1.0.0 lock; the added column stays, and the registry reports 1.0.0.
- **Uninstall, then reinstall, keeps the records** (`internal/server/packages_reattach_test.go`): install pipeline,
  create `LEAD-0001` with an `x_` field value, uninstall and apply. `r_lead` still exists with the same row count,
  `GET /api/v1/r/lead` answers 404, `custom/lead.rk` is still on disk, and validation shows `detached_model`.
  `store.MigrateWith(AllowDestructive: true)` renames nothing to `_del_`. Reinstall and apply:
  `GET /api/v1/r/lead/LEAD-0001` returns the record with its `x_` value, and the next lead is `LEAD-0002`.
- **Security** (`internal/pkg/*_test.go`): a tampered file, a tampered manifest, an unknown key, a revoked key, an
  extra file, a symlink entry, a hardlink entry, a `../` path, an absolute path, names that collide by case, every
  size cap, a gzip bomb, a refused extension, a name or version mismatch, an unsigned package with and without the
  flag.
- **Others:** the lock's golden write and read; `package_shadowed`; request-only `package_not_cached` and refused
  fetch; purge refused when the backup fails; purge drops only the detached tables; adopt of a clean and an edited
  copy; the Console "Paket" screen in demo mode (`web/console/test_console.py`).

## Later

- A signed revocation list in the index, so revoking a key needs no kernel release.
- `rk_meta_version` (0040 §6), so request-only instances reload after a package change.
- `rangka add-module` for app authors (1 Nov decision 3), and the package page in the end-user web app (0036 §6).
- Sandboxed scripts in packages, behind manifest `format: 2` and their own contract.
- Moving the index from GitHub Releases to `rangka-registry`: a URL change.
- Out of this repository, tracked as follow-ups of #392: the rangka-apps release workflow (build and sign per tag,
  the `index` release), the rangka-cloud shared store and its `fetch --all` job, and `npm create` writing
  `rangka.lock` instead of copying units.
