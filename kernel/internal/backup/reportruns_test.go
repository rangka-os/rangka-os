package backup

import "testing"

// Background report results (contract 0154 §4) are in no archive, of an org or of the whole database, and an archive
// that holds them restores without them.
func TestReportRunsNeverArchived(t *testing.T) {
	for _, org := range []string{"", "kopi-senja"} {
		kept, ex := scope([]table{{name: "rk_orgs"}, {name: "rk_report_runs", cols: []Column{{Name: "org_id"}}}}, org)
		for _, k := range kept {
			if k.name == "rk_report_runs" {
				t.Fatalf("scope %q keeps rk_report_runs", org)
			}
		}
		found := false
		for _, x := range ex {
			found = found || x == "rk_report_runs"
		}
		if !found {
			t.Fatalf("scope %q: excluded %v", org, ex)
		}
	}
	if out := withoutNever([]TableSum{{Name: "rk_report_runs", Rows: 2}, {Name: "rk_orgs"}}); len(out) != 1 || out[0].Name != "rk_orgs" {
		t.Fatalf("restore: %v", out)
	}
}
