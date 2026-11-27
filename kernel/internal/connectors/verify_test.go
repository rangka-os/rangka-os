package connectors

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Contract 0086: signed messages, composite headers, key encodings and freshness, checked against the vendors'
// published examples. Each vector was reproduced outside Go (Python hmac) before it was pinned here.

type vec struct {
	name    string
	method  string
	target  string            // path and query as received
	public  string            // the site's public address
	headers map[string]string // request headers
	body    string
	kind    string
	spec    map[string]any
	keys    []string
	now     time.Time
}

func (v vec) check(t *testing.T) (HookResult, bool, *hookReq) {
	t.Helper()
	r := httptest.NewRequest(orDefault(v.method, "POST"), v.target, strings.NewReader(v.body))
	for k, x := range v.headers {
		r.Header.Set(k, x)
	}
	h := newHookReq(r, []byte(v.body), v.kind, v.public, v.now)
	res, ok := checkSignature(v.spec, h, v.keys, nil, v.now)
	return res, ok, h
}

func (v vec) pass(t *testing.T) *hookReq {
	t.Helper()
	res, ok, h := v.check(t)
	if !ok {
		t.Fatalf("%s: refused: %d %s", v.name, res.Status, res.Body)
	}
	return h
}

func (v vec) fail(t *testing.T, want string) {
	t.Helper()
	res, ok, _ := v.check(t)
	if ok || res.Body != want {
		t.Fatalf("%s: got ok=%v %d %q, want %q", v.name, ok, res.Status, res.Body, want)
	}
}

// slackBody is the form body of Slack's documented example (docs.slack.dev, "Verifying requests from Slack").
const slackBody = "token=xyzz0WbapA4vBCDEFasx0q6G&team_id=T1DC2JH3J&team_domain=testteamnow&channel_id=G8PSS9T3V&channel_name=foobar&user_id=U2CERLKJA&user_name=roadrunner&command=%2Fwebhook-collect&text=&response_url=https%3A%2F%2Fhooks.slack.com%2Fcommands%2FT1DC2JH3J%2F397700885554%2F96rGlfmibIGlgcZRskXaIFfN&trigger_id=398738663015.47445629121.803a0bc887a14d10d2c447fce8b6703c"

func slackVec() vec {
	return vec{name: "slack", target: "/hooks/slack/command", kind: "form", body: slackBody,
		headers: map[string]string{"X-Slack-Request-Timestamp": "1531420618", "X-Slack-Signature": "v0=a2114d57b48eac39b9ad189dd8316235a7b4a8d21a10bd27519666489c69b503",
			"Content-Type": "application/x-www-form-urlencoded"},
		spec: map[string]any{"header": "X-Slack-Signature", "prefix": "v0=", "message": "v0:{header.X-Slack-Request-Timestamp}:{body.raw}",
			"timestamp": "{header.X-Slack-Request-Timestamp}", "max_age": "5m", "key": "signing_secret"},
		keys: []string{"8f742231b10e8888abcd99yyyzzz85a5"}, now: time.Unix(1531420618+60, 0)}
}

func TestVerifySlackPublishedExample(t *testing.T) {
	v := slackVec()
	v.pass(t)
	stale := slackVec()
	stale.now = time.Unix(1531420618+301, 0)
	stale.fail(t, "timestamp outside max_age")
	future := slackVec()
	future.now = time.Unix(1531420618-301, 0)
	future.fail(t, "timestamp outside max_age")
	tampered := slackVec()
	tampered.body = strings.Replace(slackBody, "foobar", "foobaz", 1)
	tampered.fail(t, "signature does not match")
	noTS := slackVec()
	delete(noTS.headers, "X-Slack-Request-Timestamp")
	noTS.fail(t, "signature parts incomplete")
	rotated := slackVec() // an older key version first: any accepted version passes (0017 §8)
	rotated.keys = []string{"another-secret", "8f742231b10e8888abcd99yyyzzz85a5"}
	rotated.pass(t)
}

func TestVerifyTwilioPublishedExample(t *testing.T) {
	// twilio.com/docs/usage/security: auth token 12345, https://example.com/myapp.php?foo=1&bar=2, five POST params
	form := "CallSid=CA1234567890ABCDE&Caller=%2B14158675310&Digits=1234&From=%2B14158675310&To=%2B18005551212"
	v := vec{name: "twilio", target: "/myapp.php?foo=1&bar=2", public: "https://example.com/", kind: "form", body: form,
		headers: map[string]string{"X-Twilio-Signature": "L/OH5YylLD5NRKLltdqwSvS0BnU=", "Content-Type": "application/x-www-form-urlencoded"},
		spec:    map[string]any{"header": "X-Twilio-Signature", "alg": "hmac-sha1", "encoding": "base64", "message": "{request.url}{form.sorted}", "key": "auth_token"},
		keys:    []string{"12345"}}
	h := v.pass(t)
	if h.url() != "https://example.com/myapp.php?foo=1&bar=2" {
		t.Fatalf("url: %s", h.url())
	}
	// the parameters in another order sign the same (sorted by name)
	v.body = "To=%2B18005551212&Digits=1234&CallSid=CA1234567890ABCDE&From=%2B14158675310&Caller=%2B14158675310"
	v.pass(t)
	// another public address is another URL
	v.public = "https://example.org"
	v.fail(t, "signature does not match")
}

func svixVec(secret, id, ts, payload, sig string) vec {
	return vec{name: "svix " + id, target: "/hooks/resend/email_event", body: payload,
		headers: map[string]string{"svix-id": id, "svix-timestamp": ts, "svix-signature": "v1,bm90LXRoaXMtb25l " + sig},
		spec: map[string]any{"header": "svix-signature", "parse": map[string]any{"separator": " ", "pair": ",", "keys": map[string]any{"v1": "signature"}},
			"message": "{header.svix-id}.{header.svix-timestamp}.{body.raw}", "key": "signing_secret", "key_prefix": "whsec_", "key_encoding": "base64",
			"encoding": "base64", "timestamp": "{header.svix-timestamp}", "max_age": "5m"},
		keys: []string{secret}}
}

func TestVerifySvixPublishedExamples(t *testing.T) {
	// docs.svix.com "Verifying payloads manually", and svix-webhooks go/webhook_test.go TestWebhookSign; several
	// signatures in one header, the first one wrong
	a := svixVec("whsec_plJ3nmyCDGBKInavdOK15jsl", "msg_loFOjxBNrRLzqYUf", "1731705121", `{"event_type":"ping","data":{"success":true}}`, "v1,rAvfW3dJ/X/qxhsaXPOyyCGmRKsaKWcsNccKXlIktD0=")
	a.now = time.Unix(1731705121, 0)
	if h := a.pass(t); h.signature != "rAvfW3dJ/X/qxhsaXPOyyCGmRKsaKWcsNccKXlIktD0=" {
		t.Fatalf("matched signature: %s", h.signature)
	}
	b := svixVec("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", `{"test": 2432232314}`, "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=")
	b.now = time.Unix(1614265330+10, 0)
	b.pass(t)
	b.headers["svix-id"] = "msg_other"
	b.fail(t, "signature does not match")
	c := svixVec("whsec_!!notbase64", "msg_x", "1614265330", `{}`, "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=")
	c.now = time.Unix(1614265330, 0)
	c.fail(t, "key is not base64")
}

func TestVerifyHubSpotV3PublishedExample(t *testing.T) {
	// developers.hubspot.com "Validating requests", v3 Java sample: method + URI + body + timestamp (ms), base64
	body := `[{"eventId":531833541,"subscriptionId":3923621,"portalId":48807704,"appId":16111050,"occurredAt":1752613920733,"subscriptionType":"contact.creation","attemptNumber":0,"objectId":138017612137,"changeFlag":"CREATED","changeSource":"CRM_UI","sourceId":"userId:76023669"}]`
	v := vec{name: "hubspot", target: "/335453f5-94b3-49d9-b684-a55354d4b8df", public: "https://webhook.site", body: body,
		headers: map[string]string{"X-HubSpot-Signature-v3": "gbj1XPRvUt0noT7i7fXfTzOD4sLzQmf0VT28ZYq0EYg=", "X-HubSpot-Request-Timestamp": "1752613922216"},
		spec: map[string]any{"header": "X-HubSpot-Signature-v3", "encoding": "base64", "message": "{request.method}{request.url}{body.raw}{header.X-HubSpot-Request-Timestamp}",
			"key": "client_secret", "timestamp": "{header.X-HubSpot-Request-Timestamp}", "timestamp_format": "unix_ms", "max_age": "5m"},
		keys: []string{"cfc68c0b-4b4e-4ef8-b764-95350e4ea479"}, now: time.UnixMilli(1752613922216 + 1000)}
	v.pass(t)
	v.now = time.UnixMilli(1752613922216 + 6*60*1000)
	v.fail(t, "timestamp outside max_age")
}

func TestVerifyAdyenLibraryExample(t *testing.T) {
	// Adyen/adyen-java-api-library HMACValidatorTest.testValidateHMAC: a hex key, the signing string of eight fields
	// joined with ':' (an absent originalReference is empty), the signature inside the body
	item := `{"additionalData":{"hmacSignature":"NuEkADFmlCC6VgX+wcoPAegIWxVPNBPCuKlM4Hzo5qc="},"amount":{"currency":"EUR","value":0},` +
		`"eventCode":"REPORT_AVAILABLE","eventDate":"2019-11-20T14:35:36+01:00","merchantAccountCode":"Magento2Rik","merchantReference":"testMerchantRef1",` +
		`"pspReference":"test_REPORT_AVAILABLE","reason":"will contain the url to the report","success":"true"}`
	p := "{body.notificationItems.0.NotificationRequestItem."
	v := vec{name: "adyen", target: "/hooks/adyen/payment_notified", body: `{"live":"false","notificationItems":[{"NotificationRequestItem":` + item + `}]}`,
		spec: map[string]any{"field": "notificationItems.0.NotificationRequestItem.additionalData.hmacSignature", "encoding": "base64", "key_encoding": "hex", "key": "hmac_key",
			"message": p + "pspReference}:" + p + "originalReference}:" + p + "merchantAccountCode}:" + p + "merchantReference}:" + p + "amount.value}:" + p + "amount.currency}:" + p + "eventCode}:" + p + "success}"},
		keys: []string{"9064450A8892A093D9E97EFCC9639DE31B74F3A7803135555A3C96F5A57915D6"}}
	v.pass(t)
	v.body = strings.Replace(v.body, `"value":0`, `"value":100`, 1)
	v.fail(t, "signature does not match")
	v.keys = []string{"not hex"}
	v.fail(t, "key is not hex")
}

// Stripe publishes no fixed vector (its SDK tests sign at run time); this one is computed the documented way:
// HMAC-SHA256(secret, t + "." + body), hex, in v1 entries of Stripe-Signature.
func stripeHeader(secret, ts, body string, extra ...string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + body))
	return strings.Join(append([]string{"t=" + ts}, append(extra, "v1="+hex.EncodeToString(m.Sum(nil)), "v0=6ffbb59b2300aae63f272406069a9788598b792a944a07aba816edb039989a39")...), ",")
}

func TestVerifyCompositeHeader(t *testing.T) {
	body := `{"id":"evt_1","object":"event"}`
	spec := map[string]any{"header": "Stripe-Signature", "parse": map[string]any{"keys": map[string]any{"t": "timestamp", "v1": "signature"}},
		"message": "{timestamp}.{body.raw}", "key": "webhook_secret", "max_age": "5m"}
	v := vec{name: "stripe", target: "/hooks/stripe/payment_event", body: body, spec: spec, keys: []string{"whsec_test_secret"}, now: time.Unix(1700000100, 0),
		headers: map[string]string{"Stripe-Signature": stripeHeader("whsec_test_secret", "1700000000", body, "v1=00ff")}}
	if h := v.pass(t); h.timestamp != "1700000000" {
		t.Fatalf("timestamp: %q", h.timestamp)
	}
	v.headers["Stripe-Signature"] = stripeHeader("whsec_test_secret", "1700000000", body)
	v.now = time.Unix(1700000000+301, 0)
	v.fail(t, "timestamp outside max_age")
	v.now = time.Unix(1700000000, 0)
	v.headers["Stripe-Signature"] = "t=1700000000"
	v.fail(t, "signature missing")
	v.headers["Stripe-Signature"] = strings.Replace(stripeHeader("whsec_test_secret", "1700000000", body), "t=1700000000", "t=1700000001", 1)
	v.fail(t, "signature does not match")
	v.headers["Stripe-Signature"] = "t=1700000000,v1=zz"
	v.fail(t, "signature is not hex")
}

func TestVerifyBodyFieldHMACAndTimestampFormats(t *testing.T) {
	// Mailgun: HMAC-SHA256(key, timestamp + token), hex, inside the JSON body
	key := "key-mailgun"
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte("1700000000" + "tok-1"))
	body := fmt.Sprintf(`{"signature":{"timestamp":"1700000000","token":"tok-1","signature":"%x"},"event-data":{"event":"delivered"}}`, m.Sum(nil))
	v := vec{name: "mailgun", target: "/hooks/mailgun/email_event", body: body, now: time.Unix(1700000000+600, 0), keys: []string{key},
		spec: map[string]any{"field": "signature.signature", "message": "{body.signature.timestamp}{body.signature.token}", "key": "signing_key",
			"timestamp": "{body.signature.timestamp}", "max_age": "15m", "replay": "{body.signature.token}"}}
	v.pass(t)
	v.now = time.Unix(1700000000+16*60, 0)
	v.fail(t, "timestamp outside max_age")
	v.body = `{"signature":{"timestamp":"1700000000","token":"tok-1"}}`
	v.fail(t, "signature missing")

	// Box and Zendesk: RFC 3339 timestamps, the header after or before the raw body
	for _, ts := range []string{"2026-11-28T10:00:00+07:00", "2026-11-28T03:00:00Z"} {
		raw := `{"type":"webhook_event","id":"e1"}`
		mm := hmac.New(sha256.New, []byte("primary"))
		mm.Write([]byte(raw + ts))
		box := vec{name: "box", target: "/hooks/box/event", body: raw, now: time.Date(2026, 11, 28, 3, 5, 0, 0, time.UTC), keys: []string{"primary"},
			headers: map[string]string{"BOX-DELIVERY-TIMESTAMP": ts, "BOX-SIGNATURE-PRIMARY": base64.StdEncoding.EncodeToString(mm.Sum(nil))},
			spec: map[string]any{"header": "BOX-SIGNATURE-PRIMARY", "encoding": "base64", "message": "{body.raw}{header.BOX-DELIVERY-TIMESTAMP}", "key": "primary_key",
				"timestamp": "{header.BOX-DELIVERY-TIMESTAMP}", "timestamp_format": "rfc3339", "max_age": "10m"}}
		box.pass(t)
		box.now = box.now.Add(6 * time.Minute)
		box.fail(t, "timestamp outside max_age")
	}
}

func TestVerifyECDSA(t *testing.T) {
	// SendGrid: ECDSA P-256 over timestamp + body, base64 DER signature, the public key as base64 DER
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	body := `[{"email":"a@b.id","event":"delivered","sg_event_id":"e1"}]`
	sum := sha256.Sum256([]byte("1700000000" + body))
	sig, _ := ecdsa.SignASN1(rand.Reader, priv, sum[:])
	v := vec{name: "sendgrid", target: "/hooks/sendgrid/email_event", body: body, now: time.Unix(1700000000, 0), keys: []string{base64.StdEncoding.EncodeToString(der)},
		headers: map[string]string{"X-Twilio-Email-Event-Webhook-Signature": base64.StdEncoding.EncodeToString(sig), "X-Twilio-Email-Event-Webhook-Timestamp": "1700000000"},
		spec: map[string]any{"header": "X-Twilio-Email-Event-Webhook-Signature", "alg": "ecdsa-sha256", "key": "public_key",
			"message": "{header.X-Twilio-Email-Event-Webhook-Timestamp}{body.raw}", "timestamp": "{header.X-Twilio-Email-Event-Webhook-Timestamp}", "max_age": "15m"}}
	v.pass(t)
	v.body = strings.Replace(body, "delivered", "bounce", 1)
	v.fail(t, "signature does not match")
	v.keys = []string{"not a key"}
	v.fail(t, "public key does not parse")
}

func TestFormBodyAndForEach(t *testing.T) {
	r := httptest.NewRequest("POST", "/x", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h := newHookReq(r, []byte("MediaUrl=b&MediaUrl=a&Body=hi+there&data%5Bmerges%5D%5BFNAME%5D=Ani"), "form", "", time.Now())
	body, err := h.data()
	if err != nil {
		t.Fatal(err)
	}
	m := body.(map[string]any)
	if m["Body"] != "hi there" || fmt.Sprint(m["MediaUrl"]) != "[b a]" || m["data[merges][FNAME]"] != "Ani" {
		t.Fatalf("form: %v", m)
	}
	if s, _ := h.formSorted(); s != "Bodyhi thereMediaUrlaMediaUrlbdata[merges][FNAME]Ani" {
		t.Fatalf("sorted: %s", s)
	}
	// a top-level array: [] is the body itself
	items := forEach([]any{map[string]any{"id": 1, "events": []any{"a", "b"}}, map[string]any{"id": 2, "events": []any{"c"}}}, "[].events[]")
	if len(items) != 3 || items[2].value != "c" {
		t.Fatalf("for_each: %v", items)
	}
	if len(forEach([]any{1, 2}, "[]")) != 2 {
		t.Fatal("for_each []")
	}
}

func TestVerifyRSA(t *testing.T) {
	// SNAP BI notifications (DANA, ShopeePay): SHA256withRSA over method:url:hex(sha256(body)):timestamp, base64
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	body := `{"originalPartnerReferenceNo":"INV-1","latestTransactionStatus":"00"}`
	ts := "2026-11-28T10:00:00+07:00"
	bs := sha256.Sum256([]byte(body))
	sum := sha256.Sum256([]byte("POST:https://kopi.example/hooks/kopi/dana/paid:" + hex.EncodeToString(bs[:]) + ":" + ts))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	v := vec{name: "dana", target: "/hooks/kopi/dana/paid", public: "https://kopi.example", body: body, now: time.Date(2026, 11, 28, 3, 1, 0, 0, time.UTC),
		keys:    []string{pemKey},
		headers: map[string]string{"X-SIGNATURE": base64.StdEncoding.EncodeToString(sig), "X-TIMESTAMP": ts},
		spec: map[string]any{"header": "X-SIGNATURE", "alg": "rsa-sha256", "key": "dana_public_key", "message": "{request.method}:{request.url}:{request.body_sha256_hex}:{header.X-TIMESTAMP}",
			"timestamp": "{header.X-TIMESTAMP}", "timestamp_format": "rfc3339", "max_age": "15m"}}
	v.pass(t)
	v.body = strings.Replace(body, "INV-1", "INV-2", 1)
	v.fail(t, "signature does not match")
}
