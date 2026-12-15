package backup_test

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// repeatsAndReminders writes a repeat of org with one copy's claim, and one reminder.
func (s *source) repeatsAndReminders(t *testing.T, org string) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	next := time.Date(2027, 2, 28, 0, 0, 0, 0, time.UTC)
	if err := store.SaveRepeat(ctx, s.db, store.Repeat{ID: "rpt_" + org, Org: org, Model: "sales_invoice", Record: "INV-1", Owner: 7, Frequency: "monthly",
		StartOn: "2027-01-31", Enabled: true, Notify: true, Seq: 2, NextOn: "2027-02-28", NextAt: &next}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimRepeatRun(ctx, s.db, org, "rpt_"+org, "sales_invoice", store.RepeatRun{Seq: 1, On: "2027-01-31", State: "made",
		Record: "INV-2", At: fixedNow()}); err != nil {
		t.Fatal(err)
	}
	r := store.Reminder{ID: "rem_" + org, Org: org, Model: "deal", Record: "DEAL-1", Member: 7, RemindAt: next, Timezone: "Asia/Jayapura",
		Note: "telepon", CreatedAt: fixedNow()}
	if err := store.InsertReminder(ctx, s.db, &r); err != nil {
		t.Fatal(err)
	}
}

// Repeats, their runs and reminders are org data (contracts 0144 §2, 0145 §2): a whole archive carries every org's,
// an org archive its own, with the owner and member ids kept (the columns are not user_id), so a restored repeat does
// not make a copy again and a restored reminder still fires once.
func TestRepeatsAndRemindersRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	s.repeatsAndReminders(t, "kopi-senja")
	s.repeatsAndReminders(t, "toko-lain")

	check := func(dst *pg.Pool, org string) {
		t.Helper()
		octx := pg.WithOrg(ctx, org)
		x, err := store.GetRepeat(octx, dst, org, "rpt_"+org, false)
		if err != nil || x.Owner != 7 || x.StartOn != "2027-01-31" || x.Seq != 2 || x.NextOn != "2027-02-28" {
			t.Fatalf("%s: restored repeat %+v, %v", org, x, err)
		}
		if run, ok, err := store.RepeatRunFor(octx, dst, org, "rpt_"+org, 1); err != nil || !ok || run.Record != "INV-2" {
			t.Fatalf("%s: restored run %+v %v %v", org, run, ok, err)
		}
		r, err := store.GetReminder(octx, dst, org, "rem_"+org, false)
		if err != nil || r.Member != 7 || r.Note != "telepon" || r.State != "pending" || r.Timezone != "Asia/Jayapura" {
			t.Fatalf("%s: restored reminder %+v, %v", org, r, err)
		}
	}
	whole := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, whole, s.backup(t, ""), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(whole, "kopi-senja")
	check(whole, "toko-lain")

	one := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, one, s.backup(t, "kopi-senja"), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(one, "kopi-senja")
	for _, tbl := range []string{"rk_repeats", "rk_repeat_runs", "rk_reminders"} {
		if n := count(t, one, "select count(*) from "+tbl+" where org_id <> 'kopi-senja'"); n != 0 {
			t.Errorf("org archive restored %d rows of another org into %s", n, tbl)
		}
	}
}
