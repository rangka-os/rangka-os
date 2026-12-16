package pg

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// The request profiler's hook (contract 0155 §5). A Recorder on a statement's context is told every statement run
// with that context, but only while Profiling counts a running recording: with none, the statement path reads one
// atomic counter and nothing else (no context lookup, no clock, no allocation).

// Recorder receives the statements of one profiled request. sql is the statement as the kernel sent it, never with
// its values: params is how many there were. rows is the command tag's count. It may be called from several
// goroutines at once.
type Recorder interface {
	Statement(sql string, params int, d time.Duration, rows int64, err error)
}

// profiling counts the recordings running in this process (any organisation): 0 keeps the gate shut.
var profiling atomic.Int32

// Profiling adds delta (+1 when a recording starts in this process, -1 when it ends) to the count the gate reads.
func Profiling(delta int32) { profiling.Add(delta) }

// ProfilingOn reports whether any recording runs in this process.
func ProfilingOn() bool { return profiling.Load() != 0 }

type recorderKey struct{}

// WithRecorder returns ctx whose statements are told to rec while a recording runs.
func WithRecorder(ctx context.Context, rec Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, rec)
}

// recorderOf is the gate: nil at the cost of one atomic load when no recording runs, else the context's recorder.
func recorderOf(ctx context.Context) Recorder {
	if profiling.Load() == 0 {
		return nil
	}
	rec, _ := ctx.Value(recorderKey{}).(Recorder)
	return rec
}

// rowsOf is the row count of a result (0 when there is none).
func rowsOf(res *Result) int64 {
	if res == nil {
		return 0
	}
	if res.Tag == "" {
		return int64(len(res.Rows))
	}
	return res.RowsAffected()
}

// SQLState is the SQLSTATE of a failed statement's server error, "error" for a failure the server did not answer
// (a broken connection, a cancelled context) and "" for nil.
func SQLState(err error) string {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "error"
}

// RecorderFrom returns the recorder WithRecorder put on ctx (nil when none), gate or not: the profiler's own reach for
// the request it records.
func RecorderFrom(ctx context.Context) Recorder {
	rec, _ := ctx.Value(recorderKey{}).(Recorder)
	return rec
}
