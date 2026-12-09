package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0118: valid calendar and Gantt views (explicit, implicit, a default on each) raise no problem.
func TestCalendarGanttValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/calendar-gantt/apps", SiteDir: "../../testdata/calendar-gantt/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	for model, want := range map[string]string{"janji_temu": "mulai", "kunjungan": "tanggal", "tugas_proyek": "mulai", "pesanan": ""} {
		if got := ImplicitCalendarField(reg.Model(model).Raw); got != want {
			t.Errorf("%s: implicit calendar field %q, want %q (the first visible date field; none on a submittable document)", model, got, want)
		}
	}
	if got := ImplicitCalendarField(map[string]any{"fields": []any{map[string]any{"name": "a", "type": "data"}, map[string]any{"name": "d", "type": "date", "hidden": true}}}); got != "" {
		t.Errorf("a hidden date field makes no calendar, got %q", got)
	}
}

// The broken fixture raises every calendar and Gantt code and Python prints the same.
func TestCalendarGanttBroken(t *testing.T) {
	golden(t, "testdata/broken-calendar-gantt.expected.txt", Options{AppsDir: "testdata/broken-calendar-gantt/apps", SiteDir: "testdata/broken-calendar-gantt/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-calendar-gantt/apps", SiteDir: "../../testdata/broken-calendar-gantt/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"not_date": 2, "date_mismatch": 2, "unknown_field": 2, "bad_color_by": 1, "not_numeric": 1,
		"bad_depends_on": 3, "bad_group_by": 1, "no_view": 3} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
}
