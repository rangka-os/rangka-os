package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/richtext"
)

// The web page renderer (contract 0158 §2, §3): one HTML document per page, post or answer, its CSS inline (allowed by
// hash in the CSP), no inline script. Every value a business or a visitor typed goes through esc (text and
// attributes) or richtext.Markdown (which escapes before it adds its own tags); every URL the page writes is one this
// file built from a checked value (webImageURL, webHref, a page path), never a raw string.

func esc(s string) string { return html.EscapeString(s) }

// webCSS is the whole stylesheet of a web page: phone first, system fonts, no web font, nothing that moves after the
// first paint (pictures sit in fixed-ratio boxes).
const webCSS = `*{box-sizing:border-box}html{-webkit-text-size-adjust:100%}body{margin:0;background:#fff;color:#1b1c20;font:16px/1.6 ui-sans-serif,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,sans-serif}
a{color:#a33b23}a:focus-visible,button:focus-visible,input:focus-visible,select:focus-visible,textarea:focus-visible{outline:2px solid #e0623f;outline-offset:2px}
img{max-width:100%;display:block}.w{max-width:960px;margin:0 auto;padding:0 16px}.skip{position:absolute;left:-999px}.skip:focus{left:16px;top:8px;background:#fff;padding:8px;z-index:9}
.h{border-bottom:1px solid #e3e4e7}.hd{display:flex;flex-wrap:wrap;align-items:center;gap:8px 20px;min-height:60px;padding-top:8px;padding-bottom:8px}
.brand{display:flex;align-items:center;gap:10px;color:#1b1c20;text-decoration:none;font-weight:700;font-size:18px;min-height:44px}.brand img{width:36px;height:36px;object-fit:contain;border-radius:6px}
.nav{display:flex;flex-wrap:wrap;gap:4px 16px;margin-left:auto}.nav a{color:#43464d;text-decoration:none;min-height:44px;display:inline-flex;align-items:center}.nav a[aria-current]{color:#1b1c20;font-weight:650;text-decoration:underline;text-underline-offset:6px}
.b{padding:40px 0}.b+.b{border-top:1px solid #f1f2f3}h1{font-size:34px;line-height:1.15;margin:0 0 12px;letter-spacing:-.01em}h2{font-size:24px;line-height:1.25;margin:0 0 16px}h3{font-size:18px;line-height:1.35;margin:24px 0 8px}
.pt{padding-top:32px}.hero{background:#f6ede6}.hero .w{display:grid;gap:24px;align-items:center}.hero p{font-size:18px;color:#43464d;margin:0 0 20px}
.hero .pic{aspect-ratio:16/9;width:100%;object-fit:cover;border-radius:12px;background:#ece5df}
.btn{display:inline-flex;align-items:center;justify-content:center;min-height:48px;padding:0 22px;border-radius:8px;background:#1b1c20;color:#fff;font-weight:600;font-size:16px;line-height:1;font-family:inherit;text-decoration:none;border:0;cursor:pointer}
.btn:hover{background:#2b2d33}.btn2{min-height:44px;padding:0 18px;border-radius:8px;border:1px solid #d1d3d8;background:#fff;color:#1b1c20;font-weight:600;font-size:15px;line-height:1;font-family:inherit;cursor:pointer}
.md{max-width:680px}.md h2{margin-top:8px}.md p,.md li{color:#2b2d33}.md pre{overflow:auto;background:#f1f2f3;padding:12px;border-radius:8px}.md blockquote{margin:0;padding-left:16px;border-left:3px solid #e3e4e7;color:#43464d}
.gal{list-style:none;margin:0;padding:0;display:grid;grid-template-columns:repeat(2,1fr);gap:8px}.gal img{width:100%;aspect-ratio:1;object-fit:cover;border-radius:8px;background:#f1f2f3}
.grp{font-size:15px;text-transform:uppercase;letter-spacing:.04em;color:#6a6e77;margin-top:28px}.items{list-style:none;margin:0;padding:0}
.items li{display:flex;justify-content:space-between;gap:16px;padding:12px 0;border-bottom:1px solid #f1f2f3}.items b{font-weight:600}.items p{margin:2px 0 0;color:#6a6e77;font-size:14px;line-height:1.45}
.price{white-space:nowrap;font-variant-numeric:tabular-nums;font-weight:600}.out{white-space:nowrap;color:#b3123a;font-size:14px;font-weight:600}.more{margin-top:24px}
.mapbox{aspect-ratio:16/9;width:100%;border-radius:12px;background:#eef0f2;display:grid;place-items:center;margin:16px 0 8px;overflow:hidden}
.cgrid{display:grid;gap:32px}.clist{list-style:none;margin:0;padding:0}.clist li{padding:6px 0}.clist .k{color:#6a6e77;display:block;font-size:14px}
.hours{border-collapse:collapse;min-width:260px}.hours th,.hours td{text-align:left;padding:6px 16px 6px 0;font-weight:400;border-bottom:1px solid #f1f2f3}.hours th{color:#43464d}.hours .today th,.hours .today td{font-weight:650}
.cform label{display:block;font-weight:600;font-size:15px;margin:16px 0 6px}.cform .pd{font-weight:400;color:#184eab;font-size:13px;margin-left:6px}
.cform input,.cform select,.cform textarea{width:100%;min-height:48px;padding:10px 12px;border:1px solid #8b8e97;border-radius:8px;font-size:16px;line-height:1.4;font-family:inherit;background:#fff;color:#1b1c20}
.cform textarea{min-height:120px}.cform .chk{display:flex;gap:10px;align-items:flex-start;font-weight:400;min-height:44px}.cform .chk input{width:22px;height:22px;min-height:0;margin:2px 0 0;flex:none}
.cform .hp{position:absolute;left:-9999px;width:1px;height:1px;overflow:hidden}.cform .btn{margin-top:20px;width:100%}.msg{min-height:24px;margin:12px 0 0}.msg.bad{color:#b3123a}.msg.ok{color:#1f6b3a;font-weight:600}
.err{color:#b3123a;font-size:14px;margin:4px 0 0}.plist{list-style:none;margin:0;padding:0;display:grid;gap:20px}.plist a{display:grid;gap:12px;color:#1b1c20;text-decoration:none}
.plist img{aspect-ratio:16/9;width:100%;object-fit:cover;border-radius:10px;background:#f1f2f3}.plist h3{margin:0;font-size:20px}.plist a:hover h3{text-decoration:underline}.plist p{margin:4px 0 0;color:#43464d}
.meta{color:#6a6e77;font-size:14px;margin:0 0 8px}.cats{display:flex;flex-wrap:wrap;gap:8px;margin:0 0 24px}.cats a{display:inline-flex;align-items:center;min-height:40px;padding:0 14px;border-radius:999px;background:#f1f2f3;color:#1b1c20;text-decoration:none;font-size:15px}
.cats a[aria-current]{background:#1b1c20;color:#fff}.pager{display:flex;justify-content:space-between;gap:12px;margin-top:32px}.pager a{min-height:44px;display:inline-flex;align-items:center}
.post .cover{aspect-ratio:16/9;width:100%;object-fit:cover;border-radius:12px;margin:16px 0 24px;background:#f1f2f3}
.lnk{display:inline-flex;align-items:center;min-height:44px}.f{border-top:1px solid #e3e4e7;color:#6a6e77;font-size:14px;padding:24px 0 40px}.f p{margin:0}.gone{padding:64px 0}
@media(min-width:720px){h1{font-size:44px}.hero .w{grid-template-columns:1fr 1fr}.gal{grid-template-columns:repeat(3,1fr)}.cgrid{grid-template-columns:1fr 1fr}.plist{grid-template-columns:repeat(3,1fr)}.b{padding:56px 0}}
@media print{.h nav,.mapbox,.cform{display:none}}`

// webCSSHash is the CSP source of webCSS.
var webCSSHash = func() string {
	sum := sha256.Sum256([]byte(webCSS))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

// webCSP is the Content-Security-Policy of a web page: its own stylesheet by hash and the map's (from /app/vendor),
// scripts from the kernel only, pictures from the kernel or any https host (a page may name https pictures, and the
// map's tiles), posts only to the kernel (the contact form's intake page).
var webCSP = "default-src 'none'; style-src " + webCSSHash + " 'self'; script-src 'self'; img-src 'self' data: https:; connect-src 'self'; " +
	"form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// webNav is one link of the header menu.
type webNav struct {
	Label, Href string
	Current     bool
}

// webDoc is everything around a page's body.
type webDoc struct {
	Title, Description, Canonical, Image, OGType string
	Index                                        bool
	Org, Logo, Home                              string
	Nav                                          []webNav
	Address                                      string
	Body                                         string
	Script                                       bool // the page needs /portal/web.js (a contact form or a map)
	JSONLD                                       any
	Published                                    *time.Time
}

// renderWebDoc writes the document.
func renderWebDoc(d webDoc) []byte {
	var b strings.Builder
	b.Grow(len(d.Body) + len(webCSS) + 2048)
	b.WriteString(`<!doctype html><html lang="id"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">`)
	b.WriteString(`<title>` + esc(d.Title) + `</title>`)
	if d.Index {
		b.WriteString(`<meta name="robots" content="index, follow">`)
	} else {
		b.WriteString(`<meta name="robots" content="noindex, nofollow">`)
	}
	if d.Description != "" {
		b.WriteString(`<meta name="description" content="` + esc(d.Description) + `">`)
	}
	if d.Canonical != "" {
		b.WriteString(`<link rel="canonical" href="` + esc(d.Canonical) + `"><meta property="og:url" content="` + esc(d.Canonical) + `">`)
	}
	ogType := d.OGType
	if ogType == "" {
		ogType = "website"
	}
	b.WriteString(`<meta property="og:type" content="` + esc(ogType) + `"><meta property="og:title" content="` + esc(d.Title) + `">`)
	if d.Org != "" {
		b.WriteString(`<meta property="og:site_name" content="` + esc(d.Org) + `">`)
	}
	if d.Description != "" {
		b.WriteString(`<meta property="og:description" content="` + esc(d.Description) + `">`)
	}
	card := "summary"
	if d.Image != "" {
		b.WriteString(`<meta property="og:image" content="` + esc(d.Image) + `">`)
		card = "summary_large_image"
	}
	b.WriteString(`<meta name="twitter:card" content="` + card + `">`)
	if d.Published != nil {
		b.WriteString(`<meta property="article:published_time" content="` + d.Published.UTC().Format(time.RFC3339) + `">`)
	}
	b.WriteString(`<style>` + webCSS + `</style>`)
	if d.JSONLD != nil {
		if j, err := json.Marshal(d.JSONLD); err == nil {
			// json.Marshal escapes <, > and & as <…, so the block can never close its script element
			b.WriteString(`<script type="application/ld+json">` + string(j) + `</script>`)
		}
	}
	if d.Script {
		b.WriteString(`<script src="/portal/web.js" defer></script>`)
	}
	b.WriteString(`</head><body><a class="skip" href="#isi">Langsung ke isi</a><header class="h"><div class="w hd">`)
	home := d.Home
	if home == "" {
		home = "#isi"
	}
	b.WriteString(`<a class="brand" href="` + esc(home) + `">`)
	if d.Logo != "" {
		b.WriteString(`<img src="` + esc(d.Logo) + `" alt="" width="36" height="36">`)
	}
	b.WriteString(esc(d.Org) + `</a>`)
	if len(d.Nav) > 0 {
		b.WriteString(`<nav class="nav" aria-label="Menu">`)
		for _, n := range d.Nav {
			cur := ""
			if n.Current {
				cur = ` aria-current="page"`
			}
			b.WriteString(`<a href="` + esc(n.Href) + `"` + cur + `>` + esc(n.Label) + `</a>`)
		}
		b.WriteString(`</nav>`)
	}
	b.WriteString(`</div></header><main id="isi">` + d.Body + `</main><footer class="f"><div class="w"><p>© ` + esc(d.Org))
	if d.Address != "" {
		b.WriteString(` · ` + esc(d.Address))
	}
	b.WriteString(`</p></div></footer></body></html>`)
	return []byte(b.String())
}

// webGoneBody is the body of a closed or unknown page.
func webGoneBody(title, text string) string {
	return `<section class="b gone"><div class="w"><h1>` + esc(title) + `</h1><p>` + esc(text) + `</p></div></section>`
}

// webPaths builds the addresses of one org's web pages.
type webPaths struct{ org string }

func (p webPaths) home() string            { return "/p/" + url.PathEscape(p.org) }
func (p webPaths) page(name string) string { return p.home() + "/" + url.PathEscape(name) }
func (p webPaths) post(page, slug string) string {
	return p.page(page) + "/@" + url.PathEscape(slug)
}
func (p webPaths) media(id string) string { return p.home() + "/-/" + url.PathEscape(id) }

// webImageURL is the address of a picture value: a media id of the org (known says which ids the org has), or an
// https address; "" for anything else.
func webImageURL(paths webPaths, v string, known map[string][2]int64) string {
	switch {
	case meta.WebMediaRe.MatchString(v):
		if _, ok := known[v]; ok {
			return paths.media(v)
		}
		return ""
	case meta.WebImageOK(v):
		return v
	}
	return ""
}

// webHref is a button's link when the validators' rules allow it, else "".
func webHref(v string) string {
	if meta.WebHrefOK(v) {
		return v
	}
	return ""
}

// webDays are the weekdays in Indonesian, Monday first (meta.PortalWeekdays order).
var webDays = []string{"Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu", "Minggu"}

// webMonths are the months in Indonesian.
var webMonths = []string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

// webDate is "16 Desember 2026" in loc.
func webDate(t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return strconv.Itoa(t.Day()) + " " + webMonths[t.Month()-1] + " " + strconv.Itoa(t.Year())
}

// webClock is minutes after midnight as "07.00" (24:00 for the end of the day).
func webClock(m int) string { return fmt.Sprintf("%02d.%02d", m/60, m%60) }

// webHoursRows is the opening hours of a contact block, one row per weekday: "07.00–21.00", "07.00–12.00, 13.00–22.00"
// or "Tutup". Windows that do not parse are left out (the validators reported them).
func webHoursRows(hours map[string]any) [][2]string {
	rows := make([][2]string, 0, 7)
	for i, day := range meta.PortalWeekdays {
		var parts []string
		for _, x := range meta.AsList(hours[day]) {
			s, _ := x.(string)
			if w, ok := meta.ParsePortalWindow(s); ok {
				parts = append(parts, webClock(w.Start)+"–"+webClock(w.End))
			}
		}
		text := "Tutup"
		if len(parts) > 0 {
			text = strings.Join(parts, ", ")
		}
		rows = append(rows, [2]string{webDays[i], text})
	}
	return rows
}

// webMoney is a price as the page shows it: "Rp 25.000" for rupiah (whole numbers), "USD 12,50" otherwise.
func webMoney(v any, currency string) string {
	n, ok := portalNumber(v)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return ""
	}
	neg := n < 0
	n = math.Abs(n)
	dec := 2
	if currency == "IDR" || currency == "" {
		dec = 0
	}
	s := strconv.FormatFloat(n, 'f', dec, 64)
	whole, frac, _ := strings.Cut(s, ".")
	var g strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			g.WriteByte('.')
		}
		g.WriteRune(c)
	}
	out := g.String()
	if frac != "" {
		out += "," + frac
	}
	if neg {
		out = "-" + out
	}
	if currency == "IDR" || currency == "" {
		return "Rp " + out
	}
	return currency + " " + out
}

// webMarkdown is the Markdown subset as HTML (contract 0111 §3): escaped first, only http(s) and mailto links.
func webMarkdown(s string) string { return richtext.Markdown(s) }

// webFirstLine is the first line of text of some Markdown, without its marks, at most 160 characters: a page's
// description when it declares none.
func webFirstLine(md string) string {
	for _, ln := range strings.Split(md, "\n") {
		ln = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(ln), "#>-*+ "))
		if ln == "" || strings.HasPrefix(ln, "```") {
			continue
		}
		ln = strings.NewReplacer("**", "", "__", "", "`", "").Replace(ln)
		return portalCut(ln, 160)
	}
	return ""
}
