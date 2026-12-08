package engine

import (
	"context"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// RowScope limits which records a member sees (contract 0010 §5): a record of a model with one of Fields
// is visible when one of them holds a value in Values; a record of a model those fields link to is visible
// when its name is in Values; other models are not limited.
type RowScope struct {
	Fields  []string
	Values  map[string]bool
	targets map[string]bool // models the scope fields link to (outlet)
}

// RowScope returns the actor's row scope, or nil when none of its roles has one. A from expression that
// fails or does not return a list gives an empty scope (fail closed). Several scoped roles add up.
func (e *Engine) RowScope(a Actor) *RowScope {
	return e.rowScopeIn(e.Reg(), a)
}

// rowScopeIn is RowScope against reg (a unit of work's pinned registry).
func (e *Engine) rowScopeIn(reg *meta.Registry, a Actor) *RowScope {
	var s *RowScope
	for _, role := range a.Roles {
		rs := reg.RoleScope(role)
		if rs == nil {
			continue
		}
		if s == nil {
			s = &RowScope{Values: map[string]bool{}}
		}
		for _, f := range rs.Fields {
			if !contains(s.Fields, f) {
				s.Fields = append(s.Fields, f)
			}
		}
		v, err := cel.Eval(rs.From, &cel.Env{
			Vars: func(name string) (any, bool) {
				return GlobalVar(reg, a, name)
			},
			Today: e.Today, Now: e.Now, Apps: reg.IsInstalled,
		})
		if err != nil {
			continue
		}
		list, _ := v.([]any)
		for _, x := range list {
			if n := str(x); n != "" {
				s.Values[n] = true
			}
		}
	}
	if s != nil {
		s.targets = scopeTargets(reg, s)
	}
	return s
}

// OutletScope is the row scope of one outlet (a paired device's, contract 0058 §7): the scope fields of every role
// that has a row scope, plus outlet, holding that outlet. A record of a model with one of those fields is visible
// when one holds the outlet; the outlet model itself shows only that outlet; other models are not limited.
func (e *Engine) OutletScope(outlet string) *RowScope {
	reg := e.Reg()
	s := &RowScope{Fields: []string{"outlet"}, Values: map[string]bool{outlet: true}}
	names := make([]string, 0, len(reg.Roles))
	for r := range reg.Roles {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, r := range names {
		if rs := reg.RoleScope(r); rs != nil {
			for _, f := range rs.Fields {
				if !contains(s.Fields, f) {
					s.Fields = append(s.Fields, f)
				}
			}
		}
	}
	s.targets = scopeTargets(reg, s)
	return s
}

// scopeTargets finds the models the scope fields link to on any installed model (outlet for outlet,
// from_outlet, to_outlet). A scope field that is a link nowhere has no target.
func scopeTargets(reg *meta.Registry, s *RowScope) map[string]bool {
	out := map[string]bool{}
	for _, m := range reg.Models {
		for _, fn := range s.Fields {
			if f := m.Field(fn); f != nil && f.Type == "link" && f.To != "" {
				out[f.To] = true
			}
		}
	}
	return out
}

// Visible reports whether rec of model m is inside the scope. A nil scope sees everything.
func (s *RowScope) Visible(m *meta.Model, rec map[string]any) bool {
	if s == nil || m == nil {
		return true
	}
	has := false
	for _, fn := range s.Fields {
		if m.Field(fn) == nil {
			continue
		}
		has = true
		if v := str(rec[fn]); v != "" && s.Values[v] {
			return true
		}
	}
	if has {
		return false
	}
	if s.targets[m.Name] {
		return s.Values[str(rec["name"])]
	}
	return true
}

// Writable reports whether the actor may write rec of model m (contract 0010 §5): every scope field of m
// that holds a value must hold one from Values, and at least one must hold a value; a record of a scope
// field's target model must be named in Values. Reads use Visible (any field), so a Braga→Dago transfer is
// readable by Dago staff but only head office (or a member scoped to both) may create or change it.
func (s *RowScope) Writable(m *meta.Model, rec map[string]any) bool {
	if s == nil || m == nil {
		return true
	}
	has, filled := false, false
	for _, fn := range s.Fields {
		if m.Field(fn) == nil {
			continue
		}
		has = true
		v := str(rec[fn])
		if v == "" {
			continue
		}
		if !s.Values[v] {
			return false
		}
		filled = true
	}
	if has {
		return filled
	}
	if s.targets[m.Name] {
		return s.Values[str(rec["name"])]
	}
	return true
}

// writeActions are the guard actions that change a record; they need Writable, the rest Visible.
var writeActions = map[string]bool{"create": true, "update": true, "write": true, "delete": true, "submit": true,
	"cancel": true, "amend": true}

func isWrite(action string) bool { return writeActions[action] || strings.HasPrefix(action, "action:") }

// Limits reports whether the scope narrows model m (it has a scope field or is a scope field's target).
func (s *RowScope) Limits(m *meta.Model) bool {
	if s == nil || m == nil {
		return false
	}
	for _, fn := range s.Fields {
		if m.Field(fn) != nil {
			return true
		}
	}
	return s.targets[m.Name]
}

// ScopedModels lists the installed models the actor's row scope narrows; nil when the actor has no scope.
func (e *Engine) ScopedModels(a Actor) []string {
	s := e.RowScope(a)
	if s == nil {
		return nil
	}
	out := []string{}
	for _, m := range e.Reg().Models {
		if s.Limits(m) {
			out = append(out, m.Name)
		}
	}
	sort.Strings(out)
	return out
}

// Guard returns Denied(model, action) when rec is outside the actor's row scope. Public entry points call
// it on the record they act on; print, import and attachment endpoints call it before acting. Writes
// (create, update, write, delete, submit, cancel, amend, action:<name>) need every filled scope field in
// scope; reads need any.
func (e *Engine) Guard(ctx context.Context, a Actor, model string, rec store.Record, action string) error {
	return e.guardIn(e.Reg(), ctx, a, model, rec, action)
}

// guardIn is Guard against reg (a unit of work's pinned registry).
func (e *Engine) guardIn(reg *meta.Registry, ctx context.Context, a Actor, model string, rec store.Record, action string) error {
	s := e.rowScopeIn(reg, a)
	if s == nil {
		return nil
	}
	m := reg.Model(model)
	ok := s.Visible(m, rec)
	if isWrite(action) {
		ok = s.Writable(m, rec)
	}
	if !ok {
		return e.denyIn(reg, model, action)
	}
	return nil
}

// scopeKey identifies a scope in cache keys: "" when unscoped, else the sorted fields and values
// ("outlet=OUT-01,OUT-02"), so an empty scope does not share the unscoped entry.
func scopeKey(s *RowScope) string {
	if s == nil {
		return ""
	}
	fields := append([]string{}, s.Fields...)
	sort.Strings(fields)
	vals := make([]string, 0, len(s.Values))
	for v := range s.Values {
		vals = append(vals, v)
	}
	sort.Strings(vals)
	return strings.Join(fields, "+") + "=" + strings.Join(vals, ",")
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// eventFields returns the values of every row-scope field (of any role) that exists on m, for the record's
// event. nil when no role has a scope or none of its fields is on the model.
func (e *Engine) eventFields(m *meta.Model, rec store.Record) map[string]string {
	return e.eventFieldsIn(e.Reg(), m, rec)
}

// eventFieldsIn is eventFields against reg (a unit of work's pinned registry).
func (e *Engine) eventFieldsIn(reg *meta.Registry, m *meta.Model, rec store.Record) map[string]string {
	var out map[string]string
	for role := range reg.Roles {
		rs := reg.RoleScope(role)
		if rs == nil {
			continue
		}
		for _, fn := range rs.Fields {
			if m.Field(fn) == nil {
				continue
			}
			if out == nil {
				out = map[string]string{}
			}
			out[fn] = str(rec[fn])
		}
	}
	return out
}

// EventVisible returns the filter for the actor's SSE stream: nil when the actor is unscoped (all events),
// else a func that keeps record events inside the row scope. Other event types pass.
func (e *Engine) EventVisible(a Actor) func(store.Event) bool {
	s := e.RowScope(a)
	if s == nil {
		return nil
	}
	return func(ev store.Event) bool {
		if ev.Type != "record" && ev.Type != "timeline" {
			return true
		}
		m := e.Reg().Model(ev.Model)
		if m == nil {
			return false
		}
		rec := map[string]any{"name": ev.Name}
		for k, v := range ev.Fields {
			rec[k] = v
		}
		return s.Visible(m, rec)
	}
}

// guard is Guard for a verb run inside an op. An approved verb (Approve running it as the requester) is not
// guarded again: the requester was guarded when the verb was held, the approver when deciding, and the
// requester rebuilt from the request carries no outlets.
func (o *op) guard(m *meta.Model, rec store.Record, action string) error {
	if o.approving {
		return nil
	}
	return o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, action)
}
