package apptest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0137 beside 0135: a site print format saved by the designer (the design comment and the generated markup)
// validates for rangka test as for serve, and its files run with the site's tests; the same format hand-edited to
// range over a number is a metadata error that stops the run before any database is made.
func TestDesignedPrintInATestRun(t *testing.T) {
	apps, site := copySite(t, map[string]string{"cetak.rk": `name: cetak
today: '2026-03-16'
cases:
  - name: pelanggan dibuat
    steps:
      - create: customer
        as: c
        set: {customer_name: Toko Cetak, city: Bogor}
      - check: c
        fields: {city: Bogor}
`})
	reg := registry(t, apps, site)
	m := reg.Model("customer")
	src, err := docprint.Generate(&docprint.Design{Version: 1, Blocks: []docprint.Block{{Type: "letterhead"}, {Type: "heading", Text: "Kartu pelanggan"},
		{Type: "field", Field: "customer_name"}, {Type: "field", Field: "city"}}}, docprint.DesignEnv{Model: m, Lookup: reg.Model})
	if err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(site, "print", "kartu.rk"), "name: kartu\nmodel: customer\nlabel: {id: Kartu pelanggan}\ntemplate: kartu.html\npaper: 58mm\n")
	write(filepath.Join(site, "print", "kartu.html"), src)
	res, out := run(t, apps, site, Options{Run: "cetak"})
	if res.Bad() || res.OK != 1 {
		t.Fatalf("result:\n%s", out)
	}
	write(filepath.Join(site, "print", "kartu.html"), strings.Replace(src, `<div class="rk-d">`, `<div class="rk-d">{{range 100000000}}x{{end}}`, 1))
	_, rep := meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site}, nil, schema.Embedded())
	var b bytes.Buffer
	rep.Print(&b)
	if rep.Errors() == 0 || !strings.Contains(b.String(), "template_error") {
		t.Fatalf("a range over a number validated:\n%s", b.String())
	}
}
