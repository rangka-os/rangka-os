package server

import (
	"context"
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
