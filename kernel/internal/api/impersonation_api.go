package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Impersonation for support (contract 0152). The owner views the app as a member from the owner's own browser session;
// the host's support team does the same under a grant the owner approved, with a session opened from a one-time code.
// While a session views as a member, impersonationGuard (from principal) lets reads through, refuses every write
// unless writes were asked for, and refuses anything about the member's account, credentials or tokens whatever was
// asked for. authed audits each write it lets through.

// impRefusal is a request refused while impersonating: 403 with its code.
type impRefusal struct{ code, msg string }

func (e *impRefusal) Error() string { return e.msg }

// Code names the refusal for the MCP 403 body.
func (e *impRefusal) Code() string { return e.code }

const (
	msgImpReadOnly  = "Kamu sedang melihat sebagai anggota ini (hanya baca). Perubahan tidak disimpan."
	msgImpForbidden = "Ini tidak bisa dilakukan saat melihat sebagai anggota: akun, keamanan, token, dan pengaturan tetap milik orangnya sendiri."
)

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// impAlways are the non-GET requests an impersonating session may always make: ending it, the form's computed values
// (a calculation, nothing is stored), and MCP, whose tools the MCP handler limits to reading (contract 0152 §4.2).
func impAlways(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodDelete && p == "/api/v1/impersonation":
		return true
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/compute/"):
		return true
	case r.Method == http.MethodPost && p == "/mcp":
		return true
	}
	return false
}

// impPrivateRead are GETs refused while someone views as the member: their account security (2-step, passkeys,
// sessions with addresses and devices, push devices) and integration keys stay theirs, and the connector consent
// callback is a GET that stores credentials (contract 0152 §4.3).
func impPrivateRead(p string) bool {
	if p == connectors.ConsentCallbackPath {
		return true
	}
	for _, pre := range []string{"/api/v1/me/security", "/api/v1/me/sessions", "/api/v1/me/passkeys", "/api/v1/me/two-factor", "/api/v1/me/push", "/api/v1/integration-keys"} {
		if p == pre || strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return false
}

// impWorkWrite are the writes an impersonation with writes may make (contract 0152 §4.1): the member's work on
// records (create, change, delete, submit, actions, comments, assignments, attachments), saved views, bulk edits,
// imports, restoring from Sampah, running a flow or a script endpoint. Nothing else: approval decisions, change sets,
// the member's account, tokens, devices, team, settings and connectors stay refused.
func impWorkWrite(r *http.Request) bool {
	p := r.URL.Path
	if r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/trash/") {
		return strings.HasSuffix(p, "/restore")
	}
	for _, pre := range []string{"/api/v1/r/", "/api/v1/attachments/", "/api/v1/views/", "/api/v1/bulk-edits", "/api/v1/imports/", "/api/v1/flows/", "/api/v1/m/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// impersonationGuard decides a request of an impersonating principal (contract 0152 §4).
func impersonationGuard(p *auth.Principal, r *http.Request) error {
	path := r.URL.Path
	if safeMethod(r.Method) {
		// reads of the record API and the app's own /auth/me; nothing that signs in, links or consents elsewhere
		if (strings.HasPrefix(path, "/api/v1/") && !impPrivateRead(path)) || path == "/auth/me" || path == "/mcp" {
			return nil
		}
		return &impRefusal{"impersonation_forbidden", msgImpForbidden}
	}
	if impAlways(r) {
		return nil
	}
	if !p.Impersonation.Writes {
		return &impRefusal{"impersonation_read_only", msgImpReadOnly}
	}
	if impWorkWrite(r) {
		return nil
	}
	return &impRefusal{"impersonation_forbidden", msgImpForbidden}
}

// impAudited reports whether r is a write authed audits as impersonation.write.
func impAudited(p *auth.Principal, r *http.Request) bool {
	return p != nil && p.Impersonation != nil && !safeMethod(r.Method) && !impAlways(r)
}

// impRefused records a refused request (audit impersonation.refused and the count on the impersonation).
func (s *Server) impRefused(r *http.Request, p *auth.Principal, ref *impRefusal) {
	im := p.Impersonation
	ctx := store.WithImpersonation(pg.WithOrg(context.WithoutCancel(r.Context()), im.Org), im.Tag())
	s.Auth.NoteImpersonatedWrite(ctx, im.ID, true)
	store.Audit(ctx, s.DB, im.Org, p.User.Email, "impersonation.refused", "user/"+p.User.Email, r.Method+" "+r.URL.Path+" refused",
		map[string]any{"method": r.Method, "path": r.URL.Path, "code": ref.code})
}

// impStatus records the status a write answered.
type impStatus struct {
	http.ResponseWriter
	status int
}

func (w *impStatus) WriteHeader(c int) {
	if w.status == 0 {
		w.status = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *impStatus) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *impStatus) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// impWrite runs h for an allowed write and audits it afterwards as impersonation.write (contract 0152 §5).
func (s *Server) impWrite(w http.ResponseWriter, r *http.Request, c *caller, h func(w http.ResponseWriter, r *http.Request, c *caller)) {
	sw := &impStatus{ResponseWriter: w}
	h(sw, r, c)
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	im := c.p.Impersonation
	ctx := context.WithoutCancel(r.Context())
	s.Auth.NoteImpersonatedWrite(ctx, im.ID, false)
	store.Audit(ctx, s.DB, im.Org, c.p.User.Email, "impersonation.write", "user/"+c.p.User.Email, r.Method+" "+r.URL.Path,
		map[string]any{"method": r.Method, "path": r.URL.Path, "status": sw.status})
}

func (s *Server) impersonationRoutes(mux *http.ServeMux, a func(func(http.ResponseWriter, *http.Request, *caller)) http.HandlerFunc) {
	mux.HandleFunc("POST /api/v1/impersonations", a(s.startImpersonation))
	mux.HandleFunc("GET /api/v1/impersonations", a(s.listImpersonations))
	mux.HandleFunc("POST /api/v1/impersonations/{id}/end", a(s.endImpersonation))
	mux.HandleFunc("DELETE /api/v1/impersonation", a(s.stopImpersonation))
	mux.HandleFunc("GET /api/v1/me/impersonations", a(s.myImpersonations))
	mux.HandleFunc("GET /api/v1/support-grants", a(s.listSupportGrants))
	mux.HandleFunc("POST /api/v1/support-grants", a(s.createSupportGrant))
	mux.HandleFunc("DELETE /api/v1/support-grants/{id}", a(s.revokeSupportGrant))
	mux.HandleFunc("POST /auth/impersonation", s.exchangeSupportCode)
	if s.Internal != nil && s.Internal.Token != "" {
		mux.HandleFunc("GET /_rangka/support-grants", s.internalOnly(s.hostSupportGrants))
		mux.HandleFunc("POST /_rangka/impersonations", s.internalOnly(s.hostStartSupport))
		mux.HandleFunc("DELETE /_rangka/impersonations/{id}", s.internalOnly(s.hostEndSupport))
	}
}

func impFail(w http.ResponseWriter, err error) {
	var ie *auth.ImpersonationError
	if errors.As(err, &ie) {
		writeError(w, ie.Status, ie.Code, ie.Msg)
		return
	}
	fail(w, err)
}

// ownerOnly answers 403 unless the caller is an owner of the org (never true while impersonating: the member viewed
// as is never an owner).
func ownerOnly(w http.ResponseWriter, c *caller) bool {
	if !c.p.User.HasRole("owner") || c.p.Impersonation != nil {
		writeError(w, http.StatusForbidden, "owner_only", "Hanya pemilik usaha yang bisa melakukan ini.")
		return false
	}
	return true
}

// POST /api/v1/impersonations {user_id, reason, minutes, writes} → 201 {impersonation}
func (s *Server) startImpersonation(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		UserID  int64  `json:"user_id"`
		Reason  string `json:"reason"`
		Minutes int    `json:"minutes"`
		Writes  bool   `json:"writes"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	im, err := s.Auth.StartImpersonation(r.Context(), c.p, auth.StartImpersonation{UserID: body.UserID, Reason: body.Reason, Minutes: body.Minutes, Writes: body.Writes})
	if err != nil {
		impFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"impersonation": im})
}

// GET /api/v1/impersonations[?active=true][&user_id=] → {data} (owner)
func (s *Server) listImpersonations(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerOnly(w, c) {
		return
	}
	uid, _ := strconv.ParseInt(r.URL.Query().Get("user_id"), 10, 64)
	active := r.URL.Query().Get("active") == "true"
	list, err := s.Auth.Impersonations(r.Context(), c.actor.Org, uid, active, 100)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// POST /api/v1/impersonations/{id}/end → 200 {impersonation} (owner: any active one of the org)
func (s *Server) endImpersonation(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerOnly(w, c) {
		return
	}
	im, err := s.Auth.EndImpersonation(r.Context(), c.actor.Org, r.PathValue("id"), c.p.User.Email, auth.EndedByPerson)
	if err != nil {
		fail(w, err)
		return
	}
	if im == nil {
		writeError(w, http.StatusNotFound, "not_found", "Tidak ada sesi lihat sebagai yang aktif dengan id ini.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"impersonation": im})
}

// DELETE /api/v1/impersonation → 204: the impersonator ends their own view as the member. An owner's session goes back
// to the owner; a support session ends (its cookie is cleared).
func (s *Server) stopImpersonation(w http.ResponseWriter, r *http.Request, c *caller) {
	im := c.p.Impersonation
	if im == nil {
		writeError(w, http.StatusNotFound, "not_impersonating", "Kamu tidak sedang melihat sebagai anggota lain.")
		return
	}
	if _, err := s.Auth.EndImpersonation(r.Context(), im.Org, im.ID, im.ByEmail, auth.EndedByPerson); err != nil {
		fail(w, err)
		return
	}
	if im.ByKind == auth.ImpersonatorSupport {
		http.SetCookie(w, s.Auth.SessionCookie("", -1))
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/v1/me/impersonations → {data}: who viewed the app as the caller in this org, newest first (contract 0152 §7).
func (s *Server) myImpersonations(w http.ResponseWriter, r *http.Request, c *caller) {
	if c.p.User.ID == 0 || !c.p.Person() {
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	}
	list, err := s.Auth.Impersonations(r.Context(), c.actor.Org, c.p.User.ID, false, 50)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// GET /api/v1/support-grants → {data} (owner)
func (s *Server) listSupportGrants(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerOnly(w, c) {
		return
	}
	list, err := s.Auth.SupportGrants(r.Context(), c.actor.Org, false)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "host": s.Internal != nil && s.Internal.Token != ""})
}

// POST /api/v1/support-grants {hours, writes, note} → 201 {grant} (owner, browser session)
func (s *Server) createSupportGrant(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		Hours  int    `json:"hours"`
		Writes bool   `json:"writes"`
		Note   string `json:"note"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	g, err := s.Auth.CreateSupportGrant(r.Context(), c.p, body.Hours, body.Writes, body.Note)
	if err != nil {
		impFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"grant": g})
}

// DELETE /api/v1/support-grants/{id} → 204 (owner); open support sessions under it end
func (s *Server) revokeSupportGrant(w http.ResponseWriter, r *http.Request, c *caller) {
	if !ownerOnly(w, c) {
		return
	}
	ok, err := s.Auth.RevokeSupportGrant(r.Context(), c.actor.Org, r.PathValue("id"), c.p.User.Email)
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "Tidak ada akses dukungan aktif dengan id ini.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /auth/impersonation {code} → 200 {user, impersonation} with the support session's cookie (contract 0152 §3.3).
// A session that came with the request ends first, as a SAML sign-in does: a new session never reuses a value.
func (s *Server) exchangeSupportCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	ctx := r.Context()
	tok, u, im, err := s.Auth.ExchangeSupportCode(ctx, body.Code)
	if err != nil {
		impFail(w, err)
		return
	}
	if ck, err := r.Cookie(auth.CookieName); err == nil && ck.Value != "" {
		s.Auth.Logout(ctx, ck.Value)
	}
	ttl := int(im.ExpiresAt.Sub(s.Auth.Clock()).Seconds())
	if ttl < 1 {
		ttl = 1
	}
	http.SetCookie(w, s.Auth.SessionCookie(tok, ttl))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"user": u, "impersonation": im})
}

// ---------------------------------------------------------------- the host (contract 0152 §3.2)

// GET /_rangka/support-grants?org= → {data}: the org's active grants.
func (s *Server) hostSupportGrants(w http.ResponseWriter, r *http.Request) {
	org := r.URL.Query().Get("org")
	if org == "" {
		writeError(w, http.StatusBadRequest, "invalid", "org is required")
		return
	}
	list, err := s.Auth.SupportGrants(pg.WithOrg(r.Context(), org), org, true)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// POST /_rangka/impersonations {org, grant, user_id | email, by_email, by_name, reason, minutes, writes} → 201
// {impersonation, code, code_expires_at, link}
func (s *Server) hostStartSupport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Org     string `json:"org"`
		Grant   string `json:"grant"`
		UserID  int64  `json:"user_id"`
		Email   string `json:"email"`
		ByEmail string `json:"by_email"`
		ByName  string `json:"by_name"`
		Reason  string `json:"reason"`
		Minutes int    `json:"minutes"`
		Writes  bool   `json:"writes"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if body.Org == "" || body.Grant == "" {
		writeError(w, http.StatusBadRequest, "invalid", "org and grant are required")
		return
	}
	im, code, until, err := s.Auth.StartSupport(r.Context(), auth.SupportStart{Org: body.Org, Grant: body.Grant, UserID: body.UserID, Email: body.Email,
		ByEmail: body.ByEmail, ByName: body.ByName, Reason: body.Reason, Minutes: body.Minutes, Writes: body.Writes})
	if err != nil {
		impFail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"impersonation": im, "code": code, "code_expires_at": until.UTC().Format(time.RFC3339),
		"link": strings.TrimRight(s.Auth.Issuer, "/") + "/app/#/masuk/dukungan?k=" + url.QueryEscape(code)})
}

// DELETE /_rangka/impersonations/{id}?org= → 204: the host ends a support impersonation.
func (s *Server) hostEndSupport(w http.ResponseWriter, r *http.Request) {
	org := r.URL.Query().Get("org")
	ctx := pg.WithOrg(r.Context(), org)
	im, err := s.Auth.Impersonation(ctx, org, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if im == nil || im.ByKind != auth.ImpersonatorSupport {
		writeError(w, http.StatusNotFound, "not_found", "no such support impersonation")
		return
	}
	if _, err := s.Auth.EndImpersonation(ctx, org, im.ID, im.ByEmail, auth.EndedByPerson); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
