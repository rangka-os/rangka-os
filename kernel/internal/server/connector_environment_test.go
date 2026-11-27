package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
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

// hostEnvConnector is a host connector (contract 0063 §2) with environments.
const hostEnvConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: rangka_pay_env
label: {id: Pembayaran Rangka dua lingkungan}
summary: {id: Penghubung host contoh dengan uji coba dan transaksi nyata.}
version: 0.1.0
hosts: [api.sandbox.example.com, api.example.com]
experimental:
  provided_by: host
environments:
  - {name: sandbox, test: true, values: {api_host: api.sandbox.example.com}}
  - {name: production, values: {api_host: api.example.com}}
auth:
  type: token
  fields:
    - {name: access_token, label: {id: Access token}, secret: true}
actions:
  - name: status
    label: {id: Status}
    request: {method: GET, url: 'https://{env.api_host}/status', headers: {Authorization: 'Bearer {auth.access_token}'}}
`

// Review L7: who may read and switch the environment (the callers of a secret write, contract 0017 §3 and 0063 §2).
func TestConnectorEnvironmentWho(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	t.Setenv("RANGKA_SECRETS_DRIVER", "")
	t.Setenv("RANGKA_HOST_CONNECTORS", "rangka_pay_env")
	e := newEnv(t, false, func(apps, site string) {
		for name, text := range map[string]string{"pay_env": envConnector, "rangka_pay_env": hostEnvConnector} {
			p := filepath.Join(filepath.Dir(apps), "rangka-connectors", name, "connector.rk")
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	e.login()
	const path = "/api/v1/connectors/pay_env/environment"
	body := map[string]any{"environment": "production"}
	code := func(r *resp) any { return get(r.JSON, "error", "code") }

	rep := repEnv(t, e) // a member without connector_auth
	for _, m := range []string{"GET", "PUT"} {
		if r := rep.do(m, path, body); r.Status != 403 || code(r) != "forbidden" {
			t.Fatalf("sales_rep %s: %d %s", m, r.Status, r.Body)
		}
	}
	ai := assistantEnv(t, e, 10*time.Minute)
	for _, m := range []string{"GET", "PUT"} {
		if r := ai.do(m, path, body); r.Status != 403 || code(r) != "ai_forbidden" {
			t.Fatalf("assistant %s: %d %s", m, r.Status, r.Body)
		}
	}
	tok := &env{t: t, ts: e.ts, token: e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "cli"}).JSON["token"].(string)}
	tok.must(200, "GET", path, nil) // a token may read
	if r := tok.do("PUT", path, body); r.Status != 403 || code(r) != "forbidden" {
		t.Fatalf("token without secrets:write: %d %s", r.Status, r.Body)
	}
	// a host connector is switched only by the host
	if r := e.do("PUT", "/api/v1/connectors/rangka_pay_env/environment", body); r.Status != 409 || code(r) != "secret_host_provided" {
		t.Fatalf("owner on a host connector: %d %s", r.Status, r.Body)
	}
	host := hostTokenEnv(e, "secrets:host")
	if r := host.do("PUT", path, body); r.Status != 403 {
		t.Fatalf("secrets:host on an owner connector: %d %s", r.Status, r.Body)
	}
	if r := host.must(200, "PUT", "/api/v1/connectors/rangka_pay_env/environment", body); r.JSON["active"] != "production" {
		t.Fatalf("host switch: %s", r.Body)
	}
	if a := dump(t, e, "select data::text from rk_audit where kind = 'connector.environment'"); !strings.Contains(a, `"by": "host"`) {
		t.Fatalf("host switch audit: %s", a)
	}
	// a token with secrets:write switches an owner connector
	w := hostTokenEnv(e, "secrets:write")
	if r := w.must(200, "PUT", path, body); r.JSON["active"] != "production" {
		t.Fatalf("secrets:write switch: %s", r.Body)
	}
}

// Review L7: a switch drops a company connector's test state (contract 0033 §3), so it must be tested again.
func TestConnectorEnvironmentSwitchUntests(t *testing.T) {
	text := strings.Replace(companyConnector, "hosts: [api.example.com]", "hosts: [api.example.com, api2.example.com]\nenvironments:\n"+
		"  - {name: sandbox, test: true, values: {h: api.example.com}}\n  - {name: production, values: {h: api2.example.com}}", 1)
	e, _ := companyEnvWith(t, true, text, nil)
	e.must(200, "POST", testPath, map[string]any{"action": "list_items"})
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_connector_checks where state = 'tested'")); n != "1" {
		t.Fatalf("tested rows before: %s", n)
	}
	e.must(200, "PUT", "/api/v1/connectors/x_test/environment", map[string]any{"environment": "production"})
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_connector_checks")); n != "0" {
		t.Fatalf("check rows after the switch: %s", n)
	}
}

// legacyEnvConnector is a connector that moved its owner-typed api_host to environments: the old field is gone from
// the file, but an org that set it before still holds it in rk_secrets.
const legacyEnvConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: pay_legacy
label: {id: Pembayaran lama}
summary: {id: Penghubung contoh yang pindah ke lingkungan.}
version: 0.2.0
hosts: [api.sandbox.example.com, api.example.com]
environments:
  - {name: sandbox, test: true, values: {api_host: api.sandbox.example.com}}
  - {name: production, values: {api_host: api.example.com}}
auth:
  type: token
  fields:
    - {name: access_token, label: {id: Access token}, secret: true}
    - {name: api_host, label: {id: Host}, required: false}
actions:
  - name: status
    label: {id: Status}
    request: {method: GET, url: 'https://{env.api_host}/status', headers: {Authorization: 'Bearer {auth.access_token}'}}
`

// Review L10, N1, N4: orgs that hold a connector's keys from before it had environments keep the environment their
// stored host names (else the first non-test one): when the connector gains environments, or on the very first load.
// A connector first seen with environments later is new and is never seeded; a seeded connector is seeded once.
func TestSeedEnvironments(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		p = filepath.Join(filepath.Dir(apps), "rangka-connectors", "pay_legacy", "connector.rk")
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(legacyEnvConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	ctx := context.Background()
	const path = "/api/v1/connectors/pay_legacy/environment"
	exec := func(q string) {
		t.Helper()
		if _, err := e.s.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	seed := func() {
		t.Helper()
		if err := seedEnvironments(ctx, e.s.DB, e.s.API.Engine.Reg(), e.s.API.Secrets); err != nil {
			t.Fatal(err)
		}
	}
	active := func() map[string]any { t.Helper(); return e.must(200, "GET", path, nil).JSON }
	// the start recorded pay_legacy with environments; no org held its keys then
	if n := strings.TrimSpace(dump(t, e, "select environments::text from rk_connector_env_seen where connector = 'pay_legacy'")); n != "true" {
		t.Fatalf("seen at start: %q", n)
	}
	e.must(204, "PUT", "/api/v1/connectors/pay_legacy/auth/access_token", map[string]any{"value": "tok-0079-legacy-zzzz"})
	e.must(204, "PUT", "/api/v1/connectors/pay_legacy/auth/api_host", map[string]any{"value": "api.example.com"})

	// a connector first seen with environments on a later load is new: never seeded, even with keys
	exec("delete from rk_connector_env_seen where connector = 'pay_legacy'")
	seed()
	if r := active(); r["active"] != "sandbox" || r["set_by"] != nil {
		t.Fatalf("new connector seeded: %v", r)
	}
	// it gains environments (seen without them before): production, as its stored host names
	exec("update rk_connector_env_seen set environments = false where connector = 'pay_legacy'")
	seed()
	if r := active(); r["active"] != "production" || r["set_by"] != "system:migration" {
		t.Fatalf("gained environments: %v", r)
	}
	if a := dump(t, e, "select data::text from rk_audit where kind = 'connector.environment'"); !strings.Contains(a, `"by": "migration"`) {
		t.Fatalf("audit: %s", a)
	}
	// once: with the choice gone and the connector still recorded with environments, a later load seeds nothing
	exec("delete from rk_connector_environments")
	seed()
	if r := active(); r["active"] != "sandbox" || r["set_by"] != nil {
		t.Fatalf("seeded twice: %v", r)
	}
	// the very first load (an empty table): keys from before environments existed are seeded; a stored sandbox base
	// URL keeps the default, no host at all falls back to production
	e.must(204, "PUT", "/api/v1/connectors/pay_legacy/auth/api_host", map[string]any{"value": "https://api.sandbox.example.com/v1"})
	exec("delete from rk_connector_env_seen")
	seed()
	if r := active(); r["active"] != "sandbox" || r["set_by"] != nil {
		t.Fatalf("sandbox host: %v", r)
	}
	e.must(204, "DELETE", "/api/v1/connectors/pay_legacy/auth/api_host", nil)
	exec("delete from rk_connector_env_seen")
	seed()
	if r := active(); r["active"] != "production" {
		t.Fatalf("no host: %v", r)
	}
}

// Review N1: a company connector created with environments by a change set is recorded at the reload that applies
// it, so a later start (another seeding pass) never moves the org that set its keys meanwhile out of the sandbox.
func TestSeedSkipsConnectorCreatedWithEnvironments(t *testing.T) {
	e, _ := companyEnv(t, false)
	text := strings.Replace(companyConnector, "name: x_test", "name: x_envpay", 1)
	text = strings.Replace(text, "hosts: [api.example.com]", "hosts: [api.example.com, api2.example.com]\nenvironments:\n"+
		"  - {name: sandbox, test: true, values: {h: api.example.com}}\n  - {name: production, values: {h: api2.example.com}}", 1)
	id := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Pembayaran", "ops": []any{flowOp("connectors/x_envpay.rk", text)}}).JSON["id"].(string)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/preview", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{"note": "ok"})
	if ap := e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil).JSON; ap["status"] != "applied" {
		t.Fatalf("apply: %v", ap)
	}
	if n := strings.TrimSpace(dump(t, e, "select environments::text from rk_connector_env_seen where connector = 'x_envpay'")); n != "true" {
		t.Fatalf("not recorded at reload: %q", n)
	}
	e.must(204, "PUT", "/api/v1/connectors/x_envpay/auth/access_token", map[string]any{"value": "tok-0079-envpay-zzzz"})
	// a restart: the start-up seeding pass
	if err := seedEnvironments(context.Background(), e.s.DB, e.s.API.Engine.Reg(), e.s.API.Secrets); err != nil {
		t.Fatal(err)
	}
	if r := e.must(200, "GET", "/api/v1/connectors/x_envpay/environment", nil).JSON; r["active"] != "sandbox" || r["set_by"] != nil {
		t.Fatalf("after the restart: %v", r)
	}
}

// Review N5: one connector that fails to seed does not stop the others; the error names it.
func TestSeedEnvironmentsGoesOnAfterAFailure(t *testing.T) {
	e := envConnectorEnv(t)
	envs := []any{map[string]any{"name": "sandbox", "test": true, "values": map[string]any{"h": "sb.example.com"}},
		map[string]any{"name": "production", "values": map[string]any{"h": "api.example.com"}}}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{
		"a_fail": {Data: map[string]any{"environments": envs}},
		"b_ok":   {Data: map[string]any{"environments": envs}},
	}}
	real := seedOne
	t.Cleanup(func() { seedOne = real })
	seedOne = func(ctx context.Context, db *pg.Pool, sec *secrets.Service, name string, envs []meta.Environment, first bool) error {
		if name == "a_fail" {
			return errors.New("boom")
		}
		return real(ctx, db, sec, name, envs, first)
	}
	err := seedEnvironments(context.Background(), e.s.DB, reg, e.s.API.Secrets)
	if err == nil || !strings.Contains(err.Error(), "connector a_fail: boom") {
		t.Fatalf("error: %v", err)
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_connector_env_seen where connector = 'b_ok'")); n != "1" {
		t.Fatalf("b_ok not recorded after a_fail failed: %s", n)
	}
}

// Re-review N4: a call step queued by a flow carries the environment active when the flow ran, and the job sends there.
func TestFlowCallJobCarriesEnvironment(t *testing.T) {
	e := envConnectorEnv(t)
	v := &vendor{status: 200, answer: `{}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	flow := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json\n" +
		"name: cek_bayar\nlabel: {id: Cek pembayaran}\nsteps:\n  - call: pay_env.status\n"
	if err := os.WriteFile(filepath.Join(e.apps, "crm", "flows", "cek_bayar.rk"), []byte(flow), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.must(200, "PUT", "/api/v1/connectors/pay_env/environment", map[string]any{"environment": "production"})
	e.must(200, "POST", "/api/v1/flows/cek_bayar/run", map[string]any{})
	for i := 0; i < 200 && len(v.sent()) == 0; i++ {
		time.Sleep(25 * time.Millisecond)
	}
	if args := dump(t, e, "select args::text from rk_jobs where kind = 'call'"); !strings.Contains(args, `"environment": "production"`) {
		t.Fatalf("job args: %s", args)
	}
	if reqs := v.sent(); len(reqs) != 1 || reqs[0].URL.Hostname() != "api.example.com" {
		t.Fatalf("vendor requests: %v", reqs)
	}
}
