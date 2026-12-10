package imports

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// tableLookup finds records from a fixed table: model -> field -> value -> names.
type tableLookup map[string]map[string]map[string][]string

func (l tableLookup) Find(model, field, value string) ([]string, error) {
	return l[model][field][value], nil
}

func newTableLookup() tableLookup {
	return tableLookup{
		"item": {"sku": {"TH-ORI-10": {"BRG-0001"}, "TH-ORI-20": {"BRG-0002"}, "TH-ISI-5": {"BRG-0003"}}},
		"uom":  {"unit_name": {"PCS": {"UOM-01"}}, "name": {"UOM-01": {"UOM-01"}, "UOM-02": {"UOM-02"}}},
		"item_group": {"group_name": {"Snack": {"GRP-01"}, "Dingin": {"GRP-02"}},
			"name": {"GRP-01": {"GRP-01"}}},
	}
}

func csvTable(t *testing.T, s string) *Table {
	t.Helper()
	tb, err := Read([]byte(s), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func loadImport(t *testing.T, name string) (*meta.Registry, *meta.Import) {
	t.Helper()
	reg := meta.Load("testdata/apps", "", nil)
	im := reg.Imports[name]
	if im == nil {
		t.Fatalf("import %s not loaded", name)
	}
	return reg, im
}

// The .rk keys of contract 0132 §1 are read as written.
func TestParseUpdateImportKeys(t *testing.T) {
	_, im := loadImport(t, "item_upsert")
	if im.Mode != "upsert" || im.Match != "sku" || !im.Updates() || !im.Creates() {
		t.Fatalf("mode/match: %+v", im)
	}
	if g := im.Map["group"]; !g.Create || g.Match != "group_name" {
		t.Fatalf("group: %+v", g)
	}
	if u := im.Map["unit"]; !reflect.DeepEqual(u.Values, map[string]string{"pcs": "PCS", "buah": "PCS"}) {
		t.Fatalf("unit values: %+v", u.Values)
	}
	_, sc := loadImport(t, "stock_count_lines")
	if sc.Mode != "update" || sc.Creates() || sc.Lines.LinesMode() != "update" || sc.Lines.Key != "item" {
		t.Fatalf("stock_count_lines: %+v %+v", sc, sc.Lines)
	}
	_, moka := loadImport(t, "moka_item_details")
	if moka.Mode != "create" || moka.Updates() || moka.Lines.LinesMode() != "replace" {
		t.Fatalf("moka defaults: %q %q", moka.Mode, moka.Lines.LinesMode())
	}
}

// Rows of an update with lines and no group are grouped by the match column; each line keeps its sheet row, and a row
// with only parent cells adds no line.
func TestMapGroupsByMatch(t *testing.T) {
	reg, im := loadImport(t, "stock_count_lines")
	tb := csvTable(t, "Kode,Catatan,SKU,Qty\nOPN-1,awal,TH-ORI-10,4\nOPN-2,,TH-ORI-20,1\nOPN-1,,TH-ISI-5,3\nOPN-2,cek,,\n")
	m := MapWith(reg, im, tb, newTableLookup(), now, MapOpts{})
	if len(m.Errors) != 0 || len(m.Records) != 2 {
		t.Fatalf("records %d errors %+v", len(m.Records), m.Errors)
	}
	a, b := m.Records[0], m.Records[1]
	if a.Input["code"] != "OPN-1" || a.Input["note"] != "awal" || !reflect.DeepEqual(a.Rows, []int{2, 4}) || !reflect.DeepEqual(a.LineRows, []int{2, 4}) {
		t.Fatalf("OPN-1: %+v", a)
	}
	if lines := a.Input["lines"].([]map[string]any); len(lines) != 2 || lines[1]["item"] != "BRG-0003" || lines[1]["qty"] != "3" {
		t.Fatalf("OPN-1 lines: %#v", a.Input["lines"])
	}
	if !reflect.DeepEqual(b.Rows, []int{3, 5}) || !reflect.DeepEqual(b.LineRows, []int{3}) || len(b.Input["lines"].([]map[string]any)) != 1 {
		t.Fatalf("OPN-2: %+v", b)
	}
}

// values maps a cell before the lookup; create registers one target per distinct value; a value no record matches on a
// column without create is an error and is listed once with its rows; a chosen record wins over the lookup.
func TestMapLinkValuesTargetsAndUnresolved(t *testing.T) {
	reg, im := loadImport(t, "item_upsert")
	csv := "SKU,Nama,Harga,Grup,Satuan\n" +
		"TH-ORI-10,Tahu,26000,Minuman, Pcs \n" +
		"TH-BARU,Baru,9000,Minuman,buah\n" +
		"TH-LAIN,Lain,5000,Snack,lusin\n" +
		"TH-LAGI,Lagi,5000,Kue,lusin\n"
	m := MapWith(reg, im, csvTable(t, csv), newTableLookup(), now, MapOpts{})
	if u := m.Records[0].Input["unit"]; u != "UOM-01" {
		t.Fatalf("values map: %v", u)
	}
	if u := m.Records[1].Input["unit"]; u != "UOM-01" {
		t.Fatalf("values map buah: %v", u)
	}
	if len(m.Targets) != 2 || m.Targets[0].Value != "Minuman" || !reflect.DeepEqual(m.Targets[0].Rows, []int{2, 3}) ||
		m.Targets[0].Model != "item_group" || m.Targets[0].Field != "group" || m.Targets[0].Column != "Grup" ||
		!reflect.DeepEqual(m.Targets[0].Input, map[string]any{"group_name": "Minuman"}) || m.Targets[1].Value != "Kue" {
		t.Fatalf("targets: %+v", m.Targets)
	}
	if m.Records[0].Input["group"] != engine.TargetRef(0) || m.Records[1].Input["group"] != engine.TargetRef(0) ||
		m.Records[2].Input["group"] != "GRP-01" || m.Records[3].Input["group"] != engine.TargetRef(1) {
		t.Fatalf("group values: %v %v %v %v", m.Records[0].Input["group"], m.Records[1].Input["group"], m.Records[2].Input["group"], m.Records[3].Input["group"])
	}
	want := []Unresolved{{Field: "unit", Column: "Satuan", Model: "uom", Match: "unit_name", Value: "lusin", Rows: []int{4, 5}}}
	if !reflect.DeepEqual(m.Unresolved, want) {
		t.Fatalf("unresolved: %+v", m.Unresolved)
	}
	if len(m.Errors) != 2 || m.Errors[0] != (RowError{Row: 4, Column: "Satuan", Message: `Satuan dengan nama satuan "lusin" tidak ditemukan`}) {
		t.Fatalf("errors: %+v", m.Errors)
	}

	// the person maps "lusin" to an existing unit; a choice naming no record fails the row
	m = MapWith(reg, im, csvTable(t, csv), newTableLookup(), now, MapOpts{Chosen: map[string]map[string]string{"unit": {"lusin": "UOM-02"}}})
	if len(m.Errors) != 0 || len(m.Unresolved) != 0 || m.Records[2].Input["unit"] != "UOM-02" {
		t.Fatalf("chosen: %+v %+v", m.Errors, m.Unresolved)
	}
	m = MapWith(reg, im, csvTable(t, csv), newTableLookup(), now, MapOpts{Chosen: map[string]map[string]string{"unit": {"lusin": "UOM-99"}}})
	if len(m.Errors) != 2 || m.Errors[0].Message != `Satuan "UOM-99" tidak ditemukan` {
		t.Fatalf("bad choice: %+v", m.Errors)
	}
}

// A multilink cell's names are each mapped and resolved; a chosen record applies per name.
func TestMapMultilinkChosen(t *testing.T) {
	reg, im := loadImport(t, "item_prices")
	m := MapWith(reg, im, csvTable(t, "SKU,Harga,Label\nTH-ORI-10,1000,\"Snack, Baru\"\n"), newTableLookup(), now,
		MapOpts{Chosen: map[string]map[string]string{"tags": {"Baru": "GRP-01"}}})
	if len(m.Errors) != 0 || !reflect.DeepEqual(m.Records[0].Input["tags"], []any{"GRP-01"}) {
		t.Fatalf("tags: %#v %+v", m.Records[0].Input["tags"], m.Errors)
	}
}

func TestParseValues(t *testing.T) {
	reg, im := loadImport(t, "stock_count_lines")
	if v, err := ParseValues(reg, im, `{"lines.item": {"TH-LAMA": "BRG-0001"}}`); err != nil || v["lines.item"]["TH-LAMA"] != "BRG-0001" {
		t.Fatalf("lines path: %v %v", v, err)
	}
	if v, err := ParseValues(reg, im, ""); err != nil || v != nil {
		t.Fatalf("empty: %v %v", v, err)
	}
	for _, bad := range []string{`{"note": {"a": "b"}}`, `{"lines.qty": {"a": "b"}}`, `{"ghost": {"a": "b"}}`, `[1]`, `{"lines.item": {"a": ""}}`,
		`{"lines.item": null}`, "{" + strings.Repeat(" ", MaxValuesBytes) + "}"} {
		if _, err := ParseValues(reg, im, bad); err == nil {
			t.Errorf("accepted %.40q", bad)
		} else if se, ok := err.(*engine.StatusError); !ok || se.Code != "bad_values" || se.Status != 400 {
			t.Errorf("%.40q: %v", bad, err)
		}
	}
	var b strings.Builder
	b.WriteString(`{"lines.item": {`)
	for i := 0; i <= maxValues; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"v` + strings.Repeat("x", 3) + itoa(i) + `": "BRG-0001"`)
	}
	b.WriteString("}}")
	if _, err := ParseValues(reg, im, b.String()); err == nil {
		t.Fatal("more than maxValues accepted")
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

// meetLines: append keeps the stored rows first, update merges a row found by key and appends the rest, and a key
// twice in one record's rows is an error on the second row.
func TestMeetLines(t *testing.T) {
	_, im := loadImport(t, "stock_count_lines")
	stored := []map[string]any{{"name": "r1", "idx": int64(1), "item": "BRG-0001", "qty": 4.0}, {"name": "r2", "idx": int64(2), "item": "BRG-0002", "qty": 2.0}}
	file := []map[string]any{{"item": "BRG-0002", "qty": 6.0}, {"item": "BRG-0003", "qty": 3.0}}
	out, rows, err := meetLines(im, stored, file, []int{5, 6})
	if err != nil || len(out) != 3 || !reflect.DeepEqual(rows, []int{0, 5, 6}) {
		t.Fatalf("update: %v %v %v", out, rows, err)
	}
	if r := out[1].(map[string]any); r["name"] != "r2" || r["qty"] != 6.0 || r["idx"] != nil {
		t.Fatalf("merged row: %v", r)
	}
	if _, _, err := meetLines(im, stored, []map[string]any{{"item": "BRG-0003"}, {"item": "BRG-0003"}}, []int{7, 8}); err == nil ||
		*err != (RowError{Row: 8, Column: "SKU", Message: "Baris ganda: sama dengan baris 7"}) {
		t.Fatalf("duplicate key: %+v", err)
	}
	cp := *im.Lines
	cp.Mode = "append"
	im2 := *im
	im2.Lines = &cp
	out, rows, _ = meetLines(&im2, stored, file, []int{5, 6})
	if len(out) != 4 || !reflect.DeepEqual(rows, []int{0, 0, 5, 6}) {
		t.Fatalf("append: %v %v", out, rows)
	}
	cp.Mode = "replace"
	out, rows, _ = meetLines(&im2, stored, file, []int{5, 6})
	if len(out) != 2 || !reflect.DeepEqual(rows, []int{5, 6}) {
		t.Fatalf("replace: %v %v", out, rows)
	}
}

// Line diffs pair rows by position for replace and by row name otherwise.
func TestLineChanges(t *testing.T) {
	reg, _ := loadImport(t, "stock_count_lines")
	cm := reg.Model("stock_count_line")
	before := []map[string]any{{"name": "r1", "item": "BRG-0001", "qty": 4.0}, {"name": "r2", "item": "BRG-0002", "qty": 2.0}}
	after := []map[string]any{{"name": "r1", "item": "BRG-0001", "qty": 4.0}, {"name": "r2", "item": "BRG-0002", "qty": 6.0}, {"name": "r9", "item": "BRG-0003", "qty": 3.0}}
	got, cnt := lineChanges(cm, "update", before, after, []int{0, 5, 6})
	if cnt != (LineCount{Added: 1, Changed: 1}) || len(got) != 2 ||
		!reflect.DeepEqual(got[0], LineChange{Index: 2, Row: 5, Action: "changed", Fields: []FieldChange{{Field: "qty", From: 2.0, To: 6.0}}}) ||
		got[1].Action != "added" || got[1].Index != 3 || got[1].Row != 6 || len(got[1].Fields) != 2 {
		t.Fatalf("by name: %+v %+v", got, cnt)
	}
	got, cnt = lineChanges(cm, "replace", after, []map[string]any{{"name": "x", "item": "BRG-0003", "qty": 3.0}}, []int{9})
	if cnt != (LineCount{Changed: 1, Removed: 2}) || got[0].Index != 1 || got[0].Row != 9 || got[1].Action != "removed" || got[2].Index != 3 {
		t.Fatalf("replace: %+v %+v", got, cnt)
	}
}

// Templates of update imports say how records are found and that empty cells change nothing (contract 0132).
func TestTemplateUpdateNotes(t *testing.T) {
	reg, im := loadImport(t, "item_upsert")
	tp := BuildTemplate(reg, im, now)
	joined := strings.Join(tp.Notes, "\n")
	if !strings.Contains(joined, `Barang dicari lewat kolom "SKU": yang sudah ada diubah, yang belum ada dibuat.`) ||
		!strings.Contains(joined, "Sel yang kosong tidak mengubah isi yang sudah ada.") {
		t.Fatalf("upsert notes: %v", tp.Notes)
	}
	reg, im = loadImport(t, "stock_count_lines")
	joined = strings.Join(BuildTemplate(reg, im, now).Notes, "\n")
	if !strings.Contains(joined, `Impor ini hanya mengubah hitung stok yang sudah ada, dicari lewat kolom "Kode".`) ||
		!strings.Contains(joined, "Hanya draf yang bisa diubah lewat impor.") || strings.Contains(joined, "Data masuk sebagai draf") {
		t.Fatalf("update notes: %v", joined)
	}
}
