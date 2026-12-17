package meta

import (
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/bundle"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/theme"
)

// Pass 3 of rangka_validate.py (v0.1): flows, roles, connectors, the site and company overlays. The order
// and messages follow validate_more() so the output stays byte-identical.

var flowEvents = []string{"created", "updated", "submitted", "cancelled", "deleted", "transitioned", "changed", "date"}

func (v *validator) schemaErr(kind string, d *rk.Doc) {
	for _, e := range v.schemaErrors(kind, d, true) {
		v.rep.extra("error", d.Path, e.PathString(), "schema", truncMsg(e.Message))
	}
}

func (v *validator) parens(p, where string, x any) {
	s, ok := x.(string)
	if !ok {
		return
	}
	if strings.Count(s, "(") != strings.Count(s, ")") {
		v.rep.extra("error", p, where, "cel_syntax", fmt.Sprintf("unbalanced parentheses in `%s`", s))
		return
	}
	methods(v.rep.extra, p, where, s)
}

// allModels is every model as other files see it: with the fields of its company overlay appended
// (merge_overlay in rangka_validate.py), so links, dashboards, flows and other overlays can use x_ fields.
func (v *validator) allModels() map[string]vis {
	all := map[string]vis{}
	for _, a := range v.reg.Apps {
		for _, mn := range a.Models {
			own := v.reg.Models[mn]
			all[mn] = vis{a.Name, v.withOverlayFields(own, mn), own}
		}
	}
	return all
}

func (v *validator) withOverlayFields(m *Model, name string) *Model {
	d := v.reg.Overlays[name]
	if d == nil || v.reg.Site == nil {
		return m
	}
	o, ok := d.Data.(map[string]any)
	if !ok || o["model"] != name {
		return m
	}
	names := map[string]bool{}
	for _, f := range asList(m.Raw["fields"]) {
		if fm, ok := f.(map[string]any); ok {
			names[pyStr(fm["name"])] = true
			if fm["name"] == nil {
				names["None"] = true
			}
		}
	}
	var extra []any
	for _, f := range asList(o["fields"]) {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		if _, has := fm["name"]; has && !names[pyStr(fm["name"])] {
			extra = append(extra, fm)
		}
	}
	if len(extra) == 0 {
		return m
	}
	raw := map[string]any{}
	for k, x := range m.Raw {
		raw[k] = x
	}
	raw["fields"] = append(append([]any{}, asList(m.Raw["fields"])...), extra...)
	cp := *m
	cp.Raw, cp.byName = raw, indexFields(cp.Fields)
	return &cp
}

func (v *validator) more() {
	all := v.allModels()
	conns := v.reg.Connectors
	v.moduleNotices(all)               // contract 0066 §1.1
	v.limitScopes(all)                 // contract 0057 §5
	called := calledFlows(v.reg.Flows) // contract 0117 §4: a flow only run_flow runs needs no on: or schedule:
	for _, x := range all {            // nor one a flow action runs (contract 0139 §5)
		if x.own != nil {
			for _, av := range asList(x.own.Raw["actions"]) {
				if fn, ok := asMap(av)["flow"].(string); ok {
					called[fn] = true
				}
			}
		}
	}
	for _, fn := range sortedKeysM(v.reg.Flows) {
		f := v.reg.Flows[fn]
		if v.skip(f.App) {
			continue
		}
		p := f.Doc.Path
		v.schemaErr("flow", f.Doc)
		if got, ok := f.Raw["name"].(string); !ok || got != fn {
			v.rep.extra("error", p, "name", "name_mismatch", fmt.Sprintf(`flow name "%s" must match the file name "%s"`, pyStr(f.Raw["name"]), fn))
		}
		if !truthy(f.Raw["on"]) && !truthy(f.Raw["schedule"]) && f.Raw["extends"] == nil && !called[fn] { // extends: contract 0156
			v.rep.extra("warn", p, "(root)", "never_runs", "a flow needs on: (an event) or schedule: (cron)")
		}
		v.conditionalAs(p, f.Raw["steps"])
		if on, ok := f.Raw["on"].(string); ok && strings.Contains(on, ".") {
			head, ev, _ := strings.Cut(on, ".")
			if _, isModel := all[head]; isModel {
				if !contains(flowEvents, ev) {
					v.rep.extra("error", p, "on", "unknown_event", fmt.Sprintf(`"%s" is not an event of model %s (%s)`, ev, head, strings.Join(flowEvents, ", ")))
				}
			} else if len(conns) > 0 {
				if c := conns[head]; c == nil {
					v.rep.extra("error", p, "on", "unknown_connector", fmt.Sprintf(`"%s" is not a connector%s`, head, suggest(head, keys(conns))))
				} else if !contains(namesOf(asMap(c.Data)["triggers"]), ev) {
					v.rep.extra("error", p, "on", "unknown_trigger", fmt.Sprintf(`connector %s has no trigger "%s"`, head, ev))
				} else if pollWithoutAction(asMap(c.Data), ev) {
					v.rep.extra("warn", p, "on", "poll_action_missing", fmt.Sprintf(`poll trigger %s names no action to send: the kernel does not poll it, so this flow never runs (contract 0002 §A.1)`, on))
				}
			}
		}
		v.flowTrigger(p, f.Raw, all) // contract 0116 §1, §3
		v.parens(p, "if", f.Raw["if"])
		v.flowOn = f.On // on:, or a valid extends: (contract 0156)
		v.steps(p, "steps", f.Raw["steps"], all)
		v.flowOn = ""
		v.flowNotices(p, f, all) // contract 0066 §1.2, §6
	}
	v.actionFlows(all)   // contract 0139 §5
	v.virtualModels(all) // contract 0157 §6
	v.imports(all, false)
	for _, a := range v.reg.Apps {
		if v.skip(a.Name) {
			continue
		}
		for _, rn := range a.Roles {
			d := v.reg.Docs[a.Prefix+"/roles/"+rn+".rk"]
			if d == nil {
				continue
			}
			v.schemaErr("role", d)
			if got, ok := asMap(d.Data)["name"].(string); !ok || got != rn {
				v.rep.extra("error", d.Path, "name", "name_mismatch", fmt.Sprintf(`role name "%s" must match the file name "%s"`, pyStr(asMap(d.Data)["name"]), rn))
			}
			if rn == MemberRole {
				v.rep.extra("error", d.Path, "name", "reserved_role", fmt.Sprintf(`"%s" is the pseudo-role the kernel gives every member (contract 0074); name the role file otherwise`, rn))
			}
			v.scopeFields(d, all)
		}
	}
	v.checkMemberRecord(all)
	for _, cn := range sortedKeysM(conns) {
		d := conns[cn]
		v.schemaErr("connector", d)
		if got, ok := asMap(d.Data)["name"].(string); !ok || got != cn {
			v.rep.extra("error", d.Path, "name", "name_mismatch", fmt.Sprintf(`connector name "%s" must match the directory name "%s"`, pyStr(asMap(d.Data)["name"]), cn))
		}
		if c := asMap(d.Data); !strings.HasPrefix(cn, "x_") && c != nil && !truthy(c["summary"]) {
			v.rep.extra("warn", d.Path, "(root)", "catalogue_summary_missing", fmt.Sprintf(`connector "%s" has no summary: add one sentence in plain words for the catalogue (contract 0036)`, cn))
		}
		if c := asMap(d.Data); c != nil {
			v.companyConnector(cn, d, c, all)
			v.hostConnector(cn, d, c)
			v.certification(cn, d, c)
			v.environments(d, c)
			v.secretHosts(d, c)
			v.pathSecrets(d, c) // contract 0161
			v.bodySecrets(d, c) // contract 0163
			v.oauthGrants(d, c)
			v.accountHosts(cn, d, c)
			v.consent(cn, d, c)
			v.pollTriggers(d, c)
			v.mail(d, c)
			v.requestBodies(cn, d, c)
			v.transports(d, c)
			v.dbBus(cn, d, c)
			v.deviceTriggers(d, c) // contract 0138 §1
		}
	}
	if v.reg.Site != nil {
		v.site(all)
		v.imports(all, true)
		v.overlays(all)
		v.appOverlays()
	}
}

// memberOwned are the member record's kernel-owned fields (contract 0056 §1): the kernel writes them.
var memberOwned = []string{"email", "role", "outlets", "access", "account_id"}

// checkMemberRecord applies to a model named user that has an account_id field (contract 0056 §1, §5): its
// kernel-owned fields must be read_only, and phone and email must be hidden from every role except owner and
// head_office.
func (v *validator) checkMemberRecord(all map[string]vis) {
	u, ok := all["user"]
	if !ok || u.m.Field("account_id") == nil {
		return
	}
	p := u.m.Doc.Path
	for _, name := range memberOwned {
		if f := u.m.Field(name); f != nil && f.Raw["read_only"] != true {
			v.rep.extra("error", p, "user/"+name, "member_field_writable", "kernel-owned field must be read_only")
		}
	}
	for _, name := range []string{"phone", "email"} {
		f := u.m.Field(name)
		if f == nil {
			continue
		}
		hidden := StrList(f.Raw["hidden_for"])
		for _, role := range sortedKeysM(v.reg.Roles) {
			if role != "owner" && role != "head_office" && !contains(hidden, role) {
				v.rep.extra("warn", p, "user/"+name, "contact_field_visible", fmt.Sprintf(`role "%s" is not in hidden_for`, role))
			}
		}
	}
}

// scopeFields reports scope fields (role key scope.field, a name or a list) that no model has: an error when none of
// the role's fields exists, else a warning.
func (v *validator) scopeFields(d *rk.Doc, all map[string]vis) {
	sc, ok := asMap(d.Data)["scope"].(map[string]any)
	if !ok {
		return
	}
	known := map[string]bool{}
	for _, x := range all {
		for _, f := range asList(x.m.Raw["fields"]) {
			if n, ok := asMap(f)["name"].(string); ok {
				known[n] = true
			}
		}
	}
	// A list may name fields that only an optional module has (outlet_staff's from_outlet/to_outlet when stock is
	// not installed): those narrow nothing, so they are a warning; a scope none of whose fields exists is an error.
	fields, level := scopeFields(sc["field"]), "error"
	for _, f := range fields {
		if known[f] {
			level = "warn"
		}
	}
	for _, f := range fields {
		if !known[f] {
			v.rep.extra(level, d.Path, "scope/field", "unknown_scope_field", fmt.Sprintf(`scope field "%s" is not a field of any installed model`, f))
		}
	}
}

func truthy(x any) bool {
	switch t := x.(type) {
	case nil:
		return false
	case string:
		return t != ""
	case bool:
		return t
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	}
	return true
}

func namesOf(l any) []string {
	var out []string
	for _, x := range asList(l) {
		out = append(out, pyStr(asMap(x)["name"]))
	}
	return out
}

func (v *validator) steps(p, at string, steps any, all map[string]vis) {
	list, ok := steps.([]any)
	if !ok {
		return
	}
	conns := v.reg.Connectors
	for i, sv := range list {
		st, ok := sv.(map[string]any)
		if !ok {
			continue
		}
		w := fmt.Sprintf("%s/%d", at, i)
		for _, k := range []string{"find", "find_all", "create"} {
			mn, ok := st[k].(string)
			if !ok {
				continue
			}
			x, exists := all[mn]
			if exists && k == "create" && isVirtual(all, mn) { // contract 0157 §5
				v.rep.extra("error", p, w+"/create", "virtual_write", virtualWriteMsg(mn, "a flow cannot create its records"))
			}
			if !exists {
				v.rep.extra("error", p, w+"/"+k, "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
			} else if set, ok := st["set"].(map[string]any); ok {
				known := union(fieldNames(x.m), SystemFields)
				for _, fk := range sortedKeys(set) {
					if !known[fk] {
						v.rep.extra("error", p, w+"/set/"+fk, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, fk, mn))
					}
				}
			}
		}
		if tr, ok := st["transition"].(map[string]any); ok {
			v.transitionStep(p, w+"/transition", tr, all)
		}
		if call, ok := st["call"].(string); ok && strings.Contains(call, ".") && len(conns) > 0 {
			cn, act, _ := strings.Cut(call, ".")
			if c := conns[cn]; c == nil {
				v.rep.extra("error", p, w+"/call", "unknown_connector", fmt.Sprintf(`"%s" is not a connector%s`, cn, suggest(cn, keys(conns))))
			} else if !contains(namesOf(asMap(c.Data)["actions"]), act) {
				v.rep.extra("error", p, w+"/call", "unknown_action", fmt.Sprintf(`connector %s has no action "%s"`, cn, act))
			}
		}
		if _, ok := st["call"]; ok {
			v.callAnswer(p, w, at, st, list[i+1:]) // contract 0139 §1
		}
		v.mappingStep(p, w, st) // contract 0081 §3
		if rf, ok := st["run_flow"].(string); ok {
			v.runFlowStep(p, w+"/run_flow", rf)
		}
		for _, k := range []string{"where", "if", "for_each", "from"} {
			v.parens(p, w+"/"+k, st[k])
		}
		if ap, ok := st["approve"].(map[string]any); ok {
			v.parens(p, w+"/approve/when", ap["when"])
		}
		if set, ok := st["set"].(map[string]any); ok {
			for _, fk := range sortedKeys(set) {
				v.parens(p, w+"/set/"+fk, set[fk])
			}
		}
		if vals, ok := st["values"].(map[string]any); ok { // an emit step (contract 0092 §6)
			for _, fk := range sortedKeys(vals) {
				v.parens(p, w+"/values/"+fk, vals[fk])
			}
		}
		for _, k := range []string{"with", "return"} { // run_flow and return steps (contract 0117 §4, §5)
			if m, ok := st[k].(map[string]any); ok {
				for _, fk := range sortedKeys(m) {
					v.parens(p, w+"/"+k+"/"+fk, m[fk])
				}
			} else if k == "return" {
				v.parens(p, w+"/return", st[k])
			}
		}
		if fx, ok := st["fx_rate"].(map[string]any); ok { // contract 0159 §4
			for _, fk := range sortedKeys(fx) {
				v.parens(p, w+"/fx_rate/"+fk, fx[fk])
			}
		}
		for _, k := range []string{"then", "else", "do", "on_fail"} {
			v.steps(p, w+"/"+k, st[k], all)
		}
		if do, ok := st["do"].([]any); ok {
			v.noPause(p, w+"/do", do)
		}
	}
}

// answerAtRe is where a call with answer: may wait (contract 0139 §2): the top level, or directly in the do: of a
// top-level for_each
var answerAtRe = regexp.MustCompile(`^steps(/[0-9]+/do)?$`)

// callAnswer checks a call step's answer:, on_fail: and timeout: (contract 0139 §1): on_fail and timeout go with
// answer, answer not with as: and never event; an answered call only at the top level of a flow or directly in the
// do: of a top-level for_each; the action declares output:; on_fail steps never pause.
func (v *validator) callAnswer(p, w, at string, st map[string]any, after []any) {
	ans, hasAns := st["answer"]
	if !hasAns {
		for _, k := range []string{"on_fail", "timeout"} {
			if _, has := st[k]; has {
				v.rep.extra("error", p, w+"/"+k, "call_answer_keys", fmt.Sprintf("%s goes with answer: (contract 0139 §1)", k))
			}
		}
		return
	}
	if _, has := st["as"]; has {
		v.rep.extra("error", p, w+"/as", "call_answer_keys", "as: holds a queued call; a call with answer: keeps the answer in its answer variable, so not both (contract 0139 §1)")
	}
	if ans == "event" {
		v.rep.extra("error", p, w+"/answer", "call_answer_keys", "answer: cannot be event, the run's trigger (contract 0139 §1)")
	}
	if !answerAtRe.MatchString(at) {
		v.rep.extra("error", p, w+"/answer", "call_answer_nested", "a call with answer: is allowed only at the top level of a flow or directly in the do: of a top-level for_each: the run goes on from the next step there, in a new transaction (contract 0139 §2)")
	}
	if call, ok := st["call"].(string); ok && strings.Contains(call, ".") {
		cn, act, _ := strings.Cut(call, ".")
		if c := v.reg.Connectors[cn]; c != nil {
			for _, x := range asList(asMap(c.Data)["actions"]) {
				a := asMap(x)
				if pyStr(a["name"]) != act {
					continue
				}
				if out := asMap(a["output"]); len(out) == 0 {
					v.rep.extra("error", p, w+"/answer", "call_answer_output", fmt.Sprintf("connector %s action %s declares no output:; answer: holds only the fields an action declares (contract 0139 §3)", cn, act))
				} else if name, ok := ans.(string); ok && name != "" {
					v.answerFields(p, w, name, cn, act, sortedKeys(out), st, after)
				}
			}
		}
	}
	v.onFailPause(p, w+"/on_fail", st["on_fail"])
}

// answerFields checks the fields steps read from an answer variable against the action's declared output: (contract
// 0139 §3, call_answer_field): in on_fail the variable holds only error; in the steps after the call in its list,
// only the declared fields, until a step binds the name again (as:, answer:). Quoted text is skipped.
func (v *validator) answerFields(p, w, name, cn, act string, declared []string, st map[string]any, after []any) {
	re := regexp.MustCompile(`'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"|(^|[^A-Za-z0-9_.])` + regexp.QuoteMeta(name) + `\.([A-Za-z_][A-Za-z0-9_]*)`)
	check := func(at string, x any, allowed []string, why func(f string) string) {
		walkStringsAt(at, x, func(where, s string) {
			seen := map[string]bool{}
			for _, m := range re.FindAllStringSubmatch(s, -1) {
				f := m[2]
				if f == "" || seen[f] || contains(allowed, f) {
					continue
				}
				seen[f] = true
				v.rep.extra("error", p, where, "call_answer_field", why(f))
			}
		})
	}
	check(w+"/on_fail", st["on_fail"], []string{"error"}, func(f string) string {
		return fmt.Sprintf("%s.%s: in on_fail %s holds only error (code, message, status) (contract 0139 §4)", name, f, name)
	})
	base := w[:strings.LastIndex(w, "/")]
	idx, _ := strconv.Atoi(w[strings.LastIndex(w, "/")+1:])
	for j, sv := range after {
		if s, ok := sv.(map[string]any); ok && (s["as"] == name || s["answer"] == name) {
			break
		}
		check(fmt.Sprintf("%s/%d", base, idx+1+j), sv, declared, func(f string) string {
			return fmt.Sprintf("%s.%s: connector %s action %s declares no output field %s (declared: %s); answer: holds only the declared fields (contract 0139 §3)", name, f, cn, act, f, strings.Join(declared, ", "))
		})
	}
}

// walkStringsAt calls fn with every string in x and its path under at (map keys sorted, list items in order).
func walkStringsAt(at string, x any, fn func(where, s string)) {
	switch t := x.(type) {
	case string:
		fn(at, t)
	case map[string]any:
		for _, k := range sortedKeys(t) {
			walkStringsAt(at+"/"+k, t[k], fn)
		}
	case []any:
		for i, y := range t {
			walkStringsAt(fmt.Sprintf("%s/%d", at, i), y, fn)
		}
	}
}

// onFailPause reports wait and approve steps under a call's on_fail: (contract 0139 §4): those steps run in the
// resumed transaction and end the run, so nothing in them can pause. Answered calls there are steps' own
// call_answer_nested, and a for_each's do: is noPause's.
func (v *validator) onFailPause(p, at string, steps any) {
	for i, sv := range asList(steps) {
		st, ok := sv.(map[string]any)
		if !ok {
			continue
		}
		w := fmt.Sprintf("%s/%d", at, i)
		for _, k := range []string{"wait", "approve"} {
			if _, has := st[k]; has {
				v.rep.extra("error", p, w, "call_answer_nested", fmt.Sprintf("%s is not allowed in on_fail: those steps end the run (contract 0139 §4)", k))
			}
		}
		for _, k := range []string{"then", "else", "on_fail"} {
			v.onFailPause(p, w+"/"+k, st[k])
		}
	}
}

// answered reports a call step with answer: (contract 0139): the run pauses there as at a wait.
func answered(st map[string]any) bool {
	_, isCall := st["call"]
	_, hasAns := st["answer"]
	return isCall && hasAns
}

// transitionStep checks a flow's transition: step (contract 0107 §5): the model has a workflow and the transition is
// an auto one, or some auto transition goes to the state.
func (v *validator) transitionStep(p, at string, tr map[string]any, all map[string]vis) {
	v.parens(p, at+"/name", tr["name"])
	mn, _ := tr["model"].(string)
	x, exists := all[mn]
	if !exists {
		if mn != "" {
			v.rep.extra("error", p, at+"/model", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
		}
		return
	}
	w := x.m.Workflow
	if w == nil {
		v.rep.extra("error", p, at+"/model", "workflow_step_unknown", fmt.Sprintf(`"%s" has no workflow`, mn))
		return
	}
	if name, ok := tr["transition"].(string); ok {
		t := w.Transition(name)
		if t == nil {
			v.rep.extra("error", p, at+"/transition", "workflow_step_unknown", fmt.Sprintf(`"%s" is not a transition of %s`, name, mn))
		} else if !t.Auto {
			v.rep.extra("error", p, at+"/transition", "workflow_step_not_auto", fmt.Sprintf(`"%s" is not auto: true; a flow can only run auto transitions (contract 0107 §5)`, name))
		}
	}
	if to, ok := tr["to"].(string); ok {
		found := false
		for _, t := range w.Transitions {
			found = found || (t.Auto && t.To == to)
		}
		if !found {
			v.rep.extra("error", p, at+"/to", "workflow_step_unknown", fmt.Sprintf(`no auto transition of %s goes to "%s"`, mn, to))
		}
	}
}

// runFlowStep checks a flow's run_flow: step (contract 0117 §4): the flow exists, has no on: and no idempotency:, and
// never waits or asks for approval, itself or through a flow it runs.
func (v *validator) runFlowStep(p, at, name string) {
	f := v.reg.Flows[name]
	if f == nil {
		v.rep.extra("error", p, at, "run_flow_unknown", fmt.Sprintf(`"%s" is not a flow%s`, name, suggest(name, keys(v.reg.Flows))))
		return
	}
	if on, ok := f.Raw["on"].(string); ok && on != "" {
		v.rep.extra("error", p, at, "run_flow_event", fmt.Sprintf("flow %s starts on %s; run_flow runs only flows without on:, so an event a flow wrote is never taken for one the kernel or a connector saw (contract 0117 §4)", name, on))
	}
	if truthy(f.Raw["idempotency"]) {
		v.rep.extra("error", p, at, "run_flow_idempotency", fmt.Sprintf("flow %s has idempotency:, so run_flow cannot run it: only the flow a run started claims a key (contract 0117 §4)", name))
	}
	if flowPauses(v.reg.Flows, name, map[string]bool{}) {
		v.rep.extra("error", p, at, "run_flow_pause", fmt.Sprintf("flow %s waits, asks for approval or waits for a call's answer (itself or through a flow it runs), so run_flow cannot run it: a sub-flow runs in its caller's transaction (contract 0117 §4, 0139 §2)", name))
	}
}

// flowPauses reports whether flow name has a wait or approve step anywhere, or runs a flow that has (seen stops a
// flow that runs itself).
func flowPauses(flows map[string]*Flow, name string, seen map[string]bool) bool {
	f := flows[name]
	if f == nil || seen[name] {
		return false
	}
	seen[name] = true
	return stepsPause(f.Raw["steps"], flows, seen)
}

func stepsPause(steps any, flows map[string]*Flow, seen map[string]bool) bool {
	for _, sv := range asList(steps) {
		st, ok := sv.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range []string{"wait", "approve"} {
			if _, has := st[k]; has {
				return true
			}
		}
		if answered(st) {
			return true
		}
		for _, k := range []string{"then", "else", "do", "on_fail"} {
			if stepsPause(st[k], flows, seen) {
				return true
			}
		}
		if rf, ok := st["run_flow"].(string); ok && flowPauses(flows, rf, seen) {
			return true
		}
	}
	return false
}

// calledFlows is the set of flows some flow's run_flow: step names, nested steps included.
func calledFlows(flows map[string]*Flow) map[string]bool {
	out := map[string]bool{}
	var walk func(steps any)
	walk = func(steps any) {
		for _, sv := range asList(steps) {
			st, ok := sv.(map[string]any)
			if !ok {
				continue
			}
			if rf, ok := st["run_flow"].(string); ok {
				out[rf] = true
			}
			for _, k := range []string{"then", "else", "do", "on_fail"} {
				walk(st[k])
			}
		}
	}
	for _, f := range flows {
		walk(f.Raw["steps"])
	}
	return out
}

// noPause reports wait and approve steps anywhere under a for_each's do: (contract 0031): the loop runs in one
// transaction, so the kernel refuses them when the flow runs.
func (v *validator) noPause(p, at string, steps []any) {
	for i, sv := range steps {
		st, ok := sv.(map[string]any)
		if !ok {
			continue
		}
		w := fmt.Sprintf("%s/%d", at, i)
		for _, k := range []string{"wait", "approve"} {
			if _, has := st[k]; has {
				v.rep.extra("error", p, w, "for_each_pause", fmt.Sprintf("%s is not allowed inside for_each (the loop runs in one transaction)", k))
			}
		}
		for _, k := range []string{"then", "else", "do", "on_fail"} {
			if sub, ok := st[k].([]any); ok {
				v.noPause(p, w+"/"+k, sub)
			}
		}
	}
}

// templateExists looks for rangka-os/templates/<kind>/<name>.rk (true when the templates dir is unknown).
func templateExists(kind, name string, dir string) bool {
	if dir == "" {
		return true
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return true
	}
	for _, n := range []string{name, strings.ReplaceAll(name, "_", "-"), strings.ReplaceAll(name, "-", "_")} {
		if _, err := os.Stat(filepath.Join(dir, kind, n+".rk")); err == nil {
			return true
		}
	}
	return false
}

// TemplatesDir finds rangka-os/templates from an apps dir (workspace layout), or "".
func TemplatesDir(appsDir string) string {
	if env := os.Getenv("RANGKA_TEMPLATES"); env != "" {
		return env
	}
	abs, _ := filepath.Abs(appsDir)
	for d := abs; d != filepath.Dir(d); d = filepath.Dir(d) {
		if st, err := os.Stat(filepath.Join(d, "rangka-os", "templates")); err == nil && st.IsDir() {
			return filepath.Join(d, "rangka-os", "templates")
		}
	}
	return bundle.Dir("templates") // installed binary: the templates it carries
}

func planApps(features map[string]any, plan string) []string {
	plans := map[string]map[string]any{}
	for _, x := range asList(features["plans"]) {
		if pm := asMap(x); pm != nil {
			plans[pyStr(pm["name"])] = pm
		}
	}
	var apps []string
	seen := map[string]bool{}
	name := plan
	for depth := 0; name != "" && plans[name] != nil && depth < 10 && !seen[name]; depth++ {
		seen[name] = true
		for _, a := range strList(plans[name]["apps"]) {
			if !contains(apps, a) {
				apps = append(apps, a)
			}
		}
		name, _ = plans[name]["extends"].(string)
	}
	return apps
}

func isSite(a *App) bool { return a != nil && a.Kind == KindSite }

func (v *validator) site(all map[string]vis) {
	s := v.reg.Site
	for _, key := range sortedKeysM(s.Docs) {
		d := s.Docs[key]
		kind := d.Kind()
		if kind == "" {
			if strings.Contains(key, "/") {
				kind = strings.TrimSuffix(strings.SplitN(key, "/", 2)[0], "s")
			} else {
				kind = strings.TrimSuffix(key, ".rk")
			}
		}
		if v.S.Has(kind) {
			v.schemaErr(kind, d)
		}
		if kind == "theme" || kind == "layout" || kind == "dashboard" {
			stem := strings.TrimSuffix(strings.SplitN(key, "/", 2)[1], ".rk")
			if got, ok := asMap(d.Data)["name"].(string); !ok || got != stem {
				v.rep.extra("error", d.Path, "name", "name_mismatch", fmt.Sprintf(`%s name "%s" must match the file name "%s"`, kind, pyStr(asMap(d.Data)["name"]), stem))
			}
		}
	}
	v.connectorAuth()
	v.authUpstream()
	v.twoFactorRoles()
	v.notifyEmail()
	v.oauthApps()
	v.filesUnreadKeys()
	v.mapsSettings()
	v.webhooks(all)
	apps := v.reg.App
	var appNames []string // apps and 0.4 units: what plans and config.apps name
	for _, a := range v.reg.Apps {
		if a.IsApp() {
			appNames = append(appNames, a.Name)
		}
	}
	isApp := func(n string) bool { return apps[n] != nil && apps[n].IsApp() }
	plans := map[string]bool{}
	var planNames []string
	feat := s.Docs["features.rk"]
	if feat != nil {
		for _, x := range asList(s.Features["plans"]) {
			if pm := asMap(x); pm != nil {
				plans[pyStr(pm["name"])] = true
				planNames = append(planNames, pyStr(pm["name"]))
			}
		}
		for i, x := range asList(s.Features["plans"]) {
			for j, a := range asList(asMap(x)["apps"]) {
				as := pyStr(a)
				if v.detached(as) {
					v.rep.extra("error", feat.Path, fmt.Sprintf("plans/%d/apps/%d", i, j), "unknown_app", detachedNamedMsg(as))
				} else if !isApp(as) {
					v.rep.extra("error", feat.Path, fmt.Sprintf("plans/%d/apps/%d", i, j), "unknown_app", fmt.Sprintf(`"%s" is not an app in %s%s`, as, v.reg.AppsDir, suggest(as, appNames)))
				}
			}
		}
		var modNames []string
		for _, a := range v.reg.Apps {
			if a.Kind == KindModule {
				modNames = append(modNames, a.Name)
			}
		}
		for i, x := range asList(s.Features["plans"]) {
			for j, m := range asList(asMap(x)["modules"]) {
				if ms := pyStr(m); v.detached(ms) {
					v.rep.extra("error", feat.Path, fmt.Sprintf("plans/%d/modules/%d", i, j), "unknown_module", detachedNamedMsg(ms))
				} else if !contains(modNames, ms) {
					v.rep.extra("error", feat.Path, fmt.Sprintf("plans/%d/modules/%d", i, j), "unknown_module", fmt.Sprintf(`"%s" is not a module%s`, ms, suggest(ms, modNames)))
				}
			}
		}
		for i, x := range asList(s.Features["plans"]) {
			if ext, ok := asMap(x)["extends"].(string); ok && ext != "" && !plans[ext] {
				v.rep.extra("error", feat.Path, fmt.Sprintf("plans/%d/extends", i), "unknown_plan", fmt.Sprintf(`plan "%s" does not exist`, ext))
			}
		}
	}
	installed := map[string]bool{}
	for a, u := range apps {
		if !u.Detached { // never installed (contract 0004 §7)
			installed[a] = true
		}
	}
	closure := func(names []string) map[string]bool {
		out := map[string]bool{}
		for _, n := range v.reg.Closure(names) {
			if !apps[n].Detached { // never installed (contract 0004 §7)
				out[n] = true
			}
		}
		return out
	}
	tdir := TemplatesDir(v.reg.AppsDir)
	if cfg := s.Docs["config.rk"]; cfg != nil {
		c := s.Config
		plan, _ := c["plan"].(string)
		var allowed []string
		// A plan limits apps only when it (or a plan it extends) lists apps or modules: one that lists neither
		// allows every app, as it allows every module (planModules, contract 0032 §6).
		hasAllowed := plan != "" && plans[plan] && v.reg.planModules(s.Features, plan) != nil
		if hasAllowed {
			allowed = planApps(s.Features, plan)
		}
		if plan != "" && feat != nil && !plans[plan] {
			v.rep.extra("error", cfg.Path, "plan", "unknown_plan", fmt.Sprintf(`plan "%s" is not in features.rk%s`, plan, suggest(plan, planNames)))
		}
		list, listedApps := c["apps"].([]any)
		cfgMods := configModules(c, cfg)
		composed := cfgMods != nil
		var chosen []string // config.apps that are apps, then config.modules that are modules
		if listedApps {
			var listed []string
			for _, x := range list {
				listed = append(listed, pyStr(x))
				if isApp(pyStr(x)) {
					chosen = append(chosen, pyStr(x))
				}
			}
			for i, a := range listed {
				if v.detached(a) {
					v.rep.extra("error", cfg.Path, fmt.Sprintf("apps/%d", i), "unknown_app", detachedNamedMsg(a))
					continue
				}
				if !isApp(a) {
					v.rep.extra("error", cfg.Path, fmt.Sprintf("apps/%d", i), "unknown_app", fmt.Sprintf(`"%s" is not an app in %s%s`, a, v.reg.AppsDir, suggest(a, appNames)))
					continue
				}
				if hasAllowed && !contains(allowed, a) {
					v.rep.extra("error", cfg.Path, fmt.Sprintf("apps/%d", i), "app_not_in_plan", fmt.Sprintf(`plan "%s" does not include "%s" (it allows %s)`, plan, a, strings.Join(allowed, ", ")))
				}
				for _, dep := range orderedKeys(apps[a], "requires") {
					if apps[a].Kind != KindLegacy {
						break // modules come with the app (contract 0001)
					}
					if apps[dep] != nil && apps[dep].Kind == KindLegacy && !contains(listed, dep) {
						v.rep.extra("error", cfg.Path, fmt.Sprintf("apps/%d", i), "missing_dependency", fmt.Sprintf(`"%s" requires "%s"; add it to apps`, a, dep))
					}
				}
			}
		}
		if composed {
			planFor := ""
			if hasAllowed {
				planFor = plan
			}
			chosen = append(chosen, v.configModules(cfg.Path, asMap(c["modules"]), cfgMods, planFor)...)
		}
		if listedApps || composed { // either key replaces the plan's apps as the fallback (contract 0032)
			installed = closure(chosen)
			installed[SiteUnit] = installed[SiteUnit] || isSite(apps[SiteUnit])
		} else if hasAllowed {
			var valid []string
			for _, a := range allowed {
				if isApp(a) {
					valid = append(valid, a)
				}
			}
			installed = closure(valid)
			installed[SiteUnit] = installed[SiteUnit] || isSite(apps[SiteUnit])
		}
		// Every site, not only one that names modules: an overlay or company model on a model the site does not
		// install has no table to land on. With no apps, modules or limiting plan, everything is installed.
		v.uninstalledModels(all, installed)
		if conns := v.reg.Connectors; len(conns) > 0 {
			for i, x := range asList(c["connectors"]) {
				if cn, ok := x.(string); ok && conns[cn] == nil {
					v.rep.extra("error", cfg.Path, fmt.Sprintf("connectors/%d", i), "unknown_connector", fmt.Sprintf(`"%s" is not a connector%s`, cn, suggest(cn, keys(conns))))
				}
			}
		}
		if th, _ := c["theme"].(string); th != "" && s.Themes[th] == nil && !templateExists("themes", th, tdir) {
			v.rep.extra("error", cfg.Path, "theme", "unknown_theme", fmt.Sprintf(`theme "%s" has no file themes/%s.rk%s`, th, th, suggest(th, keysDoc(s.Themes))))
		}
		if ly, _ := c["layout"].(string); ly != "" && s.Layouts[ly] == nil && !templateExists("layouts", ly, tdir) {
			v.rep.extra("error", cfg.Path, "layout", "unknown_layout", fmt.Sprintf(`layout "%s" has no file layouts/%s.rk%s`, ly, ly, suggest(ly, keysDoc(s.Layouts))))
		}
		numbering := asMap(c["numbering"])
		for _, mn := range sortedKeys(numbering) {
			if series := asMap(numbering[mn]); series != nil {
				v.resetNeedsDate(cfg.Path, "numbering/"+mn, series, true)
				continue
			}
			if x, ok := all[mn]; !ok {
				v.rep.extra("error", cfg.Path, "numbering/"+mn, "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
			} else if !installed[x.app] && v.detached(x.app) {
				v.rep.extra("warn", cfg.Path, "numbering/"+mn, "detached_model", detachedMsg(mn, x.app))
			} else if !installed[x.app] && composed {
				v.rep.extra("error", cfg.Path, "numbering/"+mn, "uses_uninstalled_model", uninstalledMsg(mn, x.app))
			} else if !installed[x.app] {
				v.rep.extra("warn", cfg.Path, "numbering/"+mn, "not_installed", fmt.Sprintf(`"%s" comes from app "%s", which this site does not install`, mn, x.app))
			} else if str, _ := numbering[mn].(string); str != "" {
				v.namingFields(v.rep.extra, cfg.Path, "numbering/"+mn, x.m, str)
				if x.m.NamingOn == "device" && !strings.Contains(str, "{device.code}") {
					v.rep.extra("error", cfg.Path, "numbering/"+mn, "naming_on_device", namingOnDeviceMsg)
				}
			}
		}
		for _, mn := range sortedKeysM(all) {
			x := all[mn]
			if !installed[x.app] {
				continue
			}
			naming := asMap(x.own.Raw["naming"])
			series, _ := naming["series"].(string)
			if series == "" {
				continue
			}
			if _, defined := numbering[series].(map[string]any); defined {
				continue
			}
			// the engine resolves config.numbering[<model>] (a string, or an object with a pattern) before the model's own naming
			if str, _ := numbering[mn].(string); str != "" {
				continue
			}
			if p, _ := asMap(numbering[mn])["pattern"].(string); p != "" {
				continue
			}
			if _, hasPattern := naming["pattern"].(string); !hasPattern {
				v.rep.extra("error", x.own.Doc.Path, "naming/series", "unknown_series", fmt.Sprintf(`series "%s" is not defined in config.rk numbering and the model gives no default pattern`, series))
			}
		}
		for _, id := range sortedKeys(asMap(c["orgs"])) {
			if id == "all" || strings.HasPrefix(id, "_") {
				v.rep.extra("warning", cfg.Path, "orgs/"+id, "org_id_reserved", fmt.Sprintf(`org id "%s" is reserved ("all" and ids starting with "_"): a database that has no such org yet refuses to create it; rename it (contract 0097 §6)`, id))
			}
			if _, nested := asMap(asMap(asMap(c["orgs"])[id])["config"])["orgs"]; nested {
				v.rep.extra("error", cfg.Path, "orgs/"+id+"/config/orgs", "nested_orgs", fmt.Sprintf(`org "%s" config cannot contain orgs`, id))
			}
			if _, set := asMap(asMap(asMap(c["orgs"])[id])["config"])["connectors"]; set {
				v.rep.extra("error", cfg.Path, "orgs/"+id+"/config/connectors", "org_config_key", fmt.Sprintf(`org "%s" config cannot set connectors: one site has one installed set (contract 0036)`, id))
			}
			if _, set := asMap(asMap(asMap(c["orgs"])[id])["config"])["modules"]; set {
				v.rep.extra("error", cfg.Path, "orgs/"+id+"/config/modules", "org_config_key", fmt.Sprintf(`org "%s" config cannot set modules: one kernel has one schema (contract 0032)`, id))
			}
		}
		type dppAt struct {
			where string
			tax   map[string]any // the map holding the key checked
		}
		dpp := []dppAt{{"tax/dpp_ratio", asMap(c["tax"])}}
		for _, id := range sortedKeys(asMap(c["orgs"])) {
			if oc, ok := asMap(asMap(c["orgs"])[id])["config"].(map[string]any); ok {
				dpp = append(dpp, dppAt{"orgs/" + id + "/config/tax/dpp_ratio", asMap(oc["tax"])})
			}
		}
		for _, d := range dpp {
			if r, ok := d.tax["dpp_ratio"].(string); ok {
				if _, _, ok := ParseDPPRatio(r); !ok {
					v.rep.extra("error", cfg.Path, d.where, "bad_dpp_ratio", fmt.Sprintf(`dpp_ratio "%s" must be two positive whole numbers like 11/12`, r))
				}
			}
		}
		v.currencyConfig(cfg.Path, c) // contract 0159 §5
		// PKP status moved to tax.pkp (contract 0010 §8): an org: pkp key is read by nothing, so say so
		pkpAt := []dppAt{{"org/pkp", asMap(c["org"])}}
		for _, id := range sortedKeys(asMap(c["orgs"])) {
			if oc, ok := asMap(asMap(c["orgs"])[id])["config"].(map[string]any); ok {
				pkpAt = append(pkpAt, dppAt{"orgs/" + id + "/config/org/pkp", asMap(oc["org"])})
			}
		}
		for _, d := range pkpAt {
			if _, set := d.tax["pkp"]; set {
				v.rep.extra("warn", cfg.Path, d.where, "org_pkp_ignored", "pkp pindah ke tax.pkp; org.pkp diabaikan (contract 0010 §8)")
			}
		}
	}
	for _, tn := range sortedKeysM(s.Themes) {
		d := s.Themes[tn]
		data := asMap(d.Data)
		if ext, _ := data["extends"].(string); strings.HasPrefix(ext, "rangka/") {
			tn := strings.TrimPrefix(ext, "rangka/")
			if nn := theme.Renamed[tn]; nn != "" {
				v.rep.extra("warn", d.Path, "extends", "renamed_template", fmt.Sprintf(`theme template "%s" is now "rangka/%s" (contract 0067 §3)`, ext, nn))
				tn = nn
			}
			if !templateExists("themes", tn, tdir) {
				v.rep.extra("warn", d.Path, "extends", "unknown_template", fmt.Sprintf(`no theme template "%s" in rangka-os/templates/themes`, ext))
			}
		}
		for _, k := range sortedKeys(asMap(data["color"])) {
			if theme.Locked(k) {
				v.rep.extra("error", d.Path, "color/"+k, "locked_token", fmt.Sprintf(`"%s" keeps its meaning in every theme and cannot be set (contract 0067 §1)`, k))
			}
		}
		for _, k := range []string{"sans", "display"} {
			if f, ok := asMap(data["font"])[k].(string); ok && !theme.KnownFont(f) {
				v.rep.extra("error", d.Path, "font/"+k, "unknown_font", fmt.Sprintf(`font "%s" is not bundled; use one of %s (contract 0067 §5)`, f, strings.Join(theme.Fonts, ", ")))
			}
		}
		if cc, ok := data["contrast_check"].(bool); !ok || cc {
			light, dark, over := ThemeColours(d, tdir)
			for _, pr := range theme.Check(light, dark, over) {
				v.rep.extra("error", d.Path, "color/"+pr.Token, "low_contrast", pr.Msg)
			}
		}
	}
	dashboards := map[string]*Dashboard{}
	for n, d := range v.reg.Dashboards {
		dashboards[n] = d
	}
	_, composed := s.Config["modules"].(map[string]any)
	for _, ln := range sortedKeysM(s.Layouts) {
		v.layout(s.Layouts[ln].Path, asMap(s.Layouts[ln].Data), all, dashboards, installed, composed && s.Docs["config.rk"] != nil)
	}
	v.siteDashboards(all)
}

// OrderedKeys returns the keys of a unit's map (requires, modules) in file order.
func OrderedKeys(a *App, key string) []string { return orderedKeys(a, key) }

func orderedKeys(a *App, key string) []string {
	m := asMap(a.Raw[key])
	if a.Doc == nil || a.Doc.Root == nil {
		return sortedKeys(m)
	}
	var out []string
	if n := a.Doc.Root.Get(key); n != nil && n.Kind == rk.MapNode {
		for _, k := range n.Keys {
			if !contains(out, k.Value) {
				out = append(out, k.Value)
			}
		}
	}
	return out
}

// ThemeColours applies a theme document (merged with its template from tdir, contract 0067) to the base tokens:
// neutral family, accent and button, then its colours in file order.
func ThemeColours(d *rk.Doc, tdir string) (map[string]string, map[string]string, map[string]theme.Override) {
	spec, keys := ThemeSpec(asMap(d.Data), docColorOrder(d), tdir)
	return theme.Apply(spec, keys)
}

// ThemeSpec merges a theme with the template it extends (one level, read from tdir; old template names resolve to
// their new ones) and returns the colour keys in order: the template's, then the theme's own.
func ThemeSpec(data map[string]any, order []string, tdir string) (map[string]any, []string) {
	spec := map[string]any{}
	var keys []string
	if ext, _ := data["extends"].(string); strings.HasPrefix(ext, "rangka/") {
		if base := LoadTemplate("themes", strings.TrimPrefix(ext, "rangka/"), tdir); base != nil {
			for k, v := range base {
				spec[k] = v
			}
			keys = sortedKeys(asMap(base["color"]))
		}
	}
	color := map[string]any{}
	for k, v := range asMap(spec["color"]) {
		color[k] = v
	}
	for k, v := range data {
		if k == "color" {
			continue
		}
		spec[k] = v
	}
	if order == nil {
		order = sortedKeys(asMap(data["color"]))
	}
	for _, k := range order {
		color[k] = asMap(data["color"])[k]
		if !contains(keys, k) {
			keys = append(keys, k)
		}
	}
	spec["color"] = color
	return spec, keys
}

// LoadTemplate reads templates/<kind>/<name>.rk from tdir ("" or missing: nil). Renamed themes resolve to the new name.
func LoadTemplate(kind, name, tdir string) map[string]any {
	if tdir == "" {
		return nil
	}
	if kind == "themes" && theme.Renamed[name] != "" {
		name = theme.Renamed[name]
	}
	for _, n := range []string{name, strings.ReplaceAll(name, "_", "-"), strings.ReplaceAll(name, "-", "_")} {
		if d, err := rk.Load(filepath.Join(tdir, kind, n+".rk")); err == nil {
			return asMap(d.Data)
		}
	}
	return nil
}

func docColorOrder(d *rk.Doc) []string {
	var order []string
	if d.Root != nil {
		if n := d.Root.Get("color"); n != nil && n.Kind == rk.MapNode {
			for _, k := range n.Keys {
				if !contains(order, k.Value) {
					order = append(order, k.Value)
				}
			}
		}
	}
	return order
}

func keysDoc[V any](m map[string]V) []string { return sortedKeysM(m) }

func (v *validator) layout(p string, l map[string]any, all map[string]vis, dashboards map[string]*Dashboard, installed map[string]bool, composed bool) {
	target := func(where string, to any, cond string) {
		ts, ok := to.(string)
		if !ok || !strings.Contains(ts, ":") {
			return
		}
		kind, name, _ := strings.Cut(ts, ":")
		switch kind {
		case "model":
			x, ok := all[name]
			if !ok {
				v.rep.extra("error", p, where, "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, name, suggest(name, keys(all))))
			} else if !installed[x.app] && v.detached(x.app) {
				v.rep.extra("warn", p, where, "detached_model", detachedMsg(name, x.app))
			} else if !installed[x.app] && !strings.Contains(cond, "app_installed('"+x.app+"')") && composed {
				v.rep.extra("error", p, where, "uses_uninstalled_model", uninstalledMsg(name, x.app))
			} else if !installed[x.app] && !strings.Contains(cond, "app_installed('"+x.app+"')") {
				v.rep.extra("error", p, where, "optional_model", fmt.Sprintf(`"%s" comes from app "%s", which this site does not install; add  if: app_installed('%s')`, name, x.app, x.app))
			}
		case "dashboard":
			if dashboards[name] == nil {
				v.rep.extra("error", p, where, "unknown_dashboard", fmt.Sprintf(`"%s" is not a dashboard%s`, name, suggest(name, keys(dashboards))))
			}
		}
	}
	if truthy(l["home"]) {
		target("home", l["home"], "")
	}
	nav := asMap(l["nav"])
	for _, sec := range sortedKeys(nav) {
		for i, it := range asList(nav[sec]) {
			switch x := it.(type) {
			case map[string]any:
				if sec == "side" {
					// nav.side: groups of links and sub-menus of links (contract 0037)
					for j, y := range asList(x["items"]) {
						ym, ok := y.(map[string]any)
						if !ok {
							continue
						}
						if sub, isList := ym["items"].([]any); isList {
							for k, z := range sub {
								if zm, ok := z.(map[string]any); ok {
									cond, _ := zm["if"].(string)
									target(fmt.Sprintf("nav/side/%d/items/%d/items/%d/to", i, j, k), zm["to"], cond)
								}
							}
						} else {
							cond, _ := ym["if"].(string)
							target(fmt.Sprintf("nav/side/%d/items/%d/to", i, j), ym["to"], cond)
						}
					}
					continue
				}
				cond, _ := x["if"].(string)
				target(fmt.Sprintf("nav/%s/%d/to", sec, i), x["to"], cond)
			case string:
				if _, ok := all[x]; sec == "create" && !ok {
					v.rep.extra("error", p, fmt.Sprintf("nav/%s/%d", sec, i), "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, x, suggest(x, keys(all))))
				}
			}
		}
	}
	// responsive (contract 0038): phone tabs come with phone: tabs and the reverse
	resp := asMap(l["responsive"])
	if resp["phone"] == "tabs" && !truthy(resp["tabs"]) {
		v.rep.extra("error", p, "responsive", "responsive_tabs", "phone: tabs needs 2 to 5 tabs")
	} else if truthy(resp["tabs"]) && resp["phone"] != "tabs" {
		v.rep.extra("error", p, "responsive/tabs", "responsive_tabs", "tabs are drawn only with phone: tabs")
	}
	for i, it := range asList(resp["tabs"]) {
		if im, ok := it.(map[string]any); ok {
			cond, _ := im["if"].(string)
			target(fmt.Sprintf("responsive/tabs/%d/to", i), im["to"], cond)
		}
	}
	var blocks func(where string, bl any)
	blocks = func(where string, bl any) {
		for i, b := range asList(bl) {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			at := fmt.Sprintf("%s/%d", where, i)
			props := asMap(bm["props"])
			if dn := pyStrOr(props["dashboard"]); dn != "" {
				if d := dashboards[dn]; d == nil {
					v.rep.extra("error", p, at+"/props/dashboard", "unknown_dashboard", fmt.Sprintf(`"%s" is not a dashboard%s`, dn, suggest(dn, keys(dashboards))))
				} else if wn := pyStrOr(props["widget"]); wn != "" {
					var names []string
					for _, w := range asList(d.Raw["widgets"]) {
						names = append(names, pyStr(asMap(w)["name"]))
					}
					if !contains(names, wn) {
						sort.Strings(names)
						v.rep.extra("error", p, at+"/props/widget", "unknown_widget", fmt.Sprintf(`dashboard %s has no widget "%s"%s`, dn, wn, suggest(wn, names)))
					}
				}
			}
			if mn := pyStrOr(props["model"]); mn != "" {
				if _, ok := all[mn]; !ok {
					v.rep.extra("error", p, at+"/props/model", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
				}
			}
			blocks(at+"/children", bm["children"])
		}
	}
	for i, pg := range asList(l["pages"]) {
		blocks(fmt.Sprintf("pages/%d/blocks", i), asMap(pg)["blocks"])
	}
}

func pyStrOr(x any) string {
	if !truthy(x) {
		return ""
	}
	return pyStr(x)
}

func (v *validator) overlays(all map[string]vis) {
	for _, st := range sortedKeysM(v.reg.Overlays) {
		d := v.reg.Overlays[st]
		p := d.Path
		o := asMap(d.Data)
		v.schemaErr("overlay", d)
		mn, _ := o["model"].(string)
		if mn != st || o["model"] == nil {
			v.rep.extra("error", p, "model", "name_mismatch", fmt.Sprintf(`overlay model "%s" must match the file name "%s"`, pyStr(o["model"]), st))
		}
		x, ok := all[mn]
		if !ok || o["model"] == nil {
			v.rep.extra("error", p, "model", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, pyStr(o["model"]), suggest(mn, keys(all))))
			continue
		}
		if _, ok := o["sensitive"]; ok && boolean(x.own.Raw, "is_child") {
			v.rep.extra("error", p, "sensitive", "sensitive_child", "a child model's rows are read with their document: set sensitive on the document model (contract 0123)")
		}
		a := v.reg.App[x.app]
		visible := map[string]vis{}
		for k, y := range all {
			_, r := a.Requires[y.app]
			_, op := a.Optional[y.app]
			if y.app == x.app || r || op || a.Kind == KindSite {
				visible[k] = y
			}
		}
		own := x.own
		base := fieldMap(own)
		merged := map[string]map[string]any{}
		var mergedList []map[string]any
		for _, f := range asList(own.Raw["fields"]) {
			if fm := asMap(f); fm != nil {
				if _, ok := fm["name"]; ok {
					mergedList = append(mergedList, fm)
				}
			}
		}
		for k, f := range base {
			merged[k] = f
		}
		for _, f := range asList(o["fields"]) {
			fm := asMap(f)
			if fm == nil {
				continue
			}
			if _, ok := fm["name"]; !ok {
				continue
			}
			if _, dup := merged[pyStr(fm["name"])]; !dup {
				merged[pyStr(fm["name"])] = fm
				mergedList = append(mergedList, fm)
			}
		}
		mergedNames := map[string]bool{}
		for k := range merged {
			mergedNames[k] = true
		}
		known := union(mergedNames, SystemFields)
		seen := map[string]bool{}
		for k := range base {
			seen[k] = true
		}
		for i, fv := range asList(o["fields"]) {
			f, ok := fv.(map[string]any)
			if !ok {
				continue
			}
			n := pyStr(f["name"])
			if seen[n] {
				v.rep.extra("error", p, fmt.Sprintf("fields/%d", i), "duplicate_field", fmt.Sprintf(`"%s" is already a field of %s`, n, mn))
			}
			seen[n] = true
			setOnceCheck(v.rep.extra, p, i, f, boolean(own.Raw, "is_child")) // an overlay may not unlock what a module may not (audit R3-1)
			onDeleteCheck(v.rep.extra, p, i, f, own.Raw)
			fieldCheckKeys(v.rep.extra, p, fmt.Sprintf("fields/%d", i), str(f, "type"), f, nil)
			multilinkCheck(v.rep.extra, p, i, f, mn, own.Raw, visible)
			for _, key := range []string{"to", "of"} {
				if t, _ := f[key].(string); t != "" {
					if _, ok := visible[t]; !ok {
						v.rep.extra("error", p, fmt.Sprintf("fields/%d/%s", i, key), "unknown_model", fmt.Sprintf(`"%s" is not a model in this app or its dependencies%s`, t, suggest(t, keys(visible))))
					}
				}
			}
			for _, pk := range asList(f["peek"]) {
				to, _ := f["to"].(string)
				if tm, ok := visible[to]; ok && !union(fieldNames(tm.m), SystemFields)[pyStr(pk)] {
					v.rep.extra("error", p, fmt.Sprintf("fields/%d/peek", i), "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, pyStr(pk), to))
				} else if t := str(fieldMap(tm.m)[pyStr(pk)], "type"); ok && noValueType(t) {
					v.rep.extra("error", p, fmt.Sprintf("fields/%d/peek", i), "no_value_field", noValueMsg(to+"."+pyStr(pk), t))
				}
			}
			if rt, ok := f["relative_to"]; ok && truthy(rt) {
				if _, ok := merged[pyStr(rt)]; !ok {
					v.rep.extra("error", p, fmt.Sprintf("fields/%d/relative_to", i), "unknown_field", fmt.Sprintf(`"%s" is not a field`, pyStr(rt)))
				}
			}
			for _, key := range []string{"default", "compute", "depends_on", "required_if", "read_only_if"} {
				if e, ok := f[key]; ok {
					v.exprTo(true, p, fmt.Sprintf("fields/%d/%s", i, key), e, merged, visible)
				}
			}
		}
		// checks on the app's fields (contract 0111 §7): only added, never replacing a key the field sets
		checks := asMap(o["checks"])
		for _, fn := range sortedKeys(checks) {
			at := "checks/" + fn
			af, ok := merged[fn]
			if !ok {
				v.rep.extra("error", p, at, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
				continue
			}
			c := asMap(checks[fn])
			if c == nil {
				continue
			}
			fieldCheckKeys(v.rep.extra, p, at, str(af, "type"), c, af)
			for _, key := range []string{"required_if", "read_only_if"} {
				if e, ok := c[key]; ok {
					v.exprTo(true, p, at+"/"+key, e, merged, visible)
				}
			}
		}
		// overrides of the app's field properties (contract 0126): a locked field only gets stricter
		overlayOverrides(v.rep.extra, p, mn, o, merged, func(where string, e any) { v.exprTo(true, p, where, e, merged, visible) })
		for i, r := range asList(o["rules"]) {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			chk, ok := rm["check"]
			if !ok {
				chk = ""
			}
			v.exprTo(true, p, fmt.Sprintf("rules/%d/check", i), chk, merged, visible)
		}
		apprNames := map[string]bool{}
		for _, av := range asList(own.Raw["approvals"]) {
			apprNames[pyStr(asMap(av)["name"])] = true
		}
		roles := map[string]bool{}
		roleUnits := append([]string{a.Name}, append(keys(a.Requires), keys(a.Optional)...)...)
		if a.Kind == KindSite {
			roleUnits = keys(v.reg.App)
		}
		for _, an := range roleUnits {
			if ap := v.reg.App[an]; ap != nil {
				for _, r := range ap.Roles {
					roles[r] = true
				}
			}
		}
		for i, av := range asList(o["approvals"]) {
			am, ok := av.(map[string]any)
			if !ok {
				continue
			}
			on := pyStr(am["on"])
			ap := fmt.Sprintf("approvals/%d", i)
			if on == "submit" || on == "cancel" {
				if !boolean(own.Raw, "is_submittable") {
					v.rep.extra("error", p, ap+"/on", "not_submittable", fmt.Sprintf("approvals on %s need is_submittable: true", on))
				}
			} else if !contains(actionNames(own), on) {
				v.rep.extra("error", p, ap+"/on", "unknown_verb", fmt.Sprintf(`"%s" is not submit, cancel or an action of this model`, on))
			}
			if n := pyStr(am["name"]); apprNames[n] {
				v.rep.extra("error", p, ap+"/name", "duplicate_approval", fmt.Sprintf(`"%s" is declared twice`, n))
			} else {
				apprNames[n] = true
			}
			if e, ok := am["when"]; ok {
				v.exprTo(true, p, ap+"/when", e, merged, visible)
			}
			for j, r := range asList(am["approvers"]) {
				if !roles[pyStr(r)] {
					v.rep.extra("warn", p, fmt.Sprintf("%s/approvers/%d", ap, j), "unknown_role", fmt.Sprintf(`role "%s" has no file in roles/ (it must exist at install)`, pyStr(r)))
				}
			}
		}
		assignNames := map[string]bool{}
		for _, rv := range asList(own.Raw["assign"]) {
			assignNames[pyStr(asMap(rv)["name"])] = true
		}
		validateAssignRules(v.rep.extra, p, asList(o["assign"]), boolean(own.Raw, "is_child"), assignNames,
			func(where string, e any) { v.exprTo(true, p, where, e, merged, visible) }, roles) // contract 0150
		views := asMap(own.Raw["views"])
		var placed, cols []string
		// add applies after a replacing layout or column list (contract 0015 §3), so `after` names what is left in it
		formLayout := asList(asMap(views["form"])["layout"])
		if l := asList(asMap(asMap(o["views"])["form"])["layout"]); len(l) > 0 {
			formLayout = l
		}
		listCols := asList(asMap(views["list"])["columns"])
		if l := asList(asMap(asMap(o["views"])["list"])["columns"]); len(l) > 0 {
			listCols = l
		}
		for _, sv := range formLayout {
			sm := asMap(sv)
			for _, n := range asList(sm["fields"]) {
				placed = append(placed, pyStr(n))
			}
			for _, col := range asList(sm["columns"]) {
				for _, n := range asList(col) {
					placed = append(placed, pyStr(n))
				}
			}
		}
		for _, c := range listCols {
			cols = append(cols, pyStr(c))
		}
		for _, view := range []string{"form", "list"} {
			have := placed
			if view == "list" {
				have = cols
			}
			for i, av := range asList(asMap(asMap(o["views"])[view])["add"]) {
				ad, ok := av.(map[string]any)
				if !ok {
					continue
				}
				fn := pyStr(ad["field"])
				okField := mergedNames[fn]
				if view == "list" {
					okField = known[fn]
				}
				if !okField {
					v.rep.extra("error", p, fmt.Sprintf("views/%s/add/%d", view, i), "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
				} else if t := str(merged[fn], "type"); view == "list" && noValueType(t) {
					v.rep.extra("error", p, fmt.Sprintf("views/%s/add/%d", view, i), "no_value_field", noValueMsg(fn, t))
				}
				if after := pyStrOr(ad["after"]); after != "" && !contains(have, after) {
					v.rep.extra("error", p, fmt.Sprintf("views/%s/add/%d/after", view, i), "unknown_field", fmt.Sprintf(`"%s" is not in the %s view of %s`, after, view, mn))
				}
			}
		}
		v.overlayOptionsAndViews(p, mn, o, own, merged, mergedNames, known)
		for _, it := range cycleItems(mergedList) {
			hasX := false
			for _, n := range strings.Split(it[1], " → ") {
				hasX = hasX || strings.HasPrefix(n, "x_")
			}
			if hasX {
				v.rep.extra("error", p, it[0], "compute_cycle", it[1])
			}
		}
	}
}

// overlayOptionsAndViews checks the contract 0015 §3 keys of an overlay: options for select fields, a replacing form
// layout and list columns, and the kanban column order. Mirrors check_overlays in rangka_validate.py.
func (v *validator) overlayOptionsAndViews(p, mn string, o map[string]any, own *Model, merged map[string]map[string]any, mergedNames, known map[string]bool) {
	added := map[string][]string{} // select field -> option values the overlay adds (first occurrence only)
	opts := asMap(o["options"])
	for _, fn := range sortedKeys(opts) {
		at := "options/" + fn
		f, ok := merged[fn]
		if !ok {
			v.rep.extra("error", p, at, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
			continue
		}
		if pyStr(f["type"]) != "select" {
			v.rep.extra("error", p, at, "not_select", fmt.Sprintf(`"%s" is %s; options only apply to select fields`, fn, pyStr(f["type"])))
			continue
		}
		have := map[string]bool{}
		for _, ov := range asList(f["options"]) {
			have[pyStr(asMap(ov)["value"])] = true
		}
		for i, ov := range asList(opts[fn]) {
			val := pyStr(asMap(ov)["value"])
			if have[val] {
				v.rep.extra("error", p, fmt.Sprintf("%s/%d/value", at, i), "bad_option", fmt.Sprintf(`"%s" is already an option of %s`, val, fn))
				continue
			}
			have[val] = true
			added[fn] = append(added[fn], val)
		}
	}
	for _, fn := range sortedKeys(asMap(o["labels"])) {
		if _, ok := merged[fn]; !ok {
			v.rep.extra("error", p, "labels/"+fn, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
		}
	}
	ov := asMap(o["views"])
	for si, sv := range asList(asMap(ov["form"])["layout"]) {
		sm := asMap(sv)
		check := func(at string, n any) {
			if fn := pyStr(n); !mergedNames[fn] {
				v.rep.extra("error", p, at, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
			}
		}
		for j, n := range asList(sm["fields"]) {
			check(fmt.Sprintf("views/form/layout/%d/fields/%d", si, j), n)
		}
		for ci, col := range asList(sm["columns"]) {
			for j, n := range asList(col) {
				check(fmt.Sprintf("views/form/layout/%d/columns/%d/%d", si, ci, j), n)
			}
		}
	}
	for i, c := range asList(asMap(ov["list"])["columns"]) {
		if fn := pyStr(c); !known[fn] {
			v.rep.extra("error", p, fmt.Sprintf("views/list/columns/%d", i), "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
		} else if t := str(merged[fn], "type"); noValueType(t) {
			v.rep.extra("error", p, fmt.Sprintf("views/list/columns/%d", i), "no_value_field", noValueMsg(fn, t))
		}
	}
	cols := asList(asMap(ov["kanban"])["columns"])
	if len(cols) == 0 {
		return
	}
	kb := asMap(asMap(own.Raw["views"])["kanban"])
	if kb == nil {
		v.rep.extra("error", p, "views/kanban/columns", "no_kanban", fmt.Sprintf(`%s has no kanban view`, mn))
		return
	}
	gb := pyStr(kb["group_by"])
	valid := map[string]bool{}
	for _, ov := range asList(merged[gb]["options"]) {
		valid[pyStr(asMap(ov)["value"])] = true
	}
	for _, val := range added[gb] {
		valid[val] = true
	}
	for i, c := range cols {
		if val := pyStr(c); !valid[val] {
			v.rep.extra("error", p, fmt.Sprintf("views/kanban/columns/%d", i), "bad_option", fmt.Sprintf(`"%s" is not an option of %s`, val, gb))
		}
	}
}

// siteDashboards checks <site>/dashboards/<name>.rk (contract 0015 §3): the name must be an installed dashboard,
// and the widgets are checked like an app dashboard's with every model visible.
func (v *validator) siteDashboards(all map[string]vis) {
	s := v.reg.Site
	for _, dn := range sortedKeysM(s.Dashboards) {
		d := s.Dashboards[dn]
		base := v.reg.BaseDashboards[dn]
		if base == nil {
			v.rep.extra("error", d.Doc.Path, "name", "unknown_dashboard", fmt.Sprintf(`"%s" is not an installed dashboard%s`, dn, suggest(dn, sortedKeysM(v.reg.BaseDashboards))))
			continue
		}
		n := len(v.rep.Items)
		v.dashboard(d, all, map[string]bool{}, all, base.App)
		v.rep.Extra = append(v.rep.Extra, v.rep.Items[n:]...)
		v.rep.Items = v.rep.Items[:n]
	}
}

// resetNeedsDate reports a series (config.numbering object or model naming map) whose reset period is not
// spelled out in its pattern, so numbers would repeat. A reset left to default is inferred from the pattern
// and never fails.
func (v *validator) resetNeedsDate(path, where string, series map[string]any, extra bool) {
	pattern, _ := series["pattern"].(string)
	reset, _ := series["reset"].(string)
	year := strings.Contains(pattern, "{YY}") || strings.Contains(pattern, "{YYYY}")
	var what string
	switch {
	case pattern == "":
		return
	case reset == "yearly" && !year:
		what = "{YY} or {YYYY}"
	case reset == "monthly" && (!year || !strings.Contains(pattern, "{MM}")):
		what = "{MM} and {YY} or {YYYY}"
	default:
		return
	}
	msg := fmt.Sprintf("reset %s needs %s in the pattern, or numbers repeat", reset, what)
	if extra {
		v.rep.extra("error", path, where, "reset_needs_date", msg)
	} else {
		v.rep.add("error", path, where, "reset_needs_date", msg)
	}
}

// namingTokenRe matches a field token of a string naming pattern: {field} or {link.field} (contract 0009 §2a).
var namingTokenRe = regexp.MustCompile(`\{([a-z][a-z0-9_]*)(?:\.([a-z][a-z0-9_]*))?\}`)

// namingTypes are the field types whose value can be part of a document name.
var namingTypes = map[string]bool{"data": true, "link": true, "select": true, "int": true}

// namingFields reports a field token of a string naming pattern (the model's own naming, or a config.numbering
// override) that is not followed by "-" (its value would run into the next token or the counter, and one value's names
// could read as another's), names no header field of the model, a field of a type that cannot be part of a name, a
// field hidden from some role (contract 0027: the name would show it), or (for {link.field}) a link whose target lacks
// that field.
func (v *validator) namingFields(add func(level, path, where, code, msg string), path, where string, m *Model, naming string) {
	for _, loc := range namingTokenRe.FindAllStringSubmatchIndex(naming, -1) {
		tok, a := naming[loc[0]+1:loc[1]-1], naming[loc[2]:loc[3]]
		b := ""
		if loc[4] >= 0 {
			b = naming[loc[4]:loc[5]]
		}
		f := m.Field(a)
		switch {
		case loc[1] >= len(naming) || naming[loc[1]] != '-':
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s} must be followed by "-"`, tok))
		case tok == "device.code" && m.Raw["naming_on"] == "device": // the paired device's code (contract 0058 §3)
		case f == nil:
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: model %s has no field "%s"`, tok, m.Name, a))
		case len(StrList(f.Raw["hidden_for"])) > 0:
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" is hidden_for some roles; a document name shows it`, tok, a))
		case len(StrList(f.Raw["mask_for"])) > 0:
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" is masked for some roles (mask_for); a document name shows it whole (contract 0143)`, tok, a))
		case f.Raw["personal"] == true:
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" is personal; a document name keeps it after an erasure (contract 0128)`, tok, a))
		case b == "" && !namingTypes[f.Type]:
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" is a %s; use a data, link, select or int field`, tok, a, f.Type))
		case b != "" && f.Type != "link":
			add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" is not a link`, tok, a))
		case b != "":
			t := v.reg.Models[f.To]
			if t == nil {
				continue // the unknown link target is reported by the link check
			}
			if tf := t.Field(b); tf == nil || !namingTypes[tf.Type] {
				add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: model %s has no data, link, select or int field "%s"`, tok, f.To, b))
			} else if len(StrList(tf.Raw["hidden_for"])) > 0 {
				add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" of %s is hidden_for some roles; a document name shows it`, tok, b, f.To))
			} else if len(StrList(tf.Raw["mask_for"])) > 0 {
				add("error", path, where, "naming_field", fmt.Sprintf(`naming token {%s}: field "%s" of %s is masked for some roles (mask_for); a document name shows it whole (contract 0143)`, tok, b, f.To))
			}
		}
	}
}

// pollWithoutAction reports a via: poll trigger that names no action: the kernel cannot poll it.
func pollWithoutAction(c map[string]any, trigger string) bool {
	for _, x := range asList(c["triggers"]) {
		t := asMap(x)
		if t["name"] == trigger && t["via"] == "poll" {
			a, _ := t["action"].(string)
			return a == ""
		}
	}
	return false
}

// appOverlays checks <site>/custom/app.<app>.rk (contract 0049): the file names an app of the catalogue, and every
// menu_labels key is the Indonesian text of a group or sub-menu label of that app's menu.
func (v *validator) appOverlays() {
	for _, name := range sortedKeysM(v.reg.AppOverlays) {
		d := v.reg.AppOverlays[name]
		p := d.Path
		o := asMap(d.Data)
		v.schemaErr("app-overlay", d)
		if an, _ := o["app"].(string); an != name || o["app"] == nil {
			v.rep.extra("error", p, "app", "name_mismatch", fmt.Sprintf(`app overlay app "%s" must match the file name "app.%s"`, pyStr(o["app"]), name))
		}
		a := v.reg.App[name]
		if a == nil || a.Kind == KindSite {
			var names []string
			for n, x := range v.reg.App {
				if x.Kind != KindSite {
					names = append(names, n)
				}
			}
			v.rep.extra("error", p, "app", "unknown_app", fmt.Sprintf(`"%s" is not an app or module%s`, name, suggest(name, names)))
			continue
		}
		keys := menuLabelKeys(a)
		have := map[string]bool{}
		for _, k := range keys {
			have[k] = true
		}
		for _, k := range sortedKeys(asMap(o["menu_labels"])) {
			if !have[k] {
				v.rep.extra("warn", p, "menu_labels/"+k, "unknown_group", fmt.Sprintf(`"%s" is not a menu group or sub-menu of %s%s`, k, name, suggest(k, keys)))
			}
		}
	}
}

// namingOnDeviceMsg is the naming_on_device error: a device name carries the device's code, so two devices of one
// outlet never make the same name (contract 0058 §3).
const namingOnDeviceMsg = `naming_on: device needs a string naming with {device.code}, e.g. STRK-{outlet.code}-{device.code}-{YY}{MM}-{#####} (contract 0058 §3)`

// actionFlows checks the flow actions of models (contract 0139 §5): the flow exists, has no on: (a person's press
// is its event, never one the kernel or a connector saw) and the action has no queue: (the press waits for the
// flow, and its answered calls queue themselves).
func (v *validator) actionFlows(all map[string]vis) {
	for _, mn := range sortedKeysM(all) {
		x := all[mn]
		if v.skip(x.app) || x.own == nil || x.own.Doc == nil {
			continue
		}
		p := x.own.Doc.Path
		for i, av := range asList(x.own.Raw["actions"]) {
			ac := asMap(av)
			name, ok := ac["flow"].(string)
			if !ok {
				continue
			}
			at := fmt.Sprintf("actions/%d", i)
			if f := v.reg.Flows[name]; f == nil {
				v.rep.extra("error", p, at+"/flow", "action_flow_unknown", fmt.Sprintf(`"%s" is not a flow%s`, name, suggest(name, keys(v.reg.Flows))))
			} else if on, ok := f.Raw["on"].(string); ok && on != "" {
				v.rep.extra("error", p, at+"/flow", "action_flow_event", fmt.Sprintf("flow %s starts on %s; a flow action runs only flows without on:, so a press is never taken for an event the kernel or a connector saw (contract 0139 §5)", name, on))
			}
			if _, has := ac["queue"]; has {
				v.rep.extra("error", p, at+"/queue", "action_flow_queue", "a flow action does not take queue:: the press waits for its flow, whose calls with answer: go on in the background by themselves (contract 0139 §5)")
			}
		}
	}
}
