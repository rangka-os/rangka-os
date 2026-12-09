package store

import (
	"context"
	"fmt"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Audit retention (rangka-os#418): rk_audit rows older than their org's audit.retention_days are deleted by an
// hourly purge, in small batches, one purge at a time across all kernel instances.

const (
	// AuditRetentionFloorDays is the shortest retention the purge ever applies, whatever the configuration says
	// (system.json audit.retention_days minimum). The delete statement enforces it again in SQL.
	AuditRetentionFloorDays = 30
	// AuditRetentionDefaultDays is audit.retention_days when nothing sets it (system.json default).
	AuditRetentionDefaultDays = 365
	// AuditPurgeBatch is how many rows one delete statement removes.
	AuditPurgeBatch = 5000
	// AuditPurgeMaxBatches bounds the batches of one run (AuditPurgeBatch * this rows); the rest waits for the next run.
	AuditPurgeMaxBatches = 200
	// AuditPurgeBudget bounds how long one run deletes before it stops and leaves the rest to the next run.
	AuditPurgeBudget = 20 * time.Second
)

// auditPurgeLockKey is the advisory lock every batch takes with pg_try_advisory_xact_lock: while one instance purges,
// another one's batch finds it taken and that run stops, so two purges never work at the same time.
const auditPurgeLockKey = "rk_audit_purge"

// AuditPurgeOpts bounds one purge run. Zero values take the defaults above.
type AuditPurgeOpts struct {
	Batch      int
	MaxBatches int
	Deadline   time.Time // zero = now + AuditPurgeBudget; a later one is cut to that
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
}

// ClampAuditRetention is the retention the purge applies for a configured value: the default when unset (<= 0),
// never below AuditRetentionFloorDays.
func ClampAuditRetention(days int) int {
	if days <= 0 {
		days = AuditRetentionDefaultDays
	}
	if days < AuditRetentionFloorDays {
		days = AuditRetentionFloorDays
	}
	return days
}

// AuditOrgs lists the orgs that have audit rows ("" included when there are installation-wide rows): a skip scan
// over rk_audit_org_at_idx, so finding them never reads the whole table.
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
	return out, nil
}

// auditPurgeAfterBatch, when set (tests only), is called after each committed batch with the run's batch count.
var auditPurgeAfterBatch func(batches int)

// errAuditPurgeBusy: another purge holds the lock.
var errAuditPurgeBusy = fmt.Errorf("another audit purge is running")

// purgeAuditBatch deletes, in its own short transaction, up to batch of org's rows older than days (never fewer than
// AuditRetentionFloorDays, by the database clock), oldest first. Rows another transaction has locked are skipped, so
// two deletes never wait on each other. errAuditPurgeBusy when another purge holds the lock.
func purgeAuditBatch(ctx context.Context, db *pg.Pool, org string, days, batch int) (int64, error) {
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
	if _, err := tx.Exec(ctx, "set local lock_timeout = '2s'"); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = '15s'"); err != nil {
		return 0, err
	}
	del, err := tx.Exec(ctx, `delete from rk_audit where id in (
		select id from rk_audit where org_id = $1 and at < now() - make_interval(days => greatest($2::int, $3::int))
		order by at limit $4 for update skip locked)`, org, days, AuditRetentionFloorDays, batch)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return del.RowsAffected(), nil
}

// PurgeAudit deletes every org's audit rows older than retention(org) days (clamped by ClampAuditRetention), batch
// by batch, until no old row is left, MaxBatches ran or Deadline passed. Each org that lost rows gets one
// audit.purged entry with the count, in its own log (never an installation-wide entry naming other orgs). ctx must
// not be limited to one org (pg.WithOrg(ctx, "")).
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
	orgs, err := AuditOrgs(ctx, db)
	if err != nil {
		return rep, err
	}
	var runErr error
	// applied is the retention each org was purged with: the summary names that value even when the configuration
	// changed during the run (the next run uses the new one)
	applied := map[string]int{}
orgs:
	for _, org := range orgs {
		days := ClampAuditRetention(retention(org))
		applied[org] = days
		for {
			if rep.Batches >= opts.MaxBatches || time.Now().After(opts.Deadline) {
				rep.More = true
				break orgs
			}
			if err := ctx.Err(); err != nil {
				runErr = err
				break orgs
			}
			n, err := purgeAuditBatch(ctx, db, org, days, opts.Batch)
			if err == errAuditPurgeBusy {
				rep.Skipped = true
				break orgs
			}
			if err != nil {
				runErr = err
				break orgs
			}
			rep.Batches++
			if auditPurgeAfterBatch != nil {
				auditPurgeAfterBatch(rep.Batches)
			}
			if n > 0 {
				rep.Deleted[org] += n
				rep.Total += n
			}
			if n < int64(opts.Batch) {
				break
			}
		}
	}
	// the summaries are written even when the run stopped early: the rows are gone either way
	for _, org := range orgs {
		n := rep.Deleted[org]
		if n == 0 {
			continue
		}
		days := applied[org]
		summary := fmt.Sprintf("%d entri audit lebih lama dari %d hari dihapus", n, days)
		if err := Audit(context.WithoutCancel(ctx), db, org, "system", "audit.purged", "rk_audit", summary,
			map[string]any{"deleted": n, "retention_days": days}); err != nil && runErr == nil {
			runErr = err
		}
	}
	return rep, runErr
}
