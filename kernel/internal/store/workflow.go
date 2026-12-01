package store

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Workflow state migration (contract 0107 §8): the change-set check counts the values a workflow field holds, and the
// load step moves the records a workflow's migrate mapping names.

// StatesInUse counts a model's rows per value of field in every organisation (row-level security lifted, like
// CountAllOrgs): the check guards metadata the whole site shares. An empty or null value counts under "". Empty when
// the table does not exist; every row counts under "" when the column does not exist yet.
func StatesInUse(ctx context.Context, q pg.Querier, model, field string) (map[string]int, error) {
	by, err := StatesInUseBy(ctx, q, model, field)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for v, ds := range by {
		for _, n := range ds {
			out[v] += n
		}
	}
	return out, nil
}

// StatesInUseBy is StatesInUse split by docstatus (0 for a table without the column).
func StatesInUseBy(ctx context.Context, q pg.Querier, model, field string) (map[string]map[int]int, error) {
	ctx = pg.WithOrg(ctx, "")
	tn := TableName(model)
	res, err := q.Query(ctx, `select column_name::text from information_schema.columns where table_schema = current_schema() and table_name = $1`, tn)
	if err != nil {
		return nil, err
	}
	out := map[string]map[int]int{}
	if len(res.Rows) == 0 {
		return out, nil
	}
	cols := map[string]bool{}
	for _, r := range res.Rows {
		cols[r[0].(string)] = true
	}
	val, ds := "''", "0"
	if cols[field] {
		val = fmt.Sprintf("coalesce(%s::text, '')", pg.QuoteIdent(field))
	}
	if cols["docstatus"] {
		ds = "docstatus"
	}
	res, err = q.Query(ctx, fmt.Sprintf("select %s, %s::int, count(*) from %s group by 1, 2", val, ds, pg.QuoteIdent(tn)))
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		v, _ := r[0].(string)
		d := int(asInt64(r[1]))
		if out[v] == nil {
			out[v] = map[int]int{}
		}
		out[v][d] += int(asInt64(r[2]))
	}
	return out, nil
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int16:
		return int64(n)
	case int:
		return int64(n)
	}
	return 0
}

// StateMove is one rule of a workflow migration: rows whose value is From (ByValue) or whose value is empty or no
// state and whose docstatus is Docstatus (by docstatus) move to To. Docstatus is also the docstatus To declares: a
// row whose docstatus differs is never moved by a value rule, so a migration never submits or unsubmits a document.
type StateMove struct {
	From      string
	Docstatus int
	To        string
}

// MovedState is one row a migration batch moved.
type MovedState struct {
	Name, RID, From, To string
}

// StateMigration is what the load step moves in one model: the value rules first, then the docstatus rules for rows
// whose value is empty or not one of States.
type StateMigration struct {
	Model, Field string
	Submittable  bool
	States       []string
	ByValue      []StateMove
	ByDocstatus  []StateMove
}

// target is the SQL CASE that gives a row's new state (null when no rule moves it), with its arguments from $first.
func (m StateMigration) target(first int) (string, []any) {
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(first+len(args)-1)
	}
	f := pg.QuoteIdent(m.Field)
	ds := "0"
	if m.Submittable {
		ds = "docstatus"
	}
	var b strings.Builder
	b.WriteString("case")
	for _, r := range m.ByValue {
		fmt.Fprintf(&b, " when %s = %s and %s = %s then %s", f, arg(r.From), ds, arg(r.Docstatus), arg(r.To))
	}
	if len(m.ByDocstatus) > 0 {
		states := arg(pg.Array(m.States))
		for _, r := range m.ByDocstatus {
			fmt.Fprintf(&b, " when coalesce(%s::text, '') <> all(%s::text[]) and %s = %s then %s", f, states, ds, arg(r.Docstatus), arg(r.To))
		}
	}
	b.WriteString(" end")
	return b.String(), args
}

// empty reports whether the migration has no rule.
func (m StateMigration) empty() bool { return len(m.ByValue) == 0 && len(m.ByDocstatus) == 0 }

// sorted orders the rules so the SQL text (and its plan) is the same on every load.
func (m StateMigration) sorted() StateMigration {
	sort.Slice(m.ByValue, func(i, j int) bool { return m.ByValue[i].From < m.ByValue[j].From })
	sort.Slice(m.ByDocstatus, func(i, j int) bool { return m.ByDocstatus[i].Docstatus < m.ByDocstatus[j].Docstatus })
	return m
}

// StateMigrationOrgs lists the organisations that have rows m would move, across every org (row-level security lifted).
func StateMigrationOrgs(ctx context.Context, q pg.Querier, m StateMigration) ([]string, error) {
	if m.empty() {
		return nil, nil
	}
	m = m.sorted()
	expr, args := m.target(1)
	res, err := q.Query(pg.WithOrg(ctx, ""), fmt.Sprintf("select distinct org_id from %s where (%s) is not null order by 1", pg.QuoteIdent(TableName(m.Model)), expr), args...)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, r[0].(string))
	}
	return out, nil
}

// MoveStates moves up to limit rows of org that m names whose name sorts after after ("" from the first), in q's
// transaction, in name order: each batch of a pass reads on from the last name of the one before, so a pass reads the
// org's rows once. Rows another transaction holds are skipped (StateMigrationOrgs still finds them afterwards). The
// moved rows get a record uid when the backfill has not reached them.
func MoveStates(ctx context.Context, q pg.Querier, org string, m StateMigration, after string, limit int) ([]MovedState, error) {
	if m.empty() {
		return nil, nil
	}
	m = m.sorted()
	expr, args := m.target(4)
	tn, f := pg.QuoteIdent(TableName(m.Model)), pg.QuoteIdent(m.Field)
	sql := fmt.Sprintf(`with picked as (
		select name, coalesce(%[2]s::text, '') as old, (%[3]s) as new from %[1]s
		where org_id = $1 and name > $3 and (%[3]s) is not null order by name limit $2 for update skip locked)
	update %[1]s t set %[2]s = picked.new, modified_at = now(), %[4]s = coalesce(t.%[4]s, gen_random_uuid())
	from picked where t.org_id = $1 and t.name = picked.name
	returning t.name, t.%[4]s::text, picked.old, picked.new`, tn, f, expr, RIDColumn)
	res, err := q.Query(ctx, sql, append([]any{org, limit, after}, args...)...)
	if err != nil {
		return nil, err
	}
	out := make([]MovedState, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, MovedState{Name: str(r[0]), RID: str(r[1]), From: str(r[2]), To: str(r[3])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
