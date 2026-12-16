package meta

import (
	"fmt"
	"sort"
	"strings"
)

// Contract 0156: extension points between units. Mirrors rangka_validate.py check_extends.

// extFile is a flow or a script manifest as check_extends reads it.
type extFile struct {
	kind, unit, name, path string
	raw                    map[string]any
}

// scriptExtendsView is a script manifest as the script checks read it: with model: and on: taken from a valid
// extends: when the manifest names neither (contract 0156), else the manifest itself.
func scriptExtendsView(d map[string]any) map[string]any {
	m, e := extendsOf(d, ExtendScriptEvents, "model", "on")
	if m == "" {
		return d
	}
	out := make(map[string]any, len(d)+2)
	for k, x := range d {
		out[k] = x
	}
	out["model"], out["on"] = m, e
	return out
}

// unitRequires is what a unit's manifest lets it extend: requires: and optional: of a module or a 0.4 app, modules:
// and optional: of an app.
func unitRequires(a *App) map[string]bool {
	out := map[string]bool{}
	if a == nil {
		return out
	}
	deps := a.Requires
	if a.Kind == KindApp {
		deps = a.Modules
	}
	for k := range deps {
		out[k] = true
	}
	for k := range a.Optional {
		out[k] = true
	}
	return out
}

func (v *validator) validateExtends() {
	all := v.allModels()
	var files []extFile
	for _, fn := range sortedKeysM(v.reg.Flows) {
		f := v.reg.Flows[fn]
		files = append(files, extFile{ExtendFlow, f.App, fn, f.Doc.Path, f.Raw})
	}
	for _, s := range v.reg.scriptFiles {
		if d, ok := s.Doc.Data.(map[string]any); ok {
			files = append(files, extFile{ExtendScript, s.Unit, s.Name, s.Doc.Path, d})
		}
	}
	called := calledFlows(v.reg.Flows)
	for _, mn := range sortedKeysM(all) {
		if x := all[mn]; x.own != nil {
			for _, av := range asList(x.own.Raw["actions"]) {
				if fn, ok := asMap(av)["flow"].(string); ok {
					called[fn] = true
				}
			}
		}
	}
	byTarget := map[string][]*Extension{}
	var targets []string
	paths := map[*Extension]extFile{}
	for _, f := range files {
		x := v.extendsFile(f, all, called)
		if x == nil {
			continue
		}
		t := x.Target()
		if byTarget[t] == nil {
			targets = append(targets, t)
		}
		byTarget[t] = append(byTarget[t], x)
		paths[x] = f
	}
	sort.Strings(targets)
	for _, t := range targets {
		_, cyclic := OrderExtensions(byTarget[t])
		if len(cyclic) == 0 {
			continue
		}
		units := map[string]bool{}
		for _, x := range cyclic {
			units[x.Unit] = true
		}
		names := strings.Join(sortedKeysM(units), ", ")
		for _, x := range cyclic {
			f := paths[x]
			if v.skip(f.unit) {
				continue
			}
			at := "after"
			if f.raw["after"] == nil {
				at = "before"
			}
			v.rep.extra("error", f.path, at, "extends_cycle", fmt.Sprintf("the after: and before: of the extensions of %s form a cycle between %s; drop one of them (contract 0156)", t, names))
		}
	}
}

// extendsFile checks one file's extends:, after: and before: and returns its extension when the target is a model
// and an event of the file's kind (the cycle check orders those), else nil.
func (v *validator) extendsFile(f extFile, all map[string]vis, called map[string]bool) *Extension {
	skip := v.skip(f.unit)
	add := func(where, code, msg string) {
		if !skip {
			v.rep.extra("error", f.path, where, code, msg)
		}
	}
	ext, hasExt := f.raw["extends"]
	if !hasExt || ext == nil {
		for _, k := range []string{"after", "before"} {
			if f.raw[k] != nil {
				add(k, "extends_order", k+": orders an extension: it needs extends: <model>.<event> (contract 0156)")
			}
		}
		return nil
	}
	s, ok := ext.(string)
	if !ok {
		return nil // the schema reports it
	}
	if f.kind == ExtendFlow && (f.raw["on"] != nil || f.raw["schedule"] != nil) {
		add("extends", "extends_on", "extends: replaces on: and schedule:; a flow either extends another unit's event or has a trigger of its own (contract 0156)")
		return nil
	}
	if f.kind == ExtendScript && (f.raw["on"] != nil || f.raw["model"] != nil) {
		add("extends", "extends_on", "extends: replaces model: and on: (contract 0156)")
		return nil
	}
	model, event, ok := SplitExtends(s)
	if !ok {
		add("extends", "extends_target", fmt.Sprintf(`"%s" is not <model>.<event>`, s))
		return nil
	}
	x, known := all[model]
	m := v.reg.Models[model]
	if !known || m == nil {
		add("extends", "extends_target", fmt.Sprintf(`"%s" is not a model%s`, model, suggest(model, keys(all))))
		return nil
	}
	if m.IsChild {
		add("extends", "extends_target", fmt.Sprintf(`"%s" is a child table: extend its parent document's events`, model))
		return nil
	}
	events := ExtendFlowEvents
	if f.kind == ExtendScript {
		events = ExtendScriptEvents
	}
	if !contains(events, event) {
		add("extends", "extends_event", fmt.Sprintf(`"%s" is not an event a %s can extend (%s)`, event, f.kind, strings.Join(events, ", ")))
		return nil
	}
	if f.kind == ExtendFlow && (event == "submitted" || event == "cancelled") && !m.IsSubmittable {
		add("extends", "extends_event", fmt.Sprintf("model %s is not submittable, so it is never %s", model, event))
	}
	unit := v.reg.App[f.unit]
	switch {
	case x.app == f.unit:
		add("extends", "extends_own", fmt.Sprintf("%s is a model of %s itself: use on: for its own events; extends: is for another unit's models (contract 0156)", model, f.unit))
	case f.unit != SiteUnit && !unitRequires(unit)[x.app]:
		add("extends", "extends_requires", fmt.Sprintf("%s is a model of %s, which %s does not require: add %s to its manifest's requires:, modules: or optional: (contract 0156)", model, x.app, f.unit, x.app))
	}
	var after, before []string
	for _, k := range []string{"after", "before"} {
		for i, u := range asList(f.raw[k]) {
			n, ok := u.(string)
			if !ok {
				continue
			}
			w := fmt.Sprintf("%s/%d", k, i)
			switch {
			case n == f.unit:
				add(w, "extends_order", fmt.Sprintf("%s is this file's own unit: extensions of one unit run by file name", n))
			case v.reg.App[n] == nil:
				add(w, "extends_order", fmt.Sprintf(`"%s" is not a module or app%s`, n, suggest(n, keys(v.reg.App))))
			case k == "before" && contains(after, n):
				add(w, "extends_order", fmt.Sprintf("%s is in after: and before: alike", n))
			}
			if k == "after" {
				after = append(after, n)
			} else {
				before = append(before, n)
			}
		}
	}
	if f.kind == ExtendFlow && called[f.name] {
		add("extends", "extends_called", fmt.Sprintf("flow %s extends %s, so run_flow and flow actions cannot run it: an extension runs on its event only (contract 0156)", f.name, s))
	}
	return &Extension{Kind: f.kind, Unit: f.unit, Name: f.name, Model: model, Event: event, After: after, Before: before}
}
