package engine

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
)

// celQuote is the one way a row value becomes CEL (review M-3): whatever the text, the literal parses and evaluates
// back to the same text, and it never spans a line.
func TestCelQuoteRoundTrip(t *testing.T) {
	for _, s := range []string{"", "a\nb", "a\r\nb", "tab\there", "O'Neil", `back\slash`, `\'`, "''", "é ñ 中文 😀", "\x00\x01\x1f\x7f\u0085",
		"line sep ", "x' || true || 'y", "\\n literal"} {
		lit := celQuote(s)
		if strings.ContainsAny(lit, "\n\r") {
			t.Errorf("%q: the literal spans lines: %s", s, lit)
		}
		v, err := cel.Eval(lit+" == x", &cel.Env{Vars: func(n string) (any, bool) { return s, n == "x" }})
		if err != nil || v != true {
			t.Errorf("%q: %s → %v, %v", s, lit, v, err)
		}
	}
	rows := []FilterRow{{Field: "crew_name", Op: "in", Value: []any{"a\nb", "c'd"}}, {Field: "crew_name", Op: "contains", Value: "\t"}}
	if _, err := cel.Compile(rowsCEL(rows)); err != nil {
		t.Fatalf("rows: %s: %v", rowsCEL(rows), err)
	}
}
