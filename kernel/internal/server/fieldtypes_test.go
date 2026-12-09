package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tokoModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: x_toko\nnaming: TKO-{####}\nlabel: {id: Toko}\ntitle_field: nama\nfields:\n" +
	"  - {name: h_info, type: heading, label: {id: Info toko}}\n" +
	"  - {name: nama, type: data, label: {id: Nama}, in_list: true}\n" +
	"  - {name: kode, type: data, label: {id: Kode}, pattern: '[A-Z]{2}[0-9]{4}', message: {id: Kode dua huruf lalu empat angka}}\n" +
	"  - {name: buka, type: time, label: {id: Jam buka}, max: '12:00'}\n" +
	"  - {name: situs, type: url, label: {id: Situs}}\n" +
	"  - {name: pin, type: password, label: {id: PIN}, min_length: 4}\n" +
	"  - {name: profil, type: richtext, label: {id: Profil}}\n" +
	"  - {name: tutup, type: check, label: {id: Tutup}}\n" +
	"  - {name: kapasitas, type: int, label: {id: Kapasitas}, read_only_if: tutup}\n" +
	"permissions:\n  - {role: sales_rep, read: true, create: true, write: true}\n"

const leadChecks = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json\n" +
	"model: lead\nchecks:\n  phone: {pattern: '08[0-9]{8,11}', message: {id: Nomor HP diawali 08}}\n"

// errorsOf maps a 422 body's errors by field.
func errorsOf(r *resp) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, x := range r.JSON["errors"].([]any) {
		m := x.(map[string]any)
		out[m["field"].(string)] = m
	}
	return out
}

// Contract 0111 over HTTP: the new types, a field's checks and its message, an overlay's checks, read_only_if and a
// write-only password.
func TestFieldTypesOverHTTP(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		if err := os.WriteFile(filepath.Join(apps, "crm", "models", "x_toko.rk"), []byte(tokoModel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(site, "custom"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(site, "custom", "lead.rk"), []byte(leadChecks), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()

	meta := e.must(200, "GET", "/api/v1/meta", nil).JSON
	fields := get(meta, "models", "x_toko", "fields").([]any)
	if get(fields[0], "type") != "heading" {
		t.Fatalf("meta: the heading is not described: %v", fields[0])
	}
	for _, f := range get(meta, "models", "lead", "fields").([]any) {
		if get(f, "name") == "phone" && get(f, "pattern") != "08[0-9]{8,11}" {
			t.Fatalf("meta: the overlay's check is not on the field: %v", f)
		}
	}

	bad := e.must(422, "POST", "/api/v1/r/x_toko", map[string]any{"nama": "Toko A", "kode": "A1"})
	errs := errorsOf(bad)
	if get(errs["kode"], "code") != "pattern" || get(errs["kode"], "message") != "Kode dua huruf lalu empat angka" {
		t.Fatalf("pattern: %s", bad.Body)
	}
	// a password's text is checked before it is hashed, with the values' own errors (bad_value)
	bad = e.must(422, "POST", "/api/v1/r/x_toko", map[string]any{"nama": "Toko A", "pin": "12"})
	if get(errorsOf(bad)["pin"], "message") != "PIN minimal 4 karakter" {
		t.Fatalf("password text check: %s", bad.Body)
	}
	bad = e.must(422, "POST", "/api/v1/r/x_toko", map[string]any{"nama": "Toko A", "buka": "13:00"})
	if get(errorsOf(bad)["buka"], "message") != "Jam buka maksimal 12:00" {
		t.Fatalf("max: %s", bad.Body)
	}
	if r := e.must(422, "POST", "/api/v1/r/x_toko", map[string]any{"nama": "Toko A", "situs": "javascript:alert(1)"}); get(errorsOf(r)["situs"], "code") != "bad_value" {
		t.Fatalf("url: %s", r.Body)
	}

	created := e.must(201, "POST", "/api/v1/r/x_toko", map[string]any{"nama": "Toko A", "kode": "AB1234", "buka": "8.00", "situs": "tokoa.id",
		"pin": "4321", "profil": `<p onmouseover="x()">Halo</p><script>alert(1)</script>`, "kapasitas": 20}).JSON
	name := created["name"].(string)
	if created["pin"] != "" || created["buka"] != "08:00" || created["situs"] != "https://tokoa.id" || created["profil"] != "<p>Halo</p>" {
		t.Fatalf("created: %v", created)
	}
	if _, ok := created["h_info"]; ok {
		t.Fatalf("a heading has a value: %v", created)
	}
	if got := e.must(200, "GET", "/api/v1/r/x_toko/"+name, nil); strings.Contains(string(got.Body), "$2a$") || got.JSON["pin"] != "" {
		t.Fatalf("a read carries the password: %s", got.Body)
	}

	// read_only_if on the stored record
	e.must(200, "PATCH", "/api/v1/r/x_toko/"+name, map[string]any{"tutup": true, "kapasitas": 30})
	r := e.must(422, "PATCH", "/api/v1/r/x_toko/"+name, map[string]any{"kapasitas": 40})
	if get(errorsOf(r)["kapasitas"], "code") != "read_only" || get(errorsOf(r)["kapasitas"], "message") != "Kapasitas tidak bisa diubah saat ini" {
		t.Fatalf("read_only_if: %s", r.Body)
	}
	e.must(200, "PATCH", "/api/v1/r/x_toko/"+name, map[string]any{"kapasitas": 30, "nama": "Toko A2"})

	// the overlay's check on an app field
	r = e.must(422, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Andi", "phone": "+62812"})
	if get(errorsOf(r)["phone"], "message") != "Nomor HP diawali 08" {
		t.Fatalf("overlay check: %s", r.Body)
	}
	e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Andi", "phone": "081234567890"})
}
