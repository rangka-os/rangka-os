package server

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0133: models that hold every field type, a child table, a tree, a single model and a workflow model, added
// to the crm app for the OpenAPI tests.
const apiSemuaModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: x_api_semua
label: {id: Semua tipe}
title_field: judul
allow_rename: true
fields:
  - {name: h_umum, type: heading, label: {id: Umum}}
  - {name: judul, type: data, label: {id: Judul}, required: true, pattern: "[A-Z][a-z ]+", min_length: 3, max_length: 40, message: {id: Judul diawali huruf besar}}
  - {name: catatan, type: text, label: {id: Catatan}}
  - {name: jumlah, type: int, label: {id: Jumlah}, min: 1, max: 500, default: "1"}
  - {name: berat, type: float, label: {id: Berat}}
  - {name: harga, type: currency, label: {id: Harga}}
  - {name: diskon, type: percent, label: {id: Diskon}, min: 0, max: 50.5}
  - {name: aktif, type: check, label: {id: Aktif}}
  - {name: jenis, type: select, label: {id: Jenis}, options: [{value: biasa, label: {id: Biasa}}, {value: khusus, label: {id: Khusus}}]}
  - {name: tanda, type: multiselect, label: {id: Tanda}, options: [{value: baru, label: {id: Baru}}, {value: lama, label: {id: Lama}}]}
  - {name: prospek, type: link, to: lead, label: {id: Prospek}}
  - {name: prospek_lain, type: multilink, to: lead, label: {id: Prospek lain}}
  - {name: model_rujukan, type: data, label: {id: Model rujukan}}
  - {name: rujukan, type: dynamic_link, model_field: model_rujukan, label: {id: Rujukan}}
  - {name: baris, type: table, of: x_api_baris, label: {id: Baris}}
  - {name: tanggal, type: date, label: {id: Tanggal}, min: "2026-01-01"}
  - {name: rentang, type: daterange, label: {id: Rentang}}
  - {name: waktu, type: datetime, label: {id: Waktu}}
  - {name: lama, type: duration, label: {id: Lama}}
  - {name: telepon, type: phone, label: {id: Telepon}}
  - {name: npwp, type: npwp, label: {id: NPWP}}
  - {name: berkas, type: attach, label: {id: Berkas}}
  - {name: foto, type: image, label: {id: Foto}}
  - {name: nilai, type: rating, label: {id: Nilai}}
  - {name: warna, type: color, label: {id: Warna}}
  - {name: data_lain, type: json, label: {id: Data lain}}
  - {name: ttd, type: signature, label: {id: Tanda tangan}}
  - {name: mata_uang, type: data, label: {id: Mata uang}}
  - {name: rate, type: float, label: {id: Kurs}}
  - {name: total_fx, type: money, currency_field: mata_uang, label: {id: Total valas}}
  - {name: lokasi, type: geo, label: {id: Lokasi}}
  - {name: jam, type: time, label: {id: Jam}, max: "21:00"}
  - {name: email, type: email, label: {id: Email}, required_if: "jenis == 'khusus'"}
  - {name: situs, type: url, label: {id: Situs}}
  - {name: pin, type: password, label: {id: PIN}, min_length: 4}
  - {name: profil, type: richtext, label: {id: Profil}}
  - {name: syarat, type: markdown, label: {id: Syarat}}
  - {name: sku, type: barcode, label: {id: SKU}, symbology: code128}
  - {name: tiket, type: barcode, label: {id: Tiket}, symbology: qr}
  - {name: rahasia, type: data, label: {id: Rahasia}, hidden_for: [sales_rep]}
  - {name: kredit, type: currency, label: {id: Kredit}, read_only_for: [sales_rep]}
  - {name: dobel, type: int, label: {id: Dobel}, compute: "jumlah * 2"}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
`

const apiBarisModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: x_api_baris
label: {id: Baris}
is_child: true
fields:
  - {name: barang, type: data, label: {id: Barang}, required: true}
  - {name: qty, type: int, label: {id: Qty}}
  - {name: rahasia_baris, type: data, label: {id: Rahasia baris}, hidden_for: [sales_rep]}
  - {name: sub, type: int, label: {id: Sub}, compute: "qty * 2"}
`

const apiPohonModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: x_api_pohon
label: {id: Pohon}
title_field: nama
tree: {parent: induk, leaf_field: kelompok}
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true}
  - {name: induk, type: link, to: x_api_pohon, label: {id: Induk}}
  - {name: kelompok, type: check, label: {id: Kelompok}}
  - {name: nilai, type: currency, label: {id: Nilai}}
`

const apiSetelanModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: x_api_setelan
label: {id: Setelan}
single: true
fields:
  - {name: nama_toko, type: data, label: {id: Nama toko}, required: true, default: "'Toko'"}
  - {name: batas, type: currency, label: {id: Batas}}
permissions:
  - {role: sales_manager, read: true, create: true, write: true}
`

// apiEnv is the owner's env with the contract 0133 models (and pengajuan, the workflow model of contract 0107).
func apiEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		for name, body := range map[string]string{"x_api_semua": apiSemuaModel, "x_api_baris": apiBarisModel, "x_api_pohon": apiPohonModel,
			"x_api_setelan": apiSetelanModel, "pengajuan": pengajuanModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", name+".rk"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	e.login()
	return e
}

// oasValidate runs testdata/openapi/validate_oas.py on docs: the OpenAPI 3.1 schema and the references. Without python3
// and jsonschema it skips, except on CI, which installs them.
func oasValidate(t *testing.T, docs ...map[string]any) {
	t.Helper()
	dir := t.TempDir()
	args := []string{filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "openapi", "validate_oas.py")}
	for i, d := range docs {
		b, _ := json.Marshal(d)
		p := filepath.Join(dir, "doc"+string(rune('a'+i))+".json")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, p)
	}
	py := os.Getenv("RANGKA_PYTHON")
	if py == "" {
		py = "python3"
	}
	out, err := exec.Command(py, args...).CombinedOutput()
	if ee, ok := err.(*exec.ExitError); (ok && ee.ExitCode() == 2) || (err != nil && !ok) {
		if os.Getenv("CI") != "" {
			t.Fatalf("validate_oas.py cannot run: %v %s", err, out)
		}
		t.Skipf("python3 with jsonschema unavailable: %v %s", err, out)
	}
	if err != nil {
		t.Fatalf("the document is not valid OpenAPI 3.1:\n%s", out)
	}
}

// conform checks an answer against the schema at pointer of doc, and that every key of every object in it is one the
// schema describes: the document is complete, not only permissive.
func conform(t *testing.T, doc map[string]any, pointer string, v any, what string) {
	t.Helper()
	b, _ := json.Marshal(doc)
	var plain any
	vb, _ := json.Marshal(v)
	_ = json.Unmarshal(vb, &plain)
	errs, err := schema.CheckIn(b, pointer, plain)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	for _, e := range errs {
		t.Errorf("%s: %s: %s", what, e.PathString(), e.Message)
	}
	var target any = doc
	for _, tok := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		target = target.(map[string]any)[strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")]
	}
	for _, k := range undocumented(doc, target, plain, "") {
		t.Errorf("%s: %s is not in the document", what, k)
	}
}

// undocumented lists the keys of v that schema s (resolved in doc) does not describe, for schemas that list properties.
func undocumented(doc map[string]any, s any, v any, at string) []string {
	sm, _ := s.(map[string]any)
	for sm != nil && sm["$ref"] != nil {
		sm = resolveRef(doc, sm["$ref"].(string))
	}
	if sm == nil {
		return nil
	}
	var out []string
	for _, k := range []string{"oneOf", "anyOf"} {
		if alts, ok := sm[k].([]any); ok {
			best := []string(nil)
			for i, alt := range alts {
				l := undocumented(doc, alt, v, at)
				if i == 0 || len(l) < len(best) {
					best = l
				}
			}
			out = append(out, best...)
		}
	}
	switch x := v.(type) {
	case map[string]any:
		props, ok := sm["properties"].(map[string]any)
		if !ok {
			return out
		}
		for _, k := range sortedKeysOf(x) {
			ps, known := props[k]
			if !known {
				out = append(out, at+"/"+k)
				continue
			}
			out = append(out, undocumented(doc, ps, x[k], at+"/"+k)...)
		}
	case []any:
		for _, it := range x {
			out = append(out, undocumented(doc, sm["items"], it, at+"/[]")...)
		}
	}
	return out
}

func resolveRef(doc map[string]any, ref string) map[string]any {
	var cur any = doc
	for _, tok := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		m, _ := cur.(map[string]any)
		cur = m[tok]
	}
	m, _ := cur.(map[string]any)
	return m
}

func sortedKeysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// okSchema is the pointer of an operation's answer with status code.
func okSchema(path, method, code string) string {
	esc := strings.ReplaceAll(path, "/", "~1")
	return "/paths/" + esc + "/" + method + "/responses/" + code + "/content/application~1json/schema"
}

func props(doc map[string]any, schemaName string) map[string]any {
	p, _ := get(doc, "components", "schemas", schemaName, "properties").(map[string]any)
	return p
}

func required(doc map[string]any, schemaName string) map[string]bool {
	out := map[string]bool{}
	l, _ := get(doc, "components", "schemas", schemaName).(map[string]any)["required"].([]any)
	for _, x := range l {
		out[x.(string)] = true
	}
	return out
}

func hasOp(doc map[string]any, path, method string) bool {
	p, _ := doc["paths"].(map[string]any)[path].(map[string]any)
	_, ok := p[method]
	return ok
}

// Contract 0133 §1-§4: the document describes every field type, the tree, single and workflow models, actions and flows
// for the caller, is valid OpenAPI 3.1, and the kernel's answers match it.
func TestOpenAPIEveryKindAndContract(t *testing.T) {
	e := apiEnv(t)
	owner := e.must(200, "GET", "/api/v1/openapi.json", nil)
	if owner.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("cache: %q", owner.Header.Get("Cache-Control"))
	}
	doc := owner.JSON
	golden(t, "kinds.json", doc)
	if get(doc, "info", "x-rangka-contract") != "0133" || get(doc, "components", "securitySchemes", "sessionCookie", "name") != "rk_session" {
		t.Fatalf("info or security: %v %v", doc["info"], get(doc, "components", "securitySchemes"))
	}

	// field types (contract 0111, 0115): a heading is no property, a password is write-only, a multilink a list
	read, in, upd := props(doc, "x_api_semua"), props(doc, "x_api_semuaInput"), props(doc, "x_api_semuaUpdate")
	for _, p := range []map[string]any{read, in, upd} {
		if _, ok := p["h_umum"]; ok {
			t.Fatal("a heading is in a schema")
		}
	}
	if get(in, "pin", "writeOnly") != true || get(read, "pin", "const") != "" {
		t.Fatalf("password: read %v, input %v", read["pin"], in["pin"])
	}
	if get(read, "prospek_lain", "type") != "array" || get(read, "prospek_lain", "maxItems") != float64(100) || get(read, "prospek_lain", "uniqueItems") != true {
		t.Fatalf("multilink: %v", read["prospek_lain"])
	}
	if get(read, "total_fx", "type") != "string" || get(read, "total_fx_idr", "type") != "integer" {
		t.Fatalf("money and its twin: %v %v", read["total_fx"], read["total_fx_idr"])
	}
	if get(in, "jumlah", "minimum") != float64(1) || get(in, "jumlah", "maximum") != float64(500) || get(in, "diskon", "maximum") != 50.5 {
		t.Fatalf("bounds: %v %v", in["jumlah"], in["diskon"])
	}
	if get(in, "judul", "anyOf", 1, "pattern") != "^(?:[A-Z][a-z ]+)$" || get(in, "judul", "maxLength") != float64(40) {
		t.Fatalf("text checks: %v", in["judul"])
	}
	if _, ok := in["dobel"]; ok {
		t.Fatal("a computed field is in the input")
	}
	if get(read, "dobel", "readOnly") != true || get(read, "baris", "items", "properties", "sub", "readOnly") != true {
		t.Fatalf("read-only: %v %v", read["dobel"], get(read, "baris"))
	}
	if req := required(doc, "x_api_semuaInput"); !req["judul"] || req["email"] || req["jumlah"] || len(required(doc, "x_api_semuaUpdate")) != 0 {
		t.Fatalf("required: %v / %v", req, required(doc, "x_api_semuaUpdate"))
	}
	if get(read, "jenis", "enum", 0) != "" || get(upd, "_if", "type") != "object" || get(in, "_occurred_at", "format") != "date-time" {
		t.Fatalf("select, _if, _occurred_at: %v %v %v", read["jenis"], upd["_if"], in["_occurred_at"])
	}
	if !hasOp(doc, "/api/v1/r/x_api_semua/{name}/rename", "post") {
		t.Fatal("allow_rename: no rename")
	}

	// a tree takes subtree filters and rolls up; a single model is GET and PUT on its path, nothing else
	listParams, _ := get(doc, "paths", "/api/v1/r/x_api_pohon", "get", "parameters").([]any)
	pj, _ := json.Marshal(listParams)
	if !strings.Contains(string(pj), "DescendantsOf") || !strings.Contains(string(pj), "AncestorsOf") {
		t.Fatalf("tree filters: %s", pj)
	}
	if strings.Contains(string(mustJSON(get(doc, "paths", "/api/v1/r/x_api_semua", "get", "parameters"))), "DescendantsOf") {
		t.Fatal("subtree filters on a model without tree")
	}
	if !hasOp(doc, "/api/v1/r/x_api_setelan", "get") || !hasOp(doc, "/api/v1/r/x_api_setelan", "put") || hasOp(doc, "/api/v1/r/x_api_setelan", "post") ||
		doc["paths"].(map[string]any)["/api/v1/r/x_api_setelan/{name}"] != nil || get(props(doc, "x_api_setelan"), "_unsaved", "type") != "boolean" {
		t.Fatalf("single: %v", get(doc, "paths", "/api/v1/r/x_api_setelan"))
	}

	// a workflow model moves by its transitions, not submit and cancel; actions and flows are listed for the owner
	if hasOp(doc, "/api/v1/r/pengajuan/{name}/submit", "post") || !hasOp(doc, "/api/v1/r/pengajuan/{name}/transitions", "get") {
		t.Fatal("workflow verbs")
	}
	if en := get(doc, "paths", "/api/v1/r/pengajuan/{name}/transition", "post", "requestBody", "content", "application/json", "schema", "properties", "transition", "enum"); len(en.([]any)) != 2 {
		t.Fatalf("transitions: %v", en)
	}
	if !hasOp(doc, "/api/v1/r/lead/{name}/actions/convert", "post") || !hasOp(doc, "/api/v1/flows/morning_follow_up/run", "post") ||
		!hasOp(doc, "/api/v1/flows/whatsapp_to_lead/run", "post") || !hasOp(doc, "/api/v1/r/sales_invoice/submit", "post") {
		t.Fatal("actions, flows or submit many missing for the owner")
	}

	// per caller: a sales rep sees no hidden field, cannot set a read-only-for field, and starts no connector flow
	rep := repEnv(t, e)
	repDoc := rep.must(200, "GET", "/api/v1/openapi.json", nil).JSON
	if _, ok := props(repDoc, "x_api_semua")["rahasia"]; ok {
		t.Fatal("a hidden field is in the rep's document")
	}
	if _, ok := get(props(repDoc, "x_api_semua"), "baris", "items", "properties").(map[string]any)["rahasia_baris"]; ok {
		t.Fatal("a hidden child field is in the rep's document")
	}
	if _, ok := props(repDoc, "x_api_semuaInput")["kredit"]; ok || get(props(repDoc, "x_api_semua"), "kredit", "readOnly") != true {
		t.Fatal("read_only_for: kredit")
	}
	if hasOp(repDoc, "/api/v1/flows/whatsapp_to_lead/run", "post") {
		t.Fatal("the rep may start a connector flow")
	}
	if repDoc["paths"].(map[string]any)["/api/v1/r/x_api_setelan"] != nil {
		t.Fatal("the rep sees a model it has no grant on")
	}
	// an integration key: its scopes, no flows, no transitions list
	_, key := mintKey(t, e, "sales_manager", "api:read:pengajuan", "api:write:pengajuan")
	keyDoc := key.must(200, "GET", "/api/v1/openapi.json", nil).JSON
	for p := range keyDoc["paths"].(map[string]any) {
		if !strings.Contains(p, "pengajuan") {
			t.Fatalf("a key outside its scopes sees %s", p)
		}
	}
	if hasOp(keyDoc, "/api/v1/r/pengajuan/{name}/transitions", "get") {
		t.Fatal("a key sees a route keys cannot call")
	}
	oasValidate(t, doc, repDoc, keyDoc)

	// the answers match the document (and every key in them is documented)
	body := map[string]any{"judul": "Uji semua", "catatan": "baris dua", "jumlah": 3, "berat": 1.5, "harga": 15000, "diskon": 10, "aktif": true,
		"jenis": "khusus", "tanda": []any{"baru"}, "prospek": "", "prospek_lain": []any{}, "tanggal": "2026-03-01", "rentang": map[string]any{"from": "2026-03-01", "to": "2026-03-05"},
		"waktu": "2026-03-01T08:00:00Z", "lama": "90", "telepon": "08123456789", "npwp": "", "nilai": 4, "warna": "#1a73e8", "data_lain": map[string]any{"a": 1},
		"mata_uang": "USD", "rate": 16000, "total_fx": "12.5", "lokasi": map[string]any{"lat": -6.2, "lng": 106.8}, "jam": "08:30",
		"email": "a@contoh.id", "situs": "https://contoh.id", "pin": "1234", "profil": "<p>Halo</p>", "syarat": "**ya**", "sku": "ABC-123", "tiket": "T1",
		"rahasia": "r", "kredit": 5, "baris": []any{map[string]any{"barang": "Kopi", "qty": 2, "rahasia_baris": "x"}}}
	conform(t, doc, "/components/schemas/x_api_semuaInput", body, "create body")
	created := e.must(201, "POST", "/api/v1/r/x_api_semua", body)
	conform(t, doc, okSchema("/api/v1/r/x_api_semua", "post", "201"), created.JSON, "create")
	name := created.JSON["name"].(string)
	conform(t, doc, okSchema("/api/v1/r/x_api_semua", "get", "200"), e.must(200, "GET", "/api/v1/r/x_api_semua", nil).JSON, "list")
	conform(t, doc, okSchema("/api/v1/r/x_api_semua", "get", "200"), e.must(200, "GET", "/api/v1/r/x_api_semua?children=true&sort=-jumlah&filter="+url.QueryEscape("jumlah > 1"), nil).JSON, "list with children")
	conform(t, doc, okSchema("/api/v1/r/x_api_semua/{name}", "get", "200"), e.must(200, "GET", "/api/v1/r/x_api_semua/"+name, nil).JSON, "get")
	patch := map[string]any{"catatan": "diubah", "_if": map[string]any{"jumlah": 3}}
	conform(t, doc, "/components/schemas/x_api_semuaUpdate", patch, "update body")
	conform(t, doc, okSchema("/api/v1/r/x_api_semua/{name}", "patch", "200"), e.must(200, "PATCH", "/api/v1/r/x_api_semua/"+name, patch).JSON, "update")
	conform(t, doc, okSchema("/api/v1/aggregate/x_api_semua", "get", "200"), e.must(200, "GET", "/api/v1/aggregate/x_api_semua?fn=count,sum:harga&group=jenis", nil).JSON, "aggregate")
	conform(t, repDoc, okSchema("/api/v1/r/x_api_semua/{name}", "get", "200"), rep.must(200, "GET", "/api/v1/r/x_api_semua/"+name, nil).JSON, "the rep's get")
	renamed := e.must(200, "POST", "/api/v1/r/x_api_semua/"+name+"/rename", map[string]any{"name": "SEMUA-BARU"})
	conform(t, doc, okSchema("/api/v1/r/x_api_semua/{name}/rename", "post", "200"), renamed.JSON, "rename")

	// errors: 401, 404, 409, 422 and 400 as the shared responses say
	errSchema := "/components/schemas/Error"
	conform(t, doc, errSchema, (&env{t: t, ts: e.ts}).must(401, "GET", "/api/v1/r/x_api_semua", nil).JSON, "401")
	conform(t, doc, errSchema, e.must(404, "GET", "/api/v1/r/x_api_semua/TIDAK-ADA", nil).JSON, "404")
	conform(t, doc, errSchema, e.must(409, "PATCH", "/api/v1/r/x_api_semua/SEMUA-BARU", map[string]any{"_if": map[string]any{"jumlah": 9}}).JSON, "409")
	conform(t, doc, errSchema, e.must(400, "GET", "/api/v1/r/x_api_semua?filter="+url.QueryEscape("jumlah >"), nil).JSON, "400")
	conform(t, doc, "/components/responses/ValidationFailed/content/application~1json/schema",
		e.must(422, "POST", "/api/v1/r/x_api_semua", map[string]any{"catatan": "tanpa judul"}).JSON, "422")
	conform(t, doc, errSchema, rep.must(403, "GET", "/api/v1/r/x_api_setelan", nil).JSON, "403")

	// single, tree, workflow, flows, submit many, action, delete
	conform(t, doc, okSchema("/api/v1/r/x_api_setelan", "get", "200"), e.must(200, "GET", "/api/v1/r/x_api_setelan", nil).JSON, "single before saving")
	conform(t, doc, "/components/schemas/x_api_setelanInput", map[string]any{"batas": 100000}, "single body")
	conform(t, doc, okSchema("/api/v1/r/x_api_setelan", "put", "201"), e.must(201, "PUT", "/api/v1/r/x_api_setelan", map[string]any{"batas": 100000}).JSON, "single first save")
	conform(t, doc, okSchema("/api/v1/r/x_api_setelan", "put", "200"), e.must(200, "PUT", "/api/v1/r/x_api_setelan", map[string]any{"batas": 5}).JSON, "single save")
	root := e.must(201, "POST", "/api/v1/r/x_api_pohon", map[string]any{"nama": "Akar", "kelompok": true}).JSON["name"].(string)
	e.must(201, "POST", "/api/v1/r/x_api_pohon", map[string]any{"nama": "Daun", "induk": root, "nilai": 7})
	conform(t, doc, okSchema("/api/v1/r/x_api_pohon", "get", "200"), e.must(200, "GET", "/api/v1/r/x_api_pohon?descendants_of="+root, nil).JSON, "subtree")
	conform(t, doc, okSchema("/api/v1/aggregate/x_api_pohon", "get", "200"), e.must(200, "GET", "/api/v1/aggregate/x_api_pohon?fn=sum:nilai&group=name&rollup=1", nil).JSON, "roll-up")
	draft := e.must(201, "POST", "/api/v1/r/pengajuan", map[string]any{"perihal": "Uji"}).JSON["name"].(string)
	conform(t, doc, okSchema("/api/v1/r/pengajuan/{name}/transitions", "get", "200"), e.must(200, "GET", "/api/v1/r/pengajuan/"+draft+"/transitions", nil).JSON, "transitions")
	conform(t, doc, okSchema("/api/v1/r/pengajuan/{name}/transition", "post", "200"),
		e.must(200, "POST", "/api/v1/r/pengajuan/"+draft+"/transition", map[string]any{"transition": "setujui"}).JSON, "transition")
	conform(t, doc, okSchema("/api/v1/flows/morning_follow_up/run", "post", "200"), e.must(200, "POST", "/api/v1/flows/morning_follow_up/run", map[string]any{}).JSON, "flow")
	conform(t, doc, okSchema("/api/v1/r/sales_invoice/submit", "post", "200"),
		e.must(200, "POST", "/api/v1/r/sales_invoice/submit", map[string]any{"names": []any{"DRAFT-TIDAKADA"}}).JSON, "submit many")
	lead := e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Budi", "phone": "081234567890"}).JSON["name"].(string)
	if r := e.do("POST", "/api/v1/r/lead/"+lead+"/actions/convert", map[string]any{}); r.Status == 200 || r.Status == 202 {
		conform(t, doc, okSchema("/api/v1/r/lead/{name}/actions/convert", "post", strconv.Itoa(r.Status)), r.JSON, "action")
	} else {
		conform(t, doc, errSchema, r.JSON, "action refusal")
	}
	e.must(204, "DELETE", "/api/v1/r/x_api_semua/SEMUA-BARU", nil)

	// every model the document lists: its list (with table rows), one record and its totals match their schemas
	models, rows := 0, 0
	for _, p := range sortedKeysOf(doc["paths"].(map[string]any)) {
		model, ok := strings.CutPrefix(p, "/api/v1/r/")
		if !ok || strings.Contains(model, "/") || !hasOp(doc, p, "get") {
			continue
		}
		if !hasOp(doc, p+"/{name}", "get") { // a single model
			conform(t, doc, okSchema(p, "get", "200"), e.must(200, "GET", p, nil).JSON, "GET "+p)
			continue
		}
		list := e.must(200, "GET", p+"?limit=5&children=true", nil).JSON
		conform(t, doc, okSchema(p, "get", "200"), list, "GET "+p)
		models++
		for _, row := range list["data"].([]any) {
			rows++
			n := row.(map[string]any)["name"].(string)
			conform(t, doc, okSchema(p+"/{name}", "get", "200"), e.must(200, "GET", p+"/"+url.PathEscape(n), nil).JSON, "GET "+p+"/"+n)
		}
		conform(t, doc, okSchema("/api/v1/aggregate/"+model, "get", "200"), e.must(200, "GET", "/api/v1/aggregate/"+model, nil).JSON, "aggregate "+model)
	}
	if models < 10 || rows < 10 {
		t.Fatalf("checked %d models and %d records: the seed changed?", models, rows)
	}
}

// Contract 0133 §5: GET /api/v1/docs is the caller's document as a page, with no script; an integration key does not
// reach it.
func TestOpenAPIDocsPage(t *testing.T) {
	e := apiEnv(t)
	r := e.must(200, "GET", "/api/v1/docs", nil)
	page := string(r.Body)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") || !strings.Contains(r.Header.Get("Content-Security-Policy"), "default-src 'none'") ||
		r.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("headers: %v", r.Header)
	}
	for _, want := range []string{`<html lang="id">`, "Dokumentasi API", "Unduh openapi.json", "/api/v1/r/x_api_semua/{name}", "x_api_semua.create",
		"Skema <code>x_api_semuaInput</code>", "hanya ditulis", "/api/v1/flows/morning_follow_up/run", "Lewati ke isi"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	if strings.Contains(page, "<script") || strings.Contains(page, "h_umum") {
		t.Fatal("the page carries a script or a heading field")
	}
	rep := repEnv(t, e)
	if strings.Contains(string(rep.must(200, "GET", "/api/v1/docs", nil).Body), ">rahasia<") {
		t.Fatal("the rep's page names a hidden field")
	}
	_, key := mintKey(t, e, "sales_manager", "api:read:customer")
	key.must(403, "GET", "/api/v1/docs", nil)
	(&env{t: t, ts: e.ts}).must(401, "GET", "/api/v1/docs", nil)
}

// golden compares doc with testdata/openapi/<file>, byte for byte; UPDATE_GOLDEN=1 writes it.
func golden(t *testing.T, file string, doc map[string]any) {
	t.Helper()
	p := filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "openapi", file)
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	_ = enc.Encode(doc)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(p, []byte(buf.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (UPDATE_GOLDEN=1 writes it)", err)
	}
	if string(want) != buf.String() {
		t.Fatalf("openapi.json differs from testdata/openapi/%s; review the change and run with UPDATE_GOLDEN=1", file)
	}
}
