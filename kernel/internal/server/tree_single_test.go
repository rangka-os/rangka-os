package server

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// Tree and single models over REST (contract 0112 §4, §5).

const kategoriModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: kategori\nlabel: {id: Kategori}\ntitle_field: nama\ntree: {parent: induk, leaf_field: kelompok}\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: induk, type: link, to: kategori, label: {id: Induk}}\n" +
	"  - {name: kelompok, type: check, label: {id: Kelompok}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

const barangModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: barang\nlabel: {id: Barang}\ntitle_field: nama\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: kategori, type: link, to: kategori, label: {id: Kategori}}\n" +
	"  - {name: nilai_stok, type: currency, label: {id: Nilai stok}}\n" +
	"rules:\n  - {name: batas, on: save, check: \"settings.pengaturan.batas == 0 || nilai_stok <= settings.pengaturan.batas\", message: {id: Melewati batas}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

const pengaturanModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: pengaturan\nlabel: {id: Pengaturan}\nsingle: true\nfields:\n" +
	"  - {name: nama_toko, type: data, label: {id: Nama toko}, default: \"'Toko'\"}\n" +
	"  - {name: batas, type: currency, label: {id: Batas}, default: \"0\"}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

func treeSingleEnv(t *testing.T) (owner, staff *env) {
	t.Helper()
	return scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for n, c := range map[string]string{"kategori": kategoriModel, "barang": barangModel, "pengaturan": pengaturanModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestTreeOverHTTP(t *testing.T) {
	owner, staff := treeSingleEnv(t)
	mk := func(nama, induk string, group bool) string {
		return owner.must(201, "POST", "/api/v1/r/kategori", map[string]any{"nama": nama, "induk": induk, "kelompok": group}).JSON["name"].(string)
	}
	semua := mk("Semua", "", true)
	minuman := mk("Minuman", semua, true)
	kopi := mk("Kopi", minuman, false)
	roti := mk("Roti", semua, false)
	names := func(e *env, path string) map[string]bool {
		out := map[string]bool{}
		for _, r := range rowsOf(e.must(200, "GET", path, nil)) {
			out[r.(map[string]any)["nama"].(string)] = true
		}
		return out
	}
	if got := names(owner, "/api/v1/r/kategori?descendants_of="+url.QueryEscape(semua)); len(got) != 3 || !got["Kopi"] || !got["Roti"] || !got["Minuman"] {
		t.Fatalf("descendants_of = %v", got)
	}
	if got := names(owner, "/api/v1/r/kategori?ancestors_of="+url.QueryEscape(kopi)); len(got) != 2 || !got["Semua"] || !got["Minuman"] {
		t.Fatalf("ancestors_of = %v", got)
	}
	if got := names(staff, "/api/v1/r/kategori?descendants_of="+url.QueryEscape(minuman)); len(got) != 1 || !got["Kopi"] {
		t.Fatalf("staff descendants_of = %v", got)
	}
	if r := owner.must(400, "GET", "/api/v1/r/barang?descendants_of=x", nil); get(r.JSON, "error", "code") != "not_a_tree" {
		t.Fatalf("not a tree: %s", r.Body)
	}
	if r := owner.must(422, "PATCH", "/api/v1/r/kategori/"+url.PathEscape(semua), map[string]any{"induk": minuman}); get(r.JSON, "errors", 0, "code") != "tree_cycle" {
		t.Fatalf("cycle: %s", r.Body)
	}
	if r := owner.must(422, "POST", "/api/v1/r/barang", map[string]any{"nama": "X", "kategori": minuman}); get(r.JSON, "errors", 0, "code") != "tree_group_posting" {
		t.Fatalf("group posting: %s", r.Body)
	}
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Arabika", "kategori": kopi, "nilai_stok": 100000})
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Tawar", "kategori": roti, "nilai_stok": 30000})
	agg := owner.must(200, "GET", "/api/v1/aggregate/barang?group=kategori&rollup=1&fn=count,sum:nilai_stok", nil).JSON
	groups := agg["groups"].([]any)
	if len(groups) != 4 || get(groups, 0, "label") != "Semua" || get(groups, 0, "values", "sum:nilai_stok") != float64(130000) ||
		get(groups, 1, "label") != "Minuman" || get(groups, 1, "parent") != semua || get(groups, 1, "depth") != float64(1) ||
		get(groups, 2, "label") != "Kopi" || get(groups, 3, "label") != "Roti" {
		t.Fatalf("roll-up = %v", groups)
	}
	sub := owner.must(200, "GET", "/api/v1/aggregate/barang?fn=count&filter="+url.QueryEscape("descendant_of(kategori, '"+minuman+"')"), nil).JSON
	if sub["count"] != float64(1) {
		t.Fatalf("subtree count = %v", sub)
	}
	if r := owner.must(400, "GET", "/api/v1/aggregate/barang?group=nama&rollup=1", nil); get(r.JSON, "error", "code") != "not_a_tree" {
		t.Fatalf("roll-up over a non-tree field: %s", r.Body)
	}
}

func TestSingleOverHTTP(t *testing.T) {
	owner, staff := treeSingleEnv(t)
	r := owner.must(200, "GET", "/api/v1/r/pengaturan", nil).JSON
	if r["_unsaved"] != true || r["name"] != "pengaturan" || r["nama_toko"] != "Toko" {
		t.Fatalf("unsaved = %v", r)
	}
	if r := owner.must(201, "PUT", "/api/v1/r/pengaturan", map[string]any{"batas": 50000}).JSON; r["name"] != "pengaturan" || r["batas"] != float64(50000) {
		t.Fatalf("first put = %v", r)
	}
	if r := owner.must(409, "POST", "/api/v1/r/pengaturan", map[string]any{"nama_toko": "Lagi"}); get(r.JSON, "error", "code") != "single_exists" {
		t.Fatalf("second insert: %s", r.Body)
	}
	if r := owner.must(200, "PUT", "/api/v1/r/pengaturan", map[string]any{"nama_toko": "Toko Senja"}).JSON; r["batas"] != float64(50000) || r["nama_toko"] != "Toko Senja" {
		t.Fatalf("second put = %v", r)
	}
	if r := owner.must(200, "GET", "/api/v1/r/pengaturan", nil).JSON; r["_unsaved"] != nil || r["nama_toko"] != "Toko Senja" {
		t.Fatalf("saved = %v", r)
	}
	owner.must(200, "GET", "/api/v1/r/pengaturan/pengaturan", nil)
	// a rule reads the saved settings
	if r := owner.must(422, "POST", "/api/v1/r/barang", map[string]any{"nama": "Mahal", "nilai_stok": 60000}); get(r.JSON, "errors", 0, "rule") != "batas" {
		t.Fatalf("rule: %s", r.Body)
	}
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Pas", "nilai_stok": 50000})
	// staff read it, and cannot save it
	if r := staff.must(200, "GET", "/api/v1/r/pengaturan", nil).JSON; r["batas"] != float64(50000) {
		t.Fatalf("staff read = %v", r)
	}
	staff.must(403, "PUT", "/api/v1/r/pengaturan", map[string]any{"batas": 1})
	if r := owner.must(400, "PUT", "/api/v1/r/barang", map[string]any{}); get(r.JSON, "error", "code") != "not_single" {
		t.Fatalf("PUT on a list model: %s", r.Body)
	}
}
