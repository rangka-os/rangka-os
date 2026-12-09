package richtext

import (
	"html"
	"regexp"
	"strconv"
	"strings"
)

var (
	mdHeading = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	mdBullet  = regexp.MustCompile(`^\s{0,3}[-*+]\s+(.*)$`)
	mdNumber  = regexp.MustCompile(`^\s{0,3}\d{1,9}[.)]\s+(.*)$`)
	mdQuote   = regexp.MustCompile(`^\s{0,3}>\s?(.*)$`)
	mdRule    = regexp.MustCompile(`^\s{0,3}(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$`)
	mdFence   = regexp.MustCompile("^\\s{0,3}(```|~~~)")
	mdCode    = regexp.MustCompile("`([^`]+)`")
	mdLink    = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	mdStrong  = regexp.MustCompile(`\*\*([^*\s](?:[^*]*[^*\s])?)\*\*|__([^_\s](?:[^_]*[^_\s])?)__`)
	mdEm      = regexp.MustCompile(`(^|[^\w*])\*([^*\s](?:[^*]*[^*\s])?)\*|(^|[^\w])_([^_\s](?:[^_]*[^_\s])?)_`)
)

// Markdown renders the Markdown subset of a markdown field as HTML (contract 0111 §3): headings (# as h2, ## as h3,
// deeper as h4), paragraphs with line breaks, **strong**, *em*, `code`, fenced code, lists, quotes, rules and links
// that SafeHref allows (others stay text). The text is escaped before any markup is applied, so the value can never
// carry HTML of its own.
func Markdown(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var b strings.Builder
	var para []string
	list := "" // "ul" or "ol" while a list is open
	flush := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + strings.Join(para, "<br>") + "</p>")
			para = nil
		}
	}
	closeList := func() {
		if list != "" {
			b.WriteString("</" + list + ">")
			list = ""
		}
	}
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		if mdFence.MatchString(ln) {
			flush()
			closeList()
			fence := mdFence.FindStringSubmatch(ln)[1]
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), fence); i++ {
				code = append(code, html.EscapeString(lines[i]))
			}
			b.WriteString("<pre><code>" + strings.Join(code, "\n") + "</code></pre>")
			continue
		}
		if strings.TrimSpace(ln) == "" {
			flush()
			closeList()
			continue
		}
		if m := mdHeading.FindStringSubmatch(ln); m != nil {
			flush()
			closeList()
			tag := map[int]string{1: "h2", 2: "h3"}[len(m[1])]
			if tag == "" {
				tag = "h4"
			}
			b.WriteString("<" + tag + ">" + inline(m[2]) + "</" + tag + ">")
			continue
		}
		if mdRule.MatchString(ln) {
			flush()
			closeList()
			b.WriteString("<hr>")
			continue
		}
		if m := mdQuote.FindStringSubmatch(ln); m != nil {
			flush()
			closeList()
			q := []string{inline(m[1])}
			for i+1 < len(lines) && mdQuote.MatchString(lines[i+1]) {
				i++
				q = append(q, inline(mdQuote.FindStringSubmatch(lines[i])[1]))
			}
			b.WriteString("<blockquote><p>" + strings.Join(q, "<br>") + "</p></blockquote>")
			continue
		}
		kind, item := "", ""
		if m := mdBullet.FindStringSubmatch(ln); m != nil {
			kind, item = "ul", m[1]
		} else if m := mdNumber.FindStringSubmatch(ln); m != nil {
			kind, item = "ol", m[1]
		}
		if kind != "" {
			flush()
			if list != kind {
				closeList()
				b.WriteString("<" + kind + ">")
				list = kind
			}
			b.WriteString("<li>" + inline(item) + "</li>")
			continue
		}
		closeList()
		para = append(para, inline(strings.TrimSpace(ln)))
	}
	flush()
	closeList()
	return b.String()
}

// inline escapes a line and applies code spans, links, strong and em. Code spans are cut out first, so markup inside
// them stays text.
func inline(s string) string {
	var codes []string
	s = mdCode.ReplaceAllStringFunc(s, func(m string) string {
		codes = append(codes, "<code>"+html.EscapeString(mdCode.FindStringSubmatch(m)[1])+"</code>")
		return "\x00" + strconv.Itoa(len(codes)-1) + "\x00"
	})
	s = html.EscapeString(s)
	s = mdLink.ReplaceAllStringFunc(s, func(m string) string {
		p := mdLink.FindStringSubmatch(m)
		href := SafeHref(html.UnescapeString(p[2]))
		if href == "" {
			return m
		}
		return `<a href="` + html.EscapeString(href) + `">` + p[1] + `</a>`
	})
	s = mdStrong.ReplaceAllStringFunc(s, func(m string) string {
		p := mdStrong.FindStringSubmatch(m)
		return "<strong>" + p[1] + p[2] + "</strong>"
	})
	s = mdEm.ReplaceAllStringFunc(s, func(m string) string {
		p := mdEm.FindStringSubmatch(m)
		if p[2] != "" {
			return p[1] + "<em>" + p[2] + "</em>"
		}
		return p[3] + "<em>" + p[4] + "</em>"
	})
	for i, c := range codes {
		s = strings.Replace(s, "\x00"+strconv.Itoa(i)+"\x00", c, 1)
	}
	return s
}
