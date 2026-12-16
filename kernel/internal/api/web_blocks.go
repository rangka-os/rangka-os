package api

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/maps"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The blocks of a web page (contract 0158 §3). Each writes its own section; values go through esc, Markdown through
// webMarkdown, pictures through webImageURL and links through webHref or a page path.

// webBlocksOut is a page's rendered blocks and what the document needs from them.
type webBlocksOut struct {
	html       string
	script     bool   // a contact form or a map: /portal/web.js
	h1         bool   // a hero wrote the page's h1
	firstImage string // the first hero picture (og:image when the page names none)
	firstText  string // the first line of the first text block (description when the page names none)
}

func (s *Server) webBlocks(ctx context.Context, site *webSite, p *meta.Portal, known map[string][2]int64) (webBlocksOut, error) {
	var out webBlocksOut
	var b strings.Builder
	for i, blk := range p.Web.Blocks {
		t := meta.Str(blk, "type")
		var err error
		switch t {
		case "hero":
			s.webHero(&b, site, blk, known, &out, i)
		case "text":
			md := meta.WebLabel(blk, "markdown").Text()
			if out.firstText == "" {
				out.firstText = webFirstLine(md)
			}
			b.WriteString(`<section class="b txt"><div class="w md">` + webMarkdown(md) + `</div></section>`)
		case "gallery":
			webGallery(&b, site, blk, known)
		case "menu":
			err = s.webMenu(ctx, &b, site, blk)
		case "map":
			s.webMap(&b, blk)
			out.script = true
		case "contact":
			var form bool
			form, err = s.webContact(ctx, &b, site, blk)
			out.script = out.script || form
		case "posts":
			err = s.webPostsBlock(ctx, &b, site, blk)
		}
		if err != nil {
			return out, fmt.Errorf("block %d (%s): %w", i, t, err)
		}
	}
	out.html = b.String()
	return out, nil
}

// webHeading is a block's title as h2, or def when it has none ("" writes nothing).
func webHeading(blk map[string]any, def string) string {
	t := meta.WebLabel(blk, "title").Text()
	if t == "" {
		t = def
	}
	if t == "" {
		return ""
	}
	return `<h2>` + esc(t) + `</h2>`
}

func (s *Server) webHero(b *strings.Builder, site *webSite, blk map[string]any, known map[string][2]int64, out *webBlocksOut, i int) {
	tag := "h2"
	if !out.h1 {
		tag, out.h1 = "h1", true
	}
	b.WriteString(`<section class="b hero"><div class="w"><div><` + tag + `>` + esc(meta.WebLabel(blk, "title").Text()) + `</` + tag + `>`)
	if t := meta.WebLabel(blk, "text").Text(); t != "" {
		b.WriteString(`<p>` + esc(t) + `</p>`)
	}
	if btn := meta.AsMap(blk["button"]); btn != nil {
		label := meta.WebLabel(btn, "label").Text()
		href := ""
		if pn := meta.Str(btn, "page"); pn != "" {
			if q := s.Engine.Reg().Portal(pn); q != nil && q.Type == "page" {
				href = site.pageHref(s.Engine.Reg(), pn)
			}
		} else {
			href = webHref(meta.Str(btn, "href"))
		}
		if href != "" && label != "" {
			rel := ""
			if strings.HasPrefix(href, "http") {
				rel = ` rel="noopener"`
			}
			b.WriteString(`<a class="btn" href="` + esc(href) + `"` + rel + `>` + esc(label) + `</a>`)
		}
	}
	b.WriteString(`</div>`)
	if img := webImageURL(site.paths, meta.Str(blk, "image"), known); img != "" {
		load := ` fetchpriority="high"`
		if i > 0 {
			load = ` loading="lazy"`
		}
		b.WriteString(`<img class="pic" src="` + esc(img) + `" alt="" width="1280" height="720" decoding="async"` + load + `>`)
		if out.firstImage == "" {
			out.firstImage = img
		}
	}
	b.WriteString(`</div></section>`)
}

func webGallery(b *strings.Builder, site *webSite, blk map[string]any, known map[string][2]int64) {
	b.WriteString(`<section class="b"><div class="w">` + webHeading(blk, "") + `<ul class="gal">`)
	for _, x := range meta.AsList(blk["images"]) {
		im := meta.AsMap(x)
		src := webImageURL(site.paths, meta.Str(im, "src"), known)
		if src == "" {
			continue
		}
		b.WriteString(`<li><img src="` + esc(src) + `" alt="` + esc(meta.WebLabel(im, "alt").Text()) + `" loading="lazy" decoding="async" width="600" height="600"></li>`)
	}
	b.WriteString(`</ul></div></section>`)
}

// webMenu shows a catalogue's menu exactly as the catalogue reads it (contract 0109 §3), read as the catalogue's own
// open link (a member in a preview). A catalogue or anchor not switched on shows no rows.
func (s *Server) webMenu(ctx context.Context, b *strings.Builder, site *webSite, blk map[string]any) error {
	reg := s.Engine.Reg()
	cat := reg.Portal(meta.Str(blk, "catalogue"))
	if cat == nil || cat.Type != "catalogue" {
		return nil
	}
	seg := ""
	if cat.Anchored() {
		seg = "@" + meta.Str(blk, "at")
	}
	var hit *portalHit
	open := false
	if h, status, err := s.portalResolveOpen(site.request, cat, site.org, seg); err != nil {
		return err
	} else if status == 200 {
		hit, open = h, true
	}
	if hit == nil && site.preview {
		hit = &portalHit{org: site.org, page: cat, actor: site.actor}
	}
	b.WriteString(`<section class="b menu" id="menu"><div class="w">` + webHeading(blk, cat.Label.Text()))
	if hit == nil {
		b.WriteString(`<p>Menu belum tersedia.</p></div></section>`)
		return nil
	}
	menu, err := s.portalMenu(ctx, hit)
	if err != nil {
		return err
	}
	limit := meta.WebInt(blk, "limit", 1, meta.WebMenuMax, meta.WebMenuLimit)
	if len(menu) > limit {
		menu = menu[:limit]
	}
	// groups in the order they first appear (the menu is sorted by title), rows without a group first
	var order []string
	groups := map[string][]map[string]any{}
	for _, x := range menu {
		it := x.(map[string]any)
		g := ""
		if v := it["group"]; v != nil && v != "" {
			g = fmt.Sprint(v)
		}
		if _, seen := groups[g]; !seen {
			order = append(order, g)
		}
		groups[g] = append(groups[g], it)
	}
	if len(order) > 1 && order[0] != "" {
		for i, g := range order {
			if g == "" { // the rows without a group come first
				copy(order[1:i+1], order[:i])
				order[0] = ""
				break
			}
		}
	}
	for _, g := range order {
		if g != "" {
			b.WriteString(`<h3 class="grp">` + esc(g) + `</h3>`)
		}
		b.WriteString(`<ul class="items">`)
		for _, it := range groups[g] {
			b.WriteString(`<li><div><b>` + esc(fmt.Sprint(it["title"])) + `</b>`)
			if d, _ := it["description"].(string); d != "" {
				b.WriteString(`<p>` + esc(d) + `</p>`)
			}
			b.WriteString(`</div>`)
			if it["sold_out"] == true {
				b.WriteString(`<span class="out">Habis</span>`)
			} else {
				b.WriteString(`<span class="price">` + esc(webMoney(it["price"], site.currency)) + `</span>`)
			}
			b.WriteString(`</li>`)
		}
		b.WriteString(`</ul>`)
	}
	if len(menu) == 0 {
		b.WriteString(`<p>Menu belum tersedia.</p>`)
	}
	if open {
		path := site.paths.page(cat.Name)
		if cat.Anchored() {
			path += "/@" + meta.Str(blk, "at")
		}
		b.WriteString(`<p class="more"><a class="btn" href="` + esc(path) + `">Pesan sekarang</a></p>`)
	}
	b.WriteString(`</div></section>`)
	return nil
}

// webMap writes the address, an OpenStreetMap link and a box web.js fills with the map when the visitor asks for it.
func (s *Server) webMap(b *strings.Builder, blk map[string]any) {
	lat, _ := meta.WebFloat(blk, "lat")
	lng, _ := meta.WebFloat(blk, "lng")
	zoom := meta.WebInt(blk, "zoom", 3, 19, meta.WebMapZoom)
	label := meta.WebLabel(blk, "label").Text()
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 6, 64) }
	tiles := maps.FromSystem(s.Engine.Reg().SystemConfig("maps"))
	b.WriteString(`<section class="b map" id="peta"><div class="w">` + webHeading(map[string]any{"title": blk["label"]}, "Lokasi"))
	if a := meta.WebLabel(blk, "address").Text(); a != "" {
		b.WriteString(`<p>` + esc(a) + `</p>`)
	}
	if tiles.Enabled {
		b.WriteString(`<div class="mapbox" data-lat="` + f(lat) + `" data-lng="` + f(lng) + `" data-zoom="` + strconv.Itoa(zoom) + `" data-tiles="` +
			esc(tiles.Tiles.URL) + `" data-attr="` + esc(tiles.Tiles.Attribution) + `" data-sub="` + esc(strings.Join(tiles.Tiles.Subdomains, "")) +
			`" data-max="` + strconv.Itoa(tiles.Tiles.MaxZoom) + `" data-label="` + esc(label) + `"><button type="button" class="btn2">Tampilkan peta</button></div>`)
	}
	osm := fmt.Sprintf("https://www.openstreetmap.org/?mlat=%s&mlon=%s#map=%d/%s/%s", f(lat), f(lng), zoom, f(lat), f(lng))
	b.WriteString(`<p><a class="lnk" href="` + esc(osm) + `" rel="noopener" target="_blank">Buka di peta</a></p></div></section>`)
}

// webContact writes a contact block; it reports whether it wrote the intake form (which needs web.js).
func (s *Server) webContact(ctx context.Context, b *strings.Builder, site *webSite, blk map[string]any) (bool, error) {
	b.WriteString(`<section class="b contact" id="kontak"><div class="w">` + webHeading(blk, "Hubungi kami") + `<div class="cgrid"><div>`)
	var items []string
	if d := meta.WebPhoneDigits(meta.Str(blk, "whatsapp")); d != "" {
		items = append(items, `<li><a class="btn" href="https://wa.me/`+d+`" rel="noopener">Chat WhatsApp</a></li>`)
	}
	if raw := meta.Str(blk, "phone"); raw != "" {
		if d := meta.WebPhoneDigits(raw); d != "" {
			items = append(items, `<li><span class="k">Telepon</span><a class="lnk" href="tel:+`+d+`">`+esc(raw)+`</a></li>`)
		}
	}
	if e := meta.Str(blk, "email"); e != "" && meta.WebEmailOK(e) {
		items = append(items, `<li><span class="k">Email</span><a class="lnk" href="mailto:`+esc(url.PathEscape(e))+`">`+esc(e)+`</a></li>`)
	}
	if a := meta.WebLabel(blk, "address").Text(); a != "" {
		items = append(items, `<li><span class="k">Alamat</span>`+esc(a)+`</li>`)
	}
	if len(items) > 0 {
		b.WriteString(`<ul class="clist">` + strings.Join(items, "") + `</ul>`)
	}
	if hours := meta.AsMap(blk["hours"]); hours != nil {
		today := (int(s.Engine.Now().In(site.loc).Weekday()) + 6) % 7
		b.WriteString(`<h3>Jam buka</h3><table class="hours"><tbody>`)
		for i, row := range webHoursRows(hours) {
			cls := ""
			if i == today && !site.preview {
				cls = ` class="today"`
			}
			b.WriteString(`<tr` + cls + `><th scope="row">` + row[0] + `</th><td>` + esc(row[1]) + `</td></tr>`)
		}
		b.WriteString(`</tbody></table>`)
	}
	b.WriteString(`</div>`)
	form, err := s.webContactForm(ctx, b, site, meta.Str(blk, "form"))
	b.WriteString(`</div></div></section>`)
	return form, err
}

// webContactForm writes the intake page's form when its address is on (every one in a preview), the page is not
// anchored and it does not require attachments; otherwise a link to the form when it is on.
func (s *Server) webContactForm(ctx context.Context, b *strings.Builder, site *webSite, name string) (bool, error) {
	reg := s.Engine.Reg()
	q := reg.Portal(name)
	if q == nil || q.Type != "intake" || q.Anchored() {
		return false, nil
	}
	_, on := site.on[name]
	if !on && !site.preview {
		return false, nil
	}
	action := site.paths.page(name)
	if s.portalAttachOn(q) && q.Attach.Required {
		b.WriteString(`<div><p><a class="btn" href="` + esc(action) + `">` + esc(q.Label.Text()) + `</a></p></div>`)
		return false, nil
	}
	m := reg.Model(q.Model)
	if m == nil {
		return false, nil
	}
	b.WriteString(`<form class="cform" data-form="` + esc(action) + `" novalidate><h3>` + esc(q.Label.Text()) + `</h3>`)
	if t := q.Intro.Text(); t != "" {
		b.WriteString(`<p>` + esc(t) + `</p>`)
	}
	id := 0
	field := func(nameAttr, label, typ string, required, personal bool, options []meta.Option, visitor bool) {
		id++
		fid := "f" + strconv.Itoa(id)
		req, mark := "", ""
		if required {
			req = ` required aria-required="true"`
		}
		if personal {
			mark = `<span class="pd">Data pribadi</span>`
		}
		data := ` data-type="` + esc(typ) + `"`
		if visitor {
			data += ` data-visitor="1"`
		}
		star := ""
		if !required {
			star = ` <span class="pd">(boleh kosong)</span>`
		}
		if typ == "check" {
			b.WriteString(`<label class="chk" for="` + fid + `"><input type="checkbox" id="` + fid + `" name="` + esc(nameAttr) + `"` + data + req + `>` + esc(label) + mark + `</label><p class="err" hidden></p>`)
			return
		}
		b.WriteString(`<label for="` + fid + `">` + esc(label) + star + mark + `</label>`)
		switch {
		case typ == "select":
			b.WriteString(`<select id="` + fid + `" name="` + esc(nameAttr) + `"` + data + req + `><option value="">Pilih</option>`)
			for _, o := range options {
				b.WriteString(`<option value="` + esc(o.Value) + `">` + esc(o.Label.Text()) + `</option>`)
			}
			b.WriteString(`</select>`)
		case typ == "text":
			b.WriteString(`<textarea id="` + fid + `" name="` + esc(nameAttr) + `" maxlength="1000"` + data + req + `></textarea>`)
		default:
			b.WriteString(`<input id="` + fid + `" name="` + esc(nameAttr) + `"` + webInputAttrs(typ, nameAttr) + data + req + `>`)
		}
		b.WriteString(`<p class="err" hidden></p>`)
	}
	vis := []struct {
		key, label, typ string
		k               meta.PortalVisitorKey
	}{{"name", "Nama", "data", q.Visitor.Name}, {"phone", "Nomor WhatsApp atau telepon", "phone", q.Visitor.Phone}, {"email", "Email", "email", q.Visitor.Email}}
	for _, v := range vis {
		if v.k.Field == "" {
			continue
		}
		f := m.Field(v.k.Field)
		field("v_"+v.key, v.label, v.typ, v.k.Required, f != nil && f.IsPersonal(), nil, true)
	}
	for _, in := range q.Inputs {
		f := portalIntakeShown(m, in.Field)
		if f == nil {
			continue
		}
		field(f.Name, fieldLabel(f), f.Type, portalIntakeRequired(in, f), f.IsPersonal(), f.Options, false)
	}
	if c := q.Consent.Text(); c != "" {
		id++
		b.WriteString(`<label class="chk" for="f` + strconv.Itoa(id) + `"><input type="checkbox" id="f` + strconv.Itoa(id) + `" name="consent" required aria-required="true">` + esc(c) + `</label><p class="err" hidden></p>`)
	}
	b.WriteString(`<div class="hp" aria-hidden="true"><label for="hp-web">Jangan diisi</label><input id="hp-web" name="website" tabindex="-1" autocomplete="off"></div>`)
	disabled := ""
	if site.preview {
		disabled = ` disabled`
	}
	b.WriteString(`<button type="submit" class="btn"` + disabled + `>Kirim</button><p class="msg" role="status" aria-live="polite"></p>`)
	b.WriteString(`<noscript><p><a class="lnk" href="` + esc(action) + `">Buka formulir di halaman sendiri</a></p></noscript></form>`)
	return true, nil
}

// webInputAttrs is the type, keyboard and autocomplete of a form input of a field type.
func webInputAttrs(typ, name string) string {
	switch typ {
	case "date":
		return ` type="date"`
	case "datetime":
		return ` type="datetime-local"`
	case "time":
		return ` type="time"`
	case "phone":
		return ` type="tel" inputmode="tel" autocomplete="tel"`
	case "email":
		return ` type="email" inputmode="email" autocomplete="email" maxlength="254"`
	case "url":
		return ` type="url" inputmode="url" maxlength="1000"`
	case "int", "float", "currency", "percent", "rating", "duration":
		return ` type="text" inputmode="decimal" autocomplete="off"`
	}
	if name == "v_name" {
		return ` type="text" autocomplete="name" maxlength="60"`
	}
	return ` type="text" autocomplete="off" maxlength="1000"`
}

// webPostsBlock lists the newest published posts of a blog page.
func (s *Server) webPostsBlock(ctx context.Context, b *strings.Builder, site *webSite, blk map[string]any) error {
	reg := s.Engine.Reg()
	blog := reg.Portal(meta.Str(blk, "blog"))
	if blog == nil || blog.Type != "page" || !blog.Web.Blog {
		return nil
	}
	if _, on := site.on[blog.Name]; !on && !site.preview {
		return nil
	}
	limit := min(meta.WebInt(blk, "limit", 1, meta.WebMenuMax, meta.WebPostsLimit), meta.WebPostsMax)
	list, _, err := store.ListWebPosts(ctx, s.DB, store.WebPostFilter{Org: site.org, Page: blog.Name, Category: meta.Str(blk, "category"), Published: true, Limit: limit})
	if err != nil || len(list) == 0 {
		return err
	}
	covers, err := store.WebMediaSizes(ctx, s.DB, site.org, webMediaIDs(nil, list))
	if err != nil {
		return err
	}
	b.WriteString(`<section class="b posts"><div class="w">` + webHeading(blk, blog.Label.Text()) + webPostList(site, blog, list, covers, "h3"))
	b.WriteString(`<p class="more"><a class="lnk" href="` + esc(site.pageHref(reg, blog.Name)) + `">Lihat semua tulisan</a></p></div></section>`)
	return nil
}
