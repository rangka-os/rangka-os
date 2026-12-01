package changeset

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0107 §8: any change to workflow: is high, like permissions; a label change too.
func TestWorkflowChangeIsHighRisk(t *testing.T) {
	wf := func(label string) map[string]any {
		return map[string]any{"field": "tahap", "initial": "draft",
			"states":      []any{map[string]any{"name": "draft", "label": label, "docstatus": 0}},
			"transitions": []any{}}
	}
	model := func(w map[string]any) map[string]any {
		m := map[string]any{"name": "x_tiket", "fields": []any{map[string]any{"name": "catatan", "type": "text"}}, "permissions": map[string]any{"owner": "crud"}}
		if w != nil {
			m["workflow"] = w
		}
		return m
	}
	cases := []struct {
		name          string
		before, after map[string]any
	}{
		{"label change", model(wf("Draft")), model(wf("Konsep"))},
		{"workflow added", model(nil), model(wf("Draft"))},
		{"workflow removed", model(wf("Draft")), model(nil)},
	}
	for _, c := range cases {
		as := Assess([]Op{{Op: "replace", Path: "models/x_tiket.rk"}},
			func(string) (map[string]any, bool) { return c.before, true },
			func(string) (map[string]any, bool) { return c.after, true }, nil)
		if as.Risk != "high" || !strings.Contains(strings.Join(as.Reasons, "; "), "workflow") {
			t.Errorf("%s: risk %s (%s), want high with a workflow reason", c.name, as.Risk, strings.Join(as.Reasons, "; "))
		}
	}
	// an overlay naming workflow: is judged the same way
	ov := Assess([]Op{{Op: "replace", Path: "custom/x_tiket.rk"}},
		func(string) (map[string]any, bool) { return map[string]any{"model": "x_tiket"}, true },
		func(string) (map[string]any, bool) {
			return map[string]any{"model": "x_tiket", "workflow": wf("Draft")}, true
		},
		func(string) map[string]any { return model(nil) })
	if ov.Risk != "high" {
		t.Errorf("overlay: risk %s (%s)", ov.Risk, strings.Join(ov.Reasons, "; "))
	}
	// a new model declaring a workflow
	nw := Assess([]Op{{Op: "create", Path: "models/x_baru.rk"}},
		func(string) (map[string]any, bool) { return nil, false },
		func(string) (map[string]any, bool) { return model(wf("Draft")), true }, nil)
	if nw.Risk != "high" {
		t.Errorf("new model: risk %s (%s)", nw.Risk, strings.Join(nw.Reasons, "; "))
	}
}

// strandedStates follows the load step: a value rule first, then migrate.docstatus for an empty or unknown value, and
// never a move that changes a record's docstatus; only a docstatus the change edits is refused, and a removed state
// the old transitions reach needs a mapping even when empty.
func TestStrandedStates(t *testing.T) {
	old := &meta.Workflow{Field: "tahap", Initial: "draft",
		States:      []meta.WorkflowState{{Name: "draft"}, {Name: "diperiksa"}, {Name: "disetujui", Docstatus: 1}},
		Transitions: []meta.Transition{{Name: "ajukan", From: []string{"draft"}, To: "diperiksa"}, {Name: "setujui", From: []string{"diperiksa"}, To: "disetujui"}}}
	w := &meta.Workflow{Field: "tahap", Initial: "draft", States: []meta.WorkflowState{{Name: "draft"}, {Name: "disetujui", Docstatus: 1}},
		Migrate: map[string]string{"diperiksa": "draft"}}
	reasons := func(w0, w1 *meta.Workflow, counts map[string]map[int]int) string {
		var out []string
		for _, x := range strandedStates("tugas", w0, w1, counts) {
			out = append(out, fmt.Sprintf("%s/%d:%s", x.Value, x.Docstatus, x.Reason))
		}
		return strings.Join(out, ",")
	}
	unmapped := &meta.Workflow{Field: w.Field, Initial: w.Initial, States: w.States}
	recheck := &meta.Workflow{Field: "tahap", Initial: "draft", States: []meta.WorkflowState{{Name: "draft"}, {Name: "diperiksa"}, {Name: "disetujui"}}}
	cases := []struct {
		w0, w1 *meta.Workflow
		counts map[string]map[int]int
		want   string
	}{
		{old, w, map[string]map[int]int{"draft": {0: 3}, "disetujui": {1: 2}, "diperiksa": {0: 1}}, ""},
		{old, w, map[string]map[int]int{"lama": {0: 1}}, "lama/0:removed"},
		{old, w, map[string]map[int]int{"diperiksa": {1: 1}}, "diperiksa/1:migrate_docstatus"},
		{old, w, map[string]map[int]int{"disetujui": {0: 1}}, ""}, // out of step already: not this change's doing
		{old, recheck, map[string]map[int]int{"disetujui": {1: 1}}, "disetujui/1:docstatus"},
		{old, w, map[string]map[int]int{"": {0: 4}}, ""},
		{nil, w, map[string]map[int]int{"": {0: 4}}, "/0:unmapped"},
		{old, unmapped, map[string]map[int]int{}, "diperiksa/0:removed_unmapped"},
		{old, unmapped, map[string]map[int]int{"diperiksa": {0: 2}}, "diperiksa/0:removed"},
	}
	for i, c := range cases {
		if got := reasons(c.w0, c.w1, c.counts); got != c.want {
			t.Errorf("case %d: %q, want %q", i, got, c.want)
		}
	}
	byDocstatus := &meta.Workflow{Field: w.Field, Initial: w.Initial, States: w.States, MigrateDocstatus: map[int]string{0: "draft", 1: "disetujui"}}
	if got := reasons(nil, byDocstatus, map[string]map[int]int{"": {0: 4, 1: 1}, "diperiksa": {1: 1}}); got != "" {
		t.Errorf("with migrate.docstatus: %q", got)
	}
	if got := reasons(old, byDocstatus, map[string]map[int]int{}); got != "" {
		t.Errorf("a removed state migrate.docstatus covers: %q", got)
	}
}
