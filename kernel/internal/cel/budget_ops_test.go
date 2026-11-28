package cel

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// One call may build far more than its arguments (a replace that inserts a text at every match, a join with a long
// separator). A budgeted evaluation refuses such a result before allocating it, so the client filter of the
// 2026-11-28 review (f.replace('a', f.replace('a', f)) over a 10 kB field) fails fast with bounded memory.
func TestEvalBudgetRefusesAmplifyingCalls(t *testing.T) {
	rec := map[string]any{"f": strings.Repeat("a", 10_000), "l": make([]any, 5_000)}
	vars := func(n string) (any, bool) { v, ok := rec[n]; return v, ok }
	for _, expr := range []string{
		"f.replace('a', f.replace('a', f)) == ''",
		"f.replace('a', f) == ''",
		"l.join(f) == ''",
		"[f, f, f, f, f, f, f, f].join(f.replace('a', f)) == ''",
		"string(l.map(x, [f, f, f])) == ''",
		"{l.map(x, f): 1}.size() > 0",
		"l.map(x, f) in {'k': 1}",
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, err := Eval(expr, &Env{Vars: vars, MaxSteps: 10_000_000})
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, ErrBudget) {
			t.Fatalf("%s: want ErrBudget, got %v", expr, err)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 16<<20 || took > time.Second {
			t.Fatalf("%s: allocated %d MB in %s before stopping", expr, alloc>>20, took)
		}
	}
	// within the caps the calls work as before, budgeted or not
	for _, env := range []*Env{{Vars: vars}, {Vars: vars, MaxSteps: 10_000_000}} {
		if v, err := Eval("'a-b-c'.replace('-', '+') + ':' + ['x', 'y'].join(', ')", env); err != nil || v != "a+b+c:x, y" {
			t.Fatalf("plain replace and join: %v %v", v, err)
		}
	}
}
