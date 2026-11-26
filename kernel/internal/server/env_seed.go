package server

import (
	"context"
	"fmt"
	"sort"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// seedEnvironments is the one-off migration of contract 0079 §2 for a connector that gains environments: an org that
// already holds its keys in rk_secrets (the db driver) ran it before environments existed, usually against
// production through a host field it typed. Without a stored choice such an org would drop to the test environment
// and its live calls would fail. So, the first time the kernel sees the connector with environments, each such org
// without a stored choice gets the environment whose host one of its stored plain values names (the old api_host),
// else the first environment that is not test: true. It is audited connector.environment with by: migration, and
// the connector is recorded in rk_connector_env_seeded so a later start never seeds it again (an org that sets its
// keys afterwards starts in the test environment, as a new install does).
func seedEnvironments(ctx context.Context, db *pg.Pool, reg *meta.Registry, sec *secrets.Service) error {
	names := make([]string, 0, len(reg.Connectors))
	for n := range reg.Connectors {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		c := meta.AsMap(reg.Connectors[name].Data)
		envs := meta.ConnectorEnvironments(c)
		if len(envs) == 0 {
			continue
		}
		if err := seedConnector(ctx, db, sec, name, envs); err != nil {
			return fmt.Errorf("connector %s: %w", name, err)
		}
	}
	return nil
}

func seedConnector(ctx context.Context, db *pg.Pool, sec *secrets.Service, name string, envs []meta.Environment) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, "insert into rk_connector_env_seeded (connector) values ($1) on conflict do nothing returning connector", name)
	if err != nil || len(res.Rows) == 0 {
		return err // seen before (or another kernel seeds it now)
	}
	orgs, err := tx.Query(ctx, `select distinct s.org_id from rk_secrets s where s.connector = $1
		and not exists (select 1 from rk_connector_environments e where e.org_id = s.org_id and e.connector = s.connector)
		order by 1`, name)
	if err != nil {
		return err
	}
	fallback := ""
	for _, e := range envs {
		if !e.Test {
			fallback = e.Name
			break
		}
	}
	for _, r := range orgs.Rows {
		org := fmt.Sprint(r[0])
		env := seedChoice(ctx, tx, sec, org, name, envs)
		if env == "" {
			env = fallback
		}
		if env == "" || env == meta.DefaultEnvironment(envs) {
			continue // nothing to keep: the default is already right
		}
		if _, err := store.SetConnectorEnvironment(ctx, tx, org, name, env, "system:migration"); err != nil {
			return err
		}
		if err := store.Audit(ctx, tx, org, "system:migration", "connector.environment", "connector/"+name,
			"environment "+env+" kept for the keys set before environments existed",
			map[string]any{"connector": name, "from": meta.DefaultEnvironment(envs), "to": env, "by": "migration"}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// seedChoice is the environment whose host one of the org's stored plain values names, "" when none does (or the
// values cannot be read).
func seedChoice(ctx context.Context, q pg.Querier, sec *secrets.Service, org, name string, envs []meta.Environment) string {
	if sec == nil || sec.KEK == nil {
		return ""
	}
	res, err := q.Query(ctx, "select distinct field from rk_secrets where org_id = $1 and connector = $2 order by 1", org, name)
	if err != nil {
		return ""
	}
	for _, r := range res.Rows {
		v, ok, err := sec.Value(ctx, org, name, fmt.Sprint(r[0]))
		if err != nil || !ok {
			continue
		}
		h := meta.NormHost(meta.URLHost(v))
		for _, e := range envs {
			if e.Hosts()[h] {
				return e.Name
			}
		}
	}
	return ""
}
