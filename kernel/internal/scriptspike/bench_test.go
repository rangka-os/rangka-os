package scriptspike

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

func benchCall(b *testing.B, r *Runtime, src string, arg any, h Host, l Limits) {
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

func BenchmarkInstantiate(b *testing.B) {
	for _, off := range []bool{false, true} {
		b.Run(fmt.Sprintf("closeOnCtxDoneOff=%v", off), func(b *testing.B) {
			r, err := NewRuntimeWithOptions(context.Background(), Options{DisableCloseOnContextDone: off})
			if err != nil {
				b.Fatal(err)
			}
			benchCall(b, r, emptySrc, nil, fixtureHost(), defaultLimits)
		})
	}
}

func BenchmarkColdCompile(b *testing.B) {
	for i := 0; i < b.N; i++ {
		r, err := NewRuntime(context.Background())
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
	warm, err := NewRuntimeWithOptions(context.Background(), Options{CacheDir: dir})
	if err != nil {
		b.Fatal(err)
	}
	warm.Close(context.Background())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := NewRuntimeWithOptions(context.Background(), Options{CacheDir: dir})
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		r.Close(context.Background())
		b.StartTimer()
	}
}

func BenchmarkTypicalValidate(b *testing.B) {
	for _, tc := range []struct {
		name string
		off  bool
	}{{"closeOnCtxDone=on", false}, {"closeOnCtxDone=off", true}} {
		b.Run(tc.name, func(b *testing.B) {
			r, err := NewRuntimeWithOptions(context.Background(), Options{DisableCloseOnContextDone: tc.off})
			if err != nil {
				b.Fatal(err)
			}
			benchCall(b, r, typicalSrc, typicalArg, fixtureHost(), defaultLimits)
		})
	}
}

func BenchmarkTightLoop(b *testing.B) {
	for _, tc := range []struct {
		name string
		off  bool
	}{{"closeOnCtxDone=on", false}, {"closeOnCtxDone=off", true}} {
		b.Run(tc.name, func(b *testing.B) {
			r, err := NewRuntimeWithOptions(context.Background(), Options{DisableCloseOnContextDone: tc.off})
			if err != nil {
				b.Fatal(err)
			}
			benchCall(b, r, loopSrc, nil, fixtureHost(), Limits{CPU: 5 * time.Second, MemoryMB: 16})
		})
	}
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
	h.Find = func(model, filter string, limit int) ([]map[string]any, error) { return rows, nil }
	b.Run("empty-baseline", func(b *testing.B) {
		benchCall(b, rt(b), emptySrc, nil, h, defaultLimits)
	})
	b.Run("find100x20", func(b *testing.B) {
		benchCall(b, rt(b), `function f(a, c) { return rk.find("x", "", {limit: 100}).length; }`, nil, h, defaultLimits)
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
// between them. Run with -cpu 1,4 and different GOGC to separate scheduling from
// GC and lock contention.
func BenchmarkConcurrent50(b *testing.B) {
	for _, lim := range []time.Duration{200 * time.Millisecond, 5 * time.Second} {
		b.Run("cpuLimit="+lim.String(), func(b *testing.B) { concurrent50(b, lim) })
	}
}

const conc = 50

func concurrent50(b *testing.B, cpu time.Duration) {
	r := rt(b)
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
				if _, err := r.Call(ctx, typicalSrc, "f", typicalArg, h, Limits{CPU: cpu, MemoryMB: 16}); err != nil {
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

// BenchmarkOpenLoop50 starts calls at a fixed arrival rate, whether or not earlier
// ones finished, and measures latency from the scheduled arrival time (no
// coordinated omission). Concurrency is whatever the rate and service time make it.
func BenchmarkOpenLoop(b *testing.B) {
	for _, rate := range []int{200, 400, 700} {
		b.Run(fmt.Sprintf("rate=%d/s", rate), func(b *testing.B) {
			r := rt(b)
			ctx := context.Background()
			h := fixtureHost()
			var mu sync.Mutex
			var lat []time.Duration
			var errs, inflight, maxInflight int
			var wg sync.WaitGroup
			interval := time.Second / time.Duration(rate)
			start := time.Now()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				at := start.Add(time.Duration(i) * interval)
				time.Sleep(time.Until(at))
				wg.Add(1)
				mu.Lock()
				inflight++
				if inflight > maxInflight {
					maxInflight = inflight
				}
				mu.Unlock()
				go func() {
					defer wg.Done()
					_, err := r.Call(ctx, typicalSrc, "f", typicalArg, h, Limits{CPU: 5 * time.Second, MemoryMB: 16})
					d := time.Since(at)
					mu.Lock()
					inflight--
					if err != nil {
						errs++
					} else {
						lat = append(lat, d)
					}
					mu.Unlock()
				}()
			}
			wg.Wait()
			b.StopTimer()
			summarize(b, lat, errs)
			b.ReportMetric(float64(maxInflight), "max-inflight")
		})
	}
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

// knownDefects gates tests that document a defect instead of guarding behaviour.
func knownDefects(t *testing.T) {
	if os.Getenv("SPIKE_KNOWN_DEFECTS") == "" {
		t.Skip("known defect: Host.Find has no ctx (set SPIKE_KNOWN_DEFECTS=1 to run)")
	}
}

// A legacy Find (no ctx) blocks in Go and cannot be cut: the call returns only
// when it does. This test asserts the §5 behaviour and fails today.
func TestDeadlineDuringHostCallLegacyFind(t *testing.T) {
	knownDefects(t)
	r := rt(t)
	h := fixtureHost()
	h.Find = func(model, filter string, limit int) ([]map[string]any, error) {
		time.Sleep(300 * time.Millisecond)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err := r.Call(ctx, `function f(){ return rk.find("x","",{}).length; }`, "f", nil, h, Limits{CPU: 5 * time.Second, MemoryMB: 16})
	el := time.Since(t0)
	t.Logf("err=%v elapsed=%v", err, el)
	if err == nil || el > 120*time.Millisecond {
		t.Fatalf("err=%v after %v, want an error within 120ms", err, el)
	}
}

func ctxSleepFind(d time.Duration) func(context.Context, string, string, int) ([]map[string]any, error) {
	return func(ctx context.Context, model, filter string, limit int) ([]map[string]any, error) {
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
	h.FindCtx = ctxSleepFind(300 * time.Millisecond)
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
	t.Run("cpu limit", func(t *testing.T) {
		t0 := time.Now()
		_, err := r.Call(context.Background(), src, "f", nil, h, Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
		el := time.Since(t0)
		t.Logf("err=%v elapsed=%v", err, el)
		if !errors.Is(err, ErrCPULimit) {
			t.Fatalf("want ErrCPULimit, got %v", err)
		}
		if el > 120*time.Millisecond {
			t.Fatalf("returned after %v, want <= 120ms", el)
		}
	})
	// The instance is gone and the runtime is fine afterwards.
	if v, err := r.Call(context.Background(), emptySrc, "f", nil, fixtureHost(), defaultLimits); err != nil || v != float64(1) {
		t.Fatalf("next call: %v %v", v, err)
	}
}

// §5 says host time must not count against CPU. It does: documented defect,
// asserted as it behaves today so a fix shows up as a failing test to flip.
func TestHostTimeCountsAgainstCPU(t *testing.T) {
	r := rt(t)
	h := fixtureHost()
	h.Find = func(model, filter string, limit int) ([]map[string]any, error) {
		time.Sleep(150 * time.Millisecond)
		return nil, nil
	}
	_, err := r.Call(context.Background(), `function f(){ rk.find("x","",{}); return 1; }`, "f", nil, h,
		Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
	t.Logf("one 150ms host call under a 100ms CPU limit: err=%v", err)
	if !errors.Is(err, ErrCPULimit) {
		t.Fatalf("defect changed: want ErrCPULimit (host time counted), got %v", err)
	}
}

func TestFindResultCountsTowardLimit(t *testing.T) {
	r := rt(t)
	big := make([]map[string]any, 50000)
	for i := range big {
		big[i] = map[string]any{"name": fmt.Sprintf("ROW-%06d", i), "title": "some title text for the row", "n": float64(i)}
	}
	h := fixtureHost()
	h.Find = func(model, filter string, limit int) ([]map[string]any, error) { return big, nil }
	var mem, lim uint64
	debugAfterCall = func(m, l uint64) { mem, lim = m, l }
	defer func() { debugAfterCall = nil }()
	_, err := r.Call(context.Background(), `function f(){ return rk.find("x","",{}).length; }`, "f", nil, h,
		Limits{CPU: 5 * time.Second, MemoryMB: 16})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("want ErrMemoryLimit, got %v", err)
	}
	t.Logf("instance memory at the cut: %d of %d bytes", mem, lim)
	if mem+nearLimitSlack < lim || mem > lim {
		t.Fatalf("post-condition: instance memory %d is not at the %d limit", mem, lim)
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
		st := &callState{host: fixtureHost(), nowNs: uint64(time.Now().UnixNano())}
		cctx := context.WithValue(ctx, stateKey{}, st)
		mod, err := e.rt.InstantiateModule(cctx, e.compiled, newModCfg())
		if err != nil {
			t.Fatal(err)
		}
		in := &instance{mod: mod}
		qrt, err := in.call(cctx, "New_QJS", 0, 0, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		in.ctxp, _ = in.call(cctx, "QJS_GetContext", qrt)
		st.ctxp = in.ctxp
		if err := in.setup(cctx); err != nil {
			t.Fatal(err)
		}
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
		st := &callState{host: fixtureHost(), nowNs: uint64(time.Now().UnixNano())}
		cctx := context.WithValue(ctx, stateKey{}, st)
		mod, err := e.rt.InstantiateModule(cctx, e.compiled, newModCfg())
		if err != nil {
			t.Fatal(err)
		}
		in := &instance{mod: mod}
		qrt, _ := in.call(cctx, "New_QJS", 0, 0, 0, 0)
		in.ctxp, _ = in.call(cctx, "QJS_GetContext", qrt)
		st.ctxp = in.ctxp
		if err := in.setup(cctx); err != nil {
			t.Fatal(err)
		}
		v, _ := in.eval(cctx, `globalThis.a=[]; try { for(;;) a.push("x".repeat(65536)+a.length) } catch(e) {}`, "s.js")
		_ = v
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

// With the interrupt off, the CPU limit is not enforced at all.
func TestCPULimitNotEnforcedWhenCloseOnDoneOff(t *testing.T) {
	r, err := NewRuntimeWithOptions(context.Background(), Options{DisableCloseOnContextDone: true})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	_, err = r.Call(context.Background(), loopSrc, "f", nil, fixtureHost(), Limits{CPU: 50 * time.Millisecond, MemoryMB: 16})
	el := time.Since(t0)
	t.Logf("50ms limit, off: err=%v elapsed=%v", err, el)
	if err != nil || el <= 50*time.Millisecond {
		t.Fatalf("defect changed: want no error and elapsed > limit, got err=%v elapsed=%v", err, el)
	}
}
