package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Tenant isolation modes (contract 0160): where the catalogue's tables keep each organisation's rows.
const (
	IsolationShared   = "shared"   // one table per model, every org's rows in it (row-level security on org_id)
	IsolationSchema   = "schema"   // a partition per org in schema rk_org_<id> of the control database
	IsolationDatabase = "database" // a partition per org in database <control>__<id>, reached through postgres_fdw
)

// IsolationEnv is the operator's choice of mode; it wins over system.rk db.isolation (contract 0160 §2).
const IsolationEnv = "RANGKA_DB_ISOLATION"

// IsolationHostEnv is host[:port] of the org databases as the control database's server reaches them (contract 0160
// §4); default: the host and port the kernel connects to.
const IsolationHostEnv = "RANGKA_DB_ISOLATION_HOST"

// ControlSchema holds the holding (default) partition of every catalogue table in schema and database mode: the rows
// of org "" and of organisations not provisioned yet.
const ControlSchema = "rk_control"

// ErrIsolationChange: the requested mode is not the one the installation was set up with (contract 0160 §2.3).
var ErrIsolationChange = errors.New("db.isolation cannot change on a live installation")

// ValidIsolation reports whether m is a mode.
func ValidIsolation(m string) bool {
	return m == IsolationShared || m == IsolationSchema || m == IsolationDatabase
}

// RequestedIsolation is the mode an installation asks for: RANGKA_DB_ISOLATION when set, else site (system.rk
// db.isolation), else shared.
func RequestedIsolation(site string) (string, error) {
	if v := strings.TrimSpace(os.Getenv(IsolationEnv)); v != "" {
		if !ValidIsolation(v) {
			return "", fmt.Errorf("%s must be shared, schema or database", IsolationEnv)
		}
		return v, nil
	}
	if site == "" {
		return IsolationShared, nil
	}
	if !ValidIsolation(site) {
		return "", fmt.Errorf("system.rk db.isolation must be shared, schema or database")
	}
	return site, nil
}

// IsolationState is the recorded mode (rk_isolation).
type IsolationState struct {
	Mode     string    `json:"mode"`
	Origin   string    `json:"origin"` // first_boot | existing | move; "" when nothing is recorded yet
	ChosenAt time.Time `json:"chosen_at"`
}

// Partitioned reports whether the mode partitions the catalogue tables.
func (s IsolationState) Partitioned() bool {
	return s.Mode == IsolationSchema || s.Mode == IsolationDatabase
}

// IsolationOf reads the recorded mode; a database without the table or the row is in shared mode.
func IsolationOf(ctx context.Context, q pg.Querier) (IsolationState, error) {
	r, err := q.Query(ctx, "select mode, origin, chosen_at from rk_isolation")
	if pg.IsCode(err, "42P01") {
		return IsolationState{Mode: IsolationShared}, nil
	}
	if err != nil {
		return IsolationState{}, err
	}
	if len(r.Rows) == 0 {
		return IsolationState{Mode: IsolationShared}, nil
	}
	at, _ := r.Rows[0][2].(time.Time)
	return IsolationState{Mode: str(r.Rows[0][0]), Origin: str(r.Rows[0][1]), ChosenAt: at}, nil
}

// RecordedIsolation is IsolationOf for a transaction: it never reads a missing table, so the transaction stays usable.
func RecordedIsolation(ctx context.Context, q pg.Querier) (IsolationState, error) {
	r, err := q.Query(ctx, "select to_regclass('public.rk_isolation') is not null")
	if err != nil {
		return IsolationState{}, err
	}
	if ok, _ := r.Rows[0][0].(bool); !ok {
		return IsolationState{Mode: IsolationShared}, nil
	}
	return IsolationOf(ctx, q)
}

// settleIsolation records the mode on the first migration and checks a requested one against it (contract 0160 §2).
// requested is "" when the caller has no opinion (a change set's reload, a restore): the record decides, and a first
// record takes RANGKA_DB_ISOLATION or shared. The note is for an existing installation whose request is not applied.
func settleIsolation(ctx context.Context, q pg.Querier, requested string) (IsolationState, string, error) {
	want := requested
	if want == "" {
		if v := strings.TrimSpace(os.Getenv(IsolationEnv)); v != "" {
			want = v
		} else {
			want = IsolationShared
		}
	}
	if !ValidIsolation(want) {
		return IsolationState{}, "", fmt.Errorf("db.isolation %q: must be shared, schema or database", want)
	}
	st, err := IsolationOf(ctx, q)
	if err != nil {
		return st, "", err
	}
	if st.Origin == "" {
		r, err := q.Query(ctx, `select exists (select 1 from pg_class c where c.relnamespace = current_schema()::regnamespace
			and c.relkind in ('r', 'p') and (c.relname like 'r\_%' or c.relname like '\_del\_%'))
			or exists (select 1 from rk_meta_files)`)
		if err != nil {
			return st, "", err
		}
		mode, origin := want, "first_boot"
		if r.Rows[0][0] == true {
			mode, origin = IsolationShared, "existing"
		}
		if _, err := q.Exec(ctx, "insert into rk_isolation (mode, origin) values ($1, $2) on conflict (id) do nothing", mode, origin); err != nil {
			return st, "", err
		}
		if st, err = IsolationOf(ctx, q); err != nil {
			return st, "", err
		}
	}
	if want == st.Mode {
		return st, "", nil
	}
	if st.Origin == "existing" {
		if requested == "" && os.Getenv(IsolationEnv) == "" {
			return st, "", nil
		}
		return st, fmt.Sprintf("db.isolation %s is not applied: this installation keeps its organisations in shared mode; move it with `rangka isolation move --to %s` with the kernel stopped", want, want), nil
	}
	if requested == "" {
		return st, "", nil
	}
	return st, "", fmt.Errorf("%w: this installation stores organisations in %s mode; %s needs `rangka isolation move --to %s` with the kernel stopped", ErrIsolationChange, st.Mode, want, want)
}

// orgIdent is the identifier suffix of an organisation's schema and database (contract 0160 Decisions 7).
func orgIdent(org string) string {
	var b strings.Builder
	changed := false
	for _, r := range strings.ToLower(org) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
			changed = true
		}
	}
	s := b.String()
	changed = changed || s != org
	if changed || len(s) > 40 {
		if len(s) > 40 {
			s = s[:40]
		}
		h := sha256.Sum256([]byte(org))
		s += "_" + hex.EncodeToString(h[:4])
	}
	return s
}

// OrgSchema is the schema of an organisation's partitions in the control database (schema mode: its rows; database
// mode: its foreign tables).
func OrgSchema(org string) string { return "rk_org_" + orgIdent(org) }

// OrgDatabase is the database of an organisation in database mode, on the control database's server.
func OrgDatabase(control, org string) string { return identName(control + "__" + orgIdent(org)) }

// orgServer is the postgres_fdw foreign server of an organisation's database.
func orgServer(org string) string { return OrgSchema(org) }

// orgOK is the row-level security helper an org database needs (the same as system.sql's).
const orgOK = `create or replace function rk_org_ok(o text) returns boolean language sql stable as $$ select coalesce(nullif(current_setting('rangka.org', true), ''), o) = o $$`

// partitionedCreate is t's create step in schema and database mode: the partitioned parent, its holding partition,
// row-level security on both, and in database mode the holding partition's unique indexes. A soft-deleted parent's
// holding partition was renamed after it by the reconcile pass that ends every migration, so the name is free.
func (t Table) partitionedCreate() string {
	tq := pg.QuoteIdent(t.Name)
	hq := ControlSchema + "." + tq
	stmts := []string{t.createSQL(), "create schema if not exists " + ControlSchema,
		fmt.Sprintf("create table %s partition of %s default", hq, tq)}
	stmts = append(stmts, t.rlsSQL()...)
	stmts = append(stmts, rlsOn(hq)...)
	if t.Partition == IsolationDatabase {
		for _, ix := range t.holdingUniques() {
			stmts = append(stmts, ix.Def)
		}
	}
	return strings.Join(stmts, ";\n")
}

// rlsOn is RLSStatements for a schema-qualified (already quoted) table.
func rlsOn(qualified string) []string {
	return []string{
		"alter table " + qualified + " enable row level security",
		"alter table " + qualified + " force row level security",
		"drop policy if exists rk_org on " + qualified,
		"create policy rk_org on " + qualified + " using (rk_org_ok(org_id)) with check (rk_org_ok(org_id))",
	}
}

// keyColumns is t's primary key.
func (t Table) keyColumns() []string {
	if t.Key != nil {
		return t.Key
	}
	return []string{"org_id", "name"}
}

// holdingUniques are the unique indexes a database-mode parent cannot have, on its holding partition with their
// canonical names: the primary key (as a unique index named <table>_pkey) and every unique index of the table.
func (t Table) holdingUniques() []Index {
	tq := pg.QuoteIdent(t.Name)
	hq := ControlSchema + "." + tq
	cols := make([]string, len(t.keyColumns()))
	for i, c := range t.keyColumns() {
		cols[i] = pg.QuoteIdent(c)
	}
	pk := identName(t.Name + "_pkey")
	out := []Index{{Name: pk, Def: fmt.Sprintf("create unique index if not exists %s on %s (%s)", pg.QuoteIdent(pk), hq, strings.Join(cols, ", "))}}
	for _, ix := range t.uniques {
		out = append(out, Index{Name: ix.Name, Def: strings.Replace(ix.Def, " on "+tq+" ", " on "+hq+" ", 1), suffix: ix.suffix})
	}
	return out
}

// isUnique reports whether an index definition is a unique index.
func isUnique(def string) bool { return strings.HasPrefix(strings.ToLower(def), "create unique index") }

// isolate returns desired as mode stores it: partitioned in schema and database mode; in database mode without a
// primary key or unique indexes on the parent (they go to the holding partition and the org databases).
func isolate(desired []Table, mode string) []Table {
	if mode != IsolationSchema && mode != IsolationDatabase {
		return desired
	}
	out := make([]Table, len(desired))
	for i, t := range desired {
		t.Partition = mode
		if mode == IsolationDatabase {
			var keep []Index
			t.uniques = nil
			for _, ix := range t.Indexes {
				if isUnique(ix.Def) {
					t.uniques = append(t.uniques, ix)
				} else {
					keep = append(keep, ix)
				}
			}
			t.Indexes = keep
		}
		out[i] = t
	}
	return out
}

// part is a partition of a catalogue table in public.
type part struct {
	parent, schema, name string
	def                  bool   // the default (holding) partition
	bound                string // pg_get_expr of the bound: DEFAULT or FOR VALUES IN ('org')
	foreign              bool
}

// partitions lists the partitions of the partitioned tables of public whose names start with r_ or _del_.
func partitions(ctx context.Context, q pg.Querier) (parents map[string]bool, parts []part, err error) {
	r, err := q.Query(ctx, `select c.relname from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind = 'p'
		and (c.relname like 'r\_%' or c.relname like '\_del\_%')`)
	if err != nil {
		return nil, nil, err
	}
	parents = map[string]bool{}
	for _, row := range r.Rows {
		parents[str(row[0])] = true
	}
	r, err = q.Query(ctx, `select p.relname, n.nspname, c.relname, pg_get_expr(c.relpartbound, c.oid), c.relkind = 'f'
		from pg_inherits i join pg_class c on c.oid = i.inhrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_class p on p.oid = i.inhparent
		where p.relnamespace = 'public'::regnamespace and p.relkind = 'p' and (p.relname like 'r\_%' or p.relname like '\_del\_%')
		order by 1, 2`)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range r.Rows {
		b := str(row[3])
		parts = append(parts, part{parent: str(row[0]), schema: str(row[1]), name: str(row[2]), bound: b, def: b == "DEFAULT", foreign: row[4] == true})
	}
	return parents, parts, nil
}

// holdingOf is the parent's default partition (nil when it has none).
func holdingOf(parts []part, parent string) *part {
	for i := range parts {
		if parts[i].parent == parent && parts[i].def {
			return &parts[i]
		}
	}
	return nil
}

// orgPart is the parent's partition in schema (nil when it has none).
func orgPart(parts []part, parent, schema string) *part {
	for i := range parts {
		if parts[i].parent == parent && parts[i].schema == schema && !parts[i].def {
			return &parts[i]
		}
	}
	return nil
}

func qualified(schema, name string) string { return pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name) }

// columnsOf are the live columns of public.table in order, with their SQL types and not-null flags.
func columnsOf(ctx context.Context, q pg.Querier, table string) (names, defs []string, err error) {
	r, err := q.Query(ctx, `select a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull from pg_attribute a
		where a.attrelid = ('public.' || quote_ident($1))::regclass and a.attnum > 0 and not a.attisdropped order by a.attnum`, table)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range r.Rows {
		n := str(row[0])
		d := pg.QuoteIdent(n) + " " + str(row[1])
		if row[2] == true {
			d += " not null"
		}
		names, defs = append(names, pg.QuoteIdent(n)), append(defs, d)
	}
	return names, defs, nil
}

// isolationLock serialises the kernel's partition changes across instances, per transaction.
const isolationLock = "select pg_advisory_xact_lock(hashtextextended('rk_isolation', 160))"

// inTx runs fn in a transaction of its own that holds the isolation lock.
func inTx(ctx context.Context, db *pg.Pool, fn func(tx *pg.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, isolationLock); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// catalogueNames are the r_ tables of reg (models, children, multilink join tables).
func catalogueNames(reg *meta.Registry) map[string]Table {
	out := map[string]Table{}
	for _, t := range Tables(reg) {
		out[t.Name] = t
	}
	return out
}

// ReconcileIsolation brings the partitions in line with the recorded mode (contract 0160 §5-6): every organisation in
// rk_orgs gets a partition of every catalogue table, partitions and their indexes carry their parent's names,
// partitions have row-level security, and in database mode the holding partitions have their unique indexes and the
// foreign tables point at their parent's name. It does nothing in shared mode. Each change is its own short
// transaction, so it can run while the kernel serves.
func ReconcileIsolation(ctx context.Context, db *pg.Pool, reg *meta.Registry) error {
	st, err := IsolationOf(ctx, db)
	if err != nil || !st.Partitioned() {
		return err
	}
	ctx = pg.WithOrg(ctx, "")
	if err := reconcileNames(ctx, db, st.Mode, reg); err != nil {
		return err
	}
	r, err := db.Query(ctx, "select id from rk_orgs where id <> '' order by id")
	if err != nil {
		return err
	}
	for _, row := range r.Rows {
		if err := ProvisionOrg(ctx, db, reg, str(row[0])); err != nil {
			return fmt.Errorf("provision org %s: %w", str(row[0]), err)
		}
	}
	return reconcileNames(ctx, db, st.Mode, reg)
}

// reconcileNames renames partitions and their indexes to their parent's names, puts row-level security on native
// partitions, and in database mode points foreign tables at their parent's name and gives holding partitions their
// unique indexes.
func reconcileNames(ctx context.Context, db *pg.Pool, mode string, reg *meta.Registry) error {
	return inTx(ctx, db, func(tx *pg.Tx) error {
		if _, err := tx.Exec(ctx, "create schema if not exists "+ControlSchema); err != nil {
			return err
		}
		_, parts, err := partitions(ctx, tx)
		if err != nil {
			return err
		}
		// partitions follow their parent's name (a renamed or soft-deleted table); a stale table with the target
		// name in that schema is moved aside first
		for _, p := range parts {
			if p.name == p.parent {
				continue
			}
			if err := moveAside(ctx, tx, p.schema, p.parent); err != nil {
				return err
			}
			kind := "table"
			if p.foreign {
				kind = "foreign table"
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("alter %s %s rename to %s", kind, qualified(p.schema, p.name), pg.QuoteIdent(p.parent))); err != nil {
				return err
			}
		}
		if mode == IsolationDatabase {
			r, err := tx.Query(ctx, `select n.nspname, c.relname, coalesce((select option_value from pg_options_to_table(f.ftoptions) where option_name = 'table_name'), '')
				from pg_foreign_table f join pg_class c on c.oid = f.ftrelid join pg_namespace n on n.oid = c.relnamespace
				where n.nspname like 'rk\_org\_%'`)
			if err != nil {
				return err
			}
			for _, row := range r.Rows {
				if str(row[1]) != str(row[2]) {
					if _, err := tx.Exec(ctx, fmt.Sprintf("alter foreign table %s options (set table_name %s)", qualified(str(row[0]), str(row[1])), pg.QuoteLiteral(str(row[1])))); err != nil {
						return err
					}
				}
			}
		}
		if err := syncIndexNames(ctx, tx); err != nil {
			return err
		}
		// row-level security on every native partition, as on its parent (contract 0160 §3)
		r, err := tx.Query(ctx, `select n.nspname, c.relname from pg_inherits i join pg_class c on c.oid = i.inhrelid
			join pg_namespace n on n.oid = c.relnamespace join pg_class p on p.oid = i.inhparent
			where p.relnamespace = 'public'::regnamespace and c.relkind = 'r'
			and not (c.relrowsecurity and c.relforcerowsecurity and exists (select 1 from pg_policies x where x.schemaname = n.nspname and x.tablename = c.relname and x.policyname = 'rk_org'))`)
		if err != nil {
			return err
		}
		for _, row := range r.Rows {
			for _, s := range rlsOn(qualified(str(row[0]), str(row[1]))) {
				if _, err := tx.Exec(ctx, s); err != nil {
					return err
				}
			}
		}
		if mode == IsolationDatabase && reg != nil {
			if err := holdingIndexes(ctx, tx, reg); err != nil {
				return err
			}
		}
		return nil
	})
}

// moveAside renames a table schema.name that is in the way of a rename to a stale name.
func moveAside(ctx context.Context, tx *pg.Tx, schema, name string) error {
	r, err := tx.Query(ctx, "select c.relkind = 'f' from pg_class c where c.relnamespace = to_regnamespace($1) and c.relname = $2 and c.relkind in ('r', 'p', 'f')", schema, name)
	if err != nil || len(r.Rows) == 0 {
		return err
	}
	kind := "table"
	if r.Rows[0][0] == true {
		kind = "foreign table"
	}
	h := sha256.Sum256([]byte(schema + "." + name + time.Now().String()))
	_, err = tx.Exec(ctx, fmt.Sprintf("alter %s %s rename to %s", kind, qualified(schema, name), pg.QuoteIdent("rk_stale_"+hex.EncodeToString(h[:8]))))
	return err
}

// syncIndexNames renames every partition index attached to an index of a public parent to the parent index's name in
// its own schema, so errors name the constraint the engine knows (contract 0160 §3).
func syncIndexNames(ctx context.Context, tx *pg.Tx) error {
	for range 3 { // a rename can free a name another needs
		r, err := tx.Query(ctx, `select cn.nspname, ci.relname, pi.relname from pg_inherits ih
			join pg_class ci on ci.oid = ih.inhrelid join pg_namespace cn on cn.oid = ci.relnamespace
			join pg_class pi on pi.oid = ih.inhparent
			where ci.relkind = 'i' and pi.relkind = 'I' and pi.relnamespace = 'public'::regnamespace and ci.relname <> pi.relname
			order by 1, 2`)
		if err != nil {
			return err
		}
		if len(r.Rows) == 0 {
			return nil
		}
		for _, row := range r.Rows {
			schema, from, to := str(row[0]), str(row[1]), str(row[2])
			taken, err := tx.Query(ctx, "select 1 from pg_class where relnamespace = to_regnamespace($1) and relname = $2", schema, to)
			if err != nil {
				return err
			}
			if len(taken.Rows) > 0 {
				h := sha256.Sum256([]byte(schema + "." + to + time.Now().String()))
				if _, err := tx.Exec(ctx, fmt.Sprintf("alter index %s rename to %s", qualified(schema, to), pg.QuoteIdent("rk_stale_"+hex.EncodeToString(h[:8])))); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("alter index %s rename to %s", qualified(schema, from), pg.QuoteIdent(to))); err != nil {
				return err
			}
		}
	}
	return nil
}

// holdingIndexes gives each holding partition of a catalogue table its unique indexes in database mode. Each carries
// a comment with the hash of its definition; one whose definition changed, or that indexes a soft-deleted column, is
// built again, and a unique index of the holding partition the table no longer has (a renamed model's, a removed
// field's) is dropped.
func holdingIndexes(ctx context.Context, tx *pg.Tx, reg *meta.Registry) error {
	_, parts, err := partitions(ctx, tx)
	if err != nil {
		return err
	}
	for _, t := range isolate(Tables(reg), IsolationDatabase) {
		if holdingOf(parts, t.Name) == nil {
			continue
		}
		hq := qualified(ControlSchema, t.Name)
		r, err := tx.Query(ctx, `select i.relname, coalesce(obj_description(i.oid, 'pg_class'), ''),
			coalesce((select k.conname from pg_constraint k where k.conindid = i.oid), ''), pg_get_indexdef(i.oid)
			from pg_index x join pg_class i on i.oid = x.indexrelid
			where x.indrelid = $1::regclass and x.indisunique and not exists (select 1 from pg_inherits h where h.inhrelid = i.oid)`, hq)
		if err != nil {
			return err
		}
		type have struct{ comment, constraint, def string }
		existing := map[string]have{}
		for _, row := range r.Rows {
			existing[str(row[0])] = have{str(row[1]), str(row[2]), str(row[3])}
		}
		drop := func(name string) error {
			sql := "drop index " + qualified(ControlSchema, name)
			if con := existing[name].constraint; con != "" { // a primary key kept from a shared-mode table (a move)
				sql = fmt.Sprintf("alter table %s drop constraint %s", hq, pg.QuoteIdent(con))
			}
			_, err := tx.Exec(ctx, sql)
			return err
		}
		want := map[string]bool{}
		for _, ix := range t.holdingUniques() {
			want[ix.Name] = true
			sum := FileHash(ix.Def)
			h, ok := existing[ix.Name]
			if ok && h.comment == sum && !strings.Contains(h.def, softDeletePrefix) {
				continue
			}
			if ok {
				if err := drop(ix.Name); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, ix.Def); err != nil {
				return fmt.Errorf("%s: %w", ix.Name, err)
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("comment on index %s is %s", qualified(ControlSchema, ix.Name), pg.QuoteLiteral(sum))); err != nil {
				return err
			}
		}
		for name := range existing {
			if !want[name] {
				if err := drop(name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ProvisionOrg gives org a partition of every catalogue table and moves its rows out of the holding partitions,
// one table per transaction (contract 0160 §5). In database mode it first makes the org database, migrates the
// catalogue into it and makes the foreign server. It does nothing in shared mode or for org "".
func ProvisionOrg(ctx context.Context, db *pg.Pool, reg *meta.Registry, org string) error {
	st, err := IsolationOf(ctx, db)
	if err != nil || !st.Partitioned() || org == "" {
		return err
	}
	ctx = pg.WithOrg(ctx, "")
	parents, parts, err := partitions(ctx, db)
	if err != nil {
		return err
	}
	schema := OrgSchema(org)
	want := catalogueNames(reg)
	var missing []string
	for name := range want {
		if parents[name] && orgPart(parts, name, schema) == nil {
			missing = append(missing, name)
		}
	}
	r, err := db.Query(ctx, "select 1 from rk_isolation_orgs where org_id = $1", org)
	if err != nil {
		return err
	}
	if len(missing) == 0 && len(r.Rows) > 0 {
		return nil
	}
	sort.Strings(missing)
	location := schema
	if st.Mode == IsolationDatabase {
		if location, err = orgDatabaseReady(ctx, db, reg, org); err != nil {
			return err
		}
		if err := alignOrgColumns(ctx, db, location, missing); err != nil {
			return err
		}
	}
	if err := inTx(ctx, db, func(tx *pg.Tx) error {
		if _, err := tx.Exec(ctx, "create schema if not exists "+pg.QuoteIdent(schema)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into rk_isolation_orgs (org_id, mode, location) values ($1, $2, $3) on conflict (org_id) do update set mode = excluded.mode, location = excluded.location",
			org, st.Mode, location)
		return err
	}); err != nil {
		return err
	}
	for _, name := range missing {
		if err := inTx(ctx, db, func(tx *pg.Tx) error { return attachOrg(ctx, tx, st.Mode, org, name) }); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// attachOrg makes org's partition of public.table and moves its rows from the holding partition into it.
func attachOrg(ctx context.Context, tx *pg.Tx, mode, org, table string) error {
	schema := OrgSchema(org)
	_, parts, err := partitions(ctx, tx)
	if err != nil {
		return err
	}
	if orgPart(parts, table, schema) != nil { // another instance did it meanwhile
		return nil
	}
	h := holdingOf(parts, table)
	if h == nil {
		return fmt.Errorf("no holding partition")
	}
	tq, hq, oq := pg.QuoteIdent(table), qualified(h.schema, h.name), qualified(schema, table)
	if _, err := tx.Exec(ctx, fmt.Sprintf("lock table %s in share update exclusive mode; lock table %s in access exclusive mode", tq, hq)); err != nil {
		return err
	}
	if err := moveAside(ctx, tx, schema, table); err != nil {
		return err
	}
	cols, defs, err := columnsOf(ctx, tx, table)
	if err != nil {
		return err
	}
	if mode == IsolationDatabase {
		_, err = tx.Exec(ctx, fmt.Sprintf("create foreign table %s (%s) server %s options (schema_name 'public', table_name %s)",
			oq, strings.Join(defs, ", "), pg.QuoteIdent(orgServer(org)), pg.QuoteLiteral(table)))
	} else {
		_, err = tx.Exec(ctx, fmt.Sprintf("create table %s (like %s including defaults)", oq, tq))
	}
	if err != nil {
		return err
	}
	list := strings.Join(cols, ", ")
	sel := list
	if mode == IsolationDatabase {
		// a row restored from before contract 0101 may have no record uid yet; the org database's column is not null
		// (the backfill would give it a random one too)
		exprs := slices.Clone(cols)
		for i, c := range exprs {
			if c == pg.QuoteIdent(RIDColumn) {
				exprs[i] = "coalesce(" + c + ", gen_random_uuid())"
			}
		}
		sel = strings.Join(exprs, ", ")
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("insert into %s (%s) select %s from %s where org_id = $1", oq, list, sel, hq), org); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("delete from %s where org_id = $1", hq), org); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s attach partition %s for values in (%s)", tq, oq, pg.QuoteLiteral(org))); err != nil {
		return err
	}
	if mode != IsolationDatabase {
		for _, s := range rlsOn(oq) {
			if _, err := tx.Exec(ctx, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// isolationHost is the host and port the control database's server reaches the org databases at.
func isolationHost(db *pg.Pool) (string, string) {
	host, port, _, _, _ := db.ConnInfo()
	p := fmt.Sprint(port)
	if v := strings.TrimSpace(os.Getenv(IsolationHostEnv)); v != "" {
		host = v
		if i := strings.LastIndex(v, ":"); i > 0 && !strings.Contains(v[i+1:], "]") && !strings.HasPrefix(v, "/") {
			host, p = v[:i], v[i+1:]
		}
	}
	return host, p
}

// orgDatabaseReady makes org's database when missing, migrates the catalogue into it, and makes its foreign server
// and user mapping in the control database. It returns the database name.
func orgDatabaseReady(ctx context.Context, db *pg.Pool, reg *meta.Registry, org string) (string, error) {
	_, _, control, user, password := db.ConnInfo()
	name := OrgDatabase(control, org)
	r, err := db.Query(ctx, "select 1 from pg_database where datname = $1", name)
	if err != nil {
		return "", err
	}
	if len(r.Rows) == 0 {
		if _, err := db.Exec(ctx, "create database "+pg.QuoteIdent(name)); err != nil && !pg.IsCode(err, "42P04") {
			return "", fmt.Errorf("create database %s: %w", name, err)
		}
	}
	odb, err := db.OpenSibling(ctx, name, 2)
	if err != nil {
		return "", err
	}
	defer odb.Close()
	if err := migrateOrgDatabase(ctx, odb, reg, nil, false, nil); err != nil {
		return "", fmt.Errorf("migrate %s: %w", name, err)
	}
	host, port := isolationHost(db)
	err = inTx(ctx, db, func(tx *pg.Tx) error {
		if _, err := tx.Exec(ctx, "create extension if not exists postgres_fdw"); err != nil {
			return err
		}
		srv := pg.QuoteIdent(orgServer(org))
		if _, err := tx.Exec(ctx, fmt.Sprintf("create server if not exists %s foreign data wrapper postgres_fdw options (host %s, port %s, dbname %s)",
			srv, pg.QuoteLiteral(host), pg.QuoteLiteral(port), pg.QuoteLiteral(name))); err != nil {
			return err
		}
		opts := "user " + pg.QuoteLiteral(user)
		if password != "" {
			opts += ", password " + pg.QuoteLiteral(password)
		}
		_, err := tx.Exec(ctx, fmt.Sprintf("create user mapping if not exists for current_user server %s options (%s)", srv, opts))
		return err
	})
	return name, err
}

// migrateOrgDatabase brings an org database's catalogue tables to reg like a shared-mode database (contract 0160 §6):
// the renames first (each skipped when the database already has its result), then the planned steps, the
// destructive ones only with destructive. keep are tables never renamed or dropped.
func migrateOrgDatabase(ctx context.Context, odb *pg.Pool, reg *meta.Registry, renames []string, destructive bool, keep map[string]bool) error {
	tx, err := odb.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, orgOK); err != nil {
		return err
	}
	for i, s := range renames {
		sp := fmt.Sprintf("rk_rename_%d", i)
		if _, err := tx.Exec(ctx, "savepoint "+sp); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, s); err != nil {
			if !pg.IsCode(err, "42P01") && !pg.IsCode(err, "42703") && !pg.IsCode(err, "42P07") && !pg.IsCode(err, "42701") {
				return fmt.Errorf("%s: %w", firstLine(s), err)
			}
			if _, err := tx.Exec(ctx, "rollback to savepoint "+sp); err != nil {
				return err
			}
		}
	}
	live, err := Introspect(ctx, tx)
	if err != nil {
		return err
	}
	k := KeepTables(reg)
	for t := range keep {
		k[t] = true
	}
	steps, _ := PlanSteps(Tables(reg), live, time.Now(), destructive, k)
	for _, s := range steps {
		if s.Destructive && !destructive {
			continue
		}
		if _, err := tx.Exec(ctx, s.SQL); err != nil {
			return fmt.Errorf("%s: %w", firstLine(s.SQL), err)
		}
	}
	return tx.Commit(ctx)
}

// orgDatabases lists the provisioned org databases.
func orgDatabases(ctx context.Context, q pg.Querier) ([]string, error) {
	r, err := q.Query(ctx, "select location from rk_isolation_orgs where mode = $1 order by org_id", IsolationDatabase)
	if pg.IsCode(err, "42P01") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, len(r.Rows))
	for i, row := range r.Rows {
		out[i] = str(row[0])
	}
	return out, nil
}

// eachOrgDatabase runs fn on a pool of every provisioned org database.
func eachOrgDatabase(ctx context.Context, db *pg.Pool, fn func(odb *pg.Pool) error) error {
	names, err := orgDatabases(ctx, db)
	if err != nil {
		return err
	}
	for _, name := range names {
		odb, err := db.OpenSibling(ctx, name, 2)
		if err != nil {
			return fmt.Errorf("org database %s: %w", name, err)
		}
		err = fn(odb)
		odb.Close()
		if err != nil {
			return fmt.Errorf("org database %s: %w", name, err)
		}
	}
	return nil
}

// ErrOrgExists: DropOrgStorage was asked to drop the storage of an organisation that still exists.
var ErrOrgExists = errors.New("the organisation still exists")

// DropOrgStorage drops a deleted organisation's schema, or its foreign server, foreign tables and database, with
// whatever rows they still hold (contract 0160 §8). It refuses an organisation still in rk_orgs, and does nothing in
// shared mode or for an organisation never provisioned.
func DropOrgStorage(ctx context.Context, db *pg.Pool, org string) error {
	st, err := IsolationOf(ctx, db)
	if err != nil || !st.Partitioned() || org == "" {
		return err
	}
	ctx = pg.WithOrg(ctx, "")
	r, err := db.Query(ctx, "select 1 from rk_orgs where id = $1", org)
	if err != nil {
		return err
	}
	if len(r.Rows) > 0 {
		return fmt.Errorf("drop storage of %s: %w", org, ErrOrgExists)
	}
	var database string
	if err := inTx(ctx, db, func(tx *pg.Tx) error {
		r, err := tx.Query(ctx, "select mode, location from rk_isolation_orgs where org_id = $1", org)
		if err != nil {
			return err
		}
		if len(r.Rows) > 0 && str(r.Rows[0][0]) == IsolationDatabase {
			database = str(r.Rows[0][1])
		}
		if _, err := tx.Exec(ctx, "drop schema if exists "+pg.QuoteIdent(OrgSchema(org))+" cascade"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "drop server if exists "+pg.QuoteIdent(orgServer(org))+" cascade"); err != nil && !pg.IsCode(err, "42704") {
			return err
		}
		_, err = tx.Exec(ctx, "delete from rk_isolation_orgs where org_id = $1", org)
		return err
	}); err != nil {
		return err
	}
	if database != "" {
		if _, err := db.Exec(ctx, "drop database if exists "+pg.QuoteIdent(database)+" with (force)"); err != nil {
			return fmt.Errorf("drop database %s: %w", database, err)
		}
	}
	return nil
}

// IsolatedOrg is a provisioned organisation and where its partitions are.
type IsolatedOrg struct {
	Org      string    `json:"org"`
	Mode     string    `json:"mode"`
	Location string    `json:"location"`
	At       time.Time `json:"provisioned_at"`
}

// IsolatedOrgs lists rk_isolation_orgs.
func IsolatedOrgs(ctx context.Context, q pg.Querier) ([]IsolatedOrg, error) {
	r, err := q.Query(ctx, "select org_id, mode, location, provisioned_at from rk_isolation_orgs order by org_id")
	if pg.IsCode(err, "42P01") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]IsolatedOrg, len(r.Rows))
	for i, row := range r.Rows {
		at, _ := row[3].(time.Time)
		out[i] = IsolatedOrg{Org: str(row[0]), Mode: str(row[1]), Location: str(row[2]), At: at}
	}
	return out, nil
}

var indexDefRe = regexp.MustCompile(`^CREATE (UNIQUE )?INDEX \S+ ON (?:ONLY )?\S+ (USING .*)$`)

// isolateRollback follows a rollback in schema and database mode (contract 0160 §6): in database mode the reverse
// statements on catalogue tables run in every org database too (a statement whose object the database does not have
// is skipped), then partitions and foreign tables take their parent's names again.
func isolateRollback(ctx context.Context, db *pg.Pool, statements []string) error {
	st, err := IsolationOf(ctx, db)
	if err != nil || !st.Partitioned() {
		return err
	}
	ctx = pg.WithOrg(ctx, "")
	if st.Mode == IsolationDatabase {
		var ddl []string
		for _, s := range statements {
			for _, one := range strings.Split(s, ";\n") {
				l := strings.ToLower(strings.TrimSpace(one))
				if strings.Contains(l, "rk_") || !(strings.HasPrefix(l, "alter ") || strings.HasPrefix(l, "drop ") || strings.HasPrefix(l, "create ")) {
					continue
				}
				ddl = append(ddl, one)
			}
		}
		if len(ddl) > 0 {
			if err := eachOrgDatabase(ctx, db, func(odb *pg.Pool) error { return mirrorStatements(ctx, odb, ddl) }); err != nil {
				return err
			}
		}
	}
	return reconcileNames(ctx, db, st.Mode, nil)
}

// mirrorStatements runs statements in one transaction of odb, each skipped when its object is missing or already
// in the state it asks for.
func mirrorStatements(ctx context.Context, odb *pg.Pool, statements []string) error {
	tx, err := odb.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for i, s := range statements {
		sp := fmt.Sprintf("rk_mirror_%d", i)
		if _, err := tx.Exec(ctx, "savepoint "+sp); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, s); err != nil {
			if !pg.IsCode(err, "42P01") && !pg.IsCode(err, "42703") && !pg.IsCode(err, "42704") && !pg.IsCode(err, "42P07") && !pg.IsCode(err, "42701") {
				return fmt.Errorf("%s: %w", firstLine(s), err)
			}
			if _, err := tx.Exec(ctx, "rollback to savepoint "+sp); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// alignOrgColumns adds to the org database's tables the columns their parent in the control database has and the
// catalogue does not (an archived x_ column a restore brought back, contract 0160 §8), so the foreign tables can read
// and write every column.
func alignOrgColumns(ctx context.Context, db *pg.Pool, database string, tables []string) error {
	if len(tables) == 0 {
		return nil
	}
	odb, err := db.OpenSibling(ctx, database, 1)
	if err != nil {
		return err
	}
	defer odb.Close()
	for _, table := range tables {
		_, defs, err := columnsOf(ctx, db, table)
		if err != nil {
			return err
		}
		for _, d := range defs {
			d = strings.TrimSuffix(d, " not null")
			if _, err := odb.Exec(ctx, fmt.Sprintf("alter table %s add column if not exists %s", pg.QuoteIdent(table), d)); err != nil {
				return fmt.Errorf("%s: %w", table, err)
			}
		}
	}
	return nil
}

// DesiredTables are reg's catalogue tables as the recorded mode stores them (Tables, partitioned in schema and
// database mode): what the migrator plans against, for a preview that must plan the same steps.
func DesiredTables(ctx context.Context, q pg.Querier, reg *meta.Registry) ([]Table, error) {
	st, err := IsolationOf(ctx, q)
	if err != nil {
		return nil, err
	}
	return isolate(Tables(reg), st.Mode), nil
}
