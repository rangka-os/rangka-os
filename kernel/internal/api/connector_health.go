package api

import (
	"net/http"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Connector health (contract 0080 §6): the same people who read connector keys (0017 §3), without needing a secrets
// driver. No answer holds a secret value: messages are the scrubbed audit text, scrubbed again with the current keys.

// connectorHealthGuard answers 403 for Zafdoz, helpers and members who may not manage connector keys.
func (s *Server) connectorHealthGuard(w http.ResponseWriter, c *caller) bool {
	switch c.p.Via {
	case "ai", "oidc":
		writeError(w, 403, "ai_forbidden", "Zafdoz dan helper tidak bisa membaca kesehatan penghubung; minta pemilik usaha.")
		return false
	}
	if !s.mayManageSecrets(c) {
		writeError(w, 403, "forbidden", "Kesehatan penghubung hanya bisa dilihat oleh pemilik atau peran yang diberi izin connector_auth")
		return false
	}
	if s.Connectors == nil {
		writeError(w, 501, "connectors_disabled", "the connector runtime is not running on this kernel")
		return false
	}
	return true
}

// healthOpts says whether a connector is installed and whether this kernel serves it (a host connector, 0063).
func (s *Server) healthOpts(reg *meta.Registry) func(string) connectors.HealthOpts {
	installed := map[string]bool{}
	for _, n := range InstalledConnectors(reg) {
		installed[n] = true
	}
	return func(name string) connectors.HealthOpts {
		c := meta.AsMap(reg.Connectors[name].Data)
		return connectors.HealthOpts{Installed: installed[name], HostUnavailable: meta.ProvidedBy(c) == "host" && !s.HostConnectors[name]}
	}
}

// GET /api/v1/connectors/health: every installed connector of the org, in one batch.
func (s *Server) listConnectorHealth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorHealthGuard(w, c) {
		return
	}
	reg := s.Engine.Reg()
	names := InstalledConnectors(reg)
	list, err := s.Connectors.HealthMany(r.Context(), c.actor.Org, names, s.healthOpts(reg), false)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]any, len(list))
	for i, h := range list {
		out[i] = h
	}
	writeJSON(w, 200, map[string]any{"org": c.actor.Org, "at": time.Now().UTC().Format(time.RFC3339), "connectors": out})
}

// GET /api/v1/connectors/{connector}/health: one connector with its recent errors.
func (s *Server) getConnectorHealth(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorHealthGuard(w, c) {
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	reg := s.Engine.Reg()
	h, err := s.Connectors.Health(r.Context(), c.actor.Org, name, s.healthOpts(reg)(name))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, h)
}
