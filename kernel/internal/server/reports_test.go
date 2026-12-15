package server

import (
	"fmt"
	"strings"
	"testing"
)

// Pivots, saved pivots, reports and their exports over REST and MCP (contract 0120).

func TestReportsREST(t *testing.T) {
	t.Setenv("RANGKA_CHROMIUM", "off")
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	// the demo catalogue ships the aging query report and a pivot report; meta names them for the menu
	l := owner.must(200, "GET", "/api/v1/reports", nil)
	var names []string
	for _, r := range rowsOf(l) {
		names = append(names, get(r, "name").(string)+":"+get(r, "type").(string))
	}
	if strings.Join(names, ",") != "penjualan_bulanan:pivot,umur_piutang:query" {
		t.Fatalf("reports %v", names)
	}
	if m := owner.must(200, "GET", "/api/v1/meta", nil); get(m.JSON, "reports", "umur_piutang", "type") != "query" {
		t.Fatalf("meta.reports: %v", m.JSON["reports"])
	}
	// the aging report: the owner reads every outlet, outlet staff only theirs
	all := owner.must(200, "GET", "/api/v1/reports/umur_piutang?p.per_tanggal=2027-12-31", nil)
	own := staff.must(200, "GET", "/api/v1/reports/umur_piutang?p.per_tanggal=2027-12-31", nil)
	ta, _ := get(all.JSON, "totals", "total").(float64)
	to, _ := get(own.JSON, "totals", "total").(float64)
	if ta <= 0 || to >= ta || len(all.JSON["columns"].([]any)) != 7 {
		t.Fatalf("owner total %v, staff total %v: %s", ta, to, all.Body)
	}
	if r := owner.do("GET", "/api/v1/reports/umur_piutang?p.per_tanggal=kemarin", nil); r.Status != 422 || get(r.JSON, "error", "code") != "report_param_invalid" {
		t.Fatalf("bad parameter: %d %s", r.Status, r.Body)
	}
	owner.must(404, "GET", "/api/v1/reports/nihil", nil)
	// a pivot report, and the pivot of the same rows
	pr := owner.must(200, "GET", "/api/v1/reports/penjualan_bulanan", nil)
	if get(pr.JSON, "type") != "pivot" || get(pr.JSON, "pivot", "values", 0) != "sum:grand_total" {
		t.Fatalf("pivot report %s", pr.Body)
	}
	p := owner.must(200, "GET", "/api/v1/pivot/sales_invoice?rows=customer&cols=posting_date:month&values=sum:grand_total,count", nil)
	list := owner.must(200, "GET", "/api/v1/r/sales_invoice?limit=1", nil)
	if p.JSON["count"] != list.JSON["total"] || len(p.JSON["row_keys"].([]any)) == 0 {
		t.Fatalf("pivot count %v, list total %v", p.JSON["count"], list.JSON["total"])
	}
	if r := owner.do("GET", "/api/v1/pivot/sales_invoice?rows=items&values=count", nil); r.Status != 400 {
		t.Fatalf("a table axis: %d %s", r.Status, r.Body)
	}
	if r := owner.do("GET", "/api/v1/pivot/sales_invoice?rows=customer", nil); r.Status != 400 {
		t.Fatalf("no value: %d %s", r.Status, r.Body)
	}
	sp := staff.must(200, "GET", "/api/v1/pivot/sales_invoice?rows=outlet&values=count", nil)
	if n := len(sp.JSON["row_keys"].([]any)); n != 1 || get(sp.JSON, "row_keys", 0, "keys", 0) != "OUT-01" {
		t.Fatalf("staff pivot: %s", sp.Body)
	}
	// a saved pivot view applies its axes and filter
	v := owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Per pelanggan", "view_type": "pivot",
		"filter": "docstatus == 1", "pivot": map[string]any{"rows": []any{"customer"}, "values": []any{"count"}}}).JSON
	pv := owner.must(200, "GET", "/api/v1/pivot/sales_invoice?view="+v["id"].(string), nil)
	if fmt.Sprint(pv.JSON["rows"]) != "[customer]" || fmt.Sprint(pv.JSON["values"]) != "[count]" {
		t.Fatalf("pivot from a view: %s", pv.Body)
	}
	if r := owner.do("POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Rusak", "view_type": "pivot",
		"pivot": map[string]any{"rows": []any{"nihil"}, "values": []any{"count"}}}); r.Status != 422 {
		t.Fatalf("a bad pivot view: %d %s", r.Status, r.Body)
	}
	// exports: CSV, XLSX and the printable page; PDF without Chromium points at the page
	csv := owner.must(200, "GET", "/api/v1/export/pivot/sales_invoice?rows=customer&cols=posting_date:month&values=sum:grand_total", nil)
	if !strings.HasPrefix(csv.Header.Get("Content-Type"), "text/csv") || !strings.Contains(string(csv.Body), "Pivot Faktur penjualan") || !strings.Contains(string(csv.Body), "Total") {
		t.Fatalf("pivot csv: %s", csv.Body)
	}
	x := owner.must(200, "GET", "/api/v1/export/reports/umur_piutang?p.per_tanggal=2027-12-31&format=xlsx", nil)
	if !strings.Contains(x.Header.Get("Content-Type"), "spreadsheetml") || len(x.Body) < 100 {
		t.Fatalf("report xlsx: %v", x.Header)
	}
	h := owner.must(200, "GET", "/api/v1/export/reports/umur_piutang?p.per_tanggal=2027-12-31&format=html", nil)
	if !strings.Contains(string(h.Body), "<h1>Umur piutang</h1>") || !strings.Contains(string(h.Body), "Rp ") || !strings.Contains(string(h.Body), "<dt>Per tanggal</dt><dd>2027-12-31</dd>") {
		t.Fatalf("report page: %s", h.Body)
	}
	pdf := owner.do("GET", "/api/v1/export/reports/penjualan_bulanan?format=pdf", nil)
	if pdf.Status != 501 || get(pdf.JSON, "error", "code") != "pdf_unavailable" || !strings.Contains(fmt.Sprint(get(pdf.JSON, "error", "hint")), "format=html") {
		t.Fatalf("pdf: %d %s", pdf.Status, pdf.Body)
	}
	if r := owner.do("GET", "/api/v1/export/pivot/sales_invoice?values=count&format=doc", nil); r.Status != 400 {
		t.Fatalf("bad format: %d", r.Status)
	}
	// a report ships through a change set: a query report is high risk, layer 4 in the site (contract 0120 §9)
	q := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json\nname: x_omzet\nlabel: {id: Omzet}\n" +
		"type: query\nmodels: [sales_invoice]\nquery: select sum(grand_total) as omzet from sales_invoice\ncolumns: [{name: omzet, format: currency}]\n"
	cs := owner.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Laporan omzet", "ops": []any{
		map[string]any{"op": "create", "path": "reports/x_omzet.rk", "content": q}}}).JSON
	if cs["risk"] != "high" || get(cs, "layers", 0) != 4.0 {
		t.Fatalf("query report change set: %v", cs)
	}
}

func TestReportsHiddenAndExportGrants(t *testing.T) {
	w := viewsEnv(t)
	// pay is hidden from outlet staff: a pivot over it is refused; head office reads crew but may not export it
	if r := w.staff1.do("GET", "/api/v1/pivot/crew?rows=shift&values=sum:pay", nil); r.Status != 403 || get(r.JSON, "error", "code") != "field_hidden" {
		t.Fatalf("hidden value: %d %s", r.Status, r.Body)
	}
	w.staff1.must(200, "GET", "/api/v1/pivot/crew?rows=shift&values=count", nil)
	w.staff1.must(200, "GET", "/api/v1/export/pivot/crew?rows=shift&values=count", nil)
	w.office.must(200, "GET", "/api/v1/pivot/crew?rows=outlet&values=sum:pay", nil)
	if r := w.office.do("GET", "/api/v1/export/pivot/crew?rows=outlet&values=sum:pay", nil); r.Status != 403 {
		t.Fatalf("export without the grant: %d %s", r.Status, r.Body)
	}
}

func TestReportsMCP(t *testing.T) {
	owner, _ := scopedEnv(t, []string{"OUT-01"})
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	m := &env{t: t, ts: owner.ts, token: tok}
	l := call(m, "rangka_report", map[string]any{})
	if len(l["data"].([]any)) != 2 {
		t.Fatalf("rangka_report list: %v", l)
	}
	q := call(m, "rangka_report", map[string]any{"name": "umur_piutang", "params": map[string]any{"per_tanggal": "2027-12-31"}})
	if get(q, "params", "per_tanggal") != "2027-12-31" || q["rows"] == nil {
		t.Fatalf("rangka_report run: %v", q)
	}
	p := call(m, "rangka_pivot", map[string]any{"model": "sales_invoice", "rows": []any{"customer"}, "values": "count,sum:grand_total"})
	if fmt.Sprint(p["values"]) != "[count sum:grand_total]" || p["count"] == nil {
		t.Fatalf("rangka_pivot: %v", p)
	}
}
