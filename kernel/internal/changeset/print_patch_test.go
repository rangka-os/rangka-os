package changeset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0135 beside 0134: one change set with a site print format (low, layer 6) and a module data patch (high):
// the risk is the patch's, both reasons are listed, the preview rehearses the patch, the preview registry keeps the
// print template's text (the sandbox is gone), and the apply writes both.
func TestChangeSetPrintAndDataPatch(t *testing.T) {
	e, leads := newPatchPkgEnv(t)
	rk := "name: nota_prospek\nmodel: lead\nlabel: {id: Nota prospek}\ntemplate: nota_prospek.html\npaper: 58mm\n"
	cs := e.propose("Nota dan judul", op("create", patchPath, patchText("judul_besar", upperTitles), ""),
		op("create", "print/nota_prospek.rk", rk, ""), op("create", "print/nota_prospek.html", "<p>{{.Doc.title}}</p>\n", ""))
	if cs.Risk != "high" {
		t.Errorf("risk %s, want high (the patch)", cs.Risk)
	}
	after := func(p string) (map[string]any, bool) {
		switch p {
		case patchPath, "print/nota_prospek.rk", "print/nota_prospek.html":
			return map[string]any{"name": "x"}, true
		}
		return nil, false
	}
	none := func(string) (map[string]any, bool) { return nil, false }
	a := AssessWith([]Op{{Op: "create", Path: patchPath}, {Op: "create", Path: "print/nota_prospek.rk"}, {Op: "create", Path: "print/nota_prospek.html"}}, none, after, Env{})
	if reasons := strings.Join(a.Reasons, ";"); a.Risk != "high" || !strings.Contains(reasons, "new data patch") || !strings.Contains(reasons, "print template print/nota_prospek.html") {
		t.Errorf("assessment %s %v", a.Risk, a.Reasons)
	}
	six := false
	for _, l := range cs.Layers {
		six = six || l == 6
	}
	if !six || len(cs.Layers) < 2 {
		t.Errorf("layers %v", cs.Layers)
	}
	got := e.mustPreview(cs)
	if got.Preview == nil || len(got.Preview.Patches) != 1 || got.Preview.Patches[0].Updated != 1 {
		t.Fatalf("preview patches %+v", got.Preview)
	}
	reg, _, err := e.svc.SandboxRegistry(e.ctx, cs.Org, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := reg.Print("nota_prospek")
	if p == nil || string(p.Source) != "<p>{{.Doc.title}}</p>\n" {
		t.Fatalf("preview print %+v", p)
	}
	e.apply(cs)
	if got := e.leadTitle(leads[0]); got != "WARUNG BU TINI" {
		t.Fatalf("after apply: %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(e.site, "print", "nota_prospek.html")); err != nil || string(b) != "<p>{{.Doc.title}}</p>\n" {
		t.Fatalf("site template %q %v", b, err)
	}
}
