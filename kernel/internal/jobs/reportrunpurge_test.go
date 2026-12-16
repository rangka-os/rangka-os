package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0154 §6: the purge of expired background report runs is enqueued once per hour across instances, never for
// a paused hour, never by a scheduler without ReportRunPurge; the purge deletes only expired runs, in batches.
func TestReportRunPurgeTickAndPurge(t *testing.T) {
	ctx := pg.WithOrg(context.Background(), "")
	db, err := pg.NewPool(ctx, testdb.New(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	count := func() int64 {
		t.Helper()
		res, err := db.Query(ctx, "select count(*) from rk_jobs where kind = $1 and org_id = '' and max_attempts = 1", ReportRunPurgeKind)
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows[0][0].(int64)
	}
	a, b, off := NewScheduler(New(db, 1, 1), nil), NewScheduler(New(db, 1, 1), nil), NewScheduler(New(db, 1, 1), nil)
	a.ReportRunPurge, b.ReportRunPurge = true, true
	hour := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a.reportRunPurgeTick(ctx, hour.Add(5*time.Minute), PauseState{})
	b.reportRunPurgeTick(ctx, hour.Add(7*time.Minute), PauseState{})
	off.reportRunPurgeTick(ctx, hour.Add(8*time.Minute), PauseState{})
	if n := count(); n != 1 {
		t.Fatalf("one hour on two instances: %d jobs, want 1", n)
	}
	a.reportRunPurgeTick(ctx, hour.Add(65*time.Minute), PauseState{Paused: true})
	if n := count(); n != 1 {
		t.Fatalf("a paused hour: %d jobs, want 1", n)
	}
	a.reportRunPurgeTick(ctx, hour.Add(125*time.Minute), PauseState{})
	if n := count(); n != 2 {
		t.Fatalf("after the pause: %d jobs, want 2", n)
	}

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	// 1,203 expired runs in two orgs (more than two batches) and one kept
	if _, err := db.Exec(ctx, `insert into rk_report_runs (id, org_id, source, name, cache_key, scope, created_by, expires_at)
		select 'rrn_' || g, case when g % 2 = 0 then 'a' else 'b' end, 'report', 'x', 'k', 's', 'p', $1::timestamptz - interval '1 second'
		from generate_series(1, 1203) g`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `insert into rk_report_runs (id, org_id, source, name, cache_key, scope, created_by, expires_at)
		values ('rrn_kept', 'a', 'report', 'x', 'k', 's', 'p', $1::timestamptz + interval '1 hour')`, now); err != nil {
		t.Fatal(err)
	}
	n, err := store.PurgeReportRuns(ctx, db, now, time.Time{})
	if err != nil || n != 1203 {
		t.Fatalf("purged %d, %v", n, err)
	}
	res, err := db.Query(ctx, "select id from rk_report_runs")
	if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != "rrn_kept" {
		t.Fatalf("left: %v %v", res, err)
	}
}
