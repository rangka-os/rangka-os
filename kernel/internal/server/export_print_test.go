package server

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/plan"
)

// fakePDFChromium is a "browser" that writes a tiny PDF where --print-to-pdf says, so a test can follow the PDF path
// (plan accounting, headers) without a real Chromium.
func fakePDFChromium(t *testing.T) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "chromium")
	script := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --print-to-pdf=*) printf '%%PDF-1.4 fake' > \"${a#--print-to-pdf=}\";; esac; done\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RANGKA_CHROMIUM", p)
}

// withLetterhead gives the site a letterhead.rk.
func withLetterhead(t *testing.T) func(apps, site string) {
	return func(apps, site string) {
		lh := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/letterhead.json\n" +
			"legal_name: PT Kopi Senja Nusantara\naddress: Jl. Kemang Raya 1\n"
		if err := os.WriteFile(filepath.Join(site, "letterhead.rk"), []byte(lh), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Contract 0148: the list printed (format=html|pdf on /export/r/{model}) with the letterhead, its filters, the
// header row repeated per page and the totals line; the export grant, row scope and hidden_for as for CSV.
func TestExportListPrint(t *testing.T) {
	t.Setenv("RANGKA_CHROMIUM", "off")
	w := viewsEnvWith(t, withLetterhead(t))
	filter := url.QueryEscape("shift in ['pagi', 'malam'] && outlet == 'OUT-01'")
	r := w.owner.must(200, "GET", "/api/v1/export/r/crew?format=html&sort=-pay&columns=name,crew_name,outlet,shift,pay&filter="+filter, nil)
	page := string(r.Body)
	if ct := r.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" || !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("headers %v", r.Header)
	}
	for _, want := range []string{
		"thead{display:table-header-group}", "tfoot{display:table-row-group}", // the header row repeats on every page
		"PT Kopi Senja Nusantara", "Jl. Kemang Raya 1", // the letterhead
		"<h1>Kru</h1>",
		"<dt>Shift</dt><dd>Pagi, Malam</dd>", "<dt>Outlet</dt><dd>Kopi Senja · Kemang</dd>", "<dt>Urutan</dt><dd>Upah (turun)</dd>",
		`<th scope="col">Nomor</th><th scope="col">Nama</th><th scope="col">Outlet</th><th scope="col">Shift</th><th scope="col" class="num">Upah</th>`,
		`<td class="num">Rp 12.000.000</td>`, "<td>Pagi</td>",
		"<tfoot><tr><td>Total semua 2 baris</td>", `<td class="num">Rp 15.000.000</td></tr></tfoot>`,
		"2 baris",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "Citra") || strings.Index(page, "Budi") > strings.Index(page, "Ani") {
		t.Errorf("rows: the filter and the sort apply:\n%s", page)
	}
	if t.Failed() {
		t.Fatalf("page:\n%s", page)
	}

	// a filter the page cannot word is printed as written
	r = w.owner.must(200, "GET", "/api/v1/export/r/crew?format=html&filter="+url.QueryEscape("size(crew_name) > 3 || shift == 'pagi'"), nil)
	if !strings.Contains(string(r.Body), "<dt>Filter</dt><dd>size(crew_name) &gt; 3 || shift == &#39;pagi&#39;</dd>") {
		t.Fatalf("filter as written:\n%s", r.Body)
	}

	// outlet staff: their outlet only (row scope), no pay column (hidden_for), no pay in the totals
	r = w.staff1.must(200, "GET", "/api/v1/export/r/crew?format=html", nil)
	s := string(r.Body)
	if !strings.Contains(s, "Ani") || !strings.Contains(s, "Budi") || strings.Contains(s, "Citra") || strings.Contains(s, "Dodi") {
		t.Fatalf("staff rows:\n%s", s)
	}
	if strings.Contains(s, "Upah") || strings.Contains(s, "12.000.000") || strings.Contains(s, "<tfoot>") {
		t.Fatalf("staff sees pay:\n%s", s)
	}
	// head office reads crew without the export grant: refused, html and pdf alike
	for _, f := range []string{"html", "pdf"} {
		want403(t, w.office.do("GET", "/api/v1/export/r/crew?format="+f, nil), "office "+f, "crew", "export")
	}
	if r := w.owner.do("GET", "/api/v1/export/r/crew?format=doc", nil); r.Status != 400 {
		t.Fatalf("format=doc: %d", r.Status)
	}
	// no Chromium: 501 with the same request as format=html
	r = w.owner.do("GET", "/api/v1/export/r/crew?format=pdf&q=Ani", nil)
	if r.Status != 501 || get(r.JSON, "error", "code") != "pdf_unavailable" || !strings.Contains(fmt.Sprint(get(r.JSON, "error", "hint")), "format=html") ||
		!strings.Contains(fmt.Sprint(get(r.JSON, "error", "hint")), "q=Ani") {
		t.Fatalf("pdf without chromium: %d %s", r.Status, r.Body)
	}
	// a saved view: its name and its filter rows are printed
	v := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Kru pagi",
		"filter_rows": []any{map[string]any{"field": "shift", "op": "eq", "value": "pagi"}}}).JSON
	r = w.owner.must(200, "GET", "/api/v1/export/r/crew?format=html&view="+v["id"].(string), nil)
	if s := string(r.Body); !strings.Contains(s, "<dt>Tampilan</dt><dd>Kru pagi</dd>") || !strings.Contains(s, "<dt>Shift</dt><dd>Pagi</dd>") || strings.Contains(s, "Budi") {
		t.Fatalf("view page:\n%s", s)
	}
	// CSV is unchanged: no totals line
	csv := string(w.owner.must(200, "GET", "/api/v1/export/r/crew", nil).Body)
	if strings.Contains(csv, "Total") || strings.Count(strings.TrimSpace(csv), "\n") != 4 {
		t.Fatalf("csv:\n%s", csv)
	}
}

// Contract 0148: the PDF of a list, pivot and report goes through Chromium and counts toward the plan's pdf_month.
func TestExportPrintPDF(t *testing.T) {
	fakePDFChromium(t)
	w := viewsEnv(t)
	ctx := context.Background()
	period := plan.Period(w.owner.s.Engine.Reg(), w.owner.s.Engine.Now())
	before, _ := plan.PDFUsed(ctx, w.owner.s.DB, period)
	for _, path := range []string{"/api/v1/export/r/crew?format=pdf", "/api/v1/export/pivot/crew?rows=shift&values=count&format=pdf"} {
		r := w.owner.must(200, "GET", path, nil)
		if r.Header.Get("Content-Type") != "application/pdf" || !strings.HasPrefix(string(r.Body), "%PDF") ||
			!strings.Contains(r.Header.Get("Content-Disposition"), `.pdf"`) {
			t.Fatalf("%s: %v %q", path, r.Header, r.Body)
		}
	}
	// HEAD: the headers, no PDF counted
	if r := w.owner.do("HEAD", "/api/v1/export/r/crew?format=pdf", nil); r.Status != 200 || r.Header.Get("Content-Type") != "application/pdf" || len(r.Body) != 0 {
		t.Fatalf("HEAD: %d %v", r.Status, r.Header)
	}
	if after, _ := plan.PDFUsed(ctx, w.owner.s.DB, period); after != before+2 {
		t.Fatalf("pdf used %d → %d, want +2", before, after)
	}
}

// Contract 0148: a Chromium that fails answers 500 pdf_failed with the printed page's address, as a document's print does.
func TestExportPrintPDFFailed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "chromium")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RANGKA_CHROMIUM", p)
	w := viewsEnv(t)
	r := w.owner.do("GET", "/api/v1/export/r/crew?format=pdf", nil)
	if r.Status != 500 || get(r.JSON, "error", "code") != "pdf_failed" || !strings.Contains(fmt.Sprint(get(r.JSON, "error", "hint")), "format=html") {
		t.Fatalf("failed pdf: %d %s", r.Status, r.Body)
	}
}

// Contract 0148: the pivot and report pages carry the letterhead, the axes and filters, the repeated header row.
func TestExportPivotReportPrint(t *testing.T) {
	t.Setenv("RANGKA_CHROMIUM", "off")
	w := viewsEnvWith(t, withLetterhead(t))
	r := w.owner.must(200, "GET", "/api/v1/export/pivot/crew?rows=shift&cols=outlet&values=sum:pay,count&format=html&q=a", nil)
	page := string(r.Body)
	for _, want := range []string{"thead{display:table-header-group}", "<h1>Pivot Kru</h1>", "<dt>Cari</dt><dd>a</dd>",
		"<dt>Baris</dt><dd>Shift</dd>", "<dt>Kolom</dt><dd>Outlet</dd>", "<dt>Nilai</dt><dd>Jumlah Upah, Jumlah data</dd>",
		"Dari 4 data", "<tfoot><tr><td>Total</td>", "PT Kopi Senja Nusantara"} {
		if !strings.Contains(page, want) {
			t.Errorf("pivot page lacks %q", want)
		}
	}
	if t.Failed() {
		t.Fatalf("pivot page:\n%s", page)
	}
	// a saved pivot view is named
	v := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Per shift", "view_type": "pivot",
		"pivot": map[string]any{"rows": []any{"shift"}, "values": []any{"count"}}}).JSON
	if s := string(w.owner.must(200, "GET", "/api/v1/export/pivot/crew?format=html&view="+v["id"].(string), nil).Body); !strings.Contains(s, "<dt>Tampilan</dt><dd>Per shift</dd>") {
		t.Fatalf("pivot view page:\n%s", s)
	}
	// a query report: its parameters, the letterhead
	r = w.owner.must(200, "GET", "/api/v1/export/reports/umur_piutang?p.per_tanggal=2027-12-31&format=html", nil)
	if s := string(r.Body); !strings.Contains(s, "PT Kopi Senja Nusantara") || !strings.Contains(s, "thead{display:table-header-group}") {
		t.Fatalf("report page:\n%s", s)
	}
}
