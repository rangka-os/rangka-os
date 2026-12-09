package server

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Contract 0120 beside 0111 (password, heading, richtext), 0112 (trees, single models), 0115 (multilink) and the
// saved view types of 0112 and 0118.

const wilayahModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: wilayah\nlabel: {id: Wilayah}\nnaming: WIL-{####}\ntitle_field: nama\ntree: {parent: induk}\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: induk, type: link, to: wilayah, label: {id: Induk}}\n"

const kunjunganWModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: kunjungan_w\nlabel: {id: Kunjungan}\nnaming: KJW-{####}\ntitle_field: nama\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: wilayah, type: link, to: wilayah, label: {id: Wilayah}}\n" +
	"  - {name: nilai, type: currency, label: {id: Nilai}}\n" +
	"  - {name: rincian, type: heading, label: {id: Rincian}}\n" +
	"  - {name: catatan, type: richtext, label: {id: Catatan}}\n" +
	"  - {name: pin, type: password, label: {id: PIN}}\n" +
	"  - {name: tags, type: multilink, to: wilayah, label: {id: Juga di}}\n"

const targetWModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: target_w\nlabel: {id: Target}\nsingle: true\nfields:\n" +
	"  - {name: target, type: currency, label: {id: Target}, default: \"0\"}\n"

const ringkasReport = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json\n" +
	"name: ringkas_kunjungan\nlabel: {id: Ringkas kunjungan}\ntype: query\nmodels: [kunjungan_w, target_w]\n" +
	"query: select k.wilayah, sum(k.nilai) as total, max(t.target) as target, count(k.catatan) as bercatatan from kunjungan_w k cross join target_w t group by k.wilayah order by k.wilayah\n" +
	"columns:\n  - {name: wilayah, format: link, to: wilayah}\n  - {name: total, format: currency, total: true}\n  - {name: target, format: currency}\n  - {name: bercatatan, format: int}\n"

func reportOnly(name, query string) string {
	return "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json\n" +
		"name: " + name + "\nlabel: {id: Uji}\ntype: query\nmodels: [kunjungan_w]\nquery: " + query + "\ncolumns: [{name: x}]\n"
}

func TestReportsWithFieldTypesTreesAndSingles(t *testing.T) {
	t.Setenv("RANGKA_CHROMIUM", "off")
	owner, _ := scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for n, c := range map[string]string{"wilayah": wilayahModel, "kunjungan_w": kunjunganWModel, "target_w": targetWModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(site, "reports")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for n, c := range map[string]string{"ringkas_kunjungan": ringkasReport,
			"baca_pin":  reportOnly("baca_pin", "select pin as x from kunjungan_w"),
			"baca_tags": reportOnly("baca_tags", "select tags as x from kunjungan_w")} {
			if err := os.WriteFile(filepath.Join(dir, n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	wil := func(nama, induk string) string {
		body := map[string]any{"nama": nama}
		if induk != "" {
			body["induk"] = induk
		}
		return get(owner.must(201, "POST", "/api/v1/r/wilayah", body).JSON, "name").(string)
	}
	jawa := wil("Jawa", "")
	bandung, bogor := wil("Bandung", jawa), wil("Bogor", jawa)
	for _, k := range []map[string]any{
		{"nama": "A", "wilayah": bandung, "nilai": 100, "catatan": "<p>ramai</p>", "pin": "1234", "tags": []string{bogor}},
		{"nama": "B", "wilayah": bandung, "nilai": 50},
		{"nama": "C", "wilayah": bogor, "nilai": 25, "tags": []string{bandung, jawa}},
	} {
		owner.must(201, "POST", "/api/v1/r/kunjungan_w", k)
	}
	owner.must(201, "PUT", "/api/v1/r/target_w", map[string]any{"target": 500})

	// pivot axes: a multilink, a password and a heading are refused (a multilink would count a row once per name, so
	// totals would no longer add up to the list's count); so are a password value and a pivot of a single model
	for _, q := range []string{"rows=tags&values=count", "rows=pin&values=count", "rows=rincian&values=count", "cols=tags&values=count", "values=sum:pin"} {
		if r := owner.do("GET", "/api/v1/pivot/kunjungan_w?"+q, nil); r.Status != 400 {
			t.Fatalf("pivot %s: %d %s", q, r.Status, r.Body)
		}
	}
	if r := owner.do("GET", "/api/v1/pivot/target_w?values=sum:target", nil); r.Status != 400 || !strings.Contains(string(r.Body), "single") {
		t.Fatalf("pivot of a single model: %d %s", r.Status, r.Body)
	}
	// rows by a tree link group each record flat (no roll-up up the tree): Jawa holds no row of its own
	p := owner.must(200, "GET", "/api/v1/pivot/kunjungan_w?rows=wilayah&values=sum:nilai,count", nil)
	var keys []string
	for _, rk := range p.JSON["row_keys"].([]any) {
		keys = append(keys, get(rk, "labels", 0).(string))
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "Bandung,Bogor" || get(p.JSON, "total", "sum:nilai") != float64(175) || p.JSON["count"] != float64(3) {
		t.Fatalf("pivot by a tree link: %v %s", keys, p.Body)
	}

	// a query report reads a single model (one row) beside a model with a richtext; the password and the multilink are
	// not columns of the view layer, so a statement naming them fails
	r := owner.must(200, "GET", "/api/v1/reports/ringkas_kunjungan", nil)
	rows := r.JSON["rows"].([]any)
	if len(rows) != 2 || get(r.JSON, "totals", "total") != float64(175) {
		t.Fatalf("ringkas: %s", r.Body)
	}
	for _, row := range rows {
		if row.([]any)[2] != float64(500) {
			t.Fatalf("the single model's target in every row: %s", r.Body)
		}
	}
	if row := rows[0].([]any); row[0] != bandung || row[3] != float64(1) {
		t.Fatalf("Bandung row (one visit with a note): %v", row)
	}
	for _, n := range []string{"baca_pin", "baca_tags"} {
		if r := owner.do("GET", "/api/v1/reports/"+n, nil); r.Status != 422 || get(r.JSON, "error", "code") != "report_failed" {
			t.Fatalf("%s: %d %s", n, r.Status, r.Body)
		}
	}

	// saved views: pivot beside tree on a tree model, and a pivot view checked like the pivot
	tv := owner.must(201, "POST", "/api/v1/views/wilayah", map[string]any{"name": "Pohon", "view_type": "tree"})
	pv := owner.must(201, "POST", "/api/v1/views/wilayah", map[string]any{"name": "Per induk", "view_type": "pivot",
		"pivot": map[string]any{"rows": []any{"induk"}, "values": []any{"count"}}})
	if get(tv.JSON, "view_type") != "tree" || get(pv.JSON, "view_type") != "pivot" {
		t.Fatalf("tree and pivot views: %s %s", tv.Body, pv.Body)
	}
	owner.must(201, "POST", "/api/v1/views/kunjungan_w", map[string]any{"name": "Per wilayah", "view_type": "pivot",
		"pivot": map[string]any{"rows": []any{"wilayah"}, "values": []any{"sum:nilai"}}})
	if r := owner.do("POST", "/api/v1/views/kunjungan_w", map[string]any{"name": "Per tag", "view_type": "pivot",
		"pivot": map[string]any{"rows": []any{"tags"}, "values": []any{"count"}}}); r.Status != 422 {
		t.Fatalf("a pivot view by a multilink: %d %s", r.Status, r.Body)
	}
	if r := owner.do("POST", "/api/v1/views/kunjungan_w", map[string]any{"name": "Pohon", "view_type": "tree"}); r.Status != 422 {
		t.Fatalf("a tree view on a model without tree: %d %s", r.Status, r.Body)
	}
}
