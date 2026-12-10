package docprint

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// designModels are a sales invoice with money, a customer link and item rows.
func designModels() (*meta.Model, func(string) *meta.Model) {
	inv := &meta.Model{Name: "sales_invoice", Label: meta.Label{"id": "Faktur"}, Fields: []*meta.Field{
		{Name: "name", Type: "data", Label: meta.Label{"id": "Nomor"}},
		{Name: "customer", Type: "link", To: "customer", Label: meta.Label{"id": "Pelanggan"}},
		{Name: "posting_date", Type: "date", Label: meta.Label{"id": "Tanggal"}},
		{Name: "status", Type: "select", Label: meta.Label{"id": "Status"}, Options: []meta.Option{{Value: "paid", Label: meta.Label{"id": "Lunas"}}}},
		{Name: "grand_total", Type: "currency", Label: meta.Label{"id": "Total"}},
		{Name: "currency", Type: "data"},
		{Name: "lunas", Type: "check", Label: meta.Label{"id": "Sudah lunas"}},
		{Name: "secret", Type: "password"},
		{Name: "items", Type: "table", Of: "sales_invoice_item", Label: meta.Label{"id": "Barang"}},
	}}
	item := &meta.Model{Name: "sales_invoice_item", IsChild: true, Fields: []*meta.Field{
		{Name: "item", Type: "data", Label: meta.Label{"id": "Barang"}},
		{Name: "qty", Type: "int", Label: meta.Label{"id": "Qty"}},
		{Name: "unit", Type: "select", Label: meta.Label{"id": "Satuan"}, Options: []meta.Option{{Value: "pcs", Label: meta.Label{"id": "Buah"}}}},
		{Name: "amount", Type: "money", Label: meta.Label{"id": "Jumlah"}, Raw: map[string]any{"currency_field": "currency"}},
	}}
	cust := &meta.Model{Name: "customer", Fields: []*meta.Field{
		{Name: "customer_name", Type: "data", Label: meta.Label{"id": "Nama pelanggan"}},
		{Name: "credit", Type: "currency"},
	}}
	models := map[string]*meta.Model{"sales_invoice": inv, "sales_invoice_item": item, "customer": cust}
	return inv, func(n string) *meta.Model { return models[n] }
}

func strp(s string) *string { return &s }

func sampleDesign() *Design {
	return &Design{Version: 1, Blocks: []Block{
		{Type: "letterhead"},
		{Type: "heading", Text: "Faktur"},
		{Type: "field", Field: "name", Span: 6},
		{Type: "field", Field: "customer.customer_name", Span: 6, Align: "right"},
		{Type: "field", Field: "posting_date", Span: 4, Format: "date_long"},
		{Type: "field", Field: "status", Span: 4},
		{Type: "field", Field: "grand_total", Span: 4, Label: strp("Total tagihan")},
		{Type: "table", Field: "items", RowNumbers: true, Columns: []Column{
			{Field: "item"}, {Field: "qty", Total: true}, {Field: "unit"}, {Field: "amount", Total: true},
		}},
		{Type: "field", Field: "grand_total", Format: "terbilang", Label: strp("")},
		{Type: "text", Text: "Terima kasih\natas kepercayaan Anda", Style: "muted"},
		{Type: "image", Source: "qr", Field: "name"},
		{Type: "divider"}, {Type: "spacer", Height: 8},
		{Type: "bank_accounts", Span: 6}, {Type: "signature", Span: 6},
	}}
}

func TestGenerateAndRender(t *testing.T) {
	m, look := designModels()
	src, err := Generate(sampleDesign(), DesignEnv{Model: m, Lookup: look})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`{{template "letterhead" .}}`,
		`<h1 class="rk-d-h">{{"Faktur"}}</h1>`,
		`<div class="rk-d-row"><div class="rk-d-b rk-d-s6 rk-d-al"><div class="rk-d-l">{{label "name"}}</div><div class="rk-d-v">{{.Doc.name}}</div></div>`,
		`{{with .Links.customer}}{{.customer_name}}{{end}}`,
		`<div class="rk-d-l">{{"Nama pelanggan"}}</div>`,
		`{{date .Doc.posting_date "long"}}`,
		`{{option "status" .Doc.status}}`,
		`<div class="rk-d-l">{{"Total tagihan"}}</div><div class="rk-d-v">{{rupiah .Doc.grand_total}}</div>`,
		`{{range $i, $r := .Doc.items}}<tr><td>{{sub $i -1}}</td>`,
		`{{money $r.amount (or $.Doc.currency "IDR")}}`, // the row has no currency field: the document's
		`{{with $r.unit}}{{if eq (print .) "pcs"}}{{"Buah"}}{{else}}{{.}}{{end}}{{end}}`,
		`<tfoot><tr><td>Total</td><td></td><td class="rk-d-ar">{{number (sum .Doc.items "qty")}}</td><td></td><td class="rk-d-ar">{{money (sum .Doc.items "amount") (or .Doc.currency "IDR")}}</td></tr></tfoot>`,
		`<div class="rk-d-v">{{terbilang .Doc.grand_total}}</div>`,
		`<p class="rk-d-p rk-d-muted">{{"Terima kasih\natas kepercayaan Anda"}}</p>`,
		`{{with qr .Doc.name}}<img class="rk-d-img" src="{{.}}" alt="" style="width:25mm">{{end}}`,
		`<div style="height:8mm"></div>`,
		`<div class="rk-d-row"><div class="rk-d-b rk-d-s6 rk-d-al">{{template "bank_accounts" .}}</div><div class="rk-d-b rk-d-s6 rk-d-al">{{template "signature" .}}</div></div>`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("template lacks %s", want)
		}
	}
	if strings.Contains(src, `terbilang .Doc.grand_total}}</div>`) && strings.Contains(src, `<div class="rk-d-l"></div>`) {
		t.Error("an empty label still prints its div")
	}
	// spans 4+4+4 make one row; a span-12 block stands alone
	if !strings.Contains(src, `<div class="rk-d-row"><div class="rk-d-b rk-d-s4 rk-d-al"><div class="rk-d-l">{{label "posting_date"}}`) {
		t.Error("three span-4 blocks are not one row")
	}

	doc := map[string]any{"name": "INV-1", "customer": "C-1", "posting_date": "2026-12-01", "status": "paid", "grand_total": 1250000, "currency": "IDR",
		"items": []any{map[string]any{"item": "Kopi", "qty": 2, "unit": "pcs", "amount": "1000000"}, map[string]any{"item": "Gula", "qty": 3, "amount": "250000"}}}
	in := Input{Format: &meta.Print{Name: "f", Model: "sales_invoice", Paper: "58mm"}, Model: m, Doc: doc,
		Links: map[string]map[string]any{"customer": {"customer_name": "Toko <Maju>"}}, Children: map[string]*meta.Model{"sales_invoice_item": look("sales_invoice_item")},
		Letterhead: map[string]any{"legal_name": "PT Contoh"}, Printed: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), Source: []byte(src)}
	out, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	page := string(out)
	for _, want := range []string{"Toko &lt;Maju&gt;", "1 Desember 2026", "Lunas", "Rp 1.250.000", "Buah", "satu juta dua ratus lima puluh ribu rupiah",
		"Terima kasih\natas kepercayaan Anda", "data:image/png;base64,", "@page{size:58mm auto;margin:3mm}", `class="print-58mm"`, "body.print-58mm{font-size:7pt}",
		">5<", "Rp 1.250.000</td></tr></tfoot>"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "rangka:design") {
		t.Error("the design comment reached the page")
	}
}

func TestDesignRoundTrip(t *testing.T) {
	m, look := designModels()
	env := DesignEnv{Model: m, Lookup: look}
	d := sampleDesign()
	d.Blocks = append(d.Blocks, Block{Type: "text", Text: "ends a comment */}} here"})
	src, err := Generate(d, env)
	if err != nil {
		t.Fatal(err)
	}
	got, generated, err := Generated(src, env)
	if err != nil || !generated || got == nil || len(got.Blocks) != len(d.Blocks) || got.Blocks[len(got.Blocks)-1].Text != "ends a comment */}} here" {
		t.Fatalf("round trip: generated %v err %v design %+v", generated, err, got)
	}
	if err := Check(src); err != nil {
		t.Fatalf("generated template does not parse: %v", err)
	}
	// a hand edit anywhere makes it manual, and keeps the design readable
	edited := strings.Replace(src, "<hr class=\"rk-d-hr\">", "<hr>", 1)
	if got, generated, err := Generated(edited, env); err != nil || generated || got == nil {
		t.Fatalf("edited: generated %v err %v", generated, err)
	}
	// a template without a design, and one whose design no longer fits the model
	if got, generated, err := Generated("<h1>{{.Doc.name}}</h1>", env); got != nil || generated || err != nil {
		t.Fatalf("plain template: %v %v %v", got, generated, err)
	}
	m2 := &meta.Model{Name: "sales_invoice", Fields: []*meta.Field{{Name: "name", Type: "data"}}}
	if _, generated, err := Generated(src, DesignEnv{Model: m2, Lookup: look}); generated || err == nil {
		t.Fatalf("stale design: generated %v err %v", generated, err)
	}
	if _, err := ReadDesign(designHead + "{\"version\":1,\"blocks\":[],\"extra\":1}" + designTail); err == nil {
		t.Fatal("unknown key accepted")
	}
	if _, err := ReadDesign(designHead + "{}"); err == nil {
		t.Fatal("unclosed comment accepted")
	}
}

func TestDesignEscapesText(t *testing.T) {
	m, look := designModels()
	d := &Design{Version: 1, Blocks: []Block{
		{Type: "heading", Text: `<script>alert(1)</script>`},
		{Type: "text", Text: `{{.Org}} "quoted" </p><img src=x onerror=alert(1)>`},
		{Type: "field", Field: "name", Label: strp(`{{template "x"}}<b>`)},
	}}
	src, err := Generate(d, DesignEnv{Model: m, Lookup: look})
	if err != nil {
		t.Fatal(err)
	}
	out, err := Render(Input{Format: &meta.Print{Name: "f", Model: "sales_invoice"}, Model: m, Doc: map[string]any{"name": "INV-1"}, Source: []byte(src)})
	if err != nil {
		t.Fatal(err)
	}
	page := string(out)
	for _, bad := range []string{"<script>", "<img src=x", "<b>"} {
		if strings.Contains(page, bad) {
			t.Errorf("page holds raw %q", bad)
		}
	}
	for _, want := range []string{"&lt;script&gt;alert(1)&lt;/script&gt;", "{{.Org}} &#34;quoted&#34; &lt;/p&gt;&lt;img src=x onerror=alert(1)&gt;", "{{template &#34;x&#34;}}&lt;b&gt;"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks escaped %q", want)
		}
	}
}

func TestDesignRefused(t *testing.T) {
	m, look := designModels()
	env := DesignEnv{Model: m, Lookup: look}
	png := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest"))
	fakePNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("GIF89a"))
	for _, c := range []struct {
		b         Block
		col, want string
	}{
		{Block{Type: "script"}, "", "tidak dikenal"},
		{Block{Type: "heading"}, "", "teks wajib"},
		{Block{Type: "heading", Text: "x", Field: "name"}, "", "tidak memakai field"},
		{Block{Type: "text", Text: strings.Repeat("a", MaxDesignText+1)}, "", "paling panjang"},
		{Block{Type: "text", Text: "x", Style: "red"}, "", "gaya teks"},
		{Block{Type: "field", Field: "nope"}, "", "tidak punya kolom nope"},
		{Block{Type: "field", Field: "Name"}, "", "bukan nama kolom"},
		{Block{Type: "field", Field: "secret"}, "", "tidak bisa dicetak"},
		{Block{Type: "field", Field: "items"}, "", "tidak bisa dicetak"},
		{Block{Type: "field", Field: "name.x"}, "", "bukan tautan"},
		{Block{Type: "field", Field: "customer.nope"}, "", "tidak punya kolom nope"},
		{Block{Type: "field", Field: "customer.customer_name.x"}, "", "paling dalam"},
		{Block{Type: "field", Field: "posting_date", Format: "rupiah"}, "", "tidak cocok"},
		{Block{Type: "field", Field: "name", Format: "html"}, "", "tidak cocok"},
		{Block{Type: "field", Field: "name", Span: 13}, "", "1 sampai 12"},
		{Block{Type: "field", Field: "name", Align: "justify"}, "", "perataan"},
		{Block{Type: "table", Field: "name", Columns: []Column{{Field: "item"}}}, "", "bukan tabel"},
		{Block{Type: "table", Field: "items"}, "", "1 sampai 12 kolom"},
		{Block{Type: "table", Field: "items", Columns: []Column{{Field: "item"}, {Field: "nope"}}}, "1", "tidak punya kolom"},
		{Block{Type: "table", Field: "items", Columns: []Column{{Field: "item", Total: true}}}, "0", "total hanya"},
		{Block{Type: "table", Field: "items", Columns: []Column{{Field: "item", Label: strp(strings.Repeat("a", MaxDesignLabel+1))}}}, "0", "label paling"},
		{Block{Type: "image", Source: "file"}, "", "sumber gambar"},
		{Block{Type: "image", Source: "qr"}, "", "wajib untuk gambar qr"},
		{Block{Type: "image", Source: "logo", Width: 300}, "", "5 sampai 190"},
		{Block{Type: "image", Source: "upload", Data: "data:image/svg+xml;base64,PHN2Zz4="}, "", "PNG atau JPEG"},
		{Block{Type: "image", Source: "upload", Data: `data:image/png;base64,AAAA" onerror="x`}, "", "PNG atau JPEG"},
		{Block{Type: "image", Source: "upload", Data: fakePNG}, "", "bukan PNG"},
		{Block{Type: "image", Source: "upload", Data: "data:image/png;base64," + strings.Repeat("A", MaxDesignUpload)}, "", "paling besar"},
		{Block{Type: "spacer", Height: 101}, "", "1 sampai 100"},
		{Block{Type: "heading", Text: "x", Level: 4}, "", "1 sampai 3"},
	} {
		_, err := Generate(&Design{Version: 1, Blocks: []Block{{Type: "divider"}, c.b}}, env)
		var de *DesignError
		if !errors.As(err, &de) || de.Block != 1 || !strings.Contains(de.Msg, c.want) {
			t.Errorf("%+v: %v, want block 2 %q", c.b, err, c.want)
			continue
		}
		if c.col != "" && (de.Column < 0 || string(rune('0'+de.Column)) != c.col) {
			t.Errorf("%+v: column %d, want %s", c.b, de.Column, c.col)
		}
	}
	if _, err := Generate(&Design{Version: 2}, env); err == nil {
		t.Error("version 2 accepted")
	}
	if _, err := Generate(&Design{Version: 1, Blocks: make([]Block, MaxDesignBlocks+1)}, env); err == nil {
		t.Error("too many blocks accepted")
	}
	src, err := Generate(&Design{Version: 1, Blocks: []Block{{Type: "image", Source: "upload", Data: png, Width: 20}}}, env)
	if err != nil || !strings.Contains(src, `<img class="rk-d-img" src="`+png+`" alt="" style="width:20mm">`) {
		t.Fatalf("upload: %v\n%s", err, src)
	}
	out, err := Render(Input{Format: &meta.Print{Name: "f", Model: "sales_invoice"}, Model: m, Doc: map[string]any{}, Source: []byte(src)})
	if err != nil || !strings.Contains(string(out), `src="`+png+`"`) {
		t.Fatalf("upload render: %v", err)
	}
}

func TestRangeOverNumberRefused(t *testing.T) {
	for _, src := range []string{`{{range 100000000}}x{{end}}`, `{{range (5)}}{{end}}`, `{{$n := 9}}{{range $n}}{{end}}`,
		`{{define "x"}}{{range 3}}{{end}}{{end}}`, `{{if .Doc}}{{else}}{{with .Doc}}{{range 2}}{{end}}{{end}}{{end}}`} {
		if err := Check(src); err == nil || !strings.Contains(err.Error(), "range over a number") {
			t.Errorf("%s: %v", src, err)
		}
		m, _ := designModels()
		if _, err := Render(Input{Format: &meta.Print{Name: "f", Model: "sales_invoice"}, Model: m, Doc: map[string]any{}, Source: []byte(src)}); err == nil {
			t.Errorf("Render ran %s", src)
		}
	}
	for _, src := range []string{`{{range $i, $r := .Doc.items}}{{sub $i -1}}{{end}}`, `{{$n := 9}}{{number $n}}`, `{{range .Related.x}}{{end}}`} {
		if err := Check(src); err != nil {
			t.Errorf("%s refused: %v", src, err)
		}
	}
}
