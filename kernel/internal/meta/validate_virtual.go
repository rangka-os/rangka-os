package meta

import (
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
)

// virtualModels checks virtual models (contract 0157 §6; rangka_validate.py check_virtual_models): the keys a virtual
// model cannot have, its fields, key, field paths, input words, its connector's actions (with --connectors) or its
// statement; and on every model, table fields, multilinks and on_delete into a virtual model.
func (v *validator) virtualModels(all map[string]vis) {
	conns := v.reg.Connectors
	for _, mn := range sortedKeysM(all) {
		x := all[mn]
		if v.skip(x.app) || x.own == nil || x.own.Doc == nil {
			continue
		}
		p, raw := x.own.Doc.Path, x.own.Raw
		fields := map[string]map[string]any{}
		for _, fv := range asList(raw["fields"]) {
			if f := asMap(fv); f != nil {
				if n, ok := f["name"].(string); ok {
					fields[n] = f
				}
			}
		}
		if vm := asMap(raw["virtual"]); vm != nil {
			v.virtualModel(p, raw, vm, fields, all, conns)
		}
		for i, fv := range asList(raw["fields"]) {
			f := asMap(fv)
			if f == nil {
				continue
			}
			at := fmt.Sprintf("fields/%d", i)
			typ := pyStr(f["type"])
			if of, ok := f["of"].(string); ok && typ == "table" && isVirtual(all, of) {
				v.rep.extra("error", p, at+"/of", "virtual_link", fmt.Sprintf(`"%s" is a virtual model: its rows are not stored, so a table field cannot hold them (contract 0157 §5)`, of))
			}
			to, _ := f["to"].(string)
			if typ == "multilink" && isVirtual(all, to) {
				v.rep.extra("error", p, at+"/to", "virtual_link", fmt.Sprintf(`"%s" is a virtual model: a multilink needs stored records (contract 0157 §5)`, to))
			}
			if _, has := f["on_delete"]; has && typ == "link" && isVirtual(all, to) {
				v.rep.extra("error", p, at+"/on_delete", "virtual_link", fmt.Sprintf(`"%s" is a virtual model: its records are never deleted here, so on_delete has nothing to act on (contract 0157 §5)`, to))
			}
		}
	}
}

func isVirtual(all map[string]vis, mn string) bool {
	x, ok := all[mn]
	return ok && x.m != nil && asMap(x.m.Raw["virtual"]) != nil
}

func (v *validator) virtualModel(p string, raw, vm map[string]any, fields map[string]map[string]any, all map[string]vis, conns map[string]*rk.Doc) {
	for _, k := range VirtualConflicts {
		val, has := raw[k]
		if unset(val, has) {
			continue
		}
		v.rep.extra("error", p, k, "virtual_conflict", fmt.Sprintf("a virtual model has no table and is read-only; drop %s (contract 0157 §5)", k))
	}
	for i, fv := range asList(raw["fields"]) {
		f := asMap(fv)
		if f == nil {
			continue
		}
		if t := pyStr(f["type"]); VirtualRefusedTypes[t] {
			v.rep.extra("error", p, fmt.Sprintf("fields/%d/type", i), "virtual_field", fmt.Sprintf("a virtual model's field cannot be %s: a source gives no plain value for it (contract 0157 §6)", t))
		}
		if _, has := f["compute"]; has {
			v.rep.extra("error", p, fmt.Sprintf("fields/%d/compute", i), "virtual_field", "a virtual model's fields are read from the source and never computed; drop compute (contract 0157 §1)")
		}
	}
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	if k, ok := vm["key"].(string); ok {
		if f, known := fields[k]; !known {
			v.rep.extra("error", p, "virtual/key", "virtual_key", fmt.Sprintf(`"%s" is not a field of this model; key names the field whose value is a record's name`, k))
		} else if t := pyStr(f["type"]); !VirtualKeyTypes[t] {
			v.rep.extra("error", p, "virtual/key", "virtual_key", fmt.Sprintf(`"%s" is a %s field; key must be a data, int, barcode, email, phone, select or link field`, k, t))
		}
	}
	for _, k := range sortedKeys(asMap(vm["fields"])) {
		if _, known := fields[k]; !known {
			v.rep.extra("error", p, "virtual/fields/"+k, "virtual_fields", fmt.Sprintf(`"%s" is not a field of this model%s`, k, suggest(k, names)))
		}
	}
	source := pyStr(vm["source"])
	if source == "connector" {
		for _, part := range []string{"list", "get"} {
			call := asMap(vm[part])
			for _, k := range sortedKeys(asMap(call["input"])) {
				val := asMap(call["input"])[k]
				w := "virtual/" + part + "/input/" + k
				kind, arg := VirtualInputWord(val)
				switch {
				case kind == "":
					if _, isText := val.(string); isText {
						v.rep.extra("error", p, w, "virtual_input", fmt.Sprintf(`input %s: "%s" is not q, name, filter.<field> or a fixed value (a number, true/false or a quoted 'text')`, k, pyStr(val)))
					}
				case kind == "name" && part == "list":
					v.rep.extra("error", p, w, "virtual_input", fmt.Sprintf("input %s: name is the record's name, known only in get", k))
				case kind == "filter":
					if _, known := fields[arg]; !known {
						v.rep.extra("error", p, w, "virtual_input", fmt.Sprintf(`input %s: "%s" is not a field of this model`, k, arg))
					}
				}
			}
		}
		if len(conns) > 0 {
			v.virtualConnector(p, vm, conns)
		}
	}
	if source == "query" {
		for i, mv := range asList(vm["models"]) {
			s, ok := mv.(string)
			if !ok {
				continue
			}
			if _, known := all[s]; !known {
				v.rep.extra("error", p, fmt.Sprintf("virtual/models/%d", i), "virtual_query", fmt.Sprintf(`"%s" is not a model%s`, s, suggest(s, keys(all))))
			} else if isVirtual(all, s) {
				v.rep.extra("error", p, fmt.Sprintf("virtual/models/%d", i), "virtual_query", fmt.Sprintf(`"%s" is a virtual model: it has no table to read`, s))
			}
		}
		if q, ok := vm["query"].(string); ok {
			st, err := sqlcheck.CheckReport(q, nil)
			if err != nil {
				v.rep.extra("error", p, "virtual/query", "virtual_query", fmt.Sprintf("the statement is not allowed: %s (contract 0120 §3)", err.Error()))
			} else {
				for _, n := range st.Names() {
					if !VirtualQueryParams[n] {
						v.rep.extra("error", p, "virtual/query", "virtual_query", fmt.Sprintf(":%s is not bound; a virtual model's statement may use only :today and :user", n))
					}
				}
			}
		}
	}
}

// virtualConnector checks a connector source against the connector (with --connectors): the connector and its actions
// exist, each declares the rows (row) output field, and every input names a declared input of its action.
func (v *validator) virtualConnector(p string, vm map[string]any, conns map[string]*rk.Doc) {
	cn, ok := vm["connector"].(string)
	if !ok {
		return
	}
	c := conns[cn]
	if c == nil {
		v.rep.extra("error", p, "virtual/connector", "virtual_connector", fmt.Sprintf(`"%s" is not a connector%s`, cn, suggest(cn, keys(conns))))
		return
	}
	for _, part := range []string{"list", "get"} {
		call := asMap(vm[part])
		act, ok := call["action"].(string)
		if !ok {
			continue
		}
		var a map[string]any
		for _, x := range asList(asMap(c.Data)["actions"]) {
			if am := asMap(x); pyStr(am["name"]) == act {
				a = am
				break
			}
		}
		w := "virtual/" + part
		if a == nil {
			v.rep.extra("error", p, w+"/action", "virtual_connector", fmt.Sprintf(`connector %s has no action "%s"`, cn, act))
			continue
		}
		rowsKey := "rows"
		if part == "get" {
			rowsKey = "row"
		}
		if rows, ok := call[rowsKey].(string); ok {
			if _, declared := asMap(a["output"])[rows]; !declared {
				v.rep.extra("error", p, w+"/"+rowsKey, "virtual_connector", fmt.Sprintf(`action %s.%s declares no output field "%s"`, cn, act, rows))
			}
		}
		inputs := map[string]bool{}
		for _, x := range asList(a["input"]) {
			if n, ok := asMap(x)["name"].(string); ok {
				inputs[n] = true
			}
		}
		for _, k := range sortedKeys(asMap(call["input"])) {
			if !inputs[k] {
				v.rep.extra("error", p, w+"/input/"+k, "virtual_connector", fmt.Sprintf(`action %s.%s has no input "%s"`, cn, act, k))
			}
		}
		pg := asMap(call["page"])
		for _, k := range []string{"input", "size_input"} {
			if s, ok := pg[k].(string); ok && !inputs[s] {
				v.rep.extra("error", p, w+"/page/"+k, "virtual_connector", fmt.Sprintf(`action %s.%s has no input "%s"`, cn, act, s))
			}
		}
	}
}

// virtualWrite reports a flow create step, an import or a query report that names a virtual model (contract 0157 §6).
func virtualWriteMsg(mn, what string) string {
	return fmt.Sprintf(`"%s" is a virtual model: it is read-only and has no table, so %s (contract 0157 §5)`, mn, strings.TrimSpace(what))
}
