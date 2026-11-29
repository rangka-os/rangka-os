package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Order pages (contract 0073 §9): a guest scans the QR of a table (a portal link whose record is the page's anchor),
// reads the menu and sends an order. The guest may do this and nothing more: read the menu rows that pass the page's
// filter (title, price, group, sold out), create one order on the link's own anchor as the actor portal:<link id>,
// read the status of orders that link made in the last 12 hours, and cancel one of them while it is still open and
// at most 2 minutes old. Prices are never read from the request: the order model computes them from the menu row.

const (
	portalOrderMaxLines   = 30
	portalOrderMaxQty     = 50
	portalOrderMaxOpen    = 3   // open orders per anchor (a table)
	portalOrderMaxMenu    = 500 // menu rows on one page
	portalOrderNoteMax    = 140
	portalOrderGuestMax   = 60
	portalOrderMineMax    = 10
	portalOrderBodyMax    = 16 << 10
	portalOrderCancelSecs = 120
	portalOrderMineHours  = 3  // a phone sees its own orders of the last 3 hours (one visit), not the last party's
	portalOrderRecentMax  = 10 // orders and requests per anchor in portalOrderRecentWin, any status
	portalOrderRecentWin  = 10 * time.Minute
)

// portalOrderRate bounds creates and cancels per link (one table) and per address, on top of the page bucket.
var (
	portalOrderLinkRate = ratelimit.Rate{RPS: 1.0 / 20, Burst: 3}
	portalOrderAddrRate = ratelimit.Rate{RPS: 0.5, Burst: 20} // wide: guests on one restaurant WiFi share an address
	// estimates write nothing but run the model's computes in a transaction: their own bucket per address
	portalEstimateRate = ratelimit.Rate{RPS: 1, Burst: 15}
)

func (s *Server) portalOrderRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /p/{org}/{page}/{token}/order", s.portalOrderCreate)
	mux.HandleFunc("POST /p/{org}/{page}/{token}/order/{name}/cancel", s.portalOrderCancel)
	mux.HandleFunc("POST /p/{org}/{page}/{token}/estimate", s.portalOrderEstimate)
	mux.HandleFunc("POST /p/{org}/{page}/{token}/request", s.portalOrderRequest)
	mux.HandleFunc("POST /api/v1/portal/{page}/qr", s.authed(s.portalQRSheet))
}

// portalTypedHit resolves a customer request on a page of one of types; it writes the miss and returns nil otherwise.
func (s *Server) portalTypedHit(w http.ResponseWriter, r *http.Request, types ...string) *portalHit {
	portalHeaders(w, false)
	hit, status, err := s.portalResolve(r)
	if status != http.StatusOK {
		s.portalMiss(w, status, err, hit)
		return nil
	}
	// a receipt opens its own /data and /cancel only: never a create, an estimate, a request or a submit
	if hit.kind == "receipt" || !contains(types, hit.page.Type) {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return nil
	}
	return hit
}

// portalOrderData is GET …/data of an order_page.
func (s *Server) portalOrderData(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	ctx := pg.WithOrg(r.Context(), hit.org)
	reg := s.Engine.Reg()
	p := hit.page
	menu, err := s.portalMenu(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	title := fmt.Sprint(hit.rec["name"])
	if am := reg.Model(p.AnchorModel); am != nil {
		if f := portalShown(am, p.AnchorTitle); f != nil {
			if t, _ := hit.rec[f.Name].(string); t != "" {
				title = t
			}
		}
	}
	out := map[string]any{
		"org":    portalOrg(reg, hit.org),
		"page":   map[string]any{"name": p.Name, "label": p.Label.Text(), "type": p.Type},
		"anchor": map[string]any{"title": title, "outlet": s.portalAnchorOutlet(ctx, hit)},
		"menu":   menu,
		"limits": map[string]any{"lines": portalOrderMaxLines, "qty": portalOrderMaxQty, "note": portalOrderNoteMax,
			"guest": portalOrderGuestMax, "cancel_seconds": portalOrderCancelSecs},
		"fields": map[string]any{"guest": p.Guest != "", "visitor": portalVisitorSpec(p), "note": p.Note != "", "line_note": p.LinesNote != "", "later": p.LinesLater != "",
			"estimate": len(p.Estimate) > 0},
		"requests": p.ReqValues,
		"currency": portalCurrency(reg, hit.org),
		"orders":   s.portalMine(ctx, hit, r.URL.Query().Get("mine")),
	}
	if p.Opt.Model != "" {
		out["options"] = s.portalOptionCatalog(ctx, hit)
	}
	if p.Sess.Model != "" {
		out["session"] = s.portalSession(ctx, hit)
	}
	s.portalViewed(ctx, r, hit, "page")
	writeJSON(w, 200, out)
}

// portalAnchorOutlet names the anchor's outlet when it links one (a table's outlet), by its title.
func (s *Server) portalAnchorOutlet(ctx context.Context, hit *portalHit) string {
	am := s.Engine.Reg().Model(hit.page.AnchorModel)
	f := portalShown(am, "outlet")
	if f == nil || f.Type != "link" {
		return ""
	}
	v := s.portalValue(ctx, hit.actor, f, hit.rec["outlet"])
	t, _ := v.(string)
	return t
}

// portalMenu lists the menu rows: name, title, price, group title, sold out, and the description (at most 280
// characters) when the page names one and the row has it. Nothing else of a row leaves the kernel.
func (s *Server) portalMenu(ctx context.Context, hit *portalHit) ([]any, error) {
	if hit.menu != nil {
		return hit.menu, nil
	}
	reg := s.Engine.Reg()
	p := hit.page
	mm := reg.Model(p.MenuModel)
	tf, pf := portalShown(mm, p.MenuTitle), portalShown(mm, p.MenuPrice)
	if tf == nil || pf == nil {
		return []any{}, nil
	}
	gf, sf, df := portalShown(mm, p.MenuGroup), portalShown(mm, p.MenuSoldOut), portalShown(mm, p.MenuDescription)
	rows, _, err := s.Engine.List(ctx, hit.actor, mm.Name, engine.ListOpts{Filter: p.MenuFilter, Sort: tf.Name, Limit: portalOrderMaxMenu,
		Children: p.Opt.GroupsTable != ""})
	if err != nil {
		return nil, err
	}
	groups := map[string]any{}
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		item := map[string]any{"name": row["name"], "title": row[tf.Name], "price": row[pf.Name], "group": "", "sold_out": false}
		if gf != nil {
			g := fmt.Sprint(row[gf.Name])
			if row[gf.Name] == nil {
				g = ""
			}
			if _, ok := groups[g]; !ok {
				groups[g] = s.portalValue(ctx, hit.actor, gf, row[gf.Name])
			}
			if g != "" {
				item["group"] = groups[g]
			}
		}
		if sf != nil {
			item["sold_out"] = row[sf.Name] == true
		}
		if df != nil {
			if d, _ := row[df.Name].(string); strings.TrimSpace(d) != "" {
				item["description"] = portalCut(strings.TrimSpace(d), portalMenuDescriptionMax)
			}
		}
		if p.Opt.GroupsTable != "" {
			item["groups"] = portalRowLinks(row[p.Opt.GroupsTable], p.Opt.GroupsLink)
		}
		out = append(out, item)
	}
	hit.menu = out
	return out, nil
}

// portalMenuIndex is the orderable rows by name: in the menu and not sold out.
func (s *Server) portalMenuIndex(ctx context.Context, hit *portalHit) (map[string]map[string]any, error) {
	menu, err := s.portalMenu(ctx, hit)
	if err != nil {
		return nil, err
	}
	idx := map[string]map[string]any{}
	for _, x := range menu {
		m := x.(map[string]any)
		idx[fmt.Sprint(m["name"])] = m
	}
	return idx, nil
}

// portalMine is the status of the orders the request names (?mine=a,b) that this link made in the last 12 hours on
// its own anchor. An order of another link, another table or an older one is left out without a word.
func (s *Server) portalMine(ctx context.Context, hit *portalHit, mine string) []any {
	out := []any{}
	if mine == "" {
		return out
	}
	reg := s.Engine.Reg()
	p := hit.page
	m := reg.Model(p.Model)
	sf := m.Field(p.StatusField)
	seen := map[string]bool{}
	for i, name := range strings.Split(mine, ",") {
		name = strings.TrimSpace(name)
		if i >= portalOrderMineMax || name == "" || len(name) > 80 || seen[name] {
			continue
		}
		seen[name] = true
		rec, err := s.Engine.Get(ctx, hit.actor, m.Name, name)
		if err != nil || !s.portalOwnOrder(hit, rec) {
			continue
		}
		out = append(out, s.portalOrderView(ctx, hit, m, sf, rec))
	}
	return out
}

// portalOwnOrder: rec was made by this link, on its anchor, in the last 12 hours.
func (s *Server) portalOwnOrder(hit *portalHit, rec store.Record) bool {
	if rec["created_by"] != hit.actor.ID || rec[hit.page.AnchorField] != hit.rec["name"] {
		return false
	}
	at, err := time.Parse(time.RFC3339, fmt.Sprint(rec["created_at"]))
	return err == nil && s.Engine.Now().Sub(at) < portalOrderMineHours*time.Hour
}

// portalOrderView is what a guest sees of one order: name, status (value and label), whether it can still be
// cancelled, the lines (menu title and qty) and when it was made.
func (s *Server) portalOrderView(ctx context.Context, hit *portalHit, m *meta.Model, sf *meta.Field, rec store.Record) map[string]any {
	p := hit.page
	st, _ := rec[p.StatusField].(string)
	label := st
	if sf != nil {
		if o := sf.Option(st); o != nil && o.Label.Text() != "" {
			label = o.Label.Text()
		}
	}
	lines := []any{}
	titles := map[string]string{}
	if menu, err := s.portalMenu(ctx, hit); err == nil {
		for _, x := range menu {
			mm := x.(map[string]any)
			titles[fmt.Sprint(mm["name"])] = fmt.Sprint(mm["title"])
		}
	}
	list, _ := rec[p.LinesField].([]any)
	for _, x := range list {
		row, ok := x.(map[string]any)
		if !ok {
			if sr, ok2 := x.(store.Record); ok2 {
				row = sr
			} else {
				continue
			}
		}
		item := fmt.Sprint(row[p.LinesItem])
		t := titles[item]
		if t == "" {
			t = item
		}
		line := map[string]any{"title": t, "qty": row[p.LinesQty]}
		if p.LinesNote != "" {
			line["note"] = row[p.LinesNote]
		}
		if p.LinesLater != "" {
			line["later"] = row[p.LinesLater] == true
		}
		if p.LinesKey != "" && p.Opt.Table != "" {
			line["options"] = s.portalLineOptions(ctx, hit, rec, fmt.Sprint(row[p.LinesKey]))
		}
		lines = append(lines, line)
	}
	cancel := false
	if p.StatusCancel != "" && contains(p.StatusOpen, st) {
		if at, err := time.Parse(time.RFC3339, fmt.Sprint(rec["created_at"])); err == nil {
			cancel = s.Engine.Now().Sub(at) < portalOrderCancelSecs*time.Second
		}
	}
	view := map[string]any{"name": rec["name"], "status": st, "label": label, "open": contains(p.StatusOpen, st),
		"cancelled": p.StatusCancel != "" && st == p.StatusCancel, "can_cancel": cancel, "lines": lines, "created_at": rec["created_at"]}
	if p.ReqField != "" {
		view["kind"] = rec[p.ReqField]
	}
	if p.Visitor.Name.Field != "" {
		view["guest"] = rec[p.Visitor.Name.Field]
	}
	return view
}

// portalOrderBucket applies the order buckets (per link, per address); false means 429 was written.
func (s *Server) portalOrderBucket(w http.ResponseWriter, r *http.Request, hit *portalHit) bool {
	for _, b := range []struct {
		key  string
		rate ratelimit.Rate
	}{{"po:" + hit.id, portalOrderLinkRate}, {"pa:" + s.clientKey(r), portalOrderAddrRate}} {
		if _, err := s.portal.Wait(r.Context(), b.key, b.rate); err != nil {
			s.portalMiss(w, http.StatusTooManyRequests, err, nil)
			return false
		}
	}
	return true
}

// POST /p/{org}/{page}/{token}/order {guest?, note?, lines: [{item, qty, note?}]}: one new order on the anchor. An
// Idempotency-Key (the page sends one per basket) makes a resend answer the first order instead of a second one.
func (s *Server) portalOrderCreate(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "order_page", "catalogue")
	if hit == nil {
		return
	}
	if hit.page.Type == "catalogue" { // …/@<slug>/order of an anchored catalogue
		s.portalCatalogueOrderHit(w, r, hit)
		return
	}
	s.portalIdempotent(w, r, hit, portalIdemOpts{Max: portalOrderBodyMax, Scope: hit.actor.ID},
		func(w http.ResponseWriter, r *http.Request) { s.portalOrderCreateHit(w, r, hit) })
}

func (s *Server) portalOrderCreateHit(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	r.Body = http.MaxBytesReader(w, r.Body, portalOrderBodyMax)
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	if !s.portalOrderBucket(w, r, hit) {
		return
	}
	p := hit.page
	ctx := pg.WithOrg(r.Context(), hit.org)
	input, perr := s.portalOrderInput(ctx, hit, body, true)
	if perr != nil {
		perr.write(w, s)
		return
	}
	lines, _ := input[p.LinesField].([]any)
	open, err := s.portalOpenOrders(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	if open >= portalOrderMaxOpen {
		writeError(w, http.StatusConflict, "order_too_many_open", "Masih ada pesanan meja ini yang belum diterima kasir. Tunggu sebentar atau panggil pelayan.")
		return
	}
	if recent, err := s.portalRecentOrders(ctx, hit); err != nil || recent >= portalOrderRecentMax {
		if err != nil {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		writeError(w, http.StatusConflict, "order_too_many_recent", "Sudah banyak pesanan dari meja ini dalam 10 menit. Panggil pelayan ya.")
		return
	}
	res, err := s.Engine.Create(portalSource(ctx), hit.actor, p.Model, input)
	if err != nil {
		status, _ := failBody(err)
		if status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		writeError(w, http.StatusConflict, "order_refused", portalRefusal(s.Engine.Reg(), hit.page, err))
		return
	}
	rec := res.Record
	if err := store.Audit(ctx, s.DB, hit.org, hit.actor.ID, "portal.order", p.Model+"/"+fmt.Sprint(rec["name"]),
		fmt.Sprintf("%s (%d baris)", p.Name, len(lines)), map[string]any{"page": p.Name, "link": hit.id, "anchor": hit.rec["name"]}); err != nil {
		s.logf("portal: audit order %s: %v", hit.id, err)
	}
	m := s.Engine.Reg().Model(p.Model)
	full, err := s.Engine.Get(ctx, hit.actor, m.Name, fmt.Sprint(rec["name"]))
	if err != nil {
		full = rec
	}
	writeJSON(w, http.StatusCreated, map[string]any{"order": s.portalOrderView(ctx, hit, m, m.Field(p.StatusField), full)})
}

// portalRefusal is the message of a rule of the order model, or of a model named <order model>_guard (the module's
// guard records), that refused the order: written by the module for guests. Any other message (a rule of a document
// the flows touch, written for staff, a required field, an internal error) never reaches the guest.
func portalRefusal(reg *meta.Registry, p *meta.Portal, err error) string {
	if msg, ok := portalRuleMessage(reg, p, err); ok {
		return msg
	}
	return "Pesanan belum bisa dikirim. Panggil pelayan ya."
}

// portalRuleMessage is that rule message, and whether one matched.
func portalRuleMessage(reg *meta.Registry, p *meta.Portal, err error) (string, bool) {
	var ve *engine.ValidationError
	if errors.As(err, &ve) {
		mine := map[string]bool{}
		for _, mn := range []string{p.Model, p.Model + "_guard"} {
			if m := reg.Model(mn); m != nil {
				for _, r := range m.Rules {
					mine[r.Name] = true
				}
			}
		}
		for _, i := range ve.Errors {
			if i.Rule != "" && i.Message != "" && mine[i.Rule] {
				return i.Message, true
			}
		}
	}
	return "", false
}

// portalText is a guest's free text: trimmed, at most max characters, no control characters.
func portalText(v any, max int) (string, bool) {
	if v == nil {
		return "", true
	}
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s))
	return s, utf8.RuneCountInString(s) <= max
}

// portalRecentOrders counts every order and request on the link's anchor in the last 10 minutes, whatever its status:
// rounds of an open table go straight to the bill and the kitchen, so the open cap alone does not bound them.
func (s *Server) portalRecentOrders(ctx context.Context, hit *portalHit) (int, error) {
	return s.portalCountOrders(ctx, hit, portalCount{Field: hit.page.AnchorField, Value: fmt.Sprint(hit.rec["name"]), Since: s.Engine.Now().UTC().Add(-portalOrderRecentWin)})
}

// portalOpenOrders counts the open orders on the link's anchor made in the last 3 hours (an empty open list counts none).
func (s *Server) portalOpenOrders(ctx context.Context, hit *portalHit) (int, error) {
	return s.portalCountOrders(ctx, hit, portalCount{Field: hit.page.AnchorField, Value: fmt.Sprint(hit.rec["name"]), Status: append([]string{}, hit.page.StatusOpen...), Since: s.Engine.Now().UTC().Add(-portalOrderMineHours * time.Hour)})
}

// portalCount selects the records of the page's model that portalCountOrders counts: made after Since, with Field
// equal to Value when Field is set, made by CreatedBy when set, and with the page's status field in Status when
// Status is not nil (an empty, non-nil Status matches nothing).
type portalCount struct {
	Field, Value, CreatedBy string
	Status                  []string
	Since                   time.Time
}

// portalCountOrders counts the records of hit.page.Model that c selects, in hit.org.
func (s *Server) portalCountOrders(ctx context.Context, hit *portalHit, c portalCount) (int, error) {
	p := hit.page
	m := s.Engine.Reg().Model(p.Model)
	if m == nil {
		return 0, fmt.Errorf("portal page %s: model %s missing", p.Name, p.Model)
	}
	col := func(f *meta.Field) string {
		if store.IsColumn(f) {
			return pg.QuoteIdent(f.Name)
		}
		return "(x->>" + pg.QuoteLiteral(f.Name) + ")"
	}
	q := "select count(*) from " + pg.QuoteIdent(store.TableName(m.Name)) + " where org_id = $1 and created_at > $2"
	args := []any{hit.org, c.Since}
	if c.Field != "" {
		f := m.Field(c.Field)
		if f == nil {
			return 0, fmt.Errorf("portal page %s: field %s missing", p.Name, c.Field)
		}
		args = append(args, c.Value)
		q += fmt.Sprintf(" and %s = $%d", col(f), len(args))
	}
	if c.CreatedBy != "" {
		args = append(args, c.CreatedBy)
		q += fmt.Sprintf(" and created_by = $%d", len(args))
	}
	if c.Status != nil {
		sf := m.Field(p.StatusField)
		if sf == nil {
			return 0, fmt.Errorf("portal page %s: status field missing", p.Name)
		}
		args = append(args, c.Status)
		q += fmt.Sprintf(" and %s = any($%d)", col(sf), len(args))
	}
	res, err := s.DB.Query(ctx, q, args...)
	if err != nil || len(res.Rows) != 1 {
		return 0, err
	}
	n, _ := portalNumber(res.Rows[0][0])
	return int(n), nil
}

// POST /p/{org}/{page}/{token}/order/{name}/cancel: the guest takes back an order of this link that is still open,
// within 2 minutes. The write is a plain update of the status field as the link's actor, so the model's rules and
// flows decide as for any write.
func (s *Server) portalOrderCancel(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "order_page")
	if hit == nil {
		return
	}
	if !s.portalOrderBucket(w, r, hit) {
		return
	}
	s.portalCancel(w, r, hit, r.PathValue("name"), func(rec store.Record) bool { return s.portalOwnOrder(hit, rec) }, msgOrderNotCancellable)
}

// msgOrderNotCancellable is an order_page's 409 order_not_cancellable: a table calls a waiter.
const msgOrderNotCancellable = "Pesanan sudah diproses kasir. Panggil pelayan untuk mengubahnya."

// portalCancel takes back the record name of the page's model when own accepts it and its view can still be
// cancelled: a conditional update of the status field to the page's cancel value as the link's actor, audited as
// portal.order.cancel. It answers {order: view}, 404 order_unknown or 409 order_not_cancellable with the message late.
func (s *Server) portalCancel(w http.ResponseWriter, r *http.Request, hit *portalHit, name string, own func(store.Record) bool, late string) {
	p := hit.page
	ctx := pg.WithOrg(r.Context(), hit.org)
	m := s.Engine.Reg().Model(p.Model)
	rec, err := s.Engine.Get(ctx, hit.actor, m.Name, name)
	if err != nil || !own(rec) {
		writeError(w, http.StatusNotFound, "order_unknown", "Pesanan tidak ditemukan.")
		return
	}
	view := s.portalOrderView(ctx, hit, m, m.Field(p.StatusField), rec)
	if view["can_cancel"] != true {
		writeError(w, http.StatusConflict, "order_not_cancellable", late)
		return
	}
	// conditional: a cashier's accept between the read and this write turns the cancel into a conflict
	if _, err := s.Engine.UpdateIf(portalSource(ctx), hit.actor, m.Name, name, map[string]any{p.StatusField: p.StatusCancel},
		map[string]any{p.StatusField: rec[p.StatusField]}); err != nil {
		writeError(w, http.StatusConflict, "order_not_cancellable", late)
		return
	}
	if err := store.Audit(ctx, s.DB, hit.org, hit.actor.ID, "portal.order.cancel", m.Name+"/"+name, p.Name,
		map[string]any{"page": p.Name, "link": hit.id}); err != nil {
		s.logf("portal: audit cancel %s: %v", hit.id, err)
	}
	rec, _ = s.Engine.Get(ctx, hit.actor, m.Name, name)
	writeJSON(w, 200, map[string]any{"order": s.portalOrderView(ctx, hit, m, m.Field(p.StatusField), rec)})
}

// POST /api/v1/portal/{page}/qr {records?: [...]}: new QR links for the anchors of an order_page (every active one
// when records is empty, at most 200). Live links of each anchor are revoked first, so a printed sheet replaces the
// old stickers. Owner and the page's share roles; each anchor must be readable by the caller.
func (s *Server) portalQRSheet(w http.ResponseWriter, r *http.Request, c *caller) {
	reg := s.Engine.Reg()
	p := reg.Portal(r.PathValue("page"))
	if p == nil || p.Type != "order_page" {
		writeError(w, http.StatusNotFound, "portal_page_unknown", "Halaman pesan "+r.PathValue("page")+" tidak ada")
		return
	}
	if !canShare(c.actor, p) {
		writeError(w, http.StatusForbidden, "portal_share_forbidden", "Peran Anda tidak boleh membuat QR untuk halaman ini.")
		return
	}
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	var names []string
	if list, _ := body["records"].([]any); len(list) > 0 {
		for _, x := range list {
			if n, ok := x.(string); ok && n != "" {
				names = append(names, n)
			}
		}
	} else {
		filter := ""
		if am := reg.Model(p.AnchorModel); am != nil && am.Field("active") != nil {
			filter = "active != false"
		}
		rows, _, err := s.Engine.List(r.Context(), c.actor, p.AnchorModel, engine.ListOpts{Filter: filter, Limit: 201})
		if err != nil {
			fail(w, err)
			return
		}
		for _, row := range rows {
			names = append(names, fmt.Sprint(row["name"]))
		}
	}
	if len(names) > 200 {
		writeError(w, http.StatusBadRequest, "bad_request", "Maksimal 200 QR sekali cetak")
		return
	}
	sort.Strings(names)
	am := reg.Model(p.AnchorModel)
	out := []any{}
	for _, n := range names {
		rec, err := s.Engine.Get(r.Context(), c.actor, p.AnchorModel, n)
		if err != nil {
			fail(w, err)
			return
		}
		if _, err := s.DB.Exec(r.Context(), `update rk_portal_links set revoked_at = $4 where org_id = $1 and page = $2 and record = $3 and kind <> 'open' and revoked_at is null`,
			c.actor.Org, p.Name, n, s.Engine.Now().UTC()); err != nil {
			fail(w, err)
			return
		}
		link, err := s.portalNewLink(r, c, p, p.AnchorModel, n, p.LifetimeDays)
		if err != nil {
			fail(w, err)
			return
		}
		title := n
		if f := portalShown(am, p.AnchorTitle); f != nil {
			if t, _ := rec[f.Name].(string); t != "" {
				title = t
			}
		}
		link["record"], link["title"] = n, title
		link["qr"] = string(docprint.QR(fmt.Sprint(link["url"])))
		out = append(out, link)
	}
	writeJSON(w, 200, map[string]any{"data": out, "page": p.Name, "label": p.Label.Text()})
}

// portalSource attributes an order page's writes in the record history: a guest, through the portal (contract 0101
// §5).
func portalSource(ctx context.Context) context.Context {
	return engine.WithSource(ctx, engine.Source{Via: "portal", Kind: "guest"})
}
