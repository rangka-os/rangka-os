package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Sampah, the restore bin (contract 0104): rk_deleted_records holds one row per deleted record of a model that keeps a
// bin, with the whole record (child rows included) and its attachment rows, keyed by the record's incarnation (rid).
// The engine decides what goes in and what may come out; this file writes, reads and purges the rows.

// TrashMaxBytes caps one entry: the record's JSON plus its attachment rows (contract 0104 §2).
const TrashMaxBytes = 8 << 20

// TrashEntry is one record in Sampah.
type TrashEntry struct {
	ID          int64
	Model       string
	RID         string
	Name        string
	Title       string
	Record      json.RawMessage
	Attachments []Attachment
	Size        int64
	DeletedAt   time.Time
	DeletedBy   string
	ActorKind   string
	Via         string
	// CascadeOf is the uid of the record whose delete cascaded to this one (contract 0106 §4), "" for a record deleted
	// on its own. Restoring that record restores this one; purging it purges this one.
	CascadeOf string
}

// PutTrash writes entry for org (ID and DeletedAt are filled in).
func PutTrash(ctx context.Context, q pg.Querier, org string, e *TrashEntry) error {
	atts := e.Attachments
	if atts == nil {
		atts = []Attachment{}
	}
	ab, err := json.Marshal(atts)
	if err != nil {
		return err
	}
	res, err := q.Query(ctx, `insert into rk_deleted_records (org_id, model, rid, name, title, record, attachments, size, deleted_by, actor_kind, via, cascade_of)
		values ($1, $2, $3::uuid, $4, $5, $6::jsonb, $7::jsonb, $8, $9, $10, $11, nullif($12, '')::uuid) returning id, deleted_at`,
		org, e.Model, e.RID, e.Name, e.Title, string(e.Record), string(ab), e.Size, e.DeletedBy, e.ActorKind, e.Via, e.CascadeOf)
	if err != nil {
		return err
	}
	e.ID = toInt(res.Rows[0][0])
	e.DeletedAt, _ = res.Rows[0][1].(time.Time)
	return nil
}

const trashCols = "id, model, rid::text, name, title, record::text, attachments::text, size, deleted_at, deleted_by, actor_kind, via, coalesce(cascade_of::text, '')"

func scanTrash(r []any) TrashEntry {
	e := TrashEntry{ID: toInt(r[0]), Model: str(r[1]), RID: str(r[2]), Name: str(r[3]), Title: str(r[4]),
		Record: json.RawMessage(str(r[5])), Size: toInt(r[7]), DeletedBy: str(r[9]), ActorKind: str(r[10]), Via: str(r[11]), CascadeOf: str(r[12])}
	_ = json.Unmarshal([]byte(str(r[6])), &e.Attachments)
	if e.Attachments == nil {
		e.Attachments = []Attachment{}
	}
	e.DeletedAt, _ = r[8].(time.Time)
	return e
}

// GetTrash returns the entry of record incarnation rid of model in org, or ErrNotFound; forUpdate locks its row until
// the transaction ends (a restore), so a purge skips it and a second restore waits.
func GetTrash(ctx context.Context, q pg.Querier, org, model, rid string, forUpdate bool) (*TrashEntry, error) {
	sql := "select " + trashCols + " from rk_deleted_records where org_id = $1 and rid = $2::uuid and model = $3"
	if forUpdate {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, rid, model)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	e := scanTrash(res.Rows[0])
	return &e, nil
}

// DeleteTrash removes the entry id of org and reports whether it was there.
func DeleteTrash(ctx context.Context, q pg.Querier, org string, id int64) (bool, error) {
	res, err := q.Exec(ctx, "delete from rk_deleted_records where org_id = $1 and id = $2", org, id)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() > 0, nil
}

// TrashFilter narrows a Sampah list scan: one model, entries below the id cursor Before (0: from the newest), at most
// Limit rows. There is deliberately no search text: what a scan reads must not depend on stored content the caller may
// not see (contract 0104 §5); the engine matches the search on what the caller can see.
type TrashFilter struct {
	Model  string
	Before int64
	Limit  int
}

// TrashRef is an entry's id and stored size: what a list reads before it fetches any payload (contract 0104 §5).
type TrashRef struct {
	ID   int64
	Size int64
	RID  string // set by TrashRefsByRIDs and TrashTiedRefs
}

// ListTrashRefs returns the ids and sizes of org's entries matching f, newest first, without their payloads.
func ListTrashRefs(ctx context.Context, q pg.Querier, org string, f TrashFilter) ([]TrashRef, error) {
	conds := []string{"org_id = $1"}
	args := []any{org}
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.Model != "" {
		add("model = ?", f.Model)
	}
	if f.Before > 0 {
		add("id < ?", f.Before)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	args = append(args, limit)
	res, err := q.Query(ctx, "select id, size from rk_deleted_records where "+strings.Join(conds, " and ")+
		" order by id desc limit $"+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	out := make([]TrashRef, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, TrashRef{ID: toInt(r[0]), Size: toInt(r[1])})
	}
	return out, nil
}

// TrashByIDs returns org's entries with the given ids, newest first (a list's payloads, fetched in small chunks).
func TrashByIDs(ctx context.Context, q pg.Querier, org string, ids []int64) ([]TrashEntry, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	res, err := q.Query(ctx, "select "+trashCols+" from rk_deleted_records where org_id = $1 and id in (select jsonb_array_elements_text($2::jsonb)::bigint) order by id desc", org, pg.JSON{V: ids})
	if err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanTrash(r))
	}
	return out, nil
}

// PurgedTrash is what a purge removed: the entries' names and the attachment rows whose blobs may now be unused.
type PurgedTrash struct {
	Org         string
	Names       []string
	Attachments []Attachment
}

// TrashPurge selects the entries a bulk purge removes (contract 0104 §6, §7): deleted before Before (zero: any time),
// of one Model ("" = all), or only the Keys "<model>/<uid>" ("" list = no key filter). Actor, Kind and Summary are its
// audit entry, written in the batch's own transaction (Summary gets the count as %d).
type TrashPurge struct {
	Before  time.Time
	Model   string
	Keys    []string
	Actor   string
	Kind    string
	Summary string
	Data    map[string]any
}

// PurgeTrashBatch deletes up to batch entries of org that p selects, in one transaction that first scopes the
// row-level org to org with set_config(…, true) (so a pooled server connection's earlier value never matters and
// nothing outlives the transaction, contract 0040 §5), and audits what it removed in the same transaction. Rows a
// restore holds are skipped.
func PurgeTrashBatch(ctx context.Context, db *pg.Pool, org string, p TrashPurge, batch int) (*PurgedTrash, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rolled back on any failure
	if _, err := tx.Query(ctx, "select set_config('rangka.org', $1, true)", org); err != nil {
		return nil, err
	}
	conds := []string{"org_id = $1"}
	args := []any{org}
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if !p.Before.IsZero() {
		add("deleted_at < ?", p.Before)
	}
	if p.Model != "" {
		add("model = ?", p.Model)
	}
	if p.Keys != nil { // the selected entries and the entries their deletes cascaded to (contract 0106 §4)
		args = append(args, pg.JSON{V: p.Keys})
		n := strconv.Itoa(len(args))
		conds = append(conds, "((model || '/' || rid::text) in (select jsonb_array_elements_text($"+n+"::jsonb)) or cascade_of in "+
			"(select t.rid from rk_deleted_records t where t.org_id = $1 and (t.model || '/' || t.rid::text) in (select jsonb_array_elements_text($"+n+"::jsonb))))")
	}
	args = append(args, batch)
	res, err := tx.Query(ctx, `delete from rk_deleted_records where id in (
			select id from rk_deleted_records where `+strings.Join(conds, " and ")+` order by id limit $`+strconv.Itoa(len(args))+` for update skip locked)
		returning model, name, rid::text, attachments::text`, args...)
	if err != nil {
		return nil, err
	}
	out := &PurgedTrash{Org: org}
	var uids []string
	for _, r := range res.Rows {
		out.Names = append(out.Names, str(r[0])+" "+str(r[1]))
		uids = append(uids, str(r[0])+"/"+str(r[2]))
		var atts []Attachment
		_ = json.Unmarshal([]byte(str(r[3])), &atts)
		out.Attachments = append(out.Attachments, atts...)
	}
	if len(out.Names) > 0 && p.Kind != "" {
		first, firstUIDs := out.Names, uids
		if len(first) > 20 {
			first, firstUIDs = first[:20], uids[:20]
		}
		data := map[string]any{"count": len(out.Names), "records": first, "uids": firstUIDs}
		for k, v := range p.Data {
			data[k] = v
		}
		if err := Audit(ctx, tx, org, p.Actor, p.Kind, "trash", fmt.Sprintf(p.Summary, len(out.Names)), data); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// TrashOrgs lists the organisations that have entries in Sampah: a skip scan over the (org_id, deleted_at) index.
func TrashOrgs(ctx context.Context, q pg.Querier) ([]string, error) {
	res, err := q.Query(ctx, `with recursive o as (
			select min(org_id) as org from rk_deleted_records
			union all
			select (select min(org_id) from rk_deleted_records where org_id > o.org) from o where o.org is not null)
		select org from o where org is not null`)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}

// RestoreAttachments puts attachment rows back with their ids, names and times (a restore from Sampah). A row whose id
// exists already is left as it is.
func RestoreAttachments(ctx context.Context, q pg.Querier, org string, atts []Attachment) error {
	for _, a := range atts {
		if _, err := q.Exec(ctx, `insert into rk_attachments (id, org_id, model, record, filename, content_type, size, sha256, created_by, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) on conflict (id) do nothing`,
			a.ID, org, a.Model, a.Record, a.Filename, a.ContentType, a.Size, a.SHA256, a.CreatedBy, a.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

// TrashTied returns org's entries whose deletes cascaded from record uid rid (contract 0106 §4), in the order they were
// written; forUpdate locks them until the transaction ends (a restore).
func TrashTied(ctx context.Context, q pg.Querier, org, rid string, forUpdate bool) ([]TrashEntry, error) {
	sql := "select " + trashCols + " from rk_deleted_records where org_id = $1 and cascade_of = $2::uuid order by id"
	if forUpdate {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, rid)
	if err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanTrash(r))
	}
	return out, nil
}

// TrashByRID returns org's entry of record uid rid whatever its model, or ErrNotFound.
func TrashByRID(ctx context.Context, q pg.Querier, org, rid string) (*TrashEntry, error) {
	res, err := q.Query(ctx, "select "+trashCols+" from rk_deleted_records where org_id = $1 and rid = $2::uuid", org, rid)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	e := scanTrash(res.Rows[0])
	return &e, nil
}

// DeleteTrashTied removes org's entries whose deletes cascaded from record uid rid and returns their attachment rows.
func DeleteTrashTied(ctx context.Context, q pg.Querier, org, rid string) ([]Attachment, error) {
	res, err := q.Query(ctx, "delete from rk_deleted_records where org_id = $1 and cascade_of = $2::uuid returning attachments::text", org, rid)
	if err != nil {
		return nil, err
	}
	var out []Attachment
	for _, r := range res.Rows {
		var atts []Attachment
		_ = json.Unmarshal([]byte(str(r[0])), &atts)
		out = append(out, atts...)
	}
	return out, nil
}

// TrashRefsByRIDs returns the ids, sizes and uids of org's entries of the given record uids, without their payloads (the
// roots of a Sampah page's tied entries, fetched by size afterwards: contract 0104 §5, review R2).
func TrashRefsByRIDs(ctx context.Context, q pg.Querier, org string, rids []string) ([]TrashRef, error) {
	if len(rids) == 0 {
		return nil, nil
	}
	return trashRefs(ctx, q, "select id, size, rid::text from rk_deleted_records where org_id = $1 and rid = any($2::text[]::uuid[]) order by id", org, pg.Array(rids))
}

// TrashTiedRefs returns the ids, sizes and uids of org's entries whose deletes cascaded from record uid rid, in the order
// they were written, without their payloads.
func TrashTiedRefs(ctx context.Context, q pg.Querier, org, rid string) ([]TrashRef, error) {
	return trashRefs(ctx, q, "select id, size, rid::text from rk_deleted_records where org_id = $1 and cascade_of = $2::uuid order by id", org, rid)
}

func trashRefs(ctx context.Context, q pg.Querier, sql string, args ...any) ([]TrashRef, error) {
	res, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out := make([]TrashRef, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, TrashRef{ID: toInt(r[0]), Size: toInt(r[1]), RID: str(r[2])})
	}
	return out, nil
}
