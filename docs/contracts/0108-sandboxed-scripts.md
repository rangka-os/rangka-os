# 0108 Sandboxed scripts: one JavaScript runtime for the server and the form

Status: proposed (1 Dec 2026). Accepted only after the spike in §9 meets its targets.

- **Owner of the change:** rangka-os (`.rk` validator and its Python twin, a script runtime package, engine hooks,
  REST, tick, web app form).
- **Affects:**
  - rangka-apps: may ship scripts once the hook catalogue (`docs/kernel-hooks.md`) has no fitting Go hook.
  - rangka-ai: Zafdoz may draft scripts as change sets, for paid plans only.
- **Builds on:** 0002 (connectors), 0010 (row scope), 0014 (process canvas), 0021 (declarative stock moves), 0027
  (field visibility), 0040 (serverless kernel), 0107 (workflows).
- **Issue:** rangka-os/rangka-os#363. Follow-ups are #364 (server scripts) and #365 (form scripts).

## Context

- **Custom logic needs a kernel release.** It can only be a named Go hook compiled into the kernel (16 registrations
  today). A site that needs one validation, one computed value, one small endpoint or one nightly job beyond what
  `.rk`, flows, `stock:` (0021), connectors (0002) and workflows (0107) can declare must wait for that release.
- **Declaring stays the first path.** Scripts are the last way out, used only when declaring cannot work.
- **Who writes scripts.** The expected author is the assistant, drafting a change set that a person reviews. That needs
  paid credits; until then, partners write scripts by hand in the same format. Reviewers miss things, so the
  **sandbox, not the review, is the safety boundary**: a script that slips through review must still be unable to
  leak, bypass access or touch ledgers.
- **Constraints the runtime must fit:**
  - The kernel can run request-only (0040): nothing may outlive the request, and scheduled work runs inside the
    budget of `POST /_rangka/tick`.
  - The form must run the same validation offline and get the same answer as the server.

## Decision

### 1. Runtime

- **Engine.** Scripts are JavaScript (ES2023, with no module loader), run by **QuickJS compiled to WebAssembly**.
  - **Server:** the module runs under wazero (pure Go, no cgo). It is compiled once per process and cached.
  - **Browser:** the same `.wasm` file runs in a Web Worker.
- **Fresh instance per call.** Nothing carries over between runs, and no goroutine outlives the call.
- **No ambient authority.** The WASM instance gets no WASI filesystem, no network, no clock and no randomness. Its only
  imports are the `rk` host functions in §3. `rk.now()` and the seed behind `Math.random` are provided by the host
  (the request time and the run id), so a run is deterministic and replayable in tests.
- **One engine and one `.wasm` build on both sides.** This is why the runtime is QuickJS rather than goja on the
  server and the browser's own JS in the form: a validation runs identically in the form and on the server.

### 2. Files and the manifest

A script is two files in an app or the site's company module:

```
scripts/cek_tanggal_kirim.js
scripts/cek_tanggal_kirim.rk
```

```yaml
script: cek_tanggal_kirim
model: sales_order          # required except for api and schedule
on: validate                # before_save | validate | after_save | after_submit | after_cancel | api | schedule
runs: [form, server]        # validate and before_save only; default [server]
async: false                # after_* only; true = queued through tick (§6)
run_as: script_rekap        # required for api and schedule; refused elsewhere
schedule: "0 2 * * *"       # schedule only; same syntax as flow schedules
limits: { cpu_ms: 200, memory_mb: 16 }   # optional; may only lower the kernel limits in §5
```

The `.js` file defines one function named after `on`:

```js
function validate(doc, ctx) {
  if (doc.tgl_kirim < doc.tgl_pesan && !rk.get("customer", doc.customer).vip) {
    return { error: "Tanggal kirim harus sesudah tanggal pesan.", field: "tgl_kirim" };
  }
}
```

| `on` | Gets | Returns |
|---|---|---|
| `before_save` | the record about to be saved | a patch of field values, or `{error, field}` |
| `validate` | the record as it will be saved | nothing, or `{error, field}` (or a list of them) |
| `after_save`, `after_submit`, `after_cancel` | the saved record and `ctx.before` | nothing |
| `api` | the parsed JSON body | a JSON value |
| `schedule` | nothing | nothing |

**Change sets.** Adding, changing or removing a script, its manifest, or its enabled state is a **high-risk** change
set. The script's version is the hash of both files, recorded in the change set, so a rollback is the previous change
set.

**Validator rules (Go and Python alike, with `make compare-python` identical):**

- The manifest keys and the `on`/`runs`/`async`/`run_as` combinations are valid.
- The `.js` parses (the validator ships the same QuickJS build, or a parser that agrees with it on the test corpus).
- A `runs: [form, server]` script calls only the shared API in §3.
- `run_as` names a role that exists and that holds neither owner nor head-office standing, nor members or secrets
  rights.
- A script may not have the same name as a Go hook.
- `before_save` patches and the `api` path are checked when the script runs, not by the validator.

### 3. What a script can call

Every call goes through the engine as the script's identity (§4). A script never sees SQL, a connection, a secret, a
session or a token.

| Call | Server | Form | Notes |
|---|---|---|---|
| `rk.get(model, name)` | ✓ | ✓ | Read grant, row scope (0010) and field visibility (0027). A hidden field is absent. Offline, the form reads its local cache. |
| `rk.find(model, filter, {fields, limit, order})` | ✓ | ✓ | Same checks. `filter` is CEL, with the 0088 budget. `limit` is at most 200. |
| `rk.now()`, `rk.user()`, `rk.org()` | ✓ | ✓ | Provided by the host. |
| `rk.create(model, values)` | ✓ | — | A full engine create, with its rules, validation and permissions, in the same transaction. |
| `rk.update(model, name, values)` | ✓ | — | A full engine update. It refuses submitted records and workflow fields (0107 §2). |
| `rk.transition(model, name, transition, values)` | ✓ | — | Runs `auto: true` transitions only (0107 §5). |
| `rk.notify(to, title, body)` | ✓ | — | Goes through the kernel notice path and its budgets (0066). |
| `rk.connector(name, op, args)` | after_*, api, schedule | — | Only declared connectors (0002). The egress policy, the 30 s timeout, the 1 MiB cap and secret scrubbing all apply. |
| `rk.log(...)`, `console.log(...)` | ✓ | ✓ | Goes to the run log (§7). In the form, it goes to the developer console only. |
| `form.set`, `form.hide`, `form.require`, `form.readonly`, `form.options`, `form.message` | — | ✓ | They can only narrow: they cannot show a field that permissions hide, or make a read-only field writable. |

Things a script can never do:

- run SQL;
- submit, cancel or amend;
- write a ledger or stock entry directly (posting stays with the lifecycle and `stock:`);
- write a workflow field;
- read or write another org;
- run code it builds at runtime (`eval` and `Function` are removed from the realm);
- start timers that outlive the call.

**Form scripts are never trusted.** The server enforces every rule again. A form script is a convenience for the
person typing.

**`runs: [form, server]`** runs the same function in both places. When the form's offline cache is stale and the
answers differ, the server's answer wins, and the form shows its refusal on save.

**`api` scripts** are mounted at `POST /api/v1/m/{name}`.

- The caller must be signed in and hold the `call` right on the script. That is a new grant
  `{role, call: [<script>]}` in `system.rk`.
- The request body is at most 256 KiB and the response at most 1 MiB.
- A scope-limited token gets `403 scope_limited`.

### 4. Identity

- **Event scripts** (`before_save` to `after_cancel`) run as **the person or token whose action triggered them**. They
  cannot read or write more than that person can.
- **`api` and `schedule` scripts** run as their **`run_as` role**: a normal role with normal grants, shown to the
  reviewer in the change set. The run's actor is recorded as `script:<name> (run_as <role>)`. For `api`, the caller's
  e-mail is recorded beside it.
- **Async `after_*` runs** (§6) run as the person who triggered them. If that person was removed in between, the run
  fails with `actor_gone`.

### 5. Limits

These are the kernel limits. A manifest may lower them, never raise them.

| Kind | CPU | Memory | `rk.*` calls | Rows read |
|---|---|---|---|---|
| `before_save`, `validate` | 200 ms | 16 MB | 50 | 2,000 |
| `after_*` | 1 s | 32 MB | 200 | 10,000 |
| `api` | 2 s | 32 MB | 200 | 10,000 |
| `schedule` | 10 s, taken from the tick budget | 64 MB | 1,000 | 50,000 |
| form, per event | 100 ms | 16 MB | 20 | 1,000 |

- **CPU** is enforced by wazero's interrupt, and on the browser side by terminating the Worker. It counts script time,
  not time spent inside `rk.*` calls. Calls have their own engine limits, and the request deadline still bounds wall
  time.
- **Memory** is enforced by the instance's page limit.
- Exceeding any limit ends the run with `script_limit {kind}`.

The spike (§9) sets the final numbers. A change to them is an amendment to this contract.

### 6. Failure

- **Synchronous runs fail closed.** `before_save`, `validate` and sync `after_*` either end in an error the script
  returned, or throw, or hit a limit.
  - The answer is `422 script_failed {script, message, field?, line?}`.
  - The whole transaction rolls back, including the triggering save or submit.
- **Async runs.** `async: true` (`after_*` only) writes a queue row in the triggering transaction, and the next
  `/_rangka/tick` runs it. Ticks also run `schedule` scripts.
  - Delivery is at least once, with retries and backoff: 1 min, 10 min, 1 h, then give up.
  - Giving up raises a notice to the owner.
  - Each run gets a stable `ctx.run_id` so the script can be idempotent.
  - A run never outlives its tick.
- **Disable switch.** The owner can disable one script from its page without a change set. That is audited, and the
  script is skipped from the next call on (a disabled `validate` no longer refuses saves).
  - Enabling it again needs a change set, like any script change.
  - A script that hits `script_limit` or throws on more than 50% of 20 consecutive runs raises an owner notice that
    suggests disabling it. The kernel never disables a script on its own.

### 7. Logs

`rk_script_runs` (RLS per org) keeps:

- the script and its version hash;
- the trigger (event, record, API caller, schedule) and the identity;
- start time, CPU time, peak memory and the number of `rk.*` calls;
- the outcome, and the error with its line.

`console.log` output is kept up to 16 KiB per run. Connector secret scrubbing (0002) runs over logs and errors.

- **Retention:** 14 days.
- **Readers:** owner and head office, on the script's page and through `GET /api/v1/scripts/{name}/runs`.
- **Form runs** are not logged to the server.

### 8. Pooling and request-only mode

- **Pooling (0040).** A script holds no connection of its own. Its `rk.*` calls use the request's transaction and keep
  0040's rules: transaction-scoped locks and `set_config(…, true)`.
- **Request-only mode.** The compiled module cache is per process and is rebuilt on a cold start. The spike measures
  that cost.

### 9. Spike: the condition for acceptance

The spike is a throwaway branch with QuickJS-WASM under wazero, three host functions (`rk.get`, `rk.find`,
`rk.log`) and the browser Worker. It is accepted when it reports these numbers:

| Measure | Target |
|---|---|
| Instantiate per call, cached module | < 2 ms p50, < 5 ms p99 |
| Cold compile on process start | < 300 ms |
| Typical validate (10 field reads, 1 `rk.get`) | < 3 ms end to end |
| `rk.find` of 100 rows, marshalled into the script | < 5 ms over the engine call itself |
| Memory per instance | < 8 MB resident at the 16 MB limit |
| Browser `.wasm` | < 1 MB gzip; first run < 150 ms on a mid-range phone |
| 50 concurrent calls in request-only mode | no error, p99 < 3× p50 |
| Limits | a busy loop is cut at its CPU limit ±20 ms; an allocation loop is cut at its memory limit |

If QuickJS-WASM misses the targets, the spike reports by how much. The fallback is decided by amending this
contract, not inside #364.

## Consequences

- Sites gain custom logic without a kernel release. Every script is a reviewed, versioned, high-risk change set that
  the owner can switch off.
- The kernel gains a WASM runtime dependency (wazero) and ships a QuickJS `.wasm` in both the kernel and the web
  app.
- Declaring stays first. The hook catalogue and the assistant should prefer `.rk`, flows, `stock:` and workflows, and
  use a script only when none fits.

## Tests (for #364 and #365)

- **Go:**
  - each `on` kind;
  - identity (an event script cannot read past its user; `run_as` grants);
  - every forbidden capability refused (SQL, submit, ledger, workflow field, other org, `eval`);
  - each limit cut;
  - fail-closed rollback;
  - async retry, give-up and idempotency;
  - the disable switch;
  - secret scrubbing in logs;
  - `api` auth and size caps.
- **Python twin:** the validator cases.
- **Web:** the form API narrows only; the Worker has no `fetch`, storage or token; offline validate matches the server
  on the shared corpus.
- **Playwright:** a `runs: [form, server]` validate showing the error while typing and the same refusal on save.

## Later

- Shared libraries between scripts, and npm imports.
- An interactive debugger, and replaying a logged run.
- Scripts that draw their own UI.
