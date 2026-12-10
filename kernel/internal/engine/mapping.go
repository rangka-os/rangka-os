package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Connector field mappings (contract 0081 §2): a flow's map: step and the preview evaluate a mapping over a source
// object (an event or an action's output) and create the target record, or update the one the key finds.

// MapUnmapped is a value-map field whose vendor value had no match and no default: it is left out.
type MapUnmapped struct {
	Field string `json:"field"`
	Value any    `json:"value"`
}

// MapOutcome is what a mapping did (a flow) or would do (a preview).
type MapOutcome struct {
	Values   map[string]any `json:"values"`
	Unmapped []MapUnmapped  `json:"unmapped"`
	Action   string         `json:"action"`          // create | update
	Match    string         `json:"match,omitempty"` // the record the key found
	Result   *Result        `json:"-"`
}

// MappingSource is src with every source field the mapping's connector declares, and every source.<f> its pairs
// name, set to null when src lacks it, so expressions need no 'f' in source guards (§1).
func MappingSource(reg *meta.Registry, m *meta.Mapping, src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	fill := func(n string) {
		if _, has := out[n]; !has {
			out[n] = nil
		}
	}
	if names, ok := reg.MappingSourceFields(m); ok {
		for _, n := range names {
			fill(n)
		}
	}
	for _, raw := range m.Fields {
		expr, _ := raw.(string)
		if vm := meta.AsValueMap(raw); vm != nil {
			expr = vm.From
		}
		for _, n := range meta.MappingSourceRefs(expr) {
			fill(n)
		}
	}
	return out
}

// mapText is a vendor value as the text a value map is keyed by: numbers without a trailing .0, true/false.
func mapText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// MappingValues evaluates every pair of m over src (already filled by MappingSource) in env, which must resolve
// globals; source is bound here. Null values and value maps without a match are left out (§2.2, §2.3). An expression
// that fails returns an error naming the field.
func MappingValues(m *meta.Mapping, src map[string]any, base *cel.Env) (map[string]any, []MapUnmapped, error) {
	env := *base
	prev := base.Vars
	env.Vars = func(n string) (any, bool) {
		if n == "source" {
			return src, true
		}
		if prev == nil {
			return nil, false
		}
		return prev(n)
	}
	values := map[string]any{}
	var unmapped []MapUnmapped
	keys := make([]string, 0, len(m.Fields))
	for k := range m.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		raw := m.Fields[k]
		if vm := meta.AsValueMap(raw); vm != nil {
			v, err := cel.Eval(vm.From, &env)
			if err != nil {
				return nil, nil, &MappingEvalError{Field: k, Err: err}
			}
			from := cel.Unwrap(v)
			if from == nil {
				continue
			}
			if to, ok := vm.Values[mapText(from)]; ok {
				values[k] = to
			} else if vm.HasDef {
				values[k] = vm.Default
			} else {
				unmapped = append(unmapped, MapUnmapped{Field: k, Value: from})
			}
			continue
		}
		s, isExpr := raw.(string)
		if !isExpr { // a literal number or true/false
			values[k] = raw
			continue
		}
		v, err := cel.Eval(s, &env)
		if err != nil {
			return nil, nil, &MappingEvalError{Field: k, Err: err}
		}
		if u := cel.Unwrap(v); u != nil {
			values[k] = u
		}
	}
	return values, unmapped, nil
}

// MappingEvalError is an expression of a mapping that could not be evaluated.
type MappingEvalError struct {
	Field string
	Err   error
}

func (e *MappingEvalError) Error() string { return fmt.Sprintf("mapping field %s: %v", e.Field, e.Err) }

// applyMapping evaluates m over src and writes the target record (§2): with a key, the record whose key field equals
// the mapped value is updated, else one is created. env resolves globals and flow variables.
// guard (a preview) also checks the record against the caller's row scope, as a client save would.
func (o *op) applyMapping(m *meta.Mapping, src map[string]any, env *cel.Env, guard bool) (*MapOutcome, error) {
	values, unmapped, err := MappingValues(m, MappingSource(o.registry(), m, src), env)
	if err != nil {
		return nil, err
	}
	out := &MapOutcome{Values: values, Unmapped: unmapped, Action: "create"}
	if m.Key != "" {
		kv, ok := values[m.Key]
		if !ok || mapText(kv) == "" {
			return out, &StatusError{Status: 422, Code: "mapping_key_empty", Msg: fmt.Sprintf("mapping %s: the key %s has no value in this source", m.Name, m.Key)}
		}
		name, err := o.findByKey(m.Target, m.Key, kv)
		if err != nil {
			return out, err
		}
		if name != "" {
			out.Action, out.Match = "update", name
			res, err := o.update(m.Target, name, values, true, guard)
			out.Result = res
			return out, err
		}
	}
	res, err := o.create(m.Target, values, CreateOpts{authorize: true, Guard: guard})
	out.Result = res
	return out, err
}

// findByKey is the name of the first record of model whose field equals value, read like a flow find: read permission,
// row scope and the flow read lock of contract 0025.
func (o *op) findByKey(model, field string, value any) (string, error) {
	e, a := o.e, o.actor
	m, err := o.model(model)
	if err != nil {
		return "", err
	}
	reg := o.registry()
	readable := e.decide(a, e.permModelIn(reg, m.Name), "read")
	if !readable.maybe() {
		return "", e.denyIn(reg, e.permModelIn(reg, m.Name).Name, "read")
	}
	if err := o.lockFlowRead(m.Name); err != nil {
		return "", err
	}
	vars := map[string]any{"map_key_value": value}
	conds, args := flowFindSQL(o, m, field+" == map_key_value", vars)
	want, found := mapText(value), ""
	err = store.Scan(o.ctx, o.tx, m, a.Org, conds, args, 200, func(rec store.Record) (bool, error) {
		e.Output(m, rec)
		if mapText(rec[field]) != want || !e.recordAllowed(o.ctx, o.tx, a, m, readable, rec, o.links) {
			return false, nil
		}
		found = str(rec["name"])
		return true, nil
	})
	return found, err
}

// mapStep runs a flow's map: step.
func (r *flowRun) mapStep(st map[string]any, i, as string) error {
	name := str(st["map"])
	m := r.registry().Mapping(name)
	if m == nil {
		return badRequest(fmt.Sprintf("flow %s step %s: %s is not an installed mapping", r.f.Name, i, name))
	}
	if err := r.patchWrite(m.Target, i); err != nil { // a data patch writes its own unit's models only (contract 0134 §3)
		return err
	}
	var src any = r.vars["event"]
	if from, ok := st["from"].(string); ok && from != "" {
		v, err := cel.Eval(from, r.env())
		if err != nil {
			return fmt.Errorf("step %s from: %w", i, err)
		}
		src = cel.Unwrap(v)
	}
	srcMap, ok := src.(map[string]any)
	if !ok {
		return badRequest(fmt.Sprintf("flow %s step %s: the source of mapping %s is not an object", r.f.Name, i, name))
	}
	// a mapping reads source and the globals only (contract 0081 §1), never the flow's variables: the same mapping
	// gives the same record in a flow and in a preview
	env := *r.env()
	reg, a := r.registry(), r.a
	env.Vars = func(n string) (any, bool) { return GlobalVar(reg, a, n) }
	out, err := r.o.applyMapping(m, srcMap, &env, false)
	if err != nil {
		return fmt.Errorf("step %s map %s: %w", i, name, err)
	}
	rec := out.Result.Record
	if as != "" {
		r.vars[as] = r.record(m.Target, rec)
	}
	line := fmt.Sprintf("%s: map %s: %s %s %s", i, name, out.Action, m.Target, rec["name"])
	for _, u := range out.Unmapped {
		line += fmt.Sprintf("; %s %q has no match", u.Field, mapText(u.Value))
	}
	if out.Action == "update" {
		r.out.Updated = append(r.out.Updated, m.Target+"/"+str(rec["name"]))
	} else {
		r.out.Created = append(r.out.Created, m.Target+"/"+str(rec["name"]))
	}
	r.out.Steps = append(r.out.Steps, line)
	return nil
}

// PreviewMaxSteps bounds the work of all the expressions of one mapping preview together (cel.Env.MaxSteps, charged
// by node and by the size of every value built).
const PreviewMaxSteps = 1_000_000

// MappingPreview is the answer of a preview (contract 0081 §5): what the mapping would save, never saved.
type MappingPreview struct {
	MapOutcome
	Record   map[string]any `json:"record"`
	Errors   []Issue        `json:"errors"`
	Warnings []Issue        `json:"warnings"`
}

// PreviewMapping applies m to src as a in a transaction that is always rolled back: the record that would be saved,
// or the issues that would refuse it. A permission refusal is returned as an error.
func (e *Engine) PreviewMapping(ctx context.Context, a Actor, m *meta.Mapping, src map[string]any) (*MappingPreview, error) {
	var out *MappingPreview
	err := e.run(ctx, a, func(o *op) error {
		var spent int64 // one budget for every expression of the preview (contract 0081 §5)
		o.dryRun = true
		reg := o.registry()
		// the expressions and the sample come from the caller: each evaluation has a work budget and stops with the request
		env := &cel.Env{Today: e.Today, Now: e.Now, Loc: e.Location(), Apps: reg.IsInstalled, Vars: func(n string) (any, bool) { return GlobalVar(reg, a, n) },
			MaxSteps: PreviewMaxSteps, Steps: &spent, Ctx: ctx}
		out = &MappingPreview{Errors: []Issue{}, Warnings: []Issue{}}
		mo, err := o.applyMapping(m, src, env, true)
		if mo != nil {
			out.MapOutcome = *mo
		}
		var ve *ValidationError
		var me *MappingEvalError
		var se *StatusError
		switch {
		case err == nil:
			// the caller sees the record as the records API would show it: fields hidden from them are left out
			out.Record = map[string]any(e.Redact(a, reg.Model(m.Target), mo.Result.Record))
			for _, w := range mo.Result.Warnings {
				out.Warnings = append(out.Warnings, w)
			}
		case errors.As(err, &ve):
			out.Errors, out.Warnings = append(out.Errors, ve.Errors...), append(out.Warnings, ve.Warnings...)
		case errors.As(err, &me):
			out.Errors = append(out.Errors, Issue{Field: me.Field, Code: "mapping_eval", Message: me.Err.Error()})
		case errors.As(err, &se) && se.Status != 403:
			out.Errors = append(out.Errors, Issue{Code: se.Code, Message: se.Msg})
		default:
			return err
		}
		return errRollback
	})
	if errors.Is(err, errRollback) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if out.Values == nil {
		out.Values = map[string]any{}
	}
	if out.Unmapped == nil {
		out.Unmapped = []MapUnmapped{}
	}
	return out, nil
}
