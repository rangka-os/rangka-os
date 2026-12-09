package changeset

import "testing"

// Contract 0125 §4: a company translation file is words in another language (low, presentation layer); a unit's is
// an app file.
func TestAssessTranslations(t *testing.T) {
	site := map[string]any{"language": "en", "texts": map[string]any{"Pelanggan": "Customer"}}
	before := func(p string) (map[string]any, bool) {
		if p == "modules/contacts/translations/en.rk" {
			return site, true
		}
		return nil, false
	}
	after := func(p string) (map[string]any, bool) { return site, true }
	cases := []struct {
		name, path, risk string
		op               string
		layer            int
	}{
		{"new site file", "translations/en.rk", "low", "create", 6},
		{"unit file", "modules/contacts/translations/en.rk", "high", "patch", 5},
	}
	for _, c := range cases {
		a := AssessWith([]Op{{Op: c.op, Path: c.path}}, before, after, Env{})
		if a.Risk != c.risk || len(a.Layers) != 1 || a.Layers[0] != c.layer {
			t.Errorf("%s: risk %s layers %v (%v), want %s %d", c.name, a.Risk, a.Layers, a.Reasons, c.risk, c.layer)
		}
	}
}
