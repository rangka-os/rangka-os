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
// never a move that changes a record's docstatus.
func TestStrandedStates(t *testing.T) {
	w := &meta.Workflow{Field: "tahap", States: []meta.WorkflowState{{Name: "draft"}, {Name: "disetujui", Docstatus: 1}},
		Migrate: map[string]string{"diperiksa": "draft"}}
	reasons := func(added bool, counts map[string]map[int]int) string {
		var out []string
		for _, x := range strandedStates("tugas", w, added, counts) {
			out = append(out, fmt.Sprintf("%s/%d:%s", x.Value, x.Docstatus, x.Reason))
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		added  bool
		counts map[string]map[int]int
		want   string
	}{
		{false, map[string]map[int]int{"draft": {0: 3}, "disetujui": {1: 2}, "diperiksa": {0: 1}}, ""},
		{false, map[string]map[int]int{"lama": {0: 1}}, "lama/0:removed"},
		{false, map[string]map[int]int{"diperiksa": {1: 1}}, "diperiksa/1:migrate_docstatus"},
		{false, map[string]map[int]int{"disetujui": {0: 1}}, "disetujui/0:docstatus"},
		{false, map[string]map[int]int{"": {0: 4}}, ""},
		{true, map[string]map[int]int{"": {0: 4}}, "/0:unmapped"},
	}
	for i, c := range cases {
		if got := reasons(c.added, c.counts); got != c.want {
			t.Errorf("case %d: %q, want %q", i, got, c.want)
		}
	}
	w.MigrateDocstatus = map[int]string{0: "draft", 1: "disetujui"}
	if got := reasons(true, map[string]map[int]int{"": {0: 4, 1: 1}, "diperiksa": {1: 1}}); got != "" {
		t.Errorf("with migrate.docstatus: %q", got)
	}
}
