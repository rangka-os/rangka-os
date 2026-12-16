package profiler

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func newDB(t *testing.T) *pg.Pool {
	t.Helper()
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	return db
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newProfiler(t *testing.T) (*Profiler, *clock) {
	db := newDB(t)
	c := &clock{t: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)}
	p := New(db, c.now, t.Logf)
	t.Cleanup(p.Close)
	return p, c
}

func scalar(t *testing.T, db *pg.Pool, q string, args ...any) any {
	t.Helper()
	res, err := db.Query(context.Background(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	return res.Rows[0][0]
}

// finishedFor is a request of org's recording id as the middleware hands it over.
func finishedFor(org string, id int64, route string, d time.Duration, stmts ...stmt) *finished {
	f := &finished{org: org, id: id, method: "GET", route: route, actor: "rani@" + org, requestID: "req-" + route, at: time.Date(2026, 12, 16, 10, 1, 0, 0, time.UTC),
		status: 200, d: d}
	for i, s := range stmts {
		s.seq = i + 1
		f.stmts = append(f.stmts, s)
		f.count++
		f.sqlTime += s.d
	}
	return f
}

func TestStartStopAndOneRunning(t *testing.T) {
	p, c := newProfiler(t)
	ctx := context.Background()
	var told []string
	p.Notify = func(_ context.Context, org string, id int64) { told = append(told, org) }
	r, err := p.Start(ctx, "kopi", "ceo@kopi.id", 10)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "running" || !r.EndsAt.Equal(c.now().Add(10*time.Minute)) || r.StartedBy != "ceo@kopi.id" || !p.Active() || p.recording("kopi") != r.ID {
		t.Fatalf("started %+v", r)
	}
	if _, err := p.Start(ctx, "kopi", "ceo@kopi.id", 5); err != ErrRunning {
		t.Fatalf("second start: %v", err)
	}
	// another organisation records on its own
	o, err := p.Start(ctx, "toko", "boss@toko.id", 1)
	if err != nil {
		t.Fatal(err)
	}
	// toko's view does not see kopi's recording, nor can it stop it
	if _, err := p.Stop(ctx, "toko", r.ID, "boss@toko.id"); err != ErrNotFound {
		t.Fatalf("stop across orgs: %v", err)
	}
	list, run, err := p.List(ctx, "toko")
	if err != nil || len(list) != 1 || run == nil || run.ID != o.ID {
		t.Fatalf("toko list %v %v %v", list, run, err)
	}
	s, err := p.Stop(ctx, "kopi", r.ID, "ceo@kopi.id")
	if err != nil || s.State != "ended" || s.StopReason != "stopped" || s.StoppedBy != "ceo@kopi.id" || s.StoppedAt == nil {
		t.Fatalf("stopped %+v %v", s, err)
	}
	if p.recording("kopi") != 0 || !p.Active() {
		t.Fatal("kopi stopped, toko still records")
	}
	if again, err := p.Stop(ctx, "kopi", r.ID, "other@kopi.id"); err != nil || again.StoppedBy != "ceo@kopi.id" {
		t.Fatalf("stop again %+v %v", again, err)
	}
	// toko's minute runs out: its state reads expired, and the next start closes it
	c.add(2 * time.Minute)
	_, run, _ = p.List(ctx, "toko")
	if run != nil {
		t.Fatal("expired recording still running")
	}
	o2, err := p.Get(ctx, "toko", o.ID)
	if err != nil || o2.State != "ended" || o2.StopReason != "expired" {
		t.Fatalf("expired %+v %v", o2, err)
	}
	if _, err := p.Start(ctx, "toko", "boss@toko.id", 1); err != nil {
		t.Fatalf("start after expiry: %v", err)
	}
	if v := scalar(t, p.DB, "select stop_reason from rk_profiles where id = $1", o.ID); v != "expired" {
		t.Fatalf("closed as %v", v)
	}
	if strings.Join(told, ",") != "kopi,toko,kopi,toko" {
		t.Fatalf("told %v", told)
	}
	// a running recording cannot be deleted; an ended one can, with its requests
	if err := p.Delete(ctx, "toko", o.ID+1); err != ErrRunning {
		t.Fatalf("delete running: %v", err)
	}
	p.write(finishedFor("kopi", r.ID, "GET /x", time.Millisecond))
	if err := p.Delete(ctx, "toko", r.ID); err != ErrNotFound {
		t.Fatalf("delete across orgs: %v", err)
	}
	if err := p.Delete(ctx, "kopi", r.ID); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, p.DB, "select count(*) from rk_profile_requests"); n != int64(0) {
		t.Fatalf("requests left %v", n)
	}
}

// Two starts at once: the unique index lets one win.
func TestStartRace(t *testing.T) {
	p, _ := newProfiler(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.Start(context.Background(), "kopi", "ceo@kopi.id", 5)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		switch err {
		case nil:
			ok++
		case ErrRunning:
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d starts won", ok)
	}
}

func TestWriteSummaryAndRequests(t *testing.T) {
	p, _ := newProfiler(t)
	ctx := context.Background()
	r, err := p.Start(ctx, "kopi", "ceo@kopi.id", 10)
	if err != nil {
		t.Fatal(err)
	}
	slow := stmt{sql: "select * from sales_order where customer = 'Rani Wijaya' and total > 150000", params: 0, d: 40 * time.Millisecond, rows: 12}
	item := stmt{sql: "select * from item where id = $1", params: 1, d: 2 * time.Millisecond, rows: 1}
	bad := stmt{sql: "insert into t values ($1)", params: 1, d: time.Millisecond, state: "23505"}
	p.write(finishedFor("kopi", r.ID, "GET /api/v1/r/{model}", 60*time.Millisecond, slow, item, item, item))
	p.write(finishedFor("kopi", r.ID, "GET /api/v1/r/{model}", 20*time.Millisecond, item))
	f := finishedFor("kopi", r.ID, "POST /api/v1/r/{model}", 5*time.Millisecond, bad)
	f.status, f.trimmed, f.count = 500, 3, 4
	p.write(f)
	// no value of the statements reaches the table
	all := scalar(t, p.DB, "select string_agg(statements::text, ' ') from rk_profile_requests").(string)
	if strings.Contains(all, "Rani") || strings.Contains(all, "150000") || !strings.Contains(all, "customer = '?' and total > ?") {
		t.Fatalf("stored %s", all)
	}
	g, err := p.Get(ctx, "kopi", r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Requests != 3 || len(g.Routes) != 2 || g.Routes[0].Route != "GET /api/v1/r/{model}" || g.Routes[0].Count != 2 || g.Routes[0].AvgMs != 40 ||
		g.Routes[0].MaxMs != 60 || g.Routes[0].AvgSQLCount != 2.5 || g.Routes[1].Errors != 1 {
		t.Fatalf("routes %+v", g.Routes)
	}
	if len(g.Statements) != 3 || g.Statements[0].SQL != "select * from sales_order where customer = '?' and total > ?" || g.Statements[0].TotalMs != 40 ||
		g.Statements[1].SQL != "select * from item where id = $1" || g.Statements[1].Count != 4 || g.Statements[1].Requests != 2 || g.Statements[1].TotalMs != 8 || g.Statements[1].AvgMs != 2 {
		t.Fatalf("statements %+v", g.Statements)
	}
	list, total, err := p.Requests(ctx, "kopi", r.ID, Filter{})
	if err != nil || total != 3 || len(list) != 3 || list[0].DurationMs != 60 || list[0].SQLCount != 4 || list[0].SQLMs != 46 || list[0].Statements != nil {
		t.Fatalf("requests %+v %d %v", list, total, err)
	}
	list, total, _ = p.Requests(ctx, "kopi", r.ID, Filter{Route: "GET /api/v1/r/{model}", MinMs: 30})
	if total != 1 || len(list) != 1 || list[0].DurationMs != 60 {
		t.Fatalf("filtered %+v %d", list, total)
	}
	list, total, _ = p.Requests(ctx, "kopi", r.ID, Filter{Sort: "sql", Limit: 1, Offset: 1})
	if total != 3 || len(list) != 1 || list[0].DurationMs != 20 {
		t.Fatalf("by sql, page 2: %+v %d", list, total)
	}
	_, total, _ = p.Requests(ctx, "kopi", r.ID, Filter{Offset: 10})
	if total != 3 {
		t.Fatalf("total past the end %d", total)
	}
	for _, bad := range []Filter{{Sort: "x"}, {Limit: 201}, {Offset: -1}, {MinMs: -1}} {
		if _, _, err := p.Requests(ctx, "kopi", r.ID, bad); err != ErrBadFilter {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, _, err := p.Requests(ctx, "toko", r.ID, Filter{}); err != ErrNotFound {
		t.Fatalf("across orgs: %v", err)
	}
	one, err := p.Request(ctx, "kopi", r.ID, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Statements) != 1 || one.Statements[0].SQL != "select * from item where id = $1" || one.Statements[0].Params != 1 || one.Statements[0].Ms != 2 {
		t.Fatalf("request %+v", one)
	}
	worst, _ := p.Request(ctx, "kopi", r.ID, func() int64 {
		l, _, _ := p.Requests(ctx, "kopi", r.ID, Filter{Route: "POST /api/v1/r/{model}"})
		return l[0].ID
	}())
	if worst.Status != 500 || worst.Trimmed != 3 || worst.Statements[0].Error != "23505" || worst.SQLCount != 4 {
		t.Fatalf("failed request %+v", worst)
	}
	if _, err := p.Request(ctx, "toko", r.ID, list[0].ID); err != ErrNotFound {
		t.Fatalf("request across orgs: %v", err)
	}
}

// The cap is the database's: past MaxRequests a request is counted in dropped, not stored.
func TestRequestCap(t *testing.T) {
	p, _ := newProfiler(t)
	ctx := context.Background()
	r, _ := p.Start(ctx, "kopi", "ceo@kopi.id", 10)
	if _, err := p.DB.Exec(ctx, "update rk_profiles set requests = $1 where id = $2", MaxRequests-1, r.ID); err != nil {
		t.Fatal(err)
	}
	p.write(finishedFor("kopi", r.ID, "GET /a", time.Millisecond))
	p.write(finishedFor("kopi", r.ID, "GET /b", time.Millisecond))
	p.write(finishedFor("kopi", r.ID, "GET /c", time.Millisecond))
	g, _ := p.Get(ctx, "kopi", r.ID)
	if g.Requests != MaxRequests || g.Dropped != 2 || scalar(t, p.DB, "select count(*) from rk_profile_requests") != int64(1) {
		t.Fatalf("cap: %+v", g)
	}
	// requests dropped by a full queue are counted too
	p.overflow[running{org: "kopi", id: r.ID}] = 4
	p.flushOverflow()
	if g, _ := p.Get(ctx, "kopi", r.ID); g.Dropped != 6 {
		t.Fatalf("overflow: %d", g.Dropped)
	}
}

// The writer goroutine stores what the middleware queues and stops when idle; Flush waits for it.
func TestWriterStoresQueued(t *testing.T) {
	p, _ := newProfiler(t)
	p.timeout = 20 * time.Millisecond
	ctx := context.Background()
	r, _ := p.Start(ctx, "kopi", "ceo@kopi.id", 10)
	for i := 0; i < 5; i++ {
		p.enqueue(finishedFor("kopi", r.ID, "GET /a", time.Millisecond, stmt{sql: "select 1", d: time.Millisecond}))
	}
	fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	p.Flush(fctx)
	if n := scalar(t, p.DB, "select requests from rk_profiles where id = $1", r.ID); n != int64(5) {
		t.Fatalf("stored %v", n)
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.writing.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if p.writing.Load() {
		t.Fatal("the writer did not stop when idle")
	}
	p.enqueue(finishedFor("kopi", r.ID, "GET /b", time.Millisecond)) // it starts again
	p.Flush(fctx)
	if n := scalar(t, p.DB, "select requests from rk_profiles where id = $1", r.ID); n != int64(6) {
		t.Fatalf("stored after restart %v", n)
	}
}

func TestPurgeAndLoad(t *testing.T) {
	p, c := newProfiler(t)
	ctx := context.Background()
	var ids []int64
	for i := 0; i < KeepPerOrg+2; i++ {
		r, err := p.Start(ctx, "kopi", "ceo@kopi.id", 1)
		if err != nil {
			t.Fatal(err)
		}
		p.write(finishedFor("kopi", r.ID, "GET /a", time.Millisecond))
		if _, err := p.Stop(ctx, "kopi", r.ID, "ceo@kopi.id"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
		c.add(time.Minute)
	}
	old, _ := p.Start(ctx, "toko", "boss@toko.id", 1)
	p.write(finishedFor("toko", old.ID, "GET /a", time.Millisecond))
	c.add(8 * 24 * time.Hour)
	running, _ := p.Start(ctx, "lain", "x@lain.id", 30) // starting purges this org only
	if err := p.Purge(pg.WithOrg(ctx, "")); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, p.DB, "select count(*) from rk_profiles"); n != int64(1) {
		t.Fatalf("recordings left %v", n)
	}
	if n := scalar(t, p.DB, "select count(*) from rk_profile_requests"); n != int64(0) {
		t.Fatalf("requests left %v", n)
	}
	// the newest 10 per org stay while they are young
	c2 := &clock{t: c.now()}
	p2 := New(p.DB, c2.now, t.Logf)
	t.Cleanup(p2.Close)
	for i := 0; i < KeepPerOrg+3; i++ {
		r, _ := p2.Start(ctx, "kopi", "ceo@kopi.id", 1)
		p2.Stop(ctx, "kopi", r.ID, "ceo@kopi.id")
		c2.add(time.Minute)
	}
	if n := scalar(t, p.DB, "select count(*) from rk_profiles where org_id = 'kopi'"); n != int64(KeepPerOrg) {
		t.Fatalf("kopi keeps %v", n)
	}
	// a kernel starting loads the running recordings
	p3 := New(p.DB, c2.now, t.Logf)
	t.Cleanup(p3.Close)
	if err := p3.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if p3.recording("lain") != running.ID || p3.recording("kopi") != 0 {
		t.Fatal("load")
	}
	// another instance stopping it: Changed clears it here
	if _, err := p.Stop(ctx, "lain", running.ID, "x@lain.id"); err != nil {
		t.Fatal(err)
	}
	p3.Changed(ctx, "lain")
	if p3.Active() {
		t.Fatal("changed")
	}
	_ = ids
}
