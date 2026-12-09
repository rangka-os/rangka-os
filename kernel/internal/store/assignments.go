package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Assignment is one row of rk_assignments (contract 0113 §1).
type Assignment struct {
	ID          string
	Org         string
	Model       string
	Record      string
	Assignee    int64  // rk_users id
	AssignedBy  string // the actor id (e-mail)
	ByKind      string // user | assistant
	DueOn       string // YYYY-MM-DD; "" = none
	Note        string
	State       string // open | done | cancelled
	CreatedAt   time.Time
	ClosedAt    *time.Time
	ClosedBy    string
	OverdueTold bool
	Seq         int64
}

const assignmentCols = "id, org_id, model, record, assignee, assigned_by, by_kind, coalesce(due_on::text, ''), note, state, created_at, closed_at, closed_by, overdue_told, seq"

// Assignment states (contract 0113 §1).
const (
	AssignmentOpen      = "open"
	AssignmentDone      = "done"
	AssignmentCancelled = "cancelled"
)

// NewAssignmentID is asg_<random>.
func NewAssignmentID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "asg_" + hex.EncodeToString(b)
}

func scanAssignment(r []any) Assignment {
	a := Assignment{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Record: str(r[3]), Assignee: toInt(r[4]), AssignedBy: str(r[5]),
		ByKind: str(r[6]), DueOn: str(r[7]), Note: str(r[8]), State: str(r[9]), ClosedBy: str(r[12]), OverdueTold: r[13] == true, Seq: toInt(r[14])}
	a.CreatedAt, _ = r[10].(time.Time)
	if t, ok := r[11].(time.Time); ok {
		a.ClosedAt = &t
	}
	return a
}

func scanAssignments(res *pg.Result) []Assignment {
	out := make([]Assignment, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanAssignment(r))
	}
	return out
}

// InsertAssignment writes a new open assignment unless the assignee already has an open one on the record; created
// is false then and a is filled from the open one. It fills ID and Seq.
func InsertAssignment(ctx context.Context, q pg.Querier, a *Assignment) (created bool, err error) {
	if a.ID == "" {
		a.ID = NewAssignmentID()
	}
	if a.ByKind == "" {
		a.ByKind = "user"
	}
	res, err := q.Query(ctx, `insert into rk_assignments (id, org_id, model, record, assignee, assigned_by, by_kind, due_on, note, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8, '')::date, $9, $10)
		on conflict (org_id, model, record, assignee) where state = 'open' do nothing returning seq`,
		a.ID, a.Org, a.Model, a.Record, a.Assignee, a.AssignedBy, a.ByKind, a.DueOn, a.Note, a.CreatedAt)
	if err != nil {
		return false, err
	}
	if len(res.Rows) == 1 {
		a.Seq, a.State = toInt(res.Rows[0][0]), AssignmentOpen
		return true, nil
	}
	cur, err := q.Query(ctx, "select "+assignmentCols+" from rk_assignments where org_id = $1 and model = $2 and record = $3 and assignee = $4 and state = 'open'",
		a.Org, a.Model, a.Record, a.Assignee)
	if err != nil {
		return false, err
	}
	if len(cur.Rows) == 0 { // closed between the two statements: the caller's transaction retries
		return false, ErrNotFound
	}
	*a = scanAssignment(cur.Rows[0])
	return false, nil
}

// GetAssignment returns the assignment id of the record (model, record), locked for update when lock is set.
func GetAssignment(ctx context.Context, q pg.Querier, org, model, record, id string, lock bool) (*Assignment, error) {
	sql := "select " + assignmentCols + " from rk_assignments where org_id = $1 and model = $2 and record = $3 and id = $4"
	if lock {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, model, record, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	a := scanAssignment(res.Rows[0])
	return &a, nil
}

// RecordAssignments lists a record's assignments: open ones first by due date (none last), then closed ones newest
// first; at most limit (200).
func RecordAssignments(ctx context.Context, q pg.Querier, org, model, record string, limit int) ([]Assignment, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	res, err := q.Query(ctx, "select "+assignmentCols+` from rk_assignments where org_id = $1 and model = $2 and record = $3
		order by (state = 'open') desc, case when state = 'open' then due_on end asc nulls last, coalesce(closed_at, created_at) desc, seq desc limit $4`,
		org, model, record, limit)
	if err != nil {
		return nil, err
	}
	return scanAssignments(res), nil
}

// MyAssignments is a page of one member's assignments (Tugas saya, contract 0113 §7): open ones overdue first (due
// before today), then by due date (none last), then oldest first; closed ones newest closed first. more is true when
// another page follows.
func MyAssignments(ctx context.Context, q pg.Querier, org string, user int64, open bool, today string, limit, offset int) (rows []Assignment, more bool, err error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var res *pg.Result
	if open {
		res, err = q.Query(ctx, "select "+assignmentCols+` from rk_assignments where org_id = $1 and assignee = $2 and state = 'open'
			order by (due_on is not null and due_on < $3::date) desc, due_on asc nulls last, created_at asc, seq asc limit $4 offset $5`,
			org, user, today, limit+1, offset)
	} else {
		res, err = q.Query(ctx, "select "+assignmentCols+` from rk_assignments where org_id = $1 and assignee = $2 and state <> 'open'
			order by closed_at desc nulls last, seq desc limit $3 offset $4`, org, user, limit+1, offset)
	}
	if err != nil {
		return nil, false, err
	}
	rows = scanAssignments(res)
	if len(rows) > limit {
		rows, more = rows[:limit], true
	}
	return rows, more, nil
}

// CountMyAssignments counts one member's open assignments and those overdue (due before today).
func CountMyAssignments(ctx context.Context, q pg.Querier, org string, user int64, today string) (open, overdue int64, err error) {
	res, err := q.Query(ctx, `select count(*), count(*) filter (where due_on < $3::date) from rk_assignments where org_id = $1 and assignee = $2 and state = 'open'`,
		org, user, today)
	if err != nil {
		return 0, 0, err
	}
	return toInt(res.Rows[0][0]), toInt(res.Rows[0][1]), nil
}

// AssignedRecords is the set of record names of model with an open assignment of user (the list's assigned_to=me).
func AssignedRecords(ctx context.Context, q pg.Querier, org, model string, user int64) (map[string]bool, error) {
	res, err := q.Query(ctx, "select record from rk_assignments where org_id = $1 and assignee = $2 and state = 'open' and model = $3", org, user, model)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(res.Rows))
	for _, r := range res.Rows {
		out[str(r[0])] = true
	}
	return out, nil
}

// EditAssignment sets an open assignment's due date and note; a changed due date clears overdue_told (contract 0113 §5).
func EditAssignment(ctx context.Context, q pg.Querier, org, id, due, note string) error {
	_, err := q.Exec(ctx, `update rk_assignments set note = $4,
		overdue_told = overdue_told and due_on is not distinct from nullif($3, '')::date, due_on = nullif($3, '')::date
		where org_id = $1 and id = $2`, org, id, due, note)
	return err
}

// CloseAssignment marks an assignment done or cancelled.
func CloseAssignment(ctx context.Context, q pg.Querier, org, id, state, by string, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_assignments set state = $3, closed_by = $4, closed_at = $5 where org_id = $1 and id = $2", org, id, state, by, at)
	return err
}

// AssignmentsSince counts the assignments by wrote at or after since.
func AssignmentsSince(ctx context.Context, q pg.Querier, org, by string, since time.Time) (int64, error) {
	res, err := q.Query(ctx, "select count(*) from rk_assignments where org_id = $1 and assigned_by = $2 and created_at >= $3", org, by, since)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// AssistantAssignmentsSince counts the assignments the embedded assistant wrote in the organisation at or after since.
func AssistantAssignmentsSince(ctx context.Context, q pg.Querier, org string, since time.Time) (int64, error) {
	res, err := q.Query(ctx, "select count(*) from rk_assignments where org_id = $1 and by_kind = 'assistant' and created_at >= $2", org, since)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// TryLockAssignRate takes the assignment-rate lock of one key (an assigner, or "" for the organisation's assistant)
// until the transaction ends, if it is free (tried, never waited for; contract 0040 allows no session locks).
func TryLockAssignRate(ctx context.Context, q pg.Querier, org, key string) (bool, error) {
	res, err := q.Query(ctx, "select pg_try_advisory_xact_lock(hashtext($1))", "rk_assignments:rate:"+org+":"+key)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	ok, _ := res.Rows[0][0].(bool)
	return ok, nil
}

// RenameRecordAssignments moves a record's assignments to its new name (submit names a DRAFT-xxxxx record).
func RenameRecordAssignments(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	_, err := q.Exec(ctx, "update rk_assignments set record = $4 where org_id = $1 and model = $2 and record = $3", org, model, from, to)
	return err
}

// DeleteRecordAssignments removes every assignment of a record, closed ones included (the record is deleted).
func DeleteRecordAssignments(ctx context.Context, q pg.Querier, org, model, record string) error {
	_, err := q.Exec(ctx, "delete from rk_assignments where org_id = $1 and model = $2 and record = $3", org, model, record)
	return err
}

// CancelMemberAssignments cancels a member's open assignments in org (they leave it, contract 0113 §6).
func CancelMemberAssignments(ctx context.Context, q pg.Querier, org string, user int64, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_assignments set state = 'cancelled', closed_by = 'system', closed_at = $3 where org_id = $1 and assignee = $2 and state = 'open'",
		org, user, at)
	return err
}

// OverdueOrgs lists the organisations with an open assignment due before today whose overdue notice has not gone out
// (every org's rows: ctx must not be limited to one org).
func OverdueOrgs(ctx context.Context, q pg.Querier, today string) ([]string, error) {
	res, err := q.Query(ctx, "select distinct org_id from rk_assignments where state = 'open' and not overdue_told and due_on < $1::date order by org_id", today)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}

// TakeOverdue locks and returns up to limit open assignments of org due before today whose overdue notice has not gone
// out, oldest due date first; rows another transaction holds are skipped.
func TakeOverdue(ctx context.Context, q pg.Querier, org, today string, limit int) ([]Assignment, error) {
	res, err := q.Query(ctx, "select "+assignmentCols+` from rk_assignments where org_id = $1 and state = 'open' and not overdue_told and due_on < $2::date
		order by due_on, seq limit $3 for update skip locked`, org, today, limit)
	if err != nil {
		return nil, err
	}
	return scanAssignments(res), nil
}

// MarkOverdueTold records that an assignment's overdue notice went out.
func MarkOverdueTold(ctx context.Context, q pg.Querier, org, id string) error {
	_, err := q.Exec(ctx, "update rk_assignments set overdue_told = true where org_id = $1 and id = $2", org, id)
	return err
}
