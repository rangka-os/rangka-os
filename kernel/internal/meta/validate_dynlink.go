package meta

import "fmt"

// validateDynamicLink checks a dynamic_link whose model_field is a select (contract 0142 §1; rangka_validate.py
// check_dynamic_link): every option of the select names a document model the app can see, and each peek field is a
// field of at least one of those models. validateRename has already checked that model_field names a select or data
// field; a data model_field (any model name, contract 0124) is left as it was.
func validateDynamicLink(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any, visible map[string]vis) {
	for i, fv := range asList(m.Raw["fields"]) {
		f := asMap(fv)
		if f == nil || pyStr(f["type"]) != "dynamic_link" {
			continue
		}
		mf, has := f["model_field"]
		if !has {
			continue
		}
		sel, ok := fields[pyStr(mf)]
		if !ok || pyStr(sel["type"]) != "select" {
			continue
		}
		at := fmt.Sprintf("fields/%d", i)
		var targets []string
		for _, ov := range asList(sel["options"]) { // the schema requires at least one option
			o := asMap(ov)
			if o == nil {
				continue
			}
			t := pyStr(o["value"])
			x, ok := visible[t]
			switch {
			case !ok:
				add("error", p, at+"/model_field", "dynamic_model_option", fmt.Sprintf(`option "%s" of %s is not a model in this app or its dependencies%s`, t, pyStr(mf), suggest(t, keys(visible))))
			case boolean(x.m.Raw, "is_child"):
				add("error", p, at+"/model_field", "dynamic_model_option", fmt.Sprintf(`option "%s" of %s is a child model: its rows belong to their document and cannot be linked`, t, pyStr(mf)))
			default:
				targets = append(targets, t)
			}
		}
		if len(targets) == 0 {
			continue
		}
		for _, pk := range asList(f["peek"]) {
			ps := pyStr(pk)
			found, reported := SystemFields[ps], false
			for _, t := range targets {
				fd, ok := fieldMap(visible[t].m)[ps]
				if !ok {
					continue
				}
				found = true
				if ft := str(fd, "type"); !reported && noValueType(ft) {
					reported = true
					add("error", p, at+"/peek", "no_value_field", noValueMsg(t+"."+ps, ft))
				}
			}
			if !found {
				add("error", p, at+"/peek", "unknown_field", fmt.Sprintf(`"%s" is not a field of any model %s lists`, ps, pyStr(mf)))
			}
		}
	}
}

// DynamicTargets are the models a dynamic_link may point at when its model_field is a select of m (contract 0142):
// the select's option values, in order. Nil for any other field, or when model_field is a data field.
func (m *Model) DynamicTargets(f *Field) []string {
	mf := f.ModelField()
	if mf == "" {
		return nil
	}
	sel := m.Field(mf)
	if sel == nil || sel.Type != "select" {
		return nil
	}
	out := make([]string, 0, len(sel.Options))
	for _, o := range sel.Options {
		out = append(out, o.Value)
	}
	return out
}

// DynamicTo is the model a dynamic_link of m points at in row (contract 0142): the value of its select model field
// when that is one of the select's options, else "" (no model picked, a value the select does not list, or a data
// model field, which is never followed).
func (m *Model) DynamicTo(f *Field, row map[string]any) string {
	t, _ := row[f.ModelField()].(string)
	if t == "" {
		return ""
	}
	for _, x := range m.DynamicTargets(f) {
		if x == t {
			return t
		}
	}
	return ""
}

// IsDynamicModelField reports whether field name of m is the select model field of one of m's dynamic links
// (contract 0142): changing it alone would leave the link pointing into the other model.
func (m *Model) IsDynamicModelField(name string) bool {
	for _, f := range m.Fields {
		if f.ModelField() == name && m.DynamicTargets(f) != nil {
			return true
		}
	}
	return false
}
