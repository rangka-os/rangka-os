package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The audit screen and its export (contract 0123 §3): the organisation's audit log with the access log of sensitive
// models, for its owner.

const (
	msgAuditForbidden = "Log audit hanya bisa dibuka pemilik usaha."
	auditPageMax      = 200
	auditPageDefault  = 50
	auditExportMax    = 50000
	auditFilterMax    = 200
	auditKindsMax     = 10
	auditKindMax      = 64
)

// auditGuard admits an owner of the organisation by browser session, API token or OIDC token; the assistant, a
// cashier PIN session, a chat relay and a paired device are refused. It answers when it refuses.
func auditGuard(w http.ResponseWriter, c *caller) bool {
	switch c.p.Via {
	case "session", "dev", "token", "oidc":
	default:
		writeError(w, http.StatusForbidden, "forbidden", msgAuditForbidden)
		return false
	}
	if c.p.Chat || !isOwner(c) || c.actor.Org == "" {
		writeError(w, http.StatusForbidden, "forbidden", msgAuditForbidden)
		return false
	}
	return true
}

// auditFilters are the filters of GET /audit and its export as given, for the export's own entry.
type auditFilters struct {
	Actor string `json:"actor,omitempty"`
	Model string `json:"model,omitempty"`
	Kind  string `json:"kind,omitempty"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
}

// auditQueryOf reads the filters; ok false after a 400. Dates are whole days in loc: from at 00:00, to up to the next
// day's 00:00.
func auditQueryOf(w http.ResponseWriter, r *http.Request, org string, loc *time.Location) (store.AuditQuery, auditFilters, bool) {
	q := r.URL.Query()
	f := auditFilters{Actor: strings.TrimSpace(q.Get("actor")), Model: strings.TrimSpace(q.Get("model")), Kind: strings.TrimSpace(q.Get("kind")),
		From: strings.TrimSpace(q.Get("from")), To: strings.TrimSpace(q.Get("to"))}
	bad := func(msg string) (store.AuditQuery, auditFilters, bool) {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return store.AuditQuery{}, f, false
	}
	for _, v := range []string{f.Actor, f.Model, f.Kind, f.From, f.To} {
		if utf8.RuneCountInString(v) > auditFilterMax {
			return bad("Filter terlalu panjang (paling banyak 200 karakter).")
		}
	}
	out := store.AuditQuery{Org: org, Actor: f.Actor, Model: f.Model}
	if f.Kind != "" {
		for _, k := range strings.Split(f.Kind, ",") {
			if k = strings.TrimSpace(k); k == "" {
				continue
			}
			if len(k) > auditKindMax {
				return bad("Satu aksi paling banyak 64 karakter.")
			}
			out.Kinds = append(out.Kinds, k)
		}
		if len(out.Kinds) > auditKindsMax {
			return bad("Paling banyak 10 aksi sekaligus.")
		}
	}
	day := func(s string) (time.Time, bool) {
		t, err := time.ParseInLocation("2006-01-02", s, loc)
		return t, err == nil
	}
	if f.From != "" {
		t, ok := day(f.From)
		if !ok {
			return bad("Tanggal dari harus berbentuk YYYY-MM-DD.")
		}
		out.From = t
	}
	if f.To != "" {
		t, ok := day(f.To)
		if !ok {
			return bad("Tanggal sampai harus berbentuk YYYY-MM-DD.")
		}
		out.To = t.AddDate(0, 0, 1)
	}
	if !out.From.IsZero() && !out.To.IsZero() && !out.From.Before(out.To) {
		return bad("Tanggal dari tidak boleh sesudah tanggal sampai.")
	}
	return out, f, true
}

// auditModel is the model an entry is about: the target's first segment when it is a model of the site, else "".
func (s *Server) auditModel(target string) string {
	seg, _, _ := strings.Cut(target, "/")
	if seg != "" && s.Engine.Reg().Model(seg) != nil {
		return seg
	}
	return ""
}

// listAuditLog answers GET /api/v1/audit (contract 0123 §3.2).
func (s *Server) listAuditLog(w http.ResponseWriter, r *http.Request, c *caller) {
	if !auditGuard(w, c) {
		return
	}
	aq, _, ok := auditQueryOf(w, r, c.actor.Org, s.Engine.Location())
	if !ok {
		return
	}
	if b := r.URL.Query().Get("before"); b != "" {
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "before must be the next of the previous page")
			return
		}
		aq.Before = n
	}
	aq.Limit = intParam(r, "limit", auditPageDefault)
	if aq.Limit < 1 || aq.Limit > auditPageMax {
		aq.Limit = min(max(aq.Limit, 1), auditPageMax)
	}
	rows, err := store.QueryAudit(r.Context(), s.DB, aq)
	if err != nil {
		fail(w, err)
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, x := range rows {
		data = append(data, map[string]any{"id": x.ID, "at": x.At.UTC().Format(time.RFC3339), "actor": x.Actor, "kind": x.Kind,
			"model": s.auditModel(x.Target), "target": x.Target, "summary": x.Summary, "data": x.Data})
	}
	var next any
	if len(rows) == aq.Limit {
		next = strconv.FormatInt(rows[len(rows)-1].ID, 10)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "next": next})
}

// exportAuditLog answers GET /api/v1/audit/export (contract 0123 §3.3): the filtered log as CSV or Excel, newest
// first, at most auditExportMax rows. The export is audited (audit.exported) after the rows are read and before the
// file leaves; when that entry cannot be written the download is refused.
func (s *Server) exportAuditLog(w http.ResponseWriter, r *http.Request, c *caller) {
	if !auditGuard(w, c) {
		return
	}
	format, ok := exportFormat(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "format harus csv atau xlsx")
		return
	}
	loc := s.Engine.Location()
	aq, filters, ok := auditQueryOf(w, r, c.actor.Org, loc)
	if !ok {
		return
	}
	aq.Limit = auditExportMax + 1
	rows, err := store.QueryAudit(r.Context(), s.DB, aq)
	if err != nil {
		fail(w, err)
		return
	}
	truncated := len(rows) > auditExportMax
	if truncated {
		rows = rows[:auditExportMax]
	}
	if err := s.auditExported(r, c, format, len(rows), truncated, filters); err != nil {
		fail(w, err)
		return
	}
	if truncated {
		w.Header().Set("X-Export-Truncated", strconv.Itoa(auditExportMax))
	}
	cw := sheetOut(w, r, "log-audit-"+s.Engine.Today())
	if cw == nil {
		return
	}
	cw.Write([]string{"Waktu", "Pengguna", "Aksi", "Jenis data", "Sasaran", "Ringkasan", "Lewat", "Alamat IP", "Data"})
	for _, x := range rows {
		via, _ := x.Data["via"].(string)
		ip, _ := x.Data["ip"].(string)
		data := ""
		if len(x.Data) > 0 {
			b, _ := json.Marshal(x.Data)
			data = string(b)
		}
		cw.Write([]string{x.At.In(loc).Format("2006-01-02 15:04:05"), cell(nil, x.Actor), cell(nil, x.Kind), s.auditModel(x.Target),
			cell(nil, x.Target), cell(nil, x.Summary), cell(nil, via), cell(nil, ip), cell(nil, data)})
	}
	cw.Flush()
}

// auditExported writes the export's own entry (contract 0123 §3.3) with the common keys of an access entry.
func (s *Server) auditExported(r *http.Request, c *caller, format string, rows int, truncated bool, f auditFilters) error {
	src := Source(c.p, "api")
	data := map[string]any{"format": format, "rows": rows, "truncated": truncated, "filters": f, "via": src.Via, "actor_kind": src.Kind}
	if src.TokenID != 0 {
		data["token_id"] = src.TokenID
	}
	if ip := s.ClientIP(r); ip != "" {
		data["ip"] = ip
	}
	if err := store.Audit(r.Context(), s.DB, c.actor.Org, c.actor.ID, "audit.exported", "audit",
		"Mengunduh log audit ("+strconv.Itoa(rows)+" baris)", data); err != nil {
		s.logf("audit export: %v", err)
		return engine.ErrAuditFailed()
	}
	return nil
}
