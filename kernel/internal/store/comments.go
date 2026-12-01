package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Comment is one row of rk_comments (contract 0103 §1).
type Comment struct {
	ID         string
	Org        string
	Model      string
	Record     string
	Author     string // the actor id: an e-mail, or "system"
	AuthorKind string // user | assistant | system
	Body       string
	Mentions   []int64
	Notified   []int64 // every member ever told about the comment; only grows (contract 0103 §5)
	CreatedAt  time.Time
	EditedAt   *time.Time
	Deleted    bool
	DeletedBy  string
	Seq        int64
}

const commentCols = "id, org_id, model, record, author, author_kind, body, mentions, created_at, edited_at, deleted, deleted_by, seq, notified"

// NewCommentID is cmt_<random>.
func NewCommentID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "cmt_" + hex.EncodeToString(b)
}

func scanComment(r []any) Comment {
	c := Comment{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Record: str(r[3]), Author: str(r[4]), AuthorKind: str(r[5]),
		Body: str(r[6]), Mentions: int64s(r[7]), Deleted: r[10] == true, DeletedBy: str(r[11]), Seq: toInt(r[12]), Notified: int64s(r[13])}
	c.CreatedAt, _ = r[8].(time.Time)
	if t, ok := r[9].(time.Time); ok {
		c.EditedAt = &t
	}
	return c
}

// int64s reads a bigint[] column.
func int64s(v any) []int64 {
	out := []int64{}
	if l, ok := v.([]any); ok {
		for _, x := range l {
			out = append(out, toInt(x))
		}
	}
	return out
}

// idArray is ids as a text[] argument (cast to bigint[] in SQL).
func idArray(ids []int64) pg.Array {
	out := pg.Array{}
	for _, id := range ids {
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out
}

// InsertComment writes a new comment; it fills ID, CreatedAt and Seq.
func InsertComment(ctx context.Context, q pg.Querier, c *Comment) error {
	if c.ID == "" {
		c.ID = NewCommentID()
	}
	res, err := q.Query(ctx, `insert into rk_comments (id, org_id, model, record, author, author_kind, body, mentions, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, ($8::text[])::bigint[], $9) returning seq`,
		c.ID, c.Org, c.Model, c.Record, c.Author, c.AuthorKind, c.Body, idArray(c.Mentions), c.CreatedAt)
	if err != nil {
		return err
	}
	c.Seq = toInt(res.Rows[0][0])
	return nil
}

// GetComment returns the comment id of the record (model, record), locked for update when lock is set.
func GetComment(ctx context.Context, q pg.Querier, org, model, record, id string, lock bool) (*Comment, error) {
	sql := "select " + commentCols + " from rk_comments where org_id = $1 and model = $2 and record = $3 and id = $4"
	if lock {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, model, record, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	c := scanComment(res.Rows[0])
	return &c, nil
}

// ListComments returns a record's newest comments (tombstones included), older than the comment before when it is
// set, and the id of the next older page ("" at the end).
func ListComments(ctx context.Context, q pg.Querier, org, model, record string, limit int, before string) ([]Comment, string, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	res, err := q.Query(ctx, "select "+commentCols+` from rk_comments c where org_id = $1 and model = $2 and record = $3
		and ($4 = '' or seq < (select b.seq from rk_comments b where b.org_id = $1 and b.model = $2 and b.record = $3 and b.id = $4))
		order by seq desc limit $5`, org, model, record, before, limit+1)
	if err != nil {
		return nil, "", err
	}
	out := make([]Comment, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanComment(r))
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	return out, next, nil
}

// EditComment replaces a comment's body and mentions and stamps edited_at.
func EditComment(ctx context.Context, q pg.Querier, org, id, body string, mentions []int64, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_comments set body = $3, mentions = ($4::text[])::bigint[], edited_at = $5 where org_id = $1 and id = $2",
		org, id, body, idArray(mentions), at)
	return err
}

// TombstoneComment empties a comment and marks it deleted; its mentions stay (they count towards the mention rate).
func TombstoneComment(ctx context.Context, q pg.Querier, org, id, by string, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_comments set body = '', deleted = true, deleted_at = $3, deleted_by = $4 where org_id = $1 and id = $2",
		org, id, at, by)
	return err
}

// RenameRecordComments moves a record's comments to its new name (submit names a DRAFT-xxxxx record).
func RenameRecordComments(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	_, err := q.Exec(ctx, "update rk_comments set record = $4 where org_id = $1 and model = $2 and record = $3", org, model, from, to)
	return err
}

// DeleteRecordComments removes every comment of a record, tombstones included (the record is deleted).
func DeleteRecordComments(ctx context.Context, q pg.Querier, org, model, record string) error {
	_, err := q.Exec(ctx, "delete from rk_comments where org_id = $1 and model = $2 and record = $3", org, model, record)
	return err
}

// SetCommentNotified stores the members told about a comment (the caller passes the grown set).
func SetCommentNotified(ctx context.Context, q pg.Querier, org, id string, notified []int64) error {
	_, err := q.Exec(ctx, "update rk_comments set notified = ($3::text[])::bigint[] where org_id = $1 and id = $2", org, id, idArray(notified))
	return err
}

// RecordMentionSends writes n rows of the send ledger for an author at at (one per mention notice written).
func RecordMentionSends(ctx context.Context, q pg.Querier, org, author, kind string, n int, at time.Time) error {
	if n <= 0 {
		return nil
	}
	_, err := q.Exec(ctx, "insert into rk_mention_sends (org_id, author, author_kind, at) select $1, $2, $3, $4 from generate_series(1, $5)",
		org, author, kind, at, n)
	return err
}

// MentionSendsSince counts the author's mention notices sent at or after since.
func MentionSendsSince(ctx context.Context, q pg.Querier, org, author string, since time.Time) (int64, error) {
	res, err := q.Query(ctx, "select count(*) from rk_mention_sends where org_id = $1 and author = $2 and at >= $3", org, author, since)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// AssistantMentionSendsSince counts the mention notices the assistant's comments sent in the organisation at or after
// since.
func AssistantMentionSendsSince(ctx context.Context, q pg.Querier, org string, since time.Time) (int64, error) {
	res, err := q.Query(ctx, "select count(*) from rk_mention_sends where org_id = $1 and author_kind = 'assistant' and at >= $2", org, since)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// TryLockMentionRate takes the mention-rate lock of one key (an author, or the organisation's assistant) until the
// transaction ends, if it is free: a transaction-level advisory lock (contract 0040), tried, never waited for. ok is
// false while another unit of work holds it.
func TryLockMentionRate(ctx context.Context, q pg.Querier, org, key string) (bool, error) {
	res, err := q.Query(ctx, "select pg_try_advisory_xact_lock(hashtext($1))", "rk_comments:mentions:"+org+":"+key)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	ok, _ := res.Rows[0][0].(bool)
	return ok, nil
}

// LockRecordKeyShare takes a key-share lock on a record row until the transaction ends: a delete or a rename of the
// row waits for the transaction. found is false when the row does not exist.
func LockRecordKeyShare(ctx context.Context, q pg.Querier, org, model, name string) (found bool, err error) {
	res, err := q.Query(ctx, fmt.Sprintf("select 1 from %s where org_id = $1 and name = $2 for key share", pg.QuoteIdent(TableName(model))), org, name)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}
