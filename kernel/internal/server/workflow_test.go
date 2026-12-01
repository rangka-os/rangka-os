package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// pengajuanModel is a small submittable model with a workflow, added to the crm app (contract 0107).
const pengajuanModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pengajuan
label: {id: Pengajuan}
is_submittable: true
fields:
  - {name: perihal, type: data, label: {id: Perihal}}
  - name: tahap
    type: select
    label: {id: Tahap}
    options:
      - {value: draft, label: {id: Draft}}
      - {value: disetujui, label: {id: Disetujui}}
      - {value: batal, label: {id: Batal}}
workflow:
  field: tahap
  initial: draft
  states:
    - {name: draft, label: Draft, docstatus: 0}
    - {name: disetujui, label: Disetujui, docstatus: 1}
    - {name: batal, label: Batal, docstatus: 2}
  transitions:
    - {name: setujui, label: Setujui, from: [draft], to: disetujui, roles: [owner]}
    - {name: batalkan, label: Batalkan, from: [disetujui], to: batal, roles: [owner]}
`

// Contract 0107 §2: on a model with a workflow, the plain submit and cancel verbs (REST, bulk submit) are 409
// transition_required; the transition still submits and cancels.
func TestWorkflowPlainVerbsRefused(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		if err := os.WriteFile(filepath.Join(apps, "crm", "models", "pengajuan.rk"), []byte(pengajuanModel), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	draft := get(e.must(201, "POST", "/api/v1/r/pengajuan", map[string]any{"perihal": "Uji"}).JSON, "name").(string)

	r := e.must(409, "POST", "/api/v1/r/pengajuan/"+draft+"/submit", map[string]any{})
	if get(r.JSON, "error", "code") != "transition_required" {
		t.Fatalf("submit: %s", r.Body)
	}
	bulk := e.must(200, "POST", "/api/v1/r/pengajuan/submit", map[string]any{"names": []any{draft}}).JSON
	if get(bulk, "failed") != float64(1) || get(bulk, "results", 0, "status") != float64(409) ||
		get(bulk, "results", 0, "error", "code") != "transition_required" {
		t.Fatalf("bulk submit: %v", bulk)
	}

	ceo := engine.Actor{Org: "kopi-senja", ID: "ceo@saga.co.id", UserName: "USR-001", Roles: []string{"owner"}, Human: true}
	res, err := e.s.Engine.Transition(context.Background(), ceo, "pengajuan", draft, "setujui", nil)
	if err != nil {
		t.Fatal(err)
	}
	name := res.Record["name"].(string)
	r = e.must(409, "POST", "/api/v1/r/pengajuan/"+name+"/cancel", map[string]any{})
	if get(r.JSON, "error", "code") != "transition_required" {
		t.Fatalf("cancel: %s", r.Body)
	}
	if _, err := e.s.Engine.Transition(context.Background(), ceo, "pengajuan", name, "batalkan", nil); err != nil {
		t.Fatal(err)
	}
	if got := e.must(200, "GET", "/api/v1/r/pengajuan/"+name, nil).JSON; get(got, "docstatus") != float64(2) || get(got, "tahap") != "batal" {
		t.Fatalf("record: %v", got)
	}
}
