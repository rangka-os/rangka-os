package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// RenameRecordLinks points every link to record from of model at to: link fields of installed models (child
// models included), company custom link fields (x_*, kept in the x column), multilink join tables and dynamic links
// whose model field names model (contract 0124 §4). Submit uses it when a draft
// (DRAFT-xxx) gets its final name, so a record that linked the draft keeps pointing at the same document.
// Only the link value changes; the linking records are not saved again (no hooks, flows or modified_at).
func RenameRecordLinks(ctx context.Context, q pg.Querier, reg *meta.Registry, org, model, from, to string) error {
	if from == to {
		return nil
	}
	for _, rm := range reg.InstalledModels() {
		if rm.IsVirtual() { // contract 0157 §5: no table holds its links
			continue
		}
		tn := pg.QuoteIdent(TableName(rm.Name))
		var sets []string
		var custom []string
		for _, f := range rm.Fields {
			if f.Type != "link" || f.To != model {
				continue
			}
			if strings.HasPrefix(f.Name, "x_") {
				custom = append(custom, f.Name)
				continue
			}
			if !IsColumn(f) {
				continue
			}
			c := pg.QuoteIdent(f.Name)
			sets = append(sets, fmt.Sprintf("%s = case when %s = $2 then $3 else %s end", c, c, c))
		}
		if len(sets) > 0 {
			var where []string
			for _, f := range rm.Fields {
				if f.Type == "link" && f.To == model && IsColumn(f) {
					where = append(where, pg.QuoteIdent(f.Name)+" = $2")
				}
			}
			sql := fmt.Sprintf("update %s set %s where org_id = $1 and (%s)", tn, strings.Join(sets, ", "), strings.Join(where, " or "))
			if _, err := q.Exec(ctx, sql, org, from, to); err != nil {
				return fmt.Errorf("rename links in %s: %w", rm.Name, err)
			}
		}
		for _, f := range custom {
			sql := fmt.Sprintf("update %s set x = jsonb_set(x, $4::text[], to_jsonb($3::text)) where org_id = $1 and x->>$5 = $2", tn)
			if _, err := q.Exec(ctx, sql, org, from, to, []string{f}, f); err != nil {
				return fmt.Errorf("rename links in %s.%s: %w", rm.Name, f, err)
			}
		}
		for _, f := range DynamicLinks(rm) { // contract 0124 §4: a dynamic link whose model field names model
			v, mv := fieldExpr(f), fieldExpr(rm.Field(f.ModelField()))
			set := pg.QuoteIdent(f.Name) + " = $3"
			if strings.HasPrefix(f.Name, "x_") {
				set = fmt.Sprintf("x = jsonb_set(x, %s, to_jsonb($3::text))", pg.QuoteLiteral("{"+f.Name+"}"))
			}
			sql := fmt.Sprintf("update %s set %s where org_id = $1 and %s = $2 and %s = $4", tn, set, v, mv)
			if _, err := q.Exec(ctx, sql, org, from, to, model); err != nil {
				return fmt.Errorf("rename links in %s.%s: %w", rm.Name, f.Name, err)
			}
		}
		if rm.IsChild {
			continue
		}
		for _, f := range Multilinks(rm) {
			if f.To != model {
				continue
			}
			// a list that already holds to keeps its own row; from's row goes (contract 0115 §5)
			jt := pg.QuoteIdent(JoinTableName(rm.Name, f.Name))
			if _, err := q.Exec(ctx, fmt.Sprintf(`update %s j set value = $3 where j.org_id = $1 and j.value = $2
				and not exists (select 1 from %s o where o.org_id = $1 and o.parent = j.parent and o.value = $3)`, jt, jt), org, from, to); err != nil {
				return fmt.Errorf("rename links in %s.%s: %w", rm.Name, f.Name, err)
			}
			if _, err := q.Exec(ctx, fmt.Sprintf("delete from %s where org_id = $1 and value = $2", jt), org, from); err != nil {
				return fmt.Errorf("rename links in %s.%s: %w", rm.Name, f.Name, err)
			}
		}
	}
	return nil
}

// RecordsLinking lists the names of rm's records in org that link model's record name from: a link field of rm
// (x_ custom links included) or a link field of one of rm's child rows. Submit uses it to look only at the
// approvals of records the draft rename touches (card t_6e1fa9ae).
func RecordsLinking(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, rm *meta.Model, model, from string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	collect := func(sql string, args ...any) error {
		res, err := q.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		for _, r := range res.Rows {
			if n, _ := r[0].(string); n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		return nil
	}
	where := func(m *meta.Model) []string {
		var w []string
		for _, f := range m.Fields {
			if f.Type != "link" || f.To != model {
				continue
			}
			switch {
			case strings.HasPrefix(f.Name, "x_"):
				w = append(w, "x->>"+pg.QuoteLiteral(f.Name)+" = $2")
			case IsColumn(f):
				w = append(w, pg.QuoteIdent(f.Name)+" = $2")
			}
		}
		for _, f := range DynamicLinks(m) {
			w = append(w, fmt.Sprintf("(%s = $2 and %s = %s)", fieldExpr(f), fieldExpr(m.Field(f.ModelField())), pg.QuoteLiteral(model)))
		}
		return w
	}
	if w := where(rm); len(w) > 0 {
		sql := fmt.Sprintf("select name from %s where org_id = $1 and (%s)", pg.QuoteIdent(TableName(rm.Name)), strings.Join(w, " or "))
		if err := collect(sql, org, from); err != nil {
			return nil, fmt.Errorf("links to %s in %s: %w", model, rm.Name, err)
		}
	}
	if !rm.IsChild {
		for _, f := range Multilinks(rm) {
			if f.To != model {
				continue
			}
			sql := fmt.Sprintf("select distinct parent as name from %s where org_id = $1 and value = $2", pg.QuoteIdent(JoinTableName(rm.Name, f.Name)))
			if err := collect(sql, org, from); err != nil {
				return nil, fmt.Errorf("links to %s in %s.%s: %w", model, rm.Name, f.Name, err)
			}
		}
	}
	for _, f := range rm.Fields {
		if f.Type != "table" {
			continue
		}
		cm := reg.Model(f.Of)
		if cm == nil {
			continue
		}
		if w := where(cm); len(w) > 0 {
			sql := fmt.Sprintf("select distinct parent as name from %s where org_id = $1 and parent_field = $3 and (%s)", pg.QuoteIdent(TableName(cm.Name)), strings.Join(w, " or "))
			if err := collect(sql, org, from, f.Name); err != nil {
				return nil, fmt.Errorf("links to %s in %s.%s: %w", model, rm.Name, f.Name, err)
			}
		}
	}
	return out, nil
}

// DynamicLinks are m's dynamic_link fields that say which model they point at (a model_field of m, contract 0124 §1):
// the ones a rename or a merge can follow.
func DynamicLinks(m *meta.Model) []*meta.Field {
	var out []*meta.Field
	for _, f := range m.Fields {
		if mf := f.ModelField(); mf != "" && m.Field(mf) != nil {
			out = append(out, f)
		}
	}
	return out
}

// fieldExpr is the SQL text of field f's value in its table: its column, or its key in x for a company custom field.
func fieldExpr(f *meta.Field) string {
	if strings.HasPrefix(f.Name, "x_") || !IsColumn(f) {
		return "x->>" + pg.QuoteLiteral(f.Name)
	}
	return pg.QuoteIdent(f.Name)
}
