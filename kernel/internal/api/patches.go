package api

import (
	"context"
	"net/http"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Data patches (contract 0134 §6): the installed units' patches in run order, with the caller's org's record. Read by
// whoever may propose changes (the catalogue's and Paket's rule); the assistant may read.

// PatchStatus is one patch and its record in an org.
type PatchStatus struct {
	Unit      string     `json:"unit"`
	Name      string     `json:"name"`
	Since     string     `json:"since"`
	Label     meta.Label `json:"label,omitempty"`
	File      string     `json:"file"`
	AppliedAt *string    `json:"applied_at"` // null while pending
	Baseline  bool       `json:"baseline"`
	Created   int        `json:"created"`
	Updated   int        `json:"updated"`
	Deleted   int        `json:"deleted"`
}

// Patches lists reg's patches with org's rk_data_patches rows.
func Patches(ctx context.Context, db pg.Querier, reg *meta.Registry, org string) ([]PatchStatus, error) {
	done, err := store.AppliedPatches(pg.WithOrg(ctx, org), db, org)
	if err != nil {
		return nil, err
	}
	out := []PatchStatus{}
	for _, p := range reg.Patches() {
		st := PatchStatus{Unit: p.Unit, Name: p.Name, Since: p.Since, Label: p.Label, File: p.Key}
		if a, ok := done[p.ID()]; ok {
			at := a.AppliedAt.UTC().Format(time.RFC3339)
			st.AppliedAt, st.Baseline, st.Created, st.Updated, st.Deleted = &at, a.Baseline, a.Created, a.Updated, a.Deleted
		}
		out = append(out, st)
	}
	return out, nil
}

// GET /api/v1/patches
func (s *Server) getPatches(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.mayReadCatalogue(c.actor, c.p.Human() || c.p.Via == "ai") {
		writeError(w, 403, "forbidden", msgPackagesForbidden)
		return
	}
	list, err := Patches(r.Context(), s.DB, s.Engine.Reg(), c.actor.Org)
	if err != nil {
		writeError(w, 500, "internal", "could not read the data patches")
		return
	}
	writeJSON(w, 200, map[string]any{"patches": list})
}

// mcpPatches serves MCP rangka_patches: GET /api/v1/patches for the caller, read only.
func (s *Server) mcpPatches(ctx context.Context, a engine.Actor, human bool) (any, error) {
	if !s.mayReadCatalogue(a, human) {
		return nil, &changeset.Error{Status: 403, Code: "forbidden", Msg: msgPackagesForbidden}
	}
	list, err := Patches(ctx, s.DB, s.Engine.Reg(), a.Org)
	if err != nil {
		return nil, err
	}
	return map[string]any{"patches": list}, nil
}
