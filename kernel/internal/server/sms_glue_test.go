package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Contract 0136 §4 beside waves 1-8: SMS is a scheduled delivery channel like WhatsApp (0121), an SMS to a member's
// phone is in the member's language while a customer's is in the business's (0116, 0125), an erasure scrubs and
// cancels the SMS still queued to the person (0128), and a failed SMS call lands in the error log (0131).

// smsEnv is a kernel whose system.rk sends SMS through sms_mock.send_sms (ref: message_ref), with flows that text a
// member when their member record changes and a customer when theirs does, both in two languages.
func smsEnv(t *testing.T, v *vendor, connector string) *env {
	t.Helper()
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
		writeFile(t, filepath.Join(apps, "core", "flows", "sms_profil.rk"), `name: sms_profil
on: user.changed
fields: [employee_no]
steps:
  - notify: phone
    channel: sms
    template: {id: 'Halo {event.full_name}, profil kamu diperbarui.', en: 'Hi {event.full_name}, your profile was updated.'}
`)
		writeFile(t, filepath.Join(apps, "core", "flows", "sms_pelanggan.rk"), `name: sms_pelanggan
on: customer.changed
fields: [city]
steps:
  - notify: phone
    channel: sms
    template: {id: 'Halo {event.customer_name}, alamat kamu diperbarui.', en: 'Hi {event.customer_name}, your address was updated.'}
`)
		writeFile(t, filepath.Join(site, "custom", "customer.rk"), "model: customer\noverrides:\n  phone: {personal: true}\n  customer_name: {personal: true}\n")
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "sms_mock")
		os.MkdirAll(dir, 0o755)
		writeFile(t, filepath.Join(dir, "connector.rk"), connector)
	})
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/sms_mock/auth/api_key", map[string]any{"value": "sms-mock-key-0136"})
	return e
}

func vendorBodies(v *vendor) []map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []map[string]any
	for _, b := range v.bodies {
		var m map[string]any
		json.Unmarshal([]byte(b), &m)
		out = append(out, m)
	}
	return out
}

func waitBodies(t *testing.T, v *vendor, n int) []map[string]any {
	t.Helper()
	for i := 0; i < 400; i++ {
		if got := vendorBodies(v); len(got) >= n {
			return got
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("the SMS vendor got fewer than %d messages: %v", n, vendorBodies(v))
	return nil
}

// A member reads the SMS in their language; a customer, whatever the language of who changed them, the business's.
func TestSMSInTheRecipientsLanguage(t *testing.T) {
	v := &vendor{status: 200, answer: `{"status":"1"}`}
	e := smsEnv(t, v, smsConnector)
	e.must(200, "PUT", "/api/v1/me/locale", map[string]any{"language": "en"})
	e.must(200, "PATCH", "/api/v1/r/user/USR-001", map[string]any{"phone": "0812-1111-2222"})
	e.must(200, "PATCH", "/api/v1/r/user/USR-001", map[string]any{"employee_no": "K-77"})
	got := waitBodies(t, v, 1)
	if got[0]["to"] != "081211112222" || !strings.HasPrefix(got[0]["message"].(string), "Hi ") || !strings.Contains(got[0]["message"].(string), "your profile was updated") {
		t.Fatalf("member SMS %v", got[0])
	}
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0012", map[string]any{"phone": "0813-3333-4444"})
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0012", map[string]any{"city": "Bogor"})
	got = waitBodies(t, v, 2)
	if got[1]["to"] != "081333334444" || !strings.Contains(got[1]["message"].(string), "alamat kamu diperbarui") {
		t.Fatalf("customer SMS %v", got[1])
	}
	// the audit keeps the business's words, as for WhatsApp
	if x := sqlOne(t, e, "select summary from rk_audit where kind = 'notify.sms' and target = 'flow/sms_profil' order by id desc limit 1"); !strings.Contains(x.(string), "profil kamu diperbarui") {
		t.Fatalf("audit summary %v", x)
	}
}

// Scheduled delivery by SMS: text only, to the member record's phone, in the recipient's language, with a message id
// that is the same for a rerun of the slot (the action's idempotency sends it once).
func TestDeliverySMS(t *testing.T) {
	v := &vendor{status: 200, answer: `{"status":"1"}`}
	e := smsEnv(t, v, smsConnector)
	if r := e.do("POST", "/api/v1/schedules", schedBody("x", map[string]any{"kind": "dashboard", "name": "sales_overview", "period": 7},
		"0 7 * * 1", "sms", "pdf", "ceo@saga.co.id")); r.Status != 422 || errCode(r) != "format_channel" {
		t.Fatalf("sms pdf: %d %s", r.Status, r.Body)
	}
	s := e.must(201, "POST", "/api/v1/schedules", schedBody("Ringkasan SMS", map[string]any{"kind": "dashboard", "name": "sales_overview", "period": 7},
		"0 7 * * 1", "sms", "text", "ceo@saga.co.id")).JSON
	if w := s["warnings"].([]any); len(w) != 1 || get(w[0], "code") != "recipient_no_phone" {
		t.Fatalf("warnings without a phone: %v", s["warnings"])
	}
	if l := e.must(200, "GET", "/api/v1/schedules", nil).JSON; l["sms_available"] != true {
		t.Fatalf("list: %v", l)
	}
	id := s["id"].(string)
	e.must(200, "PATCH", "/api/v1/r/user/USR-001", map[string]any{"phone": "0812-1111-2222"})
	e.must(200, "PUT", "/api/v1/me/locale", map[string]any{"language": "en"})
	slot := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if res := runDelivery(t, e, id, slot); res["sent"] != 1 {
		t.Fatalf("run %v", res)
	}
	got := waitBodies(t, v, 1)
	msg, _ := got[0]["message"].(string)
	if got[0]["to"] != "081211112222" || !strings.HasPrefix(msg, "Ringkasan SMS\n") || !strings.Contains(msg, "Open in the app: ") || len(got[0]["ref"].(string)) != 32 {
		t.Fatalf("delivery SMS %v", got[0])
	}
	if want := engine.DeliveryMessageRef("kopi-senja", id, "sms", slot, "081211112222"); got[0]["ref"] != want {
		t.Fatalf("ref %v, want %s", got[0]["ref"], want)
	}
	// the same slot again (a retried run that lost its claim): the call job's unique key is the same message id
	sqlOne(t, e, "delete from rk_delivery_sends where schedule = $1 returning 1", id)
	runDelivery(t, e, id, slot)
	time.Sleep(200 * time.Millisecond)
	if n := len(jobByKind(t, e, "call")); n != 1 {
		t.Fatalf("call jobs after a rerun of the slot: %d", n)
	}
}

// A failing SMS provider: the call job's failure is in the error log like any connector call (WhatsApp's too); the
// person then asks for erasure: the SMS still queued to them is cancelled and their number and name leave its input.
func TestSMSErrorLogAndErasure(t *testing.T) {
	v := &vendor{status: 500, answer: `{"status":"0","text":"gateway down"}`}
	e := smsEnv(t, v, strings.Replace(smsConnector, "    idempotency: input.message_ref\n", "    idempotency: input.message_ref\n    retry: {max: 3}\n", 1))
	c := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Bu Ratna Hapus", "phone": "0815-5555-6666"}).JSON
	name := c["name"].(string)
	e.must(200, "PATCH", "/api/v1/r/customer/"+name, map[string]any{"city": "Depok"})
	calls := jobByKind(t, e, "call")
	if len(calls) != 1 {
		t.Fatalf("call jobs %v", calls)
	}
	var groups []any
	for i := 0; i < 200 && len(groups) == 0; i++ {
		time.Sleep(25 * time.Millisecond)
		groups = rowsAny(e.must(200, "GET", "/api/v1/system/errors", nil).JSON["data"])
	}
	found := false
	for _, g := range groups {
		found = found || get(g, "kind") == "call"
	}
	if !found {
		t.Fatalf("no call entry in the error log: %v", groups)
	}
	if st := sqlOne(t, e, "select state from rk_jobs where id = $1", calls[0]).(string); st != "retryable" {
		t.Fatalf("job state %s", st)
	}
	er := pdRequest(e, "erasure", "customer", name)
	out := e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil).JSON
	if get(out, "outcome", "messages") != 1.0 {
		t.Fatalf("outcome %v", out["outcome"])
	}
	args := sqlOne(t, e, "select args::text from rk_jobs where id = $1", calls[0]).(string)
	st := sqlOne(t, e, "select state from rk_jobs where id = $1", calls[0]).(string)
	if st != "cancelled" || strings.Contains(args, "081555556666") || strings.Contains(args, "Ratna") || !strings.Contains(args, engine.DataRequestScrub) {
		t.Fatalf("queued SMS after the erasure: %s %s", st, args)
	}
}

func rowsAny(v any) []any {
	l, _ := v.([]any)
	return l
}
