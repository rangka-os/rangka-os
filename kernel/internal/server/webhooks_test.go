package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/webhooks"
)

// Contract 0092: outbound webhooks, end to end against a real Postgres and an httptest receiver.

const hookCrewModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: crew\nnaming: CRW-{####}\nlabel: {id: Kru}\ntitle_field: crew_name\nfields:\n" +
	"  - {name: crew_name, type: data, label: {id: Nama}, in_list: true}\n" +
	"  - {name: pay, type: currency, label: {id: Upah}, in_list: true, hidden_for: [sales_rep]}\n" +
	"  - {name: lines, type: table, of: crew_line, label: {id: Baris}}\n" +
	"permissions:\n  - {role: sales_rep, read: true, if: \"crew_name != 'Rahasia'\"}\n"

const hookCrewLine = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: crew_line\nlabel: {id: Baris kru}\nis_child: true\nfields:\n" +
	"  - {name: shift, type: data, label: {id: Shift}}\n" +
	"  - {name: bonus, type: currency, label: {id: Bonus}, hidden_for: [sales_rep]}\n"

const hookEmitFlow = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json\n" +
	"name: kru_baru\non: crew.created\nsteps:\n" +
	"  - emit: kru_baru\n    values: {nama: event.crew_name, upah: event.pay}\n"

const hookDeclared = "\nwebhooks:\n" +
	"  - name: gudang\n    label: Gudang\n    url: https://example.com:PORT/gudang\n    events: [crew.created]\n    role: owner\n"

// receiver is a test receiver: it records every request and answers with the next status of plan (200 after).
type receiver struct {
	srv  *httptest.Server
	mu   sync.Mutex
	got  []hookReq
	plan []int
	port string
}

type hookReq struct {
	Header http.Header
	Body   []byte
	Path   string
}

func newReceiver(t *testing.T) *receiver {
	rc := &receiver{}
	rc.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc.mu.Lock()
		rc.got = append(rc.got, hookReq{Header: r.Header.Clone(), Body: b, Path: r.URL.Path})
		code := 200
		if len(rc.plan) > 0 {
			code, rc.plan = rc.plan[0], rc.plan[1:]
		}
		rc.mu.Unlock()
		w.WriteHeader(code)
		w.Write([]byte("diterima " + r.Header.Get("webhook-signature"))) // a receiver that echoes what it got
	}))
	t.Cleanup(rc.srv.Close)
	_, rc.port, _ = net.SplitHostPort(strings.TrimPrefix(rc.srv.URL, "https://"))
	return rc
}

func (rc *receiver) url(path string) string { return "https://example.com:" + rc.port + path }

func (rc *receiver) requests() []hookReq {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]hookReq{}, rc.got...)
}

func (rc *receiver) setPlan(codes ...int) {
	rc.mu.Lock()
	rc.plan = codes
	rc.mu.Unlock()
}

// webhookEnv starts Kopi Senja with the crew model, the emit flow, a KEK and a receiver the kernel reaches as
// example.com (resolved to loopback, opened by the allow-list unless strict).
func webhookEnv(t *testing.T, strict bool, declared bool) (*env, *receiver) {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	rc := newReceiver(t)
	e := newEnv(t, false, func(apps, site string) {
		files := map[string]string{
			filepath.Join(apps, "crm", "models", "crew.rk"):      hookCrewModel,
			filepath.Join(apps, "crm", "models", "crew_line.rk"): hookCrewLine,
			filepath.Join(site, "flows", "kru_baru.rk"):          hookEmitFlow,
		}
		os.MkdirAll(filepath.Join(site, "flows"), 0o755)
		for p, c := range files {
			if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if declared {
			p := filepath.Join(site, "system.rk")
			b, _ := os.ReadFile(p)
			if err := os.WriteFile(p, append(b, []byte(strings.ReplaceAll(hookDeclared, "PORT", rc.port))...), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	lookup := func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	eg := connectors.Egress{}.WithLookup(lookup)
	if !strict {
		_, lo, _ := net.ParseCIDR("127.0.0.0/8")
		eg = connectors.Egress{Allow: []*net.IPNet{lo}}.WithLookup(lookup)
	}
	e.s.SetWebhookEgress(eg)
	e.s.webhookPolicy = WebhookPolicy{Attempts: 3, DisableAfter: 2, Backoff: func(int) time.Duration { return 20 * time.Millisecond }, HTTP: rc.srv.Client()}
	e.login()
	return e, rc
}

// hookWait polls cond for up to 10 s.
func hookWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func deliveries(e *env, id string) []map[string]any {
	var out []map[string]any
	for _, x := range e.must(200, "GET", "/api/v1/webhooks/"+id+"/deliveries", nil).JSON["data"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return out
}

func waitDeliveries(t *testing.T, e *env, id string, n int, final bool) []map[string]any {
	t.Helper()
	var ds []map[string]any
	defer func() {
		if t.Failed() {
			t.Logf("deliveries: %v", ds)
		}
	}()
	hookWait(t, "deliveries", func() bool {
		ds = deliveries(e, id)
		if len(ds) < n {
			return false
		}
		for _, d := range ds {
			if final && (d["status"] == "pending" || d["status"] == "retrying") {
				return false
			}
		}
		return true
	})
	return ds
}

func payloadOf(t *testing.T, r hookReq) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("body %s: %v", r.Body, err)
	}
	return m
}

func TestWebhooksDeliverSignedAndRedacted(t *testing.T) {
	e, rc := webhookEnv(t, false, false)
	created := e.must(201, "POST", "/api/v1/webhooks", map[string]any{"label": "Gudang", "url": rc.url("/hook?token=tok-rahasia-123"),
		"events": []any{"crew.created", "custom:kru_baru"}, "role": "sales_rep", "filter": "crew_name != 'Lewati'"}).JSON
	secret, _ := created["secret_value"].(string)
	id, _ := created["id"].(string)
	if !strings.HasPrefix(secret, "whsec_") || !strings.HasPrefix(id, "wh_") || created["active"] != true {
		t.Fatalf("created %v", created)
	}
	if u := created["url"].(string); strings.Contains(u, "tok-rahasia-123") || !strings.Contains(u, "token=***") {
		t.Fatalf("url not masked: %s", u)
	}
	list := e.must(200, "GET", "/api/v1/webhooks", nil)
	noLeak(t, "list", list.Body, secret, "tok-rahasia-123")
	if get(list.JSON, "catalogue", "custom", 0, "event") != "custom:kru_baru" {
		t.Fatalf("catalogue: %v", list.JSON["catalogue"])
	}

	// a record the role may read: one signed delivery for crew.created, one for the flow's emit
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Budi", "pay": 250000, "lines": []any{map[string]any{"shift": "pagi", "bonus": 5000}}})
	// one the role may not read (permissions if:), and one the filter drops: neither sends crew.created
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Rahasia", "pay": 999})
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Lewati", "pay": 1})
	ds := waitDeliveries(t, e, id, 4, true) // Budi created + 3 emits (custom events carry what the flow chose)
	var types []string
	for _, d := range ds {
		types = append(types, d["type"].(string))
		if d["status"] != "delivered" {
			t.Fatalf("delivery %v", d)
		}
	}
	if strings.Count(strings.Join(types, ","), "crew.created") != 1 || strings.Count(strings.Join(types, ","), "custom:kru_baru") != 3 {
		t.Fatalf("types %v", types)
	}
	reqs := rc.requests()
	if len(reqs) != 4 {
		t.Fatalf("receiver got %d requests", len(reqs))
	}
	for _, r := range reqs {
		// the receiver's side of §3: the signature verifies with the secret shown once, and the id is the idempotency key
		if err := webhooks.Verify(secret, r.Header, r.Body, time.Now(), 5*time.Minute); err != nil {
			t.Fatalf("receiver cannot verify: %v", err)
		}
		p := payloadOf(t, r)
		if p["id"] != r.Header.Get("webhook-id") || !strings.HasPrefix(p["id"].(string), "msg_") || p["org"] != "kopi-senja" || p["webhook"] != id {
			t.Fatalf("payload %v", p)
		}
		if r.Path != "/hook" {
			t.Fatalf("path %s", r.Path)
		}
		if p["type"] != "crew.created" {
			continue
		}
		rec := get(p, "data", "record").(map[string]any)
		if rec["crew_name"] != "Budi" || get(p, "data", "op") != "created" {
			t.Fatalf("record %v", rec)
		}
		// hidden from sales_rep: never sent, in table rows too (§4)
		if _, has := rec["pay"]; has {
			t.Fatalf("hidden field sent: %v", rec)
		}
		row := get(rec, "lines", 0).(map[string]any)
		if _, has := row["bonus"]; has || row["shift"] != "pagi" {
			t.Fatalf("hidden child field sent: %v", row)
		}
	}
	// the stored record is untouched by the redaction
	if r := e.must(200, "GET", "/api/v1/r/crew?filter="+url.QueryEscape("crew_name == 'Budi'"), nil).JSON; get(r, "data", 0, "pay") == nil {
		t.Fatalf("owner's record lost pay: %v", r)
	}
	// the log is scrubbed: no secret, signature or URL token anywhere the owner or the jobs list can see
	var sigs []string
	for _, r := range reqs {
		sigs = append(sigs, strings.Fields(r.Header.Get("webhook-signature"))...)
	}
	full := e.must(200, "GET", "/api/v1/webhooks/"+id+"/deliveries/"+ds[0]["id"].(string), nil)
	if full.JSON["last_response"] == "" || full.JSON["body"] == nil {
		t.Fatalf("delivery detail %s", full.Body)
	}
	for where, body := range map[string][]byte{"delivery": full.Body, "jobs": e.must(200, "GET", "/api/v1/system/jobs?limit=200", nil).Body,
		"audit": e.must(200, "GET", "/api/v1/system/audit?limit=500", nil).Body} {
		noLeak(t, where, body, append([]string{secret, strings.TrimPrefix(secret, "whsec_"), "tok-rahasia-123"}, sigs...)...)
	}

	// rotation: for 24 hours both secrets sign, newest first
	rot := e.must(200, "POST", "/api/v1/webhooks/"+id+"/secret", nil).JSON
	next := rot["secret_value"].(string)
	if next == secret || rot["previous_valid_until"] == nil {
		t.Fatalf("rotate %v", rot)
	}
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Citra"})
	hookWait(t, "rotated delivery", func() bool { return len(rc.requests()) >= 6 })
	last := rc.requests()[len(rc.requests())-1]
	if n := len(strings.Fields(last.Header.Get("webhook-signature"))); n != 2 {
		t.Fatalf("signatures after rotation: %d", n)
	}
	for _, s := range []string{secret, next} {
		if err := webhooks.Verify(s, last.Header, last.Body, time.Now(), 5*time.Minute); err != nil {
			t.Fatalf("verify with %s…: %v", s[:10], err)
		}
	}

	// test delivery: webhook:test, one attempt
	td := e.must(202, "POST", "/api/v1/webhooks/"+id+"/test", nil).JSON
	tid := get(td, "delivery", "id").(string)
	hookWait(t, "test delivery", func() bool {
		d := e.must(200, "GET", "/api/v1/webhooks/"+id+"/deliveries/"+tid, nil).JSON
		return d["status"] == "delivered" && d["test"] == true && d["type"] == "webhook:test"
	})

	// the owner only: a sales rep, and Zafdoz's way in, are refused
	rep := repEnv(t, e)
	for _, p := range []string{"/api/v1/webhooks", "/api/v1/webhooks/" + id, "/api/v1/webhooks/" + id + "/deliveries"} {
		rep.must(403, "GET", p, nil)
	}
	rep.must(403, "POST", "/api/v1/webhooks", map[string]any{"url": rc.url("/x"), "events": []any{"crew.created"}, "role": "owner"})
}

func TestWebhooksRetriesAutoDisableAndRedeliver(t *testing.T) {
	e, rc := webhookEnv(t, false, false)
	id := e.must(201, "POST", "/api/v1/webhooks", map[string]any{"url": rc.url("/hook"), "events": []any{"crew.created"}, "role": "owner"}).JSON["id"].(string)

	// a 500 then a 200: delivered on the second attempt, with the same webhook-id
	rc.setPlan(500)
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Budi"})
	ds := waitDeliveries(t, e, id, 1, true)
	if ds[0]["status"] != "delivered" || ds[0]["attempts"] != float64(2) {
		t.Fatalf("delivery %v", ds[0])
	}
	reqs := rc.requests()
	if len(reqs) != 2 || reqs[0].Header.Get("webhook-id") != reqs[1].Header.Get("webhook-id") {
		t.Fatalf("retries keep the id: %d requests", len(reqs))
	}
	d := e.must(200, "GET", "/api/v1/webhooks/"+id+"/deliveries/"+ds[0]["id"].(string), nil).JSON
	if log := d["attempt_log"].([]any); len(log) != 2 || get(log[0], "code") != float64(500) || get(log[1], "status") != "delivered" {
		t.Fatalf("attempt log %v", d["attempt_log"])
	}

	// every attempt fails: two failed deliveries (3 attempts each) disable the subscription and tell the owner
	rc.setPlan(500, 500, 500, 503, 502, 500)
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Citra"})
	waitDeliveries(t, e, id, 2, true)
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Dewi"})
	ds = waitDeliveries(t, e, id, 3, true)
	failed := ""
	for _, x := range ds {
		if x["status"] == "failed" {
			failed = x["id"].(string)
			if x["attempts"] != float64(3) || !strings.Contains(x["last_error"].(string), "HTTP 5") {
				t.Fatalf("failed delivery %v", x)
			}
		}
	}
	w := e.must(200, "GET", "/api/v1/webhooks/"+id, nil).JSON
	if w["enabled"] != false || w["disabled_reason"] != "failures" || w["active"] != false || w["consecutive_failures"] != float64(2) {
		t.Fatalf("not disabled: %v", w)
	}
	// the owner's notice is written after the subscription is disabled: wait for it, as for the deliveries
	waitFor(t, func() bool {
		return strings.Contains(string(e.must(200, "GET", "/api/v1/notices", nil).Body), "kernel.webhook.disabled")
	})
	// disabled: a new event makes no delivery
	before := len(rc.requests())
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Eko"})
	time.Sleep(300 * time.Millisecond)
	if n := len(deliveries(e, id)); n != 3 || len(rc.requests()) != before {
		t.Fatalf("a disabled subscription delivered: %d deliveries", n)
	}
	e.must(409, "POST", "/api/v1/webhooks/"+id+"/deliveries/"+failed+"/redeliver", nil)
	// back on: the count restarts, and the failed delivery goes again with the same id
	w = e.must(200, "PATCH", "/api/v1/webhooks/"+id, map[string]any{"enabled": true}).JSON
	if w["consecutive_failures"] != float64(0) || w["disabled_reason"] != "" {
		t.Fatalf("enabled %v", w)
	}
	rc.setPlan()
	e.must(202, "POST", "/api/v1/webhooks/"+id+"/deliveries/"+failed+"/redeliver", nil)
	hookWait(t, "redelivery", func() bool {
		return e.must(200, "GET", "/api/v1/webhooks/"+id+"/deliveries/"+failed, nil).JSON["status"] == "delivered"
	})
	last := rc.requests()[len(rc.requests())-1]
	if last.Header.Get("webhook-id") != failed {
		t.Fatalf("redelivery id %s, want %s", last.Header.Get("webhook-id"), failed)
	}
}

// SSRF (§7): an address the egress policy refuses fails at once, without retries, and the receiver sees nothing;
// URLs that name an address, localhost, http or user info are refused when the subscription is made.
func TestWebhooksRefuseInternalAddresses(t *testing.T) {
	e, rc := webhookEnv(t, true, false)
	for _, u := range []string{"https://127.0.0.1:" + rc.port + "/x", "https://169.254.169.254/latest/meta-data", "http://example.com/x",
		"https://localhost/x", "https://user:pw@example.com/x", "https://[::1]/x", "https://example.com/${TOKEN}"} {
		r := e.must(422, "POST", "/api/v1/webhooks", map[string]any{"url": u, "events": []any{"crew.created"}, "role": "owner"})
		if get(r.JSON, "errors", 0, "code") != "webhook_url_invalid" {
			t.Fatalf("%s: %s", u, r.Body)
		}
	}
	for _, bad := range []map[string]any{
		{"url": rc.url("/x"), "events": []any{"crew.approved"}, "role": "owner"},
		{"url": rc.url("/x"), "events": []any{"crew.created"}, "role": "kasir_hantu"},
		{"url": rc.url("/x"), "events": []any{"crew.created"}, "role": "owner", "filter": "size(crew_name) > 1"},
	} {
		e.must(422, "POST", "/api/v1/webhooks", bad)
	}
	// example.com resolves to loopback (as a rebinding name would at dial time): refused on the connection
	id := e.must(201, "POST", "/api/v1/webhooks", map[string]any{"url": rc.url("/hook"), "events": []any{"crew.created"}, "role": "owner"}).JSON["id"].(string)
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Budi"})
	ds := waitDeliveries(t, e, id, 1, true)
	if ds[0]["status"] != "failed" || ds[0]["attempts"] != float64(1) || !strings.Contains(ds[0]["last_error"].(string), "egress_refused") {
		t.Fatalf("delivery %v", ds[0])
	}
	// the metadata address, through a name
	e.s.SetWebhookEgress(connectors.Egress{}.WithLookup(func(context.Context, string) ([]string, error) { return []string{"169.254.169.254"}, nil }))
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Citra"})
	ds = waitDeliveries(t, e, id, 2, true)
	for _, d := range ds {
		if d["status"] != "failed" || !strings.Contains(d["last_error"].(string), "egress_refused") {
			t.Fatalf("delivery %v", d)
		}
	}
	if n := len(rc.requests()); n != 0 {
		t.Fatalf("the receiver got %d requests", n)
	}
}

// A declaration in system.rk stays inactive until the org's owner creates its secret; only enabled and the secret
// change through the API.
func TestWebhooksDeclaredInSystem(t *testing.T) {
	e, rc := webhookEnv(t, false, true)
	w := e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON
	if w["source"] != "site" || w["active"] != false || get(w, "secret", "set") != false {
		t.Fatalf("declared %v", w)
	}
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Budi"})
	time.Sleep(300 * time.Millisecond)
	if len(rc.requests()) != 0 {
		t.Fatal("an inactive declaration delivered")
	}
	secret := e.must(200, "POST", "/api/v1/webhooks/site.gudang/secret", expectDecl(w)).JSON["secret_value"].(string)
	if w = e.must(200, "GET", "/api/v1/webhooks/site.gudang", nil).JSON; w["active"] != true {
		t.Fatalf("activated %v", w)
	}
	e.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": "Citra", "pay": 10})
	hookWait(t, "declared delivery", func() bool { return len(rc.requests()) == 1 })
	r := rc.requests()[0]
	if err := webhooks.Verify(secret, r.Header, r.Body, time.Now(), 5*time.Minute); err != nil || r.Path != "/gudang" {
		t.Fatalf("declared delivery: %v %s", err, r.Path)
	}
	if get(payloadOf(t, r), "data", "record", "pay") != float64(10) { // role owner: every field
		t.Fatalf("owner payload %s", r.Body)
	}
	e.must(409, "PATCH", "/api/v1/webhooks/site.gudang", map[string]any{"url": rc.url("/lain")})
	e.must(409, "DELETE", "/api/v1/webhooks/site.gudang", nil)
	if w = e.must(200, "PATCH", "/api/v1/webhooks/site.gudang", map[string]any{"enabled": false}).JSON; w["active"] != false {
		t.Fatalf("disabled %v", w)
	}
}

func TestWebhooksNeedMasterKey(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", "")
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, nil)
	e.login()
	r := e.must(409, "POST", "/api/v1/webhooks", map[string]any{"url": "https://example.com/x", "events": []any{"deal.created"}, "role": "owner"})
	if get(r.JSON, "error", "code") != "secrets_key_missing" {
		t.Fatalf("%s", r.Body)
	}
	if n := len(e.must(200, "GET", "/api/v1/webhooks", nil).JSON["data"].([]any)); n != 0 {
		t.Fatalf("%d webhooks stored", n)
	}
}

// expectDecl is the body that binds an activation or a confirmation to the declaration the owner was viewing.
func expectDecl(w map[string]any) map[string]any {
	return map[string]any{"expect_declaration": w["declaration_hash"]}
}
