package engine

import (
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Field checks and write-only secrets (contract 0111 §2, §5, §6).

// isBcrypt reports whether s is already a bcrypt hash: a flow copying a record, a restore or an import of hashes stores
// it as it is instead of hashing a hash.
func isBcrypt(s string) bool {
	return len(s) == 60 && (strings.HasPrefix(s, "$2a$") || strings.HasPrefix(s, "$2b$") || strings.HasPrefix(s, "$2y$"))
}

// passwordIn is the stored form of a password field's input (contract 0111 §2): set reports whether the record takes
// it (false: a missing key or "" keeps the stored hash). null clears the field. A new value runs the text checks on
// the plain text, then is hashed.
func passwordIn(f *meta.Field, v any) (out string, set bool, issues []Issue) {
	switch x := v.(type) {
	case nil:
		return "", true, nil
	case string:
		if x == "" {
			return "", false, nil
		}
		if isBcrypt(x) {
			return x, true, nil
		}
		if is := textChecks(f, x, "", ""); len(is) > 0 {
			return "", false, is
		}
		if len(x) > 72 {
			return "", false, []Issue{{Field: f.Name, Code: "bad_value", Message: labelOr(f) + " paling panjang 72 byte"}}
		}
		h, err := auth.HashPassword(x)
		if err != nil {
			return "", false, []Issue{{Field: f.Name, Code: "bad_value", Message: labelOr(f) + " tidak bisa disimpan"}}
		}
		return h, true, nil
	}
	return "", false, []Issue{{Field: f.Name, Code: "bad_value", Message: labelOr(f) + " harus berupa teks"}}
}

// BlankSecrets sets every password field of rec (and of its table rows) to "" in place: no answer carries a
// password's hash (contract 0111 §2).
func BlankSecrets(reg *meta.Registry, m *meta.Model, rec map[string]any) {
	if m == nil || rec == nil {
		return
	}
	for _, f := range m.Fields {
		switch {
		case f.IsPassword():
			if _, ok := rec[f.Name]; ok {
				rec[f.Name] = ""
			}
		case f.Type == "table" && reg != nil:
			cm := reg.Model(f.Of)
			if cm == nil || !hasPassword(cm) {
				continue
			}
			if l, ok := rec[f.Name].([]any); ok {
				for _, x := range l {
					if row, ok := x.(map[string]any); ok {
						BlankSecrets(reg, cm, row)
					}
				}
			}
			for _, row := range rowMaps(rec[f.Name]) {
				BlankSecrets(reg, cm, row)
			}
		}
	}
}

// withoutSecrets is a copy of rec with its password fields "" (and its table rows copied where they hold one); rec
// and its rows are not changed.
func withoutSecrets(reg *meta.Registry, m *meta.Model, rec map[string]any) map[string]any {
	out := make(map[string]any, len(rec))
	for k, v := range rec {
		out[k] = v
	}
	for _, f := range m.Fields {
		if f.Type != "table" || reg == nil || !hasPassword(reg.Model(f.Of)) {
			continue
		}
		if l, ok := rec[f.Name].([]any); ok {
			cp := make([]any, len(l))
			for i, x := range l {
				if row, ok := x.(map[string]any); ok {
					cp[i] = withoutSecrets(reg, reg.Model(f.Of), row)
				} else {
					cp[i] = x
				}
			}
			out[f.Name] = cp
		}
	}
	for _, f := range m.Fields {
		if f.IsPassword() {
			if _, ok := out[f.Name]; ok {
				out[f.Name] = ""
			}
		}
	}
	return out
}

// withoutSecretInput is a preview's input without its password fields, on the document and its rows: a preview never
// hashes a password, and its answer never carries one.
func withoutSecretInput(reg *meta.Registry, m *meta.Model, in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	for _, f := range m.Fields {
		switch {
		case f.IsPassword():
			delete(out, f.Name)
		case f.Type == "table" && reg != nil && hasPassword(reg.Model(f.Of)):
			if l, ok := in[f.Name].([]any); ok {
				cp := make([]any, len(l))
				for i, x := range l {
					if row, ok := x.(map[string]any); ok {
						cp[i] = withoutSecretInput(reg, reg.Model(f.Of), row)
					} else {
						cp[i] = x
					}
				}
				out[f.Name] = cp
			}
		}
	}
	return out
}

func rowMaps(v any) []map[string]any {
	l, _ := v.([]map[string]any)
	return l
}

func hasPassword(m *meta.Model) bool {
	for _, f := range m.Fields {
		if f.IsPassword() {
			return true
		}
	}
	return false
}

// HasSecrets reports whether m or one of its child models has a password field.
func HasSecrets(reg *meta.Registry, m *meta.Model) bool {
	if m == nil {
		return false
	}
	for _, f := range m.Fields {
		if f.IsPassword() {
			return true
		}
		if f.Type == "table" && reg != nil && hasPassword(reg.Model(f.Of)) {
			return true
		}
	}
	return false
}

// textChecks runs pattern, min_length and max_length on a text value (an empty value is not checked). path is the
// issue's field ("" for f.Name) and lead goes before the message (a row's "Barang baris 2: ").
func textChecks(f *meta.Field, v, path, lead string) []Issue {
	c := &f.Checks
	if v == "" || !meta.TextCheckTypes[f.Type] {
		return nil
	}
	if path == "" {
		path = f.Name
	}
	var out []Issue
	add := func(code, def string) {
		msg := c.Message.Text()
		if msg == "" {
			msg = def
		}
		out = append(out, Issue{Field: path, Code: code, Message: lead + msg})
	}
	if c.Pattern != nil && !c.Pattern.MatchString(v) {
		add("pattern", labelOr(f)+" tidak sesuai format")
	}
	n := utf8.RuneCountInString(v)
	if c.MinLen >= 0 && n < c.MinLen {
		add("min_length", fmt.Sprintf("%s minimal %d karakter", labelOr(f), c.MinLen))
	}
	if c.MaxLen >= 0 && n > c.MaxLen {
		add("max_length", fmt.Sprintf("%s maksimal %d karakter", labelOr(f), c.MaxLen))
	}
	return out
}

// boundChecks runs min and max: numbers always (0 is a value), dates and times when not empty.
func boundChecks(f *meta.Field, v any, path, lead string) []Issue {
	c := &f.Checks
	if c.Min == nil && c.Max == nil {
		return nil
	}
	kind := meta.BoundTypes[f.Type]
	var cmp func(b any) (int, bool) // value compared with bound b
	var show func(b any) string
	switch kind {
	case "number":
		r, ok := ratOf(v)
		if !ok {
			return nil
		}
		cmp = func(b any) (int, bool) {
			br, ok := b.(*big.Rat)
			if !ok {
				return 0, false
			}
			return r.Cmp(br), true
		}
		show = func(b any) string { return formatRat(b.(*big.Rat)) }
	case "date":
		s := str(v)
		if s == "" {
			return nil
		}
		cmp = func(b any) (int, bool) {
			bs, ok := b.(string)
			if !ok || !meta.ParseDay(bs) {
				return 0, false
			}
			return strings.Compare(s[:min(len(s), 10)], bs), true
		}
		show = func(b any) string { return shortDate(b.(string)) }
	case "time":
		s := str(v)
		if s == "" {
			return nil
		}
		secs, ok := meta.ParseClock(s)
		if !ok {
			return nil
		}
		cmp = func(b any) (int, bool) {
			bs, _ := b.(string)
			bsecs, ok := meta.ParseClock(bs)
			if !ok {
				return 0, false
			}
			switch {
			case secs < bsecs:
				return -1, true
			case secs > bsecs:
				return 1, true
			}
			return 0, true
		}
		show = func(b any) string { return b.(string) }
	default:
		return nil
	}
	if path == "" {
		path = f.Name
	}
	var out []Issue
	add := func(code, def string) {
		msg := c.Message.Text()
		if msg == "" {
			msg = def
		}
		out = append(out, Issue{Field: path, Code: code, Message: lead + msg})
	}
	if c.Min != nil {
		if d, ok := cmp(c.Min); ok && d < 0 {
			add("min", labelOr(f)+" minimal "+show(c.Min))
		}
	}
	if c.Max != nil {
		if d, ok := cmp(c.Max); ok && d > 0 {
			add("max", labelOr(f)+" maksimal "+show(c.Max))
		}
	}
	return out
}

func ratOf(v any) (*big.Rat, bool) {
	switch x := v.(type) {
	case int64:
		return new(big.Rat).SetInt64(x), true
	case int:
		return new(big.Rat).SetInt64(int64(x)), true
	case float64:
		r := new(big.Rat)
		if r.SetFloat64(x) == nil {
			return nil, false
		}
		return r, true
	case money.Decimal:
		return x.Rat(), true
	case nil:
		return new(big.Rat), true
	}
	return nil, false
}

// formatRat writes a bound as the form does: 1.250.000, 1.250,5 (up to 4 decimals).
func formatRat(r *big.Rat) string {
	neg := r.Sign() < 0
	a := new(big.Rat).Abs(r)
	s := a.FloatString(4)
	whole, frac, _ := strings.Cut(s, ".")
	frac = strings.TrimRight(frac, "0")
	var b strings.Builder
	for i, ch := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(ch)
	}
	out := b.String()
	if frac != "" {
		out += "," + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

var shortMonth = [12]string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

func shortDate(s string) string {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return s
	}
	return fmt.Sprintf("%d %s %d", t.Day(), shortMonth[t.Month()-1], t.Year())
}

// fieldChecks are the issues of contract 0111 §5 on the fields of rec: required_if (evaluated in s, fail closed) and
// the value checks. prefix is a row's path ("items.0.") and lead goes before a row's messages.
func (o *op) fieldChecks(m *meta.Model, rec store.Record, s *scope, prefix, lead string) []Issue {
	var out []Issue
	for _, f := range m.Fields {
		if f.Type == "table" {
			if c := f.Checks.RequiredIf; c != "" && len(rows(rec[f.Name])) == 0 && condHolds(o, s, m, f, c) {
				out = append(out, Issue{Field: prefix + f.Name, Code: "required", Message: lead + labelOr(f) + " wajib diisi"})
			}
			continue
		}
		v := rec[f.Name]
		empty := missing(v) || f.Type == "multilink" && len(store.MultilinkNames(v)) == 0 // a multilink: no name (contract 0115 §3)
		if c := f.Checks.RequiredIf; c != "" && !f.Required && empty && condHolds(o, s, m, f, c) {
			out = append(out, Issue{Field: prefix + f.Name, Code: "required", Message: lead + labelOr(f) + " wajib diisi"})
		}
		if !f.Checks.Any() || f.IsPassword() { // a password's text was checked before it was hashed
			continue
		}
		if meta.TextCheckTypes[f.Type] {
			out = append(out, textChecks(f, str(v), prefix+f.Name, lead)...)
		}
		out = append(out, boundChecks(f, v, prefix+f.Name, lead)...)
	}
	return out
}

// condHolds evaluates a required_if or read_only_if; an expression that cannot be evaluated counts as true.
func condHolds(o *op, s *scope, m *meta.Model, f *meta.Field, expr string) bool {
	v, err := s.eval(expr)
	if err != nil {
		o.e.Log("field %s.%s condition could not be evaluated on %v: %v", m.Name, f.Name, s.rec["name"], err)
		return true
	}
	return cel.Truthy(v)
}

// readOnlyIfChanged refuses a client update that changes a field whose read_only_if holds on the stored record (cur),
// on the document and on child rows that match a stored row by name (contract 0111 §6).
func (o *op) readOnlyIfChanged(m *meta.Model, cur, rec store.Record) []Issue {
	var out []Issue
	var s *scope
	for _, f := range m.Fields {
		if f.Type == "table" {
			cm := o.registry().Models[f.Of]
			if cm == nil || !hasReadOnlyIf(cm) {
				continue
			}
			stored := map[string]map[string]any{}
			for _, r := range rows(cur[f.Name]) {
				if n := str(r["name"]); n != "" {
					stored[n] = r
				}
			}
			for i, row := range rows(rec[f.Name]) {
				sr := stored[str(row["name"])]
				if sr == nil {
					continue
				}
				if s == nil {
					s = o.scope(m, cur)
				}
				rs := o.scope(cm, sr)
				rs.parent = s
				for _, cf := range cm.Fields {
					if cf.Checks.ReadOnlyIf == "" || cf.Type == "table" || sameFieldValue(cf, row[cf.Name], sr[cf.Name]) {
						continue
					}
					if condHolds(o, rs, cm, cf, cf.Checks.ReadOnlyIf) {
						out = append(out, Issue{Field: fmt.Sprintf("%s.%d.%s", f.Name, i, cf.Name), Code: "read_only",
							Message: fmt.Sprintf("%s baris %d: %s tidak bisa diubah saat ini", labelOr(f), i+1, labelOr(cf))})
					}
				}
			}
			continue
		}
		if f.Checks.ReadOnlyIf == "" || sameFieldValue(f, rec[f.Name], cur[f.Name]) {
			continue
		}
		if s == nil {
			s = o.scope(m, cur)
		}
		if condHolds(o, s, m, f, f.Checks.ReadOnlyIf) {
			out = append(out, Issue{Field: f.Name, Code: "read_only", Message: labelOr(f) + " tidak bisa diubah saat ini"})
		}
	}
	return out
}

func hasReadOnlyIf(m *meta.Model) bool {
	for _, f := range m.Fields {
		if f.Checks.ReadOnlyIf != "" {
			return true
		}
	}
	return false
}

// sameFieldValue compares a field's new and stored value, a missing value as the field's zero.
func sameFieldValue(f *meta.Field, a, b any) bool {
	if a == nil {
		a = store.Zero(f)
	}
	if b == nil {
		b = store.Zero(f)
	}
	return cel.Equal(a, b)
}
