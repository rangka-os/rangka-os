// Package jsrt runs sandboxed JavaScript (contract 0108): rkqjs.wasm, rangka's own quickjs-ng build
// (qjsbuild/build.sh: quickjs-ng v0.18.0, MIT, built with wasi-sdk 34), under wazero with no WASI
// capabilities. Every WASI import is a local stub. The real imports are env.rk_host_call/rk_host_take,
// which carry the rk.* (and form.*) calls to the Host, and env.rk_interrupt, which quickjs-ng's interrupt
// handler polls.
//
// The package knows nothing of records or permissions: the Host decides what each call does. The engine
// (kernel/internal/engine) is the server host; the form's Worker (#365) is the browser host for the same
// .wasm file.
//
// The CPU limit counts script time only (0108 A2): time inside the host functions themselves is subtracted;
// the Go glue around them (decoding arguments, encoding replies) counts as script time. Two cuts stop a run:
//   - the interrupt handler (env.rk_interrupt, plus rk-hooks.patch for native work) ends it at the budget,
//     or once the request ctx is done, with a clean uncatchable error;
//   - the hard backstop: wazero runs with WithCloseOnContextDone(true), and the call's ctx is cancelled at
//     the earlier of budget + Grace of script time and the request deadline, so a built-in that never
//     reaches the handler is still stopped.
//
// After rk_run, a run past its deadline or its budget + Grace never returns success. At most
// Options.MaxInFlight runs are inside the engine per Runtime (A4).
package jsrt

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

// WASM is the engine's bytes, the same file the form's Worker loads (#365).
func WASM() []byte { return qjsWasm }

// LimitError is a run that hit one of the limits of contract 0108 §5: script_limit {kind}.
type LimitError struct{ Kind string }

func (e *LimitError) Error() string { return "script_limit " + e.Kind }

// The limits a run can hit. errors.Is matches them by identity.
var (
	ErrCPULimit     = &LimitError{"cpu"}
	ErrMemoryLimit  = &LimitError{"memory"}
	ErrCallLimit    = &LimitError{"calls"}   // more rk.* calls than Limits.Calls
	ErrPayloadLimit = &LimitError{"payload"} // an rk.* argument, a reply or the result over its cap
	ErrSourceLimit  = &LimitError{"source"}  // source over MaxSourceBytes
	ErrRowsLimit    = &LimitError{"rows"}    // the host read more rows than Limits.Rows
	ErrInternal     = errors.New("script_internal")
)

// Fatal is a host error that ends the run where it happens: the script cannot catch it. The engine returns it
// for a refused write, so a half-done write is never committed by a script that caught its error.
type Fatal struct{ Err error }

func (f *Fatal) Error() string { return f.Err.Error() }
func (f *Fatal) Unwrap() error { return f.Err }

// Caps of contract 0108 §5.
const (
	DefaultCPU         = 200 * time.Millisecond
	DefaultCalls       = 50
	MaxSourceBytes     = 256 << 10 // per script file
	MaxCallArgBytes    = 64 << 10  // JSON of one rk.* call's arguments
	MaxReplyBytes      = 1 << 20   // JSON of one rk.* reply (the api response and connector cap)
	MaxErrorBytes      = 1 << 10   // a host error message is cut to this
	MaxResultBytes     = MaxReplyBytes
	MaxFindLimit       = 200 // §3: rk.find's limit is clamped to this
	defaultMemoryMB    = 16
	maxMemoryMB        = 64
	interruptNoCause   = "rk_run: interrupted without a recorded cause"
	resultNotJSONError = "result is not JSON"
)

// Grace is how far past the CPU budget the hard backstop cuts. The handler normally cuts at the budget; the
// backstop is for native work that never reaches it.
const Grace = 20 * time.Millisecond

// ScriptError is a script that threw, failed to parse, or (Fatal) was refused by its host.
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

// Limits of one run. Zero values take the defaults.
type Limits struct {
	CPU      time.Duration // script time; time inside host functions is not counted. 0 = DefaultCPU
	MemoryMB int           // JS heap and stack; 0 = 16, at most 64
	Calls    int           // rk.* calls per run, rk.log and console.log included. 0 = DefaultCalls
}

// Mode picks the realm a run gets (rk_init's mode).
type Mode uint32

const (
	// Server is the server realm: every rk.* call of 0108 §3, no form.
	Server Mode = 0
	// Form is the form realm: the calls shared with the server, plus form.*.
	Form Mode = 1
)

// Op is one host call. The numbers are rk_glue.c's.
type Op int

const (
	OpGet          Op = 1
	OpFind         Op = 2
	OpLog          Op = 3
	OpCreate       Op = 4
	OpUpdate       Op = 5
	OpTransition   Op = 6
	OpNotify       Op = 7
	OpConnector    Op = 8
	OpNow          Op = 9
	OpUser         Op = 10
	OpOrg          Op = 11
	OpTZ           Op = 12
	OpFormSet      Op = 21
	OpFormHide     Op = 22
	OpFormRequire  Op = 23
	OpFormReadonly Op = 24
	OpFormOptions  Op = 25
	OpFormMessage  Op = 26
)

var opNames = map[Op]string{OpGet: "rk.get", OpFind: "rk.find", OpLog: "rk.log", OpCreate: "rk.create", OpUpdate: "rk.update",
	OpTransition: "rk.transition", OpNotify: "rk.notify", OpConnector: "rk.connector", OpNow: "rk.now", OpUser: "rk.user",
	OpOrg: "rk.org", OpTZ: "rk.tz", OpFormSet: "form.set", OpFormHide: "form.hide", OpFormRequire: "form.require",
	OpFormReadonly: "form.readonly", OpFormOptions: "form.options", OpFormMessage: "form.message"}

// String is the call as a script writes it (rk.get).
func (o Op) String() string {
	if n, ok := opNames[o]; ok {
		return n
	}
	return "op " + strconv.Itoa(int(o))
}

// Host is what a script can reach. Call answers every rk.* and form.* call except the log; args are the call's
// arguments as the script passed them, decoded from JSON (numbers are float64). Call takes the request ctx and
// must return when it is done: a host function that ignores ctx holds the run past its deadline (A2). A reply is
// any JSON-encodable value; a json.RawMessage is copied into the script verbatim. An error is thrown into the
// script as an Error with its message, except a *LimitError or a *Fatal, which end the run.
//
// Log receives one rk.log or console.log line. Seed seeds Math.random; zero means Now in nanoseconds, so a run
// with the same Now replays. Now is the time Date.now() and new Date() see; zero means the wall clock.
type Host struct {
	Call func(ctx context.Context, op Op, args []any) (any, error)
	Log  func(ctx context.Context, line string)
	Now  time.Time
	Seed uint64
}

// Runtime holds one wazero runtime and compiled module per memory tier. wazero sets the page limit on the
// runtime, not the instance, so each tier (16, 32 and 64 MB) gets its own; a lower limit inside a tier is the
// JS heap limit rk_init sets.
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
	limit    uint64 // the tier's page limit, bytes
}

// Options tune a Runtime. The zero value is the production shape with an in-memory compilation cache.
type Options struct {
	// CacheDir is wazero's file-backed compilation cache (0108 A3); "" = in memory.
	CacheDir string
	// MaxInFlight bounds the runs inside the engine at once (A4). 0 = DefaultMaxInFlight. A run waits for a
	// slot before its instance is made and its CPU clock starts; the wait counts against the request deadline
	// only, and gives up when ctx is done.
	MaxInFlight int
	// handlerOnly (tests only) drops the hard backstop: WithCloseOnContextDone(false) and no watchdog, so the
	// interrupt handler is the only cut. It is kept to measure what the backstop costs and to exercise the
	// post-run check.
	handlerOnly bool
}

// DefaultMaxInFlight is GOMAXPROCS - 1 (at least 1): script runs never take every core, so the rest of the
// process (HTTP, Postgres, GC) keeps one.
func DefaultMaxInFlight() int {
	if n := runtime.GOMAXPROCS(0) - 1; n > 1 {
		return n
	}
	return 1
}

// New compiles the 16 MB tier and returns the runtime.
func New(ctx context.Context, o Options) (*Runtime, error) {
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

// tier is the page-limit tier a memory limit runs in.
func tier(mb int) int {
	switch {
	case mb <= 16:
		return 16
	case mb <= 32:
		return 32
	}
	return 64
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
		wrt.Close(ctx)
		return nil, fmt.Errorf("compile rkqjs.wasm: %w", err)
	}
	if err := instantiateWASIStubs(ctx, wrt, compiled); err != nil {
		wrt.Close(ctx)
		return nil, err
	}
	i32 := api.ValueTypeI32
	if _, err := wrt.NewHostModuleBuilder("env").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(rkInterrupt), nil, []api.ValueType{i32}).Export("rk_interrupt").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(rkHostCall), []api.ValueType{i32, i32, i32}, []api.ValueType{i32}).Export("rk_host_call").
		NewFunctionBuilder().WithGoModuleFunction(api.GoModuleFunc(rkHostTake), []api.ValueType{i32}, nil).Export("rk_host_take").
		Instantiate(ctx); err != nil {
		wrt.Close(ctx)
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

// instantiateWASIStubs exports a stub for every wasi_snapshot_preview1 import the module declares
// (rkqjs.wasm declares clock_time_get, fd_close, fd_fdstat_get, fd_seek and fd_write). No filesystem, no
// preopens, no env, no args, no random; the clock reads the host-provided time; output is discarded.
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

// scriptTime is wall time since the clock started minus time inside host functions, including the one in
// progress, so the watchdog never counts a running host call. hostStart is read before hostNs: when a host call
// ends between the two reads, its time may be subtracted twice, which undercounts (the safe direction for the
// watchdog).
func (st *callState) scriptTime() time.Duration {
	if st.start.IsZero() {
		return 0
	}
	now := time.Now()
	var inHost time.Duration
	if hs := st.hostStart.Load(); hs != 0 {
		inHost = now.Sub(time.Unix(0, hs))
	}
	return now.Sub(st.start) - time.Duration(st.hostNs.Load()) - inHost
}

func (st *callState) inHost() bool { return st.hostStart.Load() != 0 }

// rkInterrupt is quickjs-ng's interrupt handler (polled about every 10,000 bytecode operations and inside the
// regexp engine). Returning 1 throws an uncatchable error.
func rkInterrupt(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	st.polls++
	s[0] = 0
	if st.cut != nil { // a host call hit a cap or was fatal; the glue polls right after it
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

// rkHostCall(op, ptr, len) runs one host call. The reply waits in callState until the glue has allocated room
// for it and calls rk_host_take. Only the host function itself is timed as host time; decoding the arguments
// and encoding the reply count as script time. A cap (call count, argument or reply size), a *LimitError or a
// *Fatal from the host sets st.cut, and the glue's poll right after the call ends the run uncatchably.
func rkHostCall(ctx context.Context, m api.Module, s []uint64) {
	st := stateOf(ctx)
	op, p, n := Op(uint32(s[0])), uint32(s[1]), uint32(s[2])
	fail := func(err error) {
		msg := err.Error()
		if len(msg) > MaxErrorBytes {
			msg = strings.ToValidUTF8(msg[:MaxErrorBytes], "")
		}
		st.reply = []byte(msg)
		s[0] = uint64(uint32(-int32(len(st.reply))))
	}
	end := func(err error) {
		st.cut = err
		fail(err)
	}
	st.calls++
	if st.calls > st.maxCalls {
		end(ErrCallLimit)
		return
	}
	if n > MaxCallArgBytes {
		end(ErrPayloadLimit)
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
	h := st.host
	timed := func(f func()) {
		t0 := time.Now()
		st.hostStart.Store(t0.UnixNano())
		defer func() {
			st.hostNs.Add(int64(time.Since(t0)))
			st.hostStart.Store(0)
		}()
		f()
	}
	var v any
	var err error
	if op == OpLog {
		if h.Log != nil {
			line, _ := firstString(args)
			timed(func() { h.Log(st.req, line) })
		}
	} else {
		if _, known := opNames[op]; !known || h.Call == nil {
			fail(fmt.Errorf("%s is not available", op))
			return
		}
		timed(func() { v, err = h.Call(st.req, op, args) })
	}
	if err != nil {
		var le *LimitError
		var fe *Fatal
		if errors.As(err, &le) || errors.As(err, &fe) {
			end(err)
			return
		}
		fail(err)
		return
	}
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
		if b, err = json.Marshal(v); err != nil {
			fail(err)
			return
		}
	}
	if len(b) > MaxReplyBytes {
		end(ErrPayloadLimit)
		return
	}
	st.reply = b
	s[0] = uint64(uint32(len(b)))
}

func firstString(args []any) (string, bool) {
	if len(args) > 0 {
		if s, ok := args[0].(string); ok {
			return s, true
		}
	}
	return "", false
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

// instance is one fresh module instance for one run.
type instance struct {
	mod         api.Module
	outp        uint32 // address of rk_out in linear memory
	handlerOnly bool
}

// watchdog cancels the run's ctx once script time passes the budget plus Grace, checking again whenever it
// wakes early or the run is inside a host function. The run's ctx is derived from the request ctx, so the
// request deadline cancels it too: the backstop fires at whichever comes first.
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

// newState builds the per-run state and the ctx host functions read it from.
func newState(ctx context.Context, h Host) (*callState, context.Context) {
	now := h.Now
	if now.IsZero() {
		now = time.Now()
	}
	st := &callState{host: h, nowNs: uint64(now.UnixNano()), req: ctx}
	return st, context.WithValue(ctx, stateKey{}, st)
}

// newInstance instantiates the module and runs rk_init (runtime, realm, rk and console).
func newInstance(ctx context.Context, e *engine, st *callState, heap uint64, mode Mode) (*instance, error) {
	mod, err := e.rt.InstantiateModule(ctx, e.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize"))
	if err != nil {
		return nil, fmt.Errorf("instantiate: %w", err)
	}
	seed := st.host.Seed
	if seed == 0 {
		seed = st.nowNs
	}
	outp, err := callExport(ctx, mod, "rk_init", heap, seed, uint64(mode))
	if err != nil || outp == 0 {
		mod.Close(context.Background())
		return nil, fmt.Errorf("rk_init failed: %v", err)
	}
	return &instance{mod: mod, outp: uint32(outp)}, nil
}

// Run is one script call: Func(Arg, Ctx) from Source, in a fresh instance of Mode's realm.
type Run struct {
	Source string
	Func   string
	Arg    any
	Ctx    any // the handler's second argument; nil = {}
	Mode   Mode
	Host   Host
	Limits Limits
}

// Stats describe a finished run, whatever its outcome.
type Stats struct {
	ScriptTime time.Duration // time on the script clock (host functions excluded)
	HostTime   time.Duration // time inside host functions
	Calls      int           // rk.* calls, the log included
	Memory     uint64        // the instance's linear memory at the end: its peak, as linear memory never shrinks
}

// Result is a run's value: Raw is the exact JSON text the engine's JSON.stringify produced (nil when the
// function returned undefined) and Value its decoding.
type Result struct {
	Value any
	Raw   *string
	Stats Stats
}

// Run runs r in a fresh instance and returns its JSON result. The result is decoded inside the script clock,
// and the deadline and budget are checked after the decode, so a large result can never turn a late run into a
// success. Stats are filled whatever the outcome.
func (rt *Runtime) Run(ctx context.Context, r Run) (Result, error) {
	var res Result
	if !identRe.MatchString(r.Func) {
		return res, fmt.Errorf("bad function name %q", r.Func)
	}
	if len(r.Source) > MaxSourceBytes {
		return res, ErrSourceLimit
	}
	if strings.IndexByte(r.Source, 0) >= 0 {
		return res, &ScriptError{Message: "source contains a NUL byte"}
	}
	argJSON, err := json.Marshal(r.Arg)
	if err != nil {
		return res, fmt.Errorf("marshal arg: %w", err)
	}
	c := r.Ctx
	if c == nil {
		c = map[string]any{}
	}
	ctxJSON, err := json.Marshal(c)
	if err != nil {
		return res, fmt.Errorf("marshal ctx: %w", err)
	}
	mb := r.Limits.MemoryMB
	if mb <= 0 {
		mb = defaultMemoryMB
	}
	if mb > maxMemoryMB {
		mb = maxMemoryMB
	}
	e, err := rt.engine(ctx, tier(mb))
	if err != nil {
		return res, err
	}
	// A4: wait for a slot. The slot is held until the instance is closed, and the wasm call is synchronous on
	// this goroutine, so it is never released while engine code still runs.
	if err := ctx.Err(); err != nil {
		return res, err
	}
	select {
	case rt.slots <- struct{}{}:
	case <-ctx.Done():
		return res, ctx.Err()
	}
	defer func() { <-rt.slots }()
	st, sctx := newState(ctx, r.Host)
	in, err := newInstance(sctx, e, st, uint64(mb)<<20, r.Mode)
	if err != nil {
		if e := ctx.Err(); e != nil {
			return res, e
		}
		return res, err
	}
	in.handlerOnly = rt.handlerOnly
	defer func() {
		if debugAfterCall != nil {
			used, _ := callExport(context.Background(), in.mod, "rk_malloc_size")
			lim, _ := callExport(context.Background(), in.mod, "rk_malloc_limit")
			oom, _ := callExport(context.Background(), in.mod, "rk_oom_heap_size")
			debugAfterCall(callDebug{mem: uint64(in.mod.Memory().Size()), limit: e.limit, heap: used, heapLimit: lim, oomHeap: oom, polls: st.polls})
		}
		in.mod.Close(context.Background())
	}()
	st.budget = r.Limits.CPU
	if st.budget <= 0 {
		st.budget = DefaultCPU
	}
	st.maxCalls = r.Limits.Calls
	if st.maxCalls <= 0 {
		st.maxCalls = DefaultCalls
	}
	raw, err := in.run(sctx, st, r.Source, r.Func, argJSON, ctxJSON)
	res.Stats = Stats{ScriptTime: max(st.scriptTime(), 0), HostTime: time.Duration(st.hostNs.Load()), Calls: st.calls,
		Memory: uint64(in.mod.Memory().Size())}
	if err != nil || raw == nil {
		return res, err
	}
	res.Raw = raw
	if err := json.Unmarshal([]byte(*raw), &res.Value); err != nil {
		return Result{Stats: res.Stats}, fmt.Errorf("%s: %w", resultNotJSONError, err)
	}
	// C2 again, after the copy and the decode: they run on the script clock.
	if e := st.req.Err(); e != nil {
		return Result{Stats: res.Stats}, e
	}
	if st.scriptTime() > st.budget+Grace {
		return Result{Stats: res.Stats}, ErrCPULimit
	}
	return res, nil
}

// Check compiles src in the server realm without running any of it: nil, or a *ScriptError with the engine's
// SyntaxError and its line. The change-set preview asks it whether each script parses.
func (rt *Runtime) Check(ctx context.Context, src string) error {
	if len(src) > MaxSourceBytes {
		return ErrSourceLimit
	}
	if strings.IndexByte(src, 0) >= 0 {
		return &ScriptError{Message: "source contains a NUL byte"}
	}
	e, err := rt.engine(ctx, defaultMemoryMB)
	if err != nil {
		return err
	}
	select {
	case rt.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-rt.slots }()
	st, sctx := newState(ctx, Host{})
	in, err := newInstance(sctx, e, st, defaultMemoryMB<<20, Server)
	if err != nil {
		return err
	}
	defer in.mod.Close(context.Background())
	st.budget, st.maxCalls = 5*DefaultCPU, 1
	cctx, cancel := context.WithTimeout(sctx, time.Second)
	defer cancel()
	p, err := callExport(cctx, in.mod, "malloc", uint64(len(src)+1))
	if err != nil {
		return err
	}
	if p == 0 {
		return ErrMemoryLimit
	}
	if !in.mod.Memory().Write(uint32(p), append([]byte(src), 0)) {
		return errors.New("write out of range")
	}
	st.start = time.Now()
	status, err := callExport(cctx, in.mod, "rk_check", p, uint64(len(src)))
	if err != nil {
		return fmt.Errorf("rk_check: %w", err)
	}
	switch status {
	case rkOK:
		return nil
	case rkThrew:
		return in.scriptError()
	case rkOOM:
		return ErrMemoryLimit
	case rkInterrupted:
		return ErrCPULimit
	}
	return fmt.Errorf("%w: rk_check status %d", ErrInternal, status)
}

// run copies src, fn, arg and ctx into the instance and calls rk_run. The script clock starts here:
// instantiation and rk_init are outside it.
func (in *instance) run(ctx context.Context, st *callState, src, fn string, argJSON, ctxJSON []byte) (*string, error) {
	n := len(src) + len(fn) + len(argJSON) + len(ctxJSON) + 4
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
	buf = append(append(buf, ctxJSON...), 0)
	if !in.mod.Memory().Write(uint32(p), buf) {
		return nil, errors.New("write out of range")
	}
	st.start = time.Now()
	if !in.handlerOnly {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		stop := watchdog(st, cancel)
		defer stop()
	}
	status, err := callExport(ctx, in.mod, "rk_run", p, uint64(len(src)), uint64(len(fn)), uint64(len(argJSON)), uint64(len(ctxJSON)))
	if err != nil {
		// The backstop closed the module (the request ended, or the watchdog fired), or a trap. With the
		// stack-first layout and the JS stack limit a trap is not expected from script code; the instance is
		// discarded either way.
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		if st.cut != nil {
			return nil, cutError(st.cut)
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
	// C2: a result that comes back after the request ended, after a cap, or past the budget + Grace is not a
	// success. A slow built-in can finish between two polls.
	if status == rkOK || status == rkUndefined {
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		if st.cut != nil {
			return nil, cutError(st.cut)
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
			return nil, cutError(st.cut)
		}
		return nil, errors.New(interruptNoCause)
	case rkOOM:
		return nil, ErrMemoryLimit
	case rkInternal:
		return nil, fmt.Errorf("%w: the engine failed without an exception", ErrInternal)
	case rkThrew:
		// A host call cut by the request ctx throws inside the script; report the ctx. A throw that comes after
		// the budget + Grace (a slow built-in that then threw) is a CPU limit, not the script's own error.
		if e := st.req.Err(); e != nil {
			return nil, e
		}
		if st.scriptTime() > st.budget+Grace {
			return nil, ErrCPULimit
		}
		return nil, in.scriptError()
	default:
		return nil, fmt.Errorf("rk_run: internal status %d", status)
	}
}

// cutError is what a run ended by st.cut reports: a Fatal host error becomes the script's failure.
func cutError(err error) error {
	var fe *Fatal
	if errors.As(err, &fe) {
		msg := fe.Err.Error()
		if len(msg) > MaxErrorBytes {
			msg = strings.ToValidUTF8(msg[:MaxErrorBytes], "")
		}
		return &ScriptError{Message: msg}
	}
	return err
}

// scriptError reads the thrown error's message and line from rk_out.
func (in *instance) scriptError() error {
	msg, err := in.out(0)
	if err != nil {
		return err
	}
	stack, _ := in.out(1)
	se := &ScriptError{Message: msg}
	if m := lineRe.FindStringSubmatch(stack); m != nil {
		se.Line, _ = strconv.Atoi(m[1])
	} else if ln, ok := in.mod.Memory().ReadUint32Le(in.outp + 16); ok {
		se.Line = int(int32(ln))
	}
	return se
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
