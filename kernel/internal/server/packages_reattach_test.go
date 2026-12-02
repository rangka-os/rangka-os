package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0004 §7 and Tests: uninstalling a package detaches it and keeps its tables and the company's overlays;
// reinstalling brings back the rows, the x_ values and the numbering counter.
func TestUninstallReinstallKeepsRecords(t *testing.T) {
	f := newAcceptServer(t, nil)
	e := f.e
	e.login()

	// 1. pipeline 1.0.0 is installed; LEAD-0001 has a value in the company field x_referrer (custom/lead.rk)
	lead := e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Bu Sri", "x_referrer": "Pak Budi"}).JSON
	if lead["name"] != "LEAD-0001" || lead["x_referrer"] != "Pak Budi" {
		t.Fatalf("lead: %v", lead)
	}
	rows := countRows(e, "select 1 from r_lead")
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"uninstall": []string{"pipeline"}}).JSON
	if cs["status"] != "previewed" {
		t.Fatalf("uninstall plan: %v %v", cs["status"], get(cs, "preview", "packages", "conflicts"))
	}
	if dormant := items(get(cs, "preview", "packages", "dormant")); !hasLine(dormant, "custom/lead.rk model detached_model") {
		t.Errorf("dormant: %v", dormant)
	}
	approveApply(e, cs["id"].(string))

	// 2. the table and the overlay stay; the model leaves REST; validation names the dormant overlay
	if !tableExists(t, e, "r_lead") || countRows(e, "select 1 from r_lead") != rows {
		t.Fatal("r_lead or its rows are gone")
	}
	if r := e.do("GET", "/api/v1/r/lead", nil); r.Status != 404 {
		t.Fatalf("GET /r/lead after uninstall: %d %s", r.Status, r.Body)
	}
	if _, err := os.Stat(filepath.Join(e.site, "custom", "lead.rk")); err != nil {
		t.Fatalf("custom/lead.rk: %v", err)
	}
	units, _, err := pkg.SitePackages(e.site, f.cache.Dir, schema.Embedded(), pkg.UnitsOpts{})
	if err != nil {
		t.Fatal(err)
	}
	_, rep := meta.ValidateOpts(meta.Options{AppsDir: e.apps, SiteDir: e.site, Packages: units}, nil, schema.Embedded())
	found := false
	for _, it := range rep.All() {
		if strings.HasSuffix(it.File, "/custom/lead.rk") && it.Code == "detached_model" && it.Level == "warn" {
			found = true
		}
	}
	if rep.Errors() > 0 || !found {
		t.Fatalf("validation after uninstall: %+v", rep.All())
	}

	// 3. a destructive migrate soft-deletes nothing of the detached tables
	ctx := pg.WithOrg(context.Background(), "")
	res, err := store.MigrateWith(ctx, e.s.DB, e.s.Engine.Reg(), store.MigrateOpts{AllowDestructive: true, Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Statements {
		if strings.Contains(s, "_del_") {
			t.Errorf("migrate --allow-destructive soft-deletes: %s", s)
		}
	}
	if n := countRows(e, "select 1 from pg_tables where schemaname = current_schema() and tablename like '\\_del\\_%'"); n != 0 {
		t.Errorf("%d _del_ tables", n)
	}

	// 4. reinstall: the record comes back with its x_ value, and numbering continues
	cs = e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"install": []string{"pipeline"}}).JSON
	if cs["status"] != "previewed" || get(cs, "preview", "packages", "units", 0, "change") != "reattach" {
		t.Fatalf("reinstall plan: %v %v", cs["status"], get(cs, "preview", "packages", "units"))
	}
	approveApply(e, cs["id"].(string))
	got := e.must(200, "GET", "/api/v1/r/lead/LEAD-0001", nil).JSON
	if got["lead_name"] != "Bu Sri" || got["x_referrer"] != "Pak Budi" {
		t.Fatalf("LEAD-0001 after reinstall: %v", got)
	}
	if next := e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Pak Joko"}).JSON; next["name"] != "LEAD-0002" {
		t.Fatalf("next lead: %v", next["name"])
	}
}

func tableExists(t *testing.T, e *env, table string) bool {
	t.Helper()
	return countRows(e, "select 1 from pg_tables where schemaname = current_schema() and tablename = $1", table) == 1
}
