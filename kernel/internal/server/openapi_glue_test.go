package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0133 beside overlay overrides (0126), personal fields (0128), sensitive models (0123) and the IP allowlist
// (0114): the document describes the merged model and says which data is personal or logged when read.
func TestOpenAPIOverlayPersonalSensitive(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		for name, body := range map[string]string{"x_api_semua": apiSemuaModel, "x_api_baris": apiBarisModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", name+".rk"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.MkdirAll(filepath.Join(site, "custom"), 0o755); err != nil {
			t.Fatal(err)
		}
		overlay := "model: x_api_semua\nsensitive: true\noverrides:\n" +
			"  catatan: {required: true, label: {id: Catatan wajib}}\n" +
			"  telepon: {read_only: true, personal: true}\n" +
			"  judul: {default: \"'Baru'\"}\n"
		if err := os.WriteFile(filepath.Join(site, "custom", "x_api_semua.rk"), []byte(overlay), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	doc := e.must(200, "GET", "/api/v1/openapi.json", nil).JSON
	read, in := props(doc, "x_api_semua"), props(doc, "x_api_semuaInput")
	if get(read, "catatan", "title") != "Catatan wajib" || !required(doc, "x_api_semuaInput")["catatan"] {
		t.Errorf("the overridden label and required are not in the schemas: %v %v", read["catatan"], required(doc, "x_api_semuaInput"))
	}
	if required(doc, "x_api_semuaInput")["judul"] {
		t.Error("judul has the overlay's default, yet the create requires it")
	}
	if get(read, "telepon", "readOnly") != true || in["telepon"] != nil || props(doc, "x_api_semuaUpdate")["telepon"] != nil {
		t.Errorf("the overridden read_only: read %v, input %v", read["telepon"], in["telepon"])
	}
	if get(read, "telepon", "x-rangka-personal") != true || !strings.Contains(get(read, "telepon", "description").(string), "Personal data") {
		t.Errorf("telepon is not marked personal: %v", read["telepon"])
	}
	if read["catatan"].(map[string]any)["x-rangka-personal"] != nil {
		t.Error("a field nobody marked personal is marked")
	}
	if get(doc, "components", "schemas", "x_api_semua", "x-rangka-sensitive") != true {
		t.Error("the sensitive model is not marked")
	}
	if d, _ := get(doc, "components", "responses", "Forbidden", "description").(string); !strings.Contains(d, "ip_not_allowed") {
		t.Errorf("Forbidden does not name ip_not_allowed: %q", d)
	}
	if get(doc, "components", "schemas", "Error", "properties", "error", "properties", "address") == nil {
		t.Error("Error does not describe ip_not_allowed's address")
	}
	oasValidate(t, doc)
	// the answers still match the document with its extensions
	created := e.must(201, "POST", "/api/v1/r/x_api_semua", map[string]any{"catatan": "isi"}).JSON
	if created["judul"] != "Baru" {
		t.Errorf("the overlay's default: %v", created["judul"])
	}
	conform(t, doc, okSchema("/api/v1/r/x_api_semua", "post", "201"), created, "create")
	conform(t, doc, okSchema("/api/v1/r/x_api_semua/{name}", "get", "200"), e.must(200, "GET", "/api/v1/r/x_api_semua/"+created["name"].(string), nil).JSON, "get")
	e.must(422, "POST", "/api/v1/r/x_api_semua", map[string]any{"judul": "Tanpa catatan"})
}
