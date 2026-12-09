package api

import (
	"context"
	"net/http"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The active environment of a connector (contract 0079 §2). GET reports the connector's environments, the active one
// and who set it; PUT switches it for the caller's org. The callers are those of a secret write (0017 §3): the owner
// or a connector_auth role, a secrets:write token; a host connector (0063 §2) is switched only by a secrets:host token.
// A switch is audited connector.environment and drops a company connector's test state (0033 §3).

const msgNoEnvironments = "Penghubung ini tidak punya pilihan lingkungan (uji coba atau transaksi nyata)."

// connectorEnvironmentBody is the GET answer for one connector in one org; nil when it has no environments.
func (s *Server) connectorEnvironmentBody(ctx context.Context, org, name string) (map[string]any, error) {
	c := meta.AsMap(s.Engine.Reg().Connectors[name].Data)
	envs := meta.ConnectorEnvironments(c)
	if len(envs) == 0 {
		return nil, nil
	}
	def := meta.DefaultEnvironment(envs)
	body := map[string]any{"connector": name, "environments": meta.CatalogueEnvironments(c), "active": def, "default": def, "set_by": nil, "set_at": nil}
	stored, err := store.GetConnectorEnvironment(ctx, s.DB, org, name)
	if err != nil {
		return nil, err
	}
	if stored != nil && meta.FindEnvironment(envs, stored.Environment) != nil {
		body["active"], body["set_by"], body["set_at"] = stored.Environment, stored.SetBy, stored.SetAt.UTC().Format(time.RFC3339)
	}
	return body, nil
}

func (s *Server) getConnectorEnvironment(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorCallerGuard(w, c, false) { // no secret is read: a kernel without secrets still switches
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	body, err := s.connectorEnvironmentBody(r.Context(), c.actor.Org, name)
	if err != nil {
		fail(w, err)
		return
	}
	if body == nil {
		writeError(w, 404, "no_environments", msgNoEnvironments)
		return
	}
	writeJSON(w, 200, body)
}

func (s *Server) putConnectorEnvironment(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.connectorCallerGuard(w, c, true) {
		return
	}
	name := r.PathValue("connector")
	if !s.connectorExists(w, name) {
		return
	}
	source, ok := s.hostWriteGuard(w, c, name)
	if !ok {
		return
	}
	var in struct {
		Environment string `json:"environment"`
	}
	if err := readJSON(r, &in); err != nil || in.Environment == "" {
		writeError(w, 400, "bad_json", `send {"environment": "…"}`)
		return
	}
	ctx := r.Context()
	conn := meta.AsMap(s.Engine.Reg().Connectors[name].Data)
	envs := meta.ConnectorEnvironments(conn)
	if len(envs) == 0 {
		writeError(w, 404, "no_environments", msgNoEnvironments)
		return
	}
	if meta.FindEnvironment(envs, in.Environment) == nil {
		writeError(w, 422, "unknown_environment", "Penghubung "+name+" tidak punya lingkungan "+in.Environment+".")
		return
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback(ctx)
	// one switch per (org, connector) at a time, so the audit's from is the value this switch replaces
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 79))", c.actor.Org+"|"+name); err != nil {
		fail(w, err)
		return
	}
	stored, err := store.GetConnectorEnvironment(ctx, tx, c.actor.Org, name)
	if err != nil {
		fail(w, err)
		return
	}
	from := ""
	if stored != nil {
		from = stored.Environment
	}
	from = connectors.EnvironmentFor(conn, from).Name
	if from != in.Environment {
		if _, err := store.SetConnectorEnvironment(ctx, tx, c.actor.Org, name, in.Environment, c.actor.ID); err != nil {
			fail(w, err)
			return
		}
		data := map[string]any{"connector": name, "from": from, "to": in.Environment}
		if source == secrets.ByHost {
			data["by"] = secrets.ByHost
		}
		if err := store.Audit(ctx, tx, c.actor.Org, c.actor.ID, "connector.environment", "connector/"+name,
			"environment "+in.Environment+" (was "+from+")", data); err != nil {
			fail(w, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		fail(w, err)
		return
	}
	body, err := s.connectorEnvironmentBody(ctx, c.actor.Org, name)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, body)
}
