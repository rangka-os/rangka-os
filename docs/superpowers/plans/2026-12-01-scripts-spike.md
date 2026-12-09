# Sandboxed Scripts Spike (0108 §9) Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** measure whether QuickJS on WebAssembly, run by wazero on the server and by the same `.wasm` in a browser
Worker, meets the 0108 §9 targets. The result is a report that accepts the contract or amends it.

**Architecture:**
- A throwaway package `kernel/internal/scriptspike` with a Go benchmark harness.
- A static page `web/spike/scripts.html` for the browser numbers.
- Nothing is wired into the engine. The branch is never merged; only the report and the contract amendment are.

**Tech stack:** Go, wazero (pure Go). A QuickJS(-ng) WASI build: evaluate `github.com/fastschema/qjs` (QuickJS-ng on
wazero) first, then a self-built `quickjs-ng` with wasi-sdk if the browser needs the same binary.

**Spec:** `docs/contracts/0108-sandboxed-scripts.md`, §1, §3, §5 and §9.

## Global Constraints

- **Dependencies:** no cgo. A dependency must be at least two weeks old and pinned to an exact version.
- **Sandbox:** the instance gets no WASI filesystem, network, clock or random source. The only imports are `rk.get`,
  `rk.find` and `rk.log`, backed by in-memory fixtures (no Postgres needed).
- **The same `.wasm` file on both sides.** If that proves impossible, the report says why and by how much the two
  differ.
- **Branch and worktree:** `spike/scripts-quickjs`, in a new worktree. The report goes to
  `docs/contracts/0108-spike-report.md` on `docs/sandboxed-scripts`.

## Review Focus

1. **The CPU limit while a host call runs.** A script stuck inside a long `rk.find` marshal must still be cut by the
   request deadline. *(Task 2: `BenchmarkFindMarshal` plus `TestDeadlineDuringHostCall`.)*
2. **Memory from host data.** A large `rk.find` result counts toward the instance memory limit, not Go's heap only.
   *(Task 2: `TestFindResultCountsTowardLimit`.)*
3. **`eval` and `Function` really gone.** `new Function("return 1")()` and `(0,eval)("1")` both throw. *(Task 1:
   `TestNoEval`.)*
4. **No state between calls.** A global set in one call is undefined in the next. *(Task 1: `TestFreshInstance`.)*
5. **A cold start under request-only mode.** The first call on a new process includes compile time, and it is
   reported separately. *(Task 2: `BenchmarkColdCompile`.)*

---

### Task 1: Runtime harness and sandbox properties

**Files:**
- Create: `kernel/internal/scriptspike/runtime.go` and `runtime_test.go`.

**Interfaces:**
- Produces:

```go
type Runtime struct{ /* compiled module cache */ }
func NewRuntime(ctx context.Context) (*Runtime, error)
type Limits struct{ CPU time.Duration; MemoryMB int }
type Host struct{ Get func(model, name string) (map[string]any, error); Find func(model, filter string, limit int) ([]map[string]any, error); Log func(string) }
func (r *Runtime) Call(ctx context.Context, src, fn string, arg any, h Host, l Limits) (any, error)
```

- Errors are `ErrCPULimit` and `ErrMemoryLimit`, plus a script error carrying the message and line.

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestCallValidate` | the 0108 §2 `validate` example returns `{error, field:"tgl_kirim"}` for a non-VIP customer, and nothing for a VIP |
  | `TestNoEval` | `new Function("return 1")()` and `(0,eval)("1")` throw |
  | `TestNoAmbient` | `typeof fetch`, `typeof require` and `typeof std` are `"undefined"`; `Date.now()` returns the host-provided time |
  | `TestFreshInstance` | `globalThis.x = 1` in one call; `typeof x` is `"undefined"` in the next |
  | `TestCPULimit` | `while(true){}` with `CPU: 50ms` returns `ErrCPULimit` within 50 ± 20 ms |
  | `TestMemoryLimit` | `let a=[]; for(;;) a.push("x".repeat(1e5))` with `MemoryMB: 16` returns `ErrMemoryLimit` |
  | `TestScriptErrorLine` | `throw new Error("x")` on line 3 reports line 3 |

- [ ] **Step 2: Run them.** Run `go test ./internal/scriptspike -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Compile the module once in `NewRuntime`. Each `Call` instantiates a fresh module with `WithMemoryLimitPages` and a
    context cancelled at `CPU`, using wazero's `WithCloseOnContextDone(true)`.
  - Remove `eval` and `Function` from the realm before running user code.
- [ ] **Step 4: Verify.** Run the same command. Expected: PASS. If a property cannot be met, the test documents the
  gap and is marked `t.Skip` with the reason. The report lists every such gap.
- [ ] **Step 5: Commit.**

### Task 2: Benchmarks

**Files:**
- Create: `kernel/internal/scriptspike/bench_test.go`.

**Steps:**

- [ ] **Step 1: Write the benchmarks and the two tests.**
  - `BenchmarkInstantiate`: an empty function, with the module cached.
  - `BenchmarkColdCompile`: `NewRuntime` each iteration.
  - `BenchmarkTypicalValidate`: 10 field reads and 1 `rk.get`.
  - `BenchmarkFindMarshal`: 100 rows of 20 fields each, compared with the bare Go fixture call.
  - `BenchmarkConcurrent50`: `b.RunParallel` with `GOMAXPROCS` × goroutines, reporting p50 and p99 with a histogram.
  - `TestDeadlineDuringHostCall`: a host `Find` that sleeps 300 ms under a 100 ms context returns within 120 ms.
  - `TestFindResultCountsTowardLimit`: a 50,000-row find with `MemoryMB: 16` gives `ErrMemoryLimit`.
  - Measure resident memory per instance with `runtime.ReadMemStats` deltas over 100 live instances.
- [ ] **Step 2: Run them.** Run `go test ./internal/scriptspike -bench . -benchmem -count=5 -run 'Deadline|FindResult'`.
  Record the output.
- [ ] **Step 3: Commit.**

### Task 3: Browser numbers

**Files:**
- Create: `web/spike/scripts.html` and `web/spike/worker.js`.

**Steps:**

- [ ] **Step 1: Load the same `.wasm` in a Worker** with a minimal WASI shim that provides no filesystem, clock or
  random source. Expose `rk.get` and `rk.find` over `postMessage` from fixtures. Verify that `self.fetch` cannot be
  reached from the script: the script runs inside the WASM realm, and the Worker's globals are not imported.
- [ ] **Step 2: Measure.** Record the gzip size (`gzip -9 | wc -c`), first-run time and the typical-validate time.
  Measure in Chromium via Playwright with 4× CPU throttling as the "mid-range phone" proxy, and at no throttling.
- [ ] **Step 3: Check parity.** Run the same 20-case validate corpus on both sides and confirm the outputs are
  identical.
- [ ] **Step 4: Commit.**

### Task 4: Report and contract decision

**Files:**
- Create: `docs/contracts/0108-spike-report.md` on `docs/sandboxed-scripts`.
- Modify: `docs/contracts/0108-sandboxed-scripts.md`.

**Steps:**

- [ ] **Step 1: Write the report.**
  - A table of every §9 target, the measured value, pass or fail, and the machine (CPU and Go version).
  - The gaps from Task 1.
  - The chosen QuickJS build, with its version and licence.
- [ ] **Step 2: Update 0108.**
  - If every target passes, change the status to "accepted" and set the §5 limits from the measurements.
  - If any target fails, add the amendment the numbers support, such as a per-instance pool or a different build, and
    leave the status "proposed" for the user to decide.
- [ ] **Step 3: Commit.**
