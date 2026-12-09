package connectors

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"
)

// The answer's status and headers as output: sees them (contract 0087 §2): http.status, http.headers (lower-case
// names, a repeated header joined with ", ", never Set-Cookie) and http.links (the Link header by rel).

const (
	maxAnswerHeaders     = 100
	maxAnswerHeaderValue = 8 << 10
)

// answerMeta is the http variable of output: for one answer; base resolves relative Link URLs (nil: kept as sent).
func answerMeta(status int, h http.Header, base *url.URL) map[string]any {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	headers := map[string]any{}
	for _, k := range names {
		lk := strings.ToLower(k)
		if lk == "set-cookie" || lk == "set-cookie2" {
			continue // a session cookie is a credential, never an output
		}
		if len(headers) >= maxAnswerHeaders {
			break
		}
		v := strings.Join(h[k], ", ")
		if len(v) > maxAnswerHeaderValue {
			n := maxAnswerHeaderValue
			for n > 0 && !utf8.RuneStart(v[n]) {
				n-- // cut at a character boundary
			}
			v = v[:n]
		}
		headers[lk] = v
	}
	links := map[string]any{}
	for k, v := range parseLinks(strings.Join(h.Values("Link"), ", "), base) {
		links[k] = v
	}
	return map[string]any{"status": int64(status), "headers": headers, "links": links}
}

// parseLinks reads an RFC 8288 Link header: each <url> with its rel (several rels separated by spaces); the first
// link of a rel wins. A relative URL is resolved against base. Parameters are split outside quoted strings, and a link
// whose anchor names another context than the request URL is ignored (RFC 8288 §3.2).
func parseLinks(s string, base *url.URL) map[string]string {
	out := map[string]string{}
	for len(s) > 0 {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i:], '>')
		if j < 0 {
			break
		}
		target := strings.TrimSpace(s[i+1 : i+j])
		s = s[i+j+1:]
		end := cutUnquoted(s, ',')
		params := splitUnquoted(s[:end], ';')
		if end < len(s) {
			s = s[end+1:]
		} else {
			s = ""
		}
		resolve := func(t string) string {
			if base != nil {
				if u, err := base.Parse(t); err == nil {
					return u.String()
				}
			}
			return t
		}
		var rels []string
		other := false
		for _, p := range params {
			name, val, ok := strings.Cut(strings.TrimSpace(p), "=")
			if !ok {
				continue
			}
			name, val = strings.ToLower(strings.TrimSpace(name)), unquote(strings.TrimSpace(val))
			switch name {
			case "rel":
				if rels == nil { // RFC 8288 §3.3: only the first rel parameter counts
					rels = append([]string{}, strings.Fields(val)...)
				}
			case "anchor":
				if base == nil || resolve(val) != base.String() {
					other = true
				}
			}
		}
		if other {
			continue
		}
		target = resolve(target)
		for _, rel := range rels {
			rel = strings.ToLower(rel)
			if _, seen := out[rel]; !seen {
				out[rel] = target
			}
		}
	}
	return out
}

// cutUnquoted is the index of the first sep outside a quoted string (len(s) when there is none).
func cutUnquoted(s string, sep byte) int {
	quoted := false
	for k := 0; k < len(s); k++ {
		switch {
		case s[k] == '"':
			quoted = !quoted
		case s[k] == '\\' && quoted:
			k++
		case s[k] == sep && !quoted:
			return k
		}
	}
	return len(s)
}

// splitUnquoted splits s on sep outside quoted strings.
func splitUnquoted(s string, sep byte) []string {
	var out []string
	for {
		k := cutUnquoted(s, sep)
		out = append(out, s[:k])
		if k >= len(s) {
			return out
		}
		s = s[k+1:]
	}
}

// unquote reads a parameter value: a quoted string without its quotes and escapes, else the token as it is.
func unquote(v string) string {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return v
	}
	var b strings.Builder
	for k := 1; k < len(v)-1; k++ {
		if v[k] == '\\' && k+1 < len(v)-1 {
			k++
		}
		b.WriteByte(v[k])
	}
	return b.String()
}
