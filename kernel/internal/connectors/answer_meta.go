package connectors

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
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
			v = v[:maxAnswerHeaderValue]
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
// link of a rel wins. A relative URL is resolved against base.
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
		// the parameters run to the next comma outside a quoted string
		end, quoted := len(s), false
		for k := 0; k < len(s); k++ {
			switch {
			case s[k] == '"':
				quoted = !quoted
			case s[k] == '\\' && quoted:
				k++
			case s[k] == ',' && !quoted:
				end = k
			}
			if end != len(s) {
				break
			}
		}
		params := s[:end]
		if end < len(s) {
			s = s[end+1:]
		} else {
			s = ""
		}
		if base != nil {
			if u, err := base.Parse(target); err == nil {
				target = u.String()
			}
		}
		for _, p := range strings.Split(params, ";") {
			name, val, ok := strings.Cut(strings.TrimSpace(p), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), "rel") {
				continue
			}
			for _, rel := range strings.Fields(strings.Trim(strings.TrimSpace(val), `"`)) {
				rel = strings.ToLower(rel)
				if _, seen := out[rel]; !seen {
					out[rel] = target
				}
			}
		}
	}
	return out
}
