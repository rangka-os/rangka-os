package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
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
	// The test server runs its own queue and scheduler: rows are added as running (never claimed) and every lookup
	// is bounded by an id from this test, so a job the scheduler queues meanwhile cannot change the answer.
	first := add("running", `null`)
	if c := auditPurgeCursor(ctx, e.s.DB, first); c != "" {
		t.Fatalf("no run yet: %q", c)
	}
	add("completed", `{"more": true, "resume_after": "kedai"}`)
	add("discarded", `{"resume_after": "zzz"}`) // a failed run says nothing
	next := add("running", `null`)
	if c := auditPurgeCursor(ctx, e.s.DB, next); c != "kedai" {
		t.Fatalf("after a run that stopped at kedai: %q", c)
	}
	add("completed", `{"more": false}`)
	if c := auditPurgeCursor(ctx, e.s.DB, add("running", `null`)); c != "" {
		t.Fatalf("after a run that finished: %q", c)
	}
	// audit R3 F17: a lock on rk_jobs costs the run its resume point, not its budget
	add("completed", `{"more": true, "resume_after": "warung"}`)
	last := add("running", `null`)
	tx, err := e.s.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "lock table rk_jobs in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	c := auditPurgeCursor(ctx, e.s.DB, last)
	if took := time.Since(t0); c != "" || took > auditPurgeCursorTimeout+time.Second {
		t.Fatalf("locked rk_jobs: cursor %q after %v", c, took)
	}
	tx.Rollback(ctx)
	if c := auditPurgeCursor(ctx, e.s.DB, last); c != "warung" {
		t.Fatalf("after the lock: %q", c)
	}
}

// rangka-os#418 audit R4 F20: the audit_purge job run through the queue. Every audit.purged insert is slow and one
// org's deletes are refused: the job still completes, its result has the count of every org that lost rows and names
// the failed one, and every org that lost rows has an audit.purged entry with that count.
func TestAuditPurgeJobResult(t *testing.T) {
	e := newEnv(t, false, nil)
	ctx := context.Background()
	var orgs []string
	for i := 0; i < 200; i++ {
		orgs = append(orgs, fmt.Sprintf("org%03d", i))
	}
	if _, err := e.s.DB.Exec(ctx, `insert into rk_audit (at, org_id, actor, kind, target, summary)
		select now() - interval '400 days', o, 'u1', 'record.updated', 't', 'e'
		from jsonb_array_elements_text($1::jsonb) o, generate_series(1, 3)`, pg.JSON{V: orgs}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DB.Exec(ctx, `create function rk_test_purge() returns trigger language plpgsql as $$
		begin
			if tg_op = 'INSERT' and new.kind = 'audit.purged' then perform pg_sleep(0.015); return new; end if;
			if tg_op = 'DELETE' and old.org_id = 'org100' then raise exception 'refused for the test'; end if;
			if tg_op = 'DELETE' then return old; end if;
			return new;
		end $$;
		create trigger rk_test_purge before insert or delete on rk_audit for each row execute function rk_test_purge()`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Queue.Enqueue(ctx, nil, jobs.AuditPurgeKind, "", map[string]any{"slot": "test"}, engine.EnqueueOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	for {
		ran, err := e.s.Queue.RunOne(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !ran {
			break
		}
	}
	// The test server runs its own queue and scheduler: its worker may have claimed the job (RunOne then finds none)
	// and the scheduler may have queued an hourly run too. Wait until every audit_purge job has ended; every run
	// completes, and together their results count every org.
	var res *pg.Result
	var err error
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		res, err = e.s.DB.Query(ctx, `select state, result from rk_jobs where kind = $1 order by id`, jobs.AuditPurgeKind)
		if err != nil {
			t.Fatal(err)
		}
		busy := len(res.Rows) == 0
		for _, r := range res.Rows {
			if r[0] == "available" || r[0] == "running" || r[0] == "retryable" {
				busy = true
			}
		}
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit_purge jobs still not done after 30 s: %v", res.Rows)
		}
	}
	counts := map[string]any{}
	failed := map[string]any{}
	deleted := 0.0
	for _, r := range res.Rows {
		result, _ := r[1].(map[string]any)
		if r[0] != "completed" || result == nil {
			t.Fatalf("job %v with result %v, want completed", r[0], r[1])
		}
		c, _ := result["orgs"].(map[string]any)
		for o, n := range c {
			counts[o] = n
		}
		f, _ := result["failed"].(map[string]any)
		for o, msg := range f {
			failed[o] = msg
		}
		var n float64
		fmt.Sscan(fmt.Sprint(result["deleted"]), &n)
		deleted += n
	}
	if len(counts) != 199 || failed["org100"] == nil || deleted != 597 {
		t.Fatalf("results: %d org counts, failed %v, deleted %v; want 199 orgs, org100 failed, 597", len(counts), failed, deleted)
	}
	res, err = e.s.DB.Query(ctx, `select org_id, (data->>'deleted')::bigint from rk_audit where kind = 'audit.purged'`)
	if err != nil {
		t.Fatal(err)
	}
	traced := map[string]int64{}
	for _, r := range res.Rows {
		traced[r[0].(string)] += r[1].(int64)
	}
	for _, o := range orgs {
		want, wantCount := int64(3), "3"
		if o == "org100" {
			want, wantCount = 0, "<nil>"
		}
		if traced[o] != want || fmt.Sprint(counts[o]) != wantCount {
			t.Errorf("org %s: entry says %d, result says %v, want %d", o, traced[o], counts[o], want)
		}
	}
}
