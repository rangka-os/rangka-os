package openapi

import (
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

const flowWidth = 110 // a mapping or list goes on one line when it fits

// emit writes o as a .rk file in key order: block style, with small mappings and lists of scalars in flow style.
func emit(sb *strings.Builder, o *Obj, indent int) {
	pad := strings.Repeat(" ", indent)
	for _, k := range o.Keys {
		v := o.M[k]
		head := pad + rk.Scalar(k, false) + ":"
		if f, ok := flowText(v); ok && len(head)+1+len(f) <= flowWidth {
			sb.WriteString(head + " " + f + "\n")
			continue
		}
		sb.WriteString(head + "\n")
		writeBlock(sb, v, indent+2)
	}
}

func writeBlock(sb *strings.Builder, v any, indent int) {
	switch x := v.(type) {
	case *Obj:
		emit(sb, x, indent)
	case []any:
		pad := strings.Repeat(" ", indent)
		for _, it := range x {
			if f, ok := flowText(it); ok && indent+2+len(f) <= flowWidth {
				sb.WriteString(pad + "- " + f + "\n")
				continue
			}
			o, isObj := it.(*Obj)
			if !isObj {
				// a list inside a list: not produced by the generator
				sb.WriteString(pad + "- " + rk.Scalar(toPlain(it), false) + "\n")
				continue
			}
			var inner strings.Builder
			emit(&inner, o, indent+2)
			sb.WriteString(pad + "- " + strings.TrimLeft(inner.String(), " "))
		}
	default:
		sb.WriteString(strings.Repeat(" ", indent) + rk.Scalar(v, false) + "\n")
	}
}

// flowText renders a scalar, an empty collection, a mapping of scalars or a list of scalars on one line.
func flowText(v any) (string, bool) {
	switch x := v.(type) {
	case *Obj:
		if len(x.Keys) == 0 {
			return "{}", true
		}
		parts := make([]string, 0, len(x.Keys))
		for _, k := range x.Keys {
			if !isScalar(x.M[k]) {
				return "", false
			}
			parts = append(parts, rk.Scalar(k, true)+": "+rk.Scalar(x.M[k], true))
		}
		return "{" + strings.Join(parts, ", ") + "}", true
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			if !isScalar(it) {
				return "", false
			}
			parts = append(parts, rk.Scalar(it, true))
		}
		return "[" + strings.Join(parts, ", ") + "]", true
	}
	return rk.Scalar(v, false), true
}

func isScalar(v any) bool {
	switch v.(type) {
	case *Obj, []any, map[string]any:
		return false
	}
	return true
}

// toPlain converts Obj trees to map[string]any (and int to int64), the shape rk.Node.Data returns.
func toPlain(v any) any {
	switch x := v.(type) {
	case *Obj:
		m := make(map[string]any, len(x.Keys))
		for _, k := range x.Keys {
			m[k] = toPlain(x.M[k])
		}
		return m
	case []any:
		l := make([]any, len(x))
		for i, it := range x {
			l[i] = toPlain(it)
		}
		return l
	case int:
		return int64(x)
	}
	return v
}
