package store

import (
	"context"
	"errors"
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
	if nn := e.count(`select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'r_lead' and column_name = '_rid' and is_nullable = 'NO'`); nn != 1 {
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
	if n := e.count(`select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'r_lead' and column_name = '_rid' and is_nullable = 'NO'`); n != 1 {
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
			for end := time.Now().Add(time.Minute); time.Now().Before(end); { // the minute loop, faster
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
			results[i] = fmt.Errorf("not done after a minute")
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
	done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)) // gives up on the held row after its grace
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

// R5: on a freshly created table autovacuum has not analyzed, both shapes of the history list, sent as the kernel sends
// them (unnamed statements with bound values), seek the (org_id, rid, id desc) index without a sort, and the first
// page takes milliseconds.
func TestListVersionsUsesIndex(t *testing.T) {
	e := newMigrateEnv(t)
	e.mustMigrate(MigrateOpts{Source: "test"})
	ctx := pg.WithOrg(e.ctx, "")
	if _, err := e.db.Exec(ctx, "alter table rk_record_versions set (autovacuum_enabled = false)"); err != nil {
		t.Fatal(err)
	}
	rid := "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f"
	// 60,000 versions of one record among other records' versions, as a busy record would have
	if _, err := e.db.Exec(ctx, `insert into rk_record_versions (org_id, model, rid, name, op, changes)
		select 'o', 'produk', case when g % 4 = 0 then gen_random_uuid() else $1::uuid end, 'P', 'updated', '{"fields":{"cost":{"old":1,"new":2}}}'
		from generate_series(1, 80000) g`, rid); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from pg_stat_user_tables where relname = 'rk_record_versions' and (last_analyze is not null or last_autoanalyze is not null)"); n != 0 {
		t.Fatal("the table was analyzed: the test needs it fresh")
	}
	const cols = `select id, changes::text from rk_record_versions where org_id = $1 and rid = $2::uuid`
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{cols + " order by id desc limit $3", []any{"o", rid, 50}},
		{cols + " and id < $3 order by id desc limit $4", []any{"o", rid, 30000, 50}},
	} {
		r, err := e.db.Query(ctx, "explain "+q.sql, q.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for _, row := range r.Rows {
			plan = append(plan, fmt.Sprint(row[0]))
		}
		p := strings.Join(plan, "\n")
		if !strings.Contains(p, "rk_record_versions_rid_idx") || strings.Contains(p, "Sort") {
			t.Fatalf("%s does not seek the uid index on an unanalyzed table:\n%s", q.sql, p)
		}
	}
	start := time.Now()
	vs, err := ListVersions(ctx, e.db, "o", "produk", rid, 0, 50)
	if took := time.Since(start); err != nil || len(vs) != 50 || took > 100*time.Millisecond {
		t.Fatalf("first page: %d versions, %v, %v", len(vs), took, err)
	}
	if vs[0].ID <= vs[1].ID {
		t.Fatal("not newest first")
	}
	later, err := ListVersions(ctx, e.db, "o", "produk", rid, vs[49].ID, 50)
	if err != nil || len(later) != 50 || later[0].ID >= vs[49].ID {
		t.Fatalf("later page: %d %v", len(later), err)
	}
}

// ridEnv2 is ridEnv with r_deal (100 rows) emptied too, so a run has two tables, r_deal first.
func ridEnv2(t *testing.T, n, pool int) (*migrateEnv, context.Context) {
	t.Helper()
	e := newMigrateEnv(t)
	big, err := pg.NewPool(e.ctx, e.db.Config().ConnString(), pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(big.Close)
	e.db = big
	e.mustMigrate(MigrateOpts{Source: "test"})
	ctx := pg.WithOrg(e.ctx, "")
	for _, q := range []string{`alter table r_deal drop column _rid`, `alter table r_lead drop column _rid`,
		fmt.Sprintf(`insert into r_lead (org_id, name) select 'o', 'L-' || g from generate_series(1, %d) g`, n),
		`insert into r_deal (org_id, name) select 'o', 'D-' || g from generate_series(1, 100) g`} {
		if _, err := e.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	e.mustMigrate(MigrateOpts{Source: "test"})
	return e, ctx
}

// S3: rows of one table that stay held cost that table a short grace, then the run fills the next table; the held
// table finishes on a later run.
func TestRIDBackfillHeldTableMovesOn(t *testing.T) {
	e, ctx := ridEnv2(t, 20000, 8)
	w, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback(ctx)
	if _, err := w.Exec(ctx, `update r_deal set modified_at = now() where ctid = (select ctid from r_deal where _rid is null limit 1 offset 5)`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	d, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute))
	if took := time.Since(start); err != nil || d || took > 10*time.Second {
		t.Fatalf("run with a held r_deal row = %v %v after %v", d, err, took)
	}
	if n := e.count("select count(*) from r_lead where _rid is null"); n != 0 {
		t.Fatalf("r_lead left with %d empty rows behind the held r_deal row", n)
	}
	if n := e.count(`select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'r_lead' and column_name = '_rid' and is_nullable = 'NO'`); n != 1 {
		t.Fatal("r_lead not made not null")
	}
	w.Rollback(ctx)
	if d, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)); err != nil || !d {
		t.Fatalf("after release = %v %v", d, err)
	}
}

// S2: a run keeps no snapshot between its statements, so vacuum reclaims dead rows while it goes on.
func TestRIDBackfillLetsVacuumReclaim(t *testing.T) {
	e, ctx := ridEnv2(t, 400000, 8)
	for _, q := range []string{`create table zz_vac (id int primary key, v int)`, `insert into zz_vac select g, 0 from generate_series(1, 10000) g`, `vacuum zz_vac`} {
		if _, err := e.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute))
	}()
	time.Sleep(200 * time.Millisecond)
	if _, err := e.db.Exec(ctx, `update zz_vac set v = v + 1`); err != nil {
		t.Fatal(err)
	}
	reclaimed := false
	for i := 0; i < 8 && !reclaimed; i++ {
		select {
		case <-done:
			t.Fatal("the run ended before vacuum could be checked; make the table bigger")
		default:
		}
		if _, err := e.db.Exec(ctx, `vacuum zz_vac`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		reclaimed = e.count(`select n_dead_tup from pg_stat_user_tables where relname = 'zz_vac'`) == 0
	}
	running := true
	select {
	case <-done:
		running = false
	default:
	}
	<-done
	if !reclaimed || !running {
		t.Fatalf("vacuum reclaimed %v while the run was going on (%v)", reclaimed, running)
	}
}

// S1: a pool of 2 with one connection held (a request-only tick's lock): with nothing to fill the run returns at once;
// with work it runs on the one free connection and finishes.
func TestRIDBackfillPoolOfTwo(t *testing.T) {
	e, ctx := ridEnv2(t, 3000, 2)
	tick, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tick.Rollback(ctx)
	if _, err := tick.Query(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if d, n, err := BackfillRIDs(c, e.db, time.Now().Add(15*time.Second)); err != nil || !d || n != 3100 {
		t.Fatalf("run with one free connection = %v %d %v", d, n, err)
	}
	start := time.Now()
	if d, n, err := BackfillRIDs(c, e.db, time.Now().Add(15*time.Second)); err != nil || !d || n != 0 || time.Since(start) > time.Second {
		t.Fatalf("nothing to fill = %v %d %v after %v", d, n, err, time.Since(start))
	}
	// the tick's own transaction still works, and the lock is not left on a pooled connection
	if _, err := tick.Query(ctx, "select count(*) from r_lead"); err != nil {
		t.Fatal(err)
	}
	tick.Rollback(ctx)
	if n := e.count("select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())"); n != 0 {
		t.Fatalf("%d advisory locks left", n)
	}
}

// S6: a validated check an earlier run left behind (its last step and cleanup timed out) is replaced, and the column
// made not null.
func TestRIDBackfillLeftoverCheck(t *testing.T) {
	e, ctx := ridEnv(t, 1000)
	if _, err := e.db.Exec(ctx, `update r_lead set _rid = gen_random_uuid() where _rid is null`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`alter table r_lead add constraint r_lead_rid_nn check (_rid is not null) not valid`, `alter table r_lead validate constraint r_lead_rid_nn`} {
		if _, err := e.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if d, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)); err != nil || !d {
		t.Fatalf("run = %v %v", d, err)
	}
	e.filledState(1000)
}

// Transaction pooling (contract 0040 §5): two runners whose statements go through a pool that hands a connection back
// after every transaction, as a transaction pooler does. No lock outlives a transaction, so both make progress, none
// skips forever, and the table ends filled and not null.
func TestRIDBackfillTransactionPooling(t *testing.T) {
	const rows = 100000
	e, ctx := ridEnv(t, rows)
	shared, err := pg.NewPool(ctx, e.db.Config().ConnString(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()
	filled := make([]int64, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range filled {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for end := time.Now().Add(time.Minute); time.Now().Before(end); {
				todo, err := ridTodo(ctx, shared)
				if err != nil {
					errs[i] = err
					return
				}
				if len(todo) == 0 {
					return
				}
				d, n, err := backfillWith(ctx, shared, todo, time.Now().Add(5*time.Second))
				filled[i] += n
				if err != nil {
					errs[i] = err
					return
				}
				if d {
					return
				}
			}
			errs[i] = fmt.Errorf("runner %d not done after a minute", i)
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("runners: %v | %v", errs[0], errs[1])
	}
	if filled[0] == 0 || filled[1] == 0 || filled[0]+filled[1] != rows {
		t.Fatalf("filled %d + %d of %d: both must make progress", filled[0], filled[1], rows)
	}
	e.filledState(rows)
	if n := e.count("select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())"); n != 0 {
		t.Fatalf("%d advisory locks left", n)
	}
}

// T1: behind a transaction pooler a server connection can carry another org's session value of rangka.org. Every
// backfill transaction clears it for itself first, so row security never hides another org's empty rows from the
// fill or from the check before the constraint (run as a non-superuser owner, so the forced row security applies).
func TestRIDBackfillStaleOrgSession(t *testing.T) {
	e, ctx := ridEnv(t, 200)
	for _, q := range []string{
		`insert into r_lead (org_id, name, _rid) select 'o2', 'M-' || g, null from generate_series(1, 50) g`, // from before the uid
		`do $$ begin if not exists (select 1 from pg_roles where rolname = 'rk_rid_probe') then create role rk_rid_probe nosuperuser nobypassrls; end if; end $$`,
		`grant usage on schema public to rk_rid_probe`,
		`alter table r_lead owner to rk_rid_probe`,
		// in schema and database mode (contract 0160) its partitions are the owner's too
		`do $$ declare p regclass; begin for p in select inhrelid::regclass from pg_inherits where inhparent = 'r_lead'::regclass loop
			execute 'alter table ' || p || ' owner to rk_rid_probe'; execute 'grant usage on schema ' || (select relnamespace::regnamespace from pg_class where oid = p) || ' to rk_rid_probe'; end loop; end $$`,
	} {
		if _, err := e.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	c, err := e.db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	// the pooled server connection as another client left it: a non-superuser role and org o's session value
	if _, err := c.Exec(ctx, `set role rk_rid_probe`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `select set_config('rangka.org', 'o', false)`); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Query(ctx, `select count(*) from r_lead where _rid is null`); err != nil || r.Rows[0][0].(int64) != 200 {
		t.Fatalf("the stale session must hide o2's rows: %v %v", r, err)
	}
	done, n, err := backfillWith(ctx, c, []string{"r_lead"}, time.Now().Add(time.Minute))
	if err != nil || !done || n != 250 {
		t.Fatalf("run on a stale-org connection = %v %d %v", done, n, err)
	}
	if _, err := c.Exec(ctx, `reset role`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `select set_config('rangka.org', '', false)`); err != nil {
		t.Fatal(err)
	}
	e.filledState(250)
	if _, err := e.db.Exec(ctx, `alter table r_lead owner to current_user`); err != nil {
		t.Fatal(err)
	}
}

// T2: two runners' constraint steps interleaved the worst way (B's add between A's validate and A's final, then B's
// validate): B keeps A's validated check, A's set not null never scans without it, and B's later steps wait or find
// the work done instead of failing.
func TestRIDBackfillInterleavedSteps(t *testing.T) {
	e, ctx := ridEnv(t, 1000)
	if done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(-time.Second)); err != nil || done {
		t.Fatalf("expired run = %v %v", done, err)
	}
	if _, err := e.db.Exec(ctx, `update r_lead set _rid = gen_random_uuid() where _rid is null`); err != nil {
		t.Fatal(err)
	}
	a, err := e.db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := e.db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	validated := func() (bool, bool) {
		_, exists, v, err := ridCheck(ctx, e.db, "r_lead")
		if err != nil {
			t.Fatal(err)
		}
		return exists, v
	}
	if err := ridAddStep(ctx, a, "r_lead"); err != nil {
		t.Fatalf("A add: %v", err)
	}
	if err := ridValidateStep(ctx, a, "r_lead"); err != nil {
		t.Fatalf("A validate: %v", err)
	}
	if err := ridAddStep(ctx, b, "r_lead"); err != nil {
		t.Fatalf("B add: %v", err)
	}
	if exists, v := validated(); !exists || !v {
		t.Fatal("B's add swapped A's validated check")
	}
	if err := ridFinalStep(ctx, a, "r_lead"); err != nil {
		t.Fatalf("A final: %v", err)
	}
	err = ridValidateStep(ctx, b, "r_lead")
	if pgCode(err) != "42704" || lockWait(err) != nil {
		t.Fatalf("B validate after A finished = %v (must read as try later)", err)
	}
	if done, later := ridStepDone(ridFinalStep(ctx, b, "r_lead")); !done || later != nil {
		t.Fatalf("B final after A finished = %v %v", done, later)
	}
	if done, later := ridStepDone(ridAddStep(ctx, b, "r_lead")); !done || later != nil {
		t.Fatalf("B add after A finished = %v %v", done, later)
	}
	// a final step with a check that is not validated waits for a later run
	if _, err := e.db.Exec(ctx, `alter table r_lead alter column _rid drop not null`); err != nil {
		t.Fatal(err)
	}
	if err := ridAddStep(ctx, a, "r_lead"); err != nil {
		t.Fatal(err)
	}
	if err := ridFinalStep(ctx, a, "r_lead"); !errors.Is(err, errRIDLater) {
		t.Fatalf("final with an unvalidated check = %v", err)
	}
	if done, _, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("whole run = %v %v", done, err)
	}
	e.filledState(1000)
}

// Contract 0103 §7: comments written before their record had a uid get it in the same run that fills the record table,
// through a pool that hands its connection back after every transaction (a transaction pooler), with two runners at
// once; comments of a record that does not exist (or another model's) are left alone, and a run with nothing left is
// the probes only.
func TestCommentRIDBackfill(t *testing.T) {
	const rows, comments = 3000, 2500
	e, ctx := ridEnv(t, rows)
	if _, err := e.db.Exec(ctx, fmt.Sprintf(`insert into rk_comments (id, org_id, model, record, author)
		select 'cmt_' || g, 'o', 'lead', 'L-' || (g %% %d + 1), 'a@b.id' from generate_series(1, %d) g`, rows, comments)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(ctx, `insert into rk_comments (id, org_id, model, record, author) values
		('cmt_orphan', 'o', 'lead', 'L-0', 'a@b.id'), ('cmt_gone', 'o', 'nomodel', 'X-1', 'a@b.id')`); err != nil {
		t.Fatal(err)
	}
	shared, err := pg.NewPool(ctx, e.db.Config().ConnString(), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for end := time.Now().Add(time.Minute); time.Now().Before(end); {
				todo, err := ridTodo(ctx, shared)
				if err != nil {
					errs[i] = err
					return
				}
				if len(todo) > 0 {
					if _, _, err := backfillWith(ctx, shared, todo, time.Now().Add(5*time.Second)); err != nil {
						errs[i] = err
						return
					}
					continue
				}
				_, errs[i] = backfillCommentRIDs(ctx, shared, time.Now().Add(5*time.Second))
				return
			}
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("runners: %v | %v", errs[0], errs[1])
	}
	// a runner that found the other holding the comment lock left the rest for a later run: finish like serve would
	if _, err := backfillCommentRIDs(ctx, shared, time.Now().Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	e.filledState(rows)
	if n := e.count(`select count(*) from rk_comments c join r_lead r on r.org_id = c.org_id and r.name = c.record where c.rid = r._rid`); n != comments {
		t.Fatalf("%d of %d comments carry their record's uid", n, comments)
	}
	if n := e.count(`select count(*) from rk_comments where rid is null`); n != 2 {
		t.Fatalf("%d comments without uid, want the orphan and the gone model's", n)
	}
	// pg_locks is cluster-wide: count only this test database's (kernels of other packages purge the audit log hourly)
	if n := e.count("select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())"); n != 0 {
		t.Fatalf("%d advisory locks left", n)
	}
	// the orphans never hold done back
	if done, n, err := BackfillRIDs(ctx, e.db, time.Now().Add(time.Second)); err != nil || !done || n != 0 {
		t.Fatalf("run with only orphans left: %v %d %v", done, n, err)
	}
}
