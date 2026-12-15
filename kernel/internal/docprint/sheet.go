package docprint

import (
	"bytes"
	"fmt"
	"html/template"
	"time"
)

// Sheet is a list, a pivot or a report printed as one table (contract 0148): the org's letterhead, the title, what
// chose the rows, the table and its totals line. Cells are text already formatted for reading (Rp 1.250.000).
type Sheet struct {
	Title string
	// Filters are what chose the rows, as label and value ("Status", "Lunas"); printed under the title.
	Filters [][2]string
	// Notes are lines under the filters: the date of a pivot, a cut, the number of rows.
	Notes []string
	Head  [][]string
	Body  [][]string
	// Foot is the totals line, printed once after the last row (not on every page); nil when there is none.
	Foot    []string
	Numeric []bool // the columns whose cells are right-aligned numbers
	// Letterhead is Registry.Letterhead of the caller's org (logo = abs path); nil prints none.
	Letterhead map[string]any
	Printed    time.Time // already in the org time zone
	Portrait   bool      // A4 portrait; the default is A4 landscape, a list's columns need the width
}

// sheetCSS: the table on top of baseCSS. thead repeats on every page (the acceptance of 0148), tfoot is a plain row
// group so the grand total prints once after the last row instead of at the foot of every page, a row never splits.
const sheetCSS = `.print-sheet h1{font-size:14pt;margin:0 0 1.5mm}` +
	`.sheet-filters{display:flex;flex-wrap:wrap;gap:0.5mm 5mm;margin:0 0 1.5mm;padding:0}` +
	`.sheet-filters div{display:flex;gap:1.5mm}.sheet-filters dt{color:#57534E}.sheet-filters dd{margin:0;font-weight:600}` +
	`.sheet-notes{margin:0 0 3mm;color:#57534E}` +
	`table.sheet{font-size:8.5pt}table.sheet th,table.sheet td{padding:1mm 1.5mm;border:1px solid #D6D3D1}` +
	`table.sheet thead th{background:#F5F5F4}` +
	`thead{display:table-header-group}tfoot{display:table-row-group}tfoot td{font-weight:600;background:#FAFAF9}` +
	`tr{break-inside:avoid;page-break-inside:avoid}` +
	`.sheet-printed{margin-top:3mm;color:#57534E;font-size:8pt}`

const sheetBody = `{{template "letterhead" .}}` +
	`<h1>{{.Title}}</h1>` +
	`{{with .Filters}}<dl class="sheet-filters">{{range .}}<div><dt>{{index . 0}}</dt><dd>{{index . 1}}</dd></div>{{end}}</dl>{{end}}` +
	`{{with .Notes}}<p class="sheet-notes">{{range $i, $n := .}}{{if $i}} · {{end}}{{$n}}{{end}}</p>{{end}}` +
	`<table class="sheet"><thead>{{range .Head}}<tr>{{range $i, $c := .}}<th scope="col"{{if num $i}} class="num"{{end}}>{{$c}}</th>{{end}}</tr>{{end}}</thead>` +
	`<tbody>{{range .Body}}<tr>{{range $i, $c := .}}<td{{if num $i}} class="num"{{end}}>{{$c}}</td>{{end}}</tr>{{end}}</tbody>` +
	`{{with .Foot}}<tfoot><tr>{{range $i, $c := .}}<td{{if num $i}} class="num"{{end}}>{{$c}}</td>{{end}}</tr></tfoot>{{end}}` +
	`</table>` +
	`<p class="sheet-printed">Dicetak {{.Printed}}</p>`

// SheetPage renders s as a printable HTML page (the PDF's source), with the CSP of every printed page.
func SheetPage(s Sheet) ([]byte, error) {
	letterhead, err := withLogo(s.Letterhead)
	if err != nil {
		return nil, fmt.Errorf("sheet: %w", err)
	}
	page := "@page{size:A4 landscape;margin:10mm}"
	if s.Portrait {
		page = "@page{size:A4;margin:12mm}"
	}
	funcs := template.FuncMap{"num": func(i int) bool { return i < len(s.Numeric) && s.Numeric[i] }}
	t := template.New("page").Funcs(funcs)
	shellSrc := "<!doctype html>\n<html lang=\"id\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta http-equiv=\"Content-Security-Policy\" content=\"" + CSP + "\">\n<title>{{.Title}}</title>\n" +
		"<style>" + page + baseCSS + sheetCSS + "</style>\n</head>\n" +
		"<body class=\"print-sheet\">\n{{template \"" + bodyName + "\" .}}\n</body>\n</html>\n"
	if _, err := t.Parse(shellSrc); err != nil {
		return nil, err
	}
	if _, err := t.New("partials").Parse(partials); err != nil {
		return nil, err
	}
	if _, err := t.New(bodyName).Parse(sheetBody); err != nil {
		return nil, err
	}
	var lh any // nothing to head the page with: no letterhead block at all
	if name, _ := letterhead["legal_name"].(string); name != "" || letterhead["logo_src"] != nil {
		lh = letterhead
	}
	printed := ""
	if !s.Printed.IsZero() {
		printed = Date(s.Printed) + " " + s.Printed.Format("15.04")
	}
	data := map[string]any{"Title": s.Title, "Filters": s.Filters, "Notes": s.Notes, "Head": s.Head, "Body": s.Body,
		"Foot": s.Foot, "Letterhead": lh, "Printed": printed}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "page", data); err != nil {
		return nil, fmt.Errorf("sheet: %w", err)
	}
	return buf.Bytes(), nil
}
