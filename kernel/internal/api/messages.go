package api

import (
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Message files (contract 0116 §9): the list and the preview.

// listMessages is GET /messages: the installed messages whose model the caller may read.
func (s *Server) listMessages(w http.ResponseWriter, r *http.Request, c *caller) {
	writeJSON(w, http.StatusOK, map[string]any{"data": s.Engine.Messages(r.Context(), c.actor)})
}

// previewMessage is POST /messages/{name}/preview: {record?, subject?, body?, language?} → the message rendered with a sample
// record. subject and body are a text or a label ({id, en}); nothing is sent or stored. A stored record of a
// sensitive model is an access entry (contract 0123).
func (s *Server) previewMessage(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	in := engine.MessagePreviewInput{}
	for k, v := range body {
		switch k {
		case "record":
			name, isStr := v.(string)
			if !isStr && v != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "record harus nama dokumen")
				return
			}
			in.Record = name
		case "language": // contract 0125 §3: preview the words a reader of that language gets
			lang, isStr := v.(string)
			if v != nil && (!isStr || locale.Lang(lang) == "" || len(lang) > 8) {
				writeError(w, http.StatusBadRequest, "bad_request", "language harus id atau en")
				return
			}
			in.Language = lang
		case "subject", "body":
			l := meta.MessageText(v)
			if v != nil && l == nil {
				writeError(w, http.StatusBadRequest, "bad_request", k+" harus teks atau {id, en}")
				return
			}
			if k == "subject" {
				in.Subject = l
			} else {
				in.Body = l
			}
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "kunci tidak dikenal: "+k)
			return
		}
	}
	out, err := s.Engine.PreviewMessage(r.Context(), c.actor, r.PathValue("name"), in)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.PreviewAccess(out)) {
		return
	}
	writeJSON(w, http.StatusOK, out)
}
