package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Scheduled delivery (contract 0121):
//
//	GET    /api/v1/schedules                   what the caller sees (§5, §7)
//	POST   /api/v1/schedules                   create
//	GET    /api/v1/schedules/{id}              one
//	PATCH  /api/v1/schedules/{id}              change
//	DELETE /api/v1/schedules/{id}              delete
//	POST   /api/v1/schedules/{id}/run          send now
//	POST   /api/v1/schedules/{id}/unsubscribe  the caller stops receiving it
//	GET    /api/v1/schedules/{id}/sends        the latest sends
//	POST   /api/v1/schedules/preview           the summary text as the caller would get it now
//
// RenderDelivery is what a run sends one recipient; the server's delivery job calls it as that recipient.

// Limits of contract 0121 §4.
const (
	DeliveryMaxText     = 3500     // runes of summary text
	DeliveryMaxFile     = 10 << 20 // bytes of one attached file
	deliveryTextRows    = 10       // lines of a report or view in the text
	deliveryTextPoints  = 5        // points of a chart, rows of a list widget
	deliveryUnsubscribe = "/app/#/kiriman"
)

// DeliveryFile is the attachment of one delivery.
type DeliveryFile struct {
	Name, ContentType string
	Data              []byte
}

// DeliveryContent is what one recipient gets: the subject, the summary text and, for pdf and xlsx, the file. Note
// says what changed on the way: pdf_unavailable (the printable page went instead), file_too_large (no file).
type DeliveryContent struct {
	Subject string
	Text    string
	File    *DeliveryFile
	Note    string
}

// section is one block of a delivery: KPI lines or a table under a heading.
type section struct {
	title string
	kpis  [][2]string // label, value (already formatted)
	t     *table
	note  string // a line instead of the content (a widget the reader may not export)
}

// deliveryDoc is a source rendered for one reader, before it becomes text, a workbook or a page.
type deliveryDoc struct {
	title, sub string
	sections   []section
	base       string // file name without extension
	lang       string // the reader's language (contract 0125); "" = Indonesian. KPI labels stay their Indonesian source
	// access is the read of a sensitive source this copy is (contract 0123): written for its reader before it leaves
	access *engine.Access
}

// dt is a delivery's own words in the reader's language (contract 0125 §3, the kernel catalogue).
func dt(lang, src string, args map[string]string) string { return locale.T(lang, src, args) }

var enDays = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}

// dayIn is idDate in lang: "Senin, 14 Des 2026" or "Monday, 14 Dec 2026".
func dayIn(lang string, t time.Time) string {
	if lang == locale.EN {
		return enDays[t.Weekday()] + ", " + locale.Date(lang, t, false)
	}
	return idDate(t)
}

var idDays = []string{"Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"}
var idMonths = []string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

// idDate is "Senin, 14 Des 2026".
func idDate(t time.Time) string {
	return fmt.Sprintf("%s, %d %s %d", idDays[t.Weekday()], t.Day(), idMonths[t.Month()-1], t.Year())
}

// RenderDelivery renders src for a (a delivery recipient, or the caller of a preview) in format: the subject (name
// and the date), the summary text with the link to the source, and the file for pdf and xlsx. The caller checked
// that a may open src (engine.SourceSkip); a refusal from the engine is returned as is.
//
// l is the reader's language and zone (contract 0125): the day in the subject is the reader's, the summary's and the
// file's own words and the source's labels are in their language; numbers and dates of the data stay as the export
// writes them. via is added to the copy's access entry (the schedule and channel of a send, delivery: preview for a
// preview): a copy of a sensitive source is
// an access.export of its reader (contract 0123), written before it leaves; when it cannot be written the copy is
// refused (engine.ErrAuditFailed).
func (s *Server) RenderDelivery(ctx context.Context, a engine.Actor, l locale.Locale, name string, src engine.ScheduleSource, format string, at time.Time, via map[string]any) (*DeliveryContent, error) {
	lang := l.Language()
	doc, err := s.deliveryDoc(ctx, a, lang, src, format != "text")
	if err != nil {
		return nil, err
	}
	cur := baseOf(s.Engine.Reg(), a.Org) // contract 0159 §6: money columns in the org's base currency
	for _, sec := range doc.sections {
		if sec.t != nil {
			sec.t.cur = cur
		}
	}
	if doc.access != nil {
		x := *doc.access
		data := map[string]any{"format": format}
		for k, v := range x.Data {
			data[k] = v
		}
		for k, v := range via {
			data[k] = v
		}
		x.Data = data
		if err := s.Engine.RecordAccess(ctx, a, x); err != nil {
			return nil, err
		}
	}
	if name == "" {
		name = doc.title
	}
	day := dayIn(lang, at.In(l.Zone()))
	out := &DeliveryContent{Subject: name + " · " + day}
	out.Text = deliveryText(name, day, doc, s.Engine.Notices.BaseURL+engine.SourceLink(src))
	switch format {
	case "xlsx":
		b, err := doc.workbook()
		if err != nil {
			return nil, err
		}
		out.File = &DeliveryFile{Name: doc.base + ".xlsx", ContentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", Data: b}
	case "pdf":
		page := doc.page()
		b, err := docprint.PDF(ctx, page)
		switch {
		case errors.Is(err, docprint.ErrNoChromium):
			out.File, out.Note = &DeliveryFile{Name: doc.base + ".html", ContentType: "text/html; charset=utf-8", Data: page}, "pdf_unavailable"
		case err != nil:
			return nil, fmt.Errorf("delivery: pdf: %w", err)
		default:
			out.File = &DeliveryFile{Name: doc.base + ".pdf", ContentType: "application/pdf", Data: b}
		}
	}
	if out.File != nil && len(out.File.Data) > DeliveryMaxFile {
		out.File, out.Note = nil, "file_too_large"
		out.Text += "\n\n" + dt(lang, "File terlalu besar untuk dilampirkan (lebih dari 10 MB). Buka atau unduh dari aplikasi.", nil)
	}
	return out, nil
}

// deliveryDoc renders src for a: a dashboard, a report or a saved view.
func (s *Server) deliveryDoc(ctx context.Context, a engine.Actor, lang string, src engine.ScheduleSource, file bool) (*deliveryDoc, error) {
	today := s.Engine.Today()
	reg := s.Engine.Reg()
	switch src.Kind {
	case "dashboard":
		return s.deliveryDashboard(ctx, a, lang, src, file)
	case "report":
		rep, err := s.Engine.Report(a, src.Name)
		if err != nil {
			return nil, err
		}
		title := reg.In(lang, rep.Label)
		if title == "" {
			title = rep.Name
		}
		doc := &deliveryDoc{title: title, base: exportFile(rep.Name, today), lang: lang,
			access: &engine.Access{Action: "export", Report: rep.Name, Models: engine.SensitiveModels(reg, rep.ReadModels())}}
		if rep.Type == "pivot" {
			res, err := s.Engine.RunPivotReport(ctx, a, rep, engine.ListOpts{})
			if err != nil {
				return nil, err
			}
			t := pivotTable(title, s.Engine.Reg().Model(rep.Model), res)
			t.lang = lang
			doc.sub = dt(lang, "Per {day}", map[string]string{"day": today})
			if res.Truncated {
				doc.sub += " · " + dt(lang, "sebagian baris atau kolom tidak ditampilkan", nil)
			}
			doc.sections = []section{{t: &t}}
			return doc, nil
		}
		res, err := s.Engine.RunQueryReport(ctx, a, rep, src.Params)
		if err != nil {
			return nil, err
		}
		var parts []string
		for _, p := range rep.Params {
			if v := res.Params[p.Name]; v != nil {
				label := reg.In(lang, p.Label)
				if label == "" {
					label = p.Name
				}
				parts = append(parts, label+": "+cell(nil, v))
			}
		}
		if res.Truncated {
			parts = append(parts, dt(lang, "hanya {n} baris pertama", map[string]string{"n": strconv.Itoa(engine.ReportMaxRows)}))
		}
		doc.sub = strings.Join(parts, " · ")
		t := queryTable(title, res)
		t.lang = lang
		doc.sections = []section{{t: &t}}
		return doc, nil
	case "view":
		return s.deliveryView(ctx, a, lang, src, file)
	}
	return nil, fmt.Errorf("delivery: unknown source kind %q", src.Kind)
}

// deliveryView renders a saved view as a sees it: a pivot view's pivot, else the view's records with its columns.
func (s *Server) deliveryView(ctx context.Context, a engine.Actor, lang string, src engine.ScheduleSource, file bool) (*deliveryDoc, error) {
	cur := baseOf(s.Engine.Reg(), a.Org)
	opts, view, err := s.Engine.ApplyView(ctx, a, src.Model, src.View, engine.ListOpts{}, true)
	if err != nil {
		return nil, err
	}
	m := s.Engine.Reg().Model(src.Model)
	label := src.Model
	if m != nil && m.Label.Text() != "" {
		label = s.Engine.Reg().In(lang, m.Label)
	}
	today := s.Engine.Today()
	doc := &deliveryDoc{title: label + " · " + view.Name, sub: dt(lang, "Per {day}", map[string]string{"day": today}), base: exportFile(src.Model+"-"+view.Name, today), lang: lang,
		access: &engine.Access{Action: "export", Model: src.Model, Data: map[string]any{"view": src.View}}}
	if view.ViewType == "pivot" {
		res, err := s.Engine.Pivot(ctx, a, src.Model, opts, view.Pivot)
		if err != nil {
			return nil, err
		}
		if res.Truncated {
			doc.sub += " · " + dt(lang, "sebagian baris atau kolom tidak ditampilkan", nil)
		}
		doc.access.What = "pivot"
		t := pivotTable(doc.title, m, res)
		t.lang = lang
		doc.sections = []section{{t: &t}}
		return doc, nil
	}
	var rows []store.Record
	total := 0
	if file {
		var more bool
		if m, rows, more, err = s.Engine.Export(ctx, a, src.Model, opts); err != nil {
			return nil, err
		}
		total = len(rows)
		if more {
			doc.sub += " · " + dt(lang, "hanya {n} baris pertama", map[string]string{"n": strconv.Itoa(engine.ExportLimit)})
		}
	} else {
		opts.Limit, opts.Offset = deliveryTextRows, 0
		if rows, total, err = s.Engine.List(ctx, a, src.Model, opts); err != nil {
			return nil, err
		}
	}
	cols := pickColumns(m, strings.Join(view.Columns, ","))
	if len(cols) == 0 {
		cols = exportColumns(m, rows)
	}
	shown := cols[:0:0]
	for _, f := range cols {
		if !s.Engine.FieldHidden(a, m, m.Field(f.Name)) {
			shown = append(shown, f)
		}
	}
	doc.access.Data["rows"] = total
	t := table{title: doc.title, numeric: make([]bool, len(shown)), money: make([]bool, len(shown)), total: total, lang: lang}
	head := make([]string, len(shown))
	for i, f := range shown {
		head[i] = fieldHeaderIn(s.Engine.Reg(), lang, f)
		t.numeric[i] = meta.Numeric[f.Type]
		t.money[i] = cur.moneyCol(f)
	}
	t.head = [][]string{head}
	titles := s.Engine.Titles(ctx, a)
	for _, rec := range rows {
		line := make([]string, len(shown))
		for i, f := range shown {
			line[i] = value(titles, m, f, rec)
		}
		t.body = append(t.body, line)
	}
	doc.sections = []section{{t: &t}}
	return doc, nil
}

// deliveryDashboard renders a dashboard for a. It is the one place a delivery computes a dashboard: through
// DashboardWith with the schedule's filters (contract 0122: its outlet, and its range resolved on the business's day of
// the send, else its period), so a copy counts what the dashboard shows its reader with those filters. The widgets follow the
// export (contract 0024 §4): KPIs as lines, charts as Label/Nilai/Jumlah, lists with their columns; queue widgets,
// hidden and failed widgets are left out, and in a file a widget whose model a may not export says so instead.
func (s *Server) deliveryDashboard(ctx context.Context, a engine.Actor, lang string, src engine.ScheduleSource, file bool) (*deliveryDoc, error) {
	cur := baseOf(s.Engine.Reg(), a.Org)
	today := s.Engine.Today()
	d, _, reg, err := s.Engine.DashboardWith(ctx, a, src.Name, engine.ScheduleFilter(src, today))
	if err != nil {
		return nil, err
	}
	def := reg.Dashboard(src.Name)
	title := src.Name
	if lbl, ok := d["label"].(meta.Label); ok && lbl.Text() != "" {
		title = reg.In(lang, lbl)
	}
	doc := &deliveryDoc{title: title, base: exportFile(src.Name, today), lang: lang,
		access: &engine.Access{Action: "export", Dashboard: src.Name, Models: engine.SensitiveWidgets(reg, src.Name, d), Data: engine.DashAccessData(d)}}
	from, _ := d["from"].(string)
	to, _ := d["to"].(string)
	if p, ok := d["period"].(int); ok && p > 0 && from == "" {
		doc.sub = dt(lang, "Periode {n} hari sampai {day}", map[string]string{"n": strconv.Itoa(p), "day": today})
	} else if from != "" {
		doc.sub = dt(lang, "Periode {from} sampai {to}", map[string]string{"from": from, "to": to})
	}
	if o, _ := d["outlet"].(string); o != "" {
		ol, _ := d["outlet_label"].(string)
		if ol == "" {
			ol = o
		}
		doc.sub = strings.TrimPrefix(doc.sub+" · "+dt(lang, "Outlet {outlet}", map[string]string{"outlet": ol}), " · ")
	}
	titles := s.Engine.Titles(ctx, a)
	widgets, _ := d["widgets"].([]any)
	for i, x := range widgets {
		wo, _ := x.(map[string]any)
		if wo == nil || wo["hidden"] == true || wo["error"] != nil {
			continue
		}
		var wd *meta.Widget
		if def != nil && i < len(def.Widgets) {
			wd = def.Widgets[i]
		}
		if wd != nil && wd.Source != "" {
			continue
		}
		sec := section{}
		if wd != nil {
			sec.title = reg.In(lang, wd.Label)
			if sec.title == "" {
				sec.title = wd.Name
			}
		}
		if file && wd != nil && wd.Model != "" && !s.Engine.CanExportAll(a, wd.Model) {
			sec.note = s.Engine.ExportRefusal(a, wd.Model)
			doc.sections = append(doc.sections, sec)
			continue
		}
		var m *meta.Model
		if wd != nil {
			m = reg.Model(wd.Model)
		}
		field := func(n string) *meta.Field {
			if m == nil {
				return nil
			}
			return m.Field(n)
		}
		switch {
		case wo["value"] != nil || wd != nil && wd.Type == "kpi":
			var f *meta.Field
			if wd != nil {
				f = field(wd.Field)
			}
			money := f != nil && cur.moneyCol(f)
			sec.kpis = append(sec.kpis, [2]string{"Nilai", groupedIn(cell(f, wo["value"]), money, cur)})
			if wo["prev"] != nil {
				sec.kpis = append(sec.kpis, [2]string{"Periode sebelumnya", groupedIn(cell(f, wo["prev"]), money, cur)})
			}
			if wo["count"] != nil {
				sec.kpis = append(sec.kpis, [2]string{"Jumlah dokumen", grouped(cell(nil, wo["count"]), false)})
			}
		case wo["data"] != nil:
			var f *meta.Field
			if wd != nil {
				f = field(wd.Field)
			}
			money := f != nil && cur.moneyCol(f)
			t := table{head: [][]string{{dt(lang, "Label", nil), dt(lang, "Nilai", nil), dt(lang, "Jumlah", nil)}}, numeric: []bool{false, true, true}, money: []bool{false, money, false}, lang: lang}
			points, _ := wo["data"].([]any)
			for _, p := range points {
				pm, _ := p.(map[string]any)
				t.body = append(t.body, []string{cell(nil, pm["label"]), cell(nil, pm["value"]), cell(nil, pm["count"])})
			}
			t.total = len(t.body)
			sec.t = &t
		case wo["rows"] != nil:
			rows, _ := wo["rows"].([]any)
			var cols []string
			if wd != nil && len(wd.Columns) > 0 {
				cols = wd.Columns
			} else if m != nil {
				recs := make([]store.Record, 0, len(rows))
				for _, x := range rows {
					if rec, ok := x.(store.Record); ok {
						recs = append(recs, rec)
					}
				}
				for _, f := range exportColumns(m, recs) {
					cols = append(cols, f.Name)
				}
			}
			t := table{head: [][]string{make([]string, len(cols))}, numeric: make([]bool, len(cols)), money: make([]bool, len(cols)), lang: lang}
			for j, n := range cols {
				if f := field(n); f != nil {
					t.head[0][j] = fieldHeaderIn(reg, lang, f)
					t.numeric[j] = meta.Numeric[f.Type]
					t.money[j] = cur.moneyCol(f)
				} else if n == "name" {
					t.head[0][j] = dt(lang, "Nomor", nil)
				} else {
					t.head[0][j] = n
				}
			}
			for _, x := range rows {
				rec, _ := x.(store.Record)
				line := make([]string, len(cols))
				for j, n := range cols {
					if f := field(n); f != nil {
						line[j] = value(titles, m, f, rec)
					} else if n == "status" {
						line[j] = cell(nil, engine.StatusLabel(fmt.Sprint(rec[n])))
					} else {
						line[j] = cell(nil, rec[n])
					}
				}
				t.body = append(t.body, line)
			}
			t.total = len(t.body)
			sec.t = &t
		default:
			continue
		}
		doc.sections = append(doc.sections, sec)
	}
	return doc, nil
}

// fmtCell is a table cell as text: numbers grouped, money with Rp.
func (t *table) fmtCell(i int, v string) string {
	return groupedIn(v, i < len(t.money) && t.money[i] && i < len(t.numeric) && t.numeric[i], t.cur)
}

// textLine is a table line for the summary: its non-empty cells joined by " · ".
func (t *table) textLine(line []string) string {
	var parts []string
	for i, v := range line {
		if v = strings.TrimSpace(t.fmtCell(i, v)); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " · ")
}

// textLines are a table's summary lines: up to max body lines, then how many more, then the totals line.
func (t *table) textLines(max int) []string {
	var out []string
	for i, line := range t.body {
		if i >= max {
			break
		}
		out = append(out, "- "+t.textLine(line))
	}
	total := t.total
	if total < len(t.body) {
		total = len(t.body)
	}
	if total > max {
		out = append(out, dt(t.lang, "… dan {n} baris lagi", map[string]string{"n": strconv.Itoa(total - max)}))
	}
	if t.foot != nil {
		out = append(out, t.textLine(t.foot))
	}
	if len(t.body) == 0 {
		out = append(out, dt(t.lang, "Tidak ada data.", nil))
	}
	return out
}

// deliveryText is the summary text (§4): the name and the day, the sub line, each section, and the link; past
// DeliveryMaxText runes the remaining lines are cut and counted, so the link always fits.
func deliveryText(name, day string, doc *deliveryDoc, link string) string {
	head := []string{name, day}
	if doc.sub != "" {
		head = append(head, doc.sub)
	}
	var body []string
	for _, sec := range doc.sections {
		body = append(body, "")
		switch {
		case sec.note != "":
			if sec.title != "" {
				body = append(body, sec.title+": "+sec.note)
			} else {
				body = append(body, sec.note)
			}
		case sec.kpis != nil:
			if len(sec.kpis) == 1 || sec.title != "" && sec.kpis[0][0] == "Nilai" {
				line := sec.title + ": " + sec.kpis[0][1]
				for _, kv := range sec.kpis[1:] {
					if kv[0] == "Periode sebelumnya" {
						line += " " + dt(doc.lang, "(sebelumnya {value})", map[string]string{"value": kv[1]})
					} else {
						w := dt(doc.lang, kv[0], nil)
						line += " · " + strings.ToLower(w[:1]) + w[1:] + " " + kv[1]
					}
				}
				body = append(body, strings.TrimPrefix(line, ": "))
				continue
			}
			for _, kv := range sec.kpis {
				body = append(body, dt(doc.lang, kv[0], nil)+": "+kv[1])
			}
		case sec.t != nil:
			max := deliveryTextRows
			if len(doc.sections) > 1 {
				max = deliveryTextPoints
			}
			if sec.title != "" {
				body = append(body, sec.title+":")
			}
			body = append(body, sec.t.textLines(max)...)
		}
	}
	tail := "\n" + dt(doc.lang, "Buka di aplikasi: {link}", map[string]string{"link": link})
	budget := DeliveryMaxText - utf8.RuneCountInString(tail)
	var b strings.Builder
	used := 0
	write := func(s string) {
		b.WriteString(s)
		b.WriteByte('\n')
		used += utf8.RuneCountInString(s) + 1
	}
	for _, l := range head {
		write(l)
	}
	for i, l := range body {
		n := utf8.RuneCountInString(l) + 1
		rest := len(body) - i
		if used+n > budget-40 && rest > 0 {
			write(dt(doc.lang, "… {n} baris lagi", map[string]string{"n": strconv.Itoa(rest)}))
			break
		}
		write(l)
	}
	b.WriteString(tail)
	return b.String()
}

// workbook writes the doc as one sheet: the title, the sub line, then each section under its heading, as the
// export lays a dashboard out (contract 0024 §4).
func (d *deliveryDoc) workbook() ([]byte, error) {
	f := excelize.NewFile()
	defer f.Close()
	sw, err := f.NewStreamWriter("Sheet1")
	if err != nil {
		return nil, err
	}
	row := 0
	write := func(line []string) error {
		row++
		vals := make([]any, len(line))
		for i, v := range line {
			if n, ok := numberCell(v); ok {
				vals[i] = n
				continue
			}
			if r := []rune(v); len(r) > maxCellText {
				v = string(r[:maxCellText])
			}
			vals[i] = excelize.Cell{Value: v}
		}
		c, _ := excelize.CoordinatesToCellName(1, row)
		return sw.SetRow(c, vals)
	}
	lines := [][]string{{d.title}}
	if d.sub != "" {
		lines = append(lines, []string{d.sub})
	}
	for _, sec := range d.sections {
		lines = append(lines, nil)
		if sec.title != "" {
			lines = append(lines, []string{sec.title})
		}
		if sec.note != "" {
			lines = append(lines, []string{sec.note})
		}
		for _, kv := range sec.kpis {
			lines = append(lines, []string{dt(d.lang, kv[0], nil), kpiCell(kv[1])})
		}
		if sec.t != nil {
			lines = append(lines, sec.t.head...)
			for _, l := range sec.t.body {
				lines = append(lines, sec.t.majorLine(l))
			}
			if sec.t.foot != nil {
				lines = append(lines, sec.t.majorLine(sec.t.foot))
			}
		}
	}
	for _, l := range lines {
		if err := write(l); err != nil {
			return nil, err
		}
	}
	if err := sw.Flush(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// page writes the doc as a printable HTML page (the PDF's source): one table per section, as table.page does.
func (d *deliveryDoc) page() []byte {
	if len(d.sections) == 1 && d.sections[0].t != nil && d.sections[0].title == "" {
		t := *d.sections[0].t
		t.title = d.title
		return t.page(d.sub)
	}
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="` + langAttr(d.lang) + `"><head><meta charset="utf-8"><title>` + html.EscapeString(d.title) + `</title><style>
@page{size:A4 landscape;margin:12mm}body{font:11px/1.4 system-ui,sans-serif;color:#111;margin:0}
h1{font-size:16px;margin:0 0 2px}h2{font-size:13px;margin:14px 0 4px}p{margin:0 0 10px;color:#555}
table{border-collapse:collapse;width:100%}th,td{border:1px solid #ccc;padding:3px 6px;text-align:left;vertical-align:top}
th{background:#f2f2f2}td.n,th.n{text-align:right;font-variant-numeric:tabular-nums}tfoot td{font-weight:600;background:#fafafa}
thead{display:table-header-group}tr{page-break-inside:avoid}section{page-break-inside:avoid}</style></head><body>`)
	b.WriteString("<h1>" + html.EscapeString(d.title) + "</h1>")
	if d.sub != "" {
		b.WriteString("<p>" + html.EscapeString(d.sub) + "</p>")
	}
	for _, sec := range d.sections {
		b.WriteString("<section>")
		if sec.title != "" {
			b.WriteString("<h2>" + html.EscapeString(sec.title) + "</h2>")
		}
		if sec.note != "" {
			b.WriteString("<p>" + html.EscapeString(sec.note) + "</p>")
		}
		if len(sec.kpis) > 0 {
			b.WriteString("<table><tbody>")
			for _, kv := range sec.kpis {
				b.WriteString(`<tr><th scope="row">` + html.EscapeString(dt(d.lang, kv[0], nil)) + `</th><td class="n">` + html.EscapeString(kv[1]) + "</td></tr>")
			}
			b.WriteString("</tbody></table>")
		}
		if sec.t != nil {
			b.WriteString(sec.t.tableHTML())
		}
		b.WriteString("</section>")
	}
	b.WriteString("</body></html>")
	return []byte(b.String())
}

// tableHTML is the <table> of t, the same markup table.page writes.
func (t table) tableHTML() string {
	page := string(t.page(""))
	i, j := strings.Index(page, "<table>"), strings.LastIndex(page, "</table>")
	if i < 0 || j < 0 {
		return ""
	}
	return page[i : j+len("</table>")]
}

// ---------- REST

// readScheduleInput reads a schedule body; unknown keys are refused so a typo never saves silently.
func readScheduleInput(w http.ResponseWriter, r *http.Request) (engine.ScheduleInput, bool) {
	var in engine.ScheduleInput
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be a schedule object: "+err.Error())
		return in, false
	}
	return in, true
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.ListSchedules(r.Context(), c.actor)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.GetSchedule(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	in, ok := readScheduleInput(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.CreateSchedule(r.Context(), c.actor, in)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/schedules/"+out.ID)
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	in, ok := readScheduleInput(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.UpdateSchedule(r.Context(), c.actor, r.PathValue("id"), in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	if err := s.Engine.DeleteSchedule(r.Context(), c.actor, r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	id, err := s.Engine.RunScheduleNow(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": id})
}

func (s *Server) unsubscribeSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	if err := s.Engine.UnsubscribeSchedule(r.Context(), c.actor, r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) scheduleSends(w http.ResponseWriter, r *http.Request, c *caller) {
	out, err := s.Engine.ListScheduleSends(r.Context(), c.actor, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// previewSchedule answers the summary text src would give the caller now (§7): nothing is sent or stored.
func (s *Server) previewSchedule(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		Source engine.ScheduleSource `json:"source"`
		Format string                `json:"format"`
		Name   string                `json:"name"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", `body must be {"source": {...}, "format": "text"}`)
		return
	}
	if err := s.Engine.CheckSource(r.Context(), c.actor, body.Source); err != nil {
		fail(w, err)
		return
	}
	name := strings.TrimSpace(body.Name)
	if utf8.RuneCountInString(name) > engine.ScheduleMaxName {
		name = string([]rune(name)[:engine.ScheduleMaxName])
	}
	if name == "" {
		name = s.Engine.SourceLabel(r.Context(), c.actor.Org, body.Source)
	}
	out, err := s.RenderDelivery(r.Context(), c.actor, s.Engine.MemberLocale(r.Context(), c.actor.Org, c.actor.ID), name, body.Source, "text", s.Engine.Now(),
		map[string]any{"delivery": "preview"})
	if err != nil {
		fail(w, err)
		return
	}
	resp := map[string]any{"subject": out.Subject, "text": out.Text}
	if body.Format == "pdf" || body.Format == "xlsx" {
		for _, m := range s.Engine.SourceModels(body.Source) {
			if !s.Engine.CanExportAll(c.actor, m) {
				resp["warning"] = s.Engine.ExportRefusal(c.actor, m)
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// fieldHeaderIn is fieldHeader in the reader's language (contract 0125): the label's en:, else the translation files'.
func fieldHeaderIn(reg *meta.Registry, lang string, f *meta.Field) string {
	if t := reg.In(lang, f.Label); t != "" {
		return t
	}
	return f.Name
}

// langAttr is the html lang of a delivery page.
func langAttr(lang string) string {
	if lang == locale.EN {
		return "en"
	}
	return "id"
}
