package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// eventAllow is the SSE filter for one caller: a record event passes when the caller may read the record.
// The record is loaded only when the model-level grant is conditional (if:); a deleted record then fails to
// load and is dropped, while with an unconditional read it passes. An approval event passes when the caller
// may see the request (GetApproval: read on its record, inside the caller's row scope; a flow request for owner
// and its approver roles). Other events (change sets, jobs) pass. A record event must also be inside the
// caller's row scope (engine.EventVisible, contract 0010 §7), which is checked first from the event's own fields.
func (s *Server) eventAllow(ctx context.Context, a engine.Actor) func(store.Event) bool {
	inScope := s.Engine.EventVisible(a) // nil when a has no row scope
	return func(ev store.Event) bool {
		if ev.Type == "approval" {
			_, err := s.Engine.GetApproval(ctx, a, ev.ID)
			return err == nil
		}
		if ev.Type == "appearance" || ev.Type == "notice" || ev.Type == "locale" { // only the person's own connections (contracts 0067 §6, 0066 §4.1, 0125 §2)
			return ev.ID != "" && strings.EqualFold(ev.ID, a.ID)
		}
		// an installation-wide job (org "", the hourly audit_purge of rangka-os#418) is the operator's: the hub hands
		// org "" events to every org's stream, so a person signed in to an org does not get its job events
		if ev.Type == "job" && ev.Org == "" && a.Org != "" {
			return false
		}
		if ev.Type != "record" && ev.Type != "timeline" { // a timeline event is filtered as its record's (contract 0105 §5)
			return true
		}
		if inScope != nil && !inScope(ev) {
			return false
		}
		e := s.Engine
		if e.Unconditional(a, ev.Model, "read") {
			return true
		}
		if !e.Can(ctx, a, ev.Model, "read", nil) {
			return false
		}
		_, err := e.Get(ctx, a, ev.Model, ev.Name) // Get checks read on the stored record
		return err == nil
	}
}

// recordHandler handles a route on one record after recordGuard let the caller through.
type recordHandler func(w http.ResponseWriter, r *http.Request, c *caller, rec store.Record)

// recordGuard protects routes on /api/v1/r/{model}/{name}/...: it loads the record through engine.GetFor (which
// checks read and action on the stored record), and only then runs next. A refusal is the 403 body.
func (s *Server) recordGuard(action string, next recordHandler) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request, c *caller) {
		model := r.PathValue("model")
		// the action is decided on the stored record, before fields hidden from the caller are dropped
		rec, err := s.Engine.GetFor(r.Context(), c.actor, model, r.PathValue("name"), action)
		if err != nil {
			fail(w, err)
			return
		}
		next(w, r, c, rec)
	})
}
