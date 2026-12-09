package cel

import (
	"regexp"
	"regexp/syntax"
)

// MaxPattern is the longest pattern matches() takes in a budgeted evaluation, and MaxRegexSize the largest compiled
// size (about one instruction per literal character, class, operator or repeated copy) it allows there. matches()
// keeps up to 256 compiled patterns of at most MaxPattern characters, least recently used evicted first. A budgeted
// evaluation charges a compile size / 4 steps when the pattern is not cached and len(text) × size / 16 + len(text) /
// 64 steps for the match, before running it (RE2 matching is linear in the text, times the program size).
const (
	MaxPattern   = 1_000
	MaxRegexSize = 5_000
)

type regex struct {
	re   *regexp.Regexp
	size int64
}

var regexes = newLRU[*regex](256, 256*MaxPattern)

// matches is s.matches(pattern).
func (e *evaluator) matches(s, pattern string) (any, error) {
	budgeted := e.env.MaxSteps > 0
	if budgeted && len(pattern) > MaxPattern {
		return nil, wrapErr(ErrBudget)
	}
	rx, ok := regexes.get(pattern)
	if !ok {
		sre, err := syntax.Parse(pattern, syntax.Perl)
		if err != nil {
			return nil, errf("invalid regex: %v", err)
		}
		size := regexSize(sre, MaxRegexSize+1)
		if budgeted {
			if size > MaxRegexSize {
				return nil, wrapErr(ErrBudget)
			}
			if err := e.step(size / 4); err != nil {
				return nil, err
			}
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, errf("invalid regex: %v", err)
		}
		rx = &regex{re, size}
		if len(pattern) <= MaxPattern {
			regexes.put(pattern, rx)
		}
	}
	if budgeted {
		if rx.size > MaxRegexSize {
			return nil, wrapErr(ErrBudget)
		}
		n := int64(len(s))
		if err := e.step(n*rx.size/16 + n/64); err != nil {
			return nil, err
		}
	}
	return rx.re.MatchString(s), nil
}

// regexSize estimates the compiled size of re (the instructions regexp/syntax.Compile would emit), stopping once it
// passes limit: a counted repeat multiplies its body.
func regexSize(re *syntax.Regexp, limit int64) int64 {
	switch re.Op {
	case syntax.OpLiteral:
		return int64(len(re.Rune))
	case syntax.OpRepeat:
		n := int64(re.Max)
		if n < 0 {
			n = int64(re.Min) + 1
		}
		if n == 0 {
			n = 1
		}
		sub := regexSize(re.Sub[0], limit)
		if sub > limit/n {
			return limit + 1
		}
		return n*sub + 1
	}
	total := int64(1)
	for _, sub := range re.Sub {
		if total += regexSize(sub, limit-total); total > limit {
			return total
		}
	}
	if re.Op == syntax.OpCapture {
		total++
	}
	return total
}
