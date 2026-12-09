package server

import (
	"strings"
	"testing"
)

// Contract 0112 §5: a change set that sets config.rk audit.retention_days is high risk, and its apply is audited as
// audit.retention_changed with the old and new effective value (the old one from system.rk, 365 on this site).
func TestAuditRetentionChangeSet(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Audit 90 hari", "ops": []any{map[string]any{"op": "patch", "path": "config.rk",
		"patch": []any{map[string]any{"op": "add", "path": "/audit", "value": map[string]any{"retention_days": 90}}}}}}).JSON
	if cs["risk"] != "high" {
		t.Fatalf("audit retention: risk %v", cs["risk"])
	}
	id := cs["id"].(string)
	for _, step := range []string{"validate", "preview", "approve", "apply"} {
		e.must(200, "POST", "/api/v1/changesets/"+id+"/"+step, nil)
	}
	if d := e.s.Engine.AuditRetentionDays("kopi-senja"); d != 90 {
		t.Fatalf("retention after apply = %d", d)
	}
	au := e.must(200, "GET", "/api/v1/system/audit?kind=audit.retention_changed", nil).JSON["data"].([]any)
	if len(au) != 1 || get(au[0], "actor") != "ceo@saga.co.id" || !strings.Contains(get(au[0], "summary").(string), "config.audit.retention_days: 365 → 90") {
		t.Fatalf("retention audit: %v", au)
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/revert", nil)
	if d := e.s.Engine.AuditRetentionDays("kopi-senja"); d != 365 {
		t.Fatalf("retention after revert = %d", d)
	}
	au = e.must(200, "GET", "/api/v1/system/audit?kind=audit.retention_changed", nil).JSON["data"].([]any)
	if len(au) != 2 || !strings.Contains(get(au[0], "summary").(string), "90 → 365") {
		t.Fatalf("revert audit: %v", au)
	}
}
