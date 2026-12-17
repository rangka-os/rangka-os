package meta

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Validate loads appsDir (and siteDir when set) and checks them in the passes of rangka_validate.py:
// syntax, shape (JSON Schema) and meaning (cross-file references). only limits checks to some apps.
func Validate(appsDir, siteDir string, only []string, schemas *schema.Set) (*Registry, *Report) {
	return ValidateOpts(Options{AppsDir: appsDir, SiteDir: siteDir}, only, schemas)
}

// ValidateOpts validates apps, site and connectors (pass 3 of rangka_validate.py) and then merges company
// overlays into the registry's models.
func ValidateOpts(o Options, only []string, schemas *schema.Set) (*Registry, *Report) {
	rep := NewReport(o.AppsDir)
	reg := LoadOpts(o, rep)
	v := &validator{reg: reg, rep: rep, S: schemas, only: map[string]bool{}}
	for _, x := range only {
		v.only[x] = true
	}
	v.shape()
	v.meaning()
	v.more()
	v.validatePrints()
	v.validateProcesses()
	v.validateScreens()
	v.validatePortals()
	v.validateMappings()
	v.validateMessages() // contract 0116 §5, §7
	v.validateReports()
	v.validateTranslations() // contract 0125 §4
	v.validatePatches()      // contract 0134
	v.validateTests()        // contract 0137
	v.validateScripts()      // contract 0108
	v.validateExtends()      // contract 0156
	reg.applyOverlays()
	reg.applyAppOverlays()
	return reg, rep
}

type validator struct {
	reg  *Registry
	rep  *Report
	S    *schema.Set
	only map[string]bool
	// flowOn is the on: of the flow whose steps are being checked (a map: step reads its event, contract 0081 §3)
	flowOn string
}

func (v *validator) skip(app string) bool { return len(v.only) > 0 && !v.only[app] }

func pathKey(p []any) []string {
	out := make([]string, len(p))
	for i, x := range p {
		out[i] = fmt.Sprint(x)
	}
	return out
}

func lessStrings(a, b []string) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

func truncMsg(m string) string {
	r := []rune(m)
	if len(r) < 160 {
		return m
	}
	return string(r[:157]) + "…"
}

func (v *validator) schemaErrors(kind string, d *rk.Doc, sorted bool) []schema.Error {
	var in *schema.Inst
	if d.Root != nil {
		in = schema.FromNode(d.Root)
	} else {
		in = schema.FromData(d.Data)
	}
	errs := v.S.Validate(kind, in)
	if sorted {
		sort.SliceStable(errs, func(i, j int) bool { return lessStrings(pathKey(errs[i].Path), pathKey(errs[j].Path)) })
	}
	return errs
}

// ---------- pass 1: shape

func (v *validator) shape() {
	for _, a := range v.reg.Apps {
		if v.skip(a.Name) {
			continue
		}
		if a.Kind == KindLegacy {
			v.rep.add("warn", a.File, "(root)", "deprecated_layout", fmt.Sprintf("0.4 app.rk: split into modules/%s/module.rk and an app (contract 0001)", a.Name))
		}
		kind := "app"
		if a.Kind == KindModule {
			kind = "module"
		}
		if a.Doc != nil {
			for _, e := range v.schemaErrors(kind, a.Doc, false) {
				v.rep.add("error", a.Doc.Path, e.PathString(), "schema", e.Message)
			}
		}
		if (a.Kind == KindModule || a.Kind == KindApp) && a.Raw != nil && !truthy(a.Raw["summary"]) {
			v.rep.add("warn", a.File, "(root)", "catalogue_summary_missing", fmt.Sprintf(`%s "%s" has no summary: add one sentence in plain words for the catalogue (contract 0036)`, a.Kind, a.Name))
		}
		if a.Kind == KindApp && len(rk.ListDir(filepath.Join(a.Dir, "models"))) > 0 {
			v.rep.add("error", a.File, "models", "app_defines_model", fmt.Sprintf(`app "%s" has models/; an app defines no models, move them into a module (contract 0001)`, a.Name))
		}
		for _, mn := range a.Models {
			m := v.reg.Models[mn]
			for _, e := range v.schemaErrors("model", m.Doc, true) {
				v.rep.add("error", m.Doc.Path, e.PathString(), "schema", truncMsg(e.Message))
			}
			if got, _ := m.Raw["name"].(string); got != mn || m.Raw["name"] == nil {
				v.rep.add("error", m.Doc.Path, "name", "name_mismatch", fmt.Sprintf(`model name "%s" must match the file name "%s"`, pyStr(m.Raw["name"]), mn))
			}
			if a.Kind == KindSite && !strings.HasPrefix(mn, "x_") {
				v.rep.add("error", m.Doc.Path, "name", "company_model_name", fmt.Sprintf(`company model "%s" must start with x_ (x_%s), so a module upgrade never brings a model of the same name (contract 0016)`, mn, mn))
			}
			if naming := asMap(m.Raw["naming"]); naming != nil {
				v.resetNeedsDate(m.Doc.Path, "naming", naming, false)
			}
			if naming, ok := m.Raw["naming"].(string); ok {
				v.namingFields(v.rep.add, m.Doc.Path, "naming", m, naming)
			}
			if m.Raw["naming_on"] == "device" {
				if naming, _ := m.Raw["naming"].(string); !strings.Contains(naming, "{device.code}") {
					v.rep.add("error", m.Doc.Path, "naming_on", "naming_on_device", namingOnDeviceMsg)
				}
			}
		}
		for _, dn := range v.appDashboards(a) {
			d := v.reg.BaseDashboards[dn]
			for _, e := range v.schemaErrors("dashboard", d.Doc, true) {
				v.rep.add("error", d.Doc.Path, e.PathString(), "schema", truncMsg(e.Message))
			}
			if got, _ := d.Raw["name"].(string); got != dn || d.Raw["name"] == nil {
				v.rep.add("error", d.Doc.Path, "name", "name_mismatch", fmt.Sprintf(`dashboard name "%s" must match the file name "%s"`, pyStr(d.Raw["name"]), dn))
			}
		}
	}
	tdir := filepath.Join(filepath.Dir(filepath.Clean(v.reg.AppsDir)), "templates")
	for _, tn := range sortedDir(tdir) {
		if tp := rk.Find(filepath.Join(tdir, tn), "template"); tp != "" {
			v.rep.add("warn", tp, "(root)", "deprecated_template", fmt.Sprintf("template.rk becomes apps/%s/app.rk (contract 0001)", tn))
		}
	}
}

// pyStr formats a value as Python's str() would inside an f-string.
func pyStr(x any) string {
	if s, ok := x.(string); ok {
		return s
	}
	return schema.Repr(x)
}

func (v *validator) appDashboards(a *App) []string {
	var out []string
	for _, dn := range sortedKeysM(v.reg.BaseDashboards) {
		if v.reg.BaseDashboards[dn].App == a.Name {
			out = append(out, dn)
		}
	}
	return out
}

// ---------- pass 2: meaning

type vis struct {
	app string
	m   *Model // with the site's overlay fields, as other files see it
	own *Model // the app's own model
}

func (v *validator) meaning() {
	all := v.allModels()
	for _, a := range v.reg.Apps {
		if v.skip(a.Name) {
			continue
		}
		reqs := map[string]bool{}
		for k := range a.Requires {
			reqs[k] = true
		}
		for k := range a.Optional {
			reqs[k] = true
		}
		v.dependencies(a)
		if a.Kind == KindApp { // its modules, their requires (transitively) and its optional
			var mods []string
			for _, k := range orderedKeys(a, "modules") {
				if u := v.reg.App[k]; u != nil && u.IsModule() {
					mods = append(mods, k)
				}
			}
			reqs = map[string]bool{}
			for _, k := range v.reg.Closure(mods) {
				reqs[k] = true
			}
			for k := range a.Optional {
				reqs[k] = true
			}
		}
		if a.Kind == KindSite { // the company module sees every unit (contract 0016)
			for _, u := range v.reg.Apps {
				reqs[u.Name] = true
			}
		}
		visible := map[string]vis{}
		for mn, x := range all {
			if x.app == a.Name || reqs[x.app] {
				visible[mn] = x
			}
		}
		roles := map[string]bool{}
		for _, x := range append([]string{a.Name}, keys(reqs)...) {
			if ap := v.reg.App[x]; ap != nil {
				for _, r := range ap.Roles {
					roles[r] = true
				}
			}
		}
		hooks := map[string]bool{}
		for _, h := range CoreHooks {
			hooks[h] = true
		}
		for _, h := range a.Hooks {
			hooks[h] = true
		}
		appPath := ""
		if a.Doc != nil {
			appPath = a.Doc.Path
		}
		for gi, g := range asList(a.Raw["menu"]) {
			for i, it := range asList(asMap(g)["items"]) {
				// a sub-menu {label, items} lists its models one level down (contract 0037)
				type entry struct {
					where string
					m     any
				}
				subs := []entry{{fmt.Sprintf("menu/%d/items/%d", gi, i), it}}
				if sm, ok := it.(map[string]any); ok {
					subs = subs[:0]
					for j, x := range asList(sm["items"]) {
						subs = append(subs, entry{fmt.Sprintf("menu/%d/items/%d/items/%d", gi, i, j), x})
					}
				}
				for _, e := range subs {
					s, isStr := e.m.(string)
					if !isStr {
						continue
					}
					if _, ok := visible[s]; !ok {
						v.rep.add("error", appPath, e.where, "unknown_model",
							fmt.Sprintf(`"%s" is not a model in this app or its dependencies%s`, s, suggest(s, keys(visible))))
					}
				}
			}
		}
		for _, mn := range a.Models {
			v.model(v.reg.Models[mn], visible, roles, hooks)
		}
		listed := a.Dashboards
		appDash := v.appDashboards(a)
		for i, dn := range listed {
			if v.reg.BaseDashboards[dn] == nil || v.reg.BaseDashboards[dn].App != a.Name {
				v.rep.add("error", appPath, fmt.Sprintf("dashboards/%d", i), "unknown_dashboard",
					fmt.Sprintf(`"%s" has no file dashboards/%s.rk%s`, dn, dn, suggest(dn, appDash)))
			}
		}
		optional := map[string]bool{}
		for k := range a.Optional {
			optional[k] = true
		}
		for _, dn := range appDash {
			d := v.reg.BaseDashboards[dn]
			isListed := false
			for _, l := range listed {
				isListed = isListed || l == dn
			}
			if !isListed {
				v.rep.add("warn", d.Doc.Path, "name", "unlisted_dashboard", fmt.Sprintf(`add "%s" to dashboards in app.rk or nobody can open it`, dn))
			}
			v.dashboard(d, visible, optional, all, a.Name)
		}
	}
}

// dependencies checks a module's requires and an app's modules: each names a module (or a 0.4 unit) whose
// version satisfies the range. 0.4 units keep missing_dependency (site check) only.
func (v *validator) dependencies(a *App) {
	if a.Kind == KindLegacy {
		for _, k := range orderedKeys(a, "requires") {
			if u := v.reg.App[k]; u != nil && u.Detached && !a.Detached {
				v.rep.add("error", a.File, "requires/"+k, "unknown_module", detachedNamedMsg(k))
			} else if u != nil && u.Kind == KindApp {
				v.rep.add("error", a.File, "requires/"+k, "requires_app", fmt.Sprintf(`"%s" is an app; a unit can require modules only (contract 0001)`, k))
			}
		}
		return
	}
	var mods []string
	for _, u := range v.reg.Apps {
		if u.IsModule() {
			mods = append(mods, u.Name)
		}
	}
	for _, key := range []string{"requires", "modules"} {
		deps := asMap(a.Raw[key])
		if deps == nil {
			continue
		}
		for _, k := range orderedKeys(a, key) {
			if k == "rangka" && key == "requires" {
				continue
			}
			u := v.reg.App[k]
			if u != nil && u.Detached && !a.Detached { // nothing installed may stand on a detached unit (contract 0004 §7)
				v.rep.add("error", a.File, key+"/"+k, "unknown_module", detachedNamedMsg(k))
			} else if u == nil || !u.IsModule() {
				v.rep.add("error", a.File, key+"/"+k, "unknown_module", fmt.Sprintf(`"%s" is not a module%s`, k, suggest(k, mods)))
			} else if rng := deps[k]; !Satisfies(u.Raw["version"], rng) {
				v.rep.add("error", a.File, key+"/"+k, "version_mismatch", fmt.Sprintf(`"%s" is %s; this needs %s`, k, pyStr(u.Raw["version"]), pyStr(rng)))
			}
		}
	}
}

func fieldMap(m *Model) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, f := range asList(m.Raw["fields"]) {
		fm := asMap(f)
		if fm == nil {
			continue
		}
		if n, ok := fm["name"]; ok {
			out[pyStr(n)] = fm
		}
	}
	return out
}

func fieldNames(m *Model) map[string]bool {
	out := map[string]bool{}
	for k := range fieldMap(m) {
		out[k] = true
	}
	return out
}

func union(a map[string]bool, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func boolKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (v *validator) model(m *Model, visible map[string]vis, roles, hooks map[string]bool) {
	p := m.Doc.Path
	fields := fieldMap(m)
	known := union(fieldNames(m), SystemFields)
	seen := map[string]bool{}
	devComputed := deviceComputed(m, visible)
	for i, fv := range asList(m.Raw["fields"]) {
		f := asMap(fv)
		if f == nil {
			continue
		}
		n := pyStr(f["name"])
		if seen[n] {
			v.rep.add("error", p, fmt.Sprintf("fields/%d", i), "duplicate_field", fmt.Sprintf(`"%s" is declared twice`, n))
		}
		seen[n] = true
		if ReservedFields[n] {
			v.rep.add("error", p, fmt.Sprintf("fields/%d/name", i), "reserved_field", fmt.Sprintf(`"%s" is a system column of the kernel; pick another name`, n))
		}
		if _, twin := f["money_of"]; twin {
			continue // a generated IDR twin (contract 0013): nothing written to check
		}
		for _, key := range []string{"to", "of"} {
			t, _ := f[key].(string)
			if t != "" {
				if _, ok := visible[t]; !ok {
					v.rep.add("error", p, fmt.Sprintf("fields/%d/%s", i, key), "unknown_model",
						fmt.Sprintf(`"%s" is not a model in this app or its dependencies%s`, t, suggest(t, keys(visible))))
				}
			}
		}
		setOnceCheck(v.rep.add, p, i, f, boolean(m.Raw, "is_child"))
		onDeleteCheck(v.rep.add, p, i, f, m.Raw)
		fieldCheckKeys(v.rep.add, p, fmt.Sprintf("fields/%d", i), str(f, "type"), f, nil)
		multilinkCheck(v.rep.add, p, i, f, m.Name, m.Raw, visible)
		if _, ok := f["track_changes"]; ok && pyStr(f["type"]) == "table" {
			v.rep.add("error", p, fmt.Sprintf("fields/%d/track_changes", i), "track_changes_table", "track_changes on a table field: set it on the fields of the child model (contract 0101)")
		}
		personalCheck(v.rep.add, p, i, f)
		maskCheck(v.rep.add, p, i, f)
		if of, _ := f["of"].(string); of != "" {
			if x, ok := visible[of]; ok && !boolean(x.m.Raw, "is_child") {
				v.rep.add("error", p, fmt.Sprintf("fields/%d/of", i), "not_child", fmt.Sprintf(`"%s" must set is_child: true to be used in a table field`, of))
			}
		}
		for _, pk := range asList(f["peek"]) {
			to, _ := f["to"].(string)
			if tm, ok := visible[to]; ok {
				ps := pyStr(pk)
				if !union(fieldNames(tm.m), SystemFields)[ps] {
					v.rep.add("error", p, fmt.Sprintf("fields/%d/peek", i), "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, ps, to))
				} else if t := str(fieldMap(tm.m)[ps], "type"); noValueType(t) {
					v.rep.add("error", p, fmt.Sprintf("fields/%d/peek", i), "no_value_field", noValueMsg(to+"."+ps, t))
				}
			}
		}
		if rt, ok := f["relative_to"]; ok && rt != nil && rt != "" {
			if _, ok := fields[pyStr(rt)]; !ok {
				v.rep.add("error", p, fmt.Sprintf("fields/%d/relative_to", i), "unknown_field", fmt.Sprintf(`"%s" is not a field`, pyStr(rt)))
			}
		}
		for _, key := range []string{"default", "compute", "depends_on", "required_if", "read_only_if"} {
			if x, ok := f[key]; ok {
				v.expr(p, fmt.Sprintf("fields/%d/%s", i, key), x, withParent(m, fields, visible), visible)
				if e, ok := x.(string); ok && randomCodeRe.MatchString(e) {
					v.rep.add("error", p, fmt.Sprintf("fields/%d/%s", i, key), "flow_only_function", "`random_code()` gives a new value every time; use it in a flow's create or update, not in a field")
				}
				v.ediModelCall(p, fmt.Sprintf("fields/%d/%s", i, key), x)
				if key != "depends_on" && devComputed {
					serverOnly(v.rep.add, p, fmt.Sprintf("fields/%d/%s", i, key), x, fields)
				}
			}
		}
		v.money(p, m, i, f, fields, visible)
	}
	if tf, ok := m.Raw["title_field"]; ok && tf != nil && tf != "" {
		if _, ok := fields[pyStr(tf)]; !ok {
			v.rep.add("error", p, "title_field", "unknown_field", fmt.Sprintf(`"%s" is not a field%s`, pyStr(tf), suggest(pyStr(tf), keys(fields))))
		} else if t := str(fields[pyStr(tf)], "type"); noValueType(t) {
			v.rep.add("error", p, "title_field", "no_value_field", noValueMsg(pyStr(tf), t))
		}
	}
	for i, r := range asList(m.Raw["rules"]) {
		chk, ok := asMap(r)["check"]
		if !ok {
			chk = ""
		}
		v.expr(p, fmt.Sprintf("rules/%d/check", i), chk, fields, visible)
		v.ediModelCall(p, fmt.Sprintf("rules/%d/check", i), chk)
	}
	for i, av := range asList(m.Raw["actions"]) {
		ac := asMap(av)
		if _, isFlow := ac["flow"]; !isFlow && !hooks[pyStr(ac["hook"])] { // a flow action has no hook (contract 0139 §5)
			v.rep.add("error", p, fmt.Sprintf("actions/%d/hook", i), "unknown_hook", fmt.Sprintf(`"%s" is not declared in app.rk hooks or core`, pyStr(ac["hook"])))
		}
		if x, ok := ac["if"]; ok {
			v.expr(p, fmt.Sprintf("actions/%d/if", i), x, fields, visible)
		}
	}
	for _, key := range []string{"on_submit", "on_cancel"} {
		for i, hk := range asList(m.Raw[key]) {
			if !hooks[pyStr(hk)] {
				v.rep.add("error", p, fmt.Sprintf("%s/%d", key, i), "unknown_hook", fmt.Sprintf(`"%s" is not declared in app.rk hooks or core`, pyStr(hk)))
			}
		}
	}
	if len(asList(m.Raw["on_submit"])) > 0 && !boolean(m.Raw, "is_submittable") {
		v.rep.add("error", p, "on_submit", "not_submittable", "on_submit hooks need is_submittable: true")
	}
	if boolean(m.Raw, "append_only") && boolean(m.Raw, "is_submittable") {
		v.rep.add("error", p, "append_only", "append_only_submittable", "an append_only ledger is not a document: drop is_submittable (contract 0026)")
	}
	if boolean(m.Raw, "append_only") && boolean(m.Raw, "is_child") {
		v.rep.add("error", p, "append_only", "append_only_child", "child rows are saved through their parent: mark the ledger model itself append_only (contract 0026)")
	}
	if _, ok := m.Raw["track_changes"]; ok && boolean(m.Raw, "is_child") {
		v.rep.add("error", p, "track_changes", "track_changes_child", "a child model's rows are part of their document's history: set track_changes on the document model (contract 0101)")
	}
	if _, ok := m.Raw["sensitive"]; ok && boolean(m.Raw, "is_child") {
		v.rep.add("error", p, "sensitive", "sensitive_child", "a child model's rows are read with their document: set sensitive on the document model (contract 0123)")
	}
	if _, ok := m.Raw["trash"]; ok && boolean(m.Raw, "is_child") {
		v.rep.add("error", p, "trash", "trash_child", "a child model's rows go to Sampah with their document: set trash on the document model (contract 0104)")
	}
	if asMap(m.Raw["stock"]) != nil {
		v.stock(p, m, fields, visible)
	}
	if _, ok := m.Raw["valuation"]; ok {
		v.valuation(p, m, fields, visible)
	}
	for i, pv := range asList(m.Raw["permissions"]) {
		role := pyStr(asMap(pv)["role"])
		if role == MemberRole {
			v.memberGrant(p, i, asMap(pv))
			continue
		}
		if !roles[role] {
			v.rep.add("warn", p, fmt.Sprintf("permissions/%d/role", i), "unknown_role", fmt.Sprintf(`role "%s" has no file in roles/ (it must exist at install)`, role))
		}
	}
	validateWorkflow(v.rep.add, p, m, fields, visible)
	validateTreeSingle(v.rep.add, p, m, fields, visible)
	validateRename(v.rep.add, p, m, fields)
	validateDynamicLink(v.rep.add, p, m, fields, visible)
	approvalNames := map[string]bool{}
	for i, av := range asList(m.Raw["approvals"]) {
		am := asMap(av)
		if am == nil {
			continue
		}
		on := pyStr(am["on"])
		ap := fmt.Sprintf("approvals/%d", i)
		if on == "submit" || on == "cancel" {
			if !boolean(m.Raw, "is_submittable") {
				v.rep.add("error", p, ap+"/on", "not_submittable", fmt.Sprintf("approvals on %s need is_submittable: true", on))
			}
		} else if !contains(actionNames(m), on) {
			v.rep.add("error", p, ap+"/on", "unknown_verb", fmt.Sprintf(`"%s" is not submit, cancel or an action of this model`, on))
		}
		if n := pyStr(am["name"]); approvalNames[n] {
			v.rep.add("error", p, ap+"/name", "duplicate_approval", fmt.Sprintf(`"%s" is declared twice`, n))
		} else {
			approvalNames[n] = true
		}
		if x, ok := am["when"]; ok {
			v.expr(p, ap+"/when", x, fields, visible)
		}
		for j, r := range asList(am["approvers"]) {
			if !roles[pyStr(r)] {
				v.rep.add("warn", p, fmt.Sprintf("%s/approvers/%d", ap, j), "unknown_role", fmt.Sprintf(`role "%s" has no file in roles/ (it must exist at install)`, pyStr(r)))
			}
		}
	}
	validateAssignRules(v.rep.add, p, asList(m.Raw["assign"]), boolean(m.Raw, "is_child"), map[string]bool{},
		func(where string, e any) { v.expr(p, where, e, fields, visible) }, roles) // contract 0150
	views := asMap(m.Raw["views"])
	for i, c := range asList(asMap(views["list"])["columns"]) {
		cs := pyStr(c)
		if !known[cs] {
			v.rep.add("error", p, fmt.Sprintf("views/list/columns/%d", i), "unknown_field", fmt.Sprintf(`"%s" is not a field%s`, cs, suggest(cs, boolKeys(known))))
		} else if t := str(fields[cs], "type"); noValueType(t) {
			v.rep.add("error", p, fmt.Sprintf("views/list/columns/%d", i), "no_value_field", noValueMsg(cs, t))
		}
	}
	if kb := asMap(views["kanban"]); kb != nil {
		g := fields[pyStr(kb["group_by"])]
		if g == nil {
			v.rep.add("error", p, "views/kanban/group_by", "unknown_field", fmt.Sprintf(`"%s" is not a field`, pyStr(kb["group_by"])))
		} else if str(g, "type") != "select" {
			v.rep.add("error", p, "views/kanban/group_by", "bad_group_by", fmt.Sprintf(`kanban columns need a select field; "%s" is %s`, pyStr(g["name"]), pyStr(g["type"])))
		}
		names := []any{kb["title"], kb["sum"]}
		names = append(names, asList(kb["card"])...)
		for _, x := range names {
			if x == nil || x == "" {
				continue
			}
			xs := pyStr(x)
			if !known[xs] {
				v.rep.add("error", p, "views/kanban", "unknown_field", fmt.Sprintf(`"%s" is not a field%s`, xs, suggest(xs, boolKeys(known))))
			}
		}
		if sf := fields[pyStr(kb["sum"])]; sf != nil && kb["sum"] != nil {
			if t := str(sf, "type"); t != "currency" && t != "int" && t != "float" {
				v.rep.add("error", p, "views/kanban/sum", "not_numeric", fmt.Sprintf(`"%s" cannot be summed`, pyStr(kb["sum"])))
			}
		}
	}
	validateCalGantt(v.rep.add, p, m, fields)
	validateGallery(v.rep.add, p, m, fields)
	placed := map[string]bool{}
	for i, sv := range asList(asMap(views["form"])["layout"]) {
		s := asMap(sv)
		var names []string
		for _, x := range asList(s["fields"]) {
			names = append(names, pyStr(x))
		}
		for _, col := range asList(s["columns"]) {
			for _, x := range asList(col) {
				names = append(names, pyStr(x))
			}
		}
		for _, n := range names {
			if _, ok := fields[n]; !ok {
				v.rep.add("error", p, fmt.Sprintf("views/form/layout/%d", i), "unknown_field", fmt.Sprintf(`"%s" is not a field%s`, n, suggest(n, keys(fields))))
			} else if placed[n] {
				v.rep.add("warn", p, fmt.Sprintf("views/form/layout/%d", i), "placed_twice", fmt.Sprintf(`"%s" appears twice in the form`, n))
			}
			placed[n] = true
		}
	}
	v.cycles(p, m)
}

// setOnceEmptyIsValue: types whose empty value (0, false, an empty list) is also a real value, so set_once would
// lock them from the start.
var setOnceEmptyIsValue = map[string]bool{"int": true, "float": true, "currency": true, "percent": true, "rating": true, "money": true,
	"check": true, "duration": true, "table": true, "multiselect": true, "multilink": true}

// setOnceCheck (contract 0030 §4): set_once only on top-level fields whose empty value means "not filled"; the
// same check for a model's fields and an overlay's (check_set_once in rangka_validate.py).
func setOnceCheck(add func(level, path, where, code, msg string), p string, i int, f map[string]any, child bool) {
	if f["set_once"] != true {
		return
	}
	switch {
	case child:
		add("error", p, fmt.Sprintf("fields/%d/set_once", i), "set_once_child", `set_once is for fields of the document itself; a table row can be removed and added again`)
	case setOnceEmptyIsValue[pyStr(f["type"])]:
		add("error", p, fmt.Sprintf("fields/%d/set_once", i), "set_once_type", fmt.Sprintf(`set_once needs a field whose empty value means "not filled"; a %s field starts at 0, false or empty`, pyStr(f["type"])))
	}
}

// onDeleteCheck (contract 0106 §1): on_delete only on a link field; set_null never on a required field; cascade never
// into a document, a child model's rows or a ledger, and set_null never on a ledger. model is the raw model the field
// belongs to (for an overlay field, the model it extends).
func onDeleteCheck(add func(level, path, where, code, msg string), p string, i int, f map[string]any, model map[string]any) {
	od, ok := f["on_delete"]
	if !ok {
		return
	}
	where := fmt.Sprintf("fields/%d/on_delete", i)
	if t := pyStr(f["type"]); t != "link" && t != "multilink" {
		add("error", p, where, "on_delete_not_link", fmt.Sprintf("on_delete is for link and multilink fields; a %s field links nothing (contracts 0106, 0115)", t))
		return
	}
	if od == "cascade" && pyStr(f["type"]) == "multilink" {
		add("error", p, where, "on_delete_cascade_multilink", "a tag never deletes the records it is on: use restrict or set_null on a multilink field (contract 0115)")
		return
	}
	switch od {
	case "set_null":
		if f["required"] == true {
			add("error", p, where, "on_delete_required", "set_null on a required field would leave the record invalid: use restrict or cascade, or drop required (contract 0106)")
		}
		if f["set_once"] == true {
			add("error", p, where, "on_delete_set_once", "set_null on a set_once field would let the next edit point it at another record: use restrict or cascade (contract 0106)")
		}
	case "cascade":
		switch {
		case boolean(model, "is_submittable"):
			add("error", p, where, "on_delete_cascade_submittable", "documents are never deleted as a side effect: use restrict or set_null on a field of a submittable model (contract 0106)")
		case boolean(model, "is_child"):
			add("error", p, where, "on_delete_cascade_child", "a table row is part of its document: use restrict or set_null on a field of a child model (contract 0106)")
		}
	}
	if (od == "cascade" || od == "set_null") && boolean(model, "append_only") {
		add("error", p, where, "on_delete_ledger", "an append_only ledger row is never deleted or changed by hand: its links restrict (contracts 0026, 0106)")
	}
}

// JoinTable is the table that holds the values of multilink field field of model (contract 0115 §2): r_<model>__<field>,
// shortened like every identifier past 63 bytes (store.JoinTableName).
func JoinTable(model, field string) string { return identName("r_" + model + "__" + field) }

// identName shortens identifiers to Postgres' 63-byte limit with a stable hash suffix (store.identName).
func identName(s string) string {
	if len(s) <= 63 {
		return s
	}
	h := sha256.Sum256([]byte(s))
	return s[:54] + "_" + hex.EncodeToString(h[:4])
}

// multilinkCheck (contract 0115 §1): a multilink lives on a document, not on a table row; it points at a document model,
// not at a child model; it is never unique; and its join table r_<model>__<field> is not the table of a model.
func multilinkCheck(add func(level, path, where, code, msg string), p string, i int, f map[string]any, model string, raw map[string]any, visible map[string]vis) {
	if pyStr(f["type"]) != "multilink" {
		return
	}
	at := fmt.Sprintf("fields/%d", i)
	if boolean(raw, "is_child") {
		add("error", p, at+"/type", "multilink_child", "a table row cannot hold a multilink: put the field on the document (contract 0115)")
	}
	if to, _ := f["to"].(string); to != "" {
		if x, ok := visible[to]; ok && boolean(x.m.Raw, "is_child") {
			add("error", p, at+"/to", "multilink_to_child", fmt.Sprintf(`"%s" is a child model: its rows belong to their document and cannot be picked (contract 0115)`, to))
		}
	}
	if f["unique"] == true {
		add("error", p, at+"/unique", "multilink_unique", "a multilink holds a list: unique means nothing on it (contract 0115)")
	}
	jt := JoinTable(model, pyStr(f["name"]))
	for _, other := range keys(visible) {
		if "r_"+other == jt {
			add("error", p, at+"/name", "multilink_table_clash", fmt.Sprintf(`the values of "%s" live in table %s, which is the table of model "%s": rename the field (contract 0115)`, pyStr(f["name"]), jt, other))
		}
	}
}

var optionRe = regexp.MustCompile(`option\(\s*'(\w+)'`)

var methodSet = func() map[string]bool {
	out := map[string]bool{}
	for _, m := range Methods {
		out[m] = true
	}
	return out
}()

// methods reports the names called as methods in a CEL expression that the evaluator does not know.
func methods(add func(level, path, where, code, msg string), p, where, expr string) {
	for _, n := range cel.MethodNames(expr) {
		if !methodSet[n] {
			add("error", p, where, "unknown_method", fmt.Sprintf("`.%s()` is not a CEL or Rangka method%s", n, suggest(n, Methods)))
		}
	}
}

var funcSet = func() map[string]bool {
	m := map[string]bool{}
	for _, f := range Functions {
		m[f] = true
	}
	return m
}()

// expr ports check_expr: balanced parentheses, known functions, fields and link members, option() targets.
func (v *validator) expr(p, where string, x any, fields map[string]map[string]any, visible map[string]vis) {
	v.exprTo(false, p, where, x, fields, visible)
}

// ediCallRe finds a call of an EDI helper (contract 0095 §4: connectors and flows only).
var ediCallRe = regexp.MustCompile(`\b(edi_[a-z]+)\s*\(`)

// ediModelCall refuses an EDI helper in a model expression: devices compute model fields and rules offline with
// engine.js, which does not carry EDI (ediModelCall in rangka_validate.py: check_edi_model_call).
func (v *validator) ediModelCall(p, where string, x any) {
	e, ok := x.(string)
	if !ok {
		return
	}
	if m := ediCallRe.FindStringSubmatch(e); m != nil && funcSet[m[1]] {
		v.rep.add("error", p, where, "flow_only_function", fmt.Sprintf("`%s()` reads EDI interchanges; use it in a connector or a flow, not in a model (devices compute model expressions offline)", m[1]))
	}
}

// randomCodeRe finds a call of random_code() (contract 0069 §3: flows only).
var randomCodeRe = regexp.MustCompile(`\brandom_code\s*\(`)

// withParent is fields plus the name parent for a child model's field expressions (contract 0069 §2): a pseudo-field
// of type "parent" listing the visible documents with a table of the model, sorted. A real field named parent wins.
func withParent(m *Model, fields map[string]map[string]any, visible map[string]vis) map[string]map[string]any {
	if !boolean(m.Raw, "is_child") {
		return fields
	}
	if _, has := fields["parent"]; has {
		return fields
	}
	var parents []any
	for _, pn := range visibleNames(visible) {
		for _, f := range fieldMap(visible[pn].m) {
			if str(f, "type") == "table" && str(f, "of") == m.Name {
				parents = append(parents, pn)
				break
			}
		}
	}
	out := make(map[string]map[string]any, len(fields)+1)
	for k, f := range fields {
		out[k] = f
	}
	out["parent"] = map[string]any{"type": "parent", "parents": parents}
	return out
}

func visibleNames(visible map[string]vis) []string {
	out := make([]string, 0, len(visible))
	for k := range visible {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (v *validator) exprTo(extra bool, p, where string, x any, fields map[string]map[string]any, visible map[string]vis) {
	add := v.rep.add
	if extra {
		add = v.rep.extra
	}
	e, ok := x.(string)
	if !ok {
		return // a non-text expression is a schema error
	}
	if strings.Count(e, "(") != strings.Count(e, ")") {
		add("error", p, where, "cel_syntax", fmt.Sprintf("unbalanced parentheses in `%s`", e))
		return
	}
	for _, r := range cel.Idents(e) {
		if r.Kind == "fn" {
			if !funcSet[r.Head] {
				add("error", p, where, "unknown_function", fmt.Sprintf("`%s()` is not a CEL or Rangka function%s", r.Head, suggest(r.Head, Functions)))
			}
			continue
		}
		// a field wins over a global of the same name, as at run time (engine scope.lookup)
		f, isField := fields[r.Head]
		if !isField && Globals[r.Head] {
			continue
		}
		if !isField && !SystemFields[r.Head] {
			add("error", p, where, "unknown_field", fmt.Sprintf("`%s` in `%s` is not a field%s", r.Head, e, suggest(r.Head, keys(fields))))
			continue
		}
		if f != nil && str(f, "type") == "parent" {
			if r.Member == "" {
				continue
			}
			for _, pv := range asList(f["parents"]) {
				pn := pyStr(pv)
				target := union(fieldNames(visible[pn].m), SystemFields)
				if !target[r.Member] {
					add("error", p, where, "unknown_field", fmt.Sprintf("`parent.%s`: %s has no field \"%s\"%s", r.Member, pn, r.Member, suggest(r.Member, boolKeys(target))))
					break
				}
			}
			continue
		}
		if f != nil && noValueType(str(f, "type")) {
			add("error", p, where, "no_value_field", noValueMsg(r.Head, str(f, "type")))
			continue
		}
		if r.Member != "" && f != nil && str(f, "type") == "link" {
			if tm, ok := visible[str(f, "to")]; ok {
				target := union(fieldNames(tm.m), SystemFields)
				if !target[r.Member] {
					add("error", p, where, "unknown_field", fmt.Sprintf("`%s.%s`: %s has no field \"%s\"%s", r.Head, r.Member, str(f, "to"), r.Member, suggest(r.Member, boolKeys(target))))
				} else if t := str(fieldMap(tm.m)[r.Member], "type"); noValueType(t) {
					add("error", p, where, "no_value_field", noValueMsg(r.Head+"."+r.Member, t))
				}
			}
		}
	}
	settingsRefs(add, p, where, e, fields, visible)
	methods(add, p, where, e)
	// member reads on a macro loop variable over a table field: lines.all(l, l.qty > 0) checks qty on the child
	for _, r := range cel.LoopRefs(e) {
		f := fields[r.Range]
		if f == nil || str(f, "type") != "table" {
			continue
		}
		tm, ok := visible[str(f, "of")]
		if !ok {
			continue
		}
		target := union(fieldNames(tm.m), SystemFields)
		if !target[r.Member] {
			add("error", p, where, "unknown_field", fmt.Sprintf("`%s.%s`: %s has no field \"%s\"%s", r.Var, r.Member, str(f, "of"), r.Member, suggest(r.Member, boolKeys(target))))
		} else if t := str(fieldMap(tm.m)[r.Member], "type"); noValueType(t) {
			add("error", p, where, "no_value_field", noValueMsg(r.Var+"."+r.Member, t))
		}
	}
	for _, m := range optionRe.FindAllStringSubmatch(e, -1) {
		f := fields[m[1]]
		if f == nil || str(f, "type") != "select" {
			add("error", p, where, "bad_option", fmt.Sprintf(`option() needs a select field; "%s" is not one`, m[1]))
		}
	}
}

func (v *validator) cycles(p string, m *Model) {
	var list []map[string]any
	for _, fv := range asList(m.Raw["fields"]) {
		if f := asMap(fv); f != nil {
			list = append(list, f)
		}
	}
	for _, it := range cycleItems(list) {
		v.rep.add("error", p, it[0], "compute_cycle", it[1])
	}
}

// cycleItems ports check_cycles: fields in order, each compute's references in order of appearance.
// It returns (path, message) pairs.
func cycleItems(list []map[string]any) [][2]string {
	fields := map[string]bool{}
	for _, f := range list {
		if _, ok := f["name"]; ok {
			fields[pyStr(f["name"])] = true
		}
	}
	var order []string
	deps := map[string][]string{}
	for _, f := range list {
		if _, ok := f["name"]; !ok {
			continue
		}
		n := pyStr(f["name"])
		c, _ := f["compute"].(string)
		if c == "" {
			continue
		}
		if _, dup := deps[n]; !dup {
			order = append(order, n)
		}
		var ds []string
		seen := map[string]bool{}
		for _, r := range cel.Idents(c) {
			if r.Kind == "ref" && fields[r.Head] && !seen[r.Head] {
				seen[r.Head] = true
				ds = append(ds, r.Head)
			}
		}
		deps[n] = ds
	}
	var out [][2]string
	state := map[string]int{}
	var visit func(n string, path []string)
	visit = func(n string, path []string) {
		if state[n] == 1 {
			out = append(out, [2]string{"fields/" + n + "/compute", strings.Join(append(path, n), " → ")})
			return
		}
		if _, ok := deps[n]; state[n] == 2 || !ok {
			return
		}
		state[n] = 1
		for _, d := range deps[n] {
			visit(d, append(append([]string{}, path...), n))
		}
		state[n] = 2
	}
	for _, n := range order {
		visit(n, nil)
	}
	return out
}

var numericTypes = []string{"currency", "int", "float", "percent"}
var groupable = []string{"select", "link", "check", "date", "data"}

// stackable are the field types a stacked bar splits by (stack_by, contract 0122 §1): groupable without date.
var stackable = []string{"select", "link", "check", "data"}

// shareCharts draw shares of a total (contract 0122 §5 share_aggregate).
var shareCharts = []string{"donut", "pie", "percent_bar", "stacked_bar"}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// sourceWidgetBanned are the widget keys a widget with a source cannot carry: they all describe a model.
var sourceWidgetBanned = []string{"model", "field", "filter", "group_by", "grain", "period", "aggregate", "sort", "columns", "chart", "stack_by"}

func (v *validator) dashboard(d *Dashboard, visible map[string]vis, optional map[string]bool, all map[string]vis, app string) {
	p := d.Doc.Path
	seen := map[string]bool{}
	anyPeriod, anyOutlet := false, false // a widget the date_range / outlet filter moves (contract 0122 §5)
	for i, wv := range asList(d.Raw["widgets"]) {
		w := asMap(wv)
		at := fmt.Sprintf("widgets/%d", i)
		wn := pyStr(w["name"])
		if seen[wn] {
			v.rep.add("error", p, at+"/name", "duplicate_widget", fmt.Sprintf(`widget "%s" appears twice`, wn))
		}
		seen[wn] = true
		if wif, ok := w["if"].(string); ok { // settings.<model>.<field> names a visible single model (contract 0163 §1)
			settingsRefs(v.rep.add, p, at+"/if", wif, nil, visible)
		}
		if src, _ := w["source"].(string); src != "" {
			// a source widget reads the kernel's own queue, not a model (contract 0066 as built)
			for _, k := range sourceWidgetBanned {
				if _, has := w[k]; has {
					v.rep.add("error", p, at+"/"+k, "source_conflict", fmt.Sprintf("a widget with source: %s reads the kernel's queue and takes no %s", src, k))
				}
			}
			continue
		}
		mn := pyStr(w["model"])
		if w["model"] == nil {
			mn = ""
		}
		wif, _ := w["if"].(string)
		var m *Model
		if x, ok := visible[mn]; !ok {
			owner := all[mn].app
			if _, exists := all[mn]; exists && optional[owner] {
				if !strings.Contains(wif, "app_installed('"+owner+"')") {
					v.rep.add("error", p, at+"/model", "optional_model", fmt.Sprintf(`"%s" comes from optional app "%s"; add  if: app_installed('%s')`, mn, owner, owner))
				}
				m = all[mn].m
			} else {
				v.rep.add("error", p, at+"/model", "unknown_model", fmt.Sprintf(`"%s" is not a model in this app or its dependencies%s`, mn, suggest(mn, keys(visible))))
				continue
			}
		} else {
			m = x.m
			if optional[x.app] && x.app != app && !strings.Contains(wif, "app_installed('"+x.app+"')") {
				v.rep.add("error", p, at+"/model", "optional_model", fmt.Sprintf(`"%s" comes from optional app "%s"; add  if: app_installed('%s')`, mn, x.app, x.app))
			}
		}
		if m.Raw["single"] == true && str(w, "type") == "chart" {
			v.rep.add("error", p, at+"/model", "widget_single_model", fmt.Sprintf(`%s is a single (settings) model: it holds one record, so a chart has nothing to group; show its value in a number widget (contract 0112)`, mn))
		}
		fields := fieldMap(m)
		known := union(fieldNames(m), SystemFields)
		need := func(key string, val any, kinds []string, what string) map[string]any {
			if val == nil {
				return nil
			}
			vs := pyStr(val)
			if !known[vs] {
				v.rep.add("error", p, at+"/"+key, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, vs, mn, suggest(vs, boolKeys(known))))
				return nil
			}
			f := fields[vs]
			if f != nil && noValueType(str(f, "type")) { // contract 0111 §2, §4: never an axis, a value, a column or a sort
				v.rep.add("error", p, at+"/"+key, "no_value_field", noValueMsg(vs, str(f, "type")))
				return nil
			}
			if kinds != nil && f != nil && !contains(kinds, str(f, "type")) {
				v.rep.add("error", p, at+"/"+key, "bad_field_type", fmt.Sprintf(`"%s" is %s; %s`, vs, pyStr(f["type"]), what))
			}
			return f
		}
		agg := "count"
		if a, ok := w["aggregate"]; ok {
			agg = pyStr(a)
		}
		var kinds []string
		if agg != "count" {
			kinds = numericTypes
		}
		need("field", w["field"], kinds, fmt.Sprintf("%s needs a number field (%s)", agg, strings.Join(numericTypes, ", ")))
		chart := str(w, "chart")
		var g map[string]any
		if chart == "heatmap" {
			// day of the week by hour of a datetime (contract 0122 §1)
			g = need("group_by", w["group_by"], nil, "")
			if gb := pyStr(w["group_by"]); w["group_by"] != nil && known[gb] {
				ok := g != nil && str(g, "type") == "datetime" || g == nil && (gb == "created_at" || gb == "modified_at")
				if !ok {
					typ := "a system field"
					if g != nil {
						typ = pyStr(g["type"])
					}
					v.rep.add("error", p, at+"/group_by", "heatmap_needs_datetime", fmt.Sprintf(`a heatmap groups by a datetime field (day of week by hour); "%s" is %s`, gb, typ))
				}
			}
		} else {
			g = need("group_by", w["group_by"], groupable, "group by a select, link, check, date or data field")
		}
		if gr, _ := w["grain"].(string); gr != "" && (g == nil || str(g, "type") != "date") {
			v.rep.add("error", p, at+"/grain", "grain_without_date", "grain only applies when group_by is a date field")
		}
		if chart != "heatmap" && g != nil && str(g, "type") == "date" && (w["grain"] == nil || w["grain"] == "") {
			v.rep.add("warn", p, at+"/grain", "missing_grain", "date grouping without grain uses one bar per day; set grain: week or month")
		}
		if (chart == "line" || chart == "area") && g != nil && str(g, "type") != "date" {
			v.rep.add("warn", p, at+"/chart", "line_without_time", chart+" charts read as a trend over time; group by a date field or use bar")
		}
		need("stack_by", w["stack_by"], stackable, "stack by a select, link, check or data field")
		if w["stack_by"] != nil && chart != "stacked_bar" {
			v.rep.add("warn", p, at+"/stack_by", "ignored", "stack_by only applies to chart: stacked_bar")
		}
		if contains(shareCharts, chart) && (agg == "avg" || agg == "min" || agg == "max") {
			v.rep.add("warn", p, at+"/aggregate", "share_aggregate", fmt.Sprintf("%s shows shares of a total; %s values do not add up, use count or sum", chart, agg))
		}
		if pr, _ := w["period"].(string); pr != "" {
			anyPeriod = true
		}
		if mn == "outlet" {
			anyOutlet = true
		}
		for _, f := range fields {
			if str(f, "type") == "link" && str(f, "to") == "outlet" {
				anyOutlet = true
			}
		}
		need("period", w["period"], []string{"date", "datetime"}, "period needs a date field")
		for j, c := range asList(w["columns"]) {
			need(fmt.Sprintf("columns/%d", j), c, nil, "")
		}
		srt := strings.TrimLeft(str(w, "sort"), "-")
		if srt != "" && !(str(w, "type") == "chart" && (srt == "value" || srt == "label")) {
			need("sort", srt, nil, "")
		}
		if str(w, "type") == "number" && w["group_by"] != nil && w["group_by"] != "" {
			v.rep.add("warn", p, at+"/group_by", "ignored", "number widgets ignore group_by")
		}
		if fx, ok := w["filter"]; ok {
			v.expr(p, at+"/filter", fx, fields, visible)
		}
	}
	for i, fv := range asList(d.Raw["filters"]) {
		at := fmt.Sprintf("filters/%d", i)
		switch pyStr(fv) {
		case "outlet":
			if _, ok := visible["outlet"]; !ok {
				v.rep.add("error", p, at, "no_outlet_model", "the outlet filter needs the model outlet in this app or its dependencies")
			} else if !anyOutlet {
				v.rep.add("warn", p, at, "filter_unused", "no widget follows the outlet filter: none of their models is outlet or links to it")
			}
		case "date_range":
			if !anyPeriod {
				v.rep.add("warn", p, at, "filter_unused", "no widget follows the date_range filter: give a widget period: <date field>")
			}
		}
	}
}

// actionNames lists the names of the model's actions.
func actionNames(m *Model) []string {
	var out []string
	for _, a := range asList(m.Raw["actions"]) {
		out = append(out, pyStr(asMap(a)["name"]))
	}
	return out
}

// MemberRole is the pseudo-role every member holds next to their own role (contract 0074 §1).
const MemberRole = "member"

// MemberActions are the actions a member grant may give (contract 0074 §2): a person works on their own records;
// cancel, amend, export, import and customize stay with the roles that decide for the business.
var MemberActions = map[string]bool{"read": true, "create": true, "write": true, "delete": true, "submit": true, "print": true}

// memberGrant checks permissions/i of a model granted to the member pseudo-role (contract 0074 §2): it must carry an
// if: that reads user.name (the person's own records), and only the member actions.
func (v *validator) memberGrant(p string, i int, g map[string]any) {
	cond, _ := g["if"].(string)
	if !MemberScoped(cond) {
		v.rep.add("error", p, fmt.Sprintf("permissions/%d/if", i), "member_grant_unscoped", "a member grant needs an if: where every || branch requires <field> == user.name (the person's own records, contract 0074)")
	}
	for _, a := range []string{"cancel", "amend", "export", "import", "customize", "rename"} {
		if g[a] == true {
			v.rep.add("error", p, fmt.Sprintf("permissions/%d/%s", i, a), "member_grant_action", fmt.Sprintf(`a member grant cannot give %s; only read, create, write, delete, submit and print (contract 0074)`, a))
		}
	}
}

// memberTerm is one conjunct naming the person's own records: <field> == user.name or user.name == <field>.
var memberTerm = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_.]*\s*==\s*user\.name|user\.name\s*==\s*[A-Za-z_][A-Za-z0-9_.]*)$`)

// MemberScoped reports whether cond limits a member grant to the person's own records (contract 0074 §2): every
// top-level || branch has a top-level && term <field> == user.name. A test such as user.name != "" or
// "employee == user.name || released" does not. The same rule as member_scoped in rangka_validate.py; the engine applies it too.
func MemberScoped(cond string) bool {
	branches := splitTop(cond, "||")
	if len(branches) == 0 {
		return false
	}
	for _, b := range branches {
		ok := false
		for _, t := range splitTop(b, "&&") {
			ok = ok || memberTerm.MatchString(stripParens(t))
		}
		if !ok {
			return false
		}
	}
	return true
}

// splitTop splits s on op outside parentheses, brackets and quotes; parts are trimmed.
func splitTop(s, op string) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case depth == 0 && strings.HasPrefix(s[i:], op):
			out = append(out, strings.TrimSpace(s[start:i]))
			i += len(op) - 1
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

// stripParens drops parentheses that wrap the whole of s.
func stripParens(s string) string {
	for strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		inner := s[1 : len(s)-1]
		depth := 0
		whole := true
		for _, c := range inner {
			if c == '(' {
				depth++
			} else if c == ')' {
				depth--
				if depth < 0 {
					whole = false
					break
				}
			}
		}
		if !whole || depth != 0 {
			break
		}
		s = strings.TrimSpace(inner)
	}
	return s
}
