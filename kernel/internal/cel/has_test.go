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

// TestTreeOverList: descendant_of / ancestor_of over a multilink (contracts 0112 §4, 0115): true when one of the
// records the list holds is a relative, asked with the model ListTarget gives the field; an empty list holds none.
func TestTreeOverList(t *testing.T) {
	vars := map[string]any{"cats": []any{"ROTI", "KOPI"}, "empty": []any{}, "bad": []any{int64(1)}}
	below := map[string]bool{"kategori/KOPI": true, "kategori/TEH": true} // below MINUMAN
	env := &Env{Vars: func(n string) (any, bool) { v, ok := vars[n]; return v, ok },
		ListTarget: func(f string) string {
			if f == "cats" || f == "empty" || f == "bad" {
				return "kategori"
			}
			return ""
		},
		Tree: func(descendant bool, model, name, other string) (bool, error) {
			return descendant && other == "MINUMAN" && below[model+"/"+name], nil
		}}
	for expr, want := range map[string]bool{
		"descendant_of(cats, 'MINUMAN')": true, "descendant_of(cats, 'ROTI')": false, "ancestor_of(cats, 'MINUMAN')": false,
		"descendant_of(empty, 'MINUMAN')": false, "descendant_of(['TEH'], 'MINUMAN')": false, // a literal list names no model
	} {
		got, err := Eval(expr, env)
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", expr, got, err, want)
		}
	}
	if _, err := Eval("descendant_of(bad, 'MINUMAN')", env); err == nil {
		t.Error("a list of numbers must be an evaluation error")
	}
}
