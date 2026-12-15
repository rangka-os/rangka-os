package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Repeat is one row of rk_repeats (contract 0144 §2): a submittable record copied on a calendar cycle.
type Repeat struct {
	ID         string
	Org        string
	Model      string
	Record     string
	Owner      int64 // rk_users id
	Frequency  string
	StartOn    string // YYYY-MM-DD
	EndOn      string // YYYY-MM-DD; "" = no end
	Submit     bool
	Notify     bool
	Enabled    bool
	Seq        int    // k of the next copy
	NextOn     string // YYYY-MM-DD; "" when ended or off
	NextAt     *time.Time
	Failures   int
	LastRunAt  *time.Time
	LastResult map[string]any
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// RepeatRun is one copy's claim (rk_repeat_runs).
type RepeatRun struct {
	Seq    int       `json:"seq"`
	On     string    `json:"on"`
	State  string    `json:"state"` // made | failed | skipped
	Record string    `json:"record"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// NewRepeatID is rpt_<random>.
func NewRepeatID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "rpt_" + hex.EncodeToString(b)
}

const repeatCols = `id, org_id, model, record, owner, frequency, start_on::text, coalesce(end_on::text, ''), submit, notify, enabled, seq,
	coalesce(next_on::text, ''), next_at, failures, last_run_at, last_result, created_at, updated_at`

func scanRepeat(r []any) Repeat {
	x := Repeat{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Record: str(r[3]), Owner: toInt(r[4]), Frequency: str(r[5]),
		StartOn: str(r[6]), EndOn: str(r[7]), Submit: r[8] == true, Notify: r[9] == true, Enabled: r[10] == true, Seq: int(toInt(r[11])),
		NextOn: str(r[12]), Failures: int(toInt(r[14]))}
	if t, ok := r[13].(time.Time); ok {
		x.NextAt = &t
	}
	if t, ok := r[15].(time.Time); ok {
		x.LastRunAt = &t
	}
	x.LastResult = jsonMap(r[16])
	x.CreatedAt, _ = r[17].(time.Time)
	x.UpdatedAt, _ = r[18].(time.Time)
	return x
}

func scanRepeats(res *pg.Result) []Repeat {
	out := make([]Repeat, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanRepeat(r))
	}
	return out
}

// RecordRepeat is the repeat of one record, ErrNotFound when it has none. lock takes the row for update.
func RecordRepeat(ctx context.Context, q pg.Querier, org, model, record string, lock bool) (Repeat, error) {
	sql := "select " + repeatCols + " from rk_repeats where org_id = $1 and model = $2 and record = $3"
	if lock {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, model, record)
	if err != nil {
		return Repeat{}, err
	}
	if len(res.Rows) == 0 {
		return Repeat{}, ErrNotFound
	}
	return scanRepeat(res.Rows[0]), nil
}

// GetRepeat is one repeat by id, ErrNotFound when there is none. lock takes the row for update.
func GetRepeat(ctx context.Context, q pg.Querier, org, id string, lock bool) (Repeat, error) {
	sql := "select " + repeatCols + " from rk_repeats where org_id = $1 and id = $2"
	if lock {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, id)
	if err != nil {
		return Repeat{}, err
	}
	if len(res.Rows) == 0 {
		return Repeat{}, ErrNotFound
	}
	return scanRepeat(res.Rows[0]), nil
}

// ListRepeats lists org's repeats, of one owner when owner is not 0: next copy first, ended ones last.
func ListRepeats(ctx context.Context, q pg.Querier, org string, owner int64, limit int) ([]Repeat, error) {
	res, err := q.Query(ctx, "select "+repeatCols+` from rk_repeats where org_id = $1 and ($2 = 0 or owner = $2)
		order by next_at nulls last, created_at desc, id limit $3`, org, owner, limit)
	if err != nil {
		return nil, err
	}
	return scanRepeats(res), nil
}

// CountRepeats counts org's repeats and those of owner (the limits of §6).
func CountRepeats(ctx context.Context, q pg.Querier, org string, owner int64) (all, own int64, err error) {
	res, err := q.Query(ctx, "select count(*), count(*) filter (where owner = $2) from rk_repeats where org_id = $1", org, owner)
	if err != nil {
		return 0, 0, err
	}
	return toInt(res.Rows[0][0]), toInt(res.Rows[0][1]), nil
}

// SaveRepeat inserts x, or replaces every setting of the repeat with x's id.
func SaveRepeat(ctx context.Context, q pg.Querier, x Repeat, now time.Time) error {
	_, err := q.Exec(ctx, `insert into rk_repeats (id, org_id, model, record, owner, frequency, start_on, end_on, submit, notify, enabled, seq,
		next_on, next_at, failures, last_result, created_at, updated_at)
		values ($1, $2, $3, $4, $5, $6, $7::date, nullif($8, '')::date, $9, $10, $11, $12, nullif($13, '')::date, $14, $15, $16, $17, $17)
		on conflict (id) do update set owner = excluded.owner, frequency = excluded.frequency, start_on = excluded.start_on,
		end_on = excluded.end_on, submit = excluded.submit, notify = excluded.notify, enabled = excluded.enabled, seq = excluded.seq,
		next_on = excluded.next_on, next_at = excluded.next_at, failures = excluded.failures, last_result = excluded.last_result,
		updated_at = excluded.updated_at`,
		x.ID, x.Org, x.Model, x.Record, x.Owner, x.Frequency, x.StartOn, x.EndOn, x.Submit, x.Notify, x.Enabled, x.Seq, x.NextOn,
		timeOrNil(x.NextAt), x.Failures, pg.JSON{V: nonNilMap(x.LastResult)}, now)
	return err
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// DeleteRepeat removes a repeat and its runs.
func DeleteRepeat(ctx context.Context, q pg.Querier, org, id string) error {
	if _, err := q.Exec(ctx, "delete from rk_repeat_runs where org_id = $1 and repeat = $2", org, id); err != nil {
		return err
	}
	_, err := q.Exec(ctx, "delete from rk_repeats where org_id = $1 and id = $2", org, id)
	return err
}

// DueRepeat is a repeat whose next copy has come.
type DueRepeat struct {
	Org       string
	ID        string
	Frequency string
	StartOn   string
	EndOn     string
	Seq       int
	NextOn    string
}

// DueRepeats lists up to limit enabled repeats of every org whose next copy is due at or before now, oldest first.
// The caller's context carries no org, so row-level security lets every org's rows through.
func DueRepeats(ctx context.Context, q pg.Querier, now time.Time, limit int) ([]DueRepeat, error) {
	res, err := q.Query(ctx, `select org_id, id, frequency, start_on::text, coalesce(end_on::text, ''), seq, next_on::text from rk_repeats
		where enabled and next_at <= $1 order by next_at, id limit $2`, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DueRepeat, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, DueRepeat{Org: str(r[0]), ID: str(r[1]), Frequency: str(r[2]), StartOn: str(r[3]), EndOn: str(r[4]),
			Seq: int(toInt(r[5])), NextOn: str(r[6])})
	}
	return out, nil
}

// AdvanceRepeat moves a due repeat from copy wasSeq to copy seq (next_on and next_at; both empty when it ended), only
// when no one else moved it first; ok is false when another tick (or a change of the repeat) already did.
func AdvanceRepeat(ctx context.Context, q pg.Querier, org, id string, wasSeq, seq int, nextOn string, nextAt *time.Time, reason string) (ok bool, err error) {
	res, err := q.Query(ctx, `update rk_repeats set seq = $4, next_on = nullif($5, '')::date, next_at = $6,
		last_result = case when $7 = '' then last_result else last_result || jsonb_build_object('reason', $7::text) end
		where org_id = $1 and id = $2 and enabled and seq = $3 returning id`, org, id, wasSeq, seq, nextOn, timeOrNil(nextAt), reason)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// RepeatRunFor is the claim of copy seq, ok false when there is none yet.
func RepeatRunFor(ctx context.Context, q pg.Querier, org, id string, seq int) (RepeatRun, bool, error) {
	res, err := q.Query(ctx, "select seq, run_on::text, state, record, reason, at from rk_repeat_runs where org_id = $1 and repeat = $2 and seq = $3", org, id, seq)
	if err != nil || len(res.Rows) == 0 {
		return RepeatRun{}, false, err
	}
	return scanRun(res.Rows[0]), true, nil
}

func scanRun(r []any) RepeatRun {
	x := RepeatRun{Seq: int(toInt(r[0])), On: str(r[1]), State: str(r[2]), Record: str(r[3]), Reason: str(r[4])}
	x.At, _ = r[5].(time.Time)
	return x
}

// ClaimRepeatRun writes the claim of one copy; fresh is false when the copy already had one (nothing is written).
func ClaimRepeatRun(ctx context.Context, q pg.Querier, org, id, model string, run RepeatRun) (fresh bool, err error) {
	res, err := q.Query(ctx, `insert into rk_repeat_runs (org_id, repeat, seq, model, run_on, state, record, reason, at)
		values ($1, $2, $3, $4, $5::date, $6, $7, $8, $9) on conflict do nothing returning seq`,
		org, id, run.Seq, model, run.On, run.State, run.Record, run.Reason, run.At)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// ListRepeatRuns lists a repeat's latest runs, newest first.
func ListRepeatRuns(ctx context.Context, q pg.Querier, org, id string, limit int) ([]RepeatRun, error) {
	res, err := q.Query(ctx, `select seq, run_on::text, state, record, reason, at from rk_repeat_runs where org_id = $1 and repeat = $2
		order by seq desc limit $3`, org, id, limit)
	if err != nil {
		return nil, err
	}
	out := make([]RepeatRun, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanRun(r))
	}
	return out, nil
}

// PruneRepeatRuns deletes a repeat's runs from before cutoff (contract 0144 §2: kept 400 days).
func PruneRepeatRuns(ctx context.Context, q pg.Querier, org, id string, cutoff time.Time) error {
	_, err := q.Exec(ctx, "delete from rk_repeat_runs where org_id = $1 and repeat = $2 and at < $3", org, id, cutoff)
	return err
}

// FinishRepeatRun records a copy's outcome on its repeat: failures counts failed copies in a row (0 after a made one),
// and off turns the repeat off (next_on and next_at cleared).
func FinishRepeatRun(ctx context.Context, q pg.Querier, org, id string, at time.Time, result map[string]any, failures int, off bool) error {
	_, err := q.Exec(ctx, `update rk_repeats set last_run_at = $3, last_result = $4, failures = $5,
		enabled = enabled and not $6, next_on = case when $6 then null else next_on end, next_at = case when $6 then null else next_at end
		where org_id = $1 and id = $2`, org, id, at, pg.JSON{V: result}, failures, off)
	return err
}

// RenameRecordRepeat moves a record's repeat to its new name (a submit or a rename).
func RenameRecordRepeat(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	_, err := q.Exec(ctx, "update rk_repeats set record = $4 where org_id = $1 and model = $2 and record = $3", org, model, from, to)
	return err
}

// MergeRecordRepeat moves the repeat of model/from to to, unless to has one already: from's is deleted then (one repeat
// per record, contract 0144 §7).
func MergeRecordRepeat(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	res, err := q.Query(ctx, "select id from rk_repeats where org_id = $1 and model = $2 and record = $3", org, model, to)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return RenameRecordRepeat(ctx, q, org, model, from, to)
	}
	return DeleteRecordRepeat(ctx, q, org, model, from)
}

// DeleteRecordRepeat removes the repeat of a record and its runs (the record is deleted).
func DeleteRecordRepeat(ctx context.Context, q pg.Querier, org, model, record string) error {
	if _, err := q.Exec(ctx, `delete from rk_repeat_runs where org_id = $1 and repeat in
		(select id from rk_repeats where org_id = $1 and model = $2 and record = $3)`, org, model, record); err != nil {
		return err
	}
	_, err := q.Exec(ctx, "delete from rk_repeats where org_id = $1 and model = $2 and record = $3", org, model, record)
	return err
}

// DisableMemberRepeats turns off the repeats a member owns in org (they leave it, contract 0144 §7).
func DisableMemberRepeats(ctx context.Context, q pg.Querier, org string, user int64) error {
	_, err := q.Exec(ctx, `update rk_repeats set enabled = false, next_on = null, next_at = null,
		last_result = last_result || '{"reason": "owner_left"}'::jsonb where org_id = $1 and owner = $2 and enabled`, org, user)
	return err
}
