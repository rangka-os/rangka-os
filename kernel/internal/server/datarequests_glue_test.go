package server

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0128 beside the features of waves 1-5: personal fields reached through a multilink's join table (0115),
// rename and merge of a subject (0124), tree and single subjects (0112), bulk edit runs and date-flow claims (0119,
// 0116), the access log (0123) and the password and richtext field types (0111).

const pdPersonRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pd_person
label: {id: Anggota}
naming: PD-{###}
title_field: full_name
sensitive: true
allow_rename: true
fields:
  - {name: full_name, type: data, label: {id: Nama}, required: true, personal: true, in_list: true}
  - {name: phone, type: phone, label: {id: HP}, personal: true}
  - {name: bio, type: richtext, label: {id: Profil}, personal: true}
  - {name: pin, type: password, label: {id: PIN portal}, personal: true}
  - {name: memo, type: richtext, label: {id: Memo}}
`

const pdProjectRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pd_project
label: {id: Proyek}
naming: PJ-{###}
fields:
  - {name: title, type: data, label: {id: Judul}}
  - {name: members, type: multilink, to: pd_person, label: {id: Anggota}}
  - {name: contact, type: data, label: {id: Kontak}, personal: true}
  - {name: memo, type: richtext, label: {id: Memo}}
`

const pdUnitRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pd_unit
label: {id: Unit}
naming: UN-{###}
title_field: head
tree: {parent: parent_unit}
fields:
  - {name: head, type: data, label: {id: Kepala}, personal: true}
  - {name: parent_unit, type: link, to: pd_unit, label: {id: Induk}}
`

const pdProfileRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pd_profile
label: {id: Profil usaha}
single: true
fields:
  - {name: owner_name, type: data, label: {id: Nama pemilik}, personal: true}
  - {name: city, type: data, label: {id: Kota}}
`

const pdName = "Sari & Putri Wulandari"

func pdGlueEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		for n, c := range map[string]string{"pd_person": pdPersonRK, "pd_project": pdProjectRK, "pd_unit": pdUnitRK, "pd_profile": pdProfileRK} {
			writeFile(t, filepath.Join(apps, "crm", "models", n+".rk"), c)
		}
	})
	e.login()
	return e
}

func pdRequest(e *env, kind, model, record string) string {
	e.t.Helper()
	return e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": kind, "model": model, "record": record, "requester": "Lewat WhatsApp"}).JSON["id"].(string)
}

func zipFiles(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = b
	}
	return out
}

func TestDataRequestErasureAcrossFeatures(t *testing.T) {
	e := pdGlueEnv(t)
	ctx := context.Background()
	p := e.must(201, "POST", "/api/v1/r/pd_person", map[string]any{"full_name": pdName, "phone": "081234567890",
		"bio": "<p>" + strings.ReplaceAll(pdName, "&", "&amp;") + " dari Bogor</p>", "pin": "rahasia-9", "memo": "<p>Anggota lama</p>"}).JSON["name"].(string)
	if h := sqlOne(t, e, "select pin from r_pd_person where name = $1", p); h == nil || !strings.HasPrefix(h.(string), "$2") {
		t.Fatalf("the PIN is stored hashed: %v", h)
	}
	// a project reaches the person through its multilink's join table (0115)
	pj := e.must(201, "POST", "/api/v1/r/pd_project", map[string]any{"title": "Renovasi", "members": []any{p}, "contact": pdName,
		"memo": "<p>Hubungi " + strings.ReplaceAll(pdName, "&", "&amp;") + " dulu</p>"}).JSON["name"].(string)
	// a bulk edit that set the person's name on the project (0119), a date-flow claim (0116)
	job := e.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "pd_project", "field": "contact", "value": pdName, "names": []any{pj}}).JSON["id"].(string)
	if _, err := e.s.DB.Exec(ctx, "insert into rk_flow_date_runs (org_id, flow, model, record, day) values ('kopi-senja', 'ulang_tahun', 'pd_person', $1, current_date)", p); err != nil {
		t.Fatal(err)
	}
	// a search by name over the sensitive list leaves the name in the access log (0123)
	e.must(200, "GET", "/api/v1/r/pd_person?q="+url.QueryEscape(pdName), nil)
	if q := sqlOne(t, e, "select data->>'q' from rk_audit where kind = 'access.list' and target = 'pd_person'"); q != pdName {
		t.Fatalf("access entry q: %v", q)
	}

	// the copy first: the multilinked project is in it, the PIN's hash is not, and it is an export in the access log
	acc := pdRequest(e, "access", "pd_person", p)
	sc := e.must(200, "GET", "/api/v1/data-requests/"+acc, nil).JSON
	if get(sc, "scope", "linked", 0, "model") != "pd_project" || get(sc, "scope", "linked", 0, "field") != "members" || get(sc, "scope", "linked", 0, "count") != 1.0 {
		t.Fatalf("scope through the multilink: %v", sc["scope"])
	}
	files := zipFiles(t, e.must(200, "GET", "/api/v1/data-requests/"+acc+"/export", nil).Body)
	if _, ok := files["data/pd_project/"+pj+".json"]; !ok {
		t.Fatalf("the multilinked project is not in the copy: %v", zipNames(files))
	}
	for n, b := range files {
		if bytes.Contains(b, []byte("$2a$")) || bytes.Contains(b, []byte("$2b$")) {
			t.Fatalf("%s holds a password hash", n)
		}
	}
	ex := auditLog(e, "kind=access.export&model=pd_person")
	if len(ex) != 1 || ex[0]["target"] != "pd_person" || get(ex[0], "data", "what") != "data_request" || get(ex[0], "data", "data_request") != acc ||
		get(ex[0], "data", "format") != "zip" || get(ex[0], "data", "rows") != 1.0 {
		t.Fatalf("the copy's access entry: %v", ex)
	}
	if n := len(auditLog(e, "kind=access.export&model=pd_project")); n != 0 {
		t.Fatalf("a model that is not sensitive was recorded: %d", n)
	}

	// the erasure
	er := pdRequest(e, "erasure", "pd_person", p)
	out := e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil).JSON
	if get(out, "outcome", "access_log") != 1.0 {
		t.Errorf("outcome: %v", out["outcome"])
	}
	rec := e.must(200, "GET", "/api/v1/r/pd_person/"+p, nil).JSON
	if !strings.HasPrefix(rec["full_name"].(string), "Dihapus-") || !strings.HasPrefix(rec["bio"].(string), "Dihapus-") || rec["phone"] != "" {
		t.Fatalf("subject after erasure: %v", rec)
	}
	if h := sqlOne(t, e, "select coalesce(pin, '') from r_pd_person where name = $1", p); h != "" {
		t.Errorf("the PIN's hash survived the erasure: %v", h)
	}
	prj := e.must(200, "GET", "/api/v1/r/pd_project/"+pj, nil).JSON
	if !strings.HasPrefix(prj["contact"].(string), "Dihapus-") || prj["memo"] != "<p>Hubungi [dihapus] dulu</p>" || len(asList(prj["members"])) != 1 {
		t.Fatalf("the multilinked project after erasure: %v", prj)
	}
	if v := sqlOne(t, e, "select value::text from rk_bulk_edits where id = $1", job); v != `"[dihapus]"` {
		t.Errorf("bulk edit value: %v", v)
	}
	if n := sqlOne(t, e, "select count(*) from rk_flow_date_runs where model = 'pd_person' and record = $1", p); n != int64(1) {
		t.Errorf("the date-flow claim holds a name only and stays: %v", n)
	}
	l := auditLog(e, "kind=access.list&model=pd_person")
	if len(l) == 0 || get(l[len(l)-1], "data", "q") != "[dihapus]" || get(l[len(l)-1], "data", "rows") != 1.0 {
		t.Fatalf("the access entry keeps its counts, not the name: %v", l)
	}
	if n := sqlOne(t, e, "select count(*) from rk_audit where org_id = 'kopi-senja' and strpos(data::text, $1) > 0", pdName); n != int64(0) {
		t.Errorf("%v audit entries still hold the name", n)
	}
}

func TestDataRequestRenameMergeTreeSingle(t *testing.T) {
	e := pdGlueEnv(t)
	mk := func(name string) string {
		return e.must(201, "POST", "/api/v1/r/pd_person", map[string]any{"full_name": name}).JSON["name"].(string)
	}
	a, b, c, d := mk("Andi Wijaya"), mk("Budi Santoso"), mk("Citra Lestari"), mk("Citra L.")

	// a rename: the open request follows the record; a refused one keeps the name it was handled under
	open := pdRequest(e, "access", "pd_person", a)
	closed := pdRequest(e, "access", "pd_person", a)
	e.must(200, "POST", "/api/v1/data-requests/"+closed+"/reject", map[string]any{"reason": "Identitas belum pasti"})
	e.must(200, "POST", "/api/v1/r/pd_person/"+a+"/rename", map[string]any{"name": "PD-ANDI"})
	if r := e.must(200, "GET", "/api/v1/data-requests/"+open, nil).JSON; r["record"] != "PD-ANDI" || get(r, "scope", "subject", "live") != true || r["title"] != "Andi Wijaya" {
		t.Fatalf("open request after a rename: %v", r)
	}
	if r := e.must(200, "GET", "/api/v1/data-requests/"+closed, nil).JSON; r["record"] != a {
		t.Fatalf("a refused request keeps its name: %v", r["record"])
	}
	e.must(200, "GET", "/api/v1/data-requests/"+open+"/export", nil)
	e.must(200, "POST", "/api/v1/data-requests/"+open+"/complete", nil)

	// a merge: the duplicate's open request moves to the record that now holds the person's data
	er := pdRequest(e, "erasure", "pd_person", c)
	e.must(200, "POST", "/api/v1/r/pd_person/"+c+"/rename", map[string]any{"name": d, "merge": true})
	if r := e.must(200, "GET", "/api/v1/data-requests/"+er, nil).JSON; r["record"] != d || get(r, "scope", "subject", "live") != true {
		t.Fatalf("open request after a merge: %v", r)
	}
	e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil)
	if n := e.must(200, "GET", "/api/v1/r/pd_person/"+d, nil).JSON["full_name"].(string); !strings.HasPrefix(n, "Dihapus-") {
		t.Fatalf("the merge target after the erasure: %v", n)
	}
	if n := e.must(200, "GET", "/api/v1/r/pd_person/"+b, nil).JSON["full_name"]; n != "Budi Santoso" {
		t.Fatalf("another person changed: %v", n)
	}

	// a tree subject: its children are other records of the same model, not reached; the tree stays as it was
	top := e.must(201, "POST", "/api/v1/r/pd_unit", map[string]any{"head": "Dewi Anggraini"}).JSON["name"].(string)
	sub := e.must(201, "POST", "/api/v1/r/pd_unit", map[string]any{"head": "Eko Prasetyo", "parent_unit": top}).JSON["name"].(string)
	tr := pdRequest(e, "erasure", "pd_unit", top)
	if s := e.must(200, "GET", "/api/v1/data-requests/"+tr, nil).JSON; get(s, "scope", "records") != 1.0 {
		t.Fatalf("tree scope: %v", s["scope"])
	}
	e.must(200, "POST", "/api/v1/data-requests/"+tr+"/complete", nil)
	child := e.must(200, "GET", "/api/v1/r/pd_unit/"+sub, nil).JSON
	if child["head"] != "Eko Prasetyo" || child["parent_unit"] != top {
		t.Fatalf("the child unit: %v", child)
	}
	if names := rowsOf(e.must(200, "GET", "/api/v1/r/pd_unit?descendants_of="+url.QueryEscape(top), nil)); len(names) == 0 {
		t.Fatalf("the tree lost its child")
	}

	// a single (settings) subject: its one record, named after the model
	one := e.must(201, "PUT", "/api/v1/r/pd_profile", map[string]any{"owner_name": "Fajar Nugroho", "city": "Bandung"}).JSON["name"].(string)
	sg := pdRequest(e, "erasure", "pd_profile", one)
	e.must(200, "POST", "/api/v1/data-requests/"+sg+"/complete", nil)
	prof := e.must(200, "GET", "/api/v1/r/pd_profile", nil).JSON
	if !strings.HasPrefix(prof["owner_name"].(string), "Dihapus-") || prof["city"] != "Bandung" {
		t.Fatalf("the settings record after the erasure: %v", prof)
	}
}
