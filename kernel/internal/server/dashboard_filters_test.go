package server

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const stackDash = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/dashboard.json
name: tumpuk
label: {id: Tumpukan}
filters: [outlet]
widgets:
  - {name: per_outlet, type: chart, chart: stacked_bar, label: {id: Per outlet dan status}, model: sales_invoice, group_by: outlet, stack_by: docstatus}
`

// Contract 0122 §4: the dashboard filters over REST, export and MCP, and the drill filter opens the same records.
func TestDashboardFiltersREST(t *testing.T) {
	e := newEnv(t, false, func(apps, _ string) {
		if err := os.WriteFile(filepath.Join(apps, "sales", "dashboards", "tumpuk.rk"), []byte(stackDash), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	all := e.must(200, "GET", "/api/v1/dashboards/sales_overview?period=90", nil)
	one := e.must(200, "GET", "/api/v1/dashboards/sales_overview?period=90&outlet=OUT-02", nil)
	if get(one.JSON, "outlet") != "OUT-02" || get(one.JSON, "outlet_label") != "Kopi Senja · Bintaro" {
		t.Fatalf("outlet answer: %v %v", get(one.JSON, "outlet"), get(one.JSON, "outlet_label"))
	}
	// every widget of sales_overview reads sales_invoice, which links outlet: each one moves
	for i := range get(all.JSON, "widgets").([]any) {
		a, o := get(all.JSON, "widgets", i).(map[string]any), get(one.JSON, "widgets", i).(map[string]any)
		if o["ignores"] != nil {
			t.Errorf("%s ignores %v", o["name"], o["ignores"])
		}
		if !strings.Contains(o["drill"].(string), "outlet == 'OUT-02'") {
			t.Errorf("%s drill %q", o["name"], o["drill"])
		}
		same := a["value"] == o["value"] && a["count"] == o["count"] && a["total"] == o["total"] && len(asList(a["data"])) == len(asList(o["data"]))
		if same {
			t.Errorf("%s did not change with the outlet: %v", o["name"], o)
		}
	}
	// the drill of a chart point, opened as a list, holds the records the point counted
	pt := get(one.JSON, "widgets", 4, "data", 0).(map[string]any)
	l := e.must(200, "GET", "/api/v1/r/sales_invoice?filter="+url.QueryEscape(pt["drill"].(string)), nil)
	if l.JSON["total"] != pt["count"] {
		t.Errorf("drill %q lists %v, point counted %v", pt["drill"], l.JSON["total"], pt["count"])
	}
	// a range
	r := e.must(200, "GET", "/api/v1/dashboards/sales_overview?from=2026-10-27&to=2026-10-28", nil)
	if get(r.JSON, "from") != "2026-10-27" || get(r.JSON, "to") != "2026-10-28" || get(r.JSON, "period") != 2.0 {
		t.Fatalf("range answer: %v", r.JSON)
	}
	// refusals
	for _, q := range []string{"from=2026-10-27", "from=2026-10-28&to=2026-10-27", "from=27-10-2026&to=2026-10-28", "outlet=" + strings.Repeat("x", 141)} {
		if b := e.must(400, "GET", "/api/v1/dashboards/sales_overview?"+q, nil); get(b.JSON, "error", "code") != "bad_request" {
			t.Errorf("%s: %v", q, b.JSON)
		}
	}
	e.must(400, "GET", "/api/v1/dashboards/crm_overview?outlet=OUT-01", nil)

	// export: the range and the outlet are written on top
	x := string(e.must(200, "GET", "/api/v1/export/dashboards/sales_overview?from=2026-10-01&to=2026-10-28&outlet=OUT-01", nil).Body)
	for _, s := range []string{"Periode,2026-10-01 sampai 2026-10-28", "Outlet,Kopi Senja · Kemang"} {
		if !strings.Contains(x, s) {
			t.Errorf("export lacks %q:\n%s", s, x)
		}
	}
	// a stacked bar exports one column per series
	st := e.must(200, "GET", "/api/v1/dashboards/tumpuk", nil)
	series := get(st.JSON, "widgets", 0, "series").([]any)
	if len(series) != 2 {
		t.Fatalf("tumpuk series %v", series)
	}
	x = string(e.must(200, "GET", "/api/v1/export/dashboards/tumpuk", nil).Body)
	if !strings.Contains(x, "Label,Nilai,Jumlah,"+get(series[0], "label").(string)+","+get(series[1], "label").(string)) {
		t.Errorf("stacked export header:\n%s", x)
	}

	// MCP takes the same filters
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "zafdoz"}).JSON["token"].(string)
	m := &env{t: t, ts: e.ts, token: tok}
	d := call(m, "rangka_dashboard", map[string]any{"name": "sales_overview", "period": 90, "outlet": "OUT-02", "from": "2026-08-01", "to": "2026-10-30"})
	if d["outlet"] != "OUT-02" || d["from"] != "2026-08-01" || get(d, "widgets", 4, "drill") == nil {
		t.Fatalf("mcp dashboard: %v", d)
	}
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}
