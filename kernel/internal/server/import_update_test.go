package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// addUpdateImports adds a sku and a unit link to core's item, a unit model to core, and site imports of contract 0132: an upsert of items
// by sku (a unit link that is mapped by the person), an update of prices, and a create import.
func addUpdateImports(apps, site string) {
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	item := filepath.Join(apps, "core", "models", "item.rk")
	b, err := os.ReadFile(item)
	must(err)
	must(os.WriteFile(item, append(b, []byte("  - {name: sku, type: data, label: {id: SKU}}\n  - {name: unit, type: link, to: unit, label: {id: Satuan}}\n")...), 0o644))
	files := map[string]string{
		"../../apps/core/models/unit.rk": importSchema + `model.json
name: unit
label: {id: Satuan}
naming: SAT-{##}
title_field: unit_name
fields:
  - {name: unit_name, type: data, label: {id: Nama satuan}, required: true}
permissions:
  - {role: clerk, read: true, create: true, import: true}
`,
		"imports/item_upsert.rk": importSchema + `import.json
name: item_upsert
label: {id: Barang}
model: item
mode: upsert
match: sku
map:
  sku: SKU
  item_name: Nama
  rate: Harga
  unit: {value: Satuan, match: unit_name}
`,
		"imports/unit_names.rk": importSchema + `import.json
name: unit_names
model: unit
mode: update
match: unit_name
map:
  unit_name: Nama
`,
		"imports/unit_list.rk": importSchema + `import.json
name: unit_list
model: unit
map:
  unit_name: Nama
`,
	}
	for name, content := range files {
		p := filepath.Join(site, name)
		must(os.MkdirAll(filepath.Dir(p), 0o755))
		must(os.WriteFile(p, []byte(content), 0o644))
	}
}

func TestImportUpdateREST(t *testing.T) {
	e := newEnv(t, false, addUpdateImports)
	e.login()
	m := e.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(m, "imports", "item_upsert", "mode") != "upsert" || get(m, "imports", "item_upsert", "match") != "sku" ||
		get(m, "imports", "item_upsert", "match_column") != "SKU" || get(m, "imports", "unit_list", "mode") != "create" {
		t.Fatalf("meta imports: %v", m["imports"])
	}
	if _, ok := get(m, "imports", "unit_list").(map[string]any)["match"]; ok {
		t.Fatalf("a create import with match: %v", get(m, "imports", "unit_list"))
	}
	unit := e.must(201, "POST", "/api/v1/r/unit", map[string]any{"unit_name": "PCS"}).JSON["name"].(string)
	old := e.must(201, "POST", "/api/v1/r/item", map[string]any{"item_name": "Kopi susu", "sku": "KS-1", "rate": 18000}).JSON["name"].(string)

	csv := []byte("SKU,Nama,Harga,Satuan\nKS-1,Kopi susu,20000,\nKS-2,Kopi hitam,15000,biji\n")
	pv := e.uploadForm("/api/v1/imports/item_upsert", "barang.csv", csv, nil)
	if pv.Status != 200 || pv.JSON["mode"] != "upsert" || pv.JSON["updated"] != 1.0 || pv.JSON["created"] != 0.0 ||
		get(pv.JSON, "unresolved", 0, "value") != "biji" || get(pv.JSON, "unresolved", 0, "field") != "unit" ||
		get(pv.JSON, "changes", 0, "name") != old || get(pv.JSON, "changes", 0, "fields", 0, "field") != "rate" ||
		get(pv.JSON, "changes", 0, "fields", 0, "from") != 18000.0 || get(pv.JSON, "changes", 0, "fields", 0, "to") != 20000.0 {
		t.Fatalf("preview: %d %s", pv.Status, pv.Body)
	}
	// a bad mapping is 400 bad_values; a good one resolves the value
	if r := e.uploadForm("/api/v1/imports/item_upsert", "barang.csv", csv, map[string]string{"values": `{"rate": {"a": "b"}}`}); r.Status != 400 || get(r.JSON, "error", "code") != "bad_values" {
		t.Fatalf("bad values: %d %s", r.Status, r.Body)
	}
	if r := e.uploadForm("/api/v1/imports/item_upsert", "barang.csv", csv, map[string]string{"values": `{"unit":`}); r.Status != 400 || get(r.JSON, "error", "code") != "bad_values" {
		t.Fatalf("bad json: %d %s", r.Status, r.Body)
	}
	pv = e.uploadForm("/api/v1/imports/item_upsert", "barang.csv", csv, map[string]string{"values": `{"unit": {"biji": "` + unit + `"}}`})
	if pv.Status != 200 || len(pv.JSON["errors"].([]any)) != 0 || pv.JSON["created"] != 1.0 || get(pv.JSON, "values", "unit", "biji") != unit {
		t.Fatalf("mapped preview: %d %s", pv.Status, pv.Body)
	}
	cm := e.must(200, "POST", "/api/v1/imports/item_upsert/"+pv.JSON["id"].(string)+"/commit", nil)
	if recs := cm.JSON["records"].([]any); len(recs) != 2 || recs[0] != old {
		t.Fatalf("commit: %s", cm.Body)
	}
	if r := e.must(200, "GET", "/api/v1/r/item/"+old, nil).JSON; r["rate"] != 20000.0 {
		t.Fatalf("updated item: %v", r)
	}

	// a member allowed to create units but not to change them sees the create import and not the update import
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "clerk@example.test", "Clerk", "rangka-demo", "kopi-senja", "clerk", ""); err != nil {
		t.Fatal(err)
	}
	e.loginAs("clerk@example.test")
	m = e.must(200, "GET", "/api/v1/meta", nil).JSON
	imps, _ := m["imports"].(map[string]any)
	if _, ok := imps["unit_list"]; !ok {
		t.Fatalf("clerk misses the create import: %v", imps)
	}
	if _, ok := imps["unit_names"]; ok {
		t.Fatalf("clerk sees the update import: %v", imps)
	}
}
