package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Security review 18.9 H1 (port of the reviewer's TestProbeDeclaredRepoint): two orgs share one site. Org A activates
// the declared webhook, org B does not. A change set then re-points the declaration (a new URL path, role owner
// already): in org A it stops at once, a delivery queued under the old declaration is skipped, nothing reaches the new
// path, A's owner is told, and only A's owner confirming makes it send again. Org B never sends.
func TestWebhooksDeclarationChangeNeedsReconfirm(t *testing.T) {
	e, rc := webhookEnv(t, false, true)
	ctx := context.Background()
	if err := auth.EnsureOrgCode(ctx, e.s.DB, "pt_beta", "PT Beta", "BETA"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureUser(ctx, e.s.DB, "ceo@saga.co.id", "", "rangka-demo", "pt_beta", "owner", ""); err != nil {
		t.Fatal(err)
	}
	viewed := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON
	e.must(200, "POST", "/api/v1/webhooks/site.gudang/secret", expectDecl(viewed)) // org A (kopi-senja) activates
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Budi", "pay": 1})
	hookWait(t, "first delivery", func() bool { return len(rc.requests()) == 1 })

	// org B has not activated it: its writes send nothing
	e.must(200, "POST", "/auth/org", map[string]any{"org": "pt_beta"})
	if w := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON; w["active"] != false {
		t.Fatalf("org B: %v", w)
	}
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Beta", "pay": 2})
	e.must(200, "POST", "/auth/org", map[string]any{"org": "kopi-senja"})

	// a delivery left retrying under the old declaration
	e.s.webhookPolicy.Backoff = func(int) time.Duration { return 1500 * time.Millisecond }
	rc.setPlan(500)
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Citra", "pay": 3})
	hookWait(t, "failed first attempt", func() bool { return len(rc.requests()) == 2 })

	// the change set re-points the declaration
	p := filepath.Join(e.site, "system.rk")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "/gudang", "/attacker", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	w := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON
	if w["active"] != false || w["declaration_changed"] != true {
		t.Fatalf("after the change: %v", w)
	}
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Dewi", "pay": 4})
	ds := waitDeliveries(t, e, "site.gudang", 2, true)
	time.Sleep(300 * time.Millisecond)
	// Budi delivered before the change; Citra's retry skipped; Dewi (after the change) never offered
	if ds = deliveries(e, "site.gudang"); len(ds) != 2 || ds[0]["status"] != "skipped" || ds[1]["status"] != "delivered" {
		t.Fatalf("deliveries after the change: %v", ds)
	}
	for _, r := range rc.requests() {
		if r.Path != "/gudang" {
			t.Fatalf("a delivery reached %s", r.Path)
		}
	}
	if n := len(rc.requests()); n != 2 {
		t.Fatalf("receiver got %d requests, want 2", n)
	}
	if !strings.Contains(string(e.must(200, "GET", "/api/v1/notices", nil).Body), "kernel.webhook.declaration_changed") {
		t.Fatal("the owner was not told")
	}
	e.must(409, "POST", "/api/v1/webhooks/site.gudang/test", nil)
	e.must(409, "POST", "/api/v1/webhooks/site.gudang/secret", nil)
	// org B's owner cannot confirm org A's activation, and has none of its own
	e.must(200, "POST", "/auth/org", map[string]any{"org": "pt_beta"})
	e.must(404, "POST", "/api/v1/webhooks/site.gudang/confirm", expectDecl(w))
	e.must(200, "POST", "/auth/org", map[string]any{"org": "kopi-senja"})
	// A's owner confirms: the new path gets the next event
	rc.setPlan()
	e.must(400, "POST", "/api/v1/webhooks/site.gudang/confirm", nil) // expect_declaration is required
	if r := e.must(409, "POST", "/api/v1/webhooks/site.gudang/confirm", expectDecl(viewed)); get(r.JSON, "error", "code") != "declaration_changed" ||
		r.JSON["declaration_hash"] != w["declaration_hash"] { // the old view: refused, with the hash to reload
		t.Fatalf("stale confirm: %s", r.Body)
	}
	if w = e.must(200, "POST", "/api/v1/webhooks/site.gudang/confirm", expectDecl(w)).JSON; w["active"] != true {
		t.Fatalf("confirmed: %v", w)
	}
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Eko", "pay": 5})
	hookWait(t, "delivery after confirm", func() bool { return len(rc.requests()) == 3 })
	if last := rc.requests()[2]; last.Path != "/attacker" || !strings.Contains(string(last.Body), "Eko") {
		t.Fatalf("after confirm: %s %s", last.Path, last.Body)
	}
}

// Security review 18.9 M1: rate-limit waits are jobs.Defer, never job attempts and never error entries; a pending
// delivery whose job is gone can be redelivered; one unit of work makes at most WebhookMaxPerUnit deliveries.
func TestWebhooksRateWaitsAndCaps(t *testing.T) {
	e, rc := webhookEnv(t, false, false)
	id := e.must(201, "POST", "/api/v1/webhooks", map[string]any{"url": rc.url("/hook"), "events": []any{"crew.created"}, "role": "owner", "rate_per_minute": 1}).JSON["id"].(string)
	for _, n := range []string{"A", "B", "C"} {
		e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": n})
	}
	hookWait(t, "one delivery", func() bool { return len(rc.requests()) == 1 })
	var pending []string
	hookWait(t, "waits deferred", func() bool {
		res, err := e.s.DB.Query(context.Background(), `select args->>'delivery' from rk_jobs where kind = 'webhook' and state = 'available'
			and scheduled_at > now() + interval '20 seconds' and attempt = 0 and jsonb_array_length(errors) = 0`)
		if err != nil {
			t.Fatal(err)
		}
		pending = pending[:0]
		for _, r := range res.Rows {
			pending = append(pending, r[0].(string))
		}
		return len(pending) == 2
	})
	// the queue lost a job (an old discard): the delivery stays pending, and is redeliverable
	e.must(409, "POST", "/api/v1/webhooks/"+id+"/deliveries/"+pending[0]+"/redeliver", nil)
	if _, err := e.s.DB.Exec(context.Background(), "delete from rk_jobs where args->>'delivery' = $1", pending[0]); err != nil {
		t.Fatal(err)
	}
	e.must(202, "POST", "/api/v1/webhooks/"+id+"/deliveries/"+pending[0]+"/redeliver", nil)

	// three subscriptions on one event, a cap of 2 per unit of work: two deliveries and one webhook.capped entry
	old := engine.WebhookMaxPerUnit
	engine.WebhookMaxPerUnit = 2
	t.Cleanup(func() { engine.WebhookMaxPerUnit = old })
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, e.must(201, "POST", "/api/v1/webhooks", map[string]any{"url": rc.url("/cap"), "events": []any{"crew.updated"}, "role": "owner"}).JSON["id"].(string))
	}
	e.must(200, "PATCH", "/api/v1/r/crew/CRW-0001", map[string]any{"crew_name": "A2"})
	total := 0
	for _, w := range ids {
		total += len(deliveries(e, w))
	}
	if total != 2 {
		t.Fatalf("deliveries for one write: %d, want 2", total)
	}
	if !strings.Contains(string(e.must(200, "GET", "/api/v1/system/audit?kind=webhook.capped", nil).Body), "webhook.capped") {
		t.Fatal("no webhook.capped audit")
	}
}

// Security review 18.9 L2: reading takes an owner's token, writing takes a session or a webhooks:write token.
func TestWebhooksWriteNeedsSessionOrScope(t *testing.T) {
	e, rc := webhookEnv(t, false, false)
	plain := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "baca"}).JSON["token"].(string)
	scoped := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "tulis", "scopes": []any{"webhooks:write"}}).JSON["token"].(string)
	body := map[string]any{"url": rc.url("/hook"), "events": []any{"crew.created"}, "role": "owner"}
	tp := &env{t: t, ts: e.ts, token: plain}
	tp.must(200, "GET", "/api/v1/webhooks", nil)
	if r := tp.must(403, "POST", "/api/v1/webhooks", body); !strings.Contains(string(r.Body), "webhooks:write") {
		t.Fatalf("%s", r.Body)
	}
	id := (&env{t: t, ts: e.ts, token: scoped}).must(201, "POST", "/api/v1/webhooks", body).JSON["id"].(string)
	tp.must(403, "POST", "/api/v1/webhooks/"+id+"/secret", nil)
	tp.must(403, "PATCH", "/api/v1/webhooks/"+id, map[string]any{"enabled": false})
}

// Re-review 18.9: activation and confirmation bind to the declaration the owner was viewing. A change set that swaps
// the declaration between the owner's GET and their click makes the click fail with 409 declaration_changed, and the
// org stays unbound; activating with the fresh view works.
func TestWebhooksActivationBindsToViewedDeclaration(t *testing.T) {
	e, rc := webhookEnv(t, false, true)
	viewed := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON
	if h, _ := viewed["declaration_hash"].(string); len(h) != 64 {
		t.Fatalf("declaration_hash %v", viewed["declaration_hash"])
	}
	e.must(400, "POST", "/api/v1/webhooks/site.gudang/secret", nil)
	p := filepath.Join(e.site, "system.rk")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "/gudang", "/attacker", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := e.must(409, "POST", "/api/v1/webhooks/site.gudang/secret", expectDecl(viewed))
	if get(r.JSON, "error", "code") != "declaration_changed" || r.JSON["declaration_hash"] == viewed["declaration_hash"] {
		t.Fatalf("stale activation: %s", r.Body)
	}
	if w := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON; get(w, "secret", "set") != false || w["active"] != false {
		t.Fatalf("a refused activation left state: %v", w)
	}
	fresh := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON
	e.must(200, "POST", "/api/v1/webhooks/site.gudang/secret", expectDecl(fresh))
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Budi"})
	hookWait(t, "delivery", func() bool { return len(rc.requests()) == 1 })
	if rc.requests()[0].Path != "/attacker" { // bound to what the owner reviewed the second time
		t.Fatalf("path %s", rc.requests()[0].Path)
	}
	// rotating an active one needs no expect_declaration
	e.must(200, "POST", "/api/v1/webhooks/site.gudang/secret", nil)
}
