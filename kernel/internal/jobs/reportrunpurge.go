package jobs

import (
	"context"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// ReportRunPurgeKind is the job kind of the hourly purge of expired background report runs (contract 0154 §6); its
// handler is the server's.
const ReportRunPurgeKind = "report_run_purge"

// reportRunPurgeTick enqueues one installation-wide report_run_purge job per hour, as auditPurgeTick does: unique per
// hour across instances and restarts, skipped while the scheduler is paused (the next hour's run catches up).
func (s *Scheduler) reportRunPurgeTick(ctx context.Context, now time.Time, pause PauseState) {
	if !s.ReportRunPurge {
		return
	}
	slot := now.Truncate(time.Hour)
	s.mu.Lock()
	done := !slot.After(s.reportRunPurgeLast)
	s.mu.Unlock()
	if done {
		return
	}
	if pause.skips(slot) {
		s.Log("scheduler: paused: skipped report run purge due %s", slot.UTC().Format(time.RFC3339))
	} else if _, err := s.Q.Enqueue(ctx, nil, ReportRunPurgeKind, "", map[string]any{"slot": slot.UTC().Format(time.RFC3339)},
		engine.EnqueueOpts{MaxAttempts: 1, UniqueKey: ReportRunPurgeKind + ":" + strconv.FormatInt(slot.Unix(), 10)}); err != nil {
		s.Log("scheduler: report run purge: %v", err)
		return // tried again on the next tick
	}
	s.mu.Lock()
	s.reportRunPurgeLast = slot
	s.mu.Unlock()
}
