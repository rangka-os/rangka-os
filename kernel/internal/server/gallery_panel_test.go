package server

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Contracts 0146 (gallery view) and 0147 (filter panel). Neither adds an endpoint: the gallery pages through the list,
// the panel counts with the list aggregate (contract 0018). These tests pin that both answer exactly what the viewer's
// read grant and outlet row scope allow.

const produkGaleriModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: produk_galeri\nnaming: PG-{####}\nlabel: {id: Produk}\ntitle_field: nama\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}\n" +
	"  - {name: foto, type: image, label: {id: Foto}}\n" +
	"  - {name: kategori, type: select, label: {id: Kategori}, options: [{value: minuman, label: {id: Minuman}}, {value: makanan, label: {id: Makanan}}, {value: alat, label: {id: Alat}}]}\n" +
	"  - {name: pemasok, type: link, to: pemasok_galeri, label: {id: Pemasok}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n" +
	"views:\n  default: gallery\n  gallery: {image: foto, title: nama, sub: kategori}\n"

// pemasokGaleriModel has no grant for outlet_staff: its titles must not leak through the panel's link labels.
const pemasokGaleriModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: pemasok_galeri\nnaming: SUP-{##}\nlabel: {id: Pemasok}\ntitle_field: nama_pemasok\nfields:\n" +
	"  - {name: nama_pemasok, type: data, label: {id: Nama pemasok}, required: true}\n" +
	"permissions:\n  - {role: sales_manager, read: true}\n"

func galleryPanelEnv(t *testing.T) (owner, staff *env, sup []string) {
	t.Helper()
	owner, staff = scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for p, c := range map[string]string{
			filepath.Join(apps, "crm", "models", "produk_galeri.rk"):  produkGaleriModel,
			filepath.Join(apps, "crm", "models", "pemasok_galeri.rk"): pemasokGaleriModel,
		} {
			if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, n := range []string{"CV Kopi Jaya", "PT Gelas Bening"} {
		sup = append(sup, get(owner.must(201, "POST", "/api/v1/r/pemasok_galeri", map[string]any{"nama_pemasok": n}).JSON, "name").(string))
	}
	// OUT-01: 3 minuman (2 from the first supplier), 1 makanan, 1 without a category; OUT-02: 2 alat, 1 minuman
	for i, p := range []map[string]any{
		{"outlet": "OUT-01", "kategori": "minuman", "pemasok": sup[0]},
		{"outlet": "OUT-01", "kategori": "minuman", "pemasok": sup[0]},
		{"outlet": "OUT-01", "kategori": "minuman", "pemasok": sup[1]},
		{"outlet": "OUT-01", "kategori": "makanan", "pemasok": sup[1]},
		{"outlet": "OUT-01"},
		{"outlet": "OUT-02", "kategori": "alat", "pemasok": sup[1]},
		{"outlet": "OUT-02", "kategori": "alat", "pemasok": sup[1]},
		{"outlet": "OUT-02", "kategori": "minuman", "pemasok": sup[0]},
	} {
		p["nama"] = fmt.Sprintf("Produk %02d", i+1)
		owner.must(201, "POST", "/api/v1/r/produk_galeri", p)
	}
	return owner, staff, sup
}

// facetCounts is what the panel shows for one field: "key=count" per group, the empty group as "-", sorted.
func facetCounts(t *testing.T, e *env, field, filter string) (string, map[string]string) {
	t.Helper()
	path := "/api/v1/aggregate/produk_galeri?fn=count&group=" + field
	if filter != "" {
		path += "&filter=" + url.QueryEscape(filter)
	}
	r := e.must(200, "GET", path, nil)
	var out []string
	labels := map[string]string{}
	gs, _ := r.JSON["groups"].([]any)
	for _, g := range gs {
		k := "-"
		if key := get(g, "key"); key != nil {
			k = fmt.Sprint(key)
		}
		out = append(out, fmt.Sprintf("%s=%v", k, get(g, "count")))
		if l, ok := get(g, "label").(string); ok {
			labels[k] = l
		}
	}
	sort.Strings(out)
	return strings.Join(out, ","), labels
}

func TestFilterPanelCountsRespectRowScope(t *testing.T) {
	owner, staff, sup := galleryPanelEnv(t)

	// the owner counts every outlet; the outlet staff member only theirs (outlet row scope)
	if got, _ := facetCounts(t, owner, "kategori", ""); got != "-=1,alat=2,makanan=1,minuman=4" {
		t.Fatalf("owner kategori counts: %s", got)
	}
	if got, _ := facetCounts(t, staff, "kategori", ""); got != "-=1,makanan=1,minuman=3" {
		t.Fatalf("staff kategori counts: %s", got)
	}
	if got, _ := facetCounts(t, staff, "outlet", ""); got != "OUT-01=5" {
		t.Fatalf("staff sees another outlet in the outlet counts: %s", got)
	}

	// a selection on another field narrows the counts (the panel sends the list's filter minus the field's own)
	if got, _ := facetCounts(t, staff, "kategori", "pemasok in ['"+sup[0]+"']"); got != "minuman=2" {
		t.Fatalf("staff kategori counts for the first supplier: %s", got)
	}
	if got, _ := facetCounts(t, owner, "kategori", "pemasok in ['"+sup[0]+"']"); got != "minuman=3" {
		t.Fatalf("owner kategori counts for the first supplier: %s", got)
	}
	// the field's own values all keep their counts when the filter carries only the other fields' selections
	if got, _ := facetCounts(t, staff, "pemasok", "kategori in ['minuman']"); got != sup[0]+"=2,"+sup[1]+"=1" {
		t.Fatalf("staff pemasok counts for minuman: %s", got)
	}

	// link labels: the owner reads the suppliers' titles; the staff member may not read suppliers, so codes only
	gotO, lo := facetCounts(t, owner, "pemasok", "")
	if gotO != "-=1,"+sup[0]+"=3,"+sup[1]+"=4" || lo[sup[0]] != "CV Kopi Jaya" || lo[sup[1]] != "PT Gelas Bening" {
		t.Fatalf("owner pemasok counts and labels: %s %v", gotO, lo)
	}
	gotS, ls := facetCounts(t, staff, "pemasok", "")
	if gotS != "-=1,"+sup[0]+"="+"2,"+sup[1]+"=2" || ls[sup[0]] != sup[0] || ls[sup[1]] != sup[1] {
		t.Fatalf("staff pemasok counts and labels (titles must not leak): %s %v", gotS, ls)
	}
	staff.must(403, "GET", "/api/v1/r/pemasok_galeri/"+sup[0], nil)

	// the count always equals the list's total for the same filter (contract 0018)
	agg := staff.must(200, "GET", "/api/v1/aggregate/produk_galeri?fn=count&filter="+url.QueryEscape("kategori in ['minuman']"), nil)
	list := staff.must(200, "GET", "/api/v1/r/produk_galeri?limit=48&filter="+url.QueryEscape("kategori in ['minuman']"), nil)
	if get(agg.JSON, "count") != float64(3) || get(list.JSON, "total") != float64(3) || len(rowsOf(list)) != 3 {
		t.Fatalf("aggregate %s, list %s", agg.Body, list.Body)
	}
}

func TestGalleryPagesAndSavedViews(t *testing.T) {
	owner, staff, _ := galleryPanelEnv(t)

	// meta carries views.gallery to a scoped member, with the image field they may see
	m := staff.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(m, "models", "produk_galeri", "views", "gallery", "image") != "foto" || get(m, "models", "produk_galeri", "views", "default") != "gallery" {
		t.Fatalf("meta views: %v", get(m, "models", "produk_galeri", "views"))
	}

	// the gallery's pages are list pages: limit and offset, row scope applied, total for "Menampilkan n dari m"
	seen := map[string]bool{}
	for _, off := range []int{0, 3} {
		r := staff.must(200, "GET", fmt.Sprintf("/api/v1/r/produk_galeri?limit=3&offset=%d&sort=nama", off), nil)
		if get(r.JSON, "total") != float64(5) {
			t.Fatalf("staff total: %s", r.Body)
		}
		for _, x := range rowsOf(r) {
			if get(x, "outlet") != "OUT-01" {
				t.Fatalf("staff sees another outlet's card: %v", x)
			}
			seen[get(x, "name").(string)] = true
		}
	}
	if len(seen) != 5 {
		t.Fatalf("two pages hold every card once: %v", seen)
	}
	if r := owner.must(200, "GET", "/api/v1/r/produk_galeri?limit=48&offset=0", nil); get(r.JSON, "total") != float64(8) || len(rowsOf(r)) != 8 {
		t.Fatalf("owner gallery page: %s", r.Body)
	}

	// a gallery view is saved, shared and read back as such; the staff member applies it under their own scope
	v := owner.must(201, "POST", "/api/v1/views/produk_galeri", map[string]any{"name": "Minuman", "view_type": "gallery", "sort": "nama",
		"filter_rows": []map[string]any{{"field": "kategori", "op": "in", "value": []string{"minuman"}}}, "shared_with": []string{"*"}})
	if get(v.JSON, "view_type") != "gallery" {
		t.Fatalf("gallery view: %s", v.Body)
	}
	found := false
	for _, x := range viewsOf(staff, "produk_galeri") {
		if get(x, "id") == get(v.JSON, "id") {
			found = get(x, "view_type") == "gallery" && get(x, "usable") == true
		}
	}
	if !found {
		t.Fatal("the shared gallery view is not listed as a usable gallery for the staff")
	}
	if r := staff.must(200, "GET", "/api/v1/r/produk_galeri?limit=48&view="+url.QueryEscape(get(v.JSON, "id").(string)), nil); get(r.JSON, "total") != float64(3) {
		t.Fatalf("the gallery view under the staff's scope: %s", r.Body)
	}
	if r := owner.do("POST", "/api/v1/views/produk_galeri", map[string]any{"name": "Mosaik", "view_type": "mosaic"}); r.Status != 422 ||
		!strings.Contains(string(r.Body), "gantt, gallery") {
		t.Fatalf("an unknown view type: %d %s", r.Status, r.Body)
	}
}
