package cel

import (
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/edi"
)

// ediCall runs the EDI helpers (contract 0095 §4): edi_parse, edi_render, edi_segments, edi_loops, edi_value and
// edi_ack. They read and build the map form of an interchange (edi.ToMap).
func (e *evaluator) ediCall(fn string, args []any) (any, error) {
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
		t, err := edi.ParseText(s, edi.DefaultLimits)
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
