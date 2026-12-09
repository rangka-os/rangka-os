package server

import (
	"os"
	"path/filepath"
	"testing"
)

// Contract 0118 beside 0115 and 0112: a Gantt whose depends_on is a multilink to the same model, and the Pohon view of a
// tree model saved as a view of type tree.

const rilisModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: rilis\nnaming: RL-{####}\nlabel: {id: Langkah rilis}\ntitle_field: langkah\nfields:\n" +
	"  - {name: langkah, type: data, label: {id: Langkah}, required: true}\n" +
	"  - {name: mulai, type: date, label: {id: Mulai}}\n" +
	"  - {name: selesai, type: date, label: {id: Selesai}}\n" +
	"  - {name: menunggu, type: multilink, to: rilis, label: {id: Menunggu}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n" +
	"views:\n  default: gantt\n  gantt: {start: mulai, end: selesai, title: langkah, depends_on: menunggu}\n"

func TestGanttMultilinkDependsOnAndTreeView(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for n, c := range map[string]string{"rilis": rilisModel, "kategori": kategoriModel, "barang": barangModel, "pengaturan": pengaturanModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	// the meta hands the web app the multilink depends_on as written (gantt.js draws one arrow per name)
	m := staff.must(200, "GET", "/api/v1/meta", nil)
	if get(m.JSON, "models", "rilis", "views", "gantt", "depends_on") != "menunggu" {
		t.Fatalf("meta gantt: %v", get(m.JSON, "models", "rilis", "views"))
	}
	a := get(owner.must(201, "POST", "/api/v1/r/rilis", map[string]any{"langkah": "Uji", "mulai": "2026-12-01", "selesai": "2026-12-03"}).JSON, "name").(string)
	b := get(owner.must(201, "POST", "/api/v1/r/rilis", map[string]any{"langkah": "Dokumen", "mulai": "2026-12-01", "selesai": "2026-12-02"}).JSON, "name").(string)
	c := get(owner.must(201, "POST", "/api/v1/r/rilis", map[string]any{"langkah": "Terbit", "mulai": "2026-12-04", "selesai": "2026-12-04", "menunggu": []string{a, b}}).JSON, "name").(string)
	// the list the Gantt loads carries the multilink as a list of names, and a drag (PATCH of the dates) keeps it
	owner.must(200, "PATCH", "/api/v1/r/rilis/"+c, map[string]any{"mulai": "2026-12-05", "selesai": "2026-12-05"})
	var found bool
	for _, x := range rowsOf(staff.must(200, "GET", "/api/v1/r/rilis?limit=500&sort=mulai", nil)) {
		if get(x, "name") != c {
			continue
		}
		found = true
		l, _ := get(x, "menunggu").([]any)
		if len(l) != 2 || l[0] != a || l[1] != b || get(x, "mulai") != "2026-12-05" {
			t.Fatalf("Terbit in the Gantt's list: %v", x)
		}
	}
	if !found {
		t.Fatal("Terbit is not in the list")
	}

	// the Pohon view is saved as a view of type tree on a tree model, and refused on another model
	v := owner.must(201, "POST", "/api/v1/views/kategori", map[string]any{"name": "Pohon kategori", "view_type": "tree", "shared_with": []string{"*"}})
	if get(v.JSON, "view_type") != "tree" {
		t.Fatalf("tree view: %s", v.Body)
	}
	if r := owner.do("POST", "/api/v1/views/barang", map[string]any{"name": "Pohon barang", "view_type": "tree"}); r.Status != 422 {
		t.Fatalf("a tree view on a model without tree: %d %s", r.Status, r.Body)
	}
	// renaming the view keeps its type; the staff it is shared with see it as a tree view
	owner.must(200, "PATCH", "/api/v1/views/kategori/"+get(v.JSON, "id").(string), map[string]any{"name": "Semua kategori"})
	for _, x := range viewsOf(staff, "kategori") {
		if get(x, "id") == get(v.JSON, "id") {
			if get(x, "view_type") != "tree" || get(x, "name") != "Semua kategori" {
				t.Fatalf("staff sees: %v", x)
			}
			return
		}
	}
	t.Fatal("the shared tree view is not listed for the staff")
}
