// Package store maps models to Postgres tables: it compiles models to DDL, migrates by diffing against the
// live schema, and reads and writes records (one table r_<model> per model, r_<child> for table fields).
package store

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

//go:embed system.sql
var systemSQL string

// SystemSQL is the DDL of the kernel's own tables.
func SystemSQL() string { return systemSQL }

// TableName returns the table of a model.
func TableName(model string) string { return "r_" + model }

// SQLType maps a field type to a column type ("" for table fields, which become child tables).
func SQLType(fieldType string) string {
	switch fieldType {
	case "table", "multilink": // a multilink's values live in its join table (contract 0115 §2)
		return ""
	case "int", "rating":
		return "bigint"
	case "float", "percent":
		return "double precision"
	case "currency":
		return "numeric"
	case "money":
		return "numeric(20,4)"
	case "check":
		return "boolean"
	case "date":
		return "date"
	case "datetime":
		return "timestamptz"
	case "multiselect", "json", "daterange", "geo":
		return "jsonb"
	}
	return "text"
}

// information_schema.columns data_type for each SQL type.
var infoType = map[string]string{"bigint": "bigint", "double precision": "double precision", "numeric": "numeric", "numeric(20,4)": "numeric",
	"boolean": "boolean", "date": "date", "timestamptz": "timestamp with time zone", "jsonb": "jsonb", "text": "text",
	"smallint": "smallint", "integer": "integer"}

// Column of a table.
type Column struct {
	Name, Type string
	NotNull    bool
	Default    string
}

// Index of a table.
type Index struct {
	Name, Def string
	suffix    string // ModelTable's name suffix: Name is identName(<table>_<suffix>)
}

// Table is the desired shape of a model's table, or of a multilink field's join table (Join; Model is then "").
type Table struct {
	Name    string
	Model   string
	Child   bool
	Columns []Column
	Indexes []Index
	Key     []string // primary key columns; nil = (org_id, name)
	Join    bool     // a multilink's join table (contract 0115 §2)
	// Partition is the tenant isolation mode the table is created in (contract 0160): "" (shared) a plain table;
	// schema or database a table partitioned on org_id with a holding partition in rk_control. In database mode the
	// parent has no primary key or unique index: uniques holds those, which go to the holding partition.
	Partition string
	uniques   []Index
}

// JoinTableName is the table that holds the values of multilink field field of model (contract 0115 §2):
// r_<model>__<field>, shortened past 63 bytes like every identifier.
func JoinTableName(model, field string) string { return meta.JoinTable(model, field) }

// Multilinks are the multilink fields of m, in field order (company x_ fields included).
func Multilinks(m *meta.Model) []*meta.Field {
	var out []*meta.Field
	for _, f := range m.Fields {
		if f.Type == "multilink" {
			out = append(out, f)
		}
	}
	return out
}

// JoinTable compiles the join table of multilink field f of m (contract 0115 §2): one row per linked record, keyed on
// (org_id, parent, value), idx keeping the order the values were given in, and an index on (org_id, value) that serves
// has/has_any, the delete's referrer scan and a target's rename. Row-level security like every r_ table.
func JoinTable(m *meta.Model, f *meta.Field) Table {
	tn := JoinTableName(m.Name, f.Name)
	t := Table{Name: tn, Join: true, Key: []string{"org_id", "parent", "value"}, Columns: []Column{
		{"org_id", "text", true, ""}, {"parent", "text", true, ""}, {"value", "text", true, ""}, {"idx", "integer", true, "0"},
	}}
	name := identName(tn + "_value_idx")
	t.Indexes = []Index{{name, fmt.Sprintf("create index if not exists %s on %s (org_id, value)", pg.QuoteIdent(name), pg.QuoteIdent(tn)), "value_idx"}}
	return t
}

// identName shortens identifiers to Postgres' 63-byte limit with a stable hash suffix.
func identName(s string) string {
	if len(s) <= 63 {
		return s
	}
	h := sha256.Sum256([]byte(s))
	return s[:54] + "_" + hex.EncodeToString(h[:4])
}

// ColumnType is the column type of a field: money is numeric(20,4), its generated IDR twin is bigint
// (whole rupiah), everything else follows SQLType.
func ColumnType(f *meta.Field) string {
	if f.MoneyOf() != "" {
		return "bigint"
	}
	return SQLType(f.Type)
}

// IsColumn reports whether a field has its own column: table fields are child tables and company x_ fields
// live in the x JSONB column.
func IsColumn(f *meta.Field) bool {
	return SQLType(f.Type) != "" && !reserved[f.Name] && !strings.HasPrefix(f.Name, "x_")
}

// reserved are base columns a model field may not redefine.
var reserved = map[string]bool{"org_id": true, "name": true, "created_by": true, "created_device": true, "created_at": true, "modified_at": true, "x": true,
	"docstatus": true, "amended_from": true, "parent": true, "parent_field": true, "idx": true}

// SingleIndexSuffix names the unique index that keeps a single model to one record per organisation (contract 0112 §5):
// SingleIndex(model) is its full name.
const SingleIndexSuffix = "single_one"

// SingleIndex is the name of a single model's one-record index.
func SingleIndex(model string) string { return identName(TableName(model) + "_" + SingleIndexSuffix) }

// Tables compiles installed models into tables.
func Tables(reg *meta.Registry) []Table {
	var out []Table
	for _, m := range reg.InstalledModels() {
		if m.IsVirtual() { // contract 0157 §1: no table
			continue
		}
		out = append(out, ModelTable(m))
		if m.IsChild { // a table row holds no multilink (validator multilink_child)
			continue
		}
		for _, f := range Multilinks(m) {
			out = append(out, JoinTable(m, f))
		}
	}
	return out
}

// ModelTable compiles one model.
func ModelTable(m *meta.Model) Table {
	t := Table{Name: TableName(m.Name), Model: m.Name, Child: m.IsChild}
	col := func(name, typ string, notNull bool, def string) {
		t.Columns = append(t.Columns, Column{name, typ, notNull, def})
	}
	col("org_id", "text", true, "")
	col("name", "text", true, "")
	if m.IsChild {
		col("parent", "text", true, "")
		col("parent_field", "text", true, "")
		col("idx", "integer", true, "0")
	} else {
		// the record's incarnation (contract 0101 §1): set on insert, kept by a submit's renaming, never reused; the record
		// history is keyed on it, so a name used again is another record. No field can be called _rid (names start with
		// a letter).
		col(RIDColumn, "uuid", true, "gen_random_uuid()")
		col("created_by", "text", false, "")
		if m.NamingOn == "device" { // the paired device the record was made on (contract 0058 §6)
			col("created_device", "text", false, "")
		}
		if m.IsSubmittable {
			col("docstatus", "smallint", true, "0")
			col("amended_from", "text", false, "")
		}
	}
	col("created_at", "timestamptz", true, "now()")
	col("modified_at", "timestamptz", true, "now()")
	col("x", "jsonb", true, "'{}'")
	if m.Tree != nil && !m.IsChild { // the materialised path of a tree model (contract 0112 §2)
		col(meta.TreePath, "text", false, "")
	}
	for _, f := range m.Fields {
		if !IsColumn(f) {
			continue
		}
		col(f.Name, ColumnType(f), false, "")
	}
	tn := t.Name
	idx := func(suffix, def string) {
		name := identName(tn + "_" + suffix)
		t.Indexes = append(t.Indexes, Index{name, strings.ReplaceAll(def, "{name}", pg.QuoteIdent(name)), suffix})
	}
	if m.IsChild {
		idx("parent_idx", fmt.Sprintf("create index if not exists {name} on %s (org_id, parent)", pg.QuoteIdent(tn)))
	}
	if m.Tree != nil && !m.IsChild { // subtree queries are a prefix match on the path (contract 0112 §2)
		idx("tree_path_idx", fmt.Sprintf("create index if not exists {name} on %s (org_id, %s text_pattern_ops)", pg.QuoteIdent(tn), pg.QuoteIdent(meta.TreePath)))
	}
	if m.Single { // one record per organisation (contract 0112 §5)
		idx(SingleIndexSuffix, fmt.Sprintf("create unique index if not exists {name} on %s (org_id)", pg.QuoteIdent(tn)))
	}
	if m.IsSubmittable {
		idx("docstatus_idx", fmt.Sprintf("create index if not exists {name} on %s (org_id, docstatus)", pg.QuoteIdent(tn)))
	}
	for _, f := range m.Fields {
		if !IsColumn(f) {
			continue
		}
		q := pg.QuoteIdent(f.Name)
		if f.Unique {
			where := q + " is not null"
			if SQLType(f.Type) == "text" {
				where += " and " + q + " <> ''"
			}
			idx(f.Name+"_uniq", fmt.Sprintf("create unique index if not exists {name} on %s (org_id, %s) where %s", pg.QuoteIdent(tn), q, where))
		} else if f.Type == "link" || f.Type == "dynamic_link" || f.Index {
			idx(f.Name+"_idx", fmt.Sprintf("create index if not exists {name} on %s (org_id, %s)", pg.QuoteIdent(tn), q))
		}
	}
	return t
}

func (t Table) createSQL() string {
	var parts []string
	for _, c := range t.Columns {
		s := pg.QuoteIdent(c.Name) + " " + c.Type
		if c.NotNull {
			s += " not null"
		}
		if c.Default != "" {
			s += " default " + c.Default
		}
		parts = append(parts, s)
	}
	key := t.Key
	if key == nil {
		key = []string{"org_id", "name"}
	}
	qk := make([]string, len(key))
	for i, k := range key {
		qk[i] = pg.QuoteIdent(k)
	}
	if t.Partition != IsolationDatabase {
		parts = append(parts, "primary key ("+strings.Join(qk, ", ")+")")
	}
	sql := fmt.Sprintf("create table %s (\n  %s\n)", pg.QuoteIdent(t.Name), strings.Join(parts, ",\n  "))
	if t.Partition != "" {
		sql += " partition by list (org_id)"
	}
	return sql
}

// Live is the introspected schema of r_ tables and soft-deleted _del_ tables.
type Live struct {
	Columns map[string]map[string]string // table → column → information_schema data_type
	Types   map[string]map[string]string // table → column → full SQL type (format_type), when introspected
	// Indexes are the live indexes of r_ tables, without those on soft-deleted (_del_) columns.
	Indexes map[string]bool
	// TableIndexes are every index of an r_ table with its key columns (table → index → columns); soft deletes
	// rename them along with their table or column.
	TableIndexes map[string]map[string][]string
	// RLS is table → row-level security enabled and forced with policy rk_org (contract 0010 §4). Introspect
	// always sets it; when it is nil (a hand-built Live) no row-level security steps are planned for existing
	// tables.
	RLS map[string]bool
}

// Introspect reads the live r_ tables (and soft-deleted _del_ tables).
func Introspect(ctx context.Context, q pg.Querier) (*Live, error) {
	l := &Live{Columns: map[string]map[string]string{}, Types: map[string]map[string]string{}, Indexes: map[string]bool{},
		TableIndexes: map[string]map[string][]string{}, RLS: map[string]bool{}}
	res, err := q.Query(ctx, `select table_name, column_name, data_type from information_schema.columns
		where table_schema = current_schema() and (table_name like 'r\_%' or table_name like '\_del\_%')`)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		t, c, dt := r[0].(string), r[1].(string), r[2].(string)
		if l.Columns[t] == nil {
			l.Columns[t] = map[string]string{}
		}
		l.Columns[t][c] = dt
	}
	res, err = q.Query(ctx, `select c.relname, a.attname, format_type(a.atttypid, a.atttypmod)
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = current_schema() and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
		and (c.relname like 'r\_%' or c.relname like '\_del\_%')`)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		t, c, ft := r[0].(string), r[1].(string), r[2].(string)
		if l.Types[t] == nil {
			l.Types[t] = map[string]string{}
		}
		l.Types[t][c] = ft
	}
	res, err = q.Query(ctx, `select t.relname, i.relname, coalesce(string_agg(a.attname::text, ',' order by a.attnum), '')
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class t on t.oid = x.indrelid
		join pg_namespace n on n.oid = t.relnamespace
		left join pg_attribute a on a.attrelid = t.oid and a.attnum = any(x.indkey) and a.attnum > 0
		where n.nspname = current_schema() and t.relname like 'r\_%'
		group by t.relname, i.relname`)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		t, ix, cols := r[0].(string), r[1].(string), strings.Split(r[2].(string), ",")
		if l.TableIndexes[t] == nil {
			l.TableIndexes[t] = map[string][]string{}
		}
		l.TableIndexes[t][ix] = cols
		// an index on a soft-deleted column does not serve the model: a returning column gets its own
		onDeleted := false
		for _, c := range cols {
			onDeleted = onDeleted || strings.HasPrefix(c, softDeletePrefix)
		}
		if !onDeleted {
			l.Indexes[ix] = true
		}
	}
	res, err = q.Query(ctx, `select c.relname, c.relrowsecurity and c.relforcerowsecurity and exists (select 1 from pg_policies p
		where p.schemaname = n.nspname and p.tablename = c.relname and p.policyname = 'rk_org')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = current_schema() and c.relkind in ('r', 'p') and c.relname like 'r\_%'`)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		if ok, _ := r[1].(bool); ok {
			l.RLS[r[0].(string)] = true
		}
	}
	return l, nil
}

// Step is one planned DDL statement with its risk and the statement that undoes it ("" when it cannot be undone).
type Step struct {
	SQL         string `json:"sql"`
	Reverse     string `json:"reverse"`
	Risk        string `json:"risk"` // low | medium | high
	Destructive bool   `json:"destructive"`
}

// Risk levels of a step.
const (
	RiskLow    = "low"
	RiskMedium = "medium"
	RiskHigh   = "high"
)

var riskRank = map[string]int{RiskLow: 0, RiskMedium: 1, RiskHigh: 2}

// HighestRisk returns the highest risk of the steps ("low" when there are none).
func HighestRisk(steps []Step) string {
	r := RiskLow
	for _, s := range steps {
		if riskRank[s.Risk] > riskRank[r] {
			r = s.Risk
		}
	}
	return r
}

// widening retypes keep every value (information_schema data_type before → after).
var widening = map[[2]string]bool{
	{"integer", "bigint"}: true, {"smallint", "integer"}: true, {"smallint", "bigint"}: true,
	{"character varying", "text"}: true,
}

// softDeletePrefix marks a column or table the model no longer has; it is dropped after softDeleteDays.
const (
	softDeletePrefix = "_del_"
	softDeleteDays   = 30
)

// softDeleteName is the name a column or table gets when it is soft-deleted on day now (max 63 bytes).
func softDeleteName(name string, now time.Time) string {
	return identName(softDeletePrefix + now.Format("20060102") + "_" + name)
}

// softDeletedOn returns the day a _del_<YYYYMMDD>_ name was soft-deleted.
func softDeletedOn(name string) (time.Time, bool) {
	if !strings.HasPrefix(name, softDeletePrefix) || len(name) < 15 || name[13] != '_' {
		return time.Time{}, false
	}
	d, err := time.Parse("20060102", name[5:13])
	return d, err == nil
}

// expired reports whether a soft-deleted name is more than softDeleteDays calendar days old at now (dates are
// compared in now's zone, the zone softDeleteName formats them in).
func expired(name string, now time.Time) bool {
	d, ok := softDeletedOn(name)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return ok && today.Sub(d) > softDeleteDays*24*time.Hour
}

// PlanSteps diffs desired tables against the live schema. New tables, columns and indexes are low risk;
// widening retypes are medium; other retypes are high and destructive. With allowDestructive, columns and
// tables the model no longer has are soft-deleted (renamed to _del_<YYYYMMDD>_<name>) and soft-deleted ones
// older than 30 days are dropped; without it they are reported as notes.
// Every model table gets row-level security (policy rk_org): a new table in its create step, an existing
// table without it in a low-risk step of its own that rolls back to no row-level security.
// Tables in keep (the detached units' r_<model> tables, KeepTables) and their soft-deleted twins are never renamed
// or dropped, whatever allowDestructive says (contract 0004 §7); a note says so.
func PlanSteps(desired []Table, live *Live, now time.Time, allowDestructive bool, keep map[string]bool) (steps []Step, notes []string) {
	add := func(sql, reverse, risk string, destructive bool) {
		steps = append(steps, Step{SQL: sql, Reverse: reverse, Risk: risk, Destructive: destructive})
	}
	// renameIndexes soft-deletes the indexes of table that match keep (sorted by name), so a returning table or
	// column gets fresh indexes instead of finding the old names taken
	renameIndexes := func(table string, keep func(cols []string) bool) {
		ixs := live.TableIndexes[table]
		names := make([]string, 0, len(ixs))
		for ix, cols := range ixs {
			if !strings.HasPrefix(ix, softDeletePrefix) && keep(cols) {
				names = append(names, ix)
			}
		}
		sort.Strings(names)
		for _, ix := range names {
			from, to := pg.QuoteIdent(ix), pg.QuoteIdent(softDeleteName(ix, now))
			add(fmt.Sprintf("alter index %s rename to %s", from, to), fmt.Sprintf("alter index %s rename to %s", to, from), RiskHigh, true)
		}
	}
	wanted := map[string]bool{}
	for _, t := range desired {
		wanted[t.Name] = true
		tq := pg.QuoteIdent(t.Name)
		cols, exists := live.Columns[t.Name]
		if !exists {
			// a new table gets its row-level security in the same step; dropping the table undoes both
			if t.Partition != "" {
				add(t.partitionedCreate(), "drop table "+tq, RiskLow, false)
			} else {
				add(t.createSQL()+";\n"+strings.Join(t.rlsSQL(), ";\n"), "drop table "+tq, RiskLow, false)
			}
		} else {
			if live.RLS != nil && !live.RLS[t.Name] {
				add(strings.Join(t.rlsSQL(), ";\n"), strings.Join(t.rlsReverseSQL(), ";\n"), RiskLow, false)
			}
			want := map[string]bool{}
			for _, c := range t.Columns {
				want[c.Name] = true
				cq := pg.QuoteIdent(c.Name)
				dt, ok := cols[c.Name]
				if !ok && c.Name == RIDColumn {
					// online (contract 0101 §1a): a volatile default would rewrite the table under an exclusive lock, so
					// the column comes nullable with the default for new rows only; BackfillRIDs fills the old rows in
					// batches outside this transaction and then makes it not null
					add(fmt.Sprintf("alter table %s add column %s %s;\nalter table %s alter column %s set default %s", tq, cq, c.Type, tq, cq, c.Default),
						fmt.Sprintf("alter table %s drop column %s", tq, cq), RiskMedium, false)
					notes = append(notes, fmt.Sprintf("%s gets a record uid (%s): existing rows are filled in the background, in batches", t.Name, RIDColumn))
					continue
				}
				if !ok {
					s := fmt.Sprintf("alter table %s add column %s %s", tq, cq, c.Type)
					if c.Default != "" {
						s += " default " + c.Default
					}
					if c.NotNull && c.Default != "" {
						s += " not null"
					}
					add(s, fmt.Sprintf("alter table %s drop column %s", tq, cq), RiskLow, false)
				} else if infoType[c.Type] != "" && infoType[c.Type] != dt {
					old := dt
					if ft := live.Types[t.Name][c.Name]; ft != "" {
						old = ft
					}
					alter := fmt.Sprintf("alter table %s alter column %s type ", tq, cq)
					if widening[[2]string{dt, infoType[c.Type]}] {
						add(alter+c.Type, alter+old, RiskMedium, false)
					} else {
						add(alter+c.Type+" using "+cq+"::"+c.Type, alter+old+" using "+cq+"::"+old, RiskHigh, true)
						if !allowDestructive {
							notes = append(notes, fmt.Sprintf("%s.%s is %s in the database but %s in the model; retyping it may lose data and needs --allow-destructive", t.Name, c.Name, dt, c.Type))
						}
					}
				}
			}
			var extra []string
			for c := range cols {
				if !want[c] {
					extra = append(extra, c)
				}
			}
			sort.Strings(extra)
			for _, c := range extra {
				cq := pg.QuoteIdent(c)
				switch {
				case strings.HasPrefix(c, softDeletePrefix):
					if allowDestructive && expired(c, now) {
						add(fmt.Sprintf("alter table %s drop column %s", tq, cq), "", RiskHigh, true)
					}
				case allowDestructive:
					del := pg.QuoteIdent(softDeleteName(c, now))
					add(fmt.Sprintf("alter table %s rename column %s to %s", tq, cq, del),
						fmt.Sprintf("alter table %s rename column %s to %s", tq, del, cq), RiskHigh, true)
					renameIndexes(t.Name, func(cols []string) bool { return slices.Contains(cols, c) })
				default:
					notes = append(notes, fmt.Sprintf("%s.%s is no longer in the model; the column and its data are kept", t.Name, c))
				}
			}
		}
		for _, ix := range t.Indexes {
			if !live.Indexes[ix.Name] {
				add(ix.Def, "drop index if exists "+pg.QuoteIdent(ix.Name), RiskLow, false)
			}
		}
	}
	var gone []string
	for t := range live.Columns {
		if !wanted[t] {
			gone = append(gone, t)
		}
	}
	sort.Strings(gone)
	for _, t := range gone {
		tq := pg.QuoteIdent(t)
		if kept := keptTable(t, keep); kept != "" {
			if !strings.HasPrefix(t, softDeletePrefix) || (allowDestructive && expired(t, now)) {
				notes = append(notes, fmt.Sprintf("%s belongs to a detached unit (%s); the table and its data are kept", t, kept))
			}
			continue
		}
		switch {
		case strings.HasPrefix(t, softDeletePrefix):
			if allowDestructive && expired(t, now) {
				add("drop table "+tq, "", RiskHigh, true)
			}
		case allowDestructive:
			del := pg.QuoteIdent(softDeleteName(t, now))
			add(fmt.Sprintf("alter table %s rename to %s", tq, del), fmt.Sprintf("alter table %s rename to %s", del, tq), RiskHigh, true)
			renameIndexes(t, func([]string) bool { return true })
		default:
			notes = append(notes, fmt.Sprintf("%s is no longer in the model; the table and its data are kept", t))
		}
	}
	return steps, notes
}

// keptTable returns the kept table that table is, or is a soft-deleted twin of (_del_<YYYYMMDD>_<kept>, shortened
// by identName when long), or "".
func keptTable(table string, keep map[string]bool) string {
	if k := keptBase(table, keep); k != "" {
		return k
	}
	if _, ok := softDeletedOn(table); !ok {
		return ""
	}
	prefix, rest := table[:14], table[14:]
	if k := keptBase(rest, keep); k != "" {
		return k
	}
	if len(table) == 63 {
		for k := range keep {
			if identName(prefix+k) == table {
				return k
			}
		}
	}
	return ""
}

// keptBase returns the kept table that table is, or whose multilink join table it is (r_<model>__<field>, contract 0115
// §2: a kept model keeps its join tables), or "".
func keptBase(table string, keep map[string]bool) string {
	if keep[table] {
		return table
	}
	if strings.HasPrefix(table, "r_") {
		for _, k := range SortedKeys(keep) {
			if strings.HasPrefix(table, k+"__") {
				return k
			}
		}
	}
	return ""
}

// KeepTables is the set of r_<model> tables never renamed or dropped (contract 0004 §7): the models of the detached
// units and of every package unit the lock still names that is not installed (dropped from config.rk without an
// uninstall), without any table an installed model also has.
func KeepTables(reg *meta.Registry) map[string]bool {
	installed := map[string]bool{}
	for _, t := range Tables(reg) {
		installed[t.Name] = true
	}
	out := map[string]bool{}
	for m := range reg.DetachedModels() {
		if t := TableName(m); !installed[t] {
			out[t] = true
		}
	}
	for _, a := range reg.Apps {
		if a.Detached || !reg.IsPackage(a.Name) || reg.IsInstalled(a.Name) {
			continue
		}
		for _, m := range a.Models {
			if t := TableName(m); !installed[t] {
				out[t] = true
			}
		}
	}
	return out
}

// Plan returns the statements of PlanSteps (without soft deletes or drops) and its notes.
func Plan(desired []Table, live *Live) (stmts, notes []string) {
	steps, notes := PlanSteps(desired, live, time.Now(), false, nil)
	for _, s := range steps {
		stmts = append(stmts, s.SQL)
	}
	return stmts, notes
}

// rlsSQL limits rows to the connection's org (rangka.org, see pg.WithOrg); owners are bound too (force).
// It is idempotent, so it also repairs a table with only part of it in place.
func (t Table) rlsSQL() []string { return RLSStatements(t.Name) }

// RLSStatements are the idempotent statements that put row-level security (policy rk_org on org_id) on a
// model table; restore uses them for archived tables the models no longer have.
func RLSStatements(table string) []string {
	q := pg.QuoteIdent(table)
	return []string{
		"alter table " + q + " enable row level security",
		"alter table " + q + " force row level security",
		"drop policy if exists rk_org on " + q,
		"create policy rk_org on " + q + " using (rk_org_ok(org_id)) with check (rk_org_ok(org_id))",
	}
}

// rlsReverseSQL undoes rlsSQL (a rollback); it keeps every row.
func (t Table) rlsReverseSQL() []string {
	q := pg.QuoteIdent(t.Name)
	return []string{
		"drop policy if exists rk_org on " + q,
		"alter table " + q + " no force row level security",
		"alter table " + q + " disable row level security",
	}
}

// FileHash is the hash stored in rk_meta_files.
func FileHash(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// MigrateResult reports what a migration did.
type MigrateResult struct {
	Statements []string `json:"statements"`
	Steps      []Step   `json:"steps"`
	Risk       string   `json:"risk"`              // highest risk of Steps and Refused
	Refused    []Step   `json:"refused,omitempty"` // destructive steps not allowed; nothing was applied
	Notes      []string `json:"notes"`
	Files      int      `json:"files"`
	Changed    []string `json:"changed_files"`
	// Patches are the data patches (contract 0134): pending ones in a dry run (Ran false), the ones run otherwise,
	// and a rehearsal's findings
	Patches []PatchRun `json:"patches,omitempty"`
}

// ErrDestructive is returned (wrapped) when a plan has destructive steps and they are not allowed.
var ErrDestructive = errors.New("destructive migration steps need --allow-destructive")

// MigrateOpts configures MigrateWith.
type MigrateOpts struct {
	DryRun, AllowDestructive bool
	Source                   string
	Now                      func() time.Time                              // default time.Now
	Before                   func(ctx context.Context, steps []Step) error // runs before any statement is applied
	// SubmittedNotes counts the submitted documents of tables no longer in the model (submittedLeftNotes): asked by
	// `rangka migrate` and once by `serve` at boot, not by a change set's reload, a restore or a cold start, which
	// would pay the count and drop the notes (audit 14 Nov N1)
	SubmittedNotes bool
	// Keep are extra tables never renamed or dropped; MigrateWith always adds KeepTables(reg), the detached units'
	// tables (contract 0004 §7)
	Keep map[string]bool
	// Rehearse runs the whole migration, data patches included, in one transaction that is always rolled back
	// (contract 0134 §5): refused destructive steps are left out instead of failing it, Before is not called, each
	// patch runs twice (Idempotent) and a failing patch is reported in its PatchRun and as a *PatchError.
	Rehearse bool
	// PatchOrgs limits the orgs whose data patches run (or are listed) to these; nil means every seeded org
	PatchOrgs []string
	// Isolation is the tenant isolation mode the caller asks for (RequestedIsolation: serve and rangka migrate);
	// "" uses the recorded mode. The first migration of a database records it (contract 0160 §2).
	Isolation string
}

// Migrate creates kernel tables, applies the model diff in one transaction and records file hashes.
func Migrate(ctx context.Context, db *pg.Pool, reg *meta.Registry, dryRun bool, source string) (*MigrateResult, error) {
	return MigrateWith(ctx, db, reg, MigrateOpts{DryRun: dryRun, Source: source})
}

// MigrateWith plans the model diff as steps, refuses destructive steps unless allowed, and applies the rest in
// one transaction, recording them with their reverses in rk_migrations. The installed package units' pending data
// steps (contract 0004 §6.4) run in the same transaction and are recorded in rk_package_steps: renames before the
// model diff, which is planned as if they had run, and copies after it. The detached units' tables are kept. The
// pending data patches of every seeded org (contract 0134) run in the same transaction after the copies and before
// the destructive steps, and are recorded in rk_data_patches; a failing one rolls everything back.
func MigrateWith(ctx context.Context, db *pg.Pool, reg *meta.Registry, o MigrateOpts) (*MigrateResult, error) {
	return migrate(ctx, db, reg, Tables(reg), o)
}

func migrate(ctx context.Context, db *pg.Pool, reg *meta.Registry, desired []Table, o MigrateOpts) (*MigrateResult, error) {
	q, done, err := kernelTables(ctx, db, o.DryRun || o.Rehearse)
	if err != nil {
		return nil, err
	}
	defer done()
	if o.Rehearse { // contract 0134 §5: a rehearsal never waits long on the live tables
		if _, err := q.Exec(ctx, "set local lock_timeout = '5s'; set local statement_timeout = '60s'"); err != nil {
			return nil, err
		}
	}
	iso, isoNote, err := settleIsolation(ctx, q, o.Isolation)
	if err != nil {
		return nil, err
	}
	desired = isolate(desired, iso.Mode)
	if iso.Partitioned() && !o.DryRun && !o.Rehearse {
		// a table renamed outside the migrator leaves its partitions under the old name: free the names first
		if err := reconcileNames(ctx, db, iso.Mode, nil); err != nil {
			return nil, fmt.Errorf("isolation: %w", err)
		}
	}
	live, err := Introspect(ctx, q)
	if err != nil {
		return nil, err
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	keep := KeepTables(reg)
	for t := range o.Keep {
		keep[t] = true
	}
	renames, copies, err := planDataSteps(ctx, q, reg, live, desired, nil)
	if err != nil {
		return nil, err
	}
	planned, notes := PlanSteps(desired, live, now(), o.AllowDestructive, keep)
	if isoNote != "" {
		notes = append(notes, isoNote)
	}
	if o.SubmittedNotes {
		// counted on the pool, not q: a count that fails in a dry run's transaction would abort it (audit N4); a
		// table a rename step moves is no longer in live, so it is not counted as left
		notes = append(notes, submittedLeftNotes(ctx, db, desired, live)...)
	}
	// order: renames, the additive model diff, then copies (their target columns exist and their sources are not
	// soft-deleted yet), then the destructive model diff
	var steps []Step
	for _, p := range renames {
		if p.Step.SQL != "" {
			steps = append(steps, p.migrationStep())
		}
	}
	var destructive []Step
	for _, s := range planned {
		if s.Destructive {
			destructive = append(destructive, s)
		} else {
			steps = append(steps, s)
		}
	}
	nPre := len(steps)
	for _, p := range copies {
		if p.Step.SQL != "" {
			steps = append(steps, p.migrationStep())
		}
	}
	nCopy := len(steps) - nPre
	steps = append(steps, destructive...)
	res := &MigrateResult{Notes: notes, Risk: HighestRisk(steps)}
	for _, s := range steps {
		if s.Destructive && !o.AllowDestructive {
			res.Refused = append(res.Refused, s)
			continue
		}
		res.Steps = append(res.Steps, s)
		res.Statements = append(res.Statements, s.SQL)
	}
	old := map[string]string{}
	if r, err := q.Query(ctx, "select path, hash from rk_meta_files"); err == nil {
		for _, row := range r.Rows {
			old[row[0].(string)] = row[1].(string)
		}
	}
	paths := sortedDocPaths(reg)
	for _, p := range paths {
		if old[p] != FileHash(reg.Docs[p].Text) {
			res.Changed = append(res.Changed, p)
		}
	}
	res.Files = len(paths)
	if len(res.Refused) > 0 && !o.Rehearse {
		return res, refusal(res.Refused, "rangka migrate --dry-run --allow-destructive", "rangka migrate --allow-destructive")
	}
	orgs, err := PatchOrgs(ctx, q, o.PatchOrgs)
	if err != nil {
		return nil, err
	}
	pending, err := PendingPatches(ctx, q, reg, orgs)
	if err != nil {
		return nil, err
	}
	if o.DryRun && !o.Rehearse {
		for _, p := range pending {
			res.Patches = append(res.Patches, p.plan())
		}
		return res, nil
	}
	// the production backup comes first when anything is to run, patches included (contract 0134 §2)
	if o.Before != nil && !o.Rehearse && (len(res.Steps) > 0 || len(pending) > 0) {
		before := res.Steps
		for _, p := range pending {
			before = append(slices.Clip(before), Step{SQL: fmt.Sprintf("-- data patch %s/%s in %s", p.Patch.Unit, p.Patch.Name, p.Org), Risk: RiskMedium})
		}
		if err := o.Before(ctx, before); err != nil {
			return nil, fmt.Errorf("before migrate: %w", err)
		}
	}
	if iso.Mode == IsolationDatabase && !o.Rehearse {
		// contract 0160 §6: the org databases get the renames and the additive steps first, so a backfill, a copy or a
		// patch below can write a new column through the foreign tables
		var renameSQL []string
		for _, p := range renames {
			if p.Step.SQL != "" {
				renameSQL = append(renameSQL, p.Step.SQL)
			}
		}
		if err := eachOrgDatabase(ctx, db, func(odb *pg.Pool) error { return migrateOrgDatabase(ctx, odb, reg, renameSQL, false, o.Keep) }); err != nil {
			return nil, err
		}
	}
	var tx *pg.Tx
	if o.Rehearse {
		tx = q.(*pg.Tx) // the dry run's transaction, rolled back by done
	} else {
		if tx, err = db.Begin(ctx); err != nil {
			return nil, err
		}
		defer tx.Rollback(ctx)
	}
	// the field backfill runs after the additive steps and before the copies, so a compute does not overwrite the
	// copied values; the data patches run after the copies; the destructive steps run last (nothing before nPre is
	// ever refused)
	pre, copied, post := res.Steps[:nPre], res.Steps[nPre:nPre+nCopy], res.Steps[nPre+nCopy:]
	for _, s := range pre {
		if _, err := tx.Exec(ctx, s.SQL); err != nil {
			return nil, fmt.Errorf("%s: %w", firstLine(s.SQL), err)
		}
		for _, b := range backfills {
			if b.after(s.SQL) && b.ready(desired) {
				if _, err := tx.Exec(ctx, b.sql); err != nil {
					return nil, fmt.Errorf("backfill %s.%s: %w", b.table, b.column, err)
				}
			}
		}
	}
	if err := backfillFields(ctx, tx, reg, desired, res.Steps); err != nil {
		return nil, err
	}
	if err := RepathTrees(ctx, tx, reg); err != nil { // contract 0112 §2: paths follow the parent links
		return nil, err
	}
	for _, s := range copied {
		if _, err := tx.Exec(ctx, s.SQL); err != nil {
			return nil, fmt.Errorf("%s: %w", firstLine(s.SQL), err)
		}
	}
	runs, perr := runPatches(ctx, db, tx, reg, pending, o.Rehearse)
	res.Patches = runs
	if perr != nil {
		if o.Rehearse {
			return res, perr
		}
		return nil, perr
	}
	for _, s := range post {
		if _, err := tx.Exec(ctx, s.SQL); err != nil {
			return nil, fmt.Errorf("%s: %w", firstLine(s.SQL), err)
		}
	}
	for _, p := range append(renames, copies...) {
		if err := p.record(ctx, tx); err != nil {
			return nil, fmt.Errorf("record data step %s %s: %w", p.Unit, p.PendingStep.Step.ID, err)
		}
	}
	if len(res.Steps) > 0 {
		if _, err := tx.Query(ctx, "insert into rk_migrations (source, statements, steps, risk) values ($1, $2, $3, $4)",
			o.Source, pg.Array(res.Statements), pg.JSON{V: res.Steps}, HighestRisk(res.Steps)); err != nil {
			return nil, err
		}
	}
	for _, p := range paths {
		d := reg.Docs[p]
		if _, err := tx.Query(ctx, `insert into rk_meta_files (path, kind, hash) values ($1, $2, $3)
			on conflict (path) do update set kind = excluded.kind, hash = excluded.hash,
			applied_at = case when rk_meta_files.hash = excluded.hash then rk_meta_files.applied_at else now() end`, p, d.Kind(), FileHash(d.Text)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Query(ctx, "delete from rk_meta_files where not (path = any($1))", pg.Array(paths)); err != nil {
		return nil, err
	}
	if o.Rehearse {
		return res, nil // done rolls it back
	}
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	if iso.Mode == IsolationDatabase && o.AllowDestructive {
		// the destructive steps reach the org databases once the control database no longer uses what they drop
		if err := eachOrgDatabase(ctx, db, func(odb *pg.Pool) error { return migrateOrgDatabase(ctx, odb, reg, nil, true, o.Keep) }); err != nil {
			return res, fmt.Errorf("isolation: %w", err)
		}
	}
	if err := ReconcileIsolation(ctx, db, reg); err != nil {
		return res, fmt.Errorf("isolation: %w", err)
	}
	return res, nil
}

// backfill fills a kernel-written column from existing records in the migration's transaction, right after the
// step that adds the column, so a site that upgrades gets the values its old records imply (a field the stock
// hooks write would otherwise stay empty until each record is next written).
type backfill struct {
	table, column string
	needs         map[string][]string // other tables and columns the statement reads
	sql           string
}

func (b backfill) after(stepSQL string) bool {
	return strings.HasPrefix(stepSQL, fmt.Sprintf("alter table %s add column %s ", pg.QuoteIdent(b.table), pg.QuoteIdent(b.column)))
}

func (b backfill) ready(desired []Table) bool {
	for t, cols := range b.needs {
		var tab *Table
		for i := range desired {
			if desired[i].Name == t {
				tab = &desired[i]
			}
		}
		if tab == nil {
			return false
		}
		for _, c := range cols {
			found := false
			for _, col := range tab.Columns {
				found = found || col.Name == c
			}
			if !found {
				return false
			}
		}
	}
	return true
}

var backfills = []backfill{{
	// stock_balance.last_sale_date: the latest sale move of the balance whose document has no reversal move for the
	// same outlet and item (as stock.post_moves derives it, kernel/internal/engine/stock.go lastSaleDate).
	table: "r_stock_balance", column: "last_sale_date",
	needs: map[string][]string{"r_stock_move": {"outlet", "item", "reason", "voucher_type", "voucher", "posting_date"}},
	sql: `update r_stock_balance b set last_sale_date = x.d
from (select m.org_id, m.outlet, m.item, max(m.posting_date) as d from r_stock_move m
      where m.reason = 'sale' and not exists (select 1 from r_stock_move r where r.org_id = m.org_id and r.reason = 'reversal'
            and r.voucher_type = m.voucher_type and r.voucher = m.voucher and r.outlet = m.outlet and r.item = m.item)
      group by m.org_id, m.outlet, m.item) x
where b.org_id = x.org_id and b.outlet = x.outlet and b.item = x.item`,
}}

// FieldBackfill fills, for the records already in a model's table, the given fields whose columns this migration
// added (contract: a field's compute, or its literal default for rows that are NULL). It runs in the migration's
// transaction after every step, so all columns exist, and returns an error (nothing is applied) when the values
// would break a unique field. The engine sets it; without it new columns stay empty as before.
var FieldBackfill func(ctx context.Context, q pg.Querier, reg *meta.Registry, fields map[string][]*meta.Field) error

// volatileRe matches what makes an expression's value depend on when, by whom or under which company settings it
// is evaluated: today(), now() (with or without spaces) and the user, org and tax globals.
var volatileRe = regexp.MustCompile(`\b(today|now)\s*\(|\b(user|org|tax)\s*\.`)

// Volatile reports an expression whose value depends on when or by whom it is evaluated: backfilling it at upgrade
// time would give every old record the upgrade's value.
func Volatile(expr string) bool { return volatileRe.MatchString(expr) }

// backfillFields gives the fields whose column a step added (alter table … add column) to FieldBackfill: a
// compute that does not read the clock, or a default (non-compute) that does not. Tables new in this migration
// have no old rows and are skipped.
func backfillFields(ctx context.Context, q pg.Querier, reg *meta.Registry, desired []Table, steps []Step) error {
	if FieldBackfill == nil {
		return nil
	}
	added := map[string]map[string]bool{}
	var order []string
	for _, s := range steps {
		for _, t := range desired {
			prefix := fmt.Sprintf("alter table %s add column ", pg.QuoteIdent(t.Name))
			if !strings.HasPrefix(s.SQL, prefix) {
				continue
			}
			for _, c := range t.Columns {
				if strings.HasPrefix(s.SQL, prefix+pg.QuoteIdent(c.Name)+" ") {
					if added[t.Model] == nil {
						added[t.Model] = map[string]bool{}
						order = append(order, t.Model)
					}
					added[t.Model][c.Name] = true
				}
			}
		}
	}
	byModel := map[string][]*meta.Field{}
	for _, name := range order {
		m := reg.Models[name]
		if m == nil {
			continue
		}
		var fields []*meta.Field
		for _, f := range m.Fields {
			if !added[name][f.Name] || !IsColumn(f) {
				continue
			}
			switch {
			case f.Compute != "" && !Volatile(f.Compute):
				fields = append(fields, f)
			case f.Compute == "" && f.Default != "" && !Volatile(f.Default):
				fields = append(fields, f)
			}
		}
		// the IDR twin of a money field that is filled (only then: a twin with an empty amount breaks 0013)
		for _, f := range m.Fields {
			if f.MoneyOf() == "" || !added[name][f.Name] {
				continue
			}
			for _, x := range fields {
				if x.Name == f.MoneyOf() {
					fields = append(fields, f)
					break
				}
			}
		}
		if len(fields) > 0 {
			byModel[name] = fields
		}
	}
	if len(byModel) == 0 {
		return nil
	}
	if err := FieldBackfill(ctx, q, reg, byModel); err != nil {
		return fmt.Errorf("backfill: %w", err)
	}
	return nil
}

// WriteColumns writes the given fields of one stored record (or child row) as they are in r, without touching
// modified_at or the document's state (backfill on migrate).
func WriteColumns(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string, fields []*meta.Field, r Record) error {
	var sets []string
	args := []any{org, name}
	for _, f := range fields {
		args = append(args, sqlValue(f, r[f.Name]))
		sets = append(sets, fmt.Sprintf("%s = $%d", pg.QuoteIdent(f.Name), len(args)))
	}
	if len(sets) == 0 {
		return nil
	}
	_, err := q.Query(ctx, fmt.Sprintf("update %s set %s where org_id = $1 and name = $2", pg.QuoteIdent(TableName(m.Name)), strings.Join(sets, ", ")), args...)
	return err
}

// kernelTables creates the kernel tables. On a dry run it does so in a transaction that done rolls back, so a
// dry run changes nothing even on an empty database; q reads through that transaction.
func kernelTables(ctx context.Context, db *pg.Pool, dryRun bool) (q pg.Querier, done func(), err error) {
	if !dryRun {
		if _, err := db.Exec(ctx, systemSQL); err != nil {
			return nil, nil, fmt.Errorf("kernel tables: %w", err)
		}
		return db, func() {}, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	done = func() { tx.Rollback(ctx) }
	if _, err := tx.Exec(ctx, systemSQL); err != nil {
		done()
		return nil, nil, fmt.Errorf("kernel tables: %w", err)
	}
	return tx, done, nil
}

// refusal is the ErrDestructive error for refused steps: it names them and the operator commands to run.
func refusal(refused []Step, review, run string) error {
	var what []string
	for _, s := range refused {
		what = append(what, firstLine(s.SQL))
	}
	return fmt.Errorf("refused %d destructive step(s), nothing applied: %s; review with `%s`, then run `%s`: %w",
		len(refused), strings.Join(what, "; "), review, run, ErrDestructive)
}

// ErrIrreversible is returned (wrapped) when a migration to roll back has a step without a reverse.
var ErrIrreversible = errors.New("migration cannot be rolled back")

// RollbackOpts configures Rollback.
type RollbackOpts struct {
	N                        int // how many of the latest migrations to undo
	DryRun, AllowDestructive bool
	Before                   func(ctx context.Context, steps []Step) error // runs before any statement is applied
	// Keep are tables a rollback never drops: the detached units' tables (KeepTables, contract 0004 §7)
	Keep map[string]bool
}

// RollbackResult reports what a rollback did.
type RollbackResult struct {
	Migrations []int64  `json:"migrations"` // rk_migrations ids, newest first
	Statements []string `json:"statements"`
	Steps      []Step   `json:"steps"`             // the reverse steps, in the order they run
	Refused    []Step   `json:"refused,omitempty"` // destructive reverse steps not allowed; nothing was applied
}

// dropsKept returns the kept table (or soft-deleted twin of one) a statement of sql drops, or drops a column of, or "".
func dropsKept(sql string, keep map[string]bool) string {
	if len(keep) == 0 {
		return ""
	}
	for _, stmt := range strings.Split(sql, ";\n") {
		stmt = strings.TrimSpace(stmt)
		var rest string
		if r, ok := strings.CutPrefix(stmt, "drop table "); ok {
			rest = r
		} else if r, ok := strings.CutPrefix(stmt, "alter table "); ok && strings.Contains(r, " drop column ") {
			rest = strings.TrimPrefix(r, "only ")
		} else {
			continue
		}
		rest = strings.TrimPrefix(rest, "if exists ")
		rest = strings.TrimPrefix(rest, "only ")
		name := strings.ReplaceAll(strings.Trim(strings.Fields(rest + " ")[0], `"`), `""`, `"`)
		if keptTable(name, keep) != "" {
			return name
		}
	}
	return ""
}

// dropsData reports whether a statement drops a table or a column.
func dropsData(sql string) bool {
	return strings.HasPrefix(sql, "drop table ") || strings.Contains(sql, " drop column ")
}

// Rollback undoes the last N migrations that are not rolled back yet, newest first, by running the recorded
// reverse of each step in reverse order in one transaction, and marks them rolled_back_at. Nothing runs when
// any step has no reverse (ErrIrreversible), or when a reverse is destructive (it drops a table or column, or
// undoes a destructive step) and AllowDestructive is not set (ErrDestructive). Rolling back does not change
// the models: the next migrate plans the same steps again unless the models are reverted too.
func Rollback(ctx context.Context, db *pg.Pool, o RollbackOpts) (*RollbackResult, error) {
	if o.N < 1 {
		return nil, fmt.Errorf("rollback: n must be at least 1")
	}
	q, done, err := kernelTables(ctx, db, o.DryRun)
	if err != nil {
		return nil, err
	}
	defer done()
	res, err := planRollback(ctx, q, o, false)
	if err != nil || o.DryRun {
		return res, err
	}
	if o.Before != nil {
		if err := o.Before(ctx, res.Steps); err != nil {
			return nil, fmt.Errorf("before rollback: %w", err)
		}
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// re-plan under a row lock so a concurrent migrate or rollback cannot change what is undone
	again, err := planRollback(ctx, tx, o, true)
	if err != nil {
		return nil, err
	}
	if !equalIDs(again.Migrations, res.Migrations) {
		return nil, fmt.Errorf("rollback: the migration log changed while preparing the rollback; try again")
	}
	for _, s := range res.Statements {
		if _, err := tx.Exec(ctx, s); err != nil {
			return nil, fmt.Errorf("%s: %w", firstLine(s), err)
		}
	}
	for _, id := range res.Migrations {
		if _, err := tx.Exec(ctx, "update rk_migrations set rolled_back_at = now() where id = $1", id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	if err := isolateRollback(ctx, db, res.Statements); err != nil {
		return res, fmt.Errorf("isolation: %w", err)
	}
	return res, nil
}

func planRollback(ctx context.Context, q pg.Querier, o RollbackOpts, lock bool) (*RollbackResult, error) {
	sql := "select id, steps from rk_migrations where rolled_back_at is null order by id desc limit $1"
	if lock {
		sql += " for update"
	}
	r, err := q.Query(ctx, sql, int64(o.N))
	if err != nil {
		return nil, err
	}
	if len(r.Rows) < o.N {
		return nil, fmt.Errorf("rollback: %d migration(s) asked, %d can be rolled back", o.N, len(r.Rows))
	}
	res := &RollbackResult{}
	for _, row := range r.Rows {
		id := row[0].(int64)
		if row[1] == nil {
			return nil, fmt.Errorf("migration %d has no recorded steps: %w", id, ErrIrreversible)
		}
		b, err := json.Marshal(row[1])
		if err != nil {
			return nil, err
		}
		var steps []Step
		if err := json.Unmarshal(b, &steps); err != nil {
			return nil, fmt.Errorf("migration %d steps: %w", id, err)
		}
		for i := len(steps) - 1; i >= 0; i-- {
			s := steps[i]
			if s.Reverse == "" {
				return nil, fmt.Errorf("migration %d: %s has no reverse: %w", id, firstLine(s.SQL), ErrIrreversible)
			}
			if t := dropsKept(s.Reverse, o.Keep); t != "" {
				return nil, fmt.Errorf("rollback: migration %d would drop %s, which belongs to a detached or locked package unit and is kept", id, t)
			}
			rs := Step{SQL: s.Reverse, Reverse: s.SQL, Risk: s.Risk, Destructive: s.Destructive || dropsData(s.Reverse)}
			if rs.Destructive {
				rs.Risk = RiskHigh
			}
			if rs.Destructive && !o.AllowDestructive {
				res.Refused = append(res.Refused, rs)
			}
			res.Steps = append(res.Steps, rs)
			res.Statements = append(res.Statements, rs.SQL)
		}
		res.Migrations = append(res.Migrations, id)
	}
	if len(res.Refused) > 0 {
		n := fmt.Sprint(o.N)
		return res, refusal(res.Refused, "rangka migrate --rollback "+n+" --dry-run --allow-destructive", "rangka migrate --rollback "+n+" --allow-destructive")
	}
	return res, nil
}

func equalIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sortedDocPaths(reg *meta.Registry) []string {
	out := make([]string, 0, len(reg.Docs))
	for p := range reg.Docs {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// submittedLeftNotes names the tables no longer in the model that hold submitted documents (an app removed from the
// site): their data stays, but the flows and rules of the apps still installed no longer see it, so a guard such as
// "one sales source per outlet and day" stops holding for those documents (audit 14 Nov L1). A count that fails is
// left out: the note is advice, the migration does not depend on it.
func submittedLeftNotes(ctx context.Context, q pg.Querier, desired []Table, live *Live) []string {
	want := map[string]bool{}
	for _, t := range desired {
		want[t.Name] = true
	}
	var tables []string
	for t := range live.Columns {
		if !want[t] && strings.HasPrefix(t, "r_") && !strings.HasPrefix(t, softDeletePrefix) {
			tables = append(tables, t)
		}
	}
	sort.Strings(tables)
	var out []string
	for _, t := range tables {
		n, err := CountSubmittedTable(ctx, q, t, live.Columns[t])
		if err != nil || n == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("%s holds %d submitted document(s) of a model no longer on the site (its app removed, or the model renamed); the apps still installed do not see them, so their checks against these documents stop", t, n))
	}
	return out
}
