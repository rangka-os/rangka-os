package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Data patches (contract 0134): the store's migration runs each pending patch through runPatch, in its own
// transaction, so a failing step rolls the whole migration back.

func init() { store.PatchRunner = runPatch }

// runPatch is store.PatchRunner: patch p's steps as a flow run by the system actor of org, in tx, with the rules of
// contract 0134 §3: a manual run (no append_only rows, contract 0026), writes only to the unit's own models
// (op.patchUnit), and the steps a patch may not use refused (the validator reports them first). Writes start no
// record flows, get record history versions attributed to patch:<unit>/<name>, and the audit gets patch.applied.
// Nothing is committed here.
func runPatch(ctx context.Context, db *pg.Pool, tx *pg.Tx, reg *meta.Registry, org string, p *meta.Patch) (store.PatchRun, error) {
	run := store.PatchRun{Org: org, Unit: p.Unit, Name: p.Name, Since: p.Since, Label: p.Label, File: p.Key, Steps: []string{}, Ran: true}
	if bad := refusedPatchStep(p.Steps); bad != "" {
		return run, &StatusError{Status: 422, Code: "patch_step", Msg: fmt.Sprintf("patch %s: a patch cannot use %s (contract 0134 §3)", p.ID(), bad)}
	}
	e := New(db, reg)
	a := Actor{Org: org, ID: "system", System: true}
	o := &op{ctx: ctx, tx: tx, e: e, actor: a, reg: reg, touched: map[string]bool{}, links: map[string]map[string]any{}, hist: &historyBuf{}}
	o.manualRun = true // contract 0026: a patch never writes ledger or stock rows
	o.patchUnit = p.Unit
	o.inFlow = true // its writes start no record flows (contract 0031)
	f := &meta.Flow{Name: "patch:" + p.ID(), App: p.Unit, Label: p.Label, Steps: p.Steps, Raw: p.Raw, Doc: p.Doc}
	out := newFlowResult(f.Name)
	r := &flowRun{o: o, e: e, a: a, f: f, vars: map[string]any{"event": map[string]any{}}, out: out, reg: reg, runID: newFlowToken()}
	o.flow, o.flowRun = f.Name, r.runID // the record history names the patch behind its writes (contract 0101 §5)
	list := make([]any, 0, len(p.Steps))
	for _, st := range p.Steps {
		list = append(list, map[string]any(st))
	}
	err := r.steps(list, "", 0)
	run.Created, run.Updated, run.Deleted = len(out.Created), len(out.Updated), len(out.Deleted)
	run.Steps = out.Steps
	if len(run.Steps) > store.PatchStepLines {
		run.Steps = append(slices.Clip(run.Steps[:store.PatchStepLines]), fmt.Sprintf("… %d more", len(out.Steps)-store.PatchStepLines))
	}
	if err != nil {
		return run, err
	}
	if err := o.flushVersions(); err != nil {
		return run, err
	}
	summary := fmt.Sprintf("%d created, %d updated, %d deleted", run.Created, run.Updated, run.Deleted)
	if err := store.Audit(ctx, tx, org, a.ID, "patch.applied", "patch/"+p.ID(), summary, map[string]any{"since": p.Since}); err != nil {
		return run, err
	}
	return run, nil
}

// refusedPatchStep is the first step kind a patch may not use, at any depth ("" when none).
func refusedPatchStep(steps []map[string]any) string {
	var walk func(list []any) string
	walk = func(list []any) string {
		for _, sv := range list {
			st := meta.AsMap(sv)
			for _, k := range meta.PatchRefusedSteps {
				if _, has := st[k]; has {
					return k
				}
			}
			for _, k := range []string{"then", "else", "do", "on_fail"} {
				if bad := walk(meta.AsList(st[k])); bad != "" {
					return bad
				}
			}
		}
		return ""
	}
	list := make([]any, 0, len(steps))
	for _, st := range steps {
		list = append(list, st)
	}
	return walk(list)
}

// patchWrite refuses a write of a patch to a model its unit does not own (contract 0134 §3): 422 patch_model.
func (r *flowRun) patchWrite(model, i string) error {
	unit := r.o.patchUnit
	if unit == "" || r.registry().PatchOwns(unit, model) {
		return nil
	}
	return &StatusError{Status: 422, Code: "patch_model", Msg: fmt.Sprintf("%s step %s: %s is not a model of %s; a patch writes only its own unit's models", r.f.Name, i, model, unit)}
}

// CapturePatchFailure enters a migration that a data patch failed in that patch's organisation's error log
// (contract 0134 §2 x 0131 §1): a flow entry named patch:<unit>/<name>, as the patch's record history names it, whose
// message says which migration rolled back (source: serve, migrate, changeset) and why. The entry is written outside
// the rolled-back transaction, so it stays. Any other error, and a rehearsal's failure (the change set is invalid,
// nothing was applied), is not entered. It reports whether an entry was captured.
func CapturePatchFailure(ctx context.Context, rec *errlog.Recorder, err error, source string) bool {
	var pe *store.PatchError
	if rec == nil || !errors.As(err, &pe) || errors.Is(err, context.Canceled) {
		return false
	}
	kind := "patch:" + pe.Unit + "/" + pe.Name
	ent := errlog.Entry{Org: pe.Org, Source: errlog.SourceFlow, Kind: kind, Flow: kind, Actor: "system",
		Message: fmt.Sprintf("migration (%s) rolled back: %v", source, err)}
	var se *StatusError
	var ve *ValidationError
	var pme *PermissionError
	switch {
	case errors.As(err, &pme):
		ent.Code = "permission_denied"
	case errors.As(err, &ve):
		ent.Code = "validation_failed"
	case errors.As(err, &se):
		ent.Code = se.Code
	}
	rec.Capture(pg.WithOrg(ctx, pe.Org), ent)
	return true
}
