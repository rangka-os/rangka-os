package meta

import (
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
)

// WorkflowSensitive is the money and stock field set of contract 0107 §4 for a model, without a way to look at child
// models: a table field then counts as sensitive, since its rows cannot be shown to be safe. Callers that can resolve a
// child model use WorkflowSensitiveIn. rangka_validate.py workflow_sensitive is the Python twin.
func WorkflowSensitive(m *Model) map[string]bool { return WorkflowSensitiveIn(m, nil) }

// WorkflowSensitiveIn computes the set; the keys are top-level field names. A field is in it when it is a
// SensitiveField, when the model's stock: block reads it (a row field marks its table field), when it is a table
// whose child model (child gives it by name) holds a sensitive field, when its compute reads a field already in the
// set, or when a compute in the set reads it (the workflow field excepted; repeated until nothing changes). With a
// nil child, or one that returns nil, a table counts as sensitive.
func WorkflowSensitiveIn(m *Model, child func(name string) *Model) map[string]bool {
	out := map[string]bool{}
	if m == nil {
		return out
	}
	fields := fieldMap(m)
	for n, f := range fields {
		if SensitiveField(f) {
			out[n] = true
		}
	}
	stockReads(m, fields, out)
	for n, f := range fields {
		if str(f, "type") != "table" || out[n] {
			continue
		}
		var cm *Model
		if child != nil {
			cm = child(str(f, "of"))
		}
		if cm == nil {
			out[n] = true
			continue
		}
		for _, cf := range fieldMap(cm) {
			if SensitiveField(cf) {
				out[n] = true
				break
			}
		}
	}
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	sort.Strings(names)
	// the workflow field is never added by the reverse closure: a transition changes it, and the 1 → 1 write refuses a
	// money compute that follows it (engine transitionNarrow)
	wfField := str(asMap(m.Raw["workflow"]), "field")
	for changed := true; changed; {
		changed = false
		for _, n := range names {
			c, ok := fields[n]["compute"].(string)
			if !ok {
				continue
			}
			refs := cel.Idents(c)
			if !out[n] {
				for _, r := range refs {
					if r.Kind == "ref" && out[r.Head] {
						out[n] = true
						changed = true
						break
					}
				}
			}
			if !out[n] {
				continue
			}
			// a field a money or stock compute reads moves the money when it changes
			for _, r := range refs {
				if _, isField := fields[r.Head]; r.Kind == "ref" && isField && !out[r.Head] && r.Head != wfField {
					out[r.Head] = true
					changed = true
				}
			}
		}
	}
	return out
}

// stockReads adds the fields the stock: block reads (the keys validate_stock.go walks). With a lines table the item,
// qty, cost, lot and serials names are row fields, so the table is marked; a name with the line. prefix is a row
// field wherever it stands.
func stockReads(m *Model, fields map[string]map[string]any, out map[string]bool) {
	st := asMap(m.Raw["stock"])
	if st == nil {
		return
	}
	mark := func(n string) {
		if _, ok := fields[n]; ok {
			out[n] = true
		}
	}
	for _, k := range []string{"date", "cogs_total"} {
		if s, ok := st[k].(string); ok {
			mark(s)
		}
	}
	for _, rv := range asList(st["moves"]) {
		r := asMap(rv)
		if r == nil {
			continue
		}
		lines, _ := r["lines"].(string)
		mark(lines)
		read := func(s string, row bool) {
			if strings.HasPrefix(s, "line.") {
				mark(lines)
			} else if row && lines != "" {
				mark(lines)
			} else {
				mark(s)
			}
		}
		for _, k := range []string{"in", "out"} {
			if s, ok := r[k].(string); ok {
				read(s, false)
			}
		}
		item := "item"
		if s, ok := r["item"].(string); ok {
			item = s
		}
		read(item, true)
		for _, k := range []string{"qty", "cogs", "serials"} {
			if s, ok := r[k].(string); ok {
				read(s, true)
			}
		}
		if lot := asMap(r["lot"]); lot != nil {
			for _, k := range []string{"no", "expiry", "made", "pick"} {
				if s, ok := lot[k].(string); ok {
					read(s, true)
				}
			}
		}
		if c := asMap(r["cost"]); c != nil {
			for _, k := range []string{"unit", "amount", "split"} {
				if s, ok := c[k].(string); ok {
					read(s, true)
				}
			}
			if s, ok := c["source"].(string); ok {
				read(s, false)
			}
		}
	}
}
