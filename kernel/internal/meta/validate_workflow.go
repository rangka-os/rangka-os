package meta

import (
	"fmt"
	"sort"
	"strings"
)

// validateWorkflow checks a model's workflow: key (contract 0107 §1; rangka_validate.py check_workflow). fields is the
// model's fields by name and visible the models it can see (a table's row model for the money and stock set, §4). It reads the raw document, as the other model checks do, so a path index always names the
// entry the author wrote.
func validateWorkflow(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any, visible map[string]vis) {
	wf := asMap(m.Raw["workflow"])
	if wf == nil {
		return
	}
	if boolean(m.Raw, "is_child") {
		add("error", p, "workflow", "workflow_child", "a child model has no workflow: its rows are saved with their document; declare the workflow on the document model")
		return
	}
	submittable := boolean(m.Raw, "is_submittable")
	sens := WorkflowSensitiveIn(m, func(n string) *Model {
		if x, ok := visible[n]; ok {
			return x.m
		}
		return nil
	})

	byName := map[string]int{} // state name → docstatus (the first state of that name)
	for i, sv := range asList(wf["states"]) {
		sm := asMap(sv)
		if sm == nil {
			continue
		}
		n, ds := pyStr(sm["name"]), integer(sm, "docstatus")
		if _, dup := byName[n]; dup {
			add("error", p, fmt.Sprintf("workflow/states/%d/name", i), "workflow_duplicate", fmt.Sprintf(`state "%s" is declared twice`, n))
		} else {
			byName[n] = ds
		}
		if ds > 0 && !submittable {
			add("error", p, fmt.Sprintf("workflow/states/%d/docstatus", i), "workflow_not_submittable", fmt.Sprintf(`state "%s" has docstatus %d, which needs is_submittable: true on the model`, n, ds))
		}
		for j, e := range asList(sm["editable"]) {
			if _, ok := fields[pyStr(e)]; !ok {
				add("error", p, fmt.Sprintf("workflow/states/%d/editable/%d", i, j), "workflow_unknown_field", fmt.Sprintf(`"%s" is not a field of this model`, pyStr(e)))
			} else if ds == 1 && sens[pyStr(e)] {
				add("error", p, fmt.Sprintf("workflow/states/%d/editable/%d", i, j), "workflow_sensitive", fmt.Sprintf(`"%s" is a money or stock field; submitted state "%s" may not leave it editable (contract 0107 §4)`, pyStr(e), n))
			}
		}
	}

	fn := pyStr(wf["field"])
	if f, ok := fields[fn]; !ok {
		add("error", p, "workflow/field", "workflow_field_not_select", fmt.Sprintf(`"%s" is not a field of this model; the workflow field must be a select`, fn))
	} else if t := pyStr(f["type"]); t != "select" {
		add("error", p, "workflow/field", "workflow_field_not_select", fmt.Sprintf(`"%s" is a %s field; the workflow field must be a select`, fn, t))
	} else {
		opts := map[string]bool{}
		for _, ov := range asList(f["options"]) {
			opts[pyStr(asMap(ov)["value"])] = true
		}
		var missing, extra []string
		for n := range byName {
			if !opts[n] {
				missing = append(missing, n)
			}
		}
		for o := range opts {
			if _, ok := byName[o]; !ok {
				extra = append(extra, o)
			}
		}
		if len(missing) > 0 || len(extra) > 0 {
			sort.Strings(missing)
			sort.Strings(extra)
			msg := fmt.Sprintf(`the options of "%s" must be exactly the state names`, fn)
			if len(missing) > 0 {
				msg += "; missing from the options: " + strings.Join(missing, ", ")
			}
			if len(extra) > 0 {
				msg += "; not a state: " + strings.Join(extra, ", ")
			}
			add("error", p, "workflow/field", "workflow_options_mismatch", msg)
		}
	}

	if f, ok := fields[fn]; ok && f["compute"] != nil {
		add("error", p, "workflow/field", "workflow_field_compute", fmt.Sprintf(`"%s" has a compute; the workflow field changes only through a transition`, fn))
	}

	initial := pyStr(wf["initial"])
	if ds, ok := byName[initial]; !ok {
		add("error", p, "workflow/initial", "workflow_initial", fmt.Sprintf(`initial "%s" is not a state`, initial))
	} else if ds != 0 {
		add("error", p, "workflow/initial", "workflow_initial", fmt.Sprintf(`initial "%s" has docstatus %d; a new record starts as a draft (docstatus 0)`, initial, ds))
	}
	// a new record starts in initial whatever a default says (the engine fills initial first): a default that names
	// another state would only mislead
	if f, ok := fields[fn]; ok && pyStr(f["type"]) == "select" && f["default"] != nil {
		if d := pyStr(f["default"]); strings.Trim(d, `'"`) != initial {
			add("error", p, "workflow/field", "workflow_field_default", fmt.Sprintf(`"%s" has default %s; a new record starts in initial "%s", so drop the default or make it '%s'`, fn, d, initial, initial))
		}
	}

	// the transitioned event puts from, to and transition on top of the record's fields (contract 0107 §5)
	for i, fv := range asList(m.Raw["fields"]) {
		if n := pyStr(asMap(fv)["name"]); n == "from" || n == "to" || n == "transition" {
			add("warn", p, fmt.Sprintf("fields/%d/name", i), "workflow_event_shadow", fmt.Sprintf(`field "%s" is hidden in the transitioned event by event.%s (the transition's); flows read the field as event.record.%s (contract 0107 §5)`, n, n, n))
		}
	}

	hasSubmitApproval, hasCancelApproval := false, false
	for _, av := range asList(m.Raw["approvals"]) {
		switch pyStr(asMap(av)["on"]) {
		case "submit":
			hasSubmitApproval = true
		case "cancel":
			hasCancelApproval = true
		}
	}
	seen := map[string]bool{}
	next := map[string][]string{}
	for i, tv := range asList(wf["transitions"]) {
		tm := asMap(tv)
		if tm == nil {
			continue
		}
		tp := fmt.Sprintf("workflow/transitions/%d", i)
		tn := pyStr(tm["name"])
		if seen[tn] {
			add("error", p, tp+"/name", "workflow_duplicate", fmt.Sprintf(`transition "%s" is declared twice`, tn))
		}
		seen[tn] = true
		to := pyStr(tm["to"])
		toDS, toOK := byName[to]
		if !toOK {
			add("error", p, tp+"/to", "workflow_unknown_state", fmt.Sprintf(`"%s" is not a state of this workflow`, to))
		}
		fromDraft := false
		for j, fv := range asList(tm["from"]) {
			from := pyStr(fv)
			fromDS, fromOK := byName[from]
			if !fromOK {
				add("error", p, fmt.Sprintf("%s/from/%d", tp, j), "workflow_unknown_state", fmt.Sprintf(`"%s" is not a state of this workflow`, from))
				continue
			}
			fromDraft = fromDraft || fromDS == 0
			if toOK {
				next[from] = append(next[from], to)
				switch {
				case fromDS > 0 && toDS == 0, fromDS == 2 && toDS == 1:
					add("error", p, fmt.Sprintf("%s/from/%d", tp, j), "workflow_backward", fmt.Sprintf(`"%s" goes from %s (docstatus %d) back to %s (docstatus %d); a submitted or cancelled document never goes back`, tn, from, fromDS, to, toDS))
				case fromDS == 0 && toDS == 2:
					add("error", p, fmt.Sprintf("%s/from/%d", tp, j), "workflow_draft_cancel", fmt.Sprintf(`"%s" cancels the draft %s; a draft is deleted, not cancelled`, tn, from))
				}
			}
		}
		submittedFrom := "" // the first from state with docstatus 1
		for _, fv := range asList(tm["from"]) {
			if ds, ok := byName[pyStr(fv)]; ok && ds == 1 && submittedFrom == "" {
				submittedFrom = pyStr(fv)
			}
		}
		fieldsList := map[string]bool{}
		for j, e := range asList(tm["fields"]) {
			fieldsList[pyStr(e)] = true
			if _, ok := fields[pyStr(e)]; !ok {
				add("error", p, fmt.Sprintf("%s/fields/%d", tp, j), "workflow_unknown_field", fmt.Sprintf(`"%s" is not a field of this model`, pyStr(e)))
			} else if sens[pyStr(e)] && submittedFrom != "" {
				add("error", p, fmt.Sprintf("%s/fields/%d", tp, j), "workflow_sensitive", fmt.Sprintf(`"%s" is a money or stock field; "%s" starts from submitted state "%s" and may not set it (contract 0107 §4)`, pyStr(e), tn, submittedFrom))
			}
		}
		for j, e := range asList(tm["require"]) {
			if _, ok := fields[pyStr(e)]; !ok {
				add("error", p, fmt.Sprintf("%s/require/%d", tp, j), "workflow_unknown_field", fmt.Sprintf(`"%s" is not a field of this model`, pyStr(e)))
			}
			if !fieldsList[pyStr(e)] {
				add("error", p, fmt.Sprintf("%s/require/%d", tp, j), "workflow_require_not_in_fields", fmt.Sprintf(`"%s" must also be in the fields of "%s": a transition can only require what it may set`, pyStr(e), tn))
			}
		}
		if len(asList(tm["roles"])) == 0 && tm["auto"] != true {
			add("error", p, tp, "workflow_no_actor", fmt.Sprintf(`"%s" has neither roles nor auto: true, so nobody could run it`, tn))
		}
		if hasSubmitApproval && toOK && toDS == 1 && fromDraft {
			add("warn", p, tp, "workflow_approval_overlap", fmt.Sprintf(`"%s" submits the document and the model has an approval on submit: both would hold it; use one or the other (contract 0107 §3)`, tn))
		}
		if hasCancelApproval && toOK && toDS == 2 && submittedFrom != "" {
			add("warn", p, tp, "workflow_approval_overlap", fmt.Sprintf(`"%s" cancels the document and the model has an approval on cancel: both would hold it; use one or the other (contract 0107 §3)`, tn))
		}
	}

	// every state is reachable from initial: a breadth-first search over the transitions
	if _, ok := byName[initial]; ok {
		reached := map[string]bool{initial: true}
		queue := []string{initial}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, to := range next[cur] {
				if !reached[to] {
					reached[to] = true
					queue = append(queue, to)
				}
			}
		}
		for i, sv := range asList(wf["states"]) {
			if n := pyStr(asMap(sv)["name"]); !reached[n] && asMap(sv) != nil {
				add("error", p, fmt.Sprintf("workflow/states/%d/name", i), "workflow_unreachable", fmt.Sprintf(`state "%s" cannot be reached from "%s"`, n, initial))
			}
		}
	}

	// migrate (contract 0107 §8): no key is a current state, every value is
	if mm := asMap(wf["migrate"]); mm != nil {
		for _, k := range sortedKeysM(mm) {
			if k == "docstatus" {
				continue
			}
			if _, cur := byName[k]; cur {
				add("error", p, "workflow/migrate/"+k, "workflow_migrate", fmt.Sprintf(`"%s" is a current state; migrate maps only values the workflow no longer has`, k))
			}
			if _, ok := byName[pyStr(mm[k])]; !ok {
				add("error", p, "workflow/migrate/"+k, "workflow_migrate", fmt.Sprintf(`"%s" is not a state of this workflow`, pyStr(mm[k])))
			}
		}
		if dm := asMap(mm["docstatus"]); dm != nil {
			for _, k := range sortedKeysM(dm) {
				if _, ok := byName[pyStr(dm[k])]; !ok {
					add("error", p, "workflow/migrate/docstatus/"+k, "workflow_migrate", fmt.Sprintf(`"%s" is not a state of this workflow`, pyStr(dm[k])))
				}
			}
		}
	}
}
