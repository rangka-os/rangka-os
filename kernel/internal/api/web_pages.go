package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Web pages (contract 0158 §2, §3): a page portal page answers HTML rendered here, a blog's posts at …/@<slug>, the
// org's home at /p/<org>, pictures at /p/<org>/-/<id>, a sitemap per org and robots.txt for the host.

const (
	webSitemapPosts = 5000
	webMediaCache   = "public, max-age=31536000, immutable"
	webPageCache    = "public, max-age=60, stale-while-revalidate=600"
)

// webMediaRate is a picture's bucket per address ("pm:"+addr): a gallery of 24 never starves its page's bucket.
var webMediaRate = ratelimit.Rate{RPS: 5, Burst: 60}

// webRoutes registers the routes of web pages that are not already portal routes (GET /p/{org}/{page} and
// …/{token} go through portalShell, which hands a page to webShell).
func (s *Server) webRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /p/{org}", s.webHome)
	mux.HandleFunc("GET /p/{org}/{$}", s.webHome)
	mux.HandleFunc("GET /p/{org}/sitemap.xml", s.webSitemap)
	mux.HandleFunc("GET /robots.txt", s.webRobots)
	a := s.authed
	mux.HandleFunc("GET /api/v1/web/posts", a(s.webListPosts))
	mux.HandleFunc("POST /api/v1/web/posts", a(s.webCreatePost))
	mux.HandleFunc("GET /api/v1/web/posts/{id}", a(s.webGetPost))
	mux.HandleFunc("PATCH /api/v1/web/posts/{id}", a(s.webPatchPost))
	mux.HandleFunc("DELETE /api/v1/web/posts/{id}", a(s.webDeletePost))
	mux.HandleFunc("GET /api/v1/web/media", a(s.webListMedia))
	mux.HandleFunc("POST /api/v1/web/media", a(s.webUploadMedia))
	mux.HandleFunc("DELETE /api/v1/web/media/{id}", a(s.webDeleteMedia))
	mux.HandleFunc("POST /api/v1/web/preview", a(s.webPreview))
}

// webShell answers a GET of /p/{org}/{page}[/{token}] when it is a web page or a picture; false hands the request back
// to the portal shell.
func (s *Server) webShell(w http.ResponseWriter, r *http.Request) bool {
	if s.Engine == nil || s.DB == nil {
		return false
	}
	page := r.PathValue("page")
	if page == "-" {
		s.webMedia(w, r)
		return true
	}
	p := s.Engine.Reg().Portal(page)
	if p == nil || p.Type != "page" {
		return false
	}
	s.webServe(w, r, p, r.PathValue("token"), false)
	return true
}

// webHeaders are the headers of every web answer; cache is "" for a miss (no-store).
func webHeaders(w http.ResponseWriter, index bool, cache string) {
	h := w.Header()
	if cache == "" {
		cache = "no-store"
	}
	h.Set("Cache-Control", cache)
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	if index {
		h.Set("X-Robots-Tag", "index, follow")
	} else {
		h.Set("X-Robots-Tag", "noindex, nofollow")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
}

// webBucket takes a token of key's bucket, else writes 429.
func (s *Server) webBucket(w http.ResponseWriter, r *http.Request, key string, rate ratelimit.Rate) bool {
	if _, err := s.portal.Wait(r.Context(), key, rate); err != nil {
		var refused *ratelimit.Refused
		if errors.As(err, &refused) {
			w.Header().Set("Retry-After", strconv.Itoa(refused.RetrySeconds()))
		}
		webHeaders(w, false, "")
		http.Error(w, msgRateLimited, http.StatusTooManyRequests)
		return false
	}
	return true
}

// webMiss writes a small HTML answer for a closed (410) or unknown (404) address; org names the business when known.
func (s *Server) webMiss(w http.ResponseWriter, status int, org string) {
	webHeaders(w, false, "")
	title, text := "Halaman tidak ditemukan", "Periksa lagi alamatnya."
	name := ""
	if org != "" && s.Engine != nil {
		name, _ = portalOrg(s.Engine.Reg(), org)["name"].(string)
	}
	if status == http.StatusGone {
		title, text = "Halaman ini sedang ditutup", "Hubungi kami untuk informasi lebih lanjut."
		if name != "" {
			text = "Hubungi " + name + " untuk informasi lebih lanjut."
		}
	}
	if status == http.StatusInternalServerError {
		title, text = "Halaman belum bisa dibuka", "Coba lagi sebentar."
	}
	body := renderWebDoc(webDoc{Title: title, Org: name, Body: webGoneBody(title, text)})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", webCSP)
	w.WriteHeader(status)
	w.Write(body)
}

// GET /p/{org}: the home page of the org (the page with home: true), when it is switched on.
func (s *Server) webHome(w http.ResponseWriter, r *http.Request) {
	if s.Engine == nil || s.DB == nil {
		s.webMiss(w, http.StatusNotFound, "")
		return
	}
	if p := s.webHomePage(); p != nil {
		s.webServe(w, r, p, "", true)
		return
	}
	if !s.webBucket(w, r, "p:"+s.clientKey(r), portalRate) {
		return
	}
	s.webMiss(w, http.StatusNotFound, "")
}

// webHomePage is the home page: the first page by name that says home: true (the validators allow one).
func (s *Server) webHomePage() *meta.Portal {
	reg := s.Engine.Reg()
	for _, n := range reg.PortalNames() {
		if p := reg.Portal(n); p.Type == "page" && p.Web.Home {
			return p
		}
	}
	return nil
}

// webSite is what every page of one org's request shares: the org, its addresses, the pages switched on, the base.
type webSite struct {
	org, name, base string
	paths           webPaths
	on              map[string]string // page name -> open link id, for the pages whose single address is on
	loc             *time.Location
	currency        string
	logo            string
	homeHref        string // the brand link: the home page when it is on, else the page itself
	address         string
	preview         bool
	actor           engine.Actor // the member of a preview, else zero
	request         *http.Request
}

// webOpenPages returns the open links that are on and have no slug (unanchored pages), by page name.
func (s *Server) webOpenPages(ctx context.Context, org string) (map[string]string, error) {
	res, err := s.DB.Query(ctx, `select page, id from rk_portal_links where org_id = $1 and kind = 'open' and closed_at is null and coalesce(slug, '') = ''`, org)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, row := range res.Rows {
		out[fmt.Sprint(row[0])] = fmt.Sprint(row[1])
	}
	return out, nil
}

func (s *Server) newWebSite(ctx context.Context, r *http.Request, org string) (*webSite, error) {
	reg := s.Engine.Reg()
	on, err := s.webOpenPages(ctx, org)
	if err != nil {
		return nil, err
	}
	o := portalOrg(reg, org)
	name, _ := o["name"].(string)
	if name == "" {
		name = org
	}
	site := &webSite{org: org, name: name, base: strings.TrimRight(s.Engine.Notices.BaseURL, "/"), paths: webPaths{org}, on: on,
		loc: s.Engine.Location(), currency: portalCurrency(reg, org), request: r}
	if p, _ := s.portalLogoFile(org); p != "" {
		// the logo route serves it for any switched-on web page; the home page's (or the first one's) name is the path
		for _, n := range sortedKeys(on) {
			if q := reg.Portal(n); q != nil && q.Type == "page" {
				site.logo = site.paths.page(n) + "/logo"
				break
			}
		}
	}
	if hp := s.webHomePage(); hp != nil {
		if _, ok := on[hp.Name]; ok {
			site.homeHref = site.paths.home()
		}
	}
	if lh := reg.Letterhead(org); lh != nil {
		a, _ := lh["address"].(string)
		var lines []string
		for _, ln := range strings.Split(a, "\n") {
			if ln = strings.Join(strings.Fields(ln), " "); ln != "" {
				lines = append(lines, ln)
			}
		}
		site.address = strings.Join(lines, ", ")
	}
	return site, nil
}

// pageHref is the address of a page in links: the home page's is /p/<org>.
func (w *webSite) pageHref(reg *meta.Registry, name string) string {
	if p := reg.Portal(name); p != nil && p.Type == "page" && p.Web.Home {
		return w.paths.home()
	}
	return w.paths.page(name)
}

// nav is the header menu: the pages with nav that are switched on (every one in a preview), by position then name.
func (w *webSite) nav(reg *meta.Registry, current string) []webNav {
	type item struct {
		pos  int
		name string
	}
	var items []item
	for _, n := range reg.PortalNames() {
		p := reg.Portal(n)
		if p.Type != "page" || p.Web.Nav == 0 {
			continue
		}
		if _, on := w.on[n]; !on && !w.preview {
			continue
		}
		items = append(items, item{p.Web.Nav, n})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].pos != items[j].pos {
			return items[i].pos < items[j].pos
		}
		return items[i].name < items[j].name
	})
	out := make([]webNav, 0, len(items))
	for _, it := range items {
		p := reg.Portal(it.name)
		out = append(out, webNav{Label: p.Label.Text(), Href: w.pageHref(reg, it.name), Current: it.name == current})
	}
	return out
}

// home is the brand link of page name.
func (w *webSite) home(reg *meta.Registry, name string) string {
	if w.homeHref != "" {
		return w.homeHref
	}
	return w.pageHref(reg, name)
}

// abs is base + path when the kernel has a configured public address, else "".
func (w *webSite) abs(path string) string {
	if w.base == "" || path == "" {
		return ""
	}
	if strings.HasPrefix(path, "https://") {
		return path
	}
	return w.base + path
}

// webServe answers a web page: seg is "" (the page, a blog's list) or "@<slug>" (a post). home is true when the
// request came as /p/<org>.
func (s *Server) webServe(w http.ResponseWriter, r *http.Request, p *meta.Portal, seg string, home bool) {
	if !s.webBucket(w, r, "p:"+s.clientKey(r), portalRate) {
		return
	}
	org := r.PathValue("org")
	if org == "" || (seg != "" && !strings.HasPrefix(seg, "@")) {
		s.webMiss(w, http.StatusNotFound, "")
		return
	}
	hit, status, err := s.portalResolveOpen(r, p, org, "")
	if status != http.StatusOK {
		if status == http.StatusInternalServerError {
			s.logf("web: %v", err)
		}
		known := ""
		if hit != nil {
			known = hit.org
		}
		s.webMiss(w, status, known)
		return
	}
	ctx := pg.WithOrg(r.Context(), org)
	site, err := s.newWebSite(ctx, r, org)
	if err != nil {
		s.logf("web: %v", err)
		s.webMiss(w, http.StatusInternalServerError, org)
		return
	}
	var doc webDoc
	if seg != "" {
		slug := strings.TrimPrefix(seg, "@")
		post, err := store.GetWebPostBySlug(ctx, s.DB, org, p.Name, slug)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (post.Status != "published" || !p.Web.Blog)) {
			s.webMiss(w, http.StatusNotFound, "")
			return
		} else if err != nil {
			s.logf("web: post %s: %v", slug, err)
			s.webMiss(w, http.StatusInternalServerError, org)
			return
		}
		doc, err = s.webPostDoc(ctx, site, p, post)
		if err != nil {
			s.logf("web: post %s: %v", slug, err)
			s.webMiss(w, http.StatusInternalServerError, org)
			return
		}
	} else {
		q := r.URL.Query()
		doc, status, err = s.webPageDoc(ctx, site, p, home, q.Get("kategori"), q.Get("hal"))
		if err != nil {
			s.logf("web: page %s: %v", p.Name, err)
			s.webMiss(w, http.StatusInternalServerError, org)
			return
		}
		if status == http.StatusNotFound {
			s.webMiss(w, status, "")
			return
		}
	}
	body := renderWebDoc(doc)
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:12]) + `"`
	cache := webPageCache
	if site.base == "" {
		cache = "public, no-cache" // nothing in the page names the host, but keep it fresh without a configured address
	}
	webHeaders(w, true, cache)
	h := w.Header()
	h.Set("Vary", "Accept-Encoding")
	gz := webAcceptsGzip(r)
	if gz { // a page is mostly text: about a quarter of the bytes on a slow phone network
		etag = strings.TrimSuffix(etag, `"`) + `-gz"`
	}
	h.Set("ETag", etag)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", webCSP)
	if inm := r.Header.Get("If-None-Match"); inm != "" && webETagMatch(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	s.portalViewed(ctx, r, hit, "page")
	if gz {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		zw.Write(body)
		zw.Close()
		body = buf.Bytes()
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// webAcceptsGzip: the request's Accept-Encoding names gzip without q=0.
func webAcceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			q := strings.ReplaceAll(strings.TrimSpace(params), " ", "")
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}

// webETagMatch: an If-None-Match list holds etag (weak or strong) or "*".
func webETagMatch(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == etag || t == "*" {
			return true
		}
	}
	return false
}

// webMediaIDs are the media ids a page file and some posts name.
func webMediaIDs(p *meta.Portal, posts []store.WebPost) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if meta.WebMediaRe.MatchString(v) && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if p != nil {
		add(p.Web.SEOImage)
		for _, b := range p.Web.Blocks {
			add(meta.Str(b, "image"))
			for _, x := range meta.AsList(b["images"]) {
				add(meta.Str(meta.AsMap(x), "src"))
			}
		}
	}
	for _, post := range posts {
		add(post.Cover)
	}
	return out
}

// webPageDoc builds a page (and a blog's list). category and pageNo come from ?kategori= and ?hal=; an unknown
// category or a page past the end is 404.
func (s *Server) webPageDoc(ctx context.Context, site *webSite, p *meta.Portal, home bool, category, pageNo string) (webDoc, int, error) {
	reg := s.Engine.Reg()
	known, err := store.WebMediaSizes(ctx, s.DB, site.org, webMediaIDs(p, nil))
	if err != nil {
		return webDoc{}, 0, err
	}
	out, err := s.webBlocks(ctx, site, p, known)
	if err != nil {
		return webDoc{}, 0, err
	}
	body := out.html
	canonical := site.pageHref(reg, p.Name)
	if !home && p.Web.Home {
		canonical = site.paths.home() // /p/<org>/<home page> says the home address is the one to index
	}
	title := p.Web.SEOTitle.Text()
	if title == "" {
		title = p.Label.Text() + " · " + site.name
	}
	if p.Web.Blog {
		n := 1
		if pageNo != "" {
			v, err := strconv.Atoi(pageNo)
			if err != nil || v < 1 || v > 10000 || strconv.Itoa(v) != pageNo {
				return webDoc{}, http.StatusNotFound, nil
			}
			n = v
		}
		if category != "" && p.Web.Category(category) == nil {
			return webDoc{}, http.StatusNotFound, nil
		}
		list, total, err := store.ListWebPosts(ctx, s.DB, store.WebPostFilter{Org: site.org, Page: p.Name, Category: category, Published: true,
			Limit: p.Web.PerPage, Offset: (n - 1) * p.Web.PerPage})
		if err != nil {
			return webDoc{}, 0, err
		}
		if n > 1 && len(list) == 0 {
			return webDoc{}, http.StatusNotFound, nil
		}
		covers, err := store.WebMediaSizes(ctx, s.DB, site.org, webMediaIDs(nil, list))
		if err != nil {
			return webDoc{}, 0, err
		}
		body += s.webBlogList(site, p, list, covers, category, n, int(total), !out.h1)
		q := url.Values{}
		if category != "" {
			q.Set("kategori", category)
			if c := p.Web.Category(category); c != nil {
				title = c.Label.Text() + " · " + title
			}
		}
		if n > 1 {
			q.Set("hal", strconv.Itoa(n))
			title += " (halaman " + strconv.Itoa(n) + ")"
		}
		if len(q) > 0 {
			canonical += "?" + q.Encode()
		}
		out.h1 = true
	}
	if !out.h1 {
		body = `<div class="w pt"><h1>` + esc(p.Label.Text()) + `</h1></div>` + body
	}
	desc := p.Web.SEODesc.Text()
	if desc == "" {
		desc = out.firstText
	}
	img := webImageURL(site.paths, p.Web.SEOImage, known)
	if img == "" {
		img = out.firstImage
	}
	if img == "" && site.logo != "" {
		img = site.logo
	}
	doc := webDoc{Title: title, Description: desc, Canonical: site.abs(canonical), Image: site.abs(img), Index: !site.preview,
		Org: site.name, Logo: site.logo, Home: site.home(reg, p.Name), Nav: site.nav(reg, p.Name), Address: site.address, Body: body, Script: out.script}
	return doc, http.StatusOK, nil
}

// webBlogList is a blog's posts after its blocks: the category links, the posts, the pager.
func (s *Server) webBlogList(site *webSite, p *meta.Portal, list []store.WebPost, covers map[string][2]int64, category string, n, total int, h1 bool) string {
	reg := s.Engine.Reg()
	base := site.pageHref(reg, p.Name)
	var b strings.Builder
	b.WriteString(`<section class="b blog"><div class="w">`)
	head := "Tulisan"
	if c := p.Web.Category(category); c != nil {
		head = c.Label.Text()
	}
	if h1 {
		b.WriteString(`<h1>` + esc(head) + `</h1>`)
	} else {
		b.WriteString(`<h2>` + esc(head) + `</h2>`)
	}
	if len(p.Web.Categories) > 0 {
		b.WriteString(`<nav class="cats" aria-label="Kategori">`)
		cur := func(on bool) string {
			if on {
				return ` aria-current="page"`
			}
			return ""
		}
		b.WriteString(`<a href="` + esc(base) + `"` + cur(category == "") + `>Semua</a>`)
		for _, c := range p.Web.Categories {
			b.WriteString(`<a href="` + esc(base+"?kategori="+url.QueryEscape(c.Value)) + `"` + cur(category == c.Value) + `>` + esc(c.Label.Text()) + `</a>`)
		}
		b.WriteString(`</nav>`)
	}
	if len(list) == 0 {
		b.WriteString(`<p>Belum ada tulisan.</p>`)
	} else {
		b.WriteString(webPostList(site, p, list, covers, "h2"))
	}
	pages := (total + p.Web.PerPage - 1) / p.Web.PerPage
	if pages > 1 {
		link := func(k int) string {
			q := url.Values{}
			if category != "" {
				q.Set("kategori", category)
			}
			if k > 1 {
				q.Set("hal", strconv.Itoa(k))
			}
			if len(q) == 0 {
				return base
			}
			return base + "?" + q.Encode()
		}
		b.WriteString(`<nav class="pager" aria-label="Halaman">`)
		if n > 1 {
			b.WriteString(`<a rel="prev" href="` + esc(link(n-1)) + `">← Sebelumnya</a>`)
		} else {
			b.WriteString(`<span></span>`)
		}
		b.WriteString(`<span>Halaman ` + strconv.Itoa(n) + ` dari ` + strconv.Itoa(pages) + `</span>`)
		if n < pages {
			b.WriteString(`<a rel="next" href="` + esc(link(n+1)) + `">Berikutnya →</a>`)
		} else {
			b.WriteString(`<span></span>`)
		}
		b.WriteString(`</nav>`)
	}
	b.WriteString(`</div></section>`)
	return b.String()
}

// webPostList is the list items of some posts: cover, title, date, category, summary. hd is the title's element.
func webPostList(site *webSite, p *meta.Portal, list []store.WebPost, covers map[string][2]int64, hd string) string {
	var b strings.Builder
	b.WriteString(`<ul class="plist">`)
	for _, post := range list {
		b.WriteString(`<li><a href="` + esc(site.paths.post(p.Name, post.Slug)) + `">`)
		if img := webImageURL(site.paths, post.Cover, covers); img != "" {
			b.WriteString(`<img src="` + esc(img) + `" alt="" loading="lazy" decoding="async" width="640" height="360">`)
		}
		b.WriteString(`<div><` + hd + `>` + esc(post.Title) + `</` + hd + `><p class="meta">`)
		if post.PublishedAt != nil {
			b.WriteString(`<time datetime="` + post.PublishedAt.UTC().Format(time.RFC3339) + `">` + esc(webDate(*post.PublishedAt, site.loc)) + `</time>`)
		}
		if c := p.Web.Category(post.Category); c != nil {
			b.WriteString(` · ` + esc(c.Label.Text()))
		}
		b.WriteString(`</p>`)
		if post.Summary != "" {
			b.WriteString(`<p>` + esc(post.Summary) + `</p>`)
		}
		b.WriteString(`</div></a></li>`)
	}
	b.WriteString(`</ul>`)
	return b.String()
}

// webPostDoc builds one post's page.
func (s *Server) webPostDoc(ctx context.Context, site *webSite, p *meta.Portal, post store.WebPost) (webDoc, error) {
	reg := s.Engine.Reg()
	known, err := store.WebMediaSizes(ctx, s.DB, site.org, webMediaIDs(nil, []store.WebPost{post}))
	if err != nil {
		return webDoc{}, err
	}
	blog := site.pageHref(reg, p.Name)
	var b strings.Builder
	b.WriteString(`<article class="b post"><div class="w md"><p class="meta"><a class="lnk" href="` + esc(blog) + `">← ` + esc(p.Label.Text()) + `</a></p>`)
	b.WriteString(`<h1>` + esc(post.Title) + `</h1><p class="meta">`)
	if post.PublishedAt != nil {
		b.WriteString(`<time datetime="` + post.PublishedAt.UTC().Format(time.RFC3339) + `">` + esc(webDate(*post.PublishedAt, site.loc)) + `</time>`)
	}
	if c := p.Web.Category(post.Category); c != nil {
		b.WriteString(` · <a class="lnk" href="` + esc(blog+"?kategori="+url.QueryEscape(c.Value)) + `">` + esc(c.Label.Text()) + `</a>`)
	}
	b.WriteString(`</p>`)
	img := webImageURL(site.paths, post.Cover, known)
	if img != "" {
		b.WriteString(`<img class="cover" src="` + esc(img) + `" alt="" fetchpriority="high" width="1280" height="720">`)
	}
	b.WriteString(webMarkdown(post.Body) + `</div></article>`)
	desc := post.Summary
	if desc == "" {
		desc = webFirstLine(post.Body)
	}
	path := site.paths.post(p.Name, post.Slug)
	ld := map[string]any{"@context": "https://schema.org", "@type": "BlogPosting", "headline": post.Title,
		"publisher": map[string]any{"@type": "Organization", "name": site.name}}
	if post.PublishedAt != nil {
		ld["datePublished"] = post.PublishedAt.UTC().Format(time.RFC3339)
	}
	ld["dateModified"] = post.UpdatedAt.UTC().Format(time.RFC3339)
	if u := site.abs(path); u != "" {
		ld["mainEntityOfPage"] = u
	}
	if u := site.abs(img); u != "" {
		ld["image"] = u
	}
	if img == "" && site.logo != "" {
		img = site.logo
	}
	return webDoc{Title: post.Title + " · " + site.name, Description: desc, Canonical: site.abs(path), Image: site.abs(img), OGType: "article",
		Index: !site.preview, Org: site.name, Logo: site.logo, Home: site.home(reg, p.Name), Nav: site.nav(reg, p.Name), Address: site.address,
		Body: b.String(), JSONLD: ld, Published: post.PublishedAt}, nil
}

// GET /p/{org}/-/{id}: one picture of the org.
func (s *Server) webMedia(w http.ResponseWriter, r *http.Request) {
	if !s.webBucket(w, r, "pm:"+s.clientKey(r), webMediaRate) {
		return
	}
	org, id := r.PathValue("org"), r.PathValue("token")
	if org == "" || !meta.WebMediaRe.MatchString(id) {
		s.webMiss(w, http.StatusNotFound, "")
		return
	}
	m, err := store.GetWebMedia(pg.WithOrg(r.Context(), org), s.DB, org, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.logf("web: media %s: %v", id, err)
		}
		s.webMiss(w, http.StatusNotFound, "")
		return
	}
	webHeaders(w, false, webMediaCache)
	h := w.Header()
	h.Set("X-Robots-Tag", "noindex")
	h.Set("Content-Type", m.ContentType)
	h.Set("Content-Length", strconv.Itoa(len(m.Data)))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("ETag", `"`+id+`"`)
	if webETagMatch(r.Header.Get("If-None-Match"), `"`+id+`"`) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(m.Data)
	}
}

// GET /p/{org}/sitemap.xml: the org's switched-on pages, its home, and the newest published posts of its blogs.
func (s *Server) webSitemap(w http.ResponseWriter, r *http.Request) {
	if !s.webBucket(w, r, "p:"+s.clientKey(r), portalRate) {
		return
	}
	org := r.PathValue("org")
	if s.Engine == nil || s.DB == nil || org == "" {
		s.webMiss(w, http.StatusNotFound, "")
		return
	}
	ctx := pg.WithOrg(r.Context(), org)
	on, err := s.webOpenPages(ctx, org)
	if err != nil {
		s.logf("web: sitemap: %v", err)
		s.webMiss(w, http.StatusInternalServerError, "")
		return
	}
	reg := s.Engine.Reg()
	base := s.publicBase(r)
	paths := webPaths{org}
	var pages, blogs []string
	for _, n := range sortedKeys(on) {
		if p := reg.Portal(n); p != nil && p.Type == "page" {
			pages = append(pages, n)
			if p.Web.Blog {
				blogs = append(blogs, n)
			}
		}
	}
	if len(pages) == 0 {
		s.webMiss(w, http.StatusNotFound, "")
		return
	}
	posts, err := store.WebSitemapPosts(ctx, s.DB, org, blogs, webSitemapPosts)
	if err != nil {
		s.logf("web: sitemap: %v", err)
		s.webMiss(w, http.StatusInternalServerError, "")
		return
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	loc := func(path, lastmod string) {
		b.WriteString(`<url><loc>` + esc(base+path) + `</loc>`)
		if lastmod != "" {
			b.WriteString(`<lastmod>` + lastmod + `</lastmod>`)
		}
		b.WriteString("</url>\n")
	}
	home := s.webHomePage()
	if home != nil {
		if _, ok := on[home.Name]; ok {
			loc(paths.home(), "")
		}
	}
	for _, n := range pages {
		if home != nil && n == home.Name {
			continue
		}
		loc(paths.page(n), "")
	}
	for _, p := range posts {
		loc(paths.post(p.Page, p.Slug), p.Updated.UTC().Format("2006-01-02"))
	}
	b.WriteString(`</urlset>` + "\n")
	cache := "public, max-age=600"
	if s.Engine.Notices.BaseURL == "" {
		cache = "no-cache" // the addresses carry the request's host
	}
	webHeaders(w, false, cache)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(b.String()))
}

// GET /robots.txt: crawlers may read /p/ (web pages; every other portal answer says noindex itself) and nothing else
// of the host; the sitemap of every org with a switched-on web page.
func (s *Server) webRobots(w http.ResponseWriter, r *http.Request) {
	if !s.webBucket(w, r, "p:"+s.clientKey(r), portalRate) {
		return
	}
	var b strings.Builder
	b.WriteString("User-agent: *\nAllow: /p/\nDisallow: /\n")
	if s.Engine != nil && s.DB != nil {
		reg := s.Engine.Reg()
		var pages []string
		for _, n := range reg.PortalNames() {
			if reg.Portal(n).Type == "page" {
				pages = append(pages, n)
			}
		}
		if len(pages) > 0 {
			// no org scope: robots names every org of the installation that has a page switched on
			res, err := s.DB.Query(r.Context(), `select distinct org_id from rk_portal_links where kind = 'open' and closed_at is null and page = any($1) order by org_id limit 1000`, pages)
			if err != nil {
				s.logf("web: robots: %v", err)
			} else {
				base := s.publicBase(r)
				for _, row := range res.Rows {
					b.WriteString("Sitemap: " + base + webPaths{fmt.Sprint(row[0])}.home() + "/sitemap.xml\n")
				}
			}
		}
	}
	cache := "public, max-age=3600"
	if s.Engine == nil || s.Engine.Notices.BaseURL == "" {
		cache = "no-cache"
	}
	webHeaders(w, false, cache)
	w.Header().Del("X-Robots-Tag")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(b.String()))
}
