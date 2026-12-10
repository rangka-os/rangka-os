package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0108 (server scripts) beside waves 1-9: a password never reaches a script (0111), rk.find takes
// descendant_of and rk.get reads a settings model (0112), a bulk edit (0119) and an import (0132) run validate per
// record, a rename or merge (0124) and an erasure (0128) run no script, an erasure scrubs the run log, a script's read
// of a sensitive model is an access entry (0123), a script that throws lands in the error log with its request id
// (0131), and api scripts sit behind the IP allowlist (0114).

const anggotaRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: anggota
label: {id: Anggota}
naming: AGT-{###}
title_field: nama
sensitive: true
allow_rename: true
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true, personal: true, in_list: true}
  - {name: kota, type: data, label: {id: Kota}, in_list: true}
  - {name: pin, type: password, label: {id: PIN}}
  - {name: wilayah, type: link, to: wilayah, label: {id: Wilayah}}
permissions:
  - {role: owner, read: true, create: true, write: true, delete: true, export: true, rename: true, import: true}
  - {role: sales_manager, read: true}
`

const wilayahRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: wilayah
label: {id: Wilayah}
title_field: nama
tree: {parent: induk, leaf_field: kelompok}
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true}
  - {name: induk, type: link, to: wilayah, label: {id: Induk}}
  - {name: kelompok, type: check, label: {id: Kelompok}}
permissions:
  - {role: sales_manager, read: true}
`

const aturanAnggotaRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: aturan_anggota
label: {id: Aturan anggota}
single: true
fields:
  - {name: kota_wajib, type: data, label: {id: Kota wajib}}
permissions:
  - {role: sales_manager, read: true}
`

const anggotaKotaImportRK = importSchema + `import.json
name: anggota_kota
label: {id: Kota anggota}
model: anggota
mode: update
match: nama
map:
  nama: Nama
  kota: Kota
`

const anggotaBaruImportRK = importSchema + `import.json
name: anggota_baru
label: {id: Anggota baru}
model: anggota
map:
  nama: Nama
  kota: Kota
`

var glueScripts = map[string]string{
	"cek_anggota.rk": scriptHead + "script: cek_anggota\nmodel: anggota\non: validate\n",
	"cek_anggota.js": `function validate(doc, ctx) {
  rk.log("cek " + doc.nama);
  if (doc.pin !== "") return { error: "PIN terlihat oleh skrip", field: "pin" };
  if (ctx.before && ctx.before.pin !== "") return { error: "PIN lama terlihat oleh skrip", field: "pin" };
  const atur = rk.get("aturan_anggota");
  if (atur && atur.kota_wajib && doc.kota !== atur.kota_wajib) return { error: "Kota harus " + atur.kota_wajib, field: "kota" };
  if (doc.nama.startsWith("Terkunci") && ctx.before && doc.kota !== ctx.before.kota) return { error: "Kota anggota ini dikunci skrip.", field: "kota" };
}`,
	"cari_anggota.rk": scriptHead + "script: cari_anggota\non: api\nrun_as: sales_manager\n",
	"cari_anggota.js": `function api(body, ctx) {
  switch (body.case) {
    case "pin": return rk.find("anggota", "", { limit: 200 }).map(function (r) { return r.pin; });
    case "under": return rk.find("anggota", "descendant_of(wilayah, '" + body.root + "')", {}).map(function (r) { return r.nama; }).sort();
    case "settings": return rk.get("aturan_anggota");
    case "one": return rk.get("anggota", body.name);
    case "throw": throw new Error("gagal untuk " + body.who);
  }
}`,
}

const glueGrants = `
scripts:
  grants:
    - {role: sales_manager, call: [rekap, uji_larangan, cari_anggota]}
    - {role: owner, call: [rekap, uji_larangan, cari_anggota]}
`

func scriptGlueEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		all := map[string]string{}
		for k, v := range testScripts {
			all[k] = v
		}
		for k, v := range glueScripts {
			all[k] = v
		}
		writeTree(t, filepath.Join(site, "scripts"), all)
		writeTree(t, filepath.Join(apps, "crm", "models"), map[string]string{"pengajuan.rk": pengajuanModel, "crew_ledger.rk": ledgerModel,
			"anggota.rk": anggotaRK, "wilayah.rk": wilayahRK, "aturan_anggota.rk": aturanAnggotaRK})
		writeFile(t, filepath.Join(site, "imports", "anggota_kota.rk"), anggotaKotaImportRK)
		writeFile(t, filepath.Join(site, "imports", "anggota_baru.rk"), anggotaBaruImportRK)
		appendFile(t, filepath.Join(site, "system.rk"), glueGrants)
	})
	e.login()
	return e
}

func (e *env) scriptRunCount(script string) int64 {
	e.t.Helper()
	return sqlOne(e.t, e, "select count(*) from rk_script_runs where script = $1", script).(int64)
}

func TestScriptsPasswordsTreesAndSettings(t *testing.T) {
	e := scriptGlueEnv(t)
	wil := func(nama, induk string, group bool) string {
		return get(e.must(201, "POST", "/api/v1/r/wilayah", map[string]any{"nama": nama, "induk": induk, "kelompok": group}).JSON, "name").(string)
	}
	jawa := wil("Jawa", "", true)
	barat := wil("Jawa Barat", jawa, false)
	bali := wil("Bali", "", false)

	// a password is "" in the record a script sees, in ctx.before and in rk.find, as in a flow (0111 §2)
	a := get(e.must(201, "POST", "/api/v1/r/anggota", map[string]any{"nama": "Ani", "kota": "Bogor", "pin": "rahasia-1234", "wilayah": barat}).JSON, "name").(string)
	e.must(201, "POST", "/api/v1/r/anggota", map[string]any{"nama": "Bagus", "kota": "Denpasar", "pin": "rahasia-5678", "wilayah": bali})
	e.must(200, "PATCH", "/api/v1/r/anggota/"+a, map[string]any{"kota": "Depok"})
	r := e.do("POST", "/api/v1/m/cari_anggota", map[string]any{"case": "pin"})
	if r.Status != 200 || string(r.Body) != `["",""]` {
		t.Fatalf("pins through rk.find: %d %s", r.Status, r.Body)
	}

	// rk.find takes descendant_of on a link to a tree model (0112 §3)
	if r := e.do("POST", "/api/v1/m/cari_anggota", map[string]any{"case": "under", "root": jawa}); r.Status != 200 || string(r.Body) != `["Ani"]` {
		t.Fatalf("descendant_of in rk.find: %d %s", r.Status, r.Body)
	}

	// rk.get of a settings model: its defaults before the first save, then the saved record, which a validate reads
	if r := e.must(200, "POST", "/api/v1/m/cari_anggota", map[string]any{"case": "settings"}).JSON; r["_unsaved"] != true || r["name"] != "aturan_anggota" || r["kota_wajib"] != "" {
		t.Fatalf("unsaved settings: %v", r)
	}
	e.must(201, "PUT", "/api/v1/r/aturan_anggota", map[string]any{"kota_wajib": "Bogor"})
	if r := e.must(200, "POST", "/api/v1/m/cari_anggota", map[string]any{"case": "settings"}).JSON; r["_unsaved"] != nil || r["kota_wajib"] != "Bogor" {
		t.Fatalf("saved settings: %v", r)
	}
	if err := scriptFailed(t, e.do("POST", "/api/v1/r/anggota", map[string]any{"nama": "Citra", "kota": "Depok"}), "cek_anggota"); err["field"] != "kota" {
		t.Fatalf("settings in validate: %v", err)
	}
	e.must(201, "POST", "/api/v1/r/anggota", map[string]any{"nama": "Citra", "kota": "Bogor"})
}

func TestScriptsInBulkEditImportAndRename(t *testing.T) {
	e := scriptGlueEnv(t)
	locked := get(e.must(201, "POST", "/api/v1/r/anggota", map[string]any{"nama": "Terkunci Ani", "kota": "Bogor"}).JSON, "name").(string)
	free := get(e.must(201, "POST", "/api/v1/r/anggota", map[string]any{"nama": "Budi", "kota": "Bogor"}).JSON, "name").(string)

	// a bulk edit saves each record: the validate script refuses one row, the other is saved (0119 §3)
	b := e.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "anggota", "field": "kota", "value": "Medan", "names": []any{locked, free}})
	got := waitBulk(t, e, get(b.JSON, "id").(string))
	if got["state"] != "done" || got["updated"] != 1.0 || got["failed"] != 1.0 {
		t.Fatalf("bulk edit: %v", got)
	}
	if be := bulkErrorsByName(got)[locked]; be == nil || be["code"] != "script_failed" || be["message"] != "Kota anggota ini dikunci skrip." {
		t.Fatalf("bulk edit error of %s: %v", locked, got["errors"])
	}
	if k := e.must(200, "GET", "/api/v1/r/anggota/"+free, nil).JSON["kota"]; k != "Medan" {
		t.Fatalf("the other record: %v", k)
	}

	// an update import saves each row: its preview (a dry run) reports the refused row on its row and column, the
	// commit is refused, and nothing is written
	csv := []byte("Nama,Kota\nTerkunci Ani,Solo\nBudi,Solo\n")
	pv := e.uploadForm("/api/v1/imports/anggota_kota", "kota.csv", csv, nil)
	errs, _ := pv.JSON["errors"].([]any)
	if pv.Status != 200 || pv.JSON["updated"] != 1.0 || len(errs) != 1 || get(errs, 0, "row") != 2.0 || get(errs, 0, "column") != "Kota" ||
		get(errs, 0, "message") != "Kota anggota ini dikunci skrip." {
		t.Fatalf("update import preview: %d %s", pv.Status, pv.Body)
	}
	if r := e.do("POST", "/api/v1/imports/anggota_kota/"+pv.JSON["id"].(string)+"/commit", nil); r.Status != 422 || errCode(r) != "import_errors" {
		t.Fatalf("update import commit: %d %s", r.Status, r.Body)
	}
	if k := e.must(200, "GET", "/api/v1/r/anggota/"+free, nil).JSON["kota"]; k != "Medan" {
		t.Fatalf("a refused import wrote: %v", k)
	}

	// a create import: a script's refusal is the row's, reported like a validation error, not the request's failure
	e.must(201, "PUT", "/api/v1/r/aturan_anggota", map[string]any{"kota_wajib": "Bogor"})
	nv := e.uploadForm("/api/v1/imports/anggota_baru", "baru.csv", []byte("Nama,Kota\nDewi,Bogor\nEka,Solo\n"), nil)
	nerrs, _ := nv.JSON["errors"].([]any)
	if nv.Status != 200 || len(nerrs) != 1 || get(nerrs, 0, "row") != 3.0 || get(nerrs, 0, "column") != "Kota" || get(nerrs, 0, "message") != "Kota harus Bogor" {
		t.Fatalf("create import preview: %d %s", nv.Status, nv.Body)
	}
	if r := e.do("POST", "/api/v1/imports/anggota_baru/"+nv.JSON["id"].(string)+"/commit", nil); r.Status != 422 || errCode(r) != "import_errors" {
		t.Fatalf("create import commit: %d %s", r.Status, r.Body)
	}
	e.must(200, "PUT", "/api/v1/r/aturan_anggota", map[string]any{"kota_wajib": ""})

	// a rename or a merge changes no field: no script runs (and the validate that would refuse a changed city is quiet)
	before := e.scriptRunCount("cek_anggota")
	e.must(200, "POST", "/api/v1/r/anggota/"+locked+"/rename", map[string]any{"name": "AGT-ANI"})
	e.must(200, "POST", "/api/v1/r/anggota/"+free+"/rename", map[string]any{"name": "AGT-ANI", "merge": true})
	if n := e.scriptRunCount("cek_anggota"); n != before {
		t.Fatalf("script runs on rename and merge: %d, then %d", before, n)
	}
}

func TestScriptsAccessLogErrorLogAndErasure(t *testing.T) {
	e := scriptGlueEnv(t)
	const name = "Sari Wulandari Skrip"
	p := get(e.must(201, "POST", "/api/v1/r/anggota", map[string]any{"nama": name, "kota": "Bogor"}).JSON, "name").(string)

	// rk.get and rk.find on a sensitive model are access entries of the run's identity, what: script
	e.must(200, "POST", "/api/v1/m/cari_anggota", map[string]any{"case": "one", "name": p})
	e.must(200, "POST", "/api/v1/m/cari_anggota", map[string]any{"case": "pin"})
	actor := "script:cari_anggota (run_as sales_manager)"
	view := auditLog(e, "kind=access.view&model=anggota")
	if len(view) != 1 || view[0]["actor"] != actor || get(view[0], "data", "what") != "script" || get(view[0], "data", "script") != "cari_anggota" ||
		get(view[0], "data", "actor_kind") != "script" || view[0]["summary"] != "Skrip cari_anggota membaca anggota "+p {
		t.Fatalf("access.view: %v", view)
	}
	list := auditLog(e, "kind=access.list&model=anggota")
	if len(list) != 1 || list[0]["actor"] != actor || get(list[0], "data", "rows") != 1.0 || list[0]["summary"] != "Skrip cari_anggota mencari anggota" {
		t.Fatalf("access.list: %v", list)
	}
	// a non-sensitive read (the settings model) records nothing
	e.must(200, "POST", "/api/v1/m/cari_anggota", map[string]any{"case": "settings"})
	if l := auditLog(e, "kind=access.view&model=aturan_anggota"); len(l) != 0 {
		t.Fatalf("settings read logged: %v", l)
	}

	// a script that throws: 422 to its caller, and one error log entry (source script) with the request id
	full := httptest.NewServer(e.s.httpHandler())
	t.Cleanup(full.Close)
	r := e.doFull(full, "POST", "/api/v1/m/cari_anggota", "req-script-throw-1", map[string]any{"case": "throw", "who": name})
	scriptFailed(t, r, "cari_anggota")
	groups := e.errorGroups("?source=script")
	if len(groups) != 1 {
		t.Fatalf("script error groups: %v", groups)
	}
	g := groups[0].(map[string]any)
	if g["kind"] != "cari_anggota" || g["code"] != "script_failed" || g["last_request_id"] != "req-script-throw-1" || g["level"] != "error" {
		t.Fatalf("script error group: %v", g)
	}
	if open := e.must(200, "GET", "/api/v1/system/errors", nil).JSON["open"].(map[string]any); open["script"] != 1.0 {
		t.Fatalf("open counts: %v", open)
	}
	// a validate's own refusal is an answer, not a failure: no entry
	e.must(201, "PUT", "/api/v1/r/aturan_anggota", map[string]any{"kota_wajib": "Bogor"})
	scriptFailed(t, e.do("POST", "/api/v1/r/anggota", map[string]any{"nama": "Lain", "kota": "Solo"}), "cek_anggota")
	if n := len(e.errorGroups("?source=script")); n != 1 {
		t.Fatalf("a refusal entered the error log: %d groups", n)
	}
	e.must(200, "PUT", "/api/v1/r/aturan_anggota", map[string]any{"kota_wajib": ""})

	// the erasure runs no script (it anonymises in place), and scrubs the name from every run's log and error
	if n := sqlOne(t, e, "select count(*) from rk_script_runs where strpos(log || error, $1) > 0", name); n == int64(0) {
		t.Fatal("no run logged the name: the erasure below proves nothing")
	}
	before := e.scriptRunCount("cek_anggota")
	er := pdRequest(e, "erasure", "anggota", p)
	out := e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil).JSON
	if n, _ := get(out, "outcome", "script_runs").(float64); n < 2 {
		t.Errorf("outcome: %v", out["outcome"])
	}
	if n := sqlOne(t, e, "select count(*) from rk_script_runs where strpos(log || error, $1) > 0", name); n != int64(0) {
		t.Fatalf("runs still quoting the subject: %v", n)
	}
	if n := e.scriptRunCount("cek_anggota"); n != before {
		t.Fatalf("the erasure ran the validate script: %d, then %d", before, n)
	}
	if !strings.HasPrefix(e.must(200, "GET", "/api/v1/r/anggota/"+p, nil).JSON["nama"].(string), "Dihapus-") {
		t.Fatal("the subject was not anonymised")
	}
}

func TestScriptAPIBehindIPAllowlist(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := scriptGlueEnv(t)
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	e.hdr = office
	e.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"owner": []any{"10.20.0.0/16"}}})
	e.must(200, "POST", "/api/v1/m/cari_anggota", map[string]any{"case": "settings"})
	e.hdr = home
	if r := e.do("POST", "/api/v1/m/cari_anggota", map[string]any{"case": "settings"}); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
		t.Fatalf("api script from outside the list: %d %s", r.Status, r.Body)
	}
	for _, p := range []string{"/api/v1/scripts", "/api/v1/scripts/cari_anggota/runs"} {
		if r := e.do("GET", p, nil); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("GET %s from outside the list: %d %s", p, r.Status, r.Body)
		}
	}
}
