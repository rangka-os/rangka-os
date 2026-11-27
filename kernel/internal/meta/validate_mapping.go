package meta

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Validation of connector field mappings (contract 0081 §3): the same checks, order and messages as
// check_mappings in rangka_validate.py.

// mappingNumber and mappingText are the target types a literal is checked against (§3 mapping_field_type).
var (
	mappingNumber = map[string]bool{"int": true, "float": true, "currency": true, "percent": true, "rating": true, "money": true}
	mappingText   = map[string]bool{"data": true, "text": true, "select": true, "link": true, "date": true, "datetime": true, "phone": true}
)

var (
	celTextLit   = regexp.MustCompile(`^(?:'([^'\\]*)'|"([^"\\]*)")$`)
	celNumberLit = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)
)

// celLiteral classifies an expression that is only a literal: "text" (with its value), "number", "bool"; "" otherwise.
func celLiteral(expr string) (string, string) {
	e := strings.TrimSpace(expr)
	if m := celTextLit.FindStringSubmatch(e); m != nil {
		return "text", m[1] + m[2]
	}
	if celNumberLit.MatchString(e) {
		return "number", e
	}
	if e == "true" || e == "false" {
		return "bool", e
	}
	return "", ""
}

// yamlLiteral classifies a literal value of a mapping file (a value-map value, a default, a non-string pair).
func yamlLiteral(v any) (string, string) {
	switch t := v.(type) {
	case string:
		return "text", t
	case bool:
		return "bool", fmt.Sprint(t)
	case int, int64, float64:
		return "number", pyStr(t)
	}
	return "", ""
}

var literalWord = map[string]string{"text": "text", "number": "a number", "bool": "true/false"}

func (v *validator) validateMappings() {
	all := v.allModels()
	seen := map[string]string{}
	for _, m := range v.reg.mappingFiles {
		first, dup := "", false
		if m.App != "" {
			first, dup = seen[m.Name]
			if !dup {
				seen[m.Name] = m.App
			}
		}
		if v.skip(m.App) {
			continue
		}
		if dup {
			v.rep.extra("error", m.Doc.Path, "(root)", "duplicate_mapping", fmt.Sprintf(`mapping "%s" is already shipped by %s; a site file mappings/%s.rk may replace it, a second unit may not`, m.Name, first, m.Name))
			continue
		}
		v.mapping(m, all)
	}
}

// mappingOptions are the option values of a select field of model target: the model's own and those its company
// overlay adds (options: {<field>: [...]}).
func (v *validator) mappingOptions(target string, f map[string]any) []string {
	var out []string
	for _, o := range asList(f["options"]) {
		if s, ok := asMap(o)["value"].(string); ok {
			out = append(out, s)
		}
	}
	if d := v.reg.Overlays[target]; d != nil && v.reg.Site != nil {
		o := asMap(d.Data)
		if o != nil && o["model"] == target {
			for _, x := range asList(asMap(o["options"])[str(f, "name")]) {
				if s, ok := asMap(x)["value"].(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func (v *validator) mapping(m *Mapping, all map[string]vis) {
	raw, p := m.Raw, m.Doc.Path
	v.schemaErr("mapping", m.Doc)
	if got, ok := raw["name"].(string); !ok || got != m.Name {
		v.rep.extra("error", p, "name", "name_mismatch", fmt.Sprintf(`mapping name "%s" must match the file name "%s"`, pyStr(raw["name"]), m.Name))
	}
	var declared []string
	checkRefs := false
	conns := v.reg.Connectors
	if src := asMap(raw["source"]); src != nil && len(conns) > 0 {
		if cn, ok := src["connector"].(string); ok {
			c := conns[cn]
			trig, isTrig := src["trigger"].(string)
			act, isAct := src["action"].(string)
			switch {
			case c == nil:
				v.rep.extra("error", p, "source/connector", "unknown_connector", fmt.Sprintf(`"%s" is not a connector%s`, cn, suggest(cn, keys(conns))))
			case isTrig:
				if !contains(namesOf(asMap(c.Data)["triggers"]), trig) {
					v.rep.extra("error", p, "source/trigger", "unknown_trigger", fmt.Sprintf(`connector %s has no trigger "%s"`, cn, trig))
				} else {
					declared, checkRefs = connectorSourceFields(c, trig, "")
				}
			case isAct:
				if !contains(namesOf(asMap(c.Data)["actions"]), act) {
					v.rep.extra("error", p, "source/action", "unknown_action", fmt.Sprintf(`connector %s has no action "%s"`, cn, act))
				} else {
					declared, checkRefs = connectorSourceFields(c, "", act)
				}
			}
		}
	}
	target, ok := raw["target"].(string)
	if !ok {
		return
	}
	tv, ok := all[target]
	if !ok {
		v.rep.extra("error", p, "target", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, target, suggest(target, keys(all))))
		return
	}
	fmap := fieldMap(tv.m)
	fields := asMap(raw["fields"])
	known := map[string]bool{}
	for _, d := range declared {
		known[d] = true
	}
	refs := func(where string, expr any) {
		s, ok := expr.(string)
		if !ok {
			return
		}
		v.parens(p, where, s)
		if !checkRefs {
			return
		}
		for _, ref := range MappingSourceRefs(s) {
			if !known[ref] {
				v.rep.extra("error", p, where, "mapping_source_field", fmt.Sprintf(`"%s" is not a field of %s%s`, ref, m.Source(), suggest(ref, sortedStrings(declared))))
			}
		}
	}
	for _, fk := range sortedKeys(fields) {
		w := "fields/" + fk
		val := fields[fk]
		f, exists := fmap[fk]
		writable := exists
		if !exists {
			v.rep.extra("error", p, w, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, fk, target))
		} else if t := str(f, "type"); t == "table" || truthy(f["compute"]) {
			what := "computed"
			if t == "table" {
				what = "table"
			}
			v.rep.extra("error", p, w, "mapping_field_type", fmt.Sprintf(`"%s" is a %s field: a mapping cannot write it`, fk, what))
			writable = false
		}
		vm := asMap(val)
		if vm != nil {
			refs(w+"/from", vm["from"])
		} else {
			refs(w, val)
		}
		if !writable {
			continue
		}
		if vm != nil {
			values := asMap(vm["values"])
			for _, k := range sortedKeys(values) {
				v.mappingLiteral(p, w+"/values/"+k, fk, target, f, values[k], false)
			}
			if d, has := vm["default"]; has {
				v.mappingLiteral(p, w+"/default", fk, target, f, d, false)
			}
			continue
		}
		v.mappingLiteral(p, w, fk, target, f, val, true)
	}
	if key, ok := raw["key"].(string); ok {
		f, exists := fmap[key]
		_, mapped := fields[key]
		switch {
		case !exists:
			v.rep.extra("error", p, "key", "unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, key, target))
		case !mapped:
			v.rep.extra("error", p, "key", "mapping_key", fmt.Sprintf(`key "%s" is not one of the mapped fields`, key))
		case f["unique"] != true:
			v.rep.extra("warn", p, "key", "mapping_key_unique", fmt.Sprintf(`key "%s" is not unique: true on %s; two records may share it and the first found is updated`, key, target))
		}
	}
	if fields != nil {
		done := map[string]bool{}
		for _, x := range asList(tv.m.Raw["fields"]) {
			f := asMap(x)
			n, ok := f["name"].(string)
			if !ok || done[n] {
				continue
			}
			done[n] = true
			if _, mapped := fields[n]; mapped || f["required"] != true || hasDefault(f) || truthy(f["compute"]) || str(f, "type") == "table" {
				continue
			}
			v.rep.extra("error", p, "fields", "mapping_required", fmt.Sprintf(`required field "%s" of %s is not mapped: a new record would be refused`, n, target))
		}
	}
}

// mappingLiteral checks a literal written for target field fk: its kind against the field's type, and a text against
// a select field's options. expr says the value is a pair's own value (a string there is CEL, checked only when it is
// a plain literal); else it is a value-map value or default (a string there is the value itself).
func (v *validator) mappingLiteral(p, where, fk, target string, f map[string]any, val any, expr bool) {
	kind, lit := yamlLiteral(val)
	if s, ok := val.(string); ok && expr {
		kind, lit = celLiteral(s)
	}
	if kind == "" {
		return
	}
	t := str(f, "type")
	fits := true
	switch {
	case mappingNumber[t]:
		fits = kind == "number"
	case t == "check":
		fits = kind == "bool"
	case mappingText[t]:
		fits = kind == "text"
	}
	if !fits {
		v.rep.extra("error", p, where, "mapping_field_type", fmt.Sprintf(`"%s" is a %s field: %s does not fit`, fk, t, literalWord[kind]))
		return
	}
	if kind == "text" && t == "select" {
		opts := v.mappingOptions(target, f)
		if len(opts) > 0 && !contains(opts, lit) {
			v.rep.extra("error", p, where, "mapping_option", fmt.Sprintf(`"%s" is not an option of %s (%s)`, lit, fk, strings.Join(opts, ", ")))
		}
	}
}

// mappingStep checks a flow's map: step (§3 "In flows").
func (v *validator) mappingStep(p, w string, st map[string]any) {
	name, ok := st["map"].(string)
	if !ok {
		return
	}
	m := v.reg.Mappings[name]
	if m == nil {
		v.rep.extra("error", p, w+"/map", "unknown_mapping", fmt.Sprintf(`"%s" is not a mapping%s`, name, suggest(name, keys(v.reg.Mappings))))
		return
	}
	if _, has := st["from"]; !has && (!m.SourceIsTrigger || v.flowOn != m.Source()) {
		on := v.flowOn
		if on == "" {
			on = "no connector trigger"
		}
		v.rep.extra("error", p, w+"/map", "mapping_source_mismatch", fmt.Sprintf(`mapping %s reads %s but this flow runs on %s; add from: or use a mapping of that trigger`, name, m.Source(), on))
	}
}

func sortedStrings(l []string) []string {
	out := append([]string{}, l...)
	sort.Strings(out)
	return out
}

// CheckMapping validates a mapping draft (the parsed file the Console is editing) against reg with the checks of a
// file (contract 0081 §5 preview); items name the file mappings/<stem>.rk.
func CheckMapping(reg *Registry, schemas *schema.Set, raw map[string]any, stem string) (*Mapping, []Item) {
	path := "mappings/" + stem + ".rk"
	d := &rk.Doc{Path: path, Data: raw}
	m := ParseMapping("", stem, path, raw, d)
	rep := NewReport(".")
	v := &validator{reg: reg, rep: rep, S: schemas, only: map[string]bool{}}
	v.mapping(m, v.allModels())
	return m, rep.All()
}

// hasDefault reports a field default, 0 and false included (only an absent, null or empty text default is none).
func hasDefault(f map[string]any) bool {
	d, ok := f["default"]
	return ok && d != nil && d != ""
}
