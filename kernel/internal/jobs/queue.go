// Package jobs is the queue and scheduler capability (system.rk queue: and scheduler:): jobs live in the
// rk_jobs table, workers claim them with FOR UPDATE SKIP LOCKED, failures retry with backoff, and cron
// schedules of flows enqueue jobs with a unique key so several kernel instances never double-run.
//
// The specification named River (riverqueue); the module proxy was unreachable at build time, so this is a
// small Postgres queue with River's job states (available, running, retryable, completed, discarded,
// cancelled) so the Console and status shapes do not change when River is swapped in.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/telemetry"
)

// Job is a claimed job.
type Job struct {
	ID          int64          `json:"id"`
	Kind        string         `json:"kind"`
	Org         string         `json:"org"`
	Args        map[string]any `json:"args"`
	Attempt     int            `json:"attempt"`
	MaxAttempts int            `json:"max_attempts"`
	// RequestID is the id of the request that queued the job ("" for the scheduler's and the kernel's own jobs,
	// contract 0131 §2).
	RequestID string `json:"request_id,omitempty"`
}

// Permanent is an error a retry cannot fix (a connector without its keys, a 4xx the action does not retry): the job
// is discarded at once, which is the dead-letter state.
type Permanent struct{ Err error }

func (p *Permanent) Error() string { return p.Err.Error() }
func (p *Permanent) Unwrap() error { return p.Err }

// RetryAfter is an error whose job runs again after After instead of the queue's backoff (a 429's Retry-After, or a
// job kind's own schedule, contract 0066 §3). On the last attempt the job is discarded as usual.
type RetryAfter struct {
	Err   error
	After time.Duration
}

func (r *RetryAfter) Error() string { return r.Err.Error() }
func (r *RetryAfter) Unwrap() error { return r.Err }

// Defer is a job that waited for something outside it (a rate limit, contract 0092 §8): it runs again after After,
// and the run is not counted as an attempt and leaves no error entry, so waiting never uses up max_attempts.
type Defer struct {
	After  time.Duration
	Reason string
}

func (d *Defer) Error() string { return "deferred: " + d.Reason }

type tickKey struct{}

// WithTickDeadline marks ctx as a tick's (contract 0040 §3): jobs it runs end by deadline. A schedule script takes
// its CPU from the tick's budget (contract 0108 §5).
func WithTickDeadline(ctx context.Context, deadline time.Time) context.Context {
	return context.WithValue(ctx, tickKey{}, deadline)
}

// TickDeadline is the end of the tick running a job; ok is false outside a tick (the serve loop's workers).
func TickDeadline(ctx context.Context) (deadline time.Time, ok bool) {
	deadline, ok = ctx.Value(tickKey{}).(time.Time)
	return deadline, ok
}

// Handler runs a job; its result is stored.
type Handler func(ctx context.Context, j *Job) (any, error)

// Queue runs workers over rk_jobs.
type Queue struct {
	DB          *pg.Pool
	Workers     int
	MaxAttempts int
	Backoff     func(attempt int) time.Duration
	Handlers    map[string]Handler
	Log         func(format string, args ...any)
	// Errors is the error log a failed run is entered in (contract 0131 §1); nil = none.
	Errors *errlog.Recorder
	// Tel counts and traces job runs (contract 0131 §3, §4); nil = none.
	Tel     *telemetry.Telemetry
	wake    chan struct{}
	wg      sync.WaitGroup
	running bool
	mu      sync.Mutex
}

// New makes a queue (workers from system.rk queue.workers, retries from queue.retries).
func New(db *pg.Pool, workers, retries int) *Queue {
	if workers <= 0 {
		workers = 2
	}
	if retries < 0 {
		retries = 3
	}
	return &Queue{DB: db, Workers: workers, MaxAttempts: retries + 1, Handlers: map[string]Handler{},
		Backoff: func(a int) time.Duration { return time.Duration(a*a) * time.Second }, Log: func(string, ...any) {}, wake: make(chan struct{}, 1)}
}

// Running reports whether workers were started.
func (q *Queue) Running() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running
}

// Enqueue inserts a job (in the caller's transaction when qr is a Tx). With a unique key an existing job
// with that key is returned instead.
func (q *Queue) Enqueue(ctx context.Context, qr pg.Querier, kind, org string, args map[string]any, opts engine.EnqueueOpts) (int64, error) {
	if qr == nil {
		qr = q.DB
	}
	max := opts.MaxAttempts
	if max <= 0 {
		max = q.MaxAttempts
	}
	runAt := opts.RunAt
	if runAt.IsZero() {
		runAt = time.Now()
	}
	var uk any
	if opts.UniqueKey != "" {
		uk = opts.UniqueKey
	}
	if args == nil {
		args = map[string]any{}
	}
	// the request that queued the job (contract 0131 §2): its failure is entered in the error log under that id
	res, err := qr.Query(ctx, `insert into rk_jobs (kind, org_id, args, max_attempts, unique_key, scheduled_at, request_id) values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (unique_key) where unique_key is not null do nothing returning id`, kind, org, pg.JSON{V: args}, max, uk, runAt, logx.RequestID(ctx))
	if err != nil {
		return 0, err
	}
	if len(res.Rows) == 0 {
		res, err = qr.Query(ctx, "select id from rk_jobs where unique_key = $1", uk)
		if err != nil || len(res.Rows) == 0 {
			return 0, err
		}
		return res.Rows[0][0].(int64), nil
	}
	id := res.Rows[0][0].(int64)
	store.Notify(ctx, qr, store.Event{Type: "job", Org: org, ID: strconv.FormatInt(id, 10), Kind: kind, State: "available"})
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return id, nil
}

// Start launches the workers; they stop when ctx ends.
func (q *Queue) Start(ctx context.Context) {
	q.mu.Lock()
	q.running = true
	q.mu.Unlock()
	for i := 0; i < q.Workers; i++ {
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			q.work(ctx)
		}()
	}
}

// Wait blocks until workers exit.
func (q *Queue) Wait() { q.wg.Wait() }

func (q *Queue) work(ctx context.Context) {
	for ctx.Err() == nil {
		did, err := q.RunOne(ctx)
		if err != nil && ctx.Err() == nil {
			q.Log("jobs: %v", err)
		}
		if did {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
			time.Sleep(50 * time.Millisecond) // let the enqueuing transaction commit
		case <-time.After(time.Second):
		}
	}
}

// RunOne claims and runs one due job; it reports whether there was one.
func (q *Queue) RunOne(ctx context.Context) (bool, error) {
	j, err := q.claim(ctx, `update rk_jobs set state = 'running', attempt = attempt + 1, attempted_at = now()
		where id = (select id from rk_jobs where state in ('available', 'retryable') and scheduled_at <= now()
			order by scheduled_at, id for update skip locked limit 1)
		returning id, kind, org_id, args, attempt, max_attempts, request_id`)
	if err != nil || j == nil {
		return false, err
	}
	_, uerr := q.execute(ctx, j, 0)
	return true, uerr
}

// claim runs a claiming update and reads the job it returns (nil when none).
func (q *Queue) claim(ctx context.Context, sql string, args ...any) (*Job, error) {
	res, err := q.DB.Query(ctx, sql, args...)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	r := res.Rows[0]
	j := &Job{ID: r[0].(int64), Kind: r[1].(string), Org: r[2].(string), Attempt: int(r[4].(int64)), MaxAttempts: int(r[5].(int64))}
	j.Args, _ = r[3].(map[string]any)
	j.RequestID, _ = r[6].(string)
	return j, nil
}

// Outcome is where a job stands after RunNow: its state, its result when completed and its last error.
type Outcome struct {
	State  string
	Result map[string]any
	Error  string
}

// RunNow runs job id in the caller's goroutine whatever its scheduled time, when it is available or retryable, as a
// worker would (contract 0139 §2: a run a person started sends its call within the request and goes on with the
// answer). timeout > 0 bounds the handler: a call cut short is a retryable failure and the queue takes it over. When
// a worker holds the job, RunNow waits for it, at most timeout plus two seconds (ten without a timeout). The outcome
// is read back from the job's row.
func (q *Queue) RunNow(ctx context.Context, id int64, timeout time.Duration) (Outcome, error) {
	j, err := q.claim(ctx, `update rk_jobs set state = 'running', attempt = attempt + 1, attempted_at = now()
		where id = (select id from rk_jobs where id = $1 and state in ('available', 'retryable') for update skip locked)
		returning id, kind, org_id, args, attempt, max_attempts, request_id`, id)
	if err != nil {
		return Outcome{}, err
	}
	if j != nil {
		if _, err := q.execute(ctx, j, timeout); err != nil {
			return Outcome{}, err
		}
	} else {
		wait := timeout + 2*time.Second
		if timeout <= 0 {
			wait = 10 * time.Second
		}
		for end := time.Now().Add(wait); time.Now().Before(end); {
			o, err := q.outcome(ctx, id)
			if err != nil || o.State != "running" {
				return o, err
			}
			select {
			case <-ctx.Done():
				return Outcome{}, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return q.outcome(ctx, id)
}

// outcome reads a job's state, result and last error.
func (q *Queue) outcome(ctx context.Context, id int64) (Outcome, error) {
	res, err := q.DB.Query(ctx, "select state, result, errors from rk_jobs where id = $1", id)
	if err != nil {
		return Outcome{}, err
	}
	if len(res.Rows) == 0 {
		return Outcome{}, fmt.Errorf("job %d not found", id)
	}
	r := res.Rows[0]
	o := Outcome{State: fmt.Sprint(r[0])}
	o.Result, _ = r[1].(map[string]any)
	if errs, ok := r[2].([]any); ok && len(errs) > 0 {
		if last, ok := errs[len(errs)-1].(map[string]any); ok {
			o.Error, _ = last["error"].(string)
		}
	}
	return o, nil
}

// execute runs a claimed job's handler (bounded by timeout when above zero) and records how it went: the first error is the
// handler's error, the second the bookkeeping's.
func (q *Queue) execute(ctx context.Context, j *Job, timeout time.Duration) (error, error) {
	q.event(ctx, j, "running")
	// the run's context (contract 0131 §2): its log lines and error log entries name the job and the request that
	// queued it; a job queued by no request gets a fresh request id, so its lines still join
	rid := j.RequestID
	if rid == "" {
		rid = logx.NewRequestID()
	}
	jctx := errlog.Track(logx.With(ctx, slog.String("request_id", rid), slog.Int64("job_id", j.ID)))
	jctx, span := q.Tel.StartSpan(jctx, "job "+j.Kind, telemetry.KindConsumer, "")
	span.Set("rangka.job.id", j.ID)
	span.Set("rangka.job.kind", j.Kind)
	span.Set("rangka.job.attempt", j.Attempt)
	span.Set("rangka.request_id", rid)
	started := time.Now()
	h := q.Handlers[j.Kind]
	var res any
	var err error
	if h == nil {
		err = fmt.Errorf("no handler for job kind %q", j.Kind)
	} else {
		hctx := jctx
		if timeout > 0 {
			var cancel context.CancelFunc
			hctx, cancel = context.WithTimeout(jctx, timeout)
			defer cancel()
		}
		res, err = safeRun(hctx, h, j)
	}
	if err == nil {
		_, uerr := q.DB.Query(ctx, "update rk_jobs set state = 'completed', finalized_at = now(), result = $2 where id = $1", j.ID, pg.JSON{V: res})
		q.event(ctx, j, "completed")
		q.Tel.JobDone(j.Kind, "completed", time.Since(started))
		span.End()
		return nil, uerr
	}
	var df *Defer
	if errors.As(err, &df) {
		after := df.After
		if after <= 0 {
			after = time.Second
		}
		_, uerr := q.DB.Query(ctx, `update rk_jobs set state = 'available', attempt = greatest(attempt - 1, 0),
			scheduled_at = now() + make_interval(secs => $2) where id = $1`, j.ID, after.Seconds())
		q.event(ctx, j, "available")
		q.Tel.JobDone(j.Kind, "deferred", time.Since(started))
		span.End()
		return err, uerr
	}
	// the stored error is redacted (contract 0131 §2): the job monitor shows it to the owner
	msg := logx.RedactString(err.Error())
	entry := map[string]any{"at": time.Now().UTC().Format(time.RFC3339), "attempt": j.Attempt, "error": msg}
	state := "retryable"
	var perm *Permanent
	if j.Attempt >= j.MaxAttempts || errors.As(err, &perm) {
		state = "discarded"
	}
	_, uerr := q.DB.Query(ctx, `update rk_jobs set state = $2, errors = errors || $3::jsonb,
		scheduled_at = case when $2 = 'retryable' then now() + make_interval(secs => $4) else scheduled_at end,
		finalized_at = case when $2 = 'discarded' then now() else null end where id = $1`,
		j.ID, state, pg.JSON{V: []any{entry}}, q.retryDelay(j, err).Seconds())
	q.event(ctx, j, state)
	q.Tel.JobDone(j.Kind, state, time.Since(started))
	span.Fail(msg)
	span.End()
	if !errlog.Captured(jctx) { // a flow job's failure is the engine's flow entry already
		level := errlog.LevelWarn // a retry may still succeed
		if state == "discarded" {
			level = errlog.LevelError
		}
		q.Errors.Capture(jctx, errlog.Entry{Org: j.Org, Source: errlog.SourceJob, Kind: j.Kind, Level: level, Message: msg, Attempt: j.Attempt})
	}
	q.Log("jobs: job %d (%s) attempt %d failed: %v", j.ID, j.Kind, j.Attempt, err)
	return err, uerr
}

// retryDelay is the wait before a failed job's next attempt: a RetryAfter's own, else the queue's backoff.
func (q *Queue) retryDelay(j *Job, err error) time.Duration {
	var ra *RetryAfter
	if errors.As(err, &ra) && ra.After > 0 {
		return ra.After
	}
	return q.Backoff(j.Attempt)
}

func safeRun(ctx context.Context, h Handler, j *Job) (out any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return h(ctx, j)
}

func (q *Queue) event(ctx context.Context, j *Job, state string) {
	store.Notify(ctx, q.DB, store.Event{Type: "job", Org: j.Org, ID: strconv.FormatInt(j.ID, 10), Kind: j.Kind, State: state})
}

// Counts returns jobs per state (River's states).
func (q *Queue) Counts(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{"available": 0, "running": 0, "retryable": 0, "completed": 0, "discarded": 0, "cancelled": 0}
	res, err := q.DB.Query(ctx, "select state, count(*) from rk_jobs group by state")
	if err != nil {
		return out, err
	}
	for _, r := range res.Rows {
		out[r[0].(string)] = r[1].(int64)
	}
	return out, nil
}

const jobCols = `id, kind, queue, state, attempt, max_attempts, created_at, scheduled_at, attempted_at, finalized_at, errors, args, org_id, result, request_id`

// jobOut is the job shape of CONTRACTS v0.1 decision 8, with the request that queued it and the job it replays
// (contract 0131 §2). Errors are redacted again on the way out: rows written before redaction may hold a secret.
func jobOut(m map[string]any, full bool) map[string]any {
	ts := func(v any) any {
		if t, ok := v.(time.Time); ok {
			return t.UTC().Format(time.RFC3339)
		}
		return nil
	}
	var lastErr any
	attempts := []any{}
	if l, ok := m["errors"].([]any); ok {
		for _, x := range l {
			e, ok := x.(map[string]any)
			if !ok {
				continue
			}
			msg, _ := e["error"].(string)
			msg = logx.RedactString(msg)
			lastErr = msg
			attempts = append(attempts, map[string]any{"at": e["at"], "attempt": e["attempt"], "error": msg})
		}
	}
	args, _ := m["args"].(map[string]any)
	out := map[string]any{"id": m["id"], "kind": m["kind"], "queue": m["queue"], "state": m["state"], "attempt": m["attempt"],
		"max_attempts": m["max_attempts"], "created_at": ts(m["created_at"]), "scheduled_at": ts(m["scheduled_at"]),
		"attempted_at": ts(m["attempted_at"]), "finished_at": ts(m["finalized_at"]), "error": lastErr, "args": m["args"], "org": m["org_id"],
		"result": m["result"], "request_id": m["request_id"], "replay_of": args["replay_of"]}
	if full {
		out["errors"] = attempts
	}
	return out
}

// States are the job states (River's).
var States = []string{"available", "running", "retryable", "completed", "discarded", "cancelled"}

// ListFilter narrows a job list (GET /api/v1/system/jobs, contract 0131 §2).
type ListFilter struct {
	State     string // one of States; "" = every state
	Kind      string // exact job kind
	Queue     string // exact queue
	RequestID string // the request that queued the job
	Query     string // a case-insensitive substring of the job id, kind or last error
	Before    int64  // only jobs with a smaller id (the next page)
	Since     time.Time
	Limit     int // default 50, at most 500
}

// ErrBadFilter is a filter value the list does not know.
var ErrBadFilter = errors.New("bad job filter")

// List returns recent jobs of org matching f, newest first, and the id to pass as Before for the next page (0 at the
// end). Installation-wide jobs (org "", the hourly audit_purge) are the operator's: an org's list shows them only when
// org is "" itself (contract 0112 §6). A non-empty actor keeps only jobs whose args.actor.id is that actor (members
// with a row scope see only what they queued).
func (q *Queue) List(ctx context.Context, org, actor string, f ListFilter) ([]map[string]any, int64, error) {
	if f.State != "" && !slices.Contains(States, f.State) {
		return nil, 0, ErrBadFilter
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 500 {
		f.Limit = 500
	}
	like := ""
	if s := strings.TrimSpace(f.Query); s != "" {
		if len(s) > 200 {
			s = s[:200]
		}
		like = "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(s)) + "%"
	}
	var since any
	if !f.Since.IsZero() {
		since = f.Since
	}
	res, err := q.DB.Query(ctx, `select `+jobCols+` from rk_jobs where ($1 = '' or state = $1) and org_id = $2
		and ($4 = '' or args->'actor'->>'id' = $4) and ($5 = '' or kind = $5) and ($6 = '' or queue = $6)
		and ($7 = '' or request_id = $7) and ($8 = 0 or id < $8) and ($9::timestamptz is null or created_at >= $9)
		and ($10 = '' or id::text like $10 or lower(kind) like $10 or lower(coalesce(errors->-1->>'error', '')) like $10)
		order by id desc limit $3`, f.State, org, f.Limit+1, actor, f.Kind, f.Queue, f.RequestID, f.Before, since, like)
	if err != nil {
		return nil, 0, err
	}
	out := []map[string]any{}
	var next int64
	for i, m := range res.Maps() {
		if i == f.Limit {
			next = out[len(out)-1]["id"].(int64)
			break
		}
		out = append(out, jobOut(m, false))
	}
	return out, next, nil
}

// Facets are the counts per state and the kinds and queues of org's own jobs (as List), for the job
// monitor's filters; actor as in List.
func (q *Queue) Facets(ctx context.Context, org, actor string) (counts map[string]int64, kinds, queues []string, err error) {
	counts = map[string]int64{}
	for _, s := range States {
		counts[s] = 0
	}
	res, err := q.DB.Query(ctx, `select state, kind, queue, count(*) from rk_jobs where org_id = $1
		and ($2 = '' or args->'actor'->>'id' = $2) group by state, kind, queue`, org, actor)
	if err != nil {
		return nil, nil, nil, err
	}
	seenK, seenQ := map[string]bool{}, map[string]bool{}
	kinds, queues = []string{}, []string{}
	for _, r := range res.Rows {
		counts[r[0].(string)] += r[3].(int64)
		if k := r[1].(string); !seenK[k] {
			seenK[k] = true
			kinds = append(kinds, k)
		}
		if qn := r[2].(string); !seenQ[qn] {
			seenQ[qn] = true
			queues = append(queues, qn)
		}
	}
	sort.Strings(kinds)
	sort.Strings(queues)
	return counts, kinds, queues, nil
}

// Get returns one job when List(org, actor) would show it, with every attempt's error, else nil.
func (q *Queue) Get(ctx context.Context, org, actor string, id int64) (map[string]any, error) {
	res, err := q.DB.Query(ctx, "select "+jobCols+` from rk_jobs where id = $1 and org_id = $2
		and ($3 = '' or args->'actor'->>'id' = $3)`, id, org, actor)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return jobOut(res.Maps()[0], true), nil
}

// ErrNotDead is a replay of a job that is not in the dead-letter state (discarded).
var ErrNotDead = errors.New("only a dead-lettered (discarded) job can be replayed")

// Replay enqueues a dead-lettered job of org again as a new job with the same kind and args (plus replay_of), so the
// dead-letter row stays as the record of what failed. A connector call is rendered again at send time, with the keys
// the org has now. The unique key makes a second replay of the same job return the first replay. 0, nil when org has
// no such job.
func (q *Queue) Replay(ctx context.Context, org string, id int64) (int64, error) {
	res, err := q.DB.Query(ctx, "select kind, args, state, max_attempts from rk_jobs where id = $1 and org_id = $2 and org_id <> ''", id, org)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	r := res.Rows[0]
	if r[2].(string) != "discarded" {
		return 0, ErrNotDead
	}
	args := map[string]any{}
	for k, v := range meta.AsMap(r[1]) {
		args[k] = v
	}
	args["replay_of"] = id
	return q.Enqueue(ctx, nil, r[0].(string), org, args, engine.EnqueueOpts{MaxAttempts: int(r[3].(int64)), UniqueKey: "replay:" + strconv.FormatInt(id, 10)})
}

// MarshalArgs is a helper for tests.
func MarshalArgs(v any) string { b, _ := json.Marshal(v); return string(b) }
