package cel

import (
	"reflect"
	"strings"
	"testing"
)

func TestFunctionNames(t *testing.T) {
	p, err := Compile("a.size() > 0 && [1].map(x, edi_value(edi_segments(m, 'X')[0], 1)) == [] ? round(1) : edi_parse(s).y")
	if err != nil {
		t.Fatal(err)
	}
	if got := FunctionNames(p); !reflect.DeepEqual(got, []string{"edi_value", "edi_segments", "round", "edi_parse"}) {
		t.Fatalf("got %v", got)
	}
}

// Review fix round 1, item 2: no helper panics on any shape; the reviewer's tree is an edi_render error.
func TestEDIHelpersNeverPanic(t *testing.T) {
	env := ediEnv(map[string]any{})
	for _, expr := range []string{
		"edi_render({'standard': 'edifact', 'interchange': {'sender': 'S', 'receiver': 'R', 'control': '1'}, 'messages': [{'ref': '1', 'version': 'D:96A', 'segments': []}]})",
		"edi_render({'standard': 'edifact', 'interchange': {'segment': {'tag': 'UNB', 'elements': []}, 'control': '1'}, 'messages': [{'type': 'X', 'segment': {'tag': 'UNH'}}]})",
		"edi_render({'standard': 'x12', 'interchange': {'segment': {'tag': 'ISA', 'elements': []}}})",
		"edi_render({'standard': 'x12', 'interchange': {'sender': 'S', 'receiver': 'R', 'control': '1'}, 'groups': [{}], 'messages': [{'group': 3}]})",
		"edi_render({'standard': 'edifact', 'separators': {'element': '++'}})",
		"edi_ack({'standard': 'x12', 'messages': [{'group': 5}]}, '1')",
		"edi_value({'elements': [{'repeats': 'x'}]}, 1)",
		"edi_value({'elements': [[]]}, 1, 2)",
		"edi_loops({'segments': [1, 'x', null]}, 'LIN')",
		"edi_segments({'segments': 'x'}, 'LIN')",
	} {
		_, err := Eval(expr, env)
		if err != nil && strings.Contains(err.Error(), "internal error") {
			t.Errorf("%s panicked: %v", expr, err)
		}
	}
	_, err := Eval("edi_render({'standard': 'edifact', 'interchange': {'sender': 'S', 'receiver': 'R', 'control': '1'}, 'messages': [{'ref': '1', 'version': 'D:96A', 'segments': []}]})", env)
	if err == nil || !strings.Contains(err.Error(), "needs a type") {
		t.Fatalf("reviewer's tree: %v", err)
	}
	// edi_parse reads at most 1 MiB
	big := "UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+" + strings.Repeat("a", 1<<20) + "'UNT+3+1'UNZ+1+1'"
	if _, err := Eval("edi_parse(s)", ediEnv(map[string]any{"s": big})); err == nil || !strings.Contains(err.Error(), "edi_limit") {
		t.Fatalf("1 MiB cap: %v", err)
	}
}
