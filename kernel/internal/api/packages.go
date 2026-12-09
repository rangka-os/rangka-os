package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// App packages (contract 0004 §5): reading and planning need meta.changesets.propose, the catalogue's rule (0036 §3);
// purge and the detached rows are owner only. The assistant reads GET /packages (and MCP rangka_packages); its
// writes are 403 ai_forbidden here and in authed. Purge is proposed here and approved in the Console; its apply is
// the operator's (changeset.Service.ApplyPurge), never a route.

const msgPackagesForbidden = "Paket hanya untuk yang boleh mengusulkan perubahan"

// packagesGuard answers and returns false when the caller may not read (write false) or plan (write true).
func (s *Server) packagesGuard(w http.ResponseWriter, c *caller, write bool) bool {
	if s.Packages == nil {
		writeError(w, 501, "packages_disabled", "Paket tidak tersedia di kernel ini")
		return false
	}
	if write && c.p.Via == "ai" {
		writeError(w, 403, "ai_forbidden", "Zafdoz dan helper hanya membaca paket; pemilik usaha yang merencanakannya.")
		return false
	}
	if !s.mayReadCatalogue(c.actor, c.p.Human() || (!write && c.p.Via == "ai")) {
		writeError(w, 403, "forbidden", msgPackagesForbidden)
		return false
	}
	return true
}

// GET /api/v1/packages
func (s *Server) getPackages(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.packagesGuard(w, c, false) {
		return
	}
	st, err := s.Packages.Status(r.Context())
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

// POST /api/v1/packages/plan {install?, upgrade?, uninstall?, to?} → 201, the previewed change set.
func (s *Server) planPackages(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.packagesGuard(w, c, true) {
		return
	}
	var body packages.Request
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_request", "body must be {install?: [...], upgrade?: [...], uninstall?: [...], to?}")
		return
	}
	cs, err := s.Packages.Plan(r.Context(), ChangeActor(c.p), body)
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, cs)
}

// POST /api/v1/packages/refresh → {serial, refreshed_at}
func (s *Server) refreshPackages(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.packagesGuard(w, c, true) {
		return
	}
	if err := s.Changes.CanPropose(r.Context(), ChangeActor(c.p)); err != nil { // the ruang coba changes nothing here
		csFail(w, err)
		return
	}
	idx, err := s.Packages.Refresh(r.Context())
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"serial": idx.Serial, "refreshed_at": s.Packages.RefreshedAt().Format(time.RFC3339)})
}

// POST /api/v1/packages/purge {name, confirm} → 201, the previewed purge change set (owner only).
func (s *Server) purgePackage(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.packagesGuard(w, c, true) {
		return
	}
	if !isOwner(c) {
		writeError(w, 403, "forbidden", "Hapus data paket hanya untuk pemilik")
		return
	}
	var body struct {
		Name    string `json:"name"`
		Confirm string `json:"confirm"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_request", "body must be {name, confirm}")
		return
	}
	cs, err := s.Packages.Purge(r.Context(), ChangeActor(c.p), body.Name, body.Confirm)
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, cs)
}

// GET /api/v1/packages/detached/{model}?limit=&offset=&format=csv: the owner's read-only rows of a detached model.
func (s *Server) detachedRows(w http.ResponseWriter, r *http.Request, c *caller) {
	if c.p.Via == "ai" {
		writeError(w, 403, "ai_forbidden", "Zafdoz dan helper tidak membaca data paket yang dilepas; minta pemilik usaha.")
		return
	}
	if !s.packagesGuard(w, c, false) {
		return
	}
	if !isOwner(c) {
		writeError(w, 403, "forbidden", "Data paket yang dilepas hanya untuk pemilik")
		return
	}
	model := r.PathValue("model")
	csvOut := r.URL.Query().Get("format") == "csv"
	limit, offset := intParam(r, "limit", 50), intParam(r, "offset", 0)
	if csvOut {
		limit, offset = 500, 0
	}
	rows, total, err := s.Packages.DetachedRows(r.Context(), c.actor, model, limit, offset)
	if err != nil {
		csFail(w, err)
		return
	}
	w.Header().Set("X-Total-Count", strconv.FormatInt(total, 10))
	if !csvOut {
		writeJSON(w, 200, map[string]any{"data": rows, "total": total})
		return
	}
	// CSV: every row, read a page at a time into memory first, so a page that fails is an error answer, never a
	// truncated 200
	m := s.Engine.Reg().Models[model]
	cols := []string{"name"}
	for _, f := range m.Fields {
		if f.Name != "name" && f.Type != "table" {
			cols = append(cols, f.Name)
		}
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	cw.Write(cols)
	for {
		for _, rec := range rows {
			line := make([]string, len(cols))
			for i, col := range cols {
				if v := rec[col]; v != nil {
					line[i] = csvSafe(fmt.Sprint(v))
				}
			}
			cw.Write(line)
		}
		offset += len(rows)
		if len(rows) < limit || int64(offset) >= total {
			break
		}
		if rows, _, err = s.Packages.DetachedRows(r.Context(), c.actor, model, limit, offset); err != nil {
			csFail(w, err)
			return
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.csv"`, model))
	w.WriteHeader(200)
	w.Write(buf.Bytes())
}

// mcpPackages serves MCP rangka_packages: the same answer as GET /api/v1/packages, under the same rule.
func (s *Server) mcpPackages(ctx context.Context, a engine.Actor, human bool) (any, error) {
	if s.Packages == nil {
		return nil, &changeset.Error{Status: 501, Code: "packages_disabled", Msg: "Paket tidak tersedia di kernel ini"}
	}
	if !s.mayReadCatalogue(a, human) {
		return nil, &changeset.Error{Status: 403, Code: "forbidden", Msg: msgPackagesForbidden}
	}
	return s.Packages.Status(pg.WithOrg(ctx, a.Org))
}
