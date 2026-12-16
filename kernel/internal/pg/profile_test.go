package pg

import (
	"context"
	"sync"
	"testing"
	"time"
)

type stmt struct {
	sql    string
	params int
	rows   int64
	state  string
	d      time.Duration
}

type memRecorder struct {
	mu sync.Mutex
	s  []stmt
}

func (m *memRecorder) Statement(sql string, params int, d time.Duration, rows int64, err error) {
	m.mu.Lock()
	m.s = append(m.s, stmt{sql: sql, params: params, rows: rows, state: SQLState(err), d: d})
	m.mu.Unlock()
}

// on runs fn with the gate open, as a running recording holds it, and shuts it after.
func on(t testing.TB) {
	Profiling(1)
	t.Cleanup(func() { Profiling(-1) })
}

// Contract 0155 §5: with no recording running, the gate is one atomic load: it allocates nothing and finds no
// recorder even on a context that carries one.
func TestGateOffAllocatesNothing(t *testing.T) {
	if ProfilingOn() {
		t.Skip("a recording runs in this process")
	}
	ctx := WithRecorder(WithOrg(context.Background(), "kopi-senja"), &memRecorder{})
	if rec := recorderOf(ctx); rec != nil {
		t.Fatal("gate off found a recorder")
	}
	if n := testing.AllocsPerRun(1000, func() {
		if recorderOf(ctx) != nil {
			t.Fatal("recorder")
		}
	}); n != 0 {
		t.Fatalf("gate off allocates %v per statement, want 0", n)
	}
	if n := testing.AllocsPerRun(1000, func() { _ = rowsOf(nil) }); n != 0 {
		t.Fatalf("rowsOf allocates %v", n)
	}
}

func TestGateOn(t *testing.T) {
	on(t)
	rec := &memRecorder{}
	if recorderOf(context.Background()) != nil {
		t.Fatal("a context without a recorder has none")
	}
	if recorderOf(WithRecorder(context.Background(), rec)) != rec {
		t.Fatal("the context's recorder")
	}
	if SQLState(nil) != "" || SQLState(context.Canceled) != "error" || SQLState(&Error{Code: "23505"}) != "23505" {
		t.Fatal("SQLState")
	}
}

// With a recorder and a running recording, every statement reaches it: queries, execs, a transaction's begin and
// commit, a failed statement with its SQLSTATE; never the values, only how many there were.
func TestRecorderSeesStatements(t *testing.T) {
	ctx := context.Background()
	p, err := NewPool(ctx, testURL(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	// off: a recorder on the context is not told anything
	rec := &memRecorder{}
	rctx := WithRecorder(ctx, rec)
	if _, err := p.Query(rctx, "select $1::text", "rahasia"); err != nil {
		t.Fatal(err)
	}
	if len(rec.s) != 0 {
		t.Fatalf("recorded while off: %v", rec.s)
	}
	on(t)
	if _, err := p.Query(rctx, "select g from generate_series(1, $1::int) g", 3); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(rctx, "create temp table if not exists prof_t (a int); drop table prof_t"); err != nil {
		t.Fatal(err)
	}
	tx, err := p.Begin(rctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Query(rctx, "select 1 where $1 = $2", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(rctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Query(rctx, "select * from no_such_table"); !IsCode(err, "42P01") {
		t.Fatalf("want 42P01, got %v", err)
	}
	// a context without a recorder records nothing even while on
	if _, err := p.Query(ctx, "select 2"); err != nil {
		t.Fatal(err)
	}
	want := []stmt{
		{sql: "select g from generate_series(1, $1::int) g", params: 1, rows: 3},
		{sql: "create temp table if not exists prof_t (a int); drop table prof_t"},
		{sql: "begin"},
		{sql: "select 1 where $1 = $2", params: 2, rows: 0},
		{sql: "commit"},
		{sql: "select * from no_such_table", state: "42P01"},
	}
	if len(rec.s) != len(want) {
		t.Fatalf("statements = %+v", rec.s)
	}
	for i, w := range want {
		g := rec.s[i]
		if g.sql != w.sql || g.params != w.params || g.rows != w.rows || g.state != w.state || g.d <= 0 {
			t.Errorf("statement %d = %+v, want %+v", i, g, w)
		}
	}
}

// The micro-benchmarks of contract 0155 §5: the gate with no recording running (the cost every statement pays
// always), with a recording running but none on the context (another organisation's request), and on.
func BenchmarkGateOff(b *testing.B) {
	ctx := WithOrg(context.Background(), "kopi-senja")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if recorderOf(ctx) != nil {
			b.Fatal("recorder")
		}
	}
}

func BenchmarkGateOnNoRecorder(b *testing.B) {
	on(b)
	ctx := WithOrg(context.Background(), "kopi-senja")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if recorderOf(ctx) != nil {
			b.Fatal("recorder")
		}
	}
}

func BenchmarkGateOn(b *testing.B) {
	on(b)
	ctx := WithOrg(WithRecorder(context.Background(), &memRecorder{}), "kopi-senja")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if recorderOf(ctx) == nil {
			b.Fatal("no recorder")
		}
	}
}
