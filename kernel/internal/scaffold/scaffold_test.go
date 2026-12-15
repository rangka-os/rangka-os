package scaffold

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

func TestCheckNameAndLabel(t *testing.T) {
	for _, n := range []string{"tiket", "x_tiket_servis", "a1"} {
		if err := CheckName("model", n); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	for _, n := range []string{"", "Tiket", "1a", "a__b", "a_", "a-b", "con", "lpt3", strings.Repeat("a", 64)} {
		if CheckName("model", n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
	if CheckName("module", "site") == nil || CheckName("model", "site") != nil {
		t.Error("site is reserved for modules only")
	}
	if Label("x_tiket_servis") != "Tiket servis" || Label("tiket") != "Tiket" {
		t.Errorf("labels: %q %q", Label("x_tiket_servis"), Label("tiket"))
	}
	if q, _ := quote("Kopi 'Senja': {a}"); q != `'Kopi ''Senja'': {a}'` {
		t.Errorf("quote: %s", q)
	}
}

func TestModuleRequires(t *testing.T) {
	files, err := Module("servis", ModuleOptions{Requires: []string{"contacts", "users"}, Versions: map[string]string{"users": "^2.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(files["module.rk"], "requires: {rangka: '>=0.5', contacts: '^1.0', users: '^2.1'}") {
		t.Fatalf("requires:\n%s", files["module.rk"])
	}
	if _, err := Module("servis", ModuleOptions{Category: "toys"}); err == nil {
		t.Error("unknown category accepted")
	}
	if _, err := Module("servis", ModuleOptions{Requires: []string{"servis"}}); err == nil {
		t.Error("a module requiring itself accepted")
	}
}

func TestFlowAndReportPickFields(t *testing.T) {
	m := &meta.Model{Name: "tiket", TitleField: "title", Fields: []*meta.Field{
		{Name: "title", Type: "data"}, {Name: "total", Type: "currency", Compute: "1"}, {Name: "amount", Type: "int"},
		{Name: "due", Type: "date"}, {Name: "state", Type: "select"},
	}}
	f, err := Flow("x", FlowOptions{On: "tiket.date", Model: m})
	if err != nil || !strings.Contains(f, "field: due\n") || !strings.Contains(f, "offset_days: 0") {
		t.Fatalf("date flow: %v\n%s", err, f)
	}
	r, err := Report("x", ReportOptions{Model: m})
	if err != nil || !strings.Contains(r, "rows: [due:month]") || !strings.Contains(r, "columns: [state]") || !strings.Contains(r, "values: [count, sum:amount]") {
		t.Fatalf("pivot (a computed field is never summed): %v\n%s", err, r)
	}
	q, err := Report("x", ReportOptions{Model: m, Type: "query"})
	if err != nil || !strings.Contains(q, "select name, title, due, amount") || !strings.Contains(q, "where due >= :from_date") || strings.Contains(q, "docstatus") {
		t.Fatalf("query: %v\n%s", err, q)
	}
	m.IsSubmittable = true
	q, _ = Report("x", ReportOptions{Model: m, Type: "query"})
	if !strings.Contains(q, "where docstatus <> 2 and due >= :from_date") {
		t.Fatalf("query of a document leaves cancelled ones out:\n%s", q)
	}
	if _, err := Report("x", ReportOptions{Model: &meta.Model{Name: "e", Fields: []*meta.Field{{Name: "n", Type: "int"}}}}); err == nil {
		t.Error("a pivot with nothing to group by")
	}
}

func TestWriteFileNeverOverwrites(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b.rk")
	if err := WriteFile(p, "one"); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(p, "two"); !errors.Is(err, ErrExists) {
		t.Fatalf("second write: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "one" {
		t.Fatalf("overwritten: %q", b)
	}
}
