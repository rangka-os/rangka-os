package canvas

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// The owner sentences of contract 0116's triggers: a changed flow watching one field, and date flows before, on and
// after the date.
func TestFlowTriggerNotificationRules(t *testing.T) {
	reg := meta.LoadOpts(meta.Options{AppsDir: "../../testdata/messages/apps", SiteDir: "../../testdata/messages/site"}, nil)
	b := &builder{reg: reg, canRead: all}
	for _, c := range []struct {
		f    meta.Flow
		want string
	}{
		{meta.Flow{On: "deal.changed", Fields: []string{"stage"}}, "Saat tahap peluang berubah"},
		{meta.Flow{On: "deal.changed", Fields: []string{"stage", "value"}}, "Saat peluang berubah"},
		{meta.Flow{On: "deal.date", DateField: "close_date", OffsetDays: -3}, "3 hari sebelum perkiraan closing peluang"},
		{meta.Flow{On: "deal.date", DateField: "close_date"}, "Pada hari perkiraan closing peluang"},
		{meta.Flow{On: "deal.date", DateField: "close_date", OffsetDays: 2}, "2 hari setelah perkiraan closing peluang"},
		{meta.Flow{On: "deal.updated"}, "Saat peluang berubah"},
	} {
		if got := b.flowTrigger(&c.f); got != c.want {
			t.Errorf("%+v: %q want %q", c.f, got, c.want)
		}
	}
}
