package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// fakePushService is a Web Push service and FCM in one TLS server on loopback: Web Push requests to /push/<id> are
// decrypted with the browser key of that subscription; /token and /v1/projects/kopi-senja-app/messages:send are
// Google's token endpoint and FCM. reply decides each answer (nil = success).
type fakePushService struct {
	srv   *httptest.Server
	mu    sync.Mutex
	subs  map[string]*fakeBrowser
	got   map[string][]map[string]any // per subscription id (Web Push) or token (FCM): the payloads
	reply func(kind, id string) (int, string)
	n     atomic.Int32
}

type fakeBrowser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newFakePushService(t *testing.T) *fakePushService {
	f := &fakePushService{subs: map[string]*fakeBrowser{}, got: map[string][]map[string]any{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.n.Add(1)
		switch {
		case r.URL.Path == "/token":
			json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.test", "expires_in": 3600})
		case strings.HasPrefix(r.URL.Path, "/push/"):
			id := strings.TrimPrefix(r.URL.Path, "/push/")
			if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
				t.Errorf("no VAPID authorization: %v", r.Header)
			}
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			b := f.subs[id]
			f.mu.Unlock()
			if b != nil {
				var p map[string]any
				json.Unmarshal(openWebPush(t, body, b), &p)
				f.mu.Lock()
				f.got[id] = append(f.got[id], p)
				f.mu.Unlock()
			}
			f.answer(w, "webpush", id, http.StatusCreated)
		case r.URL.Path == "/v1/projects/kopi-senja-app/messages:send":
			var body struct {
				Message struct {
					Token        string         `json:"token"`
					Notification map[string]any `json:"notification"`
					Data         map[string]any `json:"data"`
				} `json:"message"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			p := map[string]any{"title": body.Message.Notification["title"], "body": body.Message.Notification["body"], "url": body.Message.Data["url"]}
			f.mu.Lock()
			f.got[body.Message.Token] = append(f.got[body.Message.Token], p)
			f.mu.Unlock()
			f.answer(w, "fcm", body.Message.Token, http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePushService) answer(w http.ResponseWriter, kind, id string, ok int) {
	if f.reply != nil {
		if code, body := f.reply(kind, id); code != 0 {
			w.WriteHeader(code)
			w.Write([]byte(body))
			return
		}
	}
	w.WriteHeader(ok)
	w.Write([]byte(`{}`))
}

func (f *fakePushService) payloads(id string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.got[id]...)
}

// browser makes a subscription the way a browser does: an endpoint on the service and a fresh key pair.
func (f *fakePushService) browser(t *testing.T, id string) map[string]any {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	a := make([]byte, 16)
	rand.Read(a)
	f.mu.Lock()
	f.subs[id] = &fakeBrowser{key: k, auth: a}
	f.mu.Unlock()
	enc := base64.RawURLEncoding
	return map[string]any{"kind": "webpush", "endpoint": f.srv.URL + "/push/" + id, "label": "Chrome di Android",
		"keys": map[string]any{"p256dh": enc.EncodeToString(k.PublicKey().Bytes()), "auth": enc.EncodeToString(a)}}
}

// openWebPush decrypts an aes128gcm Web Push body (RFC 8291) with the browser's key.
func openWebPush(t *testing.T, msg []byte, b *fakeBrowser) []byte {
	t.Helper()
	salt, asPub := msg[:16], msg[21:86]
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := b.key.ECDH(as)
	ikm, _ := hkdf.Key(sha256.New, shared, b.auth, "WebPush: info\x00"+string(b.key.PublicKey().Bytes())+string(asPub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, msg[86:], nil)
	if err != nil {
		t.Fatal(err)
	}
	return pt[:len(pt)-1]
}

// pushEnv is kopi-senja with push configured against the fake (VAPID and FCM), the fake's loopback address on the
// egress allow-list and the endpoint host list, and a flow with a push step to the owner. strict is the policy the
// kernel applies to endpoints.
func pushEnv(t *testing.T, f *fakePushService, allowLoopback bool, more ...*fakePushService) *env {
	pub, priv, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(push.EnvVAPIDPublic, pub)
	t.Setenv(push.EnvVAPIDPrivate, priv)
	t.Setenv(push.EnvVAPIDSubject, "mailto:ops@kopisenja.id")
	hosts := []string{strings.TrimPrefix(f.srv.URL, "https://")} // 127.0.0.1:<port>: a port other than 443 is listed
	for _, m := range more {                                     // more push services (another port each; the same test certificate)
		hosts = append(hosts, strings.TrimPrefix(m.srv.URL, "https://"))
	}
	t.Setenv(push.EnvEndpointHosts, strings.Join(hosts, ","))
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	cred, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "kopi-senja-app", "client_email": "rangka@kopi-senja-app.iam.gserviceaccount.com",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": f.srv.URL + "/token"})
	credFile := filepath.Join(t.TempDir(), "sa.json")
	os.WriteFile(credFile, cred, 0o600)
	t.Setenv(push.EnvFCMCredentials, credFile)
	if allowLoopback {
		t.Setenv("RANGKA_CONNECTOR_EGRESS_ALLOW", "127.0.0.1/32")
	}
	e := newEnv(t, false, func(apps, site string) {
		sitePush(t, site, "{enabled: true}")
		os.WriteFile(filepath.Join(apps, "crm", "flows", "push_check.rk"), []byte(`# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.4/flow.json
name: push_check
label: {id: Stok minus}
schedule: 0 7 * * *
steps:
  - {notify: owner, channel: push, template: "Stok {event.item} minus."}
`), 0o644)
	})
	// the kernel's strict policy, over a transport that trusts the fake's certificate
	eg, err := connectors.EgressFromEnv(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	e.s.Push.PushHTTP = eg.Strict().Guard(&http.Client{Transport: f.srv.Client().Transport, CheckRedirect: push.NoRedirect})
	e.s.Push.FCMHTTP, e.s.Push.FCMBase = f.srv.Client(), f.srv.URL
	e.s.Push.Sleep = func(context.Context, time.Duration) error { return nil }
	return e
}

// sitePush sets kopi-senja's system.rk notify.push (shipped as {enabled: false, driver: log}).
func sitePush(t *testing.T, site, v string) {
	t.Helper()
	p := filepath.Join(site, "system.rk")
	b, err := os.ReadFile(p)
	old := "  push: {enabled: false, driver: log}"
	if err != nil || !strings.Contains(string(b), old) {
		t.Fatalf("system.rk has no %q", old)
	}
	os.WriteFile(p, []byte(strings.Replace(string(b), old, "  push: "+v, 1)), 0o644)
}

func waitJobDone(t *testing.T, e *env, id float64) map[string]any {
	t.Helper()
	return waitMailJob(t, e, id, "completed", "discarded")
}

// Contract 0098 §3: a notify step with channel push reaches the recipient's devices (Web Push and FCM), with the
// payload sw.js reads; a dead subscription is deleted; the status reports the transport.
func TestNotifyPushReachesDevices(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	e.login()

	me := e.must(200, "GET", "/api/v1/me/push", nil).JSON
	if me["enabled"] != true || get(me, "webpush", "available") != true || get(me, "webpush", "public_key") != os.Getenv(push.EnvVAPIDPublic) ||
		get(me, "fcm", "available") != true || me["max_devices"] != 10.0 || len(me["devices"].([]any)) != 0 {
		t.Fatalf("me/push: %v", me)
	}
	wp := e.must(201, "POST", "/api/v1/me/push/devices", f.browser(t, "a")).JSON
	if wp["kind"] != "webpush" || wp["host"] != "127.0.0.1" || wp["label"] != "Chrome di Android" || wp["endpoint"] != nil || wp["keys"] != nil {
		t.Fatalf("device: %v", wp)
	}
	e.must(200, "POST", "/api/v1/me/push/devices", f.browser(t, "a")) // the same browser again: known, keys updated
	fc := e.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "fcm-token-1", "platform": "android"}).JSON
	if fc["platform"] != "android" || fc["host"] != "" {
		t.Fatalf("fcm device: %v", fc)
	}
	if n := len(e.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any)); n != 2 {
		t.Fatalf("devices: %d", n)
	}

	r := e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "Gula aren"}}).JSON
	n := get(r, "notifications", 0)
	if get(n, "driver") != "push" || get(n, "channel") != "push" || len(get(n, "jobs").([]any)) != 1 {
		t.Fatalf("step: %v", n)
	}
	job := waitJobDone(t, e, get(n, "jobs", 0).(float64))
	if job["state"] != "completed" || job["kind"] != "notice_push" || get(job, "result", "sent") != 2.0 || get(job, "result", "devices") != 2.0 {
		t.Fatalf("job: %v", job)
	}
	// Web Push carries the text (encrypted end to end); FCM only the title and the link by default (readable by Google)
	for id, body := range map[string]string{"a": "Stok Gula aren minus.", "fcm-token-1": ""} {
		got := f.payloads(id)
		if len(got) != 1 || got[0]["title"] != "Stok minus" || got[0]["body"] != body || got[0]["url"] != "/app/" {
			t.Fatalf("%s got %v", id, got)
		}
	}
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	if l, _ := store.ListAudit(ctx, e.s.DB, store.AuditFilter{Orgs: []string{"kopi-senja"}, Kind: "notify.push.sent"}); len(l) != 1 {
		t.Fatalf("notify.push.sent: %v", l)
	} else if b, _ := json.Marshal(l[0]); strings.Contains(string(b), f.srv.URL) || strings.Contains(string(b), "fcm-token-1") || strings.Contains(string(b), "Gula") {
		t.Fatalf("the audit entry carries an endpoint, token or text: %s", b)
	}
	st := get(e.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push")
	if get(st, "driver") != "push" || get(st, "ok") != true || get(st, "webpush") != true || get(st, "fcm") != true || get(st, "devices") != 2.0 || get(st, "sent_24h") != 1.0 {
		t.Fatalf("status: %v", st)
	}
	if b, _ := json.Marshal(st); strings.Contains(string(b), os.Getenv(push.EnvVAPIDPrivate)) {
		t.Fatal("status prints the private key")
	}

	// dead subscriptions: Web Push 410 and FCM UNREGISTERED delete them; a 5xx is retried and keeps the device
	f.reply = func(kind, id string) (int, string) {
		if kind == "webpush" {
			return http.StatusGone, ""
		}
		return http.StatusNotFound, `{"error":{"code":404,"status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
	}
	r = e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "Kopi"}}).JSON
	job = waitJobDone(t, e, get(r, "notifications", 0, "jobs", 0).(float64))
	if job["state"] != "completed" || get(job, "result", "removed") != 2.0 {
		t.Fatalf("gone job: %v", job)
	}
	if n := len(e.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any)); n != 0 {
		t.Fatalf("dead devices stay: %d", n)
	}

	// every device failing with 503: the job fails and the queue retries it; nothing was delivered twice
	e.must(201, "POST", "/api/v1/me/push/devices", f.browser(t, "b"))
	var calls atomic.Int32
	f.reply = func(kind, id string) (int, string) {
		if calls.Add(1) <= 3 { // MaxTries of the first attempt
			return http.StatusServiceUnavailable, ""
		}
		return 0, ""
	}
	r = e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "Susu"}}).JSON
	jid := get(r, "notifications", 0, "jobs", 0).(float64)
	var final map[string]any
	for i := 0; i < 400; i++ {
		final = e.must(200, "GET", "/api/v1/system/jobs/"+strconv.Itoa(int(jid)), nil).JSON
		if final["state"] == "completed" || final["state"] == "discarded" {
			break
		}
		if final["state"] == "retryable" { // skip the queue's backoff
			e.s.DB.Exec(context.Background(), "update rk_jobs set scheduled_at = now() where id = $1", int64(jid))
		}
		time.Sleep(25 * time.Millisecond)
	}
	if final["state"] != "completed" || final["attempt"] != 2.0 || len(f.payloads("b")) != 4 {
		t.Fatalf("retried job: %v, %d requests to b", final, len(f.payloads("b")))
	}
}

// Contract 0098 §2: devices belong to one member in one organisation; nobody reads, deletes or targets another's.
func TestPushDeviceIsolation(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	ctx := context.Background()
	if _, err := auth.EnsureUser(ctx, e.s.DB, "manager@kopisenja.id", "Manajer", "rahasia-123", "kopi-senja", "sales_manager", "USR-002"); err != nil {
		t.Fatal(err)
	}
	if err := auth.EnsureOrgCode(ctx, e.s.DB, "pt_beta", "PT Beta", "BETA"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureUser(ctx, e.s.DB, "ceo@saga.co.id", "", "rangka-demo", "pt_beta", "owner", ""); err != nil {
		t.Fatal(err)
	}
	owner, mgr := e.userEnv("ceo@saga.co.id", "rangka-demo"), e.userEnv("manager@kopisenja.id", "rahasia-123")
	sub := f.browser(t, "shared")
	d := owner.must(201, "POST", "/api/v1/me/push/devices", sub).JSON
	id := d["id"].(string)

	if devs := mgr.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any); len(devs) != 0 {
		t.Fatalf("the manager sees the owner's devices: %v", devs)
	}
	mgr.must(404, "DELETE", "/api/v1/me/push/devices/"+id, nil)
	if r := mgr.must(200, "POST", "/api/v1/me/push/devices/remove", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["removed"] != 0.0 {
		t.Fatalf("the manager removed the owner's device by endpoint: %v", r)
	}
	if devs := owner.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any); len(devs) != 1 {
		t.Fatalf("the owner's device is gone: %v", devs)
	}
	// the owner in another organisation sees none of kopi-senja's devices and cannot delete them
	owner.must(200, "POST", "/auth/org", map[string]any{"org": "pt_beta"})
	if devs := owner.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any); len(devs) != 0 {
		t.Fatalf("another org's devices: %v", devs)
	}
	owner.must(404, "DELETE", "/api/v1/me/push/devices/"+id, nil)
	owner.must(200, "POST", "/auth/org", map[string]any{"org": "kopi-senja"})

	// a shared tablet: the manager subscribing the same browser takes the row over, so the owner's notices stop
	// going to it
	if r := mgr.must(200, "POST", "/api/v1/me/push/devices", sub).JSON; r["id"] != id {
		t.Fatalf("moved device: %v", r)
	}
	if devs := owner.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any); len(devs) != 0 {
		t.Fatalf("the owner keeps a device the manager took over: %v", devs)
	}
	// the owner has no device left: no push job at all (review L3)
	out := owner.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "Gula"}}).JSON
	if n := get(out, "notifications", 0); get(n, "driver") != "push" || get(n, "jobs") != nil {
		t.Fatalf("the owner's push step: %v", n)
	}
	if got := f.payloads("shared"); len(got) != 0 {
		t.Fatalf("the owner's notice reached the manager's device: %v", got)
	}
	// removing the membership removes the member's devices
	res, _ := e.s.DB.Query(ctx, "select id from rk_users where email = 'manager@kopisenja.id'")
	if err := auth.RemoveMember(pg.WithOrg(ctx, "kopi-senja"), e.s.DB, "kopi-senja", res.Rows[0][0].(int64)); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.s.DB.Query(ctx, "select count(*) from rk_push_subscriptions"); res.Rows[0][0] != int64(0) {
		t.Fatalf("a removed member's devices stay: %v", res.Rows)
	}

	// scoped tokens hold no devices
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "tim", "scopes": []string{"members:write"}}).JSON["token"].(string)
	if r := (&env{t: t, s: e.s, ts: e.ts, token: tok}).do("POST", "/api/v1/me/push/devices", sub); r.Status != 403 {
		t.Fatalf("members:write token: %d %s", r.Status, r.Body)
	}
}

// Contract 0098 §2, §4: what subscribe refuses, the device cap, the rate limit; a private endpoint is refused on
// subscribe and, should one get in, at send time.
func TestPushSubscribeChecks(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, false) // loopback is not on the allow-list: the strict policy refuses the fake
	e.login()
	sub := f.browser(t, "x")
	r := e.must(400, "POST", "/api/v1/me/push/devices", sub).JSON
	if get(r, "error", "code") != "bad_endpoint" || strings.Contains(get(r, "error", "message").(string), "127.0.0.1") {
		t.Fatalf("loopback endpoint: %v", r)
	}
	for name, body := range map[string]map[string]any{
		"http":      {"kind": "webpush", "endpoint": "http://127.0.0.1/push/x", "keys": sub["keys"]},
		"host list": {"kind": "webpush", "endpoint": "https://push.evil.example/x", "keys": sub["keys"]},
		"kind":      {"kind": "apns", "token": "x"},
		"platform":  {"kind": "fcm", "token": "tok", "platform": "symbian"},
		"token":     {"kind": "fcm", "token": "a b", "platform": "ios"},
		"label":     {"kind": "fcm", "token": "tok", "platform": "ios", "label": strings.Repeat("x", 81)},
	} {
		if r := e.do("POST", "/api/v1/me/push/devices", body); r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	// a subscription that got in before the policy changed is never dialled; the host is on the list, so the refusal
	// is the kernel's side (re-review N2: the egress policy or the service's DNS changed): the device is kept and the
	// job retried
	var uid int64
	res, _ := e.s.DB.Query(context.Background(), "select id from rk_users where email = 'ceo@saga.co.id'")
	uid = res.Rows[0][0].(int64)
	keys := sub["keys"].(map[string]any)
	p, a, _ := push.ParseKeys(keys["p256dh"].(string), keys["auth"].(string))
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	sres, _ := e.s.DB.Query(ctx, "select id from rk_sessions where user_id = $1 order by created_at desc limit 1", uid)
	if _, _, _, err := store.SavePushSubscription(ctx, e.s.DB, store.PushSubscription{Org: "kopi-senja", User: uid, Kind: "webpush",
		Endpoint: sub["endpoint"].(string), P256dh: p, Auth: a, Platform: "web", Session: sres.Rows[0][0].(string), VAPIDKey: e.s.Push.KeyID()}); err != nil {
		t.Fatal(err)
	}
	before := f.n.Load()
	out := e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "x"}}).JSON
	jid := get(out, "notifications", 0, "jobs", 0).(float64)
	var job map[string]any
	for i := 0; i < 400; i++ {
		job = e.must(200, "GET", "/api/v1/system/jobs/"+strconv.Itoa(int(jid)), nil).JSON
		if job["state"] != "available" && job["state"] != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if job["state"] != "retryable" || !strings.Contains(fmt.Sprint(job["error"]), "unavailable:egress_refused") || f.n.Load() != before {
		t.Fatalf("private endpoint at send time: %v (%d requests)", job, f.n.Load()-before)
	}
	if res, _ := e.s.DB.Query(ctx, "select failures from rk_push_subscriptions"); res.Rows[0][0] != int32(0) && res.Rows[0][0] != int64(0) {
		t.Fatalf("an operator-side refusal counted against the device: %v", res.Rows)
	}
	e.s.DB.Exec(ctx, "delete from rk_push_subscriptions")
	e.s.DB.Exec(context.Background(), "update rk_jobs set scheduled_at = now() where id = $1", int64(jid))
	waitJobDone(t, e, jid) // no device left: done

	// FCM tokens (no endpoint to check): the bucket refuses past its burst of 10, the cap keeps the 10 most recent
	e.s.API.ResetPushLimiter() // the refused requests above took tokens too
	for i := 0; i < 10; i++ {
		e.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "tok-" + strconv.Itoa(i), "platform": "android"})
	}
	r2 := e.do("POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "tok-x", "platform": "android"})
	if r2.Status != 429 || r2.Header.Get("Retry-After") == "" {
		t.Fatalf("rate limit: %d %s", r2.Status, r2.Body)
	}
	e.s.API.ResetPushLimiter()
	for i := 10; i < 12; i++ {
		e.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "tok-" + strconv.Itoa(i), "platform": "android"})
	}
	devs := e.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any)
	if len(devs) != 10 {
		t.Fatalf("cap: %d devices", len(devs))
	}
	if res, _ := e.s.DB.Query(ctx, "select count(*) from rk_push_subscriptions where endpoint in ('tok-0', 'tok-1')"); res.Rows[0][0] != int64(0) {
		t.Fatalf("the oldest devices were not replaced: %v", res.Rows)
	}
}

// Without configuration push stays on the log driver, the status says what to set, and subscribe answers 409.
func TestPushNotConfigured(t *testing.T) {
	for _, k := range []string{push.EnvVAPIDPublic, push.EnvVAPIDPrivate, push.EnvVAPIDSubject, push.EnvFCMCredentials} {
		t.Setenv(k, "")
	}
	e := newEnv(t, false, func(apps, site string) {
		sitePush(t, site, "{driver: fcm}")
		os.WriteFile(filepath.Join(apps, "crm", "flows", "push_check.rk"), []byte(`name: push_check
schedule: 0 7 * * *
steps:
  - {notify: owner, channel: push, template: "Halo"}
`), 0o644)
	})
	e.login()
	st := get(e.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push")
	if get(st, "driver") != "log" || get(st, "ok") != false || get(st, "error") != "not configured" {
		t.Fatalf("status: %v", st)
	}
	if me := e.must(200, "GET", "/api/v1/me/push", nil).JSON; me["enabled"] != false || get(me, "webpush", "public_key") != "" {
		t.Fatalf("me/push: %v", me)
	}
	r := e.must(409, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "t", "platform": "ios"})
	if get(r.JSON, "error", "code") != "push_unavailable" {
		t.Fatalf("subscribe: %s", r.Body)
	}
	n := get(e.must(200, "POST", "/api/v1/flows/push_check/run", nil).JSON, "notifications", 0)
	if get(n, "driver") != "log" || get(n, "jobs") != nil {
		t.Fatalf("step: %v", n)
	}
}
