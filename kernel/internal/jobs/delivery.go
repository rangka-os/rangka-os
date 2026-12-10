package jobs

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// deliveryBatch bounds the schedules one tick enqueues; the rest stay due for the next tick.
const deliveryBatch = 200

// NextRun returns the function engine.Engine.NextRun needs: the first time after t that spec matches, in loc.
func NextRun(loc *time.Location) func(spec string, t time.Time) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	return func(spec string, t time.Time) (time.Time, error) {
		c, err := ParseCron(spec)
		if err != nil {
			return time.Time{}, err
		}
		return c.Next(t.In(loc)), nil
	}
}

// deliveryTick enqueues one "delivery" job for each schedule whose next run has come (contract 0121 §6), for the orgs
// the scheduler runs for (sandboxes never). Each schedule moves to its next cron time after now in the same
// transaction that enqueues its job, and only if no other instance moved it first; the job's unique key (org,
// schedule, slot) is the second guard. Missed slots collapse into one run for the latest; a paused scheduler (0070)
// skips the slot. Off unless Deliveries is set.
func (s *Scheduler) deliveryTick(ctx context.Context, now time.Time, pause PauseState) {
	if !s.Deliveries || s.Q == nil || s.Q.DB == nil {
		return
	}
	due, err := store.DueSchedules(pg.WithOrg(ctx, ""), s.Q.DB, now, deliveryBatch)
	if err != nil {
		s.Log("scheduler: due deliveries: %v", err)
		return
	}
	if len(due) == 0 {
		return
	}
	s.mu.Lock()
	orgs := map[string]bool{}
	for _, o := range s.orgList() {
		orgs[o] = true
	}
	limited := s.Orgs != nil || s.defaultOrg != ""
	s.mu.Unlock()
	for _, d := range due {
		if limited && !orgs[d.Org] {
			continue
		}
		octx := pg.WithOrg(ctx, d.Org)
		c, err := ParseCron(d.Cron)
		if err != nil {
			s.Log("scheduler: delivery %s: %s: %v; turned off", d.Org, d.ID, err)
			if err := store.DisableSchedule(octx, s.Q.DB, d.Org, d.ID); err != nil {
				s.Log("scheduler: delivery %s: %s: %v", d.Org, d.ID, err)
			}
			continue
		}
		// the latest slot at or before now: missed ones collapse into it
		slot := d.Next.In(s.Loc)
		for i := 0; i < 100000; i++ {
			n := c.Next(slot)
			if n.IsZero() || n.After(now) {
				break
			}
			slot = n
		}
		next := c.Next(now.In(s.Loc))
		if next.IsZero() || !next.After(slot) {
			next = c.Next(slot)
		}
		if pause.skips(slot) {
			s.Log("scheduler: paused: skipped delivery %s: %s due %s", d.Org, d.ID, slot.Format(time.RFC3339))
			if _, err := store.AdvanceSchedule(octx, s.Q.DB, d.Org, d.ID, d.Next, next); err != nil {
				s.Log("scheduler: delivery %s: %s: %v", d.Org, d.ID, err)
			}
			continue
		}
		if err := s.enqueueDelivery(octx, d, slot, next); err != nil {
			s.Log("scheduler: delivery %s: %s: %v", d.Org, d.ID, err)
		}
	}
}

// enqueueDelivery moves d to next and enqueues its run for slot, both or neither.
func (s *Scheduler) enqueueDelivery(ctx context.Context, d store.DueSchedule, slot, next time.Time) error {
	tx, err := s.Q.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a committed tx ignores it
	ok, err := store.AdvanceSchedule(ctx, tx, d.Org, d.ID, d.Next, next)
	if err != nil || !ok {
		return err
	}
	if _, err := s.Q.Enqueue(ctx, tx, engine.DeliveryJob, d.Org, engine.DeliveryJobArgs(d.ID, slot, ""), engine.DeliveryJobOpts(d.Org, d.ID, slot)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
