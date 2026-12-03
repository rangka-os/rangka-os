package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Order pages, second part (contract 0073 §9): options per line (the 0048 §1 shape), "bring later" lines, the estimate
// before sending (the model's own computes, contract 0034), requests to the staff, and the table session: the anchor's
// open document whose lines and totals every phone at the table sees.

const (
	portalOrderMaxOptions  = 12 // options on one line
	portalOrderMaxSession  = 50 // rounds shown on the session view
	portalOrderSessionScan = 20 // open documents looked at per anchor
)

// portalErr is a refusal of a guest's body, written as JSON with its status.
type portalErr struct {
	status         int
	code, msg, key string // key names the visitor key a visitor_* refusal is about
}

func (e *portalErr) write(w http.ResponseWriter, s *Server) {
	if e.status >= 500 {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("%s", e.msg), nil)
		return
	}
	if e.key != "" {
		writeJSON(w, e.status, map[string]any{"error": map[string]any{"code": e.code, "message": e.msg, "key": e.key}})
		return
	}
	writeError(w, e.status, e.code, e.msg)
}

func badBody(code, msg string) *portalErr {
	return &portalErr{status: http.StatusBadRequest, code: code, msg: msg}
}
func conflict(code, msg string) *portalErr {
	return &portalErr{status: http.StatusConflict, code: code, msg: msg}
}

// portalRowLinks lists the link values of a table field's rows (a menu row's option groups, in display order).
func portalRowLinks(v any, link string) []any {
	out := []any{}
	list, _ := v.([]any)
	for _, x := range list {
		row, ok := x.(map[string]any)
		if !ok {
			if sr, ok2 := x.(store.Record); ok2 {
				row = sr
			} else {
				continue
			}
		}
		if s, _ := row[link].(string); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// portalOptGroup is one option group as a guest sees it.
type portalOptGroup struct {
	Title    string           `json:"title"`
	Required bool             `json:"required"`
	Multi    bool             `json:"multi"`
	Max      int              `json:"max"`
	Options  []map[string]any `json:"options"`
}

// portalOptionCatalog is every live option group with its live options: title, required, multi, max, and per option
// name, title and price. Nothing else of either model leaves the kernel.
func (s *Server) portalOptionCatalog(ctx context.Context, hit *portalHit) map[string]*portalOptGroup {
	reg := s.Engine.Reg()
	o := hit.page.Opt
	out := map[string]*portalOptGroup{}
	gm, om := reg.Model(o.GroupModel), reg.Model(o.Model)
	if gm == nil || om == nil {
		return out
	}
	tf := portalShown(gm, o.GroupTitle)
	if tf == nil {
		return out
	}
	groups, _, err := s.Engine.List(ctx, hit.actor, gm.Name, engine.ListOpts{Filter: o.GroupFilter, Limit: 500})
	if err != nil {
		s.logf("portal: option groups: %v", err)
		return out
	}
	for _, g := range groups {
		pg := &portalOptGroup{Title: fmt.Sprint(g[tf.Name]), Options: []map[string]any{}}
		if f := portalShown(gm, o.GroupRequired); f != nil {
			pg.Required = g[f.Name] == true
		}
		if f := portalShown(gm, o.GroupMulti); f != nil {
			pg.Multi = g[f.Name] == true
		}
		if f := portalShown(gm, o.GroupMax); f != nil {
			n, _ := portalNumber(g[f.Name])
			pg.Max = int(n)
		}
		out[fmt.Sprint(g["name"])] = pg
	}
	ot, op, ol := portalShown(om, o.Title), portalShown(om, o.Price), om.Field(o.Link)
	if ot == nil || op == nil || ol == nil {
		return out
	}
	opts, _, err := s.Engine.List(ctx, hit.actor, om.Name, engine.ListOpts{Filter: o.Filter, Sort: "name", Limit: 2000}) // in the order they were made
	if err != nil {
		s.logf("portal: options: %v", err)
		return out
	}
	for _, x := range opts {
		if g := out[fmt.Sprint(x[ol.Name])]; g != nil {
			g.Options = append(g.Options, map[string]any{"name": x["name"], "title": x[ot.Name], "price": x[op.Name]})
		}
	}
	return out
}

// portalLineOptions are the titles of the options rec's options table records for one line key.
func (s *Server) portalLineOptions(ctx context.Context, hit *portalHit, rec store.Record, key string) []any {
	o := hit.page.Opt
	out := []any{}
	om := s.Engine.Reg().Model(o.Model)
	ot := portalShown(om, o.Title)
	list, _ := rec[o.Table].([]any)
	for _, x := range list {
		row, ok := x.(map[string]any)
		if !ok {
			if sr, ok2 := x.(store.Record); ok2 {
				row = sr
			} else {
				continue
			}
		}
		if fmt.Sprint(row[o.Line]) != key || ot == nil {
			continue
		}
		if opt, err := s.Engine.Get(ctx, hit.actor, om.Name, fmt.Sprint(row[o.Option])); err == nil {
			out = append(out, opt[ot.Name])
		}
	}
	return out
}

// portalOrderInput builds the order record from a guest's body: the anchor from the link, only the declared fields,
// and the lines of portalLineInput. It never reads a price, an anchor or any other field from the body. visitor false
// (an estimate, which writes nothing) leaves the visitor out, so a required phone not yet typed does not refuse it.
func (s *Server) portalOrderInput(ctx context.Context, hit *portalHit, body map[string]any, visitor bool) (map[string]any, *portalErr) {
	p := hit.page
	lines, options, perr := s.portalLineInput(ctx, hit, body)
	if perr != nil {
		return nil, perr
	}
	input := map[string]any{p.AnchorField: hit.rec["name"], p.LinesField: lines}
	if p.Opt.Table != "" {
		input[p.Opt.Table] = options
	}
	if p.ReqField != "" {
		input[p.ReqField] = p.ReqOrder
	}
	if visitor {
		if _, perr := portalVisitorInput(p, body, input); perr != nil {
			return nil, perr
		}
	}
	if perr := portalNoteField(p, body, input); perr != nil {
		return nil, perr
	}
	return input, nil
}

// portalLineInput reads body.lines into the page's lines rows and options rows: items from the menu (portalMenuIndex),
// line keys L1, L2… from the kernel, and options checked against the item's own groups (the group's required, multi
// and max). It never reads a price from the body.
func (s *Server) portalLineInput(ctx context.Context, hit *portalHit, body map[string]any) (lines, options []any, perr *portalErr) {
	p := hit.page
	raw, _ := body["lines"].([]any)
	if len(raw) == 0 {
		return nil, nil, badBody("order_empty", "Pilih minimal satu menu.")
	}
	if len(raw) > portalOrderMaxLines {
		return nil, nil, badBody("order_too_long", fmt.Sprintf("Maksimal %d baris dalam satu pesanan.", portalOrderMaxLines))
	}
	menu, err := s.portalMenuIndex(ctx, hit)
	if err != nil {
		return nil, nil, &portalErr{status: 500, msg: err.Error()}
	}
	var catalog map[string]*portalOptGroup
	optGroup := map[string]string{}
	if p.Opt.Model != "" {
		catalog = s.portalOptionCatalog(ctx, hit)
		for gname, g := range catalog {
			for _, o := range g.Options {
				optGroup[fmt.Sprint(o["name"])] = gname
			}
		}
	}
	lines = make([]any, 0, len(raw))
	options = []any{}
	for i, x := range raw {
		l, _ := x.(map[string]any)
		item, _ := l["item"].(string)
		qty, isNum := l["qty"].(float64)
		row := menu[item]
		switch {
		case row == nil:
			return nil, nil, conflict("order_item_unavailable", "Ada menu yang sudah tidak tersedia. Muat ulang menu lalu coba lagi.")
		case row["sold_out"] == true:
			return nil, nil, conflict("order_item_sold_out", fmt.Sprintf("%v sedang habis.", row["title"]))
		case !isNum || qty != math.Trunc(qty) || qty < 1 || qty > portalOrderMaxQty:
			return nil, nil, badBody("order_qty", fmt.Sprintf("Jumlah per menu 1 sampai %d.", portalOrderMaxQty))
		}
		line := map[string]any{p.LinesItem: item, p.LinesQty: qty}
		key := fmt.Sprintf("L%d", i+1)
		if p.LinesKey != "" {
			line[p.LinesKey] = key
		}
		if p.LinesNote != "" {
			note, ok := portalText(l["note"], portalOrderNoteMax)
			if !ok {
				return nil, nil, badBody("order_note", fmt.Sprintf("Catatan maksimal %d huruf.", portalOrderNoteMax))
			}
			line[p.LinesNote] = note
		}
		if p.LinesLater != "" {
			later, isBool := l["later"].(bool)
			if l["later"] != nil && !isBool {
				return nil, nil, badBody("order_later", "later harus true atau false")
			}
			line[p.LinesLater] = later
		}
		chosen, _ := l["options"].([]any)
		if l["options"] != nil && chosen == nil {
			return nil, nil, badBody("order_option", "options harus daftar")
		}
		if len(chosen) > portalOrderMaxOptions {
			return nil, nil, badBody("order_option", fmt.Sprintf("Maksimal %d pilihan per menu.", portalOrderMaxOptions))
		}
		if catalog != nil {
			rowGroups := map[string]bool{}
			if gs, _ := row["groups"].([]any); gs != nil {
				for _, g := range gs {
					rowGroups[fmt.Sprint(g)] = true
				}
			}
			count := map[string]int{}
			seen := map[string]bool{}
			for _, c := range chosen {
				id, _ := c.(string)
				g := optGroup[id]
				if id == "" || g == "" || !rowGroups[g] || seen[id] {
					return nil, nil, conflict("order_option_unavailable", fmt.Sprintf("Pilihan untuk %v sudah berubah. Pilih lagi ya.", row["title"]))
				}
				seen[id] = true
				count[g]++
				options = append(options, map[string]any{p.Opt.Line: key, p.Opt.Option: id})
			}
			gnames := make([]string, 0, len(rowGroups))
			for g := range rowGroups {
				gnames = append(gnames, g)
			}
			sort.Strings(gnames)
			for _, g := range gnames {
				cg := catalog[g]
				if cg == nil {
					continue // a group switched off: nothing to choose
				}
				n := count[g]
				switch {
				case cg.Required && n == 0 && len(cg.Options) > 0:
					return nil, nil, conflict("order_option_required", fmt.Sprintf("Pilih %s untuk %v.", cg.Title, row["title"]))
				case !cg.Multi && n > 1:
					return nil, nil, conflict("order_option_one", fmt.Sprintf("%s untuk %v hanya boleh satu.", cg.Title, row["title"]))
				case cg.Max > 0 && n > cg.Max:
					return nil, nil, conflict("order_option_max", fmt.Sprintf("%s untuk %v maksimal %d.", cg.Title, row["title"], cg.Max))
				}
			}
		} else if len(chosen) > 0 {
			return nil, nil, badBody("order_option", "Halaman ini tidak memakai pilihan menu.")
		}
		lines = append(lines, line)
	}
	return lines, options, nil
}

// portalNoteField copies the guest's note into input when the page declares it. The guest's name is the visitor's
// (portalVisitorInput).
func portalNoteField(p *meta.Portal, body, input map[string]any) *portalErr {
	if p.Note == "" {
		return nil
	}
	v, ok := portalText(body["note"], portalOrderNoteMax)
	if !ok {
		return badBody("order_note", fmt.Sprintf("Maksimal %d huruf.", portalOrderNoteMax))
	}
	input[p.Note] = v
	return nil
}

// POST /p/{org}/{page}/{token}/estimate {lines, …}: the order as the model would compute it, nothing written (contract
// 0034): the page shows the model's subtotal, service and tax, never its own arithmetic.
func (s *Server) portalOrderEstimate(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "order_page", "catalogue")
	if hit == nil {
		return
	}
	if hit.page.Type == "catalogue" { // …/@<slug>/estimate of an anchored catalogue
		s.portalCatalogueEstimateHit(w, r, hit)
		return
	}
	p := hit.page
	if len(p.Estimate) == 0 {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, portalOrderBodyMax)
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	if _, err := s.portal.Wait(r.Context(), "pe:"+hit.id, portalEstimateRate); err != nil { // per link: a stuck phone never starves the room
		s.portalMiss(w, http.StatusTooManyRequests, err, nil)
		return
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	input, perr := s.portalOrderInput(ctx, hit, body, false)
	if perr != nil {
		perr.write(w, s)
		return
	}
	res, err := s.Engine.Compute(ctx, hit.actor, p.Model, input)
	if err != nil {
		if status, _ := failBody(err); status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		writeError(w, http.StatusConflict, "order_refused", portalRefusal(s.Engine.Reg(), hit.page, err))
		return
	}
	m := s.Engine.Reg().Model(p.Model)
	out := []any{}
	for _, n := range p.Estimate {
		if f := portalShown(m, n); f != nil {
			out = append(out, map[string]any{"name": f.Name, "label": fieldLabel(f), "value": res.Record[f.Name]})
		}
	}
	writeJSON(w, 200, map[string]any{"estimate": out})
}

// POST /p/{org}/{page}/{token}/request {kind, about?, note?, guest?}: a request to the staff (call a waiter, ask for
// the bill, ask for held dishes). about names one of this link's own orders.
func (s *Server) portalOrderRequest(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "order_page")
	if hit == nil {
		return
	}
	p := hit.page
	if p.ReqField == "" {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, portalOrderBodyMax)
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	kind, _ := body["kind"].(string)
	if !contains(p.ReqValues, kind) { // refused before the order buckets: it writes nothing
		writeError(w, http.StatusBadRequest, "request_kind", "Permintaan tidak dikenal.")
		return
	}
	if !s.portalOrderBucket(w, r, hit) {
		return
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	m := s.Engine.Reg().Model(p.Model)
	input := map[string]any{p.AnchorField: hit.rec["name"], p.ReqField: kind}
	if about, _ := body["about"].(string); about != "" {
		rec, err := s.Engine.Get(ctx, hit.actor, m.Name, about)
		if p.ReqAbout == "" || err != nil || !s.portalOwnOrder(hit, rec) {
			writeError(w, http.StatusNotFound, "order_unknown", "Pesanan tidak ditemukan.")
			return
		}
		input[p.ReqAbout] = about
	}
	if _, perr := portalVisitorInput(p, body, input); perr != nil {
		perr.write(w, s)
		return
	}
	if perr := portalNoteField(p, body, input); perr != nil {
		perr.write(w, s)
		return
	}
	open, err := s.portalOpenOrders(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	if open >= portalOrderMaxOpen {
		writeError(w, http.StatusConflict, "order_too_many_open", "Permintaan meja ini sudah sampai ke kasir. Tunggu sebentar ya.")
		return
	}
	if recent, err := s.portalRecentOrders(ctx, hit); err != nil || recent >= portalOrderRecentMax {
		if err != nil {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		writeError(w, http.StatusConflict, "order_too_many_recent", "Sudah banyak permintaan dari meja ini dalam 10 menit. Panggil pelayan langsung ya.")
		return
	}
	res, err := s.Engine.Create(ctx, hit.actor, p.Model, input)
	if err != nil {
		if status, _ := failBody(err); status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		writeError(w, http.StatusConflict, "order_refused", portalRefusal(s.Engine.Reg(), hit.page, err))
		return
	}
	name := fmt.Sprint(res.Record["name"])
	if err := store.Audit(ctx, s.DB, hit.org, hit.actor.ID, "portal.request", m.Name+"/"+name, p.Name+" ("+kind+")",
		map[string]any{"page": p.Name, "link": hit.id, "anchor": hit.rec["name"], "kind": kind}); err != nil {
		s.logf("portal: audit request %s: %v", hit.id, err)
	}
	full, err := s.Engine.Get(ctx, hit.actor, m.Name, name)
	if err != nil {
		full = res.Record
	}
	writeJSON(w, http.StatusCreated, map[string]any{"order": s.portalOrderView(ctx, hit, m, m.Field(p.StatusField), full)})
}

// portalSession is the anchor's open document (the table's open bill) as every phone at the table sees it: its lines
// (title, qty, amount), its totals, and the rounds the table sent into it (all phones). nil when the table has none
// open: the next round waits for the staff.
func (s *Server) portalSession(ctx context.Context, hit *portalHit) any {
	reg := s.Engine.Reg()
	p := hit.page
	se := p.Sess
	sm := reg.Model(se.Model)
	if sm == nil {
		return nil
	}
	names, err := s.portalNamesBy(ctx, hit.org, sm, se.Link, fmt.Sprint(hit.rec["name"]), portalOrderSessionScan)
	if err != nil {
		s.logf("portal: session of %v: %v", hit.rec["name"], err)
		return nil
	}
	var doc store.Record
	for _, n := range names {
		rec, err := s.Engine.Get(ctx, hit.actor, sm.Name, n)
		if err != nil || rec[se.Link] != hit.rec["name"] {
			continue
		}
		if se.Filter != "" {
			if ok, err := s.Engine.Holds(ctx, hit.actor, sm.Name, rec, se.Filter, nil); err != nil || !ok {
				continue
			}
		}
		doc = rec
		break
	}
	if doc == nil {
		return nil
	}
	out := map[string]any{"lines": []any{}, "totals": []any{}, "rounds": []any{}}
	if f := sm.Field(se.LinesField); f != nil && f.Type == "table" {
		if cm := reg.Model(f.Of); cm != nil {
			tf, qf, af := portalShown(cm, se.LinesTitle), portalShown(cm, se.LinesQty), portalShown(cm, se.LinesAmount)
			list, _ := doc[f.Name].([]any)
			lines := []any{}
			for _, x := range list {
				row, ok := x.(map[string]any)
				if !ok {
					if sr, ok2 := x.(store.Record); ok2 {
						row = sr
					} else {
						continue
					}
				}
				l := map[string]any{}
				if tf != nil {
					l["title"] = row[tf.Name]
				}
				if qf != nil {
					l["qty"] = row[qf.Name]
				}
				if af != nil {
					l["amount"] = row[af.Name]
				}
				lines = append(lines, l)
			}
			out["lines"] = lines
		}
	}
	totals := []any{}
	for _, n := range se.Totals {
		if f := portalShown(sm, n); f != nil {
			totals = append(totals, map[string]any{"name": f.Name, "label": fieldLabel(f), "value": doc[f.Name]})
		}
	}
	out["totals"] = totals
	m := reg.Model(p.Model)
	if lf := m.Field(se.OrderLink); lf != nil {
		rounds, err := s.portalNamesBy(ctx, hit.org, m, lf.Name, fmt.Sprint(doc["name"]), portalOrderMaxSession)
		if err == nil {
			sort.Strings(rounds) // oldest first; the page shows the newest on top
			sf := m.Field(p.StatusField)
			views := []any{}
			for _, n := range rounds {
				if rec, err := s.Engine.Get(ctx, hit.actor, m.Name, n); err == nil && rec[p.AnchorField] == hit.rec["name"] {
					v := s.portalOrderView(ctx, hit, m, sf, rec)
					v["mine"] = rec["created_by"] == hit.actor.ID
					views = append(views, v)
				}
			}
			out["rounds"] = views
		}
	}
	out["opened"] = strings.TrimSpace(fmt.Sprint(doc["created_at"]))
	return out
}

// portalIdemOpts shapes portalIdempotent for one kind of guest write.
type portalIdemOpts struct {
	Max   int64                                                         // body cap; over it: 413 portal_body_too_large on an open link, else 400 bad_body
	Scope string                                                        // the idempotency actor: hit.actor.ID, or portalIdemScope on open links
	Keep  func(body []byte) []byte                                      // what is stored for a 2xx; nil = the answer as sent
	Again func(w http.ResponseWriter, ctx context.Context, kept []byte) // a "done" replay; nil = write kept as is
	// Own and Replay serve a stale "committed" claim: Own says whether the record the claim made is this visitor's
	// (nil = an order_page's portalOwnOrder), Replay answers with it (nil = the order as a guest sees it).
	Own    func(rec store.Record) bool
	Replay func(w http.ResponseWriter, ctx context.Context, rec store.Record)
}

// portalIdempotent runs a guest's write once per Idempotency-Key (contract 0030 §6 keys, scoped to o.Scope): a resend
// of the same body answers the first result, another body with the key is refused. Without a key the write simply
// runs. The order buckets are spent only by the run that claims the key. The body is read here at most once, under
// o.Max, and run gets a buffered copy: always on an open link (whose run applies no cap of its own), only with a key
// on a token link (whose run caps its own body, as before).
func (s *Server) portalIdempotent(w http.ResponseWriter, r *http.Request, hit *portalHit, o portalIdemOpts, run func(http.ResponseWriter, *http.Request)) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	open := hit.kind == "open"
	if key == "" && !open {
		run(w, r)
		return
	}
	if key != "" && !validIdemKey(key) {
		writeError(w, http.StatusBadRequest, "idempotency_key", "Idempotency-Key must be 1 to 128 printable ASCII characters")
		return
	}
	if open && o.Max <= 0 {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("open page %s: no body cap", hit.page.Name), nil)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, o.Max+1))
	switch {
	case open && err == nil && int64(len(body)) > o.Max:
		writeError(w, http.StatusRequestEntityTooLarge, "portal_body_too_large", "Isian terlalu besar.")
		return
	case err != nil || int64(len(body)) > o.Max:
		msg := "Pesanan terlalu besar."
		if open {
			msg = "Isian tidak bisa dibaca."
		}
		writeError(w, http.StatusBadRequest, "bad_body", msg)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if key == "" {
		run(w, r)
		return
	}
	scope := o.Scope
	if scope == "" {
		scope = hit.actor.ID
	}
	s.pruneIdempotency()
	sum := sha256.Sum256([]byte(r.Method + " " + r.URL.Path + "\n" + string(portalIdemBody(body))))
	hash := hex.EncodeToString(sum[:])
	ctx := pg.WithOrg(r.Context(), hit.org)
	it, err := store.ClaimIdempotency(ctx, s.DB, hit.org, scope, key, hash)
	if err != nil && !errors.Is(err, store.ErrIdemTaken) {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	if err != nil {
		s.portalIdemReplay(w, ctx, hit, it, hash, o)
		return
	}
	cw := &captureWriter{h: http.Header{}}
	k := engine.IdemKey{Org: hit.org, Actor: scope, Key: key, Claim: it.Claim}
	run(cw, r.WithContext(engine.WithIdempotency(r.Context(), k)))
	bg := context.WithoutCancel(ctx)
	if cw.status >= 200 && cw.status < 300 {
		kept := bytes.TrimSpace(cw.buf.Bytes())
		if o.Keep != nil {
			kept = o.Keep(kept)
		}
		if err := store.FinishIdempotency(bg, s.DB, hit.org, scope, key, it.Claim, cw.status, json.RawMessage(kept)); err != nil {
			s.logf("portal: idempotency answer %s: %v", hit.id, err)
		}
	} else if err := store.ReleaseIdempotency(bg, s.DB, hit.org, scope, key, it.Claim); err != nil {
		s.logf("portal: idempotency release %s: %v", hit.id, err)
	}
	cw.flush(w)
}

// portalIdemBody is the body as the idempotency hash reads it: canonicalBody without the form token and the honeypot,
// so a resend after the page refetched its form token is the same write, not idempotency_conflict.
func portalIdemBody(body []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) == nil && m != nil {
		_, hasForm := m["form"]
		_, hasWebsite := m["website"]
		if hasForm || hasWebsite {
			delete(m, "form")
			delete(m, "website")
			trimmed, _ := json.Marshal(m)
			return canonicalBody(trimmed, trimmed)
		}
	}
	return canonicalBody(body, body)
}

// portalNamesBy are the names of the newest records of m whose field equals value, at most limit (store.FindBy reads
// only the first two rows, which a table with past bills outgrows).
func (s *Server) portalNamesBy(ctx context.Context, org string, m *meta.Model, field, value string, limit int) ([]string, error) {
	f := m.Field(field)
	if f == nil {
		return nil, fmt.Errorf("model %s has no field %s", m.Name, field)
	}
	col := "(x->>" + pg.QuoteLiteral(f.Name) + ")"
	if store.IsColumn(f) {
		col = pg.QuoteIdent(f.Name)
	}
	q := fmt.Sprintf("select name from %s where org_id = $1 and %s = $2 order by created_at desc, name desc limit %d",
		pg.QuoteIdent(store.TableName(m.Name)), col, limit)
	res, err := s.DB.Query(ctx, q, org, value)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, row := range res.Rows {
		out = append(out, fmt.Sprint(row[0]))
	}
	return out, nil
}

// portalIdemReplay answers a resent guest write in the page's own shape and words: the stored answer (or again's
// answer from it, when again is set), or the order as a guest sees it when only the record was kept, or "still
// running". Never a raw record (staff fields) or an English message (idemReplay is for members).
func (s *Server) portalIdemReplay(w http.ResponseWriter, ctx context.Context, hit *portalHit, it *store.Idem, hash string, o portalIdemOpts) {
	again := o.Again
	what := "Pesanan"
	if hit.kind == "open" {
		what = "Kiriman"
	}
	switch {
	case it.Hash != hash:
		writeError(w, http.StatusConflict, "idempotency_conflict", what+" ini sudah dikirim dengan isi lain. Muat ulang halaman.")
	case it.State == "done":
		w.Header().Set("Idempotency-Replayed", "true")
		if again != nil {
			again(w, ctx, it.Response)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(it.Status)
		w.Write(append(it.Response, '\n'))
	case it.State == "committed" && time.Since(it.Created) >= store.IdempotencyStale:
		model, name, ok := strings.Cut(it.Target, "/")
		m := s.Engine.Reg().Model(hit.page.Model)
		unknown := func() {
			if hit.kind == "open" {
				writeError(w, http.StatusConflict, "order_unknown", "Kiriman belum bisa dipastikan. Coba lagi nanti.")
				return
			}
			writeError(w, http.StatusConflict, "order_unknown", "Pesanan belum bisa dipastikan. Lihat tagihan meja sebelum mengirim lagi.")
		}
		if !ok || m == nil || model != m.Name {
			unknown()
			return
		}
		rec, err := s.Engine.Get(ctx, hit.actor, m.Name, name)
		own := s.portalOwnOrder
		if o.Own != nil {
			own = func(_ *portalHit, rec store.Record) bool { return o.Own(rec) }
		}
		if err != nil || !own(hit, rec) {
			unknown()
			return
		}
		w.Header().Set("Idempotency-Replayed", "true")
		if o.Replay != nil {
			o.Replay(w, ctx, rec)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"order": s.portalOrderView(ctx, hit, m, m.Field(hit.page.StatusField), rec)})
	default:
		w.Header().Set("Retry-After", idemRetrySecond)
		msg := "Pesananmu masih diproses. Tunggu sebentar."
		if hit.kind == "open" {
			msg = "Kirimanmu masih diproses. Tunggu sebentar."
		}
		writeError(w, http.StatusConflict, "order_in_progress", msg)
	}
}
