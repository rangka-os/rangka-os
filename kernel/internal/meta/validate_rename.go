package meta

import "fmt"

// renameConflicts are the model keys under which allow_rename: true is refused (contract 0124 §1), in report order:
// a child row belongs to its document, a single model's record is named after the model, a ledger row is never
// rewritten and a paired device keeps the names it made offline.
var renameConflicts = []string{"is_child", "single", "append_only", "naming_on"}

// validateRename checks a model's allow_rename and its fields' model_field (contract 0124 §1; rangka_validate.py
// check_rename).
func validateRename(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any) {
	if m.Raw["allow_rename"] == true {
		for _, k := range renameConflicts {
			v, has := m.Raw[k]
			if unset(v, has) || (k == "naming_on" && v != "device") {
				continue
			}
			add("error", p, "allow_rename", "rename_not_allowed", fmt.Sprintf("allow_rename cannot be set on a model with %s: %s", k, renameWhy[k]))
		}
	}
	for i, fv := range asList(m.Raw["fields"]) {
		f := asMap(fv)
		if f == nil {
			continue
		}
		mf, has := f["model_field"]
		if !has {
			continue
		}
		where := fmt.Sprintf("fields/%d/model_field", i)
		if pyStr(f["type"]) != "dynamic_link" {
			add("error", p, where, "dynamic_model_field", "model_field is for dynamic_link fields: it names the field that holds the linked model")
			continue
		}
		n := pyStr(mf)
		if t, ok := fields[n]; !ok || (pyStr(t["type"]) != "select" && pyStr(t["type"]) != "data") {
			add("error", p, where, "dynamic_model_field", fmt.Sprintf(`"%s" must be a select or data field of this model that holds the name of the linked model`, n))
		}
	}
}

// renameWhy says why each of renameConflicts refuses allow_rename.
var renameWhy = map[string]string{
	"is_child":    "its rows belong to their document",
	"single":      "its one record is named after the model",
	"append_only": "a ledger row is never rewritten",
	"naming_on":   "a paired device keeps the names it made offline",
}

// AllowRename reports whether records of m may be renamed and merged (contract 0124 §1): allow_rename: true on a
// document model that is not single, append_only or named on a device.
func (m *Model) AllowRename() bool {
	return m.Raw["allow_rename"] == true && !m.IsChild && !m.Single && !m.AppendOnly && m.NamingOn != "device"
}

// ModelField is the field of a dynamic_link's model that holds the name of the model it points at (contract 0124 §1),
// "" when the field does not say.
func (f *Field) ModelField() string {
	if f.Type != "dynamic_link" {
		return ""
	}
	s, _ := f.Raw["model_field"].(string)
	return s
}
