package meta

import "testing"

func TestSensitiveMarkedNeedsEveryModuleBehindTheMenu(t *testing.T) {
	mod := func(marked any) *App { return &App{Kind: KindModule, Raw: map[string]any{"sensitive_marked": marked}} }
	r := &Registry{
		App: map[string]*App{"shop": {Kind: KindApp, Raw: map[string]any{"menu": []any{map[string]any{"items": []any{"order"}}}}},
			"orders": mod(true), "lines": mod(true)},
		Models: map[string]*Model{"order": {App: "orders", Fields: []*Field{{Type: "table", Of: "order_line"}}}, "order_line": {App: "lines", IsChild: true}},
	}
	if !r.SensitiveMarked("shop") {
		t.Fatal("both modules say so")
	}
	r.App["lines"] = mod(nil)
	if r.SensitiveMarked("shop") || r.SensitiveMarked("nope") {
		t.Fatal("the module of the table never said so")
	}
}
