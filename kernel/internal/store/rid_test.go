package store

import (
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// The record uid of contract 0101 §1a comes to an existing table online: the column nullable with the default for new
// rows (no rewrite), the old rows filled in batches outside the migration, then not null.
func TestRIDOnlineBackfill(t *testing.T) {
	e := newMigrateEnv(t)
	e.mustMigrate(MigrateOpts{Source: "test"})
	ctx := pg.WithOrg(e.ctx, "")
	// a table from before the uid, with rows
	if _, err := e.db.Exec(ctx, `alter table r_lead drop column _rid`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `insert into r_lead (org_id, name) select 'o', 'L-' || g from generate_series(1, 12000) g`); err != nil {
		t.Fatal(err)
	}
	res := e.mustMigrate(MigrateOpts{Source: "test"})
	var step *Step
	for i := range res.Steps {
		if strings.Contains(res.Steps[i].SQL, `"r_lead" add column "_rid"`) {
			step = &res.Steps[i]
		}
	}
	if step == nil || step.Risk != RiskMedium || strings.Contains(step.SQL, "not null") || !strings.Contains(step.SQL, "set default gen_random_uuid()") {
		t.Fatalf("uid step = %+v", step)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "r_lead gets a record uid") {
		t.Fatalf("notes = %v", res.Notes)
	}
	if e.column("r_lead", "_rid") == "" || e.count("select count(*) from r_lead where _rid is null") != 12000 {
		t.Fatal("the old rows must still be empty (no rewrite)")
	}
	// new rows get a uid at once, while the backfill has not run
	if _, err := e.db.Exec(ctx, `insert into r_lead (org_id, name) values ('o', 'NEW-1')`); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from r_lead where name = 'NEW-1' and _rid is not null"); n != 1 {
		t.Fatal("a new row has no uid")
	}
	// a backfill past its deadline does nothing and says it is not done (resumable)
	if done, n, err := BackfillRIDs(ctx, e.db, time.Now().Add(-time.Second)); err != nil || done || n != 0 {
		t.Fatalf("expired backfill = %v %d %v", done, n, err)
	}
	done, n, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute))
	if err != nil || !done || n != 12000 {
		t.Fatalf("backfill = %v %d %v", done, n, err)
	}
	if e.count("select count(*) from r_lead where _rid is null") != 0 || e.count("select count(distinct _rid) from r_lead") != 12001 {
		t.Fatal("uids missing or repeated")
	}
	if nn := e.count(`select count(*) from information_schema.columns where table_name = 'r_lead' and column_name = '_rid' and is_nullable = 'NO'`); nn != 1 {
		t.Fatal("the column is not made not null after the backfill")
	}
	if e.count(`select count(*) from pg_constraint where conname like '%_rid_nn'`) != 0 {
		t.Fatal("the helper check constraint is left behind")
	}
	// nothing left: the next run is a no-op
	if done, n, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)); err != nil || !done || n != 0 {
		t.Fatalf("second backfill = %v %d %v", done, n, err)
	}
	if _, err := e.db.Exec(ctx, `insert into r_lead (org_id, name) values ('o', 'NEW-2')`); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from r_lead where name = 'NEW-2' and _rid is not null"); n != 1 {
		t.Fatal("a new row has no uid after the backfill")
	}
}
