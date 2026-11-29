package store

import (
	"context"
	"encoding/json"
	"errors"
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
	// shapes whose plan does not depend on statistics: equality on the leading columns of (org_id, rid, id desc),
	// order by id desc, the cursor as id < $3 only on later pages (an "or" on it keeps it out of the index condition),
	// and no other indexed column in the where (model is checked below), so even a table autovacuum has not analyzed
	// yet seeks that index instead of sorting a record's versions found by another one
	const cols = `select id, at, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes::text, name, model
		from rk_record_versions where org_id = $1 and rid = $2::uuid`
	var res *pg.Result
	var err error
	if before > 0 {
		res, err = q.Query(ctx, cols+" and id < $3 order by id desc limit $4", org, rid, before, limit)
	} else {
		res, err = q.Query(ctx, cols+" order by id desc limit $3", org, rid, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(res.Rows))
	for _, r := range res.Rows {
		if str(r[13]) != model { // a uid is one record's, of one model; another model's row is not this history
			continue
		}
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
const ridBackfillBatch = 1000

// ridLockTimeout bounds how long a constraint step waits for its table lock: it never queues a table behind a long
// reader (a backup's snapshot, a report); on a timeout the table waits for the next run.
const ridLockTimeout = "2s"

// ridHeldGrace is how long a run waits for rows writers hold before it leaves the table for a later run and goes on
// to the next table.
const ridHeldGrace = 1500 * time.Millisecond

// ridLockSeed seeds the transaction advisory lock a table's backfill statements take ("rk_rid_backfill|<table>"):
// apart from the per-record locks (hashtext) and the other hashtextextended seeds (0, 2, 17, 53).
const ridLockSeed = 101

// ridConn is what a backfill run sends its statements through: the one connection BackfillRIDs holds, or (behind a
// transaction pooler, and in its test) a pool that hands a connection back after every transaction. Nothing a run
// relies on survives a transaction (contract 0040 §5).
type ridConn interface {
	pg.Querier
	Begin(ctx context.Context) (*pg.Tx, error)
}

// ridTodo lists the document tables whose record uid column is still nullable: one catalog query.
func ridTodo(ctx context.Context, q pg.Querier) ([]string, error) {
	res, err := q.Query(ctx, `select c.relname from pg_attribute a join pg_class c on c.oid = a.attrelid
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and c.relname like 'r\_%'
			and a.attname = $1 and not a.attnotnull and not a.attisdropped
		order by 1`, RIDColumn)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}

// BackfillRIDs gives every document table's rows without a uid one (contract 0101 §1a), ridBackfillBatch rows per
// statement, each in its own short transaction (resumable: a restart goes on with the rows still empty), until
// deadline. With nothing to fill it returns at once after one catalog query. Otherwise it holds one pooled connection
// for the run (it never needs a second) and keeps no session state: every batch and every constraint step is a
// transaction that first takes the table's transaction advisory lock and skips its work when another runner holds
// it, so it works behind a transaction pooler. A table counts as filled only when no row is left without a uid; rows
// writers hold are skipped, and a table whose last rows stay held (or that another runner keeps working) is left for a
// later run after ridHeldGrace. A filled table is made not null through a check added not valid and validated, each
// step with a short lock timeout; a check a later step leaves behind is dropped again, so a failed run never leaves a
// constraint that refuses writes. done reports that no table is left. ctx must not be limited to one org
// (pg.WithOrg(ctx, "")).
func BackfillRIDs(ctx context.Context, db *pg.Pool, deadline time.Time) (done bool, filled int64, err error) {
	todo, err := ridTodo(ctx, db)
	if err != nil || len(todo) == 0 {
		return err == nil, 0, err
	}
	c, err := db.Acquire(ctx)
	if err != nil {
		return false, 0, err
	}
	defer c.Release() // no session state to undo: every lock it takes ends with its transaction
	return backfillWith(ctx, c, todo, deadline)
}

// backfillWith runs BackfillRIDs' tables over c.
func backfillWith(ctx context.Context, c ridConn, todo []string, deadline time.Time) (done bool, filled int64, err error) {
	done = true
	for i, table := range todo {
		ok, n, err := backfillTable(ctx, c, table, deadline)
		filled += n
		if err != nil {
			return false, filled, err
		}
		done = done && ok
		if i < len(todo)-1 && (time.Now().After(deadline) || ctx.Err() != nil) {
			return false, filled, ctx.Err()
		}
	}
	return done, filled, nil
}

// errRIDBusy is a step that found its table's advisory lock held by another runner.
var errRIDBusy = errors.New("store: another runner works on this table")

// errRIDEmpty is a constraint step that found a row still without a uid.
var errRIDEmpty = errors.New("store: a row has no uid yet")

// ridStep runs stmts in one transaction that first takes table's advisory lock (errRIDBusy when another runner holds
// it), then, with check, makes sure no row is left without a uid (errRIDEmpty), and bounds lock waits with
// ridLockTimeout. fill is the rows the last statement changed.
func ridStep(ctx context.Context, c ridConn, table string, check bool, timeout bool, stmts ...string) (fill int64, err error) {
	tx, err := c.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rolled back on any failure
	got, err := tx.Query(ctx, "select pg_try_advisory_xact_lock(hashtextextended($1, $2))", "rk_rid_backfill|"+table, ridLockSeed)
	if err != nil {
		return 0, err
	}
	if len(got.Rows) != 1 || got.Rows[0][0] != true {
		return 0, errRIDBusy
	}
	if timeout {
		if _, err := tx.Exec(ctx, "set local lock_timeout = '"+ridLockTimeout+"'"); err != nil {
			return 0, err
		}
	}
	if check { // under the lock: no other runner fills or tightens this table meanwhile
		left, err := tx.Query(ctx, fmt.Sprintf("select 1 from %s where _rid is null limit 1", pg.QuoteIdent(table)))
		if err != nil {
			return 0, err
		}
		if len(left.Rows) > 0 {
			return 0, errRIDEmpty
		}
	}
	for _, s := range stmts {
		r, err := tx.Exec(ctx, s)
		if err != nil {
			return 0, err
		}
		fill = r.RowsAffected()
	}
	return fill, tx.Commit(ctx)
}

// backfillTable fills one table's empty uids and makes the column not null; ok false when it must wait for a later run
// (the deadline, rows writers keep holding, another runner on the table, or a lock it could not get in time).
func backfillTable(ctx context.Context, c ridConn, table string, deadline time.Time) (ok bool, filled int64, err error) {
	t := pg.QuoteIdent(table)
	var stuckSince time.Time
	stuck := func() (giveUp bool, err error) { // nothing filled this time: wait a little, or leave the table
		if stuckSince.IsZero() {
			stuckSince = time.Now()
		} else if time.Since(stuckSince) > ridHeldGrace {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		return false, nil
	}
	for {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false, filled, ctx.Err()
		}
		// skip locked: a row a writer holds is left for a later batch instead of making the batch (and the deadline)
		// wait for that writer
		n, err := ridStep(ctx, c, table, false, false, fmt.Sprintf(`update %s set _rid = gen_random_uuid() where ctid in (select ctid from %s where _rid is null limit %d for update skip locked)`,
			t, t, ridBackfillBatch))
		if errors.Is(err, errRIDBusy) {
			if give, err := stuck(); give || err != nil {
				return false, filled, err
			}
			continue
		}
		if err != nil {
			return false, filled, err
		}
		filled += n
		if n > 0 {
			stuckSince = time.Time{}
			continue
		}
		// a batch can fill nothing while rows are still empty: their writers hold them (skipped while locked, or
		// changed after the batch's snapshot); the table counts as filled only when no row is left empty
		left, err := c.Query(ctx, fmt.Sprintf("select 1 from %s where _rid is null limit 1", t))
		if err != nil {
			return false, filled, err
		}
		if len(left.Rows) == 0 {
			break
		}
		if give, err := stuck(); give || err != nil {
			return false, filled, err
		}
	}
	if time.Now().After(deadline) {
		return false, filled, nil
	}
	cn := pg.QuoteIdent(identName(table + "_rid_nn"))
	waitLater := func(err error) error {
		if errors.Is(err, errRIDBusy) || errors.Is(err, errRIDEmpty) {
			return nil
		}
		return lockWait(err)
	}
	// a check left by an earlier run (validated or not) is replaced in the same transaction as the new one is added,
	// under the table's lock and after making sure no row is empty (another runner cannot be filling it); when that
	// step fails it rolls back whole, so nothing is left to clean up
	if _, err := ridStep(ctx, c, table, true, true, fmt.Sprintf("alter table %s drop constraint if exists %s", t, cn),
		fmt.Sprintf("alter table %s add constraint %s check (_rid is not null) not valid", t, cn)); err != nil {
		return false, filled, waitLater(err)
	}
	cleanup := func() {
		_, _ = ridStep(ctx, c, table, false, true, fmt.Sprintf("alter table %s drop constraint if exists %s", t, cn))
	}
	// validate scans under a lock that lets reads and writes go on; set not null then skips its own scan
	if _, err := ridStep(ctx, c, table, false, true, fmt.Sprintf("alter table %s validate constraint %s", t, cn)); err != nil {
		cleanup()
		return false, filled, waitLater(err)
	}
	if _, err := ridStep(ctx, c, table, false, true, fmt.Sprintf("alter table %s alter column _rid set not null", t), fmt.Sprintf("alter table %s drop constraint %s", t, cn)); err != nil {
		cleanup()
		return false, filled, waitLater(err)
	}
	return true, filled, nil
}

// lockWait turns a lock timeout (55P03) or a check a row still violates (23514, a row emptied meanwhile) into "try
// again on the next run"; other errors stay errors.
func lockWait(err error) error {
	var pe *pg.Error
	if errors.As(err, &pe) && (pe.Code == "55P03" || pe.Code == "23514") {
		return nil
	}
	return err
}

// RIDTables lists the document tables (r_ tables with a _rid column).
func RIDTables(ctx context.Context, q pg.Querier) ([]string, error) {
	res, err := q.Query(ctx, `select table_name from information_schema.columns
		where table_schema = 'public' and column_name = $1 and table_name like 'r\_%' order by 1`, RIDColumn)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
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

// ridRunLength is how long one backfill run may take when a caller loops runs (rangka migrate, a restore): short
// runs keep each run's lock and work bounded, as serve's minute loop does.
const ridRunLength = 30 * time.Second

// BackfillRIDsFor loops BackfillRIDs in runs of ridRunLength until it is done or total has passed (then the restored
// or migrated kernel's serve loop finishes it), and reports whether it is done and how many uids it filled.
func BackfillRIDsFor(ctx context.Context, db *pg.Pool, total time.Duration) (done bool, filled int64, err error) {
	end := time.Now().Add(total)
	for {
		run := time.Now().Add(ridRunLength)
		if run.After(end) {
			run = end
		}
		d, n, err := BackfillRIDs(ctx, db, run)
		filled += n
		if err != nil || d {
			return d, filled, err
		}
		if !time.Now().Add(time.Second).Before(end) {
			return false, filled, nil
		}
		select {
		case <-ctx.Done():
			return false, filled, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
