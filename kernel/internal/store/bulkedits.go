package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// BulkEdit is one row of rk_bulk_edits (contract 0119 §4): one field set to one value on many records, run by a
// bulk_edit job in slices.
type BulkEdit struct {
	ID         string
	Org        string
	Model      string
	Field      string
	Value      any
	Names      []string
	State      string // queued | running | done | cancelled | failed
	Total      int
	Done       int // records processed; the next slice starts at Names[Done]
	Updated    int
	Failed     int
	Skipped    int
	Errors     []any // [{name, status, code, message, issues?}]
	Actor      map[string]any
	CreatedBy  string
	JobID      int64
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// Bulk edit states (contract 0119 §3).
const (
	BulkQueued    = "queued"
	BulkRunning   = "running"
	BulkDone      = "done"
	BulkCancelled = "cancelled"
	BulkFailed    = "failed"
)

// BulkEditEnded reports whether state is final.
func BulkEditEnded(state string) bool {
	return state == BulkDone || state == BulkCancelled || state == BulkFailed
}

const bulkEditCols = `id, org_id, model, field, value, names, state, total, done, updated, failed, skipped, errors, actor, created_by,
	coalesce(job_id, 0), created_at, started_at, finished_at`

// NewBulkEditID is blk_<random>.
func NewBulkEditID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "blk_" + hex.EncodeToString(b)
}

func scanBulkEdit(r []any) *BulkEdit {
	b := &BulkEdit{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Field: str(r[3]), Value: r[4], State: str(r[6]),
		Total: int(toInt(r[7])), Done: int(toInt(r[8])), Updated: int(toInt(r[9])), Failed: int(toInt(r[10])), Skipped: int(toInt(r[11])),
		CreatedBy: str(r[14]), JobID: toInt(r[15])}
	for _, n := range anyList(r[5]) {
		b.Names = append(b.Names, str(n))
	}
	b.Errors = anyList(r[12])
	b.Actor, _ = r[13].(map[string]any)
	b.CreatedAt, _ = r[16].(time.Time)
	if t, ok := r[17].(time.Time); ok {
		b.StartedAt = &t
	}
	if t, ok := r[18].(time.Time); ok {
		b.FinishedAt = &t
	}
	return b
}

func anyList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

// InsertBulkEdit writes a new queued bulk edit; it fills ID and CreatedAt.
func InsertBulkEdit(ctx context.Context, q pg.Querier, b *BulkEdit) error {
	if b.ID == "" {
		b.ID = NewBulkEditID()
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now()
	}
	b.State, b.Total = BulkQueued, len(b.Names)
	_, err := q.Query(ctx, `insert into rk_bulk_edits (id, org_id, model, field, value, names, state, total, actor, created_by, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		b.ID, b.Org, b.Model, b.Field, pg.JSON{V: b.Value}, pg.JSON{V: b.Names}, b.State, b.Total, pg.JSON{V: b.Actor}, b.CreatedBy, b.CreatedAt)
	return err
}

// SetBulkEditJob records the queue job that runs b.
func SetBulkEditJob(ctx context.Context, q pg.Querier, id string, job int64) error {
	_, err := q.Query(ctx, "update rk_bulk_edits set job_id = $2 where id = $1", id, job)
	return err
}

// GetBulkEdit loads one bulk edit of org; nil when there is none.
func GetBulkEdit(ctx context.Context, q pg.Querier, org, id string) (*BulkEdit, error) {
	res, err := q.Query(ctx, "select "+bulkEditCols+" from rk_bulk_edits where org_id = $1 and id = $2", org, id)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return scanBulkEdit(res.Rows[0]), nil
}

// ListBulkEdits lists the newest bulk edits createdBy started in org, of model when it is not "".
func ListBulkEdits(ctx context.Context, q pg.Querier, org, createdBy, model string, limit int) ([]*BulkEdit, error) {
	res, err := q.Query(ctx, "select "+bulkEditCols+` from rk_bulk_edits where org_id = $1 and created_by = $2 and ($3 = '' or model = $3)
		order by created_at desc, id desc limit $4`, org, createdBy, model, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*BulkEdit, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanBulkEdit(r))
	}
	return out, nil
}

// OpenBulkEdits counts the queued or running bulk edits of org, and of those the ones createdBy started.
func OpenBulkEdits(ctx context.Context, q pg.Querier, org, createdBy string) (all, mine int, err error) {
	res, err := q.Query(ctx, `select count(*), count(*) filter (where created_by = $2) from rk_bulk_edits
		where org_id = $1 and state in ('queued', 'running')`, org, createdBy)
	if err != nil || len(res.Rows) == 0 {
		return 0, 0, err
	}
	return int(toInt(res.Rows[0][0])), int(toInt(res.Rows[0][1])), nil
}

// StartBulkEdit moves a queued bulk edit to running (the first slice); a running one stays as it is.
func StartBulkEdit(ctx context.Context, q pg.Querier, id string, at time.Time) error {
	_, err := q.Query(ctx, "update rk_bulk_edits set state = 'running', started_at = coalesce(started_at, $2) where id = $1 and state = 'queued'", id, at)
	return err
}

// SaveBulkEditProgress writes the counters and errors of a running bulk edit and answers its state as stored (another
// request may have cancelled it meanwhile, in which case nothing is written).
func SaveBulkEditProgress(ctx context.Context, q pg.Querier, b *BulkEdit) (string, error) {
	res, err := q.Query(ctx, `update rk_bulk_edits set done = $2, updated = $3, failed = $4, errors = $5
		where id = $1 and state = 'running' returning state`, b.ID, b.Done, b.Updated, b.Failed, pg.JSON{V: b.Errors})
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 1 {
		return str(res.Rows[0][0]), nil
	}
	res, err = q.Query(ctx, "select state from rk_bulk_edits where id = $1", b.ID)
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	return str(res.Rows[0][0]), nil
}

// FinishBulkEdit ends a bulk edit that is not final yet with state (done, cancelled or failed), writing b's counters
// and errors; the records not processed count as skipped. It reports whether this call ended it.
func FinishBulkEdit(ctx context.Context, q pg.Querier, b *BulkEdit, state string, at time.Time) (bool, error) {
	res, err := q.Query(ctx, `update rk_bulk_edits set state = $2, done = $3, updated = $4, failed = $5, errors = $6,
		skipped = greatest(total - $3, 0), finished_at = $7 where id = $1 and state in ('queued', 'running') returning skipped`,
		b.ID, state, b.Done, b.Updated, b.Failed, pg.JSON{V: b.Errors}, at)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	b.State, b.Skipped, b.FinishedAt = state, int(toInt(res.Rows[0][0])), &at
	return true, nil
}

// CancelBulkEdit marks a queued or running bulk edit cancelled; the running slice sees it at its next save of progress
// and writes the final counters. It reports whether the bulk edit was still open.
func CancelBulkEdit(ctx context.Context, q pg.Querier, org, id string, at time.Time) (bool, error) {
	res, err := q.Query(ctx, `update rk_bulk_edits set state = 'cancelled', finished_at = $3, skipped = greatest(total - done, 0)
		where org_id = $1 and id = $2 and state in ('queued', 'running') returning id`, org, id, at)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// SettleCancelledBulkEdit writes the counters a slice reached after the bulk edit was cancelled under it.
func SettleCancelledBulkEdit(ctx context.Context, q pg.Querier, b *BulkEdit) error {
	res, err := q.Query(ctx, `update rk_bulk_edits set done = $2, updated = $3, failed = $4, errors = $5, skipped = greatest(total - $2, 0)
		where id = $1 and state = 'cancelled' returning skipped, finished_at`, b.ID, b.Done, b.Updated, b.Failed, pg.JSON{V: b.Errors})
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	b.State, b.Skipped = BulkCancelled, int(toInt(res.Rows[0][0]))
	if t, ok := res.Rows[0][1].(time.Time); ok {
		b.FinishedAt = &t
	}
	return nil
}

// PruneBulkEdits deletes bulk edits that ended more than 90 days before now (contract 0119 §4), every org.
func PruneBulkEdits(ctx context.Context, q pg.Querier, now time.Time) (int, error) {
	res, err := q.Query(ctx, "delete from rk_bulk_edits where finished_at < $1 returning 1", now.Add(-90*24*time.Hour))
	if err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}
