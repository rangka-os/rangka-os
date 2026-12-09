package api

import (
	"errors"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Session management and the IP allowlist (contract 0114): the person's sessions, an owner ending a member's, and
// the addresses each role of an organisation may be used from.

const (
	msgEndOwnSessions     = "Untuk sesimu sendiri, buka Pengaturan → Keamanan."
	msgAllowlistForbidden = "Hanya pemilik usaha yang bisa mengatur jaringan yang diizinkan, lewat browser."
)

func (s *Server) sessionRoutes(mux *http.ServeMux, a func(func(http.ResponseWriter, *http.Request, *caller)) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/me/sessions", a(s.listMySessions))
	mux.HandleFunc("DELETE /api/v1/me/sessions/{id}", a(s.endMySession))
	mux.HandleFunc("POST /api/v1/me/sessions/end-others", a(s.endMyOtherSessions))
	mux.HandleFunc("DELETE /api/v1/members/{user_id}/sessions", a(s.endMemberSessions))
	mux.HandleFunc("GET /api/v1/ip-allowlist", a(s.getIPAllowlist))
	mux.HandleFunc("PUT /api/v1/ip-allowlist", a(s.putIPAllowlist))
}

// GET /api/v1/me/sessions (contract 0114 §2).
func (s *Server) listMySessions(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	list, err := s.Auth.Sessions(r.Context(), c.p.User.ID, c.p.Session)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

// DELETE /api/v1/me/sessions/{id}: ends one session of the caller's account, this one too (contract 0114 §2).
func (s *Server) endMySession(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	_, current, err := s.Auth.EndSession(r.Context(), c.p.User, r.PathValue("id"), c.p.Session)
	if errors.Is(err, auth.ErrSessionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if current {
		http.SetCookie(w, s.Auth.SessionCookie("", -1))
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/me/sessions/end-others: ends every other session of the caller's account (contract 0114 §2).
func (s *Server) endMyOtherSessions(w http.ResponseWriter, r *http.Request, c *caller) {
	if !securityGuard(w, c) {
		return
	}
	n, err := s.Auth.EndOtherSessions(r.Context(), c.p.User, c.p.Session)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ended": n})
}

// DELETE /api/v1/members/{user_id}/sessions: an owner ends every session of a member, in every organisation, and
// forgets their known browsers (contract 0114 §3).
func (s *Server) endMemberSessions(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerGuard(w, c) {
		return
	}
	id, email := s.memberOfCaller(w, r, c)
	if email == "" {
		return
	}
	if id == c.p.User.ID {
		writeError(w, http.StatusForbidden, "forbidden", msgEndOwnSessions)
		return
	}
	ctx := r.Context()
	n, err := s.Auth.EndAllSessions(pg.WithOrg(ctx, ""), id)
	if err != nil {
		fail(w, err)
		return
	}
	store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "auth.member_sessions_ended", "user/"+email, "every session of the member ended by an owner",
		map[string]any{"count": n})
	s.Auth.NoticeSessionsEnded(ctx, id, ownerName(c))
	writeJSON(w, http.StatusOK, map[string]any{"ended": n})
}

// allowlistGuard admits an owner with a browser session, as the SSO settings (contract 0096 §1, 0114 §5.1).
func (s *Server) allowlistGuard(w http.ResponseWriter, c *caller) bool {
	if c.p.Via != "session" || !isOwner(c) || c.actor.Org == "" {
		writeError(w, http.StatusForbidden, "forbidden", msgAllowlistForbidden)
		return false
	}
	return true
}

// allowlistView is the answer of GET and PUT /api/v1/ip-allowlist.
func (s *Server) allowlistView(r *http.Request, org string) (map[string]any, error) {
	res, err := s.DB.Query(pg.WithOrg(r.Context(), org), "select role, ranges, updated_by, updated_at from rk_ip_allowlist where org_id = $1 order by role", org)
	if err != nil {
		return nil, err
	}
	roles := []map[string]any{}
	for _, row := range res.Rows {
		roles = append(roles, map[string]any{"role": row[0], "ranges": textList(row[1]), "updated_by": row[2], "updated_at": row[3]})
	}
	return map[string]any{"roles": roles, "address": s.ClientIP(r)}, nil
}

// GET /api/v1/ip-allowlist (contract 0114 §5.1).
func (s *Server) getIPAllowlist(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.allowlistGuard(w, c) {
		return
	}
	v, err := s.allowlistView(r, c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// PUT /api/v1/ip-allowlist {roles: {role: [entries]}}: replaces the organisation's whole list (contract 0114 §5.1).
func (s *Server) putIPAllowlist(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.allowlistGuard(w, c) {
		return
	}
	var body struct {
		Roles map[string][]string `json:"roles"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	if len(body.Roles) > 200 {
		writeError(w, http.StatusUnprocessableEntity, "too_many_roles", "Terlalu banyak peran dalam satu daftar.")
		return
	}
	// owner is the kernel's own role, never declared by a module (contract 0114 §5.1: the owner's role may be limited too)
	roleOK := func(role string) bool { return role == "owner" || s.roleOK(role) }
	_, err := s.Auth.SetAllowlist(r.Context(), c.actor.Org, body.Roles, roleOK, c.actor.ID, c.p.User, s.ClientIP(r))
	var bad *auth.ErrBadIPRange
	var unknown *auth.ErrUnknownAllowlistRole
	var locks *auth.ErrAllowlistLocksOut
	switch {
	case errors.As(err, &bad):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "bad_ip_range", "message": bad.Error(), "entry": bad.Entry}})
		return
	case errors.As(err, &unknown):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "unknown_role", "message": unknown.Error(), "role": unknown.Role}})
		return
	case errors.Is(err, auth.ErrTooManyRanges):
		writeError(w, http.StatusUnprocessableEntity, "too_many_ranges", err.Error())
		return
	case errors.As(err, &locks):
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"code": "ip_allowlist_locks_out", "message": locks.Error(), "address": locks.Address, "role": locks.Role}})
		return
	case err != nil:
		fail(w, err)
		return
	}
	v, err := s.allowlistView(r, c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// writeIPNotAllowed answers 403 ip_not_allowed with the address the kernel saw (contract 0114 §5.2).
func writeIPNotAllowed(w http.ResponseWriter, e *auth.ErrIPNotAllowed) {
	writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]any{"code": "ip_not_allowed", "message": e.Error(), "address": e.Address}})
}
