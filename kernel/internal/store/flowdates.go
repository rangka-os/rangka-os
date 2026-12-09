package store

import (
	"context"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// ClaimDateRun takes (org, flow, record, day) for a date flow's run in q's transaction (contract 0116 §3, §11). fresh
// is false when a committed run holds it: the record already ran today. A concurrent claim waits for this
// transaction, so of two kernels only one runs the record.
func ClaimDateRun(ctx context.Context, q pg.Querier, org, flow, model, record, day string) (fresh bool, err error) {
	res, err := q.Query(ctx, `insert into rk_flow_date_runs (org_id, flow, model, record, day) values ($1, $2, $3, $4, $5::date)
		on conflict do nothing returning record`, org, flow, model, record, day)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// PruneDateRuns deletes a date flow's claims more than 7 days before day.
func PruneDateRuns(ctx context.Context, q pg.Querier, org, flow, day string) error {
	_, err := q.Exec(ctx, `delete from rk_flow_date_runs where org_id = $1 and flow = $2 and day < $3::date - 7`, org, flow, day)
	return err
}
