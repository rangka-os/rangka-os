package backup_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// views writes a personal and a shared view of sales_invoice in org, and makes the shared one a role's default.
func (s *source) views(t *testing.T, org, owner string) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	for _, v := range []store.View{
		{ID: "vw_" + org + "_mine", Model: "sales_invoice", Owner: owner, Name: "Punyaku", ViewType: "report", Filter: "grand_total > 0",
			FilterRows: json.RawMessage(`[{"field":"outlet","op":"in","value":["OUT-01"]}]`), Columns: []string{"name", "grand_total"}, Sort: "-grand_total", PageSize: 50},
		{ID: "vw_" + org + "_team", Model: "sales_invoice", Owner: owner, Name: "Piutang > 30 hari", ViewType: "list",
			Filter: "days_between(due_date, today()) > 30", SharedWith: []string{"outlet_staff"}},
	} {
		if err := store.InsertView(ctx, s.db, org, v, fixedNow()); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetViewDefault(ctx, s.db, org, "sales_invoice", "outlet_staff", "vw_"+org+"_team", owner, fixedNow()); err != nil {
		t.Fatal(err)
	}
}

// Saved views are org data (contract 0102 §9): a whole archive carries every org's, an org archive its own, and the
// owners (e-mails, no key to rk_users) and role defaults come back as they were.
func TestViewsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	s.views(t, "kopi-senja", "ceo@saga.co.id")
	s.views(t, "toko-lain", "pemilik@toko-lain.test")

	check := func(dst *pg.Pool, org, owner string) {
		t.Helper()
		vs, err := store.ListViews(pg.WithOrg(ctx, org), dst, org, "sales_invoice", owner)
		if err != nil || len(vs) != 2 {
			t.Fatalf("%s: restored views %+v, %v", org, vs, err)
		}
		mine := vs[1]
		if mine.Name != "Punyaku" {
			mine = vs[0]
		}
		if mine.Owner != owner || mine.ViewType != "report" || mine.Filter != "grand_total > 0" || len(mine.Columns) != 2 || mine.Sort != "-grand_total" ||
			mine.PageSize != 50 || string(mine.FilterRows) != `[{"op":"in","field":"outlet","value":["OUT-01"]}]` && string(mine.FilterRows) != `[{"field":"outlet","op":"in","value":["OUT-01"]}]` {
			t.Errorf("%s: restored personal view %+v (rows %s)", org, mine, mine.FilterRows)
		}
		d, err := store.ViewDefaults(pg.WithOrg(ctx, org), dst, org, "sales_invoice")
		if err != nil || d["outlet_staff"] != "vw_"+org+"_team" {
			t.Errorf("%s: restored defaults %v, %v", org, d, err)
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
	for _, tbl := range []string{"rk_views", "rk_view_defaults"} {
		if n := count(t, one, "select count(*) from "+tbl+" where org_id <> 'kopi-senja'"); n != 0 {
			t.Errorf("org archive restored %d rows of another org into %s", n, tbl)
		}
	}
	// a restored kernel writes views again
	if err := store.InsertView(pg.WithOrg(ctx, "kopi-senja"), one, "kopi-senja", store.View{ID: store.NewViewID(), Model: "sales_invoice",
		Owner: "ceo@saga.co.id", Name: "Baru", ViewType: "list"}, fixedNow()); err != nil {
		t.Fatal(err)
	}
}
