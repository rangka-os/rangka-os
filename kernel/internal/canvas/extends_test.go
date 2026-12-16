package canvas

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0156 §5: a stage's model gets the extensions other units declare on its events, in write order and in run
// order within an event, each trigger carrying where it comes from and its place, joined by extension edges.
func TestExtensionNodes(t *testing.T) {
	reg := meta.LoadOpts(meta.Options{AppsDir: "../../testdata/extends/apps", SiteDir: "../../testdata/extends/site"}, nil)
	p := reg.Process("jual")
	if p == nil {
		t.Fatal("no process jual")
	}
	g := Build(reg, p, nil)
	var got []string
	ext := map[string]*NodeExtension{}
	for _, n := range g.Nodes {
		if n.Extension != nil {
			got = append(got, n.ID)
			ext[n.ID] = n.Extension
		}
	}
	want := []string{
		"modules/pajak/scripts/cek_npwp.rk#/",        // validate
		"modules/loyalti/flows/poin_faktur.rk#/",     // created
		"apps/toko/flows/sapa_faktur.rk#/",           // updated
		"modules/akuntansi/flows/jurnal_faktur.rk#/", // submitted, before: [pajak]
		"modules/pajak/flows/pajak_faktur.rk#/",      // after: [akuntansi]
		"flows/catat_faktur.rk#/",                    // the site, after: [pajak]
	}
	if len(got) != len(want) {
		t.Fatalf("extension triggers %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("extension triggers %v, want %v", got, want)
		}
	}
	if x := ext["modules/pajak/flows/pajak_faktur.rk#/"]; x.Unit != "pajak" || x.UnitTitle["id"] != "Pajak" || x.Event != "submitted" ||
		x.Order != 2 || x.Of != 3 || len(x.After) != 1 || x.After[0] != "akuntansi" || len(x.Before) != 0 {
		t.Errorf("pajak_faktur: %+v", x)
	}
	if x := ext["flows/catat_faktur.rk#/"]; x.Unit != "site" || x.UnitTitle["id"] != "Perusahaan" || x.Order != 3 {
		t.Errorf("catat_faktur: %+v", x)
	}
	edges := map[string]string{}
	for _, e := range g.Edges {
		if e.Kind == EdgeExtension {
			edges[e.From] = e.To
		}
	}
	if len(edges) != 2 || edges["modules/akuntansi/flows/jurnal_faktur.rk#/"] != "modules/pajak/flows/pajak_faktur.rk#/" ||
		edges["modules/pajak/flows/pajak_faktur.rk#/"] != "flows/catat_faktur.rk#/" {
		t.Errorf("extension edges: %v", edges)
	}
	var script, action *Node
	for i := range g.Nodes {
		switch g.Nodes[i].ID {
		case "modules/pajak/scripts/cek_npwp.rk#/":
			script = &g.Nodes[i]
		case "modules/pajak/scripts/cek_npwp.rk#/script":
			action = &g.Nodes[i]
		}
	}
	if script == nil || script.Kind != KindTrigger || script.Detail != "faktur.validate" || script.Label["id"] != "Cek NPWP" || script.Group != "faktur" {
		t.Errorf("script trigger: %+v", script)
	}
	if action == nil || action.Kind != KindAction || action.Detail != "script cek_npwp" || action.Label["id"] != "Pemeriksaan tambahan" {
		t.Errorf("script action: %+v", action)
	}
	// the model's own on: flow is drawn as before, without extension
	for _, n := range g.Nodes {
		if n.ID == "modules/penjualan/flows/faktur_dicatat.rk#/" && n.Extension != nil {
			t.Errorf("an on: flow is marked as an extension")
		}
	}
}
