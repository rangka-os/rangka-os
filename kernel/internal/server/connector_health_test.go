package server

import (
	"context"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// Contract 0080: connector health from the audit trail, the queue and the cursors.

func healthOf(t *testing.T, e *env, name string) map[string]any {
	t.Helper()
	r := e.must(200, "GET", "/api/v1/connectors/"+name+"/health", nil)
	return r.JSON
}

// A call records its duration; health counts it, reads latency and the declared limit, and a 429 makes the
// connector degraded (rate_limited) with the vendor's status on the error.
func TestConnectorHealthCallsAndQuota(t *testing.T) {
	e, v := runtimeEnv(t)
	h := healthOf(t, e, "whatsapp_business")
	if h["state"] != "healthy" || h["reason"] != "idle" || h["installed"] != true || h["last_success_at"] != nil {
		t.Fatalf("idle health: %v", h)
	}
	id := callJob(t, e, "whatsapp_business", "send_template", map[string]any{"to": "6281234", "template": "halo", "idempotency_key": "h1"})
	if st, errs := waitJob(t, e, id); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	if d := dump(t, e, "select data->>'duration_ms' from rk_audit where kind = 'connector.call'"); strings.TrimSpace(d) == "" {
		t.Fatal("connector.call has no duration_ms")
	}
	h = healthOf(t, e, "whatsapp_business")
	w := get(h, "window_24h").(map[string]any)
	if h["state"] != "healthy" || h["reason"] != "ok" || w["calls"] != 1.0 || w["errors"] != 0.0 || w["p50_ms"] == nil || h["last_success_at"] == nil {
		t.Fatalf("after a call: %v", h)
	}
	q := get(h, "quota").(map[string]any)
	if q["rate"] != "80/s per phone number" || get(q, "limit", "count") != 80.0 || get(q, "limit", "per") != "second" || q["used_peak_24h"] != 1.0 || q["near"] != false {
		t.Fatalf("quota: %v", q)
	}
	if get(h, "webhooks", "received_24h") != 0.0 {
		t.Fatalf("webhooks: %v", h["webhooks"])
	}
	// the vendor answers 429 and echoes the token: the error keeps the status, the message is scrubbed
	v.status, v.answer = 429, `{"error":{"message":"slow down `+waToken+`"}}`
	id = callJob(t, e, "whatsapp_business", "send_template", map[string]any{"to": "6281234", "template": "halo", "idempotency_key": "h2"})
	if st, _ := waitJob(t, e, id); st != "discarded" {
		t.Fatalf("429 call: %s", st)
	}
	r := e.must(200, "GET", "/api/v1/connectors/whatsapp_business/health", nil)
	noLeak(t, "health", r.Body, waToken)
	h = r.JSON
	w = get(h, "window_24h").(map[string]any)
	if h["state"] != "degraded" || h["reason"] != "rate_limited" || w["rate_limited"] != 1.0 || w["errors"] != 1.0 || w["error_rate"] != 0.5 {
		t.Fatalf("after a 429: %v", h)
	}
	le := get(h, "last_error").(map[string]any)
	if le["status"] != 429.0 || le["code"] != "call_failed" || le["action"] != "send_template" || !strings.Contains(le["message"].(string), "[redacted:access_token]") {
		t.Fatalf("last error: %v", le)
	}
	if re := get(h, "recent_errors").([]any); len(re) != 1 {
		t.Fatalf("recent errors: %v", re)
	}
	if get(h, "queue", "failed_7d") != 1.0 || get(h, "queue", "pending") != 0.0 {
		t.Fatalf("queue: %v", h["queue"])
	}
	// the list has every installed connector, without recent_errors
	all := e.must(200, "GET", "/api/v1/connectors/health", nil)
	found := false
	for _, x := range all.JSON["connectors"].([]any) {
		c := x.(map[string]any)
		if _, ok := c["recent_errors"]; ok {
			t.Fatalf("list carries recent_errors: %v", c)
		}
		if c["connector"] == "whatsapp_business" {
			found = c["state"] == "degraded"
		}
	}
	if !found {
		t.Fatalf("list: %s", all.Body)
	}
}

// Errors in the last 24 hours with the newest outcome an error make a connector failing; a refused webhook does not
// change the state and is counted apart; an older success that came back makes it degraded only.
func TestConnectorHealthFailingAndWebhooks(t *testing.T) {
	e, _ := runtimeEnv(t)
	ctx := context.Background()
	ins := func(kind, ago string, data string) {
		t.Helper()
		if _, err := e.s.DB.Exec(ctx, `insert into rk_audit (org_id, actor, kind, target, summary, data, at)
			values ('kopi-senja', 'connector:whatsapp_business', $1, 'connector/whatsapp_business', 'x', $2::jsonb, now() - $3::interval)`, kind, data, ago); err != nil {
			t.Fatal(err)
		}
	}
	ins("connector.call", "3 hours", `{"action":"send_template","status":200,"duration_ms":120}`)
	for _, ago := range []string{"2 hours", "1 hour", "5 minutes"} {
		ins("connector.error", ago, `{"action":"send_template","code":"call_failed","status":500}`)
	}
	ins("connector.error", "1 minute", `{"trigger":"message_received","code":"webhook_refused"}`)
	ins("connector.event", "10 minutes", `{"trigger":"message_received","event":{}}`)
	// a flow's own line about the connector does not count
	if _, err := e.s.DB.Exec(ctx, `insert into rk_audit (org_id, actor, kind, target, summary) values ('kopi-senja', 'flow:x', 'connector.error', 'connector/whatsapp_business', 'flow x failed')`); err != nil {
		t.Fatal(err)
	}
	h := healthOf(t, e, "whatsapp_business")
	w := get(h, "window_24h").(map[string]any)
	if h["state"] != "failing" || w["errors"] != 3.0 || w["calls"] != 1.0 {
		t.Fatalf("failing: %v", h)
	}
	if get(h, "webhooks", "refused_24h") != 1.0 || get(h, "webhooks", "received_24h") != 1.0 || get(h, "webhooks", "last_at") == nil {
		t.Fatalf("webhooks: %v", h["webhooks"])
	}
	if get(h, "last_error", "code") != "call_failed" {
		t.Fatalf("last error skips refused webhooks: %v", h["last_error"])
	}
	if re := get(h, "recent_errors").([]any); len(re) != 4 {
		t.Fatalf("recent errors include the refused webhook: %d", len(re))
	}
	ins("connector.call", "0 seconds", `{"action":"send_template","status":200,"duration_ms":80}`)
	if h = healthOf(t, e, "whatsapp_business"); h["state"] != "degraded" || h["reason"] != "errors" {
		t.Fatalf("recovered: %v", h)
	}
}

// Keys never set: not_configured. A connector that worked and is then refused for its keys: the owner gets one
// kernel.connector.needs_auth notice per day. Only the owner (or connector_auth roles) reads health.
func TestConnectorHealthKeysAndNotice(t *testing.T) {
	e, _ := runtimeEnv(t)
	id := callJob(t, e, "whatsapp_business", "send_template", map[string]any{"to": "6281234", "template": "halo", "idempotency_key": "n1"})
	if st, errs := waitJob(t, e, id); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	e.must(204, "DELETE", "/api/v1/connectors/whatsapp_business/auth/access_token", nil)
	if h := healthOf(t, e, "whatsapp_business"); h["state"] != "not_configured" || h["reason"] != "keys_missing" {
		t.Fatalf("keys removed: %v", h)
	}
	for _, k := range []string{"n2", "n3"} {
		id = callJob(t, e, "whatsapp_business", "send_template", map[string]any{"to": "6281234", "template": "halo", "idempotency_key": k})
		if st, errs := waitJob(t, e, id); st != "discarded" || !strings.Contains(errs, "connector_needs_auth") {
			t.Fatalf("refused call: %s %s", st, errs)
		}
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_notices where kind = 'kernel.connector.needs_auth'")); n != "1" {
		t.Fatalf("needs_auth notices: %s", n)
	}
	if d := dump(t, e, "select title from rk_notices where kind = 'kernel.connector.needs_auth'"); !strings.Contains(d, "perlu disambungkan ulang") {
		t.Fatalf("notice title: %s", d)
	}
	// a connector never configured raises nothing
	e.must(204, "DELETE", "/api/v1/connectors/leaky_test/auth/api_key", nil)
	id = callJob(t, e, "leaky_test", "elsewhere", map[string]any{"host": "api.example.com"})
	waitJob(t, e, id)
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_notices where kind = 'kernel.connector.needs_auth'")); n != "1" {
		t.Fatalf("notices after a never-configured connector: %s", n)
	}
	// unknown connector, and who may read
	if r := e.do("GET", "/api/v1/connectors/nope/health", nil); r.Status != 404 {
		t.Fatalf("unknown: %d", r.Status)
	}
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@kopisenja.id", "Sales", "rahasia-123", "kopi-senja", "sales_rep", "USR-003"); err != nil {
		t.Fatal(err)
	}
	rep := loginAs(e, "rep@kopisenja.id", "rahasia-123")
	for _, p := range []string{"/api/v1/connectors/health", "/api/v1/connectors/whatsapp_business/health"} {
		if r := rep.do("GET", p, nil); r.Status != 403 {
			t.Fatalf("sales_rep %s: %d %s", p, r.Status, r.Body)
		}
	}
}
