package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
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
	RID        string // the record's incarnation (r_<model>._rid, contract 0103 §7); "" until the backfill reaches it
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

const commentCols = "id, org_id, model, record, author, author_kind, body, mentions, created_at, edited_at, deleted, deleted_by, seq, notified, coalesce(rid::text, '')"

// NewCommentID is cmt_<random>.
func NewCommentID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "cmt_" + hex.EncodeToString(b)
}

func scanComment(r []any) Comment {
	c := Comment{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Record: str(r[3]), Author: str(r[4]), AuthorKind: str(r[5]),
		Body: str(r[6]), Mentions: int64s(r[7]), Deleted: r[10] == true, DeletedBy: str(r[11]), Seq: toInt(r[12]), Notified: int64s(r[13]), RID: str(r[14])}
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
	res, err := q.Query(ctx, `insert into rk_comments (id, org_id, model, record, author, author_kind, body, mentions, created_at, rid)
		values ($1, $2, $3, $4, $5, $6, $7, ($8::text[])::bigint[], $9, nullif($10, '')::uuid) returning seq`,
		c.ID, c.Org, c.Model, c.Record, c.Author, c.AuthorKind, c.Body, idArray(c.Mentions), c.CreatedAt, c.RID)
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
// set, and the id of the next older page ("" at the end). The record is its incarnation rid (contract 0103 §7): the
// comments with that rid, and those the backfill has not reached yet by name (rid "" lists by name only). Each branch
// is an ordered scan of its own index, merged, so the plan never sorts a record's whole thread.
func ListComments(ctx context.Context, q pg.Querier, org, model, record, rid string, limit int, before string) ([]Comment, string, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var cursor int64 = -1
	if before != "" {
		res, err := q.Query(ctx, `select seq from rk_comments where org_id = $1 and model = $2 and record = $3 and id = $4`, org, model, record, before)
		if err != nil {
			return nil, "", err
		}
		if len(res.Rows) == 0 {
			return []Comment{}, "", nil
		}
		cursor = toInt(res.Rows[0][0])
	}
	byName := "select " + commentCols + ` from rk_comments where org_id = $1 and model = $2 and record = $3 and rid is null
		and ($4 < 0 or seq < $4) order by seq desc limit $5`
	var res *pg.Result
	var err error
	if rid == "" {
		res, err = q.Query(ctx, byName, org, model, record, cursor, limit+1)
	} else {
		byRID := "select " + commentCols + ` from rk_comments where org_id = $1 and rid = $6::uuid and model = $2
		and ($4 < 0 or seq < $4) order by seq desc limit $5`
		res, err = q.Query(ctx, "("+byRID+") union all ("+byName+") order by 13 desc limit $5", org, model, record, cursor, limit+1, rid)
	}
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

// commentRIDLock is the transaction advisory lock key of the comment uid backfill (same seed as the record tables').
const commentRIDLock = "rk_rid_backfill|rk_comments"

// commentRIDTodo reports whether a comment still has no record uid (the partial index rk_comments_norid_idx makes it
// one index probe), every org's rows.
func commentRIDTodo(ctx context.Context, q pg.Querier) (bool, error) {
	r, err := q.Query(ctx, "select 1 from rk_comments where rid is null limit 1")
	return err == nil && len(r.Rows) > 0, err
}

// backfillCommentRIDs gives comments written before their record had a uid the uid of that record (contract 0103 §7),
// the pattern of the record tables' backfill (0101 §1a): one connection, batches of ridBackfillBatch rows in short
// transactions that clear the row-level org first and take the comment backfill's transaction advisory lock (skipped
// while another runner holds it), rows writers hold skipped. Exact by name: a delete removes a record's comments, so
// a comment's name is its live record's. Only comments whose record already has a uid are taken; the others wait for
// the record table's backfill (they list by name meanwhile). It never changes BackfillRIDs' done.
func backfillCommentRIDs(ctx context.Context, c ridConn, deadline time.Time) (filled int64, err error) {
	var models []string
	if err := ridTx(ctx, c, "", ridNoLock, func(tx *pg.Tx) error {
		r, err := tx.Query(ctx, `select distinct model from rk_comments where rid is null`)
		if err != nil {
			return err
		}
		for _, row := range r.Rows {
			models = append(models, str(row[0]))
		}
		return nil
	}); err != nil {
		return 0, err
	}
	for _, model := range models {
		t := TableName(model)
		for !time.Now().After(deadline) && ctx.Err() == nil {
			var n int64
			err := ridTx(ctx, c, "", ridNoLock, func(tx *pg.Tx) error {
				got, err := tx.Query(ctx, "select pg_try_advisory_xact_lock(hashtextextended($1, $2)), to_regclass($3) is not null", commentRIDLock, ridLockSeed, t)
				if err != nil {
					return err
				}
				if got.Rows[0][0] != true {
					return errRIDBusy
				}
				if got.Rows[0][1] != true { // the model's table is gone: nothing to take the uid from
					return nil
				}
				tn := pg.QuoteIdent(t)
				res, err := tx.Exec(ctx, fmt.Sprintf(`update rk_comments c set rid = r._rid from %s r
					where c.ctid in (select c2.ctid from rk_comments c2 join %s r2 on r2.org_id = c2.org_id and r2.name = c2.record and r2._rid is not null
						where c2.model = $1 and c2.rid is null limit %d for update of c2 skip locked)
					and c.model = $1 and r.org_id = c.org_id and r.name = c.record and r._rid is not null`, tn, tn, ridBackfillBatch), model)
				if err == nil {
					n = res.RowsAffected()
				}
				return err
			})
			if errors.Is(err, errRIDBusy) {
				return filled, nil // another runner fills them; a later run finds what is left
			}
			if err != nil {
				return filled, err
			}
			filled += n
			if n < ridBackfillBatch {
				break
			}
		}
	}
	return filled, ctx.Err()
}
