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
}

// PushCredentialGrace is how long a device keeps receiving after the session or token it is tied to expired
// (contract 0098 §2): opening the app within it re-attaches the device to the new session.
const PushCredentialGrace = 30 * 24 * time.Hour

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
	res, err = tx.Query(ctx, `insert into rk_push_subscriptions (id, org_id, user_id, kind, endpoint, key_hash, p256dh, auth, platform, label, session_id, token_id)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		on conflict (org_id, key_hash) do update set user_id = excluded.user_id, kind = excluded.kind, endpoint = excluded.endpoint,
			p256dh = excluded.p256dh, auth = excluded.auth, platform = excluded.platform, label = excluded.label,
			session_id = excluded.session_id, token_id = excluded.token_id, failures = 0, last_error = '',
			created_at = case when rk_push_subscriptions.user_id = excluded.user_id then rk_push_subscriptions.created_at else now() end,
			last_used_at = case when rk_push_subscriptions.user_id = excluded.user_id then rk_push_subscriptions.last_used_at end
		returning `+pushCols,
		newPushID(), sub.Org, sub.User, sub.Kind, sub.Endpoint, hash, sub.P256dh, sub.Auth, sub.Platform, sub.Label, nullStr(sub.Session), nullID(sub.TokenID))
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

// DeliverablePushSubscriptions is a member's devices a push goes to now: those whose session or token has not been
// expired for longer than PushCredentialGrace.
func DeliverablePushSubscriptions(ctx context.Context, q pg.Querier, org string, user int64, now time.Time) ([]PushSubscription, error) {
	res, err := q.Query(ctx, "select "+pushCols+` from rk_push_subscriptions p where org_id = $1 and user_id = $2
		and (exists (select 1 from rk_sessions s where s.id = p.session_id and s.expires_at > $3)
		  or exists (select 1 from rk_tokens t where t.id = p.token_id and (t.expires_at is null or t.expires_at > $3)))
		order by created_at desc, id limit $4`, org, user, now.Add(-PushCredentialGrace), MaxPushDevices)
	if err != nil {
		return nil, err
	}
	out := make([]PushSubscription, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, pushRow(r))
	}
	return out, nil
}

// HasPushDevice reports whether a member has any device in an org (a notice_push job is queued only then).
func HasPushDevice(ctx context.Context, q pg.Querier, org string, user int64) (bool, error) {
	res, err := q.Query(ctx, "select exists (select 1 from rk_push_subscriptions where org_id = $1 and user_id = $2)", org, user)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	b, _ := res.Rows[0][0].(bool)
	return b, nil
}

// TouchPushEndpoint reports whether a member holds this endpoint or token in the org and, when so, ties it to the
// caller's credential now (the browser re-attaches its subscription when the app opens).
func TouchPushEndpoint(ctx context.Context, q pg.Querier, org string, user int64, endpoint, session string, token int64) (bool, error) {
	res, err := q.Query(ctx, `update rk_push_subscriptions set session_id = $4, token_id = $5
		where org_id = $1 and user_id = $2 and key_hash = $3 returning id`, org, user, PushKeyHash(endpoint), nullStr(session), nullID(token))
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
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
