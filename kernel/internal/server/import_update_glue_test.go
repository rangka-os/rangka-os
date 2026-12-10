package server

import (
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0132 beside waves 1-5: an update import's review of a sensitive model is an access entry (0123), a
// previewed record renamed or merged away since is import_stale at commit (0124), and an erasure (0128) scrubs the
// subject's values from the entry's review, plan and targets.

const pdPhoneImportRK = importSchema + `import.json
name: pd_person_phone
label: {id: HP anggota}
model: pd_person
mode: update
match: full_name
map:
  full_name: Nama
  phone: HP
`

func importGlueEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		writeFile(t, filepath.Join(apps, "crm", "models", "pd_person.rk"), pdPersonRK)
		writeFile(t, filepath.Join(site, "imports", "pd_person_phone.rk"), pdPhoneImportRK)
	})
	e.login()
	return e
}

func TestImportUpdateAccessLogRenameErasure(t *testing.T) {
	e := importGlueEnv(t)
	p := e.must(201, "POST", "/api/v1/r/pd_person", map[string]any{"full_name": pdName, "phone": "081234567890"}).JSON["name"].(string)
	csv := []byte("Nama,HP\n\"" + pdName + "\",089900001111\n")

	// the review shows the stored phone: an access entry of the sensitive model, what: import
	pv := e.uploadForm("/api/v1/imports/pd_person_phone", "hp.csv", csv, nil)
	if pv.Status != 200 || pv.JSON["updated"] != 1.0 || get(pv.JSON, "changes", 0, "fields", 0, "from") != "081234567890" {
		t.Fatalf("preview: %d %s", pv.Status, pv.Body)
	}
	acc := auditLog(e, "kind=access.list&model=pd_person")
	if len(acc) != 1 || get(acc[0], "data", "what") != "import" || get(acc[0], "data", "import") != "pd_person_phone" ||
		get(acc[0], "data", "rows") != 1.0 || !strings.HasPrefix(acc[0]["summary"].(string), "Membuka pratinjau impor") {
		t.Fatalf("access entry: %v", acc)
	}
	// reading the entry again shows the same review: one more read, collapsed into the entry within five minutes
	e.must(200, "GET", "/api/v1/imports/pd_person_phone/"+pv.JSON["id"].(string), nil)
	if n := len(auditLog(e, "kind=access.list&model=pd_person")); n != 1 {
		t.Fatalf("access entries after a reread: %d", n)
	}

	// renamed since the preview: the commit is stale, nothing written
	e.must(200, "POST", "/api/v1/r/pd_person/"+p+"/rename", map[string]any{"name": "PD-SARI"})
	if r := e.do("POST", "/api/v1/imports/pd_person_phone/"+pv.JSON["id"].(string)+"/commit", nil); r.Status != 409 || errCode(r) != "import_stale" {
		t.Fatalf("commit after a rename: %d %s", r.Status, r.Body)
	}
	if ph := e.must(200, "GET", "/api/v1/r/pd_person/PD-SARI", nil).JSON["phone"]; ph != "081234567890" {
		t.Fatalf("phone after a stale commit: %v", ph)
	}

	// a fresh preview, then the person's erasure: the entry keeps none of their values
	pv = e.uploadForm("/api/v1/imports/pd_person_phone", "hp.csv", csv, nil)
	if pv.Status != 200 || pv.JSON["updated"] != 1.0 || get(pv.JSON, "changes", 0, "name") != "PD-SARI" {
		t.Fatalf("second preview: %d %s", pv.Status, pv.Body)
	}
	er := pdRequest(e, "erasure", "pd_person", "PD-SARI")
	e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil)
	row := sqlOne(t, e, "select preview::text || plan::text || review::text || targets::text from rk_imports where id = $1", pv.JSON["id"]).(string)
	if strings.Contains(row, "Wulandari") || strings.Contains(row, "081234567890") || !strings.Contains(row, "[dihapus]") {
		t.Fatalf("import entry after the erasure: %s", row)
	}
	// and its commit no longer writes over the anonymised record
	if r := e.do("POST", "/api/v1/imports/pd_person_phone/"+pv.JSON["id"].(string)+"/commit", nil); r.Status != 409 {
		t.Fatalf("commit after the erasure: %d %s", r.Status, r.Body)
	}
}
