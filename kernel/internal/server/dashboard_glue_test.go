package server

import (
	"net/http"
	"testing"
)

// Contract 0114 §5.2 over contract 0122's filters: the dashboard with a date range and an outlet, its export and the
// MCP tool answer 403 ip_not_allowed to a sales rep outside the office list, and serve a sales manager, whose role has
// no list (none: no limit), from the same address.
func TestIPAllowlistCoversDashboardFilters(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e, owner, mgr, rep, _ := approvalEnv(t, nil)
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	owner.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"sales_rep": []any{"10.20.0.0/16"}, "sales_manager": []any{}}})
	q := "?from=2026-08-01&to=2026-10-31&outlet=OUT-02"
	routes := []string{"/api/v1/dashboards/sales_overview" + q, "/api/v1/export/dashboards/sales_overview" + q}
	tool := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "rangka_dashboard",
		"arguments": map[string]any{"name": "sales_overview", "from": "2026-08-01", "to": "2026-10-31", "outlet": "OUT-02"}}}

	rep.hdr = office
	for _, p := range routes {
		rep.must(200, "GET", p, nil)
	}
	tok := rep.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	repTok := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), token: tok, hdr: office}
	if r := repTok.must(200, "POST", "/mcp", tool); get(r.JSON, "result", "isError") == true {
		t.Fatalf("MCP rangka_dashboard at the office: %s", r.Body)
	}

	rep.hdr, repTok.hdr, mgr.hdr = home, home, home
	for _, p := range routes {
		if r := rep.do("GET", p, nil); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("GET %s at home: %d %s", p, r.Status, r.Body)
		}
		mgr.must(200, "GET", p, nil) // sales_manager: [] is no list
	}
	if r := repTok.do("POST", "/mcp", tool); r.Status != 403 || r.JSON["error"] != "ip_not_allowed" {
		t.Fatalf("MCP rangka_dashboard at home: %d %s", r.Status, r.Body)
	}
	// the outlet picker's options come from the outlet list, behind the same check
	if r := rep.do("GET", "/api/v1/r/outlet", nil); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
		t.Fatalf("outlet options at home: %d %s", r.Status, r.Body)
	}
}
