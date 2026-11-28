package cel

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Deep nesting is a syntax error, never a stack overflow (review of contract 0081, I4).
func TestParseDepthAndLength(t *testing.T) {
	huge := strings.Repeat("(", 1_000_000) + "1" + strings.Repeat(")", 1_000_000) // 2 MB
	if _, err := Parse(huge); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("2 MB expression: %v", err)
	}
	deep := strings.Repeat("(", 40_000) + "1" + strings.Repeat(")", 40_000)
	if _, err := Parse(deep); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Fatalf("deep parens: %v", err)
	}
	if _, err := Parse(strings.Repeat("!", 50_000) + "true"); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Fatalf("deep unary: %v", err)
	}
	ok := strings.Repeat("(", 60) + "1" + strings.Repeat(")", 60)
	if v, err := Eval(ok, nil); err != nil || v != int64(1) {
		t.Fatalf("60 levels must still parse: %v %v", v, err)
	}
	if v, err := Eval(strings.TrimSuffix(strings.Repeat("1 + ", 20_000), " + ")+" + 1", nil); err != nil || v != int64(20_001) {
		t.Fatalf("a long flat chain: %v %v", v, err)
	}
}

// MaxSteps bounds comprehensions over a payload; a cancelled context stops the evaluation.
func TestEvalBudgetAndContext(t *testing.T) {
	l := make([]any, 300)
	src := map[string]any{"l": l}
	vars := func(n string) (any, bool) { return src, n == "source" }
	expr := "source.l.map(a, source.l.map(b, source.l.map(c, 1)))"
	_, err := Eval(expr, &Env{Vars: vars, MaxSteps: 1_000_000})
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("want ErrBudget, got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Eval(expr, &Env{Vars: vars, Ctx: ctx}); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if v, err := Eval("source.l.map(a, 1).size()", &Env{Vars: vars, MaxSteps: 10_000}); err != nil || v != int64(300) {
		t.Fatalf("a small evaluation within budget: %v %v", v, err)
	}
}

// The budget charges what values cost (re-review R1): building large strings or lists fails fast with bounded memory.
func TestEvalBudgetChargesAllocation(t *testing.T) {
	l := make([]any, 12_000)
	src := map[string]any{"l": l, "s": strings.Repeat("x", 100_000)}
	vars := func(n string) (any, bool) { return src, n == "source" }
	for _, expr := range []string{"string(source.l.map(x, string(source.l)).size())", "source.l.map(x, source.s + source.s).size()"} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, err := Eval(expr, &Env{Vars: vars, MaxSteps: 1_000_000})
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, ErrBudget) {
			t.Fatalf("%s: want ErrBudget, got %v", expr, err)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 || took > 2*time.Second {
			t.Fatalf("%s: allocated %d MB in %s before stopping", expr, alloc>>20, took)
		}
	}
	// a value past the hard caps fails even with budget left
	big := map[string]any{"s": strings.Repeat("y", 600_000)}
	if _, err := Eval("source.s + source.s", &Env{Vars: func(n string) (any, bool) { return big, n == "source" }, MaxSteps: 1 << 40}); !errors.Is(err, ErrBudget) {
		t.Fatalf("a 1.2 MB string: %v", err)
	}
	// a shared counter makes one budget for several evaluations
	var spent int64
	env := &Env{Vars: vars, MaxSteps: 30_000, Steps: &spent}
	if _, err := Eval("source.l.size()", env); err != nil {
		t.Fatal(err)
	}
	if _, err := Eval("source.l.map(x, 1).size()", env); !errors.Is(err, ErrBudget) {
		t.Fatalf("the second evaluation must spend the rest of the shared budget: %v (spent %d)", err, spent)
	}
	if v, err := Eval("(((1)))", nil); err != nil || v != int64(1) {
		t.Fatal(v, err)
	}
	if _, err := Parse(strings.Repeat("(", MaxDepth) + "1" + strings.Repeat(")", MaxDepth)); err == nil {
		t.Fatal("MaxDepth parentheses plus the expression itself must be refused")
	}
	if _, err := Parse(strings.Repeat("(", MaxDepth-1) + "1" + strings.Repeat(")", MaxDepth-1)); err != nil {
		t.Fatalf("MaxDepth levels must parse: %v", err)
	}
}
