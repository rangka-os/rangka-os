package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// smsConnector is an SMS gateway stand-in whose send_sms is idempotent on the message_ref input, as zenziva.send_sms
// is (contract 0136 §4).
const smsConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: sms_mock
label: {id: SMS tiruan}
summary: {id: Penghubung SMS tiruan untuk uji notifikasi.}
version: 1.0.0
hosts: [sms.example.com]
auth:
  type: token
  fields:
    - {name: api_key, label: {id: API key}, secret: true}
actions:
  - name: send_sms
    request:
      method: POST
      url: https://sms.example.com/v1/sms
      headers: {Authorization: 'Bearer {auth.api_key}'}
      body:
        to: '{input.to}'
        message: '{input.text}'
        ref: '{input.message_ref}'
    input:
      - {name: to, type: phone, required: true}
      - {name: text, type: data, required: true}
      - {name: message_ref, type: data, required: true}
    idempotency: input.message_ref
`

const smsFlow = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: sms_halo
on: customer.updated
steps:
  - {notify: phone, channel: sms, template: 'Halo {event.customer_name}, data kamu diperbarui.', id: "'halo-' + event.name"}
`

// The issue's item 3 end to end: a flow's sms step reaches the SMS vendor through the connector action system.rk
// notify.sms names, with the message id in the ref input; the status says the connector; a rerun with the same step
// id sends nothing more (the action's idempotency on the ref).
func TestNotifySMSThroughConnector(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		txt := strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)
		txt = strings.Replace(txt, "  whatsapp: {enabled: true, connector: whatsapp_business}",
			"  whatsapp: {enabled: true, connector: whatsapp_business}\n  sms: {call: sms_mock.send_sms, ref: message_ref}", 1)
		if !strings.Contains(txt, "sms_mock.send_sms") {
			t.Fatal("system.rk has no notify block to change")
		}
		os.WriteFile(p, []byte(txt), 0o644)
		os.MkdirAll(filepath.Join(apps, "core", "flows"), 0o755)
		if err := os.WriteFile(filepath.Join(apps, "core", "flows", "sms_halo.rk"), []byte(smsFlow), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "sms_mock")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(smsConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	v := &vendor{status: 200, answer: `{"status":"1"}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/sms_mock/auth/api_key", map[string]any{"value": "sms-mock-key-0136"})
	st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
	if sms := get(st, "capabilities", "notify", "sms").(map[string]any); sms["driver"] != "connector" || sms["call"] != "sms_mock.send_sms" || sms["connector"] != "sms_mock" {
		t.Fatalf("status %v", sms)
	}
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0012", map[string]any{"phone": "0812-3456-7890"})
	calls := jobByKind(t, e, "call")
	if len(calls) != 1 {
		t.Fatalf("call jobs %v", calls)
	}
	if st, errs := waitJob(t, e, calls[0]); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	sent := v.sent()
	if len(sent) != 1 || sent[0].URL.String() != "https://sms.example.com/v1/sms" || sent[0].Header.Get("Authorization") != "Bearer sms-mock-key-0136" {
		t.Fatalf("vendor requests %v", sent)
	}
	v.mu.Lock()
	body := v.bodies[0]
	v.mu.Unlock()
	if !strings.Contains(body, `"to":"081234567890"`) || !strings.Contains(body, "data kamu diperbarui") || !strings.Contains(body, `"ref":"`) {
		t.Fatalf("vendor body %s", body)
	}
	// the same step id again (another save of the same customer): the call job's unique key is the same message id,
	// so nothing is queued or sent twice
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0012", map[string]any{"city": "Bandung"})
	time.Sleep(200 * time.Millisecond)
	if n := len(jobByKind(t, e, "call")); n != 1 {
		t.Fatalf("call jobs after a rerun: %d", n)
	}
	if n := len(v.sent()); n != 1 {
		t.Fatalf("vendor requests after a rerun: %d", n)
	}
}
