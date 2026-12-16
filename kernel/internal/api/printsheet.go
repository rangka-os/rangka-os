package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Printed lists, pivots and reports (contract 0148): format=html|pdf on /export/r/{model}, /export/pivot/{model} and
// /export/reports/{name} print the same rows as the CSV, on A4 with the org's letterhead, the filters that chose the
// rows, the header row repeated on every page and the totals line once after the last row.

// ListPrintMax is the most rows a printed list holds (as a query report, contract 0120 §9); the totals still count
// every exported row.
const ListPrintMax = 10000

// maxFilterText cuts a filter printed as written.
const maxFilterText = 300

// sheetCells turns t into the printed page's rows: number columns grouped the Indonesian way, Rp on money columns, %
// on a list's percent columns; a text column (a phone number, a code) stays as written.
func sheetCells(t table) docprint.Sheet {
	fmtLine := func(line []string) []string {
		out := make([]string, len(line))
		for i, x := range line {
			out[i] = x
			if i >= len(t.numeric) || !t.numeric[i] {
				continue
			}
			out[i] = groupedIn(x, i < len(t.money) && t.money[i], t.cur)
			if i < len(t.percent) && t.percent[i] && out[i] != "" {
				out[i] += "%"
			}
		}
		return out
	}
	sh := docprint.Sheet{Title: t.title, Head: t.head, Numeric: t.numeric}
	for _, line := range t.body {
		sh.Body = append(sh.Body, fmtLine(line))
	}
	if t.foot != nil {
		sh.Foot = fmtLine(t.foot)
	}
	return sh
}

// printSheet is t as the caller's printed page: its cells, the filters and notes, the org's letterhead, now.
func (s *Server) printSheet(c *caller, t table, filters [][2]string, notes []string) docprint.Sheet {
	t.cur = baseOf(s.Engine.Reg(), c.actor.Org)
	sh := sheetCells(t)
	sh.Filters, sh.Notes = filters, notes
	sh.Letterhead = s.Engine.Reg().Letterhead(c.actor.Org)
	sh.Printed = s.Engine.Now().In(s.Engine.Location())
	return sh
}

// writeSheet sends the printed page (format html) or its PDF (format pdf). A PDF counts toward the plan's
// pdf_month like a document's print (contract 0057 §1); without Chromium the answer is 501 pdf_unavailable with
// hint, the same request as format=html.
func (s *Server) writeSheet(w http.ResponseWriter, r *http.Request, c *caller, sh docprint.Sheet, base, format, hint string) {
	page, err := docprint.SheetPage(sh)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "export_failed", "Halaman cetak gagal dibuat.")
		return
	}
	if format == "html" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", docprint.CSP)
		w.WriteHeader(http.StatusOK)
		w.Write(page)
		return
	}
	if docprint.FindChromium() == "" {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": map[string]any{"code": "pdf_unavailable",
			"message": "PDF belum tersedia di server ini. Buka versi HTML lalu cetak dari browser (Ctrl+P → Simpan sebagai PDF).", "hint": hint}})
		return
	}
	if r.Method == http.MethodHead { // the headers only: no browser started, no PDF counted (as a document's print)
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `attachment; filename="`+base+`.pdf"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	if perr := s.takePDF(r.Context(), s.Engine.Reg()); perr != nil {
		var pe *plan.Error
		if errors.As(perr, &pe) {
			writePlanError(w, pe)
		} else {
			fail(w, perr)
		}
		return
	}
	body, err := docprint.PDF(r.Context(), page)
	if errors.Is(err, docprint.ErrNoChromium) {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": map[string]any{"code": "pdf_unavailable",
			"message": "PDF belum tersedia di server ini. Buka versi HTML lalu cetak dari browser (Ctrl+P → Simpan sebagai PDF).", "hint": hint}})
		return
	}
	if err != nil { // as a document's print: the person can still print the HTML page
		s.logf("export: pdf %s: %v", base, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{"code": "pdf_failed",
			"message": "PDF gagal dibuat. Coba lagi atau cetak dari versi HTML.", "hint": hint}})
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="`+base+`.pdf"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	w.Write(body)
}

// ---------- the list as a sheet

// sumTypes are the columns a printed list totals: the list's report footer sums the same (web app sumFields,
// contract 0018: money as a Decimal is not summed).
var sumTypes = map[string]bool{"currency": true, "int": true, "float": true, "percent": true}

// listTable lays the exported rows out as a table: the columns' labels, a line per row (at most ListPrintMax), and
// the totals line over every row: "Total semua <n> baris" and the sum of each number column.
func listTable(title string, t *engine.Titles, m *meta.Model, cols []*meta.Field, rows []store.Record) table {
	tb := table{title: title, numeric: make([]bool, len(cols)), money: make([]bool, len(cols)), percent: make([]bool, len(cols))}
	head := make([]string, len(cols))
	sums := make([]float64, len(cols))
	summed := false
	for i, f := range cols {
		head[i] = fieldHeader(f)
		if mf := m.Field(f.Name); mf != nil {
			tb.numeric[i] = meta.Numeric[mf.Type]
			tb.money[i] = mf.Type == "currency"
			tb.percent[i] = mf.Type == "percent"
			summed = summed || sumTypes[mf.Type]
		}
	}
	tb.head = [][]string{head}
	for n, rec := range rows {
		line := make([]string, len(cols))
		for i, f := range cols {
			line[i] = value(t, m, f, rec)
			if mf := m.Field(f.Name); mf != nil && sumTypes[mf.Type] {
				if v, err := strconv.ParseFloat(line[i], 64); err == nil {
					sums[i] += v
				}
			}
		}
		if n < ListPrintMax {
			tb.body = append(tb.body, line)
		}
	}
	if !summed || len(rows) == 0 {
		return tb
	}
	foot := make([]string, len(cols))
	for i, f := range cols {
		if mf := m.Field(f.Name); mf != nil && sumTypes[mf.Type] {
			foot[i] = cell(nil, roundSum(sums[i]))
		}
	}
	label := "Total semua " + grouped(strconv.Itoa(len(rows)), false) + " baris"
	if foot[0] == "" {
		foot[0] = label
	}
	tb.foot = foot
	return tb
}

// roundSum drops the float noise of a sum of decimals (0.1+0.2) to 6 places.
func roundSum(v float64) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 6, 64), 64)
	return r
}

// listFilters are the lines that say which rows a printed list holds: the saved view (its name and its own
// filter), the search, the request's filter, "Ditugaskan ke saya", the tree anchor and the order.
func (s *Server) listFilters(r *http.Request, t *engine.Titles, m *meta.Model, view *engine.ViewOut) [][2]string {
	q := r.URL.Query()
	var out [][2]string
	if view != nil {
		out = append(out, [2]string{"Tampilan", view.Name})
		if len(view.FilterRows) > 0 {
			out = append(out, filterLines(m, t, rowsFilter(view.FilterRows))...)
		}
		if view.Filter != "" {
			out = append(out, filterLines(m, t, view.Filter)...)
		}
	}
	out = append(out, commonFilters(r, t, m)...)
	if sort := q.Get("sort"); sort != "" {
		dir := "naik"
		if strings.HasPrefix(sort, "-") {
			dir = "turun"
		}
		out = append(out, [2]string{"Urutan", axisLabel(m, strings.TrimPrefix(sort, "-")) + " (" + dir + ")"})
	} else if view != nil && view.Sort != "" {
		dir := "naik"
		if strings.HasPrefix(view.Sort, "-") {
			dir = "turun"
		}
		out = append(out, [2]string{"Urutan", axisLabel(m, strings.TrimPrefix(view.Sort, "-")) + " (" + dir + ")"})
	}
	return out
}

// commonFilters: q, filter, assigned_to=me and the tree anchor of a list or pivot request.
func commonFilters(r *http.Request, t *engine.Titles, m *meta.Model) [][2]string {
	q := r.URL.Query()
	var out [][2]string
	if v := strings.TrimSpace(q.Get("q")); v != "" {
		out = append(out, [2]string{"Cari", cut(v, maxFilterText)})
	}
	if f := strings.TrimSpace(q.Get("filter")); f != "" && m != nil {
		out = append(out, filterLines(m, t, f)...)
	}
	if q.Get("assigned_to") == "me" {
		out = append(out, [2]string{"Hanya", "Ditugaskan ke saya"})
	}
	anchor := func(label, name string) {
		if name == "" || m == nil {
			return
		}
		if t != nil {
			if title := t.Of(m.Name, name); title != "" && title != name {
				name = title + " (" + name + ")"
			}
		}
		out = append(out, [2]string{label, name})
	}
	anchor("Di bawah", q.Get("descendants_of"))
	anchor("Di atas", q.Get("ancestors_of"))
	return out
}

// rowsFilter is the CEL of a view's filter rows (the shape engine.rowsCEL writes), for filterLines.
func rowsFilter(rows []engine.FilterRow) string {
	var parts []string
	for _, r := range rows {
		lit := func(v any) string {
			if s, ok := cel.Literal(v); ok {
				return s
			}
			return "''"
		}
		list := func() string {
			vals, _ := r.Value.([]any)
			ls := make([]string, len(vals))
			for i, v := range vals {
				ls[i] = lit(v)
			}
			return "[" + strings.Join(ls, ", ") + "]"
		}
		switch r.Op {
		case "in":
			parts = append(parts, r.Field+" in "+list())
		case "not_in":
			parts = append(parts, "!("+r.Field+" in "+list()+")")
		case "has_any":
			parts = append(parts, r.Field+".has_any("+list()+")")
		case "contains":
			parts = append(parts, r.Field+".contains("+lit(r.Value)+")")
		default:
			op := map[string]string{"eq": "==", "ne": "!=", "gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[r.Op]
			if op == "" {
				continue
			}
			parts = append(parts, r.Field+" "+op+" "+lit(r.Value))
		}
	}
	return strings.Join(parts, " && ")
}

// cut keeps the first n characters of s, with … when it was longer.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// filterLines describes a CEL filter in the owner's words, one line per clause joined by &&: a field compared with a
// literal ("Status" "Lunas", "Total" "≥ Rp 1.000.000"), in / not in a list, has_any, contains, == null. Values read
// as the list shows them: an option's label, a link's title (its code when the caller may not read it), Ya/Tidak.
// A filter with any other clause is printed as written, as one "Filter" line, so nothing that chose the rows is
// left out.
func filterLines(m *meta.Model, t *engine.Titles, src string) [][2]string {
	asWritten := [][2]string{{"Filter", cut(src, maxFilterText)}}
	root, err := cel.Parse(src)
	if err != nil {
		return asWritten
	}
	var clauses []cel.Expr
	var flat func(x cel.Expr)
	flat = func(x cel.Expr) {
		if b, ok := x.(*cel.Binary); ok && b.Op == "&&" {
			flat(b.L)
			flat(b.R)
			return
		}
		clauses = append(clauses, x)
	}
	flat(root)
	var out [][2]string
	for _, c := range clauses {
		line, ok := describeClause(m, t, c)
		if !ok {
			return asWritten
		}
		out = append(out, line)
	}
	return out
}

func describeClause(m *meta.Model, t *engine.Titles, x cel.Expr) ([2]string, bool) {
	field := func(e cel.Expr) (string, bool) {
		id, ok := e.(*cel.Ident)
		if !ok || !filterField(m, id.Name) {
			return "", false
		}
		return id.Name, true
	}
	lits := func(e cel.Expr) ([]any, bool) {
		l, ok := e.(*cel.List)
		if !ok || len(l.Elems) == 0 {
			return nil, false
		}
		out := make([]any, len(l.Elems))
		for i, el := range l.Elems {
			v, ok := el.(*cel.Lit)
			if !ok {
				return nil, false
			}
			out[i] = v.V
		}
		return out, true
	}
	join := func(name string, vals []any) string {
		s := make([]string, len(vals))
		for i, v := range vals {
			s[i] = filterValue(m, t, name, v)
		}
		return strings.Join(s, ", ")
	}
	switch n := x.(type) {
	case *cel.Binary:
		name, ok := field(n.L)
		if !ok {
			return [2]string{}, false
		}
		if n.Op == "in" {
			vals, ok := lits(n.R)
			if !ok {
				return [2]string{}, false
			}
			return [2]string{filterLabel(m, name), join(name, vals)}, true
		}
		lit, ok := n.R.(*cel.Lit)
		if !ok {
			return [2]string{}, false
		}
		if lit.V == nil {
			switch n.Op {
			case "==":
				return [2]string{filterLabel(m, name), "(kosong)"}, true
			case "!=":
				return [2]string{filterLabel(m, name), "terisi"}, true
			}
			return [2]string{}, false
		}
		prefix := map[string]string{"==": "", "!=": "bukan ", ">": "> ", ">=": "≥ ", "<": "< ", "<=": "≤ "}
		p, ok := prefix[n.Op]
		if !ok {
			return [2]string{}, false
		}
		return [2]string{filterLabel(m, name), p + filterValue(m, t, name, lit.V)}, true
	case *cel.Unary: // !(f in [..])
		b, ok := n.X.(*cel.Binary)
		if n.Op != "!" || !ok || b.Op != "in" {
			return [2]string{}, false
		}
		line, ok := describeClause(m, t, b)
		if !ok {
			return [2]string{}, false
		}
		line[1] = "bukan " + line[1]
		return line, true
	case *cel.Call:
		if n.Target == nil || len(n.Args) != 1 {
			return [2]string{}, false
		}
		name, ok := field(n.Target)
		if !ok {
			return [2]string{}, false
		}
		switch n.Fn {
		case "contains":
			lit, ok := n.Args[0].(*cel.Lit)
			if !ok {
				return [2]string{}, false
			}
			s, ok := lit.V.(string)
			if !ok {
				return [2]string{}, false
			}
			return [2]string{filterLabel(m, name), "memuat “" + s + "”"}, true
		case "has_any":
			vals, ok := lits(n.Args[0])
			if !ok {
				return [2]string{}, false
			}
			return [2]string{filterLabel(m, name), "salah satu dari " + join(name, vals)}, true
		}
	}
	return [2]string{}, false
}

// filterLabel is the column's name on the page: the field's label, or the list's word for a system column.
func filterLabel(m *meta.Model, name string) string {
	if m.Field(name) == nil {
		switch name {
		case "name":
			return "Nomor"
		case "docstatus":
			return "Status dokumen"
		}
	}
	return axisLabel(m, name)
}

// filterField: a name a list filter may compare: a field of m that is not a table, or a system column.
func filterField(m *meta.Model, name string) bool {
	if f := m.Field(name); f != nil {
		return f.Type != "table" && !f.IsPassword()
	}
	switch name {
	case "name", "status", "docstatus", "created_at", "modified_at", "created_by":
		return true
	}
	return false
}

// filterValue is a filter literal as the list shows it.
func filterValue(m *meta.Model, t *engine.Titles, name string, v any) string {
	if v == nil {
		return "(kosong)"
	}
	f := m.Field(name)
	if f == nil {
		if name == "status" {
			return engine.StatusLabel(fmt.Sprint(v))
		}
		if name == "docstatus" {
			switch fmt.Sprint(v) {
			case "0":
				return "Draf"
			case "1":
				return "Diajukan"
			case "2":
				return "Dibatalkan"
			}
		}
		return cut(fmt.Sprint(v), maxFilterText)
	}
	if (f.Type == "link" || f.Type == "multilink") && f.To != "" && t != nil {
		if title := t.Of(f.To, fmt.Sprint(v)); title != "" {
			return cut(title, maxFilterText)
		}
	}
	s := cell(f, v)
	if f.Type == "currency" {
		s = grouped(s, true)
	} else if meta.Numeric[f.Type] {
		s = grouped(s, false)
	}
	return cut(s, maxFilterText)
}

// ---------- a pivot's lines

var grainWords = map[string]string{"day": "per hari", "week": "per minggu", "month": "per bulan", "quarter": "per kuartal", "year": "per tahun"}

// pivotAxes are the pivot's rows, columns and values, as the pivot's controls name them.
func pivotAxes(m *meta.Model, p *engine.PivotResult) [][2]string {
	axes := func(list []string) string {
		s := make([]string, len(list))
		for i, ax := range list {
			s[i] = axisLabel(m, ax)
			if _, grain := meta.SplitAxis(ax); grainWords[grain] != "" {
				s[i] += " " + grainWords[grain]
			}
		}
		return strings.Join(s, ", ")
	}
	var out [][2]string
	if len(p.Rows) > 0 {
		out = append(out, [2]string{"Baris", axes(p.Rows)})
	}
	if len(p.Cols) > 0 {
		out = append(out, [2]string{"Kolom", axes(p.Cols)})
	}
	vals := make([]string, len(p.Values))
	for i, v := range p.Values {
		vals[i] = valueLabel(m, v)
	}
	if len(vals) > 0 {
		out = append(out, [2]string{"Nilai", strings.Join(vals, ", ")})
	}
	return out
}

// pivotNotes: the day the pivot was counted, from how many records, and a cut.
func pivotNotes(today string, p *engine.PivotResult) []string {
	notes := []string{"Per " + today, "Dari " + grouped(strconv.FormatInt(p.Count, 10), false) + " data"}
	if p.Truncated {
		notes = append(notes, "Sebagian baris atau kolom tidak ditampilkan; totalnya tetap menghitung semua data")
	}
	return notes
}

// printList sends the exported rows of a list as the printed sheet: at most ListPrintMax lines, totals over all.
func (s *Server) printList(w http.ResponseWriter, r *http.Request, c *caller, m *meta.Model, cols []*meta.Field, rows []store.Record,
	more bool, view *engine.ViewOut, format string) {
	titles := s.Engine.Titles(r.Context(), c.actor)
	title := m.Label.Text()
	if title == "" {
		title = m.Name
	}
	t := listTable(title, titles, m, cols, rows)
	notes := []string{grouped(strconv.Itoa(len(rows)), false) + " baris"}
	if len(rows) > ListPrintMax {
		notes = append(notes, "Yang dicetak hanya "+grouped(strconv.Itoa(ListPrintMax), false)+" baris pertama; unduh Excel untuk semuanya")
	}
	if more {
		notes = append(notes, "Data dipotong pada "+grouped(strconv.Itoa(engine.ExportLimit), false)+" baris; persempit filternya")
	}
	if t.foot != nil && t.foot[0] == "" {
		notes = append(notes, "Total menghitung semua "+grouped(strconv.Itoa(len(rows)), false)+" baris")
	}
	s.writeSheet(w, r, c, s.printSheet(c, t, s.listFilters(r, titles, m, view), notes), exportFile(m.Name, s.Engine.Today()), format, htmlHint(r))
}
