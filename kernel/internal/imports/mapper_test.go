package imports

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

type fakeLookup struct {
	skus  map[string]string // sku -> item name
	dup   map[string]bool
	err   error
	calls int
}

func (f *fakeLookup) Find(model, field, value string) ([]string, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if model == "item" && field == "sku" {
		if f.dup[value] {
			return []string{"BRG-0001", "BRG-0002"}, nil
		}
		if n, ok := f.skus[value]; ok {
			return []string{n}, nil
		}
	}
	return nil, nil
}

func newFake() *fakeLookup {
	return &fakeLookup{skus: map[string]string{
		"TH-ORI-10": "BRG-0001", "TH-ORI-20": "BRG-0002", "TH-ISI-5": "BRG-0003",
		"MN-ETM-R": "BRG-0004", "MN-EJR-R": "BRG-0005",
	}}
}

func fixture(t *testing.T) (*meta.Registry, *meta.Import) {
	t.Helper()
	reg := meta.Load("testdata/apps", "", nil)
	imp := reg.Imports["moka_item_details"]
	if imp == nil {
		t.Fatalf("import moka_item_details not loaded: %v", reg.Imports)
	}
	return reg, imp
}

func mokaTable(t *testing.T) *Table {
	t.Helper()
	data, err := os.ReadFile("testdata/moka-item-details.csv")
	if err != nil {
		t.Fatal(err)
	}
	tb, err := Read(data, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

var now = time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)

func TestMapMoka(t *testing.T) {
	reg, imp := fixture(t)
	m := Map(reg, imp, mokaTable(t), map[string]any{"outlet": "OUT-01"}, newFake(), now)
	if len(m.Errors) != 0 {
		t.Fatalf("errors: %+v", m.Errors)
	}
	if len(m.Records) != 1 {
		t.Fatalf("records: %d", len(m.Records))
	}
	r := m.Records[0]
	if r.Input["date"] != "2026-11-02" || r.Input["outlet"] != "OUT-01" || r.Input["note"] != "Moka 02/11/2026" {
		t.Fatalf("parent: %+v", r.Input)
	}
	lines := r.Input["lines"].([]map[string]any)
	if len(lines) != 8 || len(r.Rows) != 8 || r.Rows[0] != 2 || r.Rows[7] != 9 {
		t.Fatalf("lines %d rows %v", len(lines), r.Rows)
	}
	l := lines[0]
	if l["item"] != "BRG-0001" || l["qty"] != "2" || l["gross"] != int64(50000) || l["discount"] != int64(0) || l["net"] != int64(50000) {
		t.Fatalf("line 1: %#v", l)
	}
	// Refund row: Net Sales is already net of refunds.
	if lines[5]["net"] != int64(0) || lines[5]["refund"] != int64(25000) {
		t.Fatalf("line 6: %#v", lines[5])
	}
	if len(r.Keys) != 8 {
		t.Fatalf("keys: %d", len(r.Keys))
	}
	seen := map[string]bool{}
	for _, k := range r.Keys {
		if len(k) != 64 || seen[k] {
			t.Fatalf("keys not distinct hex sha256: %v", r.Keys)
		}
		seen[k] = true
	}
}

func TestMapUnknownLink(t *testing.T) {
	reg, imp := fixture(t)
	lk := newFake()
	delete(lk.skus, "MN-EJR-R")
	m := Map(reg, imp, mokaTable(t), map[string]any{"outlet": "OUT-01"}, lk, now)
	want := RowError{Row: 6, Column: "SKU", Message: `Barang dengan sku "MN-EJR-R" tidak ditemukan`}
	if len(m.Errors) != 1 || m.Errors[0] != want {
		t.Fatalf("errors: %+v", m.Errors)
	}
	if len(m.Records) != 1 {
		t.Fatalf("record with errors must still be returned")
	}
}

func TestMapLookupErrorAndCache(t *testing.T) {
	reg, imp := fixture(t)
	lk := newFake()
	m := Map(reg, imp, mokaTable(t), nil, lk, now)
	if len(m.Errors) != 0 || lk.calls != 5 {
		t.Fatalf("8 rows with 5 distinct SKUs: %d lookups, errors %+v", lk.calls, m.Errors)
	}
	lk = newFake()
	lk.err = errors.New("koneksi putus")
	m = Map(reg, imp, mokaTable(t), nil, lk, now)
	want := RowError{Row: 2, Column: "SKU", Message: "Gagal mencari Barang: koneksi putus"}
	if len(m.Errors) != 8 || m.Errors[0] != want {
		t.Fatalf("errors: %+v", m.Errors)
	}
}

func TestMapKeysSameForCSVAndXLSX(t *testing.T) {
	reg, imp := fixture(t)
	csvData, err := os.ReadFile("testdata/moka-item-details.csv")
	if err != nil {
		t.Fatal(err)
	}
	xt, err := Read(mokaXLSX(t, csvData), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if xt.Rows[0].Cells["Date"] != "46328" || xt.Rows[0].Cells["Gross Sales"] != "50000" {
		t.Fatalf("xlsx cells: %v", xt.Rows[0].Cells)
	}
	a := Map(reg, imp, mokaTable(t), nil, newFake(), now)
	b := Map(reg, imp, xt, nil, newFake(), now)
	if len(a.Errors)+len(b.Errors) != 0 || len(a.Records) != 1 || len(b.Records) != 1 {
		t.Fatalf("errors %+v %+v", a.Errors, b.Errors)
	}
	if strings.Join(a.Records[0].Keys, ",") != strings.Join(b.Records[0].Keys, ",") {
		t.Fatalf("keys differ:\n%v\n%v", a.Records[0].Keys, b.Records[0].Keys)
	}
	// a key column without a typed field is hashed as trimmed text
	tb := mokaTable(t)
	tb.Rows[0].Cells["Receipt Number"] = " DGO-0001 "
	if c := Map(reg, imp, tb, nil, newFake(), now); c.Records[0].Keys[0] != a.Records[0].Keys[0] {
		t.Fatalf("trimmed text key differs")
	}
}

func TestMapAmbiguousLink(t *testing.T) {
	reg, imp := fixture(t)
	lk := newFake()
	lk.dup = map[string]bool{"MN-EJR-R": true}
	m := Map(reg, imp, mokaTable(t), nil, lk, now)
	want := RowError{Row: 6, Column: "SKU", Message: `Barang dengan sku "MN-EJR-R" lebih dari satu`}
	if len(m.Errors) != 1 || m.Errors[0] != want {
		t.Fatalf("errors: %+v", m.Errors)
	}
}

func TestMapMissingColumn(t *testing.T) {
	reg, imp := fixture(t)
	tb := mokaTable(t)
	var hs []string
	for _, h := range tb.Headers {
		if h != "Quantity" {
			hs = append(hs, h)
		}
	}
	tb.Headers = hs
	m := Map(reg, imp, tb, nil, newFake(), now)
	want := RowError{Row: 1, Column: "Quantity", Message: `Kolom "Quantity" tidak ada di file`}
	if len(m.Errors) != 1 || m.Errors[0] != want || len(m.Records) != 0 {
		t.Fatalf("got %+v / %d records", m.Errors, len(m.Records))
	}
}

func TestMapDuplicateHeader(t *testing.T) {
	reg, imp := fixture(t)
	tb := mokaTable(t)
	tb.Headers = append(tb.Headers, "SKU")
	m := Map(reg, imp, tb, nil, newFake(), now)
	want := RowError{Row: 1, Column: "SKU", Message: `Kolom "SKU" ada lebih dari satu di file`}
	if len(m.Errors) != 1 || m.Errors[0] != want || len(m.Records) != 0 {
		t.Fatalf("got %+v", m.Errors)
	}
}

func TestMapDuplicateRow(t *testing.T) {
	reg, imp := fixture(t)
	tb := mokaTable(t)
	dup := Row{Num: 10, Cells: map[string]string{}}
	for k, v := range tb.Rows[0].Cells {
		dup.Cells[k] = v
	}
	tb.Rows = append(tb.Rows, dup)
	m := Map(reg, imp, tb, nil, newFake(), now)
	want := RowError{Row: 10, Column: "Date", Message: "Baris ganda: sama dengan baris 2"}
	if len(m.Errors) != 1 || m.Errors[0] != want {
		t.Fatalf("errors: %+v", m.Errors)
	}
}

func TestMapSameItemOtherModifiers(t *testing.T) {
	reg, imp := fixture(t)
	tb := mokaTable(t)
	// the same item and variant on one receipt, once plain and once with a modifier, are two lines
	again := Row{Num: 10, Cells: map[string]string{}}
	for k, v := range tb.Rows[0].Cells {
		again.Cells[k] = v
	}
	again.Cells["Modifiers"] = "Extra keju"
	tb.Rows = append(tb.Rows, again)
	m := Map(reg, imp, tb, nil, newFake(), now)
	if len(m.Errors) != 0 {
		t.Fatalf("errors: %+v", m.Errors)
	}
	if r := m.Records[0]; len(r.Keys) != 9 || r.Keys[0] == r.Keys[8] {
		t.Fatalf("keys: %v", r.Keys)
	}
}

func TestMapBadCell(t *testing.T) {
	reg, imp := fixture(t)
	tb := mokaTable(t)
	tb.Rows[2].Cells["Gross Sales"] = "abc"
	m := Map(reg, imp, tb, nil, newFake(), now)
	if len(m.Errors) != 1 || m.Errors[0].Row != 4 || m.Errors[0].Column != "Gross Sales" || !strings.Contains(m.Errors[0].Message, "harus angka") {
		t.Fatalf("errors: %+v", m.Errors)
	}
}

func formulaImport(imp *meta.Import) *meta.Import {
	i2 := *imp
	l := *imp.Lines
	l.Map = map[string]meta.MapValue{"item": imp.Lines.Map["item"], "net": {CEL: "int(row['Net Sales']) - int(row['Refunds'])"}}
	l.MapOrder = []string{"item", "net"}
	i2.Lines = &l
	return &i2
}

func TestMapFormula(t *testing.T) {
	reg, imp := fixture(t)
	m := Map(reg, formulaImport(imp), mokaTable(t), nil, newFake(), now)
	if len(m.Errors) != 0 {
		t.Fatalf("errors: %+v", m.Errors)
	}
	lines := m.Records[0].Input["lines"].([]map[string]any)
	if lines[0]["net"] != int64(50000) || lines[5]["net"] != int64(-25000) {
		t.Fatalf("lines: %#v %#v", lines[0], lines[5])
	}
}

func TestMapFormulaFailure(t *testing.T) {
	reg, imp := fixture(t)
	tb := mokaTable(t)
	tb.Rows[0].Cells["Refunds"] = "x"
	m := Map(reg, formulaImport(imp), tb, nil, newFake(), now)
	if len(m.Errors) != 1 || m.Errors[0].Row != 2 || !strings.HasPrefix(m.Errors[0].Message, "Rumus untuk net gagal: ") {
		t.Fatalf("errors: %+v", m.Errors)
	}
}

func TestMapNoGroupOneRecordPerRow(t *testing.T) {
	reg, imp := fixture(t)
	i2 := *imp
	i2.Group = nil
	m := Map(reg, &i2, mokaTable(t), nil, newFake(), now)
	if len(m.Records) != 8 || len(m.Errors) != 0 {
		t.Fatalf("records %d errors %+v", len(m.Records), m.Errors)
	}
}

// TestMapMultilink: a multilink cell is a comma-separated list, each name found as a link's cell is (match included),
// repeats dropped; one name that is not found fails the row (contract 0115 §6).
func TestMapMultilink(t *testing.T) {
	apps := t.TempDir()
	if err := os.CopyFS(apps, os.DirFS("testdata/apps")); err != nil {
		t.Fatal(err)
	}
	p := apps + "/fnb/models/item.rk"
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, []byte("  - {name: related, type: multilink, to: item, label: {id: Terkait}}\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := meta.Load(apps, "", nil)
	if f := reg.Models["item"].Field("related"); f == nil || f.Type != "multilink" {
		t.Fatalf("item.related not loaded: %+v", f)
	}
	imp := &meta.Import{Name: "items", Model: "item", Source: "csv", Per: "org", HeaderRow: 1,
		Map:      map[string]meta.MapValue{"item_name": {Column: "Nama"}, "related": {Column: "Terkait", Match: "sku"}},
		MapOrder: []string{"item_name", "related"}}
	tb, err := Read([]byte("Nama,Terkait\nTeh manis,\"TH-ORI-10, TH-ISI-5,TH-ORI-10\"\nTeh tawar,\nMie,\"MN-ETM-R, TIDAK-ADA\"\n"), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	m := Map(reg, imp, tb, nil, newFake(), now)
	if len(m.Records) != 3 {
		t.Fatalf("records: %d", len(m.Records))
	}
	got, ok := m.Records[0].Input["related"].([]any)
	if !ok || len(got) != 2 || got[0] != "BRG-0001" || got[1] != "BRG-0003" {
		t.Fatalf("row 1 related: %#v", m.Records[0].Input["related"])
	}
	if _, set := m.Records[1].Input["related"]; set {
		t.Fatalf("an empty cell set the field: %#v", m.Records[1].Input)
	}
	want := RowError{Row: 4, Column: "Terkait", Message: `Barang dengan sku "TIDAK-ADA" tidak ditemukan`}
	if len(m.Errors) != 1 || m.Errors[0] != want {
		t.Fatalf("errors: %+v", m.Errors)
	}
}
