package store

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// ConnectorEnvironment is the stored active environment of a connector in one org (contract 0079 §2). Without a row
// the connector runs in its default environment.
type ConnectorEnvironment struct {
	Environment string
	SetBy       string
	SetAt       time.Time
}

// GetConnectorEnvironment returns the stored choice, or nil, nil when there is none.
func GetConnectorEnvironment(ctx context.Context, q pg.Querier, org, connector string) (*ConnectorEnvironment, error) {
	res, err := q.Query(ctx, "select environment, set_by, set_at from rk_connector_environments where org_id = $1 and connector = $2", org, connector)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	r := res.Rows[0]
	c := &ConnectorEnvironment{Environment: str(r[0]), SetBy: str(r[1])}
	if t, ok := r[2].(time.Time); ok {
		c.SetAt = t
	}
	return c, nil
}

// ConnectorEnvironmentsOf returns every stored choice of an org, by connector (for the catalogue).
func ConnectorEnvironmentsOf(ctx context.Context, q pg.Querier, org string) (map[string]string, error) {
	res, err := q.Query(ctx, "select connector, environment from rk_connector_environments where org_id = $1", org)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range res.Rows {
		out[str(r[0])] = str(r[1])
	}
	return out, nil
}

// SetConnectorEnvironment stores the active environment and returns the stored one it replaced ("" for none). It
// also drops the connector's test state (contract 0033 §3): a test in one environment says nothing about another.
// The caller audits connector.environment, in the same transaction when q is one.
func SetConnectorEnvironment(ctx context.Context, q pg.Querier, org, connector, env, by string) (string, error) {
	prev, err := GetConnectorEnvironment(ctx, q, org, connector)
	if err != nil {
		return "", err
	}
	if _, err := q.Exec(ctx, `insert into rk_connector_environments (org_id, connector, environment, set_by, set_at)
		values ($1, $2, $3, $4, now()) on conflict (org_id, connector) do update set environment = excluded.environment,
		set_by = excluded.set_by, set_at = excluded.set_at`, org, connector, env, by); err != nil {
		return "", err
	}
	if _, err := q.Exec(ctx, "delete from rk_connector_checks where org_id = $1 and connector = $2", org, connector); err != nil {
		return "", err
	}
	if prev == nil {
		return "", nil
	}
	return prev.Environment, nil
}
