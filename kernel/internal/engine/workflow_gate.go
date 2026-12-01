package engine

import (
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The save gates of a model with a workflow (contract 0107 §2, §4): the workflow field changes only through a
// transition, and the record's current state narrows who may save it and which fields a save may change.

// workflowCreator is the editable_by and roles entry that means the record's creator (created_by). Every other
// entry is a member role, owner included: a workflow narrows the organisation's owner like anyone it names.
const workflowCreator = "creator"

// stateFieldLocked is the 422 for a write of the workflow field outside a transition.
func stateFieldLocked(m *meta.Model) error {
	label := m.Workflow.Field
	if f := m.Field(label); f != nil {
		label = labelOr(f)
	}
	return &StatusError{Status: 422, Code: "state_field_locked", Msg: label + " hanya berubah lewat tombol tahap",
		Detail: map[string]any{"field": m.Workflow.Field}}
}

// workflowInputLocked refuses a client input or patch that sets the workflow field to anything but want ("" when
// an empty value is fine too). It runs on the raw input, before read_only and hidden fields are dropped, so a
// read_only workflow field still answers 422 instead of being ignored.
func (o *op) workflowInputLocked(m *meta.Model, input map[string]any, want string, emptyOK bool) error {
	if m.Workflow == nil || o.inTransition {
		return nil
	}
	v, sent := input[m.Workflow.Field]
	if !sent || str(v) == want || emptyOK && str(v) == "" {
		return nil
	}
	return stateFieldLocked(m)
}

// workflowCreateGate gives a new record the workflow's initial state when its field is empty; any other value is
// 422 state_field_locked (a transition's own write excepted).
func (o *op) workflowCreateGate(m *meta.Model, rec store.Record) error {
	w := m.Workflow
	if w == nil {
		return nil
	}
	switch str(rec[w.Field]) {
	case "":
		rec[w.Field] = w.Initial
	case w.Initial:
	default:
		if !o.inTransition {
			return stateFieldLocked(m)
		}
	}
	return nil
}

// workflowSaveGate checks a save of cur into next on a model with a workflow:
//   - the workflow field may not change (422 state_field_locked);
//   - on a docstatus 1 state only the state's editable fields that are not money or stock fields may change (409
//     immutable); the money and stock set is computed now, so a field made sensitive after validation is refused;
//   - for a person's save (not a hook, a flow or a kernel actor), the state's editable_by must hold the caller
//     (403 state_locked {state}) and only its editable fields may change (403 state_locked {state, field}, the field
//     left out when it is hidden from the caller).
//
// A transition's own write (o.inTransition) passes.
func (o *op) workflowSaveGate(m *meta.Model, cur, next store.Record) error {
	w := m.Workflow
	if w == nil || o.inTransition {
		return nil
	}
	if str(cur[w.Field]) != str(next[w.Field]) {
		return stateFieldLocked(m)
	}
	st := m.WorkflowState(str(cur[w.Field]))
	if st == nil { // a value outside the workflow (a row from before it, not yet migrated): nothing to narrow by
		return nil
	}
	changed := o.changedFields(m, cur, next)
	if m.IsSubmittable && toInt(cur["docstatus"]) == 1 {
		allowed := o.submittedEditable(m, st)
		for _, f := range changed {
			if !allowed[f.Name] {
				return o.immutableField(m, st, f)
			}
		}
	}
	if !o.personSave() {
		return nil
	}
	if st.EditableBy != nil && !o.holdsStateRole(st.EditableBy, cur) {
		return stateLocked(st, "")
	}
	if st.Editable != nil {
		editable := map[string]bool{}
		for _, n := range st.Editable {
			editable[n] = true
		}
		for _, f := range changed {
			if editable[f.Name] {
				continue
			}
			if o.e.FieldHidden(o.actor, m, f) {
				return stateLocked(st, "")
			}
			return stateLocked(st, f.Name)
		}
	}
	return nil
}

// workflowSubmittedSave reports whether an update of a submitted record may go on to workflowSaveGate: the record
// is in a docstatus 1 state that leaves at least one field editable, or a transition writes it.
func (o *op) workflowSubmittedSave(m *meta.Model, cur store.Record) bool {
	if m.Workflow == nil || toInt(cur["docstatus"]) != 1 {
		return false
	}
	if o.inTransition {
		return true
	}
	st := m.WorkflowState(str(cur[m.Workflow.Field]))
	return st != nil && len(o.submittedEditable(m, st)) > 0
}

// submittedEditable is a docstatus 1 state's editable fields less the model's money and stock fields (§4).
func (o *op) submittedEditable(m *meta.Model, st *meta.WorkflowState) map[string]bool {
	sensitive := meta.WorkflowSensitiveIn(m, o.registry().Model)
	out := map[string]bool{}
	for _, n := range st.Editable {
		if !sensitive[n] && m.Field(n) != nil {
			out[n] = true
		}
	}
	return out
}

// changedFields are the fields of m a save from cur to next changes, in model order: stored fields and table
// fields (any added, removed or changed row), as the record history sees them; computed fields follow what they
// read and are not counted.
func (o *op) changedFields(m *meta.Model, cur, next store.Record) []*meta.Field {
	cs := diffRecord(o.registry(), m, "", cur, next)
	var out []*meta.Field
	for _, f := range m.Fields {
		if f.Name == m.Workflow.Field {
			continue
		}
		if _, ok := cs.Fields[f.Name]; ok {
			out = append(out, f)
		} else if _, ok := cs.Tables[f.Name]; ok {
			out = append(out, f)
		}
	}
	return out
}

// personSave reports whether the save is a person's (REST, form, import, MCP, edge sync): per-state edit rights
// narrow the grants, and like the grants they do not bind kernel actors, hooks or flows.
func (o *op) personSave() bool {
	return !o.actor.System && o.hook == "" && !o.inFlow
}

// holdsStateRole reports whether the caller holds one of roles; creator means the record's creator.
func (o *op) holdsStateRole(roles []string, rec store.Record) bool {
	for _, r := range roles {
		if r == workflowCreator {
			if c := str(rec["created_by"]); c != "" && c == o.actor.ID {
				return true
			}
			continue
		}
		if holds(o.actor, r) {
			return true
		}
	}
	return false
}

// stateLocked is the 403 of a save the state does not allow; field is "" when the refusal names none.
func stateLocked(st *meta.WorkflowState, field string) error {
	d := map[string]any{"state": st.Name}
	if field != "" {
		d["field"] = field
	}
	return &StatusError{Status: 403, Code: "state_locked", Msg: "Terkunci di tahap " + stateLabel(st), Detail: d}
}

// immutableField is the 409 of a change to a field a submitted state does not leave editable.
func (o *op) immutableField(m *meta.Model, st *meta.WorkflowState, f *meta.Field) error {
	what := "Kolom ini"
	if !o.e.FieldHidden(o.actor, m, f) {
		what = labelOr(f)
	}
	return conflict("immutable", what+" tidak bisa diubah di tahap "+stateLabel(st)+"; dokumen sudah diajukan")
}

func stateLabel(st *meta.WorkflowState) string {
	if st.Label != "" {
		return st.Label
	}
	return st.Name
}
