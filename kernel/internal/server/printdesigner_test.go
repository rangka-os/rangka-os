package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// designerDesign lays out the sales invoice with every kind of block the designer offers that the catalogue can fill.
func designerDesign() map[string]any {
	return map[string]any{"version": 1, "blocks": []any{
		map[string]any{"type": "letterhead"},
		map[string]any{"type": "heading", "text": "Faktur <b>baru</b>"},
		map[string]any{"type": "field", "field": "name", "span": 6},
		map[string]any{"type": "field", "field": "customer.customer_name", "span": 6, "align": "right"},
		map[string]any{"type": "table", "field": "items", "row_numbers": true, "columns": []any{
			map[string]any{"field": "item"}, map[string]any{"field": "qty", "total": true}, map[string]any{"field": "amount", "total": true}}},
		map[string]any{"type": "field", "field": "grand_total"},
		map[string]any{"type": "text", "text": "Terima kasih", "style": "muted"},
		map[string]any{"type": "image", "source": "qr", "field": "name"},
		map[string]any{"type": "signature"},
	}}
}

// Contract 0135: open a module's format in the designer, preview a design with a real record, save it as a site
// override through a change set, and the printed page is byte for byte the preview (the round trip), in the change
// set's preview and after apply; then a hand edit makes it manual, and revert removes the override.
func TestPrintDesignerRoundTrip(t *testing.T) {
	e := printEnv(t)
	name := e.submittedInvoice("CUST-0012")
	cust := e.must(200, "GET", "/api/v1/r/customer/CUST-0012", nil).JSON["customer_name"].(string)

	d := e.must(200, "GET", "/api/v1/print-designer/sales_invoice", nil).JSON
	if d["unit"] != "sales" || d["site"] != false || d["manual"] != true || d["design"] != nil || d["model"] != "sales_invoice" ||
		get(d, "files", "rk") != nil || get(d, "files", "html") != nil || !strings.Contains(d["template"].(string), "Faktur") || get(d, "raw", "default") != true {
		t.Fatalf("unit format: %v", d)
	}
	e.must(404, "GET", "/api/v1/print-designer/nope", nil)

	r := e.must(200, "POST", "/api/v1/print-designer/render", map[string]any{"model": "sales_invoice", "record": name, "format": "sales_invoice",
		"paper": "58mm", "design": designerDesign()}).JSON
	tpl, page := r["template"].(string), r["html"].(string)
	if r["record"] != name || r["sample"] != false || !strings.HasPrefix(tpl, "{{/* rangka:design 1\n") {
		t.Fatalf("render: %v", r)
	}
	for _, want := range []string{name, cust, "Faktur &lt;b&gt;baru&lt;/b&gt;", "BRG-0044", "print-58mm", "data:image/png;base64,", "PT Contoh Jasa Teknik", "Terima kasih"} {
		if !strings.Contains(page, want) {
			t.Errorf("preview lacks %q", want)
		}
	}

	// save: the site override of the module format, as the designer's Simpan builds it
	rk := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json\nname: sales_invoice\nmodel: sales_invoice\n" +
		"label: {id: Faktur}\npaper: 58mm\ntemplate: sales_invoice.html\ndefault: true\n"
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Desain format cetak Faktur", "ops": []any{
		map[string]any{"op": "create", "path": "print/sales_invoice.rk", "content": rk},
		map[string]any{"op": "create", "path": "print/sales_invoice.html", "content": tpl},
	}}).JSON
	id := cs["id"].(string)
	if cs["risk"] != "low" || get(cs, "layers", 0) != float64(6) {
		t.Fatalf("risk %v layers %v", cs["risk"], cs["layers"])
	}
	if v := e.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil).JSON; v["status"] != "validated" {
		t.Fatalf("validate: %v", v["validation"])
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/preview", nil)
	// the change set's preview prints the new format already
	pv := e.must(200, "GET", "/api/v1/preview/"+id+"/r/sales_invoice/"+name+"/print", nil)
	if string(pv.Body) != page || pv.Header.Get("X-Rangka-Preview") != id || pv.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("preview print differs from the designer preview:\n%s", pv.Body)
	}
	if live := e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/print", nil); string(live.Body) == page {
		t.Fatal("the live print already shows the unapplied design")
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil)

	printed := e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/print?as=html", nil)
	if string(printed.Body) != page {
		t.Fatalf("round trip: the print differs from the designer preview\n--- print\n%s\n--- preview\n%s", printed.Body, page)
	}
	d = e.must(200, "GET", "/api/v1/print-designer/sales_invoice", nil).JSON
	if d["design"] == nil || get(d, "files", "rk") == nil {
		t.Fatalf("after apply: files %v", d["files"])
	}
	if d["site"] != true || d["unit"] != "" || d["manual"] != false || d["paper"] != "58mm" || len(get(d, "design", "blocks").([]any)) != 9 ||
		get(d, "files", "rk", "path") != "print/sales_invoice.rk" || get(d, "files", "html", "path") != "print/sales_invoice.html" {
		t.Fatalf("site format: %v", d)
	}
	base := get(d, "files", "html", "base").(string)

	// patch is for .rk files only
	bad := e.do("POST", "/api/v1/changesets", map[string]any{"title": "Ubah HTML", "ops": []any{map[string]any{"op": "patch", "path": "print/sales_invoice.html",
		"patch": []any{map[string]any{"op": "add", "path": "/x", "value": 1}}}}})
	if bad.Status != 422 || !strings.Contains(string(bad.Body), "invalid_changeset") || !strings.Contains(string(bad.Body), ".rk files only") {
		t.Fatalf("patch on html: %d %s", bad.Status, bad.Body)
	}
	// a hand edit (replace with its base) makes the format manual; the stored design is still offered
	edit := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "HTML", "ops": []any{map[string]any{"op": "replace", "path": "print/sales_invoice.html",
		"base": base, "content": strings.Replace(tpl, "</div>\n", "</div><p>Catatan manual</p>\n", 1)}}}).JSON
	eid := edit["id"].(string)
	e.must(200, "POST", "/api/v1/changesets/"+eid+"/validate", nil)
	e.must(200, "POST", "/api/v1/changesets/"+eid+"/preview", nil)
	e.must(200, "POST", "/api/v1/changesets/"+eid+"/approve", nil)
	e.must(200, "POST", "/api/v1/changesets/"+eid+"/apply", nil)
	if d = e.must(200, "GET", "/api/v1/print-designer/sales_invoice", nil).JSON; d["manual"] != true || d["design"] == nil {
		t.Fatalf("hand edit: manual %v design %v", d["manual"], d["design"])
	}
	if !strings.Contains(string(e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/print", nil).Body), "Catatan manual") {
		t.Fatal("the hand edit is not printed")
	}
	// revert both: the module's format prints again
	e.must(200, "POST", "/api/v1/changesets/"+eid+"/revert", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/revert", nil)
	if d = e.must(200, "GET", "/api/v1/print-designer/sales_invoice", nil).JSON; d["site"] != false || d["unit"] != "sales" {
		t.Fatalf("after revert: %v", d)
	}
}

func TestPrintDesignerRender(t *testing.T) {
	e := printEnv(t, func(apps, site string) {
		dir := filepath.Join(apps, "sales", "print")
		os.WriteFile(filepath.Join(dir, "efaktur.rk"), []byte("# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json\n"+
			"name: efaktur\nmodel: sales_invoice\noutput: xml\ntemplate: efaktur.xml\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "efaktur.xml"), []byte("<x>{{.Doc.name}}</x>\n"), 0o644)
		os.WriteFile(filepath.Join(apps, "sales", "models", "memo.rk"), []byte("# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.4/model.json\n"+
			"name: memo\nlabel: {id: Memo}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n"), 0o644)
	})
	name := e.submittedInvoice("CUST-0012")
	render := func(body map[string]any) *resp { return e.do("POST", "/api/v1/print-designer/render", body) }

	// the most recent record when none is named; a template instead of a design
	r := render(map[string]any{"model": "sales_invoice", "template": "<p>{{.Doc.name}}</p>"})
	if r.Status != 200 || r.JSON["record"] != name || !strings.Contains(r.JSON["html"].(string), "<p>"+name+"</p>") || !strings.Contains(r.JSON["html"].(string), "print-a4") {
		t.Fatalf("template: %d %s", r.Status, r.Body)
	}
	// a model without records gives an empty sample
	if r = render(map[string]any{"model": "memo", "design": map[string]any{"version": 1, "blocks": []any{map[string]any{"type": "field", "field": "name"}}}}); r.Status != 200 ||
		r.JSON["sample"] != true || r.JSON["record"] != nil {
		t.Fatalf("sample: %d %s", r.Status, r.Body)
	}
	for _, c := range []struct {
		body         map[string]any
		status       int
		code, inBody string
	}{
		{map[string]any{"model": "sales_invoice", "design": map[string]any{"version": 1, "blocks": []any{map[string]any{"type": "divider"}, map[string]any{"type": "field", "field": "nope"}}}}, 422, "bad_design", `"block":1`},
		{map[string]any{"model": "sales_invoice", "design": map[string]any{"version": 1, "blocks": []any{map[string]any{"type": "table", "field": "items", "columns": []any{map[string]any{"field": "nope"}}}}}}, 422, "bad_design", `"column":0`},
		{map[string]any{"model": "sales_invoice", "design": map[string]any{"version": 1, "blocks": []any{}, "css": "x"}}, 422, "bad_design", "tidak terbaca"},
		{map[string]any{"model": "sales_invoice", "template": "{{range 100000000}}x{{end}}"}, 422, "template_error", "range over a number"},
		{map[string]any{"model": "sales_invoice", "template": "{{.Doc.name"}, 422, "template_error", ""},
		{map[string]any{"model": "sales_invoice", "template": "{{.Doc.name.x.y}}", "record": name}, 422, "render_failed", ""},
		{map[string]any{"model": "sales_invoice", "template": "x", "record": "INV-NOPE"}, 404, "not_found", ""},
		{map[string]any{"model": "sales_invoice", "template": "x", "design": map[string]any{"version": 1}}, 400, "bad_request", ""},
		{map[string]any{"model": "sales_invoice"}, 400, "bad_request", ""},
		{map[string]any{"model": "sales_invoice", "template": "x", "paper": "A3"}, 400, "bad_request", ""},
		{map[string]any{"model": "sales_invoice", "template": "x", "format": "efaktur"}, 404, "no_print_format", ""},
		{map[string]any{"model": "sales_invoice_item", "template": "x"}, 404, "not_found", ""},
		{map[string]any{"model": "sales_invoice", "template": "x", "extra": 1}, 400, "bad_request", ""},
		{map[string]any{"model": "sales_invoice", "template": strings.Repeat("x", 1<<20+1)}, 413, "too_large", ""},
	} {
		r := render(c.body)
		if r.Status != c.status || get(r.JSON, "error", "code") != c.code || !strings.Contains(string(r.Body), c.inBody) {
			t.Errorf("%v: %d %.300s, want %d %s", c.body["template"], r.Status, r.Body, c.status, c.code)
		}
	}
	if r := e.do("GET", "/api/v1/print-designer/efaktur", nil); r.Status != 409 || get(r.JSON, "error", "code") != "xml_format" {
		t.Errorf("xml format: %d %s", r.Status, r.Body)
	}

	// only people who may propose changes use the designer; the print rights of the record still apply to them
	rep := repEnv(t, e)
	for _, x := range []struct{ method, path string }{{"GET", "/api/v1/print-designer/sales_invoice"}, {"POST", "/api/v1/print-designer/render"}} {
		if r := rep.do(x.method, x.path, map[string]any{"model": "sales_invoice", "template": "x"}); r.Status != 403 || get(r.JSON, "error", "code") != "permission_denied" {
			t.Errorf("sales_rep %s %s: %d %s", x.method, x.path, r.Status, r.Body)
		}
	}
	// nothing is audited as a print
	audit := e.must(200, "GET", "/api/v1/system/audit?kind=record.print", nil).JSON
	if list, _ := audit["data"].([]any); len(list) != 0 {
		t.Errorf("designer previews were audited as prints: %v", list)
	}
}
