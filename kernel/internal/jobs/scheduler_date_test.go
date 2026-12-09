package jobs

import (
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// A flow on <model>.date runs daily at 07:00 without schedule:, and at its schedule: with one (contract 0116 §3); a
// flow on another model event without schedule: is not scheduled.
func TestDateFlowSchedule(t *testing.T) {
	reg := &meta.Registry{
		App:       map[string]*meta.App{"crm": {}},
		Installed: map[string]bool{"crm": true},
		Models:    map[string]*meta.Model{"deal": {Name: "deal", App: "crm"}},
		Flows: map[string]*meta.Flow{
			"deal_soon":  {Name: "deal_soon", App: "crm", On: "deal.date", DateField: "expected_close"},
			"deal_late":  {Name: "deal_late", App: "crm", On: "deal.date", Schedule: "30 9 * * *"},
			"deal_moved": {Name: "deal_moved", App: "crm", On: "deal.changed"},
		},
	}
	s := NewScheduler(nil, jakarta)
	s.SetNow(func() time.Time { return time.Date(2026, 12, 10, 6, 0, 0, 0, jakarta) })
	s.SetFlows(reg, "kopi-senja")
	got := map[string]string{}
	for _, it := range s.items {
		got[it.Name] = it.Cron.Spec + " @ " + it.next.In(jakarta).Format("15:04")
	}
	want := map[string]string{"deal_soon": meta.DefaultDateSchedule + " @ 07:00", "deal_late": "30 9 * * * @ 09:30"}
	if len(got) != len(want) || got["deal_soon"] != want["deal_soon"] || got["deal_late"] != want["deal_late"] {
		t.Fatalf("schedules %v want %v", got, want)
	}
}
