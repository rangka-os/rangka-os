package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Web pages and a blog (contract 0158): page portal pages rendered as HTML, posts, pictures, sitemap and robots.

func webPagesEnv(t *testing.T) *env {
	t.Helper()
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := newEnvFrom(t, func(dir string) (string, string) {
		src := filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "web-pages")
		if err := exec.Command("cp", "-r", src+"/.", dir).Run(); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, "apps"), filepath.Join(dir, "site")
	})
	e.login()
	return e
}

// webOpen switches pages on.
func (e *env) webOpen(pages ...string) {
	e.t.Helper()
	for _, p := range pages {
		e.must(201, "POST", "/api/v1/portal/"+p+"/open", map[string]any{})
	}
}

func (e *env) webItems() {
	e.t.Helper()
	for _, it := range []map[string]any{
		{"nama": "Kopi susu", "harga": 25000, "grup": "Kopi", "keterangan": "Gula aren", "modal": 9100, "pemasok_hp": "081299990000"},
		{"nama": "Roti sobek", "harga": 18000, "grup": "Roti", "habis": true, "modal": 7300},
		{"nama": "Teh tarik", "harga": 15000, "dijual": false},
	} {
		e.must(201, "POST", "/api/v1/r/barang", it)
	}
}

func TestWebPagesPublic(t *testing.T) {
	e := webPagesEnv(t)
	c := e.at("10.8.0.1")
	e.webItems()
	orig := e.s.Engine.Notices.BaseURL
	defer func() { e.s.Engine.Notices.BaseURL = orig }()
	e.s.Engine.Notices.BaseURL = "https://kopi.example"

	// nothing is public before the owner switches it on
	for _, p := range []string{"/p/kopi-senja", "/p/kopi-senja/", "/p/kopi-senja/beranda", "/p/kopi-senja/kabar", "/p/kopi-senja/sitemap.xml"} {
		r := c.must(404, "GET", p, nil)
		if r.Header.Get("X-Robots-Tag") != "noindex, nofollow" || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %v", p, r.Header)
		}
	}
	if rb := string(c.must(200, "GET", "/robots.txt", nil).Body); !strings.Contains(rb, "Allow: /p/\nDisallow: /\n") || strings.Contains(rb, "Sitemap:") {
		t.Fatalf("robots before = %q", rb)
	}

	e.webOpen("katalog", "kontak", "beranda", "kabar")
	home := c.must(200, "GET", "/p/kopi-senja", nil)
	b := string(home.Body)
	h := home.Header
	if h.Get("Content-Type") != "text/html; charset=utf-8" || h.Get("Cache-Control") != "public, max-age=60, stale-while-revalidate=600" ||
		h.Get("X-Robots-Tag") != "index, follow" || h.Get("ETag") == "" || !strings.Contains(h.Get("Content-Security-Policy"), "style-src 'sha256-") ||
		!strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") || strings.Contains(h.Get("Content-Security-Policy"), "unsafe-inline") {
		t.Fatalf("headers: %v", h)
	}
	for _, want := range []string{
		`<title>Kopi Senja, kopi dan roti di Bandung</title>`, `<meta name="robots" content="index, follow">`,
		`<link rel="canonical" href="https://kopi.example/p/kopi-senja">`, `<meta property="og:title"`, `<meta name="description" content="Kopi susu gula aren`,
		`<h1>Kopi Senja</h1>`, `href="https://wa.me/6281234567890" rel="noopener">Pesan lewat WhatsApp</a>`,
		`<h2>Tentang kami</h2>`, `<strong>Senin</strong>`, // the Markdown subset
		`<b>Kopi susu</b><p>Gula aren</p></div><span class="price">Rp` + "\u00a0" + `25.000</span>`, `<span class="out">Habis</span>`, `<h3 class="grp">Kopi</h3>`,
		`<a class="btn" href="/p/kopi-senja/katalog">Pesan sekarang</a>`,
		`data-lat="-6.914700"`, `Tampilkan peta`, `https://www.openstreetmap.org/?mlat=-6.914700&amp;mlon=107.609800`,
		`href="https://wa.me/6281234567890" rel="noopener">Chat WhatsApp</a>`, `<a class="lnk" href="tel:+62220000000">`, `<a class="lnk" href="mailto:halo@kopisenja.test">`,
		`<th scope="row">Jumat</th><td>07.00–12.00, 13.00–22.00</td>`, `<th scope="row">Minggu</th><td>Tutup</td>`,
		`data-form="/p/kopi-senja/kontak"`, `name="v_name"`, `name="subjek"`, `<option value="harga">Harga</option>`, `name="website"`,
		`<script src="/portal/web.js" defer></script>`, `<nav class="nav" aria-label="Menu"><a href="/p/kopi-senja" aria-current="page">Beranda</a><a href="/p/kopi-senja/kabar">Kabar</a></nav>`,
		`<img src="/p/kopi-senja/beranda/logo"`, `© Kopi Senja · Jl. Senja No. 1, Bandung 40111`,
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("home lacks %q:\n%s", want, b)
		}
	}
	// only what the catalogue's menu lists: no hidden cost, no supplier's phone, no item it does not sell
	for _, never := range []string{"9100", "9.100", "7.300", "081299990000", "6281299990000", "Teh tarik", "Modal", "pemasok"} {
		if strings.Contains(b, never) {
			t.Fatalf("home leaks %q", never)
		}
	}
	// no inline script, no inline style attribute, the stylesheet is the one hashed in the CSP
	if regexp.MustCompile(`<script(?: [^>]*)?>[^<]`).MatchString(strings.ReplaceAll(b, `<script type="application/ld+json">`, "")) || strings.Contains(b, " style=") {
		t.Fatalf("inline script or style attribute:\n%s", b)
	}
	// the module's page name answers too, and names the home address as canonical
	if p := string(c.must(200, "GET", "/p/kopi-senja/beranda", nil).Body); !strings.Contains(p, `<link rel="canonical" href="https://kopi.example/p/kopi-senja">`) {
		t.Fatal("beranda canonical")
	}
	// conditional GET; HEAD
	if r := c.do("GET", "/p/kopi-senja", nil); r.Status != 200 {
		t.Fatal(r.Status)
	}
	cond := e.customer()
	cond.hdr = http.Header{"If-None-Match": {h.Get("ETag")}, "X-Forwarded-For": {"10.8.0.2"}}
	if r := cond.do("GET", "/p/kopi-senja", nil); r.Status != 304 || len(r.Body) != 0 {
		t.Fatalf("304 = %d %s", r.Status, r.Body)
	}
	// gzip when asked for, with its own ETag; the body is the same page
	gzc := e.customer()
	gzc.hdr = http.Header{"Accept-Encoding": {"gzip"}, "X-Forwarded-For": {"10.8.0.3"}}
	if r := gzc.do("GET", "/p/kopi-senja/beranda", nil); r.Header.Get("Content-Encoding") != "gzip" || !strings.HasSuffix(r.Header.Get("ETag"), `-gz"`) ||
		r.Header.Get("Vary") != "Accept-Encoding" || !strings.Contains(gunzip(t, r.Body), "<h1>Kopi Senja</h1>") {
		t.Fatalf("gzip: %v", r.Header)
	}
	// views count GETs of the page, not a 304
	if v := e.scalar(`select views from rk_portal_links where page = 'beranda'`); v != int64(4) {
		t.Fatalf("views = %v", v)
	}
	// without a configured address: no canonical, no absolute og:image, and the page is revalidated
	e.s.Engine.Notices.BaseURL = ""
	r := c.must(200, "GET", "/p/kopi-senja/kabar", nil)
	if strings.Contains(string(r.Body), "canonical") || strings.Contains(string(r.Body), "og:image") || r.Header.Get("Cache-Control") != "public, no-cache" {
		t.Fatalf("no base: %v\n%s", r.Header, r.Body)
	}
	e.s.Engine.Notices.BaseURL = "https://kopi.example"

	// a page that is on but whose form and catalogue are off shows neither
	e.must(200, "POST", "/api/v1/portal/kontak/open/close", map[string]any{"id": e.scalar(`select id from rk_portal_links where page = 'kontak'`)})
	e.must(200, "POST", "/api/v1/portal/katalog/open/close", map[string]any{"id": e.scalar(`select id from rk_portal_links where page = 'katalog'`)})
	b = string(c.must(200, "GET", "/p/kopi-senja", nil).Body)
	if strings.Contains(b, "data-form") || strings.Contains(b, "<b>Kopi susu</b>") || strings.Contains(b, "Pesan sekarang") || !strings.Contains(b, "Menu belum tersedia") {
		t.Fatalf("closed form and catalogue still shown:\n%s", b)
	}
	// the anchored catalogue of tentang: rows only while its outlet's address is on
	cab := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	e.webOpen("tentang")
	if b := string(c.must(200, "GET", "/p/kopi-senja/tentang", nil).Body); strings.Contains(b, "Kopi susu") {
		t.Fatal("anchored menu before its address is on")
	}
	e.must(201, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": cab})
	tb := string(c.must(200, "GET", "/p/kopi-senja/tentang", nil).Body)
	if !strings.Contains(tb, "Kopi susu") || !strings.Contains(tb, `href="/p/kopi-senja/katalog_cabang/@blok-m">Pesan sekarang`) ||
		!strings.Contains(tb, `<img src="https://images.example/ruang.jpg" alt="Ruang depan" loading="lazy"`) || !strings.Contains(tb, `<h1>Tentang kami</h1>`) ||
		!strings.Contains(tb, `og:image" content="https://images.example/kopi.jpg"`) {
		t.Fatalf("tentang:\n%s", tb)
	}

	// closing the page: 410 naming the business
	id := e.scalar(`select id from rk_portal_links where page = 'beranda'`)
	e.must(200, "POST", "/api/v1/portal/beranda/open/close", map[string]any{"id": id})
	if g := c.must(410, "GET", "/p/kopi-senja", nil); !strings.Contains(string(g.Body), "Hubungi Kopi Senja") || g.Header.Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("410: %s", g.Body)
	}
	c.must(410, "GET", "/p/kopi-senja/beranda", nil)
	c.must(404, "GET", "/p/kontoso", nil)
	c.must(404, "GET", "/p/kopi-senja/tentang/data", nil) // a web page has no JSON
	c.must(404, "GET", "/p/kopi-senja/kabar/xyz", nil)
}

func TestWebPagesBlog(t *testing.T) {
	e := webPagesEnv(t)
	c := e.at("10.8.1.1")
	orig := e.s.Engine.Notices.BaseURL
	defer func() { e.s.Engine.Notices.BaseURL = orig }()
	e.s.Engine.Notices.BaseURL = "https://kopi.example"
	e.webOpen("beranda", "kabar")
	base := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	e.s.Engine.Now = func() time.Time { return base }

	post := func(body map[string]any) map[string]any {
		t.Helper()
		body["page"] = "kabar"
		return e.must(201, "POST", "/api/v1/web/posts", body).JSON
	}
	d := post(map[string]any{"title": "Menu baru: kopi pandan", "body": "Mulai **Senin** ada kopi pandan.", "category": "promo"})
	if d["status"] != "draft" || d["slug"] != "menu-baru-kopi-pandan" || d["published_at"] != nil || d["path"] != "/p/kopi-senja/kabar/@menu-baru-kopi-pandan" {
		t.Fatalf("draft = %v", d)
	}
	pid := d["id"].(string)
	c.must(404, "GET", "/p/kopi-senja/kabar/@menu-baru-kopi-pandan", nil) // a draft is not public
	pub := e.must(200, "PATCH", "/api/v1/web/posts/"+pid, map[string]any{"status": "published"}).JSON
	if pub["published_at"] != "2026-12-16T03:00:00Z" {
		t.Fatalf("published = %v", pub)
	}
	pg := c.must(200, "GET", "/p/kopi-senja/kabar/@menu-baru-kopi-pandan", nil)
	pb := string(pg.Body)
	for _, want := range []string{`<h1>Menu baru: kopi pandan</h1>`, `<time datetime="2026-12-16T03:00:00Z">16 Desember 2026</time>`,
		`<a class="lnk" href="/p/kopi-senja/kabar?kategori=promo">Promo</a>`, `<strong>Senin</strong>`, `"@type":"BlogPosting"`, `og:type" content="article"`,
		`<link rel="canonical" href="https://kopi.example/p/kopi-senja/kabar/@menu-baru-kopi-pandan">`, `article:published_time`} {
		if !strings.Contains(pb, want) {
			t.Fatalf("post lacks %q:\n%s", want, pb)
		}
	}
	// the slug is fixed once published; another post's slug and an unknown category are refused
	e.must(409, "PATCH", "/api/v1/web/posts/"+pid, map[string]any{"slug": "lain"})
	e.s.Engine.Now = func() time.Time { return base.Add(time.Minute) }
	two := post(map[string]any{"title": "Libur akhir tahun", "category": "kabar", "status": "published"})
	if two["published_at"] == nil {
		t.Fatal("published on create")
	}
	if r := e.do("PATCH", "/api/v1/web/posts/"+pid, map[string]any{"category": "lowongan"}); r.Status != 400 || get(r.JSON, "error", "code") != "web_post_category" {
		t.Fatalf("category = %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/web/posts", map[string]any{"page": "kabar", "title": "Lain", "slug": "libur-akhir-tahun"}); r.Status != 409 || get(r.JSON, "error", "code") != "web_post_slug_taken" {
		t.Fatalf("slug taken = %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/web/posts", map[string]any{"page": "kabar", "title": "  "}); r.Status != 400 || get(r.JSON, "error", "code") != "web_post_title" {
		t.Fatalf("title = %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/web/posts", map[string]any{"page": "kabar", "title": "x", "cover": "javascript:alert(1)"}); r.Status != 400 || get(r.JSON, "error", "code") != "web_image" {
		t.Fatalf("cover = %d %s", r.Status, r.Body)
	}
	e.must(404, "POST", "/api/v1/web/posts", map[string]any{"page": "beranda", "title": "Bukan blog"})
	// the same title twice gets -2
	if dup := post(map[string]any{"title": "Libur akhir tahun"}); dup["slug"] != "libur-akhir-tahun-2" {
		t.Fatalf("dup slug = %v", dup["slug"])
	}

	// XSS through every field a member types: escaped, Markdown links only http(s)/mailto
	e.s.Engine.Now = func() time.Time { return base.Add(2 * time.Minute) }
	evil := post(map[string]any{"title": `<script>alert(1)</script>`, "summary": `"><img src=x onerror=alert(2)>`, "status": "published",
		"body": "[klik](javascript:alert(3)) <iframe src=//x></iframe> ![a](x)\n\n<b onmouseover=alert(4)>x</b>"})
	for _, path := range []string{"/p/kopi-senja/kabar/@" + evil["slug"].(string), "/p/kopi-senja/kabar", "/p/kopi-senja"} {
		page := string(c.must(200, "GET", path, nil).Body)
		for _, bad := range []string{"<script>alert", "<img src=x", `href="javascript:`, "<iframe", "<b onmouseover"} {
			if strings.Contains(page, bad) {
				t.Fatalf("%s carries %q:\n%s", path, bad, page)
			}
		}
	}

	// the list: newest first, 2 a page, categories, pager; the home's posts block shows the 3 newest
	e.s.Engine.Now = func() time.Time { return base.Add(time.Hour) }
	list := string(c.must(200, "GET", "/p/kopi-senja/kabar", nil).Body)
	if !strings.Contains(list, `Halaman 1 dari 2`) || !strings.Contains(list, `rel="next" href="/p/kopi-senja/kabar?hal=2"`) ||
		!strings.Contains(list, `<a href="/p/kopi-senja/kabar" aria-current="page">Semua</a>`) {
		t.Fatalf("list:\n%s", list)
	}
	if p2 := string(c.must(200, "GET", "/p/kopi-senja/kabar?hal=2", nil).Body); !strings.Contains(p2, "Menu baru: kopi pandan") || !strings.Contains(p2, `<link rel="canonical" href="https://kopi.example/p/kopi-senja/kabar?hal=2">`) {
		t.Fatalf("page 2:\n%s", p2)
	}
	c.must(404, "GET", "/p/kopi-senja/kabar?hal=3", nil)
	c.must(404, "GET", "/p/kopi-senja/kabar?hal=x", nil)
	c.must(404, "GET", "/p/kopi-senja/kabar?kategori=lowongan", nil)
	promo := string(c.must(200, "GET", "/p/kopi-senja/kabar?kategori=promo", nil).Body)
	if !strings.Contains(promo, "Menu baru: kopi pandan") || strings.Contains(promo, "Libur akhir tahun") || !strings.Contains(promo, `aria-current="page">Promo</a>`) {
		t.Fatalf("promo:\n%s", promo)
	}
	if hb := string(c.must(200, "GET", "/p/kopi-senja", nil).Body); !strings.Contains(hb, "<h2>Kabar terbaru</h2>") || !strings.Contains(hb, "Libur akhir tahun") {
		t.Fatalf("posts block:\n%s", hb)
	}

	// sitemap and robots
	sm := c.must(200, "GET", "/p/kopi-senja/sitemap.xml", nil)
	sb := string(sm.Body)
	if sm.Header.Get("Content-Type") != "application/xml; charset=utf-8" || !strings.Contains(sb, "<loc>https://kopi.example/p/kopi-senja</loc>") ||
		!strings.Contains(sb, "<loc>https://kopi.example/p/kopi-senja/kabar</loc>") || strings.Contains(sb, "/p/kopi-senja/beranda<") ||
		!strings.Contains(sb, "<loc>https://kopi.example/p/kopi-senja/kabar/@menu-baru-kopi-pandan</loc><lastmod>2026-12-16</lastmod>") ||
		strings.Contains(sb, "libur-akhir-tahun-2") || strings.Contains(sb, "katalog") {
		t.Fatalf("sitemap:\n%s", sb)
	}
	if rb := string(c.must(200, "GET", "/robots.txt", nil).Body); !strings.Contains(rb, "Sitemap: https://kopi.example/p/kopi-senja/sitemap.xml\n") {
		t.Fatalf("robots = %q", rb)
	}

	// unpublish hides it again; delete
	e.must(200, "PATCH", "/api/v1/web/posts/"+pid, map[string]any{"status": "draft"})
	c.must(404, "GET", "/p/kopi-senja/kabar/@menu-baru-kopi-pandan", nil)
	e.must(200, "PATCH", "/api/v1/web/posts/"+pid, map[string]any{"status": "published"})
	if again := e.must(200, "GET", "/api/v1/web/posts/"+pid, nil).JSON; again["published_at"] != "2026-12-16T03:00:00Z" {
		t.Fatalf("republish moved published_at: %v", again)
	}
	e.must(204, "DELETE", "/api/v1/web/posts/"+pid, nil)
	e.must(404, "GET", "/api/v1/web/posts/"+pid, nil)
	if n := e.scalar(`select count(*) from rk_audit where kind like 'web.post.%'`); n.(int64) < 8 {
		t.Fatalf("audit = %v", n)
	}
	if n := e.scalar(`select count(*) from rk_audit where kind like 'web.post.%' and data::text like '%kopi pandan%'`); n != int64(0) {
		t.Fatal("the audit keeps no post body")
	}

	// the share gate: kasir may not write on kabar (share: [kantor]); kantor may
	for _, u := range []struct{ email, role string }{{"kasir@kopisenja.id", "kasir"}, {"kantor@kopisenja.id", "kantor"}} {
		if _, err := auth.EnsureUser(context.Background(), e.s.DB, u.email, u.role, "rahasia-123", "kopi-senja", u.role, ""); err != nil {
			t.Fatal(err)
		}
	}
	kasir := loginAs(e, "kasir@kopisenja.id", "rahasia-123")
	kasir.must(403, "POST", "/api/v1/web/posts", map[string]any{"page": "kabar", "title": "x"})
	kasir.must(403, "GET", "/api/v1/web/posts?page=kabar", nil)
	kasir.must(403, "GET", "/api/v1/web/media", nil)
	kantor := loginAs(e, "kantor@kopisenja.id", "rahasia-123")
	kantor.must(201, "POST", "/api/v1/web/posts", map[string]any{"page": "kabar", "title": "Dari kantor"})
	if l := kantor.must(200, "GET", "/api/v1/web/posts?page=kabar", nil).JSON; l["total"] != float64(4) {
		t.Fatalf("list = %v", l["total"])
	}
}

// webPNG is a w×h PNG.
func webPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, 0, color.RGBA{180, 67, 42, 255})
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func (e *env) webUpload(name string, data []byte) *resp {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/v1/web/media", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := (&http.Client{Jar: e.jar}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	r := &resp{Status: res.StatusCode, Header: res.Header, Body: b}
	json.Unmarshal(b, &r.JSON)
	return r
}

func TestWebPagesMediaAndPreview(t *testing.T) {
	e := webPagesEnv(t)
	c := e.at("10.8.2.1")
	up := e.webUpload("kopi.png", webPNG(320, 180))
	if up.Status != 201 || up.JSON["width"] != float64(320) || up.JSON["height"] != float64(180) || up.JSON["content_type"] != "image/png" {
		t.Fatalf("upload = %d %s", up.Status, up.Body)
	}
	id := up.JSON["id"].(string)
	if !regexp.MustCompile(`^wm_[0-9a-f]{32}$`).MatchString(id) || up.JSON["url"] != "/p/kopi-senja/-/"+id {
		t.Fatalf("id = %v", up.JSON)
	}
	m := c.must(200, "GET", "/p/kopi-senja/-/"+id, nil)
	if m.Header.Get("Content-Type") != "image/png" || m.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		!strings.Contains(m.Header.Get("Content-Security-Policy"), "sandbox") || !bytes.Equal(m.Body, webPNG(320, 180)) {
		t.Fatalf("media: %v", m.Header)
	}
	c.must(404, "GET", "/p/kontoso/-/"+id, nil) // another org's address never serves it
	c.must(404, "GET", "/p/kopi-senja/-/wm_00000000000000000000000000000000", nil)
	c.must(404, "GET", "/p/kopi-senja/-/x", nil)
	// refusals: a text file named .png, too large
	if r := e.webUpload("x.png", []byte("<svg onload=alert(1)>")); r.Status != 415 || get(r.JSON, "error", "code") != "web_media_type" {
		t.Fatalf("type = %d %s", r.Status, r.Body)
	}
	big := append(webPNG(10, 10), make([]byte, 1<<20)...)
	if r := e.webUpload("big.png", big); r.Status != 413 || get(r.JSON, "error", "code") != "web_media_too_large" {
		t.Fatalf("size = %d %s", r.Status, r.Body)
	}
	if r := e.webUpload("wide.png", webPNG(4001, 2)); r.Status != 413 {
		t.Fatalf("wide = %d %s", r.Status, r.Body)
	}
	if l := e.must(200, "GET", "/api/v1/web/media", nil).JSON["data"].([]any); len(l) != 1 || get(l[0], "id") != id {
		t.Fatalf("media list = %v", l)
	}

	// a post's cover and a draft page's hero use it; preview renders without saving and needs no address switched on
	e.webOpen("kabar")
	p := e.must(201, "POST", "/api/v1/web/posts", map[string]any{"page": "kabar", "title": "Bergambar", "cover": id, "status": "published"}).JSON
	if p["cover_url"] != "/p/kopi-senja/-/"+id {
		t.Fatalf("cover_url = %v", p["cover_url"])
	}
	if pb := string(c.must(200, "GET", "/p/kopi-senja/kabar/@bergambar", nil).Body); !strings.Contains(pb, `<img class="cover" src="/p/kopi-senja/-/`+id+`"`) {
		t.Fatalf("cover:\n%s", pb)
	}
	draft := map[string]any{"label": map[string]any{"id": "Promo"}, "blocks": []any{
		map[string]any{"type": "hero", "title": map[string]any{"id": "Promo <b>akhir</b> tahun"}, "image": id},
		map[string]any{"type": "menu", "catalogue": "katalog"},
		map[string]any{"type": "contact", "form": "kontak", "whatsapp": "0812 1111 2222"},
	}}
	e.webItems()
	pr := e.must(200, "POST", "/api/v1/web/preview", map[string]any{"name": "promo", "page": draft})
	prb := string(pr.Body)
	if pr.Header.Get("X-Robots-Tag") != "noindex, nofollow" || !strings.Contains(prb, `<h1>Promo &lt;b&gt;akhir&lt;/b&gt; tahun</h1>`) ||
		!strings.Contains(prb, `src="/p/kopi-senja/-/`+id+`"`) || !strings.Contains(prb, "Kopi susu") || !strings.Contains(prb, `data-form="/p/kopi-senja/kontak"`) ||
		!strings.Contains(prb, `<button type="submit" class="btn" disabled>`) || strings.Contains(prb, "9.100") || strings.Contains(prb, "canonical") {
		t.Fatalf("preview:\n%s", prb)
	}
	bad := map[string]any{"label": map[string]any{"id": "x"}, "blocks": []any{map[string]any{"type": "menu", "catalogue": "kontak"}}}
	if r := e.do("POST", "/api/v1/web/preview", map[string]any{"name": "x", "page": bad}); r.Status != 422 || !strings.Contains(fmt.Sprint(get(r.JSON, "error", "message")), "not a catalogue page") {
		t.Fatalf("bad preview = %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/web/preview", map[string]any{"name": "kabar", "post": map[string]any{"title": "Draf", "body": "**tebal**"}}); r.Status != 200 || !strings.Contains(string(r.Body), "<strong>tebal</strong>") {
		t.Fatalf("post preview = %d %s", r.Status, r.Body)
	}
	if n := e.scalar(`select count(*) from rk_web_posts where title = 'Draf'`); n != int64(0) {
		t.Fatal("a preview saved a post")
	}
	// delete: the cover disappears from the post, the address 404s
	e.must(204, "DELETE", "/api/v1/web/media/"+id, nil)
	c.must(404, "GET", "/p/kopi-senja/-/"+id, nil)
	if pb := string(c.must(200, "GET", "/p/kopi-senja/kabar/@bergambar", nil).Body); strings.Contains(pb, id) {
		t.Fatal("a deleted picture is still named")
	}
}

// The contact block's form posts through the intake page's own route: its token, honeypot and buckets apply.
func TestWebPagesContactForm(t *testing.T) {
	e := webPagesEnv(t)
	e.webOpen("beranda", "kontak")
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base }
	addr := "10.8.3.1"
	b := string(e.at(addr).must(200, "GET", "/p/kopi-senja", nil).Body)
	if !strings.Contains(b, `data-form="/p/kopi-senja/kontak"`) {
		t.Fatal("no form")
	}
	form := e.at(addr).must(200, "GET", "/p/kopi-senja/kontak/data", nil).JSON["form"].(string)
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	body := map[string]any{"visitor": map[string]any{"name": "Rina", "phone": "0812 3456 7890"}, "fields": map[string]any{"subjek": "harga", "pesan": "Ada paket kantor?"},
		"form": form, "website": ""}
	if r := e.at(addr).do("POST", "/p/kopi-senja/kontak/submit", body); r.Status != 201 {
		t.Fatalf("submit = %d %s", r.Status, r.Body)
	}
	if n := e.scalar(`select count(*) from r_prospek where nama = 'Rina'`); n != int64(1) {
		t.Fatalf("prospek = %v", n)
	}
	// the per-address create bucket of 0109 §5 is the intake page's: 5, then one every 30 s
	statuses := []int{}
	for i := 0; i < 6; i++ {
		body["fields"] = map[string]any{"subjek": "harga", "pesan": fmt.Sprintf("pesan %d", i)}
		statuses = append(statuses, e.at(addr).do("POST", "/p/kopi-senja/kontak/submit", body).Status)
	}
	if statuses[len(statuses)-1] != 429 {
		t.Fatalf("statuses = %v", statuses)
	}
}

// Site and module pages: the site's tentang replaces the module's; a change set writing a page is low risk while
// only the owner may share it, medium with other roles.
func TestWebPagesChangeSetRisk(t *testing.T) {
	e := webPagesEnv(t)
	c := e.at("10.8.4.1")
	e.webOpen("tentang")
	if b := string(c.must(200, "GET", "/p/kopi-senja/tentang", nil).Body); !strings.Contains(b, "Tentang kami") || strings.Contains(b, "Halaman bawaan modul") {
		t.Fatalf("site page does not replace the module's:\n%s", b)
	}
	head := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json\ntype: page\n"
	run := func(ops []any) map[string]any {
		t.Helper()
		cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Halaman web", "ops": ops}).JSON
		id := cs["id"].(string)
		e.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil)
		return e.must(200, "GET", "/api/v1/changesets/"+id, nil).JSON
	}
	patch := []any{map[string]any{"op": "add", "path": "/label", "value": map[string]any{"id": "Promo"}},
		map[string]any{"op": "add", "path": "/blocks", "value": []any{map[string]any{"type": "text", "markdown": map[string]any{"id": "Diskon 10%"}}}}}
	cs := run([]any{map[string]any{"op": "create", "path": "portal/promo.rk", "content": head}, map[string]any{"op": "patch", "path": "portal/promo.rk", "patch": patch}})
	id := cs["id"].(string)
	if cs["status"] != "validated" || cs["risk"] != "low" || get(cs, "layers", 0) != 4.0 {
		t.Fatalf("new page = %v", cs)
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/preview", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{})
	if ap := e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil).JSON; ap["status"] != "applied" {
		t.Fatalf("apply: %v", ap)
	}
	e.webOpen("promo")
	if b := string(c.must(200, "GET", "/p/kopi-senja/promo", nil).Body); !strings.Contains(b, "Diskon 10%") {
		t.Fatalf("applied page:\n%s", b)
	}
	// an edit stays low; adding a share role is medium; a broken block is invalid
	if ed := run([]any{map[string]any{"op": "patch", "path": "portal/promo.rk", "patch": []any{map[string]any{"op": "replace", "path": "/label", "value": map[string]any{"id": "Promo akhir tahun"}}}}}); ed["risk"] != "low" || ed["status"] != "validated" {
		t.Fatalf("edit = %v", ed)
	}
	if sh := run([]any{map[string]any{"op": "patch", "path": "portal/promo.rk", "patch": []any{map[string]any{"op": "add", "path": "/share", "value": []any{"kantor"}}}}}); sh["risk"] != "medium" {
		t.Fatalf("share = %v", sh["risk"])
	}
	bad := run([]any{map[string]any{"op": "patch", "path": "portal/promo.rk", "patch": []any{map[string]any{"op": "add", "path": "/blocks/-", "value": map[string]any{"type": "menu", "catalogue": "kontak"}}}}})
	if bad["status"] != "invalid" || !strings.Contains(fmt.Sprint(bad["validation"]), "web_page_ref") {
		t.Fatalf("bad block = %v", bad)
	}
}

func gunzip(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
