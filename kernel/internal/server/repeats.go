package server

import (
	"context"
	"fmt"
	"strconv"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// runRepeatJob makes one copy of a repeat (contract 0144 §5). The engine claims the copy in the transaction that
// makes it, so a retried or duplicated job makes it once.
func (s *Server) runRepeatJob(ctx context.Context, j *jobs.Job) (any, error) {
	seq, err := strconv.Atoi(fmt.Sprint(j.Args["seq"])) // a number however the args were decoded
	if err != nil || seq < 1 {
		return nil, &jobs.Permanent{Err: fmt.Errorf("repeat: bad seq %v", j.Args["seq"])}
	}
	return s.Engine.RunRepeat(ctx, j.Org, meta.Str(j.Args, "repeat"), seq, meta.Str(j.Args, "on"), j.Attempt >= j.MaxAttempts)
}

// runReminderJob fires one reminder (contract 0145 §5): once, whatever retries and workers do.
func (s *Server) runReminderJob(ctx context.Context, j *jobs.Job) (any, error) {
	return s.Engine.FireReminder(ctx, j.Org, meta.Str(j.Args, "reminder"), j.Attempt >= j.MaxAttempts)
}
