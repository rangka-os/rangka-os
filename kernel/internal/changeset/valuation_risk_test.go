package changeset

import (
	"strings"
	"testing"
)

// Contract 0141: adding, changing or dropping valuation: on a model decides the cost stock documents carry (high).
func TestAssessValuation(t *testing.T) {
	perms := map[string]any{"owner": "crud"}
	fields := []any{map[string]any{"name": "move", "type": "link", "to": "stock_move", "unique": true}, map[string]any{"name": "nilai", "type": "currency"}}
	val := map[string]any{"move": "move", "value": "nilai"}
	files := map[string]map[string]any{
		"models/x_nilai.rk": {"name": "x_nilai", "fields": fields, "permissions": perms, "valuation": val},
		"models/x_lain.rk":  {"name": "x_lain", "fields": fields, "permissions": perms},
	}
	before := func(p string) (map[string]any, bool) { m, ok := files[p]; return m, ok }
	cases := []struct {
		name, op, path string
		doc            map[string]any
	}{
		{"model drops valuation", "replace", "models/x_nilai.rk", map[string]any{"name": "x_nilai", "fields": fields, "permissions": perms}},
		{"model gains valuation", "replace", "models/x_lain.rk", map[string]any{"name": "x_lain", "fields": fields, "permissions": perms, "valuation": val}},
		{"new model with valuation", "create", "models/x_baru.rk", map[string]any{"name": "x_baru", "fields": fields, "permissions": perms, "valuation": val}},
	}
	for _, c := range cases {
		after := func(q string) (map[string]any, bool) {
			if q == c.path {
				return c.doc, true
			}
			return before(q)
		}
		as := Assess([]Op{{Op: c.op, Path: c.path}}, before, after, nil)
		all := strings.Join(as.Reasons, "; ")
		if as.Risk != "high" || !strings.Contains(all, "changes valuation of "+c.path) {
			t.Errorf("%s: risk %s, want high with changes valuation (%s)", c.name, as.Risk, all)
		}
	}
}
