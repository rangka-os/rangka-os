package meta

import (
	"os"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0117: the codes of delete, set, run_flow and return steps, on the broken apps copy (both validators print
// them; the goldens hold the exact lines).
func TestValidateFlowSteps(t *testing.T) {
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/broken-apps"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		if strings.Contains(it.File, "/flows/sub_") {
			got[strings.TrimPrefix(it.File, "broken-apps/")+" "+it.Code+" "+it.Where] = true
		}
	}
	for _, w := range []string{
		"crm/flows/sub_steps_bad.rk run_flow_unknown steps/1/run_flow",
		"crm/flows/sub_steps_bad.rk run_flow_idempotency steps/2/run_flow",
		"crm/flows/sub_steps_bad.rk run_flow_pause steps/3/run_flow", // sub_waits pauses through sub_pause_inner
		"crm/flows/sub_waits.rk run_flow_pause steps/0/run_flow",     // sub_pause_inner waits itself
		"crm/flows/sub_steps_bad.rk cel_syntax steps/3/with/n",       // with: values are CEL
		"crm/flows/sub_steps_bad.rk schema steps/4",                  // set: cannot name event
		"crm/flows/sub_steps_bad.rk cel_syntax steps/5/set/total",    // set: values are CEL
		"crm/flows/sub_steps_bad.rk cel_syntax steps/7/return",
		"crm/flows/sub_steps_bad.rk run_flow_event steps/8/run_flow", // orders_poll starts on a connector trigger       // return: is CEL
	} {
		if !got[w] {
			t.Errorf("missing %q", w)
		}
	}
	for k := range got {
		// a flow only run_flow runs needs no trigger; the delete step (steps/6) is valid
		if strings.Contains(k, "never_runs") || strings.Contains(k, "steps/6") {
			t.Errorf("unexpected %q", k)
		}
	}
	if len(got) != 9 {
		t.Errorf("got %d items, want 9: %v", len(got), got)
	}
}

// A flow that runs itself is fine for the validator (the kernel bounds the depth at run time); one that waits and
// runs itself is a pause, found once.
func TestFlowPausesCycle(t *testing.T) {
	flows := map[string]*Flow{
		"a": {Name: "a", Raw: map[string]any{"steps": []any{map[string]any{"run_flow": "b"}}}},
		"b": {Name: "b", Raw: map[string]any{"steps": []any{map[string]any{"if": "true", "then": []any{map[string]any{"run_flow": "a"}}}}}},
		"c": {Name: "c", Raw: map[string]any{"steps": []any{map[string]any{"run_flow": "c"}, map[string]any{"for_each": "x", "as": "i", "do": []any{map[string]any{"approve": map[string]any{}}}}}}},
	}
	if flowPauses(flows, "a", map[string]bool{}) || flowPauses(flows, "b", map[string]bool{}) {
		t.Error("a and b never pause")
	}
	if !flowPauses(flows, "c", map[string]bool{}) {
		t.Error("c asks for approval inside a loop")
	}
	if got := calledFlows(flows); !got["a"] || !got["b"] || !got["c"] || len(got) != 3 {
		t.Errorf("called = %v", got)
	}
}

// Contract 0117: a delete counts as a write of the record its variable holds; set: from a bare variable carries its
// models; run_flow fails closed.
func TestMoneyTouchingFlowSteps(t *testing.T) {
	conn := map[string]map[string]any{"x_omilo": {"name": "x_omilo"}}
	flow := func(steps ...any) map[string]map[string]any {
		return map[string]map[string]any{"f": {"on": "x_omilo.paid", "steps": steps}}
	}
	find := func(model string) map[string]any { return map[string]any{"find": model, "where": "true", "as": "d"} }
	for name, c := range map[string]struct {
		flows map[string]map[string]any
		want  bool
	}{
		"delete plain":          {flow(find("deal"), map[string]any{"delete": "d"}), false},
		"delete money":          {flow(find("x_omilo_payment"), map[string]any{"delete": "d"}), true},
		"delete unbound":        {flow(map[string]any{"delete": "ghost"}), true},
		"set alias plain":       {flow(find("deal"), map[string]any{"set": map[string]any{"e": "d"}}, map[string]any{"update": "e"}), false},
		"set alias money":       {flow(find("x_omilo_payment"), map[string]any{"set": map[string]any{"e": "d"}}, map[string]any{"delete": "e"}), true},
		"set expression":        {flow(find("deal"), map[string]any{"set": map[string]any{"e": "d.name"}}, map[string]any{"update": "e"}), true},
		"run_flow fails closed": {flow(map[string]any{"run_flow": "other"}), true},
	} {
		if got := moneyReg(conn, c.flows, payModels).MoneyTouching("x_omilo"); got != c.want {
			t.Errorf("%s: got %v want %v", name, got, c.want)
		}
	}
}
