package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Data patches (contract 0134): the flow steps a unit ships in patches/, run once per seeded org inside the migration
// transaction and recorded in rk_data_patches. The store decides which patches are pending and records them; the
// engine runs the steps (PatchRunner), since only it knows the record rules.

// PatchRun is one patch in one org: what a migration ran, what a rehearsal found, or (in a dry run) what is pending.
type PatchRun struct {
	Org     string     `json:"org"`
	Unit    string     `json:"unit"`
	Name    string     `json:"name"`
	Since   string     `json:"since"`
	Label   meta.Label `json:"label,omitempty"`
	File    string     `json:"file"`
	Created int        `json:"created"`
	Updated int        `json:"updated"`
	Deleted int        `json:"deleted"`
	// Steps are the run's step lines (at most PatchStepLines), as a flow run reports them
	Steps []string `json:"steps"`
	// Ran is false in a dry run: the patch is pending and nothing was run
	Ran bool `json:"ran"`
	// Idempotent is set by a rehearsal: a second run on the first run's result wrote nothing (contract 0134 §4)
	Idempotent bool `json:"idempotent"`
	// Error is the rehearsal's failure of this patch (the step and why)
	Error string `json:"error,omitempty"`
}

// Writes is the number of records the run created, updated and deleted.
func (r PatchRun) Writes() int { return r.Created + r.Updated + r.Deleted }

// PatchStepLines is the most step lines a PatchRun keeps.
const PatchStepLines = 50

// PatchRunner runs patch p's steps in tx as the system actor of org and reports what it wrote. The engine sets it
// (engine/patches.go); tx already has rangka.org set to org.
var PatchRunner func(ctx context.Context, db *pg.Pool, tx *pg.Tx, reg *meta.Registry, org string, p *meta.Patch) (PatchRun, error)

// PatchError is a patch that failed: the migration rolled back (or the rehearsal found it).
type PatchError struct {
	Org, Unit, Name string
	Err             error
}

func (e *PatchError) Error() string {
	return fmt.Sprintf("data patch %s/%s in %s: %v", e.Unit, e.Name, e.Org, e.Err)
}

func (e *PatchError) Unwrap() error { return e.Err }

// PendingPatch is a patch not yet recorded for an org.
type PendingPatch struct {
	Org   string
	Patch *meta.Patch
}

func (p PendingPatch) plan() PatchRun {
	return PatchRun{Org: p.Org, Unit: p.Patch.Unit, Name: p.Patch.Name, Since: p.Patch.Since, Label: p.Patch.Label, File: p.Patch.Key, Steps: []string{}}
}

// PatchOrgs lists the orgs whose patches run: those with a member (seeded, as module defaults, contract 0076 §2), in
// id order; with only set, the seeded orgs among only. Read installation-wide.
func PatchOrgs(ctx context.Context, q pg.Querier, only []string) ([]string, error) {
	sql := "select o.id from rk_orgs o where exists (select 1 from rk_members m where m.org_id = o.id)"
	var args []any
	if only != nil {
		sql += " and o.id = any($1)"
		args = append(args, pg.Array(only))
	}
	r, err := q.Query(ctx, sql+` order by o.id collate "C"`, args...)
	if err != nil {
		return nil, fmt.Errorf("data patches: orgs: %w", err)
	}
	out := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		out = append(out, fmt.Sprint(row[0]))
	}
	return out, nil
}

// PendingPatches lists, for each org in order, the patches of reg (in run order, meta.Registry.Patches) that
// rk_data_patches does not list for it.
func PendingPatches(ctx context.Context, q pg.Querier, reg *meta.Registry, orgs []string) ([]PendingPatch, error) {
	patches := reg.Patches()
	if len(patches) == 0 || len(orgs) == 0 {
		return nil, nil
	}
	r, err := q.Query(ctx, "select org_id, unit, patch from rk_data_patches where org_id = any($1)", pg.Array(orgs))
	if err != nil {
		return nil, fmt.Errorf("data patches: %w", err)
	}
	done := map[[3]string]bool{}
	for _, row := range r.Rows {
		done[[3]string{fmt.Sprint(row[0]), fmt.Sprint(row[1]), fmt.Sprint(row[2])}] = true
	}
	var out []PendingPatch
	for _, org := range orgs {
		for _, p := range patches {
			if !done[[3]string{org, p.Unit, p.Name}] {
				out = append(out, PendingPatch{Org: org, Patch: p})
			}
		}
	}
	return out, nil
}

// recordPatch writes the rk_data_patches row of a patch run (or of a baseline, which ran nothing).
func recordPatch(ctx context.Context, q pg.Querier, org string, p *meta.Patch, r PatchRun, baseline bool) (bool, error) {
	text := ""
	if p.Doc != nil {
		text = p.Doc.Text
	}
	res, err := q.Query(ctx, `insert into rk_data_patches (org_id, unit, patch, since, hash, baseline, created, updated, deleted)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9) on conflict do nothing returning patch`,
		org, p.Unit, p.Name, p.Since, FileHash(text), baseline, r.Created, r.Updated, r.Deleted)
	if err != nil {
		return false, fmt.Errorf("record data patch %s/%s: %w", p.Unit, p.Name, err)
	}
	return len(res.Rows) > 0, nil
}

// BaselinePatches records every patch of reg as applied for org without running it (contract 0134 §2): an org seeded
// at the current version has nothing old for them to fix. It returns how many it recorded.
func BaselinePatches(ctx context.Context, q pg.Querier, reg *meta.Registry, org string) (int, error) {
	n := 0
	for _, p := range reg.Patches() {
		ok, err := recordPatch(ctx, q, org, p, PatchRun{}, true)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// AppliedPatch is an rk_data_patches row.
type AppliedPatch struct {
	Since     string    `json:"since"`
	Baseline  bool      `json:"baseline"`
	Created   int       `json:"created"`
	Updated   int       `json:"updated"`
	Deleted   int       `json:"deleted"`
	AppliedAt time.Time `json:"applied_at"`
}

// AppliedPatches reads org's rk_data_patches rows by <unit>/<patch>.
func AppliedPatches(ctx context.Context, q pg.Querier, org string) (map[string]AppliedPatch, error) {
	r, err := q.Query(ctx, "select unit, patch, since, baseline, created, updated, deleted, applied_at from rk_data_patches where org_id = $1", org)
	if err != nil {
		return nil, err
	}
	out := map[string]AppliedPatch{}
	for _, row := range r.Rows {
		a := AppliedPatch{Since: fmt.Sprint(row[2]), Baseline: row[3] == true, Created: int(toInt64(row[4])), Updated: int(toInt64(row[5])), Deleted: int(toInt64(row[6]))}
		a.AppliedAt, _ = row[7].(time.Time)
		out[fmt.Sprint(row[0])+"/"+fmt.Sprint(row[1])] = a
	}
	return out, nil
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int:
		return int64(x)
	}
	return 0
}

// runPatches runs the pending patches in tx, org by org, each org with rangka.org set to it for the transaction, and
// records each in rk_data_patches. rangka.org is put back afterwards. The first failure is returned as a *PatchError
// and the caller rolls the transaction back.
//
// With rehearse, nothing is meant to be kept (the caller rolls back): each patch runs under a savepoint, so a failing
// one is reported in its PatchRun.Error and the others still run, and then runs a second time under another savepoint
// that is always rolled back; Idempotent says the second run wrote nothing.
func runPatches(ctx context.Context, db *pg.Pool, tx *pg.Tx, reg *meta.Registry, pending []PendingPatch, rehearse bool) ([]PatchRun, error) {
	if len(pending) == 0 {
		return nil, nil
	}
	if PatchRunner == nil {
		return nil, errors.New("data patches: no runner (the engine is not linked)")
	}
	r, err := tx.Query(ctx, "select coalesce(current_setting('rangka.org', true), '')")
	if err != nil {
		return nil, err
	}
	prev := fmt.Sprint(r.Rows[0][0])
	org := "\x00"
	var out []PatchRun
	var first error
	for _, pp := range pending {
		if pp.Org != org {
			org = pp.Org
			if _, err := tx.Exec(ctx, "select set_config('rangka.org', $1, true)", org); err != nil {
				return out, err
			}
		}
		octx := pg.WithOrg(ctx, org)
		if !rehearse {
			run, err := PatchRunner(octx, db, tx, reg, org, pp.Patch)
			if err != nil {
				return out, &PatchError{Org: org, Unit: pp.Patch.Unit, Name: pp.Patch.Name, Err: err}
			}
			if _, err := recordPatch(octx, tx, org, pp.Patch, run, false); err != nil {
				return out, err
			}
			out = append(out, run)
			continue
		}
		run, err := rehearseOne(octx, db, tx, reg, org, pp)
		if err != nil {
			return out, err
		}
		if run.Error != "" && first == nil {
			first = &PatchError{Org: org, Unit: pp.Patch.Unit, Name: pp.Patch.Name, Err: errors.New(run.Error)}
		}
		out = append(out, run)
	}
	if _, err := tx.Exec(ctx, "select set_config('rangka.org', $1, true)", prev); err != nil {
		return out, err
	}
	return out, first
}

// rehearseOne runs a pending patch under a savepoint (rolled back when it fails, keeping the transaction usable),
// then once more under a savepoint that is always rolled back. err is only a failure of the savepoints themselves.
func rehearseOne(ctx context.Context, db *pg.Pool, tx *pg.Tx, reg *meta.Registry, org string, pp PendingPatch) (PatchRun, error) {
	if _, err := tx.Exec(ctx, "savepoint rk_patch"); err != nil {
		return PatchRun{}, err
	}
	run, err := PatchRunner(ctx, db, tx, reg, org, pp.Patch)
	if err == nil {
		_, err = recordPatch(ctx, tx, org, pp.Patch, run, false)
	}
	if err != nil {
		if _, rerr := tx.Exec(ctx, "rollback to savepoint rk_patch"); rerr != nil {
			return PatchRun{}, rerr
		}
		run = pp.plan()
		run.Error = err.Error()
		return run, nil
	}
	if _, err := tx.Exec(ctx, "release savepoint rk_patch"); err != nil {
		return PatchRun{}, err
	}
	if _, err := tx.Exec(ctx, "savepoint rk_patch_again"); err != nil {
		return PatchRun{}, err
	}
	again, aerr := PatchRunner(ctx, db, tx, reg, org, pp.Patch)
	if _, err := tx.Exec(ctx, "rollback to savepoint rk_patch_again"); err != nil {
		return PatchRun{}, err
	}
	run.Idempotent = aerr == nil && again.Writes() == 0
	return run, nil
}
