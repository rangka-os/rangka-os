package engine

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// ---------- money: whole rupiah as int64, exact through internal/money

// moneyError is raised (panic) by the money helpers when a value cannot be read or does not fit int64;
// callHook turns it into the hook's error, so a bad amount fails the operation instead of counting as 0.
type moneyError struct{ err error }

func moneyFail(format string, args ...any) { panic(moneyError{fmt.Errorf(format, args...)}) }

// callHook runs a hook, returning a money error raised inside it as an error.
func callHook(name string, fn Hook, h *HookCtx) (res map[string]any, err error) {
	if h.op != nil { // the record history names the hook behind its writes (contract 0101 §5)
		prev := h.op.hook
		h.op.hook = name
		defer func() { h.op.hook = prev }()
	}
	defer func() {
		if r := recover(); r != nil {
			me, ok := r.(moneyError)
			if !ok {
				panic(r)
			}
			res, err = nil, me.err
		}
	}()
	return fn(h)
}

// moneyIn reads a stored amount as whole rupiah, rounded half away from zero: a currency field (float64 in
// the engine), an IDR twin (int64) or a money field (money.Decimal) all go through money.Rat, so no float
// arithmetic decides a rupiah. nil and "" are 0; anything else unreadable is an error. This, moneyOut and the
// rounding helpers below are the only places that know.
func moneyIn(v any) int64 {
	switch x := v.(type) {
	case nil:
		return 0
	case int64:
		return x
	case string:
		if x == "" {
			return 0
		}
	}
	r, ok := money.Rat(v)
	if !ok {
		moneyFail("amount %v (%T) is not a number", v, v)
	}
	return ratRound(r)
}

// moneyOut is the value a hook writes into a currency, IDR-twin or money field; store.Coerce turns it into
// the field's own type (float64 for currency, int64 for a twin, money.Decimal for money).
func moneyOut(n int64) any { return n }

// ratRound rounds a rational to whole rupiah, half away from zero; overflowing int64 is an error.
func ratRound(r *big.Rat) int64 {
	n, err := money.ToIDR(money.FromInt(1), r)
	if err != nil {
		moneyFail("amount %s: %v", r.FloatString(4), err)
	}
	return n
}

// qtyRat is the exact rational of a quantity or factor (its shortest decimal form).
func qtyRat(q float64) *big.Rat {
	r, ok := money.Rat(q)
	if !ok {
		return new(big.Rat)
	}
	return r
}

// mulRound is round(qty × amount) for a quantity and a whole-rupiah amount.
func mulRound(qty float64, amount int64) int64 {
	return ratRound(new(big.Rat).Mul(qtyRat(qty), new(big.Rat).SetInt64(amount)))
}

// divRound is round(value / qty) (qty != 0).
func divRound(value int64, qty float64) int64 {
	return ratRound(new(big.Rat).Quo(new(big.Rat).SetInt64(value), qtyRat(qty)))
}

// percentOff is round(amount × (1 − pct/100)).
func percentOff(amount int64, pct float64) int64 {
	f := new(big.Rat).Sub(big.NewRat(1, 1), new(big.Rat).Quo(qtyRat(pct), big.NewRat(100, 1)))
	return ratRound(new(big.Rat).Mul(new(big.Rat).SetInt64(amount), f))
}

func qtyOf(v any) float64 { return num(v) }

// ---------- record access for hooks

// Find returns the records of model whose fields equal eq (by name, with child rows).
func (h *HookCtx) Find(model string, eq map[string]any) ([]store.Record, error) {
	m := h.op.e.Reg().Model(model)
	if m == nil {
		return nil, notFound("model " + model)
	}
	return store.Find(h.op.ctx, h.op.tx, h.op.e.Reg(), h.op.actor.Org, m, eq, store.FindOpts{WithChildren: true})
}

// FindForUpdate is Find with the rows locked until the transaction ends.
func (h *HookCtx) FindForUpdate(model string, eq map[string]any) ([]store.Record, error) {
	m := h.op.e.Reg().Model(model)
	if m == nil {
		return nil, notFound("model " + model)
	}
	return store.Find(h.op.ctx, h.op.tx, h.op.e.Reg(), h.op.actor.Org, m, eq, store.FindOpts{WithChildren: true, ForUpdate: true})
}

// Lock locks a record (select … for no key update, store.GetForUpdate) and returns its stored values.
func (h *HookCtx) Lock(model, name string) (store.Record, error) {
	m := h.op.e.Reg().Model(model)
	if m == nil {
		return nil, notFound("model " + model)
	}
	if h.op.fresh != nil { // contract 0162 §2: rows read after this lock see what its last holder committed
		if err := h.LockKey("row|" + model + "|" + name); err != nil {
			return nil, err
		}
	}
	rec, err := store.GetForUpdate(h.op.ctx, h.op.tx, h.op.e.Reg(), h.op.actor.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound(model + " " + name)
	}
	return rec, err
}

// LockKey serialises hooks on a key that has no row yet (outlet+item of a first stock balance).
func (h *HookCtx) LockKey(key string) error {
	return store.LockKey(h.op.ctx, h.op.tx, h.op.actor.Org+"|"+key)
}

// SetSubmitted writes hook-maintained read-only fields (paid_amount, outstanding, system_qty, cogs, …) of a
// submitted or non-submittable record, which update refuses or would re-validate. fields maps a field name
// to its value; for a table field, a map of row name → {child field: value}. Only read_only fields without
// compute are accepted. Computed fields that read a changed field are recomputed (only those, so values
// depending on links that changed since submit stay as submitted). No rules run and no automations fire;
// the record event and audit entry are written as for an update.
func (h *HookCtx) SetSubmitted(model, name string, fields map[string]any) (store.Record, error) {
	return h.setSubmitted(model, name, fields, nil)
}

// setSubmitted is SetSubmitted that also accepts the editable fields named in allow (quotation.mark_outcome
// sets outcome and lost_reason on a submitted quotation).
func (h *HookCtx) setSubmitted(model, name string, fields map[string]any, allow []string) (store.Record, error) {
	o := h.op
	m := o.registry().Model(model)
	if m == nil {
		return nil, notFound("model " + model)
	}
	if m.IsVirtual() { // contract 0157 §5
		return nil, virtualReadOnly(m)
	}
	if m.AppendOnly { // contract 0026: a hook writes new ledger rows, never changes one
		return nil, appendOnly(m)
	}
	if w := m.Workflow; w != nil && !o.inTransition { // contract 0107 §2: hooks call Transition; refused before any write
		if _, ok := fields[w.Field]; ok {
			return nil, stateFieldLocked(m)
		}
	}
	var rec store.Record
	if h.Model != nil && h.Model.Name == model && str(h.Record["name"]) == name {
		rec = h.Record
	} else {
		r, err := o.load(m, name)
		if err != nil {
			return nil, err
		}
		rec = r
	}
	if m.IsSubmittable && toInt(rec["docstatus"]) == 0 {
		return nil, fmt.Errorf("SetSubmitted %s %s: a draft is changed with Update", model, name)
	}
	var before store.Record
	if m.TrackChanges { // rows are changed in place below: the history needs the record as it was
		before = cloneRecord(rec)
	}
	writable := func(f *meta.Field) bool {
		if f.ReadOnly && f.Compute == "" {
			return true
		}
		for _, a := range allow {
			if a == f.Name && f.Compute == "" {
				return true
			}
		}
		return false
	}
	changed := map[string]bool{}
	for k, v := range fields {
		f := m.Field(k)
		if f == nil {
			return nil, fmt.Errorf("SetSubmitted %s: no field %s", model, k)
		}
		if f.Type == "table" {
			cm := o.registry().Models[f.Of]
			byRow, ok := v.(map[string]map[string]any)
			if !ok {
				return nil, fmt.Errorf("SetSubmitted %s.%s: rows are map[row name]map[field]value, got %T", model, k, v)
			}
			for rowName, vals := range byRow {
				var row map[string]any
				for _, r := range rows(rec[k]) {
					if str(r["name"]) == rowName {
						row = r
					}
				}
				if row == nil {
					return nil, fmt.Errorf("SetSubmitted %s %s: no row %s in %s", model, name, rowName, k)
				}
				rowChanged := map[string]bool{}
				for ck, cv := range vals {
					cf := cm.Field(ck)
					if cf == nil || !writable(cf) {
						return nil, fmt.Errorf("SetSubmitted %s.%s: %s is not a read-only field", model, k, ck)
					}
					c, err := store.Coerce(cf, cv)
					if err != nil {
						return nil, err
					}
					row[ck] = c
					rowChanged[ck] = true
				}
				o.recomputeDependents(cm, row, rowChanged)
			}
			changed[k] = true
			continue
		}
		if !writable(f) {
			return nil, fmt.Errorf("SetSubmitted %s: %s is not a read-only field", model, k)
		}
		c, err := store.Coerce(f, v)
		if err != nil {
			return nil, err
		}
		rec[k] = c
		changed[k] = true
	}
	o.recomputeDependents(m, rec, changed)
	if err := o.holdLinks(m, rec, changed); err != nil {
		return nil, err
	}
	if err := store.Update(o.ctx, o.tx, o.registry(), o.actor.Org, m, name, rec); err != nil {
		return nil, err
	}
	o.version(m, "updated", before, rec)
	delete(o.links, model+"/"+name)
	if err := o.event(m, rec, "updated"); err != nil {
		return nil, err
	}
	return rec, nil
}

// recomputeDependents recomputes, in compute order, the computed fields that read a changed field (directly
// or through another recomputed field).
func (o *op) recomputeDependents(m *meta.Model, rec store.Record, changed map[string]bool) {
	if len(changed) == 0 {
		return
	}
	s := o.scope(m, rec)
	for _, f := range computeOrder(m) {
		refs, _ := cel.FreeVars(f.Compute)
		hit := false
		for _, r := range refs {
			if r.Kind == "ref" && changed[r.Head] {
				hit = true
			}
		}
		if !hit {
			continue
		}
		v, err := s.eval(f.Compute)
		c := store.Zero(f)
		if err == nil && v != nil {
			if cv, err := store.Coerce(f, v); err == nil {
				c = cv
			}
		}
		rec[f.Name] = c
		changed[f.Name] = true
	}
}

// has reports whether a model has a field (hooks tolerate modules that do not declare optional fields).
func has(m *meta.Model, field string) bool { return m != nil && m.Field(field) != nil }

func refuse(code, msg string) error { return conflict(code, msg) }

// holdLinks takes every link target a hook write sets (the changed link fields of rec, and the link fields of the rows of
// a changed table) for key share, as a save's link check does (contract 0106 §6, review L5): a concurrent delete of the
// target waits for the write, or the write finds the target gone.
func (o *op) holdLinks(m *meta.Model, rec store.Record, changed map[string]bool) error {
	// path is the issue's field: the field, or <table>.<i>.<field> for a row field, as a save reports it (review R4)
	hold := func(f *meta.Field, v any, path string) error {
		name := str(v)
		tm := o.registry().Model(f.To)
		if name == "" || tm == nil {
			return nil
		}
		ok, err := store.LockForKey(o.ctx, o.tx, o.actor.Org, tm.Name, name)
		if err != nil {
			return err
		}
		if !ok {
			return &ValidationError{Errors: []Issue{{Field: path, Code: "link_not_found", Message: fmt.Sprintf("%s: %s %s tidak ditemukan", labelOr(f), labelOrModel(tm), name)}}, Warnings: []Issue{}}
		}
		return nil
	}
	for _, f := range m.Fields {
		if !changed[f.Name] {
			continue
		}
		switch f.Type {
		case "link":
			if err := hold(f, rec[f.Name], f.Name); err != nil {
				return err
			}
		case "dynamic_link": // contract 0142 §2: held in the model the record's select picks
			if lf := o.e.dynamicField(m, f, rec); lf != nil {
				if err := hold(lf, rec[f.Name], f.Name); err != nil {
					return err
				}
			}
		case "multilink":
			for _, n := range store.MultilinkNames(rec[f.Name]) {
				if err := hold(f, n, f.Name); err != nil {
					return err
				}
			}
		case "table":
			cm := o.registry().Model(f.Of)
			if cm == nil {
				continue
			}
			for i, row := range rows(rec[f.Name]) {
				for _, cf := range cm.Fields {
					if cf.Type == "link" {
						if err := hold(cf, row[cf.Name], fmt.Sprintf("%s.%d.%s", f.Name, i, cf.Name)); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}
