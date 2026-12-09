package changeset

import (
	"strings"
	"testing"
)

// Contract 0117: a company flow's delete and run_flow steps rate high; a set: alias of a record keeps the update of it
// judged against that record, while a computed variable cannot be resolved, and one computed from a hidden field
// carries it (high).
func TestCompanyFlowStepsRisk(t *testing.T) {
	env := Env{Model: func(name string) map[string]any {
		if name != "x_catatan" {
			return nil
		}
		return map[string]any{"name": "x_catatan", "fields": []any{
			map[string]any{"name": "isi", "type": "data"},
			map[string]any{"name": "gaji", "type": "data", "hidden_for": []any{"kasir"}},
		}}
	}}
	find := map[string]any{"find": "x_catatan", "where": "true", "as": "c"}
	for name, c := range map[string]struct {
		steps []any
		high  string // "" when the flow is not high
	}{
		"delete":        {[]any{find, map[string]any{"delete": "c"}}, "deletes the record in c"},
		"run_flow":      {[]any{map[string]any{"run_flow": "lain", "as": "h"}}, "runs flow lain"},
		"run_flow as":   {[]any{find, map[string]any{"set": map[string]any{"h": "c"}}, map[string]any{"run_flow": "lain", "as": "h"}, map[string]any{"update": "h", "set": map[string]any{"isi": "'x'"}}}, "updates a record it cannot resolve"},
		"alias":         {[]any{find, map[string]any{"set": map[string]any{"d": "c"}}, map[string]any{"update": "d", "set": map[string]any{"isi": "'x'"}}}, ""},
		"computed":      {[]any{find, map[string]any{"set": map[string]any{"d": "c.isi"}}, map[string]any{"update": "d", "set": map[string]any{"isi": "'x'"}}}, "updates a record it cannot resolve"},
		"hidden copied": {[]any{find, map[string]any{"set": map[string]any{"g": "c.gaji"}}}, "copies x_catatan.gaji (hidden from some roles) into variable g"},
		"return only":   {[]any{find, map[string]any{"return": "c.isi"}}, ""},
	} {
		a := &Assessment{Risk: "low"}
		assessCompanyFlow(a, "flows/f.rk", map[string]any{"name": "f", "on": "x_catatan.created", "steps": c.steps}, env)
		got := strings.Join(a.Reasons, "; ")
		if c.high == "" && a.Risk == "high" || c.high != "" && (a.Risk != "high" || !strings.Contains(got, c.high)) {
			t.Errorf("%s: risk %s, reasons %q, want %q", name, a.Risk, got, c.high)
		}
	}
}
