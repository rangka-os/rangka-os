package backup_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// schedules writes a delivery schedule of org and one send of its run.
func (s *source) schedules(t *testing.T, org, owner string) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	next := fixedNow().Add(24 * time.Hour)
	if err := store.InsertSchedule(ctx, s.db, org, store.Schedule{ID: "dlv_" + org, Owner: owner, Name: "Senin", Kind: "dashboard", Source: "sales_overview",
		Params: map[string]any{"period": 7}, Cron: "0 7 * * 1", Channel: "whatsapp", Format: "text", Recipients: []string{owner}, Enabled: true,
		NextRunAt: &next}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimSend(ctx, s.db, org, "dlv_"+org, fixedNow(), store.Send{Recipient: owner, State: "sent", At: fixedNow()}); err != nil {
		t.Fatal(err)
	}
}

// Delivery schedules and their sends are org data (contract 0121 §3): a whole archive carries every org's, an org
// archive its own, so a restore the same day does not send a run again.
func TestDeliveryRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	s.schedules(t, "kopi-senja", "ceo@saga.co.id")
	s.schedules(t, "toko-lain", "pemilik@toko-lain.test")

	check := func(dst *pg.Pool, org, owner string) {
		t.Helper()
		octx := pg.WithOrg(ctx, org)
		sc, err := store.GetSchedule(octx, dst, org, "dlv_"+org)
		if err != nil || sc.Owner != owner || sc.Cron != "0 7 * * 1" || len(sc.Recipients) != 1 || sc.NextRunAt == nil || fmt.Sprint(sc.Params["period"]) != "7" {
			t.Fatalf("%s: restored schedule %+v, %v", org, sc, err)
		}
		sends, err := store.RunSends(octx, dst, org, "dlv_"+org, fixedNow())
		if err != nil || sends[owner].State != "sent" {
			t.Fatalf("%s: restored sends %+v, %v", org, sends, err)
		}
	}
	whole := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, whole, s.backup(t, ""), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(whole, "kopi-senja", "ceo@saga.co.id")
	check(whole, "toko-lain", "pemilik@toko-lain.test")

	one := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, one, s.backup(t, "kopi-senja"), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(one, "kopi-senja", "ceo@saga.co.id")
	for _, tbl := range []string{"rk_delivery_schedules", "rk_delivery_sends"} {
		if n := count(t, one, "select count(*) from "+tbl+" where org_id <> 'kopi-senja'"); n != 0 {
			t.Errorf("org archive restored %d rows of another org into %s", n, tbl)
		}
	}
}
