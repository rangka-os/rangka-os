// Package profiler is the request profiler (contract 0155): an owner turns on a recording for their organisation for
// a few minutes, and every signed-in request of that organisation is recorded with its route, status, time and the SQL
// statements it ran (redacted: never a value). Recordings are stored in rk_profiles and rk_profile_requests, so the
// Console shows them whichever kernel instance served the requests.
//
// When no recording runs in the process, the cost is one atomic load in the HTTP middleware, one in the API's caller
// hook and one per statement in internal/pg: nothing is allocated and no clock is read.
package profiler

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Limits (contract 0155 §2, §4).
const (
	MinMinutes     = 1
	MaxMinutes     = 30
	DefaultMinutes = 10
	MaxRequests    = 2000 // stored requests per recording
	MaxStatements  = 200  // statements kept per request (the slowest when more ran)
	QueueSize      = 256  // finished requests waiting for the writer, per process
	KeepDays       = 7    // days a recording is kept after it ended
	KeepPerOrg     = 10   // recordings kept per organisation
)

// Profiler is one kernel process's recorder. A nil *Profiler records nothing and costs nothing.
type Profiler struct {
	DB  *pg.Pool
	Now func() time.Time
	Log func(format string, args ...any)
	// Notify tells the other kernel instances that org's recording changed (the realtime channel); nil = this process
	// only.
	Notify func(ctx context.Context, org string, id int64)

	on       atomic.Bool // a recording runs in this process: the gate of the middleware and the caller hook
	mu       sync.Mutex
	sessions map[string]*running // org → its running recording

	queue     chan *finished
	writing   atomic.Bool
	pending   atomic.Int64 // requests queued or being written (Flush waits for 0)
	overMu    sync.Mutex
	overflow  map[running]int // requests dropped because the queue was full, per recording, not yet counted in the database
	lastPrune atomic.Int64
	timeout   time.Duration // the writer's idle time before it stops (tests shorten it)
}

type running struct {
	org string
	id  int64
	end time.Time
}

// New makes a profiler on db.
func New(db *pg.Pool, now func() time.Time, log func(string, ...any)) *Profiler {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = func(string, ...any) {}
	}
	return &Profiler{DB: db, Now: now, Log: log, sessions: map[string]*running{}, queue: make(chan *finished, QueueSize),
		overflow: map[running]int{}, timeout: 30 * time.Second}
}

// Active reports whether a recording runs in this process. It is the off path's single check.
func (p *Profiler) Active() bool { return p != nil && p.on.Load() }

// set makes (org, id) the org's running recording until end; a past end clears it.
func (p *Profiler) set(org string, id int64, end time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !end.After(p.Now()) {
		p.clearLocked(org, 0)
		return
	}
	if cur := p.sessions[org]; cur != nil && cur.id == id {
		cur.end = end
		return
	}
	p.clearLocked(org, 0)
	p.sessions[org] = &running{org: org, id: id, end: end}
	if len(p.sessions) == 1 {
		p.on.Store(true)
		pg.Profiling(1)
	}
	// the gate shuts by itself when the time is up, even if no request comes to notice
	time.AfterFunc(end.Sub(p.Now())+time.Millisecond, func() { p.clear(org, id) })
}

// clear ends org's recording in this process (only recording id, when id is not 0).
func (p *Profiler) clear(org string, id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearLocked(org, id)
}

func (p *Profiler) clearLocked(org string, id int64) {
	cur := p.sessions[org]
	if cur == nil || id != 0 && cur.id != id {
		return
	}
	delete(p.sessions, org)
	if len(p.sessions) == 0 {
		p.on.Store(false)
		pg.Profiling(-1)
	}
}

// recording is org's running recording id in this process, 0 when none.
func (p *Profiler) recording(org string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur := p.sessions[org]
	if cur == nil {
		return 0
	}
	if !cur.end.After(p.Now()) {
		p.clearLocked(org, cur.id)
		return 0
	}
	return cur.id
}

// Close ends every recording in this process (the gate shuts); stored recordings are untouched.
func (p *Profiler) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for org := range p.sessions {
		p.clearLocked(org, 0)
	}
}

// record is one request being recorded: the pg.Recorder on its context.
type record struct {
	start  time.Time // the monotonic start, for the duration
	at     time.Time // the start on the profiler's clock, as stored
	method string
	skip   atomic.Bool // its organisation is not recording, or the route is not recorded: statements are ignored

	mu      sync.Mutex
	org     string
	actor   string
	route   string
	id      int64 // the recording
	seq     int
	count   int
	sqlTime time.Duration
	stmts   []stmt
	trimmed int
}

type stmt struct {
	seq    int
	sql    string
	params int
	d      time.Duration
	rows   int64
	state  string
}

// Statement keeps the statement (pg.Recorder): the first MaxStatements, then the slowest.
func (r *record) Statement(sql string, params int, d time.Duration, rows int64, err error) {
	if r.skip.Load() {
		return
	}
	if len(sql) > heldSQL {
		sql = strings.Clone(sql[:heldSQL]) // a huge statement's text is not held in full
	}
	s := stmt{sql: sql, params: params, d: d, rows: rows}
	if err != nil {
		s.state = pg.SQLState(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	s.seq = r.seq
	r.count++
	r.sqlTime += d
	if len(r.stmts) < MaxStatements {
		r.stmts = append(r.stmts, s)
		return
	}
	r.trimmed++
	fast := 0
	for i := range r.stmts {
		if r.stmts[i].d < r.stmts[fast].d {
			fast = i
		}
	}
	if r.stmts[fast].d < d {
		r.stmts[fast] = s
	}
}

// Middleware records the requests of organisations that are recording. With no recording in the process it calls
// next at once: one atomic load, nothing allocated.
func (p *Profiler) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p == nil || !p.on.Load() {
			next.ServeHTTP(w, r)
			return
		}
		p.serve(next, w, r)
	})
}

func (p *Profiler) serve(next http.Handler, w http.ResponseWriter, r *http.Request) {
	rec := &record{start: time.Now(), at: p.Now(), method: r.Method}
	sw := &statusWriter{ResponseWriter: w}
	defer func() {
		v := recover()
		if v != nil && v != http.ErrAbortHandler {
			sw.status = http.StatusInternalServerError
		}
		p.finish(r.Context(), rec, sw)
		if v != nil {
			panic(v)
		}
	}()
	next.ServeHTTP(sw, r.WithContext(pg.WithRecorder(r.Context(), rec)))
}

// excluded are the requests a recording leaves out (contract 0155 §2.3): the profiler's own routes and event streams.
func excluded(route string) bool {
	return strings.Contains(route, " /api/v1/system/profiles") || route == "GET /api/v1/events"
}

// SetCaller tells the request on ctx whom it acts for, once the API resolved the caller: a request of an organisation
// that is recording is kept under that recording; any other is let go of, and its statements stop being collected.
func (p *Profiler) SetCaller(ctx context.Context, org, actor, route string) {
	if p == nil || !p.on.Load() {
		return
	}
	rec, _ := pg.RecorderFrom(ctx).(*record)
	if rec == nil {
		return
	}
	id := int64(0)
	if org != "" && !excluded(route) {
		id = p.recording(org)
	}
	if id == 0 {
		rec.skip.Store(true)
		rec.mu.Lock()
		rec.stmts, rec.id = nil, 0
		rec.mu.Unlock()
		return
	}
	rec.mu.Lock()
	rec.org, rec.actor, rec.route, rec.id = org, actor, route, id
	rec.mu.Unlock()
}

// finished is a recorded request waiting for the writer.
type finished struct {
	org, actor, method, route, requestID string
	id                                   int64
	at                                   time.Time
	status                               int
	d, sqlTime                           time.Duration
	count, trimmed                       int
	stmts                                []stmt
}

func (p *Profiler) finish(ctx context.Context, rec *record, sw *statusWriter) {
	d := time.Since(rec.start)
	rec.skip.Store(true) // statements of goroutines the handler left behind are not this request's
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.id == 0 || sw.hijacked || strings.HasPrefix(sw.Header().Get("Content-Type"), "text/event-stream") {
		return
	}
	f := &finished{org: rec.org, actor: rec.actor, method: rec.method, route: rec.route, requestID: logx.RequestID(ctx), id: rec.id,
		at: rec.at, status: sw.code(), d: d, sqlTime: rec.sqlTime, count: rec.count, trimmed: rec.trimmed, stmts: rec.stmts}
	rec.stmts = nil
	p.enqueue(f)
}

// enqueue hands f to the writer; with the queue full, f is dropped and counted.
func (p *Profiler) enqueue(f *finished) {
	p.pending.Add(1)
	select {
	case p.queue <- f:
		p.startWriter()
	default:
		p.pending.Add(-1)
		p.overMu.Lock()
		p.overflow[running{org: f.org, id: f.id}]++
		p.overMu.Unlock()
		p.startWriter()
	}
}

func (p *Profiler) startWriter() {
	if p.writing.CompareAndSwap(false, true) {
		go p.writer()
	}
}

// writer stores queued requests one by one; it stops once the queue stayed empty for a while (and starts again with
// the next request).
func (p *Profiler) writer() {
	idle := time.NewTimer(p.timeout)
	defer idle.Stop()
	for {
		p.flushOverflow()
		select {
		case f := <-p.queue:
			p.write(f)
			p.pending.Add(-1)
			if !idle.Stop() {
				<-idle.C
			}
			idle.Reset(p.timeout)
		case <-idle.C:
			p.writing.Store(false)
			// a request queued between the timeout and the store above would wait for the next one: take it now
			if len(p.queue) > 0 && p.writing.CompareAndSwap(false, true) {
				idle.Reset(p.timeout)
				continue
			}
			p.flushOverflow()
			return
		}
	}
}

// Flush waits until every queued request is stored (tests, shutdown); at most until ctx ends.
func (p *Profiler) Flush(ctx context.Context) {
	if p == nil {
		return
	}
	for p.pending.Load() > 0 && ctx.Err() == nil {
		time.Sleep(5 * time.Millisecond)
	}
	p.flushOverflow()
}

// statusWriter notes the status and keeps Flush, Hijack and http.ResponseController working.
type statusWriter struct {
	http.ResponseWriter
	status   int
	hijacked bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) code() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("profiler: the response writer does not support hijacking")
	}
	w.hijacked = true
	return h.Hijack()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
