package server

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// seedEnvironments is the migration of contract 0079 §2 for a connector that gains environments. It runs on every
// registry load (start and Reload, before the registry is swapped in) and records each connector in
// rk_connector_env_seen with whether it declares environments.
//
// An org that holds a connector's keys in rk_secrets (the db driver) from before the connector had environments ran
// it against the host it typed, usually production. Without a stored choice it would drop to the test environment
// and its live calls would fail. So when a connector is seen with environments after being seen without (or on the
// very first load, when the table is empty: keys set before environments existed), each such org without a stored
// choice gets the environment whose host one of its stored plain values names (the old api_host), else the first
// environment that is not test: true, audited connector.environment by: migration.
//
// A connector first seen with environments on a later load is new (a change set created it with them, or a release
// added it): it is recorded and never seeded, so its orgs start in the test environment like any new install. One
// connector that fails is logged and the others go on; the error lists every failure.
func seedEnvironments(ctx context.Context, db *pg.Pool, reg *meta.Registry, sec *secrets.Service) error {
	res, err := db.Query(ctx, "select count(*) from rk_connector_env_seen")
	if err != nil {
		return err
	}
	first := fmt.Sprint(res.Rows[0][0]) == "0"
	names := make([]string, 0, len(reg.Connectors))
	for n := range reg.Connectors {
		names = append(names, n)
	}
	sort.Strings(names)
	var errs []error
	for _, name := range names {
		if err := seedOne(ctx, db, sec, name, meta.ConnectorEnvironments(meta.AsMap(reg.Connectors[name].Data)), first); err != nil {
			errs = append(errs, fmt.Errorf("connector %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// seedOne is seedConnector; a test replaces it to make one connector fail.
var seedOne = seedConnector

// seedConnector records one connector and seeds its orgs when it gained environments (or on the first load).
func seedConnector(ctx context.Context, db *pg.Pool, sec *secrets.Service, name string, envs []meta.Environment, first bool) error {
	has := len(envs) > 0
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 791))", name); err != nil {
		return err
	}
	res, err := tx.Query(ctx, "select environments from rk_connector_env_seen where connector = $1", name)
	if err != nil {
		return err
	}
	known, had := len(res.Rows) == 1, false
	if known {
		had, _ = res.Rows[0][0].(bool)
	}
	if known && had == has {
		return nil // nothing changed
	}
	if _, err := tx.Exec(ctx, `insert into rk_connector_env_seen (connector, environments) values ($1, $2)
		on conflict (connector) do update set environments = excluded.environments, at = now()`, name, has); err != nil {
		return err
	}
	if has && (known || first) { // gained environments (known without them), or keys from before environments existed
		if err := seedOrgs(ctx, tx, sec, name, envs); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// seedOrgs stores the environment of each org that holds the connector's keys and has no choice yet.
func seedOrgs(ctx context.Context, tx pg.Querier, sec *secrets.Service, name string, envs []meta.Environment) error {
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
	def := meta.DefaultEnvironment(envs)
	for _, r := range orgs.Rows {
		org := fmt.Sprint(r[0])
		env := seedChoice(ctx, tx, sec, org, name, envs)
		if env == "" {
			env = fallback
		}
		if env == "" || env == def {
			continue // the default is already right
		}
		if _, err := store.SetConnectorEnvironment(ctx, tx, org, name, env, "system:migration"); err != nil {
			return err
		}
		if err := store.Audit(ctx, tx, org, "system:migration", "connector.environment", "connector/"+name,
			"environment "+env+" kept for the keys set before environments existed",
			map[string]any{"connector": name, "from": def, "to": env, "by": "migration"}); err != nil {
			return err
		}
	}
	return nil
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
