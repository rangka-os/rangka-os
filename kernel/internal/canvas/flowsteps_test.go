package canvas

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0117: the canvas draws each new step as an action node in the flow's chain, with a detail that names the
// step and never the CEL of set: or return:, and the owner view cuts set and return like other plumbing.
func TestCanvasDrawsFlowSteps(t *testing.T) {
	reg := loadReg(t)
	f := reg.Flows["whatsapp_to_lead"]
	f.Raw["steps"] = append(meta.AsList(f.Raw["steps"]),
		map[string]any{"set": map[string]any{"total": "size(event.text) * 2", "pesan": "event.text"}},
		map[string]any{"delete": "lead", "if": "event.spam == true"},
		map[string]any{"run_flow": "follow_up", "with": map[string]any{"lead": "lead.name"}, "as": "hasil"},
		map[string]any{"return": "hasil.ok && total > 1"},
		map[string]any{"return": nil},
	)
	g := build(t, reg, "lead_to_cash", all)
	file := "modules/pipeline/flows/whatsapp_to_lead.rk"
	want := map[string]string{
		"/steps/4": "set pesan, total",
		"/steps/5": "delete lead",
		"/steps/6": "run_flow follow_up",
		"/steps/7": "return",
		"/steps/8": "return",
	}
	for p, d := range want {
		n := nodeByID(g, file+"#"+p)
		if n == nil {
			t.Fatalf("step %s not drawn", p)
		}
		if n.Kind != KindAction || n.Detail != d || n.Label.Text() != d {
			t.Errorf("step %s = %s %q %q, want action %q", p, n.Kind, n.Label.Text(), n.Detail, d)
		}
	}
	if n := nodeByID(g, file+"#/steps/7"); n.Editable["return"] != "hasil.ok && total > 1" {
		t.Errorf("return expression not editable: %v", n.Editable)
	}
	if n := nodeByID(g, file+"#/steps/6"); n.Editable["with.lead"] != "lead.name" || n.Editable["run_flow"] != "follow_up" {
		t.Errorf("run_flow values not editable: %v", n.Editable)
	}
	// the delete's if: is a condition node in the chain, like any guarded step
	chained := map[string]bool{}
	for _, e := range g.Edges {
		if e.Kind == EdgeFlow {
			chained[e.From+">"+e.To] = true
		}
	}
	if !chained[file+"#/steps/3>"+file+"#/steps/4"] || !chained[file+"#/steps/7>"+file+"#/steps/8"] {
		t.Error("the new steps are not chained after the flow's steps")
	}
	checkGroupsConsistent(t, g)

	Owner(g)
	for p, d := range want {
		n := nodeByID(g, file+"#"+p)
		cut := strings.HasPrefix(d, "set") || strings.HasPrefix(d, "return")
		if cut && n.Detail != "" || !cut && n.Detail != d {
			t.Errorf("owner view: step %s detail %q", p, n.Detail)
		}
	}
}

// A delete on a model the caller cannot read is hidden like an update of it; a set: alias of such a record too.
func TestCanvasHidesDeleteOfHiddenModel(t *testing.T) {
	reg := loadReg(t)
	f := reg.Flows["whatsapp_to_lead"]
	f.Raw["steps"] = append(meta.AsList(f.Raw["steps"]),
		map[string]any{"find": "activity", "where": "true", "as": "act"},
		map[string]any{"set": map[string]any{"a2": "act"}},
		map[string]any{"delete": "a2"},
	)
	g := build(t, reg, "lead_to_cash", func(m string) bool { return m != "activity" })
	n := nodeByID(g, "modules/pipeline/flows/whatsapp_to_lead.rk#/steps/6")
	if n == nil || n.Label.Text() != "Langkah tersembunyi" || n.Detail != "" {
		t.Errorf("delete of a hidden model = %+v", n)
	}
}

// The owner sentence names a delete, and reads through run_flow into what the other flow does (once, for a flow
// that runs itself).
func TestSummaryFollowsRunFlow(t *testing.T) {
	reg := loadReg(t)
	reg.Flows["ulang"] = &meta.Flow{Name: "ulang", If: "event.n < 3", Raw: map[string]any{"steps": []any{
		map[string]any{"notify": "owner"},
		map[string]any{"run_flow": "ulang"},
	}}}
	b := &builder{reg: reg, canRead: all}
	var eff []string
	cond := false
	b.effects([]any{
		map[string]any{"find": "lead", "where": "true", "as": "l"},
		map[string]any{"delete": "l"},
		map[string]any{"run_flow": "ulang"},
		map[string]any{"run_flow": "tidak_ada"},
		map[string]any{"set": map[string]any{"x": "1"}},
		map[string]any{"return": "x"},
	}, map[string]string{}, &eff, &cond)
	if strings.Join(eff, ", ") != "data terkait dihapus, tim dikabari" || !cond {
		t.Errorf("effects = %v, cond %v", eff, cond)
	}
}
