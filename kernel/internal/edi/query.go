package edi

import (
	"fmt"
	"math"
)

// The query helpers read the map form of a tree (ToMap): CEL's edi_segments, edi_loops and edi_value
// (contract 0095 §4).

// segmentList returns the segments of a message map, or the list itself when given a list of segments.
func segmentList(v any) ([]any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case []any:
		return x, nil
	case map[string]any:
		if segs, ok := x["segments"].([]any); ok {
			return segs, nil
		}
		if _, ok := x["tag"]; ok {
			return []any{x}, nil
		}
		return nil, fmt.Errorf("a map without segments (give a message, not the whole tree: tree.messages[0])")
	}
	return nil, fmt.Errorf("a %T has no segments", v)
}

func tagOf(v any) string {
	if m, ok := v.(map[string]any); ok {
		t, _ := m["tag"].(string)
		return t
	}
	return ""
}

// Segments returns the segments of v (a message, a list of segments, a loop) whose tag is tag.
func Segments(v any, tag string) ([]any, error) {
	segs, err := segmentList(v)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, s := range segs {
		if tagOf(s) == tag {
			out = append(out, s)
		}
	}
	return out, nil
}

// defaultStops end the last loop of a message body.
var defaultStops = map[string]bool{"UNS": true, "CNT": true, "CTT": true}

// Loops cuts the segments of v into lists, each starting at a segment with tag start and running to the next one
// or to a segment whose tag is in stops (the default stops when stops is nil). Segments before the first start
// are not in any loop.
func Loops(v any, start string, stops []string) ([]any, error) {
	segs, err := segmentList(v)
	if err != nil {
		return nil, err
	}
	stop := defaultStops
	if stops != nil {
		stop = map[string]bool{}
		for _, s := range stops {
			stop[s] = true
		}
	}
	out := []any{}
	var cur []any
	for _, s := range segs {
		tag := tagOf(s)
		switch {
		case tag == start:
			if cur != nil {
				out = append(out, cur)
			}
			cur = []any{s}
		case stop[tag]:
			if cur != nil {
				out = append(out, cur)
			}
			cur = nil
		case cur != nil:
			cur = append(cur, s)
		}
	}
	if cur != nil {
		out = append(out, cur)
	}
	return out, nil
}

func index(name string, v any) (int, error) {
	switch x := v.(type) {
	case int64:
		if x >= 1 && x <= 999 {
			return int(x), nil
		}
	case float64:
		if x == math.Trunc(x) && x >= 1 && x <= 999 {
			return int(x), nil
		}
	}
	return 0, fmt.Errorf("the %s position must be a whole number from 1 to 999", name)
}

// Value returns element e, component c, repetition r (1-based) of a segment map; nil when absent or empty.
func Value(seg any, e, c, r any) (any, error) {
	if seg == nil {
		return nil, nil
	}
	m, ok := seg.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("edi_value needs a segment, got a %T", seg)
	}
	ei, err := index("element", e)
	if err != nil {
		return nil, err
	}
	ci, err := index("component", c)
	if err != nil {
		return nil, err
	}
	ri, err := index("repetition", r)
	if err != nil {
		return nil, err
	}
	els, _ := m["elements"].([]any)
	if ei > len(els) {
		return nil, nil
	}
	el := els[ei-1]
	if rm, ok := el.(map[string]any); ok {
		reps, _ := rm["repeats"].([]any)
		if ri > len(reps) {
			return nil, nil
		}
		el = reps[ri-1]
	} else if ri > 1 {
		return nil, nil
	}
	var v any
	switch x := el.(type) {
	case []any:
		if ci > len(x) {
			return nil, nil
		}
		v = x[ci-1]
	default:
		if ci > 1 {
			return nil, nil
		}
		v = x
	}
	if s, ok := v.(string); ok && s == "" {
		return nil, nil
	}
	return v, nil
}
