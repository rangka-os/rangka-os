package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Saved views (contract 0102 §6): GET/POST /views/{model}, PATCH/DELETE /views/{model}/{id}, PUT/DELETE
// /views/{model}/defaults/{role}. Applying a view is ?view= on the list, aggregate and export routes (withView).

func (s *Server) listViews(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.ListViews(r.Context(), c.actor, r.PathValue("model"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getView(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.GetView(r.Context(), c.actor, r.PathValue("model"), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// readViewInput reads a view body; unknown keys are refused so a typo never saves silently.
func readViewInput(w http.ResponseWriter, r *http.Request) (engine.ViewInput, bool) {
	var in engine.ViewInput
	dec := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be a view object: "+err.Error())
		return in, false
	}
	return in, true
}

func (s *Server) createView(w http.ResponseWriter, r *http.Request, c *caller) {
	in, ok := readViewInput(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.CreateView(r.Context(), c.actor, r.PathValue("model"), in)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/views/"+out.Model+"/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchView(w http.ResponseWriter, r *http.Request, c *caller) {
	in, ok := readViewInput(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.UpdateView(r.Context(), c.actor, r.PathValue("model"), r.PathValue("id"), in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteView(w http.ResponseWriter, r *http.Request, c *caller) {
	if err := s.Engine.DeleteView(r.Context(), c.actor, r.PathValue("model"), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putViewDefault(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		View string `json:"view"`
	}
	if err := readJSON(r, &body); err != nil || body.View == "" {
		writeError(w, http.StatusBadRequest, "bad_json", `body must be {"view": "<id>"}`)
		return
	}
	role := r.PathValue("role")
	if err := s.Engine.SetViewDefault(r.Context(), c.actor, r.PathValue("model"), role, body.View); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"role": role, "view": body.View})
}

func (s *Server) deleteViewDefault(w http.ResponseWriter, r *http.Request, c *caller) {
	if err := s.Engine.ClearViewDefault(r.Context(), c.actor, r.PathValue("model"), r.PathValue("role")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// withView applies ?view=<id> to opts (contract 0102 §6): the view's filter and-ed with the request's, its sort and
// page size when the request sends none. It answers and returns false when the view cannot be used.
func (s *Server) withView(w http.ResponseWriter, r *http.Request, c *caller, opts engine.ListOpts, pageSize bool) (engine.ListOpts, *engine.ViewOut, bool) {
	id := strings.TrimSpace(r.URL.Query().Get("view"))
	if id == "" {
		return opts, nil, true
	}
	limitSet := !pageSize || r.URL.Query().Has("limit")
	out, v, err := s.Engine.ApplyView(r.Context(), c.actor, r.PathValue("model"), id, opts, limitSet)
	if err != nil {
		fail(w, err)
		return opts, nil, false
	}
	return out, v, true
}
