package meta

import (
	"regexp"
	"strings"
)

// Web pages (contract 0158): a portal page of type page holds blocks the kernel renders as plain HTML (hero, text,
// gallery, menu, map, contact, posts) and may be a blog whose posts are rows of rk_web_posts. This file holds the page
// file's slots; the routes and the renderer are in api/web_*.go.

// Web page bounds (contract 0158 §1, Limits).
const (
	WebBlocksMax     = 30
	WebGalleryMax    = 24
	WebMenuLimit     = 60
	WebMenuMax       = 200
	WebPostsLimit    = 3
	WebPostsMax      = 12
	WebPerPage       = 10
	WebPerPageMax    = 50
	WebCategoriesMax = 30
	WebMapZoom       = 16
)

// WebBlockTypes are the block types of contract 0158 §1, in the order the editor offers them.
var WebBlockTypes = []string{"hero", "text", "gallery", "menu", "map", "contact", "posts"}

// WebBlockKeys are the keys each block type takes (besides type), and WebBlockNeed the ones it needs. contact needs
// at least one of its keys (checked apart). Mirrors WEB_BLOCK_KEYS and WEB_BLOCK_NEED in rangka_validate.py.
var (
	WebBlockKeys = map[string][]string{
		"hero":    {"title", "text", "image", "button"},
		"text":    {"markdown"},
		"gallery": {"title", "images"},
		"menu":    {"title", "catalogue", "at", "limit"},
		"map":     {"lat", "lng", "zoom", "label", "address"},
		"contact": {"title", "form", "whatsapp", "phone", "email", "address", "hours"},
		"posts":   {"title", "blog", "category", "limit"},
	}
	WebBlockNeed = map[string][]string{"hero": {"title"}, "text": {"markdown"}, "gallery": {"images"}, "menu": {"catalogue"},
		"map": {"lat", "lng"}, "contact": {}, "posts": {"blog"}}
	// WebBlockAllKeys is every key a block may hold, in the order the validators report unused ones.
	WebBlockAllKeys = []string{"title", "text", "image", "button", "markdown", "images", "catalogue", "at", "limit", "lat", "lng",
		"zoom", "label", "address", "form", "whatsapp", "phone", "email", "hours", "blog", "category"}
)

// WebMediaRe is a picture uploaded to the kernel (contract 0158 §4).
var WebMediaRe = regexp.MustCompile(`^wm_[0-9a-f]{32}$`)

// WebCategory is one category of a blog page.
type WebCategory struct {
	Value string
	Label Label
}

// PortalWeb is the page slots of a page file.
type PortalWeb struct {
	Home       bool
	Nav        int
	SEOTitle   Label
	SEODesc    Label
	SEOImage   string
	Blocks     []map[string]any // each block as written; the renderer reads its keys
	Blog       bool
	Categories []WebCategory
	PerPage    int
}

// Category is the category of value v, or nil.
func (w PortalWeb) Category(v string) *WebCategory {
	for i := range w.Categories {
		if w.Categories[i].Value == v {
			return &w.Categories[i]
		}
	}
	return nil
}

// parseWeb reads the slots of a page (home, nav, seo, blocks, blog).
func parseWeb(p *Portal, raw map[string]any) {
	w := PortalWeb{Home: boolean(raw, "home"), Nav: bounded(raw, "nav", 1, 99, 0), PerPage: WebPerPage}
	if s := asMap(raw["seo"]); s != nil {
		w.SEOTitle, w.SEODesc, w.SEOImage = label(s["title"]), label(s["description"]), str(s, "image")
	}
	for _, b := range asList(raw["blocks"]) {
		if m := asMap(b); m != nil {
			w.Blocks = append(w.Blocks, m)
		}
	}
	if b := asMap(raw["blog"]); b != nil {
		w.Blog = true
		w.PerPage = bounded(b, "per_page", 1, WebPerPageMax, WebPerPage)
		for _, c := range asList(b["categories"]) {
			if m := asMap(c); m != nil && str(m, "value") != "" {
				w.Categories = append(w.Categories, WebCategory{Value: str(m, "value"), Label: label(m["label"])})
			}
		}
	}
	p.Web = w
}

// WebFloat is a number of a block (lat, lng), and whether it is one.
func WebFloat(m map[string]any, k string) (float64, bool) {
	switch x := m[k].(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	}
	return 0, false
}

// WebInt is an integer key of a block within [lo, hi], else def.
func WebInt(m map[string]any, k string, lo, hi, def int) int { return bounded(m, k, lo, hi, def) }

// WebLabel is a text key of a block ({id: …}).
func WebLabel(m map[string]any, k string) Label { return label(m[k]) }

// WebImageOK is a picture value: a media id or an absolute https address without spaces.
func WebImageOK(s string) bool {
	if WebMediaRe.MatchString(s) {
		return true
	}
	return strings.HasPrefix(s, "https://") && len(s) > len("https://") && len(s) <= 2048 && !strings.ContainsAny(s, " \t\r\n\"'<>\\")
}

// WebHrefOK is a button link: http(s) with a host, mailto: with an address, tel: with a number.
func WebHrefOK(s string) bool {
	if len(s) > 2048 || strings.ContainsAny(s, " \t\r\n\"'<>\\") {
		return false
	}
	low := strings.ToLower(s)
	for _, pre := range []string{"https://", "http://"} {
		if strings.HasPrefix(low, pre) {
			rest := s[len(pre):]
			host, _, _ := strings.Cut(rest, "/")
			return host != "" && !strings.HasPrefix(host, "@")
		}
	}
	if strings.HasPrefix(low, "mailto:") {
		return strings.Contains(s[7:], "@")
	}
	if strings.HasPrefix(low, "tel:") {
		return webTelRe.MatchString(s[4:])
	}
	return false
}

var webTelRe = regexp.MustCompile(`^\+?[0-9]{6,15}$`)

// WebPhoneDigits is a phone number as 0109 §2 normalises it (portalPhone in api/portal_visitor.go), without the "+":
// spaces, dashes, dots and brackets dropped, a leading 00 read as +, 0… and 62… as +62…, one 0 after +62 dropped; 8 to
// 15 digits, the first not 0; "" for anything else.
func WebPhoneDigits(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '.', '(', ')':
			return -1
		}
		return r
	}, s)
	if strings.HasPrefix(s, "00") {
		s = "+" + s[2:]
	}
	switch {
	case strings.HasPrefix(s, "+"):
	case strings.HasPrefix(s, "0"):
		s = "+62" + s[1:]
	case strings.HasPrefix(s, "62"):
		s = "+" + s
	default:
		return ""
	}
	if strings.HasPrefix(s, "+620") {
		s = "+62" + s[4:]
	}
	if n := len(s) - 1; n < 8 || n > 15 || s[1] == '0' {
		return ""
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return ""
		}
	}
	return s[1:]
}
