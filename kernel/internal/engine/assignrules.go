package engine

import (
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Assignment rules (contract 0150): a model's assign: rules hand a record to the next member of a role or of a list of
// addresses who may read it, in the transaction of the write that made the record match. The turn of each rule is a row
// locked for update (rk_assign_turns), so concurrent writes pick one after the other. A rule's assignments are ordinary
// 0113 assignments with assigned_by rule:<name> and by_kind rule.

// RuleAssignerPrefix starts the assigned_by of a rule's assignment.
const RuleAssignerPrefix = "rule:"

// ruleEvents are the writes rules run on (§2): every write to a stored record, never a delete.
var ruleEvents = map[string]bool{"created": true, "updated": true, "submitted": true, "cancelled": true, "transitioned": true}

// ruleAssignerName is how an assignment shows the rule that made it: "Aturan <label>" (else its name).
func (o *op) ruleAssignerName(model, by string) string {
	name := strings.TrimPrefix(by, RuleAssignerPrefix)
	if m := o.registry().Model(model); m != nil {
		for _, r := range m.AssignRules() {
			if r.Name == name {
				return "Aturan " + r.Title()
			}
		}
	}
	return "Aturan " + name
}

// ruleHolds evaluates a rule's expression on rec; an error counts as false and is audited once (§2).
func (o *op) ruleHolds(m *meta.Model, rec store.Record, r meta.AssignRule, key, expr string) (bool, error) {
	if expr == "" {
		return true, nil
	}
	v, err := o.scope(m, rec).eval(expr)
	if err != nil {
		o.e.Log("assign rule %s.%s %s: %v", m.Name, r.Name, key, err)
		aerr := store.Audit(o.ctx, o.tx, o.actor.Org, o.actor.ID, "assignment.rule_error", m.Name+"/"+str(rec["name"]), "assignment rule "+r.Name+" "+key+" failed",
			map[string]any{"rule": r.Name, "key": key, "error": NoticePlain(err.Error(), 200)})
		return false, aerr
	}
	return cel.Truthy(v), nil
}

// assignRules runs the model's rules for one write (§2): unassign where unassign_if holds, else assign where if
// started holding and the rule has no open assignment on the record.
func (o *op) assignRules(m *meta.Model, before, rec store.Record, event string) error {
	if !ruleEvents[event] || m == nil || m.IsChild || rec == nil {
		return nil
	}
	rules := m.AssignRules()
	if len(rules) == 0 {
		return nil
	}
	name := str(rec["name"])
	if name == "" {
		return nil
	}
	open, err := store.RecordOpenAssignments(o.ctx, o.tx, o.actor.Org, m.Name, name)
	if err != nil {
		return err
	}
	var members []assignMember
	for _, r := range rules {
		by := RuleAssignerPrefix + r.Name
		var mine []store.Assignment
		for _, a := range open {
			if a.AssignedBy == by && a.State == store.AssignmentOpen {
				mine = append(mine, a)
			}
		}
		if r.UnassignIf != "" {
			off, err := o.ruleHolds(m, rec, r, "unassign_if", r.UnassignIf)
			if err != nil {
				return err
			}
			if off {
				now := o.e.Now().UTC()
				for _, a := range mine {
					if err := store.CloseAssignment(o.ctx, o.tx, o.actor.Org, a.ID, store.AssignmentCancelled, "system", now); err != nil {
						return err
					}
					if err := store.Audit(o.ctx, o.tx, o.actor.Org, o.actor.ID, "assignment.cancelled", m.Name+"/"+name, "assignment.cancelled "+a.ID,
						map[string]any{"id": a.ID, "assignee": a.Assignee, "due_on": a.DueOn, "rule": r.Name}); err != nil {
						return err
					}
				}
				for i := range open {
					if open[i].AssignedBy == by {
						open[i].State = store.AssignmentCancelled
					}
				}
				continue
			}
		}
		if len(mine) > 0 {
			continue
		}
		now, err := o.ruleHolds(m, rec, r, "if", r.If)
		if err != nil || !now {
			if err != nil {
				return err
			}
			continue
		}
		if before != nil && r.If != "" { // edge-triggered: a record that already matched is not assigned again
			was, err := o.ruleHolds(m, before, r, "if", r.If)
			if err != nil {
				return err
			}
			if was {
				continue
			}
		} else if before != nil { // no if: the rule assigns on create only
			continue
		}
		if members == nil {
			if members, err = o.assignMembers(); err != nil {
				return err
			}
		}
		row, err := o.rulePick(m, rec, r, members, open)
		if err != nil {
			return err
		}
		if row != nil {
			open = append(open, *row)
		}
	}
	return nil
}

// ruleCandidates are the rule's people in turn order: a role's members by user id, or the listed addresses that are
// members, in the order listed.
func ruleCandidates(r meta.AssignRule, members []assignMember) []assignMember {
	var out []assignMember
	if r.Role != "" {
		for _, mb := range members {
			if mb.role == r.Role {
				out = append(out, mb)
			}
		}
		return out
	}
	byEmail := map[string]assignMember{}
	for _, mb := range members {
		byEmail[mb.email] = mb
	}
	seen := map[int64]bool{}
	for _, e := range r.Members {
		if mb, ok := byEmail[e]; ok && !seen[mb.user] {
			seen[mb.user] = true
			out = append(out, mb)
		}
	}
	return out
}

// rulePick picks the rule's next candidate under the rule's turn lock (§3) and assigns the record to them; nil when no
// candidate may read the record (audited, the turn does not move).
func (o *op) rulePick(m *meta.Model, rec store.Record, r meta.AssignRule, members []assignMember, open []store.Assignment) (*store.Assignment, error) {
	org, name := o.actor.Org, str(rec["name"])
	cands := ruleCandidates(r, members)
	view := o.e.Output(m, copyRecord(rec))
	has := map[int64]bool{}
	for _, a := range open {
		if a.State == store.AssignmentOpen {
			has[a.Assignee] = true
		}
	}
	eligible := map[int64]bool{}
	ids := []string{}
	for _, mb := range cands {
		if has[mb.user] || !o.memberCanRead(m, view, commentMember{noticeMember: mb.noticeMember}) {
			continue
		}
		eligible[mb.user] = true
		ids = append(ids, strconv.FormatInt(mb.user, 10))
	}
	if len(eligible) == 0 {
		return nil, store.Audit(o.ctx, o.tx, org, o.actor.ID, "assignment.rule_skipped", m.Name+"/"+name, "assignment rule "+r.Name+": nobody may read the record",
			map[string]any{"rule": r.Name})
	}
	last, err := store.LockAssignTurn(o.ctx, o.tx, org, m.Name, r.Name)
	if err != nil {
		return nil, err
	}
	// the turn starts after the one picked last: by place in the list, or for a role (ordered by user id) the first
	// user id after theirs when they are no longer a candidate
	start := 0
	for i, mb := range cands {
		if mb.user == last {
			start = i + 1
			break
		}
		if r.Role != "" && mb.user > last && last != 0 {
			start = i
			break
		}
	}
	order := make([]assignMember, 0, len(cands))
	for i := range cands {
		if mb := cands[(start+i)%len(cands)]; eligible[mb.user] {
			order = append(order, mb)
		}
	}
	pick := order[0]
	if r.Strategy == meta.AssignLeastOpen {
		counts, err := store.OpenAssignmentCounts(o.ctx, o.tx, org, m.Name, ids)
		if err != nil {
			return nil, err
		}
		for _, mb := range order[1:] {
			if counts[mb.user] < counts[pick.user] {
				pick = mb
			}
		}
	}
	now := o.e.Now().UTC()
	if err := store.SetAssignTurn(o.ctx, o.tx, org, m.Name, r.Name, pick.user, now); err != nil {
		return nil, err
	}
	due := ""
	if r.HasDue {
		if t, err := time.Parse("2006-01-02", o.e.Today()); err == nil {
			due = t.AddDate(0, 0, r.DueDays).Format("2006-01-02")
		}
	}
	row := store.Assignment{Org: org, Model: m.Name, Record: name, Assignee: pick.user, AssignedBy: RuleAssignerPrefix + r.Name, ByKind: "rule",
		DueOn: due, Note: NoticePlain(r.Label.Text(), AssignNoteMax), CreatedAt: now}
	created, err := store.InsertAssignment(o.ctx, o.tx, &row)
	if err != nil || !created {
		return &row, err
	}
	if err := store.Audit(o.ctx, o.tx, org, o.actor.ID, "assignment.added", m.Name+"/"+name, "assignment "+row.ID+" added",
		map[string]any{"id": row.ID, "assignee": row.Assignee, "due_on": row.DueOn, "kind": "rule", "rule": r.Name}); err != nil {
		return nil, err
	}
	return &row, o.assignedNotice(m, name, &row, pick)
}
