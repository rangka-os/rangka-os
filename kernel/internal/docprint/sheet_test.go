package docprint

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func testSheet(rows int) Sheet {
	s := Sheet{
		Title:   "Faktur penjualan",
		Filters: [][2]string{{"Status", "Lunas, Jatuh tempo"}, {"Cari", "<maju>"}},
		Notes:   []string{fmt.Sprintf("%d baris", rows)},
		Head:    [][]string{{"Nomor", "Pelanggan", "Total"}},
		Numeric: []bool{false, false, true},
		Foot:    []string{"Total semua baris", "", "Rp 99.000"},
		Printed: time.Date(2026, 12, 16, 14, 5, 0, 0, time.UTC),
	}
	for i := 1; i <= rows; i++ {
		s.Body = append(s.Body, []string{fmt.Sprintf("SINV-%04d", i), "CV Maju Jaya", "Rp 1.000"})
	}
	return s
}

func TestSheetPage(t *testing.T) {
	s := testSheet(3)
	s.Letterhead = map[string]any{"legal_name": "PT Contoh", "address": "Jl. Mawar 1"}
	b, err := SheetPage(s)
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	for _, want := range []string{
		`<meta http-equiv="Content-Security-Policy" content="` + CSP + `">`,
		"@page{size:A4 landscape",
		"thead{display:table-header-group}", "tfoot{display:table-row-group}",
		`<header class="letterhead">`, "PT Contoh", "Jl. Mawar 1",
		"<h1>Faktur penjualan</h1>",
		"<dt>Status</dt><dd>Lunas, Jatuh tempo</dd>", "<dd>&lt;maju&gt;</dd>", // escaped
		`<th scope="col" class="num">Total</th>`, `<td class="num">Rp 1.000</td>`,
		"<tfoot><tr><td>Total semua baris</td>", "Dicetak 16 Des 2026 14.05", "3 baris",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "<script") || strings.Contains(out, "<maju>") {
		t.Fatalf("unescaped text:\n%s", out)
	}
	if strings.Index(out, "</tbody>") > strings.Index(out, "<tfoot>") {
		t.Fatal("the totals line must follow the rows")
	}

	// no letterhead (no legal name, no logo), portrait, no filters, no totals
	s = testSheet(1)
	s.Letterhead, s.Filters, s.Foot, s.Portrait = map[string]any{"legal_name": ""}, nil, nil, true
	b, err = SheetPage(s)
	if err != nil {
		t.Fatal(err)
	}
	out = string(b)
	if strings.Contains(out, `class="letterhead"`) || strings.Contains(out, "<tfoot>") || strings.Contains(out, "<dl") || !strings.Contains(out, "@page{size:A4;") {
		t.Fatalf("bare sheet:\n%s", out)
	}

	// a logo is inlined as data:, never as its server path
	logo := filepath.Join(t.TempDir(), "logo.svg")
	if err := os.WriteFile(logo, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o644); err != nil {
		t.Fatal(err)
	}
	s.Letterhead = map[string]any{"legal_name": "PT Contoh", "logo": logo}
	b, err = SheetPage(s)
	if err != nil {
		t.Fatal(err)
	}
	if out = string(b); !strings.Contains(out, `src="data:image/svg`) || strings.Contains(out, logo) {
		t.Fatalf("logo:\n%s", out)
	}
}

var pdfPage = regexp.MustCompile(`/Type\s*/Page[^s]`)

// TestSheetPDFRepeatsHeader prints 300 rows through Chromium: several pages, the header row on each of them, the
// totals line once (contract 0148 acceptance). Under heavy machine load a cold Chromium may need its whole timeout.
func TestSheetPDFRepeatsHeader(t *testing.T) {
	if FindChromium() == "" {
		t.Skip("no chromium")
	}
	b, err := SheetPage(testSheet(300))
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := PDF(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	pages := len(pdfPage.FindAll(pdf, -1))
	if pages < 3 {
		t.Fatalf("300 rows on %d pages, want several", pages)
	}
	bin, err := exec.LookPath("pdftotext")
	if err != nil {
		t.Logf("%d pages; no pdftotext to read them back", pages)
		return
	}
	f := filepath.Join(t.TempDir(), "sheet.pdf")
	if err := os.WriteFile(f, pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := exec.Command(bin, "-layout", f, "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	perPage := bytes.Split(text, []byte("\f"))
	n := 0
	for i, p := range perPage {
		if len(bytes.TrimSpace(p)) == 0 {
			continue
		}
		n++
		if !regexp.MustCompile(`Nomor\s+Pelanggan\s+Total`).Match(p) {
			t.Errorf("page %d has no header row:\n%s", i+1, p)
		}
	}
	if n != pages {
		t.Errorf("pdftotext read %d pages, the file has %d", n, pages)
	}
	if c := bytes.Count(text, []byte("Total semua baris")); c != 1 {
		t.Errorf("the totals line printed %d times, want once", c)
	}
	if !bytes.Contains(perPage[pages-1], []byte("Total semua baris")) && !bytes.Contains(perPage[len(perPage)-1], []byte("Total semua baris")) {
		t.Errorf("the totals line is not on the last page")
	}
}
