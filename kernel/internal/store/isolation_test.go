package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// isoEnv is a migrateEnv whose first migration records mode (contract 0160).
func isoEnv(t *testing.T, mode string) *migrateEnv {
	e := newMigrateEnv(t)
	t.Setenv(IsolationEnv, mode)
	e.mustMigrate(MigrateOpts{})
	st, err := IsolationOf(e.ctx, e.db)
	if err != nil || st.Mode != mode || st.Origin != "first_boot" {
		t.Fatalf("isolation = %+v, %v; want %s first_boot", st, err, mode)
	}
	return e
}

func (e *migrateEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *migrateEnv) org(id string) {
	e.t.Helper()
	e.exec("insert into rk_orgs (id, name) values ($1, $1) on conflict do nothing", id)
}

func (e *migrateEnv) lead(org, name, phone string) error {
	_, err := e.db.Exec(e.ctx, "insert into r_lead (org_id, name, phone) values ($1, $2, $3)", org, name, phone)
	return err
}

func (e *migrateEnv) reconcile() {
	e.t.Helper()
	if err := ReconcileIsolation(e.ctx, e.db, load(e.t, e.apps)); err != nil {
		e.t.Fatal(err)
	}
}

// leads is every r_lead row as org/name/phone, sorted.
func (e *migrateEnv) leads(q pg.Querier, from string) string {
	e.t.Helper()
	r, err := q.Query(e.ctx, "select org_id || '/' || name || '/' || coalesce(phone, '') from "+from+" order by 1")
	if err != nil {
		e.t.Fatalf("%s: %v", from, err)
	}
	var out []string
	for _, row := range r.Rows {
		out = append(out, row[0].(string))
	}
	return strings.Join(out, " ")
}

func constraintOfErr(err error) string {
	var pe *pg.Error
	if errors.As(err, &pe) && pe.Code == "23505" {
		return pe.Constraint
	}
	return fmt.Sprintf("not a unique violation: %v", err)
}

// TestIsolationRecorded: the first migration records the requested mode; a different request afterwards is refused;
// a database a kernel without contract 0160 migrated is shared, with a note instead of a refusal.
func TestIsolationRecorded(t *testing.T) {
	e := newMigrateEnv(t)
	t.Setenv(IsolationEnv, "")
	res := e.mustMigrate(MigrateOpts{Isolation: IsolationShared})
	if len(res.Notes) != 0 {
		t.Fatalf("notes %v", res.Notes)
	}
	if st, _ := IsolationOf(e.ctx, e.db); st.Mode != IsolationShared || st.Origin != "first_boot" {
		t.Fatalf("isolation %+v", st)
	}
	if e.count("select count(*) from pg_class where relkind = 'p'") != 0 || e.count("select count(*) from pg_namespace where nspname like 'rk\\_%'") != 0 {
		t.Fatal("shared mode made partitions or schemas")
	}
	if _, err := e.migrate(MigrateOpts{Isolation: IsolationSchema}); !errors.Is(err, ErrIsolationChange) || !strings.Contains(err.Error(), "rangka isolation move --to schema") {
		t.Fatalf("change accepted: %v", err)
	}
	e.mustMigrate(MigrateOpts{}) // a reload without a request uses the record
	// a database migrated before contract 0160: no record, tables in place
	e.exec("delete from rk_isolation")
	for range 2 {
		res, err := e.migrate(MigrateOpts{Isolation: IsolationDatabase})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "db.isolation database is not applied") {
			t.Fatalf("notes %v", res.Notes)
		}
		if st, _ := IsolationOf(e.ctx, e.db); st.Mode != IsolationShared || st.Origin != "existing" {
			t.Fatalf("isolation %+v", st)
		}
	}
	if _, err := RequestedIsolation("bogus"); err == nil {
		t.Fatal("bogus mode accepted")
	}
	t.Setenv(IsolationEnv, "schema")
	if m, _ := RequestedIsolation("database"); m != IsolationSchema {
		t.Fatalf("the environment does not win: %s", m)
	}
}

// TestIsolationSchema: each provisioned organisation's rows live in its own schema; the rest wait in the holding
// partition; the partition bound, row-level security and constraint names hold; migrations reach the partitions.
func TestIsolationSchema(t *testing.T) {
	e := isoEnv(t, IsolationSchema)
	e.org("acme")
	for _, l := range [][3]string{{"acme", "L1", "0811"}, {"acme", "L2", "0812"}, {"beta", "L1", "0811"}, {"", "L0", ""}} {
		if err := e.lead(l[0], l[1], l[2]); err != nil {
			t.Fatal(err)
		}
	}
	all := e.leads(e.db, "r_lead")
	e.reconcile()
	if got := e.leads(e.db, "rk_org_acme.r_lead"); got != "acme/L1/0811 acme/L2/0812" {
		t.Fatalf("acme's partition: %s", got)
	}
	if got := e.leads(e.db, "rk_control.r_lead"); got != "/L0/ beta/L1/0811" {
		t.Fatalf("holding partition: %s", got)
	}
	if got := e.leads(e.db, "r_lead"); got != all {
		t.Fatalf("parent %s, want %s", got, all)
	}
	// every catalogue table has acme's partition, with row-level security and canonical index names
	if n := e.count(`select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'rk_org_acme'
		and c.relkind = 'r' and not (c.relrowsecurity and c.relforcerowsecurity)`); n != 0 {
		t.Fatalf("%d partitions without forced row-level security", n)
	}
	if n := e.count(`select count(*) from pg_class where relnamespace = 'public'::regnamespace and relkind = 'p' and relname like 'r\_%'`); n !=
		e.count(`select count(*) from pg_class where relnamespace = 'rk_org_acme'::regnamespace and relkind = 'r'`) || n < 5 {
		t.Fatalf("partitions do not match parents (%d parents)", n)
	}
	if err := e.lead("acme", "L1", "0899"); constraintOfErr(err) != "r_lead_pkey" {
		t.Fatalf("duplicate name: %s", constraintOfErr(err))
	}
	if err := e.lead("acme", "L3", "0811"); constraintOfErr(err) != "r_lead_phone_uniq" {
		t.Fatalf("duplicate phone: %s", constraintOfErr(err))
	}
	if err := e.lead("beta", "L1", "0"); constraintOfErr(err) != "r_lead_pkey" {
		t.Fatalf("duplicate in the holding partition: %s", constraintOfErr(err))
	}
	// a row of another organisation cannot be written into acme's partition
	if _, err := e.db.Exec(e.ctx, "insert into rk_org_acme.r_lead (org_id, name) values ('beta', 'X')"); !pg.IsCode(err, "23514") {
		t.Fatalf("partition bound: %v", err)
	}
	// row-level security binds the partition too (a role that is not the owner: a superuser skips it)
	ctx := pg.WithOrg(e.ctx, "beta")
	tx, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "create role rk_iso_reader; grant usage on schema rk_org_acme to rk_iso_reader; grant select on rk_org_acme.r_lead to rk_iso_reader; set local role rk_iso_reader"); err != nil {
		t.Fatal(err)
	}
	if got := e.leads(tx, "rk_org_acme.r_lead"); got != "" {
		t.Fatalf("beta reads acme's partition: %s", got)
	}
	tx.Rollback(ctx)
	// a new field reaches every partition; a removed one is soft-deleted in every partition
	e.edit("  - name: contact_person\n", "  - name: source_note\n    type: data\n    label: {id: Catatan}\n  - name: contact_person\n")
	e.mustMigrate(MigrateOpts{})
	if n := e.count(`select count(*) from information_schema.columns where table_name = 'r_deal' and column_name = 'source_note'`); n != 3 {
		t.Fatalf("source_note in %d tables, want parent, holding and acme's", n)
	}
	e.edit("  - name: source_note\n    type: data\n    label: {id: Catatan}\n", "")
	e.mustMigrate(MigrateOpts{AllowDestructive: true})
	if n := e.count(`select count(*) from information_schema.columns where table_name = 'r_deal' and column_name like '\_del\_%source_note'`); n != 3 {
		t.Fatalf("soft-deleted source_note in %d tables", n)
	}
	// a new organisation gets its partitions and its rows on the next reconcile; its storage goes with it
	e.org("beta")
	e.reconcile()
	if got := e.leads(e.db, "rk_org_beta.r_lead"); got != "beta/L1/0811" {
		t.Fatalf("beta's partition: %s", got)
	}
	if got := e.leads(e.db, "rk_control.r_lead"); got != "/L0/" {
		t.Fatalf("holding partition after beta: %s", got)
	}
	if err := DropOrgStorage(e.ctx, e.db, "beta"); !errors.Is(err, ErrOrgExists) {
		t.Fatalf("drop of a live org: %v", err)
	}
	e.exec("delete from r_lead where org_id = 'beta'")
	e.exec("delete from rk_orgs where id = 'beta'")
	if err := DropOrgStorage(e.ctx, e.db, "beta"); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from pg_namespace where nspname = 'rk_org_beta'"); n != 0 {
		t.Fatal("beta's schema is still there")
	}
	if got := e.leads(e.db, "r_lead"); got != "/L0/ acme/L1/0811 acme/L2/0812" {
		t.Fatalf("after the drop: %s", got)
	}
}

// TestIsolationTableSoftDelete: a soft-deleted table's partitions follow its name, and a table of that name made
// later gets partitions of its own.
func TestIsolationTableSoftDelete(t *testing.T) {
	e := isoEnv(t, IsolationSchema)
	e.org("acme")
	e.reconcile()
	if err := e.lead("acme", "L1", "0811"); err != nil {
		t.Fatal(err)
	}
	reg := load(t, e.apps)
	desired := Tables(reg)
	var kept []Table
	for _, tb := range desired {
		if tb.Name != "r_lead" {
			kept = append(kept, tb)
		}
	}
	if _, err := migrate(e.ctx, e.db, reg, kept, MigrateOpts{AllowDestructive: true, Now: func() time.Time { return day0 }}); err != nil {
		t.Fatal(err)
	}
	del := softDeleteName("r_lead", day0)
	if n := e.count(fmt.Sprintf("select count(*) from pg_class where relnamespace = 'rk_org_acme'::regnamespace and relname = '%s'", del)); n != 1 {
		t.Fatalf("acme's partition was not renamed to %s", del)
	}
	e.mustMigrate(MigrateOpts{})
	if got := e.leads(e.db, "rk_org_acme.r_lead"); got != "" {
		t.Fatalf("the new r_lead has rows: %s", got)
	}
	if got := e.leads(e.db, pg.QuoteIdent("rk_org_acme")+"."+pg.QuoteIdent(del)); got != "acme/L1/0811" {
		t.Fatalf("the soft-deleted partition: %s", got)
	}
}

// orgDB opens an organisation's database.
func (e *migrateEnv) orgDB(org string) *pg.Pool {
	e.t.Helper()
	name, err := DatabaseName(e.ctx, e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	odb, err := e.db.OpenSibling(e.ctx, OrgDatabase(name, org), 1)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(odb.Close)
	return odb
}

// TestIsolationDatabase: a provisioned organisation's rows live in its own database, reached through the control
// database; duplicates name their constraint; migrations and rollbacks reach the org database.
func TestIsolationDatabase(t *testing.T) {
	e := isoEnv(t, IsolationDatabase)
	t.Cleanup(func() {
		e.exec("delete from rk_orgs where id = 'acme'")
		DropOrgStorage(context.Background(), e.db, "acme")
	})
	e.org("acme")
	for _, l := range [][3]string{{"acme", "L1", "0811"}, {"beta", "L1", "0811"}} {
		if err := e.lead(l[0], l[1], l[2]); err != nil {
			t.Fatal(err)
		}
	}
	e.reconcile()
	odb := e.orgDB("acme")
	if got := e.leads(odb, "r_lead"); got != "acme/L1/0811" {
		t.Fatalf("acme's database: %s", got)
	}
	if got := e.leads(e.db, "rk_control.r_lead"); got != "beta/L1/0811" {
		t.Fatalf("holding partition: %s", got)
	}
	if err := e.lead("acme", "L2", "0812"); err != nil {
		t.Fatal(err)
	}
	if got := e.leads(e.db, "r_lead"); got != "acme/L1/0811 acme/L2/0812 beta/L1/0811" {
		t.Fatalf("parent: %s", got)
	}
	if got := e.leads(odb, "r_lead"); got != "acme/L1/0811 acme/L2/0812" {
		t.Fatalf("acme's database after a write: %s", got)
	}
	for _, c := range []struct {
		org, name, phone, want string
	}{{"acme", "L1", "0", "r_lead_pkey"}, {"acme", "L3", "0811", "r_lead_phone_uniq"}, {"beta", "L1", "0", "r_lead_pkey"}, {"beta", "L4", "0811", "r_lead_phone_uniq"}} {
		if got := constraintOfErr(e.lead(c.org, c.name, c.phone)); got != c.want {
			t.Fatalf("%s/%s: %s, want %s", c.org, c.name, got, c.want)
		}
	}
	// a transaction spans both databases: a rollback leaves neither changed
	tx, err := e.db.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(e.ctx, "update r_lead set phone = '0999' where org_id = 'acme' and name = 'L1'"); err != nil {
		t.Fatal(err)
	}
	tx.Rollback(e.ctx)
	if got := e.leads(odb, "r_lead"); got != "acme/L1/0811 acme/L2/0812" {
		t.Fatalf("rolled back: %s", got)
	}
	// a new field: the org database first, then the foreign table through the parent
	e.edit("  - name: contact_person\n", "  - name: source_note\n    type: data\n    label: {id: Catatan}\n  - name: contact_person\n")
	e.mustMigrate(MigrateOpts{})
	if _, err := e.db.Exec(e.ctx, "insert into r_deal (org_id, name, source_note) values ('acme', 'D1', 'x')"); err != nil {
		t.Fatal(err)
	}
	r, err := odb.Query(e.ctx, "select source_note from r_deal where name = 'D1'")
	if err != nil || len(r.Rows) != 1 || r.Rows[0][0] != "x" {
		t.Fatalf("org database r_deal: %v %v", r, err)
	}
	// rolling that migration back drops the column in both
	if _, err := Rollback(e.ctx, e.db, RollbackOpts{N: 1, AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []pg.Querier{e.db, odb} {
		r, err := q.Query(e.ctx, "select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'r_deal' and column_name = 'source_note'")
		if err != nil || r.Rows[0][0].(int64) != 0 {
			t.Fatalf("source_note after the rollback: %v %v", r.Rows, err)
		}
	}
	// the org database is gone with the organisation
	e.exec("delete from r_lead where org_id = 'acme'")
	e.exec("delete from r_deal where org_id = 'acme'")
	e.exec("delete from rk_orgs where id = 'acme'")
	odb.Close()
	if err := DropOrgStorage(e.ctx, e.db, "acme"); err != nil {
		t.Fatal(err)
	}
	name, _ := DatabaseName(e.ctx, e.db)
	if n := e.count(fmt.Sprintf("select count(*) from pg_database where datname = '%s'", OrgDatabase(name, "acme"))); n != 0 {
		t.Fatal("acme's database is still there")
	}
	if n := e.count("select count(*) from pg_foreign_server"); n != 0 {
		t.Fatal("acme's foreign server is still there")
	}
}

// TestIsolationMove: shared → schema → database → shared keeps every row, and the plain tables come back with
// their primary keys, unique indexes and row-level security.
func TestIsolationMove(t *testing.T) {
	e := isoEnv(t, IsolationShared)
	e.org("acme")
	e.org("beta")
	for _, l := range [][3]string{{"acme", "L1", "0811"}, {"beta", "L1", "0811"}, {"gamma", "L1", "0811"}, {"", "L0", ""}} {
		if err := e.lead(l[0], l[1], l[2]); err != nil {
			t.Fatal(err)
		}
	}
	before := e.leads(e.db, "r_lead")
	reg := load(t, e.apps)
	t.Cleanup(func() { MoveIsolation(context.Background(), e.db, reg, IsolationShared, nil) })
	for _, to := range []string{IsolationSchema, IsolationDatabase, IsolationShared} {
		if _, err := MoveIsolation(e.ctx, e.db, reg, to, t.Logf); err != nil {
			t.Fatalf("move to %s: %v", to, err)
		}
		st, _ := IsolationOf(e.ctx, e.db)
		if st.Mode != to || st.Origin != "move" {
			t.Fatalf("after the move to %s: %+v", to, st)
		}
		if got := e.leads(e.db, "r_lead"); got != before {
			t.Fatalf("%s: %s, want %s", to, got, before)
		}
		if got := constraintOfErr(e.lead("acme", "L9", "0811")); got != "r_lead_phone_uniq" {
			t.Fatalf("%s: duplicate phone: %s", to, got)
		}
		switch to {
		case IsolationSchema:
			if got := e.leads(e.db, "rk_org_beta.r_lead"); got != "beta/L1/0811" {
				t.Fatalf("beta's schema: %s", got)
			}
		case IsolationDatabase:
			if got := e.leads(e.orgDB("beta"), "r_lead"); got != "beta/L1/0811" {
				t.Fatalf("beta's database: %s", got)
			}
			if n := e.count("select count(*) from pg_namespace where nspname = 'rk_org_beta'"); n != 1 {
				t.Fatal("no foreign tables for beta")
			}
		}
		// the planner sees nothing to do in the mode moved to
		if res := e.mustMigrate(MigrateOpts{}); len(res.Steps) != 0 {
			t.Fatalf("%s: steps after the move: %v", to, res.Statements)
		}
	}
	if n := e.count("select count(*) from pg_class where relkind in ('p', 'f')"); n != 0 {
		t.Fatalf("%d partitioned or foreign tables left", n)
	}
	if n := e.count("select count(*) from pg_namespace where nspname like 'rk\\_%'"); n != 0 {
		t.Fatalf("%d rk_ schemas left", n)
	}
	if n := e.count("select count(*) from pg_constraint where conrelid = 'r_lead'::regclass and contype = 'p' and conname = 'r_lead_pkey'"); n != 1 {
		t.Fatal("r_lead has no primary key r_lead_pkey")
	}
	live, err := Introspect(e.ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	if !live.RLS["r_lead"] || !live.Indexes["r_lead_phone_uniq"] {
		t.Fatalf("r_lead lost its row-level security or unique index: %v", live.TableIndexes["r_lead"])
	}
}
