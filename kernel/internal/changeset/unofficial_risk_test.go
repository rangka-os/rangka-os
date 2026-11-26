package changeset

import (
	"strings"
	"testing"
)

// Contract 0079 §1 and review M3/L9: a change set after which the site uses an unofficial connector it did not use
// before is high (owner only), whether config.connectors (the site's or an org's) names it, a flow in the change set
// triggers on or calls it, or the change set writes the connector itself. Anything else stays as it was.
func TestAssessUnofficialConnectorUse(t *testing.T) {
	live := map[string]map[string]any{
		"wa_gw":   {"certification": map[string]any{"tier": "unofficial", "reason": map[string]any{"en": "Unofficial."}}},
		"wa_old":  {"experimental": map[string]any{"risk": map[string]any{"level": "unofficial"}}},
		"payment": {},
	}
	unofficialFile := map[string]any{"name": "x_gw", "certification": map[string]any{"tier": "unofficial", "reason": map[string]any{"en": "x"}}}
	cfg := func(list ...any) map[string]any { return map[string]any{"apps": []any{"core"}, "connectors": list} }
	flow := func(on string, calls ...string) map[string]any {
		var steps []any
		for _, c := range calls {
			steps = append(steps, map[string]any{"if": "true", "then": []any{map[string]any{"call": c}}})
		}
		return map[string]any{"name": "f", "on": on, "steps": steps}
	}
	assess := func(used []string, ops []Op, before, after map[string]map[string]any) *Assessment {
		u := map[string]bool{}
		for _, n := range used {
			u[n] = true
		}
		env := Env{Connector: func(n string) map[string]any { return live[n] }, Used: func() map[string]bool { return u }}
		get := func(m map[string]map[string]any) func(string) (map[string]any, bool) {
			return func(p string) (map[string]any, bool) { v, ok := m[p]; return v, ok }
		}
		return AssessWith(ops, get(before), get(after), env)
	}
	const why = "high: installs unofficial connector %s (the vendor may ban numbers or accounts)"
	has := func(a *Assessment, n string) bool {
		return strings.Contains(strings.Join(a.Reasons, "\n"), strings.Replace(why, "%s", n, 1))
	}
	upd := func(p string) []Op { return []Op{{Op: "update", Path: p}} }

	a := assess(nil, upd("config.rk"), map[string]map[string]any{"config.rk": cfg("payment")}, map[string]map[string]any{"config.rk": cfg("payment", "wa_gw", "wa_old")})
	if a.Risk != "high" || !has(a, "wa_gw") || !has(a, "wa_old") {
		t.Errorf("config.connectors: %s %v", a.Risk, a.Reasons)
	}
	// an org's own config.connectors
	org := map[string]any{"apps": []any{"core"}, "orgs": map[string]any{"kedai": map[string]any{"name": "K", "config": map[string]any{"connectors": []any{"wa_gw"}}}}}
	if a := assess(nil, upd("config.rk"), map[string]map[string]any{"config.rk": cfg()}, map[string]map[string]any{"config.rk": org}); !has(a, "wa_gw") {
		t.Errorf("org config.connectors: %s %v", a.Risk, a.Reasons)
	}
	// a new company flow that calls it (nested in then), or triggers on it
	if a := assess(nil, []Op{{Op: "create", Path: "flows/kirim_wa.rk"}}, nil, map[string]map[string]any{"flows/kirim_wa.rk": flow("deal.updated", "wa_gw.send")}); a.Risk != "high" || !has(a, "wa_gw") {
		t.Errorf("flow call: %s %v", a.Risk, a.Reasons)
	}
	if a := assess(nil, []Op{{Op: "create", Path: "flows/masuk.rk"}}, nil, map[string]map[string]any{"flows/masuk.rk": flow("wa_old.message_received")}); !has(a, "wa_old") {
		t.Errorf("flow trigger: %s %v", a.Risk, a.Reasons)
	}
	// a connector the change set writes itself and installs
	after := map[string]map[string]any{"connectors/x_gw.rk": unofficialFile, "config.rk": cfg("x_gw")}
	if a := assess(nil, []Op{{Op: "create", Path: "connectors/x_gw.rk"}, {Op: "update", Path: "config.rk"}}, map[string]map[string]any{"config.rk": cfg()}, after); a.Risk != "high" || !has(a, "x_gw") {
		t.Errorf("same change set: %s %v", a.Risk, a.Reasons)
	}
	// already used by the site, an official connector, or a removal: no unofficial reason
	if a := assess([]string{"wa_gw"}, []Op{{Op: "create", Path: "flows/kirim_wa.rk"}}, nil, map[string]map[string]any{"flows/kirim_wa.rk": flow("deal.updated", "wa_gw.send")}); has(a, "wa_gw") {
		t.Errorf("already used: %v", a.Reasons)
	}
	if a := assess(nil, upd("config.rk"), map[string]map[string]any{"config.rk": cfg("wa_gw")}, map[string]map[string]any{"config.rk": cfg("wa_gw", "payment")}); a.Risk != "medium" {
		t.Errorf("an official connector: %s %v", a.Risk, a.Reasons)
	}
	if a := assess(nil, upd("config.rk"), map[string]map[string]any{"config.rk": cfg("wa_gw", "payment")}, map[string]map[string]any{"config.rk": cfg("payment")}); a.Risk != "medium" {
		t.Errorf("removing it: %s %v", a.Risk, a.Reasons)
	}
}
