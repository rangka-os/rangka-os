package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/imports"
)

// previewImport reads an uploaded file, maps it and stores a previewed import log entry (contract 0012 §3).
func (s *Server) previewImport(w http.ResponseWriter, r *http.Request, c *caller) {
	if s.planStorageRefused(w, false) { // db_mb full (contract 0057 §1)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, imports.MaxBytes+1<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		uploadError(w, err)
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file_required", "Pilih file dulu")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		uploadError(w, err)
		return
	}
	// values: the person's mapping of unresolved link values (contract 0132 §4), checked after the permission
	opts := imports.PreviewOpts{Outlet: r.FormValue("outlet"), ValuesJSON: r.FormValue("values")}
	e, err := s.Imports.PreviewWith(r.Context(), c.actor, r.PathValue("import"), hdr.Filename, data, opts)
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.importAccess(r, c, e); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// uploadError answers a failed multipart read: 413 when the body is over the MaxBytesReader limit, else 400.
func uploadError(w http.ResponseWriter, err error) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", imports.ErrTooBig.Error())
		return
	}
	writeError(w, http.StatusBadRequest, "file_required", "Pilih file dulu")
}

// commitImport creates the records of a previewed entry. Only people may run it.
func (s *Server) commitImport(w http.ResponseWriter, r *http.Request, c *caller) {
	if im := s.Engine.Reg().Imports[r.PathValue("import")]; im != nil && !c.p.Human() {
		fail(w, s.Engine.Deny(im.Model, "import")) // the one 403 shape; an unknown import is 404 below
		return
	}
	if s.planStorageRefused(w, false) {
		return
	}
	e, err := s.Imports.Commit(r.Context(), c.actor, r.PathValue("import"), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) getImport(w http.ResponseWriter, r *http.Request, c *caller) {
	e, err := s.Imports.Get(r.Context(), c.actor, r.PathValue("import"), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.importAccess(r, c, e); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) listImports(w http.ResponseWriter, r *http.Request, c *caller) {
	list, total, err := s.Imports.List(r.Context(), c.actor, r.PathValue("import"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "total": total})
}

// importAccess records the read of a sensitive model's stored records that an update or upsert import's review shows
// (contract 0132 §3 x 0123 §2): each changed or unchanged record's values before the import. A create import reads no
// stored record. When the entry cannot be written the answer is refused (fail closed).
func (s *Server) importAccess(r *http.Request, c *caller, e *imports.Entry) error {
	im := s.Engine.Reg().Imports[r.PathValue("import")]
	read := e.Updated + e.Unchanged
	if im == nil || e.Mode == "" || e.Mode == "create" || read == 0 {
		return nil
	}
	return s.Engine.RecordAccess(r.Context(), c.actor, engine.Access{Action: "list", Model: im.Model, What: "import",
		Data: map[string]any{"import": im.Name, "entry": e.ID, "rows": read}})
}
