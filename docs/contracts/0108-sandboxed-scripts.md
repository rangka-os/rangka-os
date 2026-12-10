# 0108 Sandboxed scripts: one JavaScript runtime for the server and the form

Status: accepted, as built for the server (10 Dec 2026, #364) and for the form (10 Dec 2026, #365). The spike in §9
ran on 1 Dec 2026 and missed its targets (`0108-spike-report.md`). The owner decided on 1 Dec 2026: A1 (a custom
quickjs-ng build) is accepted as a prerequisite for #364, and A6 takes the `rk.tz()` route. The custom build re-ran §9
(`0108-custom-build-report.md`, 3 Dec 2026); the owner relaxed the `rk.find` row and made the production-class machine
and the real phone a pre-release gate. The three points the owner left open (A7, A3, the meaning of "50 concurrent
calls") were decided while building #364, on the evidence of the reports; see "As built (#364)". The form side, with
the form events the issue asks for, is in "As built (#365)". The pre-release gate is not passed: it needs the
production-class machine and the real phone.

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
                            # | form_load | form_change | form_button (the form only; as built for #365)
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

- **CPU** is enforced on the server in two layers (A1):
  - the build's interrupt handler cuts at the budget;
  - wazero's context check is the hard backstop. It is always on. Its watchdog fires at the earlier of the budget +
    20 ms of script time and the request deadline, and wazero closes the instance at its next function-entry or loop
    check. A run is therefore stopped by the budget + 20 ms plus that check's latency, not exactly at + 20 ms. On a
    loaded 4-core machine, native work was stopped within the budget + 48 ms (148 ms on a 100 ms budget, at 64 MB).

  After the run, the result is copied out and decoded on the script clock, capped at 1 MiB. A result that comes back
  past the deadline or past the budget + 20 ms is discarded, and the run fails. On the browser side, the handler cuts inside the Worker and the page's watchdog terminates it (A5). CPU
  counts script time, not time spent inside the `rk.*` host functions themselves (A2). Calls have their own engine
  limits, and the request deadline still bounds wall time.
- **Memory** is enforced by `JS_SetMemoryLimit` inside the instance's page limit.
- **`rk.*` calls** count every call, `rk.log` and `console.log` included. The call past the limit ends the run.
- **Payload and source caps** (proposed from the custom-build review; §5 had none):
  - the JSON arguments of one `rk.*` call: at most 64 KiB;
  - the JSON reply of one call: at most 1 MiB, the same as the `api` response and the connector cap;
  - a host error message handed to the script is cut to 1 KiB;
  - a script file: at most 256 KiB of source.

  Exceeding one ends the run with `script_limit {kind: payload}` or `script_limit {kind: source}`.
- **Recursion depth** is a fixed stack, not a frame count. It allows about 150 to 800 JS frames, depending on the
  path:
  - plain recursion: about 800;
  - a function with 60 locals: about 330;
  - through `map`, `forEach` or `reduce` callbacks: about 250;
  - through a `sort` comparator: about 160.

  Beyond that the script gets a catchable `RangeError`, the same on both sides.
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
| `rk.find` of 100 rows, marshalled into the script | < 10 ms over the engine call itself (relaxed from 5 ms by the owner on 3 Dec 2026, because the A1 backstop stays on) |
| Memory per instance | < 8 MB resident at the 16 MB limit |
| Browser `.wasm` | < 1 MB gzip; first run < 150 ms on a mid-range phone |
| 50 concurrent calls in request-only mode | no error, p99 < 3× p50, measured as an open loop below saturation: arrivals at a fixed rate stated in the test (400/s), latency from each scheduled arrival (decided 10 Dec 2026) |
| Limits | a busy loop is cut at its CPU limit ±20 ms; an allocation loop is cut at its memory limit |

If QuickJS-WASM misses the targets, the spike reports by how much. The fallback is decided by amending this
contract, not inside #364.

**Pre-release gate (owner, 3 Dec 2026).** Two runs from the A1 acceptance re-run could not be done on the spike
machine, and they are not waived. They are a gate before the scripts feature is released:
- the §9 table on one production-class machine;
- the browser first run on one real mid-range phone over a throttled network.

## Amendment from the spike

**Decided by the owner (1 Dec 2026):**
- **A1 accepted.** A custom quickjs-ng WASI build is a prerequisite for #364.
- **A6: `rk.tz()`.** The engine stays on UTC and scripts get the org's zone from one host call.
- **Not adopted for now:** `script_limit {kind: wall}`, the `reads:` manifest key, the form warm-up call, and a
  16 MB memory maximum declared in the browser `.wasm`. They stay below as notes and may come back with #364 or #365.

**Decided by the owner (3 Dec 2026), after the custom-build review:**
- **`rk.find` target relaxed** from 5 ms to about 10 ms over the engine call (§9), because the A1 backstop stays on.
- **Production-class machine and real phone runs** are a pre-release gate for the scripts feature, not waived (§9).
- **Left open then, decided while building #364 (10 Dec 2026):** CPU budgets under the permanent backstop slowdown
  (A7: unchanged), the disk cache as a deploy requirement (A3: recommended, not required) and what "50 concurrent
  calls" means in §9 (an open loop below saturation, at a stated arrival rate). See "As built (#364)".

The rest of this section records the evidence and the reasoning; A2–A5 and A7 stand as written.

Every item below is a **proposal for the owner to accept, change or reject**. None of it is decided. The evidence is
in `0108-spike-report.md` (i5-6500, 4 cores, Go 1.27.4, wazero v1.12.0, Chromium 148, the prebuilt `qjs.wasm` from
fastschema/qjs v0.0.6). The sandbox held, with the workarounds and gaps listed in the report: a source scan keeps
`eval` out, deep recursion traps instead of throwing, and the browser has no CPU or memory cut. The cost of wazero's
interrupt, the only way to cut the prebuilt build, explains the instantiate and validate misses (measured) and
probably part of the `rk.find` miss (unmeasured). Cold compile, browser first run and concurrency have other causes,
covered in A3, A4 and A5.

### A1. A custom quickjs-ng WASI build is a prerequisite for #364

- **What the build must have:**
  - a pinned quickjs-ng commit, built with wasi-sdk, recorded in the repository with its licence (MIT);
  - no `qjs:std`, `qjs:os` or `qjs:bjson` modules and no std helpers, so `import()` reaches nothing and no source scan
    is needed;
  - a working stack limit (stack-first layout), so deep recursion throws a catchable `RangeError` with a line;
  - an exported interrupt handler: quickjs-ng's `JS_SetInterruptHandler`, calling a host import (for example
    `env.rk_interrupt`) that returns 1 when the script's CPU budget is spent **or the request context is done**.
    This handler gives the normal, clean cut. It is not enough on its own. quickjs-ng polls it every 10,000 jumps
    and calls, not per unit of work, so a fast built-in inside a loop ran for seconds to minutes past both the budget
    and the request deadline in the custom-build review: a compare of two 5 MB strings ran 98 s, and a typed-array
    `fill` ran 3.8 s. So wazero keeps `WithCloseOnContextDone(true)`. That hard backstop is always compiled in:
    - the run's context is cancelled at the earlier of the budget + 20 ms of script time and the request deadline;
    - wazero then closes the instance at its next function-entry or loop check;
    - after the run, a result that comes back past either limit is discarded.

    Inside a host call, the call's own `ctx` does the cut (A2), and the budget watchdog waits until the call returns.
    The backstop's cost is measured in `0108-custom-build-report.md`;
  - a real `InternalError` on out-of-memory, instead of `out of memory` text or a bare `null`;
  - a declared memory maximum of 16 MB for the browser copy, if the same file can carry it (see A5);
  - nothing in the realm beyond ECMAScript built-ins, `rk` and `console` (drop `SharedArrayBuffer`,
    `queueMicrotask`, `performance` and `DOMException` unless a reason appears).
- **Effort (estimate, not measured):** 2 to 3 days to build and wire it, plus 1 day to re-run §9. The interrupt
  handler alone was estimated at half a day to a day. This estimate is higher because it covers the whole build, not
  only the handler: pinning and auditing a quickjs-ng commit, a wasi-sdk build pipeline we own, the stack-first layout
  and limit, removing the std modules and trimming the realm, the out-of-memory error, and a reproducible build in
  CI.
- **Expected effect (unmeasured):** with the interrupt off, the spike measured instantiate at 1.8 to 2.1 ms, typical
  validate at 2.2 ms and tight loops 6.8x faster than with it on. The handler's own cost is not known.
- **Acceptance re-run.** The same §9 table, on the same machine and on one production-class machine, with the custom
  build and the A2 to A5 rules in place:
  - instantiate < 2 ms p50 and < 5 ms p99;
  - cold compile < 300 ms with the disk cache from A3, and the empty-cache figure reported beside it;
  - typical validate < 3 ms;
  - `rk.find` of 100 rows < 10 ms over the engine call (relaxed from 5 ms, 3 Dec 2026);
  - memory per instance, reported idle and filled (see A7);
  - browser first run < 150 ms at 4x, and on one real mid-range phone over a throttled network;
  - 50 concurrent calls in an open loop, after the profile in A4;
  - limit cuts on both sides, including a CPU cut in the Worker through the handler;
  - the parity corpus identical on both sides.

  The production-class machine and the real phone are a pre-release gate (§9), not waived.

  Instantiate is expected to land near the 2 ms target, not clearly under it. If the re-run still misses there, the
  next proposal is a lower target or a prelude built into the C init, decided then.

### A2. CPU counts script time only; host time is bounded by the request

- **Rule.** The CPU limit counts time inside the script. Time inside `rk.*` calls does not count. With the A1 handler,
  script time is `now - start - host_time`, where the host adds up the time of each `rk.*` host function.
  Go-side work the script causes, such as decoding its arguments, encoding the reply and building an error reply,
  counts as script time. Only the host function itself is excluded. Otherwise a loop of large arguments runs on
  uncounted time.
- **Host calls take `ctx`.** Every `rk.*` host function receives the request context and passes it to Postgres,
  connectors and anything else that can block. The spike proved this works: a 300 ms host call under a 100 ms
  deadline returned after 101 ms, and the next call ran normally. A host function without `ctx` could not be
  interrupted (306 ms). Production host functions must all take `ctx`.
- **What bounds host time instead:**
  - each call's own engine limits (the 0088 CEL budget, `limit` at most 200, the connector 30 s timeout and 1 MiB cap);
  - the `rk.*` call count and rows-read limits in §5;
  - the request deadline (for `schedule`, the tick budget). It ends the run in both places: inside a host call
    through the call's `ctx`, and inside script code through the A1 interrupt handler, which returns 1 once the
    request context is done.
    **Proposal:** a run cut this way ends with a new `script_limit {kind: wall}`, so the log tells it apart from a
    CPU cut.
- **Known limit of "script time".** Go cannot read a goroutine's own CPU time, so time a call spends waiting for a
  core still counts as script time. At 50 callers on 4 cores and a 200 ms limit, 2% of calls were cut this way. A4's
  concurrency bound is the proposed answer: wait for a slot before the run starts, outside the timer.

### A3. Cold start needs an on-disk compilation cache in request-only mode

- **Rule.** The kernel uses wazero's on-disk compilation cache. In request-only mode (0040) the cache directory must be
  writable and survive between invocations, and the deploy image is warmed at build time so a fresh container
  starts with it.
- **Evidence.** In-memory only, a cold compile took 0.79 s (2.6x the target). From a warm disk cache it took 0.25 s
  (0.24 to 0.26), inside the 300 ms target with 20% margin.
- **Open point.** A platform that gives no surviving directory pays the 0.7 to 0.8 s on every cold start. §8 should
  name which platforms provide one.

### A4. Concurrency is not understood yet; profile before setting limits

- **Finding.** 50 concurrent calls had no errors at a 5 s limit, but p99/p50 was 124x in a closed loop and about 5x
  in an open loop below saturation. Four cores gave 2.3x the throughput of one, so something is serialised. GC is not
  the main cause on one `GOGC=400` run. Page faults and zeroing of linear memory, and wazero's internal locks, are
  suspects. **None of this was profiled.**
- **Action item.** Before #364 sets any per-process limit, take mutex, block and CPU profiles of the open-loop
  benchmark, with the custom build.
- **Then (proposal).** Bound in-flight script runs per process with a semaphore sized from the profile, likely near
  the core count. A run waits for a slot before its CPU timer starts. The wait counts against the request deadline
  only. No number is proposed until the profile exists.
- **Proposed number (custom-build review).** The bound lives inside the script runtime, not in its callers:
  - in-flight runs per process = GOMAXPROCS − 1, at least 1, which leaves one core for the rest of the process;
  - a waiter gives up when its request context is done;
  - the slot is held until the wasm call has returned and the instance is closed.

  Measured with absolute latencies in `0108-custom-build-report.md`.
- **Memory planning.** A script that fills a 16 MB limit held 24.7 to 30 MB RSS (33 MB with the custom build), so the
  bound above also caps memory. Plan for the largest limit, not 16 MB: `api` and `after_*` run at 32 MB and
  `schedule` at 64 MB. That is roughly 2x the limit in RSS, so about 130 MB per slot in the worst case.

### A5. The browser enforces its budget with a watchdog

- **What the browser has.** With the prebuilt build, the Worker has no CPU cut and no memory cut except
  `worker.terminate()`, which returns at once while the page stays responsive. A browser cannot impose a memory
  maximum on a module that declares none.
- **Rule.** The form runs scripts in a dedicated Worker, never on the UI thread. A watchdog on the page terminates the
  Worker when the form budget (§5) runs out, reports `script_limit {kind: cpu}`, and starts a new Worker for the next
  event. This stays even after the A1 handler gives the Worker its own CPU cut, as the backstop for anything the
  handler misses.
- **Memory.** If the A1 build can declare a 16 MB maximum and still serve the server's other limits, the form gets a
  real memory cut. Otherwise the form has no memory limit and relies on the watchdog and on the server enforcing
  every rule again (§3). That gap is accepted only if the owner agrees.
- **First run.** The first run (fetch, compile, first validate) measured 53.6 ms at 1x and 161.9 ms at 4x CPU
  throttle. The 4x figure is a lower bound for a phone: Chromium cannot throttle a Worker, so it ran on the page
  thread, and fetch, gunzip and compile were not slowed. The first validate (instantiate, prelude and script) is the
  largest part.
  - **Proposal:** load the module and run one empty warm-up call when the form opens, outside any script's budget.
    The 100 ms form budget then covers one script run with its fresh instance: a typical validate measured 1.7 to
    2.2 ms at 1x and 6.4 to 7.1 ms at 4x (p50, whole run), of which instantiate and prelude were 1.4 ms and 5.3 ms.
- **`rk.get` and `rk.find` need prefetched data.** A host call must return inside the wasm call, and a `postMessage`
  reply is asynchronous. Before a run, the form hands the Worker the records the script may read: from the offline
  cache, plus records named by fields on the form.
  - **Proposal:** the manifest of a `runs: [form, server]` script declares what it reads, for example
    `reads: [customer]`, so the form knows what to prefetch. A read of anything not prefetched throws in the form,
    and the server's answer decides on save (§3). This is a new manifest key and needs a validator rule.
- **Field order (proposal).** Both hosts hand records to the script in one fixed order, the model's field order, so
  `Object.keys` agrees on both sides.

### A6. Dates are UTC inside scripts; local dates need a decision

- **Finding.** The module gets no environment, so `new Date().getHours()`, `toString()`, `getTimezoneOffset()` and
  `toLocaleString()` give UTC on both sides, even when the server and the browser run in Asia/Jakarta. Server and
  form agree, but a script that reads hours or "today" gets a UTC answer.
- **Decided (1 Dec 2026).** Keep the engine on UTC, which keeps server and form identical, and add one host call:
  - `rk.tz()` returns `{name, offset_minutes}` for the org's zone (not the browser's), fixed at the start of the run
    so replays agree. Scripts that need a local date shift by `offset_minutes`;
  - date fields arrive as ISO strings (`"2026-12-01"`), so comparing two dates, like the §2 example, needs no zone at
    all. This is assumed from how records are serialised; the spike did not test date fields.
- **Alternatives for the owner.** Give the engine the org's offset so local `Date` methods use it (needs a custom
  build hook, and DST zones need more than an offset); or leave UTC and document it, with no host call.

### A7. §5 limit numbers: unchanged

The spike gives no reason to move a §5 number. It does give reasons to clarify how they are counted:

- **CPU limits stay for now.** A typical validate took 4.3 ms against a 200 ms limit, and the cut landed within 5 ms
  of a 50 ms limit. Tight loops ran 6.8x slower under the prebuilt build's interrupt, and the A1 build was expected
  to remove that cost.
  - **Amended after the custom-build review.** It does not remove the cost. The A1 hard backstop keeps wazero's
    context check on, and that check is the cost: with the custom build, tight loops are still 7.0x slower than
    handler-only (1.60 s against 0.23 s for 2M iterations), and a typical validate is about 2.2x slower (2.0 ms
    against 0.9 ms). The slowdown is permanent while the backstop stays.
  - Whether to raise any CPU budget to buy back the work per millisecond is an **open owner decision**. The numbers
    above are unchanged until then. A typical validate still leaves about 100x margin under 200 ms.
- **Memory limits stay.** A 16 MB instance held a 20,000-row `rk.find` result, far above the 200-row cap, and an
  allocation loop was cut at the page limit. The RSS cost (24.7 to 30 MB at a filled 16 MB) bears on A4's concurrency
  bound, not on the limit.
- **`rk.*` calls and rows read stay.** Nothing in the spike measured them.
- **Form, per event, 100 ms stays,** counted per A5: one run after the warm-up, not the first module load.
- **Clarifications proposed for §5:**
  - CPU counts script time as A2 defines it, and a run cut by the request deadline ends with
    `script_limit {kind: wall}`;
  - the form's memory limit applies only if A5's declared maximum works;
  - the §9 memory row is read as idle or typical resident memory per instance, with the filled figure reported for
    capacity planning.

## As built (#364, 10 Dec 2026)

### The three open owner points

- **A7, CPU budgets: they stay as in §5** (200 ms, 1 s, 2 s, 10 s; form 100 ms). The backstop makes tight loops about
  7x slower, but the work scripts are for is small: a typical validate takes 2.0 ms against 200 ms (100x margin), an
  api call with a 100-row `rk.find` about 11 ms against 2 s. Raising budgets would only let a runaway script hold a
  save longer. A change stays an amendment.
- **A3, the disk compilation cache: recommended, not required.** The kernel uses `RANGKA_SCRIPT_CACHE`, else the user
  cache directory (`<cache>/rangka/scripts`). When neither can be created and written, it compiles in memory, pays the
  measured cold cost (about 0.6 s, once per process, on the first script run, since the runtime is built lazily and a
  site without scripts never pays it) and logs it once. A deploy that keeps a surviving directory (and warms it at
  image build) gets about 24 ms. A platform without one works, just slower on a cold start.
- **§9, "50 concurrent calls": an open loop below saturation, with the arrival rate stated in the test.** A closed loop
  of 50 callers over a bound of GOMAXPROCS − 1 slots measures queueing (Little's law), not the runtime.
  `TestOpenLoop400` and `BenchmarkOpenLoop` send arrivals at fixed rates (200, 400, 700/s), latency from the scheduled
  arrival; the gate row is the 400/s one. It is part of the pre-release gate on the production-class machine.

### Decisions made while building (owner unavailable)

1. **Packages.** `kernel/internal/jsrt` is the runtime (the A1 build, its `qjsbuild/`, `make check-rkqjs` and the
   `rkqjs-build` CI job); it knows nothing of records. `engine/scripts.go` and `scripts_host.go` are the server host;
   `meta/script.go` the manifest. The spike package is not used. The pieces #365 reuses are the `.wasm` (one file, a
   server realm and a form realm chosen at `rk_init`), the op numbers of the host calls, `jsrt.Run`/`Check`, the
   parity corpus (`jsrt/testdata/validate_corpus.json`) and `meta.ScriptLexCheck`.
2. **Glue.** Every `rk.*` and `form.*` call is one generic host call carrying its arguments as JSON; the host decides
   everything. The handler gets `(arg, ctx)`; `rk_check` compiles without running. The realm keeps the A1 trims.
3. **Validators.** The `.js` check is a lexical one, identical in Go and Python (unterminated strings, templates,
   comments, regular expressions, unbalanced brackets, static `import`/`export`), plus the handler rule (a top-level
   `function <on>(`, not async or a generator) and the call rules. A grammar error it cannot see is caught by the
   kernel's own QuickJS compile in change-set validation (`script_compile`) and at run time; `jsrt`'s
   `TestValidatorLexerAgreesWithQuickJS` holds the two to the corpus. Codes: `name_mismatch`, `script_name` (unique in
   the site), `script_on`, `script_model`, `script_run_as`, `script_limits`, `script_schedule`, `script_source`,
   `script_handler`, `script_call`, `script_grant`. A script name never meets a Go hook's: hook names all have a dot,
   the schema forbids one in a script name.
4. **Call grants** live in `system.rk` as `scripts: {grants: [{role, call: [script]}]}` (only api scripts may be named).
5. **Which writes run event scripts:** a person's or a token's own writes only. Writes of flows, Go hooks, the kernel
   (system actors) and scripts start no scripts, so scripts cannot recurse and never run with unbounded rights.
6. **Where they run.** `before_save` on create and update, after the record is prepared and its grant checked, before
   the declared checks; its patch is re-authorized. `validate` after the declared checks passed, on create, update and
   submit (a submit saves the document). `after_*` after the record flows. Records reach scripts as the identity reads
   them (hidden fields absent), keys in alphabetical order (the A5 field-order proposal is replaced by this; the form
   must hand records the same way).
7. **A `before_save` patch** may set only the model's own non-table fields that are not system keys, the workflow
   field, read-only, computed, money twins or locked for the person.
8. **Failure shape.** 422 `script_failed` with `script`, `message`, and `field`, `line`, `limit` and `errors` (one
   `{field, code, message}` per field) when known. A refusal the script returns is outcome `ok` in the log; a throw is
   `failed`, a limit `limit`. The 50%-of-20 notice (`kernel.script.failing`, once a day) counts throws and limits only.
   `script_limit {kind: wall}` stays out (owner, 1 Dec): a run the request deadline ends is `failed`, "the request
   ended".
9. **Writes fail closed.** A refused `rk.create`, `rk.update`, `rk.transition` or `rk.notify` ends the run where it
   happens (`jsrt.Fatal`): a script cannot catch it and commit half a write. Read errors and connector errors are
   catchable. `rk.get` answers `null` for a record that does not exist or the identity may not read.
10. **Forbidden capabilities.** Ledger and stock rows are `append_only` models; submit, cancel and amend are refused as
    `docstatus`, `amended_from` and `name` in values and as transitions that move docstatus; a submitted record is not
    updated; the record being saved is not written through `rk.update` from `before_save` or `validate`. A
    `runs: [form, server]` script is refused every server-only call at run time too, whatever spelling reached it.
11. **Calls.** `rk.find(model, filter, {fields, limit, order})`, limit default 50, at most 200; rows read are the rows
    handed to the script (`rk.get` counts 1). `rk.notify(to, title, body)`: `to` is `owner`, a role, an e-mail or a
    list; kind `app.<unit>.<script>` or `site.<script>`; at most 20 per run; about the record for an event script.
    `rk.connector` refuses in a preview. `rk.now()` is ISO UTC, `rk.user()` `{id, name, roles, outlets, caller?}`,
    `rk.org()` `{id}`, `rk.tz()` `{name, offset_minutes}` of `config.timezone` (else `scheduler.timezone`).
12. **Async and schedule runs** are `script` jobs. Async: four attempts, waits 1 min, 10 min, 1 h, `ctx.run_id` =
    `job_<id>`, the person reloaded from membership with their current roles (`actor_gone` when gone), the last failure
    raises `kernel.script.gave_up`. A disabled, removed or changed-kind script is skipped. Schedule: from the
    scheduler next to flow schedules, one attempt per slot, CPU at most what is left of the tick, never past it.
13. **Disable switch** per organisation (`rk_script_state`), owner signed in with a browser session, audited
    `script.disabled`; an applied change set that touches either file of the script clears it in its organisation
    (every organisation for an installation-wide one), audited `script.enabled`.
14. **Logs.** `rk_script_runs` (RLS, carried by backups like `rk_errors`), written after the unit of work on its own
    connection, so a rolled-back run is logged; peak memory is the instance's linear memory at the end (it never
    shrinks); scrubbing is the scrubbers of the connectors the run called, then the kernel's redaction (registered
    secrets, credentials, e-mail addresses), over the log, the error and the error that leaves. Pruned after 14 days by
    the chores (the tick in request-only mode).
15. **API.** `POST /api/v1/m/{name}`; `GET /api/v1/scripts`, `/scripts/{name}` (with code), `/scripts/{name}/runs`;
    `POST /scripts/{name}/disable`; MCP `rangka_scripts`; the OpenAPI document lists the api scripts a caller may call.
    Scope-limited means a scoped API token, an integration key, an OAuth or assistant token.
16. **Memory tiers.** The page limit is the tier (16, 32 or 64 MB); a lower manifest limit is the JS heap limit inside
    it, so at most three compiled modules exist.
17. **Change sets.** Script paths are layer 4 (site) or 5 (units) and always high risk; a script's `.js` is replaced
    whole (no `patch` op); `GET /api/v1/files` serves a script's code so the propose dialog and the assistant can read it.

### This machine's §9 numbers (not the gate)

i5-6500, 4 cores, load average 3–6, Go 1.27.4, wazero v1.12.0, the production build (sha256 `6fbdfc83…`):

| Measure | Target | Here | |
|---|---|---|---|
| Instantiate, cached module | < 2 ms p50, < 5 ms p99 | mean 1.74–2.41 ms; latency run p50 1.68–2.03 ms, p99 4.45–16.4 ms | p50 at the line, p99 over in 2 of 3 runs |
| Cold compile | < 300 ms | 603–631 ms in memory; 23–24 ms warm disk cache; 78–153 ms cache evicted | with the disk cache |
| Typical validate | < 3 ms | 2.00–2.02 ms | pass |
| `rk.find` 100 rows over the engine call | ~10 ms | 11.0–11.9 − 1.8 = 9.2–10.1 ms | at the line |
| Memory per instance | < 8 MB idle | 0.85 MB RSS idle; 30.7 MB filled to 16 MB | idle pass |
| 50 concurrent, open loop 400/s | no error, p99 < 3× p50 | 0 errors; p99/p50 3.22 (benchmark), 4.78 (test, max 5 in flight) | over |
| Busy loop cut | ±20 ms | median deviation 1.7–3.6 ms | pass |

The pre-release gate stays: the §9 table on a production-class machine and the browser first run on a real phone.

## As built (#365, 10 Dec 2026)

The web app runs a model's form scripts in a dedicated Worker, on the same `rkqjs.wasm` the kernel runs:
`web/app/formscripts-core.js` (the browser host: the WASI stubs, `rk_init`/`rk_run` and the host call numbers of
`jsrt/runtime.go`), `formscripts-worker.js` (the Worker) and `formscripts.js` (the page side: runner, watchdog, budget
per event), wired into `form.js`. The kernel hands the scripts to the form in `/meta` and serves the engine at
`/app/rkqjs.wasm`. Nothing in `rkqjs.wasm` changed: its form realm (mode 1) and its op numbers are used as #364 left
them.

### Decisions made while building (owner unavailable)

1. **Form events.** The issue's scope (on load, on field change, custom buttons) needs events §2 does not list. Three
   `on:` values run in the form only, never on the server: `form_load` (the form opened), `form_change` (the person
   changed a field; `fields: [..]` narrows which, absent means any) and `form_button` (`button: {label, icon?, call?,
   action?}`, required). Their `runs:` is `[form]` (absent or written so). They run in the form realm and call the
   shared calls plus `form.*`; their limit is §5's form row, which a manifest may lower. Validator rules, Go and Python
   alike: `script_on` (`runs:` other than `[form]`, `fields:` or `button:` on another event, a `form_button` without
   `button:`), `script_field` (a `fields:` name that is not a field of the model), `script_button` (`call:` that is not
   an api script, `action:` that is not an action of the model, or both), `script_call` (a server-only `rk.*` call in a
   form event). The `broken-scripts` fixture and golden carry each.
2. **Buttons call through the page.** A host call returns inside the wasm call and the Worker has no network, and the
   realm has no call of its own for it. So a button's handler returns the body (`false` stops); the page sends it to
   `POST /api/v1/m/<call>` with the person's session (the `call` grant of §3 applies), or runs the model's `action`
   on the saved record (`POST …/actions/<action>`; offered without unsaved edits), and runs the handler again with
   `ctx.reply`, or `ctx.error: {status, code, message}` when refused. `ctx.phase` is `press` or `reply`. A button that
   calls or acts is not offered offline or in a preview.
3. **`form.*` only narrows** (§3), checked by the host against the form's shape, synchronously, so a refused call is an
   Error the script may catch: `form.set(field, value)` sets a field the person may change now (not a table, heading,
   password, computed, read-only, system, workflow-locked or `read_only_if`-locked field), as if typed, without
   running `form_change` again; `form.hide(field, on = true)`, `form.readonly(field, on = true)`;
   `form.require(field, on = true)` on a field the person may change (a hint, as `required_if` is in the form);
   `form.options(field, values)` keeps only the field's own options (`null` restores them); `form.message(text, tone)`
   is one message per script above the form (`info`, `warn`, `bad`, `ok`; 500 characters; `""` clears it). `false`
   undoes what a script narrowed, never what the form decided. A field permissions hide is not in `/meta`, so it is
   not on the form for a script either. Effects apply only when the run ends well; values are not set over a record a
   server answer replaced while the run was going.
4. **One realm on both sides for `runs: [form, server]`.** In the browser such a script runs in the server realm, as on
   the server, so the same corpus gives the same answers (even `typeof rk.create` and the realm's global names). The
   browser host refuses every server-only call, uncatchably, with the server's own words, as the server does for such a
   script. The form realm is for the form events.
5. **Reads: loaded by replay.** A5's `reads:` key stays out. A run that reads a record or a list the page has not handed
   it ends there, uncatchably, and says what it needs; the page loads it through the person's own session (the record
   cache, which answers from the device's copy offline; `GET /api/v1/r/<model>?filter=&sort=&limit=` for `rk.find`,
   `fields` projected as the server does) and runs the script again from the start, with the same `rk.now` and seed,
   at most four rounds. `rk.get` answers `null` for 404 and 403, as on the server. What cannot be loaded leaves the
   event undecided: the form shows nothing and the server decides on save. The form's answers can differ from the
   server's (a stale copy, a list's decorations); §3 says the server wins, and it does on save.
6. **Records.** Keys are in alphabetical order at every depth (the A5 field-order proposal was replaced by this in
   #364): the record, `ctx` and every reply. The form hands the record as it holds it (a new record has no `name`),
   without passwords and the app's own decorations. `ctx.before` is the record as the kernel last answered it, `null`
   for a new one; `ctx.run_id` is `form_<script>_<time>`, which seeds `Math.random`.
7. **Budget per event.** §5's form row is per script and event: the runs of one script for one event (the replays of
   5 included) share its CPU budget. Calls and rows count per run.
8. **A5 handler and watchdog.** The build's interrupt handler cuts inside the Worker at the budget (script time, as
   A2), and a result that comes back past the budget + 20 ms is discarded, as on the server. The page gives each run
   its budget + 50 ms of wall time (messages and instantiation included); a Worker that has not answered is terminated,
   the run ends `script_limit {kind: cpu}`, and the next run gets a new Worker.
9. **Memory.** The module still declares no maximum (the owner did not adopt it, 1 Dec 2026), so linear memory is not
   capped; `JS_SetMemoryLimit` inside the instance is a real cut of the JS heap at the run's limit (16 MB, or the
   manifest's lower one), the same mechanism as a server limit below its tier. Tested in the node suite.
10. **The Worker's own stack.** Found while testing: Chromium gives some Worker threads less native stack than others.
    On such a thread, recursion through `map` or `forEach` meets the browser's limit before the engine's own (about 255
    frames, §5), and the run aborts where the server hands the script a catchable `RangeError` (2 of 5 test runs).
    The warm-up of A5's proposal is adopted as a check: when the module is compiled, outside any budget, the Worker
    recurses through both; a thread that fails is replaced (four tries). A run that still meets the browser's stack
    fails as undecided.
11. **Delivery.** `/meta` gives each model the caller may read `scripts: [{name, label, on, runs, fields, button, code,
    version, limits: {cpu_ms, memory_mb, calls, rows}}]` (form events and `runs: [form, server]` checks, without the
    ones the owner switched off in the caller's organisation) and `scripts_env: {user: {id, name, roles, outlets}, org,
    timezone}`; `rk.tz` takes the zone's offset at the run's time. The code reaches everyone who may read the model,
    as any code a browser runs does; scripts hold no secrets by construction. `/meta` is in the device's copy, so the
    scripts are there offline.
12. **The engine's bytes.** `/app/rkqjs.wasm` is served from `jsrt.WASM()`, the kernel's embedded build, with
    `no-cache` and its hash as `ETag`: there is no second copy in `web/app` to drift (the Consequences' "ships in both"
    means the kernel serves it to the web app). `sw.js` precaches it with the three form script files.
13. **No fetch, storage or token in the Worker.** The Worker removes the network (`fetch`, `XMLHttpRequest`,
    `WebSocket`, `EventSource`, `WebTransport`), storage shared with other tabs (`indexedDB`, `caches`,
    `cookieStore`), `importScripts`, channels and `navigator` before it takes a message, and the kernel serves it with
    `Content-Security-Policy: default-src 'none'; script-src 'self' 'wasm-unsafe-eval'`. The page posts the run's data
    only: never the session or a token (the session cookie is not readable from a Worker either). The script itself
    runs in the QuickJS realm, which has none of the Worker's globals.
14. **The form.** A `runs: [form, server]` check runs 250 ms after the last edit (and after a script set a value).
    Its errors show under their field once something changed or a save was tried, like the form's other hints, and
    never block a save; an error for a field not on screen goes to the script notes above the form (`aria-live`). A
    `before_save` in the form shows its `{error, field}` the same way; its patch is the server's to apply. The form
    clears the checks' errors when the server takes the record. `form_load` runs once per form, when the record is on
    screen; `form_change` after the person's own change. Buttons sit left of the form's own in the header. A button
    whose run fails says so in a toast; a load, change or check that fails, hits a limit or is undecided shows nothing
    and says why in the developer console, where `rk.log` and `console.log` go too (§3). Form runs are not logged to
    the server (§7).

### Measured here (not the gate)

Headless Chromium 148 and node (V8) on the spike machine: the shared corpus (39 cases) gives the server's committed
outputs (`jsrt/testdata/validate_server_out.json`, which the Go parity test keeps current) field for field in node and
in the Worker; a busy loop is cut by the handler inside the Worker within the budget + 40 ms, and the same Worker answers
the next run. The browser first run on a real mid-range phone is still part of the pre-release gate, not passed.

## Consequences

- Sites gain custom logic without a kernel release. Every script is a reviewed, versioned, high-risk change set that
  the owner can switch off.
- The kernel gains a WASM runtime dependency (wazero) and ships a QuickJS `.wasm` in both the kernel and the web
  app.
- Declaring stays first. The hook catalogue and the assistant should prefer `.rk`, flows, `stock:` and workflows, and
  use a script only when none fits.

## Tests (for #364 and #365)

Built for #364: Go `jsrt` (sandbox, limits, realms, host errors, lexer agreement, benchmarks), `meta` (golden of
`broken-scripts`, which the Python twin prints byte for byte), `server/scripts_test.go` (each kind, identity, every
forbidden capability, RLS, each limit, fail-closed rollback, async retry, give-up, idempotency and `actor_gone`, the
disable switch, scrubbing, api auth and size caps, change-set compile), web app node tests (field errors of a script)
and the Console's Playwright run (Skrip).

Built for #365: `meta` (the form events in `broken-scripts`, its golden byte for byte with the Python twin,
`TestFormScriptsRegistry`), `jsrt` (`validate_server_out.json` kept current), `api` (`/app/rkqjs.wasm`, the Worker's
CSP, `/meta`'s form scripts), `server/scripts_test.go` `TestFormScriptsServed` (form events never run on save; who may
read gets the scripts, a switched-off one is not sent; `scripts_env`), the web app's node suite
(`test/formscripts.test.js`: the corpus against the real `.wasm`, the form realm's names, sorted keys, replay of
reads, server-only calls refused, the handler's CPU cut, memory, call and rows limits, `form.*` narrowing, the
watchdog and the stack probe with a stand-in Worker) and Playwright at 1280 and 400 (`test_form_scripts_*`: the
validate error while typing and the same 422 on save, the form events and a button calling an api script, the Worker
without fetch, storage or token, the CPU cut through the handler, the corpus in Chromium's Worker, and a record opened
offline running its `form_load`).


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

## Beside waves 1-9 (integration)

Server scripts were built beside contracts 0111-0137; where they meet:

- **Passwords (0111).** A password never reaches a script: the event record, `ctx.before` and every `rk.get` /
  `rk.find` row carry `""`, as a flow sees it. `rk.find`'s `order` never sorts by one.
- **Trees and settings (0112).** `rk.find` filters take `descendant_of` / `ancestor_of` like any client filter (the
  anchor must be readable). `rk.get(model)` (or `rk.get(model, model)`) on a single model answers its one record;
  before its first save, its defaults with `_unsaved: true`, as `GET /r/<model>` does.
- **Assignments, notices and messages (0113, 0116).** Unchanged: `rk.notify` is the only notice a script raises, with
  §3's budget; a script cannot assign, send a message file or a notification rule.
- **Flow steps (0117), data patches (0134).** A flow's writes, a data patch's and the kernel's start no script, as
  §3 says for a script's own writes. Patches are not scripts and run none.
- **Inline and bulk edit (0119), import updates (0132).** Each record goes through the save path, so `before_save`
  and `validate` run per record as the person: a bulk edit reports the refused record (`script_failed`, the script's
  message) and saves the others; an import's dry run and commit report the refused row on its row and the column
  of the field the script named, and nothing is written. A create row refused by a script is that row's error, like
  a validation error, not a failure of the whole import.
- **Rename and merge (0124), erasure (0128).** No script runs: a rename changes no field value, a merge rewrites
  references, and an erasure anonymises in place. A script that needs to react to a rename has no event for it.
  An erasure scrubs the subject's values from every run's log, error and record (`rk_script_runs`), and its
  outcome counts them (`script_runs`).
- **Access log (0123).** `rk.get` and `rk.find` on a sensitive model are access entries (`access.view`,
  `access.list`) of the run's identity (the person of an event script, `script:<name> (run_as <role>)` of an api or
  schedule script, whose `actor_kind` is `script`), `what: script`, the script in `data.script`. An entry that cannot
  be written ends the run (fail closed).
- **Error log (0131).** A run that threw or hit a limit is an entry of source `script`, kind the script name, code
  `script_failed`, with the request id (or the job id) of what ran it; an async run that may still be retried is a
  warning. A script's own refusal (`{error, field}`) is an answer and is not entered. Metrics:
  `rangka_script_runs_total{trigger, outcome}` and `rangka_script_cpu_seconds{trigger}`.
- **Languages (0125).** The Console's Skrip page stays Indonesian; a script's messages are its own text, shown as
  written in every language.
- **IP allowlist (0114).** `POST /api/v1/m/<name>` and the scripts' pages sit behind the organisation's allowlist
  like every member route.
- **OpenAPI (0133).** api scripts are not part of the data API: they are listed under their own `scripts` tag
  (`scripts.<name>.call`), only those the caller holds `call` on, with a free JSON body and answer.
- **Form scripts beside field types and overrides (0111, 0126).** The form hands a script a password as `""` (in
  child rows too), as the server does, so a `runs: [form, server]` check agrees on both sides. `form.set` and
  `form.require` never touch a heading, table, password, attachment, image or signature, nor a field an overlay
  hides from the form (it can still be read and hidden); an overlay's `read_only` and `required` are the field's own.
  `form.options` narrows a `multiselect` as it does a `select`. In the form, `rk.get(model)` on a single model reads
  `GET /r/<model>` (its defaults with `_unsaved: true` before the first save), as on the server.
- **Form scripts and languages (0125).** The form's own words around scripts (the button's refusal, the notes of
  checks) go through `T()`; a button's `label` is a label per language; a script's messages are its own text.
- **App tests (0137).** A step writes as a person: a unit's event scripts run on it, so `check` sees a
  `before_save` patch and `error:` matches a `validate` refusal.

Tests: `server/scripts_glue_test.go` (passwords, `descendant_of`, settings, bulk edit, update and create imports,
rename and merge, access log, error log, erasure, IP allowlist), `apptest/scripts_test.go` and
`web/app/test/formscripts.test.js` (the form's password, field types and overrides).

## Later

- Shared libraries between scripts, and npm imports.
- An interactive debugger, and replaying a logged run.
- Scripts that draw their own UI.
