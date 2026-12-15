# 0149 Scaffolding and a dev loop (`rangka new`, `rangka serve --watch`)

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel CLI: `rangka new`, `rangka
serve --watch`; Go packages `internal/scaffold` and `internal/server` watch) · Affects: nothing in rangka-apps or
rangka-connectors (no `.rk` semantics change, no schema change, no validator code) · Builds on: 0001 (modules and
apps), 0016 (site company module), 0089 (`rangka connector new`: name rules, never overwrite), 0120 (reports), the
change-set reload (`Server.Reload`, contract 0004 §6.4) · Issue: rangka-os/rangka-os#400 (epic #339)

## Context

- **Starting a module or a model means copying files by hand.** An author opens a module of rangka-apps, copies
  `module.rk` or a model, and deletes what does not fit. Mistakes travel with the copy (a `requires` the new module does
  not need, a `naming` series of another model, a field list with links to models it cannot see), and nothing tells
  the author which keys are optional.
- `rangka connector new` (contract 0089) already solved this for connectors: a scaffold that validates, every line
  commented, never overwriting. Modules, models, flows and reports have nothing like it.
- **The dev loop is restart-bound.** `rangka serve` loads metadata once. A change set reloads it live (`Server.Reload`:
  validate, migrate, swap the registry while units of work finish), but a file edited in an editor is seen only after
  restarting the kernel, which also drops sessions held in memory and the SSE streams of an open app.

## Decision

### 1. `rangka new`

```text
rangka new module <name> [--title <text>] [--category <group>] [--requires a,b@^1.2]
rangka new model  <name> [--module <m>] [--label <text>] [--submittable]
rangka new flow   <name> (--on <model>.<event> | --schedule '<cron>' [--model <m>]) [--module <m>] [--label <text>]
rangka new report <name> --model <m> [--type pivot|query] [--module <m>] [--label <text>]
```

Every form also takes `--apps`, `--site`, `--modules`, `--connectors`, `--schemas` and `--packages`, with the defaults
of `rangka validate` (`RANGKA_*`, `.env`). Exit codes as `connector new`: 0 written and clean, 1 the file exists
(nothing is written) or the written file has validator errors, 2 a usage error.

- **Where files go.**
  - `module`: `<modules>/<name>/module.rk` (`--modules`, else `modules` next to the apps directory, created when
    missing). The folder must not exist or be empty (`connkit.WriteScaffold`).
  - `model`, `flow`, `report` with `--module <m>`: that module's `models/`, `flows/` or `reports/`. `<m>` must be a
    module folder of the project: an app is refused (an app defines no models, contract 0001), and so is a unit read
    from the package cache (it is replaced as a whole on upgrade, contract 0004).
  - Without `--module`: the site's company module (contract 0016): `<site>/models/`, `<site>/flows/`,
    `<site>/reports/`. A company model's name must start with `x_`; a module's model must not.
  - The file must not exist (opened with `O_EXCL`): nothing is ever overwritten.
- **Names.** Schema 0.5 names (`[a-z][a-z0-9_]{0,62}`), no `__`, no trailing `_`, not a Windows device name; a module
  is not `site`. A module named like an existing unit and a model named like an existing model (any unit) are refused
  before anything is written (they would be `duplicate_unit` and `duplicate_model`).
- **What is written** (each file starts with its `yaml-language-server: $schema=` line and comments every key):
  - `module.rk`: `name`, `version: 0.1.0`, `title` and `summary` (`--title`, default the name in sentence case),
    `category` (`--category`, default `other`, one of the catalogue groups), `requires: {rangka: '>=0.5', …}`; each
    `--requires` module must be a module of the project and gets `^<its major.minor>` unless written `name@range`.
    The header tells how to add a model, flow and report and how a site installs the module.
  - model: `label`, `title_field: title`, five example fields of the common types (`title` data, `entry_date` date
    defaulting to `today()`, `status` select with two options, `amount` currency, `notes` text), list and form views;
    `naming`, a link field, `rules` and `permissions` as commented examples. `--submittable` adds
    `is_submittable: true`.
  - flow: `--on <model>.<event>` for `created`, `updated`, `changed`, `submitted`, `cancelled`, `deleted` and `date`
    (`transitioned` needs a workflow the scaffold cannot know). The model must be in the project; `submitted` and
    `cancelled` need a document model. Steps: `find` the record, then `notify: owner` in the app with the record's
    title field (`deleted`: the notice only, from `event`); `date` adds `field:` (the model's first date field) and
    `offset_days: 0`; `changed` a commented `fields:`. `--schedule` takes a five-field cron; with `--model` a
    `find_all` (at most 100, documents without the cancelled ones) and a notice when it found any, else a notice alone.
  - report over `--model`: `pivot` (default) groups by the first date field per month (columns: the first select or
    link field), else by the first select or link field, else the title field; values `count` and `sum:` of the first
    stored number field. `query` selects `name`, the title field, the first date field and the first number field,
    with a `from_date` parameter when there is a date; documents leave cancelled rows out. Computed fields are never
    picked (they have no column).
- **Check.** After writing, the project is validated as `rangka validate` would, and the issues of the new file(s)
  are printed with `checked: <n> error(s), <n> warning(s) in the new file(s)`; errors exit 1 (the file stays, for the
  author to fix). A module that is not installed on the site gets a note that only part of the checks ran and how to
  install it (config.rk `modules:` and the plan's `modules:`, or an app's `modules:`). A next step is printed.

### 2. `rangka serve --watch`

- **Dev mode only.** `--watch` is accepted with deploy target `dev` (the default) and refused with any other target
  (`desktop`, `docker`, `helm`, `cloud`, `partner`), with `--request-only`, and with `RANGKA_ENV=production`
  (`server.WatchAllowed`, checked when the flags are read and again by `Server.Watch`). On those installations
  metadata changes through change sets, with approval, backup and audit.
- **What is watched.** The directories serve reads: apps, modules (as resolved: `--modules`, else next to apps), the
  site and connectors. Files ending `.rk`, `.js` (scripts, contract 0108), `.html` (print templates) and `.lock`
  (`rangka.lock`). Dot folders (`.git`, `.rangka`), `node_modules`, the uploads directory and the site's `data/` and
  `backups/` are passed over. A scan stops counting at 50,000 files.
- **How.** The directories are scanned every 500 ms (size and modification time per file). On a change the watcher
  waits until a scan 300 ms later sees nothing new (debounce: an editor's save, a `git checkout` or a scaffold writing
  several files reloads once), logs what changed and calls `Server.Reload`, the reload a change set uses: validate,
  migrate, sync orgs, seed module defaults, swap the registry once running units of work are out, then the scheduler,
  polls, subscriptions and declared webhooks follow the new registry.
- **Bad metadata keeps the last good one.** `Server.Reload` validates before it migrates or swaps; metadata with
  errors is refused and the kernel keeps serving the registry it had. The watcher logs
  `watch: reload refused, still serving the last good metadata: metadata has N error(s): <file:line:col code path
  message per error>`, and the next change tries again. A migration the reload refuses (a destructive step needs
  `rangka migrate --allow-destructive`) is reported the same way.

## Decisions made while writing this contract

1. **Polling, not inotify/FSEvents.** The kernel has no file-notification dependency and runs on Linux, macOS and
   Windows; a scan of a site's metadata (a few thousand small files) every 500 ms costs little, sees edits on network
   and container-mounted folders where notification APIs do not, and needs no per-platform code.
2. **Reuse `Server.Reload`, not a lighter path.** The reload a change set runs is the one that is tested against
   concurrent requests (the registry gate) and that migrates. A watch that swapped the registry without migrating
   would serve models whose tables do not exist. The reload holds the server's reload lock, so a change set applied
   while the watcher reloads waits; when a change set writes files, the watcher sees them and reloads once more, which
   is idempotent.
3. **Deploy target `dev` only, not `desktop`.** Desktop is a business's own machine running its real books; there the
   Console's change sets are how metadata changes. `dev` is also the default target, so `npm run dev` and a plain
   `rangka serve --watch` work without another flag.
4. **`--watch` does not need `--dev-open`.** A developer may test sign-in, roles and two-factor while editing
   metadata; `--dev-open` stays a separate choice.
5. **Generators write into the site by default.** Contract 0016 made the site the place a company owns outright;
   `--module` is the explicit choice of writing into a module (an author building one). Writing into an app or a
   cached package is refused, as their folders are replaced on upgrade.
6. **A generated file's errors exit 1 but the file stays.** The scaffold itself validates cleanly in both validators
   (the test below); errors after writing come from the project (a flow on a model the module cannot see, a file
   edited meanwhile) and the author fixes them in the file, as `connector new` leaves its folder.
7. **No `en` labels.** Labels are Indonesian, as the catalogue writes them; `rangka translations missing` lists what
   has no English yet (contract 0125). The comments say so.
8. **The example fields are English names with Indonesian labels**, as rangka-apps models are; they avoid SQL words
   (`entry_date`, not `date`) so the generated query report needs no quoting.
9. **`rangka new` does not install a module.** Editing `config.rk` and `features.rk` is a site change (risk, plans);
   the command prints what to add instead.
10. **The project template's `npm run dev` adds `--watch`** (`rangka serve --dev-open --watch`), so a new project has
    the dev loop from its first run; `npm start` stays without it.

## Limits

- `--label` and `--title`: one line, at most 200 characters (quoted in the file).
- `--schedule`: five cron fields; the validator checks the cron itself.
- Watch: scan every 500 ms, debounce 300 ms, at most 50,000 files counted per scan.

## Consequences

- An author starts a module, a model, a flow or a report in one command and gets a file that validates, with the
  optional keys shown as comments.
- `rangka serve --watch` gives a dev loop without restarts; a broken save never takes the dev kernel down.
- No `.rk`, schema, validator or database change: every existing site behaves as before.

## Tests

- **Go unit** (`internal/scaffold`): names, labels and quoting, module `requires`, the fields a flow and a report pick
  (computed fields never summed, documents leave cancelled rows out), a pivot with nothing to group by refused,
  `WriteFile` never overwrites.
- **Go command** (`cmd/rangka/new_test.go`): every generator shape (a module requiring another, models in the module and
  in the site, flows on all seven events and on a schedule, pivot and query reports in the module and the site) checks
  `0 error(s), 0 warning(s)` as written; with the module installed the whole project validates with no issue, and
  `tools/rangka_validate.py` prints the same report byte for byte. Refusals: an existing file (exit 1, untouched), an
  existing unit, bad names, an app or a missing module as `--module`, a site model without `x_`, flags of another
  kind, flows without or with both triggers, `transitioned`, `submitted` on a non-document, bad cron, report without
  a model or with an unknown type, a two-line label, no site (exit 2). The check reports the new file's errors only.
- **Compare with Python:** `make compare-scaffold` (run by `make compare-python`) runs `bin/rangka new` for each shape
  into a copy of `testdata/modules-apps`, installs the module and requires both validators to print
  `0 error(s), 0 warning(s)` identically.
- **Watch:** `--watch` accepted on dev and refused on docker, desktop, cloud, `--request-only` and production;
  the watcher reloads once for a burst, ignores non-metadata files, uploads and dot folders, logs a refused reload with
  its errors and reloads on the next change (also a deletion). DB: `rangka serve --watch` serves a new company model
  (its table migrated, a record created), keeps the last good registry when the file breaks and prints the errors,
  and serves the fixed file with its new field.
