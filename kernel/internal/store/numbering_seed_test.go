package store

import (
	"slices"
	"testing"
	"time"
)

func TestSeedPeriods(t *testing.T) {
	jkt := time.FixedZone("WIB", 7*3600)
	for _, c := range []struct {
		reset string
		now   time.Time
		want  []string
	}{
		{"monthly", time.Date(2026, 3, 31, 23, 59, 0, 0, jkt), []string{"2026-03", "2026-02"}},
		{"monthly", time.Date(2026, 1, 1, 0, 5, 0, 0, jkt), []string{"2026-01", "2025-12"}},
		{"yearly", time.Date(2026, 1, 1, 0, 5, 0, 0, jkt), []string{"2026", "2025"}},
		{"never", time.Date(2026, 6, 1, 0, 0, 0, 0, jkt), []string{""}},
	} {
		if got := SeedPeriods(c.reset, c.now); !slices.Equal(got, c.want) {
			t.Errorf("SeedPeriods(%s, %v) = %v, want %v", c.reset, c.now, got, c.want)
		}
	}
}
