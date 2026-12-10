# 0137 App tests (`rangka test`)

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 `test.json`, both
validators, the `rangka test` command and its runner) · Affects: rangka-apps (modules, apps and sites may ship
`tests/<name>.rk`; nothing breaks without them; CI can run `rangka test` beside `tests/day_one.py`) · Builds on: 0001
(modules and apps), 0004 (package units), 0026 (append-only ledgers), 0052 (the sandbox org: nothing is sent outside),
0056 (member records), 0066 (notices), 0107 (workflows) · Issue: rangka-os/rangka-os#396 (epic #339)

## Context

- **Apps are validated, not tested.** Both validators check that a flow names real models and fields; neither says that
  submitting a sales invoice writes the journal lines it should. The posting flows of the accounting module are a table
  of a few hundred lines of CEL; a wrong sign or account passes validation and is caught, if at all, by a person
  reading the books.
- **rangka-apps tests through a script of its own.** `tests/day_one.py` (6,000 lines plus a module per area) starts a
  throwaway Postgres with `kernel/scripts/pgtemp.sh`, runs `rangka migrate`, `seed` and `serve --dev-open`, then drives
  the REST API in Python and recomputes the books by hand. It works, but a module author has to learn the script, its
  helpers and its site fixtures to add one check, a test lives far from the flow it tests, and a failure is one line in
  a long report per site, not a result CI can show per case.
- **What the tests do is always the same shape**: some master data, a few documents created, submitted, cancelled or
  acted on, then a look at a record, a ledger (rows of one model summed per account) and the notices people got.

## Decision

### 1. A test file (kind `test`, schema 0.5 `test.json`)

A module, an app or the site ships `tests/<name>.rk`:

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/test.json
name: posting_faktur
label: {id: Jurnal faktur penjualan}
needs: [invoicing]                  # optional: units that must be installed on the site, else the file is skipped
today: '2026-03-16'                 # optional: the kernel's clock for the whole file (default: the real date)
fixtures: [../../../examples/fixtures/demo-jasa]   # optional: fixture directories or files, relative to this file
records:                            # optional: more records, the shape of a fixture file
  customer:
    - {name: CUST-T1, customer_name: PT Uji Coba, payment_days: 30}
  item:
    - {name: BRG-T1, item_name: Jasa uji, kind: service, rate: 100000}
members:                            # optional: people besides the owner
  - {email: kasir@uji.test, role: cashier, outlets: [OUT-01]}
cases:
  - name: faktur menulis piutang, pendapatan dan PPN
    steps:
      - create: sales_invoice
        as: inv
        submit: true
        set:
          customer: CUST-T1
          posting_date: $today
          items: [{item: BRG-T1, qty: 1, rate: 100000}]
      - check: inv
        fields: {docstatus: 1, grand_total: 111000}
      - ledger: gl_entry
        match: {voucher: $inv}
        by: account
        sum: amount
        equals: {'11300': 111000, '41100': -100000, '21200': -11000}
      - ledger: gl_entry               # without by: the lines add up to 0
        match: {voucher: $inv}
        sum: amount
        equals: 0
  - name: batal menulis jurnal balik
    steps:
      - cancel: inv
      - count: gl_entry
        match: {voucher: $inv, entry: reverse}
        equals: 3
```

- **Where it lives:** `modules/<m>/tests/`, `apps/<a>/tests/` and the site's `tests/`. A unit's tests run when the unit
  is installed on the site and every name in `needs` is installed; otherwise each case is reported as skipped with the
  reason. A site's tests always run. No manifest lists tests. The kernel never loads tests at serve time: they are not
  metadata of the running system and a change set does not write them.
- **`name`** is the file stem. **`label`** is shown in the report when present.
- **`today`** fixes the kernel's clock (`today()`, defaults, posting dates, numbering periods) at 10:00 WIB (03:00 UTC)
  of that date, the same calendar date in every Indonesian time zone. Without it the real clock runs, so a test that
  asserts dates should set it (rangka-apps already "date-proofs" its day-one checks by hand).
- **`fixtures`** are fixture directories or single fixture files (the format `rangka seed --fixtures` reads), relative to
  the test file. **`records`** has the same shape inline. Both are written by the seed (a system actor, no flows, no
  permission checks), fixtures first; a record whose name already exists is kept as it is.
- **`members`** are people added to the test organisation with a role, optional `outlets` (row scope, 0010) and an
  optional `record` (the member record, 0056). The owner, `owner@rangka.test`, always exists.

### 2. Cases and steps

`cases` run in the order written, on one database per file: a case sees what the cases before it left, and names
bound with `as:` stay bound for the rest of the file. A failing step fails its case and skips the rest of that case;
the next case still runs. Each step has exactly one verb:

| Verb | Other keys | What it does |
| --- | --- | --- |
| `create: <model>` | `set`, `as`, `submit`, `force`, `user`, `error` | creates a record (and submits it with `submit: true`) |
| `update: <ref>` | `set`, `user`, `error` | changes a draft (or a non-submittable record) |
| `submit: <ref>` | `force`, `user`, `error` | submits a draft |
| `cancel: <ref>` | `user`, `error` | cancels a submitted document |
| `amend: <ref>` | `as`, `user`, `error` | makes the amended draft of a cancelled document |
| `delete: <ref>` | `user`, `error` | deletes a draft (it goes to the restore bin, 0104) |
| `action: <name>` | `on`, `args`, `user`, `error` | runs a model action on the record `on` names |
| `transition: <name>` | `on`, `set`, `user`, `error` | runs a workflow transition (0107) on the record `on` names, `set` its values |
| `assign: <ref>` | `to`, `due`, `note`, `user`, `error` | assigns the record to the member `to` names (0113), with a due date and a note |
| `run_jobs: true` | | runs every queued job that is due (queued actions, flow waits, notice jobs) |
| `check: <ref>` | `fields` | compares fields of the record, read fresh |
| `count: <model>` | `match`, `where`, `equals` | counts records |
| `ledger: <model>` | `sum`, `by`, `match`, `where`, `equals` | sums one number field, optionally per value of another |

`action` and `transition` need `on`, `assign` needs `to`, `check` needs `fields`, `count` needs `equals`, `ledger` needs `sum` and `equals`. On a `create`,
`submit: true` is the option; anywhere else `submit` is the verb and names a record.
| `notice: <kind>` | `record`, `to`, `text`, `equals` | looks at the notices people received |

- **A reference** (`<ref>`, `on`, `record`) is a name bound by an earlier `as:` (`inv`), or `<model>/<name>`
  (`customer/CUST-T1`) for a record from the fixtures.
- **Values** in `set`, `args`, `fields` and `match` are literal YAML values. A string `$inv` is the name of the record
  bound to `inv`; `$inv.grand_total` is that field of the record, read fresh when the step runs; `$today` is the
  file's date (or the real date in the organisation's time zone). `$$` starts a literal `$`.
- **`user`** runs the step as a member (by e-mail) or as `owner` (the default). Steps run as that person, with their
  roles, outlets and member record: permissions, field rules, row scope and workflows apply exactly as in the app.
- **`error`** turns a write step into an expectation that it fails: `true` for any error, or text that the error
  message, an issue's code, rule or message, or the status code contains, or that is exactly the field the error names
  (`error: credit_limit`, `error: append_only`, `error: alasan_tolak`). A step with `error` that succeeds fails the
  case; `error: false` is the same as no `error`.
- **`force: true`** confirms warnings (the `needs_force` answer of the REST API).
- **`check` `fields`** compare the listed fields only. Numbers compare by value (`111000` equals `111000.0`), a date
  compares with `YYYY-MM-DD`, `null` matches an empty value, a list must have the same length with each item compared
  the same way, and a map (a child row) compares its listed keys only.
- **`match`** keeps the records whose listed fields equal the values (compared as `fields` are); **`where`** is a list
  filter (CEL, the dialect of `GET /records?filter=`). Both may be given.
- **`ledger`** sums `sum` (a `currency`, `int`, `float` or `percent` field) over the matching records. With `by`,
  `equals` maps each value of the `by` field to its sum: every group listed must have that sum and every group not listed
  must sum to 0 (lines that cancel out need not be listed). Without `by`, `equals` is one number.
- **`notice`** names a notice kind (`approval.requested`, `app.<app>.<name>`, `kernel.…`, 0066) and matches the notices
  of that kind sent in the test organisation, counted once per notice event however many people got it. `record` keeps
  those about that record, `to` those a given member (e-mail or `owner`) received, `text` those whose title or text
  contains it. Without `equals`, at least one must match; `equals: 0` asserts none was sent.
- **Assertions read as the system** (no permission or row scope), so they see the whole truth whoever ran the steps.

### 3. `rangka test`

```text
rangka test --apps <dir> [--site <dir>] [--modules <dir>] [--connectors <dir>] [--org <id>]
            [--db <url>] [--junit <file>] [--run <text>] [--timeout 10m] [-v] [unit ...]
```

- Validates the metadata (as `migrate` does: errors stop the run), collects the test files of the installed units and
  the site (only those of the named units, or `site`, when units are given) and runs them. `--run` keeps the files
  whose path, and the cases whose name, contain the text; the cases before a kept case still run first (a case sees
  what the earlier ones left) and are reported only when they fail.
- **The database:** with `--db` (or `$RANGKA_TEST_DATABASE_URL`) the runner uses that Postgres server: the URL's role
  needs `CREATEDB`, and the runner only ever creates and drops databases named `rangka_test_<random>`, never touching
  the database the URL names. It never reads `$DATABASE_URL`, so a production URL in a `.env` cannot be picked up by
  accident. Without either, it starts a throwaway cluster of its own (initdb in a temporary directory, the binaries of
  `$PGBIN`, else the newest install found the way `scripts/pgtemp.sh` finds one) and removes it at the end, also on
  Ctrl-C.
- **One migration per run:** the runner migrates and seeds a template database once (the organisation, the owner, the
  modules' default records, 0076), then creates each file's database from it (`create database … template …`), so a
  file costs a copy, not a migration. Each file's database is dropped when the file is done.
- **The organisation** is `--org`, else the site directory's name (as `rangka seed`). It is a sandbox organisation
  (0052): connector actions are simulated and answer from their fixtures, nothing is sent outside, and plan limits do
  not count it.
- **Output:** one line per case (`ok`, `FAIL` with the failing step and why, `skip` with the reason), then
  `N ok · M skipped · K failed`. Exit 1 when a case failed or no test file was found (a CI job that finds nothing must
  not pass), 0 otherwise. `-v` adds the kernel's log lines.
- **`--junit <file>`** writes JUnit XML for CI: one `<testsuite>` per file (named by its path, `modules/accounting/tests/
  posting_faktur.rk`), one `<testcase>` per case with its time, `<failure>` for a failed case and `<skipped>` for a
  skipped one; a file whose fixtures could not be seeded reports every case as an `<error>`.

### 4. Validator codes

Both validators check every test file (schema `test`, then):

| Code | When |
| --- | --- |
| `name_mismatch` | `name` differs from the file name |
| `test_step_verb` | a step has no verb, or more than one |
| `test_step_key` | a step has a key its verb does not take (`set` on a `submit`), or lacks one it needs |
| `test_duplicate_case` | two cases of a file have the same name |
| `test_unknown_unit` | `needs` names neither a module nor an app |
| `test_fixtures_missing` | a `fixtures` path does not exist (or is absolute) |
| `test_unknown_ref` | a reference or `$name` is not bound by an earlier `as:` |
| `test_unknown_user` | `user` or a notice's `to` is neither `owner` nor a member of the file |
| `test_not_submittable` | `submit`, `cancel`, `amend` or `submit: true` on a model that is not submittable |
| `test_sum_field` | a ledger's `sum` is not a currency, int, float or percent field |
| `test_equals` | `equals` of a count or notice is not a whole number of at least 0; of a ledger with `by` not a map, without `by` not a number |
| `unknown_model` | `create`, `count`, `ledger`, `records` or a `<model>/<name>` reference names no model |
| `unknown_field` | a key of `set`, `fields` or `match`, or `sum`/`by`, is not a field of the model |
| `unknown_action` | `action` is not an action of the referenced record's model |
| `workflow_step_unknown` | `transition` is not a transition of the referenced record's model (the flows' code) |
| `cel_syntax` | a `where` with unbalanced parentheses (and the methods check every CEL string gets) |
| `no_value_field` | a key of `fields` or `match`, or `by`, is a `password` or `heading` field (0111): it has no value to compare |

A field check accepts the kernel's own columns where they apply: `name`, `docstatus` and `status` (submittable models),
`created_at`, `modified_at` and `created_by`.

## Decisions made while writing this contract

1. **Declarative YAML, not a scripting language.** App authors already write flows in `.rk`; a test reads like a flow:
   one verb per step, `as:` binds a name. Anything a test cannot express (recomputing a month of books from the
   documents) stays in rangka-apps' Python oracles, which keep working.
2. **Literal values with `$` references, not CEL in `set`.** Fixtures and documents are mostly literal data; CEL would
   make every string a quoted expression (`"'CUST-T1'"`). `$inv`, `$inv.field` and `$today` cover the one thing
   literals cannot (the name a record got when it was created).
3. **Steps call the engine in-process, not the REST API.** The runner builds the same kernel `rangka serve` builds
   (`server.New`) and calls its engine as the member would, so permissions, rules, flows, workflows, notices and hooks
   are the app's own, without an HTTP port, sessions or CSRF in the way. The REST layer has its own tests.
4. **One database per file, cases in order inside it.** A file is a story (create, submit, pay, cancel); cases are its
   chapters, reported one by one. A database per case would make every case repeat the story's beginning. Files are
   isolated from each other, and a template database makes that cheap.
5. **The test organisation is a sandbox org.** It reuses 0052 instead of a new "test mode": connector calls are
   simulated by the code that already simulates them, plan limits skip it (rangka-apps' day-one script had to switch the
   site to an unlimited plan to add scratch outlets), and the org cannot reach a real service by mistake.
6. **Ledger groups not listed must sum to 0.** Listing every account a document touches is the point of the
   assertion, but a reversal can leave an account whose lines cancel out; requiring it to be listed as `0` would make
   tests noisy without catching anything more.
7. **Notices count events, not rows.** A notice to a role goes to every member with it; a test asserts that the kernel
   told someone, and `to` narrows it to one person when that matters.
8. **`$RANGKA_TEST_DATABASE_URL`, never `$DATABASE_URL`.** The runner creates and drops databases; reading the
   production setting by default would be one typo away from running tests on a production server.
9. **No test file means failure.** A CI step that runs `rangka test` against a site whose units ship no tests (or a
   wrong `--apps`) should not pass silently.
10. **Tests are not loaded by the running kernel.** They live in the units' folders, so they ship in packages (a
    package is the unit's folder), but `server.New` and change sets ignore them; `rangka test` reads them through the
    same validated registry.
11. **Limits:** 200 cases per file, 200 steps per case, 50 members per file, 1,000 jobs per `run_jobs` step, 10
    minutes per file (`--timeout`).
12. **Workflow transitions are a verb of their own.** The issue names create, submit and action; a model with a
    workflow (0107) moves only through transitions, so `transition:` runs them as the member who presses them (role
    checks, required fields, approvals), and a transition into a submitted state renames a bound draft like a submit.

## Consequences

- rangka-apps can move checks out of `tests/day_one.py` into `modules/<m>/tests/` one at a time, next to the flows they
  test, and run them per site in CI with `rangka test --apps apps --site examples/sites/<site> --junit …`.
- A module author tests a posting flow with a dozen lines of YAML and no Python.
- The validators load one more folder per unit; sites and units without `tests/` validate as before.

## As built (10 Dec 2026)

- Runner: `kernel/internal/apptest` (database provisioning, steps, value comparison, JUnit); command:
  `kernel/cmd/rangka/apptest.go`. Parsing and validation: `kernel/internal/meta/tests.go` and `check_tests` in
  `tools/rangka_validate.py`.
- `server.Config.Registry` lets a caller hand `server.New` an already validated registry, so the runner validates the
  metadata once per run instead of once per file.
- The kernel's example is `kernel/testdata/app-tests`: a rangka-apps-style sales and bookkeeping module pair whose
  submit flow posts journal lines into an append-only `gl_entry` (the shape of rangka-apps' accounting module), with
  tests for posting, reversal on cancel, an amended document, a refused hand-written line, a submit rule, an action
  with arguments (`quotation.mark_outcome`), workflow transitions by role with a required field, a member's
  permissions and a notice; a module that is not installed is skipped.
- Checked against rangka-apps itself: a `modules/accounting/tests/posting_faktur_penjualan.rk` (the invoice of 10,000,000
  posting 11,100,000 receivable, -10,000,000 revenue and -1,100,000 output VAT, its reversal and the refused manual line)
  passes on `examples/sites/demo-jasa` with `--org pt_contoh_inspeksi`. One run of the whole catalogue migrates about
  a minute (the template); each file then takes well under a second.
- A record a step names by `as:` follows the record when a submit gives the draft its real name (`DRAFT-…` becomes
  `SINV-2026-00001`).
- Fixtures are seeded the way `rangka seed` seeds them: required fields are not enforced, unknown models are skipped;
  a fixture file that does not parse errors every case of its file.

## Beside waves 1-7 (integration)

- **Data patches (0134).** The template is seeded with the units' data patches left pending (`SeedOptions.
  PatchesPending`, not the baseline a fresh `rangka seed` records), each file's kernel boots without running them
  (`server.Config.HoldPatches`), and they run once the file's fixtures, records and members are in, through the same
  `store.MigrateWith` as `rangka migrate`. The fixtures stand for the data of the version before the patch, so a case
  checks what the patch made of it (a `check` or `count` after setup); a patch that fails on a file's data errors every
  case of that file with the patch's error, as the migration would fail on such a site. A site whose units ship no
  patch pays nothing (no second migration).
- **New `.rk` kinds (0116 messages, 0120 reports, 0125 translations, 0134 patches).** Both validators load `tests/`
  beside them, in the same order, so units carrying every kind validate the same in Go and Python. A test does not
  name a message, report or translation: a notice a message file shapes is asserted by its kind, title and text.
- **Notices and assignments (0066, 0113, 0116).** `assign: <ref>` (`to`, `due`, `note`) assigns as the step's person
  through the engine (`Engine.Assign`, the rules of Tugaskan), so the assignee's `kernel.assignment.assigned` notice
  is there for `notice:` with `record:` and `to:`. Notices of notification rules and of flow `notify` steps (0117) are
  rows of the same table and match the same way.
- **Access log (0123) and personal data (0128).** Steps and assertions call the engine, never the REST API or MCP, so
  no `access.*` entry is written even on a `sensitive: true` model: the log records a person's reads through the API,
  and assertions read as the system. The test organisation is a sandbox org and its database is dropped with the file,
  so personal data in fixtures never reaches a real organisation.
- **Field types (0111).** A `password` value can be `set` (it is hashed on write) but never compared: the kernel
  reads it back as `""`, so `fields`, `match` or `by` on a password (or a heading, which has no value) is the validator
  error `no_value_field` instead of a check that could only compare `""` or a hash.

## Tests

- **Validator:** every code above in `testdata/broken-app-tests` with its golden, a valid site in `testdata/app-tests`,
  both in `make compare-python` (identical output).
- **Go unit:** value comparison (numbers, dates, nulls, lists, child rows), `$` references, the ledger's group rule,
  JUnit output, the PGBIN search.
- **Go DB:** `rangka test` on `testdata/app-tests` passes every case (posting, reversal, amend, append-only refusal,
  submit rule, action, transitions by role, permissions, notices) and leaves the module that is not installed skipped;
  units and `--run` select files and cases (earlier cases still run); a copy with failing steps reports each failure
  with its step and reason, skips the rest of the case, runs the next case, exits 1 and writes the failures into the
  JUnit file; a fixture that does not parse errors every case of its file; `$today`, `$$` and a member's e-mail in any
  case work; the throwaway cluster starts and is removed; the command exits 0 with a JUnit file, 1 for a unit without
  tests and 1 on metadata errors, and never reads `$DATABASE_URL`.
- **Beside waves 1-7:** `TestBesideWaves` (a unit's patch fills a field in the file's records before the cases, the
  patch is recorded as applied and not as a baseline; an assign step and the assignee's notice; a password set; no
  `access.*` audit entry on a sensitive model); `no_value_field` and the `assign` step keys in
  `testdata/broken-app-tests`.
