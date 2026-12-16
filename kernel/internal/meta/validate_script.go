package meta

import (
	"fmt"
	"regexp"
	"strings"
)

// Contract 0108: sandboxed scripts. Mirrors rangka_validate.py check_scripts.

// validateScripts checks every script manifest and its code, then the call grants in system.rk.
func (v *validator) validateScripts() {
	all := v.allModels()
	roles := v.allRoleNames()
	seen := map[string]string{} // script name -> the unit that defined it first
	for _, s := range v.reg.scriptFiles {
		if v.skip(s.Unit) {
			continue
		}
		p := s.Doc.Path
		v.schemaErr("script", s.Doc)
		d, ok := s.Doc.Data.(map[string]any)
		if !ok {
			continue
		}
		if _, has := d["on"]; !has && d["extends"] == nil { // on: is required unless extends: names the event (contract 0156)
			v.rep.extra("error", p, "(root)", "schema", "'on' is a required property")
		}
		if got, ok := d["script"].(string); !ok || got != s.Name {
			v.rep.extra("error", p, "script", "name_mismatch", fmt.Sprintf(`script name "%s" must match the file name "%s"`, pyStr(d["script"]), s.Name))
		}
		if first, dup := seen[s.Name]; dup {
			v.rep.extra("error", p, "script", "script_name", fmt.Sprintf(`script "%s" is already a script of %s; script names are unique in the site (contract 0108 §2)`, s.Name, first))
		} else {
			seen[s.Name] = s.Unit
		}
		d = scriptExtendsView(d) // contract 0156: model: and on: of a valid extends:
		on, _ := d["on"].(string)
		if !contains(ScriptEvents, on) {
			continue // the schema reports it
		}
		v.scriptShape(p, s, d, on, all)
		v.scriptRunAs(p, d, on, roles)
		v.scriptLimits(p, d, on)
		v.scriptSource(s, on)
	}
	for _, f := range v.reg.strayScripts {
		v.rep.extra("error", f, "(root)", "script_source", "a script's code needs its manifest beside it: scripts/<name>.rk with the same name (contract 0108 §2)")
	}
	v.scriptGrants(roles)
}

func scriptEventModel(on string) bool { return on != ScriptAPI && on != ScriptSchedule }

// scriptShape checks the on:, model, runs, async and schedule combinations (script_on, script_model).
func (v *validator) scriptShape(p string, s *Script, d map[string]any, on string, all map[string]vis) {
	model, hasModel := d["model"].(string)
	switch {
	case scriptEventModel(on) && !hasModel:
		v.rep.extra("error", p, "on", "script_on", fmt.Sprintf("%s scripts run on a model's records: add model: (contract 0108 §2)", on))
	case !scriptEventModel(on) && d["model"] != nil:
		v.rep.extra("error", p, "model", "script_on", fmt.Sprintf("%s scripts have no model: remove model: (contract 0108 §2)", on))
	}
	if hasModel && scriptEventModel(on) {
		m := v.reg.Models[model]
		if _, ok := all[model]; !ok || m == nil {
			v.rep.extra("error", p, "model", "script_model", fmt.Sprintf(`"%s" is not a model`, model))
		} else if m.IsChild {
			v.rep.extra("error", p, "model", "script_model", fmt.Sprintf(`"%s" is a child table: a script runs on its parent document's events`, model))
		} else if (on == ScriptAfterSubmit || on == ScriptAfterCancel) && !m.IsSubmittable {
			v.rep.extra("error", p, "on", "script_on", fmt.Sprintf("model %s is not submittable, so it has no %s (contract 0108 §2)", model, on))
		}
	}
	form := contains(ScriptFormEvents, on)
	if d["runs"] != nil {
		switch {
		case form:
			if l := asList(d["runs"]); len(l) != 1 || l[0] != "form" {
				v.rep.extra("error", p, "runs", "script_on", fmt.Sprintf("%s scripts run in the form only: leave runs: out or write runs: [form] (contract 0108, form events)", on))
			}
		case on != ScriptValidate && on != ScriptBeforeSave:
			v.rep.extra("error", p, "runs", "script_on", "runs: is for validate and before_save scripts; the others run on the server only (contract 0108 §2)")
		}
	}
	v.scriptForm(p, d, on, model, hasModel && scriptEventModel(on), all)
	if d["async"] == true && !s.IsAfter() {
		v.rep.extra("error", p, "async", "script_on", "async: is for after_save, after_submit and after_cancel scripts (contract 0108 §6)")
	}
	sched, hasSched := d["schedule"].(string)
	switch {
	case on == ScriptSchedule && d["schedule"] == nil:
		v.rep.extra("error", p, "on", "script_on", "a schedule script needs schedule: (a cron like \"0 2 * * *\", contract 0108 §2)")
	case on != ScriptSchedule && d["schedule"] != nil:
		v.rep.extra("error", p, "schedule", "script_on", "schedule: is for schedule scripts (contract 0108 §2)")
	case hasSched && !CronOK(sched):
		v.rep.extra("error", p, "schedule", "script_schedule", fmt.Sprintf(`"%s" is not a cron: five fields (minute hour day month weekday) or @hourly, @daily, @weekly, @monthly, @yearly`, sched))
	}
}

// scriptForm checks the keys of form events (script_on, script_field, script_button): fields: only on form_change,
// naming fields of the model; button: required on form_button and only there, calling an api script or running one
// of the model's actions, not both.
func (v *validator) scriptForm(p string, d map[string]any, on, model string, modelOK bool, all map[string]vis) {
	if d["fields"] != nil && on != ScriptFormChange {
		v.rep.extra("error", p, "fields", "script_on", "fields: is for form_change scripts (contract 0108, form events)")
	} else if d["fields"] != nil && modelOK {
		if names := modelFieldNames(all, model); names != nil {
			for i, f := range asList(d["fields"]) {
				if n, ok := f.(string); ok && !names[n] {
					v.rep.extra("error", p, fmt.Sprintf("fields/%d", i), "script_field", fmt.Sprintf(`"%s" is not a field of %s`, n, model))
				}
			}
		}
	}
	switch {
	case on == ScriptFormButton && d["button"] == nil:
		v.rep.extra("error", p, "on", "script_on", "a form_button script needs button: {label, and call: an api script or action: an action} (contract 0108, form events)")
	case on != ScriptFormButton && d["button"] != nil:
		v.rep.extra("error", p, "button", "script_on", "button: is for form_button scripts (contract 0108, form events)")
	}
	bm := asMap(d["button"])
	if on != ScriptFormButton || bm == nil {
		return
	}
	call, hasCall := bm["call"].(string)
	action, hasAction := bm["action"].(string)
	if hasCall && hasAction {
		v.rep.extra("error", p, "button", "script_button", "a button calls an api script or runs an action, not both (contract 0108, form events)")
	}
	if hasCall {
		api := false
		for _, s := range v.reg.scriptFiles {
			if s.Name == call && s.On == ScriptAPI {
				api = true
			}
		}
		if !api {
			v.rep.extra("error", p, "button/call", "script_button", fmt.Sprintf(`"%s" is not an api script; a button calls an api script (contract 0108, form events)`, call))
		}
	}
	if hasAction && modelOK {
		if x, ok := all[model]; ok {
			found := false
			for _, a := range asList(x.m.Raw["actions"]) {
				if asMap(a)["name"] == action {
					found = true
				}
			}
			if !found {
				v.rep.extra("error", p, "button/action", "script_button", fmt.Sprintf(`"%s" is not an action of %s`, action, model))
			}
		}
	}
}

// scriptRunAs checks run_as (script_run_as): required for api and schedule, refused elsewhere, a known role
// without owner or head-office standing.
func (v *validator) scriptRunAs(p string, d map[string]any, on string, roles map[string]bool) {
	role, has := d["run_as"].(string)
	if scriptEventModel(on) {
		if d["run_as"] != nil {
			v.rep.extra("error", p, "run_as", "script_run_as", "run_as: is for api and schedule scripts; an event script runs as the person whose action triggered it (contract 0108 §4)")
		}
		return
	}
	if d["run_as"] == nil {
		v.rep.extra("error", p, "on", "script_run_as", fmt.Sprintf("%s scripts run as a role: add run_as: (contract 0108 §4)", on))
		return
	}
	if !has {
		return
	}
	if !roles[role] {
		v.rep.extra("error", p, "run_as", "script_run_as", fmt.Sprintf(`role "%s" is not a role of any module or app`, role))
		return
	}
	for _, bad := range ScriptRoleRefused {
		if v.reg.RoleInherits(role, bad) {
			v.rep.extra("error", p, "run_as", "script_run_as", fmt.Sprintf("role %s has %s standing; a script runs as a role without owner or head-office standing, members or secrets rights (contract 0108 §2)", role, bad))
			return
		}
	}
}

// scriptLimits checks that limits: only lowers the kernel limits (script_limits).
func (v *validator) scriptLimits(p string, d map[string]any, on string) {
	lm := asMap(d["limits"])
	k := ScriptKernelLimits[on]
	if n := intOf(lm["cpu_ms"]); n > k.CPUMs {
		v.rep.extra("error", p, "limits/cpu_ms", "script_limits", fmt.Sprintf("cpu_ms %d is above the kernel limit of %d for %s; a manifest may only lower it (contract 0108 §5)", n, k.CPUMs, on))
	}
	if n := intOf(lm["memory_mb"]); n > k.MemoryMB {
		v.rep.extra("error", p, "limits/memory_mb", "script_limits", fmt.Sprintf("memory_mb %d is above the kernel limit of %d for %s; a manifest may only lower it (contract 0108 §5)", n, k.MemoryMB, on))
	}
}

// scriptSource checks the code: present, within the source cap, lexically sound, defining the handler, and calling
// only what its kind may call (script_source, script_handler, script_call).
func (v *validator) scriptSource(s *Script, on string) {
	p := s.Doc.Path
	if !s.HasSource {
		v.rep.extra("error", p, "(root)", "script_source", fmt.Sprintf("script %s has no code: add scripts/%s.js beside its manifest (contract 0108 §2)", s.Name, s.Name))
		return
	}
	if len(s.Source) > ScriptMaxSource {
		v.rep.extra("error", s.JSPath, "(root)", "script_source", fmt.Sprintf("the code is %d bytes; a script is at most %d bytes (contract 0108 §5)", len(s.Source), ScriptMaxSource))
		return
	}
	if strings.IndexByte(s.Source, 0) >= 0 {
		v.rep.extra("error", s.JSPath, "(root)", "script_source", "the code holds a NUL byte")
		return
	}
	toks, lexErr := jsLex(s.Source)
	if lexErr == nil {
		lexErr = jsStatic(toks)
	}
	if lexErr != nil {
		v.rep.addAt("error", s.JSPath, lexErr.line, lexErr.col, "(syntax)", "script_source", lexErr.msg, true)
		return
	}
	if !jsHandler(toks, on) {
		v.rep.extra("error", s.JSPath, "(root)", "script_handler", fmt.Sprintf("the code defines no top-level function %s(...): the handler is named after on: (contract 0108 §2)", on))
	}
	form := s.IsForm()
	shared := s.Shared() && !form
	for _, c := range jsCalls(toks) {
		msg := ""
		switch {
		case c.obj == "form" && !contains(ScriptFormCalls, c.name):
			msg = fmt.Sprintf("form.%s is not a form call (contract 0108 §3)", c.name)
		case c.obj == "form" && form:
		case c.obj == "form":
			msg = fmt.Sprintf("form.%s runs in the form, not on the server: the server runs this script too (contract 0108 §3)", c.name)
		case !contains(ScriptCalls, c.name):
			msg = fmt.Sprintf("rk.%s is not a script call (contract 0108 §3)", c.name)
		case form && !contains(ScriptSharedCalls, c.name):
			msg = fmt.Sprintf("rk.%s runs on the server only; a form script calls only rk.get, rk.find, rk.now, rk.user, rk.org, rk.tz, rk.log and form.* (contract 0108 §3)", c.name)
		case shared && !contains(ScriptSharedCalls, c.name):
			msg = fmt.Sprintf("rk.%s runs on the server only; a runs: [form, server] script calls only rk.get, rk.find, rk.now, rk.user, rk.org, rk.tz and rk.log (contract 0108 §2)", c.name)
		case c.name == "connector" && (on == ScriptBeforeSave || on == ScriptValidate):
			msg = fmt.Sprintf("rk.connector is for after_*, api and schedule scripts; %s scripts run inside the save (contract 0108 §3)", on)
		}
		if msg != "" {
			v.rep.addAt("error", s.JSPath, c.line, c.col, "(code)", "script_call", msg, true)
		}
	}
}

// scriptGrants checks system.rk scripts.grants (script_grant): known roles, and api scripts in call.
func (v *validator) scriptGrants(roles map[string]bool) {
	if v.reg.Site == nil || v.reg.Site.Docs["system.rk"] == nil {
		return
	}
	p := v.reg.Site.Docs["system.rk"].Path
	apis := map[string]bool{}
	for _, s := range v.reg.scriptFiles {
		if s.On == ScriptAPI {
			apis[s.Name] = true
		}
	}
	for i, g := range asList(asMap(v.reg.Site.System["scripts"])["grants"]) {
		gm := asMap(g)
		at := fmt.Sprintf("scripts/grants/%d", i)
		if role, ok := gm["role"].(string); ok && !roles[role] {
			v.rep.extra("error", p, at+"/role", "script_grant", fmt.Sprintf(`role "%s" is not a role of any module or app`, role))
		}
		for j, c := range asList(gm["call"]) {
			if name, ok := c.(string); ok && !apis[name] {
				v.rep.extra("error", p, fmt.Sprintf("%s/call/%d", at, j), "script_grant", fmt.Sprintf(`"%s" is not an api script; call grants name api scripts (contract 0108 §3)`, name))
			}
		}
	}
}

var cronPart = regexp.MustCompile(`^[0-9]+$`)

var cronMacros = map[string]bool{"@hourly": true, "@daily": true, "@weekly": true, "@monthly": true, "@yearly": true}

// CronOK reports a 5-field cron (minute hour day month weekday) with lists, ranges and steps, or a macro: the
// syntax of flow schedules, a little stricter (plain digits only).
func CronOK(spec string) bool {
	s := strings.TrimSpace(spec)
	if cronMacros[s] {
		return true
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return false
	}
	ranges := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, field := range f {
		for _, part := range strings.Split(field, ",") {
			base := part
			if b, step, ok := strings.Cut(part, "/"); ok {
				if !cronPart.MatchString(step) || atoi(step) <= 0 {
					return false
				}
				base = b
			}
			lo, hi := ranges[i][0], ranges[i][1]
			a, b := lo, hi
			switch {
			case base == "*":
			case strings.Contains(base, "-"):
				x, y, _ := strings.Cut(base, "-")
				if !cronPart.MatchString(x) || !cronPart.MatchString(y) {
					return false
				}
				a, b = atoi(x), atoi(y)
			default:
				if !cronPart.MatchString(base) {
					return false
				}
				a, b = atoi(base), atoi(base)
			}
			if a < lo || b > hi || a > b {
				return false
			}
		}
	}
	return true
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
		if n > 1<<20 {
			return 1 << 20
		}
	}
	return n
}
