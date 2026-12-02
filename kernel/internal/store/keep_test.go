package store

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestKeepTablesLockedNotInstalled: a locked package unit that config.rk no longer selects (not detached, not
// installed) keeps its tables too, so a migrate never soft-deletes them (contract 0004 §7).
func TestKeepTablesLockedNotInstalled(t *testing.T) {
	reg := pkgRegistry(t, pipelineV1, false, nil, map[string]string{"config.rk": pkgConfig + "modules: {}\n"})
	if reg.IsInstalled("pipeline") {
		t.Fatal("pipeline is installed; the fixture must leave it out of config.modules")
	}
	want := map[string]bool{"r_lead": true, "r_deal": true, "r_activity": true}
	if got := KeepTables(reg); !reflect.DeepEqual(got, want) {
		t.Fatalf("KeepTables = %v, want %v", got, want)
	}
	// an installed package unit keeps nothing
	if got := KeepTables(pkgRegistry(t, pipelineV1, false, nil, nil)); len(got) != 0 {
		t.Fatalf("installed: KeepTables = %v", got)
	}
}

// TestDropsKeptDropColumn: a rollback reverse that drops a column of a kept table is refused like a table drop.
func TestDropsKeptDropColumn(t *testing.T) {
	keep := map[string]bool{"r_lead": true}
	for sql, want := range map[string]string{
		`alter table "r_lead" drop column "title"`:                                 "r_lead",
		`alter table r_lead drop column if exists title`:                           "r_lead",
		`alter table if exists "r_lead" drop column "title"`:                       "r_lead",
		"create index x on r_other (a);\nalter table \"r_lead\" drop column \"x\"": "r_lead",
		`alter table "_del_20261001_r_lead" drop column "title"`:                   "_del_20261001_r_lead",
		`alter table "r_other" drop column "title"`:                                "",
		`alter table "r_lead" add column "title" text`:                             "",
		`drop table "r_lead"`:                                                      "r_lead",
	} {
		if got := dropsKept(sql, keep); got != want {
			t.Errorf("dropsKept(%q) = %q, want %q", sql, got, want)
		}
	}
}

// TestMigrateWithKeepsLockedNotInstalled: migrate --allow-destructive on a site whose config.rk dropped a locked
// package unit renames none of its tables.
func TestMigrateWithKeepsLockedNotInstalled(t *testing.T) {
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{Now: func() time.Time { return day0 }}); err != nil {
		t.Fatal(err)
	}
	dropped := pkgRegistry(t, pipelineV1, false, nil, map[string]string{"config.rk": pkgConfig + "modules: {}\n"})
	res, err := MigrateWith(ctx, db, dropped, MigrateOpts{AllowDestructive: true, Now: func() time.Time { return day0.AddDate(0, 0, 40) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Statements {
		if strings.Contains(s, "r_lead") || strings.Contains(s, "r_deal") || strings.Contains(s, "r_activity") {
			t.Errorf("statement touches a locked unit's table: %s", s)
		}
	}
	for _, tb := range []string{"r_lead", "r_deal", "r_activity"} {
		if !tableExists(t, ctx, db, tb) {
			t.Errorf("%s is gone", tb)
		}
	}
}
