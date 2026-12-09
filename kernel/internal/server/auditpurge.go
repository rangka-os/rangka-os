package server

import (
	"context"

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
		"failed": rep.Failed}, nil
}
