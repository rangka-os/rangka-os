package api

import (
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Follow, tags and shares of a record (contract 0151 §5). The engine decides everything: read on the record (a share
// included) to follow and read tags, write to set tags, read and write by role to share, and the input limits.

// followShareMaxRequest caps a request body: ten tags or one share fit many times over.
const followShareMaxRequest = 8 << 10

// followShareScopeLimited refuses tokens minted for the member API or the host's secrets: they are not a person.
func followShareScopeLimited(w http.ResponseWriter, c *caller) bool {
	if c.p.Via == "token" && (c.p.HasScope(auth.ScopeMembersWrite) || c.p.HasScope("secrets:host")) {
		writeError(w, http.StatusForbidden, "scope_limited", "Token ini tidak bisa membaca atau menulis data ini.")
		return true
	}
	return false
}

// followShareBody reads a JSON object of at most followShareMaxRequest bytes into v; it answers 413 or 400 itself.
func followShareBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, followShareMaxRequest)
	err := readJSON(r, v)
	if isTooLarge(err) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_long", "Permintaan terlalu besar.")
		return false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be a JSON object")
		return false
	}
	return true
}

// GET, PUT, DELETE /api/v1/r/{model}/{name}/follow
func (s *Server) follow(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	model, name := r.PathValue("model"), r.PathValue("name")
	var out *engine.FollowState
	var err error
	switch r.Method {
	case http.MethodPut:
		out, err = s.Engine.SetFollow(r.Context(), c.actor, model, name, true)
	case http.MethodDelete:
		out, err = s.Engine.SetFollow(r.Context(), c.actor, model, name, false)
	default:
		out, err = s.Engine.GetFollow(r.Context(), c.actor, model, name)
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/v1/r/{model}/{name}/tags
func (s *Server) recordTags(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.GetTags(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PUT /api/v1/r/{model}/{name}/tags {tags}
func (s *Server) setRecordTags(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	var in struct {
		Tags []string `json:"tags"`
	}
	if !followShareBody(w, r, &in) {
		return
	}
	if in.Tags == nil {
		writeError(w, http.StatusBadRequest, "bad_json", "tags must be a list of labels")
		return
	}
	out, err := s.Engine.SetTags(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), in.Tags)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/v1/tags?model=&q=
func (s *Server) orgTags(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	q := r.URL.Query()
	out, err := s.Engine.OrgTags(r.Context(), c.actor, q.Get("model"), q.Get("q"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// GET /api/v1/r/{model}/{name}/shares
func (s *Server) listShares(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.ListShares(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/r/{model}/{name}/shares {user, access}
func (s *Server) share(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	var in struct {
		User   int64  `json:"user"`
		Access string `json:"access"`
	}
	if !followShareBody(w, r, &in) {
		return
	}
	out, created, err := s.Engine.Share(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), engine.ShareInput{User: in.User, Access: in.Access})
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

// DELETE /api/v1/r/{model}/{name}/shares/{id}
func (s *Server) revokeShare(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.RevokeShare(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/v1/r/{model}/{name}/shares/candidates?q=
func (s *Server) shareCandidates(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.ShareCandidates(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.URL.Query().Get("q"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// GET /api/v1/shared?limit=&offset=
func (s *Server) sharedWithMe(w http.ResponseWriter, r *http.Request, c *caller) {
	if followShareScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.SharedWithMe(r.Context(), c.actor, intParam(r, "limit", 50), intParam(r, "offset", 0))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
