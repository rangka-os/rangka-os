package api

import (
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Comments and @mentions on records (contract 0103 §8). The engine decides everything: read permission on the record
// (row scope included), the author's 15 minutes, the owner's delete, mention access and the mention rate.

// commentMaxRequest caps a comment request: a 4,000-character body is at most 16 KB of UTF-8, escaped as JSON.
const commentMaxRequest = 64 << 10

// commentScopeLimited refuses tokens minted for the member API or the host's secrets: they are not a person.
func commentScopeLimited(w http.ResponseWriter, c *caller) bool {
	if c.p.Via == "token" && (c.p.HasScope(auth.ScopeMembersWrite) || c.p.HasScope("secrets:host")) {
		writeError(w, http.StatusForbidden, "scope_limited", "Token ini tidak bisa membaca atau menulis komentar.")
		return true
	}
	return false
}

// commentBody reads {body}; a request over commentMaxRequest is 413 too_long before anything else runs.
func commentBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Body *string `json:"body"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, commentMaxRequest)
	err := readJSON(r, &in)
	if isTooLarge(err) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_long", "Komentar paling panjang 4000 karakter.")
		return "", false
	}
	if err != nil || in.Body == nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {body}")
		return "", false
	}
	return *in.Body, true
}

// GET /api/v1/r/{model}/{name}/comments?limit=50&before=<id>
func (s *Server) listComments(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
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
	if commentScopeLimited(w, c) {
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
	if commentScopeLimited(w, c) {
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
	if commentScopeLimited(w, c) {
		return
	}
	if err := s.Engine.DeleteComment(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/v1/r/{model}/{name}/comments/mentionable?q=&limit=20&offset=0
func (s *Server) mentionable(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.MentionableMembers(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.URL.Query().Get("q"),
		intParam(r, "limit", 20), intParam(r, "offset", 0))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
