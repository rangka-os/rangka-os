package api

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The summary text: the name and day, KPI lines with the previous period, a table's first lines with Rp and the
// count of the rest, the totals line, and the link always last within DeliveryMaxText (contract 0121 §4).
func TestDeliveryText(t *testing.T) {
	day := idDate(time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC))
	if day != "Senin, 2 Nov 2026" {
		t.Fatalf("day %q", day)
	}
	tb := &table{head: [][]string{{"Pelanggan", "Total"}}, numeric: []bool{false, true}, money: []bool{false, true}, foot: []string{"Total", "3900000"}}
	for i := 0; i < 12; i++ {
		tb.body = append(tb.body, []string{fmt.Sprintf("Pelanggan %d", i), "325000"})
	}
	doc := &deliveryDoc{title: "Penjualan", sub: "Periode 7 hari sampai 2026-11-02", sections: []section{
		{title: "Omzet", kpis: [][2]string{{"Nilai", "Rp 12.500.000"}, {"Periode sebelumnya", "Rp 10.000.000"}}},
		{title: "Per pelanggan", t: tb},
	}}
	txt := deliveryText("Ringkasan Senin", day, doc, "https://toko.id/app/#/d/sales")
	for _, want := range []string{"Ringkasan Senin\nSenin, 2 Nov 2026\nPeriode 7 hari", "Omzet: Rp 12.500.000 (sebelumnya Rp 10.000.000)",
		"Per pelanggan:\n- Pelanggan 0 · Rp 325.000", "… dan 7 baris lagi", "Total · Rp 3.900.000"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing %q in\n%s", want, txt)
		}
	}
	if !strings.HasSuffix(txt, "Buka di aplikasi: https://toko.id/app/#/d/sales") {
		t.Fatalf("link not last:\n%s", txt)
	}
	// a long table is cut so the text and its link fit one WhatsApp message
	long := &table{numeric: []bool{false}, money: []bool{false}, total: 500}
	for i := 0; i < 500; i++ {
		long.body = append(long.body, []string{strings.Repeat("x", 80)})
	}
	big := &deliveryDoc{title: "Besar", sections: []section{{t: long}, {t: long}}}
	for i := 0; i < 60; i++ {
		big.sections = append(big.sections, section{title: fmt.Sprintf("Bagian %d", i), t: long})
	}
	out := deliveryText("Besar", day, big, "https://toko.id/app/")
	if n := utf8.RuneCountInString(out); n > DeliveryMaxText || !strings.Contains(out, "baris lagi") || !strings.HasSuffix(out, "https://toko.id/app/") {
		t.Fatalf("cut text: %d runes\n%s", n, out[len(out)-200:])
	}
}
