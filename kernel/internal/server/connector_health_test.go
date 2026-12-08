package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	// an error a millisecond after a success in the same second is the newest outcome (times at full precision)
	if _, err := e.s.DB.Exec(ctx, `insert into rk_audit (org_id, actor, kind, target, summary, data, at) values
		('kopi-senja', 'connector:whatsapp_business', 'connector.call', 'connector/whatsapp_business', 'x', '{}', date_trunc('second', now()) + interval '1 second 500 milliseconds'),
		('kopi-senja', 'connector:whatsapp_business', 'connector.error', 'connector/whatsapp_business', 'x', '{"code":"call_failed","status":500}', date_trunc('second', now()) + interval '1 second 501 milliseconds')`); err != nil {
		t.Fatal(err)
	}
	if h = healthOf(t, e, "whatsapp_business"); h["state"] != "failing" {
		t.Fatalf("error 1 ms after a success: %v", h)
	}
	// a truncated poll and an unconfirmed webhook are not failed calls
	ins("connector.error", "1 second", `{"trigger":"message_received","code":"webhook_unconfirmed"}`)
	ins("connector.error", "1 second", `{"trigger":"message_received","code":"poll_pages_truncated"}`)
	if h = healthOf(t, e, "whatsapp_business"); get(h, "window_24h", "errors") != 4.0 || get(h, "last_error", "code") != "call_failed" {
		t.Fatalf("not-errors counted: %v %v", h["window_24h"], h["last_error"])
	}
	// another org's rows are never counted
	if _, err := e.s.DB.Exec(ctx, `insert into rk_audit (org_id, actor, kind, target, summary, data) select 'cv-maju-jaya', 'connector:leaky_test', 'connector.call',
		'connector/leaky_test', 'x', '{"duration_ms":5}' from generate_series(1, 7)`); err != nil {
		t.Fatal(err)
	}
	if h = healthOf(t, e, "leaky_test"); get(h, "window_24h", "calls") != 0.0 || h["last_success_at"] != nil || get(h, "quota", "used_peak_24h") != 0.0 {
		t.Fatalf("another org's rows counted: %v", h)
	}
}

// A daily limit compares the calls of the last 24 hours (contract 0080 §4).
func TestConnectorHealthDailyQuota(t *testing.T) {
	e, _ := runtimeEnv(t)
	for i := 0; i < 4; i++ {
		if st, errs := waitJob(t, e, callJob(t, e, "leaky_test", "elsewhere", map[string]any{"host": "api.example.com"})); st != "completed" {
			t.Fatalf("call: %s %s", st, errs)
		}
	}
	q := get(healthOf(t, e, "leaky_test"), "quota").(map[string]any)
	if q["rate"] != "5 per day" || get(q, "limit", "per") != "day" || get(q, "limit", "count") != 5.0 || q["used_peak_24h"] != 4.0 || q["near"] != true {
		t.Fatalf("daily quota: %v", q)
	}
}

// A 401 means the vendor refused the stored key: needs_auth/vendor_refused, and the owner is told once a day (a 403
// is an ordinary error, vendor_forbidden, no notice):
// a burst of refusals spends one slot of the org's notice budget. Setting the key again clears needs_auth. A key the
// owner removed (connector_needs_auth) is not_configured, raises no notice, and once set again is not needs_auth.
func TestConnectorHealthKeysAndNotice(t *testing.T) {
	e, v := runtimeEnv(t)
	send := func(k string) (string, string) {
		return waitJob(t, e, callJob(t, e, "whatsapp_business", "send_template", map[string]any{"to": "6281234", "template": "halo", "idempotency_key": k}))
	}
	if st, errs := send("n1"); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	notices := func(c string) string {
		return strings.TrimSpace(dump(t, e, "select count(*) from rk_notices where kind = 'kernel.connector.needs_auth' and data->>'connector' = '"+c+"'"))
	}
	// the owner removes the key: not_configured, calls fail with connector_needs_auth, nobody is told
	e.must(204, "DELETE", "/api/v1/connectors/whatsapp_business/auth/access_token", nil)
	if st, errs := send("n2"); st != "discarded" || !strings.Contains(errs, "connector_needs_auth") {
		t.Fatalf("call without its key: %s %s", st, errs)
	}
	if h := healthOf(t, e, "whatsapp_business"); h["state"] != "not_configured" || h["reason"] != "keys_missing" {
		t.Fatalf("key removed: %v", h)
	}
	if n := notices("whatsapp_business"); n != "0" {
		t.Fatalf("a removed key raised %s notices", n)
	}
	// set again: the old connector_needs_auth error is not a refusal
	e.must(204, "PUT", "/api/v1/connectors/whatsapp_business/auth/access_token", map[string]any{"value": waToken})
	if h := healthOf(t, e, "whatsapp_business"); h["state"] == "needs_auth" || h["state"] == "not_configured" {
		t.Fatalf("key set again: %v", h)
	}
	// a 403 is a missing permission or scope: an ordinary error, vendor_forbidden, no notice
	v.status, v.answer = 403, `{"error":{"message":"(#10) Application does not have permission for this action"}}`
	if st, _ := send("f1"); st != "discarded" {
		t.Fatalf("forbidden call: %s", st)
	}
	if h := healthOf(t, e, "whatsapp_business"); h["reason"] != "vendor_forbidden" || (h["state"] != "degraded" && h["state"] != "failing") {
		t.Fatalf("403: %v", h)
	}
	if n := notices("whatsapp_business"); n != "0" {
		t.Fatalf("a 403 raised %s notices", n)
	}
	// the vendor refuses the key: a burst of 401s, one notice, one slot of the budget
	v.status, v.answer = 401, `{"error":{"message":"Invalid OAuth access token"}}`
	for _, k := range []string{"r1", "r2", "r3", "r4", "r5"} {
		if st, _ := send(k); st != "discarded" {
			t.Fatalf("refused call %s: %s", k, st)
		}
	}
	h := healthOf(t, e, "whatsapp_business")
	if h["state"] != "needs_auth" || h["reason"] != "vendor_refused" || get(h, "last_error", "status") != 401.0 {
		t.Fatalf("refused key: %v", h)
	}
	if n := notices("whatsapp_business"); n != "1" {
		t.Fatalf("needs_auth notices: %s", n)
	}
	if d := dump(t, e, "select title from rk_notices where kind = 'kernel.connector.needs_auth'"); !strings.Contains(d, "perlu disambung ulang") {
		t.Fatalf("notice title: %s", d)
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_notice_slots where org_id = 'kopi-senja' and not dropped")); n != "1" {
		t.Fatalf("notice budget spent by the burst: %s", n)
	}
	// the owner puts a new key in: no longer needs_auth, though the errors stay in the window
	e.must(204, "PUT", "/api/v1/connectors/whatsapp_business/auth/access_token", map[string]any{"value": waToken + "-new"})
	if h := healthOf(t, e, "whatsapp_business"); h["state"] != "failing" && h["state"] != "degraded" {
		t.Fatalf("after a new key: %v", h)
	}
	// a connector whose key the owner removed after it worked raises nothing
	v.status, v.answer = 200, `{}`
	if st, _ := waitJob(t, e, callJob(t, e, "leaky_test", "elsewhere", map[string]any{"host": "api.example.com"})); st != "completed" {
		t.Fatal("leaky call")
	}
	e.must(204, "DELETE", "/api/v1/connectors/leaky_test/auth/api_key", nil)
	waitJob(t, e, callJob(t, e, "leaky_test", "elsewhere", map[string]any{"host": "api.example.com"}))
	if n := notices("leaky_test"); n != "0" {
		t.Fatalf("a removed key raised %s notices", n)
	}
	if r := e.do("GET", "/api/v1/connectors/nope/health", nil); r.Status != 404 {
		t.Fatalf("unknown: %d", r.Status)
	}
}

// Who reads health: the owner and connector_auth roles; a sales_rep gets 403, the assistant ai_forbidden.
func TestConnectorHealthWho(t *testing.T) {
	e := secretsEnv(t, "db", testKEK(t), "", "connector_auth: [sales_manager]\n")
	e.login()
	paths := []string{"/api/v1/connectors/health", "/api/v1/connectors/whatsapp_business/health"}
	rep := repEnv(t, e)
	ai := assistantEnv(t, e, 10*time.Minute)
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "mgr@example.test", "Mgr", "rangka-demo", "kopi-senja", "sales_manager", "USR-001"); err != nil {
		t.Fatal(err)
	}
	mgr := &env{t: t, ts: e.ts, jar: newJar()}
	mgr.loginAs("mgr@example.test")
	for _, p := range paths {
		if r := rep.do("GET", p, nil); r.Status != 403 || get(r.JSON, "error", "code") != "forbidden" {
			t.Fatalf("sales_rep %s: %d %s", p, r.Status, r.Body)
		}
		if r := ai.do("GET", p, nil); r.Status != 403 || get(r.JSON, "error", "code") != "ai_forbidden" {
			t.Fatalf("assistant %s: %d %s", p, r.Status, r.Body)
		}
		mgr.must(200, "GET", p, nil)
		e.must(200, "GET", p, nil)
	}
}

// The ruang coba sends nothing: every connector there is disabled/sandbox.
func TestConnectorHealthSandbox(t *testing.T) {
	e, _ := runtimeEnv(t)
	e.must(201, "POST", "/api/v1/sandbox", map[string]any{"fixtures": demoFixtures(t)})
	e.must(200, "POST", "/auth/org", map[string]any{"org": sb})
	if h := healthOf(t, e, "whatsapp_business"); h["state"] != "disabled" || h["reason"] != "sandbox" {
		t.Fatalf("sandbox: %v", h)
	}
	for _, x := range e.must(200, "GET", "/api/v1/connectors/health", nil).JSON["connectors"].([]any) {
		if c := x.(map[string]any); c["state"] != "disabled" {
			t.Fatalf("sandbox list: %v", c)
		}
	}
}

// A poll whose OAuth2 refresh fails tells the owner (contract 0080 §8), once, and the connector is
// needs_auth/oauth2_refresh_failed.
func TestConnectorHealthPollRefreshNotice(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "oauth_test")
		os.MkdirAll(dir, 0o755)
		text := oauthConnector + `triggers:
  - name: feed
    via: poll
    every: 5m
    action: me
    cursor: id
    emit: {id: id}
`
		os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(text), 0o644)
		cfg, _ := os.ReadFile(filepath.Join(site, "config.rk"))
		os.WriteFile(filepath.Join(site, "config.rk"), append(cfg, []byte("connectors: [oauth_test]\n")...), 0o644)
	})
	v := &oauthVendor{}
	e.s.Connectors.HTTP = &http.Client{Transport: v}
	e.login()
	const path = "/api/v1/connectors/oauth_test/auth/"
	for f, val := range map[string]string{"client_id": "client-1", "client_secret": "cs-0017-client-secret-value", "refresh_token": "rt-0017-old-refresh-token",
		"access_token": "at-0017-stale-access-token", "expires_at": "2099-01-01T00:00:00Z"} {
		e.must(204, "PUT", path+f, map[string]any{"value": val})
	}
	ctx := context.Background()
	if _, err := e.s.Connectors.Poll(ctx, "kopi-senja", "oauth_test", "feed"); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	e.must(204, "PUT", path+"expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	v.fail = true
	for i := 0; i < 2; i++ {
		res, err := e.s.Connectors.Poll(ctx, "kopi-senja", "oauth_test", "feed")
		if err != nil || res.Skipped != "needs_auth" {
			t.Fatalf("poll after a refused refresh: %+v %v", res, err)
		}
		e.must(204, "PUT", path+"expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_notices where kind = 'kernel.connector.needs_auth' and data->>'connector' = 'oauth_test'")); n != "1" {
		t.Fatalf("poll refresh notices: %s", n)
	}
	if h := healthOf(t, e, "oauth_test"); h["state"] != "needs_auth" || h["reason"] != "oauth2_refresh_failed" {
		t.Fatalf("poll refresh health: %v", h)
	}
}
