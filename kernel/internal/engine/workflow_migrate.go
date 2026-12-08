package engine

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The load step of a workflow change (contract 0107 §8): after the registry is loaded, every record whose workflow
// value is a migrate key moves to the mapped state, and (migrate.docstatus) every record whose value is empty or no
// state gets the state of its docstatus. Org by org, workflowMigrateBatch rows per transaction, each moved record with
// one history entry {transition: {from, to}, by: workflow migration}. No event is emitted and no flow runs: the
// records are moved by one statement, not through a unit of work.
//
// A rule never changes a record's docstatus: a value rule whose state has another docstatus than the record skips it
// (the docstatus rule may still take it), so a migration never submits, unsubmits or cancels a document. The change
// set refuses such a mapping before it applies (workflow_state_in_use).

const (
	// workflowMigrateBatch is how many records one transaction moves.
	workflowMigrateBatch = 500
	// workflowMigrateBudget bounds one load's migration (a change set's apply runs it in the request, and request-only
	// mode has no background work): what is left moves on the next load or tick, since the step is idempotent.
	workflowMigrateBudget = 20 * time.Second
	// workflowMigrationBy marks the history entries a migration writes.
	workflowMigrationBy = "workflow migration"
)

// MigrateWorkflows runs the load step for the current registry within workflowMigrateBudget. ctx need not carry an org.
func (e *Engine) MigrateWorkflows(ctx context.Context) error {
	_, err := e.MigrateWorkflowsUntil(ctx, time.Now().Add(workflowMigrateBudget))
	return err
}

// MigrateWorkflowsUntil is MigrateWorkflows that stops between batches once deadline has passed, and reports whether
// nothing is left. Once a registry's step is done it is not run again for that registry.
func (e *Engine) MigrateWorkflowsUntil(ctx context.Context, deadline time.Time) (done bool, err error) {
	reg := e.Reg()
	if e.wfMigrated.Load() == reg {
		return true, nil
	}
	n, done, err := e.migrateWorkflows(ctx, deadline, workflowMigrateBatch, 0)
	if n > 0 {
		e.Log("workflow migration: %d record(s) moved", n)
	}
	if err == nil && done {
		e.wfMigrated.Store(reg)
	} else if err == nil {
		e.Log("workflow migration: records are left; the next load finishes them")
	}
	return done, err
}

// stateMigrations are the migrations the registry's workflows declare, by model name.
func stateMigrations(reg *meta.Registry) []store.StateMigration {
	var names []string
	for n, m := range reg.Models {
		if w := m.Workflow; w != nil && !m.IsChild && (len(w.Migrate) > 0 || len(w.MigrateDocstatus) > 0) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []store.StateMigration
	for _, n := range names {
		m := reg.Models[n]
		w := m.Workflow
		ds := map[string]int{}
		sm := store.StateMigration{Model: n, Field: w.Field, Submittable: m.IsSubmittable}
		for _, s := range w.States {
			ds[s.Name] = s.Docstatus
			sm.States = append(sm.States, s.Name)
		}
		for from, to := range w.Migrate {
			if d, ok := ds[to]; ok {
				if _, isState := ds[from]; !isState {
					sm.ByValue = append(sm.ByValue, store.StateMove{From: from, Docstatus: d, To: to})
				}
			}
		}
		for d, to := range w.MigrateDocstatus {
			if sd, ok := ds[to]; ok && sd == d { // a docstatus maps only to a state of that docstatus
				sm.ByDocstatus = append(sm.ByDocstatus, store.StateMove{Docstatus: d, To: to})
			}
		}
		if len(sm.ByValue)+len(sm.ByDocstatus) > 0 {
			out = append(out, sm)
		}
	}
	return out
}

// migrateWorkflows makes one pass: per model and org it moves records batch rows per transaction, each batch reading
// on from the last name of the one before, until the org is read through, deadline has passed (zero: no deadline) or
// maxBatches transactions ran (0: no limit). Done is decided from the data afterwards: a pass that ran through and
// left nothing to move (no row another transaction held) is done. It reports how many records moved.
func (e *Engine) migrateWorkflows(ctx context.Context, deadline time.Time, batch, maxBatches int) (moved int, done bool, err error) {
	reg := e.Reg()
	batches := 0
	stop := func() bool {
		return ctx.Err() != nil || (!deadline.IsZero() && time.Now().After(deadline)) || (maxBatches > 0 && batches >= maxBatches)
	}
	migrations := stateMigrations(reg)
	for _, sm := range migrations {
		orgs, err := store.StateMigrationOrgs(ctx, e.DB, sm)
		if err != nil {
			return moved, false, err
		}
		for _, org := range orgs {
			after := ""
			for {
				if stop() {
					return moved, false, ctx.Err()
				}
				n, last, err := e.moveStatesBatch(ctx, reg, org, sm, after, batch)
				batches++
				moved += n
				if err != nil {
					return moved, false, err
				}
				if n < batch {
					break
				}
				after = last
			}
		}
	}
	for _, sm := range migrations { // what the pass could not take: rows another transaction held
		left, err := store.StateMigrationOrgs(ctx, e.DB, sm)
		if err != nil {
			return moved, false, err
		}
		if len(left) > 0 {
			e.Log("workflow migration: %s: records held by other transactions in %s were skipped; the next pass moves them", sm.Model, strings.Join(left, ", "))
			return moved, false, nil
		}
	}
	return moved, true, nil
}

// moveStatesBatch moves up to batch records of org named after after in one transaction, with their history entries,
// and returns how many moved and the last name the batch read.
func (e *Engine) moveStatesBatch(ctx context.Context, reg *meta.Registry, org string, sm store.StateMigration, after string, batch int) (int, string, error) {
	ctx = pg.WithOrg(ctx, org)
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return 0, after, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a no-op after commit
	rows, err := store.MoveStates(ctx, tx, org, sm, after, batch)
	if err != nil || len(rows) == 0 {
		return 0, after, err
	}
	last := rows[len(rows)-1].Name
	m := reg.Models[sm.Model]
	if m.TrackChanges {
		f := m.Field(sm.Field)
		vs := make([]store.NewVersion, 0, len(rows))
		for _, r := range rows {
			vs = append(vs, store.NewVersion{Model: m.Name, RID: r.RID, Name: r.Name, Op: "transitioned", Actor: "system", ActorKind: "system",
				Changes: migrationChanges(reg, f, r)})
		}
		if err := store.WriteVersions(ctx, tx, org, vs); err != nil {
			return 0, after, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, after, err
	}
	if e.Cache != nil {
		e.bumpDashGen(org)
		e.Cache.DeletePrefix("dash:" + org + ":")
	}
	if e.OnWrite != nil {
		e.OnWrite(org, m.Name)
	}
	return len(rows), last, nil
}

// migrationChanges is a moved record's history entry: the field's change and the transition, marked as a migration.
func migrationChanges(reg *meta.Registry, f *meta.Field, r store.MovedState) json.RawMessage {
	cs := changeSet{Transition: &transitionChange{From: r.From, To: r.To}, By: workflowMigrationBy}
	if f != nil {
		var old any
		if r.From != "" {
			old = r.From
		}
		d := &differ{reg: reg, left: historyVersionBytes}
		if c := d.change(f, old, r.To, false); c != nil {
			cs.Fields = map[string]*fieldChange{f.Name: c}
		}
	}
	return fitVersion(cs)
}
