package changeset

import (
	"strconv"
	"strings"
	"testing"
)

// Contract 0112 §5: the "before" value of an audit retention change is system.rk's audit.retention_days when it is set
// (auditor finding F12), in the risk reason and in the revert check alike.
func TestAuditRetentionCountsSystemDefault(t *testing.T) {
	reasons := func(system int, days int) string {
		files := map[string]map[string]any{
			"system.rk": {"audit": map[string]any{"retention_days": system}},
			"config.rk": {},
		}
		before := func(p string) (map[string]any, bool) { m, ok := files[p]; return m, ok }
		after := func(p string) (map[string]any, bool) {
			if p == "config.rk" {
				return map[string]any{"audit": map[string]any{"retention_days": days}}, true
			}
			return before(p)
		}
		return strings.Join(Assess([]Op{{Op: "patch", Path: "config.rk"}}, before, after, nil).Reasons, "\n")
	}
	if r := reasons(3650, 400); !strings.Contains(r, "lowers config.audit.retention_days from 3650 to 400 days") {
		t.Fatalf("3650 → 400 is a lowering: %s", r)
	}
	if r := reasons(100, 200); strings.Contains(r, "lowers config.audit") {
		t.Fatalf("100 → 200 is no lowering: %s", r)
	}
	cfg := func(days int) *string { s := "audit: {retention_days: " + strconv.Itoa(days) + "}\n"; return &s }
	empty := ""
	if !retentionLowered(&empty, cfg(400), map[string]int{"audit": 3650}) {
		t.Fatal("revert to 400 under a system.rk of 3650 lowers the retention")
	}
	if retentionLowered(&empty, cfg(200), map[string]int{"audit": 100}) {
		t.Fatal("revert to 200 under a system.rk of 100 raises the retention")
	}
}
