package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Catalogue pages (contract 0109 §3): a visitor fills a basket on an open page and sends one order for pickup or
// delivery. The order page's menu and lines are reused; its per-link bucket and per-anchor caps are not (everyone
// shares an open link). In their place: §5's guard and at most 3 open orders per visitor phone in 12 hours. A created
// order answers a receipt link, the visitor's only way back to it.

const (
	portalReceiptDays          = 30
	portalMenuDescriptionMax   = 280
	portalCataloguePhoneMax    = 3 // open orders per visitor phone on one open link
	portalCataloguePhoneWindow = 12 * time.Hour

	msgCatalogueRefused = "Pesanan belum bisa dikirim. Coba lagi sebentar."
)

// portalCut is s cut to at most max characters.
func portalCut(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// GET /p/{org}/{page}/data and …/@{slug}/data of a catalogue.
func (s *Server) portalCatalogueData(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	ctx := pg.WithOrg(r.Context(), hit.org)
	reg := s.Engine.Reg()
	p := hit.page
	m := reg.Model(p.Model)
	if m == nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("catalogue %s: model %s missing", p.Name, p.Model), nil)
		return
	}
	menu, err := s.portalMenu(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	form, err := s.portalForm(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("form token: %w", err), nil)
		return
	}
	out := map[string]any{
		"org":      portalOrg(reg, hit.org),
		"page":     map[string]any{"name": p.Name, "label": p.Label.Text(), "type": p.Type},
		"menu":     menu,
		"visitor":  portalVisitorSpec(p),
		"fields":   map[string]any{"note": p.Note != "", "line_note": p.LinesNote != "", "estimate": len(p.Estimate) > 0},
		"currency": portalCurrency(reg, hit.org),
		"form":     form,
		"limits": map[string]any{"lines": portalOrderMaxLines, "qty": portalOrderMaxQty, "note": portalOrderNoteMax,
			"text": portalTextMax, "body": portalCatalogueBodyMax, "cancel_seconds": portalOrderCancelSecs},
	}
	if hit.rec != nil {
		out["anchor"] = map[string]any{"title": portalAnchorTitle(reg, p, hit.rec, fmt.Sprint(hit.rec["name"]))}
	}
	if p.Opt.Model != "" {
		out["options"] = s.portalOptionCatalog(ctx, hit)
	}
	if fl := p.Fulfil; fl.Field != "" {
		f := m.Field(fl.Field)
		values := []any{}
		for _, v := range fl.Values {
			label := v
			if f != nil {
				if o := f.Option(v); o != nil && o.Label.Text() != "" {
					label = o.Label.Text()
				}
			}
			values = append(values, map[string]any{"value": v, "label": label})
		}
		fo := map[string]any{"values": values}
		if af := m.Field(fl.AddressField); af != nil {
			fo["address"] = map[string]any{"when": fl.AddressWhen, "label": fieldLabel(af)}
		}
		out["fulfilment"] = fo
	}
	s.portalViewed(ctx, r, hit, "page")
	writeJSON(w, http.StatusOK, out)
}

// POST /p/{org}/{page}/estimate: the order as the model would compute it, nothing written. Bucket "poe:"+addr.
func (s *Server) portalCatalogueEstimate(w http.ResponseWriter, r *http.Request) {
	if hit := s.portalTypedHit(w, r, "catalogue"); hit != nil {
		s.portalCatalogueEstimateHit(w, r, hit)
	}
}

// portalCatalogueEstimateHit takes the body of an order. The visitor and the address are not asked for yet (the
// basket is priced before the visitor types them); the fulfilment value is, since a fee may depend on it.
func (s *Server) portalCatalogueEstimateHit(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	p := hit.page
	if hit.kind != "open" || len(p.Estimate) == 0 {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	if !s.portalOpenBucket(w, r, "poe:"+hit.addr, portalOpenEstimateRate) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, portalCatalogueBodyMax+1))
	if err == nil && len(raw) > portalCatalogueBodyMax {
		writeError(w, http.StatusRequestEntityTooLarge, "portal_body_too_large", "Isian terlalu besar.")
		return
	}
	var body map[string]any
	if err != nil || json.Unmarshal(raw, &body) != nil || body == nil {
		writeError(w, http.StatusBadRequest, "bad_json", "Isian tidak bisa dibaca.")
		return
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	input := map[string]any{}
	if perr := s.portalCatalogueGoods(ctx, hit, body, input, false); perr != nil {
		perr.write(w, s)
		return
	}
	res, err := s.Engine.Compute(ctx, hit.actor, p.Model, input)
	if err != nil {
		if status, _ := failBody(err); status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		writeError(w, http.StatusConflict, "order_refused", s.portalCatalogueRefusal(p, err))
		return
	}
	m := s.Engine.Reg().Model(p.Model)
	out := []any{}
	for _, n := range p.Estimate {
		if f := portalShown(m, n); f != nil {
			out = append(out, map[string]any{"name": f.Name, "label": fieldLabel(f), "value": res.Record[f.Name]})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"estimate": out})
}

func (s *Server) portalCatalogueRefusal(p *meta.Portal, err error) string {
	if msg, ok := portalRuleMessage(s.Engine.Reg(), p, err); ok {
		return msg
	}
	return msgCatalogueRefused
}

// POST /p/{org}/{page}/order {lines, visitor, fulfilment?, address?, note?, form, website} → 201 {name, url}.
func (s *Server) portalCatalogueOrder(w http.ResponseWriter, r *http.Request) {
	if hit := s.portalTypedHit(w, r, "catalogue"); hit != nil {
		s.portalCatalogueOrderHit(w, r, hit)
	}
}

// portalCatalogueKept is what rk_idempotency keeps of a created order: its name and the receipt row's id, never the
// receipt's URL (whose token is a secret). A resend answers a new token on the same row.
type portalCatalogueKept struct {
	Name    string `json:"name"`
	Receipt string `json:"receipt"`
}

func (s *Server) portalCatalogueOrderHit(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	if hit.kind != "open" {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	// a spent bucket is refused before the idempotency claim, so it costs no database write
	if ok, retry := s.portal.Free("poc:"+hit.addr, portalOpenCreateRate); !ok {
		s.portalMiss(w, http.StatusTooManyRequests, &ratelimit.Refused{RetryAfter: retry}, nil)
		return
	}
	scope, err := s.portalIdemScope(r.Context(), hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("open page %s: idempotency scope: %w", hit.page.Name, err), nil)
		return
	}
	answer := func(w http.ResponseWriter, name, url string) {
		writeJSON(w, http.StatusCreated, map[string]any{"name": name, "url": url})
	}
	receipt := "" // the receipt row the run made ("" for a honeypot)
	opts := portalIdemOpts{
		Max:   portalCatalogueBodyMax,
		Scope: scope,
		Keep: func(b []byte) []byte {
			var k portalCatalogueKept
			json.Unmarshal(b, &k)
			k.Receipt = receipt
			out, _ := json.Marshal(k)
			return out
		},
		Again: func(w http.ResponseWriter, ctx context.Context, kept []byte) {
			var k portalCatalogueKept
			if err := json.Unmarshal(kept, &k); err != nil {
				s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("catalogue replay: %w", err), nil)
				return
			}
			if k.Receipt == "" { // a honeypot's answer: another fake token
				answer(w, k.Name, s.portalFakeReceiptURL(r, hit))
				return
			}
			url, err := s.portalReceiptReissue(ctx, r, hit, k.Receipt)
			if err != nil {
				s.portalMiss(w, http.StatusInternalServerError, err, nil)
				return
			}
			answer(w, k.Name, url)
		},
		Own: func(rec store.Record) bool { return rec["created_by"] == hit.actor.ID },
		Replay: func(w http.ResponseWriter, ctx context.Context, rec store.Record) {
			name := fmt.Sprint(rec["name"])
			url, err := s.portalReceiptFor(ctx, r, hit, name)
			if err != nil {
				s.portalMiss(w, http.StatusInternalServerError, err, nil)
				return
			}
			answer(w, name, url)
		},
	}
	s.portalIdempotent(w, r, hit, opts, func(w http.ResponseWriter, r *http.Request) {
		receipt = s.portalCatalogueCreate(w, r, hit, answer)
	})
}

// portalCatalogueCreate runs the checks in order (guard, visitor, fulfilment, lines, the phone's open orders), creates
// the order, its receipt and the audit row, and answers. It returns the receipt row's id ("" when none was made).
func (s *Server) portalCatalogueCreate(w http.ResponseWriter, r *http.Request, hit *portalHit, answer func(http.ResponseWriter, string, string)) string {
	p := hit.page
	body, honey, ok := s.portalOpenGuard(w, r, hit, meta.PortalCatalogueDailyMax)
	if !ok {
		return ""
	}
	if honey {
		answer(w, s.portalFakeName(p.Model), s.portalFakeReceiptURL(r, hit))
		return ""
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	input, phone, perr := s.portalCatalogueInput(ctx, hit, body)
	if perr != nil {
		perr.write(w, s)
		return ""
	}
	if phone != "" {
		// the validators refuse a catalogue without open values; should one load anyway, every status counts (nil),
		// never none (an empty list), so the cap cannot switch itself off
		var open []string
		for _, st := range p.StatusOpen {
			if st != "" {
				open = append(open, st)
			}
		}
		n, err := s.portalCountOrders(ctx, hit, portalCount{Field: p.Visitor.Phone.Field, Value: phone, CreatedBy: hit.actor.ID,
			Status: open, Since: s.Engine.Now().UTC().Add(-portalCataloguePhoneWindow)})
		if err != nil {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return ""
		}
		if n >= portalCataloguePhoneMax {
			writeError(w, http.StatusConflict, "order_too_many_open", "Masih ada pesanan dengan nomor ini yang belum diproses. Tunggu sebentar ya.")
			return ""
		}
	}
	res, err := s.Engine.Create(ctx, hit.actor, p.Model, input)
	if err != nil {
		if status, _ := failBody(err); status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return ""
		}
		writeError(w, http.StatusConflict, "order_refused", s.portalCatalogueRefusal(p, err))
		return ""
	}
	name := fmt.Sprint(res.Record["name"])
	// the order is written: a failure from here is a 500 whose resend (same key) makes the receipt (Replay)
	id, url, err := s.portalNewReceipt(ctx, r, hit, name)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("receipt of %s: %w", name, err), nil)
		return ""
	}
	s.portalOpenAudit(ctx, r, hit, p.Model+"/"+name, nil)
	answer(w, name, url)
	return id
}

// portalCatalogueInput builds the order from a visitor's body: the anchor from the link, the visitor keys, the
// fulfilment, the lines and the note. Nothing else of the body is read, never a price or a fee. phone is the
// visitor's normalised phone.
func (s *Server) portalCatalogueInput(ctx context.Context, hit *portalHit, body map[string]any) (input map[string]any, phone string, perr *portalErr) {
	input = map[string]any{}
	if phone, perr = portalVisitorInput(hit.page, body, input); perr != nil {
		return nil, "", perr
	}
	if perr = s.portalCatalogueGoods(ctx, hit, body, input, true); perr != nil {
		return nil, "", perr
	}
	return input, phone, nil
}

// portalCatalogueGoods writes the anchor, the fulfilment (with the address when the value asks for one; needAddress
// refuses its absence), the lines (portalLineInput) and the note into input.
func (s *Server) portalCatalogueGoods(ctx context.Context, hit *portalHit, body, input map[string]any, needAddress bool) *portalErr {
	p := hit.page
	if hit.rec != nil {
		input[p.AnchorField] = hit.rec["name"]
	}
	if fl := p.Fulfil; fl.Field != "" {
		v, isStr := body["fulfilment"].(string)
		if (body["fulfilment"] == nil || (isStr && v == "")) && len(fl.Values) == 1 {
			v, isStr = fl.Values[0], true
		}
		if !isStr || !contains(fl.Values, v) {
			return badBody("fulfilment_value", "Pilih cara pesanan sampai ke Anda.")
		}
		input[fl.Field] = v
		if fl.AddressField != "" && v == fl.AddressWhen {
			addr, perr := portalOpenText(body["address"], true)
			if perr != nil {
				perr.key = "address"
				return perr
			}
			if addr == "" && needAddress {
				return badBody("fulfilment_address", "Isi alamat pengiriman dulu ya.")
			}
			if addr != "" {
				input[fl.AddressField] = addr
			}
		}
	}
	lines, options, perr := s.portalLineInput(ctx, hit, body)
	if perr != nil {
		return perr
	}
	input[p.LinesField] = lines
	if p.Opt.Table != "" {
		input[p.Opt.Table] = options
	}
	return portalNoteField(p, body, input)
}

// portalNewReceipt stores the receipt link of a new order (contract 0109 §3): kind 'receipt', the page's order model
// and the order, 30 days, made by the open link; only the token's hash is kept. url is the only place the token is.
func (s *Server) portalNewReceipt(ctx context.Context, r *http.Request, hit *portalHit, order string) (id, url string, err error) {
	expires := s.Engine.Now().UTC().Add(portalReceiptDays * 24 * time.Hour)
	id, token, err := s.portalInsertLink(pg.WithOrg(ctx, hit.org), portalLinkRow{Org: hit.org, Kind: "receipt", Page: hit.page.Name,
		Model: hit.page.Model, Record: order, CreatedBy: hit.actor.ID, Expires: &expires})
	if err != nil {
		return "", "", err
	}
	return id, s.publicBase(r) + s.portalLinkPath(hit.org, hit.page.Name, token), nil
}

// portalReceiptReissue gives the receipt row id a new token (the old URL stops working) and answers its URL. The row
// keeps its expiry, its record and its revocation.
func (s *Server) portalReceiptReissue(ctx context.Context, r *http.Request, hit *portalHit, id string) (url string, err error) {
	token, hash, err := portalNewToken()
	if err != nil {
		return "", err
	}
	res, err := s.DB.Query(pg.WithOrg(ctx, hit.org), `update rk_portal_links set token_hash = $1
		where id = $2 and org_id = $3 and page = $4 and kind = 'receipt' and created_by = $5 returning id`, hash, id, hit.org, hit.page.Name, hit.actor.ID)
	if err != nil {
		return "", err
	}
	if len(res.Rows) != 1 {
		return "", fmt.Errorf("receipt %s: no row to reissue", id)
	}
	return s.publicBase(r) + s.portalLinkPath(hit.org, hit.page.Name, token), nil
}

// portalReceiptFor is the URL of order's receipt for a resend whose claim committed without an answer: the newest
// receipt row this open link made for it gets a new token, or, when the run stopped before making one, a new row.
func (s *Server) portalReceiptFor(ctx context.Context, r *http.Request, hit *portalHit, order string) (string, error) {
	res, err := s.DB.Query(pg.WithOrg(ctx, hit.org), `select id from rk_portal_links where org_id = $1 and page = $2 and kind = 'receipt'
		and record = $3 and created_by = $4 order by created_at desc, id desc limit 1`, hit.org, hit.page.Name, order, hit.actor.ID)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 1 {
		return s.portalReceiptReissue(ctx, r, hit, fmt.Sprint(res.Rows[0][0]))
	}
	_, url, err := s.portalNewReceipt(ctx, r, hit, order)
	return url, err
}

// portalFakeReceiptURL is a honeypot's receipt URL: a fresh random token that no row holds, so it opens nothing.
func (s *Server) portalFakeReceiptURL(r *http.Request, hit *portalHit) string {
	token, _, err := portalNewToken()
	if err != nil {
		token = strings.Repeat("A", 43)
	}
	return s.publicBase(r) + s.portalLinkPath(hit.org, hit.page.Name, token)
}

// portalFakeName is a honeypot's order name: the model's own naming pattern with a random number, so the answer looks
// like any other (a real order's name already shows the pattern). A pattern this cannot fill without data (a field,
// {ORG}) gives "".
func (s *Server) portalFakeName(model string) string {
	m := s.Engine.Reg().Model(model)
	if m == nil {
		return ""
	}
	pattern := m.Naming
	if m.NamingSeries != "" {
		pattern = m.NamingPattern
	}
	if pattern == "" {
		if m.NamingSeries != "" {
			return ""
		}
		pattern = strings.ToUpper(m.Name) + "-{#####}"
	}
	if strings.Contains(pattern, "{ORG}") {
		return ""
	}
	prefix, suffix, digits := store.RenderSeries(pattern, "", s.Engine.Now().In(s.Engine.Location()))
	if strings.ContainsAny(prefix+suffix, "{}") || digits < 1 {
		return ""
	}
	top := int64(1)
	for i := 0; i < digits && i < 9; i++ {
		top *= 10
	}
	n, err := rand.Int(rand.Reader, big.NewInt(top-1))
	if err != nil {
		return ""
	}
	return store.FormatNumber(prefix, suffix, digits, n.Int64()+1)
}

// msgReceiptNotCancellable is a receipt's 409 order_not_cancellable: the visitor is not at the counter.
const msgReceiptNotCancellable = "Pesanan sudah diproses. Hubungi penjual untuk mengubahnya."

// GET /p/{org}/{page}/{token}/data of a receipt (contract 0109 §3): the order's status and lines and the page's
// receipt fields, nothing else of the record (never the visitor's contact or address), and no menu or form token.
func (s *Server) portalReceiptData(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	ctx := pg.WithOrg(r.Context(), hit.org)
	reg := s.Engine.Reg()
	p, m := hit.page, hit.model
	view := s.portalOrderView(ctx, hit, m, m.Field(p.StatusField), hit.rec)
	delete(view, "guest") // the visitor's name is not a receipt field unless the page lists it
	delete(view, "kind")
	view["fields"] = s.portalFields(ctx, hit.actor, m, p.Receipt, hit.rec)
	out := map[string]any{
		"org":        portalOrg(reg, hit.org),
		"page":       map[string]any{"name": p.Name, "label": p.Label.Text(), "type": p.Type},
		"currency":   portalCurrency(reg, hit.org),
		"expires_at": hit.expires.UTC().Format(time.RFC3339),
		"receipt":    view,
	}
	// the outlet the order was made at, by its title, even when the outlet is switched off since
	if anchor, _ := hit.rec[p.AnchorField].(string); p.Anchored() && anchor != "" {
		if arec, err := s.Engine.Get(ctx, hit.actor, p.AnchorModel, anchor); err == nil {
			out["anchor"] = map[string]any{"title": portalAnchorTitle(reg, p, arec, anchor)}
		}
	}
	s.portalViewed(ctx, r, hit, "receipt")
	writeJSON(w, http.StatusOK, out)
}

// POST /p/{org}/{page}/{token}/cancel: the receipt's holder takes back its own order while it is open and at most
// 2 minutes old, as the receipt's actor portal:<receipt id>. Bucket "po:"+receipt id. Any other link answers 404.
func (s *Server) portalReceiptCancel(w http.ResponseWriter, r *http.Request) {
	portalHeaders(w, false)
	hit, status, err := s.portalResolve(r)
	if status != http.StatusOK {
		s.portalMiss(w, status, err, hit)
		return
	}
	if hit.kind != "receipt" {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	if _, err := s.portal.Wait(r.Context(), "po:"+hit.id, portalOrderLinkRate); err != nil {
		s.portalMiss(w, http.StatusTooManyRequests, err, nil)
		return
	}
	if hit.page.Type == "booking" { // contract 0130 §5
		s.portalBookingCancel(w, r, hit)
		return
	}
	order := hit.rec["name"]
	s.portalCancel(w, r, hit, fmt.Sprint(order), func(rec store.Record) bool { return rec["name"] == order }, msgReceiptNotCancellable)
}
