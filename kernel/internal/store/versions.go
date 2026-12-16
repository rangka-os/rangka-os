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
	// Impersonator is who was behind the write while viewing as Actor (contract 0152 §5); "" otherwise
	Impersonator string
}

// WriteVersions inserts vs for org in their order, in one statement (one round trip for a unit of work, contract 0101
// §12). A plain multi-row VALUES list: kernel queries are planned on every call, and it plans in a fraction of the
// time a jsonb_to_recordset does.
func WriteVersions(ctx context.Context, q pg.Querier, org string, vs []NewVersion) error {
	if len(vs) == 0 {
		return nil
	}
	var b strings.Builder
	args := make([]any, 0, 2+13*len(vs))
	args = append(args, org)
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	// the impersonator (contract 0152 §5) is the same for every version of a unit of work: one parameter for all of
	// them keeps the statement within the protocol's 65535 parameters for as many versions as before
	shared := true
	for _, v := range vs[1:] {
		shared = shared && v.Impersonator == vs[0].Impersonator
	}
	imp := func(v NewVersion) string { return arg(v.Impersonator) }
	if shared {
		p := arg(vs[0].Impersonator)
		imp = func(NewVersion) string { return p }
	}
	b.WriteString("insert into rk_record_versions (org_id, model, rid, name, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes, impersonator) values ")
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
		fmt.Fprintf(&b, "($1, %s, %s::uuid, %s, %s, %s, %s, %s, %s, %s, %s, %s::bigint, %s, %s::jsonb, %s)", arg(v.Model), arg(v.RID), arg(v.Name),
			arg(v.Op), arg(v.Actor), arg(v.ActorKind), arg(v.Via), arg(v.Flow), arg(v.RunID), arg(v.Hook), arg(tok), arg(v.Device), arg(changes), imp(v))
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
	// Impersonator is who was behind it while viewing as Actor (contract 0152 §5); "" otherwise
	Impersonator string
}

// ListVersions returns up to limit versions of the record incarnation rid of model in org, newest first, with an id
// below before (0: from the newest).
func ListVersions(ctx context.Context, q pg.Querier, org, model, rid string, before int64, limit int) ([]Version, error) {
	// shapes whose plan does not depend on statistics: equality on the leading columns of (org_id, rid, id desc),
	// order by id desc, the cursor as id < $3 only on later pages (an "or" on it keeps it out of the index condition),
	// and no other indexed column in the where (model is checked below), so even a table autovacuum has not analyzed
	// yet seeks that index instead of sorting a record's versions found by another one
	const cols = `select id, at, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes::text, name, model, impersonator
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
			RunID: str(r[7]), Hook: str(r[8]), Device: str(r[10]), Changes: json.RawMessage(str(r[11])), Name: str(r[12]), Impersonator: str(r[14])}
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
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relname like 'r\_%'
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
// transaction that first takes the table's transaction advisory lock (a batch queues for it briefly, so two runners
// take turns; a constraint step skips its work when another runner holds it), so it works behind a transaction pooler. A table counts as filled only when no row is left without a uid; rows
// writers hold are skipped, and a table whose last rows stay held (or that another runner keeps working) is left for a
// later run after ridHeldGrace. A filled table is made not null through a check added not valid and validated, each
// step with a short lock timeout; a check a later step leaves behind is dropped again, so a failed run never leaves a
// constraint that refuses writes. Then the comments written before their record had a uid get it
// (backfillCommentRIDs). done reports that no table is left. ctx must not be limited to one org
// (pg.WithOrg(ctx, "")).
func BackfillRIDs(ctx context.Context, db *pg.Pool, deadline time.Time) (done bool, filled int64, err error) {
	todo, err := ridTodo(ctx, db)
	if err != nil {
		return false, 0, err
	}
	comments, err := commentRIDTodo(ctx, db)
	if err != nil || (len(todo) == 0 && !comments) {
		return err == nil, 0, err
	}
	c, err := db.Acquire(ctx)
	if err != nil {
		return false, 0, err
	}
	defer c.Release() // no session state to undo: every lock it takes ends with its transaction
	done = true
	if len(todo) > 0 {
		if done, filled, err = backfillWith(ctx, c, todo, deadline); err != nil {
			return done, filled, err
		}
	}
	// the comments after the tables, so a comment whose record was just filled gets its uid in the same run
	// (contract 0103 §7); comments left without one list by name, so they never hold done back
	if comments && !time.Now().After(deadline) {
		n, err := backfillCommentRIDs(ctx, c, deadline)
		filled += n
		if err != nil {
			return false, filled, err
		}
	}
	return done, filled, nil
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

// Outcomes of a backfill step that are not failures: the table waits for a later run (errRIDBusy, errRIDEmpty,
// errRIDLater), or it needs nothing more (errRIDDone).
var (
	errRIDBusy  = errors.New("store: another runner works on this table")
	errRIDEmpty = errors.New("store: a row has no uid yet")
	errRIDLater = errors.New("store: the check is not validated yet")
	errRIDDone  = errors.New("store: the column is already not null")
)

// How a backfill transaction takes its table's advisory lock: not at all (ridNoLock), or try once and answer
// errRIDBusy when another runner holds it (ridTryLock, the constraint steps), or queue for it up to ridFillWait
// (ridQueueLock, the fill batches). Advisory lock waiters are served first come, first served, so two runners on one
// table take turns batch by batch: a runner that just committed a batch queues behind the one already waiting instead
// of taking the lock again before it (with a try lock and a polling waiter, the busy runner kept winning and the
// other never filled a row).
type ridLock int

const (
	ridNoLock ridLock = iota
	ridTryLock
	ridQueueLock
)

// ridFillWait bounds how long a fill batch queues for its table's lock: about three batches of another runner. Past
// it (another runner's constraint step, or a long batch) the batch counts as busy.
const ridFillWait = "1s"

// ridTx runs body in one short transaction on c whose first statement clears the row-level org for the transaction
// (rk_org_ok then admits every org, whatever session value a pooled server connection carries), then takes table's
// advisory lock as lock says (errRIDBusy when another runner holds it) and bounds lock waits with ridLockTimeout.
func ridTx(ctx context.Context, c ridConn, table string, lock ridLock, body func(tx *pg.Tx) error) error {
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rolled back on any failure
	if _, err := tx.Query(ctx, "select set_config('rangka.org', '', true)"); err != nil {
		return err
	}
	key := "rk_rid_backfill|" + table
	switch lock {
	case ridTryLock:
		got, err := tx.Query(ctx, "select pg_try_advisory_xact_lock(hashtextextended($1, $2))", key, ridLockSeed)
		if err != nil {
			return err
		}
		if len(got.Rows) != 1 || got.Rows[0][0] != true {
			return errRIDBusy
		}
	case ridQueueLock:
		if _, err := tx.Exec(ctx, "set local lock_timeout = '"+ridFillWait+"'"); err != nil {
			return err
		}
		if _, err := tx.Query(ctx, "select pg_advisory_xact_lock(hashtextextended($1, $2))", key, ridLockSeed); err != nil {
			if pgCode(err) == "55P03" { // still held after ridFillWait
				return errRIDBusy
			}
			return err
		}
	}
	if lock != ridNoLock {
		if _, err := tx.Exec(ctx, "set local lock_timeout = '"+ridLockTimeout+"'"); err != nil {
			return err
		}
	}
	if err := body(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ridEmptyLeft reports whether table still has a row without a uid (every org's rows).
func ridEmptyLeft(ctx context.Context, q pg.Querier, table string) (bool, error) {
	r, err := q.Query(ctx, fmt.Sprintf("select 1 from %s where _rid is null limit 1", pg.QuoteIdent(table)))
	return err == nil && len(r.Rows) > 0, err
}

// ridNotNull reports whether table's uid column is already not null.
func ridNotNull(ctx context.Context, q pg.Querier, table string) (bool, error) {
	r, err := q.Query(ctx, `select attnotnull from pg_attribute where attrelid = $1::regclass and attname = $2`, pg.QuoteIdent(table), RIDColumn)
	return err == nil && len(r.Rows) == 1 && r.Rows[0][0] == true, err
}

// ridCheck is table's helper check: its name, and whether it exists and is validated.
func ridCheck(ctx context.Context, q pg.Querier, table string) (name string, exists, validated bool, err error) {
	name = identName(table + "_rid_nn")
	r, err := q.Query(ctx, `select convalidated from pg_constraint where conrelid = $1::regclass and conname = $2`, pg.QuoteIdent(table), name)
	if err != nil || len(r.Rows) == 0 {
		return name, false, false, err
	}
	return name, true, r.Rows[0][0] == true, nil
}

// ridFillBatch fills up to ridBackfillBatch of table's empty uids, skipping rows writers hold.
func ridFillBatch(ctx context.Context, c ridConn, table string) (n int64, err error) {
	t := pg.QuoteIdent(table)
	err = ridTx(ctx, c, table, ridQueueLock, func(tx *pg.Tx) error {
		// a row's ctid is unique only within one partition: a partitioned table (contract 0160) matches on the
		// partition too
		key, cols := "ctid", "ctid"
		if k, err := tx.Query(ctx, "select relkind = 'p' from pg_class where oid = $1::regclass", t); err != nil {
			return err
		} else if len(k.Rows) == 1 && k.Rows[0][0] == true {
			key, cols = "(tableoid, ctid)", "tableoid, ctid"
		}
		r, err := tx.Exec(ctx, fmt.Sprintf(`update %s set _rid = gen_random_uuid() where %s in (select %s from %s where _rid is null limit %d for update skip locked)`,
			t, key, cols, t, ridBackfillBatch))
		if err == nil {
			n = r.RowsAffected()
		}
		return err
	})
	return n, err
}

// ridAddStep, under the table's lock: errRIDDone when the column is already not null, errRIDEmpty while a row has no
// uid, else the helper check added not valid unless it exists already (an earlier run's or another runner's, validated
// or not, is kept, so a validated one is never swapped for one that is not).
func ridAddStep(ctx context.Context, c ridConn, table string) error {
	return ridTx(ctx, c, table, ridTryLock, func(tx *pg.Tx) error {
		if nn, err := ridNotNull(ctx, tx, table); err != nil || nn {
			if err == nil {
				err = errRIDDone
			}
			return err
		}
		if left, err := ridEmptyLeft(ctx, tx, table); err != nil || left {
			if err == nil {
				err = errRIDEmpty
			}
			return err
		}
		name, exists, _, err := ridCheck(ctx, tx, table)
		if err != nil || exists {
			return err
		}
		_, err = tx.Exec(ctx, fmt.Sprintf("alter table %s add constraint %s check (_rid is not null) not valid", pg.QuoteIdent(table), pg.QuoteIdent(name)))
		return err
	})
}

// ridValidateStep validates the helper check (a scan under a lock that lets reads and writes go on; a validated check
// validates again at no cost).
func ridValidateStep(ctx context.Context, c ridConn, table string) error {
	return ridTx(ctx, c, table, ridTryLock, func(tx *pg.Tx) error {
		_, err := tx.Exec(ctx, fmt.Sprintf("alter table %s validate constraint %s", pg.QuoteIdent(table), pg.QuoteIdent(identName(table+"_rid_nn"))))
		return err
	})
}

// ridFinalStep makes the column not null and drops the helper check, only when the check is validated under the lock
// (so set not null never scans the table under its exclusive lock): errRIDDone when the column is already not null,
// errRIDLater when the check is missing or not validated.
func ridFinalStep(ctx context.Context, c ridConn, table string) error {
	return ridTx(ctx, c, table, ridTryLock, func(tx *pg.Tx) error {
		if nn, err := ridNotNull(ctx, tx, table); err != nil || nn {
			if err == nil {
				err = errRIDDone
			}
			return err
		}
		name, _, validated, err := ridCheck(ctx, tx, table)
		if err != nil {
			return err
		}
		if !validated {
			return errRIDLater
		}
		t := pg.QuoteIdent(table)
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s alter column _rid set not null", t)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, fmt.Sprintf("alter table %s drop constraint %s", t, pg.QuoteIdent(name)))
		return err
	})
}

// ridStepDone sorts a step's outcome: done (the column is already not null), later (the table waits for a later run:
// another runner, an empty row, a check not validated yet, a lock timeout, a missing check another runner dropped), or
// a real error.
func ridStepDone(err error) (done bool, later error) {
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, errRIDDone):
		return true, nil
	case errors.Is(err, errRIDBusy), errors.Is(err, errRIDEmpty), errors.Is(err, errRIDLater):
		return false, nil
	}
	return false, lockWait(err)
}

// backfillTable fills one table's empty uids and makes the column not null; ok false when it must wait for a later run
// (the deadline, rows writers keep holding, another runner on the table, or a lock it could not get in time).
func backfillTable(ctx context.Context, c ridConn, table string, deadline time.Time) (ok bool, filled int64, err error) {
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
		n, err := ridFillBatch(ctx, c, table)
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
		var left bool
		if err := ridTx(ctx, c, table, ridNoLock, func(tx *pg.Tx) error {
			var err error
			left, err = ridEmptyLeft(ctx, tx, table)
			return err
		}); err != nil {
			return false, filled, err
		}
		if !left {
			break
		}
		if give, err := stuck(); give || err != nil {
			return false, filled, err
		}
	}
	if time.Now().After(deadline) {
		return false, filled, nil
	}
	// the add step rolls back whole when it fails, so nothing is left to clean up after it
	if done, err := ridStepDone(ridAddStep(ctx, c, table)); done || err != nil {
		return done, filled, err
	} else if later := ridAddStepLater(ctx, c, table); later {
		return false, filled, nil
	}
	cleanup := func() {
		_ = ridTx(ctx, c, table, ridTryLock, func(tx *pg.Tx) error {
			_, err := tx.Exec(ctx, fmt.Sprintf("alter table %s drop constraint if exists %s", pg.QuoteIdent(table), pg.QuoteIdent(identName(table+"_rid_nn"))))
			return err
		})
	}
	if err := ridValidateStep(ctx, c, table); err != nil {
		if errors.Is(err, errRIDBusy) || pgCode(err) == "42704" { // another runner holds or finished it
			return false, filled, nil
		}
		cleanup()
		_, err := ridStepDone(err)
		return false, filled, err
	}
	done, err := ridStepDone(ridFinalStep(ctx, c, table))
	if err != nil {
		cleanup()
		return false, filled, err
	}
	if done {
		return true, filled, nil
	}
	// nil from the final step means it committed; a later outcome leaves the table for the next run
	nn, err := ridNotNull(ctx, c, table)
	return nn, filled, err
}

// ridAddStepLater reports whether the helper check is still missing after the add step (the step waited: another
// runner held the table, a row was empty, or a lock timed out).
func ridAddStepLater(ctx context.Context, c ridConn, table string) bool {
	_, exists, _, err := ridCheck(ctx, c, table)
	return err != nil || !exists
}

// pgCode is err's SQLSTATE ("" when it has none).
func pgCode(err error) string {
	var pe *pg.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// lockWait turns a lock timeout (55P03), a check a row still violates (23514, a row emptied meanwhile) or a check
// another runner dropped meanwhile (42704) into "try again on the next run"; other errors stay errors.
func lockWait(err error) error {
	var pe *pg.Error
	if errors.As(err, &pe) && (pe.Code == "55P03" || pe.Code == "23514" || pe.Code == "42704") {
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
