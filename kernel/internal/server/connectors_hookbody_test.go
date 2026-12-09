package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Contract 0086: webhook bodies (form, multipart, text, none, a top-level array), signed messages, freshness, replay,
// a body value equal to a secret, and handshakes, through /hooks/ with the org's keys.

const hookBodyConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: hookbody_test
label: {id: Hook body test}
summary: {id: Penghubung uji untuk badan dan verifikasi webhook.}
version: 1.0.0
auth:
  type: basic
  fields:
    - {name: auth_token, label: {id: Auth token}, secret: true}
    - {name: signing_secret, label: {id: Signing secret}, secret: true}
    - {name: client_state, label: {id: Client state}, secret: true}
triggers:
  - name: sms_status
    via: webhook
    body: form
    verify:
      signature:
        header: X-Twilio-Signature
        alg: hmac-sha1
        encoding: base64
        key: auth_token
        message: '{request.url}{form.sorted}'
    emit:
      message_ref: MessageSid
      status: MessageStatus
  - name: inbound
    via: webhook
    body: form
    emit:
      sender: sender
      subject: subject
  - name: payment
    via: webhook
    verify:
      signature:
        header: Stripe-Signature
        parse: {keys: {t: timestamp, v1: signature}}
        message: '{timestamp}.{body.raw}'
        key: signing_secret
        max_age: 5m
    emit:
      event_ref: id
  - name: events
    via: webhook
    for_each: '[]'
    verify:
      signature: {header: X-Signature, key: signing_secret}
    emit:
      event_ref: item.sg_event_id
      event: item.event
  - name: push
    via: webhook
    body: none
    verify: {header: X-Goog-Channel-Token, equals: client_state}
    emit:
      message_ref: "headers['x-goog-channel-id'] + ':' + headers['x-goog-message-number']"
      state: "headers['x-goog-resource-state']"
  - name: note
    via: webhook
    body: text
    emit:
      text: body
  - name: graph
    via: webhook
    handshake:
      method: POST
      when: has(query.validationToken)
      respond: {body: '{query.validationToken}'}
    verify: {field: 'value[].clientState', equals: client_state}
    for_each: value[]
    emit:
      subscription: value.subscriptionId
      change: value.changeType
  - name: mail
    via: webhook
    for_each: event-data
    verify:
      signature:
        field: signature.signature
        message: '{body.signature.timestamp}{body.signature.token}'
        key: signing_secret
        timestamp: '{body.signature.timestamp}'
        max_age: 15m
        replay: '{body.signature.token}'
    emit:
      event: item.event
      recipient: item.recipient
  - name: mail_route
    via: webhook
    verify:
      signature:
        field: signature.signature
        message: '{body.signature.timestamp}{body.signature.token}'
        key: signing_secret
        timestamp: '{body.signature.timestamp}'
        max_age: 15m
        replay: '{body.signature.token}'
    emit:
      ref: signature.token
  - name: both
    via: webhook
    verify:
      signature: {header: X-Signature, key: signing_secret}
      header: X-Token
      equals: client_state
    emit:
      ref: id
  - name: folder
    via: webhook
    handshake:
      when: has(query.challenge)
      respond: {body: '{query.challenge}', headers: {X-Handshake: dropbox}}
    verify:
      signature: {header: X-Dropbox-Signature, key: signing_secret}
    for_each: list_folder.accounts[]
    emit:
      account: item
      at: received_at
  - name: slash
    via: webhook
    handshake:
      method: POST
      signed: true
      when: body.type == 'url_verification'
      respond: {content_type: application/json, body: '{"challenge":"{body.challenge}"}'}
    verify:
      signature:
        header: X-Slack-Signature
        prefix: v0=
        message: 'v0:{header.X-Slack-Request-Timestamp}:{body.raw}'
        key: signing_secret
        timestamp: '{header.X-Slack-Request-Timestamp}'
        max_age: 5m
    emit:
      kind: type
  - name: ping
    via: webhook
    handshake:
      method: POST
      when: empty
      respond: {status: 200}
    emit:
      order: data.orderId
`

const (
	hbToken  = "twilio-auth-token-0001"
	hbSecret = "whsec_signing-secret-0001"
	hbState  = "graph-client-state-0001"
)

func hmacHex(key, msg string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

func TestWebhookBodiesAndVerify(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "hookbody_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(hookBodyConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	now := fixedNow().Unix()

	type answer struct {
		status int
		body   string
		header http.Header
	}
	send := func(method, path, ctype, body string, hdr map[string]string) answer {
		t.Helper()
		req, _ := http.NewRequest(method, e.ts.URL+"/hooks/kopi-senja/hookbody_test/"+path, bytes.NewReader([]byte(body)))
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return answer{resp.StatusCode, string(b), resp.Header}
	}
	events := func(trigger string) string {
		return dump(t, e, "select data::text from rk_audit where kind = 'connector.event' and data->>'trigger' = '"+trigger+"' order by id")
	}

	// a handshake is answered before any key is set (the subscription is made before the owner pastes keys)
	a := send("POST", "graph?validationToken=Validation%3A+Testing+client+application", "", "", nil)
	if a.status != 200 || a.body != "Validation: Testing client application" || a.header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		a.header.Get("X-Content-Type-Options") != "nosniff" || a.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("graph validation: %+v", a)
	}
	for _, f := range []string{"auth_token", "signing_secret", "client_state"} {
		v := map[string]string{"auth_token": hbToken, "signing_secret": hbSecret, "client_state": hbState}[f]
		e.must(204, "PUT", "/api/v1/connectors/hookbody_test/auth/"+f, map[string]any{"value": v})
	}

	// form body signed over the public URL + sorted fields (Twilio)
	form := "MessageSid=SM1&MessageStatus=delivered&To=%2B6281200000000&AccountSid=AC1"
	twSig := func(form, url string) string {
		parts := map[string]string{}
		for _, kv := range strings.Split(form, "&") {
			k, v, _ := strings.Cut(kv, "=")
			parts[k] = strings.ReplaceAll(v, "%2B", "+")
		}
		s := url + "AccountSid" + parts["AccountSid"] + "MessageSid" + parts["MessageSid"] + "MessageStatus" + parts["MessageStatus"] + "To" + parts["To"]
		m := hmac.New(sha1.New, []byte(hbToken))
		m.Write([]byte(s))
		return base64.StdEncoding.EncodeToString(m.Sum(nil))
	}
	public := "http://localhost:8080/hooks/kopi-senja/hookbody_test/sms_status"
	if a := send("POST", "sms_status", "application/x-www-form-urlencoded", form, map[string]string{"X-Twilio-Signature": twSig(form, public)}); a.status != 200 {
		t.Fatalf("twilio form: %+v", a)
	}
	if a := send("POST", "sms_status", "application/x-www-form-urlencoded", form, map[string]string{"X-Twilio-Signature": twSig(form, e.ts.URL+"/hooks/kopi-senja/hookbody_test/sms_status")}); a.status != 401 {
		t.Fatalf("twilio signed over another host: %+v", a)
	}
	if ev := events("sms_status"); !strings.Contains(ev, `"message_ref": "SM1"`) || !strings.Contains(ev, `"status": "delivered"`) {
		t.Fatalf("twilio event: %s", ev)
	}

	// multipart: text fields only, a file part is dropped
	var mp bytes.Buffer
	w := multipart.NewWriter(&mp)
	w.WriteField("sender", "ani@example.id")
	w.WriteField("subject", "Pesanan")
	fw, _ := w.CreateFormFile("attachment-1", "a.txt")
	fw.Write([]byte("file bytes"))
	w.Close()
	if a := send("POST", "inbound", w.FormDataContentType(), mp.String(), nil); a.status != 200 {
		t.Fatalf("multipart: %+v", a)
	}
	if ev := events("inbound"); !strings.Contains(ev, "ani@example.id") || strings.Contains(ev, "file bytes") {
		t.Fatalf("multipart event: %s", ev)
	}

	// composite header with a timestamp window
	pay := `{"id":"evt_1","type":"payment_intent.succeeded"}`
	stripe := func(ts int64, body string) map[string]string {
		t := strconv.FormatInt(ts, 10)
		return map[string]string{"Stripe-Signature": "t=" + t + ",v1=" + hmacHex(hbSecret, t+"."+body)}
	}
	if a := send("POST", "payment", "application/json", pay, stripe(now-30, pay)); a.status != 200 {
		t.Fatalf("stripe: %+v", a)
	}
	if a := send("POST", "payment", "application/json", pay, stripe(now-400, pay)); a.status != 401 || a.body != "timestamp outside max_age" {
		t.Fatalf("stripe stale: %+v", a)
	}
	if a := send("POST", "payment", "application/json", pay, stripe(now+400, pay)); a.status != 401 {
		t.Fatalf("stripe future: %+v", a)
	}

	// a top-level array: one event per element, the same array again is two duplicates
	arr := `[{"sg_event_id":"e1","event":"delivered"},{"sg_event_id":"e2","event":"bounce"}]`
	for i := 0; i < 2; i++ {
		if a := send("POST", "events", "application/json", arr, map[string]string{"X-Signature": hmacHex(hbSecret, arr)}); a.status != 200 {
			t.Fatalf("array: %+v", a)
		}
	}
	if ev := events("events"); strings.Count(ev, `"event_ref"`) != 2 || !strings.Contains(ev, `"e2"`) {
		t.Fatalf("array events: %s", ev)
	}
	if a := send("POST", "events", "application/json", "", map[string]string{"X-Signature": hmacHex(hbSecret, "")}); a.status != 400 || a.body != "body is empty" {
		t.Fatalf("empty json: %+v", a)
	}

	// no body: headers only
	goog := map[string]string{"X-Goog-Channel-Token": hbState, "X-Goog-Channel-ID": "ch-1", "X-Goog-Message-Number": "7", "X-Goog-Resource-State": "exists"}
	if a := send("POST", "push", "", "", goog); a.status != 200 {
		t.Fatalf("push: %+v", a)
	}
	goog["X-Goog-Channel-Token"] = "wrong"
	if a := send("POST", "push", "", "", goog); a.status != 401 {
		t.Fatalf("push wrong token: %+v", a)
	}
	if ev := events("push"); !strings.Contains(ev, `"ch-1:7"`) || !strings.Contains(ev, `"exists"`) {
		t.Fatalf("push event: %s", ev)
	}

	// text
	if a := send("POST", "note", "text/plain", "halo dunia", nil); a.status != 200 {
		t.Fatalf("text: %+v", a)
	}
	if a := send("POST", "note", "text/plain", "\xff\xfe", nil); a.status != 400 {
		t.Fatalf("text not utf-8: %+v", a)
	}

	// clientState in every item
	note := func(states ...string) string {
		items := []string{}
		for i, s := range states {
			items = append(items, fmt.Sprintf(`{"subscriptionId":"sub-%d","changeType":"created","clientState":%q}`, i, s))
		}
		return `{"value":[` + strings.Join(items, ",") + `]}`
	}
	if a := send("POST", "graph", "application/json", note(hbState, hbState), nil); a.status != 200 {
		t.Fatalf("graph: %+v", a)
	}
	for name, body := range map[string]string{"one wrong": note(hbState, "nope"), "none": `{"value":[]}`, "missing": `{"value":[{"subscriptionId":"s"}]}`} {
		if a := send("POST", "graph", "application/json", body, nil); a.status != 401 {
			t.Fatalf("graph %s: %+v", name, a)
		}
	}
	if ev := events("graph"); strings.Count(ev, `"subscription"`) != 2 {
		t.Fatalf("graph events: %s", ev)
	}

	// a value used once: a retry with the same body goes on, another body with the same token is refused
	mail := func(token, event string) string {
		ts := strconv.FormatInt(now-60, 10)
		return fmt.Sprintf(`{"signature":{"timestamp":%q,"token":%q,"signature":%q},"event-data":{"event":%q,"recipient":"ani@example.id"}}`,
			ts, token, hmacHex(hbSecret, ts+token), event)
	}
	first := mail("tok-1", "delivered")
	for i := 0; i < 2; i++ {
		if a := send("POST", "mail", "application/json", first, nil); a.status != 200 {
			t.Fatalf("mail %d: %+v", i, a)
		}
	}
	if a := send("POST", "mail", "application/json", mail("tok-1", "complained"), nil); a.status != 401 || a.body != "replayed" {
		t.Fatalf("mail replay: %+v", a)
	}
	if ev := events("mail"); strings.Count(ev, `"delivered"`) != 1 || strings.Contains(ev, "complained") {
		t.Fatalf("mail events: %s", ev)
	}
	// review F5: a token one trigger has seen cannot be spent on a sibling trigger with the same key
	if a := send("POST", "mail_route", "application/json", mail("tok-1", "bounced"), nil); a.status != 401 || a.body != "replayed" {
		t.Fatalf("token reused on a sibling trigger: %+v", a)
	}
	if a := send("POST", "mail_route", "application/json", mail("tok-2", "bounced"), nil); a.status != 200 {
		t.Fatalf("mail_route fresh token: %+v", a)
	}
	// review F7: a signature and a header token on one trigger are both enforced
	both := `{"id":"b1"}`
	if a := send("POST", "both", "application/json", both, map[string]string{"X-Signature": hmacHex(hbSecret, both)}); a.status != 401 || a.body != "token missing" {
		t.Fatalf("signature without the token: %+v", a)
	}
	if a := send("POST", "both", "application/json", both, map[string]string{"X-Signature": hmacHex(hbSecret, both), "X-Token": hbState}); a.status != 200 {
		t.Fatalf("signature and token: %+v", a)
	}
	if a := send("POST", "both", "application/json", both, map[string]string{"X-Signature": hmacHex(hbSecret, "x"), "X-Token": hbState}); a.status != 401 {
		t.Fatalf("token without the signature: %+v", a)
	}

	// GET handshake: echoed with extra headers; without the marker 401; a control character 400
	if a := send("GET", "folder?challenge=abc123", "", "", nil); a.status != 200 || a.body != "abc123" || a.header.Get("X-Handshake") != "dropbox" ||
		a.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("dropbox challenge: %+v", a)
	}
	if a := send("GET", "folder", "", "", nil); a.status != 401 {
		t.Fatalf("dropbox no challenge: %+v", a)
	}
	if a := send("GET", "folder?challenge=a%0Ab", "", "", nil); a.status != 400 {
		t.Fatalf("dropbox control char: %+v", a)
	}
	if a := send("GET", "payment", "", "", nil); a.status != 405 {
		t.Fatalf("GET without handshake: %+v", a)
	}
	// a notification without an id of its own: received_at makes each delivery an event
	fold := `{"list_folder":{"accounts":["dbid:1"]}}`
	for i := 0; i < 2; i++ {
		if a := send("POST", "folder", "application/json", fold, map[string]string{"X-Dropbox-Signature": hmacHex(hbSecret, fold)}); a.status != 200 {
			t.Fatalf("dropbox notification: %+v", a)
		}
	}

	// signed handshake: verified first, answered as JSON with the value escaped
	slack := func(ts int64, body string) map[string]string {
		s := strconv.FormatInt(ts, 10)
		return map[string]string{"X-Slack-Request-Timestamp": s, "X-Slack-Signature": "v0=" + hmacHex(hbSecret, "v0:"+s+":"+body)}
	}
	uv := `{"type":"url_verification","challenge":"3eZbrw1aB\"x"}`
	if a := send("POST", "slash", "application/json", uv, slack(now, uv)); a.status != 200 || a.body != `{"challenge":"3eZbrw1aB\"x"}` || a.header.Get("Content-Type") != "application/json" {
		t.Fatalf("slack url_verification: %+v", a)
	}
	if a := send("POST", "slash", "application/json", uv, nil); a.status != 401 {
		t.Fatalf("unsigned url_verification: %+v", a)
	}
	cb := `{"type":"event_callback"}`
	if a := send("POST", "slash", "application/json", cb, slack(now, cb)); a.status != 200 || a.body != "ok" {
		t.Fatalf("slack event: %+v", a)
	}

	// an empty connection test answers 200, a body is a delivery
	if a := send("POST", "ping", "", "", nil); a.status != 200 || a.body != "" {
		t.Fatalf("ping: %+v", a)
	}
	if a := send("POST", "ping", "application/json", `{"data":{"orderId":"O-1"}}`, nil); a.status != 200 || a.body != "ok" {
		t.Fatalf("ping delivery: %+v", a)
	}

	errs := dump(t, e, "select summary from rk_audit where kind = 'connector.error'")
	for _, want := range []string{"timestamp outside max_age", "replayed", "token does not match", "signature does not match"} {
		if !strings.Contains(errs, want) {
			t.Fatalf("refusal %q not audited: %s", want, errs)
		}
	}
	noLeak(t, "audit", []byte(dump(t, e, "select coalesce(data::text, '') || coalesce(summary, '') from rk_audit")), hbToken, hbSecret, hbState)
}
