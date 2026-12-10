# 0108 custom build report: rangka's quickjs-ng WASI build, §9 re-run

> Kept as the evidence behind contract 0108 A1, A3, A4 and A7. The spike package `kernel/internal/scriptspike` is not on main: the production runtime is `kernel/internal/jsrt` (#364), and its commands below run there with `internal/jsrt` for `internal/scriptspike`.

Date: 2 Dec 2026, revised 3 Dec 2026 after review (fix round 2) and re-review (round 3, "accept with conditions"). Branch `spike/qjs-custom-build` (from
`spike/scripts-quickjs`, throwaway). Contract: `0108-sandboxed-scripts.md` §9 and amendment A1. Baseline:
`0108-spike-report.md` (same machine, prebuilt `qjs.wasm`).

**Verdict.** The A1 build exists, is reproducible and has every property A1 asks for:
- no std modules and no source scan;
- `eval` and `Function` gone at context level;
- a catchable `RangeError` on deep recursion;
- an interrupt handler that counts script time only;
- `JS_SetMemoryLimit` with a real out-of-memory signal;
- CPU and memory cuts inside the browser Worker.

The first version of this report ran wazero with its context check off. Review showed that was not safe. A fast
built-in inside a loop escaped both the budget and the request deadline for seconds to minutes: a compare of two 5 MB
strings ran 98 s on a 100 ms budget. The hard backstop is now always on:
- `WithCloseOnContextDone(true)`;
- a watchdog that fires at the earlier of the budget + 20 ms and the request deadline;
- a post-run check that discards any late result. It runs again after the result is copied out and decoded, and
  the result is capped at 1 MiB.

Every native-work probe from the review is now stopped within 104–148 ms of a 100 ms budget, at 16, 32 and 64 MB.
That is the budget + 20 ms watchdog plus up to 28 ms of wazero check latency, so up to the budget + 48 ms, not + 20.
The price is the interpreter speed the first version had gained, and that loss is permanent while the backstop stays:

| Row | Result in the default (backstop) mode |
|---|---|
| Typical validate | 2.0 ms, still **PASS** |
| Instantiate p50 | 1.53 ms, still **PASS** |
| Instantiate p99 | 4.99 ms median, **BORDERLINE** |
| `rk.find` of 100 rows | 9.5 ms over the engine call: **PASS against the relaxed ~10 ms target**, with no margin (a later spot check gave 9.2–10.1 ms) |
| Tight loops | 7x slower than handler-only |

The A4 bound now lives inside the runtime. The "50 concurrent" row is **conditional**: it passes by ratio here, but
see the row.

**Owner decisions, 3 Dec 2026** (recorded in the contract):
- the `rk.find` target is relaxed from 5 ms to about 10 ms, because the backstop stays on;
- the production-class machine run and the real-phone run are a **pre-release gate** for the scripts feature, not
  waived.

**Open owner decisions** (not decided here):
1. CPU budgets under the permanent backstop slowdown: tight loops are 7x slower, a typical validate 2.2x (A7).
2. The disk cache as a deploy requirement (A3).
3. What "50 concurrent calls" means in §9: closed or open loop, and at what arrival rate.

Everything the reviews asked for is done; see "Review conditions" below.

## Machine and build

| | |
|---|---|
| CPU | Intel Core i5-6500 @ 3.20 GHz, 4 cores, no SMT (the spike's machine). During fix round 2 the machine was heavily loaded by other processes: load average 7.8–25, and the disk was saturated (84–91% iowait in `vmstat`). CPU-bound numbers are a little pessimistic. Anything that reads the disk is much worse than on an idle machine. |
| OS, Go | Linux 5.14, Go 1.27.4 linux/amd64, wazero v1.12.0 (unchanged) |
| Browser | Chromium 148.0.7778.96, Python Playwright 1.60.0 (unchanged) |
| quickjs-ng | **v0.18.0**, released 2026-11-01, commit `d7215b0ad3fc2c562e8317fd9bca058fd4863804`, MIT (copy in `qjsbuild/LICENSE.quickjs-ng`). Fetched by git tag. The build fails unless the tag resolves to that commit. |
| wasi-sdk | **wasi-sdk-34** (`wasi-sdk-34.0-x86_64-linux.tar.gz`, released 2026-08-25, clang 23.1.0), sha256 `b761e3a0721dbae9c09a0059e5fdb2bf917d1b4a8a7b430fb3b5aafb0984b2c4` as GitHub publishes it for the asset. The archive is checked on every run, cached or not, and the toolchain is unpacked from it again each time. Apache-2.0 WITH LLVM-exception. It goes into a work directory and nothing is installed system-wide. |
| wasi-libc | Statically linked from wasi-sdk-34 (wasi-libc `2e6fb9d8`). It includes musl (MIT), cloudlibc (BSD-2-Clause) and dlmalloc (CC0). Notices are in `qjsbuild/LICENSE.wasi-libc`. |
| Build | `kernel/internal/scriptspike/qjsbuild/build.sh [--check] [WORK_DIR]` builds from these inputs: `rk_glue.c` (unity build: it includes `quickjs.c`), `rk-hooks.patch`, `libregexp.c`, `libunicode.c` and `dtoa.c`. The patch is 152 lines in 15 hunks against `quickjs.c`, with 13 hook sites: 9 native-work charges, 3 allocator checks and 1 out-of-memory flag, plus the guard around the "interrupted" error. It is applied with `patch --fuzz=0`, and each hook site is counted afterwards. Compile flags: `-O2 -DNDEBUG`, reactor model, `--stack-first`, 384 KiB stack, 1 MiB initial memory, no declared maximum, exports listed one by one. `quickjs-libc.c` is not compiled. |
| Output | `kernel/internal/scriptspike/rkqjs.wasm`: 993,035 bytes raw, 340,846 bytes `gzip -9`. sha256 `42d406f88a0d86625103c3331f9c3ab1bb868d7eaa77013dd4d461e05aa295c1` (was `2390073b…`; the only source change is the M5 fix in `rk_threw`) |
| Reproducible | Builds from two different work directories gave the same sha256. The new `build.sh`, run on the old glue, reproduces the old `2390073b…`, so the build-script changes did not change the output. |
| CI | `make -C kernel check-rkqjs` runs `build.sh --check`: it rebuilds without touching the committed file and fails unless the sha256 matches. `.github/workflows/rkqjs-build.yml` runs it on changes to `qjsbuild/` or the wasm. It has not run on GitHub yet (not pushed). Locally it takes about 4 minutes on a warm work directory, and 23 minutes on this machine's saturated disk. |
| Imports | `env.rk_interrupt`, `env.rk_host_call`, `env.rk_host_take`, and five WASI functions (`clock_time_get`, `fd_close`, `fd_fdstat_get`, `fd_seek`, `fd_write`). All five are stubbed: the clock reads the request time, and there is no filesystem, no args and no environment. |

## How a run is stopped now

- **Interrupt handler.** It is the clean cut at the budget, unchanged. Script time is wall time minus the time inside
  the host functions themselves. The Go glue around them counts as script time: decoding the arguments, encoding the
  reply and building an error reply.
- **Hard backstop.** It is always compiled in; the earlier `Options.Backstop` opt-in is gone.
  - wazero runs with `WithCloseOnContextDone(true)`.
  - The wasm call's ctx comes from the request ctx, so the request deadline cancels it.
  - A watchdog also cancels it once script time passes the budget + `Grace` (20 ms). The watchdog does not fire
    inside a host function; it waits until the host function returns.
  - A handler-only runtime still exists for the comparison benchmarks and the post-run test. It is an unexported,
    test-only option.
- **Post-run check (C2).** Status `OK` or `undefined` from `rk_run` becomes an error in three cases: the request ctx
  is done, a cap was hit, or script time is past the budget + 20 ms.
- **A4 bound inside `Runtime`.**
  - `Options.MaxInFlight` defaults to `DefaultMaxInFlight()`, which is GOMAXPROCS − 1 (at least 1): 3 on this
    machine.
  - A caller waits for a slot before its instance is made and its CPU clock starts.
  - The wait gives up when ctx is done.
  - The slot is released only after the synchronous wasm call has returned and the instance is closed.
- **Host caps, per run:**
  - `Limits.Calls` (default 50, §5 validate) counts every `rk.*` call, including `rk.log` and `console.log`;
  - one call's argument JSON is at most 64 KiB, checked before Go reads or decodes it;
  - one reply is at most 1 MiB;
  - a host error message is cut to 1 KiB, keeping valid UTF-8;
  - a script source is at most 256 KiB.

  A cap ends the run uncatchably with `script_limit calls`, `script_limit payload` or `script_limit source`.
- **Host interface.** `Host.Get`, `Host.Find` and `Host.Log` all take the request ctx first. The forms without ctx
  (`Get`, `Find`, `GetRaw`, `FindRaw`, `Log`) are removed. A reply of type `json.RawMessage` is copied in verbatim;
  the parity corpus uses this.

## §9 targets in the default mode

"Default" means handler + hard backstop + A4 bound, the shape the code now ships. "First report" is the handler-only
shape from 2 Dec. Server numbers are medians of 5 runs (`-count=5`, 2,000 calls each) with the range in brackets.

| Measure | Target | First report (handler only) | **Default mode (now)** | Result |
|---|---|---|---|---|
| Instantiate per call, cached module | < 2 ms p50, < 5 ms p99 | p50 0.58 ms, p99 1.59 ms | p50 **1.53 ms** (1.51–1.60), p99 **4.99 ms** (2.51–5.25), mean 1.76 ms | p50 **PASS**. p99 **BORDERLINE**: the median is under, but 2 of 5 runs were over (5.06, 5.25) |
| Cold compile on process start | < 300 ms | 582 ms in memory; 22.7 ms warm disk cache | **585 ms** in memory (560–619). Warm disk cache in page cache: **24.1 ms** (23.2–24.5). Cache files evicted from the page cache first: **0.87 s** (0.67–1.05) | **FAIL** with an empty cache (A3, unchanged). **PASS** with the disk cache when its 4 MB is in the page cache. With it evicted, **FAIL on this machine**. That figure is 4 MB read off a disk saturated by other processes, so it is a worst case. It needs a re-run on an idle production-class disk |
| Typical validate (10 field reads, 1 `rk.get`) | < 3 ms end to end | 0.85 ms | **2.03 ms** (1.99–2.40); serial p50 1.75 ms, p99 6.66 ms | **PASS** |
| `rk.find` of 100 rows x 20 fields | < 10 ms over the engine call (relaxed from 5 ms by the owner, 3 Dec 2026) | 3.1 ms over | 11.24 − 1.78 = **9.5 ms over** (find 11.07–11.53, empty 1.74–2.20); the Go-side encode and copy is 0.89 ms of it. Round-3 spot check (3 runs, load 10): 9.2–10.1 ms over | **PASS** against the relaxed target, with **no margin**: one spot-check run was 10.1 ms. It was a **FAIL** against the original 5 ms |
| Memory per instance | < 8 MB resident at the 16 MB limit | idle 0.30 MB RSS; filled 33.1 MB | idle **0.83 MB** RSS delta (1.00 MB linear); filled to the limit 15.1 MB linear, **31.7 MB** RSS | **BORDERLINE**, as before: idle passes, filled fails (A7) |
| Browser `.wasm` | < 1 MB gzip; first run < 150 ms on a mid-range phone | 340,846 B; 35.4 ms 1x, 101.2 ms 4x | 341,203 B served gzip; first run **33.3 ms** (Worker, 1x), **98.8 ms** at 4x (97.8–104.7) | Size **PASS**; first run **PASS** at 4x. No real phone yet: a pre-release gate |
| 50 concurrent calls, request-only | no error, p99 < 3x p50 | bounded in the benchmark only | **Closed loop, bound 3:** 0 errors in 25,000; p50 **33.6 ms** (32.5–33.8), p99 **55.0 ms** (39.0–65.5), mean 34.3 ms; p99/p50 1.19–1.98. **Open loop at 400/s, bound 3:** 0 errors; p50 **2.6 ms** (2.5–3.4), p99 **5.8 ms** (5.7–9.1), mean 2.7 ms; p99/p50 2.2–2.7. The re-review's own open-loop run at load 8 gave **3.17x**, and at 400/s at most 5 calls were in flight | **CONDITIONAL**. It passes by ratio in most runs, but not all. The closed-loop p50 is queueing, and the open loop at 400/s never puts 50 calls in flight. What the row means is an open owner decision |
| Limits | busy loop cut at its CPU limit ±20 ms; allocation loop cut at its memory limit | PASS | Server: 90 cuts per run. Median deviation 1.6–3.1 ms (worst 2.1–6.2 ms in the latest run); the worst single cut seen was over 20 ms in one run, from scheduling noise at load ~10. The test now asserts the median and logs the worst. Allocation loop cut by `JS_SetMemoryLimit` at 15,174,412 of 15,230,704 heap bytes. Browser Worker: 50.6 ms at 50 ms, 101.5 ms at 100 ms, `memory` after 71 ms | **PASS** (median) |
| **Native work (review C1/C2, new)** | stopped near budget + grace | 0.4 s to 98 s on 100 ms (review) | 14 probes x 3 limits, 100 ms budget: **104–148 ms** (16 MB 122–127, 32 MB 119–142, 64 MB 104–148). Request deadline 150 ms: 150.4–150.7 ms. That is the budget + 4 to 48 ms: the 20 ms grace plus wazero's check latency | **PASS** (no hang; worst + 48 ms) |

### Notes on the rows

- **What the backstop costs.** Handler-only figures from the same runs:

  | Row | Handler only | Default (backstop) | Ratio |
  |---|---|---|---|
  | Instantiate | 0.86 ms | 1.76 ms | 2.0x |
  | Typical validate | 0.93 ms | 2.03 ms | 2.2x |
  | `rk.find` over the engine call | 3.3 ms | 9.5 ms | 2.9x |
  | Tight 2M-iteration loop | 0.23 s | 1.60 s | 7.0x |
  | `"a".repeat(1e6)` | 11 ms | 44 ms | 4x |

  The cost is in the compiled module: wazero adds a check at every function entry and loop header in the C code. It
  cannot be switched on for the deadline alone.
- **`rk.find`.** Most of the 9.5 ms is `JSON.parse` of about 130 KB inside the instance, which runs about 3x slower
  under the backstop. The Go side is 0.89 ms. Options for the owner:
  1. accept 9.5 ms and amend the target to 10 ms (**chosen by the owner, 3 Dec 2026**);
  2. hand rows to the script in a cheaper form than JSON (more glue);
  3. replace the backstop with a stop flag in linear memory, set by a Go timer and checked in the hooked loops and on
     every C-function call. The review estimated this still leaves a single built-in call running about 1 s at 16 MB,
     so it is not a hard guarantee alone.

  The backstop stays on by default; the review's condition 1 is not traded for this row.
- **Concurrency.**
  - **Closed loop.** In a closed loop of 50 callers over 3 slots, p50 is mostly queueing. 50 callers at about 0.69 ms
    of service each gives about 34 ms, which is Little's law, not a defect.
  - **Without the bound.** On the same runtime, p50 is 1.6 ms and p99 is 299 ms (253–507), a ratio of 158–296x.
    6–12 of 5,000 calls were wrongly cut at a 200 ms budget, because script time includes waiting for a core.
  - **Per-call latency.** The bound lowers worst-case latency about 5x, but each run takes longer: 0.69 ms against
    0.45 ms per call, with one core left free.
  - **Open loop (the test A1 asks for).** `TestOpenLoop400` sends 2,000 typical validates at a fixed 400/s, with
    latency measured from the scheduled arrival. It had 0 errors in every run. p99/p50 was 1.75, 2.49, 2.35 and 2.20
    in four runs (PASS). One run inside a full-suite run gave 5.25 (p50 2.67 ms, p99 14.0 ms), a FAIL.
  - **Open-loop benchmark, bounded:** 1.5x at 200/s and 2.2–2.7x at 400/s. At 700/s it gave 1.4x, 2.2x and one
    19x spike (p99 43 ms).
  - **Open-loop benchmark, unbound:** 1.7–2.5x at 200/s, 3.5–12x at 400/s, 3.5–12x at 700/s.
- **Cold compile, page cache (M7).** Dropping the whole page cache needs root, so it was not done.
  `BenchmarkColdCompileDiskCacheEvicted` does the next best thing for the cache's own files: `fsync` and
  `posix_fadvise(DONTNEED)` before each start. The 24 ms warm figure is therefore a page-cache figure. The 0.87 s
  evicted figure is 4 MB read from a disk busy at about 90% iowait, so it bounds the cost from above and does not
  measure it. The likely reason the warm figure is 10x better than the prebuilt build's (exports trimmed from the
  whole JS_* API to 7) is still not profiled.
- **Browser.** The browser has no wazero, so the native-work gap the backstop closes on the server is still open in
  the Worker. There the page watchdog (A5) is the hard stop, as A5 already requires. Callback recursion depth is
  identical on both sides (parity corpus, below).

## Review conditions (fix round 2)

| # | Condition | Status | Evidence |
|---|---|---|---|
| 1 | Hard backstop on by default; watchdog at min(budget + grace, deadline); A1/§5 amended; §9 re-measured | **Done** | `runtime.go`: `WithCloseOnContextDone(!handlerOnly)`, `watchdog`, run ctx from the request ctx. The opt-in is removed; handler-only is test-only. Contract commit on `docs/sandboxed-scripts`. Table above |
| 2 | Post-run check (C2) | **Done** | `TestPostRunCheck`: on the handler-only runtime, one `Uint16Array(3e6).sort()` ran 583 ms on a 30 ms budget and now returns `script_limit cpu`. With a 40 ms deadline it returns `context deadline exceeded` after 558 ms. Neither returns success |
| 3 | A4 bound in `Runtime`, gives up on ctx, held until the wasm call returns, headroom, absolute latencies, open loop | **Done** | `TestConcurrencyBound`: peak 2 of `MaxInFlight: 2`; a waiter with a 50 ms deadline gets `DeadlineExceeded`; three callers that waited well past their 50 ms budgets were not cut. `TestDefaultMaxInFlightLeavesHeadroom`. `TestOpenLoop400`. Benchmarks above |
| 4 | Native-work regression test at 16/32/64 MB | **Done** | `TestNativeWorkIsCut`: 14 probes (12 C1 loops, 2 C2 one-shot sorts), data scaled with the limit, each must end by 100 + 20 + 60 ms. Measured 104–148 ms. `-short` runs 16 MB only (about 2 s); the full set is about 6 s. `TestNativeWorkCutByDeadline`: 150 ms deadline, cut at 150.4–150.7 ms. Teeth check, opt-in with `SPIKE_TEETH=1`: handler-only, the same probes ran 2.9 s (`fill`), 1.4 s (`set`) and 375 ms (`Object.keys`) |
| 5 | Host caps; Go-side work counted; ctx-less forms removed; source cap | **Done** | `TestCallCap`, `TestPayloadCaps`: a 1 MB argument ends with `script_limit payload` and the host is never called. `TestHostGlueCountsAsScriptTime`: 60 KB arguments in a loop are cut at 115 ms on a 100 ms budget. `TestHostFormsAllTakeCtx`, `TestSourceCap`, `TestHostReplyEdges`. `TestDeadlineDuringHostCallLegacyFind` is deleted: the form it tested no longer exists, and the type system now enforces ctx (`TestHostFormsAllTakeCtx`). A host function that takes ctx and ignores it still holds the run; `Call` stays synchronous so that no goroutine outlives it (§1) |
| 6 | Re-run items | **Partly** | Open loop: done. CI build check: added, not run on GitHub. Production-class machine and real phone: **not possible here**; now a pre-release gate (owner, 3 Dec 2026) |
| 7 | Recursion 150–800 in §5; callback test; browser | **Done** | `TestRecursionDepthByPath`: plain 817, 60 locals 326, `map` 255, `forEach` 255, `reduce` 247, `sort` 158 (and a JSON reviver at 232, in the corpus). The same 7 cases were added to the parity corpus. The browser Worker gives identical results: 39 of 39 cases identical |

Minor findings:
- **M1:** the archive sha256 is verified on every run and the toolchain is re-unpacked.
- **M2:** `patch --fuzz=0`, plus exact counts of all 13 hook sites. The review's "12" was one short: there are two
  slow-path index sites.
- **M3:** `qjsbuild/LICENSE.wasi-libc`.
- **M4:** the 256 KiB source cap. A 262 KB source under the cap is still cut by the backstop at 122 ms.
- **M5:** with no pending exception, `rk_threw` returns `RK_INTERNAL`, and Go maps that to `ErrInternal`.
  `"é".repeat(3e6).normalize("NFD")` now gives `script_internal`, not `script_failed: [uninitialized]`
  (`TestNoPendingExceptionIsNotAScriptError`).
- **M6:** the counts are corrected in this report.
- **M7:** see the cold-compile note above.

## Re-review conditions (round 3)

| Item | Status | Evidence |
|---|---|---|
| **I1** success after the deadline (the `Call` decode ran after the post-run check; the result size was uncapped) | **Done** | `run()` now has two parts. `run1` caps `rk_out` slot 0 at `MaxResultBytes` (1 MiB) before copying it out (`ErrPayloadLimit`). `run` then decodes on the script clock and re-checks ctx and the budget + grace after the decode. `TestPostRunCheckCallDecode` is based on `zlate_test.go`: a 0.85 MB result at 64 MB, with deadlines swept ±40 ms around the run's own time (385 ms) and budgets ±20 ms. Result: **0 late successes**. With the post-decode check disabled, the same test reported **10 late successes**. The review's 4.4 MB result now gives `ErrPayloadLimit` from both `Call` and `CallRaw` |
| **I2** A7 and stop latency | **Done** | Contract A7: the 7x slowdown is permanent while the backstop stays, and CPU budgets are an open decision. §5: the cut lands at the budget + 20 ms plus wazero's check latency, measured up to + 48 ms. This report's A7 section and the native-work row are corrected the same way |
| **M1** watchdog race | **Done** | `callState.hostStart` holds the start of the host call in progress. `scriptTime()` subtracts it, so the watchdog cannot count a running host call. `TestScriptTimeExcludesHostCallInProgress` |
| `TestCPUCutAccuracy` | **Done** | It asserts the median deviation (≤ 20 ms) and logs the worst |
| **M3** throw after an overrun | **Done** | `rkThrew` past the budget + grace returns `ErrCPULimit`. `TestThrowAfterOverrunIsCPULimit`: on the handler-only runtime, a sort then a throw on a 30 ms budget gives `script_limit cpu` after 565 ms |
| **M4** `rk.find` limit | **Done** | Clamped to `MaxFindLimit` (200) before the host sees it; zero and negative values become 0, the host's default. `TestFindLimitClamped`: 1e9 → 200, 201 → 200, 5 → 5, −3 → 0 |
| **M5** post-run test on the `Call` path | **Done** | `TestPostRunCheckCallDecode` (above) runs on the default runtime through `Call` |
| Report: "50 concurrent" row | **Done** | Marked **CONDITIONAL**, with the re-review's 3.17x and at most 5 in flight |
| Owner decisions | **Recorded** | `rk.find` target about 10 ms (§9). Production-class machine and real phone as a pre-release gate (§9, A1). Open: CPU budgets, A3 disk cache, the meaning of "50 concurrent" |

The full suite passed 3 of 3 runs at load 9–14, in about 49 s each. `-short` takes about 31 s.

## Sandbox properties (A1)

| Property | How | Evidence |
|---|---|---|
| No `qjs:std`, `qjs:os`, `qjs:bjson`; no source scan | `quickjs-libc.c` is not compiled and no module loader is set. The `\bimport\b` scan is deleted from both hosts | `TestDynamicImportReachesNothing`: `import()` of `qjs:std`, `qjs:os`, `qjs:bjson`, `std`, `./x.js`, `data:` and `""` all reject with `ReferenceError: could not load module`. The word `import` in strings and comments now works. Static `import` and escaped spellings are a `SyntaxError` |
| `import()` cannot reach eval | Nothing to load. Even with a loader, compiling a module needs the eval hook, which the realm does not have | Same test, plus the next row |
| `eval` and `Function` removed at context level | The context is built with `JS_NewContextRaw` and the intrinsics without `JS_AddIntrinsicEval`, so `ctx->eval_internal` is NULL. `rk_run` turns the hook on only for its own `JS_Eval(COMPILE_ONLY)` of the host's script, during which no user code runs, and off again before the code runs. The `eval` and `Function` globals are deleted in C. There is no prelude | `TestNoEval`: direct and indirect `eval`, `new Function`, all four function-kind constructors and `Reflect.construct` throw `is not defined` or `eval is not supported` |
| Working stack limit | `--stack-first` with a 384 KiB stack; `JS_SetMaxStackSize` = 256 KiB; `JS_UpdateStackTop` on entry | `TestDeepRecursionThrowsRangeError`, `TestRecursionDepthByPath`: a catchable `RangeError` at 158–817 frames depending on the path, identical in the browser (corpus `depth-*`) |
| Interrupt handler and backstop; host time not counted; request ctx honoured | `JS_SetInterruptHandler` calls `env.rk_interrupt`, about every 10,000 bytecode ops and in the regexp engine, plus the `rk-hooks.patch` charges. Go returns 1 at the budget, when the request ctx is done, or after a cap. The backstop is behind it | `TestHostTimeNotCountedAgainstCPU`: a 150 ms host call under a 100 ms budget returns 1, whether the host function honours or ignores ctx; the watchdog waits during host functions. `TestRequestDeadlineCutsBusyScript`, `TestDeadlineDuringHostCall`, `TestNativeWorkIsCut`, `TestPostRunCheck` |
| Memory limit per runtime | `JS_SetMemoryLimit` inside the wazero page limit. A one-line hook in `JS_ThrowOutOfMemory` sets a flag | `TestMemoryLimit`, `TestFindResultCountsTowardLimit` (now 40 replies of about 0.9 MB, kept by the script, because one reply is capped at 1 MiB), `TestOOMMappingNotFooledByScript`, `TestNoPendingExceptionIsNotAScriptError` |
| Real `InternalError` on OOM | quickjs-ng 0.18 throws `InternalError: out of memory` and makes every `InternalError` uncatchable | `TestScriptInternalErrorIsNotALimit` |
| Realm trimmed | `queueMicrotask`, `SharedArrayBuffer`, `performance` and `DOMException` are not added or are deleted | 64 globals, all on the reviewed allow-list |
| Fresh instance, host-seeded random, `__proto__` arg, no ambient authority | Unchanged design | `TestFreshInstance`, `TestRandomSeededByHostNow`, `TestArgProtoKeyIsOwnProperty`, `TestNoAmbient`, the ambient probe in both realms |
| Same answer on both sides | The same bytes and the same ABI in `web/spike/worker.js` | 39 of 39 corpus cases identical: the 32 earlier ones are unchanged, plus 7 recursion-depth cases |

## Remaining gaps

1. **`rk.find` has no margin** under the relaxed ~10 ms target (9.2–10.1 ms over in spot checks under load). The
   production-class run should confirm it.
2. **Cold compile without a disk cache misses** (585 ms). A3 is unchanged. The disk-cache figure (24 ms) assumes the
   cache files are in the page cache or on a fast disk. On this machine's saturated disk an evicted read took
   0.67–1.05 s.
3. **Instantiate p99 is at the line:** a median of 4.99 ms against 5 ms, under load.
4. **Not done here.**
   - The A1 re-run on a production-class machine: a pre-release gate (owner, 3 Dec 2026).
   - A real mid-range phone over a throttled network: a pre-release gate.
   - The CI job's first run on GitHub (the branch is not pushed).
5. **The browser has no hard backstop for native work.** The page watchdog (A5) is the stop there, as A5 requires. The
   server enforces every rule again.
6. **Timing tests under heavy load.** In round 2 the full suite failed in 2 of about 10 runs at load average 7–10:
   - one failure was `TestCPUCutAccuracy`'s worst-of-10 check; the other run's output was not captured;
   - `TestCPUCutAccuracy` now asserts the median and logs the worst. The suite then passed 3 of 3 full runs at
     load 9–14;
   - `TestDeepRecursionThrowsRangeError` was fixed: its nested-array probe needs about 270 ms under the backstop and
     had a 200 ms budget.

   `TestOpenLoop400` logs its ratio and does not assert it.
7. **A host function that ignores ctx still holds its run** past the deadline. The interface now forces the ctx
   parameter, but cannot force its use. A2's rule that host functions honour ctx stays a review item.
8. **Memory planning uses the largest limit.** `api` and `after_*` run at 32 MB and `schedule` at 64 MB. At about 2x
   the limit in RSS, the worst case is about 130 MB per slot, so about 390 MB for 3 slots on this machine. This is an
   estimate from the 16 MB figure; 32 and 64 MB fills were not measured.
9. **Not done, unchanged:** the `rk.tz()` host call (A6), field-order fixing (A5), and a rows-read cap (§5).
10. **The build script pins x86_64 Linux.** Other hosts need their own wasi-sdk pin.

## A7 limit numbers

- **CPU limits** (200 ms, 1 s, 2 s, 10 s; form 100 ms): **unchanged for now. Whether to raise them is an open owner
  decision.**
  - A typical validate is 2.0 ms on the server in the default mode, and about 1 ms (1x) or 3.4 ms (4x) in the form.
    100 ms leaves about 30x margin, even on a slow phone.
  - The backstop's 7x tight-loop slowdown is **permanent**, not the temporary cost A7 assumed, so each millisecond
    buys about 1/7 the loop work it did handler-only. A7 is amended to say so.
  - Bytecode loops are cut within 2–14 ms of the limit. Native work is stopped by the budget + 20 ms watchdog plus
    wazero's check latency: up to the budget + 48 ms measured (148 ms on 100 ms at 64 MB).
- **Memory limits** (16, 32, 64 MB; form 16 MB): **supported, keep.** See gap 8 for capacity planning.
- **`rk.*` calls** (§5 column): **now enforced.** Every call counts, `rk.log` and `console.log` included.
- **New caps (proposed in §5):**
  - one call's argument: 64 KiB;
  - one reply: 1 MiB;
  - an error message: 1 KiB;
  - a source file: 256 KiB.
- **A4:** in-flight runs per process = GOMAXPROCS − 1, at least 1 (3 here).
- **Recursion:** about 150–800 frames depending on the path (in §5).

## How to re-run

From `kernel/` (Go) and the repository root (Python, with Playwright 1.60 and Chromium installed):

```
internal/scriptspike/qjsbuild/build.sh [WORK_DIR]          # rebuilds rkqjs.wasm; prints its sha256
make check-rkqjs [RKQJS_WORK=DIR]                         # rebuild and compare sha256, as CI does
go test ./internal/scriptspike -count=1 -v                 # about 40 s; -short about 30 s
SPIKE_TEETH=1 go test ./internal/scriptspike -run OverrunsWithoutBackstop -v
go test ./internal/scriptspike -run '^$' -bench 'BenchmarkInstantiate$|InstantiateLatency|TypicalValidate|FindMarshal|SerialTypical' -benchmem -count=5 -benchtime=2000x
go test ./internal/scriptspike -run '^$' -bench 'TightLoop' -count=5 -benchtime=5x
go test ./internal/scriptspike -run '^$' -bench 'ColdCompile' -count=5 -benchtime=10x
go test ./internal/scriptspike -run '^$' -bench 'Concurrent50' -cpu 4 -count=5 -benchtime=5000x
go test ./internal/scriptspike -run '^$' -bench 'OpenLoop' -cpu 4 -count=3 -benchtime=2000x
python3 web/spike/test_scripts_spike.py
```
