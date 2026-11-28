# 0089: Connector SDK CLI: `rangka connector new | test | pack`

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel CLI, Go package `internal/connkit`) · Affects:
rangka-connectors (replaces `tests/check_fixtures.py`), company connector authors · Builds on: 0002 (connector
runtime: emit, output, for_each, confirm, poll), 0017 (secrets, hosts, scrubbing), 0068 (mail connectors), 0078
(`rangka connector import-openapi`, same command group), 0087 §2 (`http` in `output:`)

## Context
- A connector is a folder: `connector.rk` (schema 0.5), `README.md`, `fixtures/*.json` and `fixtures/expect.json`.
  Authors check it with `rangka validate` and with rangka-connectors' `tests/check_fixtures.py`.
- `check_fixtures.py` re-implements a CEL subset and the kernel's bindings in Python. It drifts from the kernel: in
  one week the response binding, `expect.json` keys, `int()` and the `http` key each had to be fixed by hand. The
  validator does not check fixtures at all.
- A new connector starts from a copy of another one, so mistakes travel. Nothing renders the request an action would
  send without an account and a running kernel.
- A finished connector has no artifact: a company connector or a catalogue release is "the folder as it is on disk".

## Decision

### 1. Command group
```text
rangka connector new <name> [--auth token|oauth2|basic|hmac|none] [--category <group>] [--vendor <text>] [-o <dir>]
rangka connector test <dir> [<dir> ...] [--fixture <file>] [--json] [-q]
rangka connector pack <dir> [-o <file.tar.gz>]
rangka connector pack --verify <file.tar.gz>
rangka connector import-openapi ...    (contract 0078)
```
Exit codes: 0 ok, 1 a check failed (or `new` would overwrite, or `pack` refused), 2 a usage error or an unreadable
folder. `test` skips a folder without `connector.rk` with a note on stderr (so `rangka connector test */` over a
catalogue passes over `docs/`, `tests/`, ...); it exits 2 only when none of the folders has one.

### 2. `new`: a scaffold that validates
- `<name>` is a connector name (`[a-z][a-z0-9_]*`, at most 40 characters, no `__` or trailing `_`; `x_` for a
  company connector). Reserved names are refused: the Windows device names (`con`, `aux`, `nul`, `prn`, `clock`,
  `com1`-`com9`, `lpt1`-`lpt9`) and words of the CLI and a catalogue's layout (`test`, `tests`, `new`, `pack`, `help`,
  `import_openapi`, `connector`, `connectors`, `fixtures`, `docs`, `rangka`, `kernel`). The folder
  `<dir>/<name>` (default `./<name>`) must not exist or be empty: nothing is overwritten.
- Writes `connector.rk`, `README.md`, `fixtures/<trigger>.json`, `fixtures/<action>.json` and
  `fixtures/expect.json`:
  - `connector.rk`: `name`, `label`, `summary` (id, en), `category` (default `other`), `version: 0.1.0`, `vendor`,
    `docs`, `hosts: [api.example.com]`, the `auth` block of `--auth` (default `token`), one example action
    (`get_item`, GET with an output) and one example trigger, every line commented with what to replace. The trigger
    is a webhook verified with an HMAC of the raw body (`webhook_secret`) for every auth type but `none`, which gets a
    poll trigger over `list_items` (a webhook the kernel cannot verify is not scaffolded).
  - `README.md`: the catalogue's sections: status, What it covers, Setup, Webhook, Needs from the kernel, Sources.
  - fixtures that the example passes: `rangka connector new x && rangka connector test x` exits 0, and the validator
    reports 0 errors and 0 warnings for the new folder.

### 3. `test`: fixtures through the kernel's own code
For each folder (a folder of connectors is not walked: pass each, `rangka connector test */`):
1. **Validate**: the kernel validator over this connector alone. Errors fail the test; warnings are printed.
2. **Declared references** (as `check_fixtures.py`): every `input.x`, `auth.x`, `settings.x` an action's request,
   `idempotency` or input defaults read is declared; the same for `auth.x` in `mail:` and in a trigger's `verify`.
3. **Fixtures.** Each `fixtures/*.json` belongs to the trigger or action it names: `<name>.json`, or
   `<name>_<case>.json` for the trigger or action with the longest matching name (`order_settled.json` is not a case
   of `order`, `get_status_pending.json` is a case of `get_status`). `check_fixtures.py` read action cases as nothing,
   so their `expect.json` pins were never compared. Every trigger needs at least one fixture, every action with
   `output:` one. A file that belongs to nothing (other than `expect.json`; for example a fixture of an
   `experimental.actions` entry) is a warning.
   - **Trigger fixture**: what emit sees. The kernel's `emit` binding runs (`internal/connectors`, shared with the
     webhook route and polls): `body`, the body's fields, `item`, the for_each scope and `confirmed`.
     - With `for_each:` a fixture that has `item` is one bound event (its other keys are the scope: `outlet`,
       `value`, ...; `body` is the fixture itself). A fixture without `item` is a whole body: the kernel's `forEach`
       runs over it, and its `expect.json` entry is one object (exactly one event) or a list (one object per event,
       in order). This `item` convention exists only in `test`: a vendor body with a top-level `item` field and a
       `for_each:` is read as bound; such a body is written in the bound form.
     - A per-item poll (`each:` with `as: <name>`) without `for_each:` may be written as its bindings: a fixture with
       exactly the two keys `item` (the action's answer) and `<name>` (the each: item). It is evaluated as the kernel
       does: body = item = the answer, `<name>` bound next to it. Also a `test`-only convention.
     - With `confirm:` the fixture's `confirmed` key is taken out of the body and bound as the confirm action's
       output, as the kernel does after the signature check. It must hold exactly that action's output names, and
       the action must be declared.
   - **Action fixture**: the answer. The kernel's `output` binding runs (`response`, the answer's fields; a field
     named `response` wins, as in `Call`). A fixture with an `http` key is an envelope `{"response": <answer>,
     "http": {"status", "headers", "links"}}` (0087 §2): `response` is the answer and `http` its metadata. `http`
     must have a 2xx `status`, lower-case header names with text values and no `set-cookie`, and `links` a map.
   - **Mail fetch** (0068): `<fetch action>.json` has `messages` (a list) and `cursor` (a text), and every message
     has each `item.<field>` the poll trigger of that action emits.
4. **Results against `expect.json`** (`{"<fixture file>": {"<name>": value}}`):
   - A key that names no fixture file fails (keys are file names).
   - Every emit and output is evaluated with the kernel's CEL. The kernel turns any failed expression into null;
     `test` is stricter, because a silent null in production is most often a typo:
     - an **absence error** (`no such key`, `undeclared reference`, `cannot read '<x>' of null`) fails, unless
       `expect.json` pins that name to `null` for that fixture: the pin documents an optional field, and the
       kernel emits null there;
     - **any other error** (a type error such as `data.id + 1` on a text, an index out of range, an unknown function)
       always fails, also when pinned to `null`.
     An optional field therefore needs one fixture where it is absent and pinned `null`; an optional field present in
     every fixture is not flagged.
   - A pinned name the trigger or action does not produce fails; a value that differs fails. Values compare as JSON
     (`1` and `1.0` are equal, `true` and `1` are not).
   - A YAML value that is not a text (`flag: false`) is skipped by the kernel's emit and output: it is reported as a
     failure (`not an expression`), since the name never reaches a flow.
5. **Requests**: each action (`actions:`, not `experimental.actions`) is rendered by the kernel's `Render` with
   placeholder values and nothing is sent: auth fields `auth.<field>` (secret fields a placeholder the kernel's own
   scrubber masks as `[redacted:<field>]`, Basic headers included), inputs by type (`1` for int and number types,
   `true` for check/bool, an RFC 3339 time for datetime, `{}` for json, else `input.<name>`), settings their defaults.
   The method, URL, headers and body are printed (signed headers too: their id and time change on every run). A
   request that does not render (a secret to an undeclared host, a relative URL, an unset required field) fails.
   Temporary, until 0082 (account hosts) is released: a `secret_host_refused` for an action whose URL host comes
   from an auth field (`https://{auth.shop_domain}/...`), in a connector that lists `experimental.hosts_needed`, is a
   warning: the connector already says it needs that kernel feature. Once 0082 merges this exception is removed and
   such hosts are checked against the declared account-host patterns.
   Mail actions print the server they would reach.
- `--fixture f` limits step 3 and 4 to that fixture file (steps 1, 2 and 5 still run). `-q` prints failures and the
  summary line only; `--json` prints an array, one object per folder: `{name, dir (absolute path), checks,
  failures: [text], warnings: [text], requests: [{action, method, url, headers, body, error}], fixtures: [{file, unit
  ("trigger <name>" or "action <name>"), events: [{values: {name: value}, errors: {name: text}}]}]}`. `fixtures` is
  what each fixture evaluated to (one event per output, or per for_each item).
- Output: `FAIL  <name>: <file>: <key> = <expr>: <reason>` lines, then `<name>: N checks, M failed`, the shape of
  `check_fixtures.py`, so CI logs read the same.

### 4. `pack`: a deterministic archive
- `pack <dir>` writes `<name>-<version>.tar.gz` (or `-o`): every regular file of the folder under `<name>/`, sorted
  by path, as file entries only (no directory entries), mode 0644, uid/gid 0, no owner names, mtime 1 Jan 2000 UTC,
  gzip at best compression with a header without name or time. The same folder packs to the same bytes with the same
  kernel build on any machine.
- The first entry is `<name>/rangka-connector.json`: `{"name", "version", "schema": "0.5", "files": [{"path",
  "size", "sha256"}]}` (paths relative to the folder, sorted).
- Refused (exit 1, nothing written): a folder whose connector does not validate (errors), a symlink or any file that
  is not regular, a file that looks like a secret (`.env`, `.env.*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.jks`,
  `id_rsa*`, `id_ed25519*`, `id_ecdsa*`, `.npmrc`, `.netrc`), a file whose content holds a private key (a PEM
  `PRIVATE KEY-----` marker, `BEGIN OPENSSH PRIVATE KEY`, or a PKCS#12 bundle: a DER SEQUENCE starting with the
  version INTEGER 3), an archive (`*.tar.gz`, `*.tgz`, `*.zip`: an older pack must not ship inside a new one), more
  than 2000 files or 50 MB. `.git`, `__pycache__` and `.DS_Store` are left out and noted.
- The output path may not lie inside the folder being packed (`pack .` run in the folder, with the default name, is
  refused with a message to use `-o ../<name>-<version>.tar.gz`): the next pack would read the archive back in.
- `--verify <file>` reads an archive back: the manifest comes first, every entry is a regular file under `<name>/`
  with a clean relative path (no `..`, no absolute path), each file's size and SHA-256 match the manifest, nothing is
  missing or extra, no entry is secret-looking by name, an archive, or holds a private key (the same content scan),
and the unpacked `connector.rk` validates and names the manifest's name and version. Exit 0 or 1.

### 5. Placement next to `import-openapi` (0078)
Both commands live under `rangka connector`. Branch `feat/connector-openapi` (0078) adds `case "connector"` to the
switch in `main.go` and `cmdConnector` in `cmd/rangka/connector.go`. This contract's commands are routed before that
switch by `connectorSDK` (`cmd/rangka/connector_sdk.go`), which takes `new`, `test`, `pack` and a bare or unknown
subcommand (the combined usage), and leaves `import-openapi` to the switch. The two branches touch different lines and
files, so they merge without a conflict in either order; until 0078 merges, `rangka connector import-openapi` reports
an unknown command. A later cleanup may fold both into one table.

The kernel side shares code with the runtime instead of copying it: `mapOutput` is a thin wrapper over
`MapOutputChecked`, and the webhook and poll `dispatch` walks a body with `Events` (for_each, then `EmitChecked`),
the functions `test` uses (`internal/connectors/fixtures.go`); they also return each expression's error.
`MapOutputChecked` already takes the `http` metadata (nil in `Call` until 0087 merges). Merging 0087 conflicts in two
places: `call.go`, where its `mapOutput(a, parsed, httpMeta)` becomes `out, _ := MapOutputChecked(a, parsed,
httpMeta)`, and `website/reference/contracts.md`, where both branches add a row after 0039 (keep both).

### 6. rangka-connectors
`tests/check_fixtures.py` can be replaced by `rangka connector test */` once the catalogue pins a release with this
contract. The differences found over the catalogue on 28 Nov 2026 are listed in the task report; each is a bug in the
Python checker, a fixture, or a connector that needs a kernel feature not released yet (0077, 0082 to 0087).

Checked on 28 Nov 2026: `feat/connector-openapi` merges into this branch without a conflict, builds, and both
`import-openapi` and `new`/`test`/`pack` run. `feat/connector-small-gaps` (0087) conflicts in `call.go` and in
`website/reference/contracts.md`, resolved as above; the runtime's and this branch's tests then pass.
- Follow-up when 0077 (RSA signing) merges: `test` gives an RSA `auth.sign.key` field a throwaway PEM key, so a
  request signed with `rsa-sha256` renders (today the placeholder is not PEM: `connector_key_invalid`).

## Out of scope
- `--live` (sending a real request with real keys): the owner's test in the Console does that (0033 §3).
- Publishing or signing archives; installing an archive into a site.
- Walking a whole catalogue in one call; shell globs do it.

## Consequences
- One evaluator: a fixture passes `rangka connector test` exactly when the kernel would emit or map those values.
- Kernel features a connector needs and the pinned release lacks show up as test failures instead of passing a
  Python model of them.
