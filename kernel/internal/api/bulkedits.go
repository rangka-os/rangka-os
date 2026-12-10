package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Bulk field edit (contract 0119 §5). The engine decides what may be edited and runs every record through the
// record's own save; this file reads the request and answers.

// bulkMaxRequest caps a bulk edit request: 1,000 names of 140 characters fit in about 150 KB.
const bulkMaxRequest = 256 << 10

// POST /api/v1/bulk-edits {model, field, value, names | where}
func (s *Server) startBulkEdit(w http.ResponseWriter, r *http.Request, c *caller) {
	if !c.p.Human() { // a person signed in to the app (§3): tokens, devices and the assistant are not
		writeError(w, http.StatusForbidden, "session_required", "Ubah massal hanya bisa dijalankan dari aplikasi oleh orang yang masuk.")
		return
	}
	var in struct {
		Model string          `json:"model"`
		Field string          `json:"field"`
		Value json.RawMessage `json:"value"`
		Names []string        `json:"names"`
		Where *struct {
			Filter     string `json:"filter"`
			Q          string `json:"q"`
			AssignedTo string `json:"assigned_to"`
		} `json:"where"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, bulkMaxRequest)
	err := readJSON(r, &in)
	if isTooLarge(err) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_long", "Permintaan ubah massal terlalu besar.")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {model, field, value, names | where}")
		return
	}
	if in.Model == "" || in.Field == "" || in.Value == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "model, field and value are required")
		return
	}
	var value any
	if err := json.Unmarshal(in.Value, &value); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "value is not JSON")
		return
	}
	bi := engine.BulkEditInput{Model: in.Model, Field: in.Field, Value: value, Names: in.Names}
	if in.Where != nil {
		bi.Where = &engine.BulkWhere{Filter: in.Where.Filter, Q: in.Where.Q, AssignedTo: in.Where.AssignedTo}
	}
	out, err := s.Engine.StartBulkEdit(r.Context(), c.actor, c.p.Via, bi)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/bulk-edits/"+out.ID)
	writeJSON(w, http.StatusAccepted, out)
}

// GET /api/v1/bulk-edits?model=&limit=20
func (s *Server) listBulkEdits(w http.ResponseWriter, r *http.Request, c *caller) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := s.Engine.ListBulkEdits(r.Context(), c.actor, r.URL.Query().Get("model"), limit)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// GET /api/v1/bulk-edits/{id}
func (s *Server) getBulkEdit(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.GetBulkEdit(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	// its result names the records it changed and those it could not (contract 0123 x 0119)
	if !s.access(w, r, c, engine.Access{Action: "list", Model: out.Model, What: "bulk_edit",
		Data: map[string]any{"bulk_edit": out.ID, "total": out.Total, "failed": out.Failed}}) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/bulk-edits/{id}/cancel
func (s *Server) cancelBulkEdit(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.CancelBulkEdit(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
