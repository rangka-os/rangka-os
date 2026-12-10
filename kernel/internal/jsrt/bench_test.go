package jsrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const emptySrc = `function f(a, c) { return 1; }`

const typicalSrc = `function f(doc, ctx) {
  let n = 0;
  n += doc.a0.length; n += doc.a1.length; n += doc.a2.length; n += doc.a3.length; n += doc.a4.length;
  n += doc.a5.length; n += doc.a6.length; n += doc.a7.length; n += doc.a8.length; n += doc.a9.length;
  const c = rk.get("customer", doc.customer);
  return { ok: n > 0 && !c.vip };
}`

var typicalArg = map[string]any{"a0": "x", "a1": "x", "a2": "x", "a3": "x", "a4": "x", "a5": "x", "a6": "x",
	"a7": "x", "a8": "x", "a9": "x", "customer": "CUST-BASE"}

const loopSrc = `function f(a, c) { let s = 0; for (let i = 0; i < 2000000; i++) { s += i % 7; } return s; }`

func benchCall(b *testing.B, r *Runtime, src string, arg any, h testHost, l Limits) {
	ctx := context.Background()
	if _, err := r.Call(ctx, src, "f", arg, h, l); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.Call(ctx, src, "f", arg, h, l); err != nil {
			b.Fatal(err)
		}
	}
}

// modes runs a benchmark in the default shape (handler + hard backstop) and, for
// comparison only, with the test-only handler-only runtime.
func modes(b *testing.B, f func(b *testing.B, r *Runtime)) {
	b.Run("mode=default", func(b *testing.B) { f(b, rt(b)) })
	b.Run("mode=handler-only", func(b *testing.B) { f(b, rtHandlerOnly(b)) })
}

var (
	unboundedRT  *Runtime
	unboundedErr error
)

// rtUnbounded is the default shape with the A4 bound lifted, for comparison.
func rtUnbounded(t testing.TB) *Runtime {
	t.Helper()
	if unboundedRT == nil && unboundedErr == nil {
		unboundedRT, unboundedErr = New(context.Background(), Options{MaxInFlight: 1 << 20})
	}
	if unboundedErr != nil {
		t.Fatalf("NewRuntime: %v", unboundedErr)
	}
	return unboundedRT
}

func BenchmarkInstantiate(b *testing.B) {
	modes(b, func(b *testing.B, r *Runtime) { benchCall(b, r, emptySrc, nil, fixtureHost(), defaultLimits) })
}

func BenchmarkColdCompile(b *testing.B) {
	for i := 0; i < b.N; i++ {
		r, err := New(context.Background(), Options{})
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		r.Close(context.Background())
		b.StartTimer()
	}
}

func BenchmarkColdCompileDiskCacheWarm(b *testing.B) {
	dir := b.TempDir()
	warm, err := New(context.Background(), Options{CacheDir: dir})
	if err != nil {
		b.Fatal(err)
	}
	warm.Close(context.Background())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := New(context.Background(), Options{CacheDir: dir})
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		r.Close(context.Background())
		b.StartTimer()
	}
}

func BenchmarkTypicalValidate(b *testing.B) {
	modes(b, func(b *testing.B, r *Runtime) { benchCall(b, r, typicalSrc, typicalArg, fixtureHost(), defaultLimits) })
}

// BenchmarkTightLoop: 2M iterations of a JS loop, the interpreter's speed under the
// interrupt handler and the backstop (wazero's per-loop check).
func BenchmarkTightLoop(b *testing.B) {
	modes(b, func(b *testing.B, r *Runtime) {
		benchCall(b, r, loopSrc, nil, fixtureHost(), Limits{CPU: 5 * time.Second, MemoryMB: 16})
	})
}

func rows100() []map[string]any {
	out := make([]map[string]any, 100)
	for i := range out {
		row := map[string]any{}
		for j := 0; j < 20; j++ {
			if j%2 == 0 {
				row[fmt.Sprintf("field_%02d", j)] = fmt.Sprintf("value-%d-%d", i, j)
			} else {
				row[fmt.Sprintf("field_%02d", j)] = float64(i*j) + 0.5
			}
		}
		out[i] = row
	}
	return out
}

func BenchmarkFindMarshal(b *testing.B) {
	rows := rows100()
	h := fixtureHost()
	h.Find = func(ctx context.Context, model, filter string, limit int) (any, error) { return rows, nil }
	modes(b, func(b *testing.B, r *Runtime) {
		b.Run("empty-baseline", func(b *testing.B) {
			benchCall(b, r, emptySrc, nil, h, defaultLimits)
		})
		b.Run("find100x20", func(b *testing.B) {
			benchCall(b, r, `function f(a, c) { return rk.find("x", "", {limit: 100}).length; }`, nil, h, defaultLimits)
		})
	})
	// What the host path does for the result, without the engine: JSON encode the
	// reply envelope and copy it into a buffer (stands in for the write into linear memory).
	b.Run("host-marshal-json+copy", func(b *testing.B) {
		b.ReportAllocs()
		dst := make([]byte, 0, 1<<20)
		for i := 0; i < b.N; i++ {
			out, err := json.Marshal(map[string]any{"v": rows})
			if err != nil {
				b.Fatal(err)
			}
			dst = append(dst[:0], out...)
		}
	})
}

func pct(d []time.Duration, p float64) time.Duration {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d[int(float64(len(d)-1)*p)]
}

func summarize(b *testing.B, lat []time.Duration, errs int) {
	b.ReportMetric(float64(errs), "errors")
	b.ReportMetric(float64(len(lat)), "ok")
	if len(lat) == 0 {
		return
	}
	var sum time.Duration
	for _, d := range lat {
		sum += d
	}
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	p50 := pct(lat, 0.50)
	p99 := pct(lat, 0.99)
	b.ReportMetric(ms(sum/time.Duration(len(lat))), "mean-ms")
	b.ReportMetric(ms(p50), "p50-ms")
	b.ReportMetric(ms(pct(lat, 0.90)), "p90-ms")
	b.ReportMetric(ms(p99), "p99-ms")
	b.ReportMetric(float64(p99)/float64(p50), "p99/p50")
}

// BenchmarkConcurrent50 is closed loop: exactly 50 goroutines, b.N calls split
// between them, in the default shape (the A4 bound inside Runtime, DefaultMaxInFlight
// slots) and with the bound lifted. Latency is measured from the call, so it includes
// the wait for a slot.
func BenchmarkConcurrent50(b *testing.B) {
	for _, lim := range []time.Duration{200 * time.Millisecond, 5 * time.Second} {
		b.Run("bound=default/cpuLimit="+lim.String(), func(b *testing.B) { concurrent50With(b, rt(b), lim) })
		b.Run("bound=none/cpuLimit="+lim.String(), func(b *testing.B) { concurrent50With(b, rtUnbounded(b), lim) })
	}
}

const conc = 50

func concurrent50With(b *testing.B, r *Runtime, cpu time.Duration) {
	ctx := context.Background()
	h := fixtureHost()
	var mu sync.Mutex
	var lat []time.Duration
	var errs int
	var wg sync.WaitGroup
	b.ReportAllocs()
	b.ResetTimer()
	for g := 0; g < conc; g++ {
		n := b.N / conc
		if g < b.N%conc {
			n++
		}
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			local := make([]time.Duration, 0, n)
			e := 0
			for i := 0; i < n; i++ {
				t0 := time.Now()
				_, err := r.Call(ctx, typicalSrc, "f", typicalArg, h, Limits{CPU: cpu, MemoryMB: 16})
				if err != nil {
					e++
					continue
				}
				local = append(local, time.Since(t0))
			}
			mu.Lock()
			lat = append(lat, local...)
			errs += e
			mu.Unlock()
		}(n)
	}
	wg.Wait()
	b.StopTimer()
	summarize(b, lat, errs)
}

// BenchmarkOpenLoop starts calls at a fixed arrival rate, whether or not earlier ones
// finished, and measures latency from the scheduled arrival time (no coordinated
// omission). Concurrency is whatever the rate and service time make it.
func BenchmarkOpenLoop(b *testing.B) {
	for _, tc := range []struct {
		rate    int
		bounded bool
	}{{200, true}, {400, true}, {700, true}, {200, false}, {400, false}, {700, false}} {
		name := fmt.Sprintf("rate=%d/s/bound=default", tc.rate)
		if !tc.bounded {
			name = fmt.Sprintf("rate=%d/s/bound=none", tc.rate)
		}
		b.Run(name, func(b *testing.B) {
			r := rt(b)
			if !tc.bounded {
				r = rtUnbounded(b)
			}
			b.ResetTimer()
			res := openLoop(r, tc.rate, b.N, Limits{CPU: 5 * time.Second, MemoryMB: 16})
			b.StopTimer()
			summarize(b, res.lat, res.errs)
			b.ReportMetric(float64(res.maxInflight), "max-inflight")
		})
	}
}

type openLoopResult struct {
	lat               []time.Duration
	errs, maxInflight int
	firstErr          error
}

// openLoop runs n typical validates arriving at rate per second.
func openLoop(r *Runtime, rate, n int, l Limits) openLoopResult {
	ctx := context.Background()
	h := fixtureHost()
	var mu sync.Mutex
	var res openLoopResult
	inflight := 0
	var wg sync.WaitGroup
	interval := time.Second / time.Duration(rate)
	start := time.Now()
	for i := 0; i < n; i++ {
		at := start.Add(time.Duration(i) * interval)
		time.Sleep(time.Until(at))
		wg.Add(1)
		mu.Lock()
		inflight++
		if inflight > res.maxInflight {
			res.maxInflight = inflight
		}
		mu.Unlock()
		go func() {
			defer wg.Done()
			_, err := r.Call(ctx, typicalSrc, "f", typicalArg, h, l)
			d := time.Since(at)
			mu.Lock()
			inflight--
			if err != nil {
				if res.firstErr == nil {
					res.firstErr = err
				}
				res.errs++
			} else {
				res.lat = append(res.lat, d)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return res
}

// BenchmarkSerialTypical is the single-goroutine reference for the concurrent runs.
func BenchmarkSerialTypical(b *testing.B) {
	r := rt(b)
	ctx := context.Background()
	h := fixtureHost()
	for i := 0; i < 20; i++ { // warm-up
		r.Call(ctx, typicalSrc, "f", typicalArg, h, defaultLimits)
	}
	lat := make([]time.Duration, 0, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t0 := time.Now()
		if _, err := r.Call(ctx, typicalSrc, "f", typicalArg, h, defaultLimits); err != nil {
			b.Fatal(err)
		}
		lat = append(lat, time.Since(t0))
	}
	b.StopTimer()
	summarize(b, lat, 0)
}

// BenchmarkInstantiateLatency reports mean/p50/p90/p99 of one empty call (serial).
func BenchmarkInstantiateLatency(b *testing.B) {
	r := rt(b)
	ctx := context.Background()
	h := fixtureHost()
	for i := 0; i < 50; i++ { // warm-up
		r.Call(ctx, emptySrc, "f", nil, h, defaultLimits)
	}
	lat := make([]time.Duration, 0, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t0 := time.Now()
		if _, err := r.Call(ctx, emptySrc, "f", nil, h, defaultLimits); err != nil {
			b.Fatal(err)
		}
		lat = append(lat, time.Since(t0))
	}
	b.StopTimer()
	summarize(b, lat, 0)
}

func ctxSleepFind(d time.Duration) func(context.Context, string, string, int) (any, error) {
	return func(ctx context.Context, model, filter string, limit int) (any, error) {
		select {
		case <-time.After(d):
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// With a ctx-aware Find the request deadline cuts a script stuck in a host call.
func TestDeadlineDuringHostCall(t *testing.T) {
	r := rt(t)
	h := fixtureHost()
	h.Find = ctxSleepFind(300 * time.Millisecond)
	src := `function f(){ return rk.find("x","",{}).length; }`

	t.Run("request deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		t0 := time.Now()
		_, err := r.Call(ctx, src, "f", nil, h, Limits{CPU: 5 * time.Second, MemoryMB: 16})
		el := time.Since(t0)
		t.Logf("err=%v elapsed=%v", err, el)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the request deadline error, got %v", err)
		}
		if el > 120*time.Millisecond {
			t.Fatalf("returned after %v, want <= 120ms", el)
		}
	})
	t.Run("request deadline, script catches the host error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		t0 := time.Now()
		_, err := r.Call(ctx, `function f(){ for(;;) { try { rk.find("x","",{}); } catch (e) {} } }`, "f", nil, h,
			Limits{CPU: 5 * time.Second, MemoryMB: 16})
		el := time.Since(t0)
		t.Logf("err=%v elapsed=%v", err, el)
		if !errors.Is(err, context.DeadlineExceeded) || el > 120*time.Millisecond {
			t.Fatalf("want the request deadline error within 120ms, got %v after %v", err, el)
		}
	})
	// The instance is gone and the runtime is fine afterwards.
	if v, err := r.Call(context.Background(), emptySrc, "f", nil, fixtureHost(), defaultLimits); err != nil || v != float64(1) {
		t.Fatalf("next call: %v %v", v, err)
	}
}

// A2: host time does not count against the CPU limit. One 150 ms host call under a
// 100 ms script budget passes, and the watchdog does not fire inside a host function.
func TestHostTimeNotCountedAgainstCPU(t *testing.T) {
	r := rt(t)
	for _, tc := range []struct {
		name string
		h    func(*testHost)
	}{
		{"Find ignoring ctx", func(h *testHost) {
			h.Find = func(ctx context.Context, model, filter string, limit int) (any, error) {
				time.Sleep(150 * time.Millisecond)
				return nil, nil
			}
		}},
		{"Find honouring ctx", func(h *testHost) { h.Find = ctxSleepFind(150 * time.Millisecond) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := fixtureHost()
			tc.h(&h)
			t0 := time.Now()
			got, err := r.Call(context.Background(), `function f(){ rk.find("x","",{}); return 1; }`, "f", nil, h,
				Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
			el := time.Since(t0)
			t.Logf("one 150ms host call under a 100ms CPU limit: got=%v err=%v after %v", got, err, el)
			if err != nil || got != float64(1) {
				t.Fatalf("want 1, got %v, %v", got, err)
			}
			if el < 150*time.Millisecond {
				t.Fatalf("returned after %v, before the host call could finish", el)
			}
		})
	}
	// Script time on both sides of a host call still adds up: 60 ms of loop, a 150 ms host
	// call, then 60 ms more is cut at 100 ms of script time, not before the host call.
	h := fixtureHost()
	h.Find = ctxSleepFind(150 * time.Millisecond)
	var d callDebug
	debugAfterCall = func(x callDebug) { d = x }
	defer func() { debugAfterCall = nil }()
	src := `function f(){ const spin = ms => { const t = Date.now(); let n = 0; while (n < ms * 20000) n++; };
  spin(60); rk.find("x","",{}); spin(60); return 1; }`
	t0 := time.Now()
	_, err := r.Call(context.Background(), src, "f", nil, h, Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
	t.Logf("script time split around a host call: err=%v after %v (polls %d)", err, time.Since(t0), d.polls)
	if !errors.Is(err, ErrCPULimit) {
		t.Fatalf("want ErrCPULimit once script time passes 100ms, got %v", err)
	}
}

// The request ctx ends a run that is busy in pure script time (the interrupt handler,
// with the backstop behind it).
func TestRequestDeadlineCutsBusyScript(t *testing.T) {
	r := rt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err := r.Call(ctx, `function f(){ for(;;){} }`, "f", nil, fixtureHost(), Limits{CPU: 5 * time.Second, MemoryMB: 16})
	el := time.Since(t0)
	t.Logf("err=%v elapsed=%v", err, el)
	if !errors.Is(err, context.DeadlineExceeded) || el > 100*time.Millisecond {
		t.Fatalf("want the deadline error within 100ms, got %v after %v", err, el)
	}
}

// §9: a busy loop is cut at its CPU limit ±20 ms (median of ten runs per limit); also a
// regexp with catastrophic backtracking and a loop that catches everything.
func TestCPUCutAccuracy(t *testing.T) {
	r := rt(t)
	for _, src := range []string{
		`function f(){ while(true){} }`,
		`function f(){ for(;;) { try { while(true){} } catch (e) {} } }`,
		`function f(){ return /^(a+)+$/.test("a".repeat(40) + "b"); }`,
	} {
		for _, lim := range []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond} {
			var devs []time.Duration
			var els []time.Duration
			for i := 0; i < 10; i++ {
				t0 := time.Now()
				_, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), Limits{CPU: lim, MemoryMB: 16})
				el := time.Since(t0)
				if !errors.Is(err, ErrCPULimit) {
					t.Fatalf("%s at %v: want ErrCPULimit, got %v", src, lim, err)
				}
				els = append(els, el)
				devs = append(devs, (el - lim).Abs())
			}
			// The median is asserted; the worst run is logged only, because a single
			// overshoot on a loaded machine is scheduling noise, not a late cut.
			med, worst := pct(devs, 0.5), pct(devs, 1)
			t.Logf("%-58.58s limit %v: %v (median deviation %v, worst %v)", src, lim, els, med, worst)
			if med > 20*time.Millisecond {
				t.Errorf("%s at %v: median deviation %v, want <= 20ms", src, lim, med)
			}
		}
	}
}

// rk.find results are placed with js_malloc, so they count toward the memory limit. One
// reply is capped at MaxReplyBytes, so the script keeps several to reach the limit.
func TestFindResultCountsTowardLimit(t *testing.T) {
	r := rt(t)
	big := make([]map[string]any, 12000)
	for i := range big {
		big[i] = map[string]any{"name": fmt.Sprintf("ROW-%06d", i), "title": "some title text for the row", "n": float64(i)}
	}
	h := fixtureHost()
	h.Find = func(ctx context.Context, model, filter string, limit int) (any, error) { return big, nil }
	var d callDebug
	debugAfterCall = func(x callDebug) { d = x }
	defer func() { debugAfterCall = nil }()
	_, err := r.Call(context.Background(), `function f(){ const keep = []; for (let i = 0; i < 40; i++) keep.push(rk.find("x","",{})); return keep.length; }`, "f", nil, h,
		Limits{CPU: 5 * time.Second, MemoryMB: 16})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("want ErrMemoryLimit, got %v", err)
	}
	t.Logf("at the cut: JS heap %d of %d bytes, linear memory %d of %d bytes", d.heap, d.heapLimit, d.mem, d.limit)
	if d.mem > d.limit {
		t.Fatalf("linear memory %d above the %d limit", d.mem, d.limit)
	}
}

// The OOM mapping must not trust exception text from the script.
func TestOOMMappingNotFooledByScript(t *testing.T) {
	r := rt(t)
	for name, src := range map[string]string{
		"throw null":        `function f(){ throw null; }`,
		"own out of memory": `function f(){ throw new Error("out of memory"); }`,
		"own oom string":    `function f(){ throw "out of memory"; }`,
	} {
		_, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), defaultLimits)
		if errors.Is(err, ErrMemoryLimit) {
			t.Errorf("%s: mapped to ErrMemoryLimit", name)
		}
		var se *ScriptError
		if !errors.As(err, &se) {
			t.Errorf("%s: want ScriptError, got %v", name, err)
		}
	}
}

func TestMemoryPerInstance(t *testing.T) {
	r := rt(t)
	r.Call(context.Background(), emptySrc, "f", nil, fixtureHost(), defaultLimits)
	e, _ := r.engine(context.Background(), 16)
	ctx := context.Background()
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	runtime.GC()
	debug.FreeOSMemory()
	rss0 := rssBytes()
	const n = 100
	var peakWasm uint64
	var mods []interface{ Close(context.Context) error }
	_ = mods
	// Live instances: run the setup path and keep them open.
	type live struct{ close func() }
	var keep []live
	for i := 0; i < n; i++ {
		st, cctx := newState(ctx, fixtureHost().host())
		in, err := newInstance(cctx, e, st, 16<<20, Server)
		if err != nil {
			t.Fatal(err)
		}
		mod := in.mod
		if sz := uint64(mod.Memory().Size()); sz > peakWasm {
			peakWasm = sz
		}
		keep = append(keep, live{func() { mod.Close(ctx) }})
	}
	runtime.GC()
	runtime.ReadMemStats(&m1)
	t.Logf("RSS delta/instance (idle, after setup) = %.2f MB", float64(int64(rssBytes())-int64(rss0))/n/1048576)
	t.Logf("100 live instances: HeapAlloc delta/instance=%.2f MB, Sys delta/instance=%.2f MB, wasm linear memory/instance=%.2f MB",
		float64(int64(m1.HeapAlloc)-int64(m0.HeapAlloc))/n/1048576, float64(int64(m1.Sys)-int64(m0.Sys))/n/1048576, float64(peakWasm)/1048576)
	for _, k := range keep {
		k.close()
	}
}

func rssBytes() uint64 {
	b, _ := os.ReadFile("/proc/self/statm")
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.ParseUint(f[1], 10, 64)
	return n * uint64(os.Getpagesize())
}

// Worst case: 10 live instances, each driven to its 16 MB limit.
func TestMemoryPerInstanceAtLimit(t *testing.T) {
	r := rt(t)
	e, _ := r.engine(context.Background(), 16)
	ctx := context.Background()
	runtime.GC()
	debug.FreeOSMemory()
	rss0 := rssBytes()
	const n = 10
	var mods []func()
	for i := 0; i < n; i++ {
		st, cctx := newState(ctx, fixtureHost().host())
		in, err := newInstance(cctx, e, st, 16<<20, Server)
		if err != nil {
			t.Fatal(err)
		}
		st.budget = 10 * time.Second
		_, err = in.run(cctx, st, `function f(){ globalThis.a=[]; try { for(;;) a.push("x".repeat(65536)+a.length) } catch(e) {} }`, "f", []byte("null"), []byte("{}"))
		if i == 0 {
			t.Logf("fill run: %v", err)
		}
		mod := in.mod
		mods = append(mods, func() { mod.Close(ctx) })
		if i == 0 {
			t.Logf("instance 0 linear memory after fill = %.2f MB", float64(mod.Memory().Size())/1048576)
		}
	}
	t.Logf("RSS delta per instance driven to the 16 MB limit = %.2f MB", float64(int64(rssBytes())-int64(rss0))/n/1048576)
	for _, c := range mods {
		c()
	}
}

// Built-ins whose loops never reach a bytecode poll. The rk-hooks.patch accounting cuts
// them at the budget; the backstop would cut them at budget + Grace. Each must end in a
// limit, near the budget.
func TestNativeLoopsAreCut(t *testing.T) {
	r := rt(t)
	const budget = 100 * time.Millisecond
	probes := map[string]string{
		"indexOf naive":        `function f(){ const h = "a".repeat(2e6), n = "a".repeat(1e5) + "b"; return h.indexOf(n); }`,
		"includes naive":       `function f(){ const h = "a".repeat(2e6), n = "a".repeat(1e5) + "b"; return h.includes(n); }`,
		"split naive":          `function f(){ const h = "a".repeat(2e6), n = "a".repeat(1e5) + "b"; return h.split(n).length; }`,
		"replaceAll naive":     `function f(){ const h = "a".repeat(2e6), n = "a".repeat(1e5) + "b"; return h.replaceAll(n, "").length; }`,
		"lastIndexOf naive":    `function f(){ const h = "a".repeat(2e6), n = "a".repeat(1e5) + "b"; return h.lastIndexOf(n); }`,
		"JSON deep cycle":      `function f(){ let o = {}; for (let i = 0; i < 1e5; i++) o = {o}; return JSON.stringify(o).length; }`,
		"join sparse 2^32-1":   `function f(){ const a = []; a.length = 2**32-1; return a.join(",").length; }`,
		"indexOf array-like":   `function f(){ return Array.prototype.indexOf.call({length: 2**53-1}, 1); }`,
		"lastIndexOf arr-like": `function f(){ return Array.prototype.lastIndexOf.call({length: 2**53-1}, 1); }`,
		"BigInt pow+toString":  `function f(){ return String(3n ** 200000n).length; }`,
		"BigInt square":        `function f(){ const x = 3n ** 600000n; let y = 0n; for (let i = 0; i < 50; i++) y = x * x; return y > 0n; }`,
		"Array.from 2^31":      `function f(){ return Array.from({length: 2**31}, x => 1).length; }`,
		"regexp backtrack":     `function f(){ return /^(a+)+$/.test("a".repeat(40) + "b"); }`,
	}
	for name, src := range probes {
		var worst time.Duration
		for i := 0; i < 3; i++ {
			t0 := time.Now()
			_, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), Limits{CPU: budget, MemoryMB: 16})
			el := time.Since(t0)
			if !errors.Is(err, ErrCPULimit) && !errors.Is(err, ErrMemoryLimit) {
				t.Errorf("%s: want a limit, got %v after %v", name, err, el)
			}
			if el > worst {
				worst = el
			}
			if i == 0 {
				t.Logf("%-22s %-20v after %v", name, err, el)
			}
		}
		if worst > budget+50*time.Millisecond {
			t.Errorf("%s: slowest of 3 runs ended after %v, want <= %v", name, worst, budget+50*time.Millisecond)
		}
	}
}
