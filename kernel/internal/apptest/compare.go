package apptest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Value comparison of contract 0137 §2: numbers by value, a date against YYYY-MM-DD, null against an empty value, lists
// item by item, maps (child rows) by their listed keys only.

// plain turns a record value into JSON data (numbers as float64), the way the REST API shows it.
func plain(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var out any
	if err := d.Decode(&out); err != nil {
		return v
	}
	return numbersToFloat(out)
}

func numbersToFloat(v any) any {
	switch t := v.(type) {
	case json.Number:
		f, _ := t.Float64()
		return f
	case map[string]any:
		for k, x := range t {
			t[k] = numbersToFloat(x)
		}
	case []any:
		for i, x := range t {
			t[i] = numbersToFloat(x)
		}
	}
	return v
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

var isoDate = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

func numEqual(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// empty is a value null matches: nil, "", an empty list or map.
func empty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	}
	return false
}

// match compares want (test data) with got (plain record data); "" when they match, else why not.
func match(want, got any) string {
	if want == nil {
		if empty(got) {
			return ""
		}
		return "want empty, got " + show(got)
	}
	if wf, ok := toFloat(want); ok {
		if gf, ok := toFloat(got); ok && numEqual(wf, gf) {
			return ""
		}
		if gs, ok := got.(string); ok { // a numeric string (a data field holding "11300")
			if gf, err := strconv.ParseFloat(gs, 64); err == nil && numEqual(wf, gf) {
				return ""
			}
		}
		return "want " + show(want) + ", got " + show(got)
	}
	switch w := want.(type) {
	case string:
		g, ok := got.(string)
		if ok && (g == w || (isoDate.MatchString(w) && strings.HasPrefix(g, w+"T"))) {
			return ""
		}
		return "want " + show(want) + ", got " + show(got)
	case bool:
		if g, ok := got.(bool); ok && g == w {
			return ""
		}
		return "want " + show(want) + ", got " + show(got)
	case []any:
		g, ok := got.([]any)
		if !ok {
			return "want a list, got " + show(got)
		}
		if len(g) != len(w) {
			return fmt.Sprintf("want %d item(s), got %d", len(w), len(g))
		}
		for i := range w {
			if why := match(w[i], g[i]); why != "" {
				return fmt.Sprintf("item %d: %s", i+1, why)
			}
		}
		return ""
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return "want a row, got " + show(got)
		}
		for _, k := range sortedKeys(w) {
			if why := match(w[k], g[k]); why != "" {
				return k + ": " + why
			}
		}
		return ""
	}
	return fmt.Sprintf("cannot compare %v", want)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// show prints a value for a failure message: numbers without exponent, strings quoted.
func show(v any) string {
	if f, ok := toFloat(v); ok {
		return num(f)
	}
	switch t := v.(type) {
	case nil:
		return "null"
	case string:
		return strconv.Quote(t)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func num(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// groupKey is the text a ledger groups a by-field value under ("" for an empty value).
func groupKey(v any) string {
	if v == nil {
		return ""
	}
	if f, ok := toFloat(v); ok {
		return num(f)
	}
	if s, ok := v.(string); ok {
		return s
	}
	return show(v)
}

// ledgerDiff compares sums per group with want: every listed group must have its sum, every other group must sum to 0.
func ledgerDiff(want map[string]any, got map[string]float64) string {
	var bad []string
	for _, k := range sortedKeys(want) {
		w, _ := toFloat(want[k])
		if !numEqual(w, got[k]) {
			bad = append(bad, fmt.Sprintf("%s: want %s, got %s", label(k), num(w), num(got[k])))
		}
	}
	for _, k := range sortedKeys(got) {
		if _, listed := want[k]; !listed && !numEqual(got[k], 0) {
			bad = append(bad, fmt.Sprintf("%s: not listed, sums to %s", label(k), num(got[k])))
		}
	}
	return strings.Join(bad, "; ")
}

func label(k string) string {
	if k == "" {
		return "(empty)"
	}
	return k
}
