package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// watchersField is a multilink on the deal model of the copied apps (contract 0115).
const watchersField = "  - name: watchers\n    type: multilink\n    to: customer\n    label: {id: Pengamat}\n"

// TestMultilinkJoinTableCompiled: a multilink field has no column of its own; its join table is keyed on (org_id,
// parent, value), keeps the order in idx and is indexed on (org_id, value). A long name is shortened like any identifier.
func TestMultilinkJoinTableCompiled(t *testing.T) {
	m := &meta.Model{Name: "item", Fields: []*meta.Field{{Name: "item_name", Type: "data"}, {Name: "tags", Type: "multilink", To: "item_tag"}}}
	mt := ModelTable(m)
	for _, c := range mt.Columns {
		if c.Name == "tags" {
			t.Fatal("a multilink got a column on the model's table")
		}
	}
	jt := JoinTable(m, m.Fields[1])
	if jt.Name != "r_item__tags" || !jt.Join || jt.Model != "" {
		t.Fatalf("join table %+v", jt)
	}
	sql := jt.createSQL()
	for _, want := range []string{`"org_id" text not null`, `"parent" text not null`, `"value" text not null`, `"idx" integer not null default 0`,
		`primary key ("org_id", "parent", "value")`} {
		if !strings.Contains(sql, want) {
			t.Fatalf("create sql lacks %q:\n%s", want, sql)
		}
	}
	if len(jt.Indexes) != 1 || !strings.Contains(jt.Indexes[0].Def, `on "r_item__tags" (org_id, value)`) {
		t.Fatalf("indexes %+v", jt.Indexes)
	}
	long := strings.Repeat("a", 40)
	if n := JoinTableName(long, long); len(n) != 63 || !strings.HasPrefix(n, "r_"+long) || n != JoinTableName(long, long) {
		t.Fatalf("long join table name %q", n)
	}
	if v, err := Coerce(m.Fields[1], " kopi, promo,kopi,, "); err != nil || !reflect.DeepEqual(v, []any{"kopi", "promo"}) {
		t.Fatalf("coerce text: %v %v", v, err)
	}
	if v, err := Coerce(m.Fields[1], []any{"a", map[string]any{"name": "b"}, "a"}); err != nil || !reflect.DeepEqual(v, []any{"a", "b"}) {
		t.Fatalf("coerce list: %v %v", v, err)
	}
	if _, err := Coerce(m.Fields[1], []any{true}); err == nil {
		t.Fatal("a list of booleans coerced")
	}
	if v, _ := Coerce(m.Fields[1], nil); !reflect.DeepEqual(v, []any{}) {
		t.Fatalf("nil coerced to %v", v)
	}
}

// TestKeptTableKeepsJoinTables: a detached unit's model keeps its multilink join tables with its own table (contract
// 0004 §7, 0115 §2).
func TestKeptTableKeepsJoinTables(t *testing.T) {
	keep := map[string]bool{"r_item": true}
	if keptTable("r_item__tags", keep) != "r_item" || keptTable("_del_20261101_r_item__tags", keep) != "r_item" ||
		keptTable("r_items", keep) != "" || keptTable("r_other__tags", keep) != "" {
		t.Fatal("keptTable does not keep the join tables of a kept model")
	}
}

// TestMultilinkMigration: adding a multilink creates its join table with row-level security and the value index in
// low-risk steps; a second migrate plans nothing; dropping the field soft-deletes the table only with
// --allow-destructive, and a note says so otherwise.
func TestMultilinkMigration(t *testing.T) {
	e := newMigrateEnv(t)
	e.mustMigrate(MigrateOpts{Source: "test"})
	e.edit("  - name: source\n", watchersField+"  - name: source\n")
	res := e.mustMigrate(MigrateOpts{Source: "test"})
	if len(res.Steps) != 2 || res.Risk != RiskLow {
		t.Fatalf("steps %+v", res.Steps)
	}
	if !strings.HasPrefix(res.Steps[0].SQL, `create table "r_deal__watchers"`) || !strings.Contains(res.Steps[0].SQL, `create policy rk_org on "r_deal__watchers"`) ||
		res.Steps[0].Reverse != `drop table "r_deal__watchers"` || !strings.Contains(res.Steps[1].SQL, "(org_id, value)") {
		t.Fatalf("steps %+v", res.Steps)
	}
	if e.column("r_deal", "watchers") != "" {
		t.Fatal("r_deal got a watchers column")
	}
	if e.count("select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'r_deal__watchers' and relrowsecurity and relforcerowsecurity") != 1 ||
		e.count("select count(*) from pg_policies where schemaname = 'public' and tablename = 'r_deal__watchers' and policyname = 'rk_org'") != 1 {
		t.Fatal("r_deal__watchers has no row-level security")
	}
	// database mode keeps the key off the parent, on the holding partition and in the org databases (contract 0160 §4)
	if testdb.Isolation() != IsolationDatabase && e.count(`select count(*) from pg_index x join pg_class c on c.oid = x.indrelid where c.relnamespace = 'public'::regnamespace and c.relname = 'r_deal__watchers' and x.indisprimary`) != 1 {
		t.Fatal("r_deal__watchers has no primary key")
	}
	if again := e.mustMigrate(MigrateOpts{Source: "test"}); len(again.Steps) != 0 {
		t.Fatalf("second migrate: %+v", again.Steps)
	}
	if _, err := e.db.Exec(e.ctx, "insert into r_deal__watchers (org_id, parent, value) values ('a', 'DEAL-1', 'CUST-1')"); err != nil {
		t.Fatal(err)
	}
	e.edit(watchersField, "")
	keep := e.mustMigrate(MigrateOpts{Source: "test"})
	if len(keep.Steps) != 0 || !strings.Contains(strings.Join(keep.Notes, "\n"), "r_deal__watchers is no longer in the model") {
		t.Fatalf("without --allow-destructive: steps %+v notes %v", keep.Steps, keep.Notes)
	}
	drop := e.mustMigrate(MigrateOpts{Source: "test", AllowDestructive: true})
	gone := softDeleteName("r_deal__watchers", day0)
	if len(drop.Steps) == 0 || !strings.Contains(drop.Steps[0].SQL, `alter table "r_deal__watchers" rename to "`+gone+`"`) {
		t.Fatalf("with --allow-destructive: %+v", drop.Steps)
	}
	if e.count("select count(*) from "+pg.QuoteIdent(gone)) != 1 {
		t.Fatal("the soft-deleted join table lost its rows")
	}
}

// TestMultilinkRecords: a record's multilink values are written to, read from and removed with the record (in the order
// given, without repeats), follow a rename of the record and of a linked record, and appear in every read path.
func TestMultilinkRecords(t *testing.T) {
	e := newMigrateEnv(t)
	e.edit("  - name: source\n", watchersField+"  - name: source\n")
	e.mustMigrate(MigrateOpts{Source: "test"})
	reg := load(t, e.apps)
	deal := reg.Models["deal"]
	ctx := e.ctx
	org := "kopi-senja"
	rec := Record{"name": "DEAL-1", "deal_name": "Kopi untuk kantor", "customer": "CUST-1", "watchers": []any{"CUST-2", "CUST-1", "CUST-2"}}
	if err := Insert(ctx, e.db, reg, org, deal, rec); err != nil {
		t.Fatal(err)
	}
	got, err := Get(ctx, e.db, reg, org, deal, "DEAL-1")
	if err != nil || !reflect.DeepEqual(got["watchers"], []any{"CUST-2", "CUST-1"}) {
		t.Fatalf("get: %v %v", got["watchers"], err)
	}
	if err := Insert(ctx, e.db, reg, org, deal, Record{"name": "DEAL-2", "deal_name": "Tanpa pengamat", "customer": "CUST-1"}); err != nil {
		t.Fatal(err)
	}
	all, err := All(ctx, e.db, reg, org, deal, false)
	if err != nil || len(all) != 2 {
		t.Fatalf("all: %v %v", all, err)
	}
	byName := map[string]any{}
	for _, r := range all {
		byName[str(r["name"])] = r["watchers"]
	}
	if !reflect.DeepEqual(byName["DEAL-1"], []any{"CUST-2", "CUST-1"}) || !reflect.DeepEqual(byName["DEAL-2"], []any{}) {
		t.Fatalf("all: %v", byName)
	}
	var scanned []any
	if err := Scan(ctx, e.db, deal, org, []string{"name = $2"}, []any{"DEAL-1"}, 10, func(r Record) (bool, error) {
		scanned = append(scanned, r["watchers"])
		return false, nil
	}); err != nil || len(scanned) != 1 || !reflect.DeepEqual(scanned[0], []any{"CUST-2", "CUST-1"}) {
		t.Fatalf("scan: %v %v", scanned, err)
	}
	if page, err := Page(ctx, e.db, deal, org, 10, 0); err != nil || len(page) != 2 {
		t.Fatalf("page: %v %v", page, err)
	}
	found, err := Find(ctx, e.db, reg, org, deal, map[string]any{"name": "DEAL-1"}, FindOpts{})
	if err != nil || len(found) != 1 || !reflect.DeepEqual(found[0]["watchers"], []any{"CUST-2", "CUST-1"}) {
		t.Fatalf("find: %v %v", found, err)
	}

	// an update replaces the list and moves it with a rename of the record
	rec["name"], rec["watchers"] = "DEAL-1A", []any{"CUST-3"}
	if err := Update(ctx, e.db, reg, org, deal, "DEAL-1", rec); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from r_deal__watchers where parent = 'DEAL-1'"); n != 0 {
		t.Fatalf("%d rows left under the old name", n)
	}
	got, _ = Get(ctx, e.db, reg, org, deal, "DEAL-1A")
	if !reflect.DeepEqual(got["watchers"], []any{"CUST-3"}) {
		t.Fatalf("after update: %v", got["watchers"])
	}

	// a linked record's rename (a draft's final name) follows into the list, once
	rec["watchers"] = []any{"CUST-3", "CUST-4"}
	if err := Update(ctx, e.db, reg, org, deal, "DEAL-1A", rec); err != nil {
		t.Fatal(err)
	}
	if err := RenameRecordLinks(ctx, e.db, reg, org, "customer", "CUST-3", "CUST-9"); err != nil {
		t.Fatal(err)
	}
	if err := RenameRecordLinks(ctx, e.db, reg, org, "customer", "CUST-4", "CUST-9"); err != nil {
		t.Fatal(err)
	}
	got, _ = Get(ctx, e.db, reg, org, deal, "DEAL-1A")
	if !reflect.DeepEqual(got["watchers"], []any{"CUST-9"}) {
		t.Fatalf("after renames: %v", got["watchers"])
	}
	names, err := RecordsLinking(ctx, e.db, reg, org, deal, "customer", "CUST-9")
	if err != nil || !reflect.DeepEqual(names, []string{"DEAL-1A"}) {
		t.Fatalf("records linking: %v %v", names, err)
	}

	// the delete's relations see the multilink (contract 0106 through 0115 §5)
	var ref *LinkRef
	for _, r := range LinkRefs(reg, "customer") {
		if r.Model.Name == "deal" && r.Field.Name == "watchers" {
			r := r
			ref = &r
		}
	}
	if ref == nil || !ref.Multi() || ref.Path() != "watchers" {
		t.Fatalf("no multilink ref: %+v", ref)
	}
	if total, _, err := CountLinks(ctx, e.db, org, *ref, "CUST-9", LinkQuery{}); err != nil || total != 1 {
		t.Fatalf("count links: %d %v", total, err)
	}
	if ok, err := AnyLinks(ctx, e.db, org, *ref, []string{"CUST-1", "CUST-9"}, LinkQuery{}); err != nil || !ok {
		t.Fatalf("any links: %v %v", ok, err)
	}
	if ok, err := ClearLink(ctx, e.db, org, *ref, "DEAL-1A", "CUST-9"); err != nil || !ok {
		t.Fatalf("clear link: %v %v", ok, err)
	}
	got, _ = Get(ctx, e.db, reg, org, deal, "DEAL-1A")
	if !reflect.DeepEqual(got["watchers"], []any{}) {
		t.Fatalf("after clear: %v", got["watchers"])
	}

	if err := Delete(ctx, e.db, reg, org, deal, "DEAL-1A"); err != nil {
		t.Fatal(err)
	}
	if n := e.count("select count(*) from r_deal__watchers where parent = 'DEAL-1A'"); n != 0 {
		t.Fatalf("%d join rows outlived their record", n)
	}
}

// TestMultilinkRLS: the join table is bound to the connection's org like every r_ table (contract 0010 §4): a plain
// role sees only its org's values and cannot write a value for another org.
func TestMultilinkRLS(t *testing.T) {
	e := newMigrateEnv(t)
	e.edit("  - name: source\n", watchersField+"  - name: source\n")
	e.mustMigrate(MigrateOpts{Source: "test"})
	if _, err := e.db.Exec(e.ctx, "insert into r_deal__watchers (org_id, parent, value) values ('a', 'DEAL-1', 'CUST-A'), ('b', 'DEAL-1', 'CUST-B')"); err != nil {
		t.Fatal(err)
	}
	plain := plainRole(t, e.ctx, e.db, e.url)
	values := func(ctx context.Context) string {
		t.Helper()
		res, err := plain.Query(ctx, "select value from r_deal__watchers")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range res.Rows {
			out = append(out, r[0].(string))
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	if got := values(pg.WithOrg(e.ctx, "a")); got != "CUST-A" {
		t.Fatalf("org a sees %q", got)
	}
	if got := values(pg.WithOrg(e.ctx, "b")); got != "CUST-B" {
		t.Fatalf("org b sees %q", got)
	}
	if _, err := plain.Exec(pg.WithOrg(e.ctx, "a"), "insert into r_deal__watchers (org_id, parent, value) values ('b', 'DEAL-2', 'CUST-X')"); err == nil {
		t.Fatal("org a wrote a value for org b")
	}
	// the store reads through the same connection: org a's record never shows org b's values
	reg := load(t, e.apps)
	recs := []Record{{"name": "DEAL-1"}}
	if err := LoadMultilinks(pg.WithOrg(e.ctx, "a"), plain, "b", reg.Models["deal"], recs); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recs[0]["watchers"], []any{}) {
		t.Fatalf("org a read org b's values: %v", recs[0]["watchers"])
	}
}

// plainRole is a pool on a fresh login role without superuser rights (row-level security applies to it), dropped
// when the test ends.
func plainRole(t *testing.T, ctx context.Context, admin *pg.Pool, dbURL string) *pg.Pool {
	t.Helper()
	b := make([]byte, 4)
	rand.Read(b)
	role, pass := "rk_rls_"+hex.EncodeToString(b), "pw"+hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "create role "+role+" login password '"+pass+"'"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"grant usage on schema public to " + role, "grant all on all tables in schema public to " + role,
		"grant all on all sequences in schema public to " + role} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, pass)
	plain, err := pg.NewPool(ctx, u.String(), 1)
	if err != nil {
		admin.Exec(ctx, "drop role "+role)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		plain.Close()
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		admin.Exec(c, "drop owned by "+role)
		admin.Exec(c, "drop role if exists "+role)
	})
	return plain
}
