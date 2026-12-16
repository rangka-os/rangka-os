package meta

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
)

// Reports (contract 0120): reports/<name>.rk in a module, an app or the site. A pivot report groups one model's records
// into rows and columns with totals; a query report runs one read-only SQL statement over the models it lists. A site
// report replaces a unit's report of the same name; of two units the first keeps the name (duplicate_report).

// ReportDef is one report file.
type ReportDef struct {
	Name, App   string // App is "" for a site report; Name is the file stem
	Label       Label
	Description Label
	Type        string // pivot | query
	Roles       []string
	// pivot
	Model, Filter string
	Rows, Cols    []string // axes: field or field:grain
	Values        []string // count, or sum|avg|min|max:<field>
	// query
	Models  []string
	Params  []ReportParam
	Query   string
	Columns []ReportColumn
	Raw     map[string]any
	Doc     *rk.Doc
	File    string // the registry Docs key: <unit prefix>/reports/<name>.rk or reports/<name>.rk
}

// ReportParam is a query report's :name parameter.
type ReportParam struct {
	Name, Type, To string
	Label          Label
	Required       bool
	Default        any
	HasDefault     bool
	Options        []Option
}

// ReportColumn is a column a query report's statement returns.
type ReportColumn struct {
	Name, Format, To string
	Label            Label
	Total            bool
}

// Limits of a report (contract 0120 §2, §3; the schema holds the same numbers).
const (
	ReportMaxRows   = 3
	ReportMaxCols   = 2
	ReportMaxValues = 6
)

// ReportGrains are the date grains of a pivot axis.
var ReportGrains = []string{"day", "week", "month", "quarter", "year"}

// ReportAxisTypes are the field types a pivot row or column may group by.
var ReportAxisTypes = map[string]bool{"data": true, "int": true, "check": true, "select": true, "link": true, "date": true,
	"datetime": true, "rating": true, "email": true, "phone": true, "npwp": true, "barcode": true, "time": true}

// ReportValueTypes are the field types sum, avg, min and max read (as GET /aggregate, contract 0018 §4).
var ReportValueTypes = map[string]bool{"currency": true, "int": true, "float": true, "percent": true}

// ReportParamTypes and ReportFormats are the query report parameter types and column formats.
var (
	ReportParamTypes = []string{"text", "int", "number", "currency", "date", "check", "select", "link"}
	ReportFormats    = []string{"text", "int", "number", "currency", "percent", "date", "datetime", "check", "link"}
)

// ReportDateDefaults are the words a date parameter's default may be besides an ISO date.
var ReportDateDefaults = []string{"today", "month_start", "year_start"}

// SplitAxis splits "posting_date:month" into its field and grain ("" when none).
func SplitAxis(axis string) (string, string) {
	f, g, _ := strings.Cut(axis, ":")
	return f, g
}

// ReportSystemAxis reports whether name is a kernel column a pivot of m may group by, and its type.
func ReportSystemAxis(m map[string]any, name string) (string, bool) {
	switch name {
	case "created_at", "modified_at":
		return "datetime", true
	case "created_by":
		return "data", true
	case "status", "docstatus":
		if m["is_submittable"] == true {
			return "data", true
		}
	}
	return "", false
}

// ParseReport reads a report from its parsed data.
func ParseReport(app, stem, file string, raw map[string]any, doc *rk.Doc) *ReportDef {
	if raw == nil {
		raw = map[string]any{}
	}
	r := &ReportDef{Name: stem, App: app, Label: label(raw["label"]), Description: label(raw["description"]), Type: str(raw, "type"),
		Model: str(raw, "model"), Filter: str(raw, "filter"), Query: str(raw, "query"), Raw: raw, Doc: doc, File: file}
	strs := func(k string) []string {
		var out []string
		for _, x := range asList(raw[k]) {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	r.Roles, r.Rows, r.Values, r.Models = strs("roles"), strs("rows"), strs("values"), strs("models")
	if r.Type == "pivot" {
		r.Cols = strs("columns")
	}
	for _, x := range asList(raw["params"]) {
		pm := asMap(x)
		if pm == nil {
			continue
		}
		d, has := pm["default"]
		p := ReportParam{Name: str(pm, "name"), Type: str(pm, "type"), To: str(pm, "to"), Label: label(pm["label"]),
			Required: pm["required"] == true, Default: d, HasDefault: has && d != nil}
		for _, o := range asList(pm["options"]) {
			om := asMap(o)
			if om != nil {
				p.Options = append(p.Options, Option{Value: str(om, "value"), Label: label(om["label"])})
			}
		}
		r.Params = append(r.Params, p)
	}
	if r.Type == "query" {
		for _, x := range asList(raw["columns"]) {
			cm := asMap(x)
			if cm == nil {
				continue
			}
			c := ReportColumn{Name: str(cm, "name"), Format: str(cm, "format"), To: str(cm, "to"), Label: label(cm["label"]), Total: cm["total"] == true}
			if c.Format == "" {
				c.Format = "text"
			}
			r.Columns = append(r.Columns, c)
		}
	}
	return r
}

// loadReports reads dir/reports/*.rk of a unit (app set) or of the site (app "").
func (r *Registry) loadReports(ld *loader, app, root, docPrefix string) {
	for _, e := range rk.ListDir(filepath.Join(root, "reports")) {
		if d := ld.load(e.Path); d != nil {
			key := docPrefix + "reports/" + e.Stem + ".rk"
			r.reportFiles = append(r.reportFiles, ParseReport(app, e.Stem, key, asMap(d.Data), d))
			r.Docs[key] = d
		}
	}
}

// resolveReports fills Reports: a site report replaces a unit's of the same name; of two units the first keeps it.
func (r *Registry) resolveReports() {
	r.Reports = map[string]*ReportDef{}
	for _, x := range r.reportFiles {
		old := r.Reports[x.Name]
		if old == nil || (x.App == "" && old.App != "") {
			r.Reports[x.Name] = x
		}
	}
}

// Report returns a report of an installed unit or of the site whose models are installed, or nil.
func (r *Registry) Report(name string) *ReportDef {
	x := r.Reports[name]
	if x == nil || (x.App != "" && !r.Installed[x.App]) {
		return nil
	}
	for _, m := range x.ReadModels() {
		if r.Model(m) == nil {
			return nil
		}
	}
	return x
}

// ReportList returns the reports Report returns, sorted by name.
func (r *Registry) ReportList() []*ReportDef {
	var out []*ReportDef
	for _, n := range sortedKeysM(r.Reports) {
		if x := r.Report(n); x != nil {
			out = append(out, x)
		}
	}
	return out
}

// UnitReport is the first module's or app's report file of that name, ignoring a site file that replaces it.
func (r *Registry) UnitReport(name string) *ReportDef {
	for _, x := range r.reportFiles {
		if x.Name == name && x.App != "" {
			return x
		}
	}
	return nil
}

// ReadModels are the models the report reads: the pivot's model, or the query's models.
func (x *ReportDef) ReadModels() []string {
	if x.Type == "pivot" {
		if x.Model == "" {
			return nil
		}
		return []string{x.Model}
	}
	return x.Models
}

// ---------- validation (the same checks, order and messages as check_reports in rangka_validate.py)

func (v *validator) validateReports() {
	all := v.allModels()
	seen := map[string]string{}
	for _, x := range v.reg.reportFiles {
		first, dup := "", false
		if x.App != "" {
			first, dup = seen[x.Name]
			if !dup {
				seen[x.Name] = x.App
			}
		}
		if v.skip(x.App) {
			continue
		}
		if dup {
			v.rep.extra("error", x.Doc.Path, "(root)", "duplicate_report", fmt.Sprintf(`report "%s" is already shipped by %s; a site file reports/%s.rk may replace it, a second unit may not`, x.Name, first, x.Name))
			continue
		}
		v.report(x, all)
	}
}

func (v *validator) report(x *ReportDef, all map[string]vis) {
	raw, p := x.Raw, x.Doc.Path
	v.schemaErr("report", x.Doc)
	if got, ok := raw["name"].(string); !ok || got != x.Name {
		v.rep.extra("error", p, "name", "name_mismatch", fmt.Sprintf(`report name "%s" must match the file name "%s"`, pyStr(raw["name"]), x.Name))
	}
	switch raw["type"] {
	case "pivot":
		v.pivotReport(x, all)
	case "query":
		v.queryReport(x, all)
	}
}

func (v *validator) pivotReport(x *ReportDef, all map[string]vis) {
	raw, p := x.Raw, x.Doc.Path
	model, ok := raw["model"].(string)
	if !ok {
		return
	}
	mv, ok := all[model]
	if !ok {
		v.rep.extra("error", p, "model", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, model, suggest(model, keys(all))))
		return
	}
	if mv.m.Raw["is_child"] == true {
		v.rep.extra("error", p, "model", "report_child_model", fmt.Sprintf(`%s is a child model: its rows are read through their parent; report on the parent or write a query report`, model))
		return
	}
	if mv.m.Raw["single"] == true {
		v.rep.extra("error", p, "model", "report_single_model", fmt.Sprintf(`%s is a single (settings) model: it holds one record, so there is nothing to pivot; read it in a query report (contract 0112)`, model))
		return
	}
	v.parens(p, "filter", raw["filter"])
	fmap := fieldMap(mv.m)
	used := map[string]string{}
	for _, key := range []string{"rows", "columns"} {
		for i, a := range asList(raw[key]) {
			axis, ok := a.(string)
			if !ok {
				continue
			}
			w := fmt.Sprintf("%s/%d", key, i)
			name, grain := SplitAxis(axis)
			typ := ""
			if f, ok := fmap[name]; ok {
				typ = str(f, "type")
			} else if t, ok := ReportSystemAxis(mv.m.Raw, name); ok {
				typ = t
			} else {
				v.rep.extra("error", p, w, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, name, model))
				continue
			}
			if !ReportAxisTypes[typ] {
				v.rep.extra("error", p, w, "report_axis_type", fmt.Sprintf(`"%s" is a %s field: rows and columns group by a select, link, yes/no, number, date or short text (data) field`, name, typ))
				continue
			}
			if grain != "" && typ != "date" && typ != "datetime" {
				v.rep.extra("error", p, w, "report_grain", fmt.Sprintf(`"%s" is a %s field: a grain (:%s) is only for a date field`, name, typ, grain))
			}
			if prev, dup := used[name]; dup {
				v.rep.extra("error", p, w, "report_axis_duplicate", fmt.Sprintf(`"%s" is already used at %s`, name, prev))
				continue
			}
			used[name] = w
		}
	}
	for i, x := range asList(raw["values"]) {
		s, ok := x.(string)
		if !ok {
			continue
		}
		kind, field, has := strings.Cut(s, ":")
		if !has || kind == "count" {
			continue
		}
		w := fmt.Sprintf("values/%d", i)
		f, ok := fmap[field]
		if !ok {
			v.rep.extra("error", p, w, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, field, model))
			continue
		}
		if t := str(f, "type"); !ReportValueTypes[t] {
			v.rep.extra("error", p, w, "report_value_type", fmt.Sprintf(`%s needs a number field (currency, int, float, percent); "%s" is %s`, kind, field, t))
		}
	}
}

func (v *validator) queryReport(x *ReportDef, all map[string]vis) {
	raw, p := x.Raw, x.Doc.Path
	for i, m := range asList(raw["models"]) {
		if s, ok := m.(string); ok {
			if _, known := all[s]; !known {
				v.rep.extra("error", p, fmt.Sprintf("models/%d", i), "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, s, suggest(s, keys(all))))
			} else if isVirtual(all, s) { // contract 0157 §5
				v.rep.extra("error", p, fmt.Sprintf("models/%d", i), "virtual_write", virtualWriteMsg(s, "a query report has no view of it to read"))
			}
		}
	}
	declared := map[string]bool{}
	var order []string
	at := map[string]int{} // a parameter's index in params
	for i, x := range asList(raw["params"]) {
		pm := asMap(x)
		name, ok := pm["name"].(string)
		if !ok {
			continue
		}
		w := fmt.Sprintf("params/%d", i)
		if declared[name] {
			v.rep.extra("error", p, w+"/name", "report_param_duplicate", fmt.Sprintf(`parameter "%s" is declared twice`, name))
			continue
		}
		declared[name] = true
		order = append(order, name)
		at[name] = i
		typ := str(pm, "type")
		switch {
		case typ == "select" && len(asList(pm["options"])) == 0:
			v.rep.extra("error", p, w, "report_param_options", fmt.Sprintf(`select parameter "%s" needs options`, name))
		case typ == "link":
			if to, ok := pm["to"].(string); !ok {
				v.rep.extra("error", p, w, "report_param_link", fmt.Sprintf(`link parameter "%s" needs to: (the model it names a record of)`, name))
			} else if _, known := all[to]; !known {
				v.rep.extra("error", p, w+"/to", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, to, suggest(to, keys(all))))
			}
		}
		if d, has := pm["default"]; has && d != nil {
			if why := ReportDefaultProblem(typ, d, asList(pm["options"])); why != "" {
				v.rep.extra("error", p, w+"/default", "report_param_default", fmt.Sprintf(`default of "%s" %s`, name, why))
			}
		}
	}
	var used []string
	if q, ok := raw["query"].(string); ok {
		st, err := sqlcheck.CheckReport(q, nil)
		if err != nil {
			v.rep.extra("error", p, "query", "report_query", fmt.Sprintf("the statement is not allowed: %s (contract 0120 §3)", err.Error()))
		} else {
			used = st.Names()
			for _, n := range used {
				if !declared[n] {
					v.rep.extra("error", p, "query", "report_param_unknown", fmt.Sprintf(`:%s is not a declared parameter%s`, n, suggest(n, order)))
				}
			}
		}
		if err == nil {
			for _, n := range order {
				if !contains(used, n) {
					v.rep.extra("warn", p, fmt.Sprintf("params/%d", at[n]), "report_param_unused", fmt.Sprintf(`parameter "%s" is not used by the statement`, n))
				}
			}
		}
	}
	cols := map[string]bool{}
	for i, x := range asList(raw["columns"]) {
		cm := asMap(x)
		name, ok := cm["name"].(string)
		if !ok {
			continue
		}
		w := fmt.Sprintf("columns/%d", i)
		if cols[name] {
			v.rep.extra("error", p, w+"/name", "report_column_duplicate", fmt.Sprintf(`column "%s" is listed twice`, name))
			continue
		}
		cols[name] = true
		format := str(cm, "format")
		if format == "" {
			format = "text"
		}
		if format == "link" {
			if to, ok := cm["to"].(string); !ok {
				v.rep.extra("error", p, w, "report_column_link", fmt.Sprintf(`link column "%s" needs to: (the model it names a record of)`, name))
			} else if _, known := all[to]; !known {
				v.rep.extra("error", p, w+"/to", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, to, suggest(to, keys(all))))
			}
		}
		if cm["total"] == true && format != "int" && format != "number" && format != "currency" {
			v.rep.extra("error", p, w+"/total", "report_column_total", fmt.Sprintf(`column "%s" is %s: only an int, number or currency column has a total`, name, format))
		}
	}
}

// ReportDefaultProblem says why d is not a fitting default for a parameter of typ ("" when it fits).
func ReportDefaultProblem(typ string, d any, options []any) string {
	switch typ {
	case "int":
		if f, ok := d.(float64); ok && f == float64(int64(f)) {
			return ""
		}
		if _, ok := d.(int); ok {
			return ""
		}
		if _, ok := d.(int64); ok {
			return ""
		}
		return "is not a whole number"
	case "number", "currency":
		switch d.(type) {
		case int, int64, float64:
			return ""
		}
		return "is not a number"
	case "check":
		if _, ok := d.(bool); ok {
			return ""
		}
		return "is not true or false"
	case "date":
		s, ok := d.(string)
		if ok && (contains(ReportDateDefaults, s) || isISODate(s)) {
			return ""
		}
		return "is not a date (YYYY-MM-DD, today, month_start or year_start)"
	case "select":
		s, _ := d.(string)
		for _, o := range options {
			if str(asMap(o), "value") == s && s != "" {
				return ""
			}
		}
		return "is not one of the options"
	}
	if _, ok := d.(string); ok {
		return ""
	}
	return "is not text"
}

func isISODate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i, c := range s {
		if i != 4 && i != 7 && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
