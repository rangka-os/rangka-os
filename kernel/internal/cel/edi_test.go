package cel

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func ediEnv(vars map[string]any) *Env {
	return &Env{Vars: func(n string) (any, bool) { v, ok := vars[n]; return v, ok },
		Now: func() time.Time { return time.Date(2026, 11, 28, 2, 30, 0, 0, time.UTC) },
		Loc: time.FixedZone("WIB", 7*3600)}
}

// The contract 0095 §4 example over the bol.com EANCOM ORDERS sample, and an 810 built in CEL.
func TestEDIHelpers(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "edi", "testdata", "bol_orders.edi"))
	if err != nil {
		t.Fatal(err)
	}
	env := ediEnv(map[string]any{"body": string(raw)})
	cases := []struct {
		expr string
		want any
	}{
		{"edi_parse(body).standard", "edifact"},
		{"edi_parse(body).interchange.control", "2050194"},
		{"edi_parse(body).messages[0].type", "ORDERS"},
		{"edi_value(edi_segments(edi_parse(body).messages[0], 'BGM')[0], 2)", "2050194"},
		{"edi_segments(edi_parse(body).messages[0], 'DTM').filter(s, edi_value(s, 1, 1) == '137').map(s, edi_value(s, 1, 2))[0]", "20160704"},
		{"edi_segments(edi_parse(body).messages[0], 'NAD').filter(s, edi_value(s, 1) == 'BY').map(s, edi_value(s, 2, 1))[0]", "8712423020597"},
		{"edi_loops(edi_parse(body).messages[0], 'LIN').map(l, edi_value(edi_segments(l, 'LIN')[0], 3, 1))", []any{"8710103563327", "8710103647232"}},
		{"edi_loops(edi_parse(body).messages[0], 'LIN').map(l, double(edi_value(edi_segments(l, 'QTY')[0], 1, 2)))", []any{1.0, 2.0}},
		{"size(edi_loops(edi_parse(body).messages[0], 'LIN', ['PRI']))", int64(2)},
		{"edi_value(edi_segments(edi_parse(body).messages[0], 'LIN')[0], 2)", nil},
		{"edi_render(edi_parse(body)) == body", true},
		{"edi_render(edi_ack(edi_parse(body), 'ACK1')).contains('UCI+2050194+8712423020597:14+8713386784113:14+7')", true},
		// the render clock is now() in the site's zone (09:30 WIB)
		{"edi_render(edi_ack(edi_parse(body), 'ACK1')).contains('+261128:0930+ACK1')", true},
		{`edi_render({'standard': 'x12', 'syntax': {'version': '00501'}, 'interchange': {'sender': 'RANGKA', 'receiver': 'PARTNER', 'control': '17'},
		  'messages': [{'type': '810', 'segments': [{'tag': 'BIG', 'elements': ['20261128', 'INV-1', '', 'PO-9']},
		    {'tag': 'TDS', 'elements': [455400]}, {'tag': 'REF', 'elements': [['A', 'B'], {'repeats': ['x', 'y']}]}]}]})`,
			"ISA*00*          *00*          *ZZ*RANGKA         *ZZ*PARTNER        *261128*0930*^*00501*000000017*0*P*>~" +
				"GS*IN*RANGKA*PARTNER*20261128*0930*1*X*005010~ST*810*0001~BIG*20261128*INV-1**PO-9~TDS*455400~REF*A>B*x^y~SE*5*0001~GE*1*1~IEA*1*000000017~"},
	}
	for _, c := range cases {
		got, err := Eval(c.expr, env)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if !reflect.DeepEqual(Unwrap(got), c.want) {
			t.Errorf("%s = %#v, want %#v", c.expr, got, c.want)
		}
	}
}

func TestEDIHelperErrors(t *testing.T) {
	env := ediEnv(map[string]any{"bad": "UNB+UNOA:3+S+R+1:1+1'UNH+1+X:D:96A:UN'UNT+9+1'UNZ+1+1'"})
	for expr, want := range map[string]string{
		"edi_parse(bad)":                      "edi_envelope: segment 3 (UNT)",
		"edi_parse(1)":                        "needs text",
		"edi_render({'standard': 'edifact'})": "edi_render",
		"edi_render({'standard': 'x12', 'interchange': {'sender': 'A', 'receiver': 'B'}, 'messages': [{'type': '850'}]})": "control number",
		"edi_value({'tag': 'X', 'elements': []}, 0)": "position",
		"edi_segments('x', 'BGM')":                   "has no segments",
		"edi_ack({'standard': 'edifact'}, '')":       "control",
		"edi_nope(1)":                                "unknown function",
		"edi_loops([], 'LIN', 'UNS')":                "list of stop tags",
	} {
		_, err := Eval(expr, env)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", expr, err, want)
		}
	}
}
