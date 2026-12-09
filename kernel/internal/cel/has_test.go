package cel

import (
	"errors"
	"testing"
)

// TestListHas: list.has(x) and list.has_any(xs), the filters of a multilink (contract 0115 §4): a null list or a null xs
// holds nothing; anything but a list is an error; has_any is charged one step per pair under a budget.
func TestListHas(t *testing.T) {
	vars := map[string]any{"tags": []any{"kopi", "promo"}, "none": nil, "text": "kopi", "link": &Link{Name: "kopi"}}
	env := &Env{Vars: func(n string) (any, bool) { v, ok := vars[n]; return v, ok }}
	for expr, want := range map[string]bool{
		"tags.has('kopi')": true, "tags.has('teh')": false, "tags.has(link)": true, "none.has('kopi')": false,
		"tags.has_any(['teh', 'promo'])": true, "tags.has_any(['teh'])": false, "tags.has_any(null)": false, "none.has_any(['kopi'])": false,
	} {
		got, err := Eval(expr, env)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", expr, got, err, want)
		}
	}
	for _, expr := range []string{"text.has('k')", "tags.has_any('kopi')", "tags.has()", "tags.has_any(['a'], ['b'])"} {
		if _, err := Eval(expr, env); err == nil {
			t.Errorf("%s: no error", expr)
		}
	}
	big := make([]any, 2000)
	for i := range big {
		big[i] = i
	}
	vars["big"] = big
	var steps int64
	benv := &Env{Vars: env.Vars, MaxSteps: 100_000, Steps: &steps}
	if _, err := Eval("big.has_any(big)", benv); !errors.Is(err, ErrBudget) {
		t.Fatalf("2000 x 2000 pairs under a 100,000 step budget: %v", err)
	}
}
