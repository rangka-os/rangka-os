package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Intake pages (contract 0109 §4): a visitor fills the fields the page declares and the kernel makes one draft
// record of the page's model. Nothing of the record comes back to the visitor but the page's thanks.

const msgIntakeRefused = "Pesan belum bisa dikirim. Coba lagi sebentar."

// portalIntakeRequired is whether an input must be filled: the declared flag, else the field's own.
func portalIntakeRequired(in meta.PortalInput, f *meta.Field) bool {
	if in.RequiredSet {
		return in.Required
	}
	return f.Required
}

// portalIntakeShown is field name of m when an intake page may ask for it: shown on pages, and neither computed nor
// read-only, so an overlay that makes a field read-only (contract 0126 §1) takes it off every form that lists it, as
// the builder already leaves it out (0129 §6).
func portalIntakeShown(m *meta.Model, name string) *meta.Field {
	f := portalShown(m, name)
	if f == nil || f.ReadOnly || f.Compute != "" {
		return nil
	}
	return f
}

// GET /p/{org}/{page}/data and …/{token}/data of an intake page.
func (s *Server) portalIntakeData(w http.ResponseWriter, r *http.Request, hit *portalHit) {
	ctx := pg.WithOrg(r.Context(), hit.org)
	reg := s.Engine.Reg()
	p := hit.page
	m := reg.Model(p.Model)
	if m == nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("intake %s: model %s missing", p.Name, p.Model), nil)
		return
	}
	form, err := s.portalForm(ctx, hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("form token: %w", err), nil)
		return
	}
	fields := []any{}
	for _, in := range p.Inputs {
		f := portalIntakeShown(m, in.Field)
		if f == nil {
			continue
		}
		e := map[string]any{"name": f.Name, "label": fieldLabel(f), "type": f.Type, "required": portalIntakeRequired(in, f)}
		if f.IsPersonal() { // contract 0129 §3
			e["personal"] = true
		}
		if f.Type == "select" {
			opts := []any{}
			for _, o := range f.Options {
				opts = append(opts, map[string]any{"value": o.Value, "label": o.Label.Text()})
			}
			e["options"] = opts
		}
		fields = append(fields, e)
	}
	prefill := p.Prefill
	if prefill == nil {
		prefill = []string{}
	}
	out := map[string]any{
		"org":     portalOrg(reg, hit.org),
		"page":    map[string]any{"name": p.Name, "label": p.Label.Text(), "type": p.Type},
		"intro":   p.Intro.Text(),
		"visitor": portalIntakeVisitor(p, m),
		"form":    form,
		"fields":  fields,
		"prefill": prefill,
		"limits":  map[string]any{"text": portalTextMax, "body": portalIntakeBodyMax},
	}
	if s.portalAttachOn(p) {
		out["attachments"] = s.portalAttachSpec(p)
	}
	if c := p.Consent.Text(); c != "" {
		out["consent"] = c
	}
	if hit.rec != nil {
		title := fmt.Sprint(hit.rec["name"])
		if am := reg.Model(p.AnchorModel); am != nil {
			if f := portalShown(am, p.AnchorTitle); f != nil {
				if t, _ := hit.rec[f.Name].(string); t != "" {
					title = t
				}
			}
		}
		out["anchor"] = map[string]any{"title": title}
	}
	s.portalViewed(ctx, r, hit, "page")
	writeJSON(w, http.StatusOK, out)
}

// POST {base}/submit {visitor, fields: {name: value}, form, website} → 201 {thanks}. The honeypot answers the same
// 201 and writes nothing.
func (s *Server) portalIntakeSubmit(w http.ResponseWriter, r *http.Request) {
	hit := s.portalTypedHit(w, r, "intake")
	if hit == nil || hit.kind != "open" {
		if hit != nil {
			s.portalMiss(w, http.StatusNotFound, nil, nil)
		}
		return
	}
	// a spent bucket is refused before the idempotency claim, so it costs no database write; the token itself is
	// taken in the guard
	if ok, retry := s.portal.Free("poc:"+hit.addr, portalOpenCreateRate); !ok {
		s.portalMiss(w, http.StatusTooManyRequests, &ratelimit.Refused{RetryAfter: retry}, nil)
		return
	}
	scope, err := s.portalIdemScope(r.Context(), hit)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("open page %s: idempotency scope: %w", hit.page.Name, err), nil)
		return
	}
	thanks := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusCreated, map[string]any{"thanks": hit.page.Thanks.Text()})
	}
	opts := portalIdemOpts{
		Max:   portalIntakeBodyMax,
		Scope: scope,
		Own:   func(rec store.Record) bool { return rec["created_by"] == hit.actor.ID },
		Replay: func(w http.ResponseWriter, _ context.Context, _ store.Record) {
			thanks(w)
		},
	}
	s.portalIdempotent(w, r, hit, opts, func(w http.ResponseWriter, r *http.Request) {
		s.portalIntakeCreate(w, r, hit, thanks)
	})
}

func (s *Server) portalIntakeCreate(w http.ResponseWriter, r *http.Request, hit *portalHit, thanks func(http.ResponseWriter)) {
	p := hit.page
	body, honey, ok := s.portalOpenGuard(w, r, hit, p.DailyMax)
	if !ok {
		return
	}
	if honey {
		thanks(w)
		return
	}
	m := s.Engine.Reg().Model(p.Model)
	if m == nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("intake %s: model %s missing", p.Name, p.Model), nil)
		return
	}
	input := map[string]any{}
	if hit.rec != nil {
		input[p.AnchorField] = hit.rec["name"]
	}
	if _, perr := portalVisitorInput(p, body, input); perr != nil {
		perr.write(w, s)
		return
	}
	given, _ := body["fields"].(map[string]any)
	for _, in := range p.Inputs {
		f := portalIntakeShown(m, in.Field) // the set /data lists
		if f == nil {
			continue
		}
		v, perr := portalIntakeValue(f, given[f.Name])
		if perr != nil {
			perr.write(w, s)
			return
		}
		if v == nil {
			if portalIntakeRequired(in, f) {
				(&portalErr{status: http.StatusBadRequest, code: "portal_required", key: f.Name, msg: "Isi " + strings.ToLower(fieldLabel(f)) + " dulu ya."}).write(w, s)
				return
			}
			continue
		}
		input[f.Name] = v
	}
	ctx := pg.WithOrg(r.Context(), hit.org)
	consent := p.Consent.Text()
	if consent != "" && body["consent"] != true { // contract 0129 §3
		(&portalErr{status: http.StatusBadRequest, code: "portal_consent", key: "consent", msg: msgConsent}).write(w, s)
		return
	}
	var uploads []string
	if s.portalAttachOn(p) { // contract 0129 §2
		ids, ok := portalUploadIDs(body["uploads"], p.Attach.MaxFiles)
		if ok && len(ids) > 0 {
			pending, err := store.PendingPortalUploads(ctx, s.DB, hit.org, hit.id, ids, s.Engine.Now())
			if err != nil {
				s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("intake %s: uploads: %w", p.Name, err), nil)
				return
			}
			ok = len(pending) == len(ids)
		}
		if !ok {
			(&portalErr{status: http.StatusBadRequest, code: "portal_upload", key: "attachments", msg: msgUploadGone}).write(w, s)
			return
		}
		if len(ids) == 0 && p.Attach.Required {
			(&portalErr{status: http.StatusBadRequest, code: "portal_required", key: "attachments", msg: msgUploadReqd}).write(w, s)
			return
		}
		uploads = ids
	}
	res, err := s.Engine.Create(ctx, hit.actor, p.Model, input)
	if err != nil {
		if status, _ := failBody(err); status >= 500 {
			s.portalMiss(w, http.StatusInternalServerError, err, nil)
			return
		}
		msg, matched := portalRuleMessage(s.Engine.Reg(), p, err)
		if !matched {
			msg = msgIntakeRefused
		}
		writeError(w, http.StatusConflict, "intake_refused", msg)
		return
	}
	name := fmt.Sprint(res.Record["name"])
	extra := map[string]any{}
	if len(uploads) > 0 {
		rid, _ := store.RecordRID(ctx, s.DB, hit.org, p.Model, name) // the timeline's key (contract 0105 §2)
		atts, err := store.ClaimPortalUploads(ctx, s.DB, hit.org, hit.id, uploads, s.Engine.Now(), p.Model, name, rid, hit.actor.ID)
		if err != nil { // the record stands; its files stay pending until the sweep
			s.logf("portal: attach uploads to %s/%s: %v", p.Model, name, err)
		}
		extra["files"] = len(atts)
		if len(atts) > 0 { // the create's Idempotency-Key was spent by the create: the timeline write runs without it
			if err := s.Engine.TimelineEvent(engine.WithIdempotency(ctx, engine.IdemKey{}), hit.actor, p.Model, name); err != nil { // contract 0105 §5
				s.logf("portal: timeline event %s/%s: %v", p.Model, name, err)
			}
		}
	}
	if consent != "" {
		extra["consent"] = portalConsentHash(consent)
	}
	s.portalOpenAudit(ctx, r, hit, p.Model+"/"+name, extra)
	s.Engine.NoticePortalSubmitted(ctx, hit.org, p.Notify, p.Label.Text(), p.Model, name) // contract 0129 §4
	thanks(w)
}

// portalIntakeVisitor is portalVisitorSpec with personal: true on the keys whose field is personal (contract 0129 §3).
func portalIntakeVisitor(p *meta.Portal, m *meta.Model) map[string]any {
	spec := portalVisitorSpec(p)
	for _, k := range []struct {
		key string
		v   meta.PortalVisitorKey
	}{{"name", p.Visitor.Name}, {"phone", p.Visitor.Phone}, {"email", p.Visitor.Email}} {
		e, _ := spec[k.key].(map[string]any)
		if f := m.Field(k.v.Field); e != nil && f != nil && f.IsPersonal() {
			e["personal"] = true
		}
	}
	return spec
}

// portalIntakeValue is one declared field's value as the record keeps it; nil means empty (nil or ""). A value that
// does not fit the field's type is 400 portal_field_value with key = the field; a text over the limit is
// portal_text. Types a visitor cannot fill (links, tables, files) are refused the same way.
func portalIntakeValue(f *meta.Field, v any) (any, *portalErr) {
	bad := func(msg string) (any, *portalErr) {
		return nil, &portalErr{status: http.StatusBadRequest, code: "portal_field_value", key: f.Name, msg: msg}
	}
	if v == nil {
		return nil, nil
	}
	if f.Type == "check" {
		b, ok := v.(bool)
		if !ok {
			return bad("Pilihan tidak valid.")
		}
		if !b { // unticked is empty: a required check must be true
			return nil, nil
		}
		return true, nil
	}
	if str, isStr := v.(string); isStr && strings.TrimSpace(str) == "" {
		return nil, nil
	}
	switch {
	case f.IsNumeric() || f.Type == "duration": // a duration is a number the visitor types, kept as the record keeps it
		n, ok := v.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) || math.Abs(n) > 1e15 || (f.Type == "int" && n != math.Trunc(n)) {
			return bad("Angka tidak valid.")
		}
		return n, nil
	}
	str, isStr := v.(string)
	if !isStr {
		return bad("Isian harus berupa teks.")
	}
	switch f.Type {
	case "select":
		if f.Option(str) == nil {
			return bad("Pilihan tidak valid.")
		}
		return str, nil
	case "date":
		if _, err := time.Parse("2006-01-02", str); err != nil || len(str) != 10 {
			return bad("Tanggal tidak valid (TTTT-BB-HH).")
		}
		return str, nil
	case "datetime":
		t, err := time.Parse(time.RFC3339, str)
		if err != nil {
			return bad("Waktu tidak valid.")
		}
		return t.Format(time.RFC3339), nil
	case "phone":
		n, ok := portalPhone(str)
		if !ok {
			return bad("Nomor telepon tidak valid. Contoh: 0812 3456 7890.")
		}
		return n, nil
	case "time": // contract 0111 §10
		t, ok := store.NormalizeTime(str)
		if !ok {
			return bad("Jam tidak valid. Contoh: 08:30.")
		}
		return t, nil
	case "email":
		e, ok := store.NormalizeEmail(str)
		if !ok {
			return bad("Alamat email tidak valid.")
		}
		return e, nil
	case "url":
		u, ok := store.NormalizeURL(str)
		if !ok {
			return bad("Alamat web tidak valid. Contoh: https://tokoku.id.")
		}
		return u, nil
	case "data", "text", "npwp", "color":
		t, perr := portalOpenText(str, f.Type == "text")
		if perr != nil {
			perr.key = f.Name
			return nil, perr
		}
		if t == "" {
			return nil, nil
		}
		return t, nil
	}
	return bad("Isian ini tidak bisa diisi dari halaman ini.")
}
