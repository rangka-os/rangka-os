package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Running a workflow transition (contract 0107 §3): the one path that changes a model's workflow field.

// ErrTransitionHeld is HookCtx.Transition's answer when an approval holds the transition: the record comes back
// unchanged, and the hook tells it with errors.Is.
var ErrTransitionHeld = errors.New("transition held for approval")

// TransitionResult is a transition's answer: the record, or the approval requests that hold it (Held non-empty, the
// record unchanged).
type TransitionResult struct {
	Record   store.Record
	Held     []store.Approval
	Warnings []Issue // the warn rules of the save, submit or cancel the transition ran, as Result carries them
}

// AvailableTransition is a transition the caller may run on a record now (§6 GET …/transitions): the state, the
// caller and the transition's if: allow it. Held says it will wait for approval.
type AvailableTransition struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	To      string   `json:"to,omitempty"` // left out when the workflow field is hidden from the caller (contract 0027)
	Fields  []string `json:"fields"`
	Require []string `json:"require"`
	Held    bool     `json:"held"`
	Primary bool     `json:"primary"`
}

// transitionNote is the transition the next history version of model/name records (o.version attaches it).
type transitionNote struct {
	model, name string
	change      *transitionChange
}

// verbOverlay is the state and values a transition hands to submit or cancel: applied to the record the verb loads
// under its row lock, so its checks, its hold and its single write see the state entered (§3 step 7).
type verbOverlay struct {
	model, name string
	set         store.Record
}

// Transition runs transition on model/name as a (§3). A kernel actor runs it as Go code: only auto transitions.
func (e *Engine) Transition(ctx context.Context, a Actor, model, name, transition string, values map[string]any) (*TransitionResult, error) {
	if err := e.VirtualRefusal(model, true); err != nil { // contract 0157 §5
		return nil, err
	}
	var res *TransitionResult
	err := e.run(ctx, a, func(o *op) error {
		m, err := o.model(model)
		if err != nil {
			return err
		}
		t, err := workflowTransition(m, transition)
		if err != nil {
			return err
		}
		res, err = o.transition(m, name, t, values, a.System)
		return err
	})
	if err != nil {
		return nil, err
	}
	if m := e.Reg().Model(model); m != nil && res.Record != nil { // contract 0027: the record as a may see it
		e.Redact(a, m, res.Record)
	}
	return res, nil
}

// Transition runs a transition from a hook (§2): Go code, so only auto transitions, whoever the request is by.
func (h *HookCtx) Transition(model, name, transition string, values map[string]any) (store.Record, error) {
	m, err := h.op.model(model)
	if err != nil {
		return nil, err
	}
	t, err := workflowTransition(m, transition)
	if err != nil {
		return nil, err
	}
	res, err := h.op.transition(m, name, t, values, true)
	if err != nil {
		return nil, err
	}
	if len(res.Held) > 0 {
		return res.Record, ErrTransitionHeld
	}
	return res.Record, nil
}

// workflowTransition is the transition called name of m's workflow, else 422 unknown_transition.
func workflowTransition(m *meta.Model, name string) (*meta.Transition, error) {
	if m.Workflow != nil {
		if t := m.Workflow.Transition(name); t != nil {
			return t, nil
		}
	}
	return nil, &StatusError{Status: 422, Code: "unknown_transition", Msg: "Tombol tahap " + name + " tidak ada di " + m.Name,
		Detail: map[string]any{"transition": name}}
}

// transition runs t on m/name in o's transaction, in the order of §3. bySystem marks Go code and flows: they need
// auto: true and skip the read grant and row scope, as hooks skip grants; a person needs one of t's roles.
func (o *op) transition(m *meta.Model, name string, t *meta.Transition, values map[string]any, bySystem bool) (*TransitionResult, error) {
	w := m.Workflow
	// 1. the record under its row lock (advisory lock, then row: two runs at once queue here)
	cur, err := o.lockLoad(m, name)
	if err != nil {
		return nil, err
	}
	if !bySystem {
		if err := o.transitionReadable(m, cur); err != nil {
			return nil, err
		}
	}
	// 2. the state it leaves, read under the lock
	from := str(cur[w.Field])
	if !slices.Contains(t.From, from) {
		return nil, o.stateChanged(m, from)
	}
	fromDS, toDS := transitionDocstatus(m, cur, t)
	// 3. the caller: the model's grants decide first (a workflow only narrows), then the transition's roles
	if !bySystem {
		if err := o.transitionGrants(m, cur, fromDS, toDS); err != nil {
			return nil, err
		}
	}
	if err := o.transitionCaller(t, cur, bySystem); err != nil {
		return nil, err
	}
	// 4. the values: only the transition's fields, as the caller may write them
	next, err := o.transitionValues(m, cur, t, values, bySystem)
	if err != nil {
		return nil, err
	}
	// 5. require and if, on the record with the values and the new state
	probe := cloneRecord(next)
	o.prepare(m, probe, false)
	if !bySystem && len(values) > 0 {
		if err := o.transitionWriteAfter(m, probe, from, fromDS, toDS); err != nil {
			return nil, err
		}
	}
	if err := o.transitionCondition(m, probe, t); err != nil {
		return nil, err
	}
	// 6. approval: the transition's approve: and the model's submit/cancel policies, as one request set
	if held, err := o.transitionHold(m, cur, probe, t, values, fromDS, toDS, bySystem); err != nil || len(held) > 0 {
		if err != nil {
			return nil, err
		}
		return &TransitionResult{Record: o.e.Output(m, cur), Held: held}, nil
	}
	// 7. enter the state. A pending transition request of this record was asked for in the state it leaves: its from
	// no longer holds, so it ends void with state_changed (the record's other requests are voided as before).
	if err := o.voidTransitionRequests(m, name); err != nil {
		return nil, err
	}
	set := store.Record{w.Field: t.To}
	for k := range values {
		set[k] = next[k]
	}
	o.transitionNote = &transitionNote{model: m.Name, name: name, change: &transitionChange{Name: t.Name, From: from, To: t.To}}
	defer func() { o.transitionNote, o.overlay, o.inTransition = nil, nil, false }()
	var rec store.Record
	var warns []Issue
	switch {
	case fromDS == 0 && toDS == 0:
		patch := map[string]any{}
		for k, v := range set {
			patch[k] = v
		}
		o.inTransition = true // the save passes the field lock and the state's edit rights; update clears it once written
		res, err := o.update(m.Name, name, patch, false, false)
		if err != nil {
			return nil, err
		}
		rec, warns = res.Record, res.Warnings
	case fromDS == 0 && toDS == 1, fromDS == 1 && toDS == 2:
		o.overlay = &verbOverlay{model: m.Name, name: name, set: set}
		var res *Result
		if toDS == 1 {
			res, err = o.submit(m.Name, name, false)
		} else {
			res, err = o.cancel(m.Name, name)
		}
		if err != nil {
			return nil, err
		}
		rec, warns = res.Record, res.Warnings // never held here: step 6 asked for the verb's policies (submit and cancel skip their hold)
	case fromDS == 1 && toDS == 1:
		if rec, err = o.transitionNarrow(m, cur, set); err != nil {
			return nil, err
		}
	default: // the validator refuses these (0 → 2, out of a cancelled state)
		return nil, conflict("immutable", fmt.Sprintf("Tombol %s tidak bisa dijalankan dari dokumen berstatus %d ke %d", transitionLabel(t), fromDS, toDS))
	}
	o.transitionNote, o.inTransition = nil, false
	// 8 is the version written above. 9. the event, and flows on it (none for a flow's own transition: no chains, §5)
	if err := o.event(m, rec, "transitioned"); err != nil {
		return nil, err
	}
	if !(bySystem && o.inFlow) {
		extra := map[string]any{"from": from, "to": t.To, "transition": t.Name}
		ran, err := o.recordFlowsWith(m, cur, rec, "transitioned", extra)
		if err != nil {
			return nil, err
		}
		if ran { // a flow may have written the record: answer with what is stored now
			if rec, err = o.load(m, str(rec["name"])); err != nil {
				return nil, err
			}
		}
	}
	return &TransitionResult{Record: o.e.Output(m, rec), Warnings: warns}, nil
}

// transitionReadable refuses a record the person cannot read or that lies outside their row scope with 404 (§3
// step 1), so the answer does not tell them it exists.
func (o *op) transitionReadable(m *meta.Model, cur store.Record) error {
	err := o.authorize(m, "read", o.e.Output(m, copyRecord(cur)))
	if err == nil {
		err = o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, cur, "read")
	}
	var pe *PermissionError
	if errors.As(err, &pe) {
		return notFound(m.Name + " " + str(cur["name"]))
	}
	return err
}

// transitionGrants checks a person's grants for a transition (§3 step 3): write on the stored record for every
// transition, submit for one entering a docstatus 1 state, cancel for one entering docstatus 2 (403
// permission_denied). The plan read-only check of a write comes with them.
//
// Each grant comes with its row scope check as the plain verb makes it (update, submit, cancel): every filled scope
// field in the caller's scope (RowScope.Writable), not the read rule's any one.
func (o *op) transitionGrants(m *meta.Model, cur store.Record, fromDS, toDS int64) error {
	out := o.e.Output(m, copyRecord(cur))
	for _, c := range transitionGrantChecks(fromDS, toDS) {
		if err := o.authorize(m, c.grant, out); err != nil {
			return err
		}
		if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, cur, c.guard); err != nil {
			return err
		}
	}
	return nil
}

// grantCheck is a grant a transition needs and the guardIn action of its row scope check.
type grantCheck struct{ grant, guard string }

// transitionGrantChecks are the grants a transition from docstatus fromDS to toDS needs: write, and submit for
// 0 → 1 or cancel for 1 → 2.
func transitionGrantChecks(fromDS, toDS int64) []grantCheck {
	checks := []grantCheck{{"write", "update"}}
	switch {
	case fromDS == 0 && toDS == 1:
		checks = append(checks, grantCheck{"submit", "submit"})
	case fromDS == 1 && toDS == 2:
		checks = append(checks, grantCheck{"cancel", "cancel"})
	}
	return checks
}

// transitionWriteAfter checks a person's grants and row scope on the record with the transition's values applied
// (rec, prepared), as a save checks the patched record: values may not hand the record outside them. The grants are
// write, and submit (0 → 1) or cancel (1 → 2) with it, each with its verb's row scope check: submit and cancel skip
// their own grant check under the transition's overlay, so a computed field the values raise past a submit grant's
// if: is refused here. The workflow field is checked at the state the record leaves (from), so a grant such as
// if: state == 'draft' does not refuse every transition out of draft.
func (o *op) transitionWriteAfter(m *meta.Model, rec store.Record, from string, fromDS, toDS int64) error {
	chk := copyRecord(rec)
	chk[m.Workflow.Field] = from
	for _, c := range transitionGrantChecks(fromDS, toDS) {
		if err := o.authorize(m, c.grant, o.e.Output(m, copyRecord(chk))); err != nil {
			return err
		}
		if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, chk, c.guard); err != nil {
			return err
		}
	}
	return nil
}

// transitionRequired is the 409 of a plain submit or cancel of a document whose model has a workflow (§2): it would
// move docstatus without the state.
func transitionRequired(m *meta.Model, verb string) error {
	return &StatusError{Status: 409, Code: "transition_required", Msg: "Dokumen ini berpindah tahap lewat tombol tahap, bukan " + verb + " langsung",
		Detail: map[string]any{"verb": verb}}
}

// stateChanged is the 409 of a transition whose from no longer holds; the state is named unless hidden from the
// caller.
func (o *op) stateChanged(m *meta.Model, state string) error {
	se := &StatusError{Status: 409, Code: "state_changed", Msg: "Dokumen sudah pindah tahap; muat ulang lalu coba lagi"}
	if !o.e.FieldHidden(o.actor, m, m.Field(m.Workflow.Field)) {
		label := state
		if st := m.WorkflowState(state); st != nil {
			label = stateLabel(st)
		}
		se.Msg = "Dokumen sudah di tahap " + label + "; muat ulang lalu coba lagi"
		se.Detail = map[string]any{"state": state}
	}
	return se
}

// transitionCaller checks who runs t (§3 step 3): Go code and flows need auto: true, a person one of t's roles.
func (o *op) transitionCaller(t *meta.Transition, cur store.Record, bySystem bool) error {
	if bySystem && t.Auto || !bySystem && o.holdsStateRole(t.Roles, cur) {
		return nil
	}
	msg := "Anda tidak berhak menjalankan " + transitionLabel(t)
	if bySystem {
		msg = transitionLabel(t) + " hanya dijalankan oleh orang (bukan auto)"
	}
	return &StatusError{Status: 403, Code: "transition_forbidden", Msg: msg, Detail: map[string]any{"transition": t.Name}}
}

// transitionValues applies values to cur (§3 step 4): only keys in t's fields, never the workflow field, and for a
// person only fields they may write (not read_only, read_only_for or hidden). From a submitted state, a money or
// stock field (computed now, §4) is refused 409 immutable. A person's values then pass a client save's checks
// (min_rows of a sent table, image and signature attachments of this record, set_once; 422). It returns the record
// with the values and the new state.
func (o *op) transitionValues(m *meta.Model, cur store.Record, t *meta.Transition, values map[string]any, bySystem bool) (store.Record, error) {
	w := m.Workflow
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sensitive map[string]bool
	if m.IsSubmittable && toInt(cur["docstatus"]) == 1 {
		sensitive = meta.WorkflowSensitiveIn(m, o.registry().Model)
	}
	for _, k := range keys {
		f := m.Field(k)
		if f == nil || k == w.Field || !slices.Contains(t.Fields, k) ||
			!bySystem && (f.ReadOnly || o.e.clientLocked(o.actor, m, f)) {
			return nil, &StatusError{Status: 422, Code: "field_not_allowed", Msg: k + " tidak bisa diisi lewat " + transitionLabel(t),
				Detail: map[string]any{"field": k}}
		}
		if sensitive[k] {
			return nil, o.immutableField(m, m.WorkflowState(str(cur[w.Field])), f)
		}
	}
	next, issues := o.e.normalizeIn(o.registry(), m, values, cur, false)
	if len(issues) > 0 {
		return nil, validation(issues, nil)
	}
	if !bySystem { // a person's values pass the client-write checks of a save
		issues = minRows(m, next, func(f string) bool { _, sent := values[f]; return sent })
		more, err := o.checkAttachFields(m, next, cur, str(cur["name"]))
		if err != nil {
			return nil, err
		}
		issues = append(issues, more...)
		issues = append(issues, checkSetOnce(m, next, cur)...)
		if len(issues) > 0 {
			return nil, validation(issues, nil)
		}
	}
	next[w.Field] = t.To
	return next, nil
}

// transitionCondition checks t's require and if on rec (§3 step 5): 422 transition_condition naming the failing part
// (a require field hidden from the caller is not named).
// An if that cannot be evaluated fails (fail closed, as rules do).
func (o *op) transitionCondition(m *meta.Model, rec store.Record, t *meta.Transition) error {
	for _, r := range t.Require {
		if missing(rec[r]) {
			f := m.Field(r)
			if f != nil && o.e.FieldHidden(o.actor, m, f) { // contract 0027: a hidden field is not named
				return &StatusError{Status: 422, Code: "transition_condition", Msg: "Syarat " + transitionLabel(t) + " belum terpenuhi",
					Detail: map[string]any{"condition": "require"}}
			}
			label := r
			if f != nil {
				label = labelOr(f)
			}
			return &StatusError{Status: 422, Code: "transition_condition", Msg: label + " wajib diisi untuk " + transitionLabel(t),
				Detail: map[string]any{"field": r}}
		}
	}
	if ok := o.transitionIf(m, rec, t); !ok {
		return &StatusError{Status: 422, Code: "transition_condition", Msg: "Syarat " + transitionLabel(t) + " belum terpenuhi",
			Detail: map[string]any{"condition": "if"}}
	}
	return nil
}

// transitionIf evaluates t's if on rec: true without one, false when it fails or cannot be evaluated.
func (o *op) transitionIf(m *meta.Model, rec store.Record, t *meta.Transition) bool {
	if t.If == "" {
		return true
	}
	v, err := o.scope(m, rec).eval(t.If)
	if err != nil {
		o.e.Log("workflow %s.%s if could not be evaluated on %v: %v", m.Name, t.Name, rec["name"], err)
		return false
	}
	return cel.Truthy(v)
}

// transitionVerb is the verb of t's approval requests (0007's request verb, as submit or an action name).
func transitionVerb(t *meta.Transition) string { return "transition:" + t.Name }

// transitionPolicies are the approval policies that cover t (§3 step 6, Existing approvals): its own approve: as a
// policy named transition:<name>, then the model's policies on the verb it runs (submit for 0 → 1, cancel for
// 1 → 2). One hold asks for all of them, so approving them re-runs the transition, which then runs the verb.
func transitionPolicies(m *meta.Model, t *meta.Transition, fromDS, toDS int64) []meta.Approval {
	var pols []meta.Approval
	if a := t.Approve; a != nil {
		p := meta.Approval{Name: transitionVerb(t), On: transitionVerb(t), When: a.When, Approvers: a.Approvers}
		if a.Label != "" {
			p.Label = meta.Label{"id": a.Label}
		}
		pols = append(pols, p)
	}
	switch {
	case fromDS == 0 && toDS == 1:
		pols = append(pols, m.ApprovalsFor("submit")...)
	case fromDS == 1 && toDS == 2:
		pols = append(pols, m.ApprovalsFor("cancel")...)
	}
	return pols
}

// transitionHold is §3 step 6: the requests t needs, with verb transition:<name> and args {values} ({values,
// system: true} when Go code or a flow runs it, so the approved re-run is the system's again). A policy's when
// reads probe, the record as the transition would write it; the requests are bound to cur, the stored record, so
// any edit voids them and Approve finds them current. Before asking, the verb the transition runs is checked as it
// would be (transitionVerbChecks), so a document that cannot be submitted or cancelled is refused now, not after
// approval. Inside Approve's re-run the approved requests satisfy their policies and are marked used (0007 single
// use). It returns the call's requests when one is still pending.
func (o *op) transitionHold(m *meta.Model, cur, probe store.Record, t *meta.Transition, values map[string]any, fromDS, toDS int64, bySystem bool) ([]store.Approval, error) {
	pols := o.matchingPolicies(m, probe, transitionPolicies(m, t, fromDS, toDS))
	if len(pols) == 0 {
		return nil, nil
	}
	if err := o.transitionVerbChecks(m, cur, probe, fromDS, toDS); err != nil {
		return nil, err
	}
	if values == nil { // stored as {}: the re-run's args read back equal
		values = map[string]any{}
	}
	args := map[string]any{"values": values}
	if bySystem {
		args["system"] = true
	}
	pending, all, err := o.holdWith(m, pols, cur, Snapshot(m, cur), transitionVerb(t), args)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	return all, nil
}

// transitionVerbChecks runs the checks the verb a transition enters makes before 0007 holds it, on probe (the record
// with the values and the new state, prepared): for 0 → 1 submit's one live amendment and its validation (check on:
// submit, 422; a warning needs force, which a transition never sends); for 1 → 2 cancel's device check and its
// on: cancel rules.
func (o *op) transitionVerbChecks(m *meta.Model, cur, probe store.Record, fromDS, toDS int64) error {
	switch {
	case fromDS == 0 && toDS == 1:
		if af := str(cur["amended_from"]); af != "" {
			if err := o.oneLiveAmendment(m, af, str(cur["name"])); err != nil {
				return err
			}
		}
		errs, warns, err := o.check(m, probe, "submit")
		if err != nil {
			return err
		}
		if len(errs) > 0 {
			return validation(errs, warns)
		}
		if len(warns) > 0 {
			v := validation(nil, warns)
			v.NeedsForce = true
			return v
		}
	case fromDS == 1 && toDS == 2:
		if err := o.cancelHere(m, str(cur["name"])); err != nil {
			return err
		}
		if errs, warns := o.cancelRules(m, probe); len(errs) > 0 {
			return validation(errs, warns)
		}
	}
	return nil
}

// voidTransitionRequests voids the record's pending transition requests with reason state_changed (§3 step 6).
func (o *op) voidTransitionRequests(m *meta.Model, name string) error {
	voided, err := store.VoidVerbPrefixApprovals(o.ctx, o.tx, o.actor.Org, m.Name, name, "transition:", "state_changed")
	if err != nil {
		return err
	}
	for i := range voided {
		if err := o.approvalEvent(&voided[i], "approval.void", map[string]any{"reason": "state_changed"}); err != nil {
			return err
		}
	}
	return nil
}

// transitionOf is the transition an approval request of verb transition:<name> re-runs on m, or nil.
func transitionOf(m *meta.Model, ap *store.Approval) *meta.Transition {
	if m == nil || m.Workflow == nil || !strings.HasPrefix(ap.Verb, "transition:") {
		return nil
	}
	return m.Workflow.Transition(strings.TrimPrefix(ap.Verb, "transition:"))
}

// transitionMoved reports whether rec has left every state the request's transition runs from.
func transitionMoved(m *meta.Model, ap *store.Approval, rec store.Record) bool {
	t := transitionOf(m, ap)
	return t != nil && !slices.Contains(t.From, str(rec[m.Workflow.Field]))
}

// transitionNarrow is the 1 → 1 write (§3 step 7, §4): the workflow field and the transition's values, computed
// fields that read them, and nothing else. No save rules run, no approvals are voided and no updated event is sent.
func (o *op) transitionNarrow(m *meta.Model, cur, set store.Record) (store.Record, error) {
	rec := cloneRecord(cur)
	changed := map[string]bool{}
	for k, v := range set {
		rec[k] = v
		changed[k] = true
	}
	o.recomputeDependents(m, rec, changed)
	// a computed money or stock field that follows the state or a value may not move on a submitted document (§4)
	if err := o.sensitiveMoved(m, m.WorkflowState(str(cur[m.Workflow.Field])), cur, rec); err != nil {
		return nil, err
	}
	name := str(cur["name"])
	if err := store.Update(o.ctx, o.tx, o.registry(), o.actor.Org, m, name, rec); err != nil {
		return nil, dbIssue(m, err)
	}
	o.version(m, "transitioned", cur, rec)
	delete(o.links, m.Name+"/"+name)
	return rec, nil
}

// sensitiveMoved refuses (409 immutable) a write of a submitted record in state st that changes a money or stock
// field (§4) between cur and rec, rec prepared: a recompute may not move money that the state's editable fields or a
// transition's values do not name. Table fields are left to the editable check (their rows are compared there).
func (o *op) sensitiveMoved(m *meta.Model, st *meta.WorkflowState, cur, rec store.Record) error {
	if st == nil {
		return nil
	}
	sens := meta.WorkflowSensitiveIn(m, o.registry().Model)
	for _, f := range m.Fields { // model order: the first one named is stable
		if sens[f.Name] && f.Type != "table" && !bytes.Equal(encodeValue(f, cur[f.Name]), encodeValue(f, rec[f.Name])) {
			return o.immutableField(m, st, f)
		}
	}
	return nil
}

// takeOverlay applies the transition's overlay for m/name to rec, the record submit or cancel just loaded under
// its lock. orig is the record as stored (nil without an overlay).
func (o *op) takeOverlay(m *meta.Model, name string, rec store.Record) (orig store.Record) {
	ov := o.overlay
	if ov == nil || ov.model != m.Name || ov.name != name {
		return nil
	}
	o.overlay = nil // the verb's own record only: hooks and flows it starts submit other documents as usual
	orig = cloneRecord(rec)
	for k, v := range ov.set {
		rec[k] = v
	}
	return orig
}

// takeTransitionNote is the transition the version of m from before records, if a transition is writing it.
func (o *op) takeTransitionNote(m *meta.Model, before store.Record) *transitionChange {
	tn := o.transitionNote
	if tn == nil || before == nil || tn.model != m.Name || tn.name != str(before["name"]) {
		return nil
	}
	o.transitionNote = nil
	return tn.change
}

// Transitions lists the transitions a may run on model/name now (§6): from the record's state, held by the caller
// (auto ones for a kernel actor) and passing their if. A record a cannot read is 404.
func (e *Engine) Transitions(ctx context.Context, a Actor, model, name string) ([]AvailableTransition, error) {
	out := []AvailableTransition{}
	err := e.run(ctx, a, func(o *op) error {
		out = out[:0]
		m, err := o.model(model)
		if err != nil {
			return err
		}
		cur, err := o.load(m, name)
		if err != nil {
			return err
		}
		bySystem := a.System
		if !bySystem {
			if err := o.transitionReadable(m, cur); err != nil {
				return err
			}
		}
		if m.Workflow == nil {
			return nil
		}
		state := str(cur[m.Workflow.Field])
		hidden := !bySystem && o.stateHidden(m)
		for i := range m.Workflow.Transitions {
			t := &m.Workflow.Transitions[i]
			if !slices.Contains(t.From, state) || o.transitionCaller(t, cur, bySystem) != nil || !o.transitionIf(m, cur, t) {
				continue
			}
			if !bySystem {
				if fromDS, toDS := transitionDocstatus(m, cur, t); o.transitionGrants(m, cur, fromDS, toDS) != nil {
					continue
				}
			}
			to := t.To
			if hidden {
				to = ""
			}
			out = append(out, AvailableTransition{Name: t.Name, Label: transitionLabel(t), To: to,
				Fields: nonNil(t.Fields), Require: nonNil(t.Require), Held: o.transitionWillHold(m, cur, t), Primary: t.Primary})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// transitionWillHold reports whether t's policies (its approve:, the model's on the verb it runs) would hold it on
// rec now (a when that cannot be evaluated holds).
func (o *op) transitionWillHold(m *meta.Model, rec store.Record, t *meta.Transition) bool {
	fromDS, toDS := transitionDocstatus(m, rec, t)
	return len(o.matchingPolicies(m, rec, transitionPolicies(m, t, fromDS, toDS))) > 0
}

// transitionDocstatus is the docstatus t leaves (the record's) and enters (its to state's); 0 and 0 on a model that
// is not submittable.
func transitionDocstatus(m *meta.Model, cur store.Record, t *meta.Transition) (from, to int64) {
	if !m.IsSubmittable {
		return 0, 0
	}
	if st := m.WorkflowState(t.To); st != nil {
		to = int64(st.Docstatus)
	}
	return toInt(cur["docstatus"]), to
}

func transitionLabel(t *meta.Transition) string {
	if t.Label != "" {
		return t.Label
	}
	return t.Name
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}
