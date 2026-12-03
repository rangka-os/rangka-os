// Package scriptspike is a throwaway spike for contract 0108 (sandboxed scripts).
//
// It runs rkqjs.wasm, rangka's own quickjs-ng build (qjsbuild/build.sh: quickjs-ng
// v0.18.0, MIT, built with wasi-sdk 34), under wazero with no WASI capabilities: every
// WASI import is a local stub. The real imports are env.rk_host_call/rk_host_take, which
// carry rk.get/find/log, and env.rk_interrupt, which quickjs-ng's interrupt handler polls.
//
// The CPU limit counts script time only (0108 A2): time inside the rk.* host functions
// themselves is subtracted; the Go glue around them (decoding arguments, encoding replies)
// counts as script time. Two cuts stop a run:
//   - the interrupt handler (env.rk_interrupt, plus rk-hooks.patch for native work) ends it
//     at the budget, or once the request ctx is done, with a clean uncatchable error;
//   - the hard backstop: wazero runs with WithCloseOnContextDone(true), and the call's ctx
//     is cancelled at the earlier of budget + Grace of script time and the request
//     deadline, so a built-in that never reaches the handler is still stopped.
//
// After rk_run, a run past its deadline or its budget + Grace never returns success.
// Host calls receive the request ctx, which is how a run stuck in one is cut. At most
// Options.MaxInFlight runs are inside the engine per Runtime (A4).
package scriptspike

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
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
	ErrCPULimit     = errors.New("script_limit cpu")
	ErrMemoryLimit  = errors.New("script_limit memory")
	ErrCallLimit    = errors.New("script_limit calls")   // more rk.* calls than Limits.Calls
	ErrPayloadLimit = errors.New("script_limit payload") // an rk.* argument or reply over its cap
	ErrSourceLimit  = errors.New("script_limit source")  // source over MaxSourceBytes
	ErrInternal     = errors.New("script_internal")      // the engine failed without an error to report
)

// Caps proposed for 0108 §5 (it gives none for these).
const (
	DefaultCPU         = 200 * time.Millisecond
	DefaultCalls       = 50        // §5 before_save/validate
	MaxSourceBytes     = 256 << 10 // per script file
	MaxCallArgBytes    = 64 << 10  // JSON of one rk.* call's arguments
	MaxReplyBytes      = 1 << 20   // JSON of one rk.* reply (the api response and connector cap)
	maxErrorReplyBytes = 1 << 10   // a host error message is cut to this
	MaxResultBytes     = MaxReplyBytes
	MaxFindLimit       = 200 // §3: rk.find's limit is clamped to this; 0 = the host's default
)

// Grace is how far past the CPU budget the hard backstop cuts. The handler normally cuts
// at the budget; the backstop is for native work that never reaches it.
const Grace = 20 * time.Millisecond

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
	CPU      time.Duration // script time; time inside host functions is not counted. 0 = DefaultCPU
	MemoryMB int           // 0 = 16
	Calls    int           // rk.* calls per run, rk.log and console.log included. 0 = DefaultCalls
}

// Host is what a script can reach. Every function takes the request ctx first and must
// return when it is done: a host function that ignores ctx holds the run past its
// deadline (A2). A reply is any JSON-encodable value; a json.RawMessage is copied into the
// script verbatim (key order kept), which the parity corpus uses.
//
// Now is the request time that Date.now() sees; zero means the wall clock at the start of
// Call. Seed seeds Math.random; zero means Now in nanoseconds, so a run with the same Now
// replays.
type Host struct {
	Get  func(ctx context.Context, model, name string) (any, error)
	Find func(ctx context.Context, model, filter string, limit int) (any, error)
	Log  func(ctx context.Context, line string)
	Now  time.Time
	Seed uint64
}

// Runtime holds one wazero runtime and compiled module per memory limit. wazero sets the
// page limit on the runtime, not the instance, and there are only a few kernel limits
// (16, 32, 64 MB), so each gets its own.
type Runtime struct {
	cache       wazero.CompilationCache
	handlerOnly bool
	slots       chan struct{} // A4: one token per run inside the engine
	mu          sync.Mutex
	engines     map[int]*engine
}

type engine struct {
	rt       wazero.Runtime
	compiled wazero.CompiledModule
	limit    uint64 // bytes
}

const defaultMemoryMB = 16

// Options are spike knobs. The zero value is the production shape.
type Options struct {
	CacheDir string // file-backed wazero compilation cache; "" = in memory
	// MaxInFlight bounds the runs inside the engine at once (A4). 0 = DefaultMaxInFlight.
	// A run waits for a slot before its instance is made and its CPU clock starts; the
	// wait counts against the request deadline only, and gives up when ctx is done.
	MaxInFlight int
	// handlerOnly (tests only) drops the hard backstop: WithCloseOnContextDone(false) and
	// no watchdog, so the interrupt handler is the only cut. It is kept to measure what
	// the backstop costs and to exercise the post-run check.
	handlerOnly bool
}

// DefaultMaxInFlight is GOMAXPROCS - 1 (at least 1): script runs never take every core,
// so the rest of the process (HTTP, Postgres, GC) keeps one.
func DefaultMaxInFlight() int {
	if n := runtime.GOMAXPROCS(0) - 1; n > 1 {
		return n
	}
	return 1
}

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
	n := o.MaxInFlight
	if n <= 0 {
		n = DefaultMaxInFlight()
	}
	r := &Runtime{cache: cache, handlerOnly: o.handlerOnly, slots: make(chan struct{}, n), engines: map[int]*engine{}}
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
		WithCloseOnContextDone(!r.handlerOnly).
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

	budget    time.Duration
	maxCalls  int
	calls     int
	start     time.Time    // zero until the script clock starts
	hostNs    atomic.Int64 // time inside finished host functions, subtracted from script time
	hostStart atomic.Int64 // UnixNano when the host function in progress started; 0 when none
	cut       error        // why the run is ending; rk_interrupt returns 1 once it is set
	backstop  atomic.Bool  // the watchdog cancelled the run
	reply     []byte       // pending host reply, taken by rk_host_take
	polls     int
}

func stateOf(ctx context.Context) *callState { return ctx.Value(stateKey{}).(*callState) }

// scriptTime is wall time since the clock started minus time inside host functions,
// including the one in progress, so the watchdog never counts a running host call.
// hostStart is read before hostNs: when a host call ends between the two reads, its time
// may be subtracted twice, which undercounts (the safe direction for the watchdog).
func (st *callState) scriptTime() time.Duration {
	now := time.Now()
	var inHost time.Duration
	if hs := st.hostStart.Load(); hs != 0 {
		inHost = now.Sub(time.Unix(0, hs))
	}
	return now.Sub(st.start) - time.Duration(st.hostNs.Load()) - inHost
}

func (st *callState) inHost() bool { return st.hostStart.Load() != 0 }

// rkInterrupt is quickjs-ng's interrupt handler (polled about every 10,000 bytecode
// operations and inside the regexp engine). Returning 1 throws an uncatchable error.
func rkInterrupt(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	st.polls++
	s[0] = 0
	if st.cut != nil { // a host call hit a cap; the glue polls right after it
		s[0] = 1
		return
	}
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
// glue has allocated room for it and calls rk_host_take. Only the host function itself is
// timed as host time; decoding the arguments and encoding the reply count as script time.
// A cap (call count, argument or reply size) sets st.cut, and the glue's poll right after
// the call ends the run uncatchably.
func rkHostCall(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	op, p, n := uint32(s[0]), uint32(s[1]), uint32(s[2])
	fail := func(err error) {
		msg := err.Error()
		if len(msg) > maxErrorReplyBytes {
			msg = strings.ToValidUTF8(msg[:maxErrorReplyBytes], "")
		}
		st.reply = []byte(msg)
		s[0] = uint64(uint32(-int32(len(st.reply))))
	}
	limit := func(err error) {
		st.cut = err
		fail(err)
	}
	ok := func(v any) {
		var b []byte
		switch x := v.(type) {
		case nil:
			b = []byte("null")
		case json.RawMessage:
			b = x
			if len(b) == 0 {
				b = []byte("null")
			}
		default:
			var err error
			if b, err = json.Marshal(v); err != nil {
				fail(err)
				return
			}
		}
		if len(b) > MaxReplyBytes {
			limit(ErrPayloadLimit)
			return
		}
		st.reply = b
		s[0] = uint64(uint32(len(b)))
	}
	host := func(f func()) {
		t0 := time.Now()
		st.hostStart.Store(t0.UnixNano())
		defer func() {
			st.hostNs.Add(int64(time.Since(t0)))
			st.hostStart.Store(0)
		}()
		f()
	}

	st.calls++
	if st.calls > st.maxCalls {
		limit(ErrCallLimit)
		return
	}
	if n > MaxCallArgBytes {
		limit(ErrPayloadLimit)
		return
	}
	payload, okRead := m.Memory().Read(p, n)
	if !okRead {
		fail(errors.New("bad host call"))
		return
	}
	var args []any
	if err := json.Unmarshal(payload, &args); err != nil {
		fail(fmt.Errorf("bad host call payload: %w", err))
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
	var v any
	var err error
	switch op {
	case opGet:
		if h.Get == nil {
			fail(errors.New("rk.get is not available"))
			return
		}
		host(func() { v, err = h.Get(st.req, str(0), str(1)) })
	case opFind:
		if h.Find == nil {
			fail(errors.New("rk.find is not available"))
			return
		}
		rows := 0
		if len(args) > 2 {
			if f, ok := args[2].(float64); ok && f > 0 {
				rows = int(min(f, MaxFindLimit)) // §3: limit is at most 200
			}
		}
		host(func() { v, err = h.Find(st.req, str(0), str(1), rows) })
	case opLog:
		if h.Log != nil {
			host(func() { h.Log(st.req, str(0)) })
		}
	default:
		fail(fmt.Errorf("unknown host call %d", op))
		return
	}
	if err != nil {
		fail(err)
		return
	}
	ok(v)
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
	rkInternal    = 5
)

const scriptFile = "script.js"

var (
	identRe = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	lineRe  = regexp.MustCompile(regexp.QuoteMeta(scriptFile) + `:(\d+)`)
)

// instance is one fresh module instance for one Call.
type instance struct {
	mod         api.Module
	outp        uint32 // address of rk_out in linear memory
	handlerOnly bool
}

// watchdog cancels the run's ctx once script time passes the budget plus Grace, checking
// again whenever it wakes early or the run is inside a host function. The run's ctx is
// derived from the request ctx, so the request deadline cancels it too: the backstop fires
// at whichever comes first.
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
		left := st.budget + Grace - st.scriptTime()
		if left <= 0 && !st.inHost() {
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
	t = time.AfterFunc(st.budget+Grace, check)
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

// Call runs fn(arg, ctx) from src in a fresh instance and returns its JSON result. The
// result is decoded inside the script clock, and the deadline and budget are checked
// after the decode, so a large result can never turn a late run into a success.
func (r *Runtime) Call(ctx context.Context, src, fn string, arg any, h Host, l Limits) (any, error) {
	_, out, err := r.call(ctx, src, fn, arg, h, l, true)
	return out, err
}

// CallRaw is Call without the final decode: it returns the exact JSON text the engine's
// JSON.stringify produced, or nil when the function returned undefined. The browser
// parity check compares this text byte for byte.
func (r *Runtime) CallRaw(ctx context.Context, src, fn string, arg any, h Host, l Limits) (*string, error) {
	raw, _, err := r.call(ctx, src, fn, arg, h, l, false)
	return raw, err
}

func (r *Runtime) call(ctx context.Context, src, fn string, arg any, h Host, l Limits, decode bool) (*string, any, error) {
	if !identRe.MatchString(fn) {
		return nil, nil, fmt.Errorf("bad function name %q", fn)
	}
	if len(src) > MaxSourceBytes {
		return nil, nil, ErrSourceLimit
	}
	if strings.IndexByte(src, 0) >= 0 {
		return nil, nil, &ScriptError{Message: "source contains a NUL byte"}
	}
	argJSON, err := json.Marshal(arg)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal arg: %w", err)
	}
	mb := l.MemoryMB
	if mb <= 0 {
		mb = defaultMemoryMB
	}
	e, err := r.engine(ctx, mb)
	if err != nil {
		return nil, nil, err
	}
	// A4: wait for a slot. The slot is held until the instance is closed, and the wasm
	// call is synchronous on this goroutine, so it is never released while engine code
	// still runs.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	defer func() { <-r.slots }()
	st, sctx := newState(ctx, h)
	in, err := newInstance(sctx, e, st)
	if err != nil {
		if e := ctx.Err(); e != nil {
			return nil, nil, e
		}
		return nil, nil, err
	}
	in.handlerOnly = r.handlerOnly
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
		cpu = DefaultCPU
	}
	st.budget = cpu
	st.maxCalls = l.Calls
	if st.maxCalls <= 0 {
		st.maxCalls = DefaultCalls
	}
	return in.run(sctx, st, src, fn, argJSON, decode)
}

// run copies src, fn and arg into the instance and calls rk_run. The script clock starts
// here: instantiation and rk_init are outside it.
func (in *instance) run(ctx context.Context, st *callState, src, fn string, argJSON []byte, decode bool) (*string, any, error) {
	raw, err := in.run1(ctx, st, src, fn, argJSON)
	if err != nil || raw == nil {
		return nil, nil, err
	}
	var out any
	if decode {
		if err := json.Unmarshal([]byte(*raw), &out); err != nil {
			return nil, nil, fmt.Errorf("result is not JSON: %w", err)
		}
	}
	// C2 again, after the copy and the decode: they run on the script clock.
	if e := st.req.Err(); e != nil {
		return nil, nil, e
	}
	if st.scriptTime() > st.budget+Grace {
		return nil, nil, ErrCPULimit
	}
	return raw, out, nil
}

func (in *instance) run1(ctx context.Context, st *callState, src, fn string, argJSON []byte) (*string, error) {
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
		st.budget = DefaultCPU
	}
	if st.maxCalls == 0 {
		st.maxCalls = DefaultCalls
	}
	st.start = time.Now()
	if !in.handlerOnly {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := watchdog(st, cancel)
		defer stop()
	}
	status, err := callExport(ctx, in.mod, "rk_run", p, uint64(len(src)), uint64(len(fn)), uint64(len(argJSON)))
	if err != nil {
		// The backstop closed the module (the request ended, or the watchdog fired), or a
		// trap. With the stack-first layout and the JS stack limit a trap is not expected
		// from script code; the instance is discarded either way.
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		if st.cut != nil {
			return nil, st.cut
		}
		if st.backstop.Load() {
			return nil, ErrCPULimit
		}
		msg := err.Error()
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		return nil, &ScriptError{Message: "script aborted: " + msg}
	}
	// C2: a result that comes back after the request ended, after a cap, or past the
	// budget + Grace is not a success. A slow built-in can finish between two polls.
	if status == rkOK || status == rkUndefined {
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		if st.cut != nil {
			return nil, st.cut
		}
		if st.scriptTime() > st.budget+Grace {
			return nil, ErrCPULimit
		}
	}
	switch status {
	case rkOK:
		// The result is capped before it is copied out of linear memory.
		if n, ok := in.mod.Memory().ReadUint32Le(in.outp + 4); !ok || n > MaxResultBytes {
			return nil, ErrPayloadLimit
		}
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
	case rkInternal:
		return nil, fmt.Errorf("%w: the engine failed without an exception", ErrInternal)
	case rkThrew:
		// A host call cut by the request ctx throws inside the script; report the ctx. A
		// throw that comes after the budget + Grace (a slow built-in that then threw) is
		// a CPU limit, not the script's own error.
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		if st.scriptTime() > st.budget+Grace {
			return nil, ErrCPULimit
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
