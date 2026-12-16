package engine

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Find-or-create in database isolation mode (contract 0162 §2, amending 0160 §4). A unit of work reads an
// organisation's records under the snapshot of its first read of them, so a lock taken later (a hook's LockKey, a
// flow's read lock, the member record sync, a tree's lock, the outlet limit) is checked against a snapshot of the
// control database taken when the unit of work starts: a lock whose last holder committed after it fails the attempt
// with 40001, and the next attempt takes that lock first, before its snapshot, so its reads include the holder's rows.

// freshRelocks are the locks earlier attempts of one unit of work found stale, by mark.
type freshRelocks struct {
	marks []string
	locks map[string]store.Relock
}

func (r *freshRelocks) add(f *store.FreshLocks) {
	if f == nil {
		return
	}
	marks, locks := f.Stale()
	for _, m := range marks {
		if r.locks == nil {
			r.locks = map[string]store.Relock{}
		}
		if _, ok := r.locks[m]; !ok {
			r.marks = append(r.marks, m)
		}
		r.locks[m] = locks[m]
	}
}

// isolationCache is the recorded mode, read once a mode is recorded (it changes only with the kernel stopped).
type isolationCache struct {
	mu   sync.Mutex
	mode atomic.Pointer[string]
}

// databaseMode reports whether the installation stores organisations in database mode. Until a mode is recorded (a
// fresh database before its first migration) it is shared and asked again next time.
func (e *Engine) databaseMode(ctx context.Context, q pg.Querier) (bool, error) {
	if m := e.isolation.mode.Load(); m != nil {
		return *m == store.IsolationDatabase, nil
	}
	e.isolation.mu.Lock()
	defer e.isolation.mu.Unlock()
	if m := e.isolation.mode.Load(); m != nil {
		return *m == store.IsolationDatabase, nil
	}
	st, err := store.RecordedIsolation(ctx, q) // in the attempt's transaction, never on a second connection
	if err != nil {
		return false, err
	}
	if st.Origin != "" {
		e.isolation.mode.Store(&st.Mode)
	}
	return st.Mode == store.IsolationDatabase, nil
}

// startFresh begins an attempt in database mode: it takes the locks earlier attempts found stale (sorted by mark, so
// two units of work take them in one order), then reads the start snapshot. Outside database mode it returns nil.
func (e *Engine) startFresh(ctx context.Context, tx *pg.Tx, relocks *freshRelocks) (*store.FreshLocks, error) {
	db, err := e.databaseMode(ctx, tx)
	if err != nil || !db {
		return nil, err
	}
	marks := append([]string(nil), relocks.marks...)
	slices.Sort(marks)
	for _, m := range marks {
		if err := relocks.locks[m](ctx, tx); err != nil {
			return nil, err
		}
	}
	snap, err := store.StartSnapshot(ctx, tx)
	if err != nil {
		return nil, err
	}
	return &store.FreshLocks{Snapshot: snap}, nil
}
