package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Personal data requests (contract 0128): rk_data_requests is the register of a person's requests under UU PDP, and
// this file holds the writes an erasure makes past the engine's save: personal columns of records and child rows,
// versions, Sampah entries, comments, notices, approvals, imports and idempotency answers. The engine decides what
// they reach and who may ask.

// DataRequest is one row of rk_data_requests.
type DataRequest struct {
	ID          string
	Org         string
	Kind        string // access | correction | erasure
	State       string // open | done | rejected
	Model       string
	Record      string
	RID         string
	Requester   string
	Notes       string
	Corrections map[string]any
	ReceivedAt  time.Time
	DueAt       time.Time
	DueBasis    string
	CreatedBy   string
	CreatedAt   time.Time
	ExportedAt  *time.Time
	ClosedBy    string
	ClosedAt    *time.Time
	Outcome     map[string]any
	Reason      string
	NotifiedAt  *time.Time
	Seq         int64
}

const dataRequestCols = `id, org_id, kind, state, model, record, coalesce(rid::text, ''), requester, notes, corrections::text, received_at,
	due_at, due_basis, created_by, created_at, exported_at, closed_by, closed_at, outcome::text, reason, notified_at, seq`

// NewDataRequestID is pdr_<random>.
func NewDataRequestID() string { return "pdr_" + strings.ToLower(RandomName(16)) }

func drTime(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		u := t.UTC()
		return &u
	}
	return nil
}

func scanDataRequest(r []any) DataRequest {
	d := DataRequest{ID: str(r[0]), Org: str(r[1]), Kind: str(r[2]), State: str(r[3]), Model: str(r[4]), Record: str(r[5]), RID: str(r[6]),
		Requester: str(r[7]), Notes: str(r[8]), Corrections: jsonMap(r[9]), DueBasis: str(r[12]), CreatedBy: str(r[13]),
		ExportedAt: drTime(r[15]), ClosedBy: str(r[16]), ClosedAt: drTime(r[17]), Outcome: jsonMap(r[18]), Reason: str(r[19]),
		NotifiedAt: drTime(r[20]), Seq: toInt(r[21])}
	if t := drTime(r[10]); t != nil {
		d.ReceivedAt = *t
	}
	if t := drTime(r[11]); t != nil {
		d.DueAt = *t
	}
	if t := drTime(r[14]); t != nil {
		d.CreatedAt = *t
	}
	return d
}

// timeArg is t as a query argument: nil for no time (a nil *time.Time would be encoded as the text "null").
func timeArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// InsertDataRequest writes d (Seq and CreatedAt are filled in).
func InsertDataRequest(ctx context.Context, q pg.Querier, d *DataRequest) error {
	corr := d.Corrections
	if corr == nil {
		corr = map[string]any{}
	}
	res, err := q.Query(ctx, `insert into rk_data_requests (id, org_id, kind, state, model, record, rid, requester, notes, corrections, received_at, due_at, due_basis, created_by)
		values ($1, $2, $3, 'open', $4, $5, nullif($6, '')::uuid, $7, $8, $9::jsonb, $10, $11, $12, $13) returning seq, created_at`,
		d.ID, d.Org, d.Kind, d.Model, d.Record, d.RID, d.Requester, d.Notes, pg.JSON{V: corr}, d.ReceivedAt, d.DueAt, d.DueBasis, d.CreatedBy)
	if err != nil {
		return err
	}
	d.State = "open"
	d.Seq = toInt(res.Rows[0][0])
	if t := drTime(res.Rows[0][1]); t != nil {
		d.CreatedAt = *t
	}
	return nil
}

// GetDataRequest returns org's request id, locked for update when lock is set (ErrNotFound when there is none).
func GetDataRequest(ctx context.Context, q pg.Querier, org, id string, lock bool) (*DataRequest, error) {
	sql := "select " + dataRequestCols + " from rk_data_requests where org_id = $1 and id = $2"
	if lock {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	d := scanDataRequest(res.Rows[0])
	return &d, nil
}

// ListDataRequests returns up to limit of org's requests in state ("" for all) with seq below before (0: from the
// newest), newest first.
func ListDataRequests(ctx context.Context, q pg.Querier, org, state string, before int64, limit int) ([]DataRequest, error) {
	conds := []string{"org_id = $1"}
	args := []any{org}
	if state != "" {
		args = append(args, state)
		conds = append(conds, "state = $"+strconv.Itoa(len(args)))
	}
	if before > 0 {
		args = append(args, before)
		conds = append(conds, "seq < $"+strconv.Itoa(len(args)))
	}
	args = append(args, limit)
	res, err := q.Query(ctx, "select "+dataRequestCols+" from rk_data_requests where "+strings.Join(conds, " and ")+
		" order by seq desc limit $"+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	out := make([]DataRequest, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanDataRequest(r))
	}
	return out, nil
}

// DataRequestCounts counts org's open requests at now: all of them, those due within soon and not yet overdue, and the
// overdue ones.
func DataRequestCounts(ctx context.Context, q pg.Querier, org string, now time.Time, soon time.Duration) (open, dueSoon, overdue int64, err error) {
	res, err := q.Query(ctx, `select count(*), count(*) filter (where due_at >= $2 and due_at < $3), count(*) filter (where due_at < $2)
		from rk_data_requests where org_id = $1 and state = 'open'`, org, now, now.Add(soon))
	if err != nil {
		return 0, 0, 0, err
	}
	return toInt(res.Rows[0][0]), toInt(res.Rows[0][1]), toInt(res.Rows[0][2]), nil
}

// SaveDataRequest writes the changeable columns of d: state, requester, notes, exported_at, closed_by, closed_at,
// outcome, reason and notified_at.
func SaveDataRequest(ctx context.Context, q pg.Querier, d *DataRequest) error {
	out := d.Outcome
	if out == nil {
		out = map[string]any{}
	}
	_, err := q.Exec(ctx, `update rk_data_requests set state = $3, requester = $4, notes = $5, exported_at = $6, closed_by = $7, closed_at = $8,
		outcome = $9::jsonb, reason = $10, notified_at = $11 where org_id = $1 and id = $2`,
		d.Org, d.ID, d.State, d.Requester, d.Notes, timeArg(d.ExportedAt), d.ClosedBy, timeArg(d.ClosedAt), pg.JSON{V: out}, d.Reason, timeArg(d.NotifiedAt))
	return err
}

// ---------- the erasure's writes (contract 0128 §6.2)

// setClause is the assignment of value to field f of a model table: its column, or its key in x for a company field.
func setClause(f *meta.Field, n int) string {
	if strings.HasPrefix(f.Name, "x_") {
		return fmt.Sprintf("x = case when $%d::text is null then coalesce(x, '{}'::jsonb) - %s else jsonb_set(coalesce(x, '{}'::jsonb), %s, to_jsonb($%d::text)) end",
			n, pg.QuoteLiteral(f.Name), pg.QuoteLiteral("{"+f.Name+"}"), n)
	}
	return pg.QuoteIdent(f.Name) + " = $" + strconv.Itoa(n)
}

// AnonymiseRecord sets the personal fields of document name of m in org to values (field name → a marker string, or nil
// to empty it) and moves modified_at, without a save: no rule, compute or hook runs (contract 0128 §6.2). It reports
// whether the row exists.
func AnonymiseRecord(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string, values map[string]any) (bool, error) {
	sets, args := []string{"modified_at = now()"}, []any{org, name}
	for _, f := range m.Fields {
		v, ok := values[f.Name]
		if !ok {
			continue
		}
		args = append(args, v)
		sets = append(sets, setClause(f, len(args)))
	}
	res, err := q.Exec(ctx, fmt.Sprintf("update %s set %s where org_id = $1 and name = $2", pg.QuoteIdent(TableName(m.Name)), strings.Join(sets, ", ")), args...)
	if err != nil {
		return false, fmt.Errorf("anonymise %s %s: %w", m.Name, name, err)
	}
	return res.RowsAffected() > 0, nil
}

// AnonymiseChildRow sets the personal fields of child row row (of document parent's table field table) of child model
// cm to values, as AnonymiseRecord does.
func AnonymiseChildRow(ctx context.Context, q pg.Querier, org string, cm *meta.Model, parent, table, row string, values map[string]any) error {
	var sets []string
	args := []any{org, parent, table, row}
	for _, f := range cm.Fields {
		v, ok := values[f.Name]
		if !ok {
			continue
		}
		args = append(args, v)
		sets = append(sets, setClause(f, len(args)))
	}
	if len(sets) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, fmt.Sprintf("update %s set %s where org_id = $1 and parent = $2 and parent_field = $3 and name = $4",
		pg.QuoteIdent(TableName(cm.Name)), strings.Join(sets, ", ")), args...)
	if err != nil {
		return fmt.Errorf("anonymise %s row %s: %w", cm.Name, row, err)
	}
	return nil
}

// DeleteAttachmentsByID deletes org's attachment rows with the given ids and returns them (their blobs go after the
// commit when nothing else points at them).
func DeleteAttachmentsByID(ctx context.Context, q pg.Querier, org string, ids []string) ([]Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	res, err := q.Query(ctx, "delete from rk_attachments where org_id = $1 and id = any($2) returning "+attCols, org, pg.Array(ids))
	if err != nil {
		return nil, err
	}
	return attachments(res.Rows), nil
}

// RewriteVersions passes every version of the incarnation rid of org to fn, oldest first in pages of 500, and stores
// what fn returns when it reports a change. It reports how many versions changed.
func RewriteVersions(ctx context.Context, q pg.Querier, org, rid string, fn func(changes []byte) ([]byte, bool)) (int64, error) {
	var n, after int64
	for {
		res, err := q.Query(ctx, `select id, changes::text from rk_record_versions where org_id = $1 and rid = $2::uuid and id > $3 order by id limit 500`, org, rid, after)
		if err != nil {
			return n, err
		}
		for _, r := range res.Rows {
			after = toInt(r[0])
			out, changed := fn([]byte(str(r[1])))
			if !changed {
				continue
			}
			if _, err := q.Exec(ctx, "update rk_record_versions set changes = $3::jsonb where org_id = $1 and id = $2", org, after, string(out)); err != nil {
				return n, err
			}
			n++
		}
		if len(res.Rows) < 500 {
			return n, nil
		}
	}
}

// ListVersionsAsc returns up to limit of the newest versions of incarnation rid of org, oldest first (a copy's record
// of processing, contract 0128 §7).
func ListVersionsAsc(ctx context.Context, q pg.Querier, org, rid string, limit int) ([]Version, error) {
	res, err := q.Query(ctx, `select * from (select id, at, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes::text, name
		from rk_record_versions where org_id = $1 and rid = $2::uuid order by id desc limit $3) v order by id`, org, rid, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(res.Rows))
	for _, r := range res.Rows {
		v := Version{ID: toInt(r[0]), Op: str(r[2]), Actor: str(r[3]), ActorKind: str(r[4]), Via: str(r[5]), Flow: str(r[6]),
			RunID: str(r[7]), Hook: str(r[8]), Device: str(r[10]), Changes: json.RawMessage(str(r[11])), Name: str(r[12])}
		if t, ok := r[1].(time.Time); ok {
			v.At = t
		}
		if r[9] != nil {
			id := toInt(r[9])
			v.TokenID = &id
		}
		out = append(out, v)
	}
	return out, nil
}

// TrashOfModel returns every Sampah entry of model in org, newest first (an erasure's search for entries that link
// its subject; bounded by the bin's retention).
func TrashOfModel(ctx context.Context, q pg.Querier, org, model string) ([]TrashEntry, error) {
	res, err := q.Query(ctx, "select "+trashCols+" from rk_deleted_records where org_id = $1 and model = $2 order by id desc", org, model)
	if err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanTrash(r))
	}
	return out, nil
}

// UpdateTrashEntry stores an entry's record and attachments as given (an erasure replaced personal fields).
func UpdateTrashEntry(ctx context.Context, q pg.Querier, org string, id int64, record json.RawMessage, atts []Attachment) error {
	if atts == nil {
		atts = []Attachment{}
	}
	ab, err := json.Marshal(atts)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, "update rk_deleted_records set record = $3::jsonb, attachments = $4::jsonb, size = octet_length($3::text) + octet_length($4::text) where org_id = $1 and id = $2",
		org, id, string(record), string(ab))
	return err
}

// HardDeleteRecordComments deletes the comment rows of a record outright, by its name or its incarnation rid ("" for
// none), and reports how many went (an erasure of the subject's comments, contract 0128 §6.2).
func HardDeleteRecordComments(ctx context.Context, q pg.Querier, org, model, record, rid string) (int64, error) {
	res, err := q.Exec(ctx, "delete from rk_comments where org_id = $1 and model = $2 and (record = $3 or ($4 <> '' and rid = nullif($4, '')::uuid))", org, model, record, rid)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// ListRecordComments returns every comment of a record that is not a tombstone, oldest first (a copy).
func ListRecordComments(ctx context.Context, q pg.Querier, org, model, record, rid string) ([]Comment, error) {
	res, err := q.Query(ctx, "select "+commentCols+" from rk_comments where org_id = $1 and model = $2 and (record = $3 or ($4 <> '' and rid = nullif($4, '')::uuid)) and not deleted order by seq",
		org, model, record, rid)
	if err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanComment(r))
	}
	return out, nil
}

// ScrubValues replaces every occurrence of each of values in s with with, longest value first (so a value that
// contains another is replaced whole). It reports whether anything changed.
func ScrubValues(s string, values []string, with string) (string, bool) {
	out := s
	for _, v := range values {
		if v != "" && strings.Contains(out, v) {
			out = strings.ReplaceAll(out, v, with)
		}
	}
	return out, out != s
}

// jsonInner is v as it appears inside a JSON string in Postgres's jsonb text: escaped, without the quotes and without
// HTML escaping (jsonb prints <, > and & as they are).
func jsonInner(v string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	s := strings.TrimSpace(b.String())
	return s[1 : len(s)-1]
}

// scrubJSON is ScrubValues on a jsonb text: each value is matched as it is escaped inside a JSON string, and a result
// that is no longer valid JSON is refused (left unchanged).
func scrubJSON(s string, values []string, with string) (string, bool) {
	esc := make([]string, 0, len(values))
	for _, v := range values {
		esc = append(esc, jsonInner(v))
	}
	out, changed := ScrubValues(s, esc, with)
	if !changed || !json.Valid([]byte(out)) {
		return s, false
	}
	return out, true
}

// anyValue is the SQL predicate "column text col contains one of $n" (a text[]).
func anyValue(col string, n int) string {
	return fmt.Sprintf("exists (select 1 from unnest($%d::text[]) v where v <> '' and strpos(%s, v) > 0)", n, col)
}

// ScrubComments replaces values in the bodies of the comments on records (model → names) of org. It reports how many
// comments changed.
func ScrubComments(ctx context.Context, q pg.Querier, org string, records map[string][]string, values []string, with string) (int64, error) {
	var n int64
	for model, names := range records {
		if len(names) == 0 {
			continue
		}
		res, err := q.Query(ctx, "select id, body from rk_comments where org_id = $1 and model = $2 and record = any($3) and not deleted and "+anyValue("body", 4),
			org, model, pg.Array(names), pg.Array(values))
		if err != nil {
			return n, err
		}
		for _, r := range res.Rows {
			if body, ok := ScrubValues(str(r[1]), values, with); ok {
				if _, err := q.Exec(ctx, "update rk_comments set body = $3 where org_id = $1 and id = $2", org, str(r[0]), body); err != nil {
					return n, err
				}
				n++
			}
		}
	}
	return n, nil
}

// ScrubNotices replaces values in the title and text of org's notices whose link is one of links. It reports how many
// notices changed.
func ScrubNotices(ctx context.Context, q pg.Querier, org string, links, values []string, with string) (int64, error) {
	if len(links) == 0 {
		return 0, nil
	}
	res, err := q.Query(ctx, "select id, title, text from rk_notices where org_id = $1 and link = any($2) and ("+anyValue("title", 3)+" or "+anyValue("text", 3)+")",
		org, pg.Array(links), pg.Array(values))
	if err != nil {
		return 0, err
	}
	var n int64
	for _, r := range res.Rows {
		title, a := ScrubValues(str(r[1]), values, with)
		text, b := ScrubValues(str(r[2]), values, with)
		if !a && !b {
			continue
		}
		if _, err := q.Exec(ctx, "update rk_notices set title = $3, text = $4 where org_id = $1 and id = $2", org, str(r[0]), title, text); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ScrubApprovals replaces values in the args of org's approval requests on records (model → names).
func ScrubApprovals(ctx context.Context, q pg.Querier, org string, records map[string][]string, values []string, with string) (int64, error) {
	var n int64
	for model, names := range records {
		if len(names) == 0 {
			continue
		}
		res, err := q.Query(ctx, "select id, args::text from rk_approvals where org_id = $1 and model = $2 and name = any($3) and "+anyValue("args::text", 4),
			org, model, pg.Array(names), pg.Array(escapedAll(values)))
		if err != nil {
			return n, err
		}
		for _, r := range res.Rows {
			if args, ok := scrubJSON(str(r[1]), values, with); ok {
				if _, err := q.Exec(ctx, "update rk_approvals set args = $3::jsonb where org_id = $1 and id = $2", org, str(r[0]), args); err != nil {
					return n, err
				}
				n++
			}
		}
	}
	return n, nil
}

func escapedAll(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, jsonInner(v))
	}
	return out
}

// importScrubCols are the jsonb columns of rk_imports that hold a file's values: 0012's preview, errors and records,
// the stored inputs a commit writes (plan), and contract 0132's review (each record's fields before and after) and
// link targets. A previewed entry whose plan is scrubbed writes the replacement, never the erased value; an update's
// record changed by the erasure is refused as import_stale at commit anyway.
var importScrubCols = []string{"preview", "errors", "records", "plan", "review", "targets"}

// ScrubImports replaces values in the jsonb columns of org's import runs (importScrubCols).
func ScrubImports(ctx context.Context, q pg.Querier, org string, values []string, with string) (int64, error) {
	esc := pg.Array(escapedAll(values))
	sel := make([]string, len(importScrubCols))
	conds := make([]string, len(importScrubCols))
	sets := make([]string, len(importScrubCols))
	for i, c := range importScrubCols {
		sel[i] = c + "::text"
		conds[i] = anyValue(c+"::text", 2)
		sets[i] = fmt.Sprintf("%s = $%d::jsonb", c, i+3)
	}
	res, err := q.Query(ctx, "select id, "+strings.Join(sel, ", ")+" from rk_imports where org_id = $1 and ("+strings.Join(conds, " or ")+")", org, esc)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, r := range res.Rows {
		args := []any{org, str(r[0])}
		changed := false
		for i := range importScrubCols {
			v, ok := scrubJSON(str(r[i+1]), values, with)
			changed = changed || ok
			args = append(args, v)
		}
		if !changed {
			continue
		}
		if _, err := q.Exec(ctx, "update rk_imports set "+strings.Join(sets, ", ")+" where org_id = $1 and id = $2", args...); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RenameDataRequests points the open personal data requests (contract 0128) about model/from at to: a renamed subject
// keeps its requests (its uid stays), and a merge (rid = the target's uid) hands them to the record that now holds the
// person's data (contract 0128 x 0124). Done and rejected requests keep the name they were handled under: the register
// records what was.
func RenameDataRequests(ctx context.Context, q pg.Querier, org, model, from, to, rid string, merge bool) error {
	if merge && rid != "" {
		_, err := q.Exec(ctx, "update rk_data_requests set record = $4, rid = $5::uuid where org_id = $1 and model = $2 and record = $3 and state = 'open'",
			org, model, from, to, rid)
		return err
	}
	_, err := q.Exec(ctx, "update rk_data_requests set record = $4 where org_id = $1 and model = $2 and record = $3 and state = 'open'", org, model, from, to)
	return err
}

// ScrubBulkEdits replaces values in the value and errors of org's bulk edits (contract 0119, rk_bulk_edits) that ran over
// one of records (model → names): a run that set a person's field holds the value until it is pruned (contract 0128 x
// 0119). It reports how many runs changed.
func ScrubBulkEdits(ctx context.Context, q pg.Querier, org string, records map[string][]string, values []string, with string) (int64, error) {
	var n int64
	esc := pg.Array(escapedAll(values))
	for model, names := range records {
		if len(names) == 0 {
			continue
		}
		res, err := q.Query(ctx, "select id, coalesce(value, 'null'::jsonb)::text, errors::text from rk_bulk_edits where org_id = $1 and model = $2 and names ?| $3 and ("+
			anyValue("coalesce(value, 'null'::jsonb)::text", 4)+" or "+anyValue("errors::text", 4)+")", org, model, pg.Array(names), esc)
		if err != nil {
			return n, err
		}
		for _, r := range res.Rows {
			v, a := scrubJSON(str(r[1]), values, with)
			e, b := scrubJSON(str(r[2]), values, with)
			if !a && !b {
				continue
			}
			if _, err := q.Exec(ctx, "update rk_bulk_edits set value = $3::jsonb, errors = $4::jsonb where org_id = $1 and id = $2", org, str(r[0]), v, e); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// ScrubAccessLog replaces values in the data of org's access entries (contract 0123: access.*) about one of models,
// by target or by a dashboard's or report's data.models: a search or filter typed over a list keeps the text in the
// entry (contract 0128 x 0123). Counts, kinds, targets and summaries stay. It reports how many entries changed.
func ScrubAccessLog(ctx context.Context, q pg.Querier, org string, models []string, values []string, with string) (int64, error) {
	if len(models) == 0 || len(values) == 0 {
		return 0, nil
	}
	res, err := q.Query(ctx, "select id, data::text from rk_audit where org_id = $1 and kind like 'access.%' and (split_part(target, '/', 1) = any($2) or coalesce(data->'models', '[]'::jsonb) ?| $2) and "+
		anyValue("data::text", 3), org, pg.Array(models), pg.Array(escapedAll(values)))
	if err != nil {
		return 0, err
	}
	var n int64
	for _, r := range res.Rows {
		d, ok := scrubJSON(str(r[1]), values, with)
		if !ok {
			continue
		}
		if _, err := q.Exec(ctx, "update rk_audit set data = $3::jsonb where org_id = $1 and id = $2", org, r[0], d); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ScrubScriptRuns replaces values in the log, error and record of org's script runs (contract 0108 §7): a script that
// logged or threw with a person's value keeps none of it after their erasure. It reports how many runs changed.
func ScrubScriptRuns(ctx context.Context, q pg.Querier, org string, values []string, with string) (int64, error) {
	if len(values) == 0 {
		return 0, nil
	}
	res, err := q.Query(ctx, "select id, log, error, record from rk_script_runs where org_id = $1 and "+
		anyValue("log || ' ' || error || ' ' || record", 2), org, pg.Array(values))
	if err != nil {
		return 0, err
	}
	var n int64
	for _, r := range res.Rows {
		l, a := ScrubValues(str(r[1]), values, with)
		e, b := ScrubValues(str(r[2]), values, with)
		rec, c := ScrubValues(str(r[3]), values, with)
		if !a && !b && !c {
			continue
		}
		if _, err := q.Exec(ctx, "update rk_script_runs set log = $3, error = $4, record = $5 where org_id = $1 and id = $2", org, r[0], l, e, rec); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// ScrubErrorLog replaces values in the messages of org's error log (contract 0131 §1): a failure that quoted a
// subject's name or phone keeps it after redaction, which only takes out secrets and e-mail addresses (contract 0128 x
// 0131). The group's latest message and every occurrence's message, flow, model and record are scrubbed; a group's
// fingerprint stays, so later failures of the same cause still join it. It reports how many rows changed.
func ScrubErrorLog(ctx context.Context, q pg.Querier, org string, values []string, with string) (int64, error) {
	if len(values) == 0 {
		return 0, nil
	}
	var n int64
	res, err := q.Query(ctx, "select id, message from rk_error_groups where org_id = $1 and "+anyValue("message", 2), org, pg.Array(values))
	if err != nil {
		return 0, err
	}
	for _, r := range res.Rows {
		if m, ok := ScrubValues(str(r[1]), values, with); ok {
			if _, err := q.Exec(ctx, "update rk_error_groups set message = $3 where org_id = $1 and id = $2", org, r[0], m); err != nil {
				return n, err
			}
			n++
		}
	}
	res, err = q.Query(ctx, "select id, message, flow, model, record from rk_errors where org_id = $1 and "+
		anyValue("message || ' ' || record", 2), org, pg.Array(values))
	if err != nil {
		return n, err
	}
	for _, r := range res.Rows {
		m, a := ScrubValues(str(r[1]), values, with)
		rec, b := ScrubValues(str(r[4]), values, with)
		if !a && !b {
			continue
		}
		if _, err := q.Exec(ctx, "update rk_errors set message = $3, record = $4 where org_id = $1 and id = $2", org, r[0], m, rec); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// DeleteIdempotencyFor deletes org's stored answers of writes whose target is one of targets (<model>/<name>).
func DeleteIdempotencyFor(ctx context.Context, q pg.Querier, org string, targets []string) (int64, error) {
	if len(targets) == 0 {
		return 0, nil
	}
	res, err := q.Exec(ctx, "delete from rk_idempotency where org_id = $1 and target = any($2)", org, pg.Array(targets))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// AuditFor returns up to limit of org's audit entries whose target is one of targets, newest first (a copy's record of
// processing, contract 0128 §7).
func AuditFor(ctx context.Context, q pg.Querier, org string, targets []string, limit int) ([]map[string]any, error) {
	if len(targets) == 0 {
		return []map[string]any{}, nil
	}
	res, err := q.Query(ctx, "select at, actor, kind, target, summary from rk_audit where org_id = $1 and target = any($2) order by id desc limit $3",
		org, pg.Array(targets), limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, map[string]any{"at": ts(r[0]), "actor": str(r[1]), "kind": str(r[2]), "target": str(r[3]), "summary": str(r[4])})
	}
	return out, nil
}

// TrashOfName returns org's Sampah entries of model under name, newest first.
func TrashOfName(ctx context.Context, q pg.Querier, org, model, name string) ([]TrashEntry, error) {
	res, err := q.Query(ctx, "select "+trashCols+" from rk_deleted_records where org_id = $1 and model = $2 and name = $3 order by id desc", org, model, name)
	if err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanTrash(r))
	}
	return out, nil
}

// ScrubMessageCalls replaces values in the stored input of org's call jobs that send a message through one of calls
// (connector.action: system.rk notify.sms.call and notify.whatsapp.call, contracts 0116 §10 and 0136 §4), and cancels
// those not yet run, so an erased person's phone number and text neither stay in the queue nor reach the provider
// afterwards. It reports how many jobs changed.
func ScrubMessageCalls(ctx context.Context, q pg.Querier, org string, calls, values []string, with string) (int64, error) {
	if len(calls) == 0 || len(values) == 0 {
		return 0, nil
	}
	esc := make([]string, 0, len(values))
	for _, v := range values {
		esc = append(esc, jsonInner(v))
	}
	res, err := q.Query(ctx, "select id, args::text from rk_jobs where org_id = $1 and kind = 'call' and (args->>'connector') || '.' || (args->>'action') = any($2) and "+
		anyValue("(args->'input')::text", 3), org, pg.Array(calls), pg.Array(esc))
	if err != nil {
		return 0, err
	}
	var n int64
	for _, r := range res.Rows {
		args, ok := scrubJSON(str(r[1]), values, with)
		if !ok {
			continue
		}
		if _, err := q.Exec(ctx, `update rk_jobs set args = $3::jsonb,
			state = case when state in ('available', 'retryable') then 'cancelled' else state end,
			finalized_at = case when state in ('available', 'retryable') then now() else finalized_at end
			where org_id = $1 and id = $2`, org, r[0], args); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
