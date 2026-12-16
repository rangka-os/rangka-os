package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

// Booking pages (contract 0130): a visitor on an open page picks a service, a resource and a start of the page's slot
// grid and gets one booking record and a receipt link. No two visitors get one slot: the create checks the held
// bookings under a transaction-level advisory lock, in the insert's own transaction (engine.WithInsertCheck).

const (
	portalBookingBodyMax  = 8 << 10
	portalBookingListMax  = 100 // services and resources on one page
	portalBookingPhoneMax = 3   // upcoming held bookings per visitor phone on one open link
	portalBookingHeldScan = 2000
	portalBookingLockSalt = 130 // hashtextextended seed of the booking lock: the contract's number

	msgBookingRefused        = "Reservasi belum bisa dikirim. Coba lagi sebentar."
	msgBookingTaken          = "Jam itu baru saja diambil orang lain. Pilih jam lain ya."
	msgBookingNotCancellable = "Reservasi sudah tidak bisa dibatalkan di sini. Hubungi kami untuk mengubahnya."
)

// errBookingTaken is the insert check's refusal: the slot is held up to its capacity.
var errBookingTaken = errors.New("portal: booking slot taken")

func (s *Server) portalBookingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /p/{org}/{page}/slots", s.portalBookingSlots)
	mux.HandleFunc("GET /p/{org}/{page}/{token}/slots", s.portalBookingSlots)
	mux.HandleFunc("POST /p/{org}/{page}/book", s.portalBookingBook)
	mux.HandleFunc("POST /p/{org}/{page}/{token}/book", s.portalBookingBook)
}

// ---- the slot grid (pure) ----

// bookingSlot is one bookable start and its end.
type bookingSlot struct{ Start, End time.Time }

// bookingWeekday is the slots.hours key of day.
func bookingWeekday(day time.Time) string { return meta.PortalWeekdays[(int(day.Weekday())+6)%7] }

// bookingStarts are the starts of day (any time of that date in its location) for a booking of length minutes: in
// each window of the day's hours, from its start every step minutes while the booking still ends inside the window.
func bookingStarts(b meta.PortalBooking, day time.Time, length int) []bookingSlot {
	if length < meta.PortalBookingMinMinutes || length > meta.PortalBookingMaxMinutes || b.Step <= 0 {
		return nil
	}
	y, mo, d := day.Date()
	loc := day.Location()
	var out []bookingSlot
	for _, w := range b.Hours[bookingWeekday(day)] {
		for m := w.Start; m+length <= w.End; m += b.Step {
			st := time.Date(y, mo, d, m/60, m%60, 0, 0, loc)
			out = append(out, bookingSlot{st, st.Add(time.Duration(length) * time.Minute)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// bookingDays are the dates (YYYY-MM-DD) a visitor may book from now: today and the next days-1, those with opening
// hours and not in closed.
func bookingDays(b meta.PortalBooking, now time.Time, closed map[string]bool) []string {
	out := []string{}
	y, mo, d := now.Date()
	for i := 0; i < b.Days; i++ {
		day := time.Date(y, mo, d+i, 12, 0, 0, 0, now.Location())
		key := day.Format("2006-01-02")
		if len(b.Hours[bookingWeekday(day)]) > 0 && !closed[key] {
			out = append(out, key)
		}
	}
	return out
}

// bookingSlotOK reports whether start is a start of the page's grid for a booking of length minutes: on an offered
// day (in the window of b.Days from now, with hours, not closed), on a step of a window, and at least b.Lead minutes
// after now. It answers the slot.
func bookingSlotOK(b meta.PortalBooking, now, start time.Time, length int, closed map[string]bool) (bookingSlot, bool) {
	start = start.In(now.Location())
	if start.Before(now.Add(time.Duration(b.Lead) * time.Minute)) {
		return bookingSlot{}, false
	}
	key := start.Format("2006-01-02")
	if !contains(bookingDays(b, now, closed), key) {
		return bookingSlot{}, false
	}
	for _, sl := range bookingStarts(b, start, length) {
		if sl.Start.Equal(start) {
			return sl, true
		}
	}
	return bookingSlot{}, false
}

// ---- reads ----

// bookingChoice is one offered service or resource.
type bookingChoice struct {
	Name, Title string
	Duration    int // a service's minutes
	Price       any // a service's price, when the page shows one
}

// bookingServices are the services the page offers: at most 100 that pass the filter, by title, each with a duration
// of 5 to 720 whole minutes.
func (s *Server) bookingServices(ctx context.Context, hit *portalHit) ([]bookingChoice, error) {
	b := hit.page.Booking
	if !b.HasService() {
		return nil, nil
	}
	sm := s.Engine.Reg().Model(b.ServiceModel)
	tf, df := portalShown(sm, b.ServiceTitle), sm.Field(b.ServiceDuration)
	if tf == nil || df == nil {
		return []bookingChoice{}, nil
	}
	pf := portalShown(sm, b.ServicePrice)
	rows, _, err := s.Engine.List(ctx, hit.actor, sm.Name, engine.ListOpts{Filter: b.ServiceFilter, Sort: tf.Name, Limit: portalBookingListMax})
	if err != nil {
		return nil, err
	}
	out := []bookingChoice{}
	for _, row := range rows {
		n, ok := portalNumber(row[df.Name])
		if !ok || n != float64(int(n)) || int(n) < meta.PortalBookingMinMinutes || int(n) > meta.PortalBookingMaxMinutes {
			continue
		}
		c := bookingChoice{Name: fmt.Sprint(row["name"]), Title: fmt.Sprint(row[tf.Name]), Duration: int(n)}
		if pf != nil {
			c.Price = row[pf.Name]
		}
		out = append(out, c)
	}
	return out, nil
}

// bookingResources are the resources the page offers: at most 100 that pass the filter, by title, only the link's
// anchor's when resource.anchor is declared.
func (s *Server) bookingResources(ctx context.Context, hit *portalHit) ([]bookingChoice, error) {
	b := hit.page.Booking
	if !b.HasResource() {
		return nil, nil
	}
	rm := s.Engine.Reg().Model(b.ResourceModel)
	tf := portalShown(rm, b.ResourceTitle)
	if tf == nil {
		return []bookingChoice{}, nil
	}
	filter := b.ResourceFilter
	if b.ResourceAnchor != "" {
		if hit.rec == nil || rm.Field(b.ResourceAnchor) == nil {
			return []bookingChoice{}, nil
		}
		cond := b.ResourceAnchor + " == " + strconv.Quote(fmt.Sprint(hit.rec["name"]))
		if strings.TrimSpace(filter) != "" {
			cond = "(" + filter + ") && " + cond
		}
		filter = cond
	}
	rows, _, err := s.Engine.List(ctx, hit.actor, rm.Name, engine.ListOpts{Filter: filter, Sort: tf.Name, Limit: portalBookingListMax})
	if err != nil {
		return nil, err
	}
	out := []bookingChoice{}
	for _, row := range rows {
		out = append(out, bookingChoice{Name: fmt.Sprint(row["name"]), Title: fmt.Sprint(row[tf.Name])})
	}
	return out, nil
}

func bookingFind(list []bookingChoice, name string) *bookingChoice {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// bookingCol is the SQL of field f of a model table: its column, or its jsonb value (a datetime cast to timestamptz).
func bookingCol(f *meta.Field) string {
	if store.IsColumn(f) {
		return pg.QuoteIdent(f.Name)
	}
	c := "(x->>" + pg.QuoteLiteral(f.Name) + ")"
	if f.Type == "datetime" {
		return c + "::timestamptz"
	}
	if f.Type == "date" {
		return c + "::date"
	}
	return c
}

// bookingClosed are the closed dates (closed.model) from day from to day to, both YYYY-MM-DD, inclusive.
func (s *Server) bookingClosed(ctx context.Context, hit *portalHit, from, to string) (map[string]bool, error) {
	b := hit.page.Booking
	out := map[string]bool{}
	cm := s.Engine.Reg().Model(b.ClosedModel)
	if cm == nil {
		return out, nil
	}
	f := cm.Field(b.ClosedDate)
	if f == nil {
		return out, nil
	}
	col := bookingCol(f)
	res, err := s.DB.Query(ctx, fmt.Sprintf(`select to_char(%s, 'YYYY-MM-DD') from %s where org_id = $1 and %s >= $2::date and %s <= $3::date`,
		col, pg.QuoteIdent(store.TableName(cm.Name)), col, col), hit.org, from, to)
	if err != nil {
		return nil, err
	}
	for _, row := range res.Rows {
		if d, ok := row[0].(string); ok {
			out[d] = true
		}
	}
	return out, nil
}

// bookingThing names what one booking holds (contract 0130 §2): the resource, else the anchor, else the business.
// It keys the advisory lock and scopes the held count.
type bookingThing struct{ Resource, Anchor string }

func (t bookingThing) key(org, model string) string {
	switch {
	case t.Resource != "":
		return "rk_booking|" + org + "|" + model + "|r:" + t.Resource
	case t.Anchor != "":
		return "rk_booking|" + org + "|" + model + "|a:" + t.Anchor
	}
	return "rk_booking|" + org + "|" + model
}

// pgQuerier is a pool or a transaction.
type pgQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (*pg.Result, error)
}

// bookingHeldWhere is the where clause (from $1 = org) of the held bookings of the page's model on thing: not of the
// cancel status, not a cancelled document, on the resource when thing names one, else on the anchor when it names one.
func (s *Server) bookingHeldWhere(p *meta.Portal, m *meta.Model, t bookingThing, args []any) (string, []any) {
	q := "org_id = $1"
	if sf := m.Field(p.StatusField); sf != nil && p.StatusCancel != "" {
		args = append(args, p.StatusCancel)
		q += fmt.Sprintf(" and %s is distinct from $%d", bookingCol(sf), len(args))
	}
	if m.IsSubmittable {
		q += " and docstatus <> 2"
	}
	if f := m.Field(p.Booking.ResourceField); t.Resource != "" && f != nil {
		args = append(args, t.Resource)
		q += fmt.Sprintf(" and %s = $%d", bookingCol(f), len(args))
	} else if f := m.Field(p.AnchorField); t.Anchor != "" && f != nil {
		args = append(args, t.Anchor)
		q += fmt.Sprintf(" and %s = $%d", bookingCol(f), len(args))
	}
	return q, args
}

// bookingHeld counts the held bookings on thing that overlap [start, end).
func (s *Server) bookingHeld(ctx context.Context, db pgQuerier, hit *portalHit, t bookingThing, start, end time.Time) (int, error) {
	p := hit.page
	m := s.Engine.Reg().Model(p.Model)
	sf, ef := m.Field(p.Booking.Start), m.Field(p.Booking.End)
	if sf == nil || ef == nil {
		return 0, fmt.Errorf("booking %s: start or end field missing", p.Name)
	}
	where, args := s.bookingHeldWhere(p, m, t, []any{hit.org})
	args = append(args, end.UTC(), start.UTC())
	q := fmt.Sprintf("select count(*) from %s where %s and %s < $%d and %s > $%d", pg.QuoteIdent(store.TableName(m.Name)), where,
		bookingCol(sf), len(args)-1, bookingCol(ef), len(args))
	res, err := db.Query(ctx, q, args...)
	if err != nil || len(res.Rows) != 1 {
		return 0, err
	}
	n, _ := portalNumber(res.Rows[0][0])
	return int(n), nil
}

// bookingSpan is one held booking: its time and the resource it holds.
type bookingSpan struct {
	Start, End time.Time
	Resource   string
}

// bookingSpans are the held bookings of the link's anchor (or the whole model) that overlap [from, to), at most 2000.
func (s *Server) bookingSpans(ctx context.Context, hit *portalHit, from, to time.Time) ([]bookingSpan, error) {
	p := hit.page
	m := s.Engine.Reg().Model(p.Model)
	sf, ef := m.Field(p.Booking.Start), m.Field(p.Booking.End)
	if sf == nil || ef == nil {
		return nil, fmt.Errorf("booking %s: start or end field missing", p.Name)
	}
	t := bookingThing{}
	if hit.rec != nil && !p.Booking.HasResource() {
		t.Anchor = fmt.Sprint(hit.rec["name"])
	}
	where, args := s.bookingHeldWhere(p, m, t, []any{hit.org})
	rcol := "''"
	if rf := m.Field(p.Booking.ResourceField); p.Booking.HasResource() && rf != nil {
		rcol = "coalesce(" + bookingCol(rf) + ", '')"
	}
	args = append(args, to.UTC(), from.UTC())
	q := fmt.Sprintf("select %s, %s, %s from %s where %s and %s < $%d and %s > $%d limit %d", bookingCol(sf), bookingCol(ef), rcol,
		pg.QuoteIdent(store.TableName(m.Name)), where, bookingCol(sf), len(args)-1, bookingCol(ef), len(args), portalBookingHeldScan)
	res, err := s.DB.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := make([]bookingSpan, 0, len(res.Rows))
	for _, row := range res.Rows {
		st, ok1 := row[0].(time.Time)
		en, ok2 := row[1].(time.Time)
		if !ok1 || !ok2 {
			continue
		}
		out = append(out, bookingSpan{st, en, fmt.Sprint(row[2])})
	}
	return out, nil
}

// bookingFree reports whether a slot has room on resource (or, for "", on the page's anchor or business) given the
// held spans.
func bookingFree(spans []bookingSpan, sl bookingSlot, resource string, capacity int) bool {
	n := 0
	for _, sp := range spans {
		if (resource == "" || sp.Resource == resource) && sp.Start.Before(sl.End) && sp.End.After(sl.Start) {
			n++
		}
	}
	return n < capacity
}

// ---- GET {base}/data ----

func (s *Server) portalBookingData(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	ctx := pg.WithOrg(r.Context(), hit.org)
	reg := s.Engine.Reg()
	p := hit.page
	b := p.Booking
	services, err := s.bookingServices(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	resources, err := s.bookingResources(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	form, err := s.portalForm(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("form token: %w", err), nil)
		return
	}
	now := s.Engine.Now().In(s.Engine.Location())
	last := now.AddDate(0, 0, b.Days-1)
	closed, err := s.bookingClosed(ctx, hit, now.Format("2006-01-02"), last.Format("2006-01-02"))
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	out := map[string]any{
		"org":           portalOrg(reg, hit.org),
		"page":          map[string]any{"name": p.Name, "label": p.Label.Text(), "type": p.Type},
		"visitor":       portalBookingVisitor(p, reg.Model(p.Model)),
		"fields":        map[string]any{"note": p.Note != ""},
		"currency":      portalCurrency(reg, hit.org),
		"form":          form,
		"cancel_before": b.CancelBefore,
		"slots": map[string]any{"length": b.Length, "step": b.Step, "days": bookingDays(b, now, closed),
			"timezone": s.Engine.Location().String()},
		"limits": map[string]any{"text": portalTextMax, "note": portalOrderNoteMax, "body": portalBookingBodyMax},
	}
	if hit.rec != nil {
		out["anchor"] = map[string]any{"title": portalAnchorTitle(reg, p, hit.rec, fmt.Sprint(hit.rec["name"]))}
	}
	if c := p.Consent.Text(); c != "" { // contract 0129 §3 beside 0130
		out["consent"] = c
	}
	if b.HasService() {
		list := []any{}
		for _, c := range services {
			e := map[string]any{"name": c.Name, "title": c.Title, "duration": c.Duration}
			if c.Price != nil {
				e["price"] = c.Price
			}
			list = append(list, e)
		}
		out["services"] = list
	}
	if b.HasResource() {
		list := []any{}
		for _, c := range resources {
			list = append(list, map[string]any{"name": c.Name, "title": c.Title})
		}
		out["resources"] = list
		out["any"] = b.ResourceAny
		out["resource_label"] = s.bookingResourceNoun(hit)
	}
	s.portalViewed(ctx, r, hit, "page")
	writeJSON(w, http.StatusOK, out)
}

// ---- GET {base}/slots ----

// GET {base}/slots?date=&service=&resource=: the starts of one day and whether each is free.
func (s *Server) portalBookingSlots(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "booking")
	if hit == nil {
		return
	}
	if hit.kind != "open" {
		s.portalMiss(w, http.StatusNotFound, nil, nil)
		return
	}
	if !s.portalOpenBucket(w, r, "poe:"+hit.addr, portalOpenEstimateRate) {
		return
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	q := r.URL.Query()
	b := hit.page.Booking
	length, resources, perr := s.bookingPick(ctx, hit, q.Get("service"), q.Get("resource"), true)
	if perr != nil {
		perr.write(w, s)
		return
	}
	loc := s.Engine.Location()
	date := q.Get("date")
	day, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil || len(date) != 10 {
		writeError(w, http.StatusBadRequest, "booking_slot", "Tanggal tidak valid (TTTT-BB-HH).")
		return
	}
	now := s.Engine.Now().In(loc)
	slots := []any{}
	closed, err := s.bookingClosed(ctx, hit, date, date)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, err, nil)
		return
	}
	if contains(bookingDays(b, now, closed), date) {
		starts := bookingStarts(b, day.Add(12*time.Hour), length)
		var spans []bookingSpan
		if len(starts) > 0 {
			if spans, err = s.bookingSpans(ctx, hit, starts[0].Start, starts[len(starts)-1].End); err != nil {
				s.portalMiss(w, http.StatusInternalServerError, err, nil)
				return
			}
		}
		earliest := now.Add(time.Duration(b.Lead) * time.Minute)
		for _, sl := range starts {
			free := !sl.Start.Before(earliest)
			if free {
				free = false
				for _, res := range resources {
					if bookingFree(spans, sl, res, b.Capacity) {
						free = true
						break
					}
				}
			}
			slots = append(slots, map[string]any{"start": sl.Start.Format(time.RFC3339), "end": sl.End.Format(time.RFC3339), "free": free})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"date": date, "length": length, "slots": slots})
}

// bookingPick resolves the service and resource a visitor names: the booking's length and the resources to try ([""]
// on a page without resources). A page with services needs one of them; with resources, one offered, or none when
// listing (every offered one) or when the page allows any. Refusals: 400 booking_service, 409
// booking_service_unavailable (it exists but is no longer offered), 400 booking_resource.
func (s *Server) bookingPick(ctx context.Context, hit *portalHit, service, resource string, listing bool) (int, []string, *portalErr) {
	b := hit.page.Booking
	length := b.Length
	if b.HasService() {
		list, err := s.bookingServices(ctx, hit)
		if err != nil {
			return 0, nil, &portalErr{status: 500, msg: err.Error()}
		}
		c := bookingFind(list, service)
		if c == nil {
			if service != "" && len(service) <= 140 {
				if _, err := s.Engine.Get(ctx, hit.actor, b.ServiceModel, service); err == nil {
					return 0, nil, conflict("booking_service_unavailable", "Layanan itu sedang tidak tersedia. Pilih layanan lain ya.")
				}
			}
			return 0, nil, badBody("booking_service", "Pilih layanan dulu ya.")
		}
		length = c.Duration
	}
	if !b.HasResource() {
		return length, []string{""}, nil
	}
	list, err := s.bookingResources(ctx, hit)
	if err != nil {
		return 0, nil, &portalErr{status: 500, msg: err.Error()}
	}
	if resource == "" {
		if !listing && !b.ResourceAny {
			return 0, nil, badBody("booking_resource", "Pilih "+strings.ToLower(s.bookingResourceNoun(hit))+" dulu ya.")
		}
		names := make([]string, 0, len(list))
		for _, c := range list {
			names = append(names, c.Name)
		}
		return length, names, nil
	}
	if bookingFind(list, resource) == nil {
		return 0, nil, badBody("booking_resource", "Pilihan "+strings.ToLower(s.bookingResourceNoun(hit))+" tidak tersedia. Pilih yang lain ya.")
	}
	return length, []string{resource}, nil
}

// bookingResourceNoun is the resource model's label ("Kursi", "Lapangan").
func (s *Server) bookingResourceNoun(hit *portalHit) string {
	if rm := s.Engine.Reg().Model(hit.page.Booking.ResourceModel); rm != nil && rm.Label.Text() != "" {
		return rm.Label.Text()
	}
	return "Tempat"
}

// ---- POST {base}/book ----

// POST {base}/book {start, service?, resource?, visitor, note?, form, website} → 201 {name, url}.
func (s *Server) portalBookingBook(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "booking")
	if hit == nil {
		return
	}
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
		Max:   portalBookingBodyMax,
		Scope: scope,
		Keep: func(b []byte) []byte { // the name and the receipt row, never the receipt's token
			var k portalCatalogueKept
			json.Unmarshal(b, &k)
			k.Receipt = receipt
			out, _ := json.Marshal(k)
			return out
		},
		Again: func(w http.ResponseWriter, ctx context.Context, kept []byte) {
			var k portalCatalogueKept
			if err := json.Unmarshal(kept, &k); err != nil {
				s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("booking replay: %w", err), nil)
				return
			}
			if k.Receipt == "" {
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
		receipt = s.portalBookingCreate(w, r, hit, answer)
	})
}

// portalBookingCreate runs the checks in order (guard, visitor, note, service, resource, slot, the phone's upcoming
// bookings), creates the booking under the insert check, its receipt and the audit row, and answers. It returns the
// receipt row's id ("" when none was made).
func (s *Server) portalBookingCreate(w http.ResponseWriter, r *http.Request, hit *portalHit, answer func(http.ResponseWriter, string, string)) string {
	p := hit.page
	b := p.Booking
	body, honey, ok := s.portalOpenGuard(w, r, hit, p.DailyMax)
	if !ok {
		return ""
	}
	if honey {
		answer(w, s.portalFakeName(p.Model), s.portalFakeReceiptURL(r, hit))
		return ""
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	input := map[string]any{}
	if hit.rec != nil {
		input[p.AnchorField] = hit.rec["name"]
	}
	phone, perr := portalVisitorInput(p, body, input)
	if perr == nil {
		perr = portalNoteField(p, body, input)
	}
	service, _ := body["service"].(string)
	resource, _ := body["resource"].(string)
	var length int
	var candidates []string
	if perr == nil {
		length, candidates, perr = s.bookingPick(ctx, hit, service, resource, false)
	}
	consent := p.Consent.Text()
	if perr == nil && consent != "" && body["consent"] != true { // contract 0129 §3 beside 0130
		perr = &portalErr{status: http.StatusBadRequest, code: "portal_consent", key: "consent", msg: msgConsent}
	}
	if perr != nil {
		perr.write(w, s)
		return ""
	}
	if b.HasService() {
		input[b.ServiceField] = service
	}
	loc := s.Engine.Location()
	now := s.Engine.Now().In(loc)
	startText, _ := body["start"].(string)
	start, err := time.Parse(time.RFC3339, startText)
	var slot bookingSlot
	if err == nil {
		closed, cerr := s.bookingClosed(ctx, hit, start.In(loc).Format("2006-01-02"), start.In(loc).Format("2006-01-02"))
		if cerr != nil {
			s.portalMiss(w, http.StatusInternalServerError, cerr, nil)
			return ""
		}
		slot, ok = bookingSlotOK(b, now, start, length, closed)
	}
	if err != nil || !ok {
		writeError(w, http.StatusBadRequest, "booking_slot", "Jam itu tidak bisa dipesan. Pilih jam dari daftar ya.")
		return ""
	}
	input[b.Start], input[b.End] = slot.Start.UTC().Format(time.RFC3339), slot.End.UTC().Format(time.RFC3339)
	if phone != "" {
		n, err := s.bookingUpcoming(ctx, hit, phone)
		if err != nil {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return ""
		}
		if n >= portalBookingPhoneMax {
			writeError(w, http.StatusConflict, "booking_too_many", "Nomor ini sudah punya 3 reservasi yang akan datang. Hubungi kami untuk menambah.")
			return ""
		}
	}
	// with any, the offered resources in title order: the first whose check passes under its lock gets the booking.
	// A quick read skips the ones already full; the lock decides.
	var spans []bookingSpan
	if len(candidates) > 1 {
		if spans, err = s.bookingSpans(ctx, hit, slot.Start, slot.End); err != nil {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return ""
		}
	}
	var res *engine.Result
	for _, cand := range candidates {
		if len(candidates) > 1 && !bookingFree(spans, slot, cand, b.Capacity) {
			continue
		}
		in := input
		thing := bookingThing{Resource: cand}
		if cand != "" {
			in = make(map[string]any, len(input)+1)
			for k, v := range input {
				in[k] = v
			}
			in[b.ResourceField] = cand
		} else if hit.rec != nil {
			thing.Anchor = fmt.Sprint(hit.rec["name"])
		}
		lockCtx := engine.WithInsertLock(ctx, p.Model, s.bookingLock(hit, thing)) // contract 0160 §4: before any record read
		res, err = s.Engine.Create(engine.WithInsertCheck(lockCtx, p.Model, s.bookingCheck(hit, thing, slot)), hit.actor, p.Model, in)
		if errors.Is(err, errBookingTaken) {
			res = nil
			continue
		}
		break
	}
	if err != nil && !errors.Is(err, errBookingTaken) {
		if status, _ := failBody(err); status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return ""
		}
		msg, matched := portalRuleMessage(s.Engine.Reg(), p, err)
		if !matched {
			msg = msgBookingRefused
		}
		writeError(w, http.StatusConflict, "booking_refused", msg)
		return ""
	}
	if res == nil {
		writeError(w, http.StatusConflict, "booking_taken", msgBookingTaken)
		return ""
	}
	name := fmt.Sprint(res.Record["name"])
	// the booking is written: a failure from here is a 500 whose resend (same key) makes the receipt (Replay)
	id, url, err := s.portalNewReceipt(ctx, r, hit, name)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("receipt of %s: %w", name, err), nil)
		return ""
	}
	var extra map[string]any
	if consent != "" {
		extra = map[string]any{"consent": portalConsentHash(consent)}
	}
	s.portalOpenAudit(ctx, r, hit, p.Model+"/"+name, extra)
	s.Engine.NoticePortalBooked(ctx, hit.org, p.Notify, p.Label.Text(), p.Model, name) // contract 0129 §4 beside 0130
	answer(w, name, url)
	return id
}

// portalBookingVisitor is the visitor spec of a booking page with personal: true on the keys whose field is personal,
// as an intake page's (contract 0129 §3).
func portalBookingVisitor(p *meta.Portal, m *meta.Model) map[string]any {
	if m == nil {
		return portalVisitorSpec(p)
	}
	return portalIntakeVisitor(p, m)
}

// bookingLock takes the advisory lock of the thing a booking holds, first in the create's transaction (contract 0160
// §4: before the transaction reads any record, so the count below sees every booking the last holder committed).
func (s *Server) bookingLock(hit *portalHit, t bookingThing) engine.InsertCheck {
	return func(ctx context.Context, tx *pg.Tx) error {
		_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, $2))", t.key(hit.org, hit.page.Model), portalBookingLockSalt)
		return err
	}
}

// bookingCheck is the insert check of one booking (contract 0130 §4): the advisory lock of the thing it holds (held
// already when bookingLock ran; a transaction-level lock is taken again at no cost), then the count of the held
// bookings that overlap it, inside the create's transaction. At capacity: errBookingTaken.
func (s *Server) bookingCheck(hit *portalHit, t bookingThing, sl bookingSlot) engine.InsertCheck {
	return func(ctx context.Context, tx *pg.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, $2))", t.key(hit.org, hit.page.Model), portalBookingLockSalt); err != nil {
			return err
		}
		n, err := s.bookingHeld(ctx, tx, hit, t, sl.Start, sl.End)
		if err != nil {
			return err
		}
		if n >= hit.page.Booking.Capacity {
			return errBookingTaken
		}
		return nil
	}
}

// bookingUpcoming counts the held bookings this open link made for phone that start after now.
func (s *Server) bookingUpcoming(ctx context.Context, hit *portalHit, phone string) (int, error) {
	p := hit.page
	m := s.Engine.Reg().Model(p.Model)
	pf, sf := m.Field(p.Visitor.Phone.Field), m.Field(p.Booking.Start)
	if pf == nil || sf == nil {
		return 0, nil
	}
	where, args := s.bookingHeldWhere(p, m, bookingThing{}, []any{hit.org})
	args = append(args, phone, hit.actor.ID, s.Engine.Now().UTC())
	q := fmt.Sprintf("select count(*) from %s where %s and %s = $%d and created_by = $%d and %s > $%d", pg.QuoteIdent(store.TableName(m.Name)),
		where, bookingCol(pf), len(args)-2, len(args)-1, bookingCol(sf), len(args))
	res, err := s.DB.Query(ctx, q, args...)
	if err != nil || len(res.Rows) != 1 {
		return 0, err
	}
	n, _ := portalNumber(res.Rows[0][0])
	return int(n), nil
}

// ---- the receipt ----

// bookingView is what a receipt shows of a booking: status, its time, the service and resource by title, whether it
// can still be cancelled, and the page's receipt fields. Never the visitor's contact.
func (s *Server) bookingView(ctx context.Context, hit *portalHit, rec store.Record) map[string]any {
	reg := s.Engine.Reg()
	p := hit.page
	b := p.Booking
	m := reg.Model(p.Model)
	st, _ := rec[p.StatusField].(string)
	label := st
	if sf := m.Field(p.StatusField); sf != nil {
		if o := sf.Option(st); o != nil && o.Label.Text() != "" {
			label = o.Label.Text()
		}
	}
	title := func(model, titleField, name string) string {
		cm := reg.Model(model)
		tf := portalShown(cm, titleField)
		if name == "" || tf == nil {
			return name
		}
		if lr, err := s.Engine.Get(ctx, hit.actor, model, name); err == nil {
			if t, _ := lr[tf.Name].(string); t != "" {
				return t
			}
		}
		return name
	}
	view := map[string]any{"name": rec["name"], "status": st, "label": label, "open": contains(p.StatusOpen, st),
		"cancelled": p.StatusCancel != "" && st == p.StatusCancel, "can_cancel": false,
		"start": rec[b.Start], "end": rec[b.End], "fields": s.portalFields(ctx, hit.actor, m, p.Receipt, rec), "created_at": rec["created_at"]}
	if b.HasService() {
		v, _ := rec[b.ServiceField].(string)
		view["service"] = title(b.ServiceModel, b.ServiceTitle, v)
	}
	if b.HasResource() {
		v, _ := rec[b.ResourceField].(string)
		view["resource"] = title(b.ResourceModel, b.ResourceTitle, v)
	}
	if p.StatusCancel != "" && contains(p.StatusOpen, st) && docstatus(rec) != 2 {
		if start, err := time.Parse(time.RFC3339, fmt.Sprint(rec[b.Start])); err == nil {
			view["can_cancel"] = !s.Engine.Now().After(start.Add(-time.Duration(b.CancelBefore) * time.Minute))
		}
	}
	return view
}

// GET /p/{org}/{page}/{token}/data of a booking's receipt (contract 0130 §5).
func (s *Server) portalBookingReceipt(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	ctx := pg.WithOrg(r.Context(), hit.org)
	reg := s.Engine.Reg()
	p := hit.page
	out := map[string]any{
		"org":        portalOrg(reg, hit.org),
		"page":       map[string]any{"name": p.Name, "label": p.Label.Text(), "type": p.Type},
		"currency":   portalCurrency(reg, hit.org),
		"expires_at": hit.expires.UTC().Format(time.RFC3339),
		"timezone":   s.Engine.Location().String(),
		"receipt":    s.bookingView(ctx, hit, hit.rec),
	}
	if anchor, _ := hit.rec[p.AnchorField].(string); p.Anchored() && anchor != "" {
		if arec, err := s.Engine.Get(ctx, hit.actor, p.AnchorModel, anchor); err == nil {
			out["anchor"] = map[string]any{"title": portalAnchorTitle(reg, p, arec, anchor)}
		}
	}
	s.portalViewed(ctx, r, hit, "receipt")
	writeJSON(w, http.StatusOK, out)
}

// portalBookingCancel is POST {token}/cancel of a booking's receipt: while open and at least cancel_before minutes
// before the start, a conditional update of the status to the cancel value as the receipt's actor.
func (s *Server) portalBookingCancel(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	p := hit.page
	ctx := pg.WithOrg(r.Context(), hit.org)
	name := fmt.Sprint(hit.rec["name"])
	rec, err := s.Engine.Get(ctx, hit.actor, p.Model, name)
	if err != nil {
		writeError(w, http.StatusNotFound, "order_unknown", "Reservasi tidak ditemukan.")
		return
	}
	if s.bookingView(ctx, hit, rec)["can_cancel"] != true {
		writeError(w, http.StatusConflict, "booking_not_cancellable", msgBookingNotCancellable)
		return
	}
	// conditional: a member's change between the read and this write turns the cancel into a conflict
	if _, err := s.Engine.UpdateIf(portalSource(ctx), hit.actor, p.Model, name, map[string]any{p.StatusField: p.StatusCancel},
		map[string]any{p.StatusField: rec[p.StatusField]}); err != nil {
		writeError(w, http.StatusConflict, "booking_not_cancellable", msgBookingNotCancellable)
		return
	}
	if err := store.Audit(ctx, s.DB, hit.org, hit.actor.ID, "portal.booking.cancel", p.Model+"/"+name, p.Name,
		map[string]any{"page": p.Name, "link": hit.id}); err != nil {
		s.logf("portal: audit booking cancel %s: %v", hit.id, err)
	}
	rec, _ = s.Engine.Get(ctx, hit.actor, p.Model, name)
	writeJSON(w, http.StatusOK, map[string]any{"booking": s.bookingView(ctx, hit, rec)})
}
