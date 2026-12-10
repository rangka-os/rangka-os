package server

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/imports"
)

// Contract 0126 beside waves 1-5 and 0132: an override's required, read_only and default apply to imports, personal:
// true from an overlay makes a field personal data (0128), an overridden label is the dashboard's word (0122) and goes
// through the translation files (0125).

const tamuModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: x_tamu\nnaming: TM-{####}\nlabel: {id: Tamu}\ntitle_field: nama\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: hp, type: phone, label: {id: HP}}\n" +
	"  - {name: kota, type: link, to: x_kota, label: {id: Kota}}\n" +
	"  - {name: sumber, type: data, label: {id: Sumber}}\n" +
	"  - {name: catatan, type: data, label: {id: Catatan}}\n" +
	"  - {name: kode, type: data, label: {id: Kode}}\n"

const kotaModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: x_kota\nnaming: KT-{##}\nlabel: {id: Kota}\ntitle_field: kota_nama\nfields:\n" +
	"  - {name: kota_nama, type: data, label: {id: Nama kota}}\n"

const tamuOverlay = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json\n" +
	"model: x_tamu\noverrides:\n" +
	"  hp: {personal: true, label: {id: Nomor WA}, help: {id: Diawali 08}}\n" +
	"  kota: {label: {id: Kota asal}}\n" +
	"  sumber: {required: true}\n" +
	"  catatan: {default: \"'tamu baru'\"}\n" +
	"  kode: {read_only: true}\n"

const tamuImport = importSchema + "import.json\nname: x_tamu_upsert\nlabel: {id: Tamu}\nmodel: x_tamu\nmode: upsert\nmatch: nama\n" +
	"map:\n  nama: Nama\n  hp: HP\n  kode: Kode\n  sumber: Sumber\n"

const tamuDashboard = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/dashboard.json\n" +
	"name: x_tamu_kota\nlabel: {id: Tamu per kota}\nwidgets:\n" +
	"  - {name: per_kota, type: chart, chart: bar, label: {id: Per kota}, model: x_tamu, group_by: kota}\n"

const tamuTranslations = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/translation.json\n" +
	"language: en\ntexts:\n  Nomor WA: WhatsApp number\n"

func overridesGlueEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		writeFile(t, filepath.Join(apps, "crm", "models", "x_tamu.rk"), tamuModel)
		writeFile(t, filepath.Join(apps, "crm", "models", "x_kota.rk"), kotaModel)
		writeFile(t, filepath.Join(apps, "crm", "dashboards", "x_tamu_kota.rk"), tamuDashboard)
		writeFile(t, filepath.Join(site, "custom", "x_tamu.rk"), tamuOverlay)
		writeFile(t, filepath.Join(site, "imports", "x_tamu_upsert.rk"), tamuImport)
		writeFile(t, filepath.Join(site, "translations", "en.rk"), tamuTranslations)
	})
	e.login()
	return e
}

func TestOverridesApplyToImports(t *testing.T) {
	e := overridesGlueEnv(t)
	// the template asks for sumber: the company made it required
	reg := e.s.Engine.Reg()
	tpl := imports.BuildTemplate(reg, reg.Imports["x_tamu_upsert"], time.Now())
	req := map[string]bool{}
	for _, c := range tpl.Columns {
		req[c.Header] = c.Required
	}
	if !req["Sumber"] || req["Kode"] {
		t.Fatalf("template columns: %+v", tpl.Columns)
	}
	// required: a row without Sumber is a row error; the commit writes nothing
	bad := e.uploadForm("/api/v1/imports/x_tamu_upsert", "tamu.csv", []byte("Nama,HP,Kode,Sumber\nAnis,081234567801,K-1,\n"), nil)
	if bad.Status != 200 || len(bad.JSON["errors"].([]any)) != 1 || get(bad.JSON, "errors", 0, "column") != "Sumber" {
		t.Fatalf("required override in a preview: %d %s", bad.Status, bad.Body)
	}
	// default and read_only: the new record gets the company's default, the file's Kode is not written
	pv := e.uploadForm("/api/v1/imports/x_tamu_upsert", "tamu.csv", []byte("Nama,HP,Kode,Sumber\nBayu,081234567802,K-2,Iklan\n"), nil)
	if pv.Status != 200 || pv.JSON["created"] != 1.0 || len(pv.JSON["errors"].([]any)) != 0 {
		t.Fatalf("create preview: %d %s", pv.Status, pv.Body)
	}
	name := e.must(200, "POST", "/api/v1/imports/x_tamu_upsert/"+pv.JSON["id"].(string)+"/commit", nil).JSON["records"].([]any)[0].(string)
	rec := e.must(200, "GET", "/api/v1/r/x_tamu/"+name, nil).JSON
	if rec["catatan"] != "tamu baru" || rec["kode"] != "" || rec["sumber"] != "Iklan" {
		t.Fatalf("imported record: %v", rec)
	}
	// an update: Kode stays read-only, so only the phone changes
	pv = e.uploadForm("/api/v1/imports/x_tamu_upsert", "tamu.csv", []byte("Nama,HP,Kode,Sumber\nBayu,081234567899,K-9,Iklan\n"), nil)
	if pv.Status != 200 || pv.JSON["updated"] != 1.0 || len(get(pv.JSON, "changes", 0, "fields").([]any)) != 1 ||
		get(pv.JSON, "changes", 0, "fields", 0, "field") != "hp" {
		t.Fatalf("update preview: %d %s", pv.Status, pv.Body)
	}
	e.must(200, "POST", "/api/v1/imports/x_tamu_upsert/"+pv.JSON["id"].(string)+"/commit", nil)
	if rec = e.must(200, "GET", "/api/v1/r/x_tamu/"+name, nil).JSON; rec["hp"] != "081234567899" || rec["kode"] != "" {
		t.Fatalf("updated record: %v", rec)
	}
}

func TestOverridesPersonalLabelsLocale(t *testing.T) {
	e := overridesGlueEnv(t)
	// personal: true from the overlay: the model is a subject of personal data requests and the erasure clears hp
	p := e.must(201, "POST", "/api/v1/r/x_tamu", map[string]any{"nama": "Citra", "hp": "081234567803", "sumber": "Teman"}).JSON["name"].(string)
	er := pdRequest(e, "erasure", "x_tamu", p)
	e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil)
	if rec := e.must(200, "GET", "/api/v1/r/x_tamu/"+p, nil).JSON; rec["hp"] == "081234567803" || rec["nama"] != "Citra" {
		t.Fatalf("after the erasure: %v", rec)
	}

	// the dashboard names an empty link group with the overridden label
	e.must(201, "POST", "/api/v1/r/x_tamu", map[string]any{"nama": "Dodi", "sumber": "Iklan"})
	d := e.must(200, "GET", "/api/v1/dashboards/x_tamu_kota", nil).JSON
	labels := []string{}
	for _, pt := range get(d, "widgets", 0, "data").([]any) {
		labels = append(labels, get(pt, "label").(string))
	}
	if len(labels) == 0 || labels[0] != "Tanpa kota asal" {
		t.Fatalf("dashboard groups: %v", labels)
	}

	// an English reader: the override's word goes through translations/en.rk; its note is listed as missing
	e.must(200, "PUT", "/api/v1/me/locale", map[string]any{"language": "en"})
	m := e.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(m, "translations", "Nomor WA") != "WhatsApp number" {
		t.Fatalf("translations: %v", m["translations"])
	}
	for _, f := range get(m, "models", "x_tamu", "fields").([]any) {
		if get(f, "name") == "hp" && (get(f, "label", "id") != "Nomor WA" || get(f, "help", "id") != "Diawali 08") {
			t.Fatalf("hp in meta: %v", f)
		}
	}
	missing := map[string]string{}
	for _, x := range e.must(200, "GET", "/api/v1/translations/missing", nil).JSON["missing"].([]any) {
		missing[get(x, "text").(string)] = strings.Join(func() []string {
			var w []string
			for _, s := range get(x, "where").([]any) {
				w = append(w, s.(string))
			}
			return w
		}(), ",")
	}
	if _, ok := missing["Nomor WA"]; ok {
		t.Fatalf("a translated override is listed: %v", missing)
	}
	if !strings.Contains(missing["Diawali 08"], "custom/x_tamu.rk") || !strings.Contains(missing["Kota asal"], "custom/x_tamu.rk") {
		t.Fatalf("the overrides' untranslated words: %v", missing)
	}
}
