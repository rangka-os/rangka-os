package scriptspike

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
		sharedRT, sharedErr = NewRuntime(context.Background())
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

func fixtureHost() Host {
	return Host{
		Get: func(model, name string) (map[string]any, error) {
			if model != "customer" {
				return nil, fmt.Errorf("unknown model %q", model)
			}
			c, ok := customers[name]
			if !ok {
				return nil, fmt.Errorf("%s %q not found", model, name)
			}
			return c, nil
		},
		Find: func(model, filter string, limit int) ([]map[string]any, error) { return nil, nil },
		Log:  func(string) {},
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
		if !strings.Contains(se.Message, "is not defined") && !strings.Contains(se.Message, "code generation from strings is disabled") {
			t.Errorf("%s: threw %q, want a ReferenceError or the code-generation refusal", expr, se.Message)
		}
	}
}

// import() would reach the qjs:std / qjs:os / qjs:bjson native modules that the
// build links in (std.evalScript and bjson.read are eval by another name).
// The escaped spellings are refused by the parser, not by the source scan.
func TestNoDynamicImport(t *testing.T) {
	r := rt(t)
	for _, src := range []string{
		`function run() { return import("qjs:std"); }`,
		`function run() { return \u0069mport("qjs:std"); }`,
		`function run() { return import ("qjs:bjson"); }`,
		`function run() { return im\u0070ort("qjs:std"); }`,
		`function run() { return i\u{6D}port("qjs:std"); }`,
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
	var memBytes, limitBytes uint64
	debugAfterCall = func(mem, limit uint64) { memBytes, limitBytes = mem, limit }
	defer func() { debugAfterCall = nil }()
	start := time.Now()
	_, err := r.Call(context.Background(), `function run() { let a=[]; for(;;) a.push("x".repeat(1e5)); }`, "run", nil, fixtureHost(),
		Limits{CPU: 5 * time.Second, MemoryMB: 16})
	t.Logf("err=%v elapsed=%v memory=%d/%d bytes", err, time.Since(start), memBytes, limitBytes)
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("want ErrMemoryLimit, got %v", err)
	}
	// A real page-limit cut leaves the instance at the limit: the failing request
	// is one ~100 KB string, so the grown memory must be within 1 MiB of it.
	if limitBytes != 16<<20 || memBytes > limitBytes || memBytes < limitBytes-1<<20 {
		t.Fatalf("memory %d bytes at the cut, want within 1 MiB below the %d-byte limit", memBytes, limitBytes)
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

// Not in the brief: the quickjs-ng stack check is off under WASI, so runaway
// recursion traps the instance instead of throwing RangeError. It must still end
// as a script error, and the next call must be unaffected.
func TestStackOverflowContained(t *testing.T) {
	r := rt(t)
	_, err := r.Call(context.Background(), `function run() { function f(n) { return f(n + 1) + 1; } return f(0); }`, "run", nil, fixtureHost(), defaultLimits)
	var se *ScriptError
	if !errors.As(err, &se) {
		t.Fatalf("want ScriptError, got %v", err)
	}
	t.Logf("recursion: %v", err)
	got, err := r.Call(context.Background(), `function run() { return 1 + 1; }`, "run", nil, fixtureHost(), defaultLimits)
	if err != nil || got != float64(2) {
		t.Fatalf("next call: got %v, %v", got, err)
	}
}
