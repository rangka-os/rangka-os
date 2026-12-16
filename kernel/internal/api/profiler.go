package api

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/rangka-os/rangka-os/kernel/internal/profiler"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The request profiler (contract 0155 §6): an owner records the organisation's requests for a few minutes and reads
// them back with their statements.

const msgProfilerOwner = "Profil permintaan hanya bisa dibuka pemilik usaha."

// profilerOwner admits whom the error log admits (contract 0131 §1.4): an owner by browser session, API token or OIDC
// token. It answers when it refuses.
func (s *Server) profilerOwner(w http.ResponseWriter, c *caller) bool {
	switch c.p.Via {
	case "session", "dev", "token", "oidc":
	default:
		writeError(w, http.StatusForbidden, "forbidden", msgProfilerOwner)
		return false
	}
	if c.p.Chat || c.actor.Org == "" || !isOwner(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgProfilerOwner)
		return false
	}
	if s.Profiler == nil {
		writeError(w, http.StatusNotImplemented, "profiler_unavailable", "Profil permintaan tidak tersedia di kernel ini.")
		return false
	}
	return true
}

func profilerFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, profiler.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "Rekaman tidak ditemukan.")
	case errors.Is(err, profiler.ErrRunning):
		writeError(w, http.StatusConflict, "profile_running", "Rekaman sedang berjalan. Hentikan dulu.")
	case errors.Is(err, profiler.ErrBadFilter):
		writeError(w, http.StatusBadRequest, "bad_filter", "sort is slowest, newest or sql; limit 1 to 200; offset and min_ms are not negative")
	default:
		fail(w, err)
	}
}

func profileID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "Rekaman tidak ditemukan.")
		return 0, false
	}
	return id, true
}

func profileLimits() map[string]any {
	return map[string]any{"min_minutes": profiler.MinMinutes, "max_minutes": profiler.MaxMinutes, "default_minutes": profiler.DefaultMinutes,
		"max_requests": profiler.MaxRequests, "max_statements": profiler.MaxStatements, "keep_days": profiler.KeepDays, "keep": profiler.KeepPerOrg}
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	list, run, err := s.Profiler.List(r.Context(), c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": list, "running": run, "limits": profileLimits()})
}

func (s *Server) startProfile(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	minutes := profiler.DefaultMinutes
	if v, set := body["minutes"]; set && v != nil {
		f, isNum := v.(float64)
		if !isNum || f != math.Trunc(f) || f < profiler.MinMinutes || f > profiler.MaxMinutes {
			writeError(w, http.StatusBadRequest, "invalid", "minutes is a whole number from 1 to 30")
			return
		}
		minutes = int(f)
	}
	rec, err := s.Profiler.Start(r.Context(), c.actor.Org, c.actor.ID, minutes)
	if err != nil {
		profilerFail(w, err)
		return
	}
	s.auditProfile(r, c, "profile.started", rec.ID, "rekaman profil permintaan dimulai ("+strconv.Itoa(minutes)+" menit)", map[string]any{"profile": rec.ID, "minutes": minutes})
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) stopProfile(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	id, ok := profileID(w, r, "id")
	if !ok {
		return
	}
	rec, err := s.Profiler.Stop(r.Context(), c.actor.Org, id, c.actor.ID)
	if err != nil {
		profilerFail(w, err)
		return
	}
	if rec.StopReason == "stopped" && rec.StoppedBy == c.actor.ID {
		s.auditProfile(r, c, "profile.stopped", id, "rekaman profil permintaan dihentikan", map[string]any{"profile": id, "requests": rec.Requests})
	}
	writeJSON(w, 200, rec)
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	id, ok := profileID(w, r, "id")
	if !ok {
		return
	}
	if err := s.Profiler.Delete(r.Context(), c.actor.Org, id); err != nil {
		profilerFail(w, err)
		return
	}
	s.auditProfile(r, c, "profile.deleted", id, "rekaman profil permintaan dihapus", map[string]any{"profile": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getProfile(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	id, ok := profileID(w, r, "id")
	if !ok {
		return
	}
	rec, err := s.Profiler.Get(r.Context(), c.actor.Org, id)
	if err != nil {
		profilerFail(w, err)
		return
	}
	writeJSON(w, 200, rec)
}

func (s *Server) listProfileRequests(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	id, ok := profileID(w, r, "id")
	if !ok {
		return
	}
	q := r.URL.Query()
	f := profiler.Filter{Route: q.Get("route"), Sort: q.Get("sort")}
	for name, dst := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if v := q.Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				profilerFail(w, profiler.ErrBadFilter)
				return
			}
			*dst = n
		}
	}
	if v := q.Get("min_ms"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			profilerFail(w, profiler.ErrBadFilter)
			return
		}
		f.MinMs = n
	}
	if q.Has("limit") && f.Limit <= 0 {
		profilerFail(w, profiler.ErrBadFilter)
		return
	}
	list, total, err := s.Profiler.Requests(r.Context(), c.actor.Org, id, f)
	if err != nil {
		profilerFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": list, "total": total})
}

func (s *Server) getProfileRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.profilerOwner(w, c) {
		return
	}
	id, ok := profileID(w, r, "id")
	if !ok {
		return
	}
	rid, ok := profileID(w, r, "rid")
	if !ok {
		return
	}
	req, err := s.Profiler.Request(r.Context(), c.actor.Org, id, rid)
	if err != nil {
		profilerFail(w, err)
		return
	}
	writeJSON(w, 200, req)
}

func (s *Server) auditProfile(r *http.Request, c *caller, kind string, id int64, summary string, data map[string]any) {
	if err := store.Audit(r.Context(), s.DB, c.actor.Org, c.actor.ID, kind, "profile/"+strconv.FormatInt(id, 10), summary, data); err != nil && s.Log != nil {
		s.Log("audit: %v", err)
	}
}
