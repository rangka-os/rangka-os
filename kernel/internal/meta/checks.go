package meta

import (
	"math/big"
	"regexp"
	"strconv"
)

// FieldChecks are the checks a field states on its value (contract 0111 §5). The zero value checks nothing.
type FieldChecks struct {
	Pattern     *regexp.Regexp // compiled as ^(?:pattern)$; nil without a pattern or when it does not compile
	PatternText string
	// Min and Max are the bounds as written: a number (*big.Rat) for numeric types, "YYYY-MM-DD" for date and
	// "HH:MM[:SS]" for time (string). nil when unset.
	Min, Max       any
	MinLen, MaxLen int // -1 when unset
	Message        Label
	RequiredIf     string
	ReadOnlyIf     string
}

// Any reports whether the field states a value check (pattern, a bound or a length).
func (c *FieldChecks) Any() bool {
	return c.PatternText != "" || c.Min != nil || c.Max != nil || c.MinLen >= 0 || c.MaxLen >= 0
}

func parseChecks(fm map[string]any) FieldChecks {
	c := FieldChecks{MinLen: -1, MaxLen: -1, Message: label(fm["message"]), RequiredIf: celText(fm["required_if"]),
		ReadOnlyIf: celText(fm["read_only_if"])}
	if p, ok := fm["pattern"].(string); ok && p != "" {
		c.PatternText = p
		c.Pattern, _ = regexp.Compile("^(?:" + p + ")$")
	}
	c.Min, c.Max = bound(fm["min"]), bound(fm["max"])
	if n, ok := whole(fm["min_length"]); ok {
		c.MinLen = n
	}
	if n, ok := whole(fm["max_length"]); ok {
		c.MaxLen = n
	}
	return c
}

// bound reads a min or max: numbers as exact rationals, text as written.
func bound(v any) any {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return new(big.Rat).SetInt64(int64(x))
	case int64:
		return new(big.Rat).SetInt64(x)
	case float64:
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(x, 'g', -1, 64))
		if ok {
			return r
		}
	}
	return nil
}

func whole(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, x >= 0
	case int64:
		return int(x), x >= 0
	case float64:
		if x >= 0 && x == float64(int(x)) {
			return int(x), true
		}
	}
	return 0, false
}
