package canvas

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

const wfApps, wfSite = "../../testdata/workflow/apps", "../../testdata/workflow/site"

func wfGraph(t *testing.T, canRead func(string) bool) (*meta.Registry, *Graph) {
	t.Helper()
	reg := meta.LoadOpts(meta.Options{AppsDir: wfApps, SiteDir: wfSite}, nil)
	if reg.Model("pembayaran") == nil || reg.Model("pembayaran").Workflow == nil {
		t.Fatal("test registry has no workflow model pembayaran")
	}
	p := &meta.Process{Name: "bayar", Stages: []meta.Stage{{Name: "pembayaran", Model: "pembayaran"}}}
	return reg, Build(reg, p, canRead)
}

func TestCanvasWorkflowGraph(t *testing.T) {
	_, g := wfGraph(t, all)
	var states []string
	for _, n := range g.Nodes {
		if n.Kind == KindStep {
			states = append(states, n.Detail)
		}
	}
	if strings.Join(states, ",") != "draft,diperiksa,disetujui,dibayar,batal" {
		t.Fatalf("states = %v", states)
	}
	label := map[string]string{}
	count := 0
	for _, e := range g.Edges {
		if e.Kind == EdgeTransition {
			count++
			label[e.From+">"+e.To] = e.Label.Text()
		}
	}
	f := "modules/stok/models/pembayaran.rk#/workflow/"
	if count != 5 || label[f+"states/1>"+f+"states/2"] != "Setujui" || label[f+"states/0>"+f+"states/1"] != "Ajukan" {
		t.Errorf("transition edges = %d %v", count, label)
	}
	for _, e := range g.Edges {
		if e.Kind == EdgeTransition && (e.ID == "" || e.Source.Line == 0) {
			t.Errorf("edge %+v has no id or position", e)
		}
	}
}

func TestCanvasWorkflowHiddenModel(t *testing.T) {
	_, g := wfGraph(t, func(string) bool { return false })
	if len(g.Nodes) != 0 || len(g.Edges) != 0 {
		t.Errorf("hidden model drew %d nodes %d edges", len(g.Nodes), len(g.Edges))
	}
}

func TestCanvasWorkflowEditLabel(t *testing.T) {
	reg, g := wfGraph(t, all)
	id := "modules/stok/models/pembayaran.rk#/workflow/transitions/2"
	_, ops, err := Ops(reg, g, []Edit{{Node: id, Key: "label", Value: "ACC"}})
	if err != nil || len(ops) != 1 {
		t.Fatalf("ops = %v, %v", ops, err)
	}
	if ops[0].Path != "modules/stok/models/pembayaran.rk" || ops[0].Base == "" || !strings.Contains(ops[0].Content, "label: ACC") || strings.Contains(ops[0].Content, "label: Setujui") {
		t.Errorf("op = %+v", ops[0])
	}
	after := func(p string) (map[string]any, bool) {
		d, err := rk.LoadBytes(p, []byte(ops[0].Content))
		if err != nil {
			return nil, false
		}
		return meta.AsMap(d.Data), true
	}
	before := func(p string) (map[string]any, bool) { return meta.AsMap(reg.Docs[p].Data), true }
	as := changeset.Assess(ops, before, after, nil)
	if as.Risk != "high" {
		t.Errorf("risk = %s %v", as.Risk, as.Reasons)
	}
}

func TestCanvasWorkflowEditRolesAndIf(t *testing.T) {
	reg, g := wfGraph(t, all)
	id := "modules/stok/models/pembayaran.rk#/workflow/transitions/2"
	_, ops, err := Ops(reg, g, []Edit{{Node: id, Key: "roles", Value: []any{"manager", "direktur"}}, {Node: id, Key: "if", Value: "total > 5"}})
	if err != nil || len(ops) != 1 {
		t.Fatalf("ops = %v, %v", ops, err)
	}
	if _, _, err := Ops(reg, g, []Edit{{Node: id, Key: "to", Value: "batal"}}); err == nil {
		t.Error("to must not be editable")
	}
}

func TestCanvasWorkflowNoopEdgeEdit(t *testing.T) {
	reg, g := wfGraph(t, all)
	id := "modules/stok/models/pembayaran.rk#/workflow/transitions/2"
	title, ops, err := Ops(reg, g, []Edit{{Node: id, Key: "label", Value: "Setujui"}})
	if err != nil || len(ops) != 0 || title == "" {
		t.Errorf("title %q ops %v err %v", title, ops, err)
	}
}

func TestCanvasWorkflowMultiFrom(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("cp", "-r", "../../testdata/workflow/.", dir).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f := filepath.Join(dir, "modules/stok/models/pembayaran.rk")
	b, _ := os.ReadFile(f)
	s := strings.Replace(string(b), "from: [disetujui], to: batal", "from: [disetujui, dibayar], to: batal", 1)
	if s == string(b) {
		t.Fatal("fixture not changed")
	}
	os.WriteFile(f, []byte(s), 0o644)
	reg := meta.LoadOpts(meta.Options{AppsDir: filepath.Join(dir, "apps"), SiteDir: filepath.Join(dir, "site")}, nil)
	g := Build(reg, &meta.Process{Name: "bayar", Stages: []meta.Stage{{Name: "pembayaran", Model: "pembayaran"}}}, all)
	id := "modules/stok/models/pembayaran.rk#/workflow/transitions/4"
	n, lifecycle := 0, 0
	for _, e := range g.Edges {
		if e.ID == id {
			n++
		}
		if e.Kind == EdgeLifecycle {
			lifecycle++
		}
	}
	if n != 2 || lifecycle != 0 {
		t.Fatalf("batalkan edges = %d, lifecycle edges = %d", n, lifecycle)
	}
	_, ops, err := Ops(reg, g, []Edit{{Node: id, Key: "label", Value: "Void"}})
	if err != nil || len(ops) != 1 {
		t.Fatalf("ops = %v, %v", ops, err)
	}
}
