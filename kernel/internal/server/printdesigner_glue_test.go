package server

import (
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0135 beside waves 1-8: a field block prints the label an overlay gave the field (0126) in the business's
// words even for a person who reads English (0125: prints keep the business's language), a password field is refused
// (0111), and a preview of a sensitive model's record is an access entry of the person who previews (0123) while it
// writes no record.print.
func TestPrintDesignerAcrossFeatures(t *testing.T) {
	e := printEnv(t, func(apps, site string) {
		writeFile(t, filepath.Join(site, "custom", "sales_invoice.rk"), "model: sales_invoice\nsensitive: true\noverrides:\n  customer: {label: {id: Pembeli, en: Buyer}}\n")
		writeFile(t, filepath.Join(site, "custom", "customer.rk"), "model: customer\nfields:\n  - {name: x_pin, type: password, label: {id: PIN portal}}\n")
	})
	name := e.submittedInvoice("CUST-0012")
	owner := "ceo@saga.co.id"
	e.must(200, "PUT", "/api/v1/me/locale", map[string]any{"language": "en"})
	design := map[string]any{"version": 1, "blocks": []any{
		map[string]any{"type": "field", "field": "customer"},
		map[string]any{"type": "field", "field": "grand_total"},
	}}
	r := e.must(200, "POST", "/api/v1/print-designer/render", map[string]any{"model": "sales_invoice", "record": name, "format": "sales_invoice", "design": design}).JSON
	page := r["html"].(string)
	if !strings.Contains(page, ">Pembeli</div>") || strings.Contains(page, "Buyer") || strings.Contains(page, ">Pelanggan</div>") {
		t.Fatalf("the overridden label in the business's words:\n%s", page)
	}
	// the preview is an access entry (sensitive), not a print
	x := accessOf(e, "access.view", owner)
	if len(x) != 1 || x[0]["target"] != "sales_invoice/"+name || get(x[0], "data", "what") != "print_preview" {
		t.Fatalf("access entries: %v", x)
	}
	if n := dbOne(e, "select count(*) from rk_audit where kind = 'record.print'"); n != int64(0) {
		t.Fatalf("record.print entries: %v", n)
	}
	// a password is never printable: not in a block, not behind a link, not as a QR code
	for _, b := range []map[string]any{{"type": "field", "field": "customer.x_pin"}, {"type": "image", "source": "qr", "field": "customer.x_pin"}} {
		res := e.do("POST", "/api/v1/print-designer/render", map[string]any{"model": "sales_invoice", "record": name, "design": map[string]any{"version": 1, "blocks": []any{b}}})
		if res.Status != 422 || errCode(res) != "bad_design" {
			t.Fatalf("%v: %d %s", b, res.Status, res.Body)
		}
	}
}
