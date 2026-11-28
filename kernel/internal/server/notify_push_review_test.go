package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
)

// Review 18.14b H1: credentials that do not parse (quoted by an env file, half-pasted, a path to a missing file)
// never reach /system/status or the assistant's rangka_system_status; the status says only that push is
// misconfigured.
func TestPushStatusNeverShowsCredentials(t *testing.T) {
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	cred, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "p", "client_email": "a@p.iam.gserviceaccount.com", "private_key": pemKey})
	body := pemKey[40:80] // a piece of the key body
	for name, v := range map[string]string{
		"quote mismatch":  "'" + string(cred),
		"half pasted":     string(cred)[:len(cred)/2],
		"multi-line junk": "private_key=" + pemKey,
		"missing file":    "/run/secrets/fcm-" + body[:8] + ".json",
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range []string{push.EnvVAPIDPublic, push.EnvVAPIDPrivate, push.EnvVAPIDSubject} {
				t.Setenv(k, "")
			}
			t.Setenv(push.EnvFCMCredentials, v)
			e := newEnv(t, false, func(apps, site string) { sitePush(t, site, "{enabled: true}") })
			e.login()
			st := e.must(200, "GET", "/api/v1/system/status", nil)
			p := get(st.JSON, "capabilities", "notify", "push")
			if get(p, "error") != "misconfigured: see the server log" || get(p, "ok") != false || get(p, "fcm") != false {
				t.Fatalf("status: %v", p)
			}
			tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "omilo"}).JSON["token"].(string)
			mcp := rpc(&env{t: t, ts: e.ts, token: tok}, 7, "tools/call", map[string]any{"name": "rangka_system_status", "arguments": map[string]any{}})
			mb, _ := json.Marshal(mcp)
			for _, out := range []string{string(st.Body), string(mb)} {
				for _, bit := range []string{"PRIVATE KEY", body, "/run/secrets", "service_account"} {
					if strings.Contains(out, bit) {
						t.Fatalf("leaks %q", bit)
					}
				}
			}
		})
	}
}

// Review 18.14b M1, M2: failures on the kernel's side (a refused FCM key, a wrong project's bare 404, a host taken
// off the list) never count against devices; the job retries and the status marks the transport unhealthy.
func TestPushOperatorFailuresKeepDevices(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	e.login()
	e.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "fcm-a", "platform": "android"})
	e.must(201, "POST", "/api/v1/me/push/devices", f.browser(t, "w"))
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	f.reply = func(kind, id string) (int, string) {
		if kind == "fcm" {
			return http.StatusNotFound, `{"error":{"code":404,"status":"NOT_FOUND","message":"Requested entity was not found."}}`
		}
		return http.StatusServiceUnavailable, "" // the push service is down: retried, the device is kept
	}
	r := e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "x"}}).JSON
	jid := get(r, "notifications", 0, "jobs", 0).(float64)
	var job map[string]any
	for i := 0; i < 400; i++ {
		job = e.must(200, "GET", "/api/v1/system/jobs/"+strconv.Itoa(int(jid)), nil).JSON
		if job["state"] == "retryable" || job["state"] == "completed" || job["state"] == "discarded" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if job["state"] != "retryable" {
		t.Fatalf("job: %v", job)
	}
	res, _ := e.s.DB.Query(ctx, "select count(*), coalesce(sum(failures), 0) from rk_push_subscriptions")
	if res.Rows[0][0] != int64(2) || res.Rows[0][1] != int64(0) {
		t.Fatalf("devices touched by operator failures: %v", res.Rows)
	}
	st := get(e.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push")
	if get(st, "fcm_healthy") != false || get(st, "webpush_healthy") != true {
		t.Fatalf("status: %v", st)
	}
	// the operator fixes it: the retry delivers and the transports are healthy again
	f.reply = nil
	e.s.DB.Exec(context.Background(), "update rk_jobs set scheduled_at = now() where id = $1", int64(jid))
	job = waitJobDone(t, e, jid)
	if job["state"] != "completed" || get(job, "result", "sent") != 2.0 {
		t.Fatalf("retried job: %v", job)
	}
	st = get(e.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push")
	if get(st, "fcm_healthy") != true || get(st, "webpush_healthy") != true {
		t.Fatalf("status after: %v", st)
	}

	// review L2: one device gone and the other answering 503: nothing delivered, so the job is retried
	f.reply = func(kind, id string) (int, string) {
		if kind == "fcm" {
			return http.StatusNotFound, `{"error":{"code":404,"status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
		}
		return http.StatusServiceUnavailable, ""
	}
	r = e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "y"}}).JSON
	jid = get(r, "notifications", 0, "jobs", 0).(float64)
	for i := 0; i < 400; i++ {
		job = e.must(200, "GET", "/api/v1/system/jobs/"+strconv.Itoa(int(jid)), nil).JSON
		if job["state"] != "available" && job["state"] != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if job["state"] != "retryable" {
		t.Fatalf("mixed job: %v", job)
	}
	if res, _ := e.s.DB.Query(ctx, "select kind from rk_push_subscriptions"); len(res.Rows) != 1 || res.Rows[0][0] != "webpush" {
		t.Fatalf("devices: %v", res.Rows)
	}

	// re-review N3: a Web Push 403 (RFC 8292 §4.2, made with another VAPID key) never recovers: the device goes,
	// and one member's bad subscription leaves Web Push healthy for everybody
	f.reply = func(kind, id string) (int, string) { return http.StatusForbidden, "" }
	e.s.DB.Exec(context.Background(), "update rk_jobs set scheduled_at = now() where id = $1", int64(jid))
	for i := 0; i < 400; i++ {
		if countRows(e, "select 1 from rk_push_subscriptions") == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 0 {
		t.Fatalf("a 403 device stays: %d", n)
	}
	if st := get(e.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push"); get(st, "webpush_healthy") != true {
		t.Fatalf("status after a 403: %v", st)
	}
}

// Review 18.14b M3, M4: a device belongs to the credential that registered it: signing out deletes it; the check
// route tells a browser whether its subscription is this person's and re-attaches it; a scoped token cannot
// register one; an unscoped token's device goes with the member's tokens.
func TestPushDeviceFollowsCredential(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	owner := e.userEnv("ceo@saga.co.id", "rangka-demo")
	sub := f.browser(t, "c")
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	if r := owner.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != true {
		t.Fatalf("check: %v", r)
	}
	// a second session of the same person confirms it: the device now follows that session
	other := e.userEnv("ceo@saga.co.id", "rangka-demo")
	other.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]})
	owner.must(204, "POST", "/auth/logout", nil) // 204
	if n := len(other.must(200, "GET", "/api/v1/me/push", nil).JSON["devices"].([]any)); n != 1 {
		t.Fatalf("signing out another session removed the re-attached device: %d", n)
	}
	// signing out the session it follows deletes it
	other.must(204, "POST", "/auth/logout", nil) // 204
	if res, _ := e.s.DB.Query(context.Background(), "select count(*) from rk_push_subscriptions"); res.Rows[0][0] != int64(0) {
		t.Fatalf("a signed-out session's device stays: %v", res.Rows)
	}
	third := e.userEnv("ceo@saga.co.id", "rangka-demo")
	if r := third.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != false {
		t.Fatalf("check after sign-out: %v", r)
	}
	// tokens: a scoped one cannot register, an unscoped one can
	scoped := third.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "s", "scopes": []string{"secrets:write"}}).JSON["token"].(string)
	if r := (&env{t: t, s: e.s, ts: e.ts, token: scoped}).do("POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "t1", "platform": "ios"}); r.Status != 403 || get(r.JSON, "error", "code") != "push_credential" {
		t.Fatalf("scoped token: %d %s", r.Status, r.Body)
	}
	plain := third.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "omilo"}).JSON["token"].(string)
	(&env{t: t, s: e.s, ts: e.ts, token: plain}).must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "t1", "platform": "ios"})
	if res, _ := e.s.DB.Query(context.Background(), "select count(*) from rk_push_subscriptions where token_id is not null and session_id is null"); res.Rows[0][0] != int64(1) {
		t.Fatalf("token device: %v", res.Rows)
	}
	e.s.DB.Exec(context.Background(), "delete from rk_tokens")
	if res, _ := e.s.DB.Query(context.Background(), "select count(*) from rk_push_subscriptions"); res.Rows[0][0] != int64(0) {
		t.Fatalf("a revoked token's device stays: %v", res.Rows)
	}
}
