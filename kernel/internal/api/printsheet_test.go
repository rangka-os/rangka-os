package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

func printModel() *meta.Model {
	return &meta.Model{Name: "sales_invoice", Label: meta.Label{"id": "Faktur penjualan"}, Fields: []*meta.Field{
		{Name: "state", Type: "select", Label: meta.Label{"id": "Keadaan"}, Options: []meta.Option{
			{Value: "paid", Label: meta.Label{"id": "Lunas"}}, {Value: "open", Label: meta.Label{"id": "Belum lunas"}}}},
		{Name: "grand_total", Type: "currency", Label: meta.Label{"id": "Total"}},
		{Name: "qty", Type: "int", Label: meta.Label{"id": "Jumlah"}},
		{Name: "disc", Type: "percent", Label: meta.Label{"id": "Diskon"}},
		{Name: "rating", Type: "rating", Label: meta.Label{"id": "Nilai"}},
		{Name: "note", Type: "data", Label: meta.Label{"id": "Catatan"}},
		{Name: "phone", Type: "data", Label: meta.Label{"id": "Telepon"}},
		{Name: "lunas", Type: "check", Label: meta.Label{"id": "Lunas?"}},
		{Name: "items", Type: "table", Of: "sales_invoice_item"},
	}}
}

// Contract 0148 §3: a filter in the owner's words, clause by clause; anything else as written.
func TestFilterLines(t *testing.T) {
	m := printModel()
	for src, want := range map[string]string{
		`state in ['paid', 'open']`:                         "Keadaan=Lunas, Belum lunas",
		`!(state in ['paid'])`:                              "Keadaan=bukan Lunas",
		`grand_total >= 1000000 && qty < 5`:                 "Total=≥ Rp 1.000.000|Jumlah=< 5",
		`(state == 'paid') && note.contains('ab')`:          "Keadaan=Lunas|Catatan=memuat “ab”",
		`note == null && lunas == true && status == 'paid'`: "Catatan=(kosong)|Lunas?=Ya|Status=Lunas",
		`note != null && docstatus == 1`:                    "Catatan=terisi|Status dokumen=Diajukan",
		`note != 'x'`:                                       "Catatan=bukan x",
		// not described: a path, an ||, a function, a table, an unknown name, a syntax error
		`customer.city == 'Bandung'`:        "Filter=customer.city == 'Bandung'",
		`state == 'paid' || qty > 1`:        "Filter=state == 'paid' || qty > 1",
		`state == 'paid' && size(note) > 1`: "Filter=state == 'paid' && size(note) > 1",
		`items == null`:                     "Filter=items == null",
		`nihil == 1`:                        "Filter=nihil == 1",
		`state ==`:                          "Filter=state ==",
	} {
		var got []string
		for _, l := range filterLines(m, nil, src) {
			got = append(got, l[0]+"="+l[1])
		}
		if g := strings.Join(got, "|"); g != want {
			t.Errorf("%s:\n got %s\nwant %s", src, g, want)
		}
	}
	long := "note == '" + strings.Repeat("x", 400) + "' || qty > 1"
	if l := filterLines(m, nil, long); len([]rune(l[0][1])) != maxFilterText+1 || !strings.HasSuffix(l[0][1], "…") {
		t.Fatalf("a long filter is cut: %d", len([]rune(l[0][1])))
	}
	// a view's filter rows read the same
	rows := []engine.FilterRow{{Field: "state", Op: "not_in", Value: []any{"open"}}, {Field: "qty", Op: "gt", Value: 2.0},
		{Field: "note", Op: "contains", Value: "o'k"}}
	var got []string
	for _, l := range filterLines(m, nil, rowsFilter(rows)) {
		got = append(got, l[0]+"="+l[1])
	}
	if g := strings.Join(got, "|"); g != "Keadaan=bukan Belum lunas|Jumlah=> 2|Catatan=memuat “o'k”" {
		t.Fatalf("filter rows: %s", g)
	}
}

// Contract 0148 §4: the totals line sums currency, int, float and percent over every row, also past the print cut.
func TestListTable(t *testing.T) {
	m := printModel()
	cols := []*meta.Field{{Name: "name", Type: "data", Label: meta.Label{"id": "Nomor"}}, m.Field("state"), m.Field("grand_total"),
		m.Field("qty"), m.Field("disc"), m.Field("rating")}
	var rows []store.Record
	for i := 0; i < ListPrintMax+5; i++ {
		rows = append(rows, store.Record{"name": fmt.Sprintf("SINV-%d", i), "state": "paid", "grand_total": int64(1000), "qty": 2.0, "disc": 0.5, "rating": 3})
	}
	tb := listTable("Faktur penjualan", nil, m, cols, rows)
	if len(tb.body) != ListPrintMax {
		t.Fatalf("printed %d rows, want %d", len(tb.body), ListPrintMax)
	}
	if strings.Join(tb.head[0], "|") != "Nomor|Keadaan|Total|Jumlah|Diskon|Nilai" || tb.body[0][1] != "Lunas" {
		t.Fatalf("head %v, first row %v", tb.head, tb.body[0])
	}
	n := ListPrintMax + 5
	want := []string{"Total semua 10.005 baris", "", fmt.Sprint(1000 * n), fmt.Sprint(2 * n), fmt.Sprint(0.5 * float64(n)), ""}
	if strings.Join(tb.foot, "|") != strings.Join(want, "|") {
		t.Fatalf("foot %q, want %q", tb.foot, want)
	}
	if !tb.numeric[2] || !tb.money[2] || !tb.percent[4] || !tb.numeric[5] || tb.numeric[1] {
		t.Fatalf("column kinds: %v %v %v", tb.numeric, tb.money, tb.percent)
	}
	// nothing to sum: no totals line; no rows: none either
	if tb := listTable("x", nil, m, cols[:2], rows[:3]); tb.foot != nil {
		t.Fatalf("foot without number columns: %v", tb.foot)
	}
	if tb := listTable("x", nil, m, cols, nil); tb.foot != nil || len(tb.body) != 0 {
		t.Fatalf("empty list: %v", tb.foot)
	}
	// a number in the first column: the label leaves it its cell
	if tb := listTable("x", nil, m, []*meta.Field{m.Field("grand_total")}, rows[:2]); tb.foot[0] != "2000" {
		t.Fatalf("first-column sum: %v", tb.foot)
	}
}

// A text column keeps its digits as written (a phone number is not grouped); number columns are grouped, money with Rp.
func TestPrintSheetCells(t *testing.T) {
	m := printModel()
	cols := []*meta.Field{m.Field("phone"), m.Field("grand_total"), m.Field("disc"), m.Field("qty")}
	tb := listTable("x", nil, m, cols, []store.Record{{"phone": "08123456789", "grand_total": int64(1250000), "disc": 12.5, "qty": int64(1500)}})
	s := sheetCells(tb)
	if got := strings.Join(s.Body[0], "|"); got != "08123456789|Rp 1.250.000|12,50%|1.500" {
		t.Fatalf("cells %s", got)
	}
	if got := strings.Join(s.Foot, "|"); got != "Total semua 1 baris|Rp 1.250.000|12,50%|1.500" {
		t.Fatalf("foot %s", got)
	}
}
