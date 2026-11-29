package store

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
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

// ridEnv is r_lead from before the record uid, with n rows and the online step applied, on a pool big enough for the
// concurrent writers.
func ridEnv(t *testing.T, n int) (*migrateEnv, context.Context) {
	t.Helper()
	e := newMigrateEnv(t)
	big, err := pg.NewPool(e.ctx, e.db.Config().ConnString(), 16)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(big.Close)
	e.db = big
	e.mustMigrate(MigrateOpts{Source: "test"})
	ctx := pg.WithOrg(e.ctx, "")
	if _, err := e.db.Exec(ctx, `alter table r_lead drop column _rid`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, fmt.Sprintf(`insert into r_lead (org_id, name) select 'o', 'L-' || g from generate_series(1, %d) g`, n)); err != nil {
		t.Fatal(err)
	}
	e.mustMigrate(MigrateOpts{Source: "test"})
	return e, ctx
}

// filledState asserts the end state of a finished backfill: every row filled once, the column not null, no helper check.
func (e *migrateEnv) filledState(rows int64) {
	e.t.Helper()
	if n := e.count("select count(*) from r_lead where _rid is null"); n != 0 {
		e.t.Fatalf("%d rows without uid", n)
	}
	if n := e.count("select count(distinct _rid) from r_lead"); n != rows {
		e.t.Fatalf("%d distinct uids, want %d", n, rows)
	}
	if n := e.count(`select count(*) from information_schema.columns where table_name = 'r_lead' and column_name = '_rid' and is_nullable = 'NO'`); n != 1 {
		e.t.Fatal("the column is not not null")
	}
	if n := e.count(`select count(*) from pg_constraint where conname like '%_rid_nn'`); n != 0 {
		e.t.Fatal("the helper check is left")
	}
}

// R1: random single-row writes (raw ones that leave the uid empty, and engine-shaped ones that fill it) during two
// backfillers at once: no write fails, no uid a writer saw changes, and the table ends filled and not null.
func TestRIDBackfillUnderWrites(t *testing.T) {
	const rows = 40000
	e, ctx := ridEnv(t, rows)
	stop := make(chan struct{})
	var mu sync.Mutex
	seen := map[string]string{}
	var errs atomic.Int64
	var firstErr atomic.Value
	var writes atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(w)))
			fail := func(err error) { errs.Add(1); firstErr.CompareAndSwap(nil, err.Error()) }
			for {
				select {
				case <-stop:
					return
				default:
				}
				name := fmt.Sprintf("L-%d", r.Intn(rows)+1)
				if w%2 == 0 { // a raw write: the uid stays as it is
					if _, err := e.db.Exec(ctx, `update r_lead set x = jsonb_build_object('n', random()) where org_id = 'o' and name = $1`, name); err != nil {
						fail(err)
					}
					writes.Add(1)
					continue
				}
				tx, err := e.db.Begin(ctx)
				if err != nil {
					fail(err)
					continue
				}
				if _, err := tx.Exec(ctx, `update r_lead set x = jsonb_build_object('n', random()), _rid = coalesce(_rid, gen_random_uuid()) where org_id = 'o' and name = $1`, name); err != nil {
					tx.Rollback(ctx)
					fail(err)
					continue
				}
				rid, err := FillRID(ctx, tx, "o", "lead", name)
				if err != nil {
					tx.Rollback(ctx)
					fail(err)
					continue
				}
				if err := tx.Commit(ctx); err != nil {
					fail(err)
					continue
				}
				writes.Add(1)
				mu.Lock()
				if old, ok := seen[name]; ok && old != rid {
					t.Errorf("%s: a writer saw %s, then %s", name, old, rid)
				}
				seen[name] = rid
				mu.Unlock()
			}
		}(w)
	}
	time.Sleep(30 * time.Millisecond)
	var bw sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		bw.Add(1)
		go func(i int) {
			defer bw.Done()
			for try := 0; try < 50; try++ { // the minute loop, faster
				done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute))
				if err != nil {
					results[i] = err
					return
				}
				if done {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			results[i] = fmt.Errorf("not done after 50 runs")
		}(i)
	}
	bw.Wait()
	time.Sleep(100 * time.Millisecond) // writes go on against the not-null column
	close(stop)
	wg.Wait()
	if results[0] != nil || results[1] != nil {
		t.Fatalf("backfillers: %v | %v", results[0], results[1])
	}
	if errs.Load() != 0 {
		t.Fatalf("%d of %d writes failed, first: %v", errs.Load(), writes.Load(), firstErr.Load())
	}
	e.filledState(rows)
	for name, rid := range seen {
		r, err := e.db.Query(ctx, `select _rid::text from r_lead where name = $1`, name)
		if err != nil || len(r.Rows) != 1 || r.Rows[0][0].(string) != rid {
			t.Fatalf("%s: the uid a writer saw changed", name)
		}
	}
}

// R1: a row held by a writer across a batch keeps the table from counting as filled: the run never adds the check
// while a row is empty, and a write to an empty row always succeeds.
func TestRIDBackfillHeldRow(t *testing.T) {
	e, ctx := ridEnv(t, 20000)
	w, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(ctx, `update r_lead set x = '{"w":1}' where ctid = (select ctid from r_lead where _rid is null limit 1 offset 10)`); err != nil {
		t.Fatal(err)
	}
	// the run fills the rest, then waits on the held row until its deadline
	done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(1500*time.Millisecond))
	if err != nil || done {
		t.Fatalf("run with a held row = %v %v", done, err)
	}
	if n := e.count(`select count(*) from pg_constraint where conname like '%_rid_nn'`); n != 0 {
		t.Fatal("a check was added while a row was empty")
	}
	if err := w.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `update r_lead set x = '{"b":1}' where name = (select name from r_lead where _rid is null limit 1)`); err != nil {
		t.Fatalf("a write to an empty row failed: %v", err)
	}
	if done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("rerun = %v %v", done, err)
	}
	e.filledState(20000)
}

// R3: the constraint steps never queue the table behind an open reader: they give up after the lock timeout, leave no
// check, and finish on a later run.
func TestRIDBackfillLockTimeout(t *testing.T) {
	e, ctx := ridEnv(t, 20000)
	hold, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Query(ctx, `select count(*) from r_lead`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	done, n, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute))
	took := time.Since(start)
	if err != nil || done || n != 20000 || took > 8*time.Second {
		t.Fatalf("run behind a reader = %v %d %v after %v", done, n, err, took)
	}
	if c := e.count(`select count(*) from pg_constraint where conname like '%_rid_nn'`); c != 0 {
		t.Fatal("a check is left after the lock timeout")
	}
	// the reader still reads, and a write goes through
	if _, err := hold.Query(ctx, `select count(*) from r_lead where name = 'L-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `update r_lead set x = '{"c":1}' where name = 'L-2'`); err != nil {
		t.Fatal(err)
	}
	hold.Rollback(ctx)
	if done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("after the reader = %v %v", done, err)
	}
	e.filledState(20000)
}

// R5: both shapes of the history list seek the (org_id, rid, id desc) index.
func TestListVersionsUsesIndex(t *testing.T) {
	e := newMigrateEnv(t)
	e.mustMigrate(MigrateOpts{Source: "test"})
	ctx := pg.WithOrg(e.ctx, "")
	rid := "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f"
	if _, err := e.db.Exec(ctx, `insert into rk_record_versions (org_id, model, rid, name, op, changes)
		select 'o', 'produk', case when g % 10 = 0 then $1::uuid else gen_random_uuid() end, 'P', 'updated', '{}' from generate_series(1, 60000) g`, rid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, "analyze rk_record_versions"); err != nil {
		t.Fatal(err)
	}
	tx, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const cols = `select id, changes::text from rk_record_versions where org_id = $1 and rid = $2::uuid and model = $3`
	for _, q := range []string{
		"set local plan_cache_mode = force_generic_plan",
		"prepare first(text, text, text, int) as " + cols + " order by id desc limit $4",
		"prepare later(text, text, text, bigint, int) as " + cols + " and id < $4 order by id desc limit $5",
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []string{"execute first('o', '" + rid + "', 'produk', 50)", "execute later('o', '" + rid + "', 'produk', 30000, 50)"} {
		r, err := tx.Query(ctx, "explain "+x)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for _, row := range r.Rows {
			plan = append(plan, fmt.Sprint(row[0]))
		}
		p := strings.Join(plan, "\n")
		if !strings.Contains(p, "rk_record_versions_rid_idx") || strings.Contains(p, "Sort") {
			t.Fatalf("%s does not seek the index:\n%s", x, p)
		}
		if strings.HasPrefix(x, "execute later") && !strings.Contains(p, "Index Cond: ((org_id = $1) AND (rid = ($2)::uuid) AND (id < $4))") {
			t.Fatalf("the cursor is not in the index condition:\n%s", p)
		}
	}
}
