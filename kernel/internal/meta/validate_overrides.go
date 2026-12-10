package meta

import "fmt"

// Validation of an overlay's overrides of the app's field properties (contract 0126 §4): the same checks, order and
// messages as check_overrides in rangka_validate.py.

// OverrideKeys are the field properties an overlay's overrides may set (contract 0126 §1).
var OverrideKeys = map[string]bool{"required": true, "hidden": true, "read_only": true, "default": true, "label": true, "help": true, "in_list": true, "personal": true}

// overrideTightens are the boolean overrides whose true is the stricter value: on a locked field they may not be false
// where the app's field is true (contract 0126 §3).
var overrideTightens = map[string]bool{"required": true, "hidden": true, "read_only": true}

// headingOverrideKeys are the overrides a heading takes: it holds no value (contract 0111 §4).
var headingOverrideKeys = map[string]bool{"label": true, "help": true, "hidden": true}

// LockReason says why field name of a model whose fields are fields (raw, by name) is locked against loosening
// overrides, "" when it is not (contract 0126 §3): locked: true, a money or stock field (an IDR twin is a currency
// field, so a money field too), or the currency or rate field of a money field.
func LockReason(name string, fields map[string]map[string]any) string {
	f := fields[name]
	if f == nil {
		return ""
	}
	if f["locked"] == true {
		return "locked: true"
	}
	if SensitiveField(f) {
		if f["stock"] == true {
			return "a stock field"
		}
		return "a money field"
	}
	for _, mn := range sortedKeysM(fields) {
		mf := fields[mn]
		if pyStr(mf["type"]) != "money" {
			continue
		}
		if cf, _ := mf["currency_field"].(string); cf == name {
			return "the currency of money field " + mn
		}
		rf, _ := mf["rate_field"].(string)
		if rf == "" {
			rf = "rate"
		}
		if rf == name {
			return "the rate of money field " + mn
		}
	}
	return ""
}

// OverrideLoosens reports whether override value x of key k loosens app field f (contract 0126 §3): a default, or false
// for required, hidden or read_only where the app's field has true.
func OverrideLoosens(k string, x any, f map[string]any) bool {
	if k == "default" {
		return true
	}
	return overrideTightens[k] && x == false && f[k] == true
}

// overlayOverrides checks an overlay's overrides (contract 0126 §4). merged are the app model's fields with the
// overlay's own (by name), labels the overlay's labels; exprs checks a default expression at a path.
func overlayOverrides(add func(level, path, where, code, msg string), p, mn string, o map[string]any, merged map[string]map[string]any, exprs func(where string, x any)) {
	overrides := asMap(o["overrides"])
	labels := asMap(o["labels"])
	for _, fn := range sortedKeys(overrides) {
		at := "overrides/" + fn
		f, ok := merged[fn]
		if !ok {
			add("error", p, at, "unknown_field", fmt.Sprintf(`"%s" is not a field of %s%s`, fn, mn, suggest(fn, keys(merged))))
			continue
		}
		c := asMap(overrides[fn])
		if c == nil {
			continue
		}
		typ := str(f, "type")
		lock := LockReason(fn, merged)
		for _, k := range sortedKeys(c) {
			if !OverrideKeys[k] {
				continue // a schema error
			}
			x := c[k]
			switch {
			case typ == "heading" && !headingOverrideKeys[k]:
				add("error", p, at+"/"+k, "heading_key", fmt.Sprintf(`a heading takes only label, help and hidden in an override; "%s" has no meaning on it (contract 0126)`, k))
			case typ == "password" && (k == "default" || k == "in_list"):
				add("error", p, at+"/"+k, "password_key", fmt.Sprintf("a password field holds a hash nobody reads back, so it cannot take %s (contract 0111)", k))
			case k == "personal" && x != true:
				// the schema allows only true; a site loaded despite it still never drops personal (contract 0128 x 0126)
			case k == "personal" && !PersonalTypes[typ]:
				add("error", p, at+"/"+k, "personal_type", fmt.Sprintf("personal on a %s field: mark the fields that hold the person's own data (data, text, phone, email, a file, ...); a table's rows are marked on the child model's fields (contract 0128)", typ))
			case k == "personal" && overriddenRequired(f, c) && !PersonalRequiredTypes[typ]:
				add("error", p, at+"/"+k, "personal_required", fmt.Sprintf("a required personal field must be data, text, email, markdown or richtext: an erasure replaces its value with a marker; this one is %s (contract 0128)", typ))
			case k == "required" && x == true && (f["personal"] == true || c["personal"] == true) && PersonalTypes[typ] && !PersonalRequiredTypes[typ]:
				add("error", p, at+"/"+k, "personal_required", fmt.Sprintf("a required personal field must be data, text, email, markdown or richtext: an erasure replaces its value with a marker; this one is %s (contract 0128)", typ))
			case k == "default" && f["compute"] != nil:
				add("error", p, at+"/"+k, "override_key", fmt.Sprintf("%s is computed: its value comes from its formula, so it takes no default (contract 0126)", fn))
			case lock != "" && OverrideLoosens(k, x, f):
				what := "turn " + k + " off"
				if k == "default" {
					what = "set a default"
				}
				add("error", p, at+"/"+k, "field_locked", fmt.Sprintf("%s is locked (%s): an overlay may only make it stricter, so it cannot %s (contract 0126)", fn, lock, what))
			case k == "label" && labels[fn] != nil:
				add("error", p, at+"/"+k, "override_conflict", fmt.Sprintf("labels/%s already gives %s the company's word; set it in one place (contract 0126)", fn, fn))
			case k == "required" && x == true && f["on_delete"] == "set_null":
				add("error", p, at+"/"+k, "on_delete_required", fmt.Sprintf("%s empties itself when the linked record is deleted (on_delete: set_null), so it cannot be required (contract 0106)", fn))
			case k == "default":
				exprs(at+"/"+k, x)
			}
		}
	}
}

// overriddenRequired reports whether field f is required once the overrides c apply.
func overriddenRequired(f, c map[string]any) bool {
	if r, ok := c["required"].(bool); ok {
		return r
	}
	return f["required"] == true
}
