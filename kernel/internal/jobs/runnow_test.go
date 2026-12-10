package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// RunNow (contract 0139 §2): a request runs a job scheduled later right away; its timeout bounds the handler, and a
// call cut short is retryable for the workers; a job a worker holds is waited for; a finished one is only read.
func TestRunNow(t *testing.T) {
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	q := New(db, 1, 2)
	q.Handlers["fast"] = func(ctx context.Context, j *Job) (any, error) { return map[string]any{"ok": true}, nil }
	q.Handlers["slow"] = func(ctx context.Context, j *Job) (any, error) {
		select {
		case <-ctx.Done():
			return nil, errors.New("cut short: " + ctx.Err().Error())
		case <-time.After(5 * time.Second):
			return "late", nil
		}
	}
	later := engine.EnqueueOpts{RunAt: time.Now().Add(time.Hour)}
	id, err := q.Enqueue(ctx, nil, "fast", "o1", nil, later)
	if err != nil {
		t.Fatal(err)
	}
	o, err := q.RunNow(ctx, id, time.Second)
	if err != nil || o.State != "completed" || o.Result["ok"] != true {
		t.Fatalf("fast: %+v %v", o, err)
	}
	if o, err = q.RunNow(ctx, id, time.Second); err != nil || o.State != "completed" { // finished: read, not run again
		t.Fatalf("again: %+v %v", o, err)
	}
	if did, _ := q.RunOne(ctx); did {
		t.Fatal("a worker found the finished job")
	}
	id, err = q.Enqueue(ctx, nil, "slow", "o1", nil, later)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	o, err = q.RunNow(ctx, id, 200*time.Millisecond)
	if err != nil || o.State != "retryable" || o.Error == "" || time.Since(start) > 3*time.Second {
		t.Fatalf("slow: %+v %v after %s", o, err, time.Since(start))
	}
	// a job a worker holds: RunNow waits for its end
	id, err = q.Enqueue(ctx, nil, "fast", "o1", nil, later)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "update rk_jobs set state = 'running' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		db.Exec(context.Background(), "update rk_jobs set state = 'completed', result = '{\"by\": \"worker\"}' where id = $1", id)
	}()
	o, err = q.RunNow(ctx, id, time.Second)
	if err != nil || o.State != "completed" || o.Result["by"] != "worker" {
		t.Fatalf("held by a worker: %+v %v", o, err)
	}
}
