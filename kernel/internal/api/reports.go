package api

import (
	"fmt"
	"html"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Pivots and reports (contract 0120):
//
//	GET /api/v1/pivot/{model}?rows=&cols=&values=&filter=&q=&view=   rows and columns with totals (§2)
//	GET /api/v1/reports                                              the reports the caller may open (§7)
//	GET /api/v1/reports/{name}?p.<param>=&filter=&q=                 a pivot or query report (§2, §3)
//	GET /api/v1/export/pivot/{model}?…&format=csv|xlsx|html|pdf      the pivot as a file (§6)
//	GET /api/v1/export/reports/{name}?…&format=csv|xlsx|html|pdf     the report as a file (§6)

// reportsMeta is meta.reports: name → {label, type}.
func reportsMeta(list []engine.ReportInfo) map[string]any {
	out := map[string]any{}
	for _, r := range list {
		out[r.Name] = map[string]any{"label": r.Label, "type": r.Type}
	}
	return out
}

// pivotQuery reads a pivot request: the list options (with a saved view applied) and the spec, the view's spec when
// the request names none (§4).
func (s *Server) pivotQuery(w http.ResponseWriter, r *http.Request, c *caller) (engine.ListOpts, engine.PivotSpec, *engine.ViewOut, bool) {
	q := r.URL.Query()
	opts, view, ok := s.withView(w, r, c, engine.ListOpts{Filter: q.Get("filter"), Q: q.Get("q"), AssignedTo: q.Get("assigned_to"), Tag: q.Get("tag"),
		DescendantsOf: q.Get("descendants_of"), AncestorsOf: q.Get("ancestors_of")}, false)
	if !ok {
		return opts, engine.PivotSpec{}, nil, false
	}
	spec := engine.ParsePivotSpec(q.Get("rows"), q.Get("cols"), q.Get("values"))
	if spec.Empty() && view != nil {
		spec = view.Pivot
	}
	return opts, spec, view, true
}

func (s *Server) pivotRecords(w http.ResponseWriter, r *http.Request, c *caller) {
	opts, spec, _, ok := s.pivotQuery(w, r, c)
	if !ok {
		return
	}
	res, err := s.Engine.Pivot(r.Context(), c.actor, r.PathValue("model"), opts, spec)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, pivotAccess("report", r, spec)) {
		return
	}
	writeJSON(w, 200, res)
}

// pivotAccess is the access entry of a pivot of a model (contract 0123 x 0120): a report, or an export with its format.
func pivotAccess(action string, r *http.Request, spec engine.PivotSpec) engine.Access {
	q := r.URL.Query()
	data := map[string]any{"pivot": map[string]any{"rows": spec.Rows, "cols": spec.Cols, "values": spec.Values},
		"filter": q.Get("filter"), "q": q.Get("q"), "view": q.Get("view")}
	if action == "export" {
		data["format"], _ = reportFormat(r)
	}
	return engine.Access{Action: action, Model: r.PathValue("model"), What: "pivot", Data: data}
}

// reportAccess is the access entry of a report (contract 0123 x 0120): target report/<name>, the sensitive models
// it reads; nothing is recorded when it reads none.
func (s *Server) reportAccess(action string, r *http.Request, rep *meta.ReportDef) engine.Access {
	q := r.URL.Query()
	data := map[string]any{"filter": q.Get("filter"), "q": q.Get("q")}
	if p := reportParams(r); len(p) > 0 {
		params := map[string]any{}
		for k, v := range p {
			params[k] = v
		}
		data["params"] = params
	}
	if action == "export" {
		data["format"], _ = reportFormat(r)
	}
	return engine.Access{Action: action, Report: rep.Name, Models: engine.SensitiveModels(s.Engine.Reg(), rep.ReadModels()), Data: data}
}

func (s *Server) listReports(w http.ResponseWriter, r *http.Request, c *caller) {
	writeJSON(w, 200, map[string]any{"data": s.Engine.Reports(c.actor)})
}

// reportParams are the p.<name> query parameters.
func reportParams(r *http.Request) map[string]string {
	out := map[string]string{}
	for k, v := range r.URL.Query() {
		if name, ok := strings.CutPrefix(k, "p."); ok && len(v) > 0 {
			out[name] = v[0]
		}
	}
	return out
}

// reportResult runs report name for the request: a *engine.PivotResult or a *engine.QueryResult.
func (s *Server) reportResult(r *http.Request, c *caller) (*meta.ReportDef, any, error) {
	rep, err := s.Engine.Report(c.actor, r.PathValue("name"))
	if err != nil {
		return nil, nil, err
	}
	if rep.Type == "pivot" {
		q := r.URL.Query()
		res, err := s.Engine.RunPivotReport(r.Context(), c.actor, rep, engine.ListOpts{Filter: q.Get("filter"), Q: q.Get("q")})
		return rep, res, err
	}
	res, err := s.Engine.RunQueryReport(r.Context(), c.actor, rep, reportParams(r))
	return rep, res, err
}

func (s *Server) runReport(w http.ResponseWriter, r *http.Request, c *caller) {
	rep, res, err := s.reportResult(r, c)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, s.reportAccess("report", r, rep)) {
		return
	}
	if p, ok := res.(*engine.PivotResult); ok {
		writeJSON(w, 200, map[string]any{"name": rep.Name, "label": rep.Label.Text(), "type": "pivot", "pivot": p})
		return
	}
	writeJSON(w, 200, res)
}

// ---------- export (§6)

// reportFormat is ?format: csv (default), xlsx, html or pdf; ok is false for anything else.
func reportFormat(r *http.Request) (string, bool) {
	switch f := r.URL.Query().Get("format"); f {
	case "", "csv":
		return "csv", true
	case "xlsx", "html", "pdf":
		return f, true
	}
	return "", false
}

// table is what an export writes: a title, header lines, body lines and a totals line, as text cells; numeric marks
// the columns whose cells are numbers (right-aligned and grouped on a page).
type table struct {
	title   string
	head    [][]string
	body    [][]string
	foot    []string
	numeric []bool
	money   []bool
	percent []bool  // printed with % (a printed list, contract 0148)
	total   int     // lines the source had, when body holds only the first ones (a delivery's summary, contract 0121)
	lang    string  // the reader's language for the summary's own words (a delivery, contract 0125); "" = Indonesian
	cur     baseFmt // the org's base currency: how money columns are written (contract 0159); zero = IDR
}

func valueLabel(m *meta.Model, v string) string {
	kind, field, _ := strings.Cut(v, ":")
	name := field
	if f := m.Field(field); f != nil && f.Label.Text() != "" {
		name = f.Label.Text()
	}
	switch kind {
	case "count":
		return "Jumlah data"
	case "sum":
		return "Jumlah " + name
	case "avg":
		return "Rata-rata " + name
	case "min":
		return "Terkecil " + name
	}
	return "Terbesar " + name
}

func axisLabel(m *meta.Model, axis string) string {
	name, _ := meta.SplitAxis(axis)
	if f := m.Field(name); f != nil && f.Label.Text() != "" {
		return f.Label.Text()
	}
	switch name {
	case "status":
		return "Status"
	case "created_at":
		return "Dibuat"
	case "modified_at":
		return "Diubah"
	case "created_by":
		return "Dibuat oleh"
	}
	return name
}

// pivotTable lays a pivot out as lines: the row axes and one column per column key and value, then the row totals.
func pivotTable(title string, m *meta.Model, p *engine.PivotResult) table {
	t := table{title: title}
	head := []string{}
	for _, ax := range p.Rows {
		head = append(head, axisLabel(m, ax))
	}
	if len(p.Rows) == 0 {
		head = append(head, "")
	}
	lead := len(head)
	multi := len(p.Values) > 1
	for _, ck := range p.ColKeys {
		for _, v := range p.Values {
			h := strings.Join(ck.Labels, " / ")
			if h == "" {
				h = valueLabel(m, v)
			} else if multi {
				h += " · " + valueLabel(m, v)
			}
			head = append(head, h)
		}
	}
	if len(p.Cols) > 0 {
		for _, v := range p.Values {
			h := "Total"
			if multi {
				h += " · " + valueLabel(m, v)
			}
			head = append(head, h)
		}
	}
	t.head = [][]string{head}
	t.numeric = make([]bool, len(head))
	t.money = make([]bool, len(head))
	for i := lead; i < len(head); i++ {
		t.numeric[i] = true
		v := p.Values[(i-lead)%len(p.Values)]
		if _, field, ok := strings.Cut(v, ":"); ok {
			if f := m.Field(field); f != nil && f.Type == "currency" {
				t.money[i] = true
			}
		}
	}
	vals := func(line []string, mv map[string]any) []string {
		for _, v := range p.Values {
			if mv == nil {
				line = append(line, "")
			} else {
				line = append(line, cell(nil, mv[v]))
			}
		}
		return line
	}
	for i, rk := range p.RowKeys {
		line := append([]string{}, rk.Labels...)
		if len(p.Rows) == 0 {
			line = append(line, "Total")
		}
		for j := range p.ColKeys {
			line = vals(line, p.Cells[i][j])
		}
		if len(p.Cols) > 0 {
			line = vals(line, p.RowTotals[i])
		}
		t.body = append(t.body, line)
	}
	if len(p.Rows) > 0 {
		foot := []string{"Total"}
		for len(foot) < lead {
			foot = append(foot, "")
		}
		for j := range p.ColKeys {
			foot = vals(foot, p.ColTotals[j])
		}
		if len(p.Cols) > 0 {
			foot = vals(foot, p.Total)
		}
		t.foot = foot
	}
	return t
}

// queryTable lays a query report out: its column labels, its rows (links as titles) and the totals line.
func queryTable(title string, q *engine.QueryResult) table {
	t := table{title: title, numeric: make([]bool, len(q.Columns)), money: make([]bool, len(q.Columns))}
	head := make([]string, len(q.Columns))
	hasTotal := false
	for i, c := range q.Columns {
		head[i] = c.Label
		t.numeric[i] = c.Format == "int" || c.Format == "number" || c.Format == "currency" || c.Format == "percent"
		t.money[i] = c.Format == "currency"
		hasTotal = hasTotal || c.Total
	}
	t.head = [][]string{head}
	for _, row := range q.Rows {
		line := make([]string, len(row))
		for j, v := range row {
			if q.Columns[j].Format == "link" {
				if title := q.Labels[strconv.Itoa(j)][fmt.Sprint(v)]; title != "" {
					v = title
				}
			}
			line[j] = cell(nil, v)
		}
		t.body = append(t.body, line)
	}
	if hasTotal {
		foot := make([]string, len(q.Columns))
		for j, c := range q.Columns {
			if c.Total {
				foot[j] = cell(nil, q.Totals[c.Name])
			}
		}
		if !q.Columns[0].Total {
			foot[0] = "Total"
		}
		t.foot = foot
	}
	return t
}

// grouped writes a plain number the Indonesian way (1.250.000,5), with Rp for money; other text is unchanged.
func grouped(s string, money bool) string {
	return groupedIn(s, money, baseFmt{})
}

// groupedIn is grouped for an org's base currency: a money cell of an organisation whose base is not IDR holds minor
// units and is written with its code and decimals ("USD 1.250,50", contract 0159 §6). IDR is grouped unchanged.
func groupedIn(s string, money bool, cur baseFmt) string {
	if money && !cur.rupiah() {
		if _, err := strconv.ParseFloat(s, 64); err == nil && s != "" {
			return docprint.Money(cur.major(s), cur.code)
		}
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || s == "" {
		return s
	}
	neg := f < 0
	f = math.Abs(f)
	whole := strconv.FormatInt(int64(math.Floor(f)), 10)
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if frac := f - math.Floor(f); frac > 0.0001 && !money {
		out += "," + strings.TrimPrefix(strconv.FormatFloat(frac, 'f', 2, 64), "0.")
	}
	if money {
		out = "Rp " + out
	}
	if neg {
		out = "-" + out
	}
	return out
}

// page is a table as a printable HTML page (A4 landscape), the PDF's source.
func (t table) page(sub string) []byte {
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="id"><head><meta charset="utf-8"><title>` + html.EscapeString(t.title) + `</title><style>
@page{size:A4 landscape;margin:12mm}body{font:11px/1.4 system-ui,sans-serif;color:#111;margin:0}
h1{font-size:16px;margin:0 0 2px}p{margin:0 0 10px;color:#555}table{border-collapse:collapse;width:100%}
th,td{border:1px solid #ccc;padding:3px 6px;text-align:left;vertical-align:top}th{background:#f2f2f2}
td.n,th.n{text-align:right;font-variant-numeric:tabular-nums}tfoot td{font-weight:600;background:#fafafa}
thead{display:table-header-group}tr{page-break-inside:avoid}</style></head><body>`)
	b.WriteString("<h1>" + html.EscapeString(t.title) + "</h1>")
	if sub != "" {
		b.WriteString("<p>" + html.EscapeString(sub) + "</p>")
	}
	b.WriteString("<table><thead>")
	cls := func(i int) string {
		if i < len(t.numeric) && t.numeric[i] {
			return ` class="n"`
		}
		return ""
	}
	val := func(i int, s string) string {
		return html.EscapeString(groupedIn(s, i < len(t.money) && t.money[i] && i < len(t.numeric) && t.numeric[i], t.cur))
	}
	for _, h := range t.head {
		b.WriteString("<tr>")
		for i, x := range h {
			b.WriteString("<th scope=\"col\"" + cls(i) + ">" + html.EscapeString(x) + "</th>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</thead><tbody>")
	for _, line := range t.body {
		b.WriteString("<tr>")
		for i, x := range line {
			b.WriteString("<td" + cls(i) + ">" + val(i, x) + "</td>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</tbody>")
	if t.foot != nil {
		b.WriteString("<tfoot><tr>")
		for i, x := range t.foot {
			b.WriteString("<td" + cls(i) + ">" + val(i, x) + "</td>")
		}
		b.WriteString("</tr></tfoot>")
	}
	b.WriteString("</table></body></html>")
	return []byte(b.String())
}

// writeTable sends t in the request's format as a download named base: CSV and XLSX with sub as their second line,
// html and pdf as the printed sheet with the filters and notes under the title (contract 0148).
func (s *Server) writeTable(w http.ResponseWriter, r *http.Request, c *caller, t table, base, sub, hint string, filters [][2]string, notes []string) {
	t.cur = baseOf(s.Engine.Reg(), c.actor.Org)
	format, _ := reportFormat(r)
	if format == "html" || format == "pdf" {
		s.writeSheet(w, r, c, s.printSheet(c, t, filters, notes), base, format, hint)
		return
	}
	cw := sheetOut(w, r, base)
	if cw == nil {
		return
	}
	cw.Write([]string{t.title})
	if sub != "" {
		cw.Write([]string{sub})
	}
	cw.Write(nil)
	for _, h := range t.head {
		cw.Write(h)
	}
	for _, line := range t.body {
		cw.Write(t.majorLine(line))
	}
	if t.foot != nil {
		cw.Write(t.majorLine(t.foot))
	}
	cw.Flush()
}

// majorLine is line with its money cells in major units for a spreadsheet (contract 0159 §6): 125050 cents is
// 1250.50. An IDR table's line is returned as it is.
func (t table) majorLine(line []string) []string {
	if t.cur.rupiah() {
		return line
	}
	out := make([]string, len(line))
	for i, v := range line {
		out[i] = v
		if i < len(t.money) && t.money[i] && i < len(t.numeric) && t.numeric[i] {
			out[i] = t.cur.major(v)
		}
	}
	return out
}

// htmlHint is the same request with format=html, for the 501 of a server without Chromium.
func htmlHint(r *http.Request) string {
	q := r.URL.Query()
	q.Set("format", "html")
	return r.URL.Path + "?" + q.Encode()
}

// exportDenied writes the refusal when a may not export every record of model (a pivot counts rows under read).
func (s *Server) exportDenied(w http.ResponseWriter, c *caller, model string) bool {
	if s.Engine.CanExportAll(c.actor, model) {
		return false
	}
	writeError(w, http.StatusForbidden, "permission_denied", s.Engine.ExportRefusal(c.actor, model))
	return true
}

func (s *Server) exportPivot(w http.ResponseWriter, r *http.Request, c *caller) {
	if _, ok := reportFormat(r); !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "format harus csv, xlsx, html atau pdf")
		return
	}
	model := r.PathValue("model")
	m := s.Engine.Reg().Model(model)
	if m == nil {
		writeError(w, http.StatusNotFound, "not_found", "Model "+model+" tidak ada")
		return
	}
	if !s.Engine.Can(r.Context(), c.actor, model, "read", nil) {
		fail(w, s.Engine.Deny(model, "read"))
		return
	}
	if s.exportDenied(w, c, model) {
		return
	}
	opts, spec, view, ok := s.pivotQuery(w, r, c)
	if !ok {
		return
	}
	res, err := s.Engine.Pivot(r.Context(), c.actor, model, opts, spec)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, pivotAccess("export", r, spec)) {
		return
	}
	title := "Pivot " + m.Label.Text()
	if m.Label.Text() == "" {
		title = "Pivot " + model
	}
	sub := "Per " + s.Engine.Today()
	if res.Truncated {
		sub += " · sebagian baris atau kolom tidak ditampilkan"
	}
	titles := s.Engine.Titles(r.Context(), c.actor)
	var filters [][2]string
	if view != nil {
		filters = append(filters, [2]string{"Tampilan", view.Name})
		if len(view.FilterRows) > 0 {
			filters = append(filters, filterLines(m, titles, rowsFilter(view.FilterRows))...)
		}
		if view.Filter != "" {
			filters = append(filters, filterLines(m, titles, view.Filter)...)
		}
	}
	filters = append(filters, commonFilters(r, titles, m)...)
	s.writeTable(w, r, c, pivotTable(title, m, res), exportFile(model+"-pivot", s.Engine.Today()), sub, htmlHint(r),
		append(filters, pivotAxes(m, res)...), pivotNotes(s.Engine.Today(), res))
}

func (s *Server) exportReport(w http.ResponseWriter, r *http.Request, c *caller) {
	if _, ok := reportFormat(r); !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "format harus csv, xlsx, html atau pdf")
		return
	}
	rep, err := s.Engine.Report(c.actor, r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	for _, m := range rep.ReadModels() {
		if s.exportDenied(w, c, m) {
			return
		}
	}
	rep, res, err := s.reportResult(r, c)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, s.reportAccess("export", r, rep)) {
		return
	}
	title := rep.Label.Text()
	if title == "" {
		title = rep.Name
	}
	base := exportFile(rep.Name, s.Engine.Today())
	switch x := res.(type) {
	case *engine.PivotResult:
		sub := "Per " + s.Engine.Today()
		if x.Truncated {
			sub += " · sebagian baris atau kolom tidak ditampilkan"
		}
		m := s.Engine.Reg().Model(rep.Model)
		filters := commonFilters(r, s.Engine.Titles(r.Context(), c.actor), m)
		s.writeTable(w, r, c, pivotTable(title, m, x), base, sub, htmlHint(r), filters, pivotNotes(s.Engine.Today(), x))
	case *engine.QueryResult:
		var parts []string
		var filters [][2]string
		var notes []string
		for _, p := range rep.Params {
			if v := x.Params[p.Name]; v != nil {
				label := p.Label.Text()
				if label == "" {
					label = p.Name
				}
				parts = append(parts, label+": "+cell(nil, v))
				filters = append(filters, [2]string{label, cut(cell(nil, v), maxFilterText)})
			}
		}
		if x.Truncated {
			parts = append(parts, fmt.Sprintf("hanya %d baris pertama", engine.ReportMaxRows))
			notes = append(notes, "Hanya "+grouped(strconv.Itoa(engine.ReportMaxRows), false)+" baris pertama")
		}
		s.writeTable(w, r, c, queryTable(title, x), base, strings.Join(parts, " · "), htmlHint(r), filters, notes)
	}
}
