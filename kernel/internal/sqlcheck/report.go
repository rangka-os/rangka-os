package sqlcheck

import "strings"

// Query reports (contract 0120 §3): a report's statement passes Check, and on top of it names only what the kernel
// puts in front of it, its models. The kernel runs it with search_path set to pg_catalog alone, so a plain name that
// is not one of the report's models resolves to nothing; these rules close the ways around that: a name of the
// database's catalog (pg_*, information_schema), a kernel table name (rk_*), a model table name (r_*), and a
// schema-qualified name (public.x, a.b.c). tools/rangka_validate.py has the twin (check_report_query), which must give
// the same first error.

// reportDeniedFuncs are refused in a report on top of Check's list: they read the server's settings, addresses and
// sequences, which are not the organisation's data.
var reportDeniedFuncs = map[string]bool{"CURRENT_SETTING": true, "CURRVAL": true, "LASTVAL": true, "INET_SERVER_ADDR": true,
	"INET_SERVER_PORT": true, "INET_CLIENT_ADDR": true, "INET_CLIENT_PORT": true, "VERSION": true}

// reportSchemas may not qualify a name in a report (the runtime refuses every schema of the database too).
var reportSchemas = map[string]bool{"public": true, "information_schema": true}

// ReservedReportName reports why a (lower-case) name may not appear in a report, or "".
func ReservedReportName(lower string) string {
	switch {
	case strings.HasPrefix(lower, "pg_"), lower == "information_schema":
		return "is the database's own"
	case strings.HasPrefix(lower, "rk_"):
		return "is a kernel table"
	case strings.HasPrefix(lower, "r_"):
		return "is a model's table: name the model itself"
	}
	return ""
}

type reportToken struct {
	kind byte   // 'w' word, 'q' quoted name, '.' a dot, 'o' anything else
	text string // the word, or the quoted name without its quotes
}

// reportTokens splits a statement Check accepted into words, quoted names, dots and other tokens (strings dropped).
func reportTokens(sql string) []reportToken {
	var out []reportToken
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case isSpace(c):
			i++
		case c == '\'':
			j := i + 1
			for j < n {
				if sql[j] == '\'' {
					if j+1 < n && sql[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			out = append(out, reportToken{kind: 'o'})
			i = j + 1
		case c == '"' || c == '`':
			j := i + 1
			var b strings.Builder
			for j < n {
				if sql[j] == c {
					if j+1 < n && sql[j+1] == c {
						b.WriteByte(c)
						j += 2
						continue
					}
					break
				}
				b.WriteByte(sql[j])
				j++
			}
			out = append(out, reportToken{kind: 'q', text: b.String()})
			i = j + 1
		case c == ':' && i+1 < n && sql[i+1] == ':':
			out = append(out, reportToken{kind: 'o'})
			i += 2
		case c == ':' && i+1 < n && isWordStart(sql[i+1]) && sql[i+1] < 0x80:
			j := i + 1
			for j < n && isWordChar(sql[j]) && sql[j] < 0x80 {
				j++
			}
			out = append(out, reportToken{kind: 'o'}) // a parameter
			i = j
		case isWordStart(c):
			j := i
			for j < n && isWordChar(sql[j]) {
				j++
			}
			out = append(out, reportToken{kind: 'w', text: sql[i:j]})
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < n && (isWordChar(sql[j]) || sql[j] == '.') {
				j++
			}
			out = append(out, reportToken{kind: 'o'})
			i = j
		case c == '.':
			out = append(out, reportToken{kind: '.'})
			i++
		default:
			out = append(out, reportToken{kind: 'o', text: string(c)})
			i++
		}
	}
	return out
}

// asciiLower lower-cases ASCII letters only (the twin of asciiUpper).
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// CheckReport reads a query report's statement: Check, then the report rules. schemas, when not nil, are more
// (lower-case) schema names that may not qualify a name: the kernel passes every schema of its database.
func CheckReport(sql string, schemas map[string]bool) (*Statement, error) {
	st, err := Check(sql)
	if err != nil {
		return nil, err
	}
	toks := reportTokens(sql)
	name := func(t reportToken) bool { return t.kind == 'w' || t.kind == 'q' }
	for i, t := range toks {
		if !name(t) {
			continue
		}
		lower := asciiLower(t.text)
		if why := ReservedReportName(lower); why != "" {
			return nil, fail("the name %s %s: a report reads only the models it lists", t.text, why)
		}
		if t.kind == 'w' && callFollowsToken(toks, i) && reportDeniedFuncs[asciiUpper(t.text)] {
			return nil, fail("the function %s is not allowed in a report", asciiUpper(t.text))
		}
		if i+2 < len(toks) && toks[i+1].kind == '.' && name(toks[i+2]) {
			if i+4 < len(toks) && toks[i+3].kind == '.' && name(toks[i+4]) {
				return nil, fail("a three-part name (%s.%s.%s): a report reads its models by their plain names", t.text, toks[i+2].text, toks[i+4].text)
			}
			if reportSchemas[lower] || schemas[lower] {
				return nil, fail("a schema-qualified name (%s.%s): a report reads its models by their plain names", t.text, toks[i+2].text)
			}
		}
	}
	return st, nil
}

// callFollowsToken reports whether the token after i is an opening parenthesis (a call).
func callFollowsToken(toks []reportToken, i int) bool {
	return i+1 < len(toks) && toks[i+1].kind == 'o' && toks[i+1].text == "("
}
