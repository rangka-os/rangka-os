package jobs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

type repeatJobRow struct {
	org, repeat, on string
	seq             float64
	due             bool // scheduled_at at or before the database's now(): the queue hands it out
}

func repeatJobs(t *testing.T, db *pg.Pool) []repeatJobRow {
	t.Helper()
	res, err := db.Query(context.Background(), `select org_id, args->>'repeat', args->>'on', (args->>'seq')::float8, scheduled_at <= now()
		from rk_jobs where kind = 'repeat' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var out []repeatJobRow
	for _, r := range res.Rows {
		out = append(out, repeatJobRow{r[0].(string), r[1].(string), r[2].(string), r[3].(float64), r[4].(bool)})
	}
	return out
}

func insertRepeat(t *testing.T, db *pg.Pool, org, id, record, freq, start, end string, seq int) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	_, day := engine.RepeatNext(start, freq, end, seq, "")
	x := store.Repeat{ID: id, Org: org, Model: "sales_invoice", Record: record, Owner: 1, Frequency: freq, StartOn: start, EndOn: end,
		Enabled: true, Notify: true, Seq: seq, NextOn: day, NextAt: engine.RepeatAt(day, jakarta)}
	if err := store.SaveRepeat(ctx, db, x, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func repeatAt(t *testing.T, db *pg.Pool, org, id string) store.Repeat {
	t.Helper()
	x, err := store.GetRepeat(pg.WithOrg(context.Background(), org), db, org, id, false)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// A copy whose day has come is enqueued once (two schedulers, repeated ticks), the repeat moves to its next copy
// anchored to its start (31 Jan → 28 Feb → 31 Mar), missed copies are each enqueued, a repeat ends after its end
// day, a sandbox's repeat never runs, and a paused scheduler claims the copy skipped without enqueueing it
// (contract 0144 §5). The business clock runs in 2027 while the queue's clock is the real one: every job is due at
// once on the queue's clock.
func TestRepeatTick(t *testing.T) {
	ctx := context.Background()
	db := orgSchedDB(t)
	var mu sync.Mutex
	clock := time.Date(2027, 2, 28, 0, 0, 5, 0, jakarta)
	var logged []string
	newSched := func() *Scheduler {
		s := NewScheduler(New(db, 1, 1), jakarta)
		s.SetNow(func() time.Time { mu.Lock(); defer mu.Unlock(); return clock })
		s.Repeats = true
		s.Log = func(f string, a ...any) { mu.Lock(); logged = append(logged, f); mu.Unlock() }
		orgs := &fixedOrgs{}
		orgs.set("kopi")
		s.Orgs = orgs.get
		return s
	}
	set := func(t time.Time) { mu.Lock(); clock = t; mu.Unlock() }
	insertRepeat(t, db, "kopi", "rpt_month", "INV-1", "monthly", "2027-01-31", "", 1)
	// a daily repeat whose last three copies were missed while the kernel was down
	insertRepeat(t, db, "kopi", "rpt_daily", "INV-2", "daily", "2027-02-24", "2027-03-01", 1)
	insertRepeat(t, db, "kopi-coba", "rpt_sandbox", "INV-3", "monthly", "2027-01-31", "", 1)
	a, b := newSched(), newSched()
	a.Tick(ctx)
	b.Tick(ctx)
	a.Tick(ctx)
	got := map[string][]string{}
	for _, j := range repeatJobs(t, db) {
		if j.org != "kopi" || !j.due {
			t.Fatalf("job %+v", j)
		}
		got[j.repeat] = append(got[j.repeat], j.on)
	}
	if strings.Join(got["rpt_month"], ",") != "2027-02-28" {
		t.Fatalf("monthly copies %v", got)
	}
	if strings.Join(got["rpt_daily"], ",") != "2027-02-25,2027-02-26,2027-02-27,2027-02-28" {
		t.Fatalf("missed daily copies %v", got)
	}
	if len(got["rpt_sandbox"]) != 0 {
		t.Fatal("a sandbox's repeat ran")
	}
	if x := repeatAt(t, db, "kopi", "rpt_month"); x.Seq != 2 || x.NextOn != "2027-03-31" || !x.NextAt.Equal(time.Date(2027, 3, 31, 0, 0, 0, 0, jakarta)) {
		t.Fatalf("next monthly copy %+v", x)
	}
	// the last daily copy is on its end day, then the repeat has ended
	set(time.Date(2027, 3, 1, 0, 1, 0, 0, jakarta))
	a.Tick(ctx)
	if x := repeatAt(t, db, "kopi", "rpt_daily"); x.NextOn != "" || x.NextAt != nil || x.LastResult["reason"] != "ended" || !x.Enabled {
		t.Fatalf("ended daily %+v", x)
	}
	// 31 March: the 31st again
	set(time.Date(2027, 3, 31, 0, 0, 1, 0, jakarta))
	b.Tick(ctx)
	got = map[string][]string{}
	for _, j := range repeatJobs(t, db) {
		got[j.repeat] = append(got[j.repeat], j.on)
	}
	if strings.Join(got["rpt_month"], ",") != "2027-02-28,2027-03-31" || len(got["rpt_daily"]) != 5 {
		t.Fatalf("copies by 31 Mar %v", got)
	}

	// 30 April while paused: claimed skipped, never enqueued, and not made after the pause
	set(time.Date(2027, 4, 30, 0, 0, 10, 0, jakarta))
	if _, err := Pause(ctx, db, time.Date(2027, 4, 30, 6, 0, 0, 0, jakarta), "uji", "ops", clock.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	a.Tick(ctx)
	set(time.Date(2027, 4, 30, 6, 0, 10, 0, jakarta))
	a.Tick(ctx)
	for _, j := range repeatJobs(t, db) {
		if j.repeat == "rpt_month" && j.on == "2027-04-30" {
			t.Fatal("a paused copy was enqueued")
		}
	}
	run, ok, err := store.RepeatRunFor(pg.WithOrg(ctx, "kopi"), db, "kopi", "rpt_month", 3)
	if err != nil || !ok || run.State != "skipped" || run.Reason != "paused" || run.On != "2027-04-30" {
		t.Fatalf("paused claim %+v %v %v", run, ok, err)
	}
	if x := repeatAt(t, db, "kopi", "rpt_month"); x.Seq != 4 || x.NextOn != "2027-05-31" {
		t.Fatalf("after the pause %+v", x)
	}
	mu.Lock()
	skipped := false
	for _, l := range logged {
		skipped = skipped || strings.HasPrefix(l, "scheduler: paused: skipped repeat")
	}
	mu.Unlock()
	if !skipped {
		t.Fatalf("the skipped copy was not logged: %v", logged)
	}
}

type reminderJobRow struct {
	org, reminder string
	due           bool
}

func reminderJobs(t *testing.T, db *pg.Pool) []reminderJobRow {
	t.Helper()
	res, err := db.Query(context.Background(), `select org_id, args->>'reminder', scheduled_at <= now() from rk_jobs where kind = 'reminder' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var out []reminderJobRow
	for _, r := range res.Rows {
		out = append(out, reminderJobRow{r[0].(string), r[1].(string), r[2].(bool)})
	}
	return out
}

// A reminder whose time has passed on the business clock is queued once, whatever instances and ticks do; one not
// yet due waits; a paused scheduler holds reminders and the first tick after the pause queues them; a sandbox's
// reminder is never queued (contract 0145 §5).
func TestReminderTick(t *testing.T) {
	ctx := context.Background()
	db := orgSchedDB(t)
	var mu sync.Mutex
	clock := time.Date(2026, 10, 31, 0, 0, 2, 0, time.UTC)
	newSched := func() *Scheduler {
		s := NewScheduler(New(db, 1, 1), jakarta)
		s.SetNow(func() time.Time { mu.Lock(); defer mu.Unlock(); return clock })
		s.Reminders = true
		orgs := &fixedOrgs{}
		orgs.set("kopi")
		s.Orgs = orgs.get
		return s
	}
	set := func(t time.Time) { mu.Lock(); clock = t; mu.Unlock() }
	add := func(org, id string, at time.Time) {
		x := store.Reminder{ID: id, Org: org, Model: "deal", Record: "DEAL-1", Member: 1, RemindAt: at, Timezone: "Asia/Jayapura", CreatedAt: at.Add(-time.Hour)}
		if err := store.InsertReminder(pg.WithOrg(ctx, org), db, &x); err != nil {
			t.Fatal(err)
		}
	}
	nine := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC) // 09:00 WIT
	add("kopi", "rem_due", nine)
	add("kopi", "rem_later", nine.Add(time.Hour))
	add("kopi-coba", "rem_sandbox", nine)
	a, b := newSched(), newSched()
	var wg sync.WaitGroup
	for _, s := range []*Scheduler{a, b, a, b} {
		wg.Add(1)
		go func(s *Scheduler) { defer wg.Done(); s.Tick(ctx) }(s)
	}
	wg.Wait()
	jobs := reminderJobs(t, db)
	if len(jobs) != 1 || jobs[0].reminder != "rem_due" || jobs[0].org != "kopi" || !jobs[0].due {
		t.Fatalf("jobs %+v", jobs)
	}
	state := func(org, id string) string {
		x, err := store.GetReminder(pg.WithOrg(ctx, org), db, org, id, false)
		if err != nil {
			t.Fatal(err)
		}
		return x.State
	}
	if state("kopi", "rem_due") != "queued" || state("kopi", "rem_later") != "pending" || state("kopi-coba", "rem_sandbox") != "pending" {
		t.Fatal("states after the tick")
	}
	// paused through 10:00 WIT: held, then queued by the first tick after the pause
	set(nine.Add(time.Hour + 5*time.Second))
	if _, err := Pause(ctx, db, nine.Add(2*time.Hour), "uji", "ops", nine); err != nil {
		t.Fatal(err)
	}
	a.Tick(ctx)
	if len(reminderJobs(t, db)) != 1 || state("kopi", "rem_later") != "pending" {
		t.Fatal("a reminder was queued while paused")
	}
	set(nine.Add(2*time.Hour + 5*time.Second))
	a.Tick(ctx)
	if jobs := reminderJobs(t, db); len(jobs) != 2 || jobs[1].reminder != "rem_later" || state("kopi", "rem_later") != "queued" {
		t.Fatalf("after the pause %+v", jobs)
	}
}
