package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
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

// Contract 0112 §4: each hourly purge starts after the org the last completed one stopped at (its resume_after).
func TestAuditPurgeCursor(t *testing.T) {
	e := newEnv(t, false, nil)
	ctx := context.Background()
	add := func(state, result string) int64 {
		t.Helper()
		res, err := e.s.DB.Query(ctx, `insert into rk_jobs (kind, org_id, state, result) values ($1, '', $2, $3::jsonb) returning id`,
			jobs.AuditPurgeKind, state, result)
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows[0][0].(int64)
	}
	if c := auditPurgeCursor(ctx, e.s.DB, 1<<40); c != "" {
		t.Fatalf("no run yet: %q", c)
	}
	add("completed", `{"more": true, "resume_after": "kedai"}`)
	add("discarded", `{"resume_after": "zzz"}`) // a failed run says nothing
	next := add("available", `null`)
	if c := auditPurgeCursor(ctx, e.s.DB, next); c != "kedai" {
		t.Fatalf("after a run that stopped at kedai: %q", c)
	}
	add("completed", `{"more": false}`)
	if c := auditPurgeCursor(ctx, e.s.DB, 1<<40); c != "" {
		t.Fatalf("after a run that finished: %q", c)
	}
	// audit R3 F17: a lock on rk_jobs costs the run its resume point, not its budget
	add("completed", `{"more": true, "resume_after": "warung"}`)
	tx, err := e.s.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "lock table rk_jobs in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	c := auditPurgeCursor(ctx, e.s.DB, 1<<40)
	if took := time.Since(t0); c != "" || took > auditPurgeCursorTimeout+time.Second {
		t.Fatalf("locked rk_jobs: cursor %q after %v", c, took)
	}
	tx.Rollback(ctx)
	if c := auditPurgeCursor(ctx, e.s.DB, 1<<40); c != "warung" {
		t.Fatalf("after the lock: %q", c)
	}
}
