package meta

import (
	"fmt"
	"strings"
)

// Validation of the field types and checks of contract 0111 (§1, §4, §5, §7, §11): the same checks, order and
// messages as check_field_keys in rangka_validate.py.

// headingKeys are the only keys a heading field takes (contract 0111 §4).
var headingKeys = map[string]bool{"name": true, "type": true, "label": true, "help": true, "depends_on": true, "hidden": true}

// passwordRefused are the keys a password field may not take: each would read or show its hash (contract 0111 §2).
var passwordRefused = []string{"default", "compute", "unique", "index", "in_list", "in_filter", "track_changes"}

// noValueType reports whether a field of type t has no value an expression, a list or a title may read: a heading
// holds nothing and a password only a hash (contract 0111 §2, §4).
func noValueType(t string) bool { return t == "heading" || t == "password" }

// noValueMsg is the no_value_field message for a reference ref to a field of type t.
func noValueMsg(ref, t string) string {
	if t == "heading" {
		return fmt.Sprintf("`%s` is a heading: it holds no value to read (contract 0111)", ref)
	}
	return fmt.Sprintf("`%s` is a password field: it holds a hash nobody reads back (contract 0111)", ref)
}

func isNumber(x any) bool {
	switch x.(type) {
	case int, int64, float64:
		return true
	}
	return false
}

func toFloat(x any) float64 {
	switch n := x.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	}
	return 0
}

// fieldCheckKeys checks the contract 0111 keys of one field (at "fields/<i>") or of an overlay's checks on a field
// (at "checks/<name>", app the app's field the checks are added to; nil for a field). typ is the field's type.
// Expressions (required_if, read_only_if) are checked by the caller with the expression check.
func fieldCheckKeys(add func(level, path, where, code, msg string), p, at, typ string, f, app map[string]any) {
	if app == nil && typ == "heading" {
		for _, k := range sortedKeys(f) {
			if !headingKeys[k] {
				add("error", p, at+"/"+k, "heading_key", fmt.Sprintf(`a heading takes only name, type, label, help, depends_on and hidden; "%s" has no meaning on it (contract 0111)`, k))
			}
		}
		return
	}
	if app == nil && typ == "password" {
		for _, k := range passwordRefused {
			if _, ok := f[k]; ok {
				add("error", p, at+"/"+k, "password_key", fmt.Sprintf("a password field holds a hash nobody reads back, so it cannot take %s (contract 0111)", k))
			}
		}
	}
	// the value of a key as it applies: the overlay's, else the app field's
	get := func(k string) (any, bool) {
		if x, ok := f[k]; ok {
			return x, true
		}
		if app != nil {
			x, ok := app[k]
			return x, ok
		}
		return nil, false
	}
	bad := map[string]bool{} // keys already refused: no bound check on them
	for _, k := range CheckKeys {
		if _, ok := f[k]; !ok {
			continue
		}
		if app != nil {
			if _, dup := app[k]; dup {
				add("error", p, at+"/"+k, "check_redefined", fmt.Sprintf("%s already sets %s; an overlay adds checks, it never replaces one (contract 0111)", pyStr(app["name"]), k))
				bad[k] = true
				continue
			}
		}
		msg := ""
		switch k {
		case "pattern", "min_length", "max_length":
			if !TextCheckTypes[typ] {
				msg = fmt.Sprintf("%s checks text; a %s field is not a text type (contract 0111)", k, typ)
			}
		case "min", "max":
			if BoundTypes[typ] == "" {
				msg = fmt.Sprintf("%s needs a number, date or time field; a %s field has no bounds (contract 0111)", k, typ)
			}
		case "required_if", "read_only_if":
			if typ == "heading" {
				msg = fmt.Sprintf("%s needs a field with a value; a heading has none (contract 0111)", k)
			} else if k == "read_only_if" && typ == "table" {
				msg = "read_only_if is not for a table field: set it on the fields of the child model (contract 0111)"
			}
		}
		if msg != "" {
			add("error", p, at+"/"+k, "check_type", msg)
			bad[k] = true
		}
	}
	if _, ok := f["symbology"]; ok && typ != "barcode" {
		add("error", p, at+"/symbology", "check_type", fmt.Sprintf("symbology is for barcode fields; a %s field draws no barcode (contract 0111)", typ))
	}
	if pat, ok := f["pattern"].(string); ok && !bad["pattern"] {
		if why := PatternProblem(pat); why != "" {
			add("error", p, at+"/pattern", "bad_pattern", fmt.Sprintf("pattern `%s`: %s (contract 0111)", pat, why))
		}
	}
	kind := BoundTypes[typ]
	valid := map[string]bool{}
	for _, k := range []string{"min", "max"} {
		x, ok := f[k]
		if !ok || bad[k] {
			continue
		}
		s, isStr := x.(string)
		switch {
		case kind == "number" && !isNumber(x):
			add("error", p, at+"/"+k, "bad_bound", fmt.Sprintf("%s of a %s field must be a number (contract 0111)", k, typ))
		case kind == "date" && (!isStr || !ParseDay(s)):
			add("error", p, at+"/"+k, "bad_bound", fmt.Sprintf(`%s of a date field must be a date "YYYY-MM-DD" (contract 0111)`, k))
		case kind == "time" && !isStr:
			add("error", p, at+"/"+k, "bad_bound", fmt.Sprintf(`%s of a time field must be a time "HH:MM" or "HH:MM:SS" (contract 0111)`, k))
		case kind == "time":
			if _, ok := ParseClock(s); !ok {
				add("error", p, at+"/"+k, "bad_bound", fmt.Sprintf(`%s of a time field must be a time "HH:MM" or "HH:MM:SS" (contract 0111)`, k))
			} else {
				valid[k] = true
			}
		default:
			valid[k] = true
		}
	}
	// min above max (with the app's bound when the overlay sets only one)
	if kind != "" && (valid["min"] || valid["max"]) {
		lo, okLo := get("min")
		hi, okHi := get("max")
		if okLo && okHi && boundAbove(kind, lo, hi) {
			add("error", p, at+"/"+boundAt(f), "bad_bound", fmt.Sprintf("min %s is above max %s (contract 0111)", pyStr(lo), pyStr(hi)))
		}
	}
	if (TextCheckTypes[typ]) && !bad["min_length"] && !bad["max_length"] {
		_, has1 := f["min_length"]
		_, has2 := f["max_length"]
		if has1 || has2 {
			lo, okLo := get("min_length")
			hi, okHi := get("max_length")
			if okLo && okHi && isNumber(lo) && isNumber(hi) && toFloat(lo) > toFloat(hi) {
				at2 := "max_length"
				if !has2 {
					at2 = "min_length"
				}
				add("error", p, at+"/"+at2, "bad_bound", fmt.Sprintf("min_length %s is above max_length %s (contract 0111)", pyStr(lo), pyStr(hi)))
			}
		}
	}
}

// boundAt is where a min-above-max problem is reported: max when this file sets it, else min.
func boundAt(f map[string]any) string {
	if _, ok := f["max"]; ok {
		return "max"
	}
	return "min"
}

// boundAbove reports whether lo is above hi, both bounds of kind; false when either is not a valid bound.
func boundAbove(kind string, lo, hi any) bool {
	switch kind {
	case "number":
		return isNumber(lo) && isNumber(hi) && toFloat(lo) > toFloat(hi)
	case "date":
		a, ok1 := lo.(string)
		b, ok2 := hi.(string)
		return ok1 && ok2 && ParseDay(a) && ParseDay(b) && strings.Compare(a, b) > 0
	case "time":
		a, ok1 := lo.(string)
		b, ok2 := hi.(string)
		if !ok1 || !ok2 {
			return false
		}
		x, okA := ParseClock(a)
		y, okB := ParseClock(b)
		return okA && okB && x > y
	}
	return false
}
