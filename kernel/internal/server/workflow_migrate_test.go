package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Contract 0107 §8: changing a workflow through a change set. A state that records are in may only go with a
// migrate mapping, which the load step after the apply runs; a state's docstatus may not change under records; a
// workflow added to a model with records needs migrate.docstatus.

const tugasHead = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: tugas
label: {id: Tugas}
is_submittable: true
fields:
  - {name: perihal, type: data, label: {id: Perihal}}
  - name: tahap
    type: select
    label: {id: Tahap}
    options:
`

// tugasModel is the model with the states given as name:docstatus, transitions as name:from:to, and extra lines
// appended inside workflow: (such as a migrate mapping). No workflow: when states is empty.
func tugasModel(states []string, transitions []string, extra string) string {
	var b strings.Builder
	b.WriteString(tugasHead)
	opts := states
	if len(opts) == 0 {
		opts = []string{"draft:0", "disetujui:1", "batal:2"}
	}
	for _, s := range opts {
		n := strings.Split(s, ":")[0]
		b.WriteString("      - {value: " + n + ", label: {id: " + n + "}}\n")
	}
	if len(states) == 0 {
		return b.String()
	}
	b.WriteString("workflow:\n  field: tahap\n  initial: draft\n  states:\n")
	for _, s := range states {
		p := strings.Split(s, ":")
		b.WriteString("    - {name: " + p[0] + ", label: " + p[0] + ", docstatus: " + p[1] + "}\n")
	}
	b.WriteString("  transitions:\n")
	for _, tr := range transitions {
		p := strings.Split(tr, ":")
		b.WriteString("    - {name: " + p[0] + ", label: " + p[0] + ", from: [" + p[1] + "], to: " + p[2] + ", roles: [owner]}\n")
	}
	b.WriteString(extra)
	return b.String()
}

var (
	tugasStates      = []string{"draft:0", "diperiksa:0", "disetujui:1", "batal:2"}
	tugasTransitions = []string{"ajukan:draft:diperiksa", "tolak:diperiksa:draft", "setujui:diperiksa:disetujui", "batalkan:disetujui:batal"}
	// without diperiksa
	tugasNoCheck            = []string{"draft:0", "disetujui:1", "batal:2"}
	tugasNoCheckTransitions = []string{"setujui:draft:disetujui", "batalkan:disetujui:batal"}
)

const tugasLog = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: tugas_log
label: {id: Log tugas}
fields:
  - {name: ke, type: data, label: {id: Ke}}
`

const tugasFlow = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: tugas_catat
label: {id: Catat tugas}
on: tugas.transitioned
steps:
  - {create: tugas_log, set: {ke: event.to}}
`

// tugasEnv is the crm app with tugas (model text given), a log model and a flow on every tugas transition.
func tugasEnv(t *testing.T, model string) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		for p, c := range map[string]string{"models/tugas.rk": model, "models/tugas_log.rk": tugasLog, "flows/tugas_catat.rk": tugasFlow} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(apps, "crm", p)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(apps, "crm", p), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	e.login()
	return e
}

// tugas makes a record and puts it in state with docstatus behind the engine's back; returns its name.
func (e *env) tugas(state string, docstatus int) string {
	e.t.Helper()
	name := get(e.must(201, "POST", "/api/v1/r/tugas", map[string]any{"perihal": "uji"}).JSON, "name").(string)
	if _, err := e.s.DB.Exec(context.Background(), "update r_tugas set tahap = nullif($2, ''), docstatus = $3 where name = $1", name, state, docstatus); err != nil {
		e.t.Fatal(err)
	}
	return name
}

// changeTugas proposes the new model text, validates it and returns the preview's answer.
func (e *env) changeTugas(model string, status int) (string, *resp) {
	e.t.Helper()
	id := proposeCS(e, "Ubah alur tugas", map[string]any{"op": "replace", "path": "apps/crm/models/tugas.rk", "content": model})
	if v := e.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil).JSON; v["status"] != "validated" {
		e.t.Fatalf("validate: %v", v)
	}
	return id, e.must(status, "POST", "/api/v1/changesets/"+id+"/preview", nil)
}

func wantInUse(t *testing.T, r *resp) {
	t.Helper()
	if get(r.JSON, "error", "code") != "workflow_state_in_use" {
		t.Fatalf("want workflow_state_in_use: %s", r.Body)
	}
}

func (e *env) tahap(name string) (string, int64) {
	e.t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select coalesce(tahap, ''), docstatus from r_tugas where name = $1", name)
	if err != nil || len(res.Rows) != 1 {
		e.t.Fatalf("read %s: %v", name, err)
	}
	return res.Rows[0][0].(string), res.Rows[0][1].(int64)
}

func TestRemoveStateInUseRefused(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	n := e.tugas("diperiksa", 0)
	_, r := e.changeTugas(tugasModel(tugasNoCheck, tugasNoCheckTransitions, ""), 422)
	wantInUse(t, r)
	if !strings.Contains(string(r.Body), "diperiksa") || get(r.JSON, "error", "states", 0, "count") != float64(1) ||
		get(r.JSON, "error", "states", 0, "reason") != "removed" {
		t.Fatalf("the refusal names no state: %s", r.Body)
	}
	// with no record in it, a removed state the old transitions reach still needs a mapping: a record may enter it
	// before the reload, and only a mapping moves it then
	if _, err := e.s.DB.Exec(context.Background(), "update r_tugas set tahap = 'draft' where name = $1", n); err != nil {
		t.Fatal(err)
	}
	_, r = e.changeTugas(tugasModel(tugasNoCheck, tugasNoCheckTransitions, ""), 422)
	wantInUse(t, r)
	if get(r.JSON, "error", "states", 0, "reason") != "removed_unmapped" || get(r.JSON, "error", "states", 0, "value") != "diperiksa" ||
		!strings.Contains(get(r.JSON, "error", "message").(string), "migrate: {diperiksa:") {
		t.Fatalf("removed_unmapped: %s", r.Body)
	}
}

// A mapping that would move records to a state of another docstatus is refused: a migration never submits.
func TestMigrateDocstatusMismatchRefused(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	e.tugas("diperiksa", 0)
	_, r := e.changeTugas(tugasModel(tugasNoCheck, tugasNoCheckTransitions, "  migrate: {diperiksa: disetujui}\n"), 422)
	wantInUse(t, r)
	if get(r.JSON, "error", "states", 0, "reason") != "migrate_docstatus" {
		t.Fatalf("reason: %s", r.Body)
	}
}

// Empty values an existing workflow already had are not this change's doing: adding a state still applies.
func TestEmptyValuesIgnoredOnExistingWorkflow(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	e.tugas("", 0)
	e.changeTugas(tugasModel(append([]string{"arsip:0"}, tugasStates...), append([]string{"arsipkan:draft:arsip"}, tugasTransitions...), ""), 200)
}

// applyTugas proposes, previews, approves and applies a new tugas model; returns the change set's id.
func (e *env) applyTugas(model string) string {
	e.t.Helper()
	id, _ := e.changeTugas(model, 200)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil)
	return id
}

// Revert runs the same check on the files it restores: taking back an added state removes it, so records in it
// strand, and even an empty one needs a mapping the restored file cannot have (a new change set with migrate does it).
func TestRevertAddedStateInUse(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	added := e.applyTugas(tugasModel(append(append([]string{}, tugasStates...), "arsip:0"), append(append([]string{}, tugasTransitions...), "arsipkan:draft:arsip"), ""))
	n := e.tugas("arsip", 0)
	r := e.must(422, "POST", "/api/v1/changesets/"+added+"/revert", nil)
	wantInUse(t, r)
	if get(r.JSON, "error", "states", 0, "reason") != "removed" || get(r.JSON, "error", "states", 0, "count") != float64(1) {
		t.Fatalf("reason: %s", r.Body)
	}
	if _, err := e.s.DB.Exec(context.Background(), "delete from r_tugas where name = $1", n); err != nil {
		t.Fatal(err)
	}
	if r := e.must(422, "POST", "/api/v1/changesets/"+added+"/revert", nil); get(r.JSON, "error", "states", 0, "reason") != "removed_unmapped" {
		t.Fatalf("empty added state: %s", r.Body)
	}
}

// Taking back a docstatus edit under records in that state is refused.
func TestRevertDocstatusEditInUse(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	edited := e.applyTugas(tugasModel([]string{"draft:0", "diperiksa:1", "disetujui:1", "batal:2"},
		[]string{"ajukan:draft:diperiksa", "setujui:diperiksa:disetujui", "batalkan:disetujui:batal"}, ""))
	e.tugas("diperiksa", 1)
	r := e.must(422, "POST", "/api/v1/changesets/"+edited+"/revert", nil)
	wantInUse(t, r)
	if get(r.JSON, "error", "states", 0, "reason") != "docstatus" {
		t.Fatalf("reason: %s", r.Body)
	}
}

func TestRemoveStateWithMigrate(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	a, b := e.tugas("diperiksa", 0), e.tugas("diperiksa", 0)
	kept := e.tugas("disetujui", 1)
	id, pv := e.changeTugas(tugasModel(tugasNoCheck, tugasNoCheckTransitions, "  migrate: {diperiksa: draft}\n"), 200)
	if pv.JSON["risk"] != "high" {
		t.Fatalf("risk: %v", pv.JSON["risk"])
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", nil)
	if ap := e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil).JSON; ap["status"] != "applied" {
		t.Fatalf("apply: %v", ap)
	}
	ceo := engine.Actor{Org: "kopi-senja", ID: "ceo@saga.co.id", UserName: "USR-001", Roles: []string{"owner"}, Human: true}
	for _, n := range []string{a, b} {
		if st, ds := e.tahap(n); st != "draft" || ds != 0 {
			t.Fatalf("%s: %s/%d after the migration", n, st, ds)
		}
		page, err := e.s.Engine.Versions(context.Background(), ceo, "tugas", n, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		var moved []engine.VersionItem
		for _, v := range page.Data {
			if v.Transition != nil {
				moved = append(moved, v)
			}
		}
		if len(moved) != 1 || moved[0].By != "workflow migration" || moved[0].Transition.From != "diperiksa" || moved[0].Transition.To != "draft" {
			t.Fatalf("%s: history %+v", n, moved)
		}
	}
	if st, _ := e.tahap(kept); st != "disetujui" {
		t.Fatalf("a record in a kept state moved: %s", st)
	}
	res, err := e.s.DB.Query(context.Background(), "select (select count(*) from r_tugas_log) + (select count(*) from rk_jobs where kind = 'flow' and args->>'flow' = 'tugas_catat')")
	if err != nil || res.Rows[0][0].(int64) != 0 {
		t.Fatalf("a flow ran or was queued: %v %v", res.Rows, err)
	}
}

func TestDocstatusChangeRefused(t *testing.T) {
	e := tugasEnv(t, tugasModel(tugasStates, tugasTransitions, ""))
	n := e.tugas("disetujui", 1)
	// disetujui becomes a draft state (batal goes too, mapped: nothing may go from a draft to a cancelled state)
	edit := tugasModel([]string{"draft:0", "diperiksa:0", "disetujui:0"},
		[]string{"ajukan:draft:diperiksa", "tolak:diperiksa:draft", "setujui:diperiksa:disetujui"}, "  migrate: {batal: draft}\n")
	_, r := e.changeTugas(edit, 422)
	wantInUse(t, r)
	if !strings.Contains(string(r.Body), "disetujui") || get(r.JSON, "error", "states", 0, "reason") != "docstatus" {
		t.Fatalf("the refusal names no state: %s", r.Body)
	}
	// counted again at apply: a record that entered the state after the preview
	if _, err := e.s.DB.Exec(context.Background(), "update r_tugas set tahap = 'draft', docstatus = 0 where name = $1", n); err != nil {
		t.Fatal(err)
	}
	id, _ := e.changeTugas(edit, 200)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", nil)
	e.tugas("disetujui", 1)
	wantInUse(t, e.must(422, "POST", "/api/v1/changesets/"+id+"/apply", nil))
	if b, err := os.ReadFile(filepath.Join(e.apps, "crm", "models", "tugas.rk")); err != nil || !strings.Contains(string(b), "batal") {
		t.Fatalf("the refused apply wrote the file: %v", err)
	}
}

func TestAddWorkflowNeedsMapping(t *testing.T) {
	e := tugasEnv(t, tugasModel(nil, nil, ""))
	d1, d2 := e.tugas("", 0), e.tugas("", 0)
	sub := e.tugas("", 1)
	_, r := e.changeTugas(tugasModel(tugasNoCheck, tugasNoCheckTransitions, ""), 422)
	wantInUse(t, r)
	id, _ := e.changeTugas(tugasModel(tugasNoCheck, tugasNoCheckTransitions, "  migrate: {docstatus: {0: draft, 1: disetujui, 2: batal}}\n"), 200)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil)
	for n, want := range map[string]string{d1: "draft", d2: "draft", sub: "disetujui"} {
		if st, _ := e.tahap(n); st != want {
			t.Fatalf("%s: %q, want %s", n, st, want)
		}
	}
}
