package meta

import (
	"sort"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// A site report replaces the module's report of the same name; a second module shipping it is duplicate_report and
// keeps the first (contract 0120 §1).
func TestReportLoadSiteReplaces(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/broken-reports/apps", SiteDir: "../../testdata/broken-reports/site"}, nil, schema.Embedded())
	r := reg.Report("penjualan")
	if r == nil || r.App != "" || r.File != "reports/penjualan.rk" || r.Type != "pivot" || r.Model != "faktur" {
		t.Fatalf("site report must win: %+v", r)
	}
	if got := r.Rows; len(got) != 2 || got[1] != "status" || len(r.Cols) != 1 || r.Cols[0] != "tanggal:quarter" || len(r.Values) != 3 {
		t.Fatalf("axes: %+v", r)
	}
	if u := reg.UnitReport("penjualan"); u == nil || u.App != "jual" {
		t.Fatalf("unit report: %+v", u)
	}
	if reg.Report("parameter") != nil {
		t.Fatal("a report reading a model that is not installed is not offered")
	}
	q := reg.Reports["parameter"]
	if q == nil || q.Type != "query" || len(q.Params) != 8 || q.Params[0].Default != "kemarin" || !q.Params[0].HasDefault || len(q.Columns) != 5 || q.Columns[1].Format != "currency" || !q.Columns[1].Total {
		t.Fatalf("query report: %+v", q)
	}
	if reg.Reports["salah_nama"] == nil || reg.Reports["nama_lain"] != nil {
		t.Fatal("a report is named after its file")
	}
}

func TestReportValidatorCodes(t *testing.T) {
	golden(t, "testdata/broken-reports.expected.txt", Options{AppsDir: "testdata/broken-reports/apps", SiteDir: "testdata/broken-reports/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-reports/apps", SiteDir: "../../testdata/broken-reports/site"}, nil, schema.Embedded())
	seen := map[string]bool{}
	for _, it := range rep.All() {
		seen[it.Code] = true
	}
	var missing []string
	for _, c := range []string{"schema", "name_mismatch", "duplicate_report", "unknown_model", "unknown_field", "cel_syntax",
		"report_child_model", "report_single_model", "report_axis_type", "report_grain", "report_axis_duplicate", "report_value_type", "report_query",
		"report_param_duplicate", "report_param_options", "report_param_link", "report_param_default", "report_param_unknown",
		"report_param_unused", "report_column_duplicate", "report_column_link", "report_column_total"} {
		if !seen[c] {
			missing = append(missing, c)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("codes not reported: %v\n%v", missing, rep.All())
	}
}

func TestReportDefaults(t *testing.T) {
	opts := []any{map[string]any{"value": "a"}}
	for _, c := range []struct {
		typ string
		d   any
		ok  bool
	}{
		{"date", "today", true}, {"date", "2026-12-01", true}, {"date", "besok", false}, {"int", int64(3), true}, {"int", 1.5, false},
		{"number", 1.5, true}, {"currency", "1", false}, {"check", true, true}, {"check", "ya", false}, {"select", "a", true},
		{"select", "b", false}, {"text", "x", true}, {"link", int64(1), false},
	} {
		if got := ReportDefaultProblem(c.typ, c.d, opts) == ""; got != c.ok {
			t.Errorf("%s %v: ok %v, want %v", c.typ, c.d, got, c.ok)
		}
	}
}
