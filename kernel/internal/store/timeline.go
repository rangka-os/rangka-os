package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// The record timeline (contract 0105) reads its entries from the tables that already hold them: rk_record_versions,
// rk_comments, rk_approvals, rk_attachments and the caller's own rk_notices. Every source query is one ordered index
// scan of one record incarnation, newest first, with a LIMIT: a huge history costs one bounded read per source and
// page. The engine merges the sources and applies each one's visibility rule.

// Timeline sources, in the order a tie on the time sorts them (a higher source first, newest first).
const (
	TLVersion           = 1
	TLApprovalDecided   = 2
	TLApprovalRequested = 3
	TLComment           = 4
	TLAttachment        = 5
	TLNotice            = 6
)

// TLNumericKey reports whether source src keys its rows by a number (a sequence) rather than a text id.
func TLNumericKey(src int) bool { return src == TLVersion || src == TLComment || src == TLNotice }

// TimelinePos is a position in a record's timeline: entries sort by (At, Src, Key) descending, and a page continues
// strictly below the position. Key is a decimal sequence for TLNumericKey sources, else a text id compared byte-wise.
type TimelinePos struct {
	At  time.Time
	Src int
	Key string
}

// Less reports whether p sorts below q (comes later in the newest-first timeline).
func (p TimelinePos) Less(q TimelinePos) bool {
	if !p.At.Equal(q.At) {
		return p.At.Before(q.At)
	}
	if p.Src != q.Src {
		return p.Src < q.Src
	}
	if TLNumericKey(p.Src) {
		a, _ := strconv.ParseInt(p.Key, 10, 64)
		b, _ := strconv.ParseInt(q.Key, 10, 64)
		return a < b
	}
	return p.Key < q.Key
}

// TimelineRecord is the record incarnation a timeline reads: RID is r_<model>._rid ("" while the 0101 backfill has not
// reached the row), Created the row's created_at (rows of name-keyed sources without a uid count only from then on).
type TimelineRecord struct {
	Org, Model, Name, RID string
	Created               time.Time
}

// LoadTimelineRecord reads the incarnation of model/name in org (ErrNotFound when there is no such row).
func LoadTimelineRecord(ctx context.Context, q pg.Querier, org, model, name string) (*TimelineRecord, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select coalesce(_rid::text, ''), created_at from %s where org_id = $1 and name = $2",
		pg.QuoteIdent(TableName(model))), org, name)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	r := &TimelineRecord{Org: org, Model: model, Name: name, RID: str(res.Rows[0][0])}
	r.Created, _ = res.Rows[0][1].(time.Time)
	return r, nil
}

// tlQuery builds one source's statement. args holds the leading arguments; below appends the position condition for a
// source src whose rows carry the time column at and key column key ("" on the first page). Each branch is
// "<where> and <position>" ordered by (at desc, key desc) with limit n; two branches (a uid one and a by-name one for
// rows from before the uid) are merged with union all, each still an ordered scan of its own index.
type tlQuery struct {
	args []any
}

func (b *tlQuery) arg(v any) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args))
}

// below is the condition "the row sorts below pos" for a row of source src, or "true" without pos. The at <= part
// comes first so the index on (…, at desc) can use it.
func (b *tlQuery) below(pos *TimelinePos, src int, at, key string) string {
	if pos == nil {
		return "true"
	}
	t := b.arg(pos.At)
	switch {
	case src < pos.Src:
		return at + " <= " + t
	case src > pos.Src:
		return at + " < " + t
	}
	var k string
	if TLNumericKey(src) {
		n, _ := strconv.ParseInt(pos.Key, 10, 64)
		k = key + " < " + b.arg(n)
	} else {
		k = key + ` collate "C" < ` + b.arg(pos.Key) + ` collate "C"`
	}
	return fmt.Sprintf("%s <= %s and (%s < %s or %s)", at, t, at, t, k)
}

func tlOrder(at, key string, numeric bool) string {
	if numeric {
		return " order by " + at + " desc, " + key + " desc"
	}
	return " order by " + at + " desc, " + key + ` collate "C" desc`
}

// TimelineVersions returns up to n versions of the record, newest first by (at, id), below pos.
func TimelineVersions(ctx context.Context, q pg.Querier, r *TimelineRecord, pos *TimelinePos, n int) ([]Version, error) {
	if r.RID == "" { // no uid yet: no history (contract 0101 §1a), never another incarnation's by name
		return nil, nil
	}
	b := &tlQuery{args: []any{r.Org, r.RID, r.Model}}
	sql := `select id, at, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes::text, name
		from rk_record_versions where org_id = $1 and rid = $2::uuid and model = $3 and ` + b.below(pos, TLVersion, "at", "id") +
		tlOrder("at", "id", true) + " limit " + b.arg(n)
	res, err := q.Query(ctx, sql, b.args...)
	if err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(res.Rows))
	for _, row := range res.Rows {
		v := Version{ID: toInt(row[0]), Op: str(row[2]), Actor: str(row[3]), ActorKind: str(row[4]), Via: str(row[5]), Flow: str(row[6]),
			RunID: str(row[7]), Hook: str(row[8]), Device: str(row[10]), Changes: []byte(str(row[11])), Name: str(row[12])}
		v.At, _ = row[1].(time.Time)
		if row[9] != nil {
			id := toInt(row[9])
			v.TokenID = &id
		}
		out = append(out, v)
	}
	return out, nil
}

// union merges a uid branch and a by-name branch (rows from before the uid), or returns the by-name one alone when
// the record has no uid yet. Both are already ordered and limited; the outer order and limit pick the newest n.
func (b *tlQuery) union(r *TimelineRecord, byRID, byName, order, limit string) string {
	if r.RID == "" {
		return byName + order + " limit " + limit
	}
	return "select * from ((" + byRID + order + " limit " + limit + ") union all (" + byName + order + " limit " + limit + ")) u" + order + " limit " + limit
}

// TimelineComments returns up to n comments of the record (tombstones included), newest first by (created_at, seq).
func TimelineComments(ctx context.Context, q pg.Querier, r *TimelineRecord, pos *TimelinePos, n int) ([]Comment, error) {
	b := &tlQuery{args: []any{r.Org, r.Model, r.Name}}
	below := b.below(pos, TLComment, "created_at", "seq")
	lim := b.arg(n)
	byName := "select " + commentCols + ` from rk_comments where org_id = $1 and model = $2 and record = $3 and rid is null and ` + below
	byRID := ""
	if r.RID != "" {
		byRID = "select " + commentCols + ` from rk_comments where org_id = $1 and rid = ` + b.arg(r.RID) + `::uuid and model = $2 and ` + below
	}
	res, err := q.Query(ctx, b.union(r, byRID, byName, tlOrder("created_at", "seq", true), lim), b.args...)
	if err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(res.Rows))
	for _, row := range res.Rows {
		out = append(out, scanComment(row))
	}
	return out, nil
}

// TimelineApprovals returns up to n document approvals of the record (never flow approvals), newest first by the
// request time (decided false) or by the decision time, decided ones only (decided true).
func TimelineApprovals(ctx context.Context, q pg.Querier, r *TimelineRecord, decided bool, pos *TimelinePos, n int) ([]Approval, error) {
	at, src, extra := "requested_at", TLApprovalRequested, ""
	if decided {
		at, src, extra = "decided_at", TLApprovalDecided, " and decided_at is not null and state in ('approved', 'rejected')"
	}
	b := &tlQuery{args: []any{r.Org, r.Model, r.Name, r.Created}}
	below := b.below(pos, src, at, "id")
	lim := b.arg(n)
	// a request from before the uid counts from the record's creation on: an earlier record of the name is another one
	byName := "select " + approvalCols + ` from rk_approvals where org_id = $1 and model = $2 and name = $3 and rid is null
		and requested_at >= $4` + extra + " and " + below
	byRID := ""
	if r.RID != "" {
		byRID = "select " + approvalCols + ` from rk_approvals where org_id = $1 and rid = ` + b.arg(r.RID) + `::uuid and model = $2` + extra + " and " + below
	}
	res, err := q.Query(ctx, b.union(r, byRID, byName, tlOrder(at, "id", false), lim), b.args...)
	if err != nil {
		return nil, err
	}
	out := make([]Approval, 0, len(res.Rows))
	for _, row := range res.Rows {
		out = append(out, scanApproval(row))
	}
	return out, nil
}

// TimelineAttachments returns up to n files attached to the record, newest first by (created_at, id).
func TimelineAttachments(ctx context.Context, q pg.Querier, r *TimelineRecord, pos *TimelinePos, n int) ([]Attachment, error) {
	b := &tlQuery{args: []any{r.Org, r.Model, r.Name, r.Created}}
	below := b.below(pos, TLAttachment, "created_at", "id")
	lim := b.arg(n)
	byName := "select " + attCols + ` from rk_attachments where org_id = $1 and model = $2 and record = $3 and rid is null
		and created_at >= $4 and ` + below
	byRID := ""
	if r.RID != "" {
		byRID = "select " + attCols + ` from rk_attachments where org_id = $1 and rid = ` + b.arg(r.RID) + `::uuid and model = $2 and ` + below
	}
	res, err := q.Query(ctx, b.union(r, byRID, byName, tlOrder("created_at", "id", false), lim), b.args...)
	if err != nil {
		return nil, err
	}
	return attachments(res.Rows), nil
}

// TimelineNotice is one of the caller's own notices about a record, with the state of the mail the kernel sent them
// for it: "" (none), queued, sent or failed.
type TimelineNotice struct {
	Notice
	Seq  int64
	Mail string
}

// TimelineNotices returns up to n of user's own notices about the record (only rows that carry its uid), newest first
// by (at, seq), each with its notice_mail job's state. user 0 has no inbox.
func TimelineNotices(ctx context.Context, q pg.Querier, r *TimelineRecord, user int64, pos *TimelinePos, n int) ([]TimelineNotice, error) {
	if user == 0 || r.RID == "" {
		return nil, nil
	}
	b := &tlQuery{args: []any{r.Org, user, r.RID}}
	sql := `select id, kind, severity, title, text, link, at, read_at is not null, seq, event_id from rk_notices
		where org_id = $1 and user_id = $2 and rid = $3::uuid and ` + b.below(pos, TLNotice, "at", "seq") + tlOrder("at", "seq", true) + " limit " + b.arg(n)
	res, err := q.Query(ctx, sql, b.args...)
	if err != nil {
		return nil, err
	}
	out := make([]TimelineNotice, 0, len(res.Rows))
	keys := make([]string, 0, len(res.Rows))
	for _, row := range res.Rows {
		t := TimelineNotice{Notice: Notice{ID: str(row[0]), Kind: str(row[1]), Severity: str(row[2]), Title: str(row[3]), Text: str(row[4]), Link: str(row[5])},
			Seq: toInt(row[8])}
		t.At, _ = row[6].(time.Time)
		t.Read, _ = row[7].(bool)
		out = append(out, t)
		// the unique key the kernel's notice mail job carries (engine noticeMail)
		keys = append(keys, "notice_mail:"+r.Org+":"+str(row[9])+":"+strconv.FormatInt(user, 10))
	}
	if len(keys) == 0 {
		return out, nil
	}
	jr, err := q.Query(ctx, `select unique_key, state from rk_jobs where unique_key = any($1) and kind = 'notice_mail'`, pg.Array(keys))
	if err != nil {
		return nil, err
	}
	state := map[string]string{}
	for _, row := range jr.Rows {
		switch str(row[1]) {
		case "completed":
			state[str(row[0])] = "sent"
		case "discarded", "cancelled":
			state[str(row[0])] = "failed"
		default:
			state[str(row[0])] = "queued"
		}
	}
	for i := range out {
		out[i].Mail = state[keys[i]]
	}
	return out, nil
}

// timelineKeyOK reports whether key is a well-formed key of source src (a cursor from a client is checked with it).
func TimelineKeyOK(src int, key string) bool {
	if TLNumericKey(src) {
		n, err := strconv.ParseInt(key, 10, 64)
		return err == nil && n > 0 && strconv.FormatInt(n, 10) == key
	}
	prefix := "apr_"
	if src == TLAttachment {
		prefix = "att_"
	}
	if !strings.HasPrefix(key, prefix) || len(key) > 64 || len(key) == len(prefix) {
		return false
	}
	for _, c := range key[len(prefix):] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
