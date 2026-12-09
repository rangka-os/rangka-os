package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cache"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0122: the new chart types, the dashboard filters (date range, outlet) and drill-down.
const filtersDash = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/dashboard.json
name: saringan
label: {id: Uji saringan}
filters: [date_range, outlet]
widgets:
  - {name: jumlah, type: number, label: {id: Faktur}, model: sales_invoice, period: posting_date}
  - {name: omzet, type: number, label: {id: Omzet}, model: sales_invoice, aggregate: sum, field: grand_total, filter: docstatus == 1, period: posting_date}
  - {name: lead, type: number, label: {id: Pelanggan}, model: customer}
  - {name: outlet, type: number, label: {id: Outlet}, model: outlet}
  - {name: per_pelanggan, type: chart, chart: bar, label: {id: Per pelanggan}, model: sales_invoice, group_by: customer, aggregate: sum, field: grand_total, period: posting_date}
  - {name: pai, type: chart, chart: pie, label: {id: Per outlet}, model: sales_invoice, group_by: outlet, period: posting_date}
  - {name: area, type: chart, chart: area, label: {id: Per bulan}, model: sales_invoice, group_by: posting_date, grain: month, aggregate: sum, field: grand_total, period: posting_date}
  - {name: minggu, type: chart, chart: line, label: {id: Per minggu}, model: sales_invoice, group_by: posting_date, grain: week, period: posting_date}
  - {name: harian, type: chart, chart: bar, label: {id: Per hari}, model: sales_invoice, group_by: posting_date, grain: day, period: posting_date}
  - {name: porsi, type: chart, chart: percent_bar, label: {id: Diajukan}, model: sales_invoice, group_by: docstatus, period: posting_date}
  - {name: tabel, type: chart, chart: table, label: {id: Tabel}, model: sales_invoice, group_by: customer, sort: -value, limit: 3, period: posting_date}
  - {name: tumpuk, type: chart, chart: stacked_bar, label: {id: Tumpuk}, model: sales_invoice, group_by: posting_date, grain: month, stack_by: customer, period: posting_date}
  - {name: tumpuk_banyak, type: chart, chart: stacked_bar, label: {id: Tumpuk banyak}, model: sales_invoice, group_by: outlet, stack_by: name, period: posting_date}
  - {name: panas, type: chart, chart: heatmap, label: {id: Jam dibuat}, model: sales_invoice, group_by: created_at}
  - {name: dibuat, type: number, label: {id: Dibuat}, model: sales_invoice, period: created_at}
  - {name: daftar, type: list, label: {id: Daftar}, model: sales_invoice, period: posting_date, columns: [name, customer], limit: 3}
  - {name: kota, type: chart, chart: donut, label: {id: Pelanggan per kota}, model: customer, group_by: city}
`

const plainDash = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/dashboard.json
name: polos
label: {id: Tanpa saringan}
widgets:
  - {name: jumlah, type: number, label: {id: Faktur}, model: sales_invoice}
`

func filtersSetup(t *testing.T) (*Engine, Actor) {
	t.Helper()
	return approvalSetupFiles(t, map[string]string{"sales/dashboards/saringan.rk": filtersDash, "sales/dashboards/polos.rk": plainDash}, "")
}

// drillCount runs a drill filter as the list would and returns how many records it selects.
func drillCount(t *testing.T, e *Engine, a Actor, model, filter string) int {
	t.Helper()
	_, total, err := e.List(context.Background(), a, model, ListOpts{Filter: filter, Limit: 1})
	if err != nil {
		t.Fatalf("drill %q: %v", filter, err)
	}
	return total
}

func asInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return -1
}

// checkDrills runs every drill of a dashboard answer (widget, point, stack part) through the list and compares the
// number of records with what the widget counted (contract 0122 §3: the list holds the records the bar counted).
func checkDrills(t *testing.T, e *Engine, a Actor, d map[string]any) {
	t.Helper()
	for _, x := range d["widgets"].([]any) {
		w := x.(map[string]any)
		model, _ := w["model"].(string)
		if w["hidden"] == true || w["error"] != nil || model == "" {
			continue
		}
		drill, _ := w["drill"].(string)
		switch w["type"] {
		case "number":
			if got := drillCount(t, e, a, model, drill); got != asInt(w["count"]) {
				t.Errorf("%s: drill %q selects %d, widget counted %v", w["name"], drill, got, w["count"])
			}
		case "list":
			if got := drillCount(t, e, a, model, drill); got != asInt(w["total"]) {
				t.Errorf("%s: drill %q selects %d, list total %v", w["name"], drill, got, w["total"])
			}
		case "chart":
			for _, px := range w["data"].([]any) {
				p := px.(map[string]any)
				pd, has := p["drill"].(string)
				if w["chart"] == "heatmap" {
					if has {
						t.Errorf("%s: a heatmap cell has a drill %q", w["name"], pd)
					}
					continue
				}
				if got := drillCount(t, e, a, model, pd); got != asInt(p["count"]) {
					t.Errorf("%s/%v: drill %q selects %d, point counted %v", w["name"], p["label"], pd, got, p["count"])
				}
				parts, _ := p["parts"].([]any)
				for _, qx := range parts {
					q := qx.(map[string]any)
					if got := drillCount(t, e, a, model, q["drill"].(string)); got != asInt(q["count"]) {
						t.Errorf("%s/%v/%v: drill %q selects %d, part counted %v", w["name"], p["label"], q["key"], q["drill"], got, q["count"])
					}
				}
			}
		}
	}
}

func TestDashboardChartTypesAndDrill(t *testing.T) {
	e, owner := filtersSetup(t)
	ctx := context.Background()
	d, _, err := e.Dashboard(ctx, owner, "saringan", 90)
	if err != nil {
		t.Fatal(err)
	}
	// 90 days before 30 Okt 2026: posting dates from 1 Agu 2026, all 17 demo invoices
	if w := widgetOut(t, d, "jumlah"); asInt(w["count"]) != 17 || w["drill"] != "posting_date >= '2026-08-01'" {
		t.Fatalf("jumlah = %v", w)
	}
	if w := widgetOut(t, d, "omzet"); w["drill"] != "(docstatus == 1) && posting_date >= '2026-08-01'" {
		t.Errorf("omzet drill = %v", w["drill"])
	}
	if w := widgetOut(t, d, "lead"); w["drill"] != "" || w["ignores"] != nil {
		t.Errorf("lead (no filter in effect) = %v", w)
	}
	// pie, area, percent_bar and table answer like bar and line
	for _, n := range []string{"pai", "area", "porsi", "tabel"} {
		if pts, _ := widgetOut(t, d, n)["data"].([]any); len(pts) == 0 {
			t.Errorf("%s has no data", n)
		}
	}
	if pts := widgetOut(t, d, "tabel")["data"].([]any); len(pts) != 3 {
		t.Errorf("tabel limit 3: %d points", len(pts))
	}
	area := widgetOut(t, d, "area")["data"].([]any)
	if p := area[0].(map[string]any); p["drill"] != "posting_date >= '2026-08-01' && posting_date >= '2026-08-01' && posting_date < '2026-09-01'" {
		t.Errorf("area month drill = %v", p["drill"])
	}
	// stacked bar: series follow the records (most first) and every bar carries one part per series
	st := widgetOut(t, d, "tumpuk")
	series := st["series"].([]any)
	if len(series) != 4 || series[0].(map[string]any)["key"] != "CUST-0012" {
		t.Errorf("tumpuk series = %v", series)
	}
	for _, px := range st["data"].([]any) {
		p := px.(map[string]any)
		parts := p["parts"].([]any)
		if len(parts) != len(series) {
			t.Errorf("tumpuk %v: %d parts for %d series", p["label"], len(parts), len(series))
		}
		sum := 0
		for _, q := range parts {
			sum += asInt(q.(map[string]any)["count"])
		}
		if sum != asInt(p["count"]) {
			t.Errorf("tumpuk %v: parts count %d, bar %v", p["label"], sum, p["count"])
		}
	}
	// 17 invoice names stacked: 7 kept, the rest in Lainnya
	many := widgetOut(t, d, "tumpuk_banyak")["series"].([]any)
	if len(many) != DashMaxSeries || many[DashMaxSeries-1].(map[string]any)["label"] != "Lainnya" || many[DashMaxSeries-1].(map[string]any)["key"] != "" {
		t.Errorf("tumpuk_banyak series = %v", many)
	}
	// heatmap: the cells of created_at in the site timezone, Monday first
	recs, _, err := e.List(ctx, owner, "sales_invoice", ListOpts{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	loc := e.Location()
	want := map[string]int{}
	for _, r := range recs {
		var tm time.Time
		switch v := r["created_at"].(type) {
		case time.Time:
			tm = v
		case string:
			tm, _ = time.Parse(time.RFC3339, v)
		}
		tm = tm.In(loc)
		want[formatInt(int64((int(tm.Weekday())+6)%7))+"-"+formatInt(int64(tm.Hour()))]++
	}
	got := map[string]int{}
	for _, px := range widgetOut(t, d, "panas")["data"].([]any) {
		p := px.(map[string]any)
		got[p["key"].(string)] = asInt(p["count"])
		if day := asInt(p["day"]); !strings.HasPrefix(p["label"].(string), heatDays[day]+" ") {
			t.Errorf("heat label %v for day %d", p["label"], day)
		}
	}
	if len(got) != len(want) {
		t.Errorf("heatmap cells %v, want %v", got, want)
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("heatmap cell %s = %d, want %d", k, got[k], n)
		}
	}
	checkDrills(t, e, owner, d)
}

func TestDashboardOutletFilter(t *testing.T) {
	e, owner := filtersSetup(t)
	ctx := context.Background()
	d, _, err := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-02"})
	if err != nil {
		t.Fatal(err)
	}
	if d["outlet"] != "OUT-02" || d["outlet_label"] != "Kopi Senja · Bintaro" {
		t.Errorf("outlet = %v / %v", d["outlet"], d["outlet_label"])
	}
	// one demo invoice is at OUT-02
	if w := widgetOut(t, d, "jumlah"); asInt(w["count"]) != 1 || w["drill"] != "posting_date >= '2026-08-01' && outlet == 'OUT-02'" || w["ignores"] != nil {
		t.Errorf("jumlah = %v", w)
	}
	// the outlet model keeps the outlet itself
	if w := widgetOut(t, d, "outlet"); asInt(w["count"]) != 1 || w["drill"] != "name == 'OUT-02'" {
		t.Errorf("outlet = %v", w)
	}
	// a model without a link to outlet ignores the filter and says so
	if w := widgetOut(t, d, "lead"); w["drill"] != "" || !sameStrings(w["ignores"], []string{"outlet"}) {
		t.Errorf("lead = %v", w)
	}
	if w := widgetOut(t, d, "per_pelanggan"); len(w["data"].([]any)) != 1 {
		t.Errorf("per_pelanggan at OUT-02 = %v", w["data"])
	}
	checkDrills(t, e, owner, d)
	all, _, _ := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-01"})
	if n := asInt(widgetOut(t, all, "jumlah")["count"]); n != 16 {
		t.Errorf("OUT-01: %d invoices, want 16", n)
	}
	// an outlet that does not exist counts nothing
	none, _, err := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-99"})
	if err != nil {
		t.Fatal(err)
	}
	if n := asInt(widgetOut(t, none, "jumlah")["count"]); n != 0 || none["outlet_label"] != "OUT-99" {
		t.Errorf("OUT-99: %d invoices, label %v", n, none["outlet_label"])
	}
}

// A model with two links to outlet keeps a record when either holds it (contract 0122 §2), and the drill says both.
func TestDashboardOutletTwoLinks(t *testing.T) {
	e, _ := filtersSetup(t)
	m := e.Reg().Model("sales_invoice")
	dc := &dashCtx{e: e, outlet: "OUT-02", loc: time.UTC}
	self, fields := outletLinks(m)
	if self || !sameStrings(fields, []string{"outlet"}) {
		t.Fatalf("sales_invoice links: %v %v", self, fields)
	}
	cp := meta.Model{Name: "transfer", Fields: append(append([]*meta.Field{}, m.Fields...), &meta.Field{Name: "to_outlet", Type: "link", To: "outlet"})}
	if !dc.outletKeeps(&cp, map[string]any{"outlet": "OUT-01", "to_outlet": "OUT-02"}) || dc.outletKeeps(&cp, map[string]any{"outlet": "OUT-01", "to_outlet": "OUT-03"}) {
		t.Error("either link holding the outlet keeps the record")
	}
	_, fields = outletLinks(&cp)
	if got := dc.drill(e.Reg().Dashboard("saringan").Widgets[2], &cp, "", ""); got != "(outlet == 'OUT-02' || to_outlet == 'OUT-02')" || len(fields) != 2 {
		t.Errorf("two links drill = %q", got)
	}
	if got := and("a == 1", "b == 1 || c == 1"); got != "a == 1 && (b == 1 || c == 1)" {
		t.Errorf("and = %q", got)
	}
}

func TestDashboardDateRange(t *testing.T) {
	e, owner := filtersSetup(t)
	ctx := context.Background()
	// 27 and 28 Okt are both in (inclusive bounds); the previous two days hold none
	d, _, err := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 7, From: "2026-10-27", To: "2026-10-28"})
	if err != nil {
		t.Fatal(err)
	}
	if d["from"] != "2026-10-27" || d["to"] != "2026-10-28" || d["period"] != 2 {
		t.Errorf("range answer: %v %v %v", d["from"], d["to"], d["period"])
	}
	w := widgetOut(t, d, "jumlah")
	if asInt(w["count"]) != 2 || asInt(w["prev"]) != 0 || w["trend"] != "up" || w["delta"] != "baru" {
		t.Errorf("jumlah = %v", w)
	}
	if w["drill"] != "posting_date >= '2026-10-27' && posting_date < '2026-10-29'" {
		t.Errorf("range drill = %v", w["drill"])
	}
	if l := widgetOut(t, d, "lead"); !sameStrings(l["ignores"], []string{"date_range"}) {
		t.Errorf("lead without period: %v", l["ignores"])
	}
	// the window before: 22 Okt..26 Okt (5 days) for 27 Okt..31 Okt
	d, _, _ = e.DashboardFiltered(ctx, owner, "saringan", DashFilter{From: "2026-10-27", To: "2026-10-31"})
	if w := widgetOut(t, d, "jumlah"); asInt(w["count"]) != 2 || asInt(w["prev"]) != 1 {
		t.Errorf("27..31 Okt: %v (prev %v), want 2 and 1", w["count"], w["prev"])
	}
	checkDrills(t, e, owner, d)
	// a datetime period counts by its local date (it counted nothing before contract 0122)
	today := time.Now().In(e.Location()).Format("2006-01-02")
	d, _, err = e.DashboardFiltered(ctx, owner, "saringan", DashFilter{From: today, To: today})
	if err != nil {
		t.Fatal(err)
	}
	w = widgetOut(t, d, "dibuat")
	if asInt(w["count"]) != 17 || !strings.HasPrefix(w["drill"].(string), "created_at >= '") {
		t.Errorf("dibuat today = %v", w)
	}
	checkDrills(t, e, owner, d)
}

func TestDashboardFilterRefusals(t *testing.T) {
	e, owner := filtersSetup(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		f    DashFilter
		msg  string
	}{
		{"polos", DashFilter{Outlet: "OUT-01"}, "tidak punya saringan outlet"},
		{"polos", DashFilter{From: "2026-10-01", To: "2026-10-02"}, "tidak punya saringan rentang tanggal"},
		{"saringan", DashFilter{From: "2026-10-01"}, "diisi bersama"},
		{"saringan", DashFilter{To: "2026-10-01"}, "diisi bersama"},
		{"saringan", DashFilter{From: "1/10/2026", To: "2026-10-02"}, "YYYY-MM-DD"},
		{"saringan", DashFilter{From: "2026-10-05", To: "2026-10-02"}, "tidak boleh setelah"},
		{"saringan", DashFilter{From: "2025-01-01", To: "2026-01-02"}, "366 hari"},
		{"saringan", DashFilter{Outlet: strings.Repeat("x", DashMaxOutlet+1)}, "140 karakter"},
	} {
		_, _, err := e.DashboardFiltered(ctx, owner, c.name, c.f)
		var se *StatusError
		if !errors.As(err, &se) || se.Status != 400 || se.Code != "bad_request" || !strings.Contains(se.Msg, c.msg) {
			t.Errorf("%s %+v: %v, want 400 %q", c.name, c.f, err, c.msg)
		}
	}
	// exactly 366 days is allowed
	if _, _, err := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{From: "2025-11-01", To: "2026-11-01"}); err != nil {
		t.Errorf("366 days: %v", err)
	}
}

// The cache key holds the filters: another outlet or range is computed, not served from the first answer.
func TestDashboardFilterCacheKey(t *testing.T) {
	e, owner := approvalSetupFiles(t, map[string]string{"sales/dashboards/saringan.rk": strings.Replace(filtersDash, "filters:", "cache: 5m\nfilters:", 1)}, "")
	e.Cache = cache.NewMemory(16)
	ctx := context.Background()
	a, _, _ := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-01"})
	b, cached, _ := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-02"})
	if cached || asInt(widgetOut(t, a, "jumlah")["count"]) == asInt(widgetOut(t, b, "jumlah")["count"]) {
		t.Errorf("another outlet came from the cache (cached=%v)", cached)
	}
	r, cached, _ := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-01", From: "2026-10-27", To: "2026-10-28"})
	if cached || asInt(widgetOut(t, r, "jumlah")["count"]) != 2 {
		t.Errorf("a range came from the cache (cached=%v)", cached)
	}
	if _, cached, _ := e.DashboardFiltered(ctx, owner, "saringan", DashFilter{Period: 90, Outlet: "OUT-02"}); !cached {
		t.Error("the same filters are cached")
	}
}

// The viewer's row scope applies before the outlet filter: a member scoped to OUT-01 who picks OUT-02 sees nothing.
func TestDashboardOutletUnderRowScope(t *testing.T) {
	e, owner := approvalSetupFiles(t, map[string]string{
		"sales/dashboards/saringan.rk": filtersDash,
		"core/roles/staf_outlet.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/role.json
name: staf_outlet
label: {id: Staf outlet}
scope: {field: outlet, from: "['OUT-01']"}
`}, "")
	staff := owner
	staff.Roles = []string{"staf_outlet"}
	staff.ID = "staf@contoh.test"
	ctx := context.Background()
	d, _, err := e.DashboardFiltered(ctx, staff, "saringan", DashFilter{Period: 90, Outlet: "OUT-02"})
	if err != nil {
		t.Fatal(err)
	}
	w := widgetOut(t, d, "jumlah")
	if w["error"] != nil {
		t.Skipf("staf_outlet may not read sales_invoice in this catalogue: %v", w["error"])
	}
	if asInt(w["count"]) != 0 {
		t.Errorf("scoped to OUT-01, outlet OUT-02: %v invoices, want 0", w["count"])
	}
	d, _, _ = e.DashboardFiltered(ctx, staff, "saringan", DashFilter{Period: 90, Outlet: "OUT-01"})
	if n := asInt(widgetOut(t, d, "jumlah")["count"]); n != 16 {
		t.Errorf("scoped to OUT-01, outlet OUT-01: %d invoices, want 16", n)
	}
	checkDrills(t, e, staff, d)
}

func sameStrings(v any, want []string) bool {
	got, _ := v.([]string)
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// The drill clause of each kind of group (contract 0122 §3).
func TestGroupClause(t *testing.T) {
	sel := &meta.Field{Name: "stage", Type: "select"}
	chk := &meta.Field{Name: "lunas", Type: "check"}
	day := &meta.Field{Name: "tanggal", Type: "date"}
	for _, c := range []struct {
		f     *meta.Field
		g     group
		grain string
		want  string
	}{
		{sel, group{key: "won", lit: "'won'"}, "", "stage == 'won'"},
		{sel, group{key: "—", empty: true, lit: "'—'"}, "", "stage == null"},
		{sel, group{key: "it's", lit: celQuote("it's")}, "", `stage == 'it\'s'`},
		{chk, group{key: "1"}, "", "lunas == true"},
		{chk, group{key: "0"}, "", "lunas != true"},
		{day, group{key: "2026-10-27"}, "day", "tanggal >= '2026-10-27' && tanggal < '2026-10-28'"},
		{day, group{key: "2026-10-26"}, "week", "tanggal >= '2026-10-26' && tanggal < '2026-11-02'"},
		{day, group{key: "2026-12"}, "month", "tanggal >= '2026-12-01' && tanggal < '2027-01-01'"},
		{&meta.Field{Name: "docstatus", Type: "data"}, group{key: "1", lit: "1"}, "", "docstatus == 1"},
	} {
		if got := groupClause(c.f, &c.g, c.grain); got != c.want {
			t.Errorf("%s %+v: %q, want %q", c.f.Name, c.g, got, c.want)
		}
	}
	// a check value groups as Ya/Tidak, a number keeps its literal
	dc := &dashCtx{}
	if g, _ := dc.groupOf(chk, true, ""); g.key != "1" || g.label != "Ya" {
		t.Errorf("check true: %+v", g)
	}
	if g, _ := dc.groupOf(&meta.Field{Name: "docstatus", Type: "data"}, int64(1), ""); g.lit != "1" {
		t.Errorf("number literal: %+v", g)
	}
}
