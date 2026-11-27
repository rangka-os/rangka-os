package server

import (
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
	if r := e.do("PUT", path+"api_key", map[string]any{"value": helpdeskKey}); r.Status != 409 || !strings.Contains(string(r.Body), "account_host_first") {
		t.Fatalf("secret before host: %d %s", r.Status, r.Body)
	}
	for _, bad := range []string{"evil.com/", "evil.com#", "x@evil", "toko.helpdesk.example.com.evil.com", "a:443"} {
		if r := e.do("PUT", path+"subdomain", map[string]any{"value": bad}); r.Status != 400 || !strings.Contains(string(r.Body), "account_host_invalid") {
			t.Fatalf("subdomain %q: %d %s", bad, r.Status, r.Body)
		}
	}
	e.must(204, "PUT", path+"subdomain", map[string]any{"value": "Toko"})
	e.must(204, "PUT", path+"api_key", map[string]any{"value": helpdeskKey})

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
	e.must(204, "PUT", path+"api_key", map[string]any{"value": helpdeskKey})
	e.must(204, "DELETE", path+"subdomain", nil)
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/helpdesk_test/auth", nil), "api_key"); f["set"] != false {
		t.Fatalf("key kept after the host was deleted: %v", f)
	}
	noLeak(t, "jobs and audit", []byte(dump(t, e, "select coalesce(errors::text, '') from rk_jobs")+dump(t, e, "select summary, data::text from rk_audit")), helpdeskKey)
}
