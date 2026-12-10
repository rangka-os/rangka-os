package store

import (
	"context"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Sandboxed scripts (contract 0108 §6, §7): the run log and the owner's disable switch. The engine runs the scripts
// (engine/scripts.go); the store keeps what they leave behind.

// ScriptRun is one row of rk_script_runs.
type ScriptRun struct {
	ID      int64     `json:"id"`
	Org     string    `json:"-"`
	Script  string    `json:"script"`
	Version string    `json:"version"`
	Trigger string    `json:"trigger"`
	Event   string    `json:"event"`
	Model   string    `json:"model,omitempty"`
	Record  string    `json:"record,omitempty"`
	Caller  string    `json:"caller,omitempty"`
	Actor   string    `json:"actor"`
	RunID   string    `json:"run_id"`
	Started time.Time `json:"started_at"`
	CPUus   int64     `json:"cpu_us"`
	Memory  int64     `json:"memory_bytes"`
	Calls   int       `json:"calls"`
	Outcome string    `json:"outcome"` // ok, failed, limit, skipped
	Error   string    `json:"error,omitempty"`
	Line    int       `json:"line,omitempty"`
	Log     string    `json:"log,omitempty"`
}

// Script run outcomes.
const (
	ScriptOK      = "ok"
	ScriptFailed  = "failed"
	ScriptLimit   = "limit"
	ScriptSkipped = "skipped"
)

// ScriptRunRetention is how long runs are kept (contract 0108 §7).
const ScriptRunRetention = 14 * 24 * time.Hour

// InsertScriptRuns writes runs, in one statement.
func InsertScriptRuns(ctx context.Context, q pg.Querier, runs []ScriptRun) error {
	if len(runs) == 0 {
		return nil
	}
	sql := `insert into rk_script_runs (org_id, script, version, trigger, event, model, record, caller, actor, run_id, started_at,
		cpu_us, memory_bytes, calls, outcome, error, line, log) values `
	args := make([]any, 0, 18*len(runs))
	for i, r := range runs {
		if i > 0 {
			sql += ", "
		}
		sql += "("
		for j := 1; j <= 18; j++ {
			if j > 1 {
				sql += ", "
			}
			sql += "$" + strconv.Itoa(18*i+j)
		}
		sql += ")"
		args = append(args, r.Org, r.Script, r.Version, r.Trigger, r.Event, r.Model, r.Record, r.Caller, r.Actor, r.RunID, r.Started,
			r.CPUus, r.Memory, r.Calls, r.Outcome, r.Error, r.Line, r.Log)
	}
	_, err := q.Query(ctx, sql, args...)
	return err
}

// ListScriptRuns lists an org's runs of script, newest first: before (an id, 0 = from the newest) pages back.
func ListScriptRuns(ctx context.Context, q pg.Querier, org, script string, before int64, limit int) ([]ScriptRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	res, err := q.Query(ctx, `select id, script, version, trigger, event, model, record, caller, actor, run_id, started_at, cpu_us,
		memory_bytes, calls, outcome, error, line, log from rk_script_runs where org_id = $1 and script = $2 and ($3 = 0 or id < $3)
		order by id desc limit $4`, org, script, before, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ScriptRun, 0, len(res.Rows))
	for _, r := range res.Rows {
		s := ScriptRun{Org: org}
		s.ID, _ = r[0].(int64)
		s.Script, _ = r[1].(string)
		s.Version, _ = r[2].(string)
		s.Trigger, _ = r[3].(string)
		s.Event, _ = r[4].(string)
		s.Model, _ = r[5].(string)
		s.Record, _ = r[6].(string)
		s.Caller, _ = r[7].(string)
		s.Actor, _ = r[8].(string)
		s.RunID, _ = r[9].(string)
		s.Started, _ = r[10].(time.Time)
		s.CPUus, _ = r[11].(int64)
		s.Memory, _ = r[12].(int64)
		s.Calls = int(asInt64(r[13]))
		s.Outcome, _ = r[14].(string)
		s.Error, _ = r[15].(string)
		s.Line = int(asInt64(r[16]))
		s.Log, _ = r[17].(string)
		out = append(out, s)
	}
	return out, nil
}

// ScriptOutcomes are the outcomes of an org's last n runs of script, newest first (skipped runs left out).
func ScriptOutcomes(ctx context.Context, q pg.Querier, org, script string, n int) ([]string, error) {
	res, err := q.Query(ctx, `select outcome from rk_script_runs where org_id = $1 and script = $2 and outcome <> 'skipped'
		order by id desc limit $3`, org, script, n)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		s, _ := r[0].(string)
		out = append(out, s)
	}
	return out, nil
}

// ScriptRunStats are an org's last-run figures per script: the time and outcome of its newest run, and its runs and
// failures (failed or limit) in the retention window.
type ScriptRunStats struct {
	LastAt      *time.Time `json:"last_run_at"`
	LastOutcome string     `json:"last_outcome,omitempty"`
	Runs        int64      `json:"runs"`
	Failures    int64      `json:"failures"`
}

// ScriptStats returns ScriptRunStats by script for an org.
func ScriptStats(ctx context.Context, q pg.Querier, org string) (map[string]ScriptRunStats, error) {
	res, err := q.Query(ctx, `select script, max(started_at), count(*), count(*) filter (where outcome in ('failed', 'limit')),
		(array_agg(outcome order by id desc))[1] from rk_script_runs where org_id = $1 group by script`, org)
	if err != nil {
		return nil, err
	}
	out := map[string]ScriptRunStats{}
	for _, r := range res.Rows {
		name, _ := r[0].(string)
		st := ScriptRunStats{Runs: asInt64(r[2]), Failures: asInt64(r[3])}
		if t, ok := r[1].(time.Time); ok {
			st.LastAt = &t
		}
		st.LastOutcome, _ = r[4].(string)
		out[name] = st
	}
	return out, nil
}

// PruneScriptRuns deletes runs older than the retention, at most limit rows (the tick's chore).
func PruneScriptRuns(ctx context.Context, q pg.Querier, now time.Time, limit int) (int, error) {
	res, err := q.Query(ctx, `with old as (select id from rk_script_runs where started_at < $1 order by id limit $2)
		delete from rk_script_runs where id in (select id from old) returning id`, now.Add(-ScriptRunRetention), limit)
	if err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}

// ScriptDisabled is a script the owner switched off in an org.
type ScriptDisabled struct {
	At      time.Time `json:"disabled_at"`
	By      string    `json:"disabled_by"`
	Version string    `json:"version"`
}

// DisabledScripts returns an org's disabled scripts by name.
func DisabledScripts(ctx context.Context, q pg.Querier, org string) (map[string]ScriptDisabled, error) {
	res, err := q.Query(ctx, "select script, disabled_at, disabled_by, version from rk_script_state where org_id = $1", org)
	if err != nil {
		return nil, err
	}
	out := map[string]ScriptDisabled{}
	for _, r := range res.Rows {
		name, _ := r[0].(string)
		d := ScriptDisabled{}
		d.At, _ = r[1].(time.Time)
		d.By, _ = r[2].(string)
		d.Version, _ = r[3].(string)
		out[name] = d
	}
	return out, nil
}

// IsScriptDisabled reports whether the owner switched script off in org.
func IsScriptDisabled(ctx context.Context, q pg.Querier, org, script string) (bool, error) {
	res, err := q.Query(ctx, "select 1 from rk_script_state where org_id = $1 and script = $2", org, script)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// DisableScript switches script off in org; changed is false when it was off already.
func DisableScript(ctx context.Context, q pg.Querier, org, script, by, version string) (changed bool, err error) {
	res, err := q.Query(ctx, `insert into rk_script_state (org_id, script, disabled_by, version) values ($1, $2, $3, $4)
		on conflict (org_id, script) do nothing returning script`, org, script, by, version)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// EnableScripts switches scripts on again (a change set that touches their files): in org, or in every org when org
// is "". It returns the (org, script) pairs it turned on.
func EnableScripts(ctx context.Context, q pg.Querier, org string, scripts []string) ([][2]string, error) {
	if len(scripts) == 0 {
		return nil, nil
	}
	res, err := q.Query(ctx, `delete from rk_script_state where script = any($1) and ($2 = '' or org_id = $2) returning org_id, script`, scripts, org)
	if err != nil {
		return nil, err
	}
	out := make([][2]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		o, _ := r[0].(string)
		s, _ := r[1].(string)
		out = append(out, [2]string{o, s})
	}
	return out, nil
}
