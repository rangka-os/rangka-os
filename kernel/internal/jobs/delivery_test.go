package jobs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

type deliveryJobRow struct{ org, schedule, slot string }

func deliveryJobs(t *testing.T, db *pg.Pool) []deliveryJobRow {
	t.Helper()
	res, err := db.Query(context.Background(), `select org_id, args->>'schedule', args->>'slot' from rk_jobs where kind = 'delivery' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var out []deliveryJobRow
	for _, r := range res.Rows {
		out = append(out, deliveryJobRow{r[0].(string), r[1].(string), r[2].(string)})
	}
	return out
}

func insertSchedule(t *testing.T, db *pg.Pool, org, id, cron string, next time.Time) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	if err := store.InsertSchedule(ctx, db, org, store.Schedule{ID: id, Owner: "ceo@saga.co.id", Name: "Senin", Kind: "dashboard", Source: "sales",
		Cron: cron, Channel: "whatsapp", Format: "text", Recipients: []string{"ceo@saga.co.id"}, Enabled: true, NextRunAt: &next}, next); err != nil {
		t.Fatal(err)
	}
}

// A due schedule is enqueued once per slot (two ticks, two schedulers: one job), its next run moves to the next cron
// time, missed slots collapse into the latest, a schedule of an org the scheduler does not run for (a sandbox) stays,
// and a paused scheduler skips the slot without catching it up (contract 0121 §6).
func TestDeliveryTick(t *testing.T) {
	ctx := context.Background()
	db := orgSchedDB(t)
	clock := time.Date(2026, 11, 2, 7, 0, 30, 0, jakarta) // a Monday
	var mu sync.Mutex
	var logged []string
	newSched := func() *Scheduler {
		s := NewScheduler(New(db, 1, 1), jakarta)
		s.SetNow(func() time.Time { return clock })
		s.Deliveries = true
		s.Log = func(f string, a ...any) {
			mu.Lock()
			logged = append(logged, f)
			mu.Unlock()
		}
		orgs := &fixedOrgs{}
		orgs.set("kopi")
		s.Orgs = orgs.get
		return s
	}
	monday7 := time.Date(2026, 11, 2, 7, 0, 0, 0, jakarta)
	insertSchedule(t, db, "kopi", "dlv_mon", "0 7 * * 1", monday7)
	// daily at 07:00, last due three days ago: one run for today's slot
	insertSchedule(t, db, "kopi", "dlv_daily", "0 7 * * *", monday7.AddDate(0, 0, -3))
	// an org the scheduler does not run for (a ruang coba) is never enqueued
	insertSchedule(t, db, "kopi-coba", "dlv_sandbox", "0 7 * * 1", monday7)
	a, b := newSched(), newSched()
	a.Tick(ctx)
	b.Tick(ctx)
	a.Tick(ctx)
	got := deliveryJobs(t, db)
	want := map[string]string{"dlv_mon": "2026-11-02T00:00:00Z", "dlv_daily": "2026-11-02T00:00:00Z"}
	if len(got) != 2 {
		t.Fatalf("jobs %+v", got)
	}
	for _, j := range got {
		if j.org != "kopi" || want[j.schedule] != j.slot {
			t.Fatalf("job %+v, want slots %v", j, want)
		}
	}
	next := func(org, id string) time.Time {
		s, err := store.GetSchedule(pg.WithOrg(ctx, org), db, org, id)
		if err != nil || s.NextRunAt == nil {
			t.Fatalf("%s: %+v %v", id, s, err)
		}
		return s.NextRunAt.In(jakarta)
	}
	if n := next("kopi", "dlv_mon"); !n.Equal(time.Date(2026, 11, 9, 7, 0, 0, 0, jakarta)) {
		t.Fatalf("next Monday: %v", n)
	}
	if n := next("kopi", "dlv_daily"); !n.Equal(time.Date(2026, 11, 3, 7, 0, 0, 0, jakarta)) {
		t.Fatalf("next day: %v", n)
	}
	if n := next("kopi-coba", "dlv_sandbox"); !n.Equal(monday7) {
		t.Fatalf("the sandbox schedule moved: %v", n)
	}

	// the next Monday, paused: the slot is skipped and logged, and not caught up after the pause
	clock = time.Date(2026, 11, 9, 7, 0, 10, 0, jakarta)
	if _, err := Pause(ctx, db, time.Date(2026, 11, 9, 8, 0, 0, 0, jakarta), "uji", "ops", clock.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	a.Tick(ctx)
	clock = time.Date(2026, 11, 9, 8, 0, 10, 0, jakarta)
	a.Tick(ctx)
	for _, j := range deliveryJobs(t, db) {
		if j.schedule == "dlv_mon" && j.slot != "2026-11-02T00:00:00Z" {
			t.Fatalf("a paused slot was enqueued: %+v", j)
		}
	}
	if n := next("kopi", "dlv_mon"); !n.Equal(time.Date(2026, 11, 16, 7, 0, 0, 0, jakarta)) {
		t.Fatalf("after the pause: %v", n)
	}
	mu.Lock()
	skipped := false
	for _, l := range logged {
		skipped = skipped || strings.HasPrefix(l, "scheduler: paused: skipped delivery")
	}
	mu.Unlock()
	if !skipped {
		t.Fatalf("the skipped delivery was not logged: %v", logged)
	}

	// a cron that no longer parses turns its schedule off instead of failing every tick
	insertSchedule(t, db, "kopi", "dlv_bad", "61 7 * * *", clock.Add(-time.Minute))
	a.Tick(ctx)
	s, err := store.GetSchedule(pg.WithOrg(ctx, "kopi"), db, "kopi", "dlv_bad")
	if err != nil || s.Enabled || s.NextRunAt != nil {
		t.Fatalf("bad cron: %+v %v", s, err)
	}
}

func TestNextRun(t *testing.T) {
	f := NextRun(jakarta)
	got, err := f("0 7 * * 1", time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC))
	if err != nil || !got.Equal(time.Date(2026, 11, 2, 7, 0, 0, 0, jakarta)) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := f("* *", time.Now()); err == nil {
		t.Fatal("bad cron accepted")
	}
}
