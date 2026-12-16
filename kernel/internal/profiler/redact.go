package profiler

import (
	"strings"
	"unicode/utf8"
)

// MaxSQL is the length of a stored statement's text after redaction (contract 0155 §3); heldSQL what a request in
// flight holds of it.
const (
	MaxSQL  = 2000
	heldSQL = 4000
)

// RedactSQL takes every value out of a statement's text (contract 0155 §3): string literals ('…', E'…', the bodies of
// dollar quotes) become '?', numeric literals ?, comments go and white space folds to one space. Placeholders ($1),
// identifiers (quoted or not, with digits or not) and keywords stay. The result is cut at MaxSQL characters.
//
// It is lexical and errs on the side of removing: whatever looks like a literal goes. A statement it cannot finish
// reading (an unterminated quote) keeps what came before and ends in '?'.
func RedactSQL(sql string) string {
	var b strings.Builder
	b.Grow(min(len(sql), MaxSQL+8))
	space := false // a space is owed before the next token
	emit := func(s string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(s)
	}
	n := len(sql)
	for i := 0; i < n && b.Len() <= MaxSQL; {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			space = true
			i++
		case c == '-' && i+1 < n && sql[i+1] == '-': // a line comment
			for i < n && sql[i] != '\n' {
				i++
			}
			space = true
		case c == '/' && i+1 < n && sql[i+1] == '*': // a block comment (they nest in PostgreSQL)
			depth := 0
			for i < n {
				if sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					i += 2
				} else if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					i += 2
					if depth == 0 {
						break
					}
				} else {
					i++
				}
			}
			space = true
		case c == '\'':
			i = skipString(sql, i+1, false)
			emit("'?'")
		case (c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'' && !identBefore(sql, i):
			i = skipString(sql, i+2, true)
			emit("'?'")
		case c == '"': // a quoted identifier stays as it is
			j := i + 1
			for j < n {
				if sql[j] == '"' {
					if j+1 < n && sql[j+1] == '"' {
						j += 2
						continue
					}
					j++
					break
				}
				j++
			}
			emit(sql[i:min(j, n)])
			i = j
		case c == '$':
			if i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9' { // a placeholder
				j := i + 1
				for j < n && sql[j] >= '0' && sql[j] <= '9' {
					j++
				}
				emit(sql[i:j])
				i = j
				continue
			}
			if end, ok := dollarQuote(sql, i); ok {
				i = end
				emit("'?'")
				continue
			}
			emit("$")
			i++
		case c >= '0' && c <= '9' || c == '.' && i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9':
			if identBefore(sql, i) { // a digit inside an identifier (rk_tag2)
				j := i
				for j < n && identChar(sql[j]) {
					j++
				}
				emit(sql[i:j])
				i = j
				continue
			}
			j := i
			for j < n && (sql[j] >= '0' && sql[j] <= '9' || sql[j] == '.' || sql[j] == '_' || sql[j] == 'e' || sql[j] == 'E' ||
				(sql[j] == '+' || sql[j] == '-') && j > i && (sql[j-1] == 'e' || sql[j-1] == 'E') ||
				sql[j] == 'x' || sql[j] == 'X' || sql[j] >= 'a' && sql[j] <= 'f' && j > i+1 && (sql[i+1] == 'x' || sql[i+1] == 'X') ||
				sql[j] >= 'A' && sql[j] <= 'F' && j > i+1 && (sql[i+1] == 'x' || sql[i+1] == 'X')) {
				j++
			}
			emit("?")
			i = j
		case identChar(c):
			j := i
			for j < n && identChar(sql[j]) {
				j++
			}
			emit(sql[i:j])
			i = j
		default:
			_, size := utf8.DecodeRuneInString(sql[i:])
			// punctuation hugs its neighbours: "(a, b)" stays as written apart from folded white space
			emit(sql[i : i+size])
			i += size
		}
	}
	out := b.String()
	if len(out) > MaxSQL {
		cut := MaxSQL
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut] + "…"
	}
	return out
}

// skipString returns the index after the string literal whose body starts at i (the quote already read). A doubled
// quote is a quote; with escapes (E'…'), a backslash escapes the next byte.
func skipString(s string, i int, escapes bool) int {
	for i < len(s) {
		switch {
		case escapes && s[i] == '\\':
			i += 2
		case s[i] == '\'':
			if i+1 < len(s) && s[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		default:
			i++
		}
	}
	return len(s)
}

// dollarQuote reads a dollar-quoted string starting at i ($$…$$ or $tag$…$tag$) and returns the index after it; ok is
// false when s[i:] does not open one.
func dollarQuote(s string, i int) (int, bool) {
	j := i + 1
	for j < len(s) && s[j] != '$' {
		if !identChar(s[j]) || s[j] >= '0' && s[j] <= '9' && j == i+1 {
			return 0, false
		}
		j++
	}
	if j >= len(s) {
		return 0, false
	}
	tag := s[i : j+1]
	end := strings.Index(s[j+1:], tag)
	if end < 0 {
		return len(s), true
	}
	return j + 1 + end + len(tag), true
}

func identChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// identBefore reports whether the byte before i continues an identifier (so s[i] is part of it).
func identBefore(s string, i int) bool { return i > 0 && (identChar(s[i-1]) || s[i-1] == '$') }
