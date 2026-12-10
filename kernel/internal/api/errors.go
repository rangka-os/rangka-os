package api

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The error log (contract 0131 §1.4): the owner reads the organisation's groups and their occurrences, and marks a
// group resolved or open again. Messages were redacted when they were stored.

// errorLogOwner admits whom the audit screen admits (contract 0123 §3.1): an owner of the organisation by browser
// session, API token or OIDC token. The assistant, a cashier PIN session, a chat relay and a paired device are refused
// like there: a message may still name a customer after redaction. It answers when it refuses.
func (s *Server) errorLogOwner(w http.ResponseWriter, c *caller) bool {
	switch c.p.Via {
	case "session", "dev", "token", "oidc":
	default:
		writeError(w, http.StatusForbidden, "forbidden", "Log galat hanya bisa dibuka pemilik usaha.")
		return false
	}
	if c.p.Chat || c.actor.Org == "" || !isOwner(c) {
		writeError(w, http.StatusForbidden, "forbidden", "Log galat hanya bisa dibuka pemilik usaha.")
		return false
	}
	return true
}

func (s *Server) listErrors(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.errorLogOwner(w, c) {
		return
	}
	q := r.URL.Query()
	rid := q.Get("request_id")
	if len(rid) > 128 {
		writeError(w, 400, "bad_filter", "request_id is at most 128 characters")
		return
	}
	groups, open, err := errlog.List(r.Context(), s.DB, c.actor.Org, errlog.Filter{Source: q.Get("source"), State: q.Get("state"),
		Level: q.Get("level"), Query: q.Get("q"), RequestID: rid, Limit: intParam(r, "limit", 50)})
	if errors.Is(err, errlog.ErrBadFilter) {
		writeError(w, 400, "bad_filter", "source is http, flow or job; state is open or resolved; level is error or warn")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": groups, "open": open})
}

func errorGroupID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, 404, "not_found", "error group not found")
		return 0, false
	}
	return id, true
}

func (s *Server) getErrorGroup(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.errorLogOwner(w, c) {
		return
	}
	id, ok := errorGroupID(w, r)
	if !ok {
		return
	}
	g, err := errlog.Get(r.Context(), s.DB, c.actor.Org, id)
	if err != nil {
		fail(w, err)
		return
	}
	if g == nil {
		writeError(w, 404, "not_found", "error group not found")
		return
	}
	writeJSON(w, 200, g)
}

// resolveErrorGroup is POST /system/errors/{id}/resolve (resolved true) and /reopen (false). A resolved group opens
// again by itself at its next occurrence.
func (s *Server) resolveErrorGroup(resolved bool) func(w http.ResponseWriter, r *http.Request, c *caller) {
	return func(w http.ResponseWriter, r *http.Request, c *caller) {
		if !s.errorLogOwner(w, c) {
			return
		}
		id, ok := errorGroupID(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		found, err := errlog.SetResolved(ctx, s.DB, c.actor.Org, id, resolved, c.actor.ID, time.Now())
		if err != nil {
			fail(w, err)
			return
		}
		if !found {
			writeError(w, 404, "not_found", "error group not found")
			return
		}
		kind, summary := "error.resolved", "galat ditandai selesai"
		if !resolved {
			kind, summary = "error.reopened", "galat dibuka lagi"
		}
		if err := store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, kind, "error/"+strconv.FormatInt(id, 10), summary, map[string]any{"group": id}); err != nil && s.Log != nil {
			s.Log("audit: %v", err)
		}
		g, err := errlog.Get(ctx, s.DB, c.actor.Org, id)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, g)
	}
}

// MetricsTokenEnv names the bearer token a Prometheus scraper sends to GET /metrics (contract 0131 §3).
const MetricsTokenEnv = "RANGKA_METRICS_TOKEN"

// serveMetrics is GET /metrics in the Prometheus text format. It answers only when system.rk observability.metrics
// is not false and the request carries the operator's RANGKA_METRICS_TOKEN as a bearer token: the metrics are the
// whole installation's, so no organisation's credential reads them. 404 when the endpoint is off.
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if s.Telemetry == nil || s.MetricsToken == "" || s.Engine.Reg().SystemConfig("observability.metrics") == false {
		http.NotFound(w, r)
		return
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(s.MetricsToken)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
		writeError(w, http.StatusUnauthorized, "unauthenticated", "GET /metrics needs the scraper's bearer token")
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.Telemetry.Reg.WritePrometheus(r.Context(), w); err != nil && s.Log != nil {
		s.Log("metrics: %v", err)
	}
}
