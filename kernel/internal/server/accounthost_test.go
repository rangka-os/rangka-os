package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Contract 0082: account hosts end to end, db driver. The token goes only to the org's own account host; changing
// the account host drops the stored secrets, so a person who may set fields cannot re-point a token they never saw.

const helpdeskConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: helpdesk_test
label: {id: Helpdesk uji}
summary: {id: Penghubung uji dengan host per akun.}
version: 1.0.0
hosts: ['{auth.subdomain}.helpdesk.example.com']
auth:
  type: token
  fields:
    - {name: subdomain, label: {id: Subdomain}}
    - {name: api_key, label: {id: API key}, secret: true}
actions:
  - name: get_ticket
    request:
      method: GET
      url: https://{auth.subdomain}.helpdesk.example.com/api/tickets/{input.id}
      headers: {Authorization: 'Bearer {auth.api_key}'}
    input:
      - {name: id, type: data, required: true}
`

const helpdeskKey = "helpdesk-key-0082-zzzzzzzz"

func TestAccountHostEndToEnd(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "helpdesk_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(helpdeskConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	v := &vendor{status: 200, answer: `{"ticket":{"id":42}}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	const path = "/api/v1/connectors/helpdesk_test/auth/"

	// the host comes first; a value that is not one DNS label is refused
	if r := putSecret(e, "helpdesk_test", "api_key", helpdeskKey); r.Status != 409 || !strings.Contains(string(r.Body), "account_host_first") {
		t.Fatalf("secret before host: %d %s", r.Status, r.Body)
	}
	for _, bad := range []string{"evil.com/", "evil.com#", "x@evil", "toko.helpdesk.example.com.evil.com", "a:443"} {
		if r := e.do("PUT", path+"subdomain", map[string]any{"value": bad}); r.Status != 400 || !strings.Contains(string(r.Body), "account_host_invalid") {
			t.Fatalf("subdomain %q: %d %s", bad, r.Status, r.Body)
		}
	}
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "Toko"})
	if r := putSecret(e, "helpdesk_test", "api_key", helpdeskKey); r.Status != 204 {
		t.Fatalf("put key: %d %s", r.Status, r.Body)
	}

	// the call goes to the resolved host only, and the audit names it
	if st, errs := waitJob(t, e, callJob(t, e, "helpdesk_test", "get_ticket", map[string]any{"id": "42"})); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	sent := v.sent()
	if len(sent) != 1 || sent[0].URL.Host != "toko.helpdesk.example.com" || sent[0].Header.Get("Authorization") != "Bearer "+helpdeskKey {
		t.Fatalf("requests: %d %v %q", len(sent), sent[0].URL, sent[0].Header.Get("Authorization"))
	}
	if a := dump(t, e, "select data::text from rk_audit where kind = 'connector.call'"); !strings.Contains(a, `"host": "toko.helpdesk.example.com"`) && !strings.Contains(a, `"host":"toko.helpdesk.example.com"`) {
		t.Fatalf("connector.call audit without the host: %s", a)
	}

	// the same account in another case keeps the key
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "toko"})
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/helpdesk_test/auth", nil), "api_key"); f["set"] != true {
		t.Fatalf("same account dropped the key: %v", f)
	}
	// another account drops it: nothing is sent to the new host until its own key is entered
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "attacker"})
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/helpdesk_test/auth", nil), "api_key"); f["set"] != false {
		t.Fatalf("key kept after the account changed: %v", f)
	}
	if a := dump(t, e, "select data::text from rk_audit where kind = 'secret.delete'"); !strings.Contains(a, "account_host_changed") {
		t.Fatalf("no secret.delete for the account change: %s", a)
	}
	st, errs := waitJob(t, e, callJob(t, e, "helpdesk_test", "get_ticket", map[string]any{"id": "42"}))
	if st != "discarded" || !strings.Contains(errs, "connector_needs_auth") || len(v.sent()) != 1 {
		t.Fatalf("call after the account changed: %s %s, %d requests", st, errs, len(v.sent()))
	}
	// deleting the host drops the key too
	if r := putSecret(e, "helpdesk_test", "api_key", helpdeskKey); r.Status != 204 {
		t.Fatalf("put key: %d %s", r.Status, r.Body)
	}
	e.must(204, "DELETE", path+"subdomain", nil)
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/helpdesk_test/auth", nil), "api_key"); f["set"] != false {
		t.Fatalf("key kept after the host was deleted: %v", f)
	}
	noLeak(t, "jobs and audit", []byte(dump(t, e, "select coalesce(errors::text, '') from rk_jobs")+dump(t, e, "select summary, data::text from rk_audit")), helpdeskKey)
}

// putSecret saves a secret as the Console does: with the account GET …/auth showed (contract 0082 §5).
func putSecret(e *env, connector, field, value string) *resp {
	e.t.Helper()
	acc, _ := e.must(200, "GET", "/api/v1/connectors/"+connector+"/auth", nil).JSON["account"].(string)
	return e.do("PUT", "/api/v1/connectors/"+connector+"/auth/"+field, map[string]any{"value": value, "expect_account": acc})
}

// Review round 2, M1 (probe TestRROwnerPutAfterFlip): the owner reads the form while the host is victim, mallory
// re-points it to attacker before the key is pasted. The key is refused (409 account_host_changed) instead of being
// bound to attacker, and a PUT without the account it is for is 428 account_expected, so an old client cannot skip it.
func TestAccountHostOwnerPutAfterFlip(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "helpdesk_test")
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(helpdeskConnector), 0o644)
	})
	v := &vendor{status: 200, answer: `{}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	const path = "/api/v1/connectors/helpdesk_test/auth/"
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "victim"})
	seen, _ := e.must(200, "GET", "/api/v1/connectors/helpdesk_test/auth", nil).JSON["account"].(string)
	if seen == "" {
		t.Fatal("GET …/auth has no account")
	}
	// mallory (connector_auth) re-points the host while the owner is pasting the key
	if _, err := e.s.API.Secrets.Set(context.Background(), "kopi-senja", "helpdesk_test", "subdomain", "attacker", "mallory"); err != nil {
		t.Fatal(err)
	}
	r := e.do("PUT", path+"api_key", map[string]any{"value": helpdeskKey, "expect_account": seen})
	if r.Status != 409 || !strings.Contains(string(r.Body), "account_host_changed") {
		t.Fatalf("key for the account the owner saw: %d %s", r.Status, r.Body)
	}
	if r := e.do("PUT", path+"api_key", map[string]any{"value": helpdeskKey}); r.Status != 428 || !strings.Contains(string(r.Body), "account_expected") {
		t.Fatalf("key without expect_account: %d %s", r.Status, r.Body)
	}
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/helpdesk_test/auth", nil), "api_key"); f["set"] != false {
		t.Fatalf("the key was stored: %v", f)
	}
	st, errs := waitJob(t, e, callJob(t, e, "helpdesk_test", "get_ticket", map[string]any{"id": "1"}))
	if st != "discarded" || !strings.Contains(errs, "connector_needs_auth") || len(v.sent()) != 0 {
		t.Fatalf("call: %s %s, %d requests", st, errs, len(v.sent()))
	}
	// the account fields themselves need no precondition, and the account the owner now sees takes the key
	if r := putSecret(e, "helpdesk_test", "api_key", helpdeskKey); r.Status != 204 {
		t.Fatalf("key for the current account: %d %s", r.Status, r.Body)
	}
	noLeak(t, "audit", []byte(dump(t, e, "select summary, data::text from rk_audit")), helpdeskKey)
}

const generatedConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: gen_test
label: {id: Gen uji}
summary: {id: Penghubung uji dengan kunci yang dibuat kernel.}
version: 1.0.0
hosts: ['{auth.subdomain}.helpdesk.example.com']
auth:
  type: token
  fields:
    - {name: subdomain, label: {id: Subdomain}}
    - {name: api_key, label: {id: API key}, secret: true}
    - {name: verify_token, label: {id: Verify token}, secret: true, generate: true}
actions:
  - name: get_ticket
    request:
      method: GET
      url: https://{auth.subdomain}.helpdesk.example.com/api/tickets/1
      headers: {Authorization: 'Bearer {auth.api_key}', X-Verify: '{auth.verify_token}'}
`

// Review round 2, L2: a generate: true secret belongs to the account too: a host change drops it with the others,
// instead of leaving a value that can never be sent again.
func TestAccountHostDropsGenerated(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "gen_test")
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(generatedConnector), 0o644)
	})
	e.login()
	const path = "/api/v1/connectors/gen_test/auth/"
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "victim"})
	for _, f := range []string{"api_key", "verify_token"} {
		if r := putSecret(e, "gen_test", f, "gen-"+f+"-0082-zzzzzzzz"); r.Status != 204 {
			t.Fatalf("%s: %d %s", f, r.Status, r.Body)
		}
	}
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "attacker"})
	for _, f := range []string{"api_key", "verify_token"} {
		if st := authField(t, e.must(200, "GET", "/api/v1/connectors/gen_test/auth", nil), f); st["set"] != false {
			t.Fatalf("%s kept after the host changed: %v", f, st)
		}
	}
}
