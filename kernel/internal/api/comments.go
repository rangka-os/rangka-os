package api

import (
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Comments and @mentions on records (contract 0103 §8). The engine decides everything: read permission on the record
// (row scope included), the author's 15 minutes, the owner's delete, mention access and the mention rate.

// commentBody reads {body}.
func commentBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Body *string `json:"body"`
	}
	if err := readJSON(r, &in); err != nil || in.Body == nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {body}")
		return "", false
	}
	return *in.Body, true
}

// GET /api/v1/r/{model}/{name}/comments?limit=50&before=<id>
func (s *Server) listComments(w http.ResponseWriter, r *http.Request, c *caller) {
	if noticeScopeLimited(w, c) {
		return
	}
	page, err := s.Engine.ListComments(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), intParam(r, "limit", 50), r.URL.Query().Get("before"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// POST /api/v1/r/{model}/{name}/comments {body}
func (s *Server) addComment(w http.ResponseWriter, r *http.Request, c *caller) {
	if noticeScopeLimited(w, c) {
		return
	}
	body, ok := commentBody(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.AddComment(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), body, engine.CommentOpts{Assistant: c.p.Via == "ai"})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// PATCH /api/v1/r/{model}/{name}/comments/{id} {body}
func (s *Server) editComment(w http.ResponseWriter, r *http.Request, c *caller) {
	if noticeScopeLimited(w, c) {
		return
	}
	body, ok := commentBody(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.EditComment(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("id"), body)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// DELETE /api/v1/r/{model}/{name}/comments/{id}
func (s *Server) deleteComment(w http.ResponseWriter, r *http.Request, c *caller) {
	if noticeScopeLimited(w, c) {
		return
	}
	if err := s.Engine.DeleteComment(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/v1/r/{model}/{name}/comments/mentionable?q=
func (s *Server) mentionable(w http.ResponseWriter, r *http.Request, c *caller) {
	if noticeScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.MentionableMembers(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.URL.Query().Get("q"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}
