package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// rename models (contract 0124): a renamable master that sales_manager may rename and delete, and a submittable
// document linking it.
const rnMasterModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: rn_master
label: {id: Mitra}
naming: MT-{###}
allow_rename: true
fields:
  - {name: nama, type: data, label: {id: Nama}}
permissions:
  - {role: sales_manager, read: true, create: true, write: true, delete: true, rename: true}
  - {role: sales_rep, read: true, write: true}
`

const rnDocModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: rn_doc
label: {id: Dokumen mitra}
naming: MD-{###}
is_submittable: true
fields:
  - {name: mitra, type: link, to: rn_master, label: {id: Mitra}}
`

// Contract 0124 §2: POST /r/{model}/{name}/rename answers 200, 202 held, 400, 403, 404, 409 and 422, and /meta serves
// allow_rename and can.rename.
func TestRESTRename(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		for n, body := range map[string]string{"rn_master.rk": rnMasterModel, "rn_doc.rk": rnDocModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", n), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, u := range [][]string{{"manager@kopisenja.id", "Manajer", "sales_manager", "USR-002"}, {"rep@kopisenja.id", "Sari", "sales_rep", "USR-003"}} {
		if _, err := auth.EnsureUser(context.Background(), e.s.DB, u[0], u[1], "rahasia-123", "kopi-senja", u[2], u[3]); err != nil {
			t.Fatal(err)
		}
	}
	e.login()
	mgr, rep := e.userEnv("manager@kopisenja.id", "rahasia-123"), e.userEnv("rep@kopisenja.id", "rahasia-123")
	mk := func(nama string) string {
		return get(e.must(201, "POST", "/api/v1/r/rn_master", map[string]any{"nama": nama}).JSON, "name").(string)
	}
	a, b, c := mk("A"), mk("B"), mk("C")
	doc := get(e.must(201, "POST", "/api/v1/r/rn_doc", map[string]any{"mitra": b}).JSON, "name").(string)
	e.must(200, "POST", "/api/v1/r/rn_doc/"+doc+"/submit", map[string]any{})

	meta := mgr.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(meta, "models", "rn_master", "allow_rename") != true || get(meta, "models", "rn_master", "can", "rename") != true {
		t.Fatalf("meta rn_master: %v", get(meta, "models", "rn_master", "can"))
	}
	if get(meta, "models", "rn_doc", "can", "rename") != false {
		t.Fatal("can.rename is false without allow_rename")
	}
	if get(rep.must(200, "GET", "/api/v1/meta", nil).JSON, "models", "rn_master", "can", "rename") != false {
		t.Fatal("rep has no rename grant")
	}

	code := func(r *resp) any { return get(r.JSON, "error", "code") }
	if r := mgr.must(400, "POST", "/api/v1/r/rn_master/"+a+"/rename", map[string]any{}); code(r) != "bad_request" {
		t.Fatalf("no name: %s", r.Body)
	}
	if r := mgr.must(400, "POST", "/api/v1/r/rn_master/"+a+"/rename", map[string]any{"name": "X", "merge": "ya"}); code(r) != "bad_request" {
		t.Fatalf("merge not a boolean: %s", r.Body)
	}
	if r := mgr.must(422, "POST", "/api/v1/r/rn_master/"+a+"/rename", map[string]any{"name": "DRAFT-1"}); !strings.Contains(string(r.Body), `"bad_value"`) {
		t.Fatalf("draft prefix: %s", r.Body)
	}
	if r := mgr.must(404, "POST", "/api/v1/r/rn_master/MT-999/rename", map[string]any{"name": "X"}); code(r) != "not_found" {
		t.Fatalf("missing: %s", r.Body)
	}
	if r := mgr.must(409, "POST", "/api/v1/r/rn_master/"+a+"/rename", map[string]any{"name": c}); code(r) != "name_taken" {
		t.Fatalf("taken: %s", r.Body)
	}
	if r := mgr.must(409, "POST", "/api/v1/r/rn_doc/"+doc+"/rename", map[string]any{"name": "X"}); code(r) != "rename_not_allowed" {
		t.Fatalf("doc: %s", r.Body)
	}
	if r := rep.must(403, "POST", "/api/v1/r/rn_master/"+a+"/rename", map[string]any{"name": "X"}); code(r) != "permission_denied" {
		t.Fatalf("rep: %s", r.Body)
	}
	r := mgr.must(200, "POST", "/api/v1/r/rn_master/"+a+"/rename", map[string]any{"name": "MITRA-A"})
	if get(r.JSON, "name") != "MITRA-A" {
		t.Fatalf("renamed: %s", r.Body)
	}
	e.must(404, "GET", "/api/v1/r/rn_master/"+a, nil)
	// a merge over a submitted document waits for the owner
	r = mgr.must(202, "POST", "/api/v1/r/rn_master/"+b+"/rename", map[string]any{"name": c, "merge": true})
	if !strings.Contains(string(r.Body), `"merge"`) {
		t.Fatalf("held: %s", r.Body)
	}
	e.must(200, "GET", "/api/v1/r/rn_master/"+b, nil)
	// the owner approves it and the merge runs as the manager asked
	id := get(r.JSON, "approval", "id").(string)
	mgr.must(403, "POST", "/api/v1/approvals/"+id+"/approve", map[string]any{})
	r = e.must(200, "POST", "/api/v1/approvals/"+id+"/approve", map[string]any{})
	e.must(404, "GET", "/api/v1/r/rn_master/"+b, nil)
	if got := get(e.must(200, "GET", "/api/v1/r/rn_doc/"+get(e.must(200, "GET", "/api/v1/r/rn_doc", nil).JSON, "data", 0, "name").(string), nil).JSON, "mitra"); got != c {
		t.Fatalf("submitted doc links %v", got)
	}
}
