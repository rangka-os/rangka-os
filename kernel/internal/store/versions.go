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

// Record history (contract 0101): rk_record_versions holds one row per store write of a document with the diff of
// the fields it changed, tied to the record's incarnation by rid (r_<model>._rid). The engine builds the rows; this
// file writes, lists and purges them.

// NewVersion is a version to write. Changes is the diff (contract 0101 §3), already encoded.
type NewVersion struct {
	Model     string
	RID       string // the record's incarnation (r_<model>._rid)
	Name      string
	Op        string
	Actor     string
	ActorKind string
	Via       string
	Flow      string
	RunID     string
	Hook      string
	TokenID   *int64
	Device    string
	Changes   json.RawMessage
}

// WriteVersions inserts vs for org in their order, in one statement (one round trip for a unit of work, contract 0101
// §12). A plain multi-row VALUES list: kernel queries are planned on every call, and it plans in a fraction of the
// time a jsonb_to_recordset does.
func WriteVersions(ctx context.Context, q pg.Querier, org string, vs []NewVersion) error {
	if len(vs) == 0 {
		return nil
	}
	var b strings.Builder
	args := make([]any, 0, 1+13*len(vs))
	args = append(args, org)
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	b.WriteString("insert into rk_record_versions (org_id, model, rid, name, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes) values ")
	for i, v := range vs {
		if i > 0 {
			b.WriteString(", ")
		}
		var tok any
		if v.TokenID != nil {
			tok = *v.TokenID
		}
		changes := string(v.Changes)
		if changes == "" {
			changes = "{}"
		}
		fmt.Fprintf(&b, "($1, %s, %s::uuid, %s, %s, %s, %s, %s, %s, %s, %s, %s::bigint, %s, %s::jsonb)", arg(v.Model), arg(v.RID), arg(v.Name),
			arg(v.Op), arg(v.Actor), arg(v.ActorKind), arg(v.Via), arg(v.Flow), arg(v.RunID), arg(v.Hook), arg(tok), arg(v.Device), arg(changes))
	}
	_, err := q.Exec(ctx, b.String(), args...)
	return err
}

// Version is one stored version.
type Version struct {
	ID        int64
	Name      string
	At        time.Time
	Op        string
	Actor     string
	ActorKind string
	Via       string
	Flow      string
	RunID     string
	Hook      string
	TokenID   *int64
	Device    string
	Changes   json.RawMessage
}

// ListVersions returns up to limit versions of the record incarnation rid of model in org, newest first, with an id
// below before (0: from the newest).
func ListVersions(ctx context.Context, q pg.Querier, org, model, rid string, before int64, limit int) ([]Version, error) {
	res, err := q.Query(ctx, `select id, at, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes::text, name
		from rk_record_versions where org_id = $1 and rid = $2::uuid and model = $3 and ($4 = 0 or id < $4)
		order by id desc limit $5`, org, rid, model, before, limit)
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

// Incarnation is one record incarnation in the history: what an owner looks up to erase or restore it.
type Incarnation struct {
	RID      string `json:"uid"`
	Names    string `json:"names"` // the names it had, comma separated (a draft name, then its number)
	First    string `json:"first_at"`
	Last     string `json:"last_at"`
	Versions int64  `json:"versions"`
	Deleted  bool   `json:"deleted"` // its newest version is a delete
}

// ListIncarnations returns the incarnations of model in org that were ever called name, newest first.
func ListIncarnations(ctx context.Context, q pg.Querier, org, model, name string) ([]Incarnation, error) {
	res, err := q.Query(ctx, `with hit as (select distinct rid from rk_record_versions where org_id = $1 and model = $2 and name = $3 and rid is not null)
		select v.rid::text, string_agg(distinct v.name, ', '), min(v.at), max(v.at), count(*),
			(array_agg(v.op order by v.id desc))[1] = 'deleted'
		from rk_record_versions v join hit on hit.rid = v.rid where v.org_id = $1 and v.model = $2
		group by v.rid order by max(v.id) desc limit 100`, org, model, name)
	if err != nil {
		return nil, err
	}
	out := []Incarnation{}
	for _, r := range res.Rows {
		out = append(out, Incarnation{RID: str(r[0]), Names: str(r[1]), First: ts(r[2]), Last: ts(r[3]), Versions: toInt(r[4]), Deleted: r[5] == true})
	}
	return out, nil
}

// EraseVersions deletes every version of the record incarnation rid of model in org and reports how many went.
func EraseVersions(ctx context.Context, q pg.Querier, org, model, rid string) (int64, error) {
	res, err := q.Exec(ctx, "delete from rk_record_versions where org_id = $1 and model = $2 and rid = $3::uuid", org, model, rid)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// PruneVersionsBatch deletes up to batch versions of org written before cutoff and reports how many went; the purge
// loops over it, so a lowered retention never deletes years of rows in one statement.
func PruneVersionsBatch(ctx context.Context, q pg.Querier, org string, cutoff time.Time, batch int) (int64, error) {
	res, err := q.Exec(ctx, `delete from rk_record_versions where id in (
		select id from rk_record_versions where org_id = $1 and at < $2 limit $3)`, org, cutoff, batch)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// VersionOrgs lists the organisations that have versions: a skip scan over the (org_id, at) index, so the purge
// never reads the whole table to find them.
func VersionOrgs(ctx context.Context, q pg.Querier) ([]string, error) {
	res, err := q.Query(ctx, `with recursive o as (
			select min(org_id) as org from rk_record_versions
			union all
			select (select min(org_id) from rk_record_versions where org_id > o.org) from o where o.org is not null)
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

// RecordRID is the incarnation id (_rid) of model/name in org; ErrNotFound when there is no such record.
func RecordRID(ctx context.Context, q pg.Querier, org, model, name string) (string, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select _rid::text from %s where org_id = $1 and name = $2", pg.QuoteIdent(TableName(model))), org, name)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", ErrNotFound
	}
	return str(res.Rows[0][0]), nil
}

// RIDColumn is the record incarnation column of every document table (contract 0101 §1a). Rows are only ever created
// by an insert that leaves it to its default: a future path that copies rows (duplicate a record, clone an org) must
// not copy it, or two records would share one history.
const RIDColumn = "_rid"

// ridBackfillBatch is how many rows one backfill statement fills.
const ridBackfillBatch = 5000

// BackfillRIDs gives every document table's rows without a uid one, ridBackfillBatch rows per statement, each in its
// own transaction (resumable: a restart goes on with the rows still empty), until deadline. A table whose rows are
// all filled is made not null through a validated check, without a long exclusive lock. done reports that no table is
// left to fill. ctx must not be limited to one org (pg.WithOrg(ctx, "")).
func BackfillRIDs(ctx context.Context, db *pg.Pool, deadline time.Time) (done bool, filled int64, err error) {
	res, err := db.Query(ctx, `select table_name from information_schema.columns
		where table_schema = 'public' and column_name = $1 and is_nullable = 'YES' and table_name like 'r\_%' order by 1`, RIDColumn)
	if err != nil {
		return false, 0, err
	}
	for _, row := range res.Rows {
		t := pg.QuoteIdent(str(row[0]))
		for {
			if time.Now().After(deadline) || ctx.Err() != nil {
				return false, filled, ctx.Err()
			}
			r, err := db.Exec(ctx, fmt.Sprintf(`update %s set _rid = gen_random_uuid() where ctid in (select ctid from %s where _rid is null limit %d)`,
				t, t, ridBackfillBatch))
			if err != nil {
				return false, filled, err
			}
			filled += r.RowsAffected()
			if r.RowsAffected() < ridBackfillBatch {
				break
			}
		}
		// not null without scanning under an exclusive lock: a check added not valid, validated under a weaker lock,
		// lets set not null skip its scan
		c := pg.QuoteIdent(identName(str(row[0]) + "_rid_nn"))
		for _, stmt := range []string{
			fmt.Sprintf("alter table %s drop constraint if exists %s", t, c),
			fmt.Sprintf("alter table %s add constraint %s check (_rid is not null) not valid", t, c),
			fmt.Sprintf("alter table %s validate constraint %s", t, c),
			fmt.Sprintf("alter table %s alter column _rid set not null", t),
			fmt.Sprintf("alter table %s drop constraint %s", t, c),
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				return false, filled, fmt.Errorf("%s: %w", stmt, err)
			}
		}
	}
	return true, filled, nil
}

// FillRID gives model/name in org a uid when the backfill has not reached it yet, and returns it (inside the write's
// transaction, so a version written meanwhile is not lost).
func FillRID(ctx context.Context, q pg.Querier, org, model, name string) (string, error) {
	tn := pg.QuoteIdent(TableName(model))
	res, err := q.Query(ctx, fmt.Sprintf(`update %s set _rid = coalesce(_rid, gen_random_uuid()) where org_id = $1 and name = $2 returning _rid::text`, tn), org, name)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", ErrNotFound
	}
	return str(res.Rows[0][0]), nil
}
