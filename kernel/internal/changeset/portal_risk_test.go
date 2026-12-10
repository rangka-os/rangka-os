package changeset

import "testing"

// Contract 0129 §1: a site form is layer 4; new and owner-shared is low, other share roles or an edit medium, a delete high.
func TestAssessSitePortal(t *testing.T) {
	form := map[string]any{"type": "intake", "model": "lead", "fields": []any{map[string]any{"field": "message"}}, "thanks": map[string]any{"id": "Ok"}}
	shared := map[string]any{"type": "intake", "model": "lead", "share": []any{"owner", "sales_manager"}}
	owner := map[string]any{"type": "intake", "model": "lead", "share": []any{"owner"}}
	files := map[string]map[string]any{"portal/old.rk": form}
	cases := []struct {
		name, op, path string
		doc            map[string]any
		risk           string
	}{
		{"new form", "create", "portal/x_keluhan.rk", form, "low"},
		{"new form shared by the owner", "create", "portal/x_daftar.rk", owner, "low"},
		{"new form shared with a role", "create", "portal/x_lamaran.rk", shared, "medium"},
		{"edited form", "replace", "portal/old.rk", form, "medium"},
		{"deleted form", "delete", "portal/old.rk", nil, "high"},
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
		if a.Risk != c.risk || len(a.Layers) != 1 || a.Layers[0] != 4 {
			t.Errorf("%s: %s %v layers %v, want %s layer 4", c.name, a.Risk, a.Reasons, a.Layers, c.risk)
		}
	}
}
