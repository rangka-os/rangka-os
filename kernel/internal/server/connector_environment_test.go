package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Contract 0079 §2: a connector with a sandbox and a production environment.
const envConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: pay_env
label: {id: Pembayaran dua lingkungan}
summary: {id: Penghubung contoh dengan uji coba dan transaksi nyata.}
version: 0.1.0
hosts: [api.sandbox.example.com, api.example.com]
environments:
  - name: sandbox
    label: {id: Uji coba}
    test: true
    values: {api_host: api.sandbox.example.com}
  - name: production
    label: {id: Transaksi nyata}
    values: {api_host: api.example.com}
auth:
  type: none
actions:
  - name: status
    label: {id: Status}
    request: {method: GET, url: 'https://{env.api_host}/status'}
  - name: live_only
    label: {id: Hanya produksi}
    request: {method: GET, url: 'https://api.example.com/status'}
`

func envConnectorEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(filepath.Dir(apps), "rangka-connectors", "pay_env", "connector.rk")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(envConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	return e
}

func TestConnectorEnvironmentAPI(t *testing.T) {
	e := envConnectorEnv(t)
	const path = "/api/v1/connectors/pay_env/environment"
	r := e.must(200, "GET", path, nil)
	if r.JSON["active"] != "sandbox" || r.JSON["default"] != "sandbox" || r.JSON["set_by"] != nil || len(r.JSON["environments"].([]any)) != 2 {
		t.Fatalf("before: %s", r.Body)
	}
	pay := catalogueEntry(t, e.must(200, "GET", "/api/v1/catalogue", nil).JSON["connectors"], "pay_env")
	if pay["environment"] != "sandbox" || pay["tier"] != "community" {
		t.Fatalf("catalogue before: %v", pay)
	}
	// the sandbox never reaches a production host, even through a fixed URL
	id, err := e.s.Queue.Enqueue(context.Background(), nil, "call", "kopi-senja", map[string]any{"connector": "pay_env", "action": "live_only"},
		engine.EnqueueOpts{MaxAttempts: 5})
	if err != nil {
		t.Fatal(err)
	}
	st, errs := waitJob(t, e, id)
	if st != "discarded" || !strings.Contains(errs, "connector_environment_host_refused") || strings.Count(errs, `"attempt"`) != 1 {
		t.Fatalf("live_only in the sandbox: %s %s", st, errs)
	}
	if a := dump(t, e, "select data::text from rk_audit where kind = 'connector.error'"); !strings.Contains(a, `"environment": "sandbox"`) || !strings.Contains(a, "connector_environment_host_refused") {
		t.Fatalf("connector.error audit: %s", a)
	}

	if r := e.do("PUT", path, map[string]any{"environment": "staging"}); r.Status != 422 || get(r.JSON, "error", "code") != "unknown_environment" {
		t.Fatalf("unknown: %d %s", r.Status, r.Body)
	}
	if r := e.do("GET", "/api/v1/connectors/whatsapp_business/environment", nil); r.Status != 404 || get(r.JSON, "error", "code") != "no_environments" {
		t.Fatalf("no environments: %d %s", r.Status, r.Body)
	}
	r = e.must(200, "PUT", path, map[string]any{"environment": "production"})
	if r.JSON["active"] != "production" || r.JSON["default"] != "sandbox" || r.JSON["set_by"] != "ceo@saga.co.id" || r.JSON["set_at"] == nil {
		t.Fatalf("after: %s", r.Body)
	}
	pay = catalogueEntry(t, e.must(200, "GET", "/api/v1/catalogue", nil).JSON["connectors"], "pay_env")
	if pay["environment"] != "production" {
		t.Fatalf("catalogue after: %v", pay)
	}
	if a := dump(t, e, "select data::text from rk_audit where kind = 'connector.environment'"); !strings.Contains(a, `"from": "sandbox"`) || !strings.Contains(a, `"to": "production"`) {
		t.Fatalf("connector.environment audit: %s", a)
	}
	// the same choice again changes nothing and audits nothing
	e.must(200, "PUT", path, map[string]any{"environment": "production"})
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_audit where kind = 'connector.environment'")); n != "1" {
		t.Fatalf("audit rows: %s", n)
	}
}

// Review M2: the OAuth2 refresh is held to the active environment too. A token_url on the production auth host is
// refused while the sandbox is active (permanent, the stored token is kept), and nothing is sent.
func TestOAuthRefreshRefusedInOtherEnvironment(t *testing.T) {
	text := strings.Replace(oauthCompany, "hosts: [api.example.com, auth.example.com]",
		"hosts: [api.example.com, auth.example.com, api-sb.example.com, auth-sb.example.com]\nenvironments:\n"+
			"  - {name: sandbox, test: true, values: {api_host: api-sb.example.com, auth_host: auth-sb.example.com}}\n"+
			"  - {name: production, values: {api_host: api.example.com, auth_host: auth.example.com}}", 1)
	text = strings.Replace(text, "url: https://api.example.com/items", "url: 'https://{env.api_host}/items'", 1)
	e, v := companyEnvWith(t, false, strings.Replace(text, "TOKEN_HOST", "auth.example.com", 1), nil)
	for k, val := range map[string]string{"client_id": "cid", "client_secret": "csecret-0079-zzzz", "refresh_token": "rtok-0079-zzzz",
		"access_token": "atok-0079-zzzz", "expires_at": "2000-01-01T00:00:00Z"} {
		e.must(204, "PUT", "/api/v1/connectors/x_test/auth/"+k, map[string]any{"value": val})
	}
	r := e.must(200, "POST", testPath, map[string]any{"action": "list_items"})
	if r.JSON["ok"] != false || !strings.Contains(string(r.Body), "connector_environment_host_refused") {
		t.Fatalf("refresh in the sandbox to the production token_url: %s", r.Body)
	}
	if len(v.sent()) != 0 {
		t.Fatalf("%d requests sent", len(v.sent()))
	}
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/x_test/auth", nil), "access_token"); f["set"] != true {
		t.Fatalf("the access token was dropped: %v", f)
	}
}

// Review M3: a change set whose flow calls an unofficial catalogue connector the site does not use yet is high, so
// only the owner approves it.
func TestUnofficialConnectorFlowIsHigh(t *testing.T) {
	e := envConnectorEnv(t)
	if e.s.API.Engine.Reg().Connectors["fonnte"] == nil {
		t.Skip("rangka-connectors has no fonnte")
	}
	flow := `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: kirim_wa
label: {id: Kirim WhatsApp}
on: deal.updated
steps:
  - {call: fonnte.send_text, with: {target: "'0812'", message: "'halo'"}}
`
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Kirim WA", "ops": []any{flowOp("flows/kirim_wa.rk", flow)}}).JSON
	if cs["risk"] != "high" {
		t.Fatalf("risk %v: %v", cs["risk"], cs)
	}
}

// Review L4: a flow's call is pinned to the environment active when it was queued; the job runs there even after a
// switch.
func TestCallPinnedEnvironment(t *testing.T) {
	e := envConnectorEnv(t)
	v := &vendor{status: 200, answer: `{}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	ctx := context.Background()
	reg := e.s.API.Engine.Reg()
	if env, err := callEnvironment(ctx, e.s.DB, reg, "kopi-senja", "pay_env"); err != nil || env != "sandbox" {
		t.Fatalf("pin before a switch: %q %v", env, err)
	}
	if env, err := callEnvironment(ctx, e.s.DB, reg, "kopi-senja", "whatsapp_business"); err != nil || env != "" {
		t.Fatalf("pin without environments: %q %v", env, err)
	}
	e.must(200, "PUT", "/api/v1/connectors/pay_env/environment", map[string]any{"environment": "production"})
	if env, _ := callEnvironment(ctx, e.s.DB, reg, "kopi-senja", "pay_env"); env != "production" {
		t.Fatalf("pin after the switch: %q", env)
	}
	// queued under sandbox, run after the switch: it still goes to the sandbox host
	id, err := e.s.Queue.Enqueue(ctx, nil, "call", "kopi-senja", map[string]any{"connector": "pay_env", "action": "status", "environment": "sandbox"},
		engine.EnqueueOpts{MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if st, errs := waitJob(t, e, id); st != "completed" {
		t.Fatalf("pinned call: %s %s", st, errs)
	}
	sent := v.sent()
	if len(sent) != 1 || sent[0].URL.Hostname() != "api.sandbox.example.com" {
		t.Fatalf("sent: %v", sent)
	}
}
