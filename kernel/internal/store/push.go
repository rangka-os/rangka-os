package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// MaxPushDevices is how many devices one member keeps per organisation (contract 0098 §2); a new one past it
// replaces the least recently used.
const MaxPushDevices = 10

// PushRemoveAfter is how many consecutive refused deliveries delete a subscription (contract 0098 §3).
const PushRemoveAfter = 5

// PushSubscription is one device of a member (rk_push_subscriptions). Endpoint is the Web Push URL or the FCM token.
type PushSubscription struct {
	ID         string     `json:"id"`
	Org        string     `json:"-"`
	User       int64      `json:"-"`
	Kind       string     `json:"kind"`
	Endpoint   string     `json:"-"`
	P256dh     []byte     `json:"-"`
	Auth       []byte     `json:"-"`
	Platform   string     `json:"platform"`
	Label      string     `json:"label"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	Failures   int        `json:"-"`
	LastError  string     `json:"-"`
	// Session (an rk_sessions id) or TokenID (an rk_tokens id): the credential that registered or last confirmed it
	Session string `json:"-"`
	TokenID int64  `json:"-"`
	// VAPIDKey is the push.Service KeyID a Web Push subscription was made with
	VAPIDKey string `json:"-"`
}

// PushCredentialGrace is how long a device keeps receiving after the session or token it is tied to expired
// (contract 0098 §2): opening the app within it re-attaches the device to the new session. Sessions last a fixed
// auth.session_ttl (24 h by default, not sliding), so without a grace a phone would stop getting pushes a day after
// its person last signed in. A Web Push subscription lives in a browser that may be shared, so it gets
// PushWebGrace instead (re-review 18.14b N4); the next person's check removes it at once (CheckPushEndpoint).
const PushCredentialGrace = 7 * 24 * time.Hour

// PushWebGrace is the grace of a Web Push subscription: a weekend away from a browser, no longer.
const PushWebGrace = 72 * time.Hour

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullID(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// PushKeyHash is the dedupe key of an endpoint or token.
func PushKeyHash(endpoint string) string {
	h := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(h[:])
}

func newPushID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "psh_" + hex.EncodeToString(b)
}

const pushCols = `id, org_id, user_id, kind, endpoint, p256dh, auth, platform, label, created_at, last_used_at, failures, last_error`

func pushRow(r []any) PushSubscription {
	s := PushSubscription{ID: str(r[0]), Org: str(r[1]), Kind: str(r[3]), Endpoint: str(r[4]), Platform: str(r[7]), Label: str(r[8]), LastError: str(r[12])}
	s.User, _ = r[2].(int64)
	s.P256dh, _ = r[5].([]byte)
	s.Auth, _ = r[6].([]byte)
	s.CreatedAt, _ = r[9].(time.Time)
	if t, ok := r[10].(time.Time); ok {
		s.LastUsedAt = &t
	}
	switch n := r[11].(type) {
	case int32:
		s.Failures = int(n)
	case int64:
		s.Failures = int(n)
	}
	return s
}

// SavePushSubscription stores sub for its org and user in one transaction: the same endpoint in the org is updated
// (and moves to this user when another member had it, contract 0098 §2), else a new row is added, and the user's
// least recently used devices past MaxPushDevices are removed. created is false for a known endpoint.
func SavePushSubscription(ctx context.Context, db *pg.Pool, sub PushSubscription) (out PushSubscription, created bool, moved int64, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return out, false, 0, err
	}
	defer tx.Rollback(ctx)
	hash := PushKeyHash(sub.Endpoint)
	// serialise saves of one member, so two at once cannot both pass the cap
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('rk_push:' || $1 || ':' || $2::text))", sub.Org, sub.User); err != nil {
		return out, false, 0, err
	}
	res, err := tx.Query(ctx, "select user_id from rk_push_subscriptions where org_id = $1 and key_hash = $2 for update", sub.Org, hash)
	if err != nil {
		return out, false, 0, err
	}
	created = len(res.Rows) == 0
	if !created {
		if prev, _ := res.Rows[0][0].(int64); prev != sub.User {
			moved = 1
		}
	}
	res, err = tx.Query(ctx, `insert into rk_push_subscriptions (id, org_id, user_id, kind, endpoint, key_hash, p256dh, auth, platform, label, session_id, token_id, vapid_key)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		on conflict (org_id, key_hash) do update set user_id = excluded.user_id, kind = excluded.kind, endpoint = excluded.endpoint,
			p256dh = excluded.p256dh, auth = excluded.auth, platform = excluded.platform, label = excluded.label,
			session_id = excluded.session_id, token_id = excluded.token_id, vapid_key = excluded.vapid_key, failures = 0, last_error = '',
			created_at = case when rk_push_subscriptions.user_id = excluded.user_id then rk_push_subscriptions.created_at else now() end,
			last_used_at = case when rk_push_subscriptions.user_id = excluded.user_id then rk_push_subscriptions.last_used_at end
		returning `+pushCols,
		newPushID(), sub.Org, sub.User, sub.Kind, sub.Endpoint, hash, sub.P256dh, sub.Auth, sub.Platform, sub.Label, nullStr(sub.Session), nullID(sub.TokenID), sub.VAPIDKey)
	if err != nil {
		return out, false, 0, err
	}
	out = pushRow(res.Rows[0])
	if _, err := tx.Exec(ctx, `delete from rk_push_subscriptions where id in (select id from rk_push_subscriptions
		where org_id = $1 and user_id = $2 and id <> $3 order by coalesce(last_used_at, created_at) desc, id offset $4)`,
		sub.Org, sub.User, out.ID, MaxPushDevices-1); err != nil {
		return out, false, 0, err
	}
	return out, created, moved, tx.Commit(ctx)
}

// ListPushSubscriptions is a member's devices in an org, newest first.
func ListPushSubscriptions(ctx context.Context, q pg.Querier, org string, user int64) ([]PushSubscription, error) {
	res, err := q.Query(ctx, "select "+pushCols+" from rk_push_subscriptions where org_id = $1 and user_id = $2 order by created_at desc, id limit $3",
		org, user, MaxPushDevices)
	if err != nil {
		return nil, err
	}
	out := make([]PushSubscription, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, pushRow(r))
	}
	return out, nil
}

// deliverable is the condition on rk_push_subscriptions p of a device a push goes to now ($3 = now - PushWebGrace,
// $4 = now - PushCredentialGrace, $5 the transports that are on, $6 the current VAPID KeyID): its credential not
// expired past its grace, its transport on, and a Web Push subscription made with the current key.
const deliverable = `p.kind = any($5) and (p.kind <> 'webpush' or p.vapid_key = $6)
	and (exists (select 1 from rk_sessions s where s.id = p.session_id
	    and s.expires_at > case when p.kind = 'webpush' then $3::timestamptz else $4::timestamptz end)
	  or exists (select 1 from rk_tokens t where t.id = p.token_id
	    and (t.expires_at is null or t.expires_at > case when p.kind = 'webpush' then $3::timestamptz else $4::timestamptz end)))`

// DeliverablePushSubscriptions is a member's devices a push goes to now (deliverable).
func DeliverablePushSubscriptions(ctx context.Context, q pg.Querier, org string, user int64, now time.Time, kinds []string, keyID string) ([]PushSubscription, error) {
	res, err := q.Query(ctx, "select "+pushCols+" from rk_push_subscriptions p where org_id = $1 and user_id = $2 and "+deliverable+
		" order by created_at desc, id limit $7", org, user, now.Add(-PushWebGrace), now.Add(-PushCredentialGrace), pg.Array(kinds), keyID, MaxPushDevices)
	if err != nil {
		return nil, err
	}
	out := make([]PushSubscription, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, pushRow(r))
	}
	return out, nil
}

// HasPushDevice reports whether a member has a deliverable device in an org (a notice_push job is queued only then).
func HasPushDevice(ctx context.Context, q pg.Querier, org string, user int64, now time.Time, kinds []string, keyID string) (bool, error) {
	res, err := q.Query(ctx, "select exists (select 1 from rk_push_subscriptions p where org_id = $1 and user_id = $2 and "+deliverable+")",
		org, user, now.Add(-PushWebGrace), now.Add(-PushCredentialGrace), pg.Array(kinds), keyID)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	b, _ := res.Rows[0][0].(bool)
	return b, nil
}

// DeleteStalePush removes a member's Web Push subscriptions made with another VAPID key: they can never be sent to.
func DeleteStalePush(ctx context.Context, q pg.Querier, org string, user int64, keyID string) (int64, error) {
	if keyID == "" {
		return 0, nil
	}
	res, err := q.Exec(ctx, "delete from rk_push_subscriptions where org_id = $1 and user_id = $2 and kind = 'webpush' and vapid_key <> $3", org, user, keyID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// PushCheck is what CheckPushEndpoint found.
type PushCheck struct {
	Mine   bool             // the caller holds it, made with the current key
	Stale  bool             // the caller held it under another VAPID key: removed, the browser must subscribe again
	Others map[string]int64 // per org, the rows of other people for the same browser that were removed (a shared browser)
}

// CheckPushEndpoint answers whether this browser's endpoint (or token) is the member's in the org. Holding the
// endpoint proves the caller uses that browser now, so other people's rows for it, in every organisation, are
// removed: the previous person's notices stop at the next person's sign-in, even when that person's session
// expired without signing out and the next one works in another organisation (re-review 18.14b N4). A row of the
// member's made with another VAPID key is removed and reported stale. When it is the member's and session or token
// is set, it is tied to that credential.
func CheckPushEndpoint(ctx context.Context, db *pg.Pool, org string, user int64, endpoint, keyID, session string, token int64) (PushCheck, error) {
	out := PushCheck{Others: map[string]int64{}}
	hash := PushKeyHash(endpoint)
	// across organisations: no org scope for this one statement, bounded by the endpoint's hash
	res, err := db.Query(pg.WithOrg(ctx, ""), "delete from rk_push_subscriptions where key_hash = $1 and user_id <> $2 returning org_id", hash, user)
	if err != nil {
		return out, err
	}
	for _, r := range res.Rows {
		out.Others[str(r[0])]++
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	del, err := tx.Exec(ctx, `delete from rk_push_subscriptions where org_id = $1 and user_id = $2 and key_hash = $3 and kind = 'webpush'
		and $4::text <> '' and vapid_key <> $4::text`, org, user, hash, keyID)
	if err != nil {
		return out, err
	}
	out.Stale = del.RowsAffected() > 0
	if session != "" || token != 0 {
		// a token takes over only a device already tied to a token: a browser session's device never moves to a
		// token that may not expire (re-review N6)
		if _, err := tx.Exec(ctx, `update rk_push_subscriptions set session_id = $4, token_id = $5
			where org_id = $1 and user_id = $2 and key_hash = $3 and ($5::bigint is null or session_id is null)`,
			org, user, hash, nullStr(session), nullID(token)); err != nil {
			return out, err
		}
	}
	mine, err := tx.Query(ctx, "select 1 from rk_push_subscriptions where org_id = $1 and user_id = $2 and key_hash = $3", org, user, hash)
	if err != nil {
		return out, err
	}
	out.Mine = len(mine.Rows) > 0
	return out, tx.Commit(ctx)
}

// DeletePushForUser removes a person's devices (a new password: every credential generation before it ends); under
// row-level security only those of the org the context is set to.
func DeletePushForUser(ctx context.Context, q pg.Querier, user int64) error {
	_, err := q.Exec(ctx, "delete from rk_push_subscriptions where user_id = $1", user)
	return err
}

// DeletePushSubscription removes one of a member's devices by id; false when it is not theirs.
func DeletePushSubscription(ctx context.Context, q pg.Querier, org string, user int64, id string) (bool, error) {
	res, err := q.Exec(ctx, "delete from rk_push_subscriptions where org_id = $1 and user_id = $2 and id = $3", org, user, id)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() > 0, nil
}

// DeletePushEndpoint removes a member's device by its endpoint or token; it returns the ids removed.
func DeletePushEndpoint(ctx context.Context, q pg.Querier, org string, user int64, endpoint string) ([]string, error) {
	res, err := q.Query(ctx, "delete from rk_push_subscriptions where org_id = $1 and user_id = $2 and key_hash = $3 returning id",
		org, user, PushKeyHash(endpoint))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range res.Rows {
		ids = append(ids, str(r[0]))
	}
	return ids, nil
}

// PushDelivered records a successful delivery.
func PushDelivered(ctx context.Context, q pg.Querier, id string, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_push_subscriptions set last_used_at = $2, failures = 0, last_error = '' where id = $1", id, at)
	return err
}

// PushGone deletes a subscription the push service no longer knows.
func PushGone(ctx context.Context, q pg.Querier, id string) error {
	_, err := q.Exec(ctx, "delete from rk_push_subscriptions where id = $1", id)
	return err
}

// PushRefused counts a refused delivery and deletes the subscription at PushRemoveAfter in a row; removed says so.
func PushRefused(ctx context.Context, q pg.Querier, id, why string) (removed bool, err error) {
	if len(why) > 200 {
		why = why[:200]
	}
	res, err := q.Query(ctx, "update rk_push_subscriptions set failures = failures + 1, last_error = $2 where id = $1 returning failures", id, why)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	n, _ := res.Rows[0][0].(int64)
	if int(n) < PushRemoveAfter {
		return false, nil
	}
	return true, PushGone(ctx, q, id)
}

// CountPushSubscriptions counts an org's devices (every org with "").
func CountPushSubscriptions(ctx context.Context, q pg.Querier, org string) (int64, error) {
	res, err := q.Query(ctx, "select count(*) from rk_push_subscriptions where $1 = '' or org_id = $1", org)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	n, _ := res.Rows[0][0].(int64)
	return n, nil
}

// OwnsPushEndpoint reports whether a member already holds this endpoint or token in the org.
func OwnsPushEndpoint(ctx context.Context, q pg.Querier, org string, user int64, endpoint string) (bool, error) {
	res, err := q.Query(ctx, "select exists (select 1 from rk_push_subscriptions where org_id = $1 and user_id = $2 and key_hash = $3)",
		org, user, PushKeyHash(endpoint))
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	b, _ := res.Rows[0][0].(bool)
	return b, nil
}
