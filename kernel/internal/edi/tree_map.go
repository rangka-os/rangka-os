package edi

import (
	"fmt"
	"math"
	"strconv"
)

// ToMap gives the tree as plain values (maps, lists, texts, bools and int64), the shape CEL and emit read
// (contract 0095 §1).
func ToMap(t *Tree) map[string]any {
	sep := func(c byte) string {
		if c == 0 {
			return ""
		}
		return string(c)
	}
	s := t.Separators
	ix := t.Interchange
	groups := make([]any, len(t.Groups))
	for i, g := range t.Groups {
		groups[i] = map[string]any{"segment": segmentMap(g.Segment), "type": g.Type, "sender": g.Sender, "receiver": g.Receiver,
			"date": g.Date, "time": g.Time, "control": g.Control, "version": g.Version}
	}
	msgs := make([]any, len(t.Messages))
	for i, m := range t.Messages {
		segs := make([]any, len(m.Segments))
		for k := range m.Segments {
			segs[k] = segmentMap(&m.Segments[k])
		}
		var g any
		if m.Group >= 0 {
			g = int64(m.Group)
		}
		msgs[i] = map[string]any{"group": g, "segment": segmentMap(m.Segment), "type": m.Type, "version": m.Version, "ref": m.Ref, "segments": segs}
	}
	var test any
	if ix.Test != nil {
		test = *ix.Test
	}
	return map[string]any{
		"standard": t.Standard,
		"syntax":   map[string]any{"charset": t.Syntax.Charset, "version": t.Syntax.Version},
		"separators": map[string]any{"component": sep(s.Component), "element": sep(s.Element), "decimal": sep(s.Decimal),
			"release": sep(s.Release), "repetition": sep(s.Repetition), "segment": sep(s.Segment), "una": s.UNA, "suffix": s.Suffix},
		"interchange": map[string]any{"segment": segmentMap(ix.Segment), "sender": ix.Sender, "sender_qualifier": ix.SenderQualifier,
			"receiver": ix.Receiver, "receiver_qualifier": ix.ReceiverQualifier, "date": ix.Date, "time": ix.Time,
			"control": ix.Control, "test": test},
		"groups":   groups,
		"messages": msgs,
	}
}

func segmentMap(s *Segment) any {
	if s == nil {
		return nil
	}
	els := make([]any, len(s.Elements))
	for i, el := range s.Elements {
		els[i] = elementValue(el)
	}
	return map[string]any{"tag": s.Tag, "elements": els}
}

func compsValue(c []string) any {
	if len(c) == 1 {
		return c[0]
	}
	out := make([]any, len(c))
	for i, v := range c {
		out[i] = v
	}
	return out
}

func elementValue(el Element) any {
	if len(el) == 1 {
		return compsValue(el[0])
	}
	reps := make([]any, len(el))
	for i, r := range el {
		reps[i] = compsValue(r)
	}
	return map[string]any{"repeats": reps}
}

// treeErr is a shape error of a tree given to Render.
func treeErr(path, format string, a ...any) error {
	return renderErr("%s: %s", path, fmt.Sprintf(format, a...))
}

// scalar turns a tree value into text: text as is, numbers in decimal without exponent, null as empty.
func scalar(path string, v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case int:
		return strconv.Itoa(x), nil
	case uint64:
		return strconv.FormatUint(x, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", treeErr(path, "not a number")
		}
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case fmt.Stringer:
		return x.String(), nil
	}
	return "", treeErr(path, "a %T is not a value", v)
}

func comps(path string, v any) ([]string, error) {
	if l, ok := v.([]any); ok {
		if len(l) == 0 {
			return []string{""}, nil
		}
		out := make([]string, len(l))
		for i, x := range l {
			if _, nested := x.([]any); nested {
				return nil, treeErr(fmt.Sprintf("%s[%d]", path, i), "a component cannot be a list: use {repeats: [...]} for repetitions")
			}
			s, err := scalar(fmt.Sprintf("%s[%d]", path, i), x)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return out, nil
	}
	s, err := scalar(path, v)
	return []string{s}, err
}

func elementOf(path string, v any) (Element, error) {
	if m, ok := v.(map[string]any); ok {
		reps, ok := m["repeats"].([]any)
		if !ok || len(reps) == 0 {
			return nil, treeErr(path, "an element map must be {repeats: [...]}")
		}
		el := make(Element, len(reps))
		for i, r := range reps {
			c, err := comps(fmt.Sprintf("%s.repeats[%d]", path, i), r)
			if err != nil {
				return nil, err
			}
			el[i] = c
		}
		return el, nil
	}
	c, err := comps(path, v)
	if err != nil {
		return nil, err
	}
	return Element{c}, nil
}

func segmentOf(path string, v any) (*Segment, error) {
	if v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, treeErr(path, "a segment is {tag, elements}")
	}
	tag, _ := m["tag"].(string)
	s := &Segment{Tag: tag}
	if m["elements"] != nil {
		els, ok := m["elements"].([]any)
		if !ok {
			return nil, treeErr(path+".elements", "must be a list")
		}
		for i, e := range els {
			el, err := elementOf(fmt.Sprintf("%s.elements[%d]", path, i), e)
			if err != nil {
				return nil, err
			}
			s.Elements = append(s.Elements, el)
		}
	}
	return s, nil
}

func text(path string, m map[string]any, k string) (string, error) {
	return scalar(path+"."+k, m[k])
}

func sepOf(path string, m map[string]any, k string) (byte, error) {
	s, err := text(path, m, k)
	if err != nil {
		return 0, err
	}
	if len(s) > 1 {
		return 0, treeErr(path+"."+k, "a separator is one character")
	}
	if s == "" {
		return 0, nil
	}
	return s[0], nil
}

func mapAt(path string, v any) (map[string]any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, treeErr(path, "must be a map")
	}
	return m, nil
}

// FromMap reads a tree given as plain values (from CEL, or ToMap). Missing values are empty: Render fills or
// refuses them.
func FromMap(v any) (*Tree, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, renderErr("the tree must be a map")
	}
	t := &Tree{}
	t.Standard, _ = m["standard"].(string)
	var err error
	syn, err := mapAt("syntax", m["syntax"])
	if err != nil {
		return nil, err
	}
	if t.Syntax.Charset, err = text("syntax", syn, "charset"); err != nil {
		return nil, err
	}
	if t.Syntax.Version, err = text("syntax", syn, "version"); err != nil {
		return nil, err
	}
	sm, err := mapAt("separators", m["separators"])
	if err != nil {
		return nil, err
	}
	s := &t.Separators
	for _, f := range []struct {
		k string
		p *byte
	}{{"component", &s.Component}, {"element", &s.Element}, {"decimal", &s.Decimal}, {"release", &s.Release}, {"repetition", &s.Repetition}, {"segment", &s.Segment}} {
		if *f.p, err = sepOf("separators", sm, f.k); err != nil {
			return nil, err
		}
	}
	s.UNA, _ = sm["una"].(bool)
	if s.Suffix, err = text("separators", sm, "suffix"); err != nil {
		return nil, err
	}
	if s.Suffix != "" && s.Suffix != "\n" && s.Suffix != "\r\n" && s.Suffix != "\r" {
		return nil, treeErr("separators.suffix", "must be empty or a line break")
	}
	im, err := mapAt("interchange", m["interchange"])
	if err != nil {
		return nil, err
	}
	ix := &t.Interchange
	if ix.Segment, err = segmentOf("interchange.segment", im["segment"]); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		k string
		p *string
	}{{"sender", &ix.Sender}, {"sender_qualifier", &ix.SenderQualifier}, {"receiver", &ix.Receiver}, {"receiver_qualifier", &ix.ReceiverQualifier},
		{"date", &ix.Date}, {"time", &ix.Time}, {"control", &ix.Control}} {
		if *f.p, err = text("interchange", im, f.k); err != nil {
			return nil, err
		}
	}
	if b, ok := im["test"].(bool); ok {
		ix.Test = &b
	}
	if m["groups"] != nil {
		gl, ok := m["groups"].([]any)
		if !ok {
			return nil, treeErr("groups", "must be a list")
		}
		for i, x := range gl {
			p := fmt.Sprintf("groups[%d]", i)
			gm, err := mapAt(p, x)
			if err != nil {
				return nil, err
			}
			g := Group{}
			if g.Segment, err = segmentOf(p+".segment", gm["segment"]); err != nil {
				return nil, err
			}
			for _, f := range []struct {
				k string
				p *string
			}{{"type", &g.Type}, {"sender", &g.Sender}, {"receiver", &g.Receiver}, {"date", &g.Date}, {"time", &g.Time}, {"control", &g.Control}, {"version", &g.Version}} {
				if *f.p, err = text(p, gm, f.k); err != nil {
					return nil, err
				}
			}
			t.Groups = append(t.Groups, g)
		}
	}
	ml, ok := m["messages"].([]any)
	if !ok && m["messages"] != nil {
		return nil, treeErr("messages", "must be a list")
	}
	segs := 0
	for i, x := range ml {
		p := fmt.Sprintf("messages[%d]", i)
		mm, err := mapAt(p, x)
		if err != nil {
			return nil, err
		}
		msg := Message{Group: -1}
		switch g := mm["group"].(type) {
		case nil:
		case int64:
			msg.Group = int(g)
		case float64:
			if g != math.Trunc(g) {
				return nil, treeErr(p+".group", "must be a whole number")
			}
			msg.Group = int(g)
		default:
			return nil, treeErr(p+".group", "must be a group index or null")
		}
		if msg.Group < 0 && mm["group"] != nil {
			return nil, treeErr(p+".group", "must not be negative")
		}
		if msg.Segment, err = segmentOf(p+".segment", mm["segment"]); err != nil {
			return nil, err
		}
		for _, f := range []struct {
			k string
			p *string
		}{{"type", &msg.Type}, {"version", &msg.Version}, {"ref", &msg.Ref}} {
			if *f.p, err = text(p, mm, f.k); err != nil {
				return nil, err
			}
		}
		sl, ok := mm["segments"].([]any)
		if !ok && mm["segments"] != nil {
			return nil, treeErr(p+".segments", "must be a list")
		}
		for k, sx := range sl {
			if segs++; segs > DefaultLimits.MaxSegments {
				return nil, &Error{Code: CodeLimit, Msg: fmt.Sprintf("more than %d segments", DefaultLimits.MaxSegments)}
			}
			sg, err := segmentOf(fmt.Sprintf("%s.segments[%d]", p, k), sx)
			if err != nil {
				return nil, err
			}
			if sg == nil {
				return nil, treeErr(fmt.Sprintf("%s.segments[%d]", p, k), "a segment cannot be null")
			}
			msg.Segments = append(msg.Segments, *sg)
		}
		t.Messages = append(t.Messages, msg)
	}
	if err := checkShape(t, DefaultLimits); err != nil {
		return nil, err
	}
	return t, nil
}

// checkShape refuses a tree Parse would refuse for its size, so whatever Render writes reads back
// (contract 0095 §3).
func checkShape(t *Tree, lim Limits) error {
	if len(t.Messages) > lim.MaxMessages {
		return &Error{Code: CodeLimit, Msg: fmt.Sprintf("more than %d messages", lim.MaxMessages)}
	}
	elems, values, segs := 0, 0, 0
	one := func(path string, s *Segment) error {
		if s == nil {
			return nil
		}
		if segs++; segs > lim.MaxSegments {
			return &Error{Code: CodeLimit, Msg: fmt.Sprintf("more than %d segments", lim.MaxSegments)}
		}
		if len(s.Elements) > lim.MaxElements {
			return &Error{Code: CodeLimit, Msg: fmt.Sprintf("%s: more than %d elements", path, lim.MaxElements)}
		}
		segValues := 0
		for _, el := range s.Elements {
			if len(el) > lim.MaxRepeats {
				return &Error{Code: CodeLimit, Msg: fmt.Sprintf("%s: more than %d repetitions", path, lim.MaxRepeats)}
			}
			for _, rep := range el {
				if len(rep) > lim.MaxComponents {
					return &Error{Code: CodeLimit, Msg: fmt.Sprintf("%s: more than %d components", path, lim.MaxComponents)}
				}
				segValues += len(rep)
			}
		}
		if segValues > lim.MaxSegmentValues {
			return &Error{Code: CodeLimit, Msg: fmt.Sprintf("%s: more than %d values", path, lim.MaxSegmentValues)}
		}
		elems += len(s.Elements)
		values += segValues
		if elems > lim.MaxTotalElements || values > lim.MaxTotalValues {
			return &Error{Code: CodeLimit, Msg: fmt.Sprintf("more than %d elements or %d values in the interchange", lim.MaxTotalElements, lim.MaxTotalValues)}
		}
		return nil
	}
	if err := one("interchange.segment", t.Interchange.Segment); err != nil {
		return err
	}
	for i := range t.Groups {
		if err := one(fmt.Sprintf("groups[%d].segment", i), t.Groups[i].Segment); err != nil {
			return err
		}
	}
	for i := range t.Messages {
		m := &t.Messages[i]
		if err := one(fmt.Sprintf("messages[%d].segment", i), m.Segment); err != nil {
			return err
		}
		for k := range m.Segments {
			if err := one(fmt.Sprintf("messages[%d].segments[%d]", i, k), &m.Segments[k]); err != nil {
				return err
			}
		}
	}
	return nil
}
