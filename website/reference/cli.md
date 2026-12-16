# CLI

One binary, `rangka`. Install it with npm (`npm i -D @rangka-os/cli@next`, or `npx @rangka-os/cli@next`; only
pre-releases exist so far, under the `next` tag), download it from
[GitHub Releases](https://github.com/rangka-os/rangka-os/releases), run the `ghcr.io/rangka-os/rangka:<version>`
image, or build it from `rangka-os/kernel` (`make build`). Release binaries carry the web app, Console, design
system, canvas and theme/layout/print templates inside; a source build reads them from the workspace.

```text
rangka validate --apps <dir> [--site <dir>] [--modules <dir>] [--connectors <dir>] [--json] [app ...]
rangka migrate  --apps <dir> [--site <dir>] [--modules <dir>] [--connectors <dir>] --db <url> [--dry-run]
                [--allow-destructive] [--rollback n] [--files-dir <dir>]
rangka backup   --db <url> [--apps <dir>] [--modules <dir>] [--site <dir>] [--connectors <dir>] [--out <file> | --to s3 [--keep N] [--keep-days D] [--part-mb 16]] [--org <id>] [--files-dir <dir>]
rangka backup list [--org <id>] [--json]
rangka restore  <file> | --s3 <archive name> --db <url> [--into <dir>] [--files <dir> | --into-live-bucket]
rangka files migrate --to s3|local --db <url> [--files-dir <dir>] [--org <id>] [--verify] [--delete-source] [--adopt-bucket] [--quiet]
rangka seed     --apps <dir> [--site <dir>] --db <url> [--fixtures <dir>] [--org kopi-senja]
                [--email <owner>] [--password <p>] [--user-record USR-001]
rangka test     --apps <dir> [--site <dir>] [--modules <dir>] [--connectors <dir>] [--org <id>] [--db <server url>]
                [--junit <file>] [--run <text>] [--timeout 10m] [-v] [unit ...]
rangka serve    --apps <dir> [--site <dir>] --db <url> [--addr :8080] [--org <id>] [--web <dir>] [--templates <dir>]
                [--modules <dir>] [--connectors <dir>] [--files-dir <dir>]
                [--deploy-target dev|docker|helm|desktop|cloud|partner] [--dev-open [--today YYYY-MM-DD]] [--watch]
                [--ai-url <url>] [--ai-callback-url <url>]
rangka new module <name> [--title <text>] [--category <group>] [--requires a,b@^1.2]
rangka new model  <name> [--module <m>] [--label <text>] [--submittable]
rangka new flow   <name> (--on <model>.<event> | --schedule '<cron>' [--model <m>]) [--module <m>] [--label <text>]
rangka new report <name> --model <m> [--type pivot|query] [--module <m>] [--label <text>]
rangka user add <email> --org <org> --role <role> [--outlets a,b] [--name <full name>] [--record <USR-…>]
                [--reset-password] [--create-org] [--allow-linked] [--db <url>]
rangka user remove <email> --org <org> [--db <url>]
rangka user unlock <email> [--ip <address>] [--db <url>]
rangka user two-factor-reset <email> [--db <url>] [--apps <dir> [--site <dir>]]
rangka ip-allowlist show --org <org> [--db <url>]
rangka ip-allowlist clear --org <org> [--role <role>] [--db <url>]
rangka numbering set <org> <series> <next> [--period 2026|2026-11] [--apps <dir>] [--site <dir>] [--db <url>]
rangka plan show|set <plan>|clear [--by <who>] [--note "..."] [--json] [--apps <dir>] [--site <dir>] [--db <url>]
rangka scheduler pause --until <RFC3339> [--reason <text>] [--by <who>] [--db <url>]
rangka scheduler resume [--by <who>] [--db <url>]
rangka scheduler status [--json] [--db <url>]
rangka install <name ...> [--offline] | install --allow-unsigned <dir|file.rkpkg> [--deploy-target dev|desktop]
rangka install --adopt [--offline] | install --adopt --clean
rangka upgrade [name ...] [--to <range>] [--offline]
rangka uninstall <name ...>
rangka rollback
rangka purge <name> --confirm <name> | purge --changeset <id>
rangka packages list [--json] | verify [--refresh-signatures] | fetch [--all] [name@version ...] | gc [--all]
rangka package build <srcdir> [--out <dir>] | package sign <file.rkpkg> --key-file <file> --key-id <id>
rangka catalogue [--json] [--apps <dir>] [--site <dir>] [--modules <dir>] [--connectors <dir>]
rangka translations missing [--json] [--strict] [--apps <dir>] [--site <dir>] [--modules <dir>]
rangka connector import-openapi <file|https-url> [--name x_<slug>] [--tags a,b] [--ops id,"GET /path"]
                [--server <url>] [--max 25] [--list] [-o <connectors dir>]
rangka skills list|install|pack|check [--to <dir> | --harness claude|agents] [--out <file.zip>] [--apps <dir>] [dir ...]
rangka connector new <name> [--auth token|oauth2|basic|hmac|none] [--category <group>] [--vendor <text>] [-o <dir>]
rangka connector test <dir> [<dir> ...] [--fixture <file>] [--auth <field>=<value>] [--json] [-q]
rangka connector pack <dir> [-o <file.tar.gz>]
rangka connector pack --verify <file.tar.gz>
rangka keygen
rangka secrets rewrap (--new-key-file <file> | --new-vault-key <name>) [--db <url>]
rangka version
```

Every command that reads metadata also takes `--schemas <dir>` to validate against schema files on disk instead of
the ones built into the binary. `rangka help` prints a short usage.

| Command | Does |
| --- | --- |
| `validate` | Loads every `.rk`, checks syntax, schema and meaning, prints `file:line:col  level  code  path  message`, exits 1 on errors. Output is byte-identical to `tools/rangka_validate.py`. |
| `migrate` | Compiles models (with overlays) into Postgres DDL: a table per model, child tables, indexes on links, docstatus and unique fields. Idempotent and diff-based. `--dry-run` prints each statement with its risk and changes nothing. `--rollback n` undoes the last n migrations. Destructive steps need `--allow-destructive`. See [Migrations](#migrations). |
| `backup` | Writes one verified `tar.gz`: every table, `site/`, `apps/`, `modules/`, `connectors/` and the uploads directory, with checksums. It warns on stderr when a whole-database archive holds two-factor secrets unencrypted (a kernel without `RANGKA_MASTER_KEY`). See [Backup and restore](#backup-and-restore). |
| `restore` | Rebuilds an archive into an empty database and verifies it against the archive's checksums. |
| `files migrate` | Moves attachments between the uploads directory and the S3 bucket; resumable, checksums verified. See [Object storage (S3)](#object-storage-s3). |
| `seed` | Creates the organisation (`--org`, `$RANGKA_ORG`, else the site folder name), loads `fixtures/*.rk` (`--fixtures`, `$RANGKA_FIXTURES`, else `fixtures` next to the apps directory), and the owner account (`--email`/`--password`, `$RANGKA_OWNER_EMAIL`/`$RANGKA_OWNER_PASSWORD`; demo default `ceo@saga.co.id` / `rangka-demo`) linked to the user record `--user-record` (default `USR-001`). |
| `test` | Runs the app tests (`tests/<name>.rk`) of the installed modules and apps and of the site, each file on its own throwaway database, and prints one line per case; exits 1 when a case fails or no test file is found. See [App tests](#app-tests). |
| `serve` | REST, SSE, queue workers, scheduler, Rangka ID, change sets and MCP on one port; migrates first; serves `rangka-os/web` at `/` (`/app/`, `/console/`; `/` redirects to `/app/`). Refuses metadata with errors. `--dev-open` makes anonymous requests act as the org owner, for local demos only; it answers only on `localhost`, a loopback address or the `auth.issuer` host. A request with a session cookie is not anonymous: a signed-in person stays themselves in their org, a pending sign-in answers 401 `two_factor_required` with its step, an expired session 401 `unauthenticated`; only a cookie naming no session falls back to the owner. `--today YYYY-MM-DD` (with `--dev-open` only, refused otherwise) starts the business clock on that date at 10:00 WIB, ticking with the real one: `today()`, `now()`, `clock()`, date defaults, the scheduler and sessions read it (queued jobs, such as a flow's `wait:` re-check, a connector call a flow waits for or an organisation's run spread over `scheduler.stagger_s`, stay due on the real clock), so a test or demo can work through a month by restarting the kernel day by day (rangka-apps `tests/month_one.py`). `--watch` (deploy target `dev` only) reloads the metadata when a file changes, see [Dev loop](#dev-loop). `--ai-url` turns on the assistant relay to a rangka-ai sidecar. |
| `new` | Writes the starting `.rk` file of a module, a model, a flow or a report, every key commented, that validates with 0 errors and 0 warnings; never overwrites. See [Scaffolding](#scaffolding). |
| `user add` | Creates a Rangka ID account and sets its role in an organisation (one role per member), so people can sign in to `/app/`. The email is the first argument (or `--email`). The password comes from `$RANGKA_USER_PASSWORD` (or `--password`, which lands in shell history) and is needed only for a new account or with `--reset-password`; an existing account keeps its password otherwise. `--db` and `--org` default to `$DATABASE_URL` and `$RANGKA_ORG`. An unknown organisation is refused unless `--create-org` is given; `--record` links the member to a core user record; `--outlets a,b` sets the outlets the member works at (`--outlets ""` clears them). An existing account that is linked to upstream sign-in and has no membership in the organisation is refused unless `--allow-linked` is given: whoever holds that upstream identity would enter the organisation as this person. A password shorter than 12 characters is set with a warning on stderr (the app's own rule is `auth.password_min_length`); `--reset-password` also revokes the account's known browsers and removes its push devices in every organisation (audited as `push.unsubscribed` in each); its sessions and API tokens stay. A new role ends the member's sessions and API tokens in the organisation, as the member API does. Missing flags exit 2. |
| `user remove` | Ends a membership. Exits 1 with `<email> is not a member of <org>` when it is not one. |
| `user unlock` | Clears the sign-in lock of an account: its account key and every pair key ([contract 0099](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0099-password-policy-and-login-protection.md) §3). `--ip` also clears the lock of that client address (an IPv6 address by its /64). An unknown email is accepted: its counts are cleared like a real account's. No `--org`. Audited `auth.unlocked` with actor `cli`. |
| `user two-factor-reset` | Removes an account's two-factor sign-in (TOTP secret, recovery codes and passkeys, contract 0127), ends all its sessions, revokes its known browsers and prints a one-time enrolment code (72 hours) that you hand to the person: their next enrolment needs it ([contract 0100](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0100-two-factor-sign-in.md) §7): the person signs in again and, when their role must use it, enrols again. No `--org`. With `--apps` the person also gets the notice `kernel.auth.two_factor_reset` in the app. Audited `auth.two_factor_reset` with actor `cli`. Exits 1 for an unknown account. |
| `ip-allowlist show` / `clear` | An organisation's IP allowlist per role ([contract 0114](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0114-sessions-and-ip-allowlist.md) §5): `show` prints one role per line with its addresses and ranges; `clear` removes the whole list, or one role's with `--role`, so an owner whose office address changed can sign in again. `--db` and `--org` default to `$DATABASE_URL` and `$RANGKA_ORG`. A running kernel applies it within 5 seconds. Audited `auth.ip_allowlist_changed` with actor `cli`. Missing flags exit 2. |
| `plan show` / `plan set` / `plan clear` | The tenant's plan ([contract 0028](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0028-plan-limits.md)). `show` prints the plan, usage against its limits (`ok`, `near` from 80%, `full`, `over`) and what is read-only. `set <plan>` is an operator's upgrade or downgrade to a plan of `features.rk` (kept in `rk_plan_changes` with `--by` and `--note`); a downgrade deletes nothing, the newest outlets and people past a lower limit become read-only. `clear` goes back to `config.rk` `plan`. A running kernel picks the change up within 10 seconds. `user add` refuses a new person past the `users` limit. |
| `scheduler pause` / `resume` / `status` | Pauses the installation's scheduled jobs: cron flows (`schedule:`) and connector polls ([contract 0070](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0070-scheduler-pause.md)). `pause` needs `--until` (RFC 3339, in the future, at most 30 days ahead; a missing or bad value exits 2); pausing again moves `--until` and the reason. While paused, every slot that comes due is skipped and logged and is never caught up, also not by an instance that starts later; jobs already queued still run, and so does `POST /_rangka/tick`, which answers `"paused": true`. At `--until` the scheduler resumes by itself. `resume` ends a pause at once (no error when none is set). `status --json` prints `{"paused", "until", "reason", "since", "by"}` (`until` and `since` RFC 3339 or `null`; `since` is when the pause started, or when the last one ended). Each pause and resume is in the audit log (`scheduler.paused`, `scheduler.resumed`, by `--by` or `system`). A running kernel sees the change at its next tick (every 5 seconds under `rangka serve`). |
| `install` / `upgrade` / `uninstall` / `rollback` / `purge` | Package change sets. Each one stops at `previewed`, prints the plan and the Console link, and changes nothing until the owner approves there. See [Packages](#packages). |
| `packages` / `package` | The package cache (`list`, `verify`, `fetch`, `gc`), and `build` and `sign` for package authors. See [Packages](#packages). |
| `catalogue` | Every app, module and connector with its state for the site (`installed`, `available`, `not_in_plan`); for each app the installed modules it `shares` and the ones it `adds`; whether connectors run. Without `--site` nothing counts as installed. `--json` is what agents read ([contract 0035](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0035-raka-skills.md)). |
| `keygen` / `secrets rewrap` | `keygen` prints a new key-encryption key (base64 of 32 bytes) for `RANGKA_MASTER_KEY`, which the `db` secrets driver needs ([contract 0017](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0017-connector-secrets.md)). Keep it out of the database and out of backups. `secrets rewrap` re-wraps every org's data key under a new key without touching the values: the key in `--new-key-file`, or the Vault transit key named by `--new-vault-key` (the key stays in Vault; needs `VAULT_ADDR` and `VAULT_TOKEN`). The current key comes from `RANGKA_MASTER_KEY`, `RANGKA_MASTER_KEY_VAULT` or `RANGKA_MASTER_KEY_FILE`. Start the kernel with the new key afterwards (`RANGKA_MASTER_KEY_VAULT=<name>` for a transit key). |
| `connector import-openapi` | Drafts a company connector from an OpenAPI 3.0 or 3.1 document, JSON or YAML, a file or an `https://` URL ([contract 0078](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0078-connector-openapi-import.md)). See [Connector from OpenAPI](#connector-from-openapi). |
| `skills list` / `install` / `pack` / `check` | The [skills for AI agents](/skills/). `list` shows them; `install` copies them into `.claude/skills/` (or `--harness agents`, or `--to <dir>`); `pack --out` writes the release zip and refuses a failing skill; `check [dir ...]` lints skill folders. |
| `connector new` / `test` / `pack` | The connector SDK ([contract 0089](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0089-connector-sdk-cli.md)): scaffold a connector folder, check its fixtures with the kernel's own code and show the requests it would send, and pack it into a deterministic archive. See [Connector SDK](#connector-sdk). |
| `numbering set` | Once at go-live, makes `<next>` the number a series issues next for an org, so Rangka continues the client's own numbering. It applies to the current period in the site timezone, or to `--period` (`2026` for a yearly series, `2026-11` for a monthly one). It exits 1 instead of lowering a counter, reissuing an existing number or going below the series `start`, and prints the next number. Missing arguments exit 2. See [Number series](/concepts/models#number-series). |

## App tests

`rangka test` runs the test files that modules, apps and the site ship in `tests/<name>.rk`
([contract 0137](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0137-app-tests.md), schema
[test.rk](/reference/schema/test)). A file seeds fixtures and records, adds members, then runs its cases in order;
each step creates, changes, submits, cancels, amends, deletes, acts on or assigns a record as a member, runs the queued
jobs, or checks a record, a count, a ledger's sums per account or the notices people got:

```yaml
# modules/accounting/tests/posting_faktur.rk
name: posting_faktur
today: '2026-03-16'
records:
  customer: [{name: CUST-T1, customer_name: PT Uji Coba}]
cases:
  - name: faktur menulis piutang, pendapatan dan PPN
    steps:
      - create: sales_invoice
        as: inv
        submit: true
        set: {customer: CUST-T1, items: [{item: BRG-T1, qty: 1, rate: 10000000}]}
      - ledger: gl_entry
        match: {voucher: $inv}
        by: account
        sum: amount
        equals: {'11300': 11100000, '41100': -10000000, '21200': -1100000}
```

- **Database:** `--db` (or `$RANGKA_TEST_DATABASE_URL`, never `$DATABASE_URL`) names a Postgres server whose role may
  create databases; the runner creates and drops only databases named `rangka_test_…`. Without it, a throwaway cluster
  is started from `$PGBIN` (or the newest PostgreSQL found) and removed at the end. The metadata is migrated once into a
  template; each file gets a copy.
- **Organisation:** `--org`, else the site folder name, run as a sandbox organisation: connector actions are simulated
  and nothing is sent outside.
- **Selection:** units as arguments (`rangka test accounting site`); `--run <text>` keeps the files whose path, and the
  cases whose name, contain the text (earlier cases of a kept case still run first, since cases share one database).
- **CI:** `--junit report.xml` writes one test suite per file and one test case per case.
- **Data patches:** the units' `patches/` run in each file's database after its fixtures and records, as
  `rangka migrate` runs them on an upgraded site, so a case can check what a patch fixed.

## Translations

`rangka translations missing [--json] [--strict]` lists the Indonesian texts of the installed apps, modules and the
site that have no English yet: neither their own `en:` nor an entry in a `translations/en.rk`, each with the files that
use it ([contract 0125](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0125-person-language-timezone-and-translations.md)).
`--strict` exits 1 when something is missing. The web app's own strings have `python3 tools/i18n_report.py --strict`.

## Packages

Official modules and apps arrive as signed packages
([contract 0004](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0004-app-packages-and-upgrades.md)).
`<site>/rangka.lock` pins each unit's version and content hash. The files themselves live, read-only, in the package
cache (`RANGKA_PACKAGES`, default `<parent of the site>/.rangka/packages`). A company changes a package model through
`custom/<model>.rk` overlays, never by editing the package's files.

Every command that changes packages proposes a change set (`source: package`, always high risk). It prints the plan
and a Console link, then exits; there is no `--yes`. The owner approves and applies it in the Console.

- **`install <name>`** adds the unit and everything it needs to the lock and selects it in `config.rk`. Installing a
  detached unit again reattaches it. Its tables are still there, so the rows, the numbering counters and the `x_`
  values come back.
- **`upgrade [name ...]`** moves each unit, or every unit, to the newest version its `config.rk` range allows.
  `--to <range>` (one name) also moves the range, for a new major version. The plan lists the DDL, the data steps,
  `overlay_field_changed` warnings and conflicts. A conflict is an overlay line that breaks only under the new version.
  It makes the change set invalid, and the CLI exits 1.
- **`uninstall <name>`** detaches the unit and the units nothing else needs. Its models leave the app, REST and MCP,
  but its tables, rows and overlays stay. No migrate drops them, `--allow-destructive` included. The owner can read the
  rows under Paket in the Console.
- **`rollback`** prints the last applied package change set and its Console link, where the owner presses Kembalikan.
  The previous lock and config come back. Only the upgrade's renames are reversed, and added columns keep their data.
  An install is not rolled back: `rollback` tells you to run `rangka uninstall <name>` instead.
- **`purge <name> --confirm <name>`** proposes dropping a detached unit's data for every organisation. The owner
  approves it in the Console, but only an operator applies it: `rangka purge --changeset <id>` on the host. It first
  writes and verifies a whole-installation backup to `RANGKA_BACKUP_DIR`. A purge cannot be reverted. Applying it
  through REST or the Console answers 409 `purge_needs_operator`.
- **`install --adopt`** is for projects that copied modules and apps into their own folders. Each copy that equals an
  official version moves into the lock, and its folder files are deleted in the same change set. An edited copy stays
  a folder unit, and the command prints its difference from the nearest official version, so you can move the edits
  into `custom/` first. After the adopt change set is applied, `install --adopt --clean` removes the files left in
  those folders that equal the package's own files.
- **`install --allow-unsigned <dir|file.rkpkg>`** is dev mode on deploy target `dev` or `desktop`: it installs an
  unsigned local unit, recorded as `source: local, signed: false`. `rangka serve` loads such a lock only with
  `--allow-unsigned-packages` on `dev` or `desktop`. Request-only kernels never load it. `validate`, `sandbox`,
  `numbering`, `user` and `plan` take the same `--allow-unsigned-packages`; `migrate` never loads an unsigned lock.
- **`packages`**: `list` shows the cache. `verify` re-checks every cached package, and `--refresh-signatures` adopts
  the index's newer signatures after a key rotation. `fetch` downloads versions, or with `--all` every version the
  index lists, for a shared store. `gc` removes what neither the lock nor the last 20 package change sets need.
  It keeps only what this site needs: it reads this site's `rangka.lock` and the change sets in this site's
  database, nothing else. On a cache several sites share (one `RANGKA_PACKAGES` store), `gc` from one site deletes
  units the other sites still lock, and their next start fails with `package_missing`. Run `gc` only on a cache one
  site uses, or bring missing units back with `rangka packages fetch` on each other site.
- **`package build` / `package sign`** are for package authors. `build` writes an unsigned `.rkpkg`, and `sign` signs
  it with an ed25519 key file only its owner can read.

Packages come from the cache, then the packages bundled in the binary, then the index (`RANGKA_PACKAGE_INDEX`, else
`system.rk packages.index`, else the official index). `--offline` never uses the network. `tools/rangka_validate.py`
reads folders only: on a site with a `rangka.lock` it prints a note on stderr. Use `rangka validate` to check the
package units.

A backup carries the lock, not the packages. `rangka restore` reads the cache of the live configuration
(`--packages`, else `RANGKA_PACKAGES`, else beside `--site`). A locked unit missing from it does not stop the restore:
its tables and rows come back from the archive, and the command lists each missing `name@version` with the
`rangka packages fetch` line that brings it back.

## Connector from OpenAPI

`rangka connector import-openapi` turns an OpenAPI document into a `connector.rk` draft for a system the catalogue
does not cover, such as an in-house service or a vendor API. The draft is a starting point. Someone reviews it, the
owner sets the keys and runs the test, and only then do flows use it ([contract 0033](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0033-ai-drafted-company-pieces-and-connectors.md)).

```bash
rangka connector import-openapi https://api.example.com/openapi.json --list          # operations and auth schemes
rangka connector import-openapi openapi.yaml --tags orders,customers -o site/connectors
rangka validate --apps apps --site site
```

- **Selection.** `--tags` and `--ops` (operationId or `"GET /path"`) pick operations. More than `--max` (25 by default,
  at most 200) is an error, so a draft is never cut without telling you.
- **What it writes.** `hosts` from the first server (or `--server`), auth fields from the security schemes, and one
  action per operation. Path, query and header parameters and the top-level fields of a JSON body become inputs. The
  top-level fields of the 2xx JSON answer become `output`. `experimental.source` records the URL and the SHA-256 of
  the document.
- **What it will not guess.** Form and multipart bodies (the kernel sends JSON only), a path segment that looks like
  a secret, and sign-ins the kernel cannot run are skipped or flagged. Each case is a note in
  `experimental.openapi.notes`, in the comments at the top of the file, and on stderr. A server with `{variables}`
  gets their defaults and the note `server_variables`: write the real host before testing. OAuth2 authorization code
  becomes `auth.type: oauth2`; the kernel refreshes the token, and the owner pastes the first access and refresh token.
  The token URL's host goes into `hosts` with the server's. A path that is not a plain `/segment/{param}` template
  (a `?`, `#`, `@`, `..`, or an undeclared `{name}`) is skipped, and an API key declared as a parameter stays an auth
  field, never an input.
- **Safety.** A URL is fetched over https only, from public addresses only (the connector egress policy, checked after
  DNS and on redirects). The document may be at most 5 MB and 64 levels deep, and its schemas may take at most
  200 000 steps to read. `$ref` is followed only inside the
  document, and YAML anchors are refused. Nothing in the document is run. For a spec on a private address, download
  it and pass the file.
- With `-o dir` the file is written to `dir/<name>/connector.rk` and an existing file is never overwritten. Without
  `-o` the draft goes to stdout. The name defaults to `x_<slug of the title>`.

## Migrations

`rangka migrate` compares the models with the database and applies only the difference, in one transaction.
Every step records its reverse.

- `--dry-run` prints each statement as `SQL;  -- low|medium|high` and a summary line with the highest risk. It runs
  nothing, even on an empty database.
- **Destructive steps** are retyping a column to a type that is not wider, soft-deleting a column or table the model
  no longer has, and dropping a soft-deleted column or table older than 30 days. A plan that contains a retype is
  refused as a whole (exit 1, nothing applied) unless you pass `--allow-destructive`. Columns and tables removed from a
  model stay in the database and show up as notes.
- **Soft delete** renames the column or table to `_del_<YYYYMMDD>_<name>` (63 bytes at most), and its indexes the
  same way, so a column or table that comes back gets fresh indexes (a returning `unique: true` field is unique
  again). Rolling it back renames both back. It is dropped for good only after 30 days and only with
  `--allow-destructive`.
- **New columns are filled for existing records**, in the same transaction, after every step: a field with a
  `compute` gets its computed value for every record and child row (submitted documents included), and a field with
  a `default` (and no compute) gets the default where the column is empty. Only the new fields are computed, from
  the stored values. Expressions that read the clock, the person or company settings (`today()`, `now()`, `user.`,
  `org.`, `tax.`) are left empty, and so are, on submitted and cancelled documents, computes that read another
  record (a link's field, `parent.`, `status`): that record may have changed since the document was submitted. If the filled values break a `unique: true` field, the
  migration fails, lists the records that clash, and applies nothing; fix them with the old metadata, then migrate
  again. `--dry-run` does not compute the values.
- `--rollback n` undoes the last n migrations (n of at least 1). A rollback whose reverse drops a column or table is
  destructive too and needs `--allow-destructive`. It supports `--dry-run`.
- **Data patches** ([contract 0134](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0134-module-data-patches.md)):
  a module or app may ship `patches/<name>.rk`, flow steps that bring old records in line with the version that ships
  them. They run in the same transaction, after the new columns are filled and before destructive steps, once per
  organisation that has members, as the system, through every record rule; each is recorded in `rk_data_patches`.
  A patch that fails rolls the whole migration back and the error names the organisation, the unit and the patch.
  In production the pre-migrate backup is written when anything is pending, a patch included. `--dry-run` lists the
  pending ones (`-- data patch <unit>/<name> (since <v>): <n> org(s)`); `--rollback` does not undo them (the backup
  does). `rangka seed` of a new organisation records the patches that exist as applied without running them.
- `serve` migrates at start-up and refuses to start on a destructive retype, with a message that points to
  `rangka migrate --allow-destructive`.
- **Change sets never apply destructive DDL.** Validate and preview report such a step as an error that names
  `rangka migrate --allow-destructive`; an operator runs it.

## Tenant isolation

```sh
rangka isolation show [--json]                      # the recorded mode and where each organisation's records are
rangka isolation move --to shared|schema|database   # with rangka serve stopped
```

`db.isolation` (or `RANGKA_DB_ISOLATION`) is recorded by the first migration of a new database and cannot change on a
live installation ([contract 0160](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0160-tenant-isolation-modes.md)).
`move` refuses while other sessions are connected to the database (`--force` overrides); a move that stops halfway
finishes when run again. Set `db.isolation` in `system.rk` to the new mode before the next start.

## Backup and restore

```text
rangka backup  --db <url> --apps <dir> --site <dir> [--out rangka-all-20261103-020000.tar.gz] [--org <id>] [--files-dir <dir>]
rangka restore rangka-all-20261103-020000.tar.gz --db <url-of-an-empty-database> [--into restore-dir] [--files <dir>]
```

- The archive holds a manifest (kernel version, row counts, SHA-256 per table and per file), every table in schema
  `public` as `COPY` text, `site/` (without `data/` and `backups/`), `apps/`, `modules/` and `connectors/` (the
  directories the loader reads: `--modules` / `$RANGKA_MODULES`, default `modules` next to `--apps`; `--connectors` /
  `$RANGKA_CONNECTORS`) and the uploads directory. A modules or connectors directory that does not exist is
  skipped and listed in the manifest's `absent`; a missing `--apps` directory is an error.
- Connector secrets of the `db` driver are in the archive as ciphertext and wrapped data keys only. The manifest's
  `kek_ids` names the key-encryption key they need; `backup` and `restore` print it. Keep `RANGKA_MASTER_KEY` apart
  from the archives: with another key the kernel starts but cannot decrypt them until the right key is back.
- Backup is written in Go through the database connection (`COPY ... TO STDOUT`), so the single binary needs no
  Postgres client tools. All tables are read from one snapshot. The file is written as `<out>.partial` and renamed
  when complete. Every archive (also the pre-migrate ones) is created with mode `0600`: it holds password, token and
  session hashes and the OIDC signing key.
- `--org` archives one organisation: rows with that `org_id`, its members' users, and only its own area of the
  uploads directory (`files/<org>/`). Tables without an org link are left out and listed in the manifest's
  `excluded` field, except `rk_meta_files` and `rk_migrations`. Today that is `rk_keys`, so a restored org archive
  makes a fresh OIDC signing key on first use (OIDC clients fetch the new JWKS). Rows of the installation itself
  (`org_id` empty) are left out as well, so schedule whole-database backups for disaster recovery. Without `--org` the
  whole database is archived, except `rk_installation`: this database's random id is in no archive, so a restored
  database is always a new installation (it names the owner of the S3 attachments prefix, see
  [Object storage (S3)](#object-storage-s3)).
- Push devices (`rk_push_subscriptions`) are in no archive, with or without `--org`, and are listed in `excluded`:
  only this kernel's VAPID keys can send to them, and they are tied to sessions that may have moved to another
  organisation. After a restore people turn notifications on again from the account menu. An archive from an older
  kernel that holds them restores without them.
- `--files-dir` (`--files` also works for backup and restore) resolves like `serve`: `$RANGKA_FILES_DIR`, else `files.path`
  of `system.rk`, else `./data/files`. Relative paths are relative to the working directory; set `RANGKA_FILES_DIR` in
  deployments. A symlinked file inside the tree is copied as its content; a symlinked directory inside the tree is an
  error that names it.
- Backup fails when an attachment row in scope (`rk_attachments`) has no blob in the uploads directory, also when the
  directory does not exist. Run it where `serve` runs or point `--files-dir` / `RANGKA_FILES_DIR` at the same directory.
- `.env` and `.env.*` files anywhere in the site are never archived. Keep the environment, `RANGKA_MASTER_KEY` and
  the S3 key pair included, apart from the archives: restore does not recreate it.
- `restore` needs an empty database. It migrates from the archived `apps/`, `modules/`, `connectors/` and `site/` only (never the host's), adds archived columns the
  models no longer have, loads the tables in foreign-key order with `COPY ... FROM STDIN`, resets sequences, then
  recomputes the checksums and compares them with the manifest. It also checks that every restored attachment row
  has its blob. It writes the archived metadata directories into `--into` (default `./restore-<archive name>`) and the uploads into
  `--files` (directories `0750`, files `0640`, like the files store).
- An archive written by a newer kernel than the running binary is refused. A corrupt archive (bad checksum, unsafe
  entry, unexpected column type) is refused before anything is written.
- If a restore fails after the migration step, the schema is left behind. Retry into a fresh database.
- CI runs seed, backup, restore and a comparison of every table's checksums on each push (`.github/workflows/kernel.yml`).

## Production mode

Set `RANGKA_ENV=production` on a live installation. Then `rangka migrate`, `rangka migrate --rollback`, the
migration that `serve` runs at start-up and every change-set apply first write a whole-database backup:

```text
<RANGKA_BACKUP_DIR, default <site>/backups>/rangka-all-<YYYYMMDD-HHMMSS>-pre-migrate.tar.gz
```

Without `--site` the default is `./backups` in the working directory. The backup archives the uploads directory that
`serve` uses: pass `rangka migrate` the same `--files-dir` (or `RANGKA_FILES_DIR`) as `serve`, or the backup fails
when attachments exist.

The backup is taken only when there is something to apply, before the first statement. If it fails, the migration
does not run. Archives are never overwritten and never deleted by the kernel: clear old ones yourself, and copy
them off the machine. `--dry-run` takes no backup.

Scheduled backups (a `backup:` key in `system.rk`) are not built yet. Until then run `rangka backup` from cron or a
systemd timer (with `--to s3 --keep 14`, for example).

## Object storage (S3)

Attachments and backup archives can live in an S3-compatible bucket: AWS S3, MinIO, Cloudflare R2, Wasabi,
IDCloudHost or Biznet Gio object storage ([contract 0097](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0097-s3-storage.md)).
The settings are the operator's environment, one bucket per installation, never `system.rk` and never per org: the
key pair is in no table and in no archive.

| Variable | Meaning |
| --- | --- |
| `RANGKA_FILES_DRIVER` | `local` (default) or `s3`: where `serve` keeps attachments |
| `RANGKA_S3_ENDPOINT` | `https://host[:port]`; default `https://s3.<region>.amazonaws.com` |
| `RANGKA_S3_REGION` | default `us-east-1`; `auto` for R2 |
| `RANGKA_S3_BUCKET` | the attachments bucket |
| `RANGKA_S3_ACCESS_KEY_ID`, `RANGKA_S3_SECRET_ACCESS_KEY` | the key pair; `RANGKA_S3_SECRET_ACCESS_KEY_FILE` reads the secret from a file. `RANGKA_S3_SESSION_TOKEN` for temporary credentials |
| `RANGKA_S3_ADDRESSING` | `auto` (virtual host on `*.amazonaws.com`, path style elsewhere), `path` or `virtual` |
| `RANGKA_S3_FILES_PREFIX` | key prefix of attachments, default `files/` |
| `RANGKA_S3_BACKUP_BUCKET`, `RANGKA_S3_BACKUP_PREFIX` | where `backup --to s3` writes; default the attachments bucket and `backups/` |
| `RANGKA_S3_SSE` | `AES256` or `aws:kms` (with `RANGKA_S3_SSE_KMS_KEY_ID`): server-side encryption of every object |
| `RANGKA_S3_CA_FILE` | PEM certificates to trust besides the system's (a MinIO with its own CA) |
| `RANGKA_S3_ALLOW_HTTP` | `true` accepts an `http://` endpoint (a MinIO on loopback); otherwise https only |
| `RANGKA_S3_ADOPT` | `1` lets `serve` take over a prefix whose owner marker names another database (see below); unset it after that start |

Examples:

```sh
# AWS S3, Jakarta
RANGKA_S3_REGION=ap-southeast-3 RANGKA_S3_BUCKET=toko-rangka
# Cloudflare R2
RANGKA_S3_ENDPOINT=https://<account>.r2.cloudflarestorage.com RANGKA_S3_REGION=auto
# MinIO on the private network, own CA
RANGKA_S3_ENDPOINT=https://minio.lan:9000 RANGKA_S3_CA_FILE=/etc/rangka/minio-ca.pem
# Wasabi, IDCloudHost, Biznet Gio: their S3 endpoint and region; path style unless the provider says otherwise
```

- **Attachments.** With `RANGKA_FILES_DRIVER=s3`, `serve` keeps blobs at `<prefix><org>/<sha[0:2]>/<sha>` (the local
  layout). Each upload is hashed first and sent with its SHA-256 signed, so the bucket refuses bytes that do not
  match; the same bytes are never sent twice. Objects are written as `application/octet-stream` with
  `Content-Disposition: attachment`. Downloads still go through `GET /api/v1/attachments/{id}`, with its permission
  check and safe headers; no presigned links. Range requests become ranged reads from the bucket.
- **Start-up.** `serve` lists one key: a wrong key pair, a missing bucket, a refused endpoint, or an endpoint that is
  the kernel's own database or listen address stops the start. A store that does not answer, or answers 5xx, is
  logged and the kernel starts. `system.rk` `files.driver: s3` requires `RANGKA_FILES_DRIVER=s3`; the old
  `files.bucket`, `files.endpoint`, `files.access_key` and `files.secret_key` are never read: next to `driver: s3`
  they stop the start, otherwise `serve`, `backup` and `rangka validate` (`files_key_unread`) warn.
- An `http://` endpoint (with `RANGKA_S3_ALLOW_HTTP=true`) must resolve to a loopback or private address. A download
  with more than 5 ranges is answered whole; a store body that sends nothing for a minute is aborted, and a whole
  download that does not hash to the blob's name ends in an error. The connector egress policy
  (`RANGKA_CONNECTOR_EGRESS`) does not apply: the endpoint is the operator's.
- **Moving existing files.** `rangka files migrate --to s3` copies every blob an attachment row points at from the
  uploads directory into the bucket (`--to local` the other way). It skips what is already there, so a cut-off run
  is run again; every copy is hashed against its name. `--verify` re-reads copies already at the target, `--org`
  limits it to one organisation. Switch over: run it while `serve` still runs, stop `serve`, run it again, set
  `RANGKA_FILES_DRIVER=s3`, start. `--delete-source` removes a source blob after its copy checks out; use it only
  on a run with every `serve` of the database stopped (a kernel still on the source driver would lose those files).
  As a best-effort guard it refuses while a `serve` is connected and listening for events; it cannot see a
  request-only kernel, or a `serve` connected as a role whose sessions it may not read, so stopping them is still
  yours to do.
- **Backups.** `rangka backup --to s3` streams the archive into a multipart upload (one `--part-mb` part in memory,
  16 MiB by default) at `<backup prefix>rangka-<org>-<YYYYMMDD-HHMMSS>.tar.gz`, or `rangka-_all-<…>` for the whole
  database (`all` and ids starting with `_` cannot name an organisation, so the two never mix); a failure aborts
  the upload, so no partial archive is stored. `--keep N` and `--keep-days D` then delete older archives of exactly
  the same scope (an archive goes when it is not among the newest N and older than D days); the new archive and
  other objects are never deleted. `rangka backup list` shows the archives (`--org -` only whole-database ones),
  `rangka restore --s3 <name>` downloads one (to a temporary `0600` file) and restores it. With the s3 files driver,
  `backup` reads blobs from the bucket and `restore` writes them into it; the archive format is the same either way.
- **Two databases never share one attachments prefix.** A kernel deletes a blob when its own database no longer
  references it, so a restored copy on the live prefix would delete the live installation's files. `restore` with
  the s3 driver therefore refuses a prefix that already holds blobs: give the copy its own
  `RANGKA_S3_FILES_PREFIX` (or bucket). Pass `--into-live-bucket` only when the restored database replaces the one
  that wrote the prefix (the bucket survived, the database did not). `--files` is refused with the s3 driver. Use a
  separate backup bucket with object lock against ransomware, and a lifecycle rule that clears incomplete multipart
  uploads.
- **The prefix names its owner.** The first write or delete of a database marks the prefix with
  `<prefix>.rangka-owner`, which holds that database's random installation id (table `rk_installation`, in no
  archive, so a restored copy always has an id of its own). A prefix from before this marker is claimed on the next
  start, blobs and all. The marker is written with `If-None-Match: *`, so of two databases claiming a new prefix at
  once only one wins. Then:
  - `serve` refuses to start on a prefix that names another database, unless `RANGKA_S3_ADOPT=1`; unset it again
    after that start;
  - `files migrate --to s3`, and `--to local --delete-source`, refuse it unless `--adopt-bucket`; a plain
    `--to local` only reads and claims nothing;
  - `restore` refuses any claimed prefix unless `--into-live-bucket`.

  Each override rewrites the marker to name this database, after which the old database's `serve` is refused. Use
  them only when this database replaces the one that wrote the prefix. A copy made outside `rangka backup` (a
  `pg_dump` or a disk snapshot) carries the id with it, so it passes for the original: give it its own prefix
  before it starts. The key pair must be allowed to read and write the marker object (`s3:GetObject` and
  `s3:PutObject` on the prefix, as for blobs).
- A site's `.env` files are never archived.
- The key pair needs `s3:ListBucket` on the bucket and `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject`,
  `s3:AbortMultipartUpload` on the prefix (plus `kms:GenerateDataKey` and `kms:Decrypt` with SSE-KMS). On
  Cloudflare R2 leave `RANGKA_S3_SSE` unset: R2 encrypts every object itself.

## Push notifications

A flow's `notify` step with `channel: push` reaches people's phones and browsers when the operator configures push
([contract 0098](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0098-push-notifications.md)). The
credentials are environment variables of `rangka serve` only: never `system.rk`, never the database, never a backup.

```bash
rangka push keys
# RANGKA_VAPID_PUBLIC_KEY=BOr...   (browsers subscribe with it)
# RANGKA_VAPID_PRIVATE_KEY=x3N...  (keep it secret)
```

Put both lines in the server's environment with `RANGKA_VAPID_SUBJECT` (a `mailto:` address or `https:` URL push
services may contact) and restart. For native apps (Android, iOS through FCM) also set `RANGKA_FCM_CREDENTIALS` to a
Firebase service account JSON file (or the JSON itself). Either transport works alone.

- People turn push on in the web app's account menu ("Nyalakan notifikasi") and see and remove their devices in
  Pengaturan › Notifikasi (`GET /api/v1/me/push`). At most 10 devices per person per organisation. A device follows
  the session or personal API token that registered it: signing out, a role, outlet or membership change (which
  revokes the member's sessions and tokens), deleting the token, or a new password (`rangka user add
  --reset-password`, a sign-in link) removes it. PIN sessions, shared (paired) devices and OIDC tokens cannot
  register one. Signing out of the web app also unsubscribes the browser.
- A session lasts `auth.session_ttl`, so a device keeps getting pushes for a while after its session expires: a
  browser for 3 days, an FCM app for 7. Opening the app again re-attaches it. When someone else signs in on the
  same browser, the previous person's subscription ends at once: in the same organisation always, in another
  organisation on this kernel only when the browser proves it holds that subscription (its `auth` secret).
- Push devices are in no backup archive: after a restore people turn notifications on again.
- Each person who gets the notice gets one `notice_push` job; it sends to their devices with Web Push (RFC 8030,
  payload encrypted per RFC 8291, VAPID per RFC 8292) or FCM HTTP v1. A device the push service no longer knows (404
  or 410, FCM `UNREGISTERED`) is deleted; 429 and 5xx are retried up to 3 times per device, honouring
  `Retry-After` up to 30 s. At most 50 people are pushed per notice.
- Payloads are `{title, body, url, tag, severity}`: title at most 80 characters, body 300, the whole JSON at most
  3993 bytes (the 4 KB Web Push limit after encryption); the body is cut first.
- Web Push endpoints come from browsers, so the kernel only sends to public addresses (whatever
  `RANGKA_CONNECTOR_EGRESS` says; `RANGKA_CONNECTOR_EGRESS_ALLOW` still applies) and only to the known push services:
  `fcm.googleapis.com`, `updates.push.services.mozilla.com`, `push.services.mozilla.com`, `notify.windows.com`,
  `push.apple.com` and their subdomains. `RANGKA_PUSH_ENDPOINT_HOSTS` replaces the list (comma separated) or turns
  it off (`any`).
- A new key pair invalidates every browser subscription: the kernel drops subscriptions made with another key and
  the menu offers "Nyalakan notifikasi" again. Restart every replica with the new pair at the same time (a replica
  with the old key deletes the new subscriptions, and the other way round); going back to the old pair does not
  bring back the subscriptions already dropped.
- A Web Push 401 or 403 means the push service refused the VAPID authorization. It counts against that device;
  when one push service (one endpoint host, such as Apple's) does so for 2 or more people within an hour, that
  service is marked down: Web Push shows as unhealthy, the server log names the host and says to check the server
  clock and `RANGKA_VAPID_SUBJECT` (at most once per 10 minutes), and no device on that host is counted against
  until a delivery to it works again. A device is removed after 5 refusals in a row only when they span at least
  24 hours.
- FCM messages are readable by Google, so they carry the title and the link only; `RANGKA_FCM_PAYLOAD=full` adds
  the text. Web Push is encrypted end to end and always carries the text.
- `RANGKA_FCM_CREDENTIALS` may be the JSON (quoted or not), base64 of it, or a file path. A value the kernel cannot
  use turns only FCM off; the server log says why without printing the value, and `/system/status` says
  `misconfigured: see the server log`. Failures on the server's side (a revoked service account key, a wrong
  project, an egress policy that now refuses FCM or a listed push service) never remove people's devices: the
  transport shows as unhealthy (`fcm_healthy` / `webpush_healthy`) until it delivers again. Devices of a transport
  that is off are skipped.
- With `RANGKA_PUSH_ENDPOINT_HOSTS=any`, members can make the kernel send to any public host on port 443 and to the
  private ranges in `RANGKA_CONNECTOR_EGRESS_ALLOW`: keep that list narrow. Ports other than 443 need a
  `host:port` entry.
- `system.rk` `notify.push` `enabled: false` or `driver: log` keeps a site's push steps on the log. `/system/status`
  `capabilities.notify.push` says whether push works, why not, and counts devices and the last day's sends.

## Several replicas (Valkey)

Kernel replicas behind one load balancer can share their cache and their realtime fan-out through a Valkey (or
Redis) server ([contract 0136](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0136-valkey-drivers-and-sms.md)).
Like the S3 settings, they are the operator's environment, never `system.rk`. Set the same values on every replica:

| Variable | Meaning |
| --- | --- |
| `RANGKA_CACHE_DRIVER` | `memory` (default) or `valkey`: the dashboards cache, shared by every replica |
| `RANGKA_REALTIME_DRIVER` | `postgres` (default: every replica listens on Postgres) or `valkey`: one replica relays events to a Valkey channel every replica subscribes to |
| `RANGKA_VALKEY_URL` | `redis://`, `rediss://` (TLS), `valkey://` or `valkeys://` `[user[:password]@]host[:port][/db]`; `RANGKA_VALKEY_URL_FILE` reads it from a file |
| `RANGKA_VALKEY_PREFIX` | the start of every key and channel, default `rangka:`; give each installation sharing one Valkey its own |
| `RANGKA_VALKEY_CA_FILE` | PEM certificates to trust besides the system's |

- A driver value other than these, or `valkey` without a usable URL, stops `serve` with a message naming the
  variable (never the value). A Valkey that does not answer does not: the cache uses a memory cache per replica
  (`system.rk` `cache.fallback: none` turns that off) and tries Valkey again every 5 seconds; realtime reconnects
  every 2 seconds.
- Events still start in Postgres, on commit. The replica that holds a Postgres advisory lock relays them; when it
  stops, another takes over within 2 seconds. `/system/status` says `driver: valkey` and, per replica, `relay`.
- Cached values keep their types, and a write drops its organisation's dashboards on every replica at once (a
  generation counter, so the cost does not grow with the cache).
- The Valkey must be private to the installation (a password, TLS, a private network): anyone who can publish on
  its channel can send events to open screens.
- `system.rk` `cache.driver: valkey` or `realtime.driver: valkey` without these variables keeps the defaults and logs
  a warning; `cache.url` is never read.

## Permissions

Model `permissions:` are enforced in REST, MCP, SSE, print, attachments and the flows people start. Actions are the
schema keys: `read`, `create`, `write`, `delete`, `submit`, `cancel`, `amend`, `export`, `import`, `print`,
`customize`.

An actor is allowed an action on a model when any of these holds:

1. It is the kernel itself (seed, scheduled flows, automations, queue workers acting for the kernel).
2. It has the role `owner`.
3. The model has no `permissions:` list (models not yet annotated behave as before).
4. An entry whose `role` is one of the actor's roles has `<action>: true` and, when it has `if:`, the CEL expression
   is `true` on the record. A CEL error counts as false. Grants from several roles are added together.

With a record, `if:` runs on the stored record (read, write, delete, submit, cancel, amend, print) or on the new
record after defaults (create). `write` is checked on the stored record and on the record after the patch. Without a
record (a list, an SSE subscription, meta) a conditional grant counts as "maybe": lists drop the rows whose `if:` is
false and do not count them in `total`, and SSE checks each event's record.

A denied single record answers 403, not 404. See [REST API](/reference/rest-api#permissions). API tokens, MCP and
Omilo carry the member's roles and are checked exactly like a person. Child models use their parent's permissions.

## Scaffolding

`rangka new` starts a module, a model, a flow or a report from a file that validates, with the optional keys shown as
comments ([contract 0149](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0149-scaffolding-and-dev-watch.md)).
It reads the project like `rangka validate` (`--apps`, `--site`, `--modules`, or `RANGKA_*` and `.env`).

```bash
rangka new module servis --requires contacts --category operations   # modules/servis/module.rk
rangka new model tiket --module servis --submittable                 # modules/servis/models/tiket.rk
rangka new model x_kunjungan                                         # site/models/x_kunjungan.rk (company model)
rangka new flow tiket_dikirim --module servis --on tiket.submitted   # modules/servis/flows/tiket_dikirim.rk
rangka new flow x_pengingat --schedule '0 8 * * 1-5' --model x_kunjungan
rangka new report tiket_bulanan --module servis --model tiket        # pivot by month
rangka new report x_kunjungan_daftar --model x_kunjungan --type query
```

- **Where.** `module` writes `<modules>/<name>/module.rk`. `model`, `flow` and `report` write into the module named by
  `--module` (a module folder of the project; an app or a package from the cache is refused), else into the site's
  company module (`site/models`, `site/flows`, `site/reports`, [contract 0016](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0016-site-company-module.md)),
  where a model's name starts with `x_`. An existing file is never overwritten (exit 1); a name taken by another unit
  or model is refused.
- **module**: version `0.1.0`, `title`/`summary` (`--title`, default the name in sentence case), `category`
  (default `other`), `requires` with the kernel and each `--requires` module at its current `^major.minor` (or
  `name@range`).
- **model**: a title field, a date defaulting to today, a status select, an amount (currency) and notes, list and form
  views; `naming`, a link, `rules` and `permissions` as commented examples. `--submittable` makes it a document.
- **flow**: `--on <model>.created|updated|changed|submitted|cancelled|deleted|date` finds the record and notifies the
  owner in the app (`date` adds the model's first date field and `offset_days: 0`); `--schedule '<cron>'` with
  `--model` looks for that model's records and notifies when it found some.
- **report**: over `--model`, a `pivot` (by the first date field per month, else a select, link or the title field;
  count and the sum of the first number field) or a `query` (name, title, date and amount columns with a date
  parameter).
- After writing it validates the project and prints the issues of the new file with `checked: N error(s), N
  warning(s)`; errors exit 1 and leave the file to fix. A module that is not installed yet only gets part of the
  checks: add it to `modules:` in `config.rk` and the plan's `modules:` in `features.rk` (or an app's `modules:`).

## Dev loop

`rangka serve --watch` reloads the metadata when a file under the apps, modules, site or connectors directory changes
(`.rk`, `.js` scripts, `.html` print templates, `rangka.lock`; dot folders, `node_modules`, uploads and the site's
`data/` and `backups/` are skipped). It scans every 500 ms and waits until the files stay unchanged for 300 ms, so a
save or a checkout reloads once. The reload is the one a change set runs: validate, migrate, swap the registry.

```text
watch: /work/site/models/x_kunjungan.rk changed; reloading metadata
metadata reloaded: 41 models, 3 dashboards
watch: reloaded in 412ms
watch: /work/site/models/x_kunjungan.rk changed; reloading metadata
watch: reload refused, still serving the last good metadata: metadata has 1 error(s):
  ../site/models/x_kunjungan.rk:7:26 schema fields/1/type 'bogus' is not one of ['data', 'text', ...]
```

Metadata with errors is refused and the kernel keeps serving the last good metadata until a later save fixes it; a
destructive migration step is refused the same way (run `rangka migrate --allow-destructive`). `--watch` works on
deploy target `dev` only (the default) and is refused on any other target, with `--request-only` and with
`RANGKA_ENV=production`: there metadata changes through change sets.

## Connector SDK

A connector is a folder: `connector.rk`, `README.md` and `fixtures/`. Three commands help write one, for the
catalogue or for a company (`x_<name>`) ([contract 0089](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0089-connector-sdk-cli.md)).

```bash
rangka connector new acme_pay --auth hmac --category payments     # acme_pay/ that validates and passes its fixtures
rangka connector test acme_pay                                      # validate, fixtures, requests; exit 1 on a failure
rangka connector test */ -q                                         # every connector of a folder (others skipped)
rangka connector pack acme_pay                                      # acme_pay-0.1.0.tar.gz
rangka connector pack --verify acme_pay-0.1.0.tar.gz
```

- **`new`** writes `connector.rk` (one example action and trigger, each line commented), a `README.md` with the
  catalogue's sections (What it covers, Setup, Webhook, Needs from the kernel, Sources) and fixtures the example
  passes. `--auth` picks the auth block: `token` (default), `oauth2`, `basic`, `hmac` (signed requests) or `none` (a
  poll trigger instead of a webhook). An existing folder with files is never overwritten (exit 1).
- **`test`** runs, for each folder: the validator on that connector alone; a check that every `input.x`, `auth.x` and
  `settings.x` a request reads is declared; every fixture through the kernel's own emit and output bindings and CEL;
  and a render of every action with placeholder keys, printed with secrets masked (`[redacted:<field>]`). Nothing is
  sent.
  - Fixtures: `<trigger>.json` and `<trigger>_<case>.json` are what the trigger's emit sees (the webhook body, or with
    `for_each:` the bound `item` and its scope; with `confirm:` a `confirmed` key holding the confirm action's
    output). `<action>.json` and `<action>_<case>.json` are the vendor's answer, or `{"response": ..., "http":
    {"status", "headers", "links"}}` when an output reads `http`.
  - `fixtures/expect.json` pins values per fixture file: `{"<file>.json": {"<name>": value}}`. A name pinned to `null`
    may be absent from the payload (the kernel emits null). For a whole webhook body with `for_each:`, pin a list, one
    object per event.
  - Requests use `auth.<field>` for keys that are not secret, a declared host for a field that names the URL's host,
    and leave optional fields empty. `--auth <field>=<value>` sets one (repeat it for several).
  - A request whose host comes from an auth field, in a connector that lists `experimental.hosts_needed`, is a
    warning until the kernel supports account hosts (contract 0082); any other refused host fails.
  - A name pinned to `null` excuses only an absent field; an expression that fails for another reason (a type
    error, say) always fails.
  - `--fixture <file>` checks one fixture; `--json` prints the results, with what each fixture evaluated to; `-q`
    prints failures and the summary only. Folders without `connector.rk` are skipped with a note. Exit 0 when
    everything passes, 1 when a check fails, 2 for a usage error or when no folder has a `connector.rk`.
- **`pack`** writes `<name>-<version>.tar.gz`: every file under `<name>/`, sorted, with fixed times and owners, and a
  manifest `rangka-connector.json` first (name, version, schema and the SHA-256 of each file). The same folder packs
  to the same bytes. It refuses a connector with validator errors, symlinks, and files that look like secrets
  (`.env`, `*.pem`, `*.key`, `*.p12`, `id_rsa`, ...) or hold a private key (a PEM private key block, an OpenSSH key,
  a PKCS#12 bundle), older archives in the folder, and an output path inside the folder (run it from the parent, or
  pass `-o ../<file>`); `.git` and `__pycache__` are left out. `--verify` checks an
  archive against its manifest and validates the connector inside.

## Settings from the environment

Every command reads a `.env` file in the current directory first (variables already set win), so a project
made by `npm create @rangka-os` needs no flags:

| Variable | Flag |
| --- | --- |
| `DATABASE_URL` | `--db` |
| `RANGKA_APPS`, `RANGKA_SITE`, `RANGKA_MODULES`, `RANGKA_CONNECTORS`, `RANGKA_FIXTURES` | `--apps`, `--site`, `--modules`, `--connectors`, `--fixtures` (validate too) |
| `RANGKA_ORG` | `--org` (seed, serve, user) |
| `RANGKA_ORG_NAME` | `--org-name` (serve): the organisation's display name, set on every start (Rangka Cloud passes the business title). Unset: a new organisation is named after its id (`mogu-s61i` → "Mogu S61i") and an existing name stays |
| `RANGKA_BRAND_DIR` | `--brand-dir` (serve): a directory whose `manifest.webmanifest` and `icons/*` replace the installable app's (`/app/`), so a hosting provider's tenants install it under the provider's name and icon. Only those paths; dotfiles are skipped. Unset: the bundled Rangka manifest and icons |
| `RANGKA_DEPLOY_TARGET` | `--deploy-target` (shown in `/system/status`) |
| `RANGKA_FILES_DIR` | `--files-dir` (serve, migrate, backup), `--files` (restore) |
| `RANGKA_ENV` | `production` turns on the backup before migrations |
| `RANGKA_BACKUP_DIR` | where those backups go (default `<site>/backups`), and the pre-purge backups |
| `RANGKA_PACKAGES` | `--packages`: the package cache (default `<parent of the site>/.rangka/packages`) |
| `RANGKA_PACKAGE_INDEX` | none: the package index URL (else `system.rk packages.index`, else the official index) |
| `RANGKA_FILES_DRIVER`, `RANGKA_S3_*` | none: attachments and backups in an S3-compatible bucket, see [Object storage (S3)](#object-storage-s3) |
| `RANGKA_CACHE_DRIVER`, `RANGKA_REALTIME_DRIVER`, `RANGKA_VALKEY_*` | none (serve): the cache and realtime on Valkey for several replicas, see [Several replicas (Valkey)](#several-replicas-valkey) |
| `RANGKA_ADDR` | `--addr` |
| `RANGKA_CORS_ORIGINS` | none (serve): browser origins, besides the kernel's own (the origin of `auth.issuer`), that may call `/api/`, `/mcp`, `/auth/` and `/oauth/` with credentials, such as a Console served from another host or `http://localhost:8000` in development. Exact `scheme://host[:port]` entries separated by commas or spaces; no wildcards or suffixes (an entry with `*`, a path, another scheme or a bad port is logged and ignored; an internationalised host is matched in punycode). `--dev-open` adds nothing. See [REST API](/reference/rest-api#browsers-and-cors) |
| `RANGKA_PASSKEY_ORIGINS` | none (serve): page origins, besides the origin of `auth.issuer`, where passkeys may be added and used, for a kernel reached under more than one host name. Exact `scheme://host[:port]` entries separated by commas or spaces, each on the host of `auth.issuer` or below it (others are ignored); when the issuer is `localhost`, any `localhost` port is accepted without it. See [contract 0127](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0127-passkeys.md) |
| `RANGKA_OWNER_EMAIL`, `RANGKA_OWNER_PASSWORD` | `--email`, `--password` (seed) |
| `RANGKA_USER_PASSWORD` | the password for `user add` (new accounts or `--reset-password`); `--password` also works but lands in shell history |
| `RANGKA_WEB`, `RANGKA_TEMPLATES` | `--web`, `--templates` |
| `RANGKA_AI_URL`, `RANGKA_AI_CALLBACK_URL` | `--ai-url` (the rangka-ai sidecar; unset turns the assistant off), `--ai-callback-url` (default `http://127.0.0.1` + the listen port) |
| `RANGKA_AI_SECRET` | none: sent to the sidecar as `Authorization: Bearer`; the same value as the sidecar's `RAKA_SERVE_TOKEN` |
| `RANGKA_HOST_NOTICES_URL`, `RANGKA_HOST_NOTICES_SECRET` | none: the host that runs this kernel and its bearer ([contract 0066](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0066-kernel-notices.md) §3). With both set every notice is also posted to the URL (`POST`, `Authorization: Bearer <secret>`, the event as JSON) as a `notice_host` job: 30 s, 2 min, 10 min, 1 h, 6 h, then every 6 h, 8 attempts; `Retry-After` on 429; a 4xx stops with `notice.host_refused`. https, or http on a loopback or private address. The host then mails notices, so the kernel does not |
| `RANGKA_MASTER_KEY`, `RANGKA_MASTER_KEY_FILE` | none: the key-encryption key of the `db` secrets driver (base64 of 32 bytes, from `rangka keygen`), or a file that holds it. Unset: the kernel starts and refuses to store secrets |
| `RANGKA_MASTER_KEY_VAULT` | none: the name of a Vault transit key that wraps the `db` driver's data keys instead (the key stays in Vault) |
| `VAULT_ADDR`, `VAULT_TOKEN`, `VAULT_NAMESPACE` | none: the Vault server of the `vault` secrets driver and of `RANGKA_MASTER_KEY_VAULT` |
| `RANGKA_VAPID_PUBLIC_KEY`, `RANGKA_VAPID_PRIVATE_KEY`, `RANGKA_VAPID_SUBJECT` | none: Web Push ([push notifications](#push-notifications)); `rangka push keys` prints a pair. `RANGKA_VAPID_PRIVATE_KEY_FILE` reads the private key from a file |
| `RANGKA_FCM_CREDENTIALS`, `RANGKA_FCM_PROJECT` | none: FCM for native apps: a service account JSON file path (or the JSON), and the project when it is not the file's `project_id` |
| `RANGKA_PUSH_ENDPOINT_HOSTS` | none: the push services a browser subscription may name (default the known ones; `any` for no list) |
| `RANGKA_FCM_PAYLOAD` | none: `minimal` (default, title and link) or `full` (also the text) for FCM messages |
| `RANGKA_CHROMIUM`, `RANGKA_PDF_CONCURRENCY` | none: the browser for PDF print (`off` disables PDF) and how many run at once (default 2) |

Makefile shortcuts in `kernel/`: `make build`, `make test` (throwaway Postgres), `make test-unit` (no database),
`make vet`, `make validate`, `make compare-python`, `make run-demo` (`ADDR=:8090` for another port; `APPS=`, `SITE=`
for other folders), `make sync-schemas`, `make rename-module MODULE=…`.
