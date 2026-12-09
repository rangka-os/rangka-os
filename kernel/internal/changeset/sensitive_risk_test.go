package changeset

import (
	"strings"
	"testing"
)

// Contract 0123 §1: dropping sensitive from a company model or an overlay stops recording who reads its data (high);
// adding it records more (low).
func TestAssessSensitive(t *testing.T) {
	perms := map[string]any{"owner": "crud"}
	fields := []any{map[string]any{"name": "catatan", "type": "text"}}
	files := map[string]map[string]any{
		"models/x_slip.rk":   {"name": "x_slip", "fields": fields, "permissions": perms, "sensitive": true},
		"models/x_tiket.rk":  {"name": "x_tiket", "fields": fields, "permissions": perms},
		"custom/customer.rk": {"model": "customer", "sensitive": true},
	}
	before := func(p string) (map[string]any, bool) { m, ok := files[p]; return m, ok }
	cases := []struct {
		name, op, path string
		doc            map[string]any
		want, reason   string
	}{
		{"model drops sensitive", "replace", "models/x_slip.rk",
			map[string]any{"name": "x_slip", "fields": fields, "permissions": perms}, "high", "stops recording reads of models/x_slip.rk"},
		{"model gains sensitive", "replace", "models/x_tiket.rk",
			map[string]any{"name": "x_tiket", "fields": fields, "permissions": perms, "sensitive": true}, "low", "records reads of models/x_tiket.rk"},
		{"overlay drops sensitive", "replace", "custom/customer.rk",
			map[string]any{"model": "customer"}, "high", "stops recording reads of custom/customer.rk"},
		{"new overlay marks sensitive", "create", "custom/supplier.rk",
			map[string]any{"model": "supplier", "sensitive": true}, "low", "records reads of custom/supplier.rk"},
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
		if as.Risk != c.want || !strings.Contains(all, c.reason) {
			t.Errorf("%s: risk %s, want %s with %q (%s)", c.name, as.Risk, c.want, c.reason, all)
		}
	}
}
