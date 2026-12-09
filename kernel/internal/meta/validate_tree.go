package meta

import (
	"fmt"
	"regexp"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
)

// singleConflicts are the model keys a single (settings) model cannot have (contract 0112 §5), in report order.
var singleConflicts = []string{"is_child", "is_submittable", "append_only", "tree", "workflow", "naming", "naming_on"}

// unset reports whether a model key is absent in effect: missing, null, false or empty text.
func unset(v any, has bool) bool {
	if !has || v == nil || v == false {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}

// validateTreeSingle checks a model's tree: and single: keys and its fields' allow_group (contract 0112 §1, §3, §5;
// rangka_validate.py check_tree_single).
func validateTreeSingle(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any, visible map[string]vis) {
	if tv, ok := m.Raw["tree"]; ok {
		tm := asMap(tv)
		switch {
		case boolean(m.Raw, "is_child"):
			add("error", p, "tree", "tree_child", "a child model is not a tree: its rows belong to their document; declare the tree on a document model")
		case tm != nil:
			pn := pyStr(tm["parent"])
			if f, ok := fields[pn]; !ok {
				add("error", p, "tree/parent", "tree_parent", fmt.Sprintf(`"%s" is not a field of this model; the tree parent must be a link field to %s`, pn, m.Name))
			} else if pyStr(f["type"]) != "link" || pyStr(f["to"]) != m.Name {
				add("error", p, "tree/parent", "tree_parent", fmt.Sprintf(`"%s" is not a link field to %s; the tree parent links a record to another record of the same model`, pn, m.Name))
			}
			if lv, has := tm["leaf_field"]; has {
				ln := pyStr(lv)
				if f, ok := fields[ln]; !ok || pyStr(f["type"]) != "check" {
					add("error", p, "tree/leaf_field", "tree_leaf_field", fmt.Sprintf(`"%s" must be a check field of this model (true on a group, which takes no postings)`, ln))
				}
			}
		}
	}
	if boolean(m.Raw, "single") {
		for _, k := range singleConflicts {
			v, has := m.Raw[k]
			if unset(v, has) {
				continue
			}
			add("error", p, k, "single_conflict", fmt.Sprintf("a single (settings) model has one record per organisation, named after the model; drop %s", k))
		}
	}
	for i, fv := range asList(m.Raw["fields"]) {
		f := asMap(fv)
		if f == nil {
			continue
		}
		if _, has := f["allow_group"]; !has {
			continue
		}
		ok := false
		if x, found := visible[pyStr(f["to"])]; found && pyStr(f["type"]) == "link" {
			if t := asMap(x.m.Raw["tree"]); t != nil {
				if s, _ := t["leaf_field"].(string); s != "" {
					ok = true
				}
			}
		}
		if !ok {
			add("error", p, fmt.Sprintf("fields/%d/allow_group", i), "tree_allow_group", "allow_group needs a link field to a tree model with a leaf_field (contract 0112 §3)")
		}
	}
}

// settingsRe finds settings.<model> and settings.<model>.<field> in an expression whose quoted texts are blanked.
var settingsRe = regexp.MustCompile(`settings\s*\.\s*([A-Za-z_]\w*)(?:\s*\.\s*([A-Za-z_]\w*))?`)

// quotedRe is a single-quoted text of an expression.
var quotedRe = regexp.MustCompile(`'[^']*'`)

// settingsRefs checks settings.<model>.<field> reads (contract 0112 §6): the model is a visible single model and the
// field one of its fields that holds a value, not a heading or a password (rangka_validate.py check_settings_refs). A
// field named settings wins, as at run time.
func settingsRefs(add func(level, path, where, code, msg string), p, where, e string, fields map[string]map[string]any, visible map[string]vis) {
	if _, isField := fields["settings"]; isField {
		return
	}
	s := quotedRe.ReplaceAllString(e, "''")
	for _, ix := range settingsRe.FindAllStringSubmatchIndex(s, -1) {
		if ix[0] > 0 && (isWordByte(s[ix[0]-1]) || s[ix[0]-1] == '.') {
			continue
		}
		mn := s[ix[2]:ix[3]]
		x, ok := visible[mn]
		if !ok || !boolean(x.m.Raw, "single") {
			add("error", p, where, "unknown_settings", fmt.Sprintf("`settings.%s`: %s is not a single (settings) model in this app or its dependencies", mn, mn))
			continue
		}
		if ix[4] < 0 {
			continue
		}
		fn := s[ix[4]:ix[5]]
		target := union(fieldNames(x.m), SystemFields)
		if !target[fn] {
			add("error", p, where, "unknown_field", fmt.Sprintf("`settings.%s.%s`: %s has no field \"%s\"%s", mn, fn, mn, fn, suggest(fn, boolKeys(target))))
		} else if t := str(fieldMap(x.m)[fn], "type"); noValueType(t) { // contract 0111 §2, §4: a heading or a password
			add("error", p, where, "no_value_field", noValueMsg("settings."+mn+"."+fn, t))
		}
	}
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// treeFunctions read the database: a paired device computing offline (engine.js) has neither them nor settings.
var treeFunctions = map[string]bool{"descendant_of": true, "ancestor_of": true}

// deviceComputed reports whether a paired device computes m's fields offline (contract 0058 §10): a naming_on: device
// model, or the row model of one of its tables.
func deviceComputed(m *Model, visible map[string]vis) bool {
	if str(m.Raw, "naming_on") == "device" {
		return true
	}
	if !boolean(m.Raw, "is_child") {
		return false
	}
	for _, pn := range visibleNames(visible) {
		pm := visible[pn].m
		if str(pm.Raw, "naming_on") != "device" {
			continue
		}
		for _, f := range fieldMap(pm) {
			if str(f, "type") == "table" && str(f, "of") == m.Name {
				return true
			}
		}
	}
	return false
}

// serverOnly refuses settings and the tree functions in a field expression a paired device computes offline
// (contract 0112 §6; rangka_validate.py check_server_only).
func serverOnly(add func(level, path, where, code, msg string), p, where string, x any, fields map[string]map[string]any) {
	e, ok := x.(string)
	if !ok {
		return
	}
	for _, r := range cel.Idents(e) {
		if (r.Kind == "fn" && treeFunctions[r.Head]) || (r.Kind == "ref" && r.Head == "settings" && fields["settings"] == nil) {
			what := "settings"
			if r.Kind == "fn" {
				what = r.Head + "()"
			}
			add("error", p, where, "device_server_only", fmt.Sprintf("`%s` reads the database; a paired device computes this model offline, so use it in a rule or a flow instead", what))
			return
		}
	}
}
