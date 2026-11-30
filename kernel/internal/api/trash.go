package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sampah, the restore bin (contract 0104 §4–§6): list, view, restore and purge deleted records.

// listTrash answers GET /api/v1/trash: the entries the caller may see, newest first.
func (s *Server) listTrash(w http.ResponseWriter, r *http.Request, c *caller) {
	before, ok := versionCursor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	page, err := s.Engine.TrashList(r.Context(), c.actor, engine.TrashQuery{Model: q.Get("model"), Q: q.Get("q"), Before: before, Limit: intParam(r, "limit", 50)})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// getTrash answers GET /api/v1/trash/{model}/{uid}: one entry with its masked record and files.
func (s *Server) getTrash(w http.ResponseWriter, r *http.Request, c *caller) {
	item, err := s.Engine.TrashGet(r.Context(), c.actor, r.PathValue("model"), r.PathValue("uid"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

// restoreTrash answers POST /api/v1/trash/{model}/{uid}/restore: the record back under its name and uid.
func (s *Server) restoreTrash(w http.ResponseWriter, r *http.Request, c *caller) {
	res, err := s.Engine.Restore(r.Context(), c.actor, r.PathValue("model"), r.PathValue("uid"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, recordOut(res))
}

// purgeTrash answers DELETE /api/v1/trash/{model}/{uid}: the owner deletes an entry for good, from a browser session,
// then the blobs nothing points at any more.
func (s *Server) purgeTrash(w http.ResponseWriter, r *http.Request, c *caller) {
	if !engine.Unrestricted(c.actor) {
		fail(w, engine.Denied(r.PathValue("model"), "purge"))
		return
	}
	if !c.p.Human() { // a browser session: not a token, a paired device or a cashier PIN session
		writeError(w, http.StatusForbidden, "human_required", "Menghapus permanen dari Sampah hanya bisa dilakukan pemilik lewat aplikasi")
		return
	}
	atts, err := s.Engine.PurgeTrash(r.Context(), c.actor, r.PathValue("model"), r.PathValue("uid"))
	if err != nil {
		fail(w, err)
		return
	}
	s.DropUnusedBlobs(r.Context(), c.actor.Org, atts)
	writeJSON(w, http.StatusOK, map[string]any{"purged": true})
}

// purgeTrashMany answers POST /api/v1/trash/purge: the owner purges the entries {entries: [{model, uid}]} or, with
// {all: true, model?}, empties Sampah (of one model), from a browser session, then the blobs nothing points at.
func (s *Server) purgeTrashMany(w http.ResponseWriter, r *http.Request, c *caller) {
	if !engine.Unrestricted(c.actor) {
		fail(w, engine.Denied("trash", "purge"))
		return
	}
	if !c.p.Human() {
		writeError(w, http.StatusForbidden, "human_required", "Menghapus permanen dari Sampah hanya bisa dilakukan pemilik lewat aplikasi")
		return
	}
	var body struct {
		Entries []engine.TrashKey `json:"entries"`
		All     bool              `json:"all"`
		Model   string            `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {entries: [{model, uid}]} or {all: true, model?}")
		return
	}
	got, more, err := s.Engine.PurgeTrashMany(r.Context(), c.actor, body.Entries, body.All, body.Model)
	s.DropUnusedBlobs(r.Context(), c.actor.Org, got.Attachments) // what committed, also when a later batch failed
	if err != nil && len(got.Names) == 0 {
		fail(w, err)
		return
	}
	// more: the request's time ran out (or a batch failed) with entries possibly left; the app asks again
	writeJSON(w, http.StatusOK, map[string]any{"purged": len(got.Names), "more": more})
}

// blobDropBudget bounds the clean-up after a purge; it runs on its own context, so a closed tab or a proxy timeout on
// the request never leaves the files of committed purges behind.
const blobDropBudget = 2 * time.Minute

// DropUnusedBlobs removes the blobs of atts that no attachment row and no Sampah entry of org points at any more (a
// purge from Sampah, by hand or by retention). It survives the cancellation of ctx (its own deadline, blobDropBudget),
// and takes blobMu one file at a time, so uploads and attachment deletes are never held up for a whole purge. Errors are
// logged: the rows are already gone.
func (s *Server) DropUnusedBlobs(ctx context.Context, org string, atts []store.Attachment) {
	if s.Files == nil || len(atts) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), blobDropBudget)
	defer cancel()
	done := map[string]bool{}
	for _, a := range atts {
		if done[a.SHA256] {
			continue
		}
		done[a.SHA256] = true
		s.blobMu.Lock()
		err := s.dropBlobIfUnused(ctx, org, a.SHA256)
		s.blobMu.Unlock()
		if err != nil {
			s.logf("trash: remove blob %s: %v", a.SHA256, err)
		}
	}
}
