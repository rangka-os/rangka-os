package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// MaxFlowDepth is how deep run_flow steps may nest (contract 0117 §4): the flow an event or a caller starts is level
// 0, and a run_flow step at level MaxFlowDepth fails the run with 422 flow_depth. It bounds a flow that runs itself.
const MaxFlowDepth = 5

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// evalMap evaluates a map of key → CEL expression (a number, true/false or null is kept as written), in key order,
// all against the variables as they are before the step. what names the step key in errors (set, with, return).
func (r *flowRun) evalMap(src map[string]any, i, what string) (map[string]any, error) {
	out := make(map[string]any, len(src))
	for _, k := range sortedKeys(src) {
		expr, isStr := src[k].(string)
		if !isStr {
			out[k] = src[k]
			continue
		}
		v, err := cel.Eval(expr, r.env())
		if err != nil {
			return nil, fmt.Errorf("step %s %s %s: %w", i, what, k, err)
		}
		out[k] = cel.Unwrap(v)
	}
	return out, nil
}

// setStep keeps values in variables of the run (contract 0117 §3). Every expression sees the variables as they were
// before the step, so set: {a: "b", b: "a"} swaps them. The variables are saved with the run when a later step waits,
// like as: values. event is the run's trigger and cannot be set (the schema refuses it; a registry built otherwise
// fails here).
func (r *flowRun) setStep(st map[string]any, i string) error {
	src := meta.AsMap(st["set"])
	if len(src) == 0 {
		return badRequest(fmt.Sprintf("flow %s step %s: set needs at least one variable", r.f.Name, i))
	}
	if hasKey(src, "event") {
		return badRequest(fmt.Sprintf("flow %s step %s: set cannot change event", r.f.Name, i))
	}
	vals, err := r.evalMap(src, i, "set")
	if err != nil {
		return err
	}
	names := sortedKeys(vals)
	for _, k := range names {
		r.vars[k] = vals[k]
	}
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: set %d variable(s)", i, len(names)))
	return nil
}

// returnValue is the value of a return step (contract 0117 §5): a CEL expression, an object of key → CEL, or nothing.
func (r *flowRun) returnValue(spec any, i string) (any, error) {
	switch x := spec.(type) {
	case nil:
		return nil, nil
	case string:
		v, err := cel.Eval(x, r.env())
		if err != nil {
			return nil, fmt.Errorf("step %s return: %w", i, err)
		}
		return cel.Unwrap(v), nil
	case map[string]any:
		return r.evalMap(x, i, "return")
	}
	return spec, nil // a number or true/false, kept as written
}

// deleteStep deletes the record a variable holds (contract 0117 §2), exactly as DELETE /r/{model}/{name} would for
// the flow's actor: the delete grant and row scope, a submitted document refused, its links' on_delete (restrict,
// cascade, set_null, contract 0106), each removed record into Sampah when its model keeps a bin (contract 0104), and
// the final link check. Writes made by a flow start no record flows, so the <model>.deleted flows of what it removes
// do not run (as for its creates and updates). A record its model keeps no bin for loses its attachment rows in the
// transaction and its unused blobs after the commit (DropAttachments). The variable is null afterwards.
func (r *flowRun) deleteStep(st map[string]any, i string) error {
	o := r.o
	v := str(st["delete"])
	target := meta.AsMap(r.vars[v])
	mn, name := str(target["_model"]), str(target["name"])
	if mn == "" || name == "" {
		return badRequest(fmt.Sprintf("flow %s step %s: delete needs a variable holding a record found or created earlier", r.f.Name, i))
	}
	if err := r.patchWrite(mn, i); err != nil {
		return err
	}
	if o.eventRecord == mn+"/"+name {
		// the save that started this flow answers with its record once the flow ends: it cannot be gone
		return conflict("flow_delete_event_record", fmt.Sprintf("flow %s step %s: %s %s sedang disimpan dan memicu alur ini, jadi tidak bisa dihapus oleh alur yang sama", r.f.Name, i, mn, name))
	}
	// the delete bounds every lock wait of the transaction (deleteLockTimeout); the flow's later steps get the
	// timeout the unit had before
	var prev string
	if res, err := o.tx.Query(o.ctx, "select current_setting('lock_timeout')"); err != nil {
		return err
	} else if len(res.Rows) == 1 {
		prev = str(res.Rows[0][0])
	}
	before := len(o.unbinned)
	if err := o.deleteRecord(mn, name); err != nil {
		var pe *pg.Error
		if errors.As(err, &pe) && pe.Code == "55P03" { // lock_timeout, as DeleteRecord answers it
			err = conflict("busy", "Data ini sedang dipakai proses lain, jadi belum bisa dihapus. Coba lagi sebentar lagi.")
		}
		return fmt.Errorf("step %s delete %s %s: %w", i, mn, name, err)
	}
	if _, err := o.tx.Exec(o.ctx, "select set_config('lock_timeout', $1, true)", prev); err != nil {
		return err
	}
	// records deleted for good: nobody after this unit removes their attachments (a DELETE by hand does it in its
	// handler), so their rows go now and their blobs once the unit commits
	gone := append([]RecordRef{}, o.unbinned[before:]...)
	o.unbinned = o.unbinned[:before]
	var atts []store.Attachment
	for _, g := range gone {
		rows, err := store.DeleteRecordAttachments(o.ctx, o.tx, o.actor.Org, g.Model, g.Name)
		if err != nil {
			return err
		}
		atts = append(atts, rows...)
	}
	if len(atts) > 0 && r.e.DropAttachments != nil {
		org, drop, ctx := o.actor.Org, r.e.DropAttachments, context.WithoutCancel(o.ctx)
		o.tx.AfterCommit(func() { drop(pg.WithOrg(ctx, org), org, atts) })
	}
	r.vars[v] = nil
	r.out.Deleted = append(r.out.Deleted, mn+"/"+name)
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: delete %s %s", i, mn, name))
	return nil
}

// runFlowStep runs another flow's steps in this run (contract 0117 §4): the same transaction and actor, its event the
// with: values, its own variables, and its if: checked first. A flow with on: is refused (its steps trust its event as
// one the kernel or a connector saw), and so is one with idempotency: (its key would be claimed by a run it does not
// own), and wait and approve inside it (they are only allowed at the top level of the flow a run started); its
// schedule: and queue: do not apply. What it creates, changes, deletes, calls and
// notifies is reported in this run's result, its steps numbered under the run_flow step ("3.hitung.1"). as: holds
// what its return step gave, or null.
func (r *flowRun) runFlowStep(st map[string]any, i, as string) error {
	o := r.o
	name := str(st["run_flow"])
	if r.depth >= MaxFlowDepth {
		return &StatusError{Status: 422, Code: "flow_depth", Msg: fmt.Sprintf("flow %s step %s: run_flow %s lebih dari %d tingkat (alur yang menjalankan dirinya sendiri tanpa henti?)", r.f.Name, i, name, MaxFlowDepth),
			Detail: map[string]any{"flow": name, "max_depth": MaxFlowDepth}}
	}
	sub := r.registry().Flows[name]
	if sub == nil || !r.registry().IsInstalled(sub.App) {
		return badRequest(fmt.Sprintf("flow %s step %s: run_flow %s is not an installed flow", r.f.Name, i, name))
	}
	if sub.On != "" {
		// a flow on an event trusts it as what the kernel or a connector saw; with: is what this flow wrote (as a run
		// by hand of such a flow by a member is refused or rebuilt, RunFlow)
		return badRequest(fmt.Sprintf("flow %s step %s: run_flow %s starts on %s; run_flow runs only flows without on:", r.f.Name, i, name, sub.On))
	}
	if sub.Idempotency != "" {
		return badRequest(fmt.Sprintf("flow %s step %s: run_flow %s has idempotency:, which only the flow a run started may have", r.f.Name, i, name))
	}
	with, err := r.evalMap(meta.AsMap(st["with"]), i, "with")
	if err != nil {
		return err
	}
	if r.noticeSeen == nil {
		r.noticeSeen = map[string]int{}
	}
	if r.refSeen == nil {
		r.refSeen = map[string]int{}
	}
	sr := &flowRun{o: o, e: r.e, a: r.a, f: sub, vars: map[string]any{"event": with}, out: r.out, reg: r.registry(),
		runID: r.runID, noticeSeen: r.noticeSeen, refSeen: r.refSeen, depth: r.depth + 1}
	if sub.If != "" {
		v, err := cel.Eval(sub.If, sr.env())
		if err != nil || !cel.Truthy(v) {
			if as != "" {
				r.vars[as] = nil
			}
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: run_flow %s skipped", i, name))
			return nil
		}
	}
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: run_flow %s", i, name))
	prevFlow := o.flow // the record history names the flow whose step writes (contract 0101 §5)
	o.flow = sub.Name
	defer func() { o.flow = prevFlow }()
	list := make([]any, 0, len(sub.Steps))
	for _, s := range sub.Steps {
		list = append(list, map[string]any(s))
	}
	if err := sr.steps(list, i+"."+name+".", 0); err != nil {
		return fmt.Errorf("run_flow %s: %w", name, err)
	}
	if as != "" {
		r.vars[as] = sr.returned
	}
	return nil
}
