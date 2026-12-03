package scriptspike

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Fix round 2 (review of the custom build): hard backstop on by default, post-run check,
// concurrency bound inside Runtime, host caps, source cap, recursion depth.

var (
	handlerRT  *Runtime
	handlerErr error
)

// rtHandlerOnly is a test-only runtime without wazero's context check and without the
// watchdog: the interrupt handler and the rk-hooks.patch accounting are the only cuts.
// It exists to show what the backstop and the post-run check catch.
func rtHandlerOnly(t testing.TB) *Runtime {
	t.Helper()
	if handlerRT == nil && handlerErr == nil {
		handlerRT, handlerErr = NewRuntimeWithOptions(context.Background(), Options{handlerOnly: true})
	}
	if handlerErr != nil {
		t.Fatalf("NewRuntime: %v", handlerErr)
	}
	return handlerRT
}

func isLimitOrDeadline(err error) bool {
	return errors.Is(err, ErrCPULimit) || errors.Is(err, ErrMemoryLimit) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// cutSlack is how far past budget + Grace a cut may land before the test fails: timer
// latency, wazero's next check, closing the module, and CI noise on a loaded machine.
const cutSlack = 60 * time.Millisecond

// The review's C1 probes: a fast built-in inside a loop. The interpreter polls every
// 10,000 jumps and calls, not per unit of work, so without a hard stop each ran for
// seconds to minutes. Data is sized from the memory limit (scale = MB / 16), so the larger
// limits get the larger, slower calls the review warned about. Setup is native-fast
// (repeat, zeroed typed arrays), so the cut lands in the loop, not in setup.
var nativeWorkProbes = map[string]string{
	"str_lt_loop":      `function f(s){ const a="a".repeat(5e6*s), b="a".repeat(5e6*s); let n=0; for(;;) if (a<b) n++; }`,
	"str_eq_loop":      `function f(s){ const a="a".repeat(5e6*s), b="a".repeat(5e6*s); let n=0; for(;;) if (a===b) n++; }`,
	"ta_sort_loop":     `function f(s){ const u=new Uint8Array(1e6*s); for(;;) { u.reverse(); u.sort(); } }`,
	"ta_indexof_loop":  `function f(s){ const u=new Uint8Array(1e7*s); let n=0; for(;;) n+=u.indexOf(1); }`,
	"ta_lastidx_loop":  `function f(s){ const u=new Int32Array(3e6*s); for(;;) u.lastIndexOf(1); }`,
	"arr_indexof_loop": `function f(s){ const a=new Array(6e5*s).fill(0); let n=0; for(;;) n+=a.indexOf(1); }`,
	"ta_includes_loop": `function f(s){ const u=new Float64Array(1.5e6*s); for(;;) u.includes(1); }`,
	"ta_copy_loop":     `function f(s){ const u=new Uint8Array(1e7*s); for(;;) u.copyWithin(1, 0); }`,
	"ta_fill_loop":     `function f(s){ const u=new Uint8Array(1e7*s); for(;;) u.fill(1); }`,
	"proto_chain_in":   `function f(s){ let o={}; for (let i=0;i<2e4;i++) o=Object.create(o); let n=0; for(;;) if ("missing" in o) n++; }`,
	"ta_set_loop":      `function f(s){ const a=new Uint8Array(5e6*s), b=new Uint8Array(5e6*s); for(;;) a.set(b); }`,
	"object_keys_loop": `function f(s){ const o={}; for (let i=0;i<1e5;i++) o["k"+i]=i; let n=0; for(;;) n+=Object.keys(o).length; }`,
	// C2: one slow built-in call, no loop. Without a hard stop it returned success late.
	"one_sort_u16": `function f(s){ const n=6e6*s/2, u=new Uint16Array(n); for (let i=0;i<4096;i++) u[i]=(i*40503)&65535; for (let k=4096;k<n;k*=2) u.copyWithin(k,0,k); for (let i=0;i<n;i+=97) u[i]=(i*2654435761)>>>16; u.sort(); return u[7]; }`,
	"one_sort_f64": `function f(s){ const n=(1<<20)*s/2, u=new Float64Array(n); for (let i=0;i<4096;i++) u[i]=Math.random(); for (let k=4096;k<n;k*=2) u.copyWithin(k,0,k); for (let i=0;i<n;i+=97) u[i]=Math.random(); u.sort(); return u[7]; }`,
}

// TestNativeWorkIsCut: every C1/C2 probe ends in a limit or the deadline within
// budget + Grace + cutSlack, at 16, 32 and 64 MB. -short runs 16 MB only.
func TestNativeWorkIsCut(t *testing.T) {
	r := rt(t)
	const budget = 100 * time.Millisecond
	sizes := []int{16, 32, 64}
	if testing.Short() {
		sizes = sizes[:1]
	}
	for _, mb := range sizes {
		for name, src := range nativeWorkProbes {
			t.Run(fmt.Sprintf("%dMB/%s", mb, name), func(t *testing.T) {
				arg := mb / 16
				t0 := time.Now()
				got, err := r.Call(context.Background(), src, "f", arg, fixtureHost(), Limits{CPU: budget, MemoryMB: mb})
				el := time.Since(t0)
				t.Logf("%-18s %dMB: err=%v got=%v after %v", name, mb, err, got, el)
				if err == nil {
					// A one-shot sort that really finishes inside the budget is fine; anything
					// that returns must have done so inside budget + Grace.
					if el > budget+Grace+cutSlack {
						t.Fatalf("returned success after %v, past budget %v + grace %v", el, budget, Grace)
					}
					return
				}
				if !isLimitOrDeadline(err) {
					t.Fatalf("want a limit, got %v", err)
				}
				if el > budget+Grace+cutSlack {
					t.Fatalf("cut after %v, want <= %v", el, budget+Grace+cutSlack)
				}
			})
		}
	}
}

// The request deadline cuts native work too, before the CPU budget.
func TestNativeWorkCutByDeadline(t *testing.T) {
	r := rt(t)
	for _, name := range []string{"ta_fill_loop", "str_lt_loop", "one_sort_u16"} {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		t0 := time.Now()
		_, err := r.Call(ctx, nativeWorkProbes[name], "f", 1, fixtureHost(), Limits{CPU: 5 * time.Second, MemoryMB: 16})
		el := time.Since(t0)
		cancel()
		t.Logf("%s: err=%v after %v", name, err, el)
		if err == nil && name == "one_sort_u16" && el < 150*time.Millisecond {
			continue // finished before the deadline
		}
		if !errors.Is(err, context.DeadlineExceeded) || el > 150*time.Millisecond+cutSlack {
			t.Errorf("%s: want the deadline error within %v, got %v after %v", name, 150*time.Millisecond+cutSlack, err, el)
		}
	}
}

// Teeth check for the regression test: without the hard stop the same probes overrun by
// seconds. Slow (about 10 s), so opt-in: SPIKE_TEETH=1.
func TestNativeWorkOverrunsWithoutBackstop(t *testing.T) {
	if os.Getenv("SPIKE_TEETH") == "" {
		t.Skip("set SPIKE_TEETH=1 to run (slow)")
	}
	r := rtHandlerOnly(t)
	for _, name := range []string{"ta_fill_loop", "ta_set_loop", "object_keys_loop"} {
		t0 := time.Now()
		_, err := r.Call(context.Background(), nativeWorkProbes[name], "f", 1, fixtureHost(), Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
		t.Logf("handler only, %s: err=%v after %v", name, err, time.Since(t0))
	}
}

// C2: a run that comes back from rk_run with a result after its budget + Grace, or after
// the request ended, is not a success. The handler-only runtime lets a single slow
// built-in finish late, which is exactly the case the post-run check is for.
func TestPostRunCheck(t *testing.T) {
	r := rtHandlerOnly(t)
	src := nativeWorkProbes["one_sort_u16"]
	t.Run("budget", func(t *testing.T) {
		t0 := time.Now()
		got, err := r.Call(context.Background(), src, "f", 1, fixtureHost(), Limits{CPU: 30 * time.Millisecond, MemoryMB: 16})
		el := time.Since(t0)
		t.Logf("err=%v got=%v after %v", err, got, el)
		if el > 30*time.Millisecond+Grace && err == nil {
			t.Fatalf("returned success after %v on a 30ms budget", el)
		}
		if err != nil && !errors.Is(err, ErrCPULimit) {
			t.Fatalf("want ErrCPULimit, got %v", err)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		t0 := time.Now()
		got, err := r.Call(ctx, src, "f", 1, fixtureHost(), Limits{CPU: 5 * time.Second, MemoryMB: 16})
		el := time.Since(t0)
		t.Logf("err=%v got=%v after %v", err, got, el)
		if el > 40*time.Millisecond && err == nil {
			t.Fatalf("returned success after %v, past a 40ms deadline", el)
		}
	})
}

// I1 (re-review): the Call decode path. A result just under the cap takes a while to copy
// and decode; with deadlines and budgets swept around the run's own time, Call never
// returns success once the deadline has passed or past the budget + Grace.
func TestPostRunCheckCallDecode(t *testing.T) {
	if testing.Short() {
		t.Skip("about 6 s sweep")
	}
	r := rt(t)
	src := `function f(n){ const o={}; for (let i=0;i<n;i++) o["k"+i]={a:i,b:"x"}; return o; }`
	const n = 30000 // about 0.9 MB of JSON, under MaxResultBytes
	l := Limits{CPU: 10 * time.Second, MemoryMB: 64}
	r.Call(context.Background(), src, "f", n, fixtureHost(), l)
	t0 := time.Now()
	raw, err := r.CallRaw(context.Background(), src, "f", n, fixtureHost(), l)
	base := time.Since(t0)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("calibrate: %v, %d bytes", base, len(*raw))
	late := 0
	for i := -4; i <= 4; i++ {
		dl := base + time.Duration(i)*10*time.Millisecond
		if dl <= 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), dl)
		got, err := r.Call(ctx, src, "f", n, fixtureHost(), l)
		done := ctx.Err() != nil
		cancel()
		if err == nil && done {
			late++
			t.Errorf("deadline %v: success returned after the deadline", dl)
		}
		if err != nil && got != nil {
			t.Errorf("deadline %v: a result with an error", dl)
		}
	}
	for i := -2; i <= 2; i++ {
		b := base + time.Duration(i)*10*time.Millisecond - Grace
		if b <= 0 {
			continue
		}
		t0 := time.Now()
		_, err := r.Call(context.Background(), src, "f", n, fixtureHost(), Limits{CPU: b, MemoryMB: 64})
		el := time.Since(t0)
		// Instantiation is outside the script clock; allow 15 ms for it.
		if err == nil && el > b+Grace+15*time.Millisecond {
			t.Errorf("budget %v: success after %v", b, el)
		}
		if err != nil && !errors.Is(err, ErrCPULimit) {
			t.Errorf("budget %v: want ErrCPULimit or success, got %v", b, err)
		}
	}
	t.Logf("late successes: %d", late)
	// The review's 4.4 MB result is over the cap: an error before it is copied out.
	for _, call := range []func() error{
		func() error { _, err := r.Call(context.Background(), src, "f", 150000, fixtureHost(), l); return err },
		func() error {
			_, err := r.CallRaw(context.Background(), src, "f", 150000, fixtureHost(), l)
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrPayloadLimit) {
			t.Errorf("4.4 MB result: want ErrPayloadLimit, got %v", err)
		}
	}
}

// M3 (re-review): a script that throws after a slow built-in overran the budget is a CPU
// limit, not its own error.
func TestThrowAfterOverrunIsCPULimit(t *testing.T) {
	r := rtHandlerOnly(t)
	src := `function f(){ const n=3e6, u=new Uint16Array(n); for (let i=0;i<4096;i++) u[i]=(i*40503)&65535; for (let k=4096;k<n;k*=2) u.copyWithin(k,0,k); u.sort(); throw new Error("mine"); }`
	t0 := time.Now()
	_, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), Limits{CPU: 30 * time.Millisecond, MemoryMB: 16})
	t.Logf("err=%v after %v", err, time.Since(t0))
	if time.Since(t0) > 30*time.Millisecond+Grace && !errors.Is(err, ErrCPULimit) {
		t.Fatalf("want ErrCPULimit, got %v", err)
	}
}

// M4 (re-review): rk.find's limit is clamped to MaxFindLimit before the host sees it.
func TestFindLimitClamped(t *testing.T) {
	r := rt(t)
	var got []int
	h := fixtureHost()
	h.Find = func(ctx context.Context, model, filter string, limit int) (any, error) {
		got = append(got, limit)
		return []any{}, nil
	}
	_, err := r.Call(context.Background(), `function f(){ for (const l of [1e9, 201, 200, 5, -3, 0]) rk.find("x", "", {limit: l}); rk.find("x", ""); }`, "f", nil, h, defaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{200, 200, 200, 5, 0, 0, 0}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("limits %v, want %v", got, want)
	}
}

// M1 (re-review): script time excludes a host call still in progress, so the watchdog
// cannot count it in the window between reading the clock and checking for a host call.
func TestScriptTimeExcludesHostCallInProgress(t *testing.T) {
	st := &callState{start: time.Now().Add(-100 * time.Millisecond)}
	st.hostNs.Store(int64(20 * time.Millisecond))
	st.hostStart.Store(time.Now().Add(-60 * time.Millisecond).UnixNano())
	if d := st.scriptTime(); d < 15*time.Millisecond || d > 30*time.Millisecond {
		t.Fatalf("scriptTime %v, want about 20ms (100 - 20 finished - 60 in progress)", d)
	}
	if !st.inHost() {
		t.Fatal("inHost false during a host call")
	}
	st.hostStart.Store(0)
	if d := st.scriptTime(); d < 75*time.Millisecond {
		t.Fatalf("scriptTime %v after the host call, want about 80ms", d)
	}
}

// A4: the bound lives in Runtime. At most MaxInFlight runs are inside the engine at once,
// a waiter gives up when its ctx ends, and the CPU clock starts after the wait.
func TestConcurrencyBound(t *testing.T) {
	r, err := NewRuntimeWithOptions(context.Background(), Options{MaxInFlight: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(context.Background())
	var inHost, peak atomic.Int32
	release := make(chan struct{})
	h := fixtureHost()
	h.Find = func(ctx context.Context, model, filter string, limit int) (any, error) {
		n := inHost.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		defer inHost.Add(-1)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []any{}, nil
	}
	src := `function f(){ return rk.find("x", "", {}).length; }`
	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = r.Call(context.Background(), src, "f", nil, h, Limits{CPU: 50 * time.Millisecond, MemoryMB: 16})
		}(i)
	}
	time.Sleep(150 * time.Millisecond)
	if p := peak.Load(); p != 2 {
		t.Fatalf("peak in flight %d, want 2", p)
	}
	// A waiter whose ctx ends gives up without running.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	t0 := time.Now()
	_, werr := r.Call(ctx, src, "f", nil, h, defaultLimits)
	cancel()
	if !errors.Is(werr, context.DeadlineExceeded) || time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("waiter: want the deadline after about 50ms, got %v after %v", werr, time.Since(t0))
	}
	close(release)
	wg.Wait()
	// The three that waited (well past their 50 ms budget) were not cut: the clock starts
	// after the wait.
	for i, err := range errs {
		if err != nil {
			t.Errorf("caller %d: %v", i, err)
		}
	}
	if p := peak.Load(); p != 2 {
		t.Fatalf("peak in flight %d, want 2", p)
	}
}

func TestDefaultMaxInFlightLeavesHeadroom(t *testing.T) {
	n := DefaultMaxInFlight()
	t.Logf("GOMAXPROCS=%d default MaxInFlight=%d", runtime.GOMAXPROCS(0), n)
	if n < 1 || (runtime.GOMAXPROCS(0) > 1 && n >= runtime.GOMAXPROCS(0)) {
		t.Fatalf("default %d, want 1 <= n < GOMAXPROCS (%d) when GOMAXPROCS > 1", n, runtime.GOMAXPROCS(0))
	}
}

// Every host function takes the request ctx first. The forms without ctx are gone, so
// nothing can block a run past its deadline by ignoring the request (A2).
func TestHostFormsAllTakeCtx(t *testing.T) {
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	ht := reflect.TypeOf(Host{})
	for i := 0; i < ht.NumField(); i++ {
		f := ht.Field(i)
		if f.Type.Kind() != reflect.Func {
			continue
		}
		if f.Type.NumIn() == 0 || f.Type.In(0) != ctxType {
			t.Errorf("Host.%s is %v: the first argument must be context.Context", f.Name, f.Type)
		}
	}
}

// §5 rk.* call cap: the call past the limit ends the run, even if the script catches
// errors. rk.log counts.
func TestCallCap(t *testing.T) {
	r := rt(t)
	for _, src := range []string{
		`function f(){ for(;;) rk.get("customer", "CUST-VIP"); }`,
		`function f(){ for(;;) { try { rk.get("customer", "nope"); } catch (e) {} } }`,
		`function f(){ for(;;) rk.log("x"); }`,
		`function f(){ for(;;) console.log("x"); }`,
	} {
		_, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), Limits{CPU: time.Second, MemoryMB: 16, Calls: 10})
		if !errors.Is(err, ErrCallLimit) {
			t.Errorf("%s: want ErrCallLimit, got %v", src, err)
		}
	}
	got, err := r.Call(context.Background(), `function f(){ for (let i=0;i<10;i++) rk.get("customer","CUST-VIP"); return 1; }`, "f", nil, fixtureHost(),
		Limits{CPU: time.Second, MemoryMB: 16, Calls: 10})
	if err != nil || got != float64(1) {
		t.Fatalf("10 calls at a cap of 10: got %v, %v", got, err)
	}
	// The default cap is §5's validate figure.
	var n int
	h := fixtureHost()
	h.Log = func(ctx context.Context, s string) { n++ }
	_, err = r.Call(context.Background(), `function f(){ for(;;) rk.log("x"); }`, "f", nil, h, defaultLimits)
	if !errors.Is(err, ErrCallLimit) || n != DefaultCalls {
		t.Fatalf("default cap: err=%v after %d calls, want ErrCallLimit after %d", err, n, DefaultCalls)
	}
}

// Payload caps: an argument over MaxCallArgBytes or a reply over MaxReplyBytes ends the
// run before Go decodes or the script parses it. The review's 1 MB rk.get loop ran 155 ms
// on a 100 ms budget, much of it in uncounted host time. (The budget here is 1 s because
// building and stringifying 1 MB alone takes about 110 ms of script time under the
// backstop.)
func TestPayloadCaps(t *testing.T) {
	r := rt(t)
	var called atomic.Int32
	h := fixtureHost()
	h.Get = func(ctx context.Context, model, name string) (any, error) { called.Add(1); return nil, nil }
	t0 := time.Now()
	_, err := r.Call(context.Background(), `function f(){ const b="a".repeat(1e6); for(;;) { try { rk.get("customer", b); } catch(e){} } }`, "f", nil, h,
		Limits{CPU: time.Second, MemoryMB: 16})
	el := time.Since(t0)
	t.Logf("1 MB argument: err=%v after %v, host called %d times", err, el, called.Load())
	if !errors.Is(err, ErrPayloadLimit) || called.Load() != 0 {
		t.Fatalf("want ErrPayloadLimit before any host call, got %v (host called %d)", err, called.Load())
	}
	// Just under the cap passes.
	_, err = r.Call(context.Background(), fmt.Sprintf(`function f(){ return rk.get("customer", "a".repeat(%d)); }`, MaxCallArgBytes-64), "f", nil, h, defaultLimits)
	if err != nil {
		t.Fatalf("argument under the cap: %v", err)
	}
	big := strings.Repeat("x", MaxReplyBytes)
	h.Get = func(ctx context.Context, model, name string) (any, error) { return map[string]any{"v": big}, nil }
	_, err = r.Call(context.Background(), `function f(){ try { return rk.get("customer", "x").v.length; } catch (e) { return "caught"; } }`, "f", nil, h, defaultLimits)
	if !errors.Is(err, ErrPayloadLimit) {
		t.Fatalf("reply over the cap: want ErrPayloadLimit, got %v", err)
	}
	// A huge host error message is truncated, not copied into the script whole.
	h.Get = func(ctx context.Context, model, name string) (any, error) { return nil, errors.New(big) }
	got, err := r.Call(context.Background(), `function f(){ try { rk.get("customer", "x"); } catch (e) { return e.message.length; } }`, "f", nil, h, defaultLimits)
	if err != nil || got.(float64) > float64(maxErrorReplyBytes) {
		t.Fatalf("error reply: got %v, %v; want at most %d bytes", got, err, maxErrorReplyBytes)
	}
}

// Go-side work for the script (decoding its arguments, encoding replies, error replies)
// counts as script time: only the host function itself is subtracted.
func TestHostGlueCountsAsScriptTime(t *testing.T) {
	r := rt(t)
	h := fixtureHost()
	slowArgs := `function f(){ const b="a".repeat(60000); for(;;) { try { rk.get("customer", b); } catch(e){} } }`
	t0 := time.Now()
	_, err := r.Call(context.Background(), slowArgs, "f", nil, h, Limits{CPU: 100 * time.Millisecond, MemoryMB: 16, Calls: 1000000})
	el := time.Since(t0)
	t.Logf("60 KB arguments in a loop: err=%v after %v", err, el)
	if !errors.Is(err, ErrCPULimit) || el > 100*time.Millisecond+Grace+cutSlack {
		t.Fatalf("want ErrCPULimit within budget + grace, got %v after %v", err, el)
	}
}

func TestSourceCap(t *testing.T) {
	r := rt(t)
	src := "function f(){ return 1" + strings.Repeat("+1", MaxSourceBytes/2) + "; }"
	t0 := time.Now()
	_, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), defaultLimits)
	if !errors.Is(err, ErrSourceLimit) || time.Since(t0) > 10*time.Millisecond {
		t.Fatalf("%d-byte source: want ErrSourceLimit at once, got %v after %v", len(src), err, time.Since(t0))
	}
	// The review's 2 MB parse case, under the cap's size, is cut by the budget anyway.
	src = "function f(){ return 1" + strings.Repeat("+1", MaxSourceBytes/2-40) + "; }"
	t0 = time.Now()
	got, err := r.Call(context.Background(), src, "f", nil, fixtureHost(), Limits{CPU: 100 * time.Millisecond, MemoryMB: 16})
	t.Logf("%d-byte source: got=%v err=%v after %v", len(src), got, err, time.Since(t0))
	if err != nil && !isLimitOrDeadline(err) {
		var se *ScriptError
		if !errors.As(err, &se) {
			t.Fatalf("under the cap: %v", err)
		}
	}
}

// M5: a built-in that fails without throwing (no pending exception) is an internal or
// memory failure, not a script error with the text "[uninitialized]".
func TestNoPendingExceptionIsNotAScriptError(t *testing.T) {
	r := rt(t)
	_, err := r.Call(context.Background(), `function f(){ return "é".repeat(3e6).normalize("NFD").length; }`, "f", nil, fixtureHost(),
		Limits{CPU: 2 * time.Second, MemoryMB: 16})
	t.Logf("normalize: %v", err)
	var se *ScriptError
	if errors.As(err, &se) {
		t.Fatalf("got a ScriptError %q, want ErrMemoryLimit or ErrInternal", se.Message)
	}
	if !errors.Is(err, ErrMemoryLimit) && !errors.Is(err, ErrInternal) {
		t.Fatalf("want ErrMemoryLimit or ErrInternal, got %v", err)
	}
}

// §5 recursion: the depth before the RangeError depends on the path, about 150-800
// frames. The same cases are in the parity corpus, so the browser is held to them.
func TestRecursionDepthByPath(t *testing.T) {
	r := rt(t)
	locals := make([]string, 60)
	sum := make([]string, 60)
	for i := range locals {
		locals[i] = fmt.Sprintf("let v%d=n+%d;", i, i)
		sum[i] = fmt.Sprintf("v%d", i)
	}
	cases := []struct {
		name     string
		src      string
		min, max float64
	}{
		{"plain", `function f(){ let d=0; function g(n){ d=n; return g(n+1)+1; } try { g(0); } catch(e){ return [e.name, d]; } }`, 600, 1000},
		{"60 locals", `function f(){ let d=0; function g(n){ d=n; ` + strings.Join(locals, "") + ` return g(n+1)+` + strings.Join(sum, "+") + `; } try { g(0); } catch(e){ return [e.name, d]; } }`, 200, 600},
		{"via map", `function f(){ let d=0; function g(n){ d=n; return [n].map(x=>g(x+1))[0]; } try { g(0); } catch(e){ return [e.name, d]; } }`, 150, 600},
		{"via sort", `function f(){ let d=0; function g(n){ d=n; [2,1].sort(()=>{ g(n+1); return 0; }); } try { g(0); } catch(e){ return [e.name, d]; } }`, 100, 600},
		{"via forEach", `function f(){ let d=0; function g(n){ d=n; [n].forEach(x=>g(x+1)); } try { g(0); } catch(e){ return [e.name, d]; } }`, 150, 600},
		{"via reduce", `function f(){ let d=0; function g(n){ d=n; return [n].reduce((a,x)=>g(x+1), 0); } try { g(0); } catch(e){ return [e.name, d]; } }`, 150, 600},
	}
	for _, tc := range cases {
		got, err := r.Call(context.Background(), tc.src, "f", nil, fixtureHost(), defaultLimits)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		a, _ := got.([]any)
		if len(a) != 2 || a[0] != "RangeError" {
			t.Errorf("%s: got %v, want a caught RangeError", tc.name, got)
			continue
		}
		d := a[1].(float64)
		t.Logf("%-12s depth %v", tc.name, d)
		if d < tc.min || d > tc.max {
			t.Errorf("%s: depth %v outside [%v, %v]", tc.name, d, tc.min, tc.max)
		}
	}
}

// A1/§9: 50 concurrent calls in an open loop. Typical validates arrive at a fixed 400/s
// for 5 s (2,000 calls) whether or not earlier ones finished, latency measured from the
// scheduled arrival, in the default shape (bound inside Runtime). Asserts no errors; the
// p99 < 3x p50 target is logged, not asserted, because it depends on the machine's load.
func TestOpenLoop400(t *testing.T) {
	if testing.Short() {
		t.Skip("5 s open loop")
	}
	r := rt(t)
	for i := 0; i < 50; i++ {
		r.Call(context.Background(), typicalSrc, "f", typicalArg, fixtureHost(), defaultLimits)
	}
	const rate, n = 400, 2000
	res := openLoop(r, rate, n, defaultLimits)
	if len(res.lat) == 0 {
		t.Fatalf("no successful calls, first error %v", res.firstErr)
	}
	var sum time.Duration
	for _, d := range res.lat {
		sum += d
	}
	p50, p99 := pct(res.lat, 0.50), pct(res.lat, 0.99)
	verdict := "PASS"
	if res.errs > 0 || p99 > 3*p50 {
		verdict = "FAIL"
	}
	t.Logf("open loop %d/s x %d, MaxInFlight %d: errors %d, p50 %v, p90 %v, p99 %v, mean %v, max %v, p99/p50 %.2f, max in flight %d: %s",
		rate, n, DefaultMaxInFlight(), res.errs, p50, pct(res.lat, 0.90), p99, sum/time.Duration(len(res.lat)), pct(res.lat, 1),
		float64(p99)/float64(p50), res.maxInflight, verdict)
	if res.errs > 0 {
		t.Fatalf("%d errors, first %v", res.errs, res.firstErr)
	}
}

// An empty raw reply is null, and a truncated error message stays valid UTF-8.
func TestHostReplyEdges(t *testing.T) {
	r := rt(t)
	h := fixtureHost()
	h.Get = func(ctx context.Context, model, name string) (any, error) { return json.RawMessage(nil), nil }
	got, err := r.Call(context.Background(), `function f(){ return rk.get("customer", "x") === null; }`, "f", nil, h, defaultLimits)
	if err != nil || got != true {
		t.Fatalf("empty raw reply: got %v, %v; want null", got, err)
	}
	h.Get = func(ctx context.Context, model, name string) (any, error) {
		return nil, errors.New(strings.Repeat("é", maxErrorReplyBytes))
	}
	got, err = r.Call(context.Background(), `function f(){ try { rk.get("customer", "x"); } catch (e) { return e.message; } }`, "f", nil, h, defaultLimits)
	s, _ := got.(string)
	if err != nil || len(s) == 0 || len(s) > maxErrorReplyBytes || strings.ContainsRune(s, '�') {
		t.Fatalf("truncated error: %d bytes, %v", len(s), err)
	}
}
