# 0134 Data patches in modules: ordered, run-once data changes that ship with a unit

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `patch.json`, both
validators, store and migrate, engine, change-set preview and risk, package archives, REST, MCP, Console, web app, docs
and the `rangka-flows` skill) · Affects: rangka-apps (modules and apps may ship `patches/`; nothing existing changes
meaning), rangka-cloud (none: its `rangka migrate` runs them) · Builds on: 0004 (packages and upgrades, §5 change sets,
§6.4 data steps, §8 archive folders, §11 pooling), 0005 §3 (safe migrations and the production pre-migrate backup),
0026 (manual runs never write ledger rows), 0031 (flows in one transaction, `for_each`), 0040 (request-only), 0076
(module defaults: per org, seeded orgs only), 0101 (record history), 0117 (flow steps) · Issue:
rangka-os/rangka-os#395 (part of #339)

## Context

- **An upgrade can change the schema, not the data.** A new version that splits a field (`nama` into `nama_depan` and
  `nama_belakang`) or adds a link the old records should carry has three tools today:
  - a field's `compute` or literal default, backfilled once into the rows of a column the migration adds
    (`store.FieldBackfill`, `engine/backfill.go`);
  - the package data steps of 0004 §6.4 (`rename_field`, `rename_model`, `copy_field`): installation-wide SQL moves,
    no logic, recorded in `rk_package_steps`;
  - an operator with SQL.
  None of them can read one record and write another, find the customer a free-text field names, or fill a link
  from a lookup. Those upgrades ship without their data, or with a note for an operator.
- **The pieces exist.** Flow steps (`find`, `find_all`, `create`, `update`, `delete`, `set`, `for_each`, `if`,
  `return`) read and write records through the engine with every rule applied (0031, 0117). `store.MigrateWith` runs
  schema steps, backfills and data steps in one transaction behind the production pre-migrate backup (0005 §3), and
  every way metadata changes goes through it: `rangka serve` at start, `rangka migrate`, and the reload after an applied
  change set, package installs and upgrades included (0004 §5).
- **Sandboxed scripts (0108) are not built.** That contract is proposed, its runtime spike missed its targets, and
  0004 §8 refuses scripts in packages until a contract of their own.

## Decision

### 1. `patches/` in a unit

A module or an app may ship `<unit>/patches/<name>.rk` (schema `patch.json`):

```yaml
# modules/contacts/patches/pisah_nama.rk
name: pisah_nama
since: 1.3.0
label: {id: Pisahkan nama depan dan belakang, en: Split first and last names}
steps:
  - {find_all: contact, where: "nama_depan == '' && nama != ''", as: rows}
  - for_each: rows
    as: c
    do:
      - {update: c, set: {nama_depan: "c.nama.split(' ')[0]", nama_belakang: "c.nama.substring(c.nama.indexOf(' ') + 1)"}}
```

| Key | Meaning |
| --- | --- |
| `name` | the file name (`name_mismatch` otherwise); the patch's id within its unit |
| `since` | `x.y.z`, the unit version that ships it; at most the unit's own `version` (`patch_since`) |
| `label`, `description` | what the owner reads in the plan and on Paket |
| `steps` | 1 to 50 flow steps (`flow.json` `$defs/step`), with the limits of §3 |

- A patch is data, not code: flow steps over CEL, the same text a reviewer already reads in flows. Scripts wait for
  0108 and a contract that lets packages carry them (0004 §8).
- The site company module has no `patches/`: it has no version to order them by, and company data changes are flows,
  imports and people. A `patches/` folder in the site is not read.
- Package archives allow the `patches/` folder (0004 §1 and §8 gain it); its files are covered by the manifest's
  `files` and `tree` like every other file. Nothing is added to the manifest.

### 2. When a patch runs, and for whom

- **Inside the migration.** `store.MigrateWith` runs the pending patches in its own transaction, after the additive
  schema steps, the field backfill, the tree paths and the data-step copies, and before the destructive steps. Every
  path that migrates therefore runs them: `rangka serve` at start, `rangka migrate`, `rangka seed`, and the reload after
  an applied change set (a directory unit's new patch file, a package install, upgrade or reattach).
- **Per org, once.** For every org that has been seeded (it has a member, as 0076 §2), each patch of each installed,
  attached unit that `rk_data_patches` does not list for that org. An org without members waits; its `rangka seed`
  records the patches that exist then as applied without running them (`baseline`), because its fixtures and defaults
  are written by the current version.
- **In order.** Orgs by id; in an org, units after the units they require (`requires`, an app's `modules`), ties by
  name; in a unit, by `since`, then `name`.
- **Recorded.** `rk_data_patches (org_id, unit, patch, since, hash, baseline, created, updated, deleted, applied_at)`,
  primary key `(org_id, unit, patch)`, written in the same transaction as the patch's writes. The patch is identified by
  name: a file edited after it ran does not run again (`hash` says which text ran). Row-level security like the model
  tables; it is org data, so backups carry it (an org archive its own rows) and a restore brings back what ran.
- **As the system, in the org.** The transaction sets `rangka.org` to the org (`set_config(…, true)`, so pooled
  connections keep no state, 0004 §11) and runs the steps as the system actor through the engine: validation, computes,
  naming, hooks, guards, link rules and Sampah apply; each write gets a record history version attributed to
  `patch:<unit>/<name>` and the audit gets `patch.applied` per org and patch. Writes start no record flows, as a flow's
  writes do not (0031).
- **Failure rolls back.** A step that fails (a refused write, a CEL error, a lock wait) fails the migration: the
  transaction rolls back with every schema step and every patch of every org, nothing is recorded, and the error names
  the org, the unit, the patch and the step. `rangka migrate` and `rangka serve` exit with it; a change set's apply
  restores its files and reloads (0004 §5), so the old version keeps running on the old data.
- **The production backup comes first.** With `RANGKA_ENV=production` the pre-migrate backup (0005 §3) is written
  before anything runs when there is any schema step or any pending patch; a backup that fails stops the migration.
  `rangka migrate --rollback` does not undo patches (data has no reverse); the pre-migrate backup does.
- **Request-only (0040).** A kernel that does not migrate answers 503 `not_migrated` while any seeded org has a pending
  patch, as it does for pending schema steps, until `rangka migrate` runs.
- `rangka migrate --dry-run` lists the pending patches (`-- data patch <unit>/<name> (since <v>): <n> org(s)`).

### 3. Patches never get round money and stock

- A patch writes only its own unit's models (an app: also its modules' models). A `create` of another model is the
  validator error `patch_model`; an `update` or `delete` of a record of another unit's model fails the patch (422
  `patch_model`). Reading any installed model is allowed.
- A patch runs like a manual flow (0026): it may not create `append_only` rows, so a ledger or stock move is never
  written by a patch; submitted and cancelled documents stay immutable; `append_only` models refuse updates and
  deletes. Money and stock change only through documents a person submits.
- Steps that leave the transaction or the kernel are refused (`patch_step`): `notify`, `call`, `emit`, `wait`,
  `approve`, `run_flow` (the flow it runs is not checked as a patch) and `transition` (a workflow move may submit or
  cancel a document).

### 4. Idempotent

The record is what makes a patch run once. A patch should also be idempotent, so a restore of an archive older than its
record, or an author's rerun, changes nothing twice: its `find`/`find_all` select only the records it has not fixed yet
(`where: "nama_depan == ''"`). The dry run (§5) checks it: it runs each patch a second time on its own result, and a
second run that writes anything is the plan warning `patch_not_idempotent`.

### 5. Dry run in the change-set preview

`Preview` gains `patches`, for any change set after which the org has pending patches:

```go
type PatchRun struct { // store.PatchRun, also MigrateResult.Patches
	Org, Unit, Name, Since    string
	Label                     meta.Label
	File                      string   // modules/<m>/patches/<name>.rk
	Created, Updated, Deleted int      // the rehearsal's writes in this org
	Steps                     []string // the rehearsal's step lines (at most 50)
	Ran                       bool     // false: listed, not run (a dry run, or a rehearsal that could not run)
	Idempotent                bool     // a second run wrote nothing
	Error                     string   // the rehearsal failed: the step and why
}
```

- The kernel rehearses the apply: in one transaction that is always rolled back, it runs the change set's migration
  (its schema steps, backfills and data steps) and then the change set's org's pending patches, twice. Nothing it
  does is kept. `lock_timeout` 5 s and `statement_timeout` 60 s bound it; a rehearsal that cannot run (a lock held)
  says so in the notes and lists the patches without numbers.
- **A patch that fails the rehearsal makes the change set `invalid`** (validation error `patch_failed` on the patch
  file): it would fail at apply. A non-idempotent one is a warning (`patch_not_idempotent`).
- The change set's risk is high when it adds or edits a file under `<unit>/patches/` ("changes the records of every
  organisation once"); a package change set is high already (0004 §5).
- Console "Perbaikan data" panel on the change-set page; the web app's Ubah lists them in the dry run
  (`RA.patchLine`). The CLI's package plan prints them under "Perbaikan data".
- An installation-wide change set (no org) rehearses every seeded org.

### 6. REST, MCP, Console

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/api/v1/patches` | `{patches: [{unit, name, since, label, file, applied_at, baseline, created, updated, deleted}]}`: the installed units' patches in run order, with the caller's org's record (`applied_at` null when pending) |

- Who: `meta.changesets.propose`, the catalogue's and Paket's rule (0036 §3, 0004 §5); the assistant may read.
- MCP `rangka_patches` (read only) returns the same list.
- Console Paket shows "Perbaikan data": each patch, its unit and version, and when it ran here with its counts, or
  "Menunggu migrasi".

### Validator codes (Go and the Python reference, same report)

| Code | Level | When |
| --- | --- | --- |
| `patch_step` | error | a step (at any depth) is `notify`, `call`, `emit`, `wait`, `approve`, `run_flow` or `transition` |
| `patch_model` | error | a `create:` names a model the unit does not own (an app: nor its modules) |
| `patch_since` | error | `since` is above the unit's `version` |
| `name_mismatch` | error | `name` is not the file name |
| `schema` | error | the shape (`patch.json`) |

The flow step checks apply as in flows (`unknown_model`, `unknown_field`, `cel_syntax`, …).

## Decisions made while building (owner unavailable)

1. **Flow steps only, no scripts.** The issue says "flow steps or scripts"; the script runtime (0108) does not exist
   and 0004 §8 keeps code out of packages. Flow steps already carry every record rule.
2. **Inside the migration transaction**, not after it: "failure rolls back" then covers the schema too, so a failed
   upgrade leaves the old version on the old data, and the production pre-migrate backup already guards the
   transaction. The cost is that one org's failing patch stops the migration for all orgs; that is the same for a
   failing data step, and the error names the org.
3. **Seeded orgs only, baseline at seed**, as 0076: a patch that creates records in an org before its fixtures load
   would take the fixtures' numbers; and an org seeded at the current version has nothing old to fix.
4. **Run once by name**, not by content hash: an author who changes a patch after release ships a new patch.
5. **Own models only**, as defaults (0076 §1): one unit's upgrade never rewrites another unit's records.
6. **Manual-run rules** (0026) rather than a new rule set: no ledger rows, no stock moves, no state changes.
7. **Idempotency is checked, not proven**: the rehearsal's second run. A warning, not a block, since the record already
   guarantees one run.
8. **Patch writes are ordinary record writes**: history, audit, outbound webhooks and events as any write by the
   system. A subscriber learns about the change like any other.
9. **`transition` is refused** although it runs only auto transitions: a workflow state can carry a docstatus move
   (0107), which posts stock and ledger rows.

## Beside waves 1-6 (integration)

- **Flow steps (0117).** A patch runs every 0117 step that stays inside the transaction: `find`, `find_all`, `create`,
  `update`, `delete` (to Sampah, as in a flow), `set`, `if`/`then`/`else`, `for_each`, `return` (ends the patch; the
  steps after it do not run) and `map` (0081). `run_flow` stays refused, as do `notify`, `call`, `emit`, `wait`,
  `approve` and `transition` (§3). `map` writes its mapping's `target`, so it gets the own-models rule at run time as
  `update` and `delete` do (422 `patch_model`); the validators check only `create` (a mapping's target is not a step
  key).
- **Overlay overrides (0126) and personal fields (0128).** A patch writes through the merged model, as every write does:
  an overlay's `required` refuses a patch that leaves the field empty (the migration rolls back), its `default` fills a
  record the patch creates, and `read_only` does not stop it (flows and hooks still write a read-only field). A field an
  overlay marks `personal` is erased by a data request whatever wrote it; the patch's history versions are erased with
  the record's.
- **Access log (0123).** Patch reads and writes are the system's inside the migration, never a person's read: a patch
  over a `sensitive` model writes no `access.*` entry. Its writes are in the audit as `patch.applied` and in the record
  history.
- **Error log (0131).** A migration a patch failed in (`rangka serve` at start, `rangka migrate`, the reload after a
  change set) enters a `flow` entry in that patch's organisation's error log, written outside the rolled-back
  transaction: kind and flow `patch:<unit>/<name>` (the name the record history uses), actor `system`, the error code
  of the refusal (`validation_failed`, `patch_model`, …) and the message `migration (<serve|migrate|changeset>) rolled
  back: data patch <unit>/<name> in <org>: <why>`. A dry run and a change-set rehearsal enter nothing (the rehearsal's
  failure is the change set's `patch_failed`).
- **Rename and merge (0124).** A patch reads the records as they are when it runs: after a rename or a merge it finds
  the surviving record by its new name, and its history versions are that record's. `rk_data_patches` names units and
  patches, never records or models, so neither `rename_model` nor a record rename rewrites it.
- **Language (0125).** The Console (Perbaikan data) stays Indonesian, as 0125 leaves the Console; the web app's patch
  lines are in Ubah's dry run, whose change-set texts are Indonesian like the rest of Ubah.

## Limits

- At most 50 top-level steps per patch (schema). A `for_each` over a large table runs in the one migration
  transaction; a patch for millions of rows needs an operator.
- The dry run covers the change set's own org; other orgs run at apply.
- Patches are not reversed by `rangka migrate --rollback` or a change-set revert; the pre-migrate backup is the way
  back.

## Consequences

- An upgrade that needs a data change ships it, reviewed as text, rehearsed in the plan, run once per org inside the
  migration, and recorded.
- One failing patch in one org blocks the deploy until the patch (or the data) is fixed; the backup and the rollback
  keep the business on the old version meanwhile.
- rangka-apps can retire operator notes from changelogs.

## Tests

- `internal/server/patches_test.go` (DB): a patch runs once and is recorded per org (audit, history attributed to
  the patch); a second migrate skips it even when its records changed back; a dry run lists it and request-only is not
  migrated while it is pending; a failing patch rolls back the migration (its column, an earlier patch's writes and an
  earlier org's, rk_migrations) and records nothing, then the fixed one goes through; order across units, `since` and
  name; an unseeded org is skipped and baselined at seed; a re-seed records nothing new; a patch refused on another
  unit's model (`patch_model`) and on an `append_only` model; the production backup is written when only patches are
  pending and not when nothing is.
- `internal/changeset/patches_test.go` (DB): preview lists the patch with the rehearsal's counts and steps and leaves
  nothing behind, apply runs and records it, a later preview does not list it; a runtime failure makes the change set
  invalid with `patch_failed` and leaves nothing; a non-idempotent patch warns; a new patch file is high risk.
- `internal/meta/patch_test.go` and the broken-patches golden report (Go = Python, `make compare-python`): every code
  above; unit and run order; `PatchOwns`.
- `internal/pkg/archive_test.go`: `unit/patches/*.rk` is accepted, a script in it is not.
- `internal/server/patches_api_test.go`: `GET /api/v1/patches` and MCP `rangka_patches` (same answer, assistant
  included), baseline and pending rows; a sales rep 403, anonymous 401. `TestMCP` lists the tool.
- `cmd/rangka/patches_test.go`: the dry-run lines and the plan's "Perbaikan data".
- web app node test (`dryRunLines`, `riskReasonText`), the Ubah Playwright scenarios, and the Console Playwright run
  (the change-set panel, its keyboard-opened steps, and Paket's card at 1440 and 390 px).
