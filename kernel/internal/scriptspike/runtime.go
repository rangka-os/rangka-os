// Package scriptspike is a throwaway spike for contract 0108 (sandboxed scripts).
//
// It runs rkqjs.wasm, rangka's own quickjs-ng build (qjsbuild/build.sh: quickjs-ng
// v0.18.0, MIT, built with wasi-sdk 34), under wazero with no WASI capabilities: every
// WASI import is a local stub. The real imports are env.rk_host_call/rk_host_take, which
// carry rk.get/find/log, and env.rk_interrupt, which quickjs-ng's interrupt handler polls.
//
// The CPU limit counts script time only (0108 A2): time inside rk.* host calls is
// subtracted. wazero runs with WithCloseOnContextDone(false), so the interrupt handler is
// the only cut inside script code; it also ends the run once the request ctx is done.
// Host calls receive the request ctx, which is how a run stuck in one is cut.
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
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
)

//go:embed rkqjs.wasm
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
	CPU      time.Duration // script time; host-call time is not counted
	MemoryMB int
}

// Host is what a script can reach. Now is the request time that Date.now() sees; zero
// means the wall clock at the start of Call. Seed seeds Math.random; zero means Now in
// nanoseconds, so a run with the same Now replays.
type Host struct {
	Get  func(model, name string) (map[string]any, error)
	Find func(model, filter string, limit int) ([]map[string]any, error)
	Log  func(string)
	Now  time.Time
	Seed uint64
	// GetCtx and FindCtx are the context-aware forms and win over Get and Find. ctx is
	// the request context: a host call that selects on ctx.Done() returns as soon as the
	// request deadline passes. A host call that ignores ctx cannot be interrupted.
	GetCtx  func(ctx context.Context, model, name string) (map[string]any, error)
	FindCtx func(ctx context.Context, model, filter string, limit int) ([]map[string]any, error)
	// GetRaw and FindRaw return ready-made JSON, copied into the script verbatim (key
	// order kept). They win over every other form. The parity corpus uses them.
	GetRaw  func(model, name string) (json.RawMessage, error)
	FindRaw func(model, filter string, limit int) (json.RawMessage, error)
}

// Runtime holds one wazero runtime and compiled module per memory limit. wazero sets the
// page limit on the runtime, not the instance, and there are only a few kernel limits
// (16, 32, 64 MB), so each gets its own.
type Runtime struct {
	cache    wazero.CompilationCache
	backstop bool
	mu       sync.Mutex
	engines  map[int]*engine
}

type engine struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
	limit    uint64 // bytes
}

const defaultMemoryMB = 16

// Options are spike knobs for the benchmarks. The zero value is the production shape.
type Options struct {
	CacheDir string // file-backed wazero compilation cache; "" = in memory
	// Backstop turns wazero's own context check back on (WithCloseOnContextDone(true)) as
	// a hard stop behind the interrupt handler: a watchdog cancels the run once script
	// time passes the budget plus BackstopGrace. It catches native loops inside the
	// engine that never reach the handler, at the cost of wazero's per-function and
	// per-loop checks.
	Backstop bool
}

// BackstopGrace is how far past the CPU budget the backstop cuts.
const BackstopGrace = 20 * time.Millisecond

func NewRuntime(ctx context.Context) (*Runtime, error) {
	return NewRuntimeWithOptions(ctx, Options{})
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
	r := &Runtime{cache: cache, backstop: o.Backstop, engines: map[int]*engine{}}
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
		WithCloseOnContextDone(r.backstop).
		WithMemoryLimitPages(pages)
	wrt := wazero.NewRuntimeWithConfig(ctx, cfg)
	compiled, err := wrt.CompileModule(ctx, qjsWasm)
	if err != nil {
		return nil, fmt.Errorf("compile rkqjs.wasm: %w", err)
	}
	if err := instantiateWASIStubs(ctx, wrt, compiled); err != nil {
		return nil, err
	}
	i32 := api.ValueTypeI32
	if _, err := wrt.NewHostModuleBuilder("env").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(rkInterrupt), nil, []api.ValueType{i32}).Export("rk_interrupt").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(rkHostCall), []api.ValueType{i32, i32, i32}, []api.ValueType{i32}).Export("rk_host_call").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(rkHostTake), []api.ValueType{i32}, nil).Export("rk_host_take").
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

// instantiateWASIStubs exports a stub for every wasi_snapshot_preview1 import the module
// declares (rkqjs.wasm declares clock_time_get, fd_close, fd_fdstat_get, fd_seek and
// fd_write). No filesystem, no preopens, no env, no args, no random; the clock reads the
// host-provided request time; output is discarded.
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

// callState is one run's host-side state, reached from host functions through ctx.
type callState struct {
	host  Host
	nowNs uint64
	req   context.Context // the request context; host calls get it

	budget   time.Duration
	start    time.Time    // zero until the script clock starts
	hostNs   atomic.Int64 // time inside rk.* host calls, subtracted from script time
	inHost   atomic.Bool  // inside a host call (read by the backstop watchdog)
	cut      error        // why rk_interrupt ended the run
	backstop atomic.Bool  // the backstop watchdog cancelled the run
	reply    []byte       // pending host reply, taken by rk_host_take
	polls    int
}

func stateOf(ctx context.Context) *callState { return ctx.Value(stateKey{}).(*callState) }

// scriptTime is wall time since the clock started minus time inside host calls.
func (st *callState) scriptTime() time.Duration {
	return time.Since(st.start) - time.Duration(st.hostNs.Load())
}

// rkInterrupt is quickjs-ng's interrupt handler (polled about every 10,000 bytecode
// operations and inside the regexp engine). Returning 1 throws an uncatchable error.
func rkInterrupt(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	st.polls++
	s[0] = 0
	if st.start.IsZero() {
		return
	}
	if err := st.req.Err(); err != nil {
		st.cut = err
		s[0] = 1
	} else if st.scriptTime() > st.budget {
		st.cut = ErrCPULimit
		s[0] = 1
	}
}

const (
	opGet  = 1
	opFind = 2
	opLog  = 3
)

// rkHostCall(op, ptr, len) runs one rk.* call. The reply waits in callState until the
// glue has allocated room for it and calls rk_host_take.
func rkHostCall(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	t0 := time.Now()
	st.inHost.Store(true)
	defer func() {
		st.hostNs.Add(int64(time.Since(t0)))
		st.inHost.Store(false)
	}()
	op, p, n := uint32(s[0]), uint32(s[1]), uint32(s[2])
	reply := func(v []byte, err error) {
		if err != nil {
			st.reply = []byte(err.Error())
			s[0] = uint64(uint32(-int32(len(st.reply))))
			return
		}
		st.reply = v
		s[0] = uint64(uint32(len(v)))
	}
	encode := func(v any, err error) {
		if err != nil {
			reply(nil, err)
			return
		}
		b, err := json.Marshal(v)
		reply(b, err)
	}
	raw := func(v json.RawMessage, err error) {
		if err == nil && v == nil {
			v = json.RawMessage("null")
		}
		reply(v, err)
	}
	payload, ok := m.Memory().Read(p, n)
	if !ok {
		reply(nil, errors.New("bad host call"))
		return
	}
	var args []any
	if err := json.Unmarshal(payload, &args); err != nil {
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
	h := st.host
	switch op {
	case opGet:
		switch {
		case h.GetRaw != nil:
			raw(h.GetRaw(str(0), str(1)))
		case h.GetCtx != nil:
			encode(h.GetCtx(st.req, str(0), str(1)))
		case h.Get != nil:
			encode(h.Get(str(0), str(1)))
		default:
			reply(nil, errors.New("rk.get is not available"))
		}
	case opFind:
		limit := 0
		if len(args) > 2 {
			if f, ok := args[2].(float64); ok {
				limit = int(f)
			}
		}
		switch {
		case h.FindRaw != nil:
			raw(h.FindRaw(str(0), str(1), limit))
		case h.FindCtx != nil:
			encode(h.FindCtx(st.req, str(0), str(1), limit))
		case h.Find != nil:
			encode(h.Find(str(0), str(1), limit))
		default:
			reply(nil, errors.New("rk.find is not available"))
		}
	case opLog:
		if h.Log != nil {
			h.Log(str(0))
		}
		reply([]byte("null"), nil)
	default:
		reply(nil, fmt.Errorf("unknown host call %d", op))
	}
}

func rkHostTake(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	if dst := uint32(s[0]); dst != 0 {
		m.Memory().Write(dst, st.reply)
	}
	st.reply = nil
}

// rk_run status codes (rk_glue.c).
const (
	rkOK          = 0
	rkUndefined   = 1
	rkThrew       = 2
	rkInterrupted = 3
	rkOOM         = 4
)

const scriptFile = "script.js"

var (
	identRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	lineRe  = regexp.MustCompile(regexp.QuoteMeta(scriptFile) + `:(\d+)`)
)

// instance is one fresh module instance for one Call.
type instance struct {
	mod      api.Module
	outp     uint32 // address of rk_out in linear memory
	backstop bool
}

// watchdog cancels the run once script time passes the budget plus BackstopGrace,
// checking again whenever it wakes early or the run is inside a host call.
func watchdog(st *callState, cancel context.CancelFunc) (stop func()) {
	var mu sync.Mutex
	var t *time.Timer
	stopped := false
	var check func()
	check = func() {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return
		}
		left := st.budget + BackstopGrace - st.scriptTime()
		if left <= 0 && !st.inHost.Load() {
			st.backstop.Store(true)
			cancel()
			return
		}
		if left < time.Millisecond {
			left = time.Millisecond
		}
		t = time.AfterFunc(left, check)
	}
	mu.Lock()
	t = time.AfterFunc(st.budget+BackstopGrace, check)
	mu.Unlock()
	return func() {
		mu.Lock()
		stopped = true
		t.Stop()
		mu.Unlock()
		cancel()
	}
}

func callExport(ctx context.Context, m api.Module, name string, args ...uint64) (uint64, error) {
	f := m.ExportedFunction(name)
	if f == nil {
		return 0, fmt.Errorf("rkqjs.wasm has no export %s", name)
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

// newState builds the per-call state and the ctx host functions read it from.
func newState(ctx context.Context, h Host) (*callState, context.Context) {
	now := h.Now
	if now.IsZero() {
		now = time.Now()
	}
	st := &callState{host: h, nowNs: uint64(now.UnixNano()), req: ctx}
	return st, context.WithValue(ctx, stateKey{}, st)
}

// newInstance instantiates the module and runs rk_init (runtime, realm, rk and console).
func newInstance(ctx context.Context, e *engine, st *callState) (*instance, error) {
	mod, err := e.rt.InstantiateModule(ctx, e.compiled, newModCfg())
	if err != nil {
		return nil, fmt.Errorf("instantiate: %w", err)
	}
	seed := st.host.Seed
	if seed == 0 {
		seed = st.nowNs
	}
	outp, err := callExport(ctx, mod, "rk_init", e.limit, seed)
	if err != nil || outp == 0 {
		mod.Close(context.Background())
		return nil, fmt.Errorf("rk_init failed: %v", err)
	}
	return &instance{mod: mod, outp: uint32(outp)}, nil
}

func newModCfg() wazero.ModuleConfig {
	return wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize")
}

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

// CallRaw is Call without the final decode: it returns the exact JSON text the engine's
// JSON.stringify produced, or nil when the function returned undefined. The browser
// parity check compares this text byte for byte.
func (r *Runtime) CallRaw(ctx context.Context, src, fn string, arg any, h Host, l Limits) (*string, error) {
	if !identRe.MatchString(fn) {
		return nil, fmt.Errorf("bad function name %q", fn)
	}
	if strings.IndexByte(src, 0) >= 0 {
		return nil, &ScriptError{Message: "source contains a NUL byte"}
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
	st, sctx := newState(ctx, h)
	in, err := newInstance(sctx, e, st)
	if err != nil {
		return nil, err
	}
	in.backstop = r.backstop
	defer func() {
		if debugAfterCall != nil {
			used, _ := callExport(context.Background(), in.mod, "rk_malloc_size")
			lim, _ := callExport(context.Background(), in.mod, "rk_malloc_limit")
			oom, _ := callExport(context.Background(), in.mod, "rk_oom_heap_size")
			debugAfterCall(callDebug{mem: uint64(in.mod.Memory().Size()), limit: e.limit, heap: used, heapLimit: lim, oomHeap: oom, polls: st.polls})
		}
		in.mod.Close(context.Background())
	}()
	cpu := l.CPU
	if cpu <= 0 {
		cpu = 200 * time.Millisecond
	}
	st.budget = cpu
	return in.run(sctx, st, src, fn, argJSON)
}

// run copies src, fn and arg into the instance and calls rk_run. The script clock starts
// here: instantiation and rk_init are outside it.
func (in *instance) run(ctx context.Context, st *callState, src, fn string, argJSON []byte) (*string, error) {
	n := len(src) + len(fn) + len(argJSON) + 3
	p, err := callExport(ctx, in.mod, "malloc", uint64(n))
	if err != nil {
		return nil, err
	}
	if p == 0 {
		return nil, ErrMemoryLimit
	}
	buf := make([]byte, 0, n)
	buf = append(append(append(buf, src...), 0), fn...)
	buf = append(append(append(buf, 0), argJSON...), 0)
	if !in.mod.Memory().Write(uint32(p), buf) {
		return nil, errors.New("write out of range")
	}
	if st.budget == 0 {
		st.budget = 200 * time.Millisecond
	}
	st.start = time.Now()
	if in.backstop {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := watchdog(st, cancel)
		defer stop()
	}
	status, err := callExport(ctx, in.mod, "rk_run", p, uint64(len(src)), uint64(len(fn)), uint64(len(argJSON)))
	if err != nil {
		if st.backstop.Load() && st.req.Err() == nil {
			return nil, ErrCPULimit
		}
		// A trap. With the stack-first layout and the JS stack limit this is not expected
		// from script code; the instance is discarded either way.
		if st.cut != nil {
			return nil, st.cut
		}
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		msg := err.Error()
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		return nil, &ScriptError{Message: "script aborted: " + msg}
	}
	switch status {
	case rkOK:
		s, err := in.out(0)
		return &s, err
	case rkUndefined:
		return nil, nil
	case rkInterrupted:
		if st.cut != nil {
			return nil, st.cut
		}
		return nil, errors.New("rk_run: interrupted without a recorded cause")
	case rkOOM:
		return nil, ErrMemoryLimit
	case rkThrew:
		// A host call cut by the request ctx throws inside the script; report the ctx.
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		msg, err := in.out(0)
		if err != nil {
			return nil, err
		}
		stack, _ := in.out(1)
		se := &ScriptError{Message: msg}
		if m := lineRe.FindStringSubmatch(stack); m != nil {
			se.Line, _ = strconv.Atoi(m[1])
		} else if ln, ok := in.mod.Memory().ReadUint32Le(in.outp + 16); ok {
			se.Line = int(int32(ln))
		}
		return nil, se
	default:
		return nil, fmt.Errorf("rk_run: internal status %d", status)
	}
}

// out reads string slot i (0 result or message, 1 stack) of rk_out.
func (in *instance) out(i uint32) (string, error) {
	mem := in.mod.Memory()
	p, ok1 := mem.ReadUint32Le(in.outp + 8*i)
	n, ok2 := mem.ReadUint32Le(in.outp + 8*i + 4)
	if !ok1 || !ok2 {
		return "", errors.New("read out of range")
	}
	if n == 0 {
		return "", nil
	}
	b, ok := mem.Read(p, n)
	if !ok {
		return "", errors.New("read out of range")
	}
	return string(b), nil
}

// callDebug is what debugAfterCall sees just before the instance is closed.
type callDebug struct {
	mem, limit      uint64 // linear memory and the page limit, bytes
	heap, heapLimit uint64 // quickjs-ng malloc_size after the run and JS_SetMemoryLimit, bytes
	oomHeap         uint64 // malloc_size when the first out-of-memory was thrown, 0 if none
	polls           int    // rk_interrupt calls
}

// debugAfterCall, when set (tests only), sees the instance just before it is closed.
var debugAfterCall func(callDebug)
