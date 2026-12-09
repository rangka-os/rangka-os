package changeset

import (
	"strings"
	"testing"
)

// Contract 0120 §9: report files are layer 4 in the site and 5 in a unit; a query report is high, a pivot report low.
func TestAssessReports(t *testing.T) {
	pivot := map[string]any{"name": "p", "type": "pivot", "model": "sales_invoice", "values": []any{"count"}}
	query := map[string]any{"name": "q", "type": "query", "models": []any{"sales_invoice"}, "query": "select 1 as x"}
	files := map[string]map[string]any{"reports/old.rk": query, "reports/was_pivot.rk": pivot}
	cases := []struct {
		name, op, path string
		doc            map[string]any
		risk           string
		layer          int
	}{
		{"new site pivot", "create", "reports/p.rk", pivot, "low", 4},
		{"new site query", "create", "reports/q.rk", query, "high", 4},
		{"query edited into a pivot", "replace", "reports/old.rk", pivot, "high", 4},
		{"pivot replaced by a query", "replace", "reports/was_pivot.rk", query, "high", 4},
		{"deleted report", "delete", "reports/was_pivot.rk", nil, "high", 4},
		{"new module pivot", "create", "modules/jual/reports/p.rk", pivot, "low", 5},
		{"new app query", "create", "apps/toko/reports/q.rk", query, "high", 5},
	}
	for _, c := range cases {
		after := func(p string) (map[string]any, bool) {
			if p == c.path {
				return c.doc, c.doc != nil
			}
			d, ok := files[p]
			return d, ok
		}
		before := func(p string) (map[string]any, bool) { d, ok := files[p]; return d, ok }
		a := AssessWith([]Op{{Op: c.op, Path: c.path}}, before, after, Env{})
		if a.Risk != c.risk || len(a.Layers) != 1 || a.Layers[0] != c.layer {
			t.Errorf("%s: %s %v layers %v, want %s layer %d", c.name, a.Risk, a.Reasons, a.Layers, c.risk, c.layer)
		}
		if c.risk == "high" && c.op != "delete" && !strings.Contains(strings.Join(a.Reasons, "|"), "query report") {
			t.Errorf("%s: reasons %v", c.name, a.Reasons)
		}
	}
}
