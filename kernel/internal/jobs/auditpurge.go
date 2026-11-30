package jobs

import (
	"context"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// AuditPurgeEvery is how often the audit log is purged past each org's audit.retention_days (rangka-os#418).
const AuditPurgeEvery = time.Hour

// AuditPurgeKind is the job kind of the purge; its handler is the server's.
const AuditPurgeKind = "audit_purge"

// auditPurgeTick enqueues one installation-wide audit_purge job per hour. The unique key (the hour) makes several
// kernel instances and restarts enqueue it once; the job itself takes the purge lock, so a slow run and the next
// hour's never delete at the same time. A paused scheduler (contract 0070) skips the hour: nothing is deleted
// while an operator holds the installation still, and the next hour's run catches up.
func (s *Scheduler) auditPurgeTick(ctx context.Context, now time.Time, pause PauseState) {
	if !s.AuditPurge {
		return
	}
	slot := now.Truncate(AuditPurgeEvery)
	s.mu.Lock()
	done := !slot.After(s.auditPurgeLast)
	s.mu.Unlock()
	if done {
		return
	}
	if pause.skips(slot) {
		s.Log("scheduler: paused: skipped audit purge due %s", slot.UTC().Format(time.RFC3339))
	} else if _, err := s.Q.Enqueue(ctx, nil, AuditPurgeKind, "", map[string]any{"slot": slot.UTC().Format(time.RFC3339)},
		engine.EnqueueOpts{MaxAttempts: 1, UniqueKey: AuditPurgeKind + ":" + strconv.FormatInt(slot.Unix(), 10)}); err != nil {
		s.Log("scheduler: audit purge: %v", err)
		return // tried again on the next tick
	}
	s.mu.Lock()
	s.auditPurgeLast = slot
	s.mu.Unlock()
}
