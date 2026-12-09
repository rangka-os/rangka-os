package server

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// runAuditPurgeJob deletes audit entries past each org's retention (rangka-os#418): the scheduler enqueues it once per
// hour for the installation. A run bounded by its batches or time leaves the rest to the next hour; a run whose batch
// finds another purge's batch running stops; an org whose batch fails is logged, named in the result and tried again next
// hour. The job is installation-wide (org ""): no org's job list or event stream shows it, and the counts per org go
// to each org's own audit.purged entry (contract 0112).
func (s *Server) runAuditPurgeJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, "")
	var opts store.AuditPurgeOpts
	if d, ok := ctx.Deadline(); ok {
		opts.Deadline = d
	}
	opts.StartAfter = auditPurgeCursor(ctx, s.DB, j.ID)
	rep, err := store.PurgeAudit(ctx, s.DB, s.Engine.AuditRetentionDays, opts)
	if rep.Total > 0 {
		s.Cfg.Logf("audit: purged %d entries past retention (%d batches, more left: %v)", rep.Total, rep.Batches, rep.More)
	}
	for org, msg := range rep.Failed {
		s.Cfg.Logf("audit: purge of org %q failed, tried again next hour: %s", org, msg)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": rep.Total, "batches": rep.Batches, "more": rep.More, "skipped": rep.Skipped,
		"failed": rep.Failed, "resume_after": rep.ResumeAfter}, nil
}

// auditPurgeCursorTimeout bounds the cursor lookup: a lock on rk_jobs costs the run its resume point, not its budget.
const auditPurgeCursorTimeout = 2 * time.Second

// auditPurgeCursor is where the last audit purge before job id stopped: the resume_after of the latest completed
// audit_purge job, "" when it finished, there is none or the lookup took longer than auditPurgeCursorTimeout. The next
// run starts after that org (contract 0112 §4). Failed, cancelled and killed runs are not completed and never move the
// cursor; a skipped run completes with no resume_after, so the run after it starts from the first org.
func auditPurgeCursor(ctx context.Context, db pg.Querier, id int64) string {
	ctx, cancel := context.WithTimeout(ctx, auditPurgeCursorTimeout)
	defer cancel()
	res, err := db.Query(ctx, `select coalesce(result->>'resume_after', '') from rk_jobs
		where kind = $1 and state = 'completed' and id < $2 order by id desc limit 1`, jobs.AuditPurgeKind, id)
	if err != nil || len(res.Rows) != 1 {
		return ""
	}
	s, _ := res.Rows[0][0].(string)
	return s
}
