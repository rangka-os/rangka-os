package meta

import (
	"os"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0139: the codes of calls with answer: and of flow actions, on the broken apps copy with the broken
// connectors (both validators print them; the goldens hold the exact lines). answer_ok.rk is valid: an answered call at
// the top level with on_fail and timeout, one directly in a top-level for_each, and a flow only a flow action runs.
func TestValidateActionCalls(t *testing.T) {
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/broken-apps", SiteDir: "testdata/broken-site", ConnectorsDir: "testdata/broken-connectors"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		f := strings.TrimPrefix(it.File, "broken-apps/")
		if strings.Contains(f, "/flows/answer_") || strings.Contains(f, "/flows/sub_answers") || strings.Contains(f, "/models/kiriman_cek") {
			got[f+" "+it.Code+" "+it.Where] = true
		}
	}
	want := []string{
		"crm/flows/answer_bad.rk call_answer_keys steps/1/as",
		"crm/flows/answer_bad.rk call_answer_output steps/1/answer", // send_template declares no output
		"crm/flows/answer_bad.rk call_answer_keys steps/2/on_fail",
		"crm/flows/answer_bad.rk call_answer_keys steps/2/timeout",
		"crm/flows/answer_bad.rk call_answer_keys steps/3/answer",
		"crm/flows/answer_bad.rk call_answer_nested steps/4/then/0/answer",
		"crm/flows/answer_bad.rk call_answer_nested steps/5/do/1/then/0/answer", // steps/5/do/0 is allowed
		"crm/flows/answer_bad.rk call_answer_nested steps/6/on_fail/0",          // a wait in on_fail
		"crm/flows/answer_bad.rk call_answer_nested steps/6/on_fail/1/answer",
		"crm/flows/answer_bad.rk run_flow_pause steps/7/run_flow",                  // sub_answers waits for an answer
		"crm/flows/answer_timeout.rk schema steps/0",                               // timeout above 15s
		"crm/flows/answer_fields.rk call_answer_field steps/1/on_fail/0/set/notes", // res.orders in on_fail (res.error is fine)
		"crm/flows/answer_fields.rk call_answer_field steps/2/set/notes",           // res.pages, once; 'res.pages: ' is quoted text
		"crm/flows/answer_fields.rk call_answer_field steps/3/if",                  // res.statuses; steps/5 reads the lead bound as res
		"crm/models/kiriman_cek.rk action_flow_unknown actions/1/flow",
		"crm/models/kiriman_cek.rk action_flow_event actions/2/flow",
		"crm/models/kiriman_cek.rk action_flow_queue actions/3/queue",
		"crm/models/kiriman_cek.rk schema actions/4", // hook and flow
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("missing %q", w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d items, want %d: %v", len(got), len(want), got)
	}
}

// An answered call pauses a flow like wait and approve (run_flow refuses it), nested in then, do or on_fail too.
func TestStepsPauseAnswer(t *testing.T) {
	call := map[string]any{"call": "x.y", "answer": "a"}
	for _, steps := range [][]any{
		{call},
		{map[string]any{"if": "true", "then": []any{call}}},
		{map[string]any{"for_each": "l", "as": "i", "do": []any{call}}},
		{map[string]any{"call": "x.y", "answer": "b", "on_fail": []any{call}}},
	} {
		if !stepsPause(steps, nil, map[string]bool{}) {
			t.Errorf("%v does not pause", steps)
		}
	}
	if stepsPause([]any{map[string]any{"call": "x.y", "as": "q"}}, nil, map[string]bool{}) {
		t.Error("a queued call pauses nothing")
	}
}
