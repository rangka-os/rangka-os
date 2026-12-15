package jobs

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// repeatBatch bounds the repeats one tick reads and repeatCatchUp the missed copies one tick enqueues per repeat
// (contract 0144 §5); the rest stay due for the next tick. reminderBatch bounds the reminders one tick queues.
const (
	repeatBatch   = 200
	repeatCatchUp = 31
	reminderBatch = 500
)

// scheduledOrgs answers whether the scheduler runs for an org: the businesses of Orgs plus the default org, never a
// sandbox. All orgs pass when the scheduler was given no list (tests, single-org tools).
func (s *Scheduler) scheduledOrgs() func(org string) bool {
	s.mu.Lock()
	orgs := map[string]bool{}
	for _, o := range s.orgList() {
		orgs[o] = true
	}
	limited := s.Orgs != nil || s.defaultOrg != ""
	s.mu.Unlock()
	return func(org string) bool { return !limited || orgs[org] }
}

// repeatTick enqueues one "repeat" job for each copy whose day has come on the business clock (contract 0144 §5):
// in the same transaction it moves the repeat to its next copy, only if no other instance moved it first, and the
// job's unique key (org, repeat, copy) is the second guard. Each missed copy is enqueued on its own, oldest first. A
// copy due while the scheduler is paused (0070) is claimed skipped and never made. The job is due at the queue's now
// (no RunAt), never at the business date: under serve --today the two clocks are weeks apart. Off unless Repeats.
func (s *Scheduler) repeatTick(ctx context.Context, now time.Time, pause PauseState) {
	if !s.Repeats || s.Q == nil || s.Q.DB == nil {
		return
	}
	due, err := store.DueRepeats(pg.WithOrg(ctx, ""), s.Q.DB, now, repeatBatch)
	if err != nil {
		s.Log("scheduler: due repeats: %v", err)
		return
	}
	if len(due) == 0 {
		return
	}
	scheduled := s.scheduledOrgs()
	for _, d := range due {
		if !scheduled(d.Org) {
			continue
		}
		octx := pg.WithOrg(ctx, d.Org)
		seq, day := d.Seq, d.NextOn
		for i := 0; i < repeatCatchUp && day != ""; i++ {
			at := engine.RepeatAt(day, s.Loc)
			if at == nil || at.After(now) {
				break
			}
			// the copy right after this one, whatever its day: a missed copy is still made (§5)
			nextSeq, nextDay := engine.RepeatNext(d.StartOn, d.Frequency, d.EndOn, seq+1, "")
			var nextAt *time.Time
			reason := ""
			if nextDay == "" {
				reason = engine.RepeatEnded
			} else {
				nextAt = engine.RepeatAt(nextDay, s.Loc)
			}
			ok, err := s.takeRepeatCopy(octx, d, seq, day, nextSeq, nextDay, nextAt, reason, pause.skips(*at))
			if err != nil {
				s.Log("scheduler: repeat %s: %s: %v", d.Org, d.ID, err)
				break
			}
			if !ok { // another instance (or a change of the repeat) moved it first
				break
			}
			seq, day = nextSeq, nextDay
		}
	}
}

// takeRepeatCopy moves repeat d from copy seq to nextSeq and enqueues the job of copy seq, or, when skip (paused),
// claims it skipped: both or neither. ok is false when the repeat had moved already.
func (s *Scheduler) takeRepeatCopy(ctx context.Context, d store.DueRepeat, seq int, day string, nextSeq int, nextDay string, nextAt *time.Time,
	reason string, skip bool) (bool, error) {
	tx, err := s.Q.DB.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a committed tx ignores it
	ok, err := store.AdvanceRepeat(ctx, tx, d.Org, d.ID, seq, nextSeq, nextDay, nextAt, reason)
	if err != nil || !ok {
		return false, err
	}
	if skip {
		s.Log("scheduler: paused: skipped repeat %s: %s copy %d due %s", d.Org, d.ID, seq, day)
		res, err := tx.Query(ctx, "select model from rk_repeats where org_id = $1 and id = $2", d.Org, d.ID)
		if err != nil || len(res.Rows) == 0 {
			return false, err
		}
		model, _ := res.Rows[0][0].(string)
		if _, err := store.ClaimRepeatRun(ctx, tx, d.Org, d.ID, model, store.RepeatRun{Seq: seq, On: day, State: "skipped",
			Reason: engine.RepeatPaused, At: s.Now()}); err != nil {
			return false, err
		}
	} else if _, err := s.Q.Enqueue(ctx, tx, engine.RepeatJob, d.Org, engine.RepeatJobArgs(d.ID, seq, day), engine.RepeatJobOpts(d.Org, d.ID, seq)); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// reminderTick queues one "reminder" job for each pending reminder whose time has passed on the business clock
// (contract 0145 §5): the row moves pending -> queued in the transaction that enqueues the job, only if it is still
// pending, and the job's unique key is the second guard, so several instances and ticks queue it once. The job is due
// at the queue's now. While the scheduler is paused reminders wait (never skipped): the first tick after the pause
// queues them. Off unless Reminders.
func (s *Scheduler) reminderTick(ctx context.Context, now time.Time, pause PauseState) {
	if !s.Reminders || s.Q == nil || s.Q.DB == nil || pause.Paused {
		return
	}
	due, err := store.DueReminders(pg.WithOrg(ctx, ""), s.Q.DB, now, reminderBatch)
	if err != nil {
		s.Log("scheduler: due reminders: %v", err)
		return
	}
	scheduled := s.scheduledOrgs()
	for _, d := range due {
		if !scheduled(d.Org) {
			continue
		}
		if err := s.queueReminder(pg.WithOrg(ctx, d.Org), d); err != nil {
			s.Log("scheduler: reminder %s: %s: %v", d.Org, d.ID, err)
		}
	}
}

// queueReminder marks d queued and enqueues its job, both or neither.
func (s *Scheduler) queueReminder(ctx context.Context, d store.DueReminder) error {
	tx, err := s.Q.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a committed tx ignores it
	ok, err := store.QueueReminder(ctx, tx, d.Org, d.ID)
	if err != nil || !ok {
		return err
	}
	if _, err := s.Q.Enqueue(ctx, tx, engine.ReminderJob, d.Org, map[string]any{"reminder": d.ID}, engine.ReminderJobOpts(d.Org, d.ID)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
