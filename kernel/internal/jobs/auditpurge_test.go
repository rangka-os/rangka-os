package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// rangka-os#418: two kernel instances ticking in the same hour enqueue one installation-wide audit_purge job; the next
// hour gets its own; a paused hour gets none; a scheduler without AuditPurge never enqueues it.
func TestAuditPurgeTickOncePerHour(t *testing.T) {
	ctx := context.Background()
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
		res, err := db.Query(ctx, "select count(*) from rk_jobs where kind = $1 and org_id = '' and max_attempts = 1", AuditPurgeKind)
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows[0][0].(int64)
	}
	a, b, off := NewScheduler(New(db, 1, 1), nil), NewScheduler(New(db, 1, 1), nil), NewScheduler(New(db, 1, 1), nil)
	a.AuditPurge, b.AuditPurge = true, true
	hour := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	a.auditPurgeTick(ctx, hour.Add(5*time.Minute), PauseState{})
	b.auditPurgeTick(ctx, hour.Add(7*time.Minute), PauseState{})
	a.auditPurgeTick(ctx, hour.Add(50*time.Minute), PauseState{})
	off.auditPurgeTick(ctx, hour.Add(5*time.Minute), PauseState{})
	if n := count(); n != 1 {
		t.Fatalf("one hour on two instances: %d jobs, want 1", n)
	}
	a.auditPurgeTick(ctx, hour.Add(65*time.Minute), PauseState{})
	b.auditPurgeTick(ctx, hour.Add(66*time.Minute), PauseState{})
	if n := count(); n != 2 {
		t.Fatalf("the next hour: %d jobs, want 2", n)
	}
	a.auditPurgeTick(ctx, hour.Add(125*time.Minute), PauseState{Paused: true})
	a.auditPurgeTick(ctx, hour.Add(130*time.Minute), PauseState{}) // the paused hour is not caught up
	if n := count(); n != 2 {
		t.Fatalf("a paused hour: %d jobs, want 2", n)
	}
	a.auditPurgeTick(ctx, hour.Add(185*time.Minute), PauseState{})
	if n := count(); n != 3 {
		t.Fatalf("after the pause: %d jobs, want 3", n)
	}
}

// The installation-wide audit_purge job is not in an org's job list and cannot be read by an org, as its events are
// not in an org's event stream (contract 0112 §6, auditor finding F5).
func TestInstallationJobHiddenFromOrgs(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	q := New(db, 1, 1)
	inst, err := q.Enqueue(ctx, nil, AuditPurgeKind, "", nil, engine.EnqueueOpts{MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	own, err := q.Enqueue(ctx, nil, "flow", "kedai", nil, engine.EnqueueOpts{})
	if err != nil {
		t.Fatal(err)
	}
	list, _, err := q.List(ctx, "kedai", "", ListFilter{})
	if err != nil || len(list) != 1 || list[0]["id"] != own {
		t.Fatalf("kedai's job list: %v %v, want only its own job %d", list, err, own)
	}
	if j, err := q.Get(ctx, "kedai", "", inst); err != nil || j != nil {
		t.Fatalf("kedai reads the installation job: %v %v", j, err)
	}
	if j, err := q.Get(ctx, "kedai", "", own); err != nil || j == nil {
		t.Fatalf("kedai reads its own job: %v %v", j, err)
	}
	if list, _, err := q.List(ctx, "", "", ListFilter{}); err != nil || len(list) != 1 || list[0]["id"] != inst {
		t.Fatalf("the installation's list: %v %v", list, err)
	}
}
