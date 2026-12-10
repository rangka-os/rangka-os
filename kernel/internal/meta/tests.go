package meta

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// App tests (contract 0137): tests/<name>.rk in a module, an app or the site, run by `rangka test` on a throwaway
// database. The registry keeps them for the runner and the validators; the running kernel never reads them (they are
// not in Docs, so change sets, packages hashes and migrations ignore them).

// TestDef is one test file.
type TestDef struct {
	Name string // the file stem
	App  string // the unit that ships it; "" for the site
	File string // display path: <unit prefix>/tests/<name>.rk, or tests/<name>.rk for the site
	Path string // the file on disk (fixtures are relative to its directory)
	Raw  map[string]any
	Doc  *rk.Doc
}

// Label is the test's label (its name when it has none).
func (t *TestDef) Label() string {
	if l := label(t.Raw["label"]).Text(); l != "" {
		return l
	}
	return t.Name
}

// TestVerbs are the verbs of a test step, in the order the validators look for them.
var TestVerbs = []string{"create", "update", "submit", "cancel", "amend", "delete", "action", "transition", "assign", "run_jobs", "check", "count", "ledger", "notice"}

// TestStepKeys are the keys each verb takes besides the verb itself.
var TestStepKeys = map[string][]string{
	"create":     {"set", "as", "submit", "force", "user", "error"},
	"update":     {"set", "user", "error"},
	"submit":     {"force", "user", "error"},
	"cancel":     {"user", "error"},
	"amend":      {"as", "user", "error"},
	"delete":     {"user", "error"},
	"action":     {"on", "args", "user", "error"},
	"transition": {"on", "set", "user", "error"},
	"assign":     {"to", "due", "note", "user", "error"},
	"run_jobs":   {},
	"check":      {"fields"},
	"count":      {"match", "where", "equals"},
	"ledger":     {"sum", "by", "match", "where", "equals"},
	"notice":     {"record", "to", "text", "equals"},
}

var testStepNeeds = map[string][]string{"action": {"on"}, "transition": {"on"}, "check": {"fields"}, "count": {"equals"}, "ledger": {"sum", "equals"}, "assign": {"to"}}

var testRefVerbs = map[string]bool{"update": true, "submit": true, "cancel": true, "amend": true, "delete": true, "check": true, "assign": true}

// TestSumTypes are the field types a ledger step sums.
var TestSumTypes = map[string]bool{"currency": true, "int": true, "float": true, "percent": true}

// TestOwner is the owner's e-mail in a test organisation; steps name the owner "owner".
const TestOwner = "owner@rangka.test"

// StepVerb is a test step's verb: the one verb key present ("submit" counts only as a reference, not as create's
// boolean). It returns "" and the verbs found when there is not exactly one.
func StepVerb(s map[string]any) (string, []string) {
	var found []string
	for _, k := range TestVerbs {
		if x, ok := s[k]; ok {
			if _, isBool := x.(bool); k == "submit" && isBool {
				continue
			}
			found = append(found, k)
		}
	}
	if len(found) != 1 {
		return "", found
	}
	return found[0], found
}

// TestKernelFields are the kernel's own columns a test may set, match or compare on a model.
func TestKernelFields(m map[string]any) map[string]bool {
	out := map[string]bool{"name": true, "created_at": true, "modified_at": true, "created_by": true}
	if m["is_submittable"] == true {
		out["docstatus"], out["status"] = true, true
	}
	return out
}

// loadTests reads root/tests/*.rk of a unit (app set) or of the site (app ""); the docs are not registry Docs.
func (r *Registry) loadTests(ld *loader, app, root, docPrefix string) {
	for _, e := range rk.ListDir(filepath.Join(root, "tests")) {
		if d := ld.load(e.Path); d != nil {
			r.Tests = append(r.Tests, &TestDef{Name: e.Stem, App: app, File: docPrefix + "tests/" + e.Stem + ".rk", Path: e.Path, Raw: asMap(d.Data), Doc: d})
		}
	}
}

// ---------- validation (the same checks, order and messages as check_tests in rangka_validate.py)

func (v *validator) validateTests() {
	all := v.allModels()
	units := map[string]bool{}
	for _, a := range v.reg.Apps {
		if a.Kind != KindSite {
			units[a.Name] = true
		}
	}
	for _, t := range v.reg.Tests {
		if v.skip(t.App) {
			continue
		}
		v.test(t, all, units)
	}
}

func (v *validator) test(t *TestDef, all map[string]vis, units map[string]bool) {
	p := t.Doc.Path
	v.schemaErr("test", t.Doc)
	raw, ok := t.Doc.Data.(map[string]any)
	if !ok {
		return
	}
	if got, ok := raw["name"].(string); !ok || got != t.Name {
		v.rep.extra("error", p, "name", "name_mismatch", fmt.Sprintf(`test name "%s" must match the file name "%s"`, pyStr(raw["name"]), t.Name))
	}
	for i, x := range asList(raw["needs"]) {
		if n, ok := x.(string); ok && !units[n] {
			v.rep.extra("error", p, fmt.Sprintf("needs/%d", i), "test_unknown_unit", fmt.Sprintf(`"%s" is neither a module nor an app%s`, n, suggest(n, keys(units))))
		}
	}
	for i, x := range asList(raw["fixtures"]) {
		f, ok := x.(string)
		if !ok {
			continue
		}
		w := fmt.Sprintf("fixtures/%d", i)
		if filepath.IsAbs(f) {
			v.rep.extra("error", p, w, "test_fixtures_missing", fmt.Sprintf(`"%s" is absolute: give the path relative to this file`, f))
		} else if _, err := os.Stat(filepath.Join(filepath.Dir(p), f)); err != nil {
			v.rep.extra("error", p, w, "test_fixtures_missing", fmt.Sprintf(`"%s" does not exist next to this file`, f))
		}
	}
	if recs, ok := raw["records"].(map[string]any); ok {
		for _, mn := range keys(recs) {
			if _, ok := all[mn]; !ok {
				v.rep.extra("error", p, "records/"+mn, "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
			}
		}
	}
	members := map[string]bool{}
	for _, x := range asList(raw["members"]) {
		if m := asMap(x); m != nil {
			if e, ok := m["email"].(string); ok {
				members[strings.ToLower(strings.TrimSpace(e))] = true
			}
		}
	}
	seen := map[string]bool{}
	bound := map[string]string{}
	for i, x := range asList(raw["cases"]) {
		c := asMap(x)
		if c == nil {
			continue
		}
		if n, ok := c["name"].(string); ok {
			if seen[n] {
				v.rep.extra("error", p, fmt.Sprintf("cases/%d/name", i), "test_duplicate_case", fmt.Sprintf(`another case of this file is named "%s"`, n))
			}
			seen[n] = true
		}
		for j, y := range asList(c["steps"]) {
			if s := asMap(y); s != nil {
				v.testStep(p, fmt.Sprintf("cases/%d/steps/%d", i, j), s, all, members, bound)
			}
		}
	}
}

// testRef is the model a reference names ("" when unknown), reporting an unknown model or name.
func (v *validator) testRef(p, w string, x any, all map[string]vis, bound map[string]string) string {
	ref, ok := x.(string)
	if !ok {
		return ""
	}
	if mn, _, isPath := strings.Cut(ref, "/"); isPath {
		if _, ok := all[mn]; !ok {
			v.rep.extra("error", p, w, "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
			return ""
		}
		return mn
	}
	mn, ok := bound[ref]
	if !ok {
		v.rep.extra("error", p, w, "test_unknown_ref", fmt.Sprintf(`"%s" is not bound by an earlier as:`, ref))
		return ""
	}
	return mn
}

func (v *validator) testUser(p, w string, x any, members map[string]bool) {
	if u, ok := x.(string); ok && u != "owner" && !members[strings.ToLower(strings.TrimSpace(u))] {
		v.rep.extra("error", p, w, "test_unknown_user", fmt.Sprintf(`"%s" is neither owner nor a member of this file (members:)`, u))
	}
}

// testDollars checks the $name and $name.field strings inside a value ($today and $$ excepted).
func (v *validator) testDollars(p, w string, x any, bound map[string]string) {
	switch t := x.(type) {
	case map[string]any:
		for _, k := range keys(t) {
			v.testDollars(p, w+"/"+k, t[k], bound)
		}
	case []any:
		for i, y := range t {
			v.testDollars(p, fmt.Sprintf("%s/%d", w, i), y, bound)
		}
	case string:
		if strings.HasPrefix(t, "$") && !strings.HasPrefix(t, "$$") {
			name, _, _ := strings.Cut(t[1:], ".")
			if _, ok := bound[name]; name != "today" && !ok {
				v.rep.extra("error", p, w, "test_unknown_ref", fmt.Sprintf(`"%s": "%s" is not bound by an earlier as:`, t, name))
			}
		}
	}
}

// testNoValue is the message for a check, match or by: on a field without a value to compare (a password is stored
// hashed and read back as "", contract 0111 §2; a heading has none).
func testNoValue(field, typ string) string {
	return fmt.Sprintf(`"%s" is a %s field: a test cannot compare it (a password is never read back, a heading has no value)`, field, typ)
}

// testA is the verb with its article ("an action", "a create").
func testA(verb string) string {
	if strings.ContainsRune("aeiou", rune(verb[0])) {
		return "an " + verb
	}
	return "a " + verb
}

func testIsInt(x any) bool {
	switch n := x.(type) {
	case int64:
		return true
	case int:
		return true
	case float64:
		return n == float64(int64(n)) && n < 1e15 && n > -1e15
	}
	return false
}

func testNum(x any) (float64, bool) {
	switch n := x.(type) {
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func (v *validator) testStep(p, w string, s map[string]any, all map[string]vis, members map[string]bool, bound map[string]string) {
	verb, found := StepVerb(s)
	if len(found) == 0 {
		v.rep.extra("error", p, w, "test_step_verb", "a step needs one verb: "+strings.Join(TestVerbs, ", "))
		return
	}
	if verb == "" {
		v.rep.extra("error", p, w, "test_step_verb", "a step has one verb; this one has "+strings.Join(found, ", "))
		return
	}
	takes := map[string]bool{}
	for _, k := range TestStepKeys[verb] {
		takes[k] = true
	}
	for _, k := range keys(s) {
		if k != verb && !takes[k] {
			v.rep.extra("error", p, w+"/"+k, "test_step_key", fmt.Sprintf("%s is not a key of %s step", k, testA(verb)))
		}
	}
	for _, k := range testStepNeeds[verb] {
		if _, ok := s[k]; !ok {
			v.rep.extra("error", p, w, "test_step_key", fmt.Sprintf("%s step needs %s:", testA(verb), k))
		}
	}
	if u, ok := s["user"]; ok && takes["user"] {
		v.testUser(p, w+"/user", u, members)
	}
	if to, ok := s["to"]; ok && (verb == "notice" || verb == "assign") {
		v.testUser(p, w+"/to", to, members)
	}
	model := ""
	switch {
	case verb == "create" || verb == "count" || verb == "ledger":
		if mn, ok := s[verb].(string); ok {
			if _, ok := all[mn]; ok {
				model = mn
			} else {
				v.rep.extra("error", p, w+"/"+verb, "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
			}
		}
	case testRefVerbs[verb]:
		model = v.testRef(p, w+"/"+verb, s[verb], all, bound)
	case verb == "action" || verb == "transition":
		if on, ok := s["on"]; ok {
			model = v.testRef(p, w+"/on", on, all, bound)
		}
	}
	var m map[string]any
	fmap := map[string]map[string]any{}
	if model != "" {
		m = all[model].m.Raw
		fmap = fieldMap(all[model].m)
	}
	if model != "" && (verb == "submit" || verb == "cancel" || verb == "amend" || (verb == "create" && s["submit"] == true)) && m["is_submittable"] != true {
		key := verb
		if verb == "create" {
			key = "submit"
		}
		v.rep.extra("error", p, w+"/"+key, "test_not_submittable", model+" is not submittable: it has no submit, cancel or amend")
	}
	if act, ok := s["action"].(string); ok && verb == "action" && model != "" {
		var names []string
		for _, x := range asList(m["actions"]) {
			if am := asMap(x); am != nil {
				if n, ok := am["name"].(string); ok {
					names = append(names, n)
				}
			}
		}
		has := false
		for _, n := range names {
			has = has || n == act
		}
		if !has {
			sort.Strings(names)
			v.rep.extra("error", p, w+"/action", "unknown_action", fmt.Sprintf(`"%s" is not an action of %s%s`, act, model, suggest(act, names)))
		}
	}
	if tr, ok := s["transition"].(string); ok && verb == "transition" && model != "" {
		var names []string
		for _, x := range asList(asMap(m["workflow"])["transitions"]) {
			if tm := asMap(x); tm != nil {
				if n, ok := tm["name"].(string); ok {
					names = append(names, n)
				}
			}
		}
		has := false
		for _, n := range names {
			has = has || n == tr
		}
		if !has {
			sort.Strings(names)
			v.rep.extra("error", p, w+"/transition", "workflow_step_unknown", fmt.Sprintf(`"%s" is not a transition of %s%s`, tr, model, suggest(tr, names)))
		}
	}
	if model != "" {
		known := TestKernelFields(m)
		for k := range fmap {
			known[k] = true
		}
		for _, key := range []string{"set", "fields", "match"} {
			vals, ok := s[key].(map[string]any)
			if !ok || !takes[key] {
				continue
			}
			for _, k := range keys(vals) {
				if !known[k] {
					v.rep.extra("error", p, w+"/"+key+"/"+k, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, k, model, suggest(k, keys(known))))
				} else if t, _ := fmap[k]["type"].(string); key != "set" && noValueType(t) {
					v.rep.extra("error", p, w+"/"+key+"/"+k, "no_value_field", testNoValue(k, t))
				}
			}
		}
		if sum, ok := s["sum"].(string); ok && verb == "ledger" {
			if f, ok := fmap[sum]; !ok {
				v.rep.extra("error", p, w+"/sum", "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, sum, model, suggest(sum, keys(fmap))))
			} else if t, _ := f["type"].(string); !TestSumTypes[t] {
				v.rep.extra("error", p, w+"/sum", "test_sum_field", fmt.Sprintf(`"%s" is a %s field: a ledger sums a currency, int, float or percent field`, sum, pyStr(f["type"])))
			}
		}
		if by, ok := s["by"].(string); ok && verb == "ledger" && !known[by] {
			v.rep.extra("error", p, w+"/by", "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, by, model, suggest(by, keys(known))))
		} else if t, _ := fmap[by]["type"].(string); ok && verb == "ledger" && noValueType(t) {
			v.rep.extra("error", p, w+"/by", "no_value_field", testNoValue(by, t))
		}
	}
	if eq, ok := s["equals"]; ok && takes["equals"] {
		_, hasBy := s["by"]
		_, isMap := eq.(map[string]any)
		_, isNum := testNum(eq)
		n, _ := testNum(eq)
		switch {
		case (verb == "count" || verb == "notice") && !(testIsInt(eq) && n >= 0):
			v.rep.extra("error", p, w+"/equals", "test_equals", fmt.Sprintf("equals of a %s step is a whole number of at least 0", verb))
		case verb == "ledger" && hasBy && !isMap:
			v.rep.extra("error", p, w+"/equals", "test_equals", "with by:, equals maps each value of the field to its sum")
		case verb == "ledger" && !hasBy && !isNum:
			v.rep.extra("error", p, w+"/equals", "test_equals", "without by:, equals is the one sum expected")
		}
	}
	if where, ok := s["where"]; ok && takes["where"] {
		v.parens(p, w+"/where", where)
	}
	if rec, ok := s["record"]; ok && verb == "notice" {
		v.testRef(p, w+"/record", rec, all, bound)
	}
	for _, key := range []string{"set", "args", "fields", "match"} {
		if x, ok := s[key]; ok && takes[key] {
			v.testDollars(p, w+"/"+key, x, bound)
		}
	}
	if as, ok := s["as"].(string); ok && (verb == "create" || verb == "amend") {
		bound[as] = model
	}
}
