package engine

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// At most one run an hour: the minute field names one minute (contract 0121 §4).
func TestCronOncePerHour(t *testing.T) {
	for spec, want := range map[string]bool{"0 7 * * 1": true, "30 6 * * *": true, "@daily": true, "@hourly": true, "5 * * * *": true,
		"*/15 * * * *": false, "0,30 7 * * *": false, "0-5 7 * * *": false, "* 7 * * *": false, "07 7 * * *": false} {
		if got := cronOncePerHour(spec); got != want {
			t.Errorf("%q: %v, want %v", spec, got, want)
		}
	}
}

// A stored schedule names its source back: a dashboard's period and a report's parameters from params.
func TestSourceOf(t *testing.T) {
	d := SourceOf(store.Schedule{Kind: "dashboard", Source: "sales", Params: map[string]any{"period": 30.0}})
	if d.Name != "sales" || d.Period != 30 || d.Model != "" {
		t.Fatalf("dashboard %+v", d)
	}
	r := SourceOf(store.Schedule{Kind: "report", Source: "umur_piutang", Params: map[string]any{"per_tanggal": "2026-12-01"}})
	if r.Name != "umur_piutang" || r.Params["per_tanggal"] != "2026-12-01" {
		t.Fatalf("report %+v", r)
	}
	v := SourceOf(store.Schedule{Kind: "view", Source: "vw_1", Model: "crew"})
	if v.Model != "crew" || v.View != "vw_1" || v.Name != "" || SourceLink(v) != "/app/#/r/crew" {
		t.Fatalf("view %+v", v)
	}
}
