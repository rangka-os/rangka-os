package meta

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Checks on a field (contract 0111 §5): which types take which check, the portable pattern subset and the bound
// formats. The validators and the engine share them; rangka_validate.py mirrors them (TEXT_CHECK_TYPES,
// BOUND_TYPES, pattern_problem, parse_clock, parse_day).

// TextCheckTypes are the types pattern, min_length and max_length apply to. Not richtext (its length is HTML) and
// not color.
var TextCheckTypes = map[string]bool{"data": true, "text": true, "phone": true, "npwp": true, "email": true, "url": true,
	"password": true, "barcode": true, "markdown": true}

// BoundTypes are the types min and max apply to, with the kind of their bounds: "number", "date" ("YYYY-MM-DD") or
// "time" ("HH:MM" or "HH:MM:SS").
var BoundTypes = map[string]string{"int": "number", "float": "number", "currency": "number", "percent": "number",
	"rating": "number", "money": "number", "date": "date", "time": "time"}

// CheckKeys are the keys of a check, in the order they are reported: the keys an overlay's checks may set.
var CheckKeys = []string{"pattern", "min", "max", "min_length", "max_length", "message", "required_if", "read_only_if"}

// maxRepeat is the highest repeat count of the portable subset (RE2's own limit).
const maxRepeat = 1000

var repeatRe = regexp.MustCompile(`^\{([0-9]*)(,([0-9]*))?\}`)

func isHex(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isAlnum(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// PatternProblem is "" when p is inside the portable subset of regular expressions (contract 0111 §5: the same in
// Go, Python and the browser) and compiles as ^(?:p)$; otherwise a short reason. The scan is mirrored by
// pattern_problem in rangka_validate.py, so both validators refuse the same patterns with the same words.
func PatternProblem(p string) string {
	r := []rune(p)
	n := len(r)
	inClass, classStart, prevQuant := false, false, false
	for i := 0; i < n; {
		c := r[i]
		if c == '\\' {
			if i+1 >= n {
				return "it ends with a lone backslash"
			}
			d := r[i+1]
			if d >= 0x80 {
				return fmt.Sprintf(`\%c is not portable: escape only ASCII punctuation`, d)
			}
			if isAlnum(d) {
				switch {
				case d == 'd' || d == 'D' || d == 'w' || d == 'W' || d == 's' || d == 'S' ||
					d == 't' || d == 'n' || d == 'r' || d == 'f' || d == 'v':
				case d == 'b' || d == 'B':
					if inClass {
						return fmt.Sprintf(`\%c inside [...] is not portable`, d)
					}
				case d == 'x':
					if i+3 >= n || !isHex(r[i+2]) || !isHex(r[i+3]) {
						return `\x needs exactly two hex digits`
					}
					i += 2
				default:
					return fmt.Sprintf(`\%c is not portable (no back-references, \A \z \Z \G \K \p \P or other escapes)`, d)
				}
			}
			i += 2
			classStart, prevQuant = false, false
			continue
		}
		if inClass {
			if c == '[' && i+1 < n && r[i+1] == ':' {
				return "POSIX classes ([[:...:]]) are not portable"
			}
			if c == ']' && !classStart {
				inClass = false
			}
			classStart = false
			i++
			continue
		}
		switch c {
		case '[':
			inClass, classStart, prevQuant = true, true, false
			i++
			if i < n && r[i] == '^' {
				i++
			}
			continue
		case '(':
			prevQuant = false
			if i+1 < n && r[i+1] == '?' {
				if i+2 >= n || r[i+2] != ':' {
					return "(? may only start (?: (no look-around, inline flags or named groups)"
				}
				i += 3
				continue
			}
		case '*', '+', '?':
			switch {
			case c == '+' && prevQuant:
				return "possessive quantifiers (*+ ++ ?+) are not portable"
			case c == '?' && prevQuant:
				prevQuant = false // lazy
			default:
				prevQuant = true
			}
			i++
			continue
		case '{':
			if m := repeatRe.FindStringSubmatch(string(r[i:])); m != nil {
				if m[1] == "" && m[2] != "" {
					return "{,n} is not portable: write {0,n}"
				}
				if m[1] != "" {
					if repeatTooBig(m[1]) || repeatTooBig(m[3]) {
						return fmt.Sprintf("repeat counts above %d are not portable", maxRepeat)
					}
					i += len([]rune(m[0]))
					prevQuant = true
					continue
				}
			}
		}
		prevQuant = false
		i++
	}
	if _, err := regexp.Compile("^(?:" + p + ")$"); err != nil {
		return "it does not compile as a regular expression"
	}
	return ""
}

func repeatTooBig(s string) bool {
	if s == "" {
		return false
	}
	if len(s) > 4 {
		return true
	}
	n, _ := strconv.Atoi(s)
	return n > maxRepeat
}

var clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])(?::([0-5][0-9]))?$`)

// ParseClock reads a time bound: "HH:MM" or "HH:MM:SS", two digits each, 00-23, 00-59, 00-59. secs is the time of
// day in seconds.
func ParseClock(s string) (secs int, ok bool) {
	m := clockRe.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec := 0
	if m[3] != "" {
		sec, _ = strconv.Atoi(m[3])
	}
	return h*3600 + mi*60 + sec, true
}

var dayRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// ParseDay reports whether s is a valid date "YYYY-MM-DD".
func ParseDay(s string) bool {
	if !dayRe.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}
