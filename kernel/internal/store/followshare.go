package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Follows, tags and shares (contract 0151 §1): per-record side tables keyed by the record's current name.

// ---- follows

// Follow adds user as a follower of the record; it reports whether a row was added.
func Follow(ctx context.Context, q pg.Querier, org, model, record string, user int64, at time.Time) (bool, error) {
	res, err := q.Query(ctx, `insert into rk_follows (org_id, model, record, user_id, created_at) values ($1, $2, $3, $4, $5)
		on conflict do nothing returning user_id`, org, model, record, user, at)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// Unfollow removes user from the record's followers.
func Unfollow(ctx context.Context, q pg.Querier, org, model, record string, user int64) error {
	_, err := q.Exec(ctx, "delete from rk_follows where org_id = $1 and model = $2 and record = $3 and user_id = $4", org, model, record, user)
	return err
}

// Followers lists the user ids following the record, in the order they followed.
func Followers(ctx context.Context, q pg.Querier, org, model, record string) ([]int64, error) {
	res, err := q.Query(ctx, "select user_id from rk_follows where org_id = $1 and model = $2 and record = $3 order by created_at, user_id", org, model, record)
	if err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, toInt(r[0]))
	}
	return out, nil
}

// ---- tags

// RecordTags lists a record's tags, sorted.
func RecordTags(ctx context.Context, q pg.Querier, org, model, record string) ([]string, error) {
	res, err := q.Query(ctx, "select tag from rk_record_tags where org_id = $1 and model = $2 and record = $3 order by tag", org, model, record)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}

// TagsOf lists the tags of the named records of model, by record name (the list's tags=1).
func TagsOf(ctx context.Context, q pg.Querier, org, model string, records []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(records) == 0 {
		return out, nil
	}
	res, err := q.Query(ctx, "select record, tag from rk_record_tags where org_id = $1 and model = $2 and record = any($3) order by record, tag", org, model, records)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		out[str(r[0])] = append(out[str(r[0])], str(r[1]))
	}
	return out, nil
}

// TaggedRecords is the set of record names of model that carry every tag of tags (the list's tag= filter).
func TaggedRecords(ctx context.Context, q pg.Querier, org, model string, tags []string) (map[string]bool, error) {
	res, err := q.Query(ctx, `select record from rk_record_tags where org_id = $1 and model = $2 and tag = any($3)
		group by record having count(distinct tag) = $4`, org, model, tags, len(tags))
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(res.Rows))
	for _, r := range res.Rows {
		out[str(r[0])] = true
	}
	return out, nil
}

// SetRecordTags makes the record's tags exactly tags and returns those added and removed.
func SetRecordTags(ctx context.Context, q pg.Querier, org, model, record string, tags []string, by string, at time.Time) (added, removed []string, err error) {
	cur, err := RecordTags(ctx, q, org, model, record)
	if err != nil {
		return nil, nil, err
	}
	want := map[string]bool{}
	for _, t := range tags {
		want[t] = true
	}
	have := map[string]bool{}
	for _, t := range cur {
		have[t] = true
		if !want[t] {
			removed = append(removed, t)
		}
	}
	for _, t := range tags {
		if !have[t] {
			added = append(added, t)
		}
	}
	if len(removed) > 0 {
		if _, err := q.Exec(ctx, "delete from rk_record_tags where org_id = $1 and model = $2 and record = $3 and tag = any($4)", org, model, record, removed); err != nil {
			return nil, nil, err
		}
	}
	for _, t := range added {
		if _, err := q.Exec(ctx, `insert into rk_record_tags (org_id, model, record, tag, created_by, created_at) values ($1, $2, $3, $4, $5, $6)
			on conflict do nothing`, org, model, record, t, by, at); err != nil {
			return nil, nil, err
		}
	}
	return added, removed, nil
}

// OrgTagCount counts the organisation's distinct tags.
func OrgTagCount(ctx context.Context, q pg.Querier, org string) (int64, error) {
	res, err := q.Query(ctx, "select count(distinct tag) from rk_record_tags where org_id = $1", org)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// OrgTagExists reports which of tags the organisation already uses.
func OrgTagExists(ctx context.Context, q pg.Querier, org string, tags []string) (map[string]bool, error) {
	res, err := q.Query(ctx, "select distinct tag from rk_record_tags where org_id = $1 and tag = any($2)", org, tags)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range res.Rows {
		out[str(r[0])] = true
	}
	return out, nil
}

// OrgTags lists the organisation's tags on models, most used first, then by name, at most limit; prefix narrows them
// to tags containing it.
func OrgTags(ctx context.Context, q pg.Querier, org string, models []string, contains string, limit int) ([]string, error) {
	res, err := q.Query(ctx, `select tag from rk_record_tags where org_id = $1 and model = any($2) and ($3 = '' or strpos(tag, $3) > 0)
		group by tag order by count(*) desc, tag limit $4`, org, models, strings.ToLower(contains), limit)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}

// ---- shares

// Share is one row of rk_shares (contract 0151 §1).
type Share struct {
	ID, Org, Model, Record string
	User                   int64
	Access                 string // read | write
	SharedBy               string
	CreatedAt              time.Time
	RevokedAt              *time.Time
	RevokedBy              string
	Seq                    int64
}

const shareCols = "id, org_id, model, record, user_id, access, shared_by, created_at, revoked_at, revoked_by, seq"

// NewShareID is shr_<random>.
func NewShareID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "shr_" + hex.EncodeToString(b)
}

func scanShares(res *pg.Result) []Share {
	out := make([]Share, 0, len(res.Rows))
	for _, r := range res.Rows {
		s := Share{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Record: str(r[3]), User: toInt(r[4]), Access: str(r[5]), SharedBy: str(r[6]),
			RevokedBy: str(r[9]), Seq: toInt(r[10])}
		s.CreatedAt, _ = r[7].(time.Time)
		if t, ok := r[8].(time.Time); ok {
			s.RevokedAt = &t
		}
		out = append(out, s)
	}
	return out
}

// LiveShares lists a record's live shares, oldest first.
func LiveShares(ctx context.Context, q pg.Querier, org, model, record string) ([]Share, error) {
	res, err := q.Query(ctx, "select "+shareCols+" from rk_shares where org_id = $1 and model = $2 and record = $3 and revoked_at is null order by seq",
		org, model, record)
	if err != nil {
		return nil, err
	}
	return scanShares(res), nil
}

// GetShare returns share id of the record, locked for update.
func GetShare(ctx context.Context, q pg.Querier, org, model, record, id string) (*Share, error) {
	res, err := q.Query(ctx, "select "+shareCols+" from rk_shares where org_id = $1 and model = $2 and record = $3 and id = $4 for update", org, model, record, id)
	if err != nil {
		return nil, err
	}
	l := scanShares(res)
	if len(l) == 0 {
		return nil, ErrNotFound
	}
	return &l[0], nil
}

// ShareAccess is the access of the live share of the record to the member with e-mail address email ("" when none).
// Only a member of the organisation who is a person (not an integration key's service user) has one.
func ShareAccess(ctx context.Context, q pg.Querier, org, model, record, email string) (string, error) {
	res, err := q.Query(ctx, `select s.access from rk_shares s join rk_users u on u.id = s.user_id
		join rk_members m on m.org_id = s.org_id and m.user_id = s.user_id
		where s.org_id = $1 and s.model = $2 and s.record = $3 and s.revoked_at is null and u.email = $4 and not u.service`,
		org, model, record, strings.ToLower(email))
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	return str(res.Rows[0][0]), nil
}

// UserShareAccess is ShareAccess for a member by user id.
func UserShareAccess(ctx context.Context, q pg.Querier, org, model, record string, user int64) (string, error) {
	res, err := q.Query(ctx, "select access from rk_shares where org_id = $1 and model = $2 and record = $3 and user_id = $4 and revoked_at is null",
		org, model, record, user)
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	return str(res.Rows[0][0]), nil
}

// PutShare writes a live share of the record to s.User, or changes the access of the one they have. It fills s from
// the stored row; created is true for a new row, changed when an existing row's access changed.
func PutShare(ctx context.Context, q pg.Querier, s *Share) (created, changed bool, err error) {
	if s.ID == "" {
		s.ID = NewShareID()
	}
	res, err := q.Query(ctx, `insert into rk_shares (id, org_id, model, record, user_id, access, shared_by, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8)
		on conflict (org_id, model, record, user_id) where revoked_at is null do nothing returning seq`,
		s.ID, s.Org, s.Model, s.Record, s.User, s.Access, s.SharedBy, s.CreatedAt)
	if err != nil {
		return false, false, err
	}
	if len(res.Rows) == 1 {
		s.Seq = toInt(res.Rows[0][0])
		return true, false, nil
	}
	cur, err := q.Query(ctx, "select "+shareCols+" from rk_shares where org_id = $1 and model = $2 and record = $3 and user_id = $4 and revoked_at is null for update",
		s.Org, s.Model, s.Record, s.User)
	if err != nil {
		return false, false, err
	}
	l := scanShares(cur)
	if len(l) == 0 { // revoked between the two statements: the caller's transaction retries
		return false, false, ErrNotFound
	}
	access := s.Access
	*s = l[0]
	if s.Access == access {
		return false, false, nil
	}
	if _, err := q.Exec(ctx, "update rk_shares set access = $2 where id = $1", s.ID, access); err != nil {
		return false, false, err
	}
	s.Access = access
	return false, true, nil
}

// RevokeShare marks a live share revoked.
func RevokeShare(ctx context.Context, q pg.Querier, org, id, by string, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_shares set revoked_at = $3, revoked_by = $4 where org_id = $1 and id = $2 and revoked_at is null", org, id, at, by)
	return err
}

// SharedWith is a page of the live shares to user, newest first; more is true when another page follows.
func SharedWith(ctx context.Context, q pg.Querier, org string, user int64, limit, offset int) ([]Share, bool, error) {
	res, err := q.Query(ctx, "select "+shareCols+" from rk_shares where org_id = $1 and user_id = $2 and revoked_at is null order by seq desc limit $3 offset $4",
		org, user, limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	l := scanShares(res)
	more := false
	if len(l) > limit {
		l, more = l[:limit], true
	}
	return l, more, nil
}

// ---- the record's lifecycle (contract 0151 §1)

// followShareTables are the side tables of 0151 that a rename moves and a delete removes (revoked shares go too: the
// record is gone, and a record created again under the name starts without them).
var followShareTables = []string{"rk_follows", "rk_record_tags", "rk_shares"}

// RenameRecordFollowShare moves a record's follows, tags and shares to its new name (a submit or a rename).
func RenameRecordFollowShare(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	for _, t := range followShareTables {
		if _, err := q.Exec(ctx, "update "+t+" set record = $4 where org_id = $1 and model = $2 and record = $3", org, model, from, to); err != nil {
			return err
		}
	}
	return nil
}

// MergeRecordFollowShare joins a merged record's follows, tags and shares into the target's: a follower or tag the
// target already has is dropped, and a live share to someone who already has one on the target is revoked by the
// system (the target's stays); the rest move.
func MergeRecordFollowShare(ctx context.Context, q pg.Querier, org, model, from, to string, at time.Time) error {
	if _, err := q.Exec(ctx, `delete from rk_follows s where s.org_id = $1 and s.model = $2 and s.record = $3
		and exists (select 1 from rk_follows t where t.org_id = $1 and t.model = $2 and t.record = $4 and t.user_id = s.user_id)`, org, model, from, to); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `delete from rk_record_tags s where s.org_id = $1 and s.model = $2 and s.record = $3
		and exists (select 1 from rk_record_tags t where t.org_id = $1 and t.model = $2 and t.record = $4 and t.tag = s.tag)`, org, model, from, to); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `update rk_shares s set revoked_at = $5, revoked_by = 'system' where s.org_id = $1 and s.model = $2 and s.record = $3
		and s.revoked_at is null and exists (select 1 from rk_shares t where t.org_id = $1 and t.model = $2 and t.record = $4
		and t.user_id = s.user_id and t.revoked_at is null)`, org, model, from, to, at); err != nil {
		return err
	}
	return RenameRecordFollowShare(ctx, q, org, model, from, to)
}

// DeleteRecordFollowShare removes a record's follows, tags and shares (the record is deleted).
func DeleteRecordFollowShare(ctx context.Context, q pg.Querier, org, model, record string) error {
	for _, t := range followShareTables {
		if _, err := q.Exec(ctx, "delete from "+t+" where org_id = $1 and model = $2 and record = $3", org, model, record); err != nil {
			return err
		}
	}
	return nil
}

// MemberLeftFollowShare ends a leaving member's follows and live shares in org (contract 0151 §2, §4.1).
func MemberLeftFollowShare(ctx context.Context, q pg.Querier, org string, user int64, at time.Time) error {
	if _, err := q.Exec(ctx, "delete from rk_follows where org_id = $1 and user_id = $2", org, user); err != nil {
		return err
	}
	_, err := q.Exec(ctx, "update rk_shares set revoked_at = $3, revoked_by = 'system' where org_id = $1 and user_id = $2 and revoked_at is null", org, user, at)
	return err
}
