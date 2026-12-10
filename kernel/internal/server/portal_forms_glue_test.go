package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Public web forms (contract 0129) beside overlay overrides (0126), personal fields (0128), the access log (0123), the
// IP allowlist (0114), data patches (0134) and the OpenAPI document (0133).

const saran = "/p/kopi-senja/saran"

// saranEnv is formsEnv with a second site form, saran, over prospek, an overlay on prospek and a site patches/ folder.
func saranEnv(t *testing.T, overlay string) *env {
	t.Helper()
	e := formsEnv(t, func(dir string) {
		os.WriteFile(filepath.Join(dir, "site", "portal", "saran.rk"), []byte(`type: intake
model: prospek
label: {id: Saran}
visitor:
  name: {field: nama, required: true}
  phone: {field: hp}
fields:
  - {field: pesan, required: true}
  - {field: email}
  - {field: skor}
thanks: {id: Terima kasih atas sarannya.}
consent: {id: Saya setuju data saya dipakai untuk menjawab saran ini.}
`), 0o644)
		os.MkdirAll(filepath.Join(dir, "site", "custom"), 0o755)
		os.WriteFile(filepath.Join(dir, "site", "custom", "prospek.rk"), []byte(overlay), 0o644)
		// a site has no data patches (contract 0134 §1): a patches/ folder there is not read
		os.MkdirAll(filepath.Join(dir, "site", "patches"), 0o755)
		os.WriteFile(filepath.Join(dir, "site", "patches", "isi_hp.rk"), []byte("name: isi_hp\nsince: 1.0.0\nsteps:\n  - {find_all: prospek, as: rows}\n"), 0o644)
	})
	e.must(201, "POST", "/api/v1/portal/saran/open", map[string]any{})
	return e
}

// The form reads the merged model: an overlay's personal marks the field in /data, its required makes the form ask
// for it, its read_only keeps the visitor from writing it; a submit into a sensitive model writes no access entry.
func TestPortalFormOverlayPersonalSensitive(t *testing.T) {
	e := saranEnv(t, "model: prospek\nsensitive: true\noverrides:\n  hp: {personal: true}\n  email: {required: true}\n  skor: {read_only: true}\n")
	base := fixedNow()
	e.later(base, 3*time.Second)
	d := e.at("10.6.0.1").must(200, "GET", saran+"/data", nil).JSON
	if get(d, "visitor", "phone", "personal") != true {
		t.Errorf("hp, personal by the overlay, is not marked: %v", d["visitor"])
	}
	var email, skor map[string]any
	for _, f := range d["fields"].([]any) {
		switch get(f, "name") {
		case "email":
			email = f.(map[string]any)
		case "skor":
			skor = f.(map[string]any)
		}
	}
	if email == nil || email["required"] != true {
		t.Errorf("email, required by the overlay, is not required in the form: %v", email)
	}
	if skor != nil {
		t.Errorf("skor, read-only by the overlay, is offered to the visitor: %v", skor)
	}
	submit := func(addr string, fields map[string]any) *resp {
		t.Helper()
		b := map[string]any{"visitor": map[string]any{"name": "Rina", "phone": "081234567890"}, "fields": fields, "consent": true,
			"form": e.formAt(saran, addr, base)}
		return e.at(addr).do("POST", saran+"/submit", b)
	}
	if r := submit("10.6.0.2", map[string]any{"pesan": "Tambah menu"}); r.Status != 400 || code(r) != "portal_required" || get(r.JSON, "error", "key") != "email" {
		t.Fatalf("submit without the overlay's required email = %d %s", r.Status, r.Body)
	}
	before := auditCount(e, "access.list") + auditCount(e, "access.view")
	if r := submit("10.6.0.3", map[string]any{"pesan": "Tambah menu", "email": "rina@contoh.test", "skor": 99}); r.Status != 201 {
		t.Fatalf("submit = %d %s", r.Status, r.Body)
	}
	if n := e.scalar(`select count(*) from rk_audit where kind like 'access.%'`); n != int64(before) {
		t.Errorf("a visitor's submit wrote access entries: %v -> %v", before, n)
	}
	if n := e.scalar(`select count(*) from r_prospek where org_id = 'kopi-senja' and email = 'rina@contoh.test' and skor = 0`); n != int64(1) {
		t.Errorf("the record (skor unwritten): %v", n)
	}
}

// Public routes are not behind the IP allowlist: a visitor at an address the owner's role may not use still submits,
// while the owner at that address cannot open Halaman publik nor propose a form. A site patches/ folder is not read,
// and the public routes are not in the data API's OpenAPI document.
func TestPortalFormIPAllowlistPatchesOpenAPI(t *testing.T) {
	e := saranEnv(t, "model: prospek\n")
	base := fixedNow()
	e.later(base, 3*time.Second)
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	e.hdr = office
	e.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"owner": []any{"10.20.0.0/16"}}})

	b := map[string]any{"visitor": map[string]any{"name": "Rina"}, "fields": map[string]any{"pesan": "Dari rumah"}, "consent": true,
		"form": e.formAt(saran, "203.0.113.7", base)}
	if r := e.at("203.0.113.7").do("POST", saran+"/submit", b); r.Status != 201 {
		t.Fatalf("a visitor outside the allowlist: %d %s", r.Status, r.Body)
	}
	e.hdr = home
	if r := e.do("GET", "/api/v1/portal", nil); r.Status != 403 || code(r) != "ip_not_allowed" {
		t.Fatalf("the owner's Halaman publik from home = %d %s", r.Status, r.Body)
	}
	cs := map[string]any{"title": "Formulir baru", "ops": []any{map[string]any{"op": "create", "path": "portal/baru.rk",
		"content": "type: intake\nmodel: prospek\nlabel: {id: Baru}\nfields:\n  - {field: pesan, required: true}\nthanks: {id: Ok.}\n"}}}
	if r := e.do("POST", "/api/v1/changesets", cs); r.Status != 403 || code(r) != "ip_not_allowed" {
		t.Fatalf("the owner's builder from home = %d %s", r.Status, r.Body)
	}

	e.hdr = office
	for _, p := range e.must(200, "GET", "/api/v1/patches", nil).JSON["patches"].([]any) {
		t.Errorf("a site patch is listed: %v", p)
	}
	site := map[string]any{"title": "Perbaikan situs", "ops": []any{map[string]any{"op": "create", "path": "patches/isi_hp.rk",
		"content": "name: isi_hp\nsince: 1.0.0\nsteps:\n  - {find_all: prospek, as: rows}\n"}}}
	if r := e.do("POST", "/api/v1/changesets", site); r.Status/100 != 4 {
		t.Errorf("a site patches/ change set = %d %s", r.Status, r.Body)
	}
	doc := e.must(200, "GET", "/api/v1/openapi.json", nil).JSON
	for path := range doc["paths"].(map[string]any) {
		if strings.HasPrefix(path, "/p/") || strings.Contains(path, "portal") || strings.Contains(path, "upload") {
			t.Errorf("a public form route is in the data API document: %s", path)
		}
	}
}
