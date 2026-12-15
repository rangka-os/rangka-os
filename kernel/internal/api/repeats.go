package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Auto-repeat (contract 0144 §8) and personal reminders (contract 0145 §8) on records. The engine decides everything:
// read permission on the record (row scope included), who may change a repeat, the input rules and the limits.

// scheduleMaxRequest caps a repeat or reminder request: a few dates, flags and a 500-character note.
const scheduleMaxRequest = 16 << 10

// recordScheduleLimited refuses tokens minted for the member API or the host's secrets: they are not a person.
func recordScheduleLimited(w http.ResponseWriter, c *caller) bool {
	if c.p.Via == "token" && (c.p.HasScope(auth.ScopeMembersWrite) || c.p.HasScope("secrets:host")) {
		writeError(w, http.StatusForbidden, "scope_limited", "Token ini tidak bisa membaca atau menulis pengulangan dan pengingat.")
		return true
	}
	return false
}

// readStrict reads a JSON object of at most scheduleMaxRequest bytes into v, refusing unknown keys; it answers 413 or
// 400 itself.
func readStrict(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, scheduleMaxRequest)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_long", "Permintaan terlalu besar.")
			return false
		}
		writeError(w, http.StatusBadRequest, "bad_json", "body must be a JSON object with known keys: "+err.Error())
		return false
	}
	return true
}

// GET /api/v1/r/{model}/{name}/repeat
func (s *Server) getRecordRepeat(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	out, err := s.Engine.GetRecordRepeat(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PUT /api/v1/r/{model}/{name}/repeat {frequency, start_on, end_on?, submit?, notify?, enabled?}
func (s *Server) putRecordRepeat(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	var in struct {
		Frequency *string         `json:"frequency"`
		StartOn   *string         `json:"start_on"`
		EndOn     json.RawMessage `json:"end_on"`
		Submit    *bool           `json:"submit"`
		Notify    *bool           `json:"notify"`
		Enabled   *bool           `json:"enabled"`
	}
	if !readStrict(w, r, &in) {
		return
	}
	ri := engine.RepeatInput{Frequency: in.Frequency, StartOn: in.StartOn, Submit: in.Submit, Notify: in.Notify, Enabled: in.Enabled}
	if len(in.EndOn) > 0 { // null or "" clears the end
		v := ""
		if string(in.EndOn) != "null" {
			if json.Unmarshal(in.EndOn, &v) != nil {
				writeError(w, http.StatusBadRequest, "bad_json", "end_on must be text or null")
				return
			}
		}
		ri.EndOn = &v
	}
	out, created, err := s.Engine.SaveRepeat(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), ri)
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, out)
}

// DELETE /api/v1/r/{model}/{name}/repeat
func (s *Server) deleteRecordRepeat(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	if err := s.Engine.DeleteRepeat(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/v1/r/{model}/{name}/repeat/runs
func (s *Server) recordRepeatRuns(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	out, err := s.Engine.RepeatRuns(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// GET /api/v1/repeats
func (s *Server) listRepeats(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	out, err := s.Engine.ListRepeats(r.Context(), c.actor)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/v1/r/{model}/{name}/reminders
func (s *Server) recordReminders(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	out, err := s.Engine.RecordReminders(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/r/{model}/{name}/reminders {at, note?, whatsapp?}
func (s *Server) setReminder(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	var in struct {
		At       string `json:"at"`
		Note     string `json:"note"`
		WhatsApp bool   `json:"whatsapp"`
	}
	if !readStrict(w, r, &in) {
		return
	}
	out, err := s.Engine.SetReminder(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"),
		engine.ReminderInput{At: in.At, Note: in.Note, WhatsApp: in.WhatsApp})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// GET /api/v1/reminders?state=pending|done&limit=50&offset=0
func (s *Server) myReminders(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	out, err := s.Engine.MyReminders(r.Context(), c.actor, r.URL.Query().Get("state"), intParam(r, "limit", 50), intParam(r, "offset", 0))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// DELETE /api/v1/reminders/{id}
func (s *Server) cancelReminder(w http.ResponseWriter, r *http.Request, c *caller) {
	if recordScheduleLimited(w, c) {
		return
	}
	if err := s.Engine.CancelReminder(r.Context(), c.actor, r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
