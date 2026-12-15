package engine

import (
	"context"
	"errors"
	"math/big"
	"sort"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// scope evaluates expressions against one record: fields by name, links load their record on member
// access, table fields are lists of rows, plus user and any extra variables (event, flow variables).
type scope struct {
	ctx    context.Context
	q      pg.Querier
	e      *Engine
	org    string
	m      *meta.Model
	rec    store.Record
	actor  Actor
	extra  map[string]any
	links  map[string]map[string]any // shared cache of loaded link records (model/name → scope map)
	parent *scope                    // the document of a child row (nil for a document)
	// client marks an expression the caller wrote (a list ?filter=): a link it walks loads only a record the
	// actor could read with GET /r/{model}/{name} (readableLink, row scope rs); any other record reads as a
	// missing one. Metadata expressions (permissions, compute, hooks, flows) keep client false and see every
	// record. Client loads are cached under their own keys so the two never share an entry.
	client bool
	rs     *RowScope
	// pins are the device's values of computed currency fields of a device write's own document (contract 0058 §10):
	// compute stores them instead of evaluating; a table field holds one map per row
	pins map[string]any
	// maxSteps, when above 0, budgets each evaluation in this scope (cel.Env.MaxSteps, Ctx: the scope's context);
	// steps is the counter, shared by the scopes of one request (a client filter over every row, contract 0088)
	maxSteps int64
	steps    *int64
}

func (e *Engine) newScope(ctx context.Context, q pg.Querier, a Actor, m *meta.Model, rec store.Record, links map[string]map[string]any) *scope {
	if links == nil {
		links = map[string]map[string]any{}
	}
	return &scope{ctx: ctx, q: q, e: e, org: a.Org, m: m, rec: rec, actor: a, links: links}
}

func (o *op) scope(m *meta.Model, rec store.Record) *scope {
	return o.e.newScope(o.ctx, o.tx, o.actor, m, rec, o.links)
}

// newClientScope is newScope for an expression the caller supplied (see scope.client); rs is the actor's row scope.
func (e *Engine) newClientScope(ctx context.Context, a Actor, m *meta.Model, rec store.Record, rs *RowScope, links map[string]map[string]any) *scope {
	s := e.newScope(ctx, e.DB, a, m, rec, links)
	s.client, s.rs = true, rs
	return s
}

// UserVar is the CEL user global.
func UserVar(a Actor) map[string]any {
	roles := make([]any, len(a.Roles))
	for i, r := range a.Roles {
		roles[i] = r
	}
	name := a.UserName
	if name == "" {
		name = a.ID
	}
	outlets := make([]any, len(a.Outlets))
	for i, o := range a.Outlets {
		outlets[i] = o
	}
	return map[string]any{"name": name, "email": a.ID, "roles": roles, "outlets": outlets}
}

// DeviceVar is the CEL device global (contract 0030 §4, 0058 §2): {id, code, outlet} of the paired device, all empty
// when the request did not come from one, and event: false (deviceVarIn sets it).
func DeviceVar(a Actor) map[string]any {
	d := a.Device
	if d == nil {
		d = &DeviceRef{}
	}
	return map[string]any{"id": d.ID, "code": d.Code, "outlet": d.Outlet, "event": false}
}

// deviceVarIn is the device global inside a unit of work: event is true while the unit is a paired device's event
// write (a screen.write replayed from POST /edge/events, contract 0058 §4), which already happened at the outlet. A
// browser request from a paired device (a PIN session, the rk_device cookie) carries the device too, but is live:
// its event is false, so a module tells "paid at the outlet already" (device.event) from "on a device" (device.id).
func deviceVarIn(ctx context.Context, a Actor) map[string]any {
	v := DeviceVar(a)
	v["event"] = a.Device != nil && deviceWriteOf(ctx) != nil
	return v
}

// GlobalVar resolves the read-only globals user, device, org and tax for a (contract 0010 §8): org and tax come
// from the actor's org settings. ok is false for any other name.
func GlobalVar(reg *meta.Registry, a Actor, name string) (any, bool) {
	switch name {
	case "user":
		return UserVar(a), true
	case "device":
		return DeviceVar(a), true
	case "org":
		return reg.OrgVar(a.Org), true
	case "tax":
		return reg.TaxVar(a.Org), true
	}
	return nil, false
}

func (s *scope) env() *cel.Env {
	today, now := s.e.Today, s.e.Now
	if deviceWriteOf(s.ctx) != nil { // a device write evaluates at its occurred_at (contract 0058 §10)
		today, now = func() string { return s.e.todayIn(s.ctx) }, func() time.Time { return s.e.nowIn(s.ctx) }
	}
	return &cel.Env{
		Vars:  s.lookup,
		Today: today,
		Now:   now,
		Loc:   s.e.Location(),
		Option: func(field, attr string) (any, error) {
			f := s.m.Field(field)
			if f == nil || s.client && s.e.FieldConcealed(s.actor, s.m, f) {
				return nil, nil
			}
			o := f.Option(str(s.rec[field]))
			if o == nil {
				return nil, nil
			}
			return o.Attrs[attr], nil
		},
		Apps: s.e.Reg().IsInstalled,
		Tree: s.tree,
		ListTarget: func(field string) string { // descendant_of(tags, root) on a multilink (contracts 0112, 0115)
			if f := s.m.Field(field); f != nil && f.Type == "multilink" {
				return f.To
			}
			return ""
		},
		MaxSteps: s.maxSteps,
		Steps:    s.steps,
		Ctx:      s.budgetCtx(),
	}
}

// budgetCtx is the scope's context for a budgeted evaluation, else nil (an unbudgeted one never checks it).
func (s *scope) budgetCtx() context.Context {
	if s.maxSteps > 0 {
		return s.ctx
	}
	return nil
}

func (s *scope) lookup(name string) (any, bool) {
	if f := s.m.Field(name); f != nil {
		if s.client && f.Type != "table" && (f.IsPassword() || s.e.FieldConcealed(s.actor, s.m, f)) {
			return store.Zero(f), true // contract 0027: a filter cannot test a field hidden from its caller (nor a password, 0111 §2, nor a masked field, 0143)
		}
		v := s.rec[name]
		switch f.Type {
		case "link":
			n := str(v)
			if n == "" {
				return "", true
			}
			return s.link(f.To, n), true
		case "table":
			if l, ok := v.([]any); ok {
				if s.client { // contract 0027: rows a filter walks read hidden child fields as zero
					return s.clientRows(f, l), true
				}
				return l, true
			}
			return []any{}, true
		}
		if v == nil {
			return store.Zero(f), true
		}
		return v, true
	}
	if v, ok := s.extra[name]; ok {
		return v, true
	}
	switch name {
	case "user":
		return UserVar(s.actor), true
	case "device":
		return deviceVarIn(s.ctx, s.actor), true
	case "org", "tax":
		return GlobalVar(s.e.Reg(), s.actor, name)
	case "settings": // contract 0112 §6: settings.<model>.<field> reads the organisation's single records
		return s.settingsVar(), true
	case "parent":
		// a child row's document (contract 0069 §2): parent.<field> reads the document's value as the document's own
		// expressions would (a link is a link, so parent.outlet.code works). A table reads as its rows; a table declared
		// before the row's own table is computed already (scope.compute walks tables in field order), so a line can
		// sum the rows of an earlier table that name it (options by line key, contract 0048 §1). Only a row computed
		// through its document has one; elsewhere parent is not a name.
		if s.parent == nil {
			return nil, false
		}
		return s.parent.docVars(), true
	case "name", "created_by", "created_at", "modified_at", "amended_from":
		return str(s.rec[name]), true
	case "docstatus":
		return toInt(s.rec["docstatus"]), true
	case "status":
		if st := Status(s.m, s.rec, s.e.todayIn(s.ctx)); st != "" {
			return st, true
		}
		return "", true
	}
	return nil, false
}

// docVars is the document's fields (tables as their rows) and system names as one map, for a child row's parent.
func (s *scope) docVars() map[string]any {
	out := map[string]any{}
	for _, f := range s.m.Fields {
		if v, ok := s.lookup(f.Name); ok {
			out[f.Name] = v
		}
	}
	for _, n := range []string{"name", "docstatus"} {
		if v, ok := s.lookup(n); ok {
			out[n] = v
		}
	}
	return out
}

func (s *scope) link(model, name string) *cel.Link {
	return &cel.Link{Model: model, Name: name, Load: func() (map[string]any, error) {
		key := model + "/" + name
		if s.client {
			key = "client:" + key
		}
		if r, ok := s.links[key]; ok {
			return r, nil
		}
		tm := s.e.Reg().Models[model]
		out := map[string]any{"name": name}
		if tm == nil {
			return out, nil
		}
		var rec store.Record
		if s.client {
			// nil when missing or not readable: both read as a missing record, so a filter cannot tell them apart; a
			// database error fails the expression (the row is left out), as for a metadata expression
			var err error
			rec, _, err = s.e.readableLinkErr(s.ctx, s.actor, s.rs, model, name, s.links)
			if err != nil {
				return nil, &loadError{err}
			}
		} else {
			var err error
			rec, err = store.Get(s.ctx, s.q, s.e.Reg(), s.org, tm, name)
			if err != nil && err != store.ErrNotFound {
				return nil, &loadError{err}
			}
		}
		defaults := false
		if rec == nil {
			rec = store.Record{"name": name}
			// a single model's record not saved yet reads as its defaults (contract 0112 §6); one that is saved but
			// hidden from a client filter reads as a missing record, as any other link
			if tm.Single && name == tm.Name {
				defaults = true
				if s.client {
					saved, err := store.Exists(s.ctx, s.q, s.org, tm.Name, name)
					if err != nil {
						return nil, &loadError{err}
					}
					defaults = !saved
				}
			}
		}
		inner := s.e.newScope(s.ctx, s.q, s.actor, tm, rec, s.links)
		inner.client, inner.rs = s.client, s.rs
		if defaults {
			s.links[key] = out // a default that reads its own settings sees the bare record instead of recursing
			inner.applyDefaults()
		}
		for _, f := range tm.Fields {
			v, _ := inner.lookup(f.Name)
			out[f.Name] = v
		}
		for _, k := range []string{"created_by", "created_at", "modified_at", "docstatus", "amended_from", "status"} {
			if _, ok := out[k]; !ok {
				if v, ok := inner.lookup(k); ok {
					out[k] = v
				}
			}
		}
		s.links[key] = out
		return out, nil
	}}
}

// clientRows is a client filter's view of table field f's rows: fields hidden from the actor, and passwords, read as zero.
func (s *scope) clientRows(f *meta.Field, l []any) []any {
	cm := s.e.Reg().Model(f.Of)
	hidden := s.e.concealedFields(s.actor, cm)
	if cm != nil {
		for _, cf := range cm.Fields {
			if cf.IsPassword() { // contract 0111 §2: a filter never tests a password's hash
				if hidden == nil {
					hidden = map[string]bool{}
				}
				hidden[cf.Name] = true
			}
		}
	}
	if hidden == nil {
		return l
	}
	out := make([]any, len(l))
	for i, x := range l {
		row, ok := x.(map[string]any)
		if !ok {
			out[i] = x
			continue
		}
		cp := make(map[string]any, len(row))
		for k, v := range row {
			cp[k] = v
		}
		for n := range hidden {
			cp[n] = store.Zero(cm.Field(n))
		}
		out[i] = cp
	}
	return out
}

// eval evaluates src in this scope.
func (s *scope) eval(src string) (any, error) { return cel.Eval(src, s.env()) }

// evalProgram evaluates a program compiled once (a client filter over every row of a request).
func (s *scope) evalProgram(p *cel.Program) (any, error) { return p.Eval(s.env()) }

// loadError is a database error while an expression loads a linked record. It is not an expression error:
// callers that read a failed expression as false (a grant's if:, a clock compute) pass it on instead, so a
// client filter fails rather than reading the record as missing (contract 0010 §5).
type loadError struct{ err error }

func (e *loadError) Error() string { return e.err.Error() }
func (e *loadError) Unwrap() error { return e.err }

// isLoadError reports whether err comes from loading a linked record (see loadError).
func isLoadError(err error) bool {
	var le *loadError
	return errors.As(err, &le)
}

// ---------- defaults, compute

func missing(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}

// applyDefaults fills missing fields from their default expressions (fields with compute are skipped);
// a default that fails (it needs a field not set yet) is left out, like the prototype.
func (s *scope) applyDefaults() {
	for _, f := range s.m.Fields {
		if f.Default == "" || f.Compute != "" || !missing(s.rec[f.Name]) {
			continue
		}
		v, err := s.eval(f.Default)
		if err != nil || v == nil {
			continue
		}
		switch v.(type) {
		case map[string]any, []any, cel.Duration:
			continue
		}
		if c, err := store.Coerce(f, v); err == nil {
			s.rec[f.Name] = c
		}
	}
}

// fill gives every field a value (missing → zero value) so expressions see CONTRACTS' missing values.
func fill(m *meta.Model, rec store.Record) {
	for _, f := range m.Fields {
		if _, ok := rec[f.Name]; !ok || rec[f.Name] == nil {
			rec[f.Name] = store.Zero(f)
		}
	}
}

// computeOrder sorts computed fields so each comes after the computed fields it reads (declaration order
// otherwise); cycles keep declaration order (validate reports them).
func computeOrder(m *meta.Model) []*meta.Field {
	var comp []*meta.Field
	idx := map[string]int{}
	for _, f := range m.Fields {
		if f.Compute != "" {
			idx[f.Name] = len(comp)
			comp = append(comp, f)
		}
	}
	deps := map[string][]string{}
	for _, f := range comp {
		refs, _ := cel.FreeVars(f.Compute)
		for _, r := range refs {
			if r.Kind != "ref" {
				continue
			}
			heads := []string{r.Head}
			// an IDR twin depends on its money field, currency and rate
			if tw := m.Field(r.Head); tw != nil && tw.MoneyOf() != "" {
				if mf := m.Field(tw.MoneyOf()); mf != nil {
					heads = []string{mf.Name, mf.CurrencyField(), mf.RateField()}
				}
			}
			for _, h := range heads {
				if _, ok := idx[h]; ok && h != f.Name {
					deps[f.Name] = append(deps[f.Name], h)
				}
			}
		}
	}
	var out []*meta.Field
	state := map[string]int{}
	var visit func(f *meta.Field)
	visit = func(f *meta.Field) {
		if state[f.Name] != 0 {
			return
		}
		state[f.Name] = 1
		ds := deps[f.Name]
		sort.SliceStable(ds, func(i, j int) bool { return idx[ds[i]] < idx[ds[j]] })
		for _, d := range ds {
			if state[d] == 0 {
				visit(comp[idx[d]])
			}
		}
		state[f.Name] = 2
		out = append(out, f)
	}
	for _, f := range comp {
		visit(f)
	}
	return out
}

// compute recomputes child rows first, then the record's computed fields (errors give the zero value). The
// IDR twins are settled before the computes and again after each one, so a compute reading <field>_idr (its
// own record's, or a row's) sees the twin of the current amount and rate.
func (s *scope) compute() {
	for _, f := range s.m.Fields {
		if f.Type != "table" {
			continue
		}
		cm := s.e.Reg().Models[f.Of]
		if cm == nil {
			continue
		}
		for i, row := range rows(s.rec[f.Name]) {
			child := s.e.newScope(s.ctx, s.q, s.actor, cm, row, s.links)
			child.parent = s
			child.pins = rowPins(s.pins, f.Name, i)
			child.compute()
		}
	}
	s.settleOwn()
	for _, f := range computeOrder(s.m) {
		if c, ok := s.pinned(f); ok { // the device's money is binding (contract 0058 §10)
			s.rec[f.Name] = c
			s.settleOwn()
			continue
		}
		v, err := s.eval(f.Compute)
		if err != nil || v == nil {
			s.rec[f.Name] = store.Zero(f)
			continue
		}
		c, err := store.Coerce(f, v)
		if err != nil {
			c = store.Zero(f)
		}
		if d, ok := c.(money.Decimal); ok && money.IsIDR(s.currencyOf(f)) {
			c = d.Round(0) // IDR documents stay whole rupiah; later computes see the rounded value
		}
		s.rec[f.Name] = c
		s.settleOwn()
	}
}

func rows(v any) []map[string]any {
	l, _ := v.([]any)
	out := make([]map[string]any, 0, len(l))
	for _, x := range l {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// Status derives the invoice-style status of a submittable record (prototype status()); "" otherwise.
func Status(m *meta.Model, rec map[string]any, today string) string {
	if !m.IsSubmittable || m.Field("status") != nil {
		return ""
	}
	switch toInt(rec["docstatus"]) {
	case 0:
		return "draft"
	case 2:
		return "cancelled"
	}
	total, paid := amount(rec["grand_total"]), amount(rec["paid_amount"])
	if total.Sign() > 0 && paid.Cmp(total) >= 0 {
		return "paid"
	}
	if d := str(rec["due_date"]); d != "" && d < today {
		return "overdue"
	}
	if paid.Sign() > 0 {
		return "partly"
	}
	return "submitted"
}

// amount is the exact value of a number or money decimal (0 for anything else).
func amount(v any) *big.Rat {
	if r, ok := exact(v); ok {
		return r
	}
	return new(big.Rat)
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	}
	return 0
}

// Holds reports whether the CEL check is true on rec of model, read as the actor with the client scope a list
// filter uses (contract 0029 §4 require): links outside the actor's scope read as missing. A check that does not
// compile or fails to evaluate is an error, never true.
// vars are extra read-only variables (doc: the printed document); a field of the model with the same name wins.
func (e *Engine) Holds(ctx context.Context, a Actor, model string, rec store.Record, check string, vars map[string]any) (bool, error) {
	m, err := e.model(model)
	if err != nil {
		return false, err
	}
	s := e.newClientScope(ctx, a, m, rec, e.RowScope(a), map[string]map[string]any{})
	s.extra = vars
	v, err := s.eval(check)
	if err != nil {
		return false, err
	}
	return v == true, nil
}
