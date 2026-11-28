package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// runPushFlow runs the push_check flow (a push to the owner) and returns its push job, finished, or nil when the
// step queued none.
func runPushFlow(t *testing.T, e *env, item string) map[string]any {
	t.Helper()
	n := get(e.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": item}}).JSON, "notifications", 0)
	if get(n, "jobs") == nil {
		return nil
	}
	return waitJobDone(t, e, get(n, "jobs", 0).(float64))
}

// expireDeviceSessions makes the sessions that hold devices have expired ago (the person walked away), by the
// engine's clock (fixedNow).
func expireDeviceSessions(t *testing.T, e *env, ago time.Duration) {
	t.Helper()
	if _, err := e.s.DB.Exec(context.Background(), "update rk_sessions set expires_at = $1 where id in (select session_id from rk_push_subscriptions)",
		fixedNow().Add(-ago)); err != nil {
		t.Fatal(err)
	}
}

// Re-review 18.14b N4: on a shared browser whose previous person's session expired without "Keluar", the next
// person's check removes the previous person's subscription at once, in the same organisation and in another one.
func TestPushSharedBrowserNextPersonEndsIt(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	ctx := context.Background()
	if _, err := auth.EnsureUser(ctx, e.s.DB, "manager@kopisenja.id", "Manajer", "rahasia-123", "kopi-senja", "sales_manager", "USR-002"); err != nil {
		t.Fatal(err)
	}
	if err := auth.EnsureOrgCode(ctx, e.s.DB, "pt_beta", "PT Beta", "BETA"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureUser(ctx, e.s.DB, "staf@beta.id", "Staf", "rahasia-456", "pt_beta", "owner", ""); err != nil {
		t.Fatal(err)
	}
	owner := e.userEnv("ceo@saga.co.id", "rangka-demo")
	staff := e.userEnv("ceo@saga.co.id", "rangka-demo") // another session of the owner's runs the flow
	sub := f.browser(t, "shared")
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	// the owner walks away; the session expires without signing out: within the grace the notices still arrive
	expireDeviceSessions(t, e, time.Hour)
	if job := runPushFlow(t, staff, "Gula"); job == nil || get(job, "result", "sent") != 1.0 {
		t.Fatalf("within the grace: %v", job)
	}
	// the manager signs in on the same browser: the app's check says "not mine" and ends the owner's subscription
	mgr := e.userEnv("manager@kopisenja.id", "rahasia-123")
	if r := mgr.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != false || r["stale"] != false {
		t.Fatalf("manager's check: %v", r)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 0 {
		t.Fatalf("the owner's subscription stays on the shared browser: %d", n)
	}
	if job := runPushFlow(t, staff, "Kopi"); job != nil {
		t.Fatalf("the owner's notice still goes to the shared browser: %v", job)
	}
	if got := f.payloads("shared"); len(got) != 1 {
		t.Fatalf("payloads: %v", got)
	}
	if n := countRows(e, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'push.unsubscribed' and target = 'push/shared' and actor <> 'system'"); n != 1 {
		t.Fatalf("audit in the same org: %d", n)
	}

	// someone of another organisation signs in on that browser: the owner's subscription in kopi-senja ends too, but
	// only with the browser's auth secret as proof (re-review 2 R2); an FCM token never ends another org's row
	sub2 := f.browser(t, "shared2")
	staff.must(201, "POST", "/api/v1/me/push/devices", sub2)
	staff.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "fcm-shared", "platform": "android"})
	expireDeviceSessions(t, e, time.Hour)
	beta := e.userEnv("staf@beta.id", "rahasia-456")
	auth2 := sub2["keys"].(map[string]any)["auth"].(string)
	for _, body := range []map[string]any{
		{"endpoint": sub2["endpoint"]},
		{"endpoint": sub2["endpoint"], "auth": f.browser(t, "other")["keys"].(map[string]any)["auth"]},
		{"token": "fcm-shared"},
	} {
		beta.must(200, "POST", "/api/v1/me/push/devices/check", body)
		if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 2 {
			t.Fatalf("another org's check without proof (%v) removed the owner's rows: %d left", body, n)
		}
	}
	if r := beta.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub2["endpoint"], "auth": auth2}).JSON; r["mine"] != false {
		t.Fatalf("pt_beta check: %v", r)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions where kind = 'webpush'"); n != 0 {
		t.Fatalf("the owner's subscription stays after another org's sign-in: %d", n)
	}
	if n := countRows(e, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'push.unsubscribed' and target = 'push/shared' and actor = 'system'"); n != 1 {
		t.Fatalf("audit in the owner's org: %d", n)
	}
	if n := countRows(e, "select 1 from rk_audit where org_id = 'pt_beta' and kind = 'push.unsubscribed'"); n != 0 {
		t.Fatalf("pt_beta's audit names kopi-senja's device: %d", n)
	}
}

// Re-review 18.14b N4: a Web Push subscription is delivered to for store.PushWebGrace after its session expired, an
// FCM device for store.PushCredentialGrace; past it nothing goes, and the person's next sign-in re-attaches both.
func TestPushGraceAndReattach(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	owner := e.userEnv("ceo@saga.co.id", "rangka-demo")
	owner.must(201, "POST", "/api/v1/me/push/devices", f.browser(t, "g"))
	owner.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "fcm-g", "platform": "android"})
	runner := e.userEnv("ceo@saga.co.id", "rangka-demo") // another session runs the flow (the push goes to the owner)

	expireDeviceSessions(t, e, store.PushWebGrace-time.Hour)
	if job := runPushFlow(t, runner, "a"); job == nil || get(job, "result", "sent") != 2.0 {
		t.Fatalf("within both graces: %v", job)
	}
	expireDeviceSessions(t, e, store.PushWebGrace+time.Hour)
	if job := runPushFlow(t, runner, "b"); job == nil || get(job, "result", "devices") != 1.0 || len(f.payloads("g")) != 1 || len(f.payloads("fcm-g")) != 2 {
		t.Fatalf("past the web grace, within the FCM one: %v", job)
	}
	expireDeviceSessions(t, e, store.PushCredentialGrace+time.Hour)
	if job := runPushFlow(t, runner, "c"); job != nil {
		t.Fatalf("past both graces a job is queued: %v", job)
	}
	// the owner opens the app again: the check re-attaches both to the new session
	back := e.userEnv("ceo@saga.co.id", "rangka-demo")
	for _, body := range []map[string]any{{"endpoint": f.srv.URL + "/push/g"}, {"token": "fcm-g"}} {
		if r := back.must(200, "POST", "/api/v1/me/push/devices/check", body).JSON; r["mine"] != true {
			t.Fatalf("re-attach %v: %v", body, r)
		}
	}
	if job := runPushFlow(t, runner, "d"); job == nil || get(job, "result", "sent") != 2.0 {
		t.Fatalf("after re-attaching: %v", job)
	}
}

// Re-review 18.14b N3, N6: a subscription made with another VAPID key is stale (removed at the check and before a
// send, never sent to); a token's check never moves a session's device to the token; a device of a transport that
// is off is not deliverable; a refused device counts once per notice however often the job is retried.
func TestPushStaleKeyTokenAndRetries(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	owner := e.userEnv("ceo@saga.co.id", "rangka-demo")
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	sub := f.browser(t, "v")
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	if dbOne(e, "select vapid_key from rk_push_subscriptions") != e.s.Push.KeyID() {
		t.Fatal("the subscription does not record the VAPID key")
	}
	e.s.DB.Exec(ctx, "update rk_push_subscriptions set vapid_key = 'old'")
	if r := owner.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != false || r["stale"] != true {
		t.Fatalf("stale check: %v", r)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 0 {
		t.Fatalf("stale row stays: %d", n)
	}
	// at send time: the stale one is removed and never dialled, the FCM device still gets it
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	owner.must(201, "POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "fcm-v", "platform": "android"})
	e.s.DB.Exec(ctx, "update rk_push_subscriptions set vapid_key = 'old' where kind = 'webpush'")
	if job := runPushFlow(t, owner, "x"); job == nil || get(job, "result", "devices") != 1.0 || get(job, "result", "sent") != 1.0 || len(f.payloads("v")) != 0 {
		t.Fatalf("job with a stale subscription: %v", job)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions where kind = 'webpush'"); n != 0 {
		t.Fatalf("stale row stays after a send: %d", n)
	}

	// a transport that is off: its devices are not deliverable, so no job for a member who has only those
	uid := dbOne(e, "select id from rk_users where email = 'ceo@saga.co.id'").(int64)
	if has, err := store.HasPushDevice(ctx, e.s.DB, "kopi-senja", uid, fixedNow(), []string{push.KindWebPush}, e.s.Push.KeyID()); err != nil || has {
		t.Fatalf("an FCM device with FCM off: %v %v", has, err)
	}
	if devs, err := store.DeliverablePushSubscriptions(ctx, e.s.DB, "kopi-senja", uid, fixedNow(), []string{push.KindWebPush}, e.s.Push.KeyID()); err != nil || len(devs) != 0 {
		t.Fatalf("deliverable with FCM off: %v %v", devs, err)
	}

	// an unscoped token checking a session's device confirms it but leaves it on the session
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "omilo"}).JSON["token"].(string)
	te := &env{t: t, s: e.s, ts: e.ts, token: tok}
	if r := te.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != true {
		t.Fatalf("token check: %v", r)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions where kind = 'webpush' and session_id is not null and token_id is null"); n != 1 {
		t.Fatal("a token's check moved a session's device to the token")
	}
	// a session that is gone (a sign-out racing a subscribe): the foreign key refuses it
	if _, _, _, err := store.SavePushSubscription(ctx, e.s.DB, store.PushSubscription{Org: "kopi-senja", User: uid, Kind: "fcm", Endpoint: "fcm-race",
		Platform: "android", Session: "sess_gone"}); !pg.IsCode(err, "23503") {
		t.Fatalf("missing session: %v", err)
	}

	// a refusal counts once per notice: the web device answers 400 on every attempt, the FCM one 503 so the job retries
	e.s.DB.Exec(ctx, "update rk_push_subscriptions set failures = 0")
	f.reply = func(kind, id string) (int, string) {
		if kind == "webpush" {
			return http.StatusBadRequest, ""
		}
		return http.StatusServiceUnavailable, ""
	}
	n := get(owner.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "r"}}).JSON, "notifications", 0)
	jid := get(n, "jobs", 0).(float64)
	var job map[string]any
	for i := 0; i < 800; i++ {
		job = owner.must(200, "GET", "/api/v1/system/jobs/"+strconv.Itoa(int(jid)), nil).JSON
		if job["state"] == "completed" || job["state"] == "discarded" {
			break
		}
		if job["state"] == "retryable" {
			e.s.DB.Exec(context.Background(), "update rk_jobs set scheduled_at = now() where id = $1", int64(jid))
		}
		time.Sleep(25 * time.Millisecond)
	}
	if a, _ := job["attempt"].(float64); a < 2 {
		t.Fatalf("the job was not retried: %v", job)
	}
	if v := dbOne(e, "select failures from rk_push_subscriptions where kind = 'webpush'"); v != int64(1) && v != int32(1) {
		t.Fatalf("refusals counted per attempt: %v (job %v)", v, job)
	}
}

// Re-review 2 R2, R3: a caller that cannot register (a scoped token, like a PIN session) ends nobody's
// rows; a row that exists but is past its grace is expired, not mine, for a token that cannot re-attach it.
func TestPushCheckMineIsDeliverable(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	owner := e.userEnv("ceo@saga.co.id", "rangka-demo")
	sub := f.browser(t, "m")
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "omilo"}).JSON["token"].(string)
	te := &env{t: t, s: e.s, ts: e.ts, token: tok}
	if r := te.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != true || r["expired"] != false {
		t.Fatalf("live session device, token check: %v", r)
	}
	expireDeviceSessions(t, e, store.PushWebGrace+time.Hour)
	if r := te.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != false || r["expired"] != true {
		t.Fatalf("past the grace, token check: %v", r)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions where session_id is not null and token_id is null"); n != 1 {
		t.Fatal("the token's check moved the session's device (N6)")
	}
	// the person signs in again: the session's check re-attaches it and it is mine again
	back := e.userEnv("ceo@saga.co.id", "rangka-demo")
	if r := back.must(200, "POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}).JSON; r["mine"] != true || r["expired"] != false {
		t.Fatalf("re-attached: %v", r)
	}

	// a caller that may not register ends nobody's rows, even holding the endpoint and its auth secret
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "owner2@kopisenja.id", "Pemilik 2", "rahasia-789", "kopi-senja", "owner", ""); err != nil {
		t.Fatal(err)
	}
	other := e.userEnv("owner2@kopisenja.id", "rahasia-789")
	scoped := other.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "s", "scopes": []string{"secrets:write"}}).JSON["token"].(string)
	body := map[string]any{"endpoint": sub["endpoint"], "auth": sub["keys"].(map[string]any)["auth"]}
	if r := (&env{t: t, s: e.s, ts: e.ts, token: scoped}).must(200, "POST", "/api/v1/me/push/devices/check", body).JSON; r["mine"] != false {
		t.Fatalf("scoped check: %v", r)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 1 {
		t.Fatalf("a caller that cannot register ended the owner's row: %d", n)
	}
}

// Re-review 2 R4: a subscribe or a check whose session is deleted meanwhile (a sign-out racing it) is 401, not 500.
// A trigger stands in for the racing sign-out: it deletes the session the row is about to be tied to.
func TestPushRaceWithSignOut(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	ctx := context.Background()
	owner := e.userEnv("ceo@saga.co.id", "rangka-demo")
	sub := f.browser(t, "race")
	owner.must(201, "POST", "/api/v1/me/push/devices", sub)
	for _, q := range []string{
		`create function rk_test_signout() returns trigger language plpgsql as $$ begin
		   if tg_op = 'INSERT' or new.session_id is distinct from old.session_id then
		     delete from rk_sessions where id = new.session_id;
		   end if;
		   return new;
		 end $$`,
		"create trigger rk_test_signout before insert or update on rk_push_subscriptions for each row execute function rk_test_signout()",
	} {
		if _, err := e.s.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	other := e.userEnv("ceo@saga.co.id", "rangka-demo")
	if r := other.do("POST", "/api/v1/me/push/devices/check", map[string]any{"endpoint": sub["endpoint"]}); r.Status != 401 || get(r.JSON, "error", "code") != "unauthenticated" {
		t.Fatalf("check racing a sign-out: %d %s", r.Status, r.Body)
	}
	third := e.userEnv("ceo@saga.co.id", "rangka-demo")
	if r := third.do("POST", "/api/v1/me/push/devices", map[string]any{"kind": "fcm", "token": "fcm-race", "platform": "android"}); r.Status != 401 || get(r.JSON, "error", "code") != "unauthenticated" {
		t.Fatalf("subscribe racing a sign-out: %d %s", r.Status, r.Body)
	}
}

// Re-review 2 R1: every Web Push device answering 403 (or 401) is the kernel's VAPID authorization when several
// members see it: the devices survive, Web Push turns unhealthy and the log says why; one member alone never does.
// Refusals delete a device only at store.PushRemoveAfter spanning store.PushRemoveSpan.
func TestPushVAPIDRefusedKeepsDevices(t *testing.T) {
	f := newFakePushService(t)
	e := pushEnv(t, f, true)
	ctx := context.Background()
	if _, err := auth.EnsureUser(ctx, e.s.DB, "owner2@kopisenja.id", "Pemilik 2", "rahasia-789", "kopi-senja", "owner", ""); err != nil {
		t.Fatal(err)
	}
	var logs []string
	e.s.Push.Log = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	owner, owner2 := e.userEnv("ceo@saga.co.id", "rangka-demo"), e.userEnv("owner2@kopisenja.id", "rahasia-789")
	for i, u := range []*env{owner, owner, owner2} {
		u.must(201, "POST", "/api/v1/me/push/devices", f.browser(t, "v"+strconv.Itoa(i)))
	}
	status := func() map[string]any {
		return get(owner.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push").(map[string]any)
	}
	runAll := func(item string) {
		t.Helper()
		n := get(owner.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": item}}).JSON, "notifications", 0)
		jobs := get(n, "jobs").([]any)
		if len(jobs) != 2 {
			t.Fatalf("jobs: %v", n)
		}
		for _, j := range jobs {
			waitJobDone(t, owner, j.(float64))
		}
	}
	for _, code := range []int{http.StatusForbidden, http.StatusUnauthorized} {
		f.reply = func(kind, id string) (int, string) { return code, `{"reason":"BadJwtToken"}` }
		runAll("a" + strconv.Itoa(code))
		if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 3 {
			t.Fatalf("%d: devices deleted by the kernel's refused VAPID authorization: %d left", code, n)
		}
		if st := status(); st["webpush_healthy"] != false {
			t.Fatalf("%d: status: %v", code, st)
		}
		runAll("b" + strconv.Itoa(code)) // while unhealthy for this reason no refusal counts
		if v := dbOne(e, "select max(failures) from rk_push_subscriptions"); v != int64(1) && v != int32(1) && v != int64(0) && v != int32(0) {
			t.Fatalf("%d: refusals counted while unhealthy: %v", code, v)
		}
		// the operator fixes it: a delivery makes it healthy again
		f.reply = nil
		runAll("c" + strconv.Itoa(code))
		if st := status(); st["webpush_healthy"] != true {
			t.Fatalf("%d: status after the fix: %v", code, st)
		}
	}
	found := false
	for _, l := range logs {
		found = found || strings.Contains(l, "RANGKA_VAPID_SUBJECT")
	}
	if !found {
		t.Fatalf("no log line says what to check: %v", logs)
	}

	// one member alone: never unhealthy, and the device survives five refusals within a day
	if _, err := e.s.DB.Exec(ctx, "delete from rk_push_subscriptions where user_id = (select id from rk_users where email = 'owner2@kopisenja.id')"); err != nil {
		t.Fatal(err)
	}
	f.reply = func(kind, id string) (int, string) { return http.StatusForbidden, "" }
	for i := 0; i < store.PushRemoveAfter+1; i++ {
		n := get(owner.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "d" + strconv.Itoa(i)}}).JSON, "notifications", 0)
		waitJobDone(t, owner, get(n, "jobs", 0).(float64))
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 2 {
		t.Fatalf("five refusals within a day deleted devices: %d left", n)
	}
	if st := status(); st["webpush_healthy"] != true {
		t.Fatalf("one member's refusals turned Web Push unhealthy: %v", st)
	}
	// a day after the first refusal, the fifth in a row deletes it
	if _, err := e.s.DB.Exec(ctx, "update rk_push_subscriptions set failing_since = $1", fixedNow().Add(-store.PushRemoveSpan-time.Hour)); err != nil {
		t.Fatal(err)
	}
	n := get(owner.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "e"}}).JSON, "notifications", 0)
	waitJobDone(t, owner, get(n, "jobs", 0).(float64))
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 0 {
		t.Fatalf("refusals spanning a day did not delete: %d left", n)
	}
}

// Re-review 3 S1: one push service refuses the VAPID authorization (Apple-like, 403) while another delivers
// (Chrome-like). The refusing host is down after the second member, its devices are not struck through more than 5
// notices spanning more than a day, Web Push reads unhealthy and the server log names that host only.
func TestPushVAPIDRefusedPerHost(t *testing.T) {
	chrome, apple := newFakePushService(t), newFakePushService(t)
	apple.reply = func(kind, id string) (int, string) { return http.StatusForbidden, `{"reason":"BadJwtToken"}` }
	e := pushEnv(t, chrome, true, apple)
	ctx := context.Background()
	if _, err := auth.EnsureUser(ctx, e.s.DB, "owner2@kopisenja.id", "Pemilik 2", "rahasia-789", "kopi-senja", "owner", ""); err != nil {
		t.Fatal(err)
	}
	var logs []string
	e.s.Push.Log = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	owner, owner2 := e.userEnv("ceo@saga.co.id", "rangka-demo"), e.userEnv("owner2@kopisenja.id", "rahasia-789")
	owner.must(201, "POST", "/api/v1/me/push/devices", chrome.browser(t, "c1"))
	owner.must(201, "POST", "/api/v1/me/push/devices", apple.browser(t, "a1"))
	owner2.must(201, "POST", "/api/v1/me/push/devices", apple.browser(t, "a2"))
	appleHost, chromeHost := strings.TrimPrefix(apple.srv.URL, "https://"), strings.TrimPrefix(chrome.srv.URL, "https://")
	for i := 0; i < store.PushRemoveAfter+2; i++ {
		n := get(owner.must(200, "POST", "/api/v1/flows/push_check/run", map[string]any{"event": map[string]any{"item": "x" + strconv.Itoa(i)}}).JSON, "notifications", 0)
		for _, j := range get(n, "jobs").([]any) {
			waitJobDone(t, owner, j.(float64))
		}
		// the next notice comes 6 hours later: the refusals span well over a day
		if _, err := e.s.DB.Exec(ctx, "update rk_push_subscriptions set failing_since = failing_since - interval '6 hours'"); err != nil {
			t.Fatal(err)
		}
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions"); n != 3 {
		t.Fatalf("the refusing host's devices were struck off: %d left", n)
	}
	if v := dbOne(e, "select max(failures) from rk_push_subscriptions"); v != int64(1) && v != int32(1) {
		t.Fatalf("strikes while the host is down: %v", v)
	}
	if got := len(chrome.payloads("c1")); got != store.PushRemoveAfter+2 {
		t.Fatalf("the delivering host got %d of %d", got, store.PushRemoveAfter+2)
	}
	if down := e.s.Push.VAPIDDownHosts(); len(down) != 1 || down[0] != appleHost {
		t.Fatalf("down hosts: %v", down)
	}
	st := get(owner.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "notify", "push").(map[string]any)
	if st["webpush_healthy"] != false {
		t.Fatalf("status: %v", st)
	}
	if b, _ := json.Marshal(st); strings.Contains(string(b), appleHost) && !strings.Contains(fmt.Sprint(st["endpoint_hosts"]), appleHost) {
		t.Fatalf("the status names the down host: %s", b)
	}
	failing := 0
	for _, l := range logs {
		if strings.Contains(l, "vapid_refused") {
			failing++
			if !strings.Contains(l, appleHost) || strings.Contains(l, chromeHost) {
				t.Fatalf("log line: %q", l)
			}
		}
	}
	if failing != 1 {
		t.Fatalf("failing lines: %d (%v)", failing, logs)
	}
}
