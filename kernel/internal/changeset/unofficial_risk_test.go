package changeset

import (
	"strings"
	"testing"
)

// Contract 0079 §1: adding an unofficial connector to config.connectors is high (owner only), with a reason the
// change-set card shows; adding another connector stays medium.
func TestAssessUnofficialConnectorInstall(t *testing.T) {
	conns := map[string]map[string]any{
		"wa_gw":   {"certification": map[string]any{"tier": "unofficial", "reason": map[string]any{"en": "Unofficial."}}},
		"wa_old":  {"experimental": map[string]any{"risk": map[string]any{"level": "unofficial"}}},
		"payment": {},
	}
	env := Env{Connector: func(n string) map[string]any { return conns[n] }}
	assess := func(before, after []any) *Assessment {
		cfg := func(list []any) map[string]any { return map[string]any{"apps": []any{"core"}, "connectors": list} }
		return AssessWith([]Op{{Op: "update", Path: "config.rk"}},
			func(string) (map[string]any, bool) { return cfg(before), true },
			func(string) (map[string]any, bool) { return cfg(after), true }, env)
	}
	a := assess([]any{"payment"}, []any{"payment", "wa_gw", "wa_old"})
	if a.Risk != "high" {
		t.Fatalf("risk %s: %v", a.Risk, a.Reasons)
	}
	joined := strings.Join(a.Reasons, "\n")
	for _, want := range []string{"high: installs unofficial connector wa_gw (the vendor may ban numbers or accounts)",
		"high: installs unofficial connector wa_old (the vendor may ban numbers or accounts)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", want, a.Reasons)
		}
	}
	if a := assess([]any{"wa_gw"}, []any{"wa_gw", "payment"}); a.Risk != "medium" {
		t.Errorf("an official connector next to an installed unofficial one: %s %v", a.Risk, a.Reasons)
	}
	if a := assess([]any{"wa_gw", "payment"}, []any{"payment"}); a.Risk != "medium" {
		t.Errorf("removing the unofficial connector: %s %v", a.Risk, a.Reasons)
	}
}
