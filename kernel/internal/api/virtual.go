package api

import (
	"net/http"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// virtualRoutes are the routes a virtual model answers (contract 0157 §2): its list, its records, aggregates, pivots,
// exports and saved views. Every other route that names a virtual model keeps or writes a row about it (§5).
var virtualRoutes = map[string]bool{
	"GET /api/v1/r/{model}":                        true,
	"GET /api/v1/r/{model}/{name}":                 true,
	"GET /api/v1/aggregate/{model}":                true,
	"GET /api/v1/pivot/{model}":                    true,
	"GET /api/v1/export/r/{model}":                 true,
	"GET /api/v1/export/pivot/{model}":             true,
	"GET /api/v1/views/{model}":                    true,
	"POST /api/v1/views/{model}":                   true,
	"GET /api/v1/views/{model}/{id}":               true,
	"PATCH /api/v1/views/{model}/{id}":             true,
	"DELETE /api/v1/views/{model}/{id}":            true,
	"PUT /api/v1/views/{model}/defaults/{role}":    true,
	"DELETE /api/v1/views/{model}/defaults/{role}": true,
}

// virtualGate refuses a route that names a virtual model and is not one of virtualRoutes: 409 virtual_read_only for a
// write, virtual_unsupported for a read of something kept per record (contract 0157 §5). nil otherwise.
func (s *Server) virtualGate(r *http.Request) error {
	model := r.PathValue("model")
	if model == "" || virtualRoutes[r.Pattern] {
		return nil
	}
	if m := s.Engine.Reg().Model(model); !m.IsVirtual() {
		return nil
	}
	// a background run (POST /pivot/{model}/runs) writes nothing to the model: it is a feature, not a write
	write := r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasSuffix(r.Pattern, "/runs")
	return s.Engine.VirtualRefusal(model, write)
}

// virtualServed is a virtual model's virtual: key as GET /meta serves it: the source and, for a connector, its name
// and label; the statement and the action mapping stay on the server.
func virtualServed(reg *meta.Registry, m *meta.Model) map[string]any {
	out := map[string]any{"source": m.Virtual.Source}
	if m.Virtual.Source == "connector" {
		out["connector"] = m.Virtual.Connector
		label := m.Virtual.Connector
		if d := reg.Connectors[m.Virtual.Connector]; d != nil {
			if l := meta.LabelOf(meta.AsMap(d.Data)["label"]); l.Text() != "" {
				label = l.Text()
			}
		}
		out["connector_label"] = label
	}
	return out
}
