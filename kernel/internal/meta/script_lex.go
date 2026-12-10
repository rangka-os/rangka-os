package meta

import "fmt"

// A lexical check of script sources (contract 0108 §2): the validators' parser. Mirrors rangka_validate.py js_lex
// rule for rule, so both print the same report. It finds what a reviewer can see at a glance (an unterminated
// string, template, comment or regular expression, an unbalanced bracket, a static import or export) and the
// tokens the call and handler rules read. The kernel's own QuickJS compile (jsrt.Runtime.Check) is the full
// grammar: the change-set preview runs it on every script, and the jsrt tests prove the two agree on the
// validator corpus.

// jsTok is one token: kind is "name", "num", "str", "tpl", "re" or "punct".
type jsTok struct {
	kind, val string
	line, col int
	depth     int // bracket depth before the token
}

// jsLexError is the first lexical problem of a source.
type jsLexError struct {
	line, col int
	msg       string
}

const jsSpace = " \t\n\r\v\f\u00a0\ufeff\u2028\u2029"

func jsIsSpace(c rune) bool {
	for _, s := range jsSpace {
		if c == s {
			return true
		}
	}
	return false
}

// jsIdent: ASCII letters, digits, _ and $, and every character past ASCII that is not a space.
func jsIdent(c rune) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80 && !jsIsSpace(c)
}

func jsDigit(c rune) bool { return c >= '0' && c <= '9' }

// jsRegexAfter are the names after which a slash starts a regular expression.
var jsRegexAfter = map[string]bool{"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true,
	"delete": true, "void": true, "throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true}

var jsClose = map[rune]rune{')': '(', ']': '[', '}': '{'}

// jsLex splits src into tokens, or reports its first lexical problem.
func jsLex(src string) ([]jsTok, *jsLexError) {
	s := []rune(src)
	n := len(s)
	var toks []jsTok
	type open struct {
		c         rune // ( [ { or T: a template's ${
		line, col int
	}
	var stack []open
	i, line, col := 0, 1, 1
	adv := func() {
		if s[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
		i++
	}
	// regexOK reports whether a slash here starts a regular expression, from the token before it.
	regexOK := func() bool {
		if len(toks) == 0 {
			return true
		}
		t := toks[len(toks)-1]
		switch t.kind {
		case "num", "str", "tpl", "re":
			return false
		case "name":
			return jsRegexAfter[t.val]
		}
		return t.val != ")" && t.val != "]" && t.val != "}"
	}
	// template scans a template literal's text from just after ` or }, up to the closing ` or a ${.
	template := func(l0, c0 int) *jsLexError {
		for i < n {
			c := s[i]
			if c == '\\' {
				adv()
				if i < n {
					adv()
				}
				continue
			}
			if c == '`' {
				adv()
				return nil
			}
			if c == '$' && i+1 < n && s[i+1] == '{' {
				stack = append(stack, open{'T', line, col})
				adv()
				adv()
				return nil
			}
			adv()
		}
		return &jsLexError{l0, c0, "unterminated template literal"}
	}
	for i < n {
		c := s[i]
		if jsIsSpace(c) {
			adv()
			continue
		}
		l0, c0 := line, col
		depth := len(stack)
		switch {
		case c == '/' && i+1 < n && s[i+1] == '/':
			for i < n && s[i] != '\n' {
				adv()
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			adv()
			adv()
			closed := false
			for i < n {
				if s[i] == '*' && i+1 < n && s[i+1] == '/' {
					adv()
					adv()
					closed = true
					break
				}
				adv()
			}
			if !closed {
				return toks, &jsLexError{l0, c0, "unterminated comment"}
			}
		case c == '"' || c == '\'':
			adv()
			closed := false
			for i < n {
				d := s[i]
				if d == '\\' {
					adv()
					if i < n {
						adv()
					}
					continue
				}
				if d == '\n' {
					break
				}
				adv()
				if d == c {
					closed = true
					break
				}
			}
			if !closed {
				return toks, &jsLexError{l0, c0, "unterminated string"}
			}
			toks = append(toks, jsTok{"str", "", l0, c0, depth})
		case c == '`':
			adv()
			if err := template(l0, c0); err != nil {
				return toks, err
			}
			toks = append(toks, jsTok{"tpl", "", l0, c0, depth})
		case c == '/' && regexOK():
			adv()
			class, closed := false, false
			for i < n {
				d := s[i]
				if d == '\n' {
					break
				}
				if d == '\\' {
					adv()
					if i < n && s[i] != '\n' {
						adv()
					}
					continue
				}
				adv()
				if d == '[' {
					class = true
				} else if d == ']' {
					class = false
				} else if d == '/' && !class {
					closed = true
					break
				}
			}
			if !closed {
				return toks, &jsLexError{l0, c0, "unterminated regular expression"}
			}
			for i < n && jsIdent(s[i]) {
				adv()
			}
			toks = append(toks, jsTok{"re", "", l0, c0, depth})
		case jsDigit(c) || c == '.' && i+1 < n && jsDigit(s[i+1]):
			start := i
			for i < n && (jsIdent(s[i]) || s[i] == '.') {
				adv()
			}
			toks = append(toks, jsTok{"num", string(s[start:i]), l0, c0, depth})
		case jsIdent(c) || c == '\\':
			start := i
			for i < n && (jsIdent(s[i]) || s[i] == '\\') {
				adv()
			}
			toks = append(toks, jsTok{"name", string(s[start:i]), l0, c0, depth})
		case c == '(' || c == '[' || c == '{':
			stack = append(stack, open{c, l0, c0})
			adv()
			toks = append(toks, jsTok{"punct", string(c), l0, c0, depth})
		case c == ')' || c == ']' || c == '}':
			if len(stack) == 0 {
				return toks, &jsLexError{l0, c0, fmt.Sprintf(`unexpected "%c"`, c)}
			}
			top := stack[len(stack)-1]
			if c == '}' && top.c == 'T' {
				stack = stack[:len(stack)-1]
				adv()
				if err := template(top.line, top.col); err != nil {
					return toks, err
				}
				continue
			}
			if top.c != jsClose[c] {
				want := top.c
				if want == 'T' {
					want = '{'
				}
				return toks, &jsLexError{l0, c0, fmt.Sprintf(`"%c" does not close "%c" opened at line %d`, c, want, top.line)}
			}
			stack = stack[:len(stack)-1]
			adv()
			toks = append(toks, jsTok{"punct", string(c), l0, c0, depth - 1})
		default:
			adv()
			toks = append(toks, jsTok{"punct", string(c), l0, c0, depth})
		}
	}
	if len(stack) > 0 {
		top := stack[len(stack)-1]
		if top.c == 'T' {
			return toks, &jsLexError{top.line, top.col, "unterminated template literal"}
		}
		return toks, &jsLexError{top.line, top.col, fmt.Sprintf(`"%c" is never closed`, top.c)}
	}
	return toks, nil
}

// jsStatic finds a static import or export, which a script (one plain global script, contract 0108 §1) cannot
// have: the name at statement level, not a property (after a dot) and, for import, not the import() call.
func jsStatic(toks []jsTok) *jsLexError {
	for i, t := range toks {
		if t.kind != "name" || (t.val != "import" && t.val != "export") {
			continue
		}
		if i > 0 && toks[i-1].kind == "punct" && toks[i-1].val == "." {
			continue
		}
		if t.val == "import" && i+1 < len(toks) && toks[i+1].kind == "punct" && (toks[i+1].val == "(" || toks[i+1].val == ".") {
			continue
		}
		if i+1 < len(toks) && toks[i+1].kind == "punct" && toks[i+1].val == ":" { // an object key
			continue
		}
		return &jsLexError{t.line, t.col, fmt.Sprintf("a script cannot %s: it is one plain script without modules (contract 0108 §1)", t.val)}
	}
	return nil
}

// jsHandler reports whether toks declare function <name>( at the top level, not async and not a generator.
func jsHandler(toks []jsTok, name string) bool {
	for i := 0; i+2 < len(toks); i++ {
		t := toks[i]
		if t.depth != 0 || t.kind != "name" || t.val != "function" {
			continue
		}
		if i > 0 && toks[i-1].kind == "name" && toks[i-1].val == "async" {
			continue
		}
		if toks[i+1].kind == "name" && toks[i+1].val == name && toks[i+2].kind == "punct" && toks[i+2].val == "(" {
			return true
		}
	}
	return false
}

// jsCall is one rk.<name> or form.<name> a script reads, at its first place.
type jsCall struct {
	obj, name string
	line, col int
}

// jsCalls lists the distinct rk.<name> and form.<name> of toks (not after a dot), in order of first use.
func jsCalls(toks []jsTok) []jsCall {
	var out []jsCall
	seen := map[string]bool{}
	for i := 0; i+2 < len(toks); i++ {
		t := toks[i]
		if t.kind != "name" || (t.val != "rk" && t.val != "form") {
			continue
		}
		if i > 0 && toks[i-1].kind == "punct" && toks[i-1].val == "." {
			continue
		}
		if toks[i+1].kind != "punct" || toks[i+1].val != "." || toks[i+2].kind != "name" {
			continue
		}
		k := t.val + "." + toks[i+2].val
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, jsCall{t.val, toks[i+2].val, t.line, t.col})
	}
	return out
}

// ScriptLexCheck is the validators' check of a script's source: the first lexical problem (an unterminated string,
// template, comment or regular expression, an unbalanced bracket, a static import or export) with its line and
// column, or msg "" when there is none.
func ScriptLexCheck(src string) (line, col int, msg string) {
	toks, err := jsLex(src)
	if err == nil {
		err = jsStatic(toks)
	}
	if err == nil {
		return 0, 0, ""
	}
	return err.line, err.col, err.msg
}
