package imports

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// DB tests of contract 0132: imports that update records, child rows and link values.

func mustUpdate(t *testing.T, s *Service, a engine.Actor, model, name string, patch map[string]any) {
	t.Helper()
	if _, err := s.Engine.Update(context.Background(), a, model, name, patch); err != nil {
		t.Fatalf("update %s %s: %v", model, name, err)
	}
}

func mustCreate(t *testing.T, s *Service, a engine.Actor, model string, in map[string]any) string {
	t.Helper()
	res, err := s.Engine.Create(context.Background(), a, model, in)
	if err != nil {
		t.Fatalf("create %s: %v", model, err)
	}
	return fmt.Sprint(res.Record["name"])
}

func record(t *testing.T, s *Service, a engine.Actor, model, name string) store.Record {
	t.Helper()
	rec, err := s.Engine.Get(context.Background(), a, model, name)
	if err != nil {
		t.Fatalf("get %s %s: %v", model, name, err)
	}
	return rec
}

func count(t *testing.T, s *Service, a engine.Actor, model string) int64 {
	t.Helper()
	n, err := store.Count(context.Background(), s.DB, a.Org, model)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func versions(t *testing.T, s *Service) int64 {
	t.Helper()
	res, err := s.DB.Query(context.Background(), "select count(*) from rk_record_versions")
	if err != nil {
		t.Fatal(err)
	}
	return res.Rows[0][0].(int64)
}

func errorsByRow(errs []RowError) map[int]RowError {
	out := map[int]RowError{}
	for _, e := range errs {
		if _, ok := out[e.Row]; !ok {
			out[e.Row] = e
		}
	}
	return out
}

// An update preview lists the changed fields per row and the records it leaves alone, and writes nothing; its commit
// changes only the changed records.
func TestUpdatePreviewDiffAndCommit(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	mustUpdate(t, s, a, "item", "BRG-0001", map[string]any{"rate": 20000})
	b1, b2 := record(t, s, a, "item", "BRG-0001"), record(t, s, a, "item", "BRG-0002")
	v0 := versions(t, s)

	p, err := s.Preview(ctx, a, "item_prices", "harga.csv", []byte("SKU,Harga,Label\nTH-ORI-10,25000,\nTH-ORI-20,,\nTH-XX,1000,\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Mode != "update" || p.Updated != 1 || p.Unchanged != 1 || p.Created != 0 || len(p.Changes) != 2 {
		t.Fatalf("preview: mode %s updated %d unchanged %d created %d changes %+v", p.Mode, p.Updated, p.Unchanged, p.Created, p.Changes)
	}
	c := p.Changes[0]
	if c.Row != 2 || c.Action != "update" || c.Name != "BRG-0001" || fmt.Sprint(c.Match) != "TH-ORI-10" || len(c.Fields) != 1 ||
		c.Fields[0].Field != "rate" || fmt.Sprint(c.Fields[0].From) != "20000" || fmt.Sprint(c.Fields[0].To) != "25000" {
		t.Fatalf("change 1: %+v", c)
	}
	if p.Changes[1].Action != "unchanged" || p.Changes[1].Name != "BRG-0002" || len(p.Changes[1].Fields) != 0 {
		t.Fatalf("change 2: %+v", p.Changes[1])
	}
	want := RowError{Row: 4, Column: "SKU", Message: `Barang dengan sku "TH-XX" tidak ditemukan`}
	if len(p.Errors) != 1 || p.Errors[0] != want {
		t.Fatalf("errors: %+v", p.Errors)
	}
	// the dry run changed nothing
	if a1 := record(t, s, a, "item", "BRG-0001"); a1["rate"] != b1["rate"] || a1["modified_at"] != b1["modified_at"] {
		t.Fatalf("preview wrote: %v %v", a1["rate"], a1["modified_at"])
	}
	if v := versions(t, s); v != v0 {
		t.Fatalf("preview wrote %d history versions", v-v0)
	}
	_, err = s.Commit(ctx, a, "item_prices", p.ID)
	wantStatus(t, err, 422, "import_errors")

	p, err = s.Preview(ctx, a, "item_prices", "harga2.csv", []byte("SKU,Harga,Label\nTH-ORI-10,25000,\nTH-ORI-20,,\n"), "")
	if err != nil || len(p.Errors) != 0 {
		t.Fatalf("preview 2: %v %+v", err, p.Errors)
	}
	got, err := s.Get(ctx, a, "item_prices", p.ID) // the entry reads back the same review
	if err != nil || got.Updated != 1 || got.Unchanged != 1 || len(got.Changes) != 2 || got.Mode != "update" {
		t.Fatalf("get: %v %+v", err, got)
	}
	cm, err := s.Commit(ctx, a, "item_prices", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cm.Records, []string{"BRG-0001"}) || cm.Status != "committed" {
		t.Fatalf("commit: %+v", cm)
	}
	if a1 := record(t, s, a, "item", "BRG-0001"); fmt.Sprint(a1["rate"]) != "25000" {
		t.Fatalf("rate after commit: %v", a1["rate"])
	}
	if a2 := record(t, s, a, "item", "BRG-0002"); a2["modified_at"] != b2["modified_at"] {
		t.Fatal("an unchanged record was written")
	}
	// the record's history says it came from an import
	res, err := s.DB.Query(ctx, "select via from rk_record_versions where model = 'item' and name = 'BRG-0001' order by id desc limit 1")
	if err == nil && len(res.Rows) == 1 && fmt.Sprint(res.Rows[0][0]) != "import" {
		t.Fatalf("via %v", res.Rows[0][0])
	}
	// an identical file again is a duplicate in every mode
	p, err = s.Preview(ctx, a, "item_prices", "harga2.csv", []byte("SKU,Harga,Label\nTH-ORI-10,25000,\nTH-ORI-20,,\n"), "")
	if err != nil || !p.Duplicate {
		t.Fatalf("same file: %v %+v", err, p)
	}
	// the listing leaves the changes out
	list, _, err := s.List(ctx, a, "item_prices")
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %v %d", err, len(list))
	}
	if b, _ := list[0].MarshalJSON(); strings.Contains(string(b), `"changes"`) || !strings.Contains(string(b), `"updated"`) {
		t.Fatalf("listing: %s", b)
	}
}

// An upsert updates found records and creates missing ones and their missing link targets; unresolved values are
// mapped by the person; nothing exists before the commit.
func TestUpsertCreatesRecordsTargetsAndMappedValues(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	pcs := mustCreate(t, s, a, "uom", map[string]any{"unit_name": "PCS", "code": "pcs"})
	lusin := mustCreate(t, s, a, "uom", map[string]any{"unit_name": "Lusin", "code": "lsn"})
	csv := []byte("SKU,Nama,Harga,Grup,Satuan\nTH-ORI-10,Tahu Original 10,26000,Minuman,pcs\nTH-BARU,Tahu Baru,9000,Minuman,buah\nTH-LAIN,Tahu Lain,5000,Snack,lsn\n")
	p, err := s.Preview(ctx, a, "item_upsert", "barang.csv", csv, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Unresolved) != 1 || !reflect.DeepEqual(p.Unresolved[0], Unresolved{Field: "unit", Column: "Satuan", Model: "uom", Match: "unit_name", Value: "lsn", Rows: []int{4}}) {
		t.Fatalf("unresolved: %+v", p.Unresolved)
	}
	if len(p.Creates) != 2 || p.Creates[0].Value != "Minuman" || !reflect.DeepEqual(p.Creates[0].Rows, []int{2, 3}) || p.Creates[1].Value != "Snack" {
		t.Fatalf("creates: %+v", p.Creates)
	}
	if len(p.Errors) != 1 || p.Errors[0].Row != 4 {
		t.Fatalf("errors: %+v", p.Errors)
	}
	if p.Updated != 1 || p.Created != 1 || len(p.Changes) != 2 {
		t.Fatalf("counts: %+v", p)
	}
	up := p.Changes[0]
	fields := map[string]FieldChange{}
	for _, f := range up.Fields {
		fields[f.Field] = f
	}
	if up.Action != "update" || fmt.Sprint(fields["rate"].To) != "26000" || fields["group"].To != "Minuman" || fields["unit"].To != pcs || fields["group"].From != nil {
		t.Fatalf("update change: %+v", up)
	}
	cr := p.Changes[1]
	if cr.Action != "create" || cr.Row != 3 || cr.Name != "" || fmt.Sprint(cr.Match) != "TH-BARU" {
		t.Fatalf("create change: %+v", cr)
	}
	if n := count(t, s, a, "item_group"); n != 0 {
		t.Fatalf("preview created %d groups", n)
	}
	if len(p.Preview) < 2 || p.Preview[1]["group"] != "Minuman" { // a target shows as its value, not its placeholder
		t.Fatalf("preview group: %v", p.Preview)
	}
	if n := count(t, s, a, "item"); n != 5 {
		t.Fatalf("preview created items: %d", n)
	}

	// a mapping naming no record, a bad key
	p2, err := s.PreviewWith(ctx, a, "item_upsert", "barang.csv", csv, PreviewOpts{ValuesJSON: `{"unit": {"lsn": "UOM-99"}}`})
	if err != nil || len(p2.Errors) != 1 || p2.Errors[0].Message != `Satuan "UOM-99" tidak ditemukan` {
		t.Fatalf("bad choice: %v %+v", err, p2)
	}
	_, err = s.PreviewWith(ctx, a, "item_upsert", "barang.csv", csv, PreviewOpts{ValuesJSON: `{"rate": {"a": "b"}}`})
	wantStatus(t, err, 400, "bad_values")

	p, err = s.PreviewWith(ctx, a, "item_upsert", "barang.csv", csv, PreviewOpts{ValuesJSON: `{"unit": {"lsn": "` + lusin + `"}}`})
	if err != nil || len(p.Errors) != 0 || len(p.Unresolved) != 0 || p.Created != 2 || p.Updated != 1 {
		t.Fatalf("mapped: %v %+v", err, p)
	}
	if p.Values["unit"]["lsn"] != lusin {
		t.Fatalf("values kept: %+v", p.Values)
	}
	cm, err := s.Commit(ctx, a, "item_upsert", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.Records) != 3 || cm.Records[0] != "BRG-0001" {
		t.Fatalf("records: %v", cm.Records)
	}
	if n := count(t, s, a, "item_group"); n != 2 {
		t.Fatalf("groups: %d", n)
	}
	baru := record(t, s, a, "item", cm.Records[1])
	g := record(t, s, a, "item_group", fmt.Sprint(baru["group"]))
	if baru["sku"] != "TH-BARU" || g["group_name"] != "Minuman" || baru["unit"] != pcs {
		t.Fatalf("created item: %v group %v", baru, g)
	}
	if one := record(t, s, a, "item", "BRG-0001"); one["group"] != baru["group"] || fmt.Sprint(one["rate"]) != "26000" {
		t.Fatalf("updated item: %v", one)
	}
	if lain := record(t, s, a, "item", cm.Records[2]); lain["unit"] != lusin {
		t.Fatalf("mapped unit: %v", lain["unit"])
	}
}

// A link target the import cannot create (a required field the file does not give) is a row error on its first row;
// the records using it are not tried.
func TestLinkTargetRefused(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	im := s.Engine.Reg().Imports["item_upsert"]
	mv := im.Map["unit"]
	mv.Create = true
	im.Map["unit"] = mv
	defer func() { mv.Create = false; im.Map["unit"] = mv }()
	p, err := s.Preview(ctx, a, "item_upsert", "u.csv", []byte("SKU,Nama,Harga,Grup,Satuan\nTH-BARU,Tahu Baru,9000,,Kodi\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Errors) != 1 || p.Errors[0].Row != 2 || p.Errors[0].Column != "Satuan" || !strings.HasPrefix(p.Errors[0].Message, `Gagal membuat Satuan "Kodi": `) {
		t.Fatalf("errors: %+v", p.Errors)
	}
	if p.Created != 0 || len(p.Changes) != 0 {
		t.Fatalf("a record using the failed target was counted: %+v", p.Changes)
	}
}

// Child rows: update by key changes a row and appends another (computed parent fields follow); append adds; replace
// pairs by position; a line's own check failure names its source row and column.
func TestChildRowsModes(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	hs := mustCreate(t, s, a, "stock_count", map[string]any{"code": "OPN-1", "lines": []any{
		map[string]any{"item": "BRG-0001", "qty": 4}, map[string]any{"item": "BRG-0002", "qty": 2}}})
	csv := []byte("Kode,Catatan,SKU,Qty\nOPN-1,,TH-ORI-20,6\nOPN-1,,TH-ISI-5,3\n")
	p, err := s.Preview(ctx, a, "stock_count_lines", "opname.csv", csv, "")
	if err != nil || len(p.Errors) != 0 || len(p.Changes) != 1 {
		t.Fatalf("preview: %v %+v", err, p)
	}
	c := p.Changes[0]
	if c.Name != hs || c.LinesCount == nil || *c.LinesCount != (LineCount{Added: 1, Changed: 1}) || len(c.Lines) != 2 {
		t.Fatalf("change: %+v %+v", c, c.LinesCount)
	}
	if l := c.Lines[0]; l.Index != 2 || l.Row != 2 || l.Action != "changed" || len(l.Fields) != 1 || l.Fields[0].Field != "qty" ||
		fmt.Sprint(l.Fields[0].From) != "2" || fmt.Sprint(l.Fields[0].To) != "6" {
		t.Fatalf("changed line: %+v", l)
	}
	if l := c.Lines[1]; l.Index != 3 || l.Row != 3 || l.Action != "added" {
		t.Fatalf("added line: %+v", l)
	}
	if len(c.Fields) != 1 || c.Fields[0].Field != "total_qty" || fmt.Sprint(c.Fields[0].To) != "13" {
		t.Fatalf("computed parent field: %+v", c.Fields)
	}
	if _, err := s.Commit(ctx, a, "stock_count_lines", p.ID); err != nil {
		t.Fatal(err)
	}
	lines := rowsOf(record(t, s, a, "stock_count", hs)["lines"])
	if len(lines) != 3 || lines[1]["item"] != "BRG-0002" || fmt.Sprint(lines[1]["qty"]) != "6" || lines[2]["item"] != "BRG-0003" {
		t.Fatalf("lines after: %v", lines)
	}

	// a line's own check (qty min 0) names its row and column; a key twice in one record is an error
	p, err = s.Preview(ctx, a, "stock_count_lines", "neg.csv", []byte("Kode,Catatan,SKU,Qty\nOPN-1,,TH-ORI-10,1\nOPN-1,,MN-ETM-R,-1\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if e := errorsByRow(p.Errors)[3]; e.Column != "Qty" || e.Message == "" {
		t.Fatalf("line check: %+v", p.Errors)
	}
	p, err = s.Preview(ctx, a, "stock_count_lines", "dup.csv", []byte("Kode,Catatan,SKU,Qty\nOPN-1,,TH-ORI-10,1\nOPN-1,,TH-ORI-10,2\n"), "")
	if err != nil || len(p.Errors) != 1 || p.Errors[0] != (RowError{Row: 3, Column: "SKU", Message: "Baris ganda: sama dengan baris 2"}) {
		t.Fatalf("dup key: %v %+v", err, p.Errors)
	}

	// a row with only parent cells changes the parent and keeps the lines
	p, err = s.Preview(ctx, a, "stock_count_lines", "note.csv", []byte("Kode,Catatan,SKU,Qty\nOPN-1,dicek,,\n"), "")
	if err != nil || len(p.Errors) != 0 || len(p.Changes) != 1 || p.Changes[0].LinesCount != nil || len(p.Changes[0].Fields) != 1 || p.Changes[0].Fields[0].Field != "note" {
		t.Fatalf("parent only: %v %+v", err, p.Changes)
	}

	im := s.Engine.Reg().Imports["stock_count_lines"]
	saved := *im.Lines
	defer func() { *im.Lines = saved }()
	im.Lines.Mode, im.Lines.Key = "append", ""
	p, err = s.Preview(ctx, a, "stock_count_lines", "append.csv", []byte("Kode,Catatan,SKU,Qty\nOPN-1,,TH-ORI-10,1\n"), "")
	if err != nil || len(p.Errors) != 0 || *p.Changes[0].LinesCount != (LineCount{Added: 1}) || p.Changes[0].Lines[0].Index != 4 {
		t.Fatalf("append: %v %+v", err, p.Changes)
	}
	im.Lines.Mode = "replace"
	p, err = s.Preview(ctx, a, "stock_count_lines", "replace.csv", []byte("Kode,Catatan,SKU,Qty\nOPN-1,,TH-ISI-5,3\n"), "")
	if err != nil || len(p.Errors) != 0 || *p.Changes[0].LinesCount != (LineCount{Changed: 1, Removed: 2}) {
		t.Fatalf("replace: %v %+v", err, p.Changes)
	}
	if _, err := s.Commit(ctx, a, "stock_count_lines", p.ID); err != nil {
		t.Fatal(err)
	}
	if lines := rowsOf(record(t, s, a, "stock_count", hs)["lines"]); len(lines) != 1 || lines[0]["item"] != "BRG-0003" {
		t.Fatalf("replaced lines: %v", lines)
	}
}

// Updates go through the save path: a field's check (0111), read_only_if, a workflow state's editable fields (0107),
// a submitted document (drafts only) and a conditional write grant each refuse their own row.
func TestUpdateSavePathRefusals(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	line := func() []any { return []any{map[string]any{"item": "BRG-0001", "qty": 1}} }
	mustCreate(t, s, a, "stock_count", map[string]any{"code": "A", "lines": line()})
	mustCreate(t, s, a, "stock_count", map[string]any{"code": "B", "locked": true, "note": "terkunci", "lines": line()})
	c := mustCreate(t, s, a, "stock_count", map[string]any{"code": "C", "lines": line()})
	d := mustCreate(t, s, a, "stock_count", map[string]any{"code": "D", "lines": line()})
	for _, step := range []struct{ name, tr string }{{c, "periksa"}, {d, "periksa"}, {d, "selesaikan"}} {
		if _, err := s.Engine.Transition(ctx, a, "stock_count", step.name, step.tr, nil); err != nil {
			t.Fatalf("transition %s %s: %v", step.name, step.tr, err)
		}
	}
	csv := "Kode,Catatan,SKU,Qty\nA,,TH-ORI-10,-5\nB,ubah,,\nC,,TH-ORI-10,9\nD,x,,\n"
	p, err := s.Preview(ctx, a, "stock_count_lines", "save.csv", []byte(csv), "")
	if err != nil {
		t.Fatal(err)
	}
	by := errorsByRow(p.Errors)
	t.Logf("save path errors: %+v", p.Errors)
	if e := by[2]; e.Column != "Qty" || !strings.Contains(e.Message, "Qty minimal 0") {
		t.Errorf("field check: %+v", by[2])
	}
	if e := by[3]; e.Column != "Catatan" || !strings.Contains(e.Message, "tidak bisa diubah") {
		t.Errorf("read_only_if: %+v", by[3])
	}
	if e := by[4]; !strings.HasPrefix(e.Message, "Terkunci di tahap") {
		t.Errorf("workflow lock: %+v", by[4])
	}
	if e := by[5]; e.Column != "Kode" || e.Message != "Data ini sudah bukan draf" {
		t.Errorf("not draft: %+v", by[5])
	}
	if len(p.Changes) != 0 || p.Updated != 0 {
		t.Errorf("changes of refused rows: %+v", p.Changes)
	}

	// a member whose write grant does not hold on a record gets a row error, not a refusal of the upload
	counter := engine.Actor{Org: a.Org, ID: "hitung@example.com", Roles: []string{"counter"}, Human: true}
	p, err = s.Preview(ctx, counter, "stock_count_lines", "counter.csv", []byte("Kode,Catatan,SKU,Qty\nB,,TH-ORI-10,2\nA,,TH-ORI-10,2\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	if e := errorsByRow(p.Errors)[2]; !strings.Contains(e.Message, "tidak punya izin untuk mengubah") {
		t.Fatalf("permission row error: %+v", p.Errors)
	}
	if p.Updated != 1 || len(p.Changes) != 1 || p.Changes[0].Row != 3 {
		t.Fatalf("the allowed row: %+v", p.Changes)
	}
}

// Trees and multilinks: a parent change runs the tree checks (0112) and a multilink cell replaces the whole list (0115).
func TestUpdateTreeParentAndMultilink(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	minuman := mustCreate(t, s, a, "item_group", map[string]any{"group_name": "Minuman", "is_group": true})
	dingin := mustCreate(t, s, a, "item_group", map[string]any{"group_name": "Dingin", "is_group": true, "parent_group": minuman})
	p, err := s.Preview(ctx, a, "item_groups", "g.csv", []byte("Nama,Induk\nMinuman,Dingin\n"), "")
	if err != nil || len(p.Errors) != 1 || p.Errors[0].Row != 2 || !strings.Contains(p.Errors[0].Message, "turunannya") {
		t.Fatalf("tree cycle: %v %+v", err, p.Errors)
	}

	p, err = s.Preview(ctx, a, "item_prices", "t.csv", []byte("SKU,Harga,Label\nTH-ORI-10,,\"Minuman, Dingin\"\n"), "")
	if err != nil || len(p.Errors) != 0 || len(p.Changes) != 1 || len(p.Changes[0].Fields) != 1 || p.Changes[0].Fields[0].Field != "tags" {
		t.Fatalf("multilink preview: %v %+v", err, p)
	}
	if _, err := s.Commit(ctx, a, "item_prices", p.ID); err != nil {
		t.Fatal(err)
	}
	p, err = s.Preview(ctx, a, "item_prices", "t2.csv", []byte("SKU,Harga,Label\nTH-ORI-10,,Dingin\n"), "")
	if err != nil || len(p.Changes) != 1 || !reflect.DeepEqual(p.Changes[0].Fields[0].To, []any{dingin}) {
		t.Fatalf("multilink replace: %v %+v", err, p.Changes)
	}
	if _, err := s.Commit(ctx, a, "item_prices", p.ID); err != nil {
		t.Fatal(err)
	}
	if tags := record(t, s, a, "item", "BRG-0001")["tags"]; !reflect.DeepEqual(tags, []any{dingin}) {
		t.Fatalf("tags: %#v", tags)
	}
}

// A record saved after the preview refuses the whole commit with import_stale; nothing is written.
func TestCommitRefusesStaleRecord(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	p, err := s.Preview(ctx, a, "item_prices", "h.csv", []byte("SKU,Harga,Label\nTH-ORI-10,25000,\nTH-ORI-20,30000,\n"), "")
	if err != nil || len(p.Errors) != 0 {
		t.Fatalf("preview: %v %+v", err, p.Errors)
	}
	mustUpdate(t, s, a, "item", "BRG-0002", map[string]any{"rate": 21000})
	_, err = s.Commit(ctx, a, "item_prices", p.ID)
	wantStatus(t, err, 409, "import_stale")
	if r := record(t, s, a, "item", "BRG-0001"); r["rate"] != nil && fmt.Sprint(r["rate"]) != "0" {
		t.Fatalf("written: %v", r["rate"])
	}
	if r := record(t, s, a, "item", "BRG-0002"); fmt.Sprint(r["rate"]) != "21000" {
		t.Fatalf("overwritten: %v", r["rate"])
	}
	if e, _ := s.Get(ctx, a, "item_prices", p.ID); e.Status != "previewed" {
		t.Fatalf("status %s", e.Status)
	}
}

// With per: outlet only records of the upload's outlet are found; the same match value elsewhere is not touched.
func TestUpdatePerOutlet(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	out2 := mustCreate(t, s, a, "outlet", map[string]any{"outlet_name": "Outlet Dua"})
	one := mustCreate(t, s, a, "stock_count", map[string]any{"code": "X", "outlet": "OUT-01", "lines": []any{map[string]any{"item": "BRG-0001", "qty": 1}}})
	two := mustCreate(t, s, a, "stock_count", map[string]any{"code": "X", "outlet": out2, "lines": []any{map[string]any{"item": "BRG-0001", "qty": 1}}})
	im := s.Engine.Reg().Imports["stock_count_lines"]
	im.Per = "outlet"
	defer func() { im.Per = "org" }()
	p, err := s.Preview(ctx, a, "stock_count_lines", "o.csv", []byte("Kode,Catatan,SKU,Qty\nX,,TH-ORI-10,7\n"), out2)
	if err != nil || len(p.Errors) != 0 || len(p.Changes) != 1 || p.Changes[0].Name != two {
		t.Fatalf("per outlet: %v %+v %+v", err, p.Errors, p.Changes)
	}
	if _, err := s.Commit(ctx, a, "stock_count_lines", p.ID); err != nil {
		t.Fatal(err)
	}
	if l := rowsOf(record(t, s, a, "stock_count", one)["lines"]); fmt.Sprint(l[0]["qty"]) != "1" {
		t.Fatalf("the other outlet's record changed: %v", l)
	}
}
