package server

import (
	"testing"
)

// Contract 0106 over REST and MCP: a customer with an invoice answers 409 linked with the blocking group and its
// filter; GET links counts it; rangka_links answers the same.
func TestLinksAPI(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	name := e.newInvoice()
	res := e.must(409, "DELETE", "/api/v1/r/customer/CUST-0012", nil).JSON
	errBody, _ := res["error"].(map[string]any)
	var found bool
	for _, b := range errBody["blockers"].([]any) {
		if get(b, "model") == "sales_invoice" && get(b, "field") == "customer" && get(b, "reason") == "linked" && get(b, "filter") == "customer == 'CUST-0012'" {
			found = true
		}
	}
	if errBody["code"] != "linked" || !found || errBody["hidden"] != false {
		t.Fatalf("refusal: %v", res)
	}
	l := e.must(200, "GET", "/api/v1/r/customer/CUST-0012/links", nil).JSON
	var count float64
	for _, g := range l["data"].([]any) {
		if get(g, "model") == "sales_invoice" && get(g, "field") == "customer" {
			count, _ = get(g, "count").(float64)
		}
	}
	if count < 1 {
		t.Fatalf("links: %v", l)
	}
	e.must(404, "GET", "/api/v1/r/customer/CUST-NOPE/links", nil)
	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	m := call(tok, "rangka_links", map[string]any{"model": "customer", "name": "CUST-0012"})
	if d, _ := m["data"].([]any); len(d) != len(l["data"].([]any)) {
		t.Fatalf("mcp links: %v", m)
	}
	_ = name
}
