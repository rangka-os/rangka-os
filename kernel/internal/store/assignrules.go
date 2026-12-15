package store

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// LockAssignTurn takes the turn row of one assignment rule for update (inserted first when missing) and returns the
// rk_users id the rule picked last (0 before the first pick). The row stays locked until the transaction ends, so two
// writes that pick for the same rule pick one after the other (contract 0150 §3).
func LockAssignTurn(ctx context.Context, q pg.Querier, org, model, rule string) (int64, error) {
	if _, err := q.Exec(ctx, "insert into rk_assign_turns (org_id, model, rule) values ($1, $2, $3) on conflict do nothing", org, model, rule); err != nil {
		return 0, err
	}
	res, err := q.Query(ctx, "select coalesce(last_user, 0) from rk_assign_turns where org_id = $1 and model = $2 and rule = $3 for update", org, model, rule)
	if err != nil {
		return 0, err
	}
	if len(res.Rows) == 0 {
		return 0, ErrNotFound
	}
	return toInt(res.Rows[0][0]), nil
}

// SetAssignTurn records the rule's pick (the row is locked by LockAssignTurn).
func SetAssignTurn(ctx context.Context, q pg.Querier, org, model, rule string, user int64, at time.Time) error {
	_, err := q.Exec(ctx, "update rk_assign_turns set last_user = $4, picks = picks + 1, updated_at = $5 where org_id = $1 and model = $2 and rule = $3",
		org, model, rule, user, at)
	return err
}

// OpenAssignmentCounts counts the open assignments of model per assignee among users (least_open, contract 0150 §1).
func OpenAssignmentCounts(ctx context.Context, q pg.Querier, org, model string, users []string) (map[int64]int64, error) {
	res, err := q.Query(ctx, `select assignee, count(*) from rk_assignments where org_id = $1 and model = $2 and state = 'open'
		and assignee = any(($3::text[])::bigint[]) group by assignee`, org, model, pg.Array(users))
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(res.Rows))
	for _, r := range res.Rows {
		out[toInt(r[0])] = toInt(r[1])
	}
	return out, nil
}

// RecordOpenAssignments lists the open assignments of a record (to see who has one and what a rule made).
func RecordOpenAssignments(ctx context.Context, q pg.Querier, org, model, record string) ([]Assignment, error) {
	res, err := q.Query(ctx, "select "+assignmentCols+" from rk_assignments where org_id = $1 and model = $2 and record = $3 and state = 'open' order by seq",
		org, model, record)
	if err != nil {
		return nil, err
	}
	return scanAssignments(res), nil
}
