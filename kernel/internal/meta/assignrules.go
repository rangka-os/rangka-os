package meta

import (
	"fmt"
	"strings"
)

// AssignRule is one rule of a model's assign: (contract 0150 §1): who gets a record when If starts holding.
type AssignRule struct {
	Name, Role, Strategy string
	Label                Label
	If, UnassignIf       string
	Members              []string // lower-cased addresses in turn order; nil with Role
	DueDays              int
	HasDue               bool
}

// Assign rule strategies (contract 0150 §1).
const (
	AssignRoundRobin = "round_robin"
	AssignLeastOpen  = "least_open"
)

// AssignRules are the model's rules (the app's, then its company overlay's), in declared order. A child model has none.
func (m *Model) AssignRules() []AssignRule {
	if m == nil || m.IsChild {
		return nil
	}
	var out []AssignRule
	for _, v := range asList(m.Raw["assign"]) {
		am := asMap(v)
		if am == nil || str(am, "name") == "" {
			continue
		}
		r := AssignRule{Name: str(am, "name"), Role: str(am, "role"), Strategy: str(am, "strategy"), Label: label(am["label"]),
			If: celText(am["if"]), UnassignIf: celText(am["unassign_if"])}
		for _, x := range strList(am["members"]) {
			r.Members = append(r.Members, strings.ToLower(strings.TrimSpace(x)))
		}
		if r.Strategy == "" {
			r.Strategy = AssignRoundRobin
		}
		if _, ok := am["due_days"]; ok {
			r.DueDays, r.HasDue = integer(am, "due_days"), true
		}
		out = append(out, r)
	}
	return out
}

// Title is how an assignment shows the rule as its assigner: the label's text, else the name.
func (r AssignRule) Title() string {
	if t := r.Label.Text(); t != "" {
		return t
	}
	return r.Name
}

// validateAssignRules checks a model's or an overlay's assign: (contract 0150 §5; rangka_validate.py
// check_assign_rules). names holds the rule names already declared (the app's, for an overlay) and is filled; expr
// checks a CEL expression at a path; roles are the roles that exist.
func validateAssignRules(add func(level, path, where, code, msg string), p string, rules []any, child bool, names map[string]bool,
	expr func(where string, e any), roles map[string]bool) {
	for i, rv := range rules {
		rm := asMap(rv)
		if rm == nil {
			continue
		}
		at := fmt.Sprintf("assign/%d", i)
		if child {
			add("error", p, at, "assign_child", "a child model's rows are assigned with their document: put assign: on the document model (contract 0150)")
		}
		n := pyStr(rm["name"])
		if names[n] {
			add("error", p, at+"/name", "duplicate_assign_rule", fmt.Sprintf(`"%s" is declared twice`, n))
		} else {
			names[n] = true
		}
		_, hasRole := rm["role"]
		_, hasMembers := rm["members"]
		if hasRole == hasMembers {
			add("error", p, at, "assign_target", "an assignment rule names exactly one of role or members (contract 0150)")
		}
		if hasRole && !roles[pyStr(rm["role"])] {
			add("warn", p, at+"/role", "unknown_role", fmt.Sprintf(`role "%s" has no file in roles/ (it must exist at install)`, pyStr(rm["role"])))
		}
		for _, k := range []string{"if", "unassign_if"} {
			if x, ok := rm[k]; ok {
				expr(at+"/"+k, x)
			}
		}
	}
}
