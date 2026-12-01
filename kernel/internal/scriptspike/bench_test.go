package scriptspike

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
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
		if _, err := NewRuntime(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkColdCompileDiskCacheWarm(b *testing.B) {
	dir := b.TempDir()
	if _, err := NewRuntimeWithOptions(context.Background(), Options{CacheDir: dir}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := NewRuntimeWithOptions(context.Background(), Options{CacheDir: dir}); err != nil {
			b.Fatal(err)
		}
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
	b.Run("bare-go-fixture", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := h.Find("x", "", 100); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func pct(d []time.Duration, p float64) time.Duration {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d[int(float64(len(d)-1)*p)]
}

func BenchmarkConcurrent50(b *testing.B) {
	for _, lim := range []time.Duration{200 * time.Millisecond, 5 * time.Second} {
		b.Run("cpuLimit="+lim.String(), func(b *testing.B) { concurrent50(b, lim) })
	}
}

func concurrent50(b *testing.B, cpu time.Duration) {
	r := rt(b)
	ctx := context.Background()
	h := fixtureHost()
	var mu sync.Mutex
	var lat []time.Duration
	var errs int
	b.SetParallelism(50 / runtime.GOMAXPROCS(0))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		var local []time.Duration
		var e int
		for pb.Next() {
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
	})
	b.StopTimer()
	b.ReportMetric(float64(errs), "errors")
	if len(lat) > 0 {
		p50, p99 := pct(lat, 0.50), pct(lat, 0.99)
		b.ReportMetric(float64(p50.Microseconds())/1000, "p50-ms")
		b.ReportMetric(float64(p99.Microseconds())/1000, "p99-ms")
		b.ReportMetric(float64(p99)/float64(p50), "p99/p50")
	}
}

// BenchmarkInstantiateLatency reports p50/p99 of one empty call (serial).
func BenchmarkInstantiateLatency(b *testing.B) {
	r := rt(b)
	ctx := context.Background()
	h := fixtureHost()
	lat := make([]time.Duration, 0, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t0 := time.Now()
		if _, err := r.Call(ctx, emptySrc, "f", nil, h, defaultLimits); err != nil {
			b.Fatal(err)
		}
		lat = append(lat, time.Since(t0))
	}
	b.StopTimer()
	b.ReportMetric(float64(pct(lat, 0.50).Microseconds())/1000, "p50-ms")
	b.ReportMetric(float64(pct(lat, 0.99).Microseconds())/1000, "p99-ms")
}

func TestDeadlineDuringHostCall(t *testing.T) {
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
	if err == nil {
		t.Fatal("expected an error")
	}
	// The host call is a blocking Go sleep; wazero can only act when it returns.
	if el > 120*time.Millisecond {
		t.Fatalf("returned after %v, want <= 120ms", el)
	}
}

// Spec says host time must not count against CPU. Measure what happens.
func TestHostTimeCountsAgainstCPU(t *testing.T) {
	r := rt(t)
	h := fixtureHost()
	h.Find = func(model, filter string, limit int) ([]map[string]any, error) {
		time.Sleep(50 * time.Millisecond)
		return nil, nil
	}
	_, err := r.Call(context.Background(), `function f(){ rk.find("x","",{}); rk.find("x","",{}); return 1; }`, "f", nil, h,
		Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
	t.Logf("2 x 50ms host calls under a 100ms CPU limit: err=%v", err)
}

func TestFindResultCountsTowardLimit(t *testing.T) {
	r := rt(t)
	big := make([]map[string]any, 50000)
	for i := range big {
		big[i] = map[string]any{"name": fmt.Sprintf("ROW-%06d", i), "title": "some title text for the row", "n": float64(i)}
	}
	h := fixtureHost()
	h.Find = func(model, filter string, limit int) ([]map[string]any, error) { return big, nil }
	_, err := r.Call(context.Background(), `function f(){ return rk.find("x","",{}).length; }`, "f", nil, h,
		Limits{CPU: 5 * time.Second, MemoryMB: 16})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("want ErrMemoryLimit, got %v", err)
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
		float64(m1.HeapAlloc-m0.HeapAlloc)/n/1048576, float64(m1.Sys-m0.Sys)/n/1048576, float64(peakWasm)/1048576)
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

// Worst case: 100 live instances, each driven to its 16 MB limit.
func TestMemoryPerInstanceAtLimit(t *testing.T) {
	r := rt(t)
	e, _ := r.engine(context.Background(), 16)
	ctx := context.Background()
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
	t.Logf("RSS delta per instance driven to the 16 MB limit = %.2f MB", float64(rssBytes()-rss0)/n/1048576)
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
	t.Logf("50ms limit, off: err=%v elapsed=%v", err, time.Since(t0))
}
