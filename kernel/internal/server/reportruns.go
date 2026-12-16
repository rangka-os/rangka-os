package server

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// runReportRunJob computes one background report run (contract 0154 §6). A failure the request path would answer
// fails the run at once; another error is retried by the queue, and on the last attempt the run fails.
func (s *Server) runReportRunJob(ctx context.Context, j *jobs.Job) (any, error) {
	id := meta.Str(j.Args, "report_run")
	last := j.Attempt >= j.MaxAttempts
	if err := s.Engine.RunReportRun(ctx, j.Org, id, last); err != nil {
		if last {
			if ferr := s.Engine.FailReportRun(context.WithoutCancel(ctx), j.Org, id); ferr != nil {
				s.Engine.Log("report run %s: %v", id, ferr)
			}
		}
		return nil, err
	}
	return map[string]any{"report_run": id}, nil
}

// runReportRunPurgeJob deletes the background report runs whose 24 hours passed, for every organisation (contract
// 0154 §6); the scheduler enqueues it once per hour. A run cut short by its deadline leaves the rest to the next hour.
func (s *Server) runReportRunPurgeJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, "")
	var deadline time.Time
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	n, err := store.PurgeReportRuns(ctx, s.DB, s.Engine.Now(), deadline)
	if n > 0 {
		s.Cfg.Logf("report runs: purged %d expired", n)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": n}, nil
}
