package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Background report runs (contract 0154 §7):
//
//	POST /api/v1/reports/{name}/runs?p.<param>=&filter=&q=&fresh=1         run a report in the background
//	POST /api/v1/pivot/{model}/runs?rows=&cols=&values=&filter=&q=&view=   run a pivot in the background
//	GET  /api/v1/report-runs?source=&name=&limit=                          the caller's runs, newest first
//	GET  /api/v1/report-runs/{id}                                          one run
//	GET  /api/v1/report-runs/{id}/result?offset=&limit=                    a ready run's rows (or pivot)
//	GET  /api/v1/report-runs/{id}/export?format=csv|xlsx&sep=              a ready run as a file

// xlsxMaxRows is the most result rows a run's XLSX holds: a sheet has 1,048,576 lines, a few go to the title and header.
const xlsxMaxRows = 1048000

func freshRun(r *http.Request) bool {
	switch r.URL.Query().Get("fresh") {
	case "1", "true":
		return true
	}
	return false
}

// answerRun writes a started run: 202 for a new one, 200 for a cached or open one.
func answerRun(w http.ResponseWriter, out *engine.ReportRun, created bool) {
	w.Header().Set("Location", "/api/v1/report-runs/"+out.ID)
	if created {
		writeJSON(w, http.StatusAccepted, out)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /api/v1/reports/{name}/runs
func (s *Server) startReportRun(w http.ResponseWriter, r *http.Request, c *caller) {
	if s.planStorageRefused(w, false) { // a stored result is database storage (§5)
		return
	}
	q := r.URL.Query()
	out, created, err := s.Engine.StartReportRun(r.Context(), c.actor, engine.ReportRunInput{Report: r.PathValue("name"), Params: reportParams(r),
		Opts: engine.ListOpts{Filter: q.Get("filter"), Q: q.Get("q")}, Fresh: freshRun(r), Via: c.p.Via})
	if err != nil {
		fail(w, err)
		return
	}
	answerRun(w, out, created)
}

// POST /api/v1/pivot/{model}/runs
func (s *Server) startPivotRun(w http.ResponseWriter, r *http.Request, c *caller) {
	if s.planStorageRefused(w, false) {
		return
	}
	opts, spec, _, ok := s.pivotQuery(w, r, c)
	if !ok {
		return
	}
	out, created, err := s.Engine.StartReportRun(r.Context(), c.actor, engine.ReportRunInput{Model: r.PathValue("model"), Spec: spec, Opts: opts,
		Fresh: freshRun(r), Via: c.p.Via})
	if err != nil {
		fail(w, err)
		return
	}
	answerRun(w, out, created)
}

// GET /api/v1/report-runs
func (s *Server) listReportRuns(w http.ResponseWriter, r *http.Request, c *caller) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	out, err := s.Engine.ListReportRuns(r.Context(), c.actor, q.Get("source"), q.Get("name"), limit)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// GET /api/v1/report-runs/{id}
func (s *Server) getReportRun(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.GetReportRun(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// runAccess is the access entry of reading or downloading a run (contract 0123 x 0154): the report's or the pivot's,
// as the request path records it, with the run named.
func (s *Server) runAccess(action string, r *http.Request, x *store.ReportRun) engine.Access {
	data := map[string]any{"report_run": x.ID}
	if action == "export" {
		data["format"], _ = exportFormat(r)
	}
	if x.Source == "pivot" {
		return engine.Access{Action: action, Model: x.Name, What: "pivot", Data: data}
	}
	var models []string
	if rep := s.Engine.Reg().Report(x.Name); rep != nil {
		models = engine.SensitiveModels(s.Engine.Reg(), rep.ReadModels())
	}
	return engine.Access{Action: action, Report: x.Name, Models: models, Data: data}
}

// GET /api/v1/report-runs/{id}/result
func (s *Server) reportRunResult(w http.ResponseWriter, r *http.Request, c *caller) {
	x, err := s.Engine.ReportRunFor(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if meta.Str(x.Meta, "type") == "pivot" {
		p, err := s.Engine.ReportRunPivot(r.Context(), x)
		if err != nil {
			fail(w, err)
			return
		}
		if !s.access(w, r, c, s.runAccess("report", r, x)) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": meta.Str(x.Meta, "name"), "label": meta.Str(x.Meta, "label"), "type": "pivot",
			"model": meta.Str(x.Meta, "model"), "pivot": p})
		return
	}
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := s.Engine.ReportRunRows(r.Context(), x, offset, limit)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, s.runAccess("report", r, x)) {
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// GET /api/v1/report-runs/{id}/export
func (s *Server) exportReportRun(w http.ResponseWriter, r *http.Request, c *caller) {
	format, ok := exportFormat(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "format harus csv atau xlsx")
		return
	}
	x, err := s.Engine.ReportRunFor(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	// a download is an export (0024): the export grant without if: on every model the report reads (§5)
	models := []string{x.Name}
	if x.Source == "report" {
		rep, err := s.Engine.Report(c.actor, x.Name)
		if err != nil {
			fail(w, err)
			return
		}
		models = rep.ReadModels()
	}
	for _, m := range models {
		if s.exportDenied(w, c, m) {
			return
		}
	}
	title := meta.Str(x.Meta, "label")
	if title == "" {
		title = x.Name
	}
	base := exportFile(x.Name, s.Engine.Today())
	ready := ""
	if x.FinishedAt != nil {
		ready = "Disiapkan " + x.FinishedAt.In(s.Engine.Location()).Format("2006-01-02 15:04")
	}
	if meta.Str(x.Meta, "type") == "pivot" {
		p, err := s.Engine.ReportRunPivot(r.Context(), x)
		if err != nil {
			fail(w, err)
			return
		}
		if !s.access(w, r, c, s.runAccess("export", r, x)) {
			return
		}
		model := meta.Str(x.Meta, "model")
		sub := ready
		if p.Truncated {
			sub += " · sebagian baris atau kolom tidak ditampilkan"
		}
		s.writeTable(w, r, c, pivotTable(title, s.Engine.Reg().Model(model), p), base, sub, "", nil, nil)
		return
	}
	if err := s.Engine.EachReportRunRow(r.Context(), x, 0, func([]any) bool { return false }); err != nil {
		fail(w, err) // not ready, failed, or no result: refused before the download starts
		return
	}
	if format == "xlsx" && x.RowCount > xlsxMaxRows {
		writeError(w, http.StatusUnprocessableEntity, "too_many_rows",
			fmt.Sprintf("Excel menampung paling banyak %s baris; laporan ini %s baris. Unduh CSV.", grouped(strconv.Itoa(xlsxMaxRows), false), grouped(strconv.FormatInt(x.RowCount, 10), false)))
		return
	}
	if !s.access(w, r, c, s.runAccess("export", r, x)) {
		return
	}
	head := engine.ReportRunQuery(x)
	var parts []string
	if rep := s.Engine.Reg().Report(x.Name); rep != nil {
		for _, p := range rep.Params {
			if v := head.Params[p.Name]; v != nil {
				label := p.Label.Text()
				if label == "" {
					label = p.Name
				}
				parts = append(parts, label+": "+cell(nil, v))
			}
		}
	}
	if ready != "" {
		parts = append(parts, ready)
	}
	if x.Truncated {
		parts = append(parts, fmt.Sprintf("hanya %s baris pertama", grouped(strconv.Itoa(engine.ReportRunMaxRows), false)))
	}
	cw := sheetOut(w, r, base)
	if cw == nil {
		return
	}
	cw.Write([]string{title})
	if len(parts) > 0 {
		cw.Write([]string{strings.Join(parts, " · ")})
	}
	cw.Write(nil)
	t := queryTable(title, head) // the header and totals lines; the rows are streamed below
	for _, h := range t.head {
		cw.Write(h)
	}
	err = s.Engine.EachReportRunRow(r.Context(), x, 0, func(row []any) bool {
		line := make([]string, len(row))
		for j, v := range row {
			if j < len(head.Columns) && head.Columns[j].Format == "link" {
				if t := head.Labels[strconv.Itoa(j)][fmt.Sprint(v)]; t != "" {
					v = t
				}
			}
			line[j] = cell(nil, v)
		}
		cw.Write(line)
		return r.Context().Err() == nil
	})
	if err != nil && s.Log != nil {
		s.Log("report run %s: export stopped: %v", x.ID, err)
	}
	if t.foot != nil {
		cw.Write(t.foot)
	}
	cw.Flush()
}
