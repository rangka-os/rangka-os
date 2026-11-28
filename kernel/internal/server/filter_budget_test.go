package server

import (
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Contract 0088: a filter the caller supplies (list, aggregate, export, MCP query) evaluates under one budget per
// request. An expression that builds huge texts or lists, or nests too deeply, is a fast 400 with bounded memory;
// ordinary filters work as before.
func TestClientFilterBudget(t *testing.T) {
	e := newPermEnv(t)
	owner, ownerTok := e.clients(permPeople[0])

	ten := "'" + strings.Repeat("a", 10_000) + "'" // a 10 kB text, as a long text field would hold
	blowups := map[string]string{
		"nested replace": "title != " + ten + ".replace('a', " + ten + ".replace('a', " + ten + "))",
		"replace":        "title != " + ten + ".replace('a', " + ten + ")",
		"large lists":    "[" + strings.Repeat("1,", 2_000) + "1].map(a, [" + strings.Repeat("1,", 2_000) + "1].map(b, b)).size() > 0",
		"join":           "[" + strings.Repeat("1,", 2_000) + "1].join(" + ten + ") != ''",
		"deep parens":    strings.Repeat("(", 40_000) + "true" + strings.Repeat(")", 40_000),
		"deep unary":     strings.Repeat("!", 50_000) + "true",
		"too long":       "title != '" + strings.Repeat("b", 150_000) + "'",
	}
	paths := []string{"/api/v1/r/voucher?filter=", "/api/v1/aggregate/voucher?filter=", "/api/v1/export/r/voucher?filter="}
	for name, f := range blowups {
		for _, p := range paths {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			start := time.Now()
			r := owner.do("GET", p+url.QueryEscape(f), nil)
			took := time.Since(start)
			runtime.ReadMemStats(&after)
			if r.Status != 400 {
				t.Fatalf("%s %s: status %d, want 400: %.300s", name, p, r.Status, r.Body)
			}
			if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 || took > 2*time.Second {
				t.Fatalf("%s %s: allocated %d MB in %s", name, p, alloc>>20, took)
			}
		}
	}
	r := owner.do("GET", "/api/v1/r/voucher?filter="+url.QueryEscape(blowups["nested replace"]), nil)
	if r.JSON["error"] == nil || !strings.Contains(string(r.Body), "filter_too_costly") {
		t.Fatalf("a filter over its budget names it: %s", r.Body)
	}

	// the MCP query tool runs the same list
	res := rpc(ownerTok, 30, "tools/call", map[string]any{"name": "rangka_query", "arguments": map[string]any{"model": "voucher", "filter": blowups["nested replace"]}})
	if res["isError"] != true || !strings.Contains(get(res, "content", 0, "text").(string), "too much work") {
		t.Fatalf("mcp query: %v", res)
	}

	// ordinary filters, including comprehensions over the child table and text functions, still work
	for f, want := range map[string]float64{
		"amount > 50000": 1,
		"owner == 'USR-001' || owner == 'USR-003'":                       1,
		"title.contains('ens') && docstatus == 0":                        1,
		"lines.all(l, l.memo != '') && size(title) > 0":                  2,
		"title.lowerAscii().replace('e', 'E') in ['bEnsin', 'parkir']":   2,
		"[1, 2, 3].map(x, x * 2).exists(x, x == 6) && amount >= 0":       2,
		"owner in [" + strings.Repeat("'USR-999', ", 500) + "'USR-002']": 1,
	} {
		if got := owner.must(200, "GET", "/api/v1/r/voucher?filter="+url.QueryEscape(f), nil).JSON["total"]; got != want {
			t.Fatalf("%s: total %v, want %v", f, got, want)
		}
		if got := owner.must(200, "GET", "/api/v1/aggregate/voucher?filter="+url.QueryEscape(f), nil).JSON["count"]; got != want {
			t.Fatalf("aggregate %s: count %v, want %v", f, got, want)
		}
	}
	if got := call(ownerTok, "rangka_query", map[string]any{"model": "voucher", "filter": "amount > 50000"}); got["total"] != 1.0 {
		t.Fatalf("mcp query: %v", got)
	}

	// the budget is one per request, shared by every row: a filter that fits one row but not all of them is refused
	old, oldRow := engine.FilterBudget, engine.FilterRowSteps
	t.Cleanup(func() { engine.FilterBudget, engine.FilterRowSteps = old, oldRow })
	engine.FilterBudget, engine.FilterRowSteps = 40, 0
	cheap := "[1, 2, 3, 4, 5, 6, 7, 8, 9, 10].exists(x, x == 11) || amount > 0" // about 30 steps a row, 2 rows
	if r := owner.do("GET", "/api/v1/r/voucher?filter="+url.QueryEscape(cheap), nil); r.Status != 400 {
		t.Fatalf("a shared budget: status %d: %s", r.Status, r.Body)
	}
	engine.FilterBudget, engine.FilterRowSteps = old, oldRow
	owner.must(200, "GET", "/api/v1/r/voucher?filter="+url.QueryEscape(cheap), nil)
}
