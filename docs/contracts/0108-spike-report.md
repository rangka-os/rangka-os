# 0108 spike report: QuickJS on WebAssembly, server and browser

Date: 1 Dec 2026. Branch `spike/scripts-quickjs` (throwaway). Contract: `0108-sandboxed-scripts.md` §9.

**Verdict.** The sandbox works: there is no ambient authority, `eval` and `Function` are gone, nothing carries over
between calls, the server cuts limits, and the same `.wasm` gives byte-identical answers on both sides (30 of 30
cases). That holds with the workarounds and gaps listed below: a source scan keeps `eval` out, deep recursion traps
instead of throwing, and the browser has no CPU or memory cut. The latency targets are missed with the prebuilt build.
Six of the eight §9 rows fail as measured (cold compile passes only with a warm disk cache, and the browser row passes
only on size), one is borderline and one passes. The cost of wazero's interrupt, the only way to cut this build,
explains the instantiate and validate misses (measured: the interpreter runs 2 to 7 times slower with it) and probably
part of the `rk.find` miss (unmeasured). Cold compile, browser first run and concurrency have other causes. A custom
quickjs-ng build should remove the interrupt cost, but that is not measured. 0108 stays **proposed**.
The amendment that the numbers support is in 0108 under "Amendment from the spike".

## Machine and build

| | |
|---|---|
| CPU | Intel Core i5-6500 @ 3.20 GHz (Skylake desktop, 2015), 4 cores, no SMT. A slow machine, so absolute numbers are pessimistic. |
| OS, Go | Linux 5.14, Go 1.27.4 linux/amd64 |
| Server runtime | wazero v1.12.0 (Apache-2.0), compiler engine, no cgo. Pinned exactly. Indirect: golang.org/x/sys v0.50.0. |
| Browser | Chromium 148.0.7778.96 driven by Python Playwright 1.60.0, on the same machine |
| `.wasm` | `qjs.wasm` from `github.com/fastschema/qjs` v0.0.6 (MIT, published 2025-10-28): quickjs-ng (MIT) built for WASI plus fastschema's C glue |
| Size | 1,038,767 bytes raw, 347,824 bytes `gzip -9` |
| sha256 | `88fcbeead33cca3ec8394feb0fb3eec8047ec9ac5062aba7a63799cee11989b7` |

- **Only the `.wasm` is used.** fastschema/qjs's Go API is not, because it never sets a wazero memory page limit and
  always mounts the working directory and the real clocks through WASI. The spike drives the `.wasm` with its own
  wazero host, which stubs every WASI import (no preopens, no args or environment, the clock returns the host's
  request time, `fd_write` discards). The only real import is `env.jsFunctionProxy`, which carries `rk.get`,
  `rk.find` and `rk.log`.
- **The quickjs-ng commit inside this build is unknown.** The git submodule commit is not in the module archive, so
  the engine version cannot be stated or audited. That alone rules it out for production.
- **The same bytes run on both sides.** The browser Worker loads the identical file (same sha256), with a JS shim
  that mirrors the Go WASI stubs.

## §9 targets

Server numbers are medians of 5 runs (`-count=5`) in the production setting (wazero's interrupt on, that is
`WithCloseOnContextDone(true)`), unless a cell says otherwise.

| Measure | Target | Measured | Result |
|---|---|---|---|
| Instantiate per call, cached module | < 2 ms p50, < 5 ms p99 | p50 4.2 ms, p99 9.3 ms. Interrupt off: 1.8 to 2.1 ms mean, but then the CPU limit is not enforced | **FAIL** (2.1x p50, 1.9x p99) |
| Cold compile on process start | < 300 ms | 0.79 s with the in-memory cache (0.70 to 1.04 s over runs). 0.25 s (0.24 to 0.26) from a warm on-disk compilation cache | **FAIL** cold (2.6x). PASS with a warm disk cache |
| Typical validate (10 field reads, 1 `rk.get`) | < 3 ms end to end | 4.3 ms. Interrupt off: 2.2 ms | **FAIL** (1.4x) |
| `rk.find` of 100 rows x 20 fields | < 5 ms over the engine call | 17.5 ms against 4.6 ms for an empty call: 12.9 ms over. The Go-side JSON encode and copy is 0.88 ms of that | **FAIL** (2.6x) |
| Memory per instance | < 8 MB resident at the 16 MB limit | Idle: 0.31 MB linear memory, 0.12 to 0.57 MB RSS. A script that fills its limit: 16 MB linear memory, 24.7 to 30 MB RSS | **BORDERLINE**: passes idle, fails filled. The target does not say which it means |
| Browser `.wasm` | < 1 MB gzip; first run < 150 ms on a mid-range phone | 347,824 bytes gzip. First run (fetch, compile, first validate): 53.6 ms in the Worker at 1x; 161.9 ms (127 to 274) at 4x CPU throttle | Size PASS. First run **FAIL** at 4x (8% over on the median, and a lower bound, see below) |
| 50 concurrent calls, request-only | no error, p99 < 3x p50 | Closed loop, 50 callers, 5,000 calls: p99/p50 = 124x; 0 errors at a 5 s limit, 106 of 5,000 cut at a 200 ms limit. Open loop below saturation (200 to 400 calls/s): p99/p50 about 5x, 0 errors | **FAIL**. Cause not profiled |
| Limits | busy loop cut at its CPU limit ±20 ms; allocation loop cut at its memory limit | Server: a 50 ms limit cuts at 54 to 55 ms (10 of 10 runs). An allocation loop stops at 16,711,680 of 16,777,216 bytes, after 0.72 s. Browser: no cut of either kind | Server **PASS**. Browser cannot enforce either |

### Notes on the rows

- **Instantiate and validate.** The same code takes 4.0 ms with the interrupt on and 1.8 ms with it off. wazero adds a
  context check at every function entry and loop back-edge of the compiled interpreter. A tight JS loop is 6.8x
  slower with it (1.9 s against 0.28 s for 2M iterations). Without the interrupt this build has no other cut point:
  a 50 ms limit on that loop returned no error after 280 ms.
- **Cold compile.** The warm disk cache leaves 20% margin. The remaining 0.24 s is reading and mapping the cached
  native code and re-validating the module. A process that starts with an empty cache directory still pays 0.7 to
  0.8 s.
- **`rk.find`.** About 130 KB of JSON for 2,000 fields. Go marshals it, copies it into linear memory, QuickJS makes a
  string of it, and `JSON.parse` runs in the interpreter, under the interrupt checks. The time inside the instance
  without the interrupt was not measured.
- **Memory.** A 50,000-row result does not fit a 16 MB instance and is cut there; 20,000 rows fit. The §3 cap of 200
  rows is far below either. 50 instances filled to 16 MB would hold roughly 1.2 to 1.5 GB of RSS. The RSS above 16 MB
  per instance is not attributed.
- **Browser first run.** At 1x it passes (53.6 ms, or 85.7 ms including the test harness). At 4x, the first
  validate (instantiate, prelude and script) is the largest part: 103 ms of 197 ms in an earlier run of the same
  harness. The 4x figure is a lower bound for a phone,
  for two reasons:
  - Chromium cannot throttle a Worker (CDP refuses it), so the 4x runs use the same `worker.js` and `.wasm` on the
    throttled page thread. At 1x the page thread and the Worker agree.
  - Fetch, gunzip and `WebAssembly.compile` run on threads that the throttle does not slow, and the file was served
    from localhost, so the 348 KB download is not included.
- **Browser warm validate.** p50 1.7 to 2.2 ms at 1x, 6.4 to 7.1 ms at 4x, for a fresh instance per run.
- **Concurrency.**
  - The closed-loop ratio is mostly Go's scheduler. On one core the p50 is 4.1 ms, one call's service time, and the
    p99 is 1.3 s: most calls finish at once and a few starve. So this setup cannot judge the 3x target.
  - The open loop is the fairer test and still misses at about 5x, with p99 of 25 to 28 ms.
  - Four cores give only 2.3x the throughput of one, so something is serialised. `GOGC=400` improves wall time per
    call by 9% and does not fix the tail, so on that one `GOGC=400` run GC is not the main cause. The suspects are
    page faults and zeroing of linear memory, and wazero's internal locks. **No profile was taken, so the cause is
    not known.**
  - The 106 errors at a 200 ms limit are calls charged for waiting on a core, because the limit is wall time.
  - Capacity on this machine: 530 to 690 typical validate calls per second.

## Review focus

| Property | Evidence | Result |
|---|---|---|
| A script stuck in a long host call is still cut by the request deadline | `TestDeadlineDuringHostCall`: with a host function that takes `ctx`, a 300 ms `Find` under a 100 ms request deadline returns after 101 ms; under a 100 ms CPU limit, `script_limit cpu` after 105 ms; the next call on the same runtime succeeds | PASS, **only if host calls take `ctx`**. A host function without `ctx` cannot be interrupted: it returned after 306 ms |
| A large `rk.find` result counts toward the instance limit | `TestFindResultCountsTowardLimit`: the cut lands at 16,777,216 of 16,777,216 bytes | PASS |
| `eval` and `Function` gone | `TestNoEval`: direct and indirect `eval`, `new Function`, the `constructor` of all four function kinds, `Reflect.construct`, each with the expected message | PASS, with gap 1 below |
| No state between calls | `TestFreshInstance` | PASS |
| Cold start reported separately | `BenchmarkColdCompile`, `BenchmarkColdCompileDiskCacheWarm` | Reported above |
| Same answer on both sides | 30-case corpus, field-by-field equality including the exact `JSON.stringify` text, seeded `Math.random` and the frozen date | 30 of 30 identical |
| Script realm has no outside reach | `typeof` of `fetch`, `self`, `postMessage`, `importScripts`, `indexedDB`, `XMLHttpRequest`, `WebSocket`, `localStorage`, `WebAssembly`, timers, `std`, `os`, `bjson` and others is `undefined` in the realm, while the Worker realm has `fetch` and the rest. The 65 realm globals match a reviewed allow-list | PASS |

## Gaps with this build

1. **`eval` is only gone because of a source scan.** The build links quickjs-ng's `qjs:std`, `qjs:os` and
   `qjs:bjson` modules into every context, and `import()` reaches them: `std.evalScript` is eval and `bjson.read`
   loads bytecode. The host cannot unregister them, so the spike refuses any source containing the word `import`,
   even in strings and comments. It relies on `import` being the only syntax that reaches a module, which has not
   been fuzzed.
2. **Deep recursion traps instead of throwing.** The quickjs-ng stack check does nothing under WASI, and setting a
   stack size changed nothing. The C stack runs out of bounds and the instance traps. The trap stays inside the
   instance and the next call is fine, but the script gets no catchable `RangeError` and no line, and with the
   default memory layout the stack may overwrite the instance's static data before the trap.
3. **The CPU limit is wall time.** Time inside `rk.*` calls counts against it (`TestHostTimeCountsAgainstCPU`), and
   so does time spent waiting for a core. §5 says host time must not count.
4. **The memory-limit error is a heuristic.** At the limit quickjs-ng throws either `out of memory` or a bare `null`.
   The spike maps those to `script_limit memory` only when instance memory is within 4 MiB of the limit. A script
   that fills 12 MB and then throws `new Error("out of memory")` is reported as a memory limit. That fails closed.
5. **The browser has no CPU or memory cut.** A `for(;;){}` blocks the Worker until the page calls
   `worker.terminate()`, which returns at once while the page stays responsive. The module declares no memory
   maximum, and a browser cannot impose one from outside, so an allocation loop grows until the tab fails.
6. **The browser host must be synchronous.** `rk.get` and `rk.find` must return inside the wasm call, and a
   `postMessage` round trip is asynchronous. The form therefore needs the data before the run starts.
7. **Dates are UTC inside scripts.** `getHours`, `toString`, `getTimezoneOffset` and `toLocaleString` give UTC on
   both sides while the host runs in Asia/Jakarta. The module gets no environment, so it never sees a zone. The
   answers agree between server and form, but they do not match what the person's browser shows.
8. **Smaller items.**
   - `SharedArrayBuffer`, `queueMicrotask`, `performance` and `DOMException` are in the realm. They give no outside
     reach (`Atomics` is absent), but a custom build can drop them.
   - Field order: a Go `map` marshals with sorted keys and the browser keeps the given order, so
     `Object.keys(rk.get(...))` can differ unless the host fixes one order. The spike passes raw JSON on both sides.
   - Lone surrogates leave quickjs-ng as CESU-8 bytes. Go and `TextDecoder` both turn them into U+FFFD, so the output
     agrees, but the production host should decide this on purpose.
   - The spike added `Host.Now` (the request time) as the clock and the `Math.random` seed. A zero value falls back to
     wall time, which is not replayable.

## What a custom quickjs-ng build is expected to change (unmeasured)

Nothing in this section was built or measured. It is what the evidence above predicts.

| Change in the build | Expected effect | Basis |
|---|---|---|
| Export an interrupt handler (`JS_SetInterruptHandler`, polled about every 10,000 bytecode ops) that calls a host import, and run wazero with the interrupt off | Instantiate near 1.8 to 2.1 ms, typical validate near 2.2 ms, tight loops up to 6.8x faster, `rk.find` lower by an unknown amount. The CPU limit and the request deadline stay enforced through the handler, which returns 1 when either is reached | The interrupt-off measurements above. The handler is cheap compared with a check at every function entry, but its cost is not measured |
| The same handler in the browser shim (`performance.now() > deadline`) | A CPU cut inside the Worker, with a catchable end instead of `terminate()` | Same code path on both sides. Not built |
| A declared memory maximum in the module (`--max-memory`) | A memory cap in the browser | wasm-ld option. Not built |
| No `js_init_module_std/os/bjson`, no std helpers | The `import` scan goes away | Gap 1 |
| Stack-first layout and a working stack limit | Deep recursion throws a `RangeError` with a line | Gap 2 |
| A real `InternalError` on out-of-memory | The memory-limit heuristic goes away | Gap 4 |
| A smaller module | Possibly a faster cold compile and a smaller download | Not measured. The disk cache is still needed either way |

Instantiate at p50 would still sit at about the 2 ms target even with the interrupt off, and its p99 with the
interrupt off was not measured. The custom build is expected to fix the interrupt cost; it is not expected, by itself,
to bring instantiate clearly under 2 ms.

## How to re-run

On the spike branch. The Go lines run from `kernel/`, the Python line from the repository root:

```
go test ./internal/scriptspike -count=1 -v
go test ./internal/scriptspike -run '^$' -bench 'Instantiate|ColdCompile|FindMarshal|TypicalValidate' -benchmem -count=5
go test ./internal/scriptspike -run '^$' -bench 'Concurrent50|OpenLoop|SerialTypical' -benchtime=5000x -cpu 4 -count=5
python3 web/spike/test_scripts_spike.py    # needs Playwright and Chromium
```
