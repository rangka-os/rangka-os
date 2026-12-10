package jsrt

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// The handler's second argument is the host's ctx, as JSON.
func TestCtxArgument(t *testing.T) {
	r := rt(t)
	res, err := r.Run(context.Background(), Run{Source: `function after_save(doc, ctx) { return [ctx.run_id, ctx.before.a, doc.b]; }`,
		Func: "after_save", Arg: map[string]any{"b": 2}, Ctx: map[string]any{"run_id": "job_7", "before": map[string]any{"a": 1}}})
	if err != nil || *res.Raw != `["job_7",1,2]` {
		t.Fatalf("%v %v", res.Raw, err)
	}
	res, err = r.Run(context.Background(), Run{Source: `function f(doc, ctx) { return Object.keys(ctx).length; }`, Func: "f"})
	if err != nil || *res.Raw != "0" {
		t.Fatalf("nil ctx is {}: %v %v", res.Raw, err)
	}
}

// The server realm has every rk.* call of 0108 §3 and no form; the form realm has only the shared calls and form.*.
func TestRealms(t *testing.T) {
	r := rt(t)
	src := `function f() { return [Object.getOwnPropertyNames(rk).sort().join(","), typeof form === "object" ? Object.getOwnPropertyNames(form).sort().join(",") : "none", Object.isFrozen(rk)]; }`
	res, err := r.Run(context.Background(), Run{Source: src, Func: "f", Mode: Server})
	if err != nil || *res.Raw != `["connector,create,find,get,log,notify,now,org,transition,tz,update,user","none",true]` {
		t.Fatalf("server realm: %v %v", res.Raw, err)
	}
	res, err = r.Run(context.Background(), Run{Source: src, Func: "f", Mode: Form})
	if err != nil || *res.Raw != `["find,get,log,now,org,tz,user","hide,message,options,readonly,require,set",true]` {
		t.Fatalf("form realm: %v %v", res.Raw, err)
	}
	// form calls reach the host with their own numbers
	var got []Op
	h := Host{Call: func(_ context.Context, op Op, args []any) (any, error) { got = append(got, op); return nil, nil }}
	if _, err := r.Run(context.Background(), Run{Source: `function f() { form.set("a", 1); form.message("x"); rk.tz(); }`, Func: "f", Mode: Form, Host: h}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != OpFormSet || got[1] != OpFormMessage || got[2] != OpTZ {
		t.Fatalf("ops %v", got)
	}
}

// A *Fatal or *LimitError from the host ends the run where it happens, even inside try/catch; any other host error
// is thrown into the script as an Error it may catch.
func TestHostErrorsFatalAndLimit(t *testing.T) {
	r := rt(t)
	h := Host{Call: func(_ context.Context, op Op, args []any) (any, error) {
		switch argString(args, 0) {
		case "fatal":
			return nil, &Fatal{Err: errors.New("a script never writes a ledger")}
		case "rows":
			return nil, ErrRowsLimit
		}
		return nil, errors.New("not found")
	}}
	src := `function f(doc) { try { rk.get(doc.k, "x"); } catch (e) { return "caught: " + e.message; } return "after"; }`
	res, err := r.Run(context.Background(), Run{Source: src, Func: "f", Arg: map[string]any{"k": "other"}, Host: h})
	if err != nil || *res.Raw != `"caught: not found"` {
		t.Fatalf("ordinary error: %v %v", res.Raw, err)
	}
	_, err = r.Run(context.Background(), Run{Source: src, Func: "f", Arg: map[string]any{"k": "fatal"}, Host: h})
	var se *ScriptError
	if !errors.As(err, &se) || se.Message != "a script never writes a ledger" {
		t.Fatalf("fatal: %v", err)
	}
	_, err = r.Run(context.Background(), Run{Source: src, Func: "f", Arg: map[string]any{"k": "rows"}, Host: h})
	if !errors.Is(err, ErrRowsLimit) {
		t.Fatalf("rows: %v", err)
	}
}

// A manifest may lower the memory limit below its tier: the JS heap is cut there.
func TestMemoryBelowTier(t *testing.T) {
	r := rt(t)
	src := `function f() { const a = []; for (let i = 0; i < 12; i++) a.push(new Uint8Array(1 << 20)); return a.length; }`
	if _, err := r.Run(context.Background(), Run{Source: src, Func: "f", Limits: Limits{MemoryMB: 8, CPU: time.Second}}); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("8 MB: %v", err)
	}
	if res, err := r.Run(context.Background(), Run{Source: src, Func: "f", Limits: Limits{MemoryMB: 16, CPU: time.Second}}); err != nil || *res.Raw != "12" {
		t.Fatalf("16 MB: %v %v", res.Raw, err)
	}
	if tier(8) != 16 || tier(17) != 32 || tier(33) != 64 {
		t.Fatal("tiers")
	}
}

// Stats are filled whatever the outcome.
func TestStats(t *testing.T) {
	r := rt(t)
	h := Host{Call: func(context.Context, Op, []any) (any, error) { time.Sleep(5 * time.Millisecond); return nil, nil }}
	res, err := r.Run(context.Background(), Run{Source: `function f() { rk.now(); rk.now(); console.log("x"); throw new Error("no"); }`, Func: "f", Host: h})
	if err == nil || res.Stats.Calls != 3 || res.Stats.HostTime < 10*time.Millisecond || res.Stats.Memory == 0 {
		t.Fatalf("stats %+v err %v", res.Stats, err)
	}
}

// Check asks the engine whether a script compiles, without running it.
func TestCheck(t *testing.T) {
	r := rt(t)
	if err := r.Check(context.Background(), "function validate(doc) { while (true) {} }"); err != nil {
		t.Fatalf("a valid script: %v", err)
	}
	err := r.Check(context.Background(), "function f() {\n  let let = 1;\n}")
	var se *ScriptError
	if !errors.As(err, &se) || se.Line != 2 {
		t.Fatalf("syntax error: %v", err)
	}
	if err := r.Check(context.Background(), strings.Repeat(" ", MaxSourceBytes+1)); !errors.Is(err, ErrSourceLimit) {
		t.Fatalf("source cap: %v", err)
	}
}

// The validators' lexical check (meta.ScriptLexCheck, mirrored in rangka_validate.py) agrees with QuickJS on the
// validator corpus: every source it refuses, QuickJS refuses, and every source of the corpus it accepts compiles.
// Grammar errors it cannot see (the last group) are left to the kernel's compile in the change-set preview.
func TestValidatorLexerAgreesWithQuickJS(t *testing.T) {
	r := rt(t)
	accepted := []string{
		"function validate(doc, ctx) {\n  if (doc.a < doc.b && !rk.get(\"customer\", doc.c).vip) return { error: \"x\", field: \"a\" };\n}",
		"function validate(doc) { const re = /[/\\]]+/gi; return re.test(doc.x) ? undefined : { error: `a ${doc.x} b ${`n${1}`}` }; }",
		"// comment\n/* block */ function api(body) { return body.a / 2 / 3; }",
		"function f(x) { return x\n/ 2 / 1; }",
		"function f() { const o = { import: 1, export: 2 }; return o.import + o.export; }",
		"function f() { return import('x'); }",
		"function f() { return `${ {a: 1}.a }`; }",
		"function f() { return '\\'' + \"\\\"\" + `\\``; }",
		"function f() { label: for (;;) { break label; } return /=/.source; }",
		"function f(a) { return a?.b ?? [1, 2, 3].map((x) => x * 2); }",
	}
	refused := []string{
		"function f() { return 'abc; }",
		"function f() { return \"a\nb\"; }",
		"function f() { return `abc; }",
		"function f() { return `a ${b`; }",
		"function f() { /* never closed }",
		"function f() { return /abc; }",
		"function f() { return [1, 2); }",
		"function f() { if (x) { return 1; }",
		"function f() { return 1; } }",
		"import x from 'y';\nfunction f() {}",
		"export function f() {}",
	}
	grammarOnly := []string{"function f() { let let = 1; }", "function f() { return 1 +; }"}
	for _, src := range accepted {
		if _, _, msg := meta.ScriptLexCheck(src); msg != "" {
			t.Errorf("lexer refuses %q: %s", src, msg)
		}
		if err := r.Check(context.Background(), src); err != nil {
			t.Errorf("QuickJS refuses %q: %v", src, err)
		}
	}
	for _, src := range refused {
		if _, _, msg := meta.ScriptLexCheck(src); msg == "" {
			t.Errorf("lexer accepts %q", src)
		}
		if err := r.Check(context.Background(), src); err == nil {
			t.Errorf("QuickJS accepts %q", src)
		}
	}
	for _, src := range grammarOnly {
		if _, _, msg := meta.ScriptLexCheck(src); msg != "" {
			t.Errorf("grammar-only case refused by the lexer %q: %s", src, msg)
		}
		if err := r.Check(context.Background(), src); err == nil {
			t.Errorf("QuickJS accepts %q", src)
		}
	}
}
