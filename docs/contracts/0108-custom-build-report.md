# 0108 custom build report: rangka's quickjs-ng WASI build, §9 re-run

Date: 2 Dec 2026. Branch `spike/qjs-custom-build` (from `spike/scripts-quickjs`, throwaway). Contract:
`0108-sandboxed-scripts.md` §9 and amendment A1. Baseline: `0108-spike-report.md` (same machine, prebuilt `qjs.wasm`).

**Verdict.** The A1 build exists, is reproducible and gives every property A1 asks for: no std modules and no source
scan, `eval` and `Function` gone at context level, a catchable `RangeError` on deep recursion, an interrupt handler
that counts script time only, `JS_SetMemoryLimit` with a real out-of-memory signal, and CPU and memory cuts inside the
browser Worker. With it, five §9 rows that failed now pass (instantiate, typical validate, `rk.find`, browser first
run at 4x, and the busy-loop cut on both sides), cold compile passes with the disk cache, and parity holds on 32 of 32
cases. Two rows still fail: cold compile without a disk cache, and 50 concurrent calls unless runs are bounded per
A4. The memory row is still ambiguous: idle passes and filled fails. Turning wazero's check off had a cost the spike
did not foresee. Loops inside the engine's built-ins never reached the handler, so this build adds native-work hooks
(`rk-hooks.patch`). The hooks cover every loop found. They do not prove there are no others; see gap 1.

**Acceptance.** The contract can be accepted if the owner accepts three things: the disk cache as a deploy
requirement (A3, already proposed), the A4 per-process bound, which these numbers now support, and the native-loop
residual risk in gap 1. Otherwise it stays proposed, and the open items are listed under "Remaining gaps".

## Machine and build

| | |
|---|---|
| CPU | Intel Core i5-6500 @ 3.20 GHz, 4 cores, no SMT (the spike's machine). Background load during the runs: load average 1.6 to 2.6 from other processes (about half a core busy), so the numbers are a little pessimistic. |
| OS, Go | Linux 5.14, Go 1.27.4 linux/amd64, wazero v1.12.0 (unchanged) |
| Browser | Chromium 148.0.7778.96, Python Playwright 1.60.0 (unchanged) |
| quickjs-ng | **v0.18.0**, released 2026-11-01, commit `d7215b0ad3fc2c562e8317fd9bca058fd4863804`, MIT (copy in `qjsbuild/LICENSE.quickjs-ng`). Fetched by git tag. The build fails unless the tag resolves to that commit. |
| wasi-sdk | **wasi-sdk-34** (`wasi-sdk-34.0-x86_64-linux.tar.gz`, released 2026-08-25, clang 23.1.0), sha256 `b761e3a0721dbae9c09a0059e5fdb2bf917d1b4a8a7b430fb3b5aafb0984b2c4` as GitHub publishes it for the asset. It is checked before unpacking. Apache-2.0 WITH LLVM-exception. It is downloaded into a work directory and nothing is installed system-wide. |
| Build | `kernel/internal/scriptspike/qjsbuild/build.sh [WORK_DIR]`: `rk_glue.c` (unity build: it includes `quickjs.c`), `rk-hooks.patch` (116 lines against `quickjs.c`), `libregexp.c`, `libunicode.c`, `dtoa.c`. `-O2 -DNDEBUG`, reactor model, `--stack-first`, 384 KiB stack, 1 MiB initial memory, no declared maximum, exports listed one by one. `quickjs-libc.c` is not compiled. |
| Output | `kernel/internal/scriptspike/rkqjs.wasm`: 993,156 bytes raw, 340,846 bytes `gzip -9`. sha256 `2390073b52d419607e85b3e260d9c9c1c2a1b29d49a73d3f8ae6ff2e311adf7d` |
| Reproducible | Two builds from different work directories gave the same sha256. |
| Imports | `env.rk_interrupt`, `env.rk_host_call`, `env.rk_host_take`, and five WASI functions (`clock_time_get`, `fd_close`, `fd_fdstat_get`, `fd_seek`, `fd_write`). All five are stubbed as before: the clock reads the request time, and there is no filesystem, no args and no environment. |

## §9 targets, before and after

"Before" is the spike report (prebuilt build, wazero's interrupt on). "After" is the custom build in the production
shape: interrupt handler, `WithCloseOnContextDone(false)`. Server numbers are medians of 5 runs (`-count=5`), with
the range in brackets.

| Measure | Target | Before | After | Result |
|---|---|---|---|---|
| Instantiate per call, cached module | < 2 ms p50, < 5 ms p99 | p50 4.2 ms, p99 9.3 ms | p50 **0.58 ms** (0.56–0.65), p99 **1.59 ms** (1.44–2.08); mean per call 0.75 ms | **PASS** (was FAIL) |
| Cold compile on process start | < 300 ms | 0.79 s in memory; 0.25 s from a warm disk cache | **582 ms** in memory (578–591); **22.7 ms** from a warm disk cache (22.3–22.8) | **FAIL** with an empty cache (1.9x). **PASS** with the disk cache, with 13x margin |
| Typical validate (10 field reads, 1 `rk.get`) | < 3 ms end to end | 4.3 ms | **0.85 ms** (0.84–0.88) | **PASS** (was FAIL) |
| `rk.find` of 100 rows x 20 fields | < 5 ms over the engine call | 12.9 ms over | 3.94 − 0.86 = **3.1 ms over** (find 3.91–4.04, empty 0.78–0.99). The Go-side JSON encode and copy is 0.88 ms of that | **PASS** (was FAIL) |
| Memory per instance | < 8 MB resident at the 16 MB limit | Idle 0.12–0.57 MB RSS; filled 24.7–30 MB RSS | Idle: 1.00 MB linear memory (the 1 MiB initial memory), **0.30 MB RSS**. Filled to the limit: 15.1 MB linear memory, **33.1 MB RSS** | **BORDERLINE**, as before: idle passes, filled fails. The target still does not say which it means (A7) |
| Browser `.wasm` | < 1 MB gzip; first run < 150 ms on a mid-range phone | 347,824 B gzip; first run 53.6 ms (Worker, 1x), 161.9 ms (4x) | 340,846 B gzip (served: 341,254); first run **35.4 ms** (Worker, 1x), **101.2 ms** at 4x (90.1–131.9) | Size **PASS**. First run **PASS** at 4x (was FAIL). It is still a lower bound for a phone, and no real phone was tested (gap 4) |
| 50 concurrent calls, request-only | no error, p99 < 3x p50 | Closed loop p99/p50 124x; open loop about 5x | **Unbounded:** closed loop p99/p50 **331x** (p50 0.76 ms, p99 244 ms), 0 errors at 5 s, 1 (0–5) of 5,000 cut at 200 ms; open loop 3.5x at 200/s, 8.3x at 400/s, 23x at 700/s. **Bounded to 4 in flight (A4):** closed loop p99/p50 **2.06x** at a 200 ms limit and 2.52x at 5 s, **0 errors**; open loop 2.6x at 200/s, 3.2x at 400/s, 6.0x at 700/s | **FAIL** unbounded. **PASS** bounded in the closed-loop test that §9 describes. Open loop near saturation still misses |
| Limits | busy loop cut at its CPU limit ±20 ms; allocation loop cut at its memory limit | Server PASS (54–55 ms at 50 ms). Browser could not cut either | Server: 90 runs at 50/100/200 ms over three loop kinds, worst deviation 1.3 to 8.3 ms across test runs. Allocation loop cut by `JS_SetMemoryLimit` at 15,174,412 of 15,230,704 heap bytes. Browser Worker: busy loop 50.1 ms at 50 and 100.1 ms at 100 (5 of 5 each); allocation loop `memory` after 71 ms | **PASS** on both sides (browser was FAIL) |

### Notes on the rows

- **Why it is faster.** With wazero's check off, the interpreter runs at native speed. The 2M-iteration loop takes
  227 ms, against 1.9 s before and 0.28 s for the prebuilt build with the check off. The handler costs nothing that
  can be measured. Instantiate also gained from the 1 MiB initial memory. A CPU profile of the 50-caller run showed
  23% of all time in wazero's `MemoryInstance.Grow`, which copies the whole memory on every grow. The module now
  starts with enough memory for `rk_init` and a typical run, which took instantiate from 1.17 ms to 0.75 ms.
- **Backstop mode, measured for comparison.** `Options.Backstop` turns wazero's check back on behind the handler,
  with a watchdog at the budget plus 20 ms. It costs this much:
  - instantiate 1.65 ms;
  - typical validate 1.91 ms;
  - the tight loop 1.58 s (7x slower);
  - `rk.find` 10.9 − 1.65 = 9.2 ms over, which fails.

  This is the price of a guaranteed stop for every native loop (gap 1). The handler-only shape is the one measured
  above.
- **Cold compile.** The module is about the same size (993 KB against 1,039 KB). The in-memory compile is 26% faster
  but still misses. The warm disk-cache figure fell from 0.25 s to 23 ms. The likely reason is that the new build
  exports 7 functions instead of the whole JS_* API, so less is read and re-validated; this was not profiled. A3's
  disk cache is still required.
- **`rk.find`.** About 2.2 ms of the 3.1 ms is inside the instance: `JSON.parse` of about 130 KB, now at native speed.
  The reply is placed with `js_malloc`, so it counts toward the run's memory limit. A 50,000-row result is cut at the
  limit, as before.
- **Memory.** Idle linear memory went up (0.31 MB to 1.00 MB) because the stack is in linear memory and the initial
  memory is 1 MiB. Idle RSS stays low (0.30 MB) because untouched pages are not resident. The filled figure is
  slightly worse (33 MB). The JS heap limit is the page limit minus static data, stack and 1 MiB of slack:
  15,230,704 bytes at 16 MB. That limit cuts first, before the page limit.
- **Browser.** 4x still runs on the throttled page thread, because Chromium refuses to throttle a Worker. At 4x:
  - warm validate is 3.5 ms (p50);
  - instantiate is 2.6 ms;
  - the first validate is 71 ms of the 101 ms first run.

  At 1x in the Worker, warm validate is 1.0 ms. The watchdog backstop from A5 still works: `terminate()` returns at
  once and the page keeps ticking.
- **Concurrency.**
  - Throughput rose from 530–690 to about 3,200 typical validates per second on 4 cores (closed loop, 0.31 ms per
    call).
  - The unbounded tail is Go scheduling 50 goroutines over 4 cores: p50 is one service time, and a few calls starve.
  - With the A4 semaphore (GOMAXPROCS slots, CPU clock started after the wait), the closed-loop ratio is 2.1–2.5x
    and no call is wrongly cut.
  - Profiles: mutex contention was 140 ms over a 2.8 s run (wazero's store lock on instantiate and close), which is
    minor. The CPU profile shows external (wasm) code at 40%, and the memory-grow copy, which is now fixed.

## Sandbox properties (A1)

| Property | How | Evidence |
|---|---|---|
| No `qjs:std`, `qjs:os`, `qjs:bjson`; no source scan | `quickjs-libc.c` is not compiled and no module loader is set. The `\bimport\b` scan is deleted from both hosts | `TestDynamicImportReachesNothing`: `import()` of `qjs:std`, `qjs:os`, `qjs:bjson`, `std`, `./x.js`, `data:` and `""` all reject with `ReferenceError: could not load module`. The word `import` in strings and comments now works. Static `import` and escaped spellings are a `SyntaxError` |
| `import()` cannot reach eval | Nothing to load. Even with a loader, compiling a module needs the eval hook, which the realm does not have | Same test, plus the next row |
| `eval` and `Function` removed at context level | The context is built with `JS_NewContextRaw` and the intrinsics without `JS_AddIntrinsicEval`, so `ctx->eval_internal` is NULL. `rk_run` turns the hook on only for its own `JS_Eval(COMPILE_ONLY)` of the host's script, during which no user code runs, and off again before the code runs. The `eval` and `Function` globals are deleted in C. There is no prelude | `TestNoEval`: direct and indirect `eval`, `new Function`, all four function-kind constructors and `Reflect.construct` throw `is not defined` or `eval is not supported` |
| Working stack limit | `--stack-first` with a 384 KiB stack; `JS_SetMaxStackSize` = 256 KiB; `JS_UpdateStackTop` on entry | `TestDeepRecursionThrowsRangeError`: a caught `RangeError: Maximum call stack size exceeded` at depth 817, the uncaught case with line 2, and recursion through `toString`, `Proxy` and nested-array `String()`. The browser gives the same (corpus case `deep-recursion-caught`) |
| Interrupt handler; host time not counted; request ctx honoured | `JS_SetInterruptHandler` calls `env.rk_interrupt`, about every 10,000 bytecode ops and in the regexp engine. Go returns 1 when `now − start − host time > budget` or the request ctx is done. The glue also polls right after each host call | `TestHostTimeNotCountedAgainstCPU`: a 150 ms host call under a 100 ms budget returns 1 after 151 ms (both `Find` and `FindCtx`); 60 ms of script, a 150 ms call, then more script is cut at 100 ms of script time. `TestRequestDeadlineCutsBusyScript`: 80 ms deadline, cut at 80.2 ms. `TestDeadlineDuringHostCall`: 100.3 ms; a script that catches the host error in a loop is cut at 100.1 ms (it ran 148 ms before the post-call poll was added) |
| Memory limit per runtime | `JS_SetMemoryLimit` inside the wazero page limit. A one-line hook in `JS_ThrowOutOfMemory` sets a flag, which replaces the text heuristic | `TestMemoryLimit`, `TestFindResultCountsTowardLimit`, `TestOOMMappingNotFooledByScript` |
| Real `InternalError` on OOM | quickjs-ng 0.18 throws `InternalError: out of memory`, and makes every `InternalError` uncatchable | A script cannot catch its own OOM. `TestScriptInternalErrorIsNotALimit`: a script's own `new InternalError("mine")` is reported as a script error, because the glue's flags decide, not the error class |
| Realm trimmed | `queueMicrotask`, `SharedArrayBuffer`, `performance` and `DOMException` are not added or are deleted | 64 globals, all on the reviewed allow-list. New since the spike: ES2026 `DisposableStack`, `AsyncDisposableStack`, `SuppressedError` |
| Fresh instance, host-seeded random, `__proto__` arg, no ambient authority | Unchanged design. `Math.random` is seeded by `rk_init(…, seed)`, which is `Host.Seed` or else the request time | `TestFreshInstance`, `TestRandomSeededByHostNow`, `TestArgProtoKeyIsOwnProperty`, `TestNoAmbient`, ambient probe in both realms |
| Same answer on both sides | The same bytes and the same ABI in `web/spike/worker.js` | 32 of 32 corpus cases identical (two cases added: deep recursion, script `InternalError`) |

Corpus answers that changed, all for the better and identical on both sides:

- `import-refused` is now the parser's `SyntaxError`, not the scan's message;
- `no-eval` reports `eval is not supported`;
- `null-deref-typeerror` now gives the correct line 2 (the prebuilt build said 1);
- `tamper-own-globals` returns the real result, because the host now encodes with the engine's own JSON and a script
  that replaces `JSON.stringify` cannot change it;
- `clock-and-random` has new values from the new seeding.

## Remaining gaps

1. **Native loops depend on hooks, not on a guarantee.** quickjs-ng polls the handler only from bytecode and the
   regexp engine. With wazero's check off, a loop inside a built-in is never cut, and that includes the request
   deadline.
   - **Found before the hooks:** a naive string search (`indexOf`, `includes`, `split`, `replaceAll`,
     `lastIndexOf`); `JSON.stringify` of a deep object (its cycle check is quadratic); `join` over
     `length = 2**32-1`; `Array.prototype.indexOf` and `lastIndexOf` on `{length: 2**53-1}`; BigInt `**` and
     `toString`. Each ran 0.8 s to minutes under a 200 ms limit.
   - **What the hooks do:** `rk-hooks.patch` charges native work in `string_cmp`, `string_indexof_char`, the JSON
     cycle check, slow-path index access, the four BigInt limb loops and the allocator. Every 1M units it polls the
     host. After an interrupt the allocator refuses memory and hooked loops bail out. `rk_run` never returns a result
     once interrupted, and a host call is refused.
   - **Result:** `TestNativeLoopsAreCut` cuts all 13 probes within 100 + 21 ms.
   - **What is left:** the risk that remains is an unhooked built-in loop. The fallback is `Options.Backstop`, which
     catches everything but fails the `rk.find` row and slows the interpreter 7x. Someone should fuzz the built-ins
     for loops that take more than 10 ms without allocating before #364 ships.
2. **Cold compile without a disk cache misses** (582 ms). This is A3 unchanged. §8 still has to name the platforms
   that keep a cache directory.
3. **Concurrency needs the A4 bound.** Unbounded, the tail is 331x. Bounded to GOMAXPROCS, closed loop passes. Open
   loop above about 400 calls/s on this machine still misses 3x, because arrivals exceed what 4 cores can serve.
   That is saturation, not a defect.
4. **Browser numbers are a lower bound.** There is no real mid-range phone and no throttled network, and the 4x run
   is on the page thread.
5. **Lower recursion depth.** About 800 JS frames. A Chromium Worker's native stack overflows near 1,200 frames of
   this build, so the limit is set below that to keep the catchable `RangeError` identical on both sides. Scripts that
   recurse deeper fail in both places the same way. If a path overflows the browser's native stack first, the Worker
   run fails as a host error and the server still decides (fail closed).
6. **The form has a memory cut but no declared maximum.** `JS_SetMemoryLimit` cuts in the Worker (allocation loop
   cut at about 15.8 MB of linear memory). Memory outside the JS heap, such as glue buffers and fragmentation, is not
   capped by the browser. This is acceptable under A5, because the server enforces every rule again.
7. **Out-of-memory fails closed.** A run that hits the memory limit is reported as `script_limit memory` even if it
   recovers. The uncatchable OOM makes recovery impossible in practice anyway.
8. **Script time still includes waiting for a core.** 1 of 5,000 calls was cut at 200 ms in the unbounded closed
   loop. The A4 bound removes this (0 of 5,000).
9. **Not done:**
   - the run on a production-class machine;
   - CI wiring for `build.sh`;
   - the `rk.tz()` host call (A6);
   - field-order fixing (A5).
10. **The build script pins x86_64 Linux.** Other hosts need their own wasi-sdk pin.

## A7 limit numbers

- **CPU limits (200 ms, 1 s, 2 s, 10 s, form 100 ms): supported, keep.**
  - A typical validate is 0.85 ms on the server and about 1 ms (1x) or 3.5 ms (4x) in the form, so 100 ms and 200 ms
    leave over 25x margin even on a slow phone.
  - Cuts land within 1–8 ms of the limit on both sides.
  - The interpreter is now 7x faster per millisecond than when the spike proposed keeping the numbers, so they buy
    more work, not less.
- **Memory limits (16, 32, 64 MB; form 16 MB): supported, keep.**
  - 16 MB holds a 20,000-row `rk.find`, far above the 200-row cap.
  - The JS heap limit is 15.2 MB of a 16 MB page limit.
  - Capacity planning should use about 33 MB RSS per instance filled to 16 MB, so a 4-slot bound per process caps
    script memory near 135 MB on this machine.
- **`rk.*` calls and rows read: no new evidence.** These were still not measured, so keep the §5 numbers.
- **New number the evidence supports for A4:** in-flight script runs per process = GOMAXPROCS (4 here). It gave 0
  errors and a 2.1–2.5x closed-loop ratio. The run waits for a slot outside its CPU clock.
- **Recursion:** about 800 frames, a consequence of gap 5. It is worth one line in §5 so script authors know.

## How to re-run

From `kernel/` (Go) and the repository root (Python, with Playwright 1.60 and Chromium installed):

```
internal/scriptspike/qjsbuild/build.sh [WORK_DIR]        # rebuilds rkqjs.wasm; prints its sha256
go test ./internal/scriptspike -count=1 -v
go test ./internal/scriptspike -run '^$' -bench 'Instantiate|ColdCompile|FindMarshal|TypicalValidate|TightLoop' -benchmem -count=5
go test ./internal/scriptspike -run '^$' -bench 'Concurrent50|OpenLoop|SerialTypical' -benchtime=5000x -cpu 4 -count=5
python3 web/spike/test_scripts_spike.py
```
