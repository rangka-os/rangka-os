package store

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Audit retention (rangka-os#418): rk_audit rows older than their org's audit.retention_days are deleted by an
// hourly purge, in small batches, one batch at a time across all kernel instances (contract 0112).

const (
	// AuditRetentionFloorDays is the shortest retention the purge ever applies, whatever the configuration says
	// (system.json audit.retention_days minimum). The delete statement enforces it again in SQL.
	AuditRetentionFloorDays = 30
	// AuditRetentionMaxDays is the longest retention the purge applies (system.json and config.json maximum): a
	// hundred years. A larger value would overflow the cutoff timestamp.
	AuditRetentionMaxDays = 36500
	// AuditRetentionDefaultDays is audit.retention_days when nothing sets it (system.json default).
	AuditRetentionDefaultDays = 365
	// AuditPurgeBatch is how many rows one delete statement removes.
	AuditPurgeBatch = 5000
	// AuditPurgeMaxBatches bounds the batches of one run (AuditPurgeBatch * this rows); the rest waits for the next run.
	AuditPurgeMaxBatches = 200
	// AuditPurgeBudget bounds how long one run deletes before it stops and leaves the rest to the next run. A batch
	// never runs past it either: its statement timeout is what is left of the budget.
	AuditPurgeBudget = 20 * time.Second
	// auditPurgeStatementTimeout bounds one delete statement; auditPurgeMinBatch is the least budget a batch starts with.
	auditPurgeStatementTimeout = 15 * time.Second
	auditPurgeMinBatch         = 200 * time.Millisecond
)

// auditPurgeLockKey is the advisory lock every batch takes with pg_try_advisory_xact_lock, for its own transaction
// only: two batches never delete at the same time, and a run whose batch finds the lock taken stops. Two runs can
// still take turns between batches; that is harmless (each delete takes only old rows and skips locked ones), and
// the unique hourly job key keeps it rare.
const auditPurgeLockKey = "rk_audit_purge"

// AuditPurgeOpts bounds one purge run. Zero values take the defaults above.
type AuditPurgeOpts struct {
	Batch      int
	MaxBatches int
	Deadline   time.Time // zero = now + AuditPurgeBudget; a later one is cut to that
	// StartAfter is where the last run stopped (its ResumeAfter): this run starts with the orgs sorted after it and
	// wraps around, so orgs late in the order are reached even when every run stops at its bound.
	StartAfter string
}

// AuditPurgeReport says what one run did.
type AuditPurgeReport struct {
	// Skipped: another purge held the lock, so this run stopped (Deleted holds what it removed before that).
	Skipped bool             `json:"skipped,omitempty"`
	Deleted map[string]int64 `json:"deleted"` // rows removed per org ("" = installation-wide entries)
	Total   int64            `json:"total"`
	Batches int              `json:"batches"`
	// More: the run stopped at its batch or time bound with old rows left; the next run goes on.
	More bool `json:"more,omitempty"`
	// Failed: orgs whose batch failed (the error text); each is tried again by the next run.
	Failed map[string]string `json:"failed,omitempty"`
	// ResumeAfter: the last org this run reached when it stopped at its bound (More); the next run starts after it.
	// Empty when the run finished.
	ResumeAfter string `json:"resume_after,omitempty"`
}

// ClampAuditRetention is the retention the purge applies for a configured value: the default when unset (<= 0),
// never below AuditRetentionFloorDays nor above AuditRetentionMaxDays.
func ClampAuditRetention(days int) int {
	if days <= 0 {
		days = AuditRetentionDefaultDays
	}
	if days > AuditRetentionMaxDays {
		days = AuditRetentionMaxDays
	}
	if days < AuditRetentionFloorDays {
		days = AuditRetentionFloorDays
	}
	return days
}

// AuditOrgs lists the orgs that have audit rows ("" included when there are installation-wide rows) in byte order: a
// skip scan over rk_audit_org_at_idx, so finding them never reads the whole table. The scan walks the index in the
// database collation (a collate "C" comparison could not use the index on a database with another collation) and the
// list is sorted in Go afterwards.
func AuditOrgs(ctx context.Context, q pg.Querier) ([]string, error) {
	res, err := q.Query(ctx, `with recursive o as (
			select min(org_id) as org from rk_audit
			union all
			select (select min(org_id) from rk_audit where org_id > o.org) from o where o.org is not null)
		select org from o where org is not null`)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	sort.Strings(out)
	return out, nil
}

// auditPurgeAfterBatch, when set (tests only), is called after each committed batch with the run's batch count.
var auditPurgeAfterBatch func(batches int)

// errAuditPurgeBusy: another purge holds the lock.
var errAuditPurgeBusy = fmt.Errorf("another audit purge is running")

// auditTrace is the audit.purged entry of one org in one run: written by the org's first batch that deletes, and
// brought up to date by each later one, always in the batch's own transaction. id and deleted change only after that
// transaction commits.
type auditTrace struct {
	id      int64
	deleted int64
}

// purgeAuditBatch deletes, in its own short transaction, up to batch of org's rows older than days (never fewer than
// AuditRetentionFloorDays, by the database clock), oldest first, and records the count in tr's audit.purged entry in
// the same transaction: no delete commits without its trace. Rows another transaction has locked are skipped, so two
// deletes never wait on each other. errAuditPurgeBusy when another purge holds the lock.
func purgeAuditBatch(ctx context.Context, db *pg.Pool, org string, days, batch int, tr *auditTrace) (int64, error) {
	return purgeAuditBatchWithin(ctx, db, org, days, batch, auditPurgeStatementTimeout, tr)
}

// purgeAuditBatchWithin is purgeAuditBatch whose statements may run for at most timeout (lock waits included).
func purgeAuditBatchWithin(ctx context.Context, db *pg.Pool, org string, days, batch int, timeout time.Duration, tr *auditTrace) (int64, error) {
	days = min(days, AuditRetentionMaxDays) // the statement caps it again; this keeps the parameter an int4
	timeout = max(min(timeout, auditPurgeStatementTimeout), 10*time.Millisecond)
	ctx, cancel := context.WithTimeout(ctx, timeout+time.Second) // the server-side timeout fires first
	defer cancel()
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a no-op after Commit
	res, err := tx.Query(ctx, "select pg_try_advisory_xact_lock(hashtext($1))", auditPurgeLockKey)
	if err != nil {
		return 0, err
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != true {
		return 0, errAuditPurgeBusy
	}
	// a batch never queues behind a long lock or runs long itself: it fails, and the next run tries again
	if _, err := tx.Query(ctx, "select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)",
		strconv.FormatInt(min(timeout, 2*time.Second).Milliseconds(), 10), strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		return 0, err
	}
	del, err := tx.Exec(ctx, `delete from rk_audit where id in (
		select id from rk_audit where org_id = $1 and at < now() - make_interval(days => least(greatest($2::int, $3::int), $5::int))
		order by at limit $4 for update skip locked)`, org, days, AuditRetentionFloorDays, batch, AuditRetentionMaxDays)
	if err != nil {
		return 0, err
	}
	n := del.RowsAffected()
	if n == 0 {
		return 0, tx.Commit(ctx)
	}
	total := tr.deleted + n
	shown := ClampAuditRetention(days)
	summary := fmt.Sprintf("%d entri audit lebih lama dari %d hari dihapus", total, shown)
	data := pg.JSON{V: map[string]any{"deleted": total, "retention_days": shown}}
	id := tr.id
	if id != 0 {
		up, err := tx.Query(ctx, `update rk_audit set summary = $2, data = $3 where id = $1 and kind = 'audit.purged' returning id`,
			id, summary, data)
		if err != nil {
			return 0, err
		}
		if len(up.Rows) != 1 { // the entry is gone (never expected): write a new one with the run's count so far
			id = 0
		}
	}
	if id == 0 {
		ins, err := tx.Query(ctx, `insert into rk_audit (org_id, actor, kind, target, summary, data)
			values ($1, 'system', 'audit.purged', 'rk_audit', $2, $3) returning id`, org, summary, data)
		if err != nil {
			return 0, err
		}
		id = ins.Rows[0][0].(int64)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	tr.id, tr.deleted = id, total
	return n, nil
}

// auditOrgsDue keeps the orgs that have at least one row older than their retention days[org], in byte order
// (collate "C", whatever the database collation is: PurgeAudit finds its resume point with sort.SearchStrings): one
// statement, an index probe per org (rk_audit_org_at_idx), so orgs with nothing to delete cost no batch.
func auditOrgsDue(ctx context.Context, q pg.Querier, days map[string]int) ([]string, error) {
	capped := make(map[string]int, len(days))
	for org, d := range days {
		capped[org] = min(d, AuditRetentionMaxDays)
	}
	res, err := q.Query(ctx, `select o.key from jsonb_each_text($1::jsonb) as o
		where exists (select 1 from rk_audit a where a.org_id = o.key
			and a.at < now() - make_interval(days => least(greatest(o.value::int, $2::int), $3::int)))
		order by o.key collate "C"`, pg.JSON{V: capped}, AuditRetentionFloorDays, AuditRetentionMaxDays)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}

// PurgeAudit deletes every org's audit rows older than retention(org) days (clamped by ClampAuditRetention) until no
// old row is left, MaxBatches ran or Deadline passed. Only orgs with something old take part. The orgs take turns,
// one batch each per round, starting after opts.StartAfter (where the last run stopped) and wrapping around, so a large
// backlog or a long list of orgs never holds back the ones after it. Orgs are taken in byte order, the order
// sort.SearchStrings expects. Choosing the orgs and every batch end by Deadline (a batch's statement timeout is what is
// left). Each org that lost rows has one audit.purged entry for the run, kept up to date in the transaction of every
// batch that deletes, so a run stopped at any point leaves no deleted row untraced. An error in one org's batch is recorded in Failed and that org is left for the next run;
// the other orgs go on. Only ctx ending or another purge holding the lock stops the run early. Each org that lost
// rows gets one audit.purged entry with the count, in its own log (never an installation-wide entry naming other
// orgs). ctx must not be limited to one org (pg.WithOrg(ctx, "")).
func PurgeAudit(ctx context.Context, db *pg.Pool, retention func(org string) int, opts AuditPurgeOpts) (AuditPurgeReport, error) {
	rep := AuditPurgeReport{Deleted: map[string]int64{}}
	if opts.Batch <= 0 {
		opts.Batch = AuditPurgeBatch
	}
	if opts.MaxBatches <= 0 {
		opts.MaxBatches = AuditPurgeMaxBatches
	}
	if limit := time.Now().Add(AuditPurgeBudget); opts.Deadline.IsZero() || opts.Deadline.After(limit) {
		opts.Deadline = limit
	}
	if time.Until(opts.Deadline) < auditPurgeMinBatch { // no budget left: nothing is read, the cursor stays
		rep.More = true
		rep.ResumeAfter = opts.StartAfter
		return rep, nil
	}
	// choosing the orgs runs within the budget too: a lock on rk_audit (DDL) ends the run at its deadline
	sel, cancel := context.WithDeadline(ctx, opts.Deadline)
	defer cancel()
	// a run that ends before it deleted anything keeps the cursor where it was
	rep.ResumeAfter = opts.StartAfter
	all, err := AuditOrgs(sel, db)
	if err != nil {
		rep.More = true
		return rep, fmt.Errorf("audit purge: listing orgs: %w", err)
	}
	// applied is the retention each org is purged with, read once per run: the summary names that value even when the
	// configuration changes during the run (the next run uses the new one)
	applied := map[string]int{}
	for _, org := range all {
		applied[org] = ClampAuditRetention(retention(org))
	}
	orgs, err := auditOrgsDue(sel, db, applied)
	if err != nil {
		rep.More = true
		return rep, fmt.Errorf("audit purge: listing orgs with old entries: %w", err)
	}
	// start after where the last run stopped, then wrap around
	i := sort.SearchStrings(orgs, opts.StartAfter)
	if i < len(orgs) && orgs[i] == opts.StartAfter {
		i++
	}
	pending := append(append([]string(nil), orgs[i:]...), orgs[:i]...)
	rep.ResumeAfter = ""
	traces := map[string]*auditTrace{}
	var runErr error
	last := "" // the last org whose batch ended (committed or failed)
rounds:
	for len(pending) > 0 {
		next := pending[:0]
		for _, org := range pending {
			left := time.Until(opts.Deadline)
			if rep.Batches >= opts.MaxBatches || left < auditPurgeMinBatch {
				rep.More = true
				rep.ResumeAfter = last
				break rounds
			}
			if err := ctx.Err(); err != nil {
				runErr = err
				rep.More, rep.ResumeAfter = true, last
				break rounds
			}
			tr := traces[org]
			if tr == nil {
				tr = &auditTrace{}
				traces[org] = tr
			}
			n, err := purgeAuditBatchWithin(ctx, db, org, applied[org], opts.Batch, left, tr)
			if err == errAuditPurgeBusy {
				rep.Skipped = true
				break rounds
			}
			if err != nil {
				if ctx.Err() != nil { // the batch failed (rolled back) because the run is stopping
					runErr = ctx.Err()
					rep.More, rep.ResumeAfter = true, last
					break rounds
				}
				last = org
				if rep.Failed == nil {
					rep.Failed = map[string]string{}
				}
				rep.Failed[org] = err.Error()
				continue // this org waits for the next run; the others go on
			}
			last = org
			rep.Batches++
			if auditPurgeAfterBatch != nil {
				auditPurgeAfterBatch(rep.Batches)
			}
			if n > 0 {
				rep.Deleted[org] += n
				rep.Total += n
			}
			if n == int64(opts.Batch) {
				next = append(next, org)
			}
		}
		pending = next
	}
	return rep, runErr
}
