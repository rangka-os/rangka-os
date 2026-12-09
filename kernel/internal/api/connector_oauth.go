package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
)

// Connector OAuth consent (contract 0090 §4). The status reads like GET …/auth; start and disconnect are a person's
// (session) acts, owner or connector_auth; the callback is a browser navigation from the vendor (or the host) and
// always answers with a redirect to the Console that carries a result code, never a token, code or state.

// consentStartRate is 10 starts per person and org, one more every 30 seconds; consentCallbackRate is 30 callbacks
// per client address, one more every 6 seconds (§4).
var (
	consentStartRate    = ratelimit.Rate{RPS: 1.0 / 30, Burst: 10}
	consentCallbackRate = ratelimit.Rate{RPS: 1.0 / 6, Burst: 30}
)

const consentReturnDefault = "/console/#/connectors"

// consentReturn keeps the post-callback target on this site and in the Console or the web app (no open redirect).
func consentReturn(raw string) string {
	path, _, _ := strings.Cut(raw, "#")
	if raw == "" || auth.SafePath(raw) != raw || !(strings.HasPrefix(raw, "/console/") || strings.HasPrefix(raw, "/app/")) ||
		strings.Contains(path, "..") || strings.Contains(path, "%") {
		return consentReturnDefault
	}
	return raw
}

// consentGuard is the start and disconnect rule: a signed-in person who may set the connector's keys.
func (s *Server) consentGuard(w http.ResponseWriter, c *caller) bool {
	if !c.p.Human() {
		writeError(w, 403, "forbidden", "Menyambungkan konektor dilakukan pemilik usaha di browser, bukan dengan token atau helper.")
		return false
	}
	if !s.mayManageSecrets(c) {
		writeError(w, 403, "forbidden", msgConnectorAuthForbidden)
		return false
	}
	if s.Connectors == nil || s.Secrets == nil {
		writeError(w, 501, "secrets_disabled", "secrets are not configured on this kernel")
		return false
	}
	return true
}

func writeConsentError(w http.ResponseWriter, e *connectors.ConsentError) {
	writeError(w, e.Status, e.Code, e.Message)
}

func (s *Server) logConsent(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

func (s *Server) getConnectorOAuth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorAuthGuard(w, c, false) {
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	if s.Connectors == nil {
		writeError(w, 501, "secrets_disabled", "connectors are not configured on this kernel")
		return
	}
	out, err := s.Connectors.ConsentStatus(r.Context(), c.actor.Org, name, s.Auth.Issuer)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) postConnectorOAuthStart(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.consentGuard(w, c) {
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	var body struct {
		ReturnTo string `json:"return_to"`
	}
	if r.ContentLength != 0 {
		if err := readJSON(r, &body); err != nil {
			writeError(w, 400, "bad_json", `send {"return_to": "/console/…"} or nothing`)
			return
		}
	}
	if _, err := s.consentStart.Wait(r.Context(), "start:"+c.actor.Org+"|"+c.actor.ID, consentStartRate); err != nil {
		var ref *ratelimit.Refused
		if errors.As(err, &ref) {
			w.Header().Set("Retry-After", strconv.Itoa(ref.RetrySeconds()))
		}
		writeError(w, 429, "rate_limited", "Terlalu sering memulai persetujuan. Tunggu sebentar lalu coba lagi.")
		return
	}
	target, exp, cerr := s.Connectors.ConsentStart(r.Context(), c.actor.Org, name, c.actor.ID, s.Auth.Issuer, consentReturn(body.ReturnTo))
	if cerr != nil {
		s.logConsent("connector oauth %s: start refused: %s (%s)", name, cerr.Code, cerr.Reason)
		writeConsentError(w, cerr)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"authorize_url": target, "expires_at": exp.UTC().Format(time.RFC3339)})
}

// connectorOAuthCallback is GET /api/v1/connectors/oauth/callback. It needs the person's session (the cookie is
// SameSite=Lax, so it comes with the vendor's top-level redirect) and redirects whatever happens.
func (s *Server) connectorOAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	redirect := func(returnTo, connector, code string) {
		u, err := url.Parse(consentReturn(returnTo))
		if err != nil {
			u, _ = url.Parse(consentReturnDefault)
		}
		q := u.Query()
		if code == "" {
			q.Set("oauth", "connected")
		} else {
			q.Set("oauth", "error")
			q.Set("code", code)
		}
		if connector != "" {
			q.Set("connector", connector)
		}
		u.RawQuery = q.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	if _, err := s.consentCallback.Wait(r.Context(), "cb:"+s.clientKey(r), consentCallbackRate); err != nil {
		redirect("", "", "rate_limited")
		return
	}
	p, err := s.principal(r)
	if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
		redirect("", "", "internal")
		return
	}
	if p == nil || p.User == nil || !p.Human() {
		redirect("", "", "signed_out")
		return
	}
	if s.Connectors == nil {
		redirect("", "", "secrets_disabled")
		return
	}
	actor := Actor(p)
	// the person must still be allowed to manage the connector's keys (owner or connector_auth, with the roles they hold now):
	// someone who lost the right after pressing Sambungkan cannot finish. The state stays unconsumed, as for signed_out.
	if !s.mayManageSecrets(&caller{p: p, actor: actor}) {
		redirect("", "", "forbidden")
		return
	}
	ctx := pg.WithOrg(r.Context(), actor.Org)
	res := s.Connectors.ConsentCallback(ctx, r.URL.Query(), actor.Org, actor.ID, s.Auth.Issuer)
	if res.Err != nil {
		s.logConsent("connector oauth %s: callback refused: %s (%s)", res.Connector, res.Err.Code, res.Err.Reason)
		redirect(res.ReturnTo, res.Connector, res.Err.Code)
		return
	}
	redirect(res.ReturnTo, res.Connector, "")
}

func (s *Server) deleteConnectorOAuth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.consentGuard(w, c) {
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	revoked, cerr := s.Connectors.Disconnect(r.Context(), c.actor.Org, name, c.actor.ID)
	if cerr != nil {
		s.logConsent("connector oauth %s: disconnect refused: %s (%s)", name, cerr.Code, cerr.Reason)
		writeConsentError(w, cerr)
		return
	}
	writeJSON(w, 200, map[string]any{"revoked": revoked})
}

// consentFields are the auth fields whose PUT or DELETE makes the tokens the owner's own (§4 "Pasted tokens win").
var consentFields = map[string]bool{"client_id": true, "client_secret": true, "access_token": true, "refresh_token": true}

// forgetConsent drops the connection row after a pasted OAuth field.
func (s *Server) forgetConsent(r *http.Request, c *caller, connector, field string) {
	if s.Connectors == nil || !consentFields[field] {
		return
	}
	if err := s.Connectors.ForgetConnection(r.Context(), c.actor.Org, connector); err != nil {
		s.logConsent("connector oauth %s: forget connection: %v", connector, err)
	}
}
