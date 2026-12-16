package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The print format designer (contract 0135 §5): the format as the designer opens it, the preview of a design or a
// template with a real record, and the print of a record in a change set's preview.

// designerMaxBody bounds a render request: a 1 MB template or a design with a 300 KB upload, as JSON.
const designerMaxBody = 2 << 20

// designerAllowed answers 403 unless the caller may propose changes in an organisation (Ubah, contract 0015 §1).
func (s *Server) designerAllowed(w http.ResponseWriter, c *caller) bool {
	if c.actor.Org == "" || s.changesetsMeta(c.actor, c.p.Human())["propose"] != true {
		writeError(w, http.StatusForbidden, "permission_denied", "Desain cetakan hanya untuk yang boleh mengusulkan perubahan aplikasi")
		return false
	}
	return true
}

// designEnv looks a design's fields up in reg.
func designEnv(reg *meta.Registry, m *meta.Model) docprint.DesignEnv {
	return docprint.DesignEnv{Model: m, Lookup: reg.Model}
}

// siteFile is a site file's change-set path and base (store.FileHash of its text), nil when the site has no such file.
func siteFile(reg *meta.Registry, rel string) (map[string]any, string) {
	if reg.Site == nil || reg.Site.Dir == "" {
		return nil, ""
	}
	b, err := os.ReadFile(filepath.Join(reg.Site.Dir, filepath.FromSlash(rel)))
	if err != nil {
		return nil, ""
	}
	return map[string]any{"path": rel, "base": store.FileHash(string(b))}, string(b)
}

// getPrintDesign is GET /print-designer/{format}.
func (s *Server) getPrintDesign(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.designerAllowed(w, c) {
		return
	}
	reg := s.Engine.Reg()
	name := r.PathValue("format")
	f := reg.Print(name)
	var m *meta.Model
	if f != nil {
		m = reg.Model(f.Model)
	}
	if f == nil || m == nil {
		noPrintFormat(w, "Format cetak "+name+" tidak ada")
		return
	}
	if f.Output == "xml" {
		writeError(w, http.StatusConflict, "xml_format", "Format "+name+" adalah file XML; desain cetakan hanya untuk halaman cetak")
		return
	}
	src, err := os.ReadFile(f.Template)
	if err != nil {
		fail(w, err)
		return
	}
	d, generated, derr := docprint.Generated(string(src), designEnv(reg, m))
	rk, _ := siteFile(reg, "print/"+name+".rk")
	html, _ := siteFile(reg, "print/"+name+".html")
	out := map[string]any{
		"name": f.Name, "model": f.Model, "label": f.Label, "paper": f.Paper, "default": f.Default, "output": f.Output,
		"unit": f.App, "site": f.App == "", "raw": f.Raw, "template": string(src), "design": d, "manual": !generated,
		"files": map[string]any{"rk": rk, "html": html},
	}
	if derr != nil {
		out["design_error"] = derr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

type designRender struct {
	Model    string          `json:"model"`
	Record   string          `json:"record"`
	Format   string          `json:"format"`
	Paper    string          `json:"paper"`
	Label    any             `json:"label"`
	Design   json.RawMessage `json:"design"`
	Template *string         `json:"template"`
}

// renderPrintDesign is POST /print-designer/render: the template a design generates (or the template sent) rendered
// with a record the caller may print, exactly as GET /r/{model}/{name}/print?as=html would render it.
func (s *Server) renderPrintDesign(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.designerAllowed(w, c) {
		return
	}
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, designerMaxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in designRender
	if err := dec.Decode(&in); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "Desain atau template terlalu besar (paling besar 1 MB)")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "body harus {model, record?, format?, paper?, label?, design | template}: "+err.Error())
		return
	}
	reg := s.Engine.Reg()
	m := reg.Model(in.Model)
	if in.Model == "" || m == nil || m.IsChild {
		writeError(w, http.StatusNotFound, "not_found", "Model "+in.Model+" tidak ada")
		return
	}
	hasDesign := len(bytes.TrimSpace(in.Design)) > 0 && string(bytes.TrimSpace(in.Design)) != "null"
	if hasDesign == (in.Template != nil) {
		writeError(w, http.StatusBadRequest, "bad_request", "kirim salah satu: design atau template")
		return
	}
	var base *meta.Print
	if in.Format != "" {
		if base = printFormat(reg, in.Model, in.Format); base == nil || base.Output == "xml" {
			noPrintFormat(w, "Format cetak "+in.Format+" tidak ada untuk "+in.Model)
			return
		}
	}
	paper := in.Paper
	if paper == "" && base != nil {
		paper = base.Paper
	}
	if paper == "" {
		paper = "A4"
	}
	okPaper := false
	for _, p := range docprint.Papers {
		okPaper = okPaper || p == paper
	}
	if !okPaper {
		writeError(w, http.StatusBadRequest, "bad_request", "paper harus A4, A5, 80mm atau 58mm")
		return
	}
	label := meta.Label{}
	if base != nil {
		label = base.Label
	}
	if in.Label != nil {
		switch v := in.Label.(type) {
		case string:
			label = meta.Label{"id": v}
		case map[string]any:
			label = meta.Label{}
			for k, x := range v {
				if t, ok := x.(string); ok {
					label[k] = t
				}
			}
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "label harus teks atau {id, en}")
			return
		}
	}

	var src string
	if hasDesign {
		d, err := docprint.ParseDesign(in.Design)
		if err == nil {
			src, err = docprint.Generate(d, designEnv(reg, m))
		}
		var de *docprint.DesignError
		if errors.As(err, &de) {
			body := map[string]any{"code": "bad_design", "message": de.Error(), "block": de.Block}
			if de.Column >= 0 {
				body["column"] = de.Column
			}
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": body})
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
	} else {
		src = *in.Template
		if len(src) > docprint.MaxTemplateBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "Template paling besar 1 MB")
			return
		}
	}
	if err := docprint.Check(src); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "template_error", err.Error())
		return
	}

	// the record: the one named, else the caller's most recent one, else an empty sample
	a := c.actor
	sample := false
	var rec store.Record
	name := in.Record
	if name == "" {
		rows, _, err := s.Engine.List(ctx, a, in.Model, engine.ListOpts{Sort: "-modified_at", Limit: 1})
		if err != nil {
			fail(w, err)
			return
		}
		if len(rows) > 0 {
			name, _ = rows[0]["name"].(string)
		}
	}
	if name != "" {
		var err error
		if rec, err = s.Engine.GetFor(ctx, a, in.Model, name, "print"); err != nil {
			fail(w, err)
			return
		}
	} else {
		sample = true
		rec = store.Record{"name": "CONTOH-0001"}
	}
	f := &meta.Print{Name: "pratinjau", Model: in.Model, Paper: paper, Output: "html", Label: label, Related: map[string]meta.Related{}}
	if base != nil {
		f.Name, f.Related, f.Default = base.Name, base.Related, base.Default
	}
	related, truncated := map[string][]map[string]any{}, map[string]bool{}
	links := map[string]map[string]any{}
	if !sample {
		var err error
		if related, truncated, _, err = s.printRelated(ctx, s.Engine, a, f, rec, false); err != nil {
			fail(w, err)
			return
		}
		links = s.printLinks(ctx, s.Engine, a, m, rec)
	}
	page, err := docprint.Render(docprint.Input{
		Format: f, Model: m, Doc: rec, Links: links, Related: related, RelatedTruncated: truncated,
		Letterhead: reg.Letterhead(a.Org), Org: printOrg(reg, a.Org),
		Tax: reg.TaxSettings(a.Org), Currency: reg.BaseCurrency(a.Org), Printed: s.Engine.Now().In(s.Engine.Location()),
		Children: printChildren(reg, m), Source: []byte(src),
	})
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "render_failed", "Pratinjau gagal: "+err.Error())
		return
	}
	// a preview prints nothing and writes no record.print; a sensitive record's read is still an access entry (0123)
	if !sample && s.Engine.Sensitive(in.Model) && !s.access(w, r, c, engine.Access{Action: "view", Model: in.Model, Name: name, What: "print_preview",
		Data: map[string]any{"format": f.Name}}) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{"template": src, "html": string(page), "sample": sample, "record": nil}
	if !sample {
		out["record"] = name
	}
	writeJSON(w, http.StatusOK, out)
}

// previewPrint is GET /preview/{id}/r/{model}/{name}/print: the record printed with the change set applied. The record is
// read and print-authorized as the caller through the preview engine (live database, the change set's metadata).
func (s *Server) previewPrint(w http.ResponseWriter, r *http.Request, c *caller, e *engine.Engine, cs *changeset.ChangeSet) {
	model, name := r.PathValue("model"), r.PathValue("name")
	rec, err := e.GetFor(r.Context(), c.actor, model, name, "print")
	switch {
	case missingTable(err):
		writeError(w, http.StatusNotFound, "not_found", model+" "+name+" not found")
		return
	case missingColumn(err):
		rec, err = s.Engine.GetFor(r.Context(), c.actor, model, name, "print")
	}
	if err != nil {
		fail(w, err)
		return
	}
	s.printOn(w, r, c, e, rec)
}
