package changeset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0135 §2: site print/<name>.rk and print/<name>.html are change-set paths; nothing else under print/.
func TestSchemaAllowsSitePrint(t *testing.T) {
	for path, ok := range map[string]bool{
		"print/sales_invoice.rk":         true,
		"print/sales_invoice.html":       true,
		"print/struk_58.html":            true,
		"print/Sales.rk":                 false,
		"print/1x.html":                  false,
		"print/a/b.html":                 false,
		"print/../system.rk":             false,
		"print/x.htm":                    false,
		"print/x.xml":                    false,
		"apps/sales/print/x.rk":          false,
		"modules/invoicing/print/x.html": false,
		"brand/logo.png":                 false,
	} {
		doc := map[string]any{"id": newID(), "status": "proposed", "title": "Cetakan", "author": map[string]any{"kind": "user", "id": "o@contoh.test"},
			"ops": []any{map[string]any{"op": "create", "path": path, "content": "x\n"}}}
		errs := schema.Embedded().Validate("changeset", schema.FromData(normalize(doc)))
		if (len(errs) == 0) != ok {
			t.Errorf("%s: accepted=%v, want %v (%v)", path, len(errs) == 0, ok, errs)
		}
	}
}

// Contract 0135 §2: a template and a format are low risk on layer 6; related added or changed and an XML format are
// medium; a delete is high.
func TestAssessSitePrint(t *testing.T) {
	format := map[string]any{"name": "sales_invoice", "model": "sales_invoice", "template": "sales_invoice.html", "paper": "A4"}
	withRelated := map[string]any{"name": "soa", "model": "customer", "template": "soa.html",
		"related": map[string]any{"invoices": map[string]any{"model": "sales_invoice", "match": map[string]any{"customer": "name"}}}}
	related2 := map[string]any{"name": "soa", "model": "customer", "template": "soa.html", "paper": "A5",
		"related": map[string]any{"invoices": map[string]any{"model": "sales_invoice", "match": map[string]any{"customer": "name"}}}}
	related3 := map[string]any{"name": "soa", "model": "customer", "template": "soa.html",
		"related": map[string]any{"invoices": map[string]any{"model": "sales_invoice", "match": map[string]any{"customer": "name"}, "limit": 1000}}}
	xml := map[string]any{"name": "efaktur", "model": "sales_invoice", "template": "efaktur.xml", "output": "xml"}
	files := map[string]map[string]any{"print/soa.rk": withRelated, "print/sales_invoice.rk": format, "print/sales_invoice.html": {}}
	cases := []struct {
		name, op, path string
		doc            map[string]any
		risk           string
		reason         string
	}{
		{"new template", "create", "print/nota.html", map[string]any{}, "low", "print template print/nota.html"},
		{"edited template", "replace", "print/sales_invoice.html", map[string]any{}, "low", "print template print/sales_invoice.html"},
		{"new format", "create", "print/nota.rk", format, "low", "print format print/nota.rk"},
		{"paper changed", "patch", "print/soa.rk", related2, "low", "print format print/soa.rk"},
		{"new format with related", "create", "print/soa2.rk", withRelated, "medium", "loads other records"},
		{"related changed", "patch", "print/soa.rk", related3, "medium", "loads other records"},
		{"xml format", "create", "print/efaktur.rk", xml, "medium", "XML export format"},
		{"deleted template", "delete", "print/sales_invoice.html", nil, "high", "deletes print/sales_invoice.html"},
	}
	for _, c := range cases {
		after := func(p string) (map[string]any, bool) {
			if p == c.path {
				return c.doc, c.doc != nil
			}
			d, ok := files[p]
			return d, ok
		}
		before := func(p string) (map[string]any, bool) { d, ok := files[p]; return d, ok }
		a := AssessWith([]Op{{Op: c.op, Path: c.path}}, before, after, Env{})
		if a.Risk != c.risk || len(a.Layers) != 1 || a.Layers[0] != 6 || !strings.Contains(strings.Join(a.Reasons, ";"), c.reason) {
			t.Errorf("%s: %s %v layers %v, want %s layer 6 (%s)", c.name, a.Risk, a.Reasons, a.Layers, c.risk, c.reason)
		}
	}
}

// Contract 0135 §2: an .html op is written as given by create and replace; patch needs a parsed .rk document.
func TestResultPrintTemplate(t *testing.T) {
	site := t.TempDir()
	if err := os.MkdirAll(filepath.Join(site, "print"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "print", "nota.html"), []byte("<p>lama</p>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := roots{site: site, apps: t.TempDir()}
	files, err := r.result([]Op{{Op: "replace", Path: "print/nota.html", Content: "<p>{{.Doc.name}}</p>\n"}, {Op: "create", Path: "print/baru.html", Content: "x"}})
	if err != nil || *files["print/nota.html"] != "<p>{{.Doc.name}}</p>\n" || *files["print/baru.html"] != "x" {
		t.Fatalf("result: %v %v", files, err)
	}
	if _, err := r.result([]Op{{Op: "patch", Path: "print/nota.html", Patch: []map[string]any{{"op": "add", "path": "/x", "value": 1}}}}); err == nil {
		t.Fatal("patch of an html file applied")
	}
}
