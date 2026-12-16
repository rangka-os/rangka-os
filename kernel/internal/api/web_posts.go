package api

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // DecodeConfig of uploaded pictures
	_ "image/png"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Posts and pictures of web pages (contract 0158 §4): members who may share a blog page write its posts; members who
// may share a web page, or propose change sets, upload pictures and preview a draft page.

const (
	webTitleMax    = 120
	webSummaryMax  = 300
	webBodyMax     = 50000
	webSlugMax     = 80
	webPostsPerBlg = 2000
	webMediaMax    = 1 << 20
	webMediaSide   = 4000
	webMediaPerOrg = 500
	webPreviewMax  = 256 << 10
)

var webSlugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// webSlugify is a title as a slug: lower-case ASCII letters and digits joined by "-", at most 80; "tulisan" when
// nothing is left.
func webSlugify(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	s := b.String()
	if len(s) > webSlugMax {
		s = strings.TrimRight(s[:webSlugMax], "-")
	}
	if s == "" {
		return "tulisan"
	}
	return s
}

// webBlog resolves a blog page a member may share; it writes the error and returns nil otherwise.
func (s *Server) webBlog(w http.ResponseWriter, c *caller, name string) *meta.Portal {
	p := s.Engine.Reg().Portal(name)
	if p == nil || p.Type != "page" || !p.Web.Blog {
		writeError(w, http.StatusNotFound, "web_page_unknown", "Halaman blog "+name+" tidak ada")
		return nil
	}
	if !canShare(c.actor, p) {
		writeError(w, http.StatusForbidden, "portal_share_forbidden", "Peran kamu tidak boleh menulis di blog ini.")
		return nil
	}
	return p
}

// webMediaGate: the owner, a member who may propose change sets, or a share role of any web page.
func (s *Server) webMediaGate(w http.ResponseWriter, c *caller) bool {
	if c.actor.Org != "" {
		if s.changesetsMeta(c.actor, c.p.Human())["propose"] == true {
			return true
		}
		reg := s.Engine.Reg()
		for _, n := range reg.PortalNames() {
			if p := reg.Portal(n); p.Type == "page" && canShare(c.actor, p) {
				return true
			}
		}
	}
	writeError(w, http.StatusForbidden, "portal_share_forbidden", "Peran kamu tidak boleh mengubah halaman web.")
	return false
}

// GET /api/v1/web/posts?page=: every post of a blog page, newest change first.
func (s *Server) webListPosts(w http.ResponseWriter, r *http.Request, c *caller) {
	p := s.webBlog(w, c, r.URL.Query().Get("page"))
	if p == nil {
		return
	}
	list, total, err := store.ListWebPosts(r.Context(), s.DB, store.WebPostFilter{Org: c.actor.Org, Page: p.Name, Limit: 200})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": s.webPostsOut(r, c.actor.Org, p, list), "total": total})
}

func (s *Server) webPostsOut(r *http.Request, org string, p *meta.Portal, list []store.WebPost) []any {
	out := make([]any, 0, len(list))
	for _, post := range list {
		out = append(out, s.webPostOut(r, org, p, post))
	}
	return out
}

// webPostOut is a post as members see it: the row, its address and its cover's address.
func (s *Server) webPostOut(r *http.Request, org string, p *meta.Portal, post store.WebPost) map[string]any {
	paths := webPaths{org}
	path := paths.post(p.Name, post.Slug)
	out := map[string]any{"id": post.ID, "page": post.Page, "slug": post.Slug, "title": post.Title, "summary": post.Summary, "body": post.Body,
		"category": post.Category, "cover": post.Cover, "status": post.Status, "published_at": portalTime(timeOrNil(post.PublishedAt)),
		"created_by": post.CreatedBy, "created_at": portalTime(post.CreatedAt), "updated_by": post.UpdatedBy, "updated_at": portalTime(post.UpdatedAt),
		"path": path, "url": s.publicBase(r) + path, "cover_url": ""}
	if meta.WebMediaRe.MatchString(post.Cover) {
		out["cover_url"] = paths.media(post.Cover)
	} else if meta.WebImageOK(post.Cover) {
		out["cover_url"] = post.Cover
	}
	return out
}

func timeOrNil[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// webPostInput applies the editable keys of body to post (title, slug, summary, body, category, cover, status). A
// key that is absent stays as it was. It returns the refusal to write, if any.
func webPostInput(p *meta.Portal, post *store.WebPost, body map[string]any, fresh bool) *portalErr {
	bad := func(code, key, msg string) *portalErr {
		return &portalErr{status: http.StatusBadRequest, code: code, key: key, msg: msg}
	}
	text := func(k string, max int, multiline bool) (string, bool, *portalErr) {
		v, has := body[k]
		if !has {
			return "", false, nil
		}
		s, ok := v.(string)
		if !ok {
			return "", false, bad("web_post_text", k, "Isian harus berupa teks.")
		}
		if !multiline {
			s = strings.TrimSpace(s)
		}
		if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max || strings.ContainsFunc(s, func(r rune) bool {
			return r < 0x20 && (!multiline || (r != '\n' && r != '\r' && r != '\t'))
		}) {
			return "", false, bad("web_post_text", k, fmt.Sprintf("Isian terlalu panjang atau berisi karakter yang tidak boleh (paling banyak %d karakter).", max))
		}
		return s, true, nil
	}
	if v, has, perr := text("title", webTitleMax, false); perr != nil {
		return perr
	} else if has {
		post.Title = v
	}
	if strings.TrimSpace(post.Title) == "" {
		return bad("web_post_title", "title", "Isi judul tulisan dulu.")
	}
	if v, has, perr := text("summary", webSummaryMax, false); perr != nil {
		return perr
	} else if has {
		post.Summary = v
	}
	if v, has, perr := text("body", webBodyMax, true); perr != nil {
		return perr
	} else if has {
		post.Body = v
	}
	if v, has, perr := text("category", 40, false); perr != nil {
		return perr
	} else if has {
		if v != "" && p.Web.Category(v) == nil {
			return bad("web_post_category", "category", "Kategori itu tidak ada di blog ini.")
		}
		post.Category = v
	}
	if v, has, perr := text("cover", 2048, false); perr != nil {
		return perr
	} else if has {
		if v != "" && !meta.WebImageOK(v) {
			return bad("web_image", "cover", "Gambar harus dipilih dari Gambar atau alamat https.")
		}
		post.Cover = v
	}
	if v, has, perr := text("slug", webSlugMax, false); perr != nil {
		return perr
	} else if has && v != post.Slug {
		if !webSlugRe.MatchString(v) {
			return bad("web_post_slug", "slug", "Alamat tulisan hanya huruf kecil, angka, dan tanda hubung, paling banyak 80.")
		}
		if !fresh && post.PublishedAt != nil {
			return &portalErr{status: http.StatusConflict, code: "web_post_slug_fixed", key: "slug", msg: "Alamat tulisan tidak bisa diubah setelah pernah terbit."}
		}
		post.Slug = v
	}
	if v, has := body["status"]; has {
		st, _ := v.(string)
		if st != "draft" && st != "published" {
			return bad("web_post_text", "status", "Status harus draft atau published.")
		}
		post.Status = st
	}
	return nil
}

// POST /api/v1/web/posts {page, title, slug?, summary?, body?, category?, cover?, status?}.
func (s *Server) webCreatePost(w http.ResponseWriter, r *http.Request, c *caller) {
	r.Body = http.MaxBytesReader(w, r.Body, webPreviewMax)
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	name, _ := body["page"].(string)
	p := s.webBlog(w, c, name)
	if p == nil {
		return
	}
	ctx := r.Context()
	if n, err := store.CountWebPosts(ctx, s.DB, c.actor.Org, p.Name); err != nil {
		fail(w, err)
		return
	} else if n >= webPostsPerBlg {
		writeError(w, http.StatusConflict, "web_posts_full", fmt.Sprintf("Blog ini sudah punya %d tulisan, batas paling banyak.", webPostsPerBlg))
		return
	}
	id, err := store.NewWebID("wp_")
	if err != nil {
		fail(w, err)
		return
	}
	now := s.Engine.Now().UTC()
	post := store.WebPost{ID: id, Org: c.actor.Org, Page: p.Name, Status: "draft", CreatedBy: c.actor.ID, CreatedAt: now, UpdatedBy: c.actor.ID, UpdatedAt: now}
	if perr := webPostInput(p, &post, body, true); perr != nil {
		perr.write(w, s)
		return
	}
	_, given := body["slug"]
	if !given {
		post.Slug = webSlugify(post.Title)
	}
	if post.Status == "published" {
		post.PublishedAt = &now
	}
	for try := 2; ; try++ {
		err = store.SaveWebPost(ctx, s.DB, post, true)
		if !errors.Is(err, store.ErrWebSlugTaken) || given || try > 50 {
			break
		}
		base := webSlugify(post.Title)
		suffix := fmt.Sprintf("-%d", try)
		if len(base)+len(suffix) > webSlugMax {
			base = strings.TrimRight(base[:webSlugMax-len(suffix)], "-")
		}
		post.Slug = base + suffix
	}
	if errors.Is(err, store.ErrWebSlugTaken) {
		writeError(w, http.StatusConflict, "web_post_slug_taken", "Alamat tulisan itu sudah dipakai tulisan lain.")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	s.webPostAudit(r, c, "web.post.create", post)
	if post.Status == "published" {
		s.webPostAudit(r, c, "web.post.publish", post)
	}
	writeJSON(w, http.StatusCreated, s.webPostOut(r, c.actor.Org, p, post))
}

func (s *Server) webPostAudit(r *http.Request, c *caller, kind string, post store.WebPost) {
	if err := store.Audit(r.Context(), s.DB, c.actor.Org, c.actor.ID, kind, "web_post/"+post.ID, post.Title,
		map[string]any{"page": post.Page, "slug": post.Slug, "status": post.Status}); err != nil {
		s.logf("web: audit %s %s: %v", kind, post.ID, err)
	}
}

// webPostFor loads {id} for a member who may share its page.
func (s *Server) webPostFor(w http.ResponseWriter, r *http.Request, c *caller) (*meta.Portal, store.WebPost, bool) {
	post, err := store.GetWebPost(r.Context(), s.DB, c.actor.Org, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "Tulisan tidak ditemukan")
		return nil, post, false
	} else if err != nil {
		fail(w, err)
		return nil, post, false
	}
	p := s.webBlog(w, c, post.Page)
	return p, post, p != nil
}

// GET /api/v1/web/posts/{id}.
func (s *Server) webGetPost(w http.ResponseWriter, r *http.Request, c *caller) {
	if p, post, ok := s.webPostFor(w, r, c); ok {
		writeJSON(w, http.StatusOK, s.webPostOut(r, c.actor.Org, p, post))
	}
}

// PATCH /api/v1/web/posts/{id}: the keys given; status published sets published_at the first time.
func (s *Server) webPatchPost(w http.ResponseWriter, r *http.Request, c *caller) {
	r.Body = http.MaxBytesReader(w, r.Body, webPreviewMax)
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	p, post, ok := s.webPostFor(w, r, c)
	if !ok {
		return
	}
	was := post.Status
	if perr := webPostInput(p, &post, body, false); perr != nil {
		perr.write(w, s)
		return
	}
	now := s.Engine.Now().UTC()
	if post.Status == "published" && post.PublishedAt == nil {
		post.PublishedAt = &now
	}
	post.UpdatedBy, post.UpdatedAt = c.actor.ID, now
	err := store.SaveWebPost(r.Context(), s.DB, post, false)
	switch {
	case errors.Is(err, store.ErrWebSlugTaken):
		writeError(w, http.StatusConflict, "web_post_slug_taken", "Alamat tulisan itu sudah dipakai tulisan lain.")
		return
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Tulisan tidak ditemukan")
		return
	case err != nil:
		fail(w, err)
		return
	}
	s.webPostAudit(r, c, "web.post.update", post)
	switch {
	case was != "published" && post.Status == "published":
		s.webPostAudit(r, c, "web.post.publish", post)
	case was == "published" && post.Status != "published":
		s.webPostAudit(r, c, "web.post.unpublish", post)
	}
	writeJSON(w, http.StatusOK, s.webPostOut(r, c.actor.Org, p, post))
}

// DELETE /api/v1/web/posts/{id}.
func (s *Server) webDeletePost(w http.ResponseWriter, r *http.Request, c *caller) {
	_, post, ok := s.webPostFor(w, r, c)
	if !ok {
		return
	}
	if err := store.DeleteWebPost(r.Context(), s.DB, c.actor.Org, post.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		fail(w, err)
		return
	}
	s.webPostAudit(r, c, "web.post.delete", post)
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/v1/web/media: the org's pictures, newest first.
func (s *Server) webListMedia(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webMediaGate(w, c) {
		return
	}
	list, err := store.ListWebMedia(r.Context(), s.DB, c.actor.Org, webMediaPerOrg)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]any, 0, len(list))
	for _, m := range list {
		out = append(out, webMediaOut(c.actor.Org, m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func webMediaOut(org string, m store.WebMedia) map[string]any {
	return map[string]any{"id": m.ID, "url": webPaths{org}.media(m.ID), "content_type": m.ContentType, "size": m.Size, "width": m.Width,
		"height": m.Height, "created_by": m.CreatedBy, "created_at": portalTime(m.CreatedAt)}
}

// webImageSize sniffs a picture: its type (JPEG, PNG or WebP, by its bytes) and size; ok is false for anything else.
func webImageSize(b []byte) (ct string, w, h int, ok bool) {
	ct = http.DetectContentType(b)
	switch ct {
	case "image/jpeg", "image/png":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			return ct, 0, 0, false
		}
		return ct, cfg.Width, cfg.Height, cfg.Width > 0 && cfg.Height > 0
	case "image/webp":
		w, h, ok = webpSize(b)
		return ct, w, h, ok
	}
	return ct, 0, 0, false
}

// webpSize reads the canvas size of a WebP file (RIFF, then a VP8, VP8L or VP8X chunk).
func webpSize(b []byte) (int, int, bool) {
	if len(b) < 30 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0, false
	}
	switch string(b[12:16]) {
	case "VP8 ":
		if b[23] != 0x9d || b[24] != 0x01 || b[25] != 0x2a {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff)
		return w, h, w > 0 && h > 0
	case "VP8L":
		if b[20] != 0x2f {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(b[21:25])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, true
	case "VP8X":
		w := int(uint32(b[24])|uint32(b[25])<<8|uint32(b[26])<<16) + 1
		h := int(uint32(b[27])|uint32(b[28])<<8|uint32(b[29])<<16) + 1
		return w, h, true
	}
	return 0, 0, false
}

// POST /api/v1/web/media (multipart file): one picture, at most 1 MB and 4000 px a side, 500 per org.
func (s *Server) webUploadMedia(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webMediaGate(w, c) {
		return
	}
	tooLarge := func() {
		writeError(w, http.StatusRequestEntityTooLarge, "web_media_too_large", "Gambar paling besar 1 MB. Perkecil dulu, atau pilih lewat aplikasi supaya diperkecil otomatis.")
	}
	r.Body = http.MaxBytesReader(w, r.Body, webMediaMax+64<<10)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_upload", "Pilih gambar untuk diunggah")
		return
	}
	var data []byte
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if isTooLarge(err) {
				tooLarge()
			} else {
				writeError(w, http.StatusBadRequest, "bad_upload", "Pilih gambar untuk diunggah")
			}
			return
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		data, err = io.ReadAll(io.LimitReader(part, webMediaMax+1))
		part.Close()
		if err != nil {
			if isTooLarge(err) {
				tooLarge()
			} else {
				writeError(w, http.StatusBadRequest, "bad_upload", "Pilih gambar untuk diunggah")
			}
			return
		}
		break
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "bad_upload", "Pilih gambar untuk diunggah")
		return
	}
	if len(data) > webMediaMax {
		tooLarge()
		return
	}
	ct, width, height, ok := webImageSize(data)
	if !ok {
		writeError(w, http.StatusUnsupportedMediaType, "web_media_type", "Hanya gambar JPG, PNG, atau WebP.")
		return
	}
	if width > webMediaSide || height > webMediaSide {
		writeError(w, http.StatusRequestEntityTooLarge, "web_media_too_large", fmt.Sprintf("Gambar paling besar %d piksel per sisi.", webMediaSide))
		return
	}
	ctx := r.Context()
	if n, err := store.CountWebMedia(ctx, s.DB, c.actor.Org); err != nil {
		fail(w, err)
		return
	} else if n >= webMediaPerOrg {
		writeError(w, http.StatusConflict, "web_media_full", fmt.Sprintf("Sudah ada %d gambar. Hapus gambar yang tidak dipakai dulu.", webMediaPerOrg))
		return
	}
	id, err := store.NewWebID("wm_")
	if err != nil {
		fail(w, err)
		return
	}
	m := store.WebMedia{ID: id, Org: c.actor.Org, ContentType: ct, Size: int64(len(data)), Width: int64(width), Height: int64(height),
		CreatedBy: c.actor.ID, CreatedAt: s.Engine.Now().UTC(), Data: data}
	if err := store.InsertWebMedia(ctx, s.DB, m); err != nil {
		fail(w, err)
		return
	}
	if err := store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "web.media.upload", "web_media/"+id, ct,
		map[string]any{"size": m.Size, "width": width, "height": height}); err != nil {
		s.logf("web: audit upload %s: %v", id, err)
	}
	writeJSON(w, http.StatusCreated, webMediaOut(c.actor.Org, m))
}

// DELETE /api/v1/web/media/{id}. A page or post that still names it shows no picture there.
func (s *Server) webDeleteMedia(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webMediaGate(w, c) {
		return
	}
	id := r.PathValue("id")
	err := store.DeleteWebMedia(r.Context(), s.DB, c.actor.Org, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "Gambar tidak ditemukan")
		return
	} else if err != nil {
		fail(w, err)
		return
	}
	if err := store.Audit(r.Context(), s.DB, c.actor.Org, c.actor.ID, "web.media.delete", "web_media/"+id, id, nil); err != nil {
		s.logf("web: audit delete %s: %v", id, err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/web/preview {name?, page, post?}: the page file as JSON (or a post of a blog page) rendered as it
// would be, for the caller's org, without saving anything. A draft the validators would refuse answers 422.
func (s *Server) webPreview(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.webMediaGate(w, c) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, webPreviewMax)
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	reg := s.Engine.Reg()
	name, _ := body["name"].(string)
	raw := meta.AsMap(body["page"])
	var p *meta.Portal
	if raw != nil {
		raw["type"] = "page"
		if problem := meta.CheckWebDraft(reg, raw); problem != "" {
			writeError(w, http.StatusUnprocessableEntity, "web_preview", problem)
			return
		}
		p = meta.WebDraft(name, raw)
	} else if q := reg.Portal(name); q != nil && q.Type == "page" {
		p = q
	} else {
		writeError(w, http.StatusNotFound, "web_page_unknown", "Halaman web "+name+" tidak ada")
		return
	}
	ctx := pg.WithOrg(r.Context(), c.actor.Org)
	site, err := s.newWebSite(ctx, r, c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	site.preview, site.actor = true, engine.Actor{Org: c.actor.Org, ID: c.actor.ID, Roles: c.actor.Roles, Human: c.actor.Human}
	var doc webDoc
	if pm := meta.AsMap(body["post"]); pm != nil {
		post := store.WebPost{Org: c.actor.Org, Page: p.Name, Slug: "pratinjau", Status: "draft", CreatedAt: s.Engine.Now(), UpdatedAt: s.Engine.Now()}
		if !p.Web.Blog {
			writeError(w, http.StatusNotFound, "web_page_unknown", "Halaman "+p.Name+" bukan blog")
			return
		}
		if perr := webPostInput(p, &post, pm, true); perr != nil {
			perr.write(w, s)
			return
		}
		now := s.Engine.Now()
		post.PublishedAt = &now
		doc, err = s.webPostDoc(ctx, site, p, post)
	} else {
		doc, _, err = s.webPageDoc(ctx, site, p, p.Web.Home, "", "")
	}
	if err != nil {
		fail(w, err)
		return
	}
	doc.Index, doc.Canonical = false, ""
	b := renderWebDoc(doc)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("X-Content-Type-Options", "nosniff")
	// shown in a sandboxed frame of the app: no script runs, so the form and the map stay still
	h.Set("Content-Security-Policy", strings.Replace(webCSP, "script-src 'self'", "script-src 'none'", 1)+"; sandbox")
	w.WriteHeader(http.StatusOK)
	w.Write(b)
}

// webListItem adds what Halaman publik shows of a web page to its GET /api/v1/portal item: home, and a blog's
// categories ({value, label}) or null.
func webListItem(p *meta.Portal, item map[string]any) {
	item["home"] = p.Web.Home
	item["blog"] = nil
	if p.Web.Blog {
		cats := []any{}
		for _, c := range p.Web.Categories {
			cats = append(cats, map[string]any{"value": c.Value, "label": c.Label.Text()})
		}
		item["blog"] = map[string]any{"categories": cats, "per_page": p.Web.PerPage}
	}
}
