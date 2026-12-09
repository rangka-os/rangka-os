// Package richtext sanitises the HTML of richtext fields and renders the Markdown subset of markdown fields
// (contract 0111 §3). Both give HTML that is safe to put in a page: only the allow-listed elements, only http(s) and
// mailto links, text always escaped.
package richtext

import (
	"html"
	"net/url"
	"strings"

	xhtml "golang.org/x/net/html"
)

// MaxBytes is the most a sanitised richtext value may hold.
const MaxBytes = 100000

// allowed are the elements a richtext value keeps.
var allowed = map[string]bool{"p": true, "br": true, "strong": true, "b": true, "em": true, "i": true, "u": true, "s": true,
	"ul": true, "ol": true, "li": true, "a": true, "h2": true, "h3": true, "h4": true, "blockquote": true, "code": true, "pre": true}

// dropped are the elements removed with everything inside them.
var dropped = map[string]bool{"script": true, "style": true, "iframe": true, "object": true, "embed": true, "template": true,
	"noscript": true, "textarea": true, "title": true, "svg": true, "math": true, "select": true, "option": true, "form": true,
	"noembed": true, "noframes": true, "xmp": true, "plaintext": true, "head": true}

// void elements have no end tag.
var void = map[string]bool{"br": true}

// SafeHref returns u when it is an absolute http, https or mailto URL without spaces or control characters, else "".
func SafeHref(u string) string {
	u = strings.TrimSpace(u)
	if u == "" || len(u) > 2048 || strings.ContainsAny(u, " \t\r\n\x00\\") {
		return ""
	}
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	switch strings.ToLower(p.Scheme) {
	case "http", "https":
		if p.Host == "" {
			return ""
		}
	case "mailto":
		if p.Opaque == "" {
			return ""
		}
	default:
		return ""
	}
	return u
}

// Sanitize keeps the allow-listed elements of s (attributes: href on a, when SafeHref allows it), drops script, style
// and the like with their content, drops every other element but keeps its text, and re-serialises the result with
// balanced tags and escaped text. A value whose text is only whitespace gives "".
func Sanitize(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	z := xhtml.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	var open []string // allowed elements open in the output
	skip := 0         // depth inside a dropped element
	var skipTag string
	text := false // the output holds text other than whitespace
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			break
		}
		tok := z.Token()
		name := strings.ToLower(tok.Data)
		if skip > 0 {
			switch {
			case tt == xhtml.StartTagToken && name == skipTag:
				skip++
			case tt == xhtml.EndTagToken && name == skipTag:
				skip--
			}
			continue
		}
		switch tt {
		case xhtml.TextToken:
			if strings.TrimSpace(tok.Data) != "" {
				text = true
			}
			b.WriteString(html.EscapeString(tok.Data))
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			if dropped[name] {
				if tt == xhtml.StartTagToken && !void[name] {
					skip, skipTag = 1, name
				}
				continue
			}
			if !allowed[name] {
				continue
			}
			b.WriteString("<" + name)
			if name == "a" {
				for _, a := range tok.Attr {
					if strings.ToLower(a.Key) == "href" && a.Namespace == "" {
						if h := SafeHref(a.Val); h != "" {
							b.WriteString(` href="` + html.EscapeString(h) + `"`)
						}
						break
					}
				}
			}
			b.WriteString(">")
			if void[name] {
				continue // a line break alone is not content: an empty editor holds <p><br></p>
			}
			if tt == xhtml.SelfClosingTagToken {
				b.WriteString("</" + name + ">")
				continue
			}
			open = append(open, name)
		case xhtml.EndTagToken:
			if !allowed[name] || void[name] {
				continue
			}
			// close up to the matching open element; an end tag with no open element is dropped
			for i := len(open) - 1; i >= 0; i-- {
				if open[i] == name {
					for j := len(open) - 1; j >= i; j-- {
						b.WriteString("</" + open[j] + ">")
					}
					open = open[:i]
					break
				}
			}
		}
		// comments, doctype and processing instructions are dropped
	}
	for j := len(open) - 1; j >= 0; j-- {
		b.WriteString("</" + open[j] + ">")
	}
	if !text {
		return ""
	}
	return b.String()
}

// block elements end a line when Plain turns a value into text.
var block = map[string]bool{"p": true, "h2": true, "h3": true, "h4": true, "blockquote": true, "pre": true, "ul": true, "ol": true, "li": true}

// Plain is a richtext value as plain text, for a channel that carries no HTML (a WhatsApp or e-mail message, contract
// 0116 §5): the text of the allow-listed elements unescaped, a paragraph, heading or list item on its own line, a list
// item led by "- ", a link as its text, what Sanitize drops left out, and runs of blank lines made one.
func Plain(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	z := xhtml.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip := 0
	var skipTag string
	newline := func() {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
	}
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			break
		}
		tok := z.Token()
		name := strings.ToLower(tok.Data)
		if skip > 0 {
			switch {
			case tt == xhtml.StartTagToken && name == skipTag:
				skip++
			case tt == xhtml.EndTagToken && name == skipTag:
				skip--
			}
			continue
		}
		switch tt {
		case xhtml.TextToken:
			b.WriteString(tok.Data) // the tokenizer has unescaped it
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			switch {
			case dropped[name]:
				if tt == xhtml.StartTagToken {
					skip, skipTag = 1, name
				}
			case name == "br":
				b.WriteByte('\n')
			case name == "li":
				newline()
				b.WriteString("- ")
			case block[name]:
				newline()
			}
		case xhtml.EndTagToken:
			if block[name] {
				newline()
			}
		}
	}
	lines := strings.Split(b.String(), "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" || l == "-" {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
