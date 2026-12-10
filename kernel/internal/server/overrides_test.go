package server

import (
	"os"
	"path/filepath"
	"testing"
)

const pesanModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: x_pesan\nnaming: PSN-{####}\nlabel: {id: Pesan}\ntitle_field: judul\nfields:\n" +
	"  - {name: judul, type: data, label: {id: Judul}}\n" +
	"  - {name: pembeli, type: data, label: {id: Pembeli}, required: true}\n" +
	"  - {name: catatan, type: data, label: {id: Catatan}, read_only: true}\n" +
	"  - {name: status, type: data, label: {id: Status}}\n" +
	"  - {name: kode, type: data, label: {id: Kode}, locked: true}\n" +
	"  - {name: jumlah, type: currency, label: {id: Jumlah}}\n" +
	"permissions:\n  - {role: sales_rep, read: true, create: true, write: true}\n"

const pesanOverlay = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json\n" +
	"model: x_pesan\noverrides:\n" +
	"  pembeli: {required: false, label: {id: Nama pembeli}}\n" +
	"  catatan: {read_only: false, default: \"'baru'\", in_list: true}\n" +
	"  status: {required: true, hidden: true}\n" +
	"  kode: {read_only: true, help: {id: Diisi sistem}}\n" +
	"  jumlah: {required: true}\n"

// Contract 0126 over HTTP: the overrides are what /meta describes and what the kernel enforces on a save, and a change
// set that would loosen a locked field is invalid.
func TestFieldOverridesOverHTTP(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		if err := os.WriteFile(filepath.Join(apps, "crm", "models", "x_pesan.rk"), []byte(pesanModel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(site, "custom"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(site, "custom", "x_pesan.rk"), []byte(pesanOverlay), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()

	meta := e.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(meta, "models", "x_pesan", "overlay") != "custom/x_pesan.rk" {
		t.Fatalf("meta: the overlay is not merged: %v", get(meta, "models", "x_pesan"))
	}
	byName := map[string]any{}
	for _, f := range get(meta, "models", "x_pesan", "fields").([]any) {
		byName[get(f, "name").(string)] = f
	}
	if get(byName["pembeli"], "required") != false || get(byName["pembeli"], "label", "id") != "Nama pembeli" {
		t.Errorf("meta pembeli: %v", byName["pembeli"])
	}
	if get(byName["catatan"], "read_only") != false || get(byName["catatan"], "default") != "'baru'" || get(byName["catatan"], "in_list") != true {
		t.Errorf("meta catatan: %v", byName["catatan"])
	}
	if get(byName["status"], "required") != true || get(byName["status"], "hidden") != true {
		t.Errorf("meta status: %v", byName["status"])
	}
	if get(byName["kode"], "read_only") != true || get(byName["kode"], "locked") != true {
		t.Errorf("meta kode: %v", byName["kode"])
	}

	if get(byName["jumlah"], "required") != true {
		t.Errorf("meta jumlah: %v", byName["jumlah"])
	}

	// required by the overrides: status (a number is never empty, so jumlah's required asks nothing more of a save);
	// no longer required: pembeli
	bad := e.must(422, "POST", "/api/v1/r/x_pesan", map[string]any{"judul": "A"})
	errs := errorsOf(bad)
	if get(errs["status"], "code") != "required" {
		t.Fatalf("required overrides: %s", bad.Body)
	}
	if _, ok := errs["pembeli"]; ok {
		t.Fatalf("pembeli is still required: %s", bad.Body)
	}
	// the default applies, read_only: false lets a client write, read_only: true keeps the client out
	a := e.must(201, "POST", "/api/v1/r/x_pesan", map[string]any{"judul": "A", "status": "baru", "jumlah": 1000, "kode": "X1"}).JSON
	if a["catatan"] != "baru" || a["kode"] != "" || a["pembeli"] != "" {
		t.Fatalf("created: %v", a)
	}
	e.must(200, "PATCH", "/api/v1/r/x_pesan/"+a["name"].(string), map[string]any{"catatan": "kirim sore", "kode": "X2"})
	got := e.must(200, "GET", "/api/v1/r/x_pesan/"+a["name"].(string), nil).JSON
	if got["catatan"] != "kirim sore" || got["kode"] != "" {
		t.Fatalf("after update: %v", got)
	}

	// a change set that sets a default on the locked kode is invalid: the validator refuses it (field_locked). Turning
	// off jumlah's required is not: the app never required it, the company did (contract 0126 §3)
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Longgarkan kode",
		"ops": []any{map[string]any{"op": "replace", "path": "custom/x_pesan.rk", "content": "model: x_pesan\noverrides:\n  jumlah: {required: false}\n  kode: {default: \"'K'\"}\n"}}}).JSON
	r := e.do("POST", "/api/v1/changesets/"+cs["id"].(string)+"/preview", nil)
	v, _ := r.JSON["changeset"].(map[string]any)
	if r.Status != 409 || v["status"] != "invalid" {
		t.Fatalf("a loosening override: %d %s", r.Status, r.Body)
	}
	var locked []string
	for _, it := range get(v, "validation", "errors").([]any) {
		if get(it, "code") == "field_locked" {
			locked = append(locked, get(it, "path").(string))
		}
	}
	if len(locked) != 1 || locked[0] != "overrides/kode/default" {
		t.Errorf("field_locked errors: %v, want only overrides/kode/default", locked)
	}
}
