package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// A deferred run (contract 0092 §8, a rate-limit wait) is not an attempt: a job with max_attempts 2 can wait many
// times and still have both attempts, and no error entry is written for a wait.
func TestDeferDoesNotUseAttempts(t *testing.T) {
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	q := New(db, 1, 1)
	waits := 0
	q.Handlers["w"] = func(ctx context.Context, j *Job) (any, error) {
		if waits < 5 {
			waits++
			return nil, &Defer{After: time.Millisecond, Reason: "rate"}
		}
		return "done", nil
	}
	id, err := q.Enqueue(ctx, nil, "w", "o1", nil, engine.EnqueueOpts{MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && waits <= 5; i++ {
		if _, err := db.Exec(ctx, "update rk_jobs set scheduled_at = now() where id = $1 and state = 'available'", id); err != nil {
			t.Fatal(err)
		}
		if _, err := q.RunOne(ctx); err != nil {
			t.Fatal(err)
		}
	}
	res, err := db.Query(ctx, "select state, attempt, jsonb_array_length(errors) from rk_jobs where id = $1", id)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Rows[0]
	if r[0] != "completed" || r[1].(int64) != 1 || r[2].(int64) != 0 {
		t.Fatalf("after 5 waits: state %v attempt %v errors %v, want completed 1 0", r[0], r[1], r[2])
	}
}
