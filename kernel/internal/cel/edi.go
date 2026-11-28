package cel

import (
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/edi"
)

// ediCall runs the EDI helpers (contract 0095 §4): edi_parse, edi_render, edi_segments, edi_loops, edi_value and
// edi_ack. They read and build the map form of an interchange (edi.ToMap). edi_parse reads at most 1 MiB
// (edi.TextLimits). They are refused in list filters (engine.matching, IsEDIFunction).
func (e *evaluator) ediCall(fn string, args []any) (out any, err error) {
	// last resort: a helper bug must fail the expression, never the process (the shapes that panicked are
	// checked in the edi package; this keeps any other one from reaching an unrecovered eval path)
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, errf("%s(): internal error: %v", fn, r)
		}
	}()
	for i := range args {
		args[i] = Unwrap(args[i])
	}
	arity := func(min, max int) error {
		if len(args) < min || len(args) > max {
			if min == max {
				return errf("%s() takes %d argument(s), got %d", fn, min, len(args))
			}
			return errf("%s() takes %d to %d arguments, got %d", fn, min, max, len(args))
		}
		return nil
	}
	text := func(i int) (string, error) {
		s, ok := args[i].(string)
		if !ok {
			return "", errf("%s() needs text as argument %d, got %s", fn, i+1, typeName(args[i]))
		}
		return s, nil
	}
	switch fn {
	case "edi_parse":
		if err := arity(1, 1); err != nil {
			return nil, err
		}
		s, err := text(0)
		if err != nil {
			return nil, err
		}
		t, err := edi.ParseText(s, edi.TextLimits)
		if err != nil {
			return nil, wrapErr(err)
		}
		return edi.ToMap(t), nil
	case "edi_render":
		if err := arity(1, 1); err != nil {
			return nil, err
		}
		t, err := edi.FromMap(args[0])
		if err != nil {
			return nil, wrapErr(err)
		}
		out, err := edi.RenderText(t, e.ediNow())
		if err != nil {
			return nil, wrapErr(err)
		}
		return out, nil
	case "edi_ack":
		if err := arity(2, 2); err != nil {
			return nil, err
		}
		ctl, err := text(1)
		if err != nil {
			return nil, err
		}
		t, err := edi.FromMap(args[0])
		if err != nil {
			return nil, wrapErr(err)
		}
		a, err := edi.Ack(t, ctl)
		if err != nil {
			return nil, wrapErr(err)
		}
		return edi.ToMap(a), nil
	case "edi_segments":
		if err := arity(2, 2); err != nil {
			return nil, err
		}
		tag, err := text(1)
		if err != nil {
			return nil, err
		}
		out, err := edi.Segments(args[0], tag)
		if err != nil {
			return nil, errf("edi_segments(): %v", err)
		}
		return out, nil
	case "edi_loops":
		if err := arity(2, 3); err != nil {
			return nil, err
		}
		tag, err := text(1)
		if err != nil {
			return nil, err
		}
		var stops []string
		if len(args) == 3 {
			l, ok := args[2].([]any)
			if !ok {
				return nil, errf("edi_loops() needs a list of stop tags as argument 3")
			}
			stops = []string{}
			for _, x := range l {
				s, ok := Unwrap(x).(string)
				if !ok {
					return nil, errf("edi_loops() stop tags must be text")
				}
				stops = append(stops, s)
			}
		}
		out, err := edi.Loops(args[0], tag, stops)
		if err != nil {
			return nil, errf("edi_loops(): %v", err)
		}
		return out, nil
	case "edi_value":
		if err := arity(2, 4); err != nil {
			return nil, err
		}
		pos := []any{int64(1), int64(1), int64(1)}
		copy(pos, args[1:])
		v, err := edi.Value(args[0], pos[0], pos[1], pos[2])
		if err != nil {
			return nil, errf("edi_value(): %v", err)
		}
		return v, nil
	}
	return nil, errf("unknown function %s()", fn)
}

// ediNow is the render clock: the env's now() in the site's zone.
func (e *evaluator) ediNow() time.Time {
	t := time.Now()
	if e.env.Now != nil {
		t = e.env.Now()
	}
	if e.env.Loc != nil {
		t = t.In(e.env.Loc)
	}
	return t
}

// IsEDIFunction reports an EDI helper name (contract 0095 §4).
func IsEDIFunction(name string) bool { return strings.HasPrefix(name, "edi_") }

// FunctionNames lists the global functions an expression calls (not methods), each once in order of first use.
func FunctionNames(p *Program) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(x Expr)
	walk = func(x Expr) {
		switch n := x.(type) {
		case *Call:
			if n.Target == nil && !seen[n.Fn] {
				seen[n.Fn] = true
				out = append(out, n.Fn)
			}
			if n.Target != nil {
				walk(n.Target)
			}
			for _, a := range n.Args {
				walk(a)
			}
		case *Select:
			walk(n.X)
		case *Index:
			walk(n.X)
			walk(n.I)
		case *List:
			for _, a := range n.Elems {
				walk(a)
			}
		case *MapLit:
			for i := range n.Keys {
				walk(n.Keys[i])
				walk(n.Vals[i])
			}
		case *Unary:
			walk(n.X)
		case *Binary:
			walk(n.L)
			walk(n.R)
		case *Cond:
			walk(n.C)
			walk(n.T)
			walk(n.F)
		case *Comp:
			walk(n.Range)
			if n.Filter != nil {
				walk(n.Filter)
			}
			walk(n.Body)
		case *Has:
			walk(n.X)
		}
	}
	if p != nil {
		walk(p.Root)
	}
	return out
}
