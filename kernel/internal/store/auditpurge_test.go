package store

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// auditDB is a fresh database with the system tables.
func auditDB(t *testing.T, size int) (*pg.Pool, string) {
	t.Helper()
	ctx := context.Background()
	url := testdb.New(t)
	db, err := pg.NewPool(ctx, url, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, systemSQL); err != nil {
		t.Fatal(err)
	}
	return db, url
}

// addAudit inserts n rows of org written days ago (by the database clock), in one statement.
func addAudit(t *testing.T, db *pg.Pool, org string, days float64, n int) {
	t.Helper()
	if _, err := db.Exec(context.Background(), `insert into rk_audit (at, org_id, actor, kind, target, summary)
		select now() - make_interval(secs => $2::float8 * 86400), $1, 'u1', 'record.updated', 'deal/D-' || g, 'entry'
		from generate_series(1, $3::int) g`, org, days, n); err != nil {
		t.Fatal(err)
	}
}

// auditCount counts org's rows of a kind ("" = every kind but audit.purged).
func auditCount(t *testing.T, db *pg.Pool, org, kind string) int64 {
	t.Helper()
	res, err := db.Query(context.Background(), `select count(*) from rk_audit where org_id = $1
		and (($2 = '' and kind <> 'audit.purged') or kind = $2)`, org, kind)
	if err != nil {
		t.Fatal(err)
	}
	return res.Rows[0][0].(int64)
}

func retentionOf(m map[string]int) func(string) int {
	return func(org string) int { return m[org] }
}

// rangka-os#418: one database holds an org with a custom retention of 90 days, an org on the default 365, an org with
// only recent rows and installation-wide rows. Each loses exactly its own rows past its own retention; every org that
// lost rows gets one audit.purged entry with the count, and the others get none.
func TestPurgeAuditPerOrgRetention(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "custom90", 100, 7) // past 90: purged
	addAudit(t, db, "custom90", 80, 5)  // kept
	addAudit(t, db, "default365", 100, 6)
	addAudit(t, db, "default365", 400, 4) // past 365: purged
	addAudit(t, db, "recent", 10, 3)
	addAudit(t, db, "", 400, 2) // installation-wide, past 365: purged
	addAudit(t, db, "", 1, 1)

	rep, err := PurgeAudit(ctx, db, retentionOf(map[string]int{"custom90": 90}), AuditPurgeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 13 || rep.More || rep.Skipped {
		t.Fatalf("report %+v, want 13 deleted, done", rep)
	}
	for _, c := range []struct {
		org        string
		left, gone int64
	}{{"custom90", 5, 7}, {"default365", 6, 4}, {"recent", 3, 0}, {"", 1, 2}} {
		if n := auditCount(t, db, c.org, ""); n != c.left {
			t.Errorf("%q keeps %d rows, want %d", c.org, n, c.left)
		}
		if rep.Deleted[c.org] != c.gone {
			t.Errorf("%q: report says %d deleted, want %d", c.org, rep.Deleted[c.org], c.gone)
		}
		want := int64(0)
		if c.gone > 0 {
			want = 1
		}
		if n := auditCount(t, db, c.org, "audit.purged"); n != want {
			t.Errorf("%q has %d audit.purged entries, want %d", c.org, n, want)
		}
	}
	list, err := ListAudit(ctx, db, AuditFilter{Orgs: []string{"custom90"}, Org: "custom90", Kind: "audit.purged"})
	if err != nil || len(list) != 1 {
		t.Fatalf("custom90's purge entry: %v %v", list, err)
	}
	d, _ := list[0].Data.(map[string]any)
	if list[0].Actor != "system" || d["deleted"] != int64(7) || d["retention_days"] != int64(90) {
		t.Fatalf("custom90's purge entry: %+v", list[0])
	}
	// a second run finds nothing and writes nothing
	rep, err = PurgeAudit(ctx, db, retentionOf(map[string]int{"custom90": 90}), AuditPurgeOpts{})
	if err != nil || rep.Total != 0 {
		t.Fatalf("second run: %+v %v", rep, err)
	}
	if n := auditCount(t, db, "custom90", "audit.purged"); n != 1 {
		t.Fatalf("a run that deletes nothing writes no entry: %d", n)
	}
}

// A run deletes at most Batch rows per statement and MaxBatches statements, and stops at its deadline; the next runs
// go on until nothing old is left.
func TestPurgeAuditBatchBound(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 400, 95)
	addAudit(t, db, "a", 1, 4)
	ret := retentionOf(nil)

	rep, err := PurgeAudit(ctx, db, ret, AuditPurgeOpts{Deadline: time.Now().Add(-time.Second)})
	if err != nil || rep.Total != 0 || !rep.More || rep.Batches != 0 {
		t.Fatalf("a passed deadline deletes nothing and says more is left: %+v %v", rep, err)
	}
	rep, err = PurgeAudit(ctx, db, ret, AuditPurgeOpts{Batch: 10, MaxBatches: 3})
	if err != nil || rep.Total != 30 || rep.Batches != 3 || !rep.More {
		t.Fatalf("first run: %+v %v, want 30 rows in 3 batches and more left", rep, err)
	}
	if n := auditCount(t, db, "a", ""); n != 69 {
		t.Fatalf("after the first run %d rows, want 69", n)
	}
	runs := 1
	for rep.More {
		if rep, err = PurgeAudit(ctx, db, ret, AuditPurgeOpts{Batch: 10, MaxBatches: 3}); err != nil {
			t.Fatal(err)
		}
		if rep.Batches > 3 || rep.Total > 30 {
			t.Fatalf("run %d went past its bound: %+v", runs, rep)
		}
		runs++
	}
	if n := auditCount(t, db, "a", ""); n != 4 || runs != 4 {
		t.Fatalf("%d rows left after %d runs, want the 4 recent ones after 4 runs", n, runs)
	}
	if n := auditCount(t, db, "a", "audit.purged"); n != 4 {
		t.Fatalf("one audit.purged entry per run that deleted: %d", n)
	}
}

// The purge never deletes rows younger than 30 days, whatever the retention says: the Go clamp and, under it, the
// delete statement itself.
func TestPurgeAuditFloor(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	for _, org := range []string{"five", "zero", "negative", "twentynine"} {
		addAudit(t, db, org, 10, 2)
		addAudit(t, db, org, 29.5, 2)
		addAudit(t, db, org, 31, 3)
	}
	rep, err := PurgeAudit(ctx, db, retentionOf(map[string]int{"five": 5, "negative": -10, "twentynine": 29}), AuditPurgeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	// "zero" is unset and "negative" counts as unset (the schema refuses it): the 365 default keeps everything
	for org, want := range map[string]int64{"five": 4, "negative": 7, "twentynine": 4, "zero": 7} {
		if n := auditCount(t, db, org, ""); n != want {
			t.Errorf("%s keeps %d rows, want %d (report %+v)", org, n, want, rep)
		}
	}
	addAudit(t, db, "raw", 10, 2)
	addAudit(t, db, "raw", 31, 1)
	if n, err := purgeAuditBatch(ctx, db, "raw", 1, 100, &auditTrace{}); err != nil || n != 1 {
		t.Fatalf("the statement keeps 30 days even when asked for 1: %d %v", n, err)
	}
	for in, want := range map[int]int{-1: 365, 0: 365, 1: 30, 29: 30, 30: 30, 90: 90, 3650: 3650, 36500: 36500, 36501: 36500, 99999999: 36500} {
		if got := ClampAuditRetention(in); got != want {
			t.Errorf("ClampAuditRetention(%d) = %d, want %d", in, got, want)
		}
	}
}

// Two kernel instances: while one purge holds the lock the other stops at once; two purges started together on their
// own pools (two replicas) delete every old row exactly once between them, with no error and no deadlock.
func TestPurgeAuditTwoReplicas(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, url := auditDB(t, 4)
	addAudit(t, db, "a", 400, 20000)
	addAudit(t, db, "b", 400, 5000)
	addAudit(t, db, "a", 1, 10)

	held, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Query(ctx, "select pg_advisory_xact_lock(hashtext($1))", auditPurgeLockKey); err != nil {
		t.Fatal(err)
	}
	rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{})
	if err != nil || !rep.Skipped || rep.Total != 0 {
		t.Fatalf("a purge while another holds the lock: %+v %v, want skipped with nothing deleted", rep, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	other, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var total int64
	var errs []error
	for _, p := range []*pg.Pool{db, other} {
		wg.Add(1)
		go func(p *pg.Pool) {
			defer wg.Done()
			for i := 0; i < 50; i++ { // each replica runs until it finds nothing left
				rep, err := PurgeAudit(ctx, p, retentionOf(nil), AuditPurgeOpts{Batch: 500})
				mu.Lock()
				total += rep.Total
				if err != nil {
					errs = append(errs, err)
				}
				mu.Unlock()
				if err != nil || (!rep.More && !rep.Skipped) {
					return
				}
			}
		}(p)
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("replica errors: %v", errs)
	}
	// one last run in case both stopped on the other's lock
	if rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{}); err != nil {
		t.Fatal(err)
	} else {
		total += rep.Total
	}
	if total != 25000 {
		t.Fatalf("the replicas reported %d rows deleted, want 25000 (each row once)", total)
	}
	if a, b := auditCount(t, db, "a", ""), auditCount(t, db, "b", ""); a != 10 || b != 0 {
		t.Fatalf("left a=%d b=%d, want the 10 recent rows of a", a, b)
	}
}

// Many old rows in one org: every run is bounded, the backlog goes down run after run, and writes and reads of the
// audit log are not held while the purge runs. RANGKA_AUDIT_PURGE_ROWS raises the row count (2000000 for the
// issue's case; the default keeps the suite fast).
func TestPurgeAuditLargeBacklog(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 6)
	rows := 200000
	if v, err := strconv.Atoi(os.Getenv("RANGKA_AUDIT_PURGE_ROWS")); err == nil && v > 0 {
		rows = v
	}
	for left := rows; left > 0; left -= 500000 {
		addAudit(t, db, "big", 400, min(left, 500000))
	}
	addAudit(t, db, "big", 1, 100)
	if _, err := db.Exec(ctx, "analyze rk_audit"); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var slowest time.Duration
	var probeErr error
	done := make(chan struct{})
	go func() { // a busy kernel keeps writing and reading the audit log meanwhile
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			start := time.Now()
			if err := Audit(ctx, db, "big", "u2", "record.created", "deal/new-"+strconv.Itoa(i), "baru", nil); err != nil {
				probeErr = err
				return
			}
			if _, err := ListAudit(ctx, db, AuditFilter{Orgs: []string{"big"}, Org: "big", Limit: 20}); err != nil {
				probeErr = err
				return
			}
			if d := time.Since(start); d > slowest {
				slowest = d
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	const maxBatches = 20
	var deleted int64
	runs := 0
	start := time.Now()
	for {
		runStart := time.Now()
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{MaxBatches: maxBatches})
		if err != nil {
			t.Fatal(err)
		}
		runs++
		deleted += rep.Total
		if rep.Batches > maxBatches || rep.Total > maxBatches*AuditPurgeBatch {
			t.Fatalf("run %d went past its bound: %+v", runs, rep)
		}
		if d := time.Since(runStart); d > AuditPurgeBudget+5*time.Second {
			t.Fatalf("run %d took %v, past its budget", runs, d)
		}
		if !rep.More {
			break
		}
		if rep.Total == 0 {
			t.Fatalf("run %d made no progress: %+v", runs, rep)
		}
	}
	close(stop)
	<-done
	if probeErr != nil {
		t.Fatal(probeErr)
	}
	t.Logf("%d rows purged in %d runs, %v; slowest concurrent write+read %v", deleted, runs, time.Since(start), slowest)
	if deleted != int64(rows) {
		t.Fatalf("deleted %d, want %d", deleted, rows)
	}
	if slowest > 2*time.Second {
		t.Fatalf("a write and read of the audit log waited %v during the purge", slowest)
	}
	if n := auditCount(t, db, "big", ""); n < 100 {
		t.Fatalf("the recent rows are kept: %d", n)
	}
}

// The retention changes while a run is going (an owner lowers or raises audit.retention_days): each org is purged
// with the value read when the run reached it, its audit.purged entry names that value, and the next run applies the
// new one.
func TestPurgeAuditRetentionChangesMidRun(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 100, 30) // past 90, within 365
	addAudit(t, db, "a", 400, 30) // past both
	addAudit(t, db, "a", 10, 5)

	var mu sync.Mutex
	days := 365
	calls := 0
	ret := func(string) int {
		mu.Lock()
		defer mu.Unlock()
		calls++
		d := days
		days = 90 // the configuration changes right after the run read it
		return d
	}
	rep, err := PurgeAudit(ctx, db, ret, AuditPurgeOpts{Batch: 10})
	if err != nil || rep.Total != 30 || rep.More {
		t.Fatalf("first run: %+v %v, want the 30 rows past 365 days", rep, err)
	}
	if calls != 1 {
		t.Fatalf("the retention is read once per org and run, read %d times", calls)
	}
	list, err := ListAudit(ctx, db, AuditFilter{Orgs: []string{"a"}, Org: "a", Kind: "audit.purged"})
	if err != nil || len(list) != 1 {
		t.Fatalf("purge entry: %v %v", list, err)
	}
	if d, _ := list[0].Data.(map[string]any); d["retention_days"] != int64(365) || d["deleted"] != int64(30) {
		t.Fatalf("the entry names the retention the run applied (365), got %+v", list[0].Data)
	}
	rep, err = PurgeAudit(ctx, db, ret, AuditPurgeOpts{Batch: 10})
	if err != nil || rep.Total != 30 {
		t.Fatalf("second run with the lowered retention: %+v %v, want the 30 rows past 90 days", rep, err)
	}
	if n := auditCount(t, db, "a", ""); n != 5 {
		t.Fatalf("%d rows left, want the 5 recent ones", n)
	}
}

// A kernel stopped in the middle of a purge (its context cancelled between or during batches) loses nothing it already
// committed and leaves no half-deleted batch: the rows it deleted are gone and counted in an audit.purged entry, the
// rest are untouched, the lock is free, and the next run finishes the job.
func TestPurgeAuditStoppedMidRun(t *testing.T) {
	base := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 400, 5000)
	addAudit(t, db, "a", 1, 7)

	ctx, cancel := context.WithCancel(base)
	defer cancel()
	ret := func(string) int { return 0 }
	auditPurgeAfterBatch = func(n int) {
		if n == 3 {
			cancel() // the kernel stops after the third batch committed
		}
	}
	defer func() { auditPurgeAfterBatch = nil }()
	rep, err := PurgeAudit(ctx, db, ret, AuditPurgeOpts{Batch: 100, MaxBatches: 1000})
	batches := rep.Batches
	if err == nil {
		t.Fatalf("a stopped run reports the stop: %+v", rep)
	}
	left := auditCount(t, db, "a", "")
	if rep.Total == 0 || left != 5007-rep.Total {
		t.Fatalf("stopped after %d batches: report says %d deleted, %d rows left of 5007", batches, rep.Total, left)
	}
	if batches != 3 || rep.Total != 300 {
		t.Fatalf("only the 3 committed batches count: %+v", rep)
	}
	if n := auditCount(t, db, "a", "audit.purged"); n != 1 {
		t.Fatalf("the stopped run still records what it deleted: %d entries", n)
	}
	// the next run (the restarted kernel) takes the lock and finishes
	rep2, err := PurgeAudit(base, db, ret, AuditPurgeOpts{})
	if err != nil || rep2.Skipped || rep.Total+rep2.Total != 5000 {
		t.Fatalf("next run: %+v %v, want the remaining %d rows", rep2, err, 5000-rep.Total)
	}
	if n := auditCount(t, db, "a", ""); n != 7 {
		t.Fatalf("%d rows left, want the 7 recent ones", n)
	}
}

// A retention far past the schema maximum (an owner typing 99999999 for "keep forever") is clamped to 36500 days: the
// delete does not overflow the cutoff, and the orgs after it are purged as usual (auditor finding F1).
func TestPurgeAuditHugeRetention(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	for _, huge := range []int{10_000_000, 3_000_000_000} {
		db, _ := auditDB(t, 4)
		addAudit(t, db, "a", 400, 10)
		addAudit(t, db, "b", 400, 10)
		rep, err := PurgeAudit(ctx, db, retentionOf(map[string]int{"a": huge}), AuditPurgeOpts{})
		if err != nil || len(rep.Failed) > 0 {
			t.Fatalf("retention %d: %+v %v", huge, rep, err)
		}
		if a, b := auditCount(t, db, "a", ""), auditCount(t, db, "b", ""); a != 10 || b != 0 {
			t.Fatalf("retention %d: a keeps %d (want 10), b keeps %d (want 0)", huge, a, b)
		}
		if n, err := purgeAuditBatch(ctx, db, "a", huge, 100, &auditTrace{}); err != nil || n != 0 {
			t.Fatalf("the statement caps the retention itself: %d %v", n, err)
		}
	}
}

// An error in one org's batch (here a trigger refusing its deletes) is recorded for that org and the run goes on with
// the others; the failing org is tried again by the next run (auditor finding F1).
func TestPurgeAuditOrgErrorDoesNotStopOthers(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	for _, org := range []string{"a", "b", "c"} {
		addAudit(t, db, org, 400, 25)
	}
	if _, err := db.Exec(context.Background(), `create function rk_test_refuse() returns trigger language plpgsql as $$
		begin if old.org_id = 'b' then raise exception 'refused for b'; end if; return old; end $$;
		create trigger rk_test_refuse before delete on rk_audit for each row execute function rk_test_refuse()`); err != nil {
		t.Fatal(err)
	}
	rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Batch: 10})
	if err != nil {
		t.Fatalf("one org's error does not fail the run: %v", err)
	}
	if len(rep.Failed) != 1 || rep.Failed["b"] == "" || rep.More {
		t.Fatalf("report %+v, want b failed and the run done", rep)
	}
	for org, want := range map[string]int64{"a": 0, "b": 25, "c": 0} {
		if n := auditCount(t, db, org, ""); n != want {
			t.Errorf("%s keeps %d rows, want %d", org, n, want)
		}
	}
	if _, err := db.Exec(context.Background(), "drop trigger rk_test_refuse on rk_audit"); err != nil {
		t.Fatal(err)
	}
	if rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{}); err != nil || rep.Deleted["b"] != 25 || len(rep.Failed) != 0 {
		t.Fatalf("the next run purges b: %+v %v", rep, err)
	}
}

// Orgs take turns within a run: a large backlog in the first org does not hold back a small one after it (auditor
// finding F4).
func TestPurgeAuditFairShare(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 400, 3000)
	addAudit(t, db, "b", 400, 50)
	addAudit(t, db, "c", 400, 150)
	rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Batch: 100, MaxBatches: 10})
	if err != nil || !rep.More || rep.Batches != 10 {
		t.Fatalf("report %+v %v, want 10 batches and more left", rep, err)
	}
	// round 1: a 100, b 50 (done), c 100; round 2: a 100, c 50 (done); then a alone: 5 more batches
	if rep.Deleted["b"] != 50 || rep.Deleted["c"] != 150 || rep.Deleted["a"] != 700 {
		t.Fatalf("deleted %v, want b 50 and c 150 in full, a 700", rep.Deleted)
	}
}

// More orgs than a run's batches (auditor finding F10): only orgs with something old cost a batch, and each run starts
// after the org the last one stopped at, so every org is purged within a bounded number of runs.
func TestAdvR2ManyOrgsStarve(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	for i := 0; i < 250; i++ {
		org := fmt.Sprintf("o%03d", i)
		addAudit(t, db, org, 400, 1) // one old row
		addAudit(t, db, org, 1, 1)   // one recent row (an active business)
	}
	oldLeft := func() int64 {
		res, err := db.Query(context.Background(), `select count(distinct org_id) from rk_audit where at < now() - interval '365 days'`)
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows[0][0].(int64)
	}
	start := ""
	runs := 0
	for ; oldLeft() > 0; runs++ {
		if runs == 3 {
			t.Fatalf("%d orgs still have old rows after 3 runs", oldLeft())
		}
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{StartAfter: start})
		if err != nil || len(rep.Failed) > 0 || rep.Batches > AuditPurgeMaxBatches {
			t.Fatalf("run %d: %+v %v", runs+1, rep, err)
		}
		start = rep.ResumeAfter
	}
	if runs != 2 {
		t.Fatalf("250 orgs with one old row each took %d runs of 200 batches, want 2", runs)
	}
	// a run with nothing old spends no batch, whatever the number of orgs
	if rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{StartAfter: start}); err != nil || rep.Batches != 0 || rep.More {
		t.Fatalf("nothing old left: %+v %v", rep, err)
	}
}

// Orgs whose backlog outlasts every run: each run starts after the org the last one stopped at, so the orgs late in
// the order get their turn (auditor finding F10).
func TestPurgeAuditResumesAfterLastOrg(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	for _, org := range []string{"a", "b", "c", "d", "e"} {
		addAudit(t, db, org, 400, 3)
	}
	start := ""
	var order []string
	for run := 0; run < 3; run++ {
		before := map[string]int64{}
		for _, org := range []string{"a", "b", "c", "d", "e"} {
			before[org] = auditCount(t, db, org, "")
		}
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Batch: 1, MaxBatches: 3, StartAfter: start})
		if err != nil || !rep.More {
			t.Fatalf("run %d: %+v %v", run+1, rep, err)
		}
		var got []string
		for _, org := range []string{"a", "b", "c", "d", "e"} {
			if auditCount(t, db, org, "") < before[org] {
				got = append(got, org)
			}
		}
		order = append(order, strings.Join(got, ""))
		start = rep.ResumeAfter
	}
	if strings.Join(order, " ") != "abc ade bcd" {
		t.Fatalf("orgs purged per run: %v, want abc, then d e a, then b c d", order)
	}
}

// A slow org (its deletes outlast the budget) never makes a run last past its deadline, and the next runs start after
// it, so the orgs after it are purged (auditor finding F11).
func TestPurgeAuditSlowOrgKeepsBudget(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	for _, org := range []string{"a", "b", "c"} {
		addAudit(t, db, org, 400, 3)
	}
	if _, err := db.Exec(context.Background(), `create function rk_test_slow() returns trigger language plpgsql as $$
		begin if old.org_id in ('a','b') then perform pg_sleep(5); end if; return old; end $$;
		create trigger rk_test_slow before delete on rk_audit for each row execute function rk_test_slow()`); err != nil {
		t.Fatal(err)
	}
	start := ""
	for run := 1; run <= 3; run++ {
		t0 := time.Now()
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Deadline: time.Now().Add(1500 * time.Millisecond), StartAfter: start})
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if d := time.Since(t0); d > 2500*time.Millisecond {
			t.Fatalf("run %d took %v, past its 1.5 s budget: %+v", run, d, rep)
		}
		start = rep.ResumeAfter
	}
	if n := auditCount(t, db, "c", ""); n != 0 {
		t.Fatalf("c keeps %d old rows after 3 runs", n)
	}
}

// linguisticAuditDB is auditDB on a database whose default collation is not byte order (contract 0112 §4): org ids
// with '-', '_' and digits sort differently there than in Go.
func linguisticAuditDB(t *testing.T) *pg.Pool {
	t.Helper()
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.NewLinguistic(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, systemSQL); err != nil {
		t.Fatal(err)
	}
	res, err := db.Query(ctx, `select array_agg(x order by x)::text from unnest(array['a-1', 'a_1', 'a1']) x`)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Rows[0][0].(string); got == "{a-1,a1,a_1}" {
		t.Skipf("database collation sorts like byte order (%s): nothing to prove", got)
	}
	return db
}

// rangka-os#418 audit R3 F16: on a database whose collation is not byte order, the run that carries the cursor from
// one run to the next still reaches every org. Before the fix the due list came in database order while the resume
// point was found in byte order, and four of these six orgs were never purged.
func TestPurgeAuditCollationCursor(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db := linguisticAuditDB(t)
	orgs := []string{"a-1", "a_1", "a1", "ab", "a-b", "a_b"}
	days := map[string]int{}
	for _, o := range orgs {
		addAudit(t, db, o, 400, 50)
		days[o] = 365
	}
	all, err := AuditOrgs(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	due, err := auditOrgsDue(ctx, db, days)
	if err != nil {
		t.Fatal(err)
	}
	if !sort.StringsAreSorted(all) || !sort.StringsAreSorted(due) || len(due) != len(orgs) {
		t.Fatalf("orgs %v, due %v: both must be in byte order", all, due)
	}
	var seq []string
	start := ""
	for run := 0; run < 12; run++ {
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Batch: 1, MaxBatches: 1, StartAfter: start})
		if err != nil {
			t.Fatal(err)
		}
		for o := range rep.Deleted {
			seq = append(seq, o)
		}
		start = rep.ResumeAfter
	}
	// one batch per run, in byte order, wrapping around: two full turns
	want := strings.Repeat("a-1 a-b a1 a_1 a_b ab ", 2)
	if got := strings.Join(seq, " ") + " "; got != want {
		t.Fatalf("purged per run %q, want %q", got, want)
	}
}

// rangka-os#418 audit R3 F16: 300 active orgs named with '-', '_' and digits, one more row past the retention every
// hour, runs cut short after 20 batches: every org is reached within a few turns of the rotation (300 / 20 = 15 runs).
func TestPurgeAuditCollationShortRuns(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db := linguisticAuditDB(t)
	var orgs []string
	for i := 0; i < 100; i++ {
		orgs = append(orgs, fmt.Sprintf("toko-%d", i), fmt.Sprintf("toko_%d", i), fmt.Sprintf("toko%d", i))
	}
	reached := map[string]int{}
	start := ""
	for run := 0; run < 45; run++ {
		if _, err := db.Exec(context.Background(), `insert into rk_audit (at, org_id, actor, kind, target, summary)
			select now() - interval '366 days', o, 'u1', 'record.updated', 't', 'entry' from jsonb_array_elements_text($1::jsonb) o`,
			pg.JSON{V: orgs}); err != nil {
			t.Fatal(err)
		}
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{MaxBatches: 20, StartAfter: start})
		if err != nil {
			t.Fatal(err)
		}
		for o := range rep.Deleted {
			reached[o]++
		}
		start = rep.ResumeAfter
	}
	var never []string
	for _, o := range orgs {
		if reached[o] < 2 {
			never = append(never, o)
		}
	}
	if len(never) > 0 {
		t.Fatalf("%d of %d orgs purged fewer than twice in 45 runs of 20 batches: %v", len(never), len(orgs), never)
	}
}

// rangka-os#418 audit R3 F17: another session holds an ACCESS EXCLUSIVE lock on rk_audit (DDL). The run ends at its
// deadline, says why, and deletes nothing; once the lock is gone the next run purges as usual.
func TestPurgeAuditLockedTableEndsInBudget(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 400, 10)
	addAudit(t, db, "b", 400, 10)
	tx, err := db.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), "lock table rk_audit in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Deadline: time.Now().Add(1500 * time.Millisecond)})
	took := time.Since(t0)
	tx.Rollback(context.Background())
	if err == nil || !strings.Contains(err.Error(), "listing orgs") {
		t.Fatalf("locked table: report %+v, err %v; want an error naming the org listing", rep, err)
	}
	if took > 2500*time.Millisecond {
		t.Fatalf("locked table: the run took %v, past its 1.5 s budget", took)
	}
	if rep.Total != 0 {
		t.Fatalf("locked table: deleted %d", rep.Total)
	}
	rep, err = PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{})
	if err != nil || rep.Total != 20 {
		t.Fatalf("after the lock: report %+v, err %v", rep, err)
	}
}

// purgedEntries maps each org to the deleted counts of its audit.purged entries.
func purgedEntries(t *testing.T, db *pg.Pool) map[string][]int64 {
	t.Helper()
	res, err := db.Query(context.Background(), `select org_id, (data->>'deleted')::bigint from rk_audit
		where kind = 'audit.purged' order by org_id, id`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]int64{}
	for _, r := range res.Rows {
		out[r[0].(string)] = append(out[r[0].(string)], r[1].(int64))
	}
	return out
}

// rangka-os#418 audit R3 F17 / R4 F20: a SHARE lock on rk_audit taken after the first batch (CREATE INDEX, a
// migration) blocks every later batch. The run ends within its budget, the orgs it could not reach are named in
// failed, and the org that lost rows before the lock has its audit.purged entry: it was written with the delete.
func TestPurgeAuditLockMidRunKeepsTraces(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 400, 10)
	addAudit(t, db, "b", 400, 10)
	var tx *pg.Tx
	auditPurgeAfterBatch = func(n int) {
		if n != 1 {
			return
		}
		var err error
		if tx, err = db.Begin(context.Background()); err != nil {
			t.Error(err)
			return
		}
		if _, err := tx.Exec(context.Background(), "lock table rk_audit in share mode"); err != nil {
			t.Error(err)
		}
	}
	defer func() { auditPurgeAfterBatch = nil }()
	t0 := time.Now()
	rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Batch: 5, Deadline: time.Now().Add(3 * time.Second)})
	took := time.Since(t0)
	if tx != nil {
		tx.Rollback(context.Background())
	}
	if err != nil || took > 4*time.Second {
		t.Fatalf("report %+v, err %v after %v; want the run to end in its 3 s budget", rep, err, took)
	}
	if rep.Total != 5 || rep.Deleted["a"] != 5 || len(rep.Failed) == 0 {
		t.Fatalf("report %+v: want 5 rows of a, then failures behind the lock", rep)
	}
	got := purgedEntries(t, db)
	if len(got) != 1 || len(got["a"]) != 1 || got["a"][0] != 5 || auditCount(t, db, "a", "") != 5 {
		t.Fatalf("entries %v, %d rows of a left: want one entry for a saying 5", got, auditCount(t, db, "a", ""))
	}
}

// rangka-os#418 audit R4 F20: every audit.purged insert is slow (a loaded database). Before, the entries were written
// after the run within 2 s and the late orgs got none; now each entry is written with its org's delete, so every org
// that lost rows has an entry with exactly the rows it lost, however the run ends.
func TestPurgeAuditSlowTraceEveryOrgTraced(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	var orgs []string
	for i := 0; i < 200; i++ {
		orgs = append(orgs, fmt.Sprintf("org%03d", i))
	}
	if _, err := db.Exec(context.Background(), `insert into rk_audit (at, org_id, actor, kind, target, summary)
		select now() - interval '400 days', o, 'u1', 'record.updated', 't', 'e'
		from jsonb_array_elements_text($1::jsonb) o, generate_series(1, 3)`, pg.JSON{V: orgs}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), `create function rk_test_slow_purged() returns trigger language plpgsql as $$
		begin if new.kind = 'audit.purged' then perform pg_sleep(0.015); end if; return new; end $$;
		create trigger rk_test_slow_purged before insert on rk_audit for each row execute function rk_test_slow_purged()`); err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 5; run++ {
		rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Deadline: time.Now().Add(2 * time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		if !rep.More {
			break
		}
	}
	got := purgedEntries(t, db)
	for _, o := range orgs {
		lost := 3 - auditCount(t, db, o, "")
		var traced int64
		for _, n := range got[o] {
			traced += n
		}
		if traced != lost {
			t.Errorf("org %s lost %d rows, its audit.purged entries say %d", o, lost, traced)
		}
	}
	if n := auditCount(t, db, "org199", ""); n != 0 {
		t.Errorf("org199 still has %d old rows after the runs", n)
	}
}

// rangka-os#418 audit R4 F20: one run, several batches of the same org: one audit.purged entry whose count grows with
// every committed batch.
func TestPurgeAuditOneTracePerOrgPerRun(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, _ := auditDB(t, 4)
	addAudit(t, db, "a", 400, 23)
	var seen []int64
	auditPurgeAfterBatch = func(int) {
		if e := purgedEntries(t, db)["a"]; len(e) == 1 {
			seen = append(seen, e[0])
		}
	}
	defer func() { auditPurgeAfterBatch = nil }()
	rep, err := PurgeAudit(ctx, db, retentionOf(nil), AuditPurgeOpts{Batch: 10})
	if err != nil || rep.Total != 23 || rep.Batches != 3 {
		t.Fatalf("report %+v, err %v", rep, err)
	}
	if fmt.Sprint(seen) != "[10 20 23]" {
		t.Fatalf("entry count after each batch %v, want [10 20 23]", seen)
	}
	if got := purgedEntries(t, db); len(got["a"]) != 1 {
		t.Fatalf("entries %v, want one for the run", got)
	}
}
