package cel

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Review M1 of the filter budget: matches() compiled its pattern on every call and the budget did not see the cost.
// Now a pattern is compiled once (bounded cache), a budgeted evaluation refuses a pattern over MaxPattern
// characters or one that compiles past MaxRegexSize, and charges the compile and the match by their size.
func TestMatchesBudget(t *testing.T) {
	rec := map[string]any{"f": strings.Repeat("abcdefghij", 1_000)}
	vars := func(n string) (any, bool) { v, ok := rec[n]; return v, ok }
	rep := func(s string, n int) string { return strings.Repeat(s, n/len(s)) }
	for name, pat := range map[string]string{
		"long":        rep("a", MaxPattern+1),
		"wide repeat": rep(`[^a]{999}`, 990),
		"classes":     "(?i)" + rep(`[\p{L}\p{N}]{20}`, 900),
		"captures":    rep(`(\p{L}){50}`, 900),
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		var spent int64 // one request over 100 rows: 1,000,000 steps + 1,000 a row, as engine.matching sizes it
		var err error
		for i := 0; i < 100 && err == nil; i++ {
			_, err = Eval("f.matches('"+strings.ReplaceAll(pat, `\`, `\\`)+"')", &Env{Vars: vars, MaxSteps: 1_100_000, Steps: &spent})
		}
		if !errors.Is(err, ErrBudget) {
			t.Fatalf("%s: want ErrBudget, got %v", name, err)
		}
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 32<<20 || took > time.Second {
			t.Fatalf("%s: 100 rows allocated %d MB in %s", name, alloc>>20, took)
		}
	}
	// an ordinary pattern works, is compiled once, and costs a few steps
	var spent int64
	env := &Env{Vars: func(n string) (any, bool) { return "INV-2026-0042", n == "name" }, MaxSteps: 1_000_000, Steps: &spent}
	for i := 0; i < 1_000; i++ {
		if v, err := Eval("name.matches('^INV-[0-9]{4}-[0-9]+$')", env); err != nil || v != true {
			t.Fatalf("plain matches: %v %v", v, err)
		}
	}
	if spent > 50_000 {
		t.Fatalf("1,000 plain matches cost %d steps", spent)
	}
	if !regexes.has("^INV-[0-9]{4}-[0-9]+$") {
		t.Fatal("pattern not cached")
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < 1_000; i++ {
		Eval("name.matches('^INV-[0-9]{4}-[0-9]+$')", env)
	}
	runtime.ReadMemStats(&after)
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 4<<20 {
		t.Fatalf("1,000 cached matches allocated %d MB", alloc>>20)
	}
	// unbudgeted evaluations still take any valid pattern; an invalid one is an error, not a budget failure
	if v, err := Eval("f.matches('"+rep(`(\\p{L}){50}`, 900)+"')", &Env{Vars: vars}); err != nil || v != true {
		t.Fatalf("unbudgeted: %v %v", v, err)
	}
	if _, err := Eval("'x'.matches('(')", &Env{MaxSteps: 1_000}); err == nil || errors.Is(err, ErrBudget) {
		t.Fatalf("invalid regex: %v", err)
	}
}
