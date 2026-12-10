package engine

import (
	"strings"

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

// sentValue is the workflow field as a client input or patch carried it, before read_only and hidden fields are
// dropped: a read_only workflow field still answers 422 instead of being ignored.
type sentValue struct {
	v    any
	sent bool
}

// workflowSent reads the workflow field from input (nothing for a model without a workflow).
func workflowSent(m *meta.Model, input map[string]any) sentValue {
	if m.Workflow == nil {
		return sentValue{}
	}
	v, ok := input[m.Workflow.Field]
	return sentValue{v, ok}
}

// workflowInitial is the initial state of m, "" without a workflow.
func workflowInitial(m *meta.Model) string {
	if m.Workflow == nil {
		return ""
	}
	return m.Workflow.Initial
}

// workflowField is the workflow field of m, "" without a workflow.
func workflowField(m *meta.Model) string {
	if m.Workflow == nil {
		return ""
	}
	return m.Workflow.Field
}

// workflowSentLocked refuses a sent workflow field whose value is not want (or empty, with emptyOK: a create). With hideAware (a client save), a field hidden from the caller is refused whatever it holds, so
// the answer does not tell them whether they guessed the stored state. Callers run it after the grant and the row
// scope checks for the same reason.
func (o *op) workflowSentLocked(m *meta.Model, s sentValue, want string, emptyOK, hideAware bool) error {
	if m.Workflow == nil || !s.sent || o.inTransition {
		return nil
	}
	if hideAware && o.e.FieldHidden(o.actor, m, m.Field(m.Workflow.Field)) {
		return stateFieldLocked(m)
	}
	if v := str(s.v); v == want || emptyOK && v == "" {
		return nil
	}
	return stateFieldLocked(m)
}

// workflowFillInitial gives a new record with an empty workflow field the initial state, before defaults, computes
// and the create grant read it.
func workflowFillInitial(m *meta.Model, rec store.Record) {
	if w := m.Workflow; w != nil && str(rec[w.Field]) == "" {
		rec[w.Field] = w.Initial
	}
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
	if st == nil {
		// a value outside the workflow (a row from before it, or a state removed and not yet migrated): a person may not
		// save it until the load step moves it (fail closed, contract 0107 §8); hooks, flows and the kernel still may
		if o.personSave() {
			return o.strandedLocked(m, str(cur[w.Field]))
		}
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
		return o.stateLocked(m, st, "")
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
				return o.stateLocked(m, st, "")
			}
			return o.stateLocked(m, st, f.Name)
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
			if c := str(rec["created_by"]); c != "" && strings.EqualFold(c, o.actor.ID) {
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

// PersonTransitions are the transitions of m's workflow a may run as a person on some record: a holds one of its
// roles, or its roles name the record's creator (decided per record). Auto-only transitions with no role a holds are
// left out. The OpenAPI document lists them (contract 0133); the run itself still decides on the record.
func PersonTransitions(a Actor, m *meta.Model) []meta.Transition {
	if m == nil || m.Workflow == nil {
		return nil
	}
	var out []meta.Transition
	for _, t := range m.Workflow.Transitions {
		for _, r := range t.Roles {
			if r == workflowCreator || holds(a, r) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// stateHidden reports whether m's workflow field is hidden from the caller (contract 0027): refusals then name no
// state, as stateChanged does.
func (o *op) stateHidden(m *meta.Model) bool {
	return o.e.FieldHidden(o.actor, m, m.Field(m.Workflow.Field))
}

// stateLocked is the 403 of a save the state does not allow; field is "" when the refusal names none. The state is
// left out when the workflow field is hidden from the caller.
func (o *op) stateLocked(m *meta.Model, st *meta.WorkflowState, field string) error {
	d := map[string]any{}
	msg := "Terkunci di tahap ini"
	if !o.stateHidden(m) {
		d["state"] = st.Name
		msg = "Terkunci di tahap " + stateLabel(st)
	}
	if field != "" {
		d["field"] = field
	}
	return &StatusError{Status: 403, Code: "state_locked", Msg: msg, Detail: d}
}

// strandedLocked is the 403 state_locked of a person's save of a record whose workflow value is no current state:
// the fix is the owner's (a migrate mapping), so the message points there. The value is left out when the workflow
// field is hidden from the caller.
func (o *op) strandedLocked(m *meta.Model, value string) error {
	const fix = "; minta pemilik menambah pemetaan migrate"
	if o.stateHidden(m) {
		return &StatusError{Status: 403, Code: "state_locked", Msg: "Terkunci: tahap catatan ini tidak dikenal" + fix, Detail: map[string]any{}}
	}
	msg := "Terkunci: tahap " + value + " tidak dikenal di alur kerja" + fix
	if value == "" {
		msg = "Terkunci: catatan ini belum punya tahap di alur kerja" + fix
	}
	return &StatusError{Status: 403, Code: "state_locked", Msg: msg, Detail: map[string]any{"state": value}}
}

// immutableField is the 409 of a change to a field a submitted state does not leave editable. Neither the field nor
// the state is named when hidden from the caller.
func (o *op) immutableField(m *meta.Model, st *meta.WorkflowState, f *meta.Field) error {
	what := "Kolom ini"
	if !o.e.FieldHidden(o.actor, m, f) {
		what = labelOr(f)
	}
	where := "di tahap ini"
	if st != nil && !o.stateHidden(m) {
		where = "di tahap " + stateLabel(st)
	}
	return conflict("immutable", what+" tidak bisa diubah "+where+"; dokumen sudah diajukan")
}

func stateLabel(st *meta.WorkflowState) string {
	if st.Label != "" {
		return st.Label
	}
	return st.Name
}
