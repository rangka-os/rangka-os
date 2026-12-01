package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// A valid workflow (contract 0107 §1, the spec example) parses into the typed structs and raises no problem.
func TestWorkflowValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/workflow/apps", SiteDir: "../../testdata/workflow/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	m := reg.Model("pembayaran")
	if m == nil || m.Workflow == nil {
		t.Fatal("pembayaran has no workflow")
	}
	if m.Workflow.Field != "state" || m.Workflow.Initial != "draft" {
		t.Errorf("field %q initial %q", m.Workflow.Field, m.Workflow.Initial)
	}
	var ds []int
	for _, s := range m.Workflow.States {
		ds = append(ds, s.Docstatus)
	}
	if len(ds) != 5 || ds[0] != 0 || ds[1] != 0 || ds[2] != 1 || ds[3] != 1 || ds[4] != 2 {
		t.Errorf("docstatus = %v, want 0,0,1,1,2", ds)
	}
	if got := m.Workflow.Transition("setujui").Approve.When; got != "total > 10000000" {
		t.Errorf("setujui approve.when = %q", got)
	}
	if tr := m.Workflow.Transition("lunas"); tr == nil || !tr.Auto || tr.Roles != nil {
		t.Errorf("lunas = %+v", tr)
	}
	if s := m.WorkflowState("diperiksa"); s == nil || s.EditableBy[0] != "checker" || s.Editable[0] != "catatan_periksa" {
		t.Errorf("diperiksa = %+v", s)
	}
	if mg := m.Workflow.Migrate; len(mg) != 1 || mg["menunggu"] != "diperiksa" {
		t.Errorf("migrate = %v", mg)
	}
	if md := m.Workflow.MigrateDocstatus; len(md) != 3 || md[0] != "draft" || md[1] != "dibayar" || md[2] != "batal" {
		t.Errorf("migrate docstatus = %v", md)
	}
	if s := m.WorkflowState("dibayar"); s == nil || s.EditableBy != nil || s.Editable != nil {
		t.Errorf("dibayar narrows nothing, got %+v", s)
	}
	if m.WorkflowState("nope") != nil || m.Workflow.Transition("nope") != nil {
		t.Error("an unknown name must give nil")
	}
	if (&Model{}).WorkflowState("draft") != nil {
		t.Error("a model without a workflow has no state")
	}
}

// The broken fixture raises every workflow_ code and Python prints the same.
func TestWorkflowBroken(t *testing.T) {
	golden(t, "testdata/broken-workflow.expected.txt", Options{AppsDir: "testdata/broken-workflow/apps", SiteDir: "testdata/broken-workflow/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-workflow/apps", SiteDir: "../../testdata/broken-workflow/site"}, nil, schema.Embedded())
	seen := map[string]bool{}
	for _, is := range rep.All() {
		seen[is.Code] = true
	}
	for _, code := range []string{"workflow_field_not_select", "workflow_options_mismatch", "workflow_initial", "workflow_unreachable",
		"workflow_unknown_state", "workflow_unknown_field", "workflow_require_not_in_fields", "workflow_backward", "workflow_draft_cancel",
		"workflow_not_submittable", "workflow_no_actor", "workflow_duplicate", "workflow_migrate", "workflow_approval_overlap", "workflow_sensitive", "workflow_field_default", "workflow_event_shadow", "workflow_step_not_auto", "workflow_step_unknown", "workflow_field_compute", "workflow_child"} {
		if !seen[code] {
			t.Errorf("%s never raised", code)
		}
	}
}
