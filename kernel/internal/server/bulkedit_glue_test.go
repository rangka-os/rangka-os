package server

import (
	"os"
	"path/filepath"
	"testing"
)

// Contract 0119 beside 0111 (field types), 0115 (multilink) and 0112 (trees): which types a bulk edit sets, a multilink
// replaced through the record's save, and a tree's parent moved by a bulk edit through the cycle check.

const bulkTagModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: label_tag\nlabel: {id: Label}\nnaming: TAG-{####}\ntitle_field: nama\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n"

const bulkArtikelModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: artikel\nlabel: {id: Artikel}\nnaming: ART-{####}\ntitle_field: judul\nfields:\n" +
	"  - {name: judul, type: data, label: {id: Judul}, required: true}\n" +
	"  - {name: bagian, type: heading, label: {id: Isi}}\n" +
	"  - {name: isi, type: richtext, label: {id: Isi}}\n" +
	"  - {name: ringkas, type: markdown, label: {id: Ringkas}}\n" +
	"  - {name: kunci, type: password, label: {id: Kunci}}\n" +
	"  - {name: tags, type: multilink, to: label_tag, label: {id: Label}}\n"

const bulkLokasiModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: lokasi\nlabel: {id: Lokasi}\nnaming: LOK-{####}\ntitle_field: nama\ntree: {parent: induk, leaf_field: kelompok}\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: induk, type: link, to: lokasi, label: {id: Induk}}\n" +
	"  - {name: kelompok, type: check, label: {id: Kelompok}}\n"

func TestBulkEditFieldTypesMultilinkAndTree(t *testing.T) {
	_, owner, _, _, _ := approvalEnv(t, func(apps, site string) {
		for n, c := range map[string]string{"label_tag": bulkTagModel, "artikel": bulkArtikelModel, "lokasi": bulkLokasiModel} {
			if err := os.WriteFile(filepath.Join(apps, "core", "models", n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	tag := func(n string) string {
		return get(owner.must(201, "POST", "/api/v1/r/label_tag", map[string]any{"nama": n}).JSON, "name").(string)
	}
	kopi, promo, baru := tag("kopi"), tag("promo"), tag("baru")
	var arts []any
	for _, j := range []string{"Satu", "Dua"} {
		arts = append(arts, get(owner.must(201, "POST", "/api/v1/r/artikel", map[string]any{"judul": j, "tags": []string{kopi}}).JSON, "name"))
	}

	// password, richtext, markdown and heading are refused before anything is queued, like a field that does not exist
	for _, f := range []string{"kunci", "isi", "ringkas", "bagian"} {
		r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "artikel", "field": f, "value": "x", "names": arts})
		if r.Status != 422 || get(r.JSON, "errors", 0, "code") != "field_not_editable" {
			t.Fatalf("bulk edit of %s: %d %s", f, r.Status, r.Body)
		}
	}
	// a multilink is set as a whole list, checked once (an unknown name refuses the request) and saved per record
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "artikel", "field": "tags", "value": []string{"TAG-9999"}, "names": arts}); r.Status != 422 {
		t.Fatalf("an unknown tag: %d %s", r.Status, r.Body)
	}
	b := owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "artikel", "field": "tags", "value": []string{promo, baru}, "names": arts})
	if got := waitBulk(t, owner, get(b.JSON, "id").(string)); got["state"] != "done" || got["updated"] != float64(2) {
		t.Fatalf("multilink bulk edit: %v", got)
	}
	for _, n := range arts {
		l, _ := get(owner.must(200, "GET", "/api/v1/r/artikel/"+n.(string), nil).JSON, "tags").([]any)
		if len(l) != 2 || l[0] != promo || l[1] != baru {
			t.Fatalf("%s tags after the bulk edit: %v", n, l)
		}
	}

	// a tree's parent: a bulk edit moves each record through the save's cycle check (contract 0112 §2)
	loc := func(body map[string]any) string {
		return get(owner.must(201, "POST", "/api/v1/r/lokasi", body).JSON, "name").(string)
	}
	jawa := loc(map[string]any{"nama": "Jawa", "kelompok": true})
	bandung := loc(map[string]any{"nama": "Bandung", "kelompok": true, "induk": jawa})
	bali := loc(map[string]any{"nama": "Bali", "kelompok": true})
	gudang := loc(map[string]any{"nama": "Gudang", "induk": bali})
	// a leaf as the parent is refused up front: it does not depend on the record
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "lokasi", "field": "induk", "value": gudang, "names": []any{bali}}); r.Status != 422 ||
		get(r.JSON, "errors", 0, "code") != "tree_parent_not_group" {
		t.Fatalf("a leaf as parent: %d %s", r.Status, r.Body)
	}
	b = owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "lokasi", "field": "induk", "value": bandung, "names": []any{jawa, bali, gudang}})
	got := waitBulk(t, owner, get(b.JSON, "id").(string))
	if got["updated"] != float64(2) || got["failed"] != float64(1) {
		t.Fatalf("tree bulk edit: %v", got)
	}
	if e := bulkErrorsByName(got)[jawa]; e == nil || issueCode(e) != "tree_cycle" {
		t.Fatalf("Jawa under its own child: %v", got["errors"])
	}
	// the moved subtree answers under its new parent
	if r := owner.must(200, "GET", "/api/v1/r/lokasi?descendants_of="+bandung, nil); len(rowsOf(r)) != 2 {
		t.Fatalf("descendants of Bandung: %s", r.Body)
	}
}
