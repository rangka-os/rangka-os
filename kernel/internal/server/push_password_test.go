package server

import (
	"context"
	"fmt"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Re-review 18.14b N5: a password set with a sign-in link ends the person's devices.
func TestPushSigninLinkPasswordEndsDevices(t *testing.T) {
	e := teamEnv(t)
	tok := linkToken(t, invite(e, "sari@example.com", "sales_rep"))
	uid := dbOne(e, "select id from rk_users where email = 'sari@example.com'").(int64)
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	// a credential of the account from before the new password, holding a device
	res, err := e.s.DB.Query(ctx, "insert into rk_tokens (user_id, org_id, name, token_hash) values ($1, 'kopi-senja', 'lama', 'h-lama') returning id", uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.SavePushSubscription(ctx, e.s.DB, store.PushSubscription{Org: "kopi-senja", User: uid, Kind: "fcm", Endpoint: "fcm-sari",
		Platform: "android", TokenID: res.Rows[0][0].(int64)}); err != nil {
		t.Fatal(err)
	}
	browser(e).must(200, "POST", "/auth/link", map[string]any{"token": tok, "password": "kopi-pagi-123"})
	if n := countRows(e, "select 1 from rk_push_subscriptions where user_id = $1", uid); n != 0 {
		t.Fatalf("devices after a password set with a link: %d", n)
	}
	// re-review 2 R6: audited in the organisation that had them
	if n := countRows(e, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'push.unsubscribed' and target = 'push/password' and actor = 'sari@example.com'"); n != 1 {
		t.Fatalf("push.unsubscribed audits: %d", n)
	}
}

// A password change ends the devices of every other credential (other sessions and personal tokens) and keeps the
// device of the session that changed it; an owner's two-factor reset of the member ends the rest.
func TestPushPasswordChangeAndTwoFactorResetEndDevices(t *testing.T) {
	e := teamEnv(t)
	r := invite(e, "sari@example.com", "sales_rep")
	tok := linkToken(t, r)
	uid := dbOne(e, "select id from rk_users where email = 'sari@example.com'").(int64)
	browser(e).must(200, "POST", "/auth/link", map[string]any{"token": tok, "password": "kopi-pagi-123"})
	seen := map[string]bool{}
	for _, id := range sessionIDs(e, uid) {
		seen[id] = true
	}
	// session is the id of the session a sign-in just made
	session := func() string {
		for _, id := range sessionIDs(e, uid) {
			if !seen[id] {
				seen[id] = true
				return id
			}
		}
		t.Fatal("no new session")
		return ""
	}
	loginAs(e, "sari@example.com", "kopi-pagi-123")
	other := session()
	me := loginAs(e, "sari@example.com", "kopi-pagi-123")
	mine := session()
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	res, err := e.s.DB.Query(ctx, "insert into rk_tokens (user_id, org_id, name, token_hash) values ($1, 'kopi-senja', 'ponsel', 'h-ponsel') returning id", uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []store.PushSubscription{
		{Endpoint: "fcm-lain", Session: other}, {Endpoint: "fcm-ini", Session: mine}, {Endpoint: "fcm-token", TokenID: res.Rows[0][0].(int64)},
	} {
		d.Org, d.User, d.Kind, d.Platform = "kopi-senja", uid, "fcm", "android"
		if _, _, _, err := store.SavePushSubscription(ctx, e.s.DB, d); err != nil {
			t.Fatal(err)
		}
	}
	me.must(204, "POST", "/api/v1/me/password", map[string]any{"current": "kopi-pagi-123", "password": "kopi-sore-456"})
	if n := countRows(e, "select 1 from rk_push_subscriptions where user_id = $1", uid); n != 1 {
		t.Fatalf("devices after a password change: %d", n)
	}
	if n := countRows(e, "select 1 from rk_push_subscriptions where user_id = $1 and session_id = $2", uid, mine); n != 1 {
		t.Fatal("the device of the session that changed the password is gone")
	}
	if n := countRows(e, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'push.unsubscribed' and target = 'push/password' and actor = 'sari@example.com'"); n != 1 {
		t.Fatalf("push.unsubscribed audits after the change: %d", n)
	}
	// a device of a personal token survives the reset of sessions unless the reset removes it
	res, err = e.s.DB.Query(ctx, "insert into rk_tokens (user_id, org_id, name, token_hash) values ($1, 'kopi-senja', 'tablet', 'h-tablet') returning id", uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.SavePushSubscription(ctx, e.s.DB, store.PushSubscription{Org: "kopi-senja", User: uid, Kind: "fcm", Endpoint: "fcm-tablet",
		Platform: "android", TokenID: res.Rows[0][0].(int64)}); err != nil {
		t.Fatal(err)
	}
	e.must(200, "DELETE", fmt.Sprintf("/api/v1/members/%d/two-factor", uid), nil)
	if n := countRows(e, "select 1 from rk_push_subscriptions where user_id = $1", uid); n != 0 {
		t.Fatalf("devices after a two-factor reset: %d", n)
	}
}

func sessionIDs(e *env, uid int64) []string {
	e.t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select id from rk_sessions where user_id = $1", uid)
	if err != nil {
		e.t.Fatal(err)
	}
	var ids []string
	for _, r := range res.Rows {
		ids = append(ids, r[0].(string))
	}
	return ids
}
