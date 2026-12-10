package docprint

import (
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0135 beside the field types of 0111 and the many-to-many fields of 0115: a heading field prints as a
// section title with its label, a barcode field as its Code 128 or QR image (the 0111 helpers), a multilink as its
// names, comma separated; a password is never printable, in a block or a column.
func TestDesignFieldTypes(t *testing.T) {
	m := &meta.Model{Name: "item", Label: meta.Label{"id": "Barang"}, Fields: []*meta.Field{
		{Name: "name", Type: "data", Label: meta.Label{"id": "Nomor"}},
		{Name: "bagian_kode", Type: "heading", Label: meta.Label{"id": "Kode barang"}},
		{Name: "sku", Type: "barcode", Label: meta.Label{"id": "SKU"}},
		{Name: "tautan", Type: "barcode", Label: meta.Label{"id": "Tautan"}, Raw: map[string]any{"symbology": "qr"}},
		{Name: "tags", Type: "multilink", To: "tag", Label: meta.Label{"id": "Label"}},
		{Name: "catatan", Type: "richtext", Label: meta.Label{"id": "Catatan"}},
		{Name: "pin", Type: "password", Label: meta.Label{"id": "PIN"}},
		{Name: "rows", Type: "table", Of: "item_row"},
	}}
	row := &meta.Model{Name: "item_row", IsChild: true, Fields: []*meta.Field{{Name: "x", Type: "data"}, {Name: "pin", Type: "password"}}}
	look := func(n string) *meta.Model { return map[string]*meta.Model{"item": m, "item_row": row}[n] }
	env := DesignEnv{Model: m, Lookup: look}
	d := &Design{Version: 1, Blocks: []Block{
		{Type: "field", Field: "bagian_kode"},
		{Type: "field", Field: "bagian_kode", Label: strp("Identitas")},
		{Type: "field", Field: "sku"},
		{Type: "field", Field: "tautan"},
		{Type: "field", Field: "tags"},
		{Type: "field", Field: "catatan"},
	}}
	src, err := Generate(d, env)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<h3 class="rk-d-h">{{label "bagian_kode"}}</h3>`, `<h3 class="rk-d-h">{{"Identitas"}}</h3>`,
		`{{with barcode .Doc.sku}}<img class="rk-d-img" src="{{.}}" alt="" style="width:50mm">{{end}}`,
		`{{with qr .Doc.tautan}}<img class="rk-d-img" src="{{.}}" alt="" style="width:25mm">{{end}}`,
		`{{range $li, $lv := .Doc.tags}}{{if $li}}, {{end}}{{$lv}}{{end}}`, `{{richtext .Doc.catatan}}`} {
		if !strings.Contains(src, want) {
			t.Errorf("template lacks %q:\n%s", want, src)
		}
	}
	doc := map[string]any{"name": "BRG-1", "sku": "KOPI-250", "tautan": "https://contoh.id/b/1", "tags": []any{"Kopi", "Promo"}, "catatan": "<b>Tebal</b><script>x</script>"}
	out, err := Render(Input{Format: &meta.Print{Name: "f", Model: "item", Paper: "A4"}, Model: m, Doc: doc, Printed: time.Now(), Source: []byte(src)})
	if err != nil {
		t.Fatal(err)
	}
	page := string(out)
	for _, want := range []string{">Kode barang</h3>", ">Identitas</h3>", "Kopi, Promo", "<b>Tebal</b>"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Count(page, `src="data:image/png;base64,`) != 2 || strings.Contains(page, "<script>x") {
		t.Errorf("barcode images or richtext:\n%s", page)
	}
	// refused: a password in a block, a column or behind a format; a heading with a format
	for _, b := range []Block{{Type: "field", Field: "pin"}, {Type: "image", Source: "qr", Field: "pin"},
		{Type: "table", Field: "rows", Columns: []Column{{Field: "pin"}}}, {Type: "field", Field: "bagian_kode", Format: "upper"}} {
		if _, err := Generate(&Design{Version: 1, Blocks: []Block{b}}, env); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}
