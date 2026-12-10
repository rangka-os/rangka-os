package engine

import (
	"context"
	"errors"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
)

// FlowError is a flow run that failed (contract 0131 §1.1): the flow, the record whose event started it
// ("model/name", "" for a manual or scheduled run) and the cause. Its message is the cause's, so answers and logs read
// as before; errors.As and errors.Is see through it.
type FlowError struct {
	Flow   string
	Record string
	Err    error
}

func (f *FlowError) Error() string { return f.Err.Error() }
func (f *FlowError) Unwrap() error { return f.Err }

// flowError wraps err as the failure of flow, unless it is nil or already names a flow (a nested run's).
func flowError(flow, record string, err error) error {
	if err == nil {
		return nil
	}
	var fe *FlowError
	if errors.As(err, &fe) {
		return err
	}
	return &FlowError{Flow: flow, Record: record, Err: err}
}

// captureFlow enters a unit of work's final error in the error log when a flow failed in it, once the retries of
// run are over: a conflict that a retry fixed is no failure, and one that ran out of retries is the write_conflict
// answer, not a flow fault. A run cut short by its caller is not entered.
func (e *Engine) captureFlow(ctx context.Context, a Actor, err error) {
	var fe *FlowError
	if e.Errors == nil || !errors.As(err, &fe) || errors.Is(err, context.Canceled) {
		return
	}
	ent := errlog.Entry{Org: a.Org, Source: errlog.SourceFlow, Kind: fe.Flow, Flow: fe.Flow, Message: err.Error(), Actor: a.ID}
	if m, name, ok := strings.Cut(fe.Record, "/"); ok {
		ent.Model, ent.Record = m, name
	}
	var se *StatusError
	var ve *ValidationError
	var pe *PermissionError
	switch {
	case errors.As(err, &pe):
		ent.Code = "permission_denied"
	case errors.As(err, &ve):
		ent.Code = "validation_failed"
	case errors.As(err, &se):
		ent.Code = se.Code
	}
	e.Errors.Capture(ctx, ent)
}
