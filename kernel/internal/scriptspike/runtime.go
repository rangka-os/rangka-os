// Package scriptspike is a throwaway spike for contract 0108 (sandboxed scripts).
// It runs a quickjs-ng WASI build (qjs.wasm, taken from github.com/fastschema/qjs
// v0.0.6, MIT, sha256 88fcbeea...89b7) under wazero with no WASI capabilities: every WASI import is a local stub,
// and the only real import is env.jsFunctionProxy, which backs rk.get/find/log.
package scriptspike

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
)

//go:embed qjs.wasm
var qjsWasm []byte

var (
	ErrCPULimit    = errors.New("script_limit cpu")
	ErrMemoryLimit = errors.New("script_limit memory")
)

// ScriptError is a script that threw or failed to parse.
type ScriptError struct {
	Message string
	Line    int // 0 when unknown
}

func (e *ScriptError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("script_failed: %s (line %d)", e.Message, e.Line)
	}
	return "script_failed: " + e.Message
}

type Limits struct {
	CPU      time.Duration
	MemoryMB int
}

// Host is what a script can reach. Now is the request time that Date.now() and
// the Math.random seed see; zero means the wall clock at the start of Call.
type Host struct {
	Get  func(model, name string) (map[string]any, error)
	Find func(model, filter string, limit int) ([]map[string]any, error)
	Log  func(string)
	Now  time.Time
	// GetCtx and FindCtx are the context-aware forms and win over Get and Find.
	// ctx is cancelled when the request deadline or the CPU limit ends, so a host
	// call that selects on ctx.Done() lets the runtime tear the instance down at
	// once. A host call that ignores ctx cannot be interrupted (Go cannot kill it).
	GetCtx func(ctx context.Context, model, name string) (map[string]any, error)
	// GetRaw and FindRaw return ready-made JSON, which is copied into the script
	// verbatim (key order kept). They win over every other form. The parity corpus
	// uses them so the host does not reorder keys the way a Go map would.
	GetRaw  func(model, name string) (json.RawMessage, error)
	FindRaw func(model, filter string, limit int) (json.RawMessage, error)
	FindCtx func(ctx context.Context, model, filter string, limit int) ([]map[string]any, error)
}

// Runtime holds one wazero runtime and compiled module per memory limit.
// wazero sets the page limit on the runtime, not the instance, and there are
// only a few kernel limits (16, 32, 64 MB), so each gets its own.
type Runtime struct {
	cache   wazero.CompilationCache
	noClose bool // spike: WithCloseOnContextDone(false)
	mu      sync.Mutex
	engines map[int]*engine
}

type engine struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
	limit    uint64 // bytes
}

const defaultMemoryMB = 16

// nearLimitSlack: a refused memory.grow leaves the instance this close to its limit.
const nearLimitSlack = 4 << 20

func NewRuntime(ctx context.Context) (*Runtime, error) {
	return NewRuntimeWithOptions(ctx, Options{})
}

// Options are spike knobs for the benchmarks. The zero value is the production shape.
type Options struct {
	DisableCloseOnContextDone bool   // CPU limit cannot be enforced when set
	CacheDir                  string // file-backed wazero compilation cache; "" = in memory
}

func NewRuntimeWithOptions(ctx context.Context, o Options) (*Runtime, error) {
	cache := wazero.NewCompilationCache()
	if o.CacheDir != "" {
		c, err := wazero.NewCompilationCacheWithDir(o.CacheDir)
		if err != nil {
			return nil, err
		}
		cache = c
	}
	r := &Runtime{cache: cache, noClose: o.DisableCloseOnContextDone, engines: map[int]*engine{}}
	if _, err := r.engine(ctx, defaultMemoryMB); err != nil {
		return nil, err
	}
	return r, nil
}

// Close releases the compiled engines and the compilation cache.
func (r *Runtime) Close(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.engines {
		e.rt.Close(ctx)
	}
	r.engines = map[int]*engine{}
	r.cache.Close(ctx)
}

func (r *Runtime) engine(ctx context.Context, mb int) (*engine, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.engines[mb]; ok {
		return e, nil
	}
	pages := uint32(mb) * 16 // 64 KiB pages
	cfg := wazero.NewRuntimeConfig().
		WithCompilationCache(r.cache).
		WithCloseOnContextDone(!r.noClose).
		WithMemoryLimitPages(pages)
	wrt := wazero.NewRuntimeWithConfig(ctx, cfg)
	compiled, err := wrt.CompileModule(ctx, qjsWasm)
	if err != nil {
		return nil, fmt.Errorf("compile qjs.wasm: %w", err)
	}
	if err := instantiateWASIStubs(ctx, wrt, compiled); err != nil {
		return nil, err
	}
	if _, err := wrt.NewHostModuleBuilder("env").
		NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(jsFunctionProxy),
			[]api.ValueType{api.ValueTypeI32, api.ValueTypeI64, api.ValueTypeI32, api.ValueTypeI32},
			[]api.ValueType{api.ValueTypeI64}).
		Export("jsFunctionProxy").
		Instantiate(ctx); err != nil {
		return nil, fmt.Errorf("env module: %w", err)
	}
	e := &engine{rt: wrt, compiled: compiled, limit: uint64(pages) * 65536}
	r.engines[mb] = e
	return e, nil
}

const (
	wasiESUCCESS = 0
	wasiEBADF    = 8
	wasiENOSYS   = 52
)

// instantiateWASIStubs exports a stub for every wasi_snapshot_preview1 import the
// module declares. No filesystem, no preopens, no env, no args, no random; the
// clock reads the host-provided request time; stdout/stderr are discarded.
func instantiateWASIStubs(ctx context.Context, wrt wazero.Runtime, compiled wazero.CompiledModule) error {
	b := wrt.NewHostModuleBuilder("wasi_snapshot_preview1")
	for _, f := range compiled.ImportedFunctions() {
		mod, name, _ := f.Import()
		if mod != "wasi_snapshot_preview1" {
			continue
		}
		var fn api.GoModuleFunc
		switch name {
		case "clock_time_get":
			fn = func(ctx context.Context, m api.Module, s []uint64) {
				m.Memory().WriteUint64Le(uint32(s[2]), stateOf(ctx).nowNs)
				s[0] = wasiESUCCESS
			}
		case "fd_write":
			fn = func(ctx context.Context, m api.Module, s []uint64) {
				iovs, n, out := uint32(s[1]), uint32(s[2]), uint32(s[3])
				var total uint32
				for i := uint32(0); i < n; i++ {
					l, _ := m.Memory().ReadUint32Le(iovs + i*8 + 4)
					total += l
				}
				m.Memory().WriteUint32Le(out, total)
				s[0] = wasiESUCCESS
			}
		case "args_sizes_get", "environ_sizes_get":
			fn = func(ctx context.Context, m api.Module, s []uint64) {
				m.Memory().WriteUint32Le(uint32(s[0]), 0)
				m.Memory().WriteUint32Le(uint32(s[1]), 0)
				s[0] = wasiESUCCESS
			}
		case "args_get", "environ_get":
			fn = func(ctx context.Context, m api.Module, s []uint64) { s[0] = wasiESUCCESS }
		case "fd_prestat_get", "fd_fdstat_get", "fd_close", "fd_read", "fd_seek", "fd_readdir",
			"fd_fdstat_set_flags", "fd_prestat_dir_name":
			fn = func(ctx context.Context, m api.Module, s []uint64) { s[0] = wasiEBADF }
		case "proc_exit":
			fn = func(ctx context.Context, m api.Module, s []uint64) {
				code := uint32(s[0])
				_ = m.CloseWithExitCode(ctx, code)
				panic(sys.NewExitError(code))
			}
		default:
			fn = func(ctx context.Context, m api.Module, s []uint64) { s[0] = wasiENOSYS }
		}
		b.NewFunctionBuilder().WithGoModuleFunction(fn, f.ParamTypes(), f.ResultTypes()).Export(name)
	}
	if _, err := b.Instantiate(ctx); err != nil {
		return fmt.Errorf("wasi stubs: %w", err)
	}
	return nil
}

type stateKey struct{}

type callState struct {
	host  Host
	nowNs uint64
	// oom is set when glue code (not QuickJS) could not malloc. A host-function
	// panic reaches Call wrapped by wazero, so errors.Is(err, errOOM) cannot be
	// relied on; the flag can.
	oom  bool
	ctxp uint64 // JSContext*
}

func stateOf(ctx context.Context) *callState { return ctx.Value(stateKey{}).(*callState) }

// instance is one fresh module instance for one Call.
type instance struct {
	mod  api.Module
	ctxp uint64
}

func (in *instance) call(ctx context.Context, name string, args ...uint64) (uint64, error) {
	return callExport(ctx, in.mod, name, args...)
}

func callExport(ctx context.Context, m api.Module, name string, args ...uint64) (uint64, error) {
	f := m.ExportedFunction(name)
	if f == nil {
		return 0, fmt.Errorf("qjs.wasm has no export %s", name)
	}
	res, err := f.Call(ctx, args...)
	if err != nil {
		return 0, err
	}
	if len(res) == 0 {
		return 0, nil
	}
	// wazero leaves the upper 32 bits of an i32 result undefined.
	if f.Definition().ResultTypes()[0] == api.ValueTypeI32 {
		return uint64(uint32(res[0])), nil
	}
	return res[0], nil
}

func cString(ctx context.Context, m api.Module, s string) (uint64, error) {
	p, err := callExport(ctx, m, "malloc", uint64(len(s)+1))
	if err != nil {
		return 0, err
	}
	if p == 0 {
		return 0, errOOM
	}
	buf := make([]byte, len(s)+1)
	copy(buf, s)
	if !m.Memory().Write(uint32(p), buf) {
		return 0, errors.New("write out of range")
	}
	return p, nil
}

var errOOM = errors.New("out of memory")

// goString converts a JSValue to a Go string via QJS_ToCString.
func goString(ctx context.Context, m api.Module, ctxp, val uint64) (string, error) {
	p, err := callExport(ctx, m, "QJS_ToCString", ctxp, val)
	if err != nil {
		return "", err
	}
	if p == 0 {
		return "", errors.New("ToCString failed")
	}
	packed, ok := m.Memory().ReadUint64Le(uint32(p))
	if !ok {
		return "", errors.New("read out of range")
	}
	b, ok := m.Memory().Read(uint32(packed>>32), uint32(packed))
	if !ok {
		return "", errors.New("read out of range")
	}
	return string(b), nil
}

// jsFunctionProxy backs the single host entry point. The JS side (QJS_FunctionProxy
// in function.c) calls it with argv = [fnId, ctxId, isAsync, promise, op, payload].
func jsFunctionProxy(ctx context.Context, m api.Module, s []uint64) {
	ctxp, argc, argv := s[0], uint32(s[2]), uint32(s[3])
	reply := func(v any, e error) {
		out := map[string]any{"v": v}
		if e != nil {
			out = map[string]any{"e": e.Error()}
		}
		b, err := json.Marshal(out)
		if err != nil {
			b, _ = json.Marshal(map[string]any{"e": err.Error()})
		}
		p, err := cString(ctx, m, string(b))
		if err != nil {
			if errors.Is(err, errOOM) {
				stateOf(ctx).oom = true
			}
			panic(err)
		}
		val, err := callExport(ctx, m, "QJS_NewString", ctxp, p)
		if err != nil {
			panic(err)
		}
		// NewString fails with an exception when the page limit refuses the copy;
		// the script then sees a thrown null, so flag it for run() to map.
		if exc, _ := callExport(ctx, m, "QJS_IsException", val); exc != 0 {
			stateOf(ctx).oom = true
		}
		s[0] = val
	}
	if argc < 6 {
		reply(nil, errors.New("bad host call"))
		return
	}
	arg := func(i uint32) (string, error) {
		raw, ok := m.Memory().ReadUint64Le(argv + 8*i)
		if !ok {
			return "", errors.New("read out of range")
		}
		return goString(ctx, m, ctxp, raw)
	}
	op, err := arg(4)
	if err != nil {
		reply(nil, err)
		return
	}
	payload, err := arg(5)
	if err != nil {
		reply(nil, err)
		return
	}
	var args []any
	if err := json.Unmarshal([]byte(payload), &args); err != nil {
		reply(nil, fmt.Errorf("bad host call payload: %w", err))
		return
	}
	str := func(i int) string {
		if i < len(args) {
			if v, ok := args[i].(string); ok {
				return v
			}
		}
		return ""
	}
	h := stateOf(ctx).host
	switch op {
	case "get":
		switch {
		case h.GetRaw != nil:
			reply(h.GetRaw(str(0), str(1)))
		case h.GetCtx != nil:
			reply(h.GetCtx(ctx, str(0), str(1)))
		case h.Get != nil:
			reply(h.Get(str(0), str(1)))
		default:
			reply(nil, errors.New("rk.get is not available"))
		}
	case "find":
		if h.Find == nil && h.FindCtx == nil && h.FindRaw == nil {
			reply(nil, errors.New("rk.find is not available"))
			return
		}
		limit := 0
		if len(args) > 2 {
			if f, ok := args[2].(float64); ok {
				limit = int(f)
			}
		}
		if h.FindRaw != nil {
			reply(h.FindRaw(str(0), str(1), limit))
		} else if h.FindCtx != nil {
			reply(h.FindCtx(ctx, str(0), str(1), limit))
		} else {
			reply(h.Find(str(0), str(1), limit))
		}
	case "log":
		if h.Log != nil {
			h.Log(str(0))
		}
		reply(nil, nil)
	default:
		reply(nil, fmt.Errorf("unknown host call %q", op))
	}
}

// prelude runs before user code. It installs rk and console, removes ambient
// objects the build adds (std, os, bjson, timers, print...), and removes code
// generation from strings: the eval and Function globals, plus the constructor
// slot on every function-kind prototype, which is how Function stays reachable
// from (function(){}).constructor.
const prelude = `(function () {
  "use strict";
  const host = globalThis.__rk_host;
  const parse = JSON.parse, stringify = JSON.stringify;
  const Err = Error, TypeErr = TypeError, freeze = Object.freeze, defProp = Object.defineProperty;
  function hc(op, args) {
    const r = parse(host(op, stringify(args)));
    if (r.e !== undefined) throw new Err(r.e);
    return r.v;
  }
  const log = (...a) => { hc("log", [a.map(x => typeof x === "string" ? x : stringify(x)).join(" ")]); };
  const rk = freeze({
    get: (model, name) => hc("get", [model, name]),
    find: (model, filter, opts) => hc("find", [model, filter, (opts && opts.limit) || 0]),
    log: log,
  });
  const thrower = function () { throw new TypeErr("code generation from strings is disabled"); };
  for (const f of [function () {}, async function () {}, function* () {}, async function* () {}]) {
    defProp(Object.getPrototypeOf(f), "constructor", { value: thrower, writable: false, configurable: false });
  }
  for (const k of ["eval", "Function", "std", "os", "bjson", "setTimeout", "setInterval", "clearTimeout",
                   "clearInterval", "print", "scriptArgs", "console", "navigator", "gc", "QJS_PROXY_VALUE",
                   "__rk_host"]) {
    delete globalThis[k];
  }
  defProp(globalThis, "rk", { value: rk, writable: false, configurable: false });
  defProp(globalThis, "console", { value: freeze({ log: log }), writable: false, configurable: false });
})();`

const (
	jsEvalTypeGlobal = 0
	jsEvalFlagStrict = 1 << 3
	scriptFile       = "script.js"
)

var (
	identRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	// import() reaches the qjs:std/os/bjson native modules linked into this build
	// (std.evalScript and bjson.read are eval by another name), and the build
	// cannot unregister them, so the source is refused. Conservative: it also
	// refuses the word in strings and comments. Escaped spellings (im\u0070ort)
	// need no rule: quickjs-ng rejects escaped keywords as a SyntaxError.
	importRe = regexp.MustCompile(`\bimport\b`)
	lineRe   = regexp.MustCompile(regexp.QuoteMeta(scriptFile) + `:(\d+)`)
)

// Call runs fn(arg, ctx) from src in a fresh instance and returns its JSON result.
func (r *Runtime) Call(ctx context.Context, src, fn string, arg any, h Host, l Limits) (any, error) {
	raw, err := r.CallRaw(ctx, src, fn, arg, h, l)
	if err != nil || raw == nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal([]byte(*raw), &out); err != nil {
		return nil, fmt.Errorf("result is not JSON: %w", err)
	}
	return out, nil
}

// CallRaw is Call without the final decode: it returns the exact JSON text the
// script's JSON.stringify produced, or nil when the function returned undefined.
// The browser parity check compares this text byte for byte.
func (r *Runtime) CallRaw(ctx context.Context, src, fn string, arg any, h Host, l Limits) (*string, error) {
	if !identRe.MatchString(fn) {
		return nil, fmt.Errorf("bad function name %q", fn)
	}
	if strings.IndexByte(src, 0) >= 0 {
		return nil, &ScriptError{Message: "source contains a NUL byte"}
	}
	if loc := importRe.FindStringIndex(src); loc != nil {
		return nil, &ScriptError{Message: "import is not allowed in scripts", Line: 1 + strings.Count(src[:loc[0]], "\n")}
	}
	argJSON, err := json.Marshal(arg)
	if err != nil {
		return nil, fmt.Errorf("marshal arg: %w", err)
	}
	mb := l.MemoryMB
	if mb <= 0 {
		mb = defaultMemoryMB
	}
	e, err := r.engine(ctx, mb)
	if err != nil {
		return nil, err
	}
	now := h.Now
	if now.IsZero() {
		now = time.Now()
	}
	st := &callState{host: h, nowNs: uint64(now.UnixNano())}
	ctx = context.WithValue(ctx, stateKey{}, st)

	mod, err := e.rt.InstantiateModule(ctx, e.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return nil, fmt.Errorf("instantiate: %w", err)
	}
	defer func() {
		if debugAfterCall != nil {
			debugAfterCall(uint64(mod.Memory().Size()), e.limit)
		}
		mod.Close(context.Background())
	}()
	in := &instance{mod: mod}

	qrt, err := in.call(ctx, "New_QJS", 0, 0, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("New_QJS: %w", err)
	}
	if in.ctxp, err = in.call(ctx, "QJS_GetContext", qrt); err != nil {
		return nil, err
	}
	st.ctxp = in.ctxp
	if err := in.setup(ctx); err != nil {
		return nil, fmt.Errorf("setup: %w", err)
	}

	// The CPU clock starts here: instantiation and the prelude are outside it.
	cpuCtx, cancel := context.WithTimeout(ctx, l.CPU)
	defer cancel()
	return r.run(cpuCtx, ctx, in, e, src, fn, string(argJSON))
}

func (in *instance) setup(ctx context.Context) error {
	proxy, err := in.call(ctx, "QJS_CreateFunctionProxy", in.ctxp, 0, 0, 0)
	if err != nil {
		return err
	}
	global, err := in.call(ctx, "JS_GetGlobalObject", in.ctxp)
	if err != nil {
		return err
	}
	name, err := cString(ctx, in.mod, "__rk_host")
	if err != nil {
		return err
	}
	if _, err := in.call(ctx, "JS_SetPropertyStr", in.ctxp, global, name, proxy); err != nil {
		return err
	}
	v, err := in.eval(ctx, prelude, "<prelude>")
	if err != nil {
		return err
	}
	if exc, _ := in.call(ctx, "QJS_IsException", v); exc != 0 {
		se := in.exception(ctx, nil)
		return fmt.Errorf("prelude threw: %s", se.Message)
	}
	return nil
}

func (in *instance) eval(ctx context.Context, code, file string) (uint64, error) {
	cp, err := cString(ctx, in.mod, code)
	if err != nil {
		return 0, err
	}
	fp, err := cString(ctx, in.mod, file)
	if err != nil {
		return 0, err
	}
	opts, err := in.call(ctx, "QJS_CreateEvalOption", cp, 0, 0, fp, jsEvalTypeGlobal|jsEvalFlagStrict)
	if err != nil {
		return 0, err
	}
	if opts == 0 {
		return 0, errOOM
	}
	return in.call(ctx, "QJS_Eval", in.ctxp, opts)
}

// exception reads the pending exception's message and line.
func (in *instance) exception(ctx context.Context, e *engine) *ScriptError {
	exc, err := in.call(ctx, "JS_GetException", in.ctxp)
	if err != nil {
		return &ScriptError{Message: "exception unreadable: " + err.Error()}
	}
	prop := func(name string) string {
		np, err := cString(ctx, in.mod, name)
		if err != nil {
			return ""
		}
		v, err := in.call(ctx, "JS_GetPropertyStr", in.ctxp, exc, np)
		if err != nil {
			return ""
		}
		if u, _ := in.call(ctx, "QJS_IsUndefined", v); u != 0 {
			return ""
		}
		s, _ := goString(ctx, in.mod, in.ctxp, v)
		return s
	}
	msg := prop("message")
	if msg == "" {
		msg, _ = goString(ctx, in.mod, in.ctxp, exc)
	}
	se := &ScriptError{Message: msg}
	if m := lineRe.FindStringSubmatch(prop("stack")); m != nil {
		se.Line, _ = strconv.Atoi(m[1])
	} else if ln := prop("lineNumber"); ln != "" {
		se.Line, _ = strconv.Atoi(ln)
	}
	return se
}

func (r *Runtime) run(cpuCtx, parent context.Context, in *instance, e *engine, src, fn, argJSON string) (*string, error) {
	st := stateOf(parent)
	fail := func(err error) error {
		if errors.Is(err, errOOM) || st.oom {
			return ErrMemoryLimit
		}
		var ee *sys.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == sys.ExitCodeDeadlineExceeded {
			if parent.Err() != nil {
				return parent.Err()
			}
			return ErrCPULimit
		}
		if errors.As(err, &ee) && ee.ExitCode() == sys.ExitCodeContextCanceled {
			return parent.Err()
		}
		if cpuCtx.Err() != nil && parent.Err() == nil {
			return ErrCPULimit
		}
		// Any other wasm trap. In this build the usual one is deep recursion: the
		// quickjs-ng stack check is off under WASI, so the shadow stack runs out of
		// bounds instead of throwing RangeError. The instance is discarded.
		msg := err.Error()
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		return &ScriptError{Message: "script aborted: " + msg}
	}
	check := func(v uint64) error {
		exc, err := in.call(cpuCtx, "QJS_IsException", v)
		if err != nil {
			return fail(err)
		}
		if exc == 0 {
			return nil
		}
		se := in.exception(cpuCtx, e)
		if cpuCtx.Err() != nil && parent.Err() == nil {
			return ErrCPULimit
		}
		// quickjs-ng throws its own "out of memory", or a bare null when it runs
		// out of memory while already handling one (JSON.parse of a big find).
		// A script can throw either text itself, so the text only counts when the
		// instance memory is within nearLimitSlack of the page limit.
		sz := uint64(in.mod.Memory().Size())
		nearLimit := sz+nearLimitSlack >= e.limit
		if st.oom || (nearLimit && (se.Message == "null" || strings.Contains(se.Message, "out of memory"))) {
			return ErrMemoryLimit
		}
		return se
	}

	v, err := in.eval(cpuCtx, src, scriptFile)
	if err != nil {
		return nil, fail(err)
	}
	if err := check(v); err != nil {
		return nil, err
	}
	driver := `(function () {
  const f = globalThis[` + strconv.Quote(fn) + `];
  if (typeof f !== "function") throw new TypeError(` + strconv.Quote(fn+" is not defined") + `);
  const r = f(JSON.parse(` + jsString(argJSON) + `), {});
  return r === undefined ? undefined : JSON.stringify(r);
})()`
	v, err = in.eval(cpuCtx, driver, "<driver>")
	if err != nil {
		return nil, fail(err)
	}
	if err := check(v); err != nil {
		return nil, err
	}
	if u, err := in.call(cpuCtx, "QJS_IsUndefined", v); err != nil {
		return nil, fail(err)
	} else if u != 0 {
		return nil, nil
	}
	s, err := goString(cpuCtx, in.mod, in.ctxp, v)
	if err != nil {
		return nil, fail(err)
	}
	return &s, nil
}

// debugAfterCall, when set (tests only), sees the instance's memory size and
// limit just before the instance is closed.
var debugAfterCall func(memBytes, limitBytes uint64)

// jsString quotes s as a JS string literal. JSON string syntax is valid JS
// (ES2019 allows U+2028/U+2029 in literals).
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func newModCfg() wazero.ModuleConfig {
	return wazero.NewModuleConfig().WithName("").WithStartFunctions()
}
