package store

import (
	"context"
	"sort"
	"sync"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Fresh locks (contract 0162 §2). In database isolation mode an organisation's records are read through postgres_fdw,
// whose remote transaction keeps the snapshot of the unit of work's first read of them (contract 0160 §4). A
// find-or-create that takes an advisory lock after that read would not see what the lock's previous holder committed,
// and could create a second record. So, in database mode, the engine takes a snapshot of the control database when a
// unit of work starts (before any record read), and every lock taken for a find-or-create then checks that the lock's
// last holder committed before that snapshot (rk_lock_fresh). When it did not, the statement fails with 40001, the
// engine runs the unit of work again, and the retry takes that lock before its snapshot, so it sees the holder's rows.
// In shared and schema mode every statement reads committed rows, a lock taken before the find is enough, and nothing
// here runs.

// FreshLocks is the start snapshot of one attempt of a unit of work and the locks that went stale in it.
type FreshLocks struct {
	Snapshot string
	mu       sync.Mutex
	stale    map[string]Relock
}

// Relock takes a lock again, first thing in the next attempt (before its snapshot).
type Relock func(ctx context.Context, q pg.Querier) error

type freshKey struct{}

// WithFreshLocks returns ctx whose locks check their last holder against snap.
func WithFreshLocks(ctx context.Context, f *FreshLocks) context.Context {
	return context.WithValue(ctx, freshKey{}, f)
}

func freshFrom(ctx context.Context) *FreshLocks {
	f, _ := ctx.Value(freshKey{}).(*FreshLocks)
	if f == nil || f.Snapshot == "" {
		return nil
	}
	return f
}

// Stale returns the locks that went stale in this attempt, ordered by mark (the order the next attempt takes them).
func (f *FreshLocks) Stale() ([]string, map[string]Relock) {
	f.mu.Lock()
	defer f.mu.Unlock()
	marks := make([]string, 0, len(f.stale))
	for m := range f.stale {
		marks = append(marks, m)
	}
	sort.Strings(marks)
	return marks, f.stale
}

// StartSnapshot is the control database's current snapshot, read first in a unit of work in database mode.
func StartSnapshot(ctx context.Context, q pg.Querier) (string, error) {
	res, err := q.Query(ctx, "select pg_current_snapshot()::text")
	if err != nil {
		return "", err
	}
	return str(res.Rows[0][0]), nil
}

// MarkFresh is called right after taking the lock named mark: in database mode it fails with 40001 when the lock's
// last holder committed after the unit of work started, and records relock for the next attempt. Outside database
// mode (no snapshot in ctx) it does nothing.
func MarkFresh(ctx context.Context, q pg.Querier, mark string, relock Relock) error {
	f := freshFrom(ctx)
	if f == nil {
		return nil
	}
	_, err := q.Exec(ctx, "select rk_lock_fresh($1, $2)", mark, f.Snapshot)
	if err != nil && pg.IsCode(err, "40001") && relock != nil {
		f.mu.Lock()
		if f.stale == nil {
			f.stale = map[string]Relock{}
		}
		f.stale[mark] = relock
		f.mu.Unlock()
	}
	return err
}

// PruneLockMarks deletes marks older than a day by the database's clock (the one that wrote them): no unit of work
// runs that long, so none can still need them.
func PruneLockMarks(ctx context.Context, q pg.Querier) (int, error) {
	res, err := q.Exec(ctx, "delete from rk_lock_marks where at < now() - interval '1 day'")
	if err != nil {
		return 0, err
	}
	return int(res.RowsAffected()), nil
}
