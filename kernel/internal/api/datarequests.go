package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Personal data requests under UU PDP (contract 0128 §5, §7): the owner's register, the copy as a ZIP, completing and
// rejecting. The engine decides who and what; this file reads bodies, refuses non-persons for the copy and the
// completion, and writes the ZIP.

// dataRequestMaxBody caps a request body (§5).
const dataRequestMaxBody = 64 << 10

// dataExportMaxFiles caps the bytes of files one copy carries (§7); files past it are listed, not included.
const dataExportMaxFiles = 200 << 20

func dataRequestBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, dataRequestMaxBody)
	err := readJSON(r, v)
	if isTooLarge(err) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_long", "Isi permintaan paling besar 64 KB.")
		return false
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be a JSON object")
		return false
	}
	return true
}

// dataRequestPerson refuses a non-person for the copy and the completion (§3).
func dataRequestPerson(w http.ResponseWriter, c *caller) bool {
	if !engine.Unrestricted(c.actor) {
		fail(w, engine.Denied("data_request", "manage"))
		return false
	}
	if !c.p.Human() {
		writeError(w, http.StatusForbidden, "human_required", "Salinan dan penghapusan data pribadi hanya bisa dilakukan pemilik lewat aplikasi")
		return false
	}
	return true
}

// GET /api/v1/data-requests?state=&limit=&before=
func (s *Server) listDataRequests(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
		return
	}
	q := r.URL.Query()
	page, err := s.Engine.ListDataRequests(r.Context(), c.actor, q.Get("state"), q.Get("before"), intParam(r, "limit", 50))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// POST /api/v1/data-requests {kind, model, record, requester, notes?, received_at?, corrections?}
func (s *Server) createDataRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
		return
	}
	if !engine.Unrestricted(c.actor) {
		fail(w, engine.Denied("data_request", "manage"))
		return
	}
	var in engine.DataRequestIn
	if !dataRequestBody(w, r, &in) {
		return
	}
	out, err := s.Engine.CreateDataRequest(r.Context(), c.actor, in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// GET /api/v1/data-requests/{id}
func (s *Server) getDataRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.GetDataRequest(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/data-requests/{id}/complete
func (s *Server) completeDataRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) || !dataRequestPerson(w, c) {
		return
	}
	res, err := s.Engine.CompleteDataRequest(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res.Request)
	s.dropBlobsAfter(r.Context(), c.actor.Org, res.Attachments)
}

// POST /api/v1/data-requests/{id}/reject {reason}
func (s *Server) rejectDataRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
		return
	}
	if !engine.Unrestricted(c.actor) {
		fail(w, engine.Denied("data_request", "manage"))
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if !dataRequestBody(w, r, &in) {
		return
	}
	out, err := s.Engine.RejectDataRequest(r.Context(), c.actor, r.PathValue("id"), in.Reason)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/data-requests/{id}/notified
func (s *Server) notifiedDataRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) {
		return
	}
	out, err := s.Engine.MarkDataRequestNotified(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/v1/data-requests/{id}/export: the copy as a ZIP (§7).
func (s *Server) exportDataRequest(w http.ResponseWriter, r *http.Request, c *caller) {
	if commentScopeLimited(w, c) || !dataRequestPerson(w, c) {
		return
	}
	x, err := s.Engine.DataRequestExport(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	body, files, left, err := s.dataExportZip(r.Context(), x)
	if err != nil {
		s.logf("data request %s: export: %v", x.Request.ID, err)
		writeError(w, http.StatusInternalServerError, "export_failed", "Salinan gagal dibuat. Coba lagi.")
		return
	}
	if err := s.Engine.MarkDataRequestExported(r.Context(), c.actor, x.Request.ID, files, left); err != nil {
		fail(w, err)
		return
	}
	// the copy leaves the kernel: each sensitive model in it is an export in the access log (contract 0128 x 0123)
	for _, a := range dataExportAccess(x) {
		if !s.access(w, r, c, a) {
			return
		}
	}
	name := fmt.Sprintf("data-pribadi-%s-%s-%s.zip", safeName(x.Request.Model), safeName(x.Request.Record), x.Made.Format("20060102"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	w.Write(body)
}

// dataExportAccess is an access.export per model of the copy's records and Sampah entries (RecordAccess leaves out
// the models that are not sensitive), with how many of each it holds.
func dataExportAccess(x *engine.DataExport) []engine.Access {
	rows := map[string]int{}
	var order []string
	add := func(model string) {
		if _, ok := rows[model]; !ok {
			order = append(order, model)
		}
		rows[model]++
	}
	for _, rec := range x.Records {
		add(rec.Model)
	}
	for _, b := range x.Bins {
		add(b.Model)
	}
	sort.Strings(order)
	out := make([]engine.Access, 0, len(order))
	for _, m := range order {
		out = append(out, engine.Access{Action: "export", Model: m, What: "data_request",
			Data: map[string]any{"format": "zip", "rows": rows[m], "data_request": x.Request.ID, "subject": x.Request.Model + "/" + x.Request.Record}})
	}
	return out
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// safeName is s usable in a ZIP path and a file name: anything but letters, digits, dot, dash and underscore becomes -.
func safeName(s string) string {
	s = strings.Trim(unsafeChars.ReplaceAllString(s, "-"), "-.")
	if s == "" {
		return "x"
	}
	if len(s) > 100 {
		s = s[:100]
	}
	return s
}

type leftOut struct {
	Model    string `json:"model"`
	Record   string `json:"record"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	Reason   string `json:"reason"` // too_large | missing
}

// dataExportZip writes x as a ZIP in memory. It reports how many files it carries and how many it left out.
func (s *Server) dataExportZip(ctx context.Context, x *engine.DataExport) ([]byte, int, int, error) {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	put := func(name string, v any) error {
		f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: x.Made})
		if err != nil {
			return err
		}
		enc := json.NewEncoder(f)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	for _, rec := range x.Records {
		if err := put(path.Join("data", safeName(rec.Model), safeName(rec.Name)+".json"), rec); err != nil {
			return nil, 0, 0, err
		}
	}
	for _, b := range x.Bins {
		if err := put(path.Join("sampah", safeName(b.Model), safeName(b.Name)+".json"), b); err != nil {
			return nil, 0, 0, err
		}
	}
	for _, h := range x.History {
		if err := put(path.Join("riwayat", safeName(h.Model), safeName(h.Name)+".json"), h); err != nil {
			return nil, 0, 0, err
		}
	}
	if len(x.Comments) > 0 {
		if err := put(path.Join("komentar", safeName(x.Request.Model), safeName(x.Request.Record)+".json"), x.Comments); err != nil {
			return nil, 0, 0, err
		}
	}
	if err := put("audit.json", x.Audit); err != nil {
		return nil, 0, 0, err
	}
	// files, within the budget; a missing blob or one past the budget is listed instead
	var left []leftOut
	var included []engine.ExportFile
	var spent int64
	seen := map[string]bool{}
	for _, f := range x.Files {
		if seen[f.Attachment.ID] {
			continue
		}
		seen[f.Attachment.ID] = true
		lo := leftOut{Model: f.Model, Record: f.Name, Filename: f.Attachment.Filename, Size: f.Attachment.Size}
		if s.Files == nil {
			lo.Reason = "missing"
			left = append(left, lo)
			continue
		}
		if spent+f.Attachment.Size > dataExportMaxFiles {
			lo.Reason = "too_large"
			left = append(left, lo)
			continue
		}
		rc, err := s.Files.Open(x.Org, f.Attachment.SHA256)
		if err != nil {
			lo.Reason = "missing"
			left = append(left, lo)
			continue
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: path.Join("lampiran", safeName(f.Model), safeName(f.Name), safeName(f.Attachment.ID)+"-"+safeName(f.Attachment.Filename)),
			Method: zip.Deflate, Modified: x.Made})
		if err == nil {
			_, err = io.Copy(w, io.LimitReader(rc, f.Attachment.Size+1))
		}
		rc.Close()
		if err != nil {
			return nil, 0, 0, err
		}
		spent += f.Attachment.Size
		included = append(included, f)
	}
	if left == nil {
		left = []leftOut{}
	}
	html, err := dataSummaryHTML(x, included, left)
	if err != nil {
		return nil, 0, 0, err
	}
	hw, err := z.CreateHeader(&zip.FileHeader{Name: "ringkasan.html", Method: zip.Deflate, Modified: x.Made})
	if err != nil {
		return nil, 0, 0, err
	}
	hw.Write(html)
	pdf := false
	if docprint.FindChromium() != "" {
		pctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		b, err := docprint.PDF(pctx, html)
		cancel()
		if err == nil {
			pw, err := z.CreateHeader(&zip.FileHeader{Name: "ringkasan.pdf", Method: zip.Store, Modified: x.Made})
			if err != nil {
				return nil, 0, 0, err
			}
			pw.Write(b)
			pdf = true
		} else if !errors.Is(err, docprint.ErrNoChromium) {
			s.logf("data request %s: summary pdf: %v", x.Request.ID, err)
		}
	}
	contents := []string{"data/", "riwayat/", "audit.json", "ringkasan.html"}
	if len(x.Bins) > 0 {
		contents = append(contents, "sampah/")
	}
	if len(x.Comments) > 0 {
		contents = append(contents, "komentar/")
	}
	if len(included) > 0 {
		contents = append(contents, "lampiran/")
	}
	if pdf {
		contents = append(contents, "ringkasan.pdf")
	}
	sort.Strings(contents)
	if err := put("permintaan.json", map[string]any{
		"request": x.Request, "organisation": x.Org, "made_at": x.Made.Format(time.RFC3339), "contents": contents,
		"records": len(x.Records), "sampah": len(x.Bins), "files": len(included), "files_left_out": left,
		"basis": "UU 27/2022 Pasal 7, Pasal 13 ayat (1), Pasal 32",
	}); err != nil {
		return nil, 0, 0, err
	}
	if err := z.Close(); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), len(included), len(left), nil
}

type summaryLine struct {
	Label, Value string
	Personal     bool
}

type summaryRecord struct {
	Title   string
	Subject bool
	Lines   []summaryLine
}

var summaryTmpl = template.Must(template.New("s").Parse(`<!doctype html>
<html lang="id"><head><meta charset="utf-8"><title>Salinan data pribadi</title>
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;color:#1d2433;margin:32px;line-height:1.5}
h1{font-size:22px;margin:0 0 4px}h2{font-size:17px;margin:28px 0 8px;border-bottom:1px solid #d8dde6;padding-bottom:4px}
h3{font-size:15px;margin:18px 0 6px}.muted{color:#5b6475}table{border-collapse:collapse;width:100%}
td{padding:4px 8px;border-bottom:1px solid #eef0f4;vertical-align:top}td:first-child{width:35%;color:#5b6475}
.p{font-weight:600}
</style></head><body>
<h1>Salinan data pribadi</h1>
<p class="muted">{{.Org}} · dibuat {{.Made}} · permintaan {{.ID}}, diterima {{.Received}}</p>
<p>Berkas ini berisi data pribadi tentang kamu yang kami simpan, beserta catatan pemrosesannya, sesuai UU 27/2022 tentang
Pelindungan Data Pribadi (Pasal 7 dan Pasal 32). Isian yang dicetak tebal adalah data pribadi. Data yang sama dalam bentuk
yang bisa dibaca mesin ada di folder <b>data/</b> (JSON).</p>
{{range .Records}}<h2>{{if .Subject}}Data kamu: {{end}}{{.Title}}</h2>
<table>{{range .Lines}}<tr><td>{{.Label}}</td><td{{if .Personal}} class="p"{{end}}>{{.Value}}</td></tr>{{end}}</table>
{{end}}
<h2>Catatan pemrosesan</h2>
<p>{{.Versions}} perubahan tercatat di riwayat, {{.Audit}} entri log, {{.Comments}} komentar. Rinciannya ada di folder
<b>riwayat/</b>, <b>audit.json</b> dan <b>komentar/</b>.</p>
{{if .Files}}<h2>Lampiran</h2><ul>{{range .Files}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{if .Left}}<h2>Lampiran yang diserahkan terpisah</h2><ul>{{range .Left}}<li>{{.}}</li>{{end}}</ul>{{end}}
</body></html>
`))

func summaryValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		if len(x) == 0 {
			return ""
		}
		parts := make([]string, 0, len(x))
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				b, _ := json.Marshal(m)
				parts = append(parts, string(b))
				continue
			}
			parts = append(parts, fmt.Sprint(e))
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		b, _ := json.Marshal(x)
		return string(b)
	}
	return fmt.Sprint(v)
}

// dataSummaryHTML is ringkasan.html: each record's fields with their labels (personal ones in bold), then the counts.
func dataSummaryHTML(x *engine.DataExport, files []engine.ExportFile, left []leftOut) ([]byte, error) {
	skip := map[string]bool{"name": true, "docstatus": true, "amended_from": true, "created_device": true, "idx": true, "parent": true, "parent_field": true}
	var recs []summaryRecord
	for _, r := range x.Records {
		personal := map[string]bool{}
		for _, p := range r.Personal {
			personal[p] = true
		}
		sr := summaryRecord{Title: r.ModelLabel + " " + r.Name, Subject: r.Subject}
		keys := make([]string, 0, len(r.Record))
		for k := range r.Record {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if skip[k] {
				continue
			}
			v := r.Record[k]
			if rowsOf, ok := v.([]any); ok && len(rowsOf) > 0 {
				if _, isRow := rowsOf[0].(map[string]any); isRow {
					for i, row := range rowsOf {
						rm, _ := row.(map[string]any)
						for _, ck := range dsKeys(rm) {
							if skip[ck] || ck == "name" || summaryValue(rm[ck]) == "" {
								continue
							}
							sr.Lines = append(sr.Lines, summaryLine{Label: fmt.Sprintf("%s %d · %s", dsLabel(r.Labels, k), i+1, dsLabel(r.Labels, k+"."+ck)),
								Value: summaryValue(rm[ck]), Personal: personal[k+"."+ck]})
						}
					}
					continue
				}
			}
			val := summaryValue(v)
			if val == "" {
				continue
			}
			sr.Lines = append(sr.Lines, summaryLine{Label: dsLabel(r.Labels, k), Value: val, Personal: personal[k]})
		}
		recs = append(recs, sr)
	}
	versions := 0
	for _, h := range x.History {
		versions += len(h.Versions)
	}
	var fl, ll []string
	for _, f := range files {
		fl = append(fl, fmt.Sprintf("%s (%s %s)", f.Attachment.Filename, f.Model, f.Name))
	}
	for _, l := range left {
		why := "terlalu besar untuk berkas ini"
		if l.Reason == "missing" {
			why = "tidak ditemukan di penyimpanan"
		}
		ll = append(ll, fmt.Sprintf("%s (%s %s): %s", l.Filename, l.Model, l.Record, why))
	}
	var b bytes.Buffer
	err := summaryTmpl.Execute(&b, map[string]any{"Org": x.Org, "Made": x.Made.Format("2006-01-02 15:04 UTC"), "ID": x.Request.ID,
		"Received": x.Request.ReceivedAt, "Records": recs, "Versions": versions, "Audit": len(x.Audit), "Comments": len(x.Comments),
		"Files": fl, "Left": ll})
	return b.Bytes(), err
}

func dsLabel(labels map[string]string, k string) string {
	if l := labels[k]; l != "" {
		return l
	}
	return k
}

func dsKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
