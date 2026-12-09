package api

import (
	"encoding/json"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Assignments on records and Tugas saya (contract 0113 §7). The engine decides everything: read permission on the
// record (row scope included) for the caller and for each assignee, who may close or change an assignment, the input
// limits and the rate.

// assignMaxRequest caps an assignment request: ten ids, a date and a 500-character note fit many times over.
const assignMaxRequest = 16 << 10

// assignScopeLimited refuses tokens minted for the member API or the host's secrets: they are not a person.
func assignScopeLimited(w http.ResponseWriter, c *caller) bool {
	if c.p.Via == "token" && (c.p.HasScope(auth.ScopeMembersWrite) || c.p.HasScope("secrets:host")) {
		writeError(w, http.StatusForbidden, "scope_limited", "Token ini tidak bisa membaca atau menulis tugas.")
		return true
	}
	return false
}

// assignBody reads a JSON object of at most assignMaxRequest bytes into v; it answers 413 or 400 itself.
func assignBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, assignMaxRequest)
	err := readJSON(r, v)
	if isTooLarge(err) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_long", "Permintaan penugasan terlalu besar.")
		return false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be a JSON object")
		return false
	}
	return true
}

// GET /api/v1/r/{model}/{name}/assignments
func (s *Server) listAssignments(w http.ResponseWriter, r *http.Request, c *caller) {
	if assignScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.ListAssignments(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/r/{model}/{name}/assignments {assignees, due_on?, note?}
func (s *Server) assign(w http.ResponseWriter, r *http.Request, c *caller) {
	if assignScopeLimited(w, c) {
		return
	}
	var in struct {
		Assignees []int64 `json:"assignees"`
		DueOn     *string `json:"due_on"`
		Note      *string `json:"note"`
	}
	if !assignBody(w, r, &in) {
		return
	}
	ai := engine.AssignInput{Assignees: in.Assignees}
	if in.DueOn != nil {
		ai.DueOn = *in.DueOn
	}
	if in.Note != nil {
		ai.Note = *in.Note
	}
	out, err := s.Engine.Assign(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), ai, engine.AssignOpts{Assistant: c.p.Via == "ai"})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// PATCH /api/v1/r/{model}/{name}/assignments/{id} {due_on?, note?}: a key left out keeps its value; due_on null
// clears the due date.
func (s *Server) editAssignment(w http.ResponseWriter, r *http.Request, c *caller) {
	if assignScopeLimited(w, c) {
		return
	}
	var in map[string]json.RawMessage
	if !assignBody(w, r, &in) {
		return
	}
	text := func(k string) (*string, bool) {
		raw, ok := in[k]
		if !ok {
			return nil, true
		}
		if string(raw) == "null" {
			v := ""
			return &v, true
		}
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return nil, false
		}
		return &v, true
	}
	due, ok1 := text("due_on")
	note, ok2 := text("note")
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "bad_json", "due_on and note must be text or null")
		return
	}
	out, err := s.Engine.EditAssignment(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("id"), due, note)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) closeAssignment(w http.ResponseWriter, r *http.Request, c *caller, done bool) {
	if assignScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.CloseAssignment(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("id"), done)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/r/{model}/{name}/assignments/{id}/done
func (s *Server) assignmentDone(w http.ResponseWriter, r *http.Request, c *caller) {
	s.closeAssignment(w, r, c, true)
}

// POST /api/v1/r/{model}/{name}/assignments/{id}/cancel
func (s *Server) assignmentCancel(w http.ResponseWriter, r *http.Request, c *caller) {
	s.closeAssignment(w, r, c, false)
}

// GET /api/v1/r/{model}/{name}/assignments/assignable?q=&limit=20&offset=0
func (s *Server) assignable(w http.ResponseWriter, r *http.Request, c *caller) {
	if assignScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.AssignableMembers(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.URL.Query().Get("q"),
		intParam(r, "limit", 20), intParam(r, "offset", 0))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/v1/assignments?state=open|closed&limit=50&offset=0: Tugas saya, the caller's own
func (s *Server) myTasks(w http.ResponseWriter, r *http.Request, c *caller) {
	if assignScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.MyTasks(r.Context(), c.actor, r.URL.Query().Get("state"), intParam(r, "limit", 50), intParam(r, "offset", 0))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
