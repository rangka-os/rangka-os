package changeset

import (
	"strings"
	"testing"
)

// Contract 0081 §4 (review I1, I2): a mapping, and a flow's map: step, are rated as the create:/update: they run.
func TestAssessMappings(t *testing.T) {
	deal := map[string]any{"name": "deal", "fields": []any{map[string]any{"name": "deal_name", "type": "data"},
		map[string]any{"name": "secret", "type": "data", "hidden_for": []any{"sales_rep"}},
		map[string]any{"name": "value", "type": "currency"}, map[string]any{"name": "notes", "type": "text"}}}
	invoice := map[string]any{"name": "sales_invoice", "fields": []any{map[string]any{"name": "remarks", "type": "text"}}}
	plain := map[string]any{"name": "hubspot_deal", "source": map[string]any{"connector": "hubspot", "trigger": "deal_modified"}, "target": "deal",
		"fields": map[string]any{"notes": "source.note"}}
	money := map[string]any{"name": "hubspot_money", "target": "deal", "fields": map[string]any{"value": "source.amount"}}
	files := map[string]map[string]any{
		"custom/deal.rk": {"model": "deal", "fields": []any{map[string]any{"name": "x_fee", "type": "currency"}}},
	}
	installed := map[string]map[string]any{"hubspot_deal": plain, "hubspot_money": money}
	env := Env{
		Model: func(n string) map[string]any {
			return map[string]map[string]any{"deal": deal, "sales_invoice": invoice}[n]
		},
		ModuleOf: func(n string) string { return map[string]string{"deal": "pipeline", "sales_invoice": "invoicing"}[n] },
		Mapping:  func(n string) map[string]any { return installed[n] },
		UnitMapping: func(n string) map[string]any {
			if n == "hubspot_deal" {
				return plain
			}
			return nil
		},
	}
	flow := func(steps ...any) map[string]any {
		return map[string]any{"name": "x_f", "on": "hubspot.deal_modified", "steps": steps}
	}
	cases := []struct {
		name, path string
		doc        map[string]any
		extra      map[string]map[string]any // more files after the change set
		risk, why  string
	}{
		{"plain site mapping", "mappings/hubspot_deal.rk", plain, nil, "medium", ""},
		{"overlay money field", "mappings/hubspot_deal.rk", map[string]any{"name": "hubspot_deal", "target": "deal", "fields": map[string]any{"x_fee": "source.fee"}}, nil, "high", "money/stock field x_fee"},
		{"unknown target fails closed", "mappings/x.rk", map[string]any{"name": "x", "target": "nope", "fields": map[string]any{"a": "source.a"}}, nil, "high", "cannot resolve"},
		{"core draft target", "mappings/x.rk", map[string]any{"name": "x", "target": "sales_invoice", "fields": map[string]any{"remarks": "source.a"}}, nil, "high", "draft in invoicing"},
		{"override changes target", "mappings/hubspot_deal.rk", map[string]any{"name": "hubspot_deal", "target": "sales_invoice", "fields": map[string]any{"remarks": "source.a"}}, nil, "high", "changes its target"},
		{"flow maps a plain mapping", "flows/x_f.rk", flow(map[string]any{"map": "hubspot_deal"}), nil, "medium", ""},
		{"flow maps a money mapping", "flows/x_f.rk", flow(map[string]any{"map": "hubspot_money", "from": "{'amount': 1}"}), nil, "high", "money/stock field value"},
		// re-review R2: from: reading a hidden field is a copy, as create: set: {notes: doc.secret} is
		{"from: copies a hidden field", "flows/x_f.rk", map[string]any{"name": "x_f", "on": "deal.updated", "steps": []any{
			map[string]any{"map": "hubspot_deal", "from": "{'note': doc.secret}"}}}, nil, "high", "copies deal.secret"},
		{"from: without hidden reads", "flows/x_f.rk", map[string]any{"name": "x_f", "on": "deal.updated", "steps": []any{
			map[string]any{"map": "hubspot_deal", "from": "{'note': doc.deal_name}"}}}, nil, "medium", ""},
		{"flow maps an unknown mapping", "flows/x_f.rk", flow(map[string]any{"map": "nope"}), nil, "high", "cannot resolve"},
		{"flow updates the mapped record", "flows/x_f.rk", flow(map[string]any{"map": "hubspot_deal", "as": "d"}, map[string]any{"update": "d", "set": map[string]any{"value": "1"}}), nil, "high", "money/stock field value"},
		{"flow uses a mapping from the same change set", "flows/x_f.rk", flow(map[string]any{"map": "x_new"}),
			map[string]map[string]any{"mappings/x_new.rk": {"name": "x_new", "target": "deal", "fields": map[string]any{"value": "source.a"}}}, "high", "money/stock field value"},
	}
	for _, c := range cases {
		after := func(p string) (map[string]any, bool) {
			if p == c.path {
				return c.doc, true
			}
			if d, ok := c.extra[p]; ok {
				return d, true
			}
			d, ok := files[p]
			return d, ok
		}
		before := func(p string) (map[string]any, bool) { d, ok := files[p]; return d, ok }
		a := AssessWith([]Op{{Op: "create", Path: c.path}}, before, after, env)
		if a.Risk != c.risk || (c.why != "" && !strings.Contains(strings.Join(a.Reasons, "|"), c.why)) {
			t.Errorf("%s: %s %v, want %s (%s)", c.name, a.Risk, a.Reasons, c.risk, c.why)
		}
	}
}
