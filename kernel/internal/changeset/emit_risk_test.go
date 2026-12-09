package changeset

import "testing"

// Contract 0092 §11: a flow with an emit step sends its values out through the org's outbound webhooks, so the change
// set that adds or edits it is high risk, nested steps included; the same flow without emit stays medium.
func TestAssessEmitIsHigh(t *testing.T) {
	none := func(string) (map[string]any, bool) { return nil, false }
	flow := func(steps ...any) func(string) (map[string]any, bool) {
		return func(string) (map[string]any, bool) {
			return map[string]any{"name": "kirim", "on": "deal.updated", "steps": steps}, true
		}
	}
	notify := map[string]any{"notify": "owner", "channel": "in_app"}
	emit := map[string]any{"emit": "peluang_menang", "values": map[string]any{"deal": "event.name"}}
	nested := map[string]any{"if": "event.stage == 'won'", "then": []any{emit}}
	for _, c := range []struct {
		name, path string
		after      func(string) (map[string]any, bool)
		want       string
	}{
		{"site flow without emit", "flows/kirim.rk", flow(notify), "medium"},
		{"site flow with emit", "flows/kirim.rk", flow(notify, emit), "high"},
		{"nested emit", "flows/kirim.rk", flow(nested), "high"},
		{"new module flow with emit", "modules/pipeline/flows/kirim.rk", flow(emit), "high"},
	} {
		a := Assess([]Op{{Op: "create", Path: c.path}}, none, c.after, nil)
		if a.Risk != c.want {
			t.Errorf("%s: risk %s (%v), want %s", c.name, a.Risk, a.Reasons, c.want)
		}
	}
}
