package store

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Relations (contract 0106): which records link a record, for the on_delete modes of a delete and for GET
// /r/{model}/{name}/links. The engine decides who may see or change them; this file only finds and counts them.

// LinkRef is one way a record of document model Model can link a record of model To: its link field Field, or the link
// field Field of the rows of its table field Table (Child is the table's child model).
type LinkRef struct {
	Model *meta.Model
	Table *meta.Field
	Child *meta.Model
	Field *meta.Field
}

// Path names the field as a group shows it: "customer", or "items.item" for a field of a child row.
func (r LinkRef) Path() string {
	if r.Table != nil {
		return r.Table.Name + "." + r.Field.Name
	}
	return r.Field.Name
}

// LinkRefs lists every way an installed document model links a record of model to, in model then field order: a link
// field of the model (x_ company fields included) or of one of its table fields' child rows.
func LinkRefs(reg *meta.Registry, to string) []LinkRef {
	var out []LinkRef
	links := func(m *meta.Model) []*meta.Field {
		var fs []*meta.Field
		for _, f := range m.Fields {
			if f.Type == "link" && f.To == to && (IsColumn(f) || strings.HasPrefix(f.Name, "x_")) {
				fs = append(fs, f)
			}
		}
		return fs
	}
	for _, m := range reg.InstalledModels() {
		if m.IsChild {
			continue
		}
		for _, f := range links(m) {
			out = append(out, LinkRef{Model: m, Field: f})
		}
		for _, t := range m.Fields {
			if t.Type != "table" {
				continue
			}
			cm := reg.Model(t.Of)
			if cm == nil {
				continue
			}
			for _, f := range links(cm) {
				out = append(out, LinkRef{Model: m, Table: t, Child: cm, Field: f})
			}
		}
	}
	return out
}

// linkValue is the SQL expression of a link field's value on table alias a.
func linkValue(a string, f *meta.Field) string {
	if strings.HasPrefix(f.Name, "x_") {
		return a + ".x->>" + pg.QuoteLiteral(f.Name)
	}
	return a + "." + pg.QuoteIdent(f.Name)
}

// LinkQuery narrows the records a LinkRef finds: Exclude leaves out some names of the referrer model (the record itself,
// records the same delete removes); Live leaves out cancelled documents (docstatus 2); Scope keeps only the rows inside
// a row scope.
type LinkQuery struct {
	Exclude []string
	Live    bool
	Scope   *ScopeSQL
}

// ScopeSQL is a row scope (contract 0010 §5) as a predicate on a document table: with Cols, a row is in scope when one
// of those columns holds one of Values; with ByName, when its name is one of Values. Neither: every row.
type ScopeSQL struct {
	Cols   []string
	ByName bool
	Values []string
}

// linkSQL is the from and where of the referrers of record name through r, with $1 = org and $2 = name; extra args
// follow from $3.
func linkSQL(r LinkRef, q LinkQuery) (sql string, args []any) {
	p := "p"
	where := []string{p + ".org_id = $1"}
	if r.Table == nil {
		where = append(where, linkValue(p, r.Field)+" = $2")
	} else {
		where = append(where, fmt.Sprintf("exists (select 1 from %s c where c.org_id = p.org_id and c.parent = p.name and c.parent_field = %s and %s = $2)",
			pg.QuoteIdent(TableName(r.Child.Name)), pg.QuoteLiteral(r.Table.Name), linkValue("c", r.Field)))
	}
	if q.Live && r.Model.IsSubmittable {
		where = append(where, p+".docstatus <> 2")
	}
	if len(q.Exclude) > 0 {
		args = append(args, pg.Array(q.Exclude))
		where = append(where, fmt.Sprintf("%s.name <> all($%d)", p, len(args)+2))
	}
	sql = fmt.Sprintf("from %s p where %s", pg.QuoteIdent(TableName(r.Model.Name)), strings.Join(where, " and "))
	return sql, args
}

// scopeSQL is the predicate of s on alias p with its values at $n ("true" without one).
func scopeSQL(s *ScopeSQL, n int) string {
	if s == nil {
		return "true"
	}
	var or []string
	for _, c := range s.Cols {
		or = append(or, fmt.Sprintf("p.%s::text = any($%d)", pg.QuoteIdent(c), n))
	}
	if s.ByName {
		or = append(or, fmt.Sprintf("p.name = any($%d)", n))
	}
	if len(or) == 0 {
		return "true"
	}
	return "(" + strings.Join(or, " or ") + ")"
}

// CountLinks counts the records of org that link record name through r: every one q selects (total) and those of them
// inside q.Scope (inScope; total without a scope). One indexed statement for a column field.
func CountLinks(ctx context.Context, db pg.Querier, org string, r LinkRef, name string, q LinkQuery) (total, inScope int64, err error) {
	from, args := linkSQL(r, q)
	all := append([]any{org, name}, args...)
	pred := "true"
	if q.Scope != nil {
		all = append(all, pg.Array(q.Scope.Values))
		pred = scopeSQL(q.Scope, len(all))
	}
	res, err := db.Query(ctx, "select count(*), count(*) filter (where "+pred+") "+from, all...)
	if err != nil {
		return 0, 0, fmt.Errorf("links to %s through %s.%s: %w", name, r.Model.Name, r.Path(), err)
	}
	return toInt(res.Rows[0][0]), toInt(res.Rows[0][1]), nil
}

// LinkingNames lists, in name order, at most limit names of org's records that link record name through r and that q
// selects (inside q.Scope when it is set).
func LinkingNames(ctx context.Context, db pg.Querier, org string, r LinkRef, name string, q LinkQuery, limit int) ([]string, error) {
	from, args := linkSQL(r, q)
	all := append([]any{org, name}, args...)
	if q.Scope != nil {
		all = append(all, pg.Array(q.Scope.Values))
		from += " and " + scopeSQL(q.Scope, len(all))
	}
	all = append(all, limit)
	res, err := db.Query(ctx, fmt.Sprintf("select p.name %s order by p.name limit $%d", from, len(all)), all...)
	if err != nil {
		return nil, fmt.Errorf("links to %s through %s.%s: %w", name, r.Model.Name, r.Path(), err)
	}
	out := make([]string, 0, len(res.Rows))
	for _, row := range res.Rows {
		out = append(out, str(row[0]))
	}
	return out, nil
}

// ClearLink empties r's link field on record ref of org where it holds target (contract 0106 §5): on the record, or on
// each of its child rows that holds it, and moves the record's modified_at. It reports whether anything changed.
func ClearLink(ctx context.Context, q pg.Querier, org string, r LinkRef, ref, target string) (bool, error) {
	set := func(f *meta.Field) string {
		if strings.HasPrefix(f.Name, "x_") {
			return "x = x - " + pg.QuoteLiteral(f.Name)
		}
		return pg.QuoteIdent(f.Name) + " = null"
	}
	var sql string
	var args []any
	if r.Table == nil {
		sql = fmt.Sprintf("update %s p set %s, modified_at = now() where p.org_id = $1 and p.name = $2 and %s = $3",
			pg.QuoteIdent(TableName(r.Model.Name)), set(r.Field), linkValue("p", r.Field))
		args = []any{org, ref, target}
	} else {
		sql = fmt.Sprintf("update %s c set %s where c.org_id = $1 and c.parent = $2 and c.parent_field = $4 and %s = $3",
			pg.QuoteIdent(TableName(r.Child.Name)), set(r.Field), linkValue("c", r.Field))
		args = []any{org, ref, target, r.Table.Name}
	}
	res, err := q.Exec(ctx, sql, args...)
	if err != nil {
		return false, fmt.Errorf("clear %s.%s on %s: %w", r.Model.Name, r.Path(), ref, err)
	}
	if res.RowsAffected() == 0 {
		return false, nil
	}
	if r.Table != nil {
		if _, err := q.Exec(ctx, fmt.Sprintf("update %s set modified_at = now() where org_id = $1 and name = $2", pg.QuoteIdent(TableName(r.Model.Name))), org, ref); err != nil {
			return false, err
		}
	}
	return true, nil
}

// LockForKey reads record name of model with select … for key share (contract 0106 §6): a save that links it holds the
// row until it commits, so a delete (which takes the row for update) waits for the save and then sees its link, or the
// save waits for the delete and finds nothing. It reports whether the record exists.
func LockForKey(ctx context.Context, q pg.Querier, org, model, name string) (bool, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select 1 from %s where org_id = $1 and name = $2 for key share", pg.QuoteIdent(TableName(model))), org, name)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// LockForDelete takes record name of model for update (contract 0106 §6): it waits for every transaction holding the row
// for key share (a save linking it), so the referrer scan that follows sees their links.
func LockForDelete(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) error {
	res, err := q.Query(ctx, fmt.Sprintf("select 1 from %s where org_id = $1 and name = $2 for update", pg.QuoteIdent(TableName(m.Name))), org, name)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	return nil
}

// SortedKeys returns the keys of set in order.
func SortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
