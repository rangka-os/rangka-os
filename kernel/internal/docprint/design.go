package docprint

// The print format designer's design (contract 0135 §4): a list of blocks the kernel turns into a template. The design
// is kept in the template file itself, as a template comment above the markup generated from it, so the file stays an
// ordinary template that a person may edit by hand.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Design limits (contract 0135 Limits).
const (
	MaxDesignBlocks  = 100
	MaxDesignColumns = 12
	MaxDesignText    = 2000
	MaxDesignLabel   = 200
	MaxDesignUpload  = 300 << 10
	MaxTemplateBytes = 1 << 20
)

// designHead opens the design comment; designTail closes it.
const (
	designHead = "{{/* rangka:design 1\n"
	designTail = "\n*/}}\n"
)

// Design is a print format's layout as the designer edits it.
type Design struct {
	Version int     `json:"version"`
	Blocks  []Block `json:"blocks"`
}

// Block is one piece of the page. Which keys a block uses depends on its Type; the others must be empty.
type Block struct {
	Type       string   `json:"type"`
	Span       int      `json:"span,omitempty"`
	Align      string   `json:"align,omitempty"`
	Text       string   `json:"text,omitempty"`
	Level      int      `json:"level,omitempty"`
	Style      string   `json:"style,omitempty"`
	Field      string   `json:"field,omitempty"`
	Label      *string  `json:"label,omitempty"`
	Format     string   `json:"format,omitempty"`
	Columns    []Column `json:"columns,omitempty"`
	RowNumbers bool     `json:"row_numbers,omitempty"`
	Source     string   `json:"source,omitempty"`
	Data       string   `json:"data,omitempty"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
}

// Column is one column of a table block: a field of the child model.
type Column struct {
	Field  string  `json:"field"`
	Label  *string `json:"label,omitempty"`
	Format string  `json:"format,omitempty"`
	Align  string  `json:"align,omitempty"`
	Total  bool    `json:"total,omitempty"`
}

// DesignError is a design the generator refuses: Block is the block's index, Column the column's (-1 when the problem
// is not in a column, and Block -1 when it is the design as a whole).
type DesignError struct {
	Block, Column int
	Msg           string
}

func (e *DesignError) Error() string {
	switch {
	case e.Block < 0:
		return e.Msg
	case e.Column < 0:
		return fmt.Sprintf("blok %d: %s", e.Block+1, e.Msg)
	}
	return fmt.Sprintf("blok %d, kolom %d: %s", e.Block+1, e.Column+1, e.Msg)
}

// DesignEnv is what generation looks fields up in: the format's model and, by name, the models its link fields point
// at and its table fields hold.
type DesignEnv struct {
	Model  *meta.Model
	Lookup func(name string) *meta.Model
}

// ParseDesign decodes a design strictly: unknown keys are refused.
func ParseDesign(b []byte) (*Design, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var d Design
	if err := dec.Decode(&d); err != nil {
		return nil, &DesignError{Block: -1, Column: -1, Msg: "desain tidak terbaca: " + err.Error()}
	}
	if dec.More() {
		return nil, &DesignError{Block: -1, Column: -1, Msg: "desain tidak terbaca: ada teks setelah desain"}
	}
	return &d, nil
}

// ReadDesign returns the design stored at the top of a template, nil when the template has none. A design comment that
// does not decode is an error.
func ReadDesign(src string) (*Design, error) {
	if !strings.HasPrefix(src, designHead) {
		return nil, nil
	}
	end := strings.Index(src, designTail)
	if end < 0 {
		return nil, &DesignError{Block: -1, Column: -1, Msg: "komentar desain tidak ditutup"}
	}
	return ParseDesign([]byte(src[len(designHead):end]))
}

// Generated reports whether src is exactly the template its own design generates: false for a template without a
// design, one edited by hand, or one whose design no longer fits the model.
func Generated(src string, env DesignEnv) (*Design, bool, error) {
	d, err := ReadDesign(src)
	if err != nil || d == nil {
		return nil, false, err
	}
	out, err := Generate(d, env)
	if err != nil {
		return d, false, err
	}
	return d, out == src, nil
}

var (
	fieldName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	uploadURI = regexp.MustCompile(`^data:image/(png|jpeg);base64,([A-Za-z0-9+/]+={0,2})$`)
)

// unprintable are field types whose value cannot be printed as text.
var unprintable = map[string]bool{"table": true, "password": true, "heading": true, "json": true, "attach": true,
	"image": true, "signature": true, "geo": true}

var numericTypes = map[string]bool{"currency": true, "int": true, "float": true, "percent": true, "rating": true, "money": true}

// Generate validates the design against the model and returns the template text: the design comment, the designer's
// CSS as the "style" partial, then the blocks. Every text is a Go string literal action, so html/template escapes it.
func Generate(d *Design, env DesignEnv) (string, error) {
	if d == nil || env.Model == nil {
		return "", &DesignError{Block: -1, Column: -1, Msg: "desain dan model wajib ada"}
	}
	if d.Version != 1 {
		return "", &DesignError{Block: -1, Column: -1, Msg: "versi desain harus 1"}
	}
	if len(d.Blocks) > MaxDesignBlocks {
		return "", &DesignError{Block: -1, Column: -1, Msg: fmt.Sprintf("paling banyak %d blok", MaxDesignBlocks)}
	}
	g := &gen{env: env}
	var body strings.Builder
	var row []string
	used := 0
	flush := func() {
		if len(row) > 0 {
			body.WriteString("<div class=\"rk-d-row\">" + strings.Join(row, "") + "</div>\n")
		}
		row, used = nil, 0
	}
	for i := range d.Blocks {
		b := &d.Blocks[i]
		g.block = i
		html, err := g.render(b)
		if err != nil {
			return "", err
		}
		span := b.Span
		if span == 0 {
			span = 12
		}
		if span == 12 {
			flush()
			body.WriteString(html + "\n")
			continue
		}
		if used+span > 12 {
			flush()
		}
		row = append(row, html)
		used += span
	}
	flush()
	js, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	comment := strings.ReplaceAll(string(js), "*/", `*\/`)
	out := designHead + comment + designTail + `{{define "style"}}` + designCSS + "{{end}}\n<div class=\"rk-d\">\n" + body.String() + "</div>\n"
	if len(out) > MaxTemplateBytes {
		return "", &DesignError{Block: -1, Column: -1, Msg: "template hasil desain lebih dari 1 MB"}
	}
	return out, nil
}

// designCSS is the designer's own CSS: rows of blocks on a 12-column grid, labels, tables, text styles.
var designCSS = func() string {
	var b strings.Builder
	b.WriteString(`.rk-d-row{display:flex;align-items:flex-start}`)
	b.WriteString(`.rk-d-b{padding:0 3mm 2mm 0;min-width:0}`)
	b.WriteString(`.rk-d-row>.rk-d-b:last-child{padding-right:0}`)
	for s := 1; s <= 12; s++ {
		fmt.Fprintf(&b, ".rk-d-s%d{width:%s%%}", s, strconv.FormatFloat(float64(s)*100/12, 'f', 4, 64))
	}
	b.WriteString(`.rk-d-al{text-align:left}.rk-d-ac{text-align:center}.rk-d-ar{text-align:right}`)
	b.WriteString(`.rk-d-h{margin:0 0 2mm}.rk-d-l{color:#57534E;font-size:.9em}.rk-d-v{white-space:pre-line}`)
	b.WriteString(`.rk-d-p{margin:0;white-space:pre-line}.rk-d-muted{color:#57534E}.rk-d-small{font-size:.85em}`)
	b.WriteString(`.rk-d-bold{font-weight:600}.rk-d-large{font-size:1.25em}`)
	b.WriteString(`.rk-d-t{margin:1mm 0}.rk-d-t thead th{border-bottom:1px solid #1C1917}.rk-d-t tr{break-inside:avoid}`)
	b.WriteString(`.rk-d-t tfoot td{font-weight:600;border-top:1px solid #1C1917;border-bottom:0}.rk-d-t .rk-d-no{width:9mm}`)
	b.WriteString(`.rk-d-t th.rk-d-ar,.rk-d-t td.rk-d-ar{text-align:right;font-variant-numeric:tabular-nums}.rk-d-t .rk-d-ac{text-align:center}`)
	b.WriteString(`.rk-d-hr{border:0;border-top:1px solid #D6D3D1;margin:2mm 0}.rk-d-img{max-width:100%;height:auto}`)
	return b.String()
}()

type gen struct {
	env   DesignEnv
	block int
}

func (g *gen) fail(col int, format string, a ...any) error {
	return &DesignError{Block: g.block, Column: col, Msg: fmt.Sprintf(format, a...)}
}

// lit is text as a template action that prints it escaped; "" prints nothing.
func lit(s string) string {
	if s == "" {
		return ""
	}
	return "{{" + strconv.Quote(s) + "}}"
}

var alignClass = map[string]string{"": "rk-d-al", "left": "rk-d-al", "center": "rk-d-ac", "right": "rk-d-ar"}

// keys lists, per block type, the keys besides type, span and align it may set.
var blockKeys = map[string]map[string]bool{
	"letterhead":    {},
	"heading":       {"text": true, "level": true},
	"text":          {"text": true, "style": true},
	"field":         {"field": true, "label": true, "format": true},
	"table":         {"field": true, "columns": true, "row_numbers": true},
	"image":         {"source": true, "field": true, "data": true, "width": true},
	"bank_accounts": {},
	"signature":     {},
	"divider":       {},
	"spacer":        {"height": true},
}

// setKeys lists the keys a block sets besides type, span and align.
func setKeys(b *Block) []string {
	var out []string
	add := func(on bool, k string) {
		if on {
			out = append(out, k)
		}
	}
	add(b.Text != "", "text")
	add(b.Level != 0, "level")
	add(b.Style != "", "style")
	add(b.Field != "", "field")
	add(b.Label != nil, "label")
	add(b.Format != "", "format")
	add(b.Columns != nil, "columns")
	add(b.RowNumbers, "row_numbers")
	add(b.Source != "", "source")
	add(b.Data != "", "data")
	add(b.Width != 0, "width")
	add(b.Height != 0, "height")
	return out
}

func (g *gen) render(b *Block) (string, error) {
	allowed, ok := blockKeys[b.Type]
	if !ok {
		return "", g.fail(-1, "jenis blok %q tidak dikenal", b.Type)
	}
	for _, k := range setKeys(b) {
		if !allowed[k] {
			return "", g.fail(-1, "blok %s tidak memakai %s", b.Type, k)
		}
	}
	if b.Span < 0 || b.Span > 12 {
		return "", g.fail(-1, "lebar harus 1 sampai 12 kolom")
	}
	align, ok := alignClass[b.Align]
	if !ok {
		return "", g.fail(-1, "perataan harus left, center atau right")
	}
	span := b.Span
	if span == 0 {
		span = 12
	}
	open := fmt.Sprintf(`<div class="rk-d-b rk-d-s%d %s">`, span, align)
	inner, err := g.inner(b)
	if err != nil {
		return "", err
	}
	return open + inner + "</div>", nil
}

func (g *gen) inner(b *Block) (string, error) {
	switch b.Type {
	case "letterhead":
		return `{{template "letterhead" .}}`, nil
	case "bank_accounts":
		return `{{template "bank_accounts" .}}`, nil
	case "signature":
		return `{{template "signature" .}}`, nil
	case "divider":
		return `<hr class="rk-d-hr">`, nil
	case "spacer":
		h := b.Height
		if h == 0 {
			h = 5
		}
		if h < 1 || h > 100 {
			return "", g.fail(-1, "tinggi jarak harus 1 sampai 100 mm")
		}
		return fmt.Sprintf(`<div style="height:%dmm"></div>`, h), nil
	case "heading":
		lv := b.Level
		if lv == 0 {
			lv = 1
		}
		if lv < 1 || lv > 3 {
			return "", g.fail(-1, "tingkat judul harus 1 sampai 3")
		}
		if err := g.text(b.Text, MaxDesignLabel, true); err != nil {
			return "", err
		}
		return fmt.Sprintf(`<h%d class="rk-d-h">%s</h%d>`, lv, lit(b.Text), lv), nil
	case "text":
		cls := map[string]string{"": "", "normal": "", "muted": " rk-d-muted", "small": " rk-d-small", "bold": " rk-d-bold", "large": " rk-d-large"}
		c, ok := cls[b.Style]
		if !ok {
			return "", g.fail(-1, "gaya teks harus normal, muted, small, bold atau large")
		}
		if err := g.text(b.Text, MaxDesignText, true); err != nil {
			return "", err
		}
		return `<p class="rk-d-p` + c + `">` + lit(b.Text) + `</p>`, nil
	case "field":
		return g.fieldBlock(b)
	case "table":
		return g.tableBlock(b)
	case "image":
		return g.imageBlock(b)
	}
	return "", g.fail(-1, "jenis blok %q tidak dikenal", b.Type)
}

func (g *gen) text(s string, max int, required bool) error {
	if required && strings.TrimSpace(s) == "" {
		return g.fail(-1, "teks wajib diisi")
	}
	if n := len([]rune(s)); n > max {
		return g.fail(-1, "teks paling panjang %d karakter", max)
	}
	return nil
}

func (g *gen) label(col int, l *string) error {
	if l != nil && len([]rune(*l)) > MaxDesignLabel {
		return g.fail(col, "label paling panjang %d karakter", MaxDesignLabel)
	}
	return nil
}

// ref is a resolved field path: the field, the template expression of its value inside open … end, and the
// expression of a money field's currency.
type ref struct {
	f          *meta.Field
	value, cur string // e.g. ".Doc.total"; ".customer_name" inside {{with .Links.customer}}
	open, end  string
	top        bool // a declared field of the format's own model (the label and option helpers are bound to it)
}

// resolve finds a block's field: "<field>" of the model or "<link>.<field>" of the linked model.
func (g *gen) resolve(col int, path string) (*ref, error) {
	m := g.env.Model
	parts := strings.Split(path, ".")
	if len(parts) > 2 {
		return nil, g.fail(col, "kolom %q: paling dalam satu tautan (tautan.kolom)", path)
	}
	for _, p := range parts {
		if !fieldName.MatchString(p) {
			return nil, g.fail(col, "kolom %q bukan nama kolom", path)
		}
	}
	f, sys := fieldOf(m, parts[0])
	if f == nil {
		return nil, g.fail(col, "%s tidak punya kolom %s", m.Name, parts[0])
	}
	if len(parts) == 1 {
		if unprintable[f.Type] {
			return nil, g.fail(col, "kolom %s (%s) tidak bisa dicetak sebagai nilai", f.Name, f.Type)
		}
		return &ref{f: f, value: ".Doc." + f.Name, cur: currency(f, recExpr{m, ".Doc"}), top: !sys}, nil
	}
	if f.Type != "link" || f.To == "" {
		return nil, g.fail(col, "kolom %s bukan tautan", f.Name)
	}
	var lm *meta.Model
	if g.env.Lookup != nil {
		lm = g.env.Lookup(f.To)
	}
	if lm == nil {
		return nil, g.fail(col, "model %s dari tautan %s tidak ada", f.To, f.Name)
	}
	sf, _ := fieldOf(lm, parts[1])
	if sf == nil {
		return nil, g.fail(col, "%s tidak punya kolom %s", lm.Name, parts[1])
	}
	if unprintable[sf.Type] {
		return nil, g.fail(col, "kolom %s (%s) tidak bisa dicetak sebagai nilai", sf.Name, sf.Type)
	}
	return &ref{f: sf, value: "." + sf.Name, cur: currency(sf, recExpr{lm, ""}), open: "{{with .Links." + f.Name + "}}", end: "{{end}}"}, nil
}

// systemFields are the record columns every model has that a design may print (meta.SystemFields), with their words.
var systemFields = map[string]*meta.Field{
	"name":        {Name: "name", Type: "data", Label: meta.Label{"id": "Nomor"}},
	"status":      {Name: "status", Type: "data", Label: meta.Label{"id": "Status"}},
	"created_by":  {Name: "created_by", Type: "data", Label: meta.Label{"id": "Dibuat oleh"}},
	"created_at":  {Name: "created_at", Type: "datetime", Label: meta.Label{"id": "Dibuat"}},
	"modified_at": {Name: "modified_at", Type: "datetime", Label: meta.Label{"id": "Diubah"}},
}

// fieldOf is the model's field n, else the system column n; sys is true for a system column.
func fieldOf(m *meta.Model, n string) (f *meta.Field, sys bool) {
	if f := m.Field(n); f != nil {
		return f, false
	}
	if f := systemFields[n]; f != nil {
		return f, true
	}
	return nil, false
}

// formatFits lists the formats each kind of field takes, besides auto, text and upper (any field).
func formatFits(f *meta.Field, format string) bool {
	switch format {
	case "", "auto", "text", "upper":
		return true
	case "rupiah", "number", "terbilang":
		return numericTypes[f.Type]
	case "money":
		return f.Type == "money" || f.Type == "currency"
	case "date", "date_long":
		return f.Type == "date" || f.Type == "datetime"
	case "option":
		return f.Type == "select"
	case "check":
		return f.Type == "check"
	}
	return false
}

// resolveFormat turns auto into the field type's format.
func resolveFormat(f *meta.Field, format string) string {
	if format != "" && format != "auto" {
		return format
	}
	switch {
	case f.Type == "currency":
		return "rupiah"
	case f.Type == "money":
		return "money"
	case numericTypes[f.Type]:
		return "number"
	case f.Type == "date" || f.Type == "datetime":
		return "date"
	case f.Type == "select":
		return "option"
	case f.Type == "check":
		return "check"
	case f.Type == "richtext":
		return "richtext"
	case f.Type == "markdown":
		return "markdown"
	case f.Type == "barcode": // contract 0111 §8: the code drawn, Code 128 or QR by the field's symbology
		return "barcode"
	case f.Type == "multilink": // contract 0115: the linked records' names, comma separated
		return "list"
	}
	return "text"
}

var knownFormats = map[string]bool{"": true, "auto": true, "text": true, "rupiah": true, "money": true, "number": true,
	"date": true, "date_long": true, "terbilang": true, "upper": true, "option": true, "check": true}

// currency is the expression of a money field's currency code: its currency_field on the first of the records (each
// a model and its expression, "" for dot) that has that field; "" when none has it (the value prints as rupiah).
func currency(f *meta.Field, recs ...recExpr) string {
	cf := f.CurrencyField()
	if cf == "" {
		return ""
	}
	for _, r := range recs {
		if r.m != nil && r.m.Field(cf) != nil {
			return r.expr + "." + cf
		}
	}
	return ""
}

type recExpr = struct {
	m    *meta.Model
	expr string
}

// value is the template text printing x (the field's value expression) in format. cur is the currency expression of
// a money field ("" prints rupiah); top marks a field of the format's own model.
func value(f *meta.Field, format, x, cur string, top bool) string {
	switch format {
	case "rupiah":
		return "{{rupiah " + x + "}}"
	case "money":
		if cur != "" {
			return "{{money " + x + " (or " + cur + ` "IDR")}}`
		}
		return "{{rupiah " + x + "}}"
	case "number":
		return "{{number " + x + "}}"
	case "date":
		return "{{date " + x + "}}"
	case "date_long":
		return "{{date " + x + ` "long"}}`
	case "terbilang":
		return "{{terbilang " + x + "}}"
	case "upper":
		return "{{upper " + x + "}}"
	case "check":
		return "{{if " + x + `}}Ya{{else}}Tidak{{end}}`
	case "richtext":
		return "{{richtext " + x + "}}"
	case "markdown":
		return "{{markdown " + x + "}}"
	case "barcode":
		helper, w := "barcode", imageWidth["barcode"]
		if sym, _ := f.Raw["symbology"].(string); sym == "qr" {
			helper, w = "qr", imageWidth["qr"]
		}
		return "{{with " + helper + " " + x + `}}<img class="rk-d-img" src="{{.}}" alt="" style="width:` + strconv.Itoa(w) + `mm">{{end}}`
	case "list":
		return "{{range $li, $lv := " + x + "}}{{if $li}}, {{end}}{{$lv}}{{end}}"
	case "option":
		if top {
			return `{{option "` + f.Name + `" ` + x + "}}"
		}
		if len(f.Options) == 0 {
			return "{{" + x + "}}"
		}
		var b strings.Builder
		b.WriteString("{{with " + x + "}}")
		for i, o := range f.Options {
			kw := "{{if"
			if i > 0 {
				kw = "{{else if"
			}
			l := o.Label.Text()
			if l == "" {
				l = o.Value
			}
			b.WriteString(kw + " eq (print .) " + strconv.Quote(o.Value) + "}}" + lit(l))
		}
		b.WriteString("{{else}}{{.}}{{end}}{{end}}")
		return b.String()
	}
	return "{{" + x + "}}"
}

func fieldText(f *meta.Field) string {
	if t := f.Label.Text(); t != "" {
		return t
	}
	return f.Name
}

func (g *gen) fieldBlock(b *Block) (string, error) {
	if b.Field == "" {
		return "", g.fail(-1, "pilih kolom yang dicetak")
	}
	// a heading field (contract 0111) has no value: it prints as the section title the form shows, its label
	if f := g.env.Model.Field(b.Field); f != nil && f.Type == "heading" {
		if b.Format != "" && b.Format != "auto" {
			return "", g.fail(-1, "judul bagian %s tidak punya format", f.Name)
		}
		if err := g.label(-1, b.Label); err != nil {
			return "", err
		}
		label := `{{label "` + f.Name + `"}}`
		if b.Label != nil {
			label = lit(*b.Label)
		}
		return `<h3 class="rk-d-h">` + label + `</h3>`, nil
	}
	r, err := g.resolve(-1, b.Field)
	if err != nil {
		return "", err
	}
	if !knownFormats[b.Format] || !formatFits(r.f, b.Format) {
		return "", g.fail(-1, "format %q tidak cocok untuk kolom %s (%s)", b.Format, r.f.Name, r.f.Type)
	}
	if err := g.label(-1, b.Label); err != nil {
		return "", err
	}
	var label string
	switch {
	case b.Label != nil:
		label = lit(*b.Label)
	case r.top:
		label = `{{label "` + r.f.Name + `"}}`
	default:
		label = lit(fieldText(r.f))
	}
	out := ""
	if label != "" {
		out = `<div class="rk-d-l">` + label + `</div>`
	}
	return out + `<div class="rk-d-v">` + r.open + value(r.f, resolveFormat(r.f, b.Format), r.value, r.cur, r.top) + r.end + `</div>`, nil
}

func (g *gen) tableBlock(b *Block) (string, error) {
	m := g.env.Model
	if b.Field == "" || !fieldName.MatchString(b.Field) {
		return "", g.fail(-1, "pilih tabel yang dicetak")
	}
	f := m.Field(b.Field)
	if f == nil || f.Type != "table" || f.Of == "" {
		return "", g.fail(-1, "%s bukan tabel di %s", b.Field, m.Name)
	}
	var cm *meta.Model
	if g.env.Lookup != nil {
		cm = g.env.Lookup(f.Of)
	}
	if cm == nil {
		return "", g.fail(-1, "model baris %s tidak ada", f.Of)
	}
	if len(b.Columns) == 0 || len(b.Columns) > MaxDesignColumns {
		return "", g.fail(-1, "tabel butuh 1 sampai %d kolom", MaxDesignColumns)
	}
	var head, cells, foot strings.Builder
	head.WriteString("<thead><tr>")
	if b.RowNumbers {
		head.WriteString(`<th class="rk-d-no">No</th>`)
		cells.WriteString(`<td>{{sub $i -1}}</td>`)
		foot.WriteString(`<td></td>`)
	}
	anyTotal := false
	for ci, c := range b.Columns {
		if !fieldName.MatchString(c.Field) {
			return "", g.fail(ci, "kolom %q bukan nama kolom", c.Field)
		}
		cf, _ := fieldOf(cm, c.Field)
		if cf == nil {
			return "", g.fail(ci, "%s tidak punya kolom %s", cm.Name, c.Field)
		}
		if unprintable[cf.Type] {
			return "", g.fail(ci, "kolom %s (%s) tidak bisa dicetak sebagai nilai", cf.Name, cf.Type)
		}
		if !knownFormats[c.Format] || !formatFits(cf, c.Format) {
			return "", g.fail(ci, "format %q tidak cocok untuk kolom %s (%s)", c.Format, cf.Name, cf.Type)
		}
		if err := g.label(ci, c.Label); err != nil {
			return "", err
		}
		format := resolveFormat(cf, c.Format)
		al := c.Align
		if al == "" && (format == "rupiah" || format == "money" || format == "number") {
			al = "right"
		}
		cls, ok := alignClass[al]
		if !ok {
			return "", g.fail(ci, "perataan harus left, center atau right")
		}
		if c.Total && !numericTypes[cf.Type] {
			return "", g.fail(ci, "total hanya untuk kolom angka")
		}
		label := fieldText(cf)
		if c.Label != nil {
			label = *c.Label
		}
		head.WriteString(`<th class="` + cls + `">` + lit(label) + `</th>`)
		cur := currency(cf, recExpr{cm, "$r"}, recExpr{m, "$.Doc"}) // a row's currency, else its document's
		cells.WriteString(`<td class="` + cls + `">` + value(cf, format, "$r."+cf.Name, cur, false) + `</td>`)
		switch {
		case c.Total:
			anyTotal = true
			sum := `(sum .Doc.` + f.Name + ` "` + cf.Name + `")`
			tf, tcur := format, currency(cf, recExpr{m, ".Doc"})
			if tf != "rupiah" && tf != "money" || tf == "money" && tcur == "" {
				tf = "number" // a plain number, or money whose currency lives on each row: the plain sum
			}
			foot.WriteString(`<td class="` + cls + `">` + value(cf, tf, sum, tcur, false) + `</td>`)
		case ci == 0 && !b.RowNumbers:
			foot.WriteString(`<td>Total</td>`)
		default:
			foot.WriteString(`<td></td>`)
		}
	}
	head.WriteString("</tr></thead>")
	out := `<table class="rk-d-t">` + head.String() + `<tbody>{{range $i, $r := .Doc.` + f.Name + `}}<tr>` + cells.String() + `</tr>{{end}}</tbody>`
	if anyTotal {
		ft := foot.String()
		if b.RowNumbers {
			ft = strings.Replace(ft, "<td></td>", "<td>Total</td>", 1)
		}
		out += "<tfoot><tr>" + ft + "</tr></tfoot>"
	}
	return out + "</table>", nil
}

var imageWidth = map[string]int{"logo": 30, "upload": 40, "qr": 25, "barcode": 50}

func (g *gen) imageBlock(b *Block) (string, error) {
	w, ok := imageWidth[b.Source]
	if !ok {
		return "", g.fail(-1, "sumber gambar harus logo, upload, qr atau barcode")
	}
	if b.Width != 0 {
		w = b.Width
	}
	if w < 5 || w > 190 {
		return "", g.fail(-1, "lebar gambar harus 5 sampai 190 mm")
	}
	if (b.Source == "qr" || b.Source == "barcode") != (b.Field != "") {
		return "", g.fail(-1, "kolom hanya dan wajib untuk gambar qr atau barcode")
	}
	if (b.Source == "upload") != (b.Data != "") {
		return "", g.fail(-1, "data hanya dan wajib untuk gambar upload")
	}
	attrs := fmt.Sprintf(` alt="" style="width:%dmm">`, w)
	switch b.Source {
	case "logo":
		return `{{with .Letterhead.logo_src}}<img class="rk-d-img" src="{{.}}"` + attrs + `{{end}}`, nil
	case "upload":
		if err := checkUpload(b.Data); err != nil {
			return "", g.fail(-1, "%s", err.Error())
		}
		// static template text: the URI holds only base64 characters, checked above
		return `<img class="rk-d-img" src="` + b.Data + `"` + attrs, nil
	}
	r, err := g.resolve(-1, b.Field)
	if err != nil {
		return "", err
	}
	return r.open + "{{with " + b.Source + " " + r.value + `}}<img class="rk-d-img" src="{{.}}"` + attrs + "{{end}}" + r.end, nil
}

// checkUpload accepts a PNG or JPEG data: URI of at most MaxDesignUpload bytes whose content starts with the format's
// signature.
func checkUpload(uri string) error {
	if len(uri) > MaxDesignUpload {
		return fmt.Errorf("gambar paling besar %d KB", MaxDesignUpload>>10)
	}
	m := uploadURI.FindStringSubmatch(uri)
	if m == nil {
		return fmt.Errorf("gambar harus PNG atau JPEG (data:image/png;base64,…)")
	}
	raw, err := base64.StdEncoding.DecodeString(m[2])
	if err != nil {
		return fmt.Errorf("gambar tidak terbaca: %v", err)
	}
	png := []byte("\x89PNG\r\n\x1a\n")
	jpg := []byte{0xFF, 0xD8, 0xFF}
	if (m[1] == "png" && !bytes.HasPrefix(raw, png)) || (m[1] == "jpeg" && !bytes.HasPrefix(raw, jpg)) {
		return fmt.Errorf("isi gambar bukan %s", strings.ToUpper(m[1]))
	}
	return nil
}
