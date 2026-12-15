package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Field masking (contract 0143): a field with mask_for: [roles] reaches an actor whose every role is listed as its
// masked form (****1234), never as its value, with the rule of hidden_for (contract 0027): one role that may see it
// is enough, the owner and kernel actors see every value, a money field's IDR twin follows its field, and a field
// hidden from the actor is hidden, not masked. Wherever the kernel keeps a hidden value from a caller (a filter, q, a
// sort, a group or a total) it keeps a masked one too: only the masked text itself reaches them.

// MaskFill is what stands for the masked part of a value.
const MaskFill = "****"

// FieldMasked reports whether field f of m reaches a masked.
func (e *Engine) FieldMasked(a Actor, m *meta.Model, f *meta.Field) bool {
	if unrestricted(a) || len(a.Roles) == 0 || m == nil || f == nil {
		return false
	}
	if base := f.MoneyOf(); base != "" {
		if bf := m.Field(base); bf != nil && bf != f {
			return e.FieldMasked(a, m, bf)
		}
	}
	return everyRoleIn(a, meta.StrList(f.Raw["mask_for"])) && !e.FieldHidden(a, m, f)
}

// FieldConcealed reports whether the value of field f of m does not reach a as it is: hidden from a, or masked for a.
// A caller cannot filter, search, sort, group or total by such a field.
func (e *Engine) FieldConcealed(a Actor, m *meta.Model, f *meta.Field) bool {
	return e.FieldHidden(a, m, f) || e.FieldMasked(a, m, f)
}

// everyRoleIn reports whether list names every role of a (false for an empty list).
func everyRoleIn(a Actor, list []string) bool {
	if len(list) == 0 {
		return false
	}
	in := make(map[string]bool, len(list))
	for _, r := range list {
		in[r] = true
	}
	for _, r := range a.Roles {
		if !in[r] {
			return false
		}
	}
	return true
}

// maskedFields is the set of field names of m masked for a (nil when none).
func (e *Engine) maskedFields(a Actor, m *meta.Model) map[string]bool {
	var out map[string]bool
	if m == nil || unrestricted(a) {
		return nil
	}
	for _, f := range m.Fields {
		if e.FieldMasked(a, m, f) {
			if out == nil {
				out = map[string]bool{}
			}
			out[f.Name] = true
		}
	}
	return out
}

// concealedFields is the set of field names of m hidden from a or masked for a (nil when none).
func (e *Engine) concealedFields(a Actor, m *meta.Model) map[string]bool {
	out := e.hiddenFields(a, m)
	for k := range e.maskedFields(a, m) {
		if out == nil {
			out = map[string]bool{}
		}
		out[k] = true
	}
	return out
}

// maskSpec is how much of f's value stays readable: mask: {first, last} of f (of its money field for an IDR twin);
// by default nothing at the start and the last 4 characters of a text, nothing of a number or a date.
func maskSpec(m *meta.Model, f *meta.Field) (first, last int) {
	if base := f.MoneyOf(); base != "" && m != nil {
		if bf := m.Field(base); bf != nil && bf != f {
			f = bf
		}
	}
	if !meta.MaskNumberTypes[f.Type] {
		last = 4
	}
	spec := meta.AsMap(f.Raw["mask"])
	if n, ok := maskCount(spec["first"]); ok {
		first = n
	}
	if n, ok := maskCount(spec["last"]); ok {
		last = n
	}
	return first, last
}

func maskCount(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return max(0, min(n, 8)), true
	case int64:
		return int(max(0, min(n, 8))), true
	case float64:
		return int(max(0, min(n, 8))), true
	}
	return 0, false
}

// MaskValue is v as an actor for whom f is masked sees it: nil and "" stay as they are (a masked field still says
// whether it holds a value); anything else becomes its text with all but first and last characters replaced by
// MaskFill, whatever its length, so the length is not told either. A value no longer than first + last is MaskFill.
// Masking a masked value again gives the same text (a device holding several roles is redacted once per role).
func MaskValue(m *meta.Model, f *meta.Field, v any) any {
	if v == nil {
		return nil
	}
	s := maskText(v)
	if s == "" || s == MaskFill { // MaskFill: masking a masked value again changes nothing
		return s
	}
	first, last := maskSpec(m, f)
	r := []rune(s)
	if len(r) <= first+last {
		return MaskFill
	}
	return string(r[:first]) + MaskFill + string(r[len(r)-last:])
}

// maskText is the text of a stored value: numbers without exponent or trailing zeros.
func maskText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return ""
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case bool:
		return ""
	}
	return fmt.Sprint(v)
}

// maskRecord replaces, in place, the values of rec's fields masked for a by their masked form (Redact runs it after
// the hidden fields are gone; table rows are masked by Redact with their own model).
func (e *Engine) maskRecord(a Actor, m *meta.Model, rec store.Record) {
	for _, f := range m.Fields {
		if f.Type == "table" {
			continue
		}
		if v, ok := rec[f.Name]; ok && e.FieldMasked(a, m, f) {
			rec[f.Name] = MaskValue(m, f, v)
		}
	}
}

// maskedInput reports whether a client's value v for field f, masked for a, is no value a may set: the masked form of
// a value (it holds MaskFill), sent back by a form or a copy of a record a only saw masked.
func maskedInput(v any) bool {
	s, ok := v.(string)
	return ok && strings.Contains(s, MaskFill)
}

// maskEmpty reports whether a stored value holds nothing a masked field would hide.
func maskEmpty(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}
