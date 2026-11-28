package push

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"
)

// Limits of a payload's parts (contract 0098 §3): a notice's own limits (0066 §2).
const (
	MaxTitle = 80
	MaxBody  = 300
	MaxTag   = 64
)

// Payload is what a push carries, the shape web/app/sw.js reads: {title, body, url, tag, severity}.
type Payload struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	URL      string `json:"url"`
	Tag      string `json:"tag,omitempty"`
	Severity string `json:"severity,omitempty"`
}

// NewPayload builds a payload from a notice: title and text cut to 80 and 300 runes, the link kept only when it is a
// path of the web app (else /app/), the tag cut to 64 bytes.
func NewPayload(title, text, link, tag, severity string) Payload {
	link = appLink(link)
	if len(tag) > MaxTag {
		tag = tag[:MaxTag]
		for !utf8.ValidString(tag) {
			tag = tag[:len(tag)-1]
		}
	}
	return Payload{Title: cut(strings.TrimSpace(title), MaxTitle), Body: cut(strings.TrimSpace(text), MaxBody), URL: link, Tag: tag, Severity: severity}
}

// appLink keeps a link only when it is a path of the web app after resolving dot segments, escaped ones included
// ("/app/../x" and "/app/%2e%2e/x" are not): the cleaned path with the query and fragment, else "/app/".
func appLink(link string) string {
	if !strings.HasPrefix(link, "/app/") || strings.HasPrefix(link, "//") || strings.ContainsAny(link, "\\ \t\r\n") {
		return "/app/"
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/app/"
	}
	clean := path.Clean(u.Path) // u.Path is unescaped, so %2e%2e is ".." here
	if strings.HasSuffix(u.Path, "/") && clean != "/" {
		clean += "/"
	}
	if !strings.HasPrefix(clean, "/app/") {
		return "/app/"
	}
	out := (&url.URL{Path: clean}).EscapedPath()
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	return out
}

// cut shortens s to at most n runes, ending in "…" when it cut.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimRightFunc(string(r[:n-1]), func(c rune) bool { return c == ' ' }) + "…"
}

// Encode is the payload's JSON, at most max bytes: body is cut first (on a rune boundary, ending in "…"), then the
// title; url, tag and severity are never cut. ok is false when even an empty body and title do not fit. Sizes are
// measured on the JSON itself, so escaped characters count as what they cost.
func (p Payload) Encode(max int) (b []byte, out Payload, ok bool) {
	fits := func(q Payload) bool { b, _ := json.Marshal(q); return len(b) <= max }
	if !fits(p) {
		p.Body = fitField(p, func(q *Payload) *string { return &q.Body }, fits)
		if !fits(p) {
			p.Title = fitField(p, func(q *Payload) *string { return &q.Title }, fits)
		}
	}
	b, _ = json.Marshal(p)
	return b, p, len(b) <= max
}

// fitField is the longest prefix of one field (plus "…") with which p fits, "" when none does.
func fitField(p Payload, field func(*Payload) *string, fits func(Payload) bool) string {
	r := []rune(strings.TrimSuffix(*field(&p), "…"))
	with := func(k int) Payload {
		q := p
		if k == 0 {
			*field(&q) = ""
		} else {
			*field(&q) = strings.TrimRightFunc(string(r[:k]), func(c rune) bool { return c == ' ' }) + "…"
		}
		return q
	}
	lo, hi := 0, len(r)-1 // the longest k in [0, hi] that fits; k = len(r) did not
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if fits(with(mid)) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo <= 0 {
		return ""
	}
	q := with(lo)
	return *field(&q)
}

// Topic is the Web Push Topic header for a tag (RFC 8030 §5.4: at most 32 base64url characters), so a newer push of
// the same notice replaces one not yet delivered.
func Topic(tag string) string {
	if tag == "" {
		return ""
	}
	h := sha256.Sum256([]byte(tag))
	return base64.RawURLEncoding.EncodeToString(h[:])[:32]
}
