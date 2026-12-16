package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// ReportRun is one row of rk_report_runs (contract 0154 §4): a report or pivot computed by a report_run job as the
// person who started it, kept 24 hours.
type ReportRun struct {
	ID         string
	Org        string
	Source     string // report | pivot
	Name       string // the report, or the pivot's model
	Input      map[string]any
	CacheKey   string
	Scope      string
	State      string // queued | running | ready | failed
	Error      map[string]any
	Meta       map[string]any
	RowCount   int64
	Truncated  bool
	Size       int64
	CreatedBy  string
	JobID      int64
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
	ExpiresAt  time.Time
}

// Report run states (contract 0154 §4).
const (
	ReportRunQueued  = "queued"
	ReportRunRunning = "running"
	ReportRunReady   = "ready"
	ReportRunFailed  = "failed"
)

// ReportRunKeep is how long a run is kept: from its start while open, from its end once ended (contract 0154 §1).
const ReportRunKeep = 24 * time.Hour

// reportRunCols are every column but result (read on its own, it can be megabytes).
const reportRunCols = `id, org_id, source, name, input, cache_key, scope, state, error, meta, row_count, truncated, size, created_by,
	coalesce(job_id, 0), created_at, started_at, finished_at, expires_at`

// NewReportRunID is rrn_<random>.
func NewReportRunID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "rrn_" + hex.EncodeToString(b)
}

func scanReportRun(r []any) *ReportRun {
	x := &ReportRun{ID: str(r[0]), Org: str(r[1]), Source: str(r[2]), Name: str(r[3]), CacheKey: str(r[5]), Scope: str(r[6]),
		State: str(r[7]), RowCount: toInt(r[10]), Size: toInt(r[12]), CreatedBy: str(r[13]), JobID: toInt(r[14])}
	x.Input, _ = r[4].(map[string]any)
	x.Error, _ = r[8].(map[string]any)
	x.Meta, _ = r[9].(map[string]any)
	x.Truncated, _ = r[11].(bool)
	x.CreatedAt, _ = r[15].(time.Time)
	if t, ok := r[16].(time.Time); ok {
		x.StartedAt = &t
	}
	if t, ok := r[17].(time.Time); ok {
		x.FinishedAt = &t
	}
	x.ExpiresAt, _ = r[18].(time.Time)
	return x
}

// InsertReportRun stores a new queued run (its expiry ReportRunKeep after CreatedAt).
func InsertReportRun(ctx context.Context, q pg.Querier, x *ReportRun) error {
	if x.ID == "" {
		x.ID = NewReportRunID()
	}
	if x.CreatedAt.IsZero() {
		x.CreatedAt = time.Now()
	}
	x.State, x.ExpiresAt = ReportRunQueued, x.CreatedAt.Add(ReportRunKeep)
	_, err := q.Query(ctx, `insert into rk_report_runs (id, org_id, source, name, input, cache_key, scope, state, created_by, created_at, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		x.ID, x.Org, x.Source, x.Name, pg.JSON{V: x.Input}, x.CacheKey, x.Scope, x.State, x.CreatedBy, x.CreatedAt, x.ExpiresAt)
	return err
}

// SetReportRunJob records the job of a run.
func SetReportRunJob(ctx context.Context, q pg.Querier, org, id string, job int64) error {
	_, err := q.Exec(ctx, "update rk_report_runs set job_id = $3 where org_id = $1 and id = $2", org, id, job)
	return err
}

// GetReportRun reads one run of org without its result; nil when there is none (or it expired).
func GetReportRun(ctx context.Context, q pg.Querier, org, id string, now time.Time) (*ReportRun, error) {
	res, err := q.Query(ctx, "select "+reportRunCols+" from rk_report_runs where org_id = $1 and id = $2 and expires_at > $3", org, id, now)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return scanReportRun(res.Rows[0]), nil
}

// FindReportRun is the newest run of by under key that has not expired and is open or, when ready is true, ready; nil
// when there is none (contract 0154 §3).
func FindReportRun(ctx context.Context, q pg.Querier, org, by, key string, ready bool, now time.Time) (*ReportRun, error) {
	states := []string{ReportRunQueued, ReportRunRunning}
	if ready {
		states = append(states, ReportRunReady)
	}
	res, err := q.Query(ctx, "select "+reportRunCols+` from rk_report_runs where org_id = $1 and created_by = $2 and cache_key = $3
		and state = any($4) and expires_at > $5 order by created_at desc limit 1`, org, by, key, states, now)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return scanReportRun(res.Rows[0]), nil
}

// OpenReportRuns counts the queued or running runs of org that have not expired, and those of by.
func OpenReportRuns(ctx context.Context, q pg.Querier, org, by string, now time.Time) (all, mine int, err error) {
	res, err := q.Query(ctx, `select count(*), count(*) filter (where created_by = $2) from rk_report_runs
		where org_id = $1 and state in ('queued', 'running') and expires_at > $3`, org, by, now)
	if err != nil {
		return 0, 0, err
	}
	return int(toInt(res.Rows[0][0])), int(toInt(res.Rows[0][1])), nil
}

// ListReportRuns lists by's runs that have not expired, newest first (of source and name when given).
func ListReportRuns(ctx context.Context, q pg.Querier, org, by, source, name string, limit int, now time.Time) ([]*ReportRun, error) {
	res, err := q.Query(ctx, "select "+reportRunCols+` from rk_report_runs where org_id = $1 and created_by = $2 and expires_at > $3
		and ($4 = '' or source = $4) and ($5 = '' or name = $5) order by created_at desc limit $6`, org, by, now, source, name, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*ReportRun, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanReportRun(r))
	}
	return out, nil
}

// StartReportRun marks a queued run running; false when it is not queued or running any more (a retry runs it again).
func StartReportRun(ctx context.Context, q pg.Querier, org, id string, now time.Time) (bool, error) {
	res, err := q.Query(ctx, `update rk_report_runs set state = 'running', started_at = coalesce(started_at, $3)
		where org_id = $1 and id = $2 and state in ('queued', 'running') returning 1`, org, id, now)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// FinishReportRun stores a running run's result and marks it ready, kept ReportRunKeep from now.
func FinishReportRun(ctx context.Context, q pg.Querier, x *ReportRun, result []byte, now time.Time) error {
	x.State, x.Size, x.FinishedAt, x.ExpiresAt = ReportRunReady, int64(len(result)), &now, now.Add(ReportRunKeep)
	_, err := q.Exec(ctx, `update rk_report_runs set state = 'ready', meta = $3, row_count = $4, truncated = $5, result = $6, size = $7,
		finished_at = $8, expires_at = $9, error = null where org_id = $1 and id = $2`,
		x.Org, x.ID, pg.JSON{V: x.Meta}, x.RowCount, x.Truncated, result, x.Size, now, x.ExpiresAt)
	return err
}

// FailReportRun marks an open run failed with code and message, kept ReportRunKeep from now; false when it was not
// open.
func FailReportRun(ctx context.Context, q pg.Querier, org, id, code, msg string, now time.Time) (bool, error) {
	res, err := q.Query(ctx, `update rk_report_runs set state = 'failed', error = $3, finished_at = $4, expires_at = $5, result = null, size = 0
		where org_id = $1 and id = $2 and state in ('queued', 'running') returning 1`,
		org, id, pg.JSON{V: map[string]any{"code": code, "message": msg}}, now, now.Add(ReportRunKeep))
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// ReportRunResult reads a run's stored result (gzip); nil when it has none.
func ReportRunResult(ctx context.Context, q pg.Querier, org, id string) ([]byte, error) {
	res, err := q.Query(ctx, "select result from rk_report_runs where org_id = $1 and id = $2", org, id)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	b, _ := res.Rows[0][0].([]byte)
	return b, nil
}

// ReportRunPurgeBatch is how many expired runs one statement of the purge deletes (contract 0154 §6).
const ReportRunPurgeBatch = 500

// PurgeReportRuns deletes the runs of every organisation whose expiry passed before now, ReportRunPurgeBatch at a
// time, until none is left, ctx ends or deadline passes (zero: none); it answers how many it deleted.
func PurgeReportRuns(ctx context.Context, q pg.Querier, now, deadline time.Time) (int, error) {
	total := 0
	for {
		res, err := q.Query(ctx, `delete from rk_report_runs where id in (select id from rk_report_runs where expires_at <= $1
			order by expires_at limit $2) returning 1`, now, ReportRunPurgeBatch)
		if err != nil {
			return total, err
		}
		total += len(res.Rows)
		if len(res.Rows) < ReportRunPurgeBatch || ctx.Err() != nil || !deadline.IsZero() && time.Now().After(deadline) {
			return total, nil
		}
	}
}

// DropReportRuns deletes every run of org (an erasure, contract 0154 §4: a cached copy must not outlive the data).
func DropReportRuns(ctx context.Context, q pg.Querier, org string) error {
	_, err := q.Exec(ctx, "delete from rk_report_runs where org_id = $1", org)
	return err
}
