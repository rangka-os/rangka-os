package meta

import (
	"sort"
	"strings"
)

// Extension points between units (contract 0156): a flow or a script of one unit declares extends:
// <model>.<event> instead of on: (and, for a script, model:) to add validation or postings to a model of another unit
// it requires. Extensions of one event run after the event's own flows and scripts, in the order their after: and
// before: keys declare between units.

// Extension kinds: the file that declares extends:.
const (
	ExtendFlow   = "flow"
	ExtendScript = "script"
)

// ExtendFlowEvents are the record events a flow may extend: the writes of one record. changed (once per record and
// write, whatever events it collapses) and date (from the scheduler, outside any write) have no order to keep.
var ExtendFlowEvents = []string{"created", "updated", "submitted", "cancelled", "deleted", "transitioned"}

// ExtendScriptEvents are the script events a script may extend: the server's record events (contract 0108 §2).
var ExtendScriptEvents = []string{ScriptBeforeSave, ScriptValidate, ScriptAfterSave, ScriptAfterSubmit, ScriptAfterCancel}

// ExtendMaxOrder is the most units an after: or before: list may name (the schema's maxItems).
const ExtendMaxOrder = 20

// Extension is one declared extension: a flow or a script, its unit, the event it extends and its order keys.
type Extension struct {
	Kind, Unit, Name string
	Model, Event     string
	After, Before    []string
	Label            Label
	Key              string // the registry docs key of the declaring file
	Flow             *Flow
	Script           *Script
}

// Target is <model>.<event>.
func (x *Extension) Target() string { return x.Model + "." + x.Event }

// SplitExtends splits extends: <model>.<event>; ok is false unless both parts are non-empty and the event has no dot.
func SplitExtends(s string) (model, event string, ok bool) {
	model, event, ok = strings.Cut(s, ".")
	return model, event, ok && model != "" && event != "" && !strings.Contains(event, ".")
}

// extendsOf reads extends: of a flow or a script manifest: the model and event when the value is <model>.<event>
// with an event of events and the file names no on: (nor model:, for a script). Anything else is the validator's to
// report, and the file then extends nothing.
func extendsOf(raw map[string]any, events []string, keys ...string) (model, event string) {
	s, ok := raw["extends"].(string)
	if !ok {
		return "", ""
	}
	for _, k := range keys {
		if raw[k] != nil {
			return "", ""
		}
	}
	m, e, ok := SplitExtends(s)
	if !ok || !contains(events, e) {
		return "", ""
	}
	return m, e
}

// declaredExtensions lists every extension of every unit, installed or not, by unit then name.
func (r *Registry) declaredExtensions() []*Extension {
	var out []*Extension
	for _, f := range r.Flows {
		if f.Extends == "" {
			continue
		}
		m, e, _ := SplitExtends(f.Extends)
		key := "flows/" + f.Name + ".rk"
		if a := r.App[f.App]; a != nil {
			key = a.DocKey(key)
		}
		out = append(out, &Extension{Kind: ExtendFlow, Unit: f.App, Name: f.Name, Model: m, Event: e,
			After: strList(f.Raw["after"]), Before: strList(f.Raw["before"]), Label: f.Label, Key: key, Flow: f})
	}
	seen := map[string]bool{}
	for _, s := range r.scriptFiles {
		if s.Extends == "" || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		out = append(out, &Extension{Kind: ExtendScript, Unit: s.Unit, Name: s.Name, Model: s.Model, Event: s.On,
			After: strList(s.Raw["after"]), Before: strList(s.Raw["before"]), Label: s.Label, Key: s.Key, Script: s})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Unit != out[j].Unit {
			return out[i].Unit < out[j].Unit
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Extensions lists the extensions that run: those of installed units (a script as Scripts() runs it) onto a model
// of an installed unit, by unit then name.
func (r *Registry) Extensions() []*Extension {
	running := map[string]*Script{}
	for _, s := range r.Scripts() {
		running[s.Name] = s
	}
	var out []*Extension
	for _, x := range r.declaredExtensions() {
		if r.Model(x.Model) == nil {
			continue
		}
		switch x.Kind {
		case ExtendFlow:
			if !r.IsInstalled(x.Unit) {
				continue
			}
		case ExtendScript:
			if running[x.Name] != x.Script {
				continue
			}
		}
		out = append(out, x)
	}
	return out
}

// ExtensionsOf lists the running extensions of model's event in run order (OrderExtensions).
func (r *Registry) ExtensionsOf(model, event string) []*Extension {
	var list []*Extension
	for _, x := range r.Extensions() {
		if x.Model == model && x.Event == event {
			list = append(list, x)
		}
	}
	ordered, cyclic := OrderExtensions(list)
	return append(ordered, cyclic...)
}

// ExtensionFlows names the flows that extend model's event, in run order.
func (r *Registry) ExtensionFlows(model, event string) []string {
	var out []string
	for _, x := range r.ExtensionsOf(model, event) {
		if x.Kind == ExtendFlow {
			out = append(out, x.Name)
		}
	}
	return out
}

// extensionScripts lists the scripts that extend model's event (a script event), in run order.
func (r *Registry) extensionScripts(model, on string) []*Script {
	var out []*Script
	for _, x := range r.ExtensionsOf(model, on) {
		if x.Kind == ExtendScript {
			out = append(out, x.Script)
		}
	}
	return out
}

// OrderExtensions puts the extensions of one event in run order: an extension whose after: names unit U runs after
// every extension of U in list, one whose before: names U before them, and otherwise the smallest unit name, then
// file name, goes first. A unit named that has no extension in list adds nothing; an extension never orders against
// its own unit. cyclic holds the extensions a cycle of after:/before: left unordered, by unit then name (the
// validator refuses them as extends_cycle; the kernel runs them last in that order).
func OrderExtensions(list []*Extension) (ordered, cyclic []*Extension) {
	items := append([]*Extension{}, list...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Unit != items[j].Unit {
			return items[i].Unit < items[j].Unit
		}
		return items[i].Name < items[j].Name
	})
	byUnit := map[string][]int{}
	for i, x := range items {
		byUnit[x.Unit] = append(byUnit[x.Unit], i)
	}
	succ := make([]map[int]bool, len(items))
	indeg := make([]int, len(items))
	link := func(from, to int) {
		if succ[from] == nil {
			succ[from] = map[int]bool{}
		}
		if !succ[from][to] {
			succ[from][to] = true
			indeg[to]++
		}
	}
	for i, x := range items {
		for _, u := range x.After {
			if u == x.Unit {
				continue
			}
			for _, j := range byUnit[u] {
				link(j, i)
			}
		}
		for _, u := range x.Before {
			if u == x.Unit {
				continue
			}
			for _, j := range byUnit[u] {
				link(i, j)
			}
		}
	}
	done := make([]bool, len(items))
	for {
		next := -1
		for i := range items {
			if !done[i] && indeg[i] == 0 {
				next = i
				break
			}
		}
		if next < 0 {
			break
		}
		done[next] = true
		ordered = append(ordered, items[next])
		for j := range succ[next] {
			indeg[j]--
		}
	}
	for i, x := range items {
		if !done[i] {
			cyclic = append(cyclic, x)
		}
	}
	return ordered, cyclic
}
