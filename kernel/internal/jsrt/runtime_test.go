package jsrt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	sharedRT  *Runtime
	sharedErr error
)

func rt(t testing.TB) *Runtime {
	t.Helper()
	if sharedRT == nil && sharedErr == nil {
		sharedRT, sharedErr = New(context.Background(), Options{})
	}
	if sharedErr != nil {
		t.Fatalf("NewRuntime: %v", sharedErr)
	}
	return sharedRT
}

var customers = map[string]map[string]any{
	"CUST-VIP":  {"name": "CUST-VIP", "vip": true},
	"CUST-BASE": {"name": "CUST-BASE", "vip": false},
}

func fixtureHost() testHost {
	return testHost{
		Get: func(ctx context.Context, model, name string) (any, error) {
			if model != "customer" {
				return nil, fmt.Errorf("unknown model %q", model)
			}
			c, ok := customers[name]
			if !ok {
				return nil, fmt.Errorf("%s %q not found", model, name)
			}
			return c, nil
		},
		Find: func(ctx context.Context, model, filter string, limit int) (any, error) { return nil, nil },
		Log:  func(context.Context, string) {},
	}
}

var defaultLimits = Limits{CPU: 200 * time.Millisecond, MemoryMB: 16}

// The 0108 §2 example, verbatim.
const validateSrc = `function validate(doc, ctx) {
  if (doc.tgl_kirim < doc.tgl_pesan && !rk.get("customer", doc.customer).vip) {
    return { error: "Tanggal kirim harus sesudah tanggal pesan.", field: "tgl_kirim" };
  }
}`

func TestCallValidate(t *testing.T) {
	r := rt(t)
	doc := map[string]any{"tgl_pesan": "2026-12-10", "tgl_kirim": "2026-12-01", "customer": "CUST-BASE"}
	got, err := r.Call(context.Background(), validateSrc, "validate", doc, fixtureHost(), defaultLimits)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("want object, got %T %v", got, got)
	}
	if m["field"] != "tgl_kirim" || m["error"] != "Tanggal kirim harus sesudah tanggal pesan." {
		t.Fatalf("unexpected result %v", m)
	}

	doc["customer"] = "CUST-VIP"
	got, err = r.Call(context.Background(), validateSrc, "validate", doc, fixtureHost(), defaultLimits)
	if err != nil {
		t.Fatalf("Call (vip): %v", err)
	}
	if got != nil {
		t.Fatalf("vip: want nothing, got %v", got)
	}
}

func TestNoEval(t *testing.T) {
	r := rt(t)
	for _, expr := range []string{
		`new Function("return 1")()`,
		`(0,eval)("1")`,
		`eval("1")`,
		`(function(){}).constructor("return 1")()`,
		`(async function(){}).constructor("return 1")`,
		`(function*(){}).constructor("yield 1")`,
		`(async function*(){}).constructor("yield 1")`,
		`Reflect.construct(Object.getPrototypeOf(function(){}).constructor, ["return 1"])()`,
	} {
		src := "function run() { return " + expr + "; }"
		_, err := r.Call(context.Background(), src, "run", nil, fixtureHost(), defaultLimits)
		var se *ScriptError
		if !errors.As(err, &se) {
			t.Errorf("%s: want a ScriptError (throw), got %v", expr, err)
			continue
		}
		// The realm has no eval hook (no JS_AddIntrinsicEval): the names are gone and the
		// constructors that would compile a string throw from inside the engine.
		if !strings.Contains(se.Message, "is not defined") && !strings.Contains(se.Message, "eval is not supported") {
			t.Errorf("%s: threw %q, want a ReferenceError or \"eval is not supported\"", expr, se.Message)
		}
	}
}

// The build links no qjs:std, qjs:os or qjs:bjson module and sets no module loader, so
// import() has nothing to load: every specifier rejects, and nothing in the realm can
// evaluate a string. There is no source scan any more; the word import is fine in
// strings and comments. Static import is a SyntaxError in a script.
func TestDynamicImportReachesNothing(t *testing.T) {
	r := rt(t)
	src := `// a comment that says import("qjs:std")
function run() {
  const out = { word: "import" };
  for (const spec of ["qjs:std", "qjs:os", "qjs:bjson", "std", "./x.js", "data:text/javascript,1", ""]) {
    import(spec).then(m => { out[spec] = "loaded " + Object.keys(m); },
                      e => { out[spec] = e.name + ": " + e.message; });
  }
  return out;
}`
	got, err := r.Call(context.Background(), src, "run", nil, fixtureHost(), defaultLimits)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	m := got.(map[string]any)
	t.Logf("%v", m)
	if m["word"] != "import" {
		t.Errorf("the word import in a string: %v", m["word"])
	}
	for _, spec := range []string{"qjs:std", "qjs:os", "qjs:bjson", "std", "./x.js", "data:text/javascript,1", ""} {
		v, _ := m[spec].(string)
		if !strings.Contains(v, "could not load module") {
			t.Errorf("import(%q) settled as %q, want a rejection", spec, v)
		}
	}
	for _, src := range []string{
		`import * as std from "qjs:std"; function run() { return 1; }`,
		`function run() { return \u0069mport("qjs:std"); }`,
		`function run() { return im\u0070ort("qjs:std"); }`,
	} {
		_, err := r.Call(context.Background(), src, "run", nil, fixtureHost(), defaultLimits)
		var se *ScriptError
		if !errors.As(err, &se) {
			t.Errorf("%s: want a ScriptError, got %v", src, err)
		} else {
			t.Logf("%s: %v", src, err)
		}
	}
}

func TestNoAmbient(t *testing.T) {
	r := rt(t)
	src := `function run() {
  return {
    fetch: typeof fetch, require: typeof require, std: typeof std, os: typeof os,
    bjson: typeof bjson, setTimeout: typeof setTimeout, print: typeof print,
    now: Date.now(), dateNow: new Date().getTime(),
  };
}`
	now := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	h := fixtureHost()
	h.Now = now
	got, err := r.Call(context.Background(), src, "run", nil, h, defaultLimits)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	m := got.(map[string]any)
	for _, k := range []string{"fetch", "require", "std", "os", "bjson", "setTimeout", "print"} {
		if m[k] != "undefined" {
			t.Errorf("typeof %s = %v, want undefined", k, m[k])
		}
	}
	want := float64(now.UnixMilli())
	if m["now"] != want || m["dateNow"] != want {
		t.Errorf("Date.now() = %v / new Date() = %v, want host time %v", m["now"], m["dateNow"], want)
	}
}

func TestFreshInstance(t *testing.T) {
	r := rt(t)
	if _, err := r.Call(context.Background(), `function run() { globalThis.x = 1; }`, "run", nil, fixtureHost(), defaultLimits); err != nil {
		t.Fatalf("first call: %v", err)
	}
	got, err := r.Call(context.Background(), `function run() { return typeof x; }`, "run", nil, fixtureHost(), defaultLimits)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got != "undefined" {
		t.Fatalf("typeof x = %v in the next call, want undefined", got)
	}
}

func TestCPULimit(t *testing.T) {
	r := rt(t)
	start := time.Now()
	_, err := r.Call(context.Background(), `function run() { while(true){} }`, "run", nil, fixtureHost(),
		Limits{CPU: 50 * time.Millisecond, MemoryMB: 16})
	el := time.Since(start)
	if !errors.Is(err, ErrCPULimit) {
		t.Fatalf("want ErrCPULimit, got %v", err)
	}
	if el < 30*time.Millisecond || el > 70*time.Millisecond {
		t.Fatalf("cut after %v, want 50ms ±20ms", el)
	}
	t.Logf("cut after %v", el)
}

func TestMemoryLimit(t *testing.T) {
	r := rt(t)
	var d callDebug
	debugAfterCall = func(x callDebug) { d = x }
	defer func() { debugAfterCall = nil }()
	start := time.Now()
	_, err := r.Call(context.Background(), `function run() { let a=[]; for(;;) a.push("x".repeat(1e5)); }`, "run", nil, fixtureHost(),
		Limits{CPU: 5 * time.Second, MemoryMB: 16})
	t.Logf("err=%v elapsed=%v linear memory=%d/%d bytes, JS heap at the out-of-memory=%d/%d bytes", err, time.Since(start), d.mem, d.limit, d.oomHeap, d.heapLimit)
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("want ErrMemoryLimit, got %v", err)
	}
	// Either limit may cut first: JS_SetMemoryLimit (heap near its limit) or the page limit
	// (malloc fails while the heap is below its limit, from fragmentation). Linear memory
	// never passes the page limit.
	if d.limit != 16<<20 || d.mem > d.limit || d.oomHeap == 0 || d.oomHeap > d.heapLimit {
		t.Fatalf("at the cut: JS heap %d of %d, linear memory %d of %d", d.oomHeap, d.heapLimit, d.mem, d.limit)
	}
}

// Math.random is seeded from the WASI clock, which reads Host.Now: the same Now
// replays the same sequence, a different Now gives a different one.
func TestRandomSeededByHostNow(t *testing.T) {
	r := rt(t)
	src := `function run() { return [Math.random(), Math.random()]; }`
	call := func(now time.Time) []any {
		h := fixtureHost()
		h.Now = now
		got, err := r.Call(context.Background(), src, "run", nil, h, defaultLimits)
		if err != nil {
			t.Fatalf("Call: %v", err)
		}
		return got.([]any)
	}
	t1 := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	a, b, c := call(t1), call(t1), call(t1.Add(time.Second))
	t.Logf("same Now: %v %v; other Now: %v", a, b, c)
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatalf("same Now gave %v then %v", a, b)
	}
	if fmt.Sprint(a) == fmt.Sprint(c) {
		t.Fatalf("different Now gave the same %v", a)
	}
}

// The arg reaches the script through JSON.parse, so a "__proto__" key is an own
// data property, not a prototype assignment.
func TestArgProtoKeyIsOwnProperty(t *testing.T) {
	r := rt(t)
	src := `function run(doc) {
  return { own: Object.prototype.hasOwnProperty.call(doc, "__proto__"), polluted: doc.polluted === true };
}`
	arg := map[string]any{"__proto__": map[string]any{"polluted": true}}
	got, err := r.Call(context.Background(), src, "run", arg, fixtureHost(), defaultLimits)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	m := got.(map[string]any)
	if m["own"] != true || m["polluted"] != false {
		t.Fatalf("got %v, want __proto__ as an own property and no inherited fields", m)
	}
}

func TestScriptErrorLine(t *testing.T) {
	r := rt(t)
	src := "function run() {\n  let a = 1;\n  throw new Error(\"x\");\n}"
	_, err := r.Call(context.Background(), src, "run", nil, fixtureHost(), defaultLimits)
	var se *ScriptError
	if !errors.As(err, &se) {
		t.Fatalf("want ScriptError, got %v", err)
	}
	if se.Line != 3 || !strings.Contains(se.Message, "x") {
		t.Fatalf("got line %d message %q, want line 3 message x", se.Line, se.Message)
	}
}

// A1: a working stack limit. Runaway recursion throws a catchable RangeError with a
// line, and the next call is unaffected.
func TestDeepRecursionThrowsRangeError(t *testing.T) {
	r := rt(t)
	got, err := r.Call(context.Background(), `function run() {
  let depth = 0;
  function f(n) { depth = n; return f(n + 1) + 1; }
  try { f(0); } catch (e) { return { name: e.name, msg: e.message, range: e instanceof RangeError, depth: depth }; }
  return "no throw";
}`, "run", nil, fixtureHost(), defaultLimits)
	if err != nil {
		t.Fatalf("caught case: %v", err)
	}
	m, _ := got.(map[string]any)
	t.Logf("caught: %v", m)
	if m["range"] != true || m["name"] != "RangeError" {
		t.Fatalf("want a caught RangeError, got %v", got)
	}
	// The JS stack limit is sized for a browser Worker's native stack (rk_glue.c).
	if d, _ := m["depth"].(float64); d < 600 {
		t.Errorf("recursion depth %v before the RangeError, want at least 600", d)
	}

	_, err = r.Call(context.Background(), "function run() {\n  function f(n) { return f(n + 1) + 1; }\n  return f(0);\n}", "run", nil, fixtureHost(), defaultLimits)
	var se *ScriptError
	if !errors.As(err, &se) || !strings.Contains(se.Message, "call stack") || se.Line != 2 {
		t.Fatalf("uncaught: want ScriptError about the call stack at line 2, got %v", err)
	}
	t.Logf("uncaught: %v", err)

	// Recursion through native frames (JSON.stringify of a deep object, a toString loop).
	// 2 s budget: building and stringifying the 1e5-deep array takes about 270 ms under the
	// backstop (120 ms without), and this is a recursion check, not a CPU one.
	for _, src := range []string{
		`function run() { let a = []; for (let i = 0; i < 1e5; i++) a = [a]; try { String(a); } catch (e) { return e.name; } return "ok"; }`,
		`function run() { const o = { toString() { return String(this); } }; try { String(o); } catch (e) { return e.name; } return "ok"; }`,
		`function run() { const p = new Proxy({}, { get(t, k, r) { return r[k]; } }); try { p.x; } catch (e) { return e.name; } return "ok"; }`,
	} {
		got, err := r.Call(context.Background(), src, "run", nil, fixtureHost(), Limits{CPU: 2 * time.Second, MemoryMB: 16})
		t.Logf("%.60s... -> %v %v", src, got, err)
		if err != nil || (got != "RangeError" && got != "ok") {
			t.Errorf("%s: got %v, %v", src, got, err)
		}
	}
	got, err = r.Call(context.Background(), `function run() { return 1 + 1; }`, "run", nil, fixtureHost(), defaultLimits)
	if err != nil || got != float64(2) {
		t.Fatalf("next call: got %v, %v", got, err)
	}
}

// quickjs-ng makes every InternalError uncatchable. A script that throws one must still
// be reported as its own error, not as a limit.
func TestScriptInternalErrorIsNotALimit(t *testing.T) {
	r := rt(t)
	_, err := r.Call(context.Background(), `function run() { throw new InternalError("mine"); }`, "run", nil, fixtureHost(), defaultLimits)
	var se *ScriptError
	if !errors.As(err, &se) || se.Message != "mine" {
		t.Fatalf("want ScriptError mine, got %v", err)
	}
}
