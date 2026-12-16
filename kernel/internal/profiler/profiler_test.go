package profiler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

var noop = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})

// Contract 0155 §5, the acceptance of #403: with no recording running, the middleware and the caller hook are one
// atomic load each and allocate nothing beyond what the handler itself does.
func TestOffPathAllocatesNothing(t *testing.T) {
	p := New(nil, nil, nil)
	if p.Active() {
		t.Fatal("a new profiler records nothing")
	}
	h := p.Middleware(noop)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/v1/r/sales.order", nil)
	ctx := r.Context()
	if n := testing.AllocsPerRun(1000, func() { h.ServeHTTP(w, r) }); n != 0 {
		t.Fatalf("middleware off allocates %v per request, want 0", n)
	}
	if n := testing.AllocsPerRun(1000, func() {
		if p.Active() {
			p.SetCaller(ctx, "kopi", "a@b", "GET /x")
		}
	}); n != 0 {
		t.Fatalf("caller hook off allocates %v, want 0", n)
	}
	var nilP *Profiler
	nh := nilP.Middleware(noop)
	if n := testing.AllocsPerRun(1000, func() { nh.ServeHTTP(w, r) }); n != 0 || nilP.Active() {
		t.Fatalf("a nil profiler allocates %v", n)
	}
}

// The gate opens with the first running recording and shuts with the last, in this process and in internal/pg.
func TestGateFollowsRecordings(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	p := New(nil, func() time.Time { return now }, nil)
	before := pg.ProfilingOn()
	p.set("kopi", 1, now.Add(time.Minute))
	p.set("toko", 2, now.Add(time.Minute))
	if !p.Active() || !pg.ProfilingOn() || p.recording("kopi") != 1 || p.recording("toko") != 2 || p.recording("lain") != 0 {
		t.Fatal("two recordings")
	}
	p.clear("kopi", 99) // another id: untouched
	if p.recording("kopi") != 1 {
		t.Fatal("clear of another id")
	}
	p.clear("kopi", 0)
	if !p.Active() {
		t.Fatal("toko still records")
	}
	now = now.Add(2 * time.Minute) // toko's time is up: the next look clears it
	if p.recording("toko") != 0 || p.Active() {
		t.Fatal("expired")
	}
	if pg.ProfilingOn() != before {
		t.Fatal("the pg gate is back where it was")
	}
	p.set("kopi", 3, now.Add(-time.Second)) // already over: nothing runs
	if p.Active() {
		t.Fatal("a past end")
	}
	// the timer shuts the gate without any request
	p2 := New(nil, nil, nil)
	p2.set("kopi", 4, time.Now().Add(30*time.Millisecond))
	deadline := time.Now().Add(2 * time.Second)
	for p2.Active() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if p2.Active() {
		t.Fatal("the timer did not shut the gate")
	}
}

func TestRecordKeepsSlowest(t *testing.T) {
	r := &record{}
	for i := 0; i < MaxStatements+50; i++ {
		d := time.Duration(i%7+1) * time.Millisecond
		if i == MaxStatements+10 {
			d = time.Second // the slowest comes late
		}
		r.Statement("select $1", 1, d, 1, nil)
	}
	r.Statement("select * from nope", 0, time.Millisecond, 0, &pg.Error{Code: "42P01"})
	if r.count != MaxStatements+51 || len(r.stmts) != MaxStatements || r.trimmed != 51 {
		t.Fatalf("count %d kept %d trimmed %d", r.count, len(r.stmts), r.trimmed)
	}
	found := false
	for _, s := range r.stmts {
		if s.d == time.Second && s.seq == MaxStatements+11 {
			found = true
		}
	}
	if !found {
		t.Fatal("the slowest statement was not kept")
	}
	var total time.Duration
	for i := 0; i < MaxStatements+50; i++ {
		total += time.Duration(i%7+1) * time.Millisecond
	}
	total += time.Second - time.Duration((MaxStatements+10)%7+1)*time.Millisecond + time.Millisecond
	if r.sqlTime != total {
		t.Fatalf("sql time %v, want %v", r.sqlTime, total)
	}
	// a skipped request ignores statements
	s := &record{}
	s.skip.Store(true)
	s.Statement("select 1", 0, time.Millisecond, 1, nil)
	if s.count != 0 {
		t.Fatal("skipped")
	}
	// a huge statement is not held in full
	big := make([]byte, 10000)
	for i := range big {
		big[i] = 'a'
	}
	b := &record{}
	b.Statement(string(big), 0, time.Millisecond, 0, errors.New("x"))
	if len(b.stmts[0].sql) != heldSQL || b.stmts[0].state != "error" {
		t.Fatalf("held %d, state %q", len(b.stmts[0].sql), b.stmts[0].state)
	}
}

func TestRecordConcurrent(t *testing.T) {
	r := &record{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				r.Statement("select 1", 0, time.Microsecond, 1, nil)
			}
		}()
	}
	wg.Wait()
	if r.count != 800 || len(r.stmts) != MaxStatements || r.trimmed != 600 {
		t.Fatalf("count %d kept %d trimmed %d", r.count, len(r.stmts), r.trimmed)
	}
}

// The middleware with a recording on: a request whose caller is of the recording organisation is queued with its
// route, status and statements; another organisation's, the profiler's own routes and event streams are not.
func TestMiddlewareRecords(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	p := New(nil, func() time.Time { return now }, nil)
	p.writing.Store(true) // no writer: the test reads the queue
	p.set("kopi", 7, now.Add(time.Minute))
	t.Cleanup(p.Close)
	handler := func(org, route string, status int, sse bool) http.Handler {
		return p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := pg.RecorderFrom(r.Context())
			rec.Statement("select session", 1, time.Millisecond, 1, nil) // before the caller is known
			p.SetCaller(r.Context(), org, "rani@kopi.id", route)
			rec.Statement("select * from t where a = $1", 1, 2*time.Millisecond, 3, nil)
			if sse {
				w.Header().Set("Content-Type", "text/event-stream")
			}
			w.WriteHeader(status)
		}))
	}
	serve := func(h http.Handler) {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	}
	serve(handler("kopi", "GET /api/v1/r/{model}", 201, false))
	serve(handler("toko", "GET /api/v1/r/{model}", 200, false))
	serve(handler("kopi", "GET /api/v1/system/profiles/{id}", 200, false))
	serve(handler("kopi", "GET /api/v1/events", 200, false))
	serve(handler("kopi", "GET /api/v1/stream", 200, true))
	serve(handler("", "GET /auth/me", 200, false))
	if len(p.queue) != 1 {
		t.Fatalf("queued %d, want 1", len(p.queue))
	}
	f := <-p.queue
	if f.org != "kopi" || f.id != 7 || f.route != "GET /api/v1/r/{model}" || f.method != "GET" || f.status != 201 || f.actor != "rani@kopi.id" ||
		f.count != 2 || len(f.stmts) != 2 || f.stmts[0].sql != "select session" || f.sqlTime != 3*time.Millisecond || !f.at.Equal(now) {
		t.Fatalf("finished = %+v", f)
	}
	// a panic is a 500 and still recorded, and the panic goes on
	ph := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.SetCaller(r.Context(), "kopi", "rani@kopi.id", "POST /api/v1/r/{model}")
		panic("boom")
	}))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		serve(ph)
	}()
	if f := <-p.queue; f.status != 500 {
		t.Fatalf("panic status %d", f.status)
	}
	p.pending.Store(0)
}

// A full queue drops the request and counts it for the recording.
func TestQueueFull(t *testing.T) {
	p := New(nil, nil, nil)
	p.writing.Store(true)
	for i := 0; i < QueueSize+5; i++ {
		p.enqueue(&finished{org: "kopi", id: 3})
	}
	if len(p.queue) != QueueSize || p.overflow[running{org: "kopi", id: 3}] != 5 || p.pending.Load() != QueueSize {
		t.Fatalf("queue %d overflow %v pending %d", len(p.queue), p.overflow, p.pending.Load())
	}
}

// The micro-benchmarks of contract 0155 §5: a request through the middleware with the profiler off against the bare
// handler, and with a recording of another organisation running.
func BenchmarkBareHandler(b *testing.B) {
	w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/r/sales.order", nil)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		noop.ServeHTTP(w, r)
	}
}

func BenchmarkMiddlewareOff(b *testing.B) {
	h := New(nil, nil, nil).Middleware(noop)
	w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/r/sales.order", nil)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		h.ServeHTTP(w, r)
	}
}

func BenchmarkMiddlewareOtherOrgRecording(b *testing.B) {
	p := New(nil, nil, nil)
	p.set("toko", 1, time.Now().Add(time.Hour))
	b.Cleanup(p.Close)
	h := p.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.SetCaller(r.Context(), "kopi", "a@b", "GET /api/v1/r/{model}")
		pg.RecorderFrom(r.Context()).Statement("select 1", 0, time.Microsecond, 1, nil)
	}))
	w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/r/sales.order", nil).WithContext(context.Background())
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		h.ServeHTTP(w, r)
	}
}
