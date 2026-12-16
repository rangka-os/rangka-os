package api

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Open links (contract 0109 §1): a member switches a public address on for an open page, or for one of its anchors;
// a visitor opens it without signing in. The address is a row of rk_portal_links with kind 'open' and no token.

const portalSlugMax = 40

// portalSlugRe is a slug: lower-case letters and digits, joined by single hyphens.
var portalSlugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// portalSlugify turns a title into a slug: lower-case, every run of characters outside a-z and 0-9 one "-",
// trimmed, cut to 40; "alamat" when nothing is left.
func portalSlugify(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		} else {
			dash = true
		}
	}
	s := b.String()
	if len(s) > portalSlugMax {
		s = strings.TrimRight(s[:portalSlugMax], "-")
	}
	if s == "" {
		return "alamat"
	}
	return s
}

// portalFreeSlug is base, else base-2, base-3 … : the first slug no open row of the page holds, closed rows
// included, so an address that was once handed out never points at another record.
func (s *Server) portalFreeSlug(ctx context.Context, org, page, base string) (string, error) {
	for n := 1; n < 10000; n++ {
		cand := base
		if n > 1 {
			suffix := fmt.Sprintf("-%d", n)
			head := base
			if len(head)+len(suffix) > portalSlugMax {
				head = strings.TrimRight(head[:portalSlugMax-len(suffix)], "-")
			}
			cand = head + suffix
		}
		res, err := s.DB.Query(ctx, `select 1 from rk_portal_links where org_id = $1 and page = $2 and kind = 'open' and slug = $3`, org, page, cand)
		if err != nil {
			return "", err
		}
		if len(res.Rows) == 0 {
			return cand, nil
		}
	}
	return "", errors.New("portal: no free slug")
}

// openSharePage resolves {page} for a member who may share it; the page must be an open one.
func (s *Server) openSharePage(w http.ResponseWriter, r *http.Request, c *caller) *meta.Portal {
	p := s.Engine.Reg().Portal(r.PathValue("page"))
	if p == nil {
		writeError(w, http.StatusNotFound, "portal_page_unknown", "Halaman pelanggan "+r.PathValue("page")+" tidak ada")
		return nil
	}
	if !canShare(c.actor, p) {
		writeError(w, http.StatusForbidden, "portal_share_forbidden", "Peran Anda tidak boleh membagikan tautan pelanggan untuk halaman ini.")
		return nil
	}
	if !p.Open() {
		writeError(w, http.StatusConflict, "portal_token_only", "Halaman ini dibagikan lewat tautan per dokumen, bukan alamat publik.")
		return nil
	}
	return p
}

// portalOpenTitle is the title an anchor shows (its title field, else its name); the page's label when unanchored.
func (s *Server) portalOpenTitle(ctx context.Context, a engine.Actor, p *meta.Portal, record string) string {
	if !p.Anchored() {
		return p.Label.Text()
	}
	rec, err := s.Engine.Get(ctx, a, p.AnchorModel, record)
	if err != nil {
		return record
	}
	return portalAnchorTitle(s.Engine.Reg(), p, rec, record)
}

func portalAnchorTitle(reg *meta.Registry, p *meta.Portal, rec store.Record, fallback string) string {
	if am := reg.Model(p.AnchorModel); am != nil {
		if f := portalShown(am, p.AnchorTitle); f != nil {
			if t, _ := rec[f.Name].(string); t != "" {
				return t
			}
		}
	}
	return fallback
}

func portalTime(v any) any {
	if t, ok := v.(time.Time); ok {
		return t.UTC().Format(time.RFC3339)
	}
	return nil
}

// portalOpenItem is the member's view of one open row (row: id, org_id, slug, record, title, views, last_view_at,
// closed_at): its address, a QR of the address and its counters.
func (s *Server) portalOpenItem(r *http.Request, p *meta.Portal, row map[string]any) map[string]any {
	slug := fmt.Sprint(row["slug"])
	path := s.portalLinkPath(fmt.Sprint(row["org_id"]), p.Name, slug)
	url := s.publicBase(r) + path
	views := row["views"]
	if views == nil {
		views = 0
	}
	return map[string]any{"id": row["id"], "kind": "open", "slug": slug, "record": row["record"], "title": row["title"], "url": url, "path": path,
		"qr": string(docprint.QR(url)), "views": views, "last_view_at": portalTime(row["last_view_at"]), "closed_at": portalTime(row["closed_at"])}
}

const portalOpenCols = `id, org_id, slug, record, views, last_view_at, closed_at`

// POST /api/v1/portal/{page}/open {record?, slug?}: switch an address on (201), or back on (200).
func (s *Server) openPortalLink(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	p := s.openSharePage(w, r, c)
	if p == nil {
		return
	}
	record, _ := body["record"].(string)
	slug, hasSlug := body["slug"].(string)
	if _, given := body["slug"]; given && !hasSlug {
		writeError(w, http.StatusBadRequest, "bad_request", "slug harus teks")
		return
	}
	switch {
	case p.Anchored() && record == "":
		writeError(w, http.StatusBadRequest, "bad_request", "record wajib diisi")
		return
	case !p.Anchored() && (record != "" || hasSlug):
		writeError(w, http.StatusBadRequest, "bad_request", "halaman ini tidak punya record atau slug")
		return
	}
	if hasSlug && (len(slug) > portalSlugMax || !portalSlugRe.MatchString(slug)) {
		writeError(w, http.StatusBadRequest, "portal_slug", "Slug hanya huruf kecil, angka dan tanda hubung, paling banyak 40 karakter.")
		return
	}
	ctx := r.Context()
	org := c.actor.Org
	// the member must be able to read the anchor (contract 0109 §1)
	var rec store.Record
	if p.Anchored() {
		var err error
		rec, err = s.Engine.Get(ctx, c.actor, p.AnchorModel, record)
		var pe *engine.PermissionError
		if errors.Is(err, store.ErrNotFound) || errors.As(err, &pe) {
			writeError(w, http.StatusNotFound, "not_found", "Data tidak ditemukan")
			return
		} else if err != nil {
			fail(w, err)
			return
		}
	}
	target := "portal/" + p.Name
	if p.Anchored() {
		target = p.AnchorModel + "/" + record
	}
	row, err := s.portalFindOpen(ctx, org, p.Name, record)
	if err != nil {
		fail(w, err)
		return
	}
	reopened := row != nil
	if row == nil {
		id, slugUsed, ierr := s.portalInsertOpen(ctx, c, p, rec, record, slug, hasSlug)
		var oe *openErr
		switch {
		case errors.Is(ierr, errOpenRecordTaken):
			// a concurrent request made the row first: this one reopens it
			if row, err = s.portalFindOpen(ctx, org, p.Name, record); err != nil || row == nil {
				if err == nil {
					err = ierr
				}
				fail(w, err)
				return
			}
			reopened = true
		case errors.As(ierr, &oe):
			writeError(w, oe.status, oe.code, oe.msg)
			return
		case ierr != nil:
			fail(w, ierr)
			return
		default:
			row = map[string]any{"id": id, "org_id": org, "slug": slugUsed, "record": record}
		}
	}
	status := http.StatusCreated
	if reopened {
		status = http.StatusOK
		if row["closed_at"] != nil {
			if _, err := s.DB.Exec(ctx, `update rk_portal_links set closed_at = null where id = $1`, row["id"]); err != nil {
				fail(w, err)
				return
			}
			row["closed_at"] = nil
		}
	}
	row["title"] = s.portalOpenTitle(ctx, c.actor, p, record)
	if err := store.Audit(ctx, s.DB, org, c.actor.ID, "portal.open.switch", target, p.Name,
		map[string]any{"page": p.Name, "link": row["id"], "slug": row["slug"], "reopened": reopened}); err != nil {
		s.logf("portal: audit open %v: %v", row["id"], err)
	}
	writeJSON(w, status, s.portalOpenItem(r, p, row))
}

// errOpenRecordTaken: the record already has an open row (the unique index on page and record).
var errOpenRecordTaken = errors.New("portal: record already has an open link")

// portalFindOpen is the open row of (org, page, record), or nil.
func (s *Server) portalFindOpen(ctx context.Context, org, page, record string) (map[string]any, error) {
	res, err := s.DB.Query(ctx, `select `+portalOpenCols+` from rk_portal_links where org_id = $1 and page = $2 and kind = 'open' and record = $3`, org, page, record)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return res.Maps()[0], nil
}

// openErr is a refusal with its status and code.
type openErr struct {
	status    int
	code, msg string
}

func (e *openErr) Error() string { return e.code }

// portalInsertOpen stores a new open row. A slug asked for is used as given (taken: 409); otherwise it comes from
// the anchor's title. Two requests racing for one slug are settled by the unique index.
func (s *Server) portalInsertOpen(ctx context.Context, c *caller, p *meta.Portal, rec store.Record, record, slug string, given bool) (string, string, error) {
	taken := &openErr{http.StatusConflict, "portal_slug_taken", "Alamat itu sudah dipakai. Pilih yang lain."}
	if !p.Anchored() {
		// the page's one address: a unique violation means a concurrent request made it first
		id, _, err := s.portalInsertLink(ctx, portalLinkRow{Org: c.actor.Org, Kind: "open", Page: p.Name, CreatedBy: c.actor.ID})
		if pg.IsCode(err, "23505") {
			return "", "", errOpenRecordTaken
		}
		return id, "", err
	}
	for try := 0; try < 5; try++ {
		use := slug
		if !given {
			base := portalSlugify(portalAnchorTitle(s.Engine.Reg(), p, rec, record))
			var err error
			if use, err = s.portalFreeSlug(ctx, c.actor.Org, p.Name, base); err != nil {
				return "", "", err
			}
		}
		id, _, err := s.portalInsertLink(ctx, portalLinkRow{Org: c.actor.Org, Kind: "open", Page: p.Name, Model: p.AnchorModel, Record: record, Slug: use, CreatedBy: c.actor.ID})
		if err == nil {
			return id, use, nil
		}
		var pe *pg.Error
		if !errors.As(err, &pe) || pe.Code != "23505" {
			return "", "", err
		}
		switch pe.Constraint {
		case "rk_portal_links_open_record":
			return "", "", errOpenRecordTaken
		case "rk_portal_links_open_slug":
			if given {
				return "", "", taken
			}
			// a generated slug was taken between the check and the insert: look for the next free one
		default:
			return "", "", err
		}
	}
	return "", "", taken
}

// POST /api/v1/portal/{page}/open/close {id}: switch an address off. The row stays, with its slug.
func (s *Server) closePortalOpen(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	p := s.openSharePage(w, r, c)
	if p == nil {
		return
	}
	id, _ := body["id"].(string)
	ctx := r.Context()
	res, err := s.DB.Query(ctx, `update rk_portal_links set closed_at = coalesce(closed_at, $4) where id = $1 and org_id = $2 and page = $3 and kind = 'open'
		returning slug, record`, id, c.actor.Org, p.Name, s.Engine.Now().UTC())
	if err != nil {
		fail(w, err)
		return
	}
	if len(res.Rows) != 1 {
		writeError(w, http.StatusNotFound, "portal_link_unknown", "Alamat tidak ditemukan")
		return
	}
	target := "portal/" + p.Name
	if p.Anchored() {
		target = p.AnchorModel + "/" + fmt.Sprint(res.Rows[0][1])
	}
	if err := store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "portal.open.close", target, p.Name,
		map[string]any{"page": p.Name, "link": id, "slug": res.Rows[0][0]}); err != nil {
		s.logf("portal: audit close %s: %v", id, err)
	}
	writeJSON(w, 200, map[string]any{"closed": 1})
}

// listOpenLinks answers GET …/links on an open page without ?record=: its open rows.
func (s *Server) listOpenLinks(w http.ResponseWriter, r *http.Request, c *caller, p *meta.Portal) {
	ctx := r.Context()
	res, err := s.DB.Query(ctx, `select `+portalOpenCols+` from rk_portal_links where org_id = $1 and page = $2 and kind = 'open'
		order by created_at desc, id limit 200`, c.actor.Org, p.Name)
	if err != nil {
		fail(w, err)
		return
	}
	out := []any{}
	for _, row := range res.Maps() {
		row["title"] = s.portalOpenTitle(ctx, c.actor, p, fmt.Sprint(row["record"]))
		out = append(out, s.portalOpenItem(r, p, row))
	}
	writeJSON(w, 200, map[string]any{"data": out, "page": p.Name, "label": p.Label.Text()})
}

// portalNav lists the open pages the caller may share, for the member's menu (meta portals).
func (s *Server) portalNav(a engine.Actor) []any {
	reg := s.Engine.Reg()
	out := []any{}
	for _, n := range reg.PortalNames() {
		if p := reg.Portal(n); p.Open() && canShare(a, p) {
			out = append(out, map[string]any{"name": p.Name, "type": p.Type, "label": p.Label.Text()})
		}
	}
	return out
}

// portalResolveOpen resolves an open address after the /p/ bucket: seg is "" (the bare address of an unanchored
// page) or "@<slug>". Every miss answers 404 alike, whether the slug is unknown, on another page or malformed.
func (s *Server) portalResolveOpen(r *http.Request, p *meta.Portal, org, seg string) (*portalHit, int, error) {
	if !p.Open() || (seg == "") == p.Anchored() {
		return nil, http.StatusNotFound, nil
	}
	slug := strings.TrimPrefix(seg, "@")
	if p.Anchored() && (len(slug) > portalSlugMax || !portalSlugRe.MatchString(slug)) {
		return nil, http.StatusNotFound, nil
	}
	ctx := pg.WithOrg(r.Context(), org)
	res, err := s.DB.Query(ctx, `select id, record, closed_at from rk_portal_links where org_id = $1 and page = $2 and kind = 'open' and slug = $3`, org, p.Name, slug)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if len(res.Rows) != 1 {
		return nil, http.StatusNotFound, nil
	}
	row := res.Maps()[0]
	id, record, addr := fmt.Sprint(row["id"]), fmt.Sprint(row["record"]), s.clientKey(r)
	if row["closed_at"] != nil {
		return &portalHit{id: id, org: org, kind: "open", slug: slug, addr: addr, page: p}, http.StatusGone, nil
	}
	hit := &portalHit{id: id, org: org, kind: "open", slug: slug, addr: addr, page: p, actor: engine.Actor{Org: org, ID: "portal:open:" + id, System: true}}
	if p.Anchored() {
		m := s.Engine.Reg().Model(p.AnchorModel)
		rec, err := s.Engine.Get(ctx, hit.actor, p.AnchorModel, record)
		var perm *engine.PermissionError
		if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.As(err, &perm) {
			return nil, http.StatusInternalServerError, err
		}
		if err != nil || m == nil || (m.Field("active") != nil && rec["active"] == false) {
			return nil, http.StatusNotFound, nil
		}
		hit.model, hit.rec = m, rec
	}
	return hit, http.StatusOK, nil
}

// portalShellMeta is what an indexable catalogue's shell says about itself to crawlers and link previews.
type portalShellMeta struct{ Title, Description, Image string }

var (
	portalShellTitleRe  = regexp.MustCompile(`<title>[^<]*</title>`)
	portalShellRobotsRe = regexp.MustCompile(`<meta name="robots" content="[^"]*">`)
)

// portalShellHTML replaces <title>…</title> and the robots meta of the portal shell with indexable ones and adds
// the description and og: tags. Every value is escaped; a nil m returns page unchanged.
func portalShellHTML(page []byte, m *portalShellMeta) []byte {
	if m == nil {
		return page
	}
	esc := html.EscapeString
	tags := `<meta name="robots" content="index, follow">` +
		`<meta name="description" content="` + esc(m.Description) + `">` +
		`<meta property="og:title" content="` + esc(m.Title) + `">` +
		`<meta property="og:description" content="` + esc(m.Description) + `">`
	if m.Image != "" {
		tags += `<meta property="og:image" content="` + esc(m.Image) + `">`
	}
	out := portalShellRobotsRe.ReplaceAllLiteral(page, []byte(tags))
	return portalShellTitleRe.ReplaceAllLiteral(out, []byte("<title>"+esc(m.Title)+"</title>"))
}

// portalLogoTypes are the logo files the letterhead may name.
var portalLogoTypes = map[string]string{".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg"}

// portalLogoFile is the org's letterhead logo and its content type; "" when it has none of a servable type.
func (s *Server) portalLogoFile(org string) (path, mime string) {
	lh := s.Engine.Reg().Letterhead(org)
	path, _ = lh["logo"].(string)
	if path == "" {
		return "", ""
	}
	mime = portalLogoTypes[strings.ToLower(filepath.Ext(path))]
	if mime == "" {
		return "", ""
	}
	return path, mime
}

// portalShellText is the title and description of an indexable catalogue; without an org name, the label alone.
func portalShellText(label, org string) (title, desc string) {
	if org == "" {
		return label, label + ". Pesan langsung dari halaman ini."
	}
	return label + " · " + org, label + " dari " + org + ". Pesan langsung dari halaman ini."
}

// portalShellMetaFor is the meta of a shell answer: only the 200 of an open hit on an indexable catalogue.
func (s *Server) portalShellMetaFor(r *http.Request, hit *portalHit, status int) *portalShellMeta {
	if hit == nil || status != http.StatusOK || hit.kind != "open" || hit.page == nil || hit.page.Type != "catalogue" || !hit.page.Index {
		return nil
	}
	org, _ := portalOrg(s.Engine.Reg(), hit.org)["name"].(string)
	title, desc := portalShellText(hit.page.Label.Text(), org)
	m := &portalShellMeta{Title: title, Description: desc}
	// og:image needs an absolute address; only the configured public base is trusted, never the request's Host
	if base := strings.TrimRight(s.Engine.Notices.BaseURL, "/"); base != "" {
		if p, _ := s.portalLogoFile(hit.org); p != "" {
			m.Image = base + "/p/" + url.PathEscape(hit.org) + "/" + url.PathEscape(hit.page.Name) + "/logo"
		}
	}
	return m
}

// GET /p/{org}/{page}/logo: the letterhead logo of an organisation that has switched an indexable catalogue on.
// Anything else, an unknown org included, answers the same 404 as a portal miss.
func (s *Server) portalLogo(w http.ResponseWriter, r *http.Request) {
	portalHeaders(w, false)
	if _, err := s.portal.Wait(r.Context(), "p:"+s.clientKey(r), portalRate); err != nil {
		s.portalMiss(w, http.StatusTooManyRequests, err, nil)
		return
	}
	org, page := r.PathValue("org"), r.PathValue("page")
	var p *meta.Portal
	if s.Engine != nil && s.DB != nil {
		p = s.Engine.Reg().Portal(page)
	}
	// an indexable catalogue (contract 0109 §1) or a web page (contract 0158 §2)
	if p == nil || org == "" || !((p.Type == "catalogue" && p.Index) || p.Type == "page") || !p.Open() {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	res, err := s.DB.Query(pg.WithOrg(r.Context(), org), `select 1 from rk_portal_links where org_id = $1 and page = $2 and kind = 'open' and closed_at is null limit 1`, org, page)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	path, mime := s.portalLogoFile(org)
	if len(res.Rows) == 0 || path == "" {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Cache-Control", "public, max-age=3600")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("X-Robots-Tag", "noindex")
	w.WriteHeader(http.StatusOK)
	w.Write(b)
}
