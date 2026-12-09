package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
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

// izinModel is a workflow model for the REST and MCP tests: a rep drafts and sends it, a manager decides (a big one is
// held for the owner), and the owner cancels.
const izinModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: izin
label: {id: Izin}
is_submittable: true
fields:
  - {name: perihal, type: data, label: {id: Perihal}}
  - {name: nominal, type: currency, label: {id: Nominal}}
  - {name: catatan, type: text, label: {id: Catatan}}
  - {name: alasan, type: text, label: {id: Alasan}}
  - {name: cabang, type: data, label: {id: Cabang}}
  - name: tahap
    type: select
    label: {id: Tahap}
    options:
      - {value: draft, label: {id: Draft}}
      - {value: diajukan, label: {id: Diajukan}}
      - {value: disetujui, label: {id: Disetujui}}
      - {value: batal, label: {id: Batal}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
  - {role: sales_manager, read: true, create: true, write: true, submit: true, cancel: true}
  - {role: staf_cabang, read: true, create: true, write: true}
workflow:
  field: tahap
  initial: draft
  states:
    - {name: draft, label: Draft, docstatus: 0}
    - {name: diajukan, label: Diajukan, docstatus: 0}
    - {name: disetujui, label: Disetujui, docstatus: 1}
    - {name: batal, label: Batal, docstatus: 2}
  transitions:
    - {name: ajukan, label: Ajukan, from: [draft], to: diajukan, roles: [sales_rep, sales_manager], fields: [catatan]}
    - {name: tolak, label: Tolak, from: [diajukan], to: draft, roles: [sales_manager], fields: [alasan], require: [alasan]}
    - name: setujui
      label: Setujui
      from: [diajukan]
      to: disetujui
      roles: [sales_manager]
      if: "nominal > 0"
      approve: {when: "nominal > 1000", approvers: [owner], label: Persetujuan pemilik}
    - {name: batalkan, label: Batalkan, from: [disetujui], to: batal, roles: [owner]}
`

const cabangRole = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/role.json
name: staf_cabang
label: {id: Staf cabang}
scope: {field: cabang, from: user.outlets}
`

// izinEnv is the crm app with izin, plus a manager, two reps and a branch member whose scope matches nothing.
func izinEnv(t *testing.T) (e, mgr, rep, cab *env) {
	t.Helper()
	e = newEnv(t, false, func(apps, site string) {
		if err := os.WriteFile(filepath.Join(apps, "crm", "models", "izin.rk"), []byte(izinModel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(apps, "crm", "roles", "staf_cabang.rk"), []byte(cabangRole), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	for _, u := range [][]string{{"manager@kopisenja.id", "Manajer", "sales_manager", "USR-002"}, {"rep@kopisenja.id", "Sari", "sales_rep", "USR-003"},
		{"cab@kopisenja.id", "Cabang", "staf_cabang", "USR-004"}} {
		if _, err := auth.EnsureUser(context.Background(), e.s.DB, u[0], u[1], "rahasia-123", "kopi-senja", u[2], u[3]); err != nil {
			t.Fatal(err)
		}
	}
	e.login()
	return e, e.userEnv("manager@kopisenja.id", "rahasia-123"), e.userEnv("rep@kopisenja.id", "rahasia-123"), e.userEnv("cab@kopisenja.id", "rahasia-123")
}

func transitionNames(t *testing.T, u *env, name string) []string {
	t.Helper()
	list := u.must(200, "GET", "/api/v1/r/izin/"+name+"/transitions", nil).JSON["data"].([]any)
	out := []string{}
	for _, x := range list {
		out = append(out, get(x, "name").(string))
	}
	return out
}

// Contract 0107 §6: POST …/transition answers 200 with the record, 202 held, and the refusals with their codes.
func TestRESTTransition(t *testing.T) {
	e, mgr, rep, cab := izinEnv(t)
	do := func(u *env, status int, name, tr string, values map[string]any) *resp {
		t.Helper()
		body := map[string]any{"transition": tr}
		if values != nil {
			body["values"] = values
		}
		return u.must(status, "POST", "/api/v1/r/izin/"+name+"/transition", body)
	}
	draft := get(rep.must(201, "POST", "/api/v1/r/izin", map[string]any{"perihal": "Uji", "nominal": 500}).JSON, "name").(string)

	r := do(rep, 200, draft, "ajukan", map[string]any{"catatan": "mohon"})
	if get(r.JSON, "tahap") != "diajukan" || get(r.JSON, "catatan") != "mohon" || get(r.JSON, "name") != draft {
		t.Fatalf("200 body: %s", r.Body)
	}
	if got := e.must(200, "GET", "/api/v1/r/izin/"+draft, nil).JSON; get(got, "tahap") != "diajukan" {
		t.Fatalf("stored: %v", got)
	}
	// the transition keeps the strings the engine gives
	if r := do(rep, 403, draft, "tolak", map[string]any{"alasan": "x"}); get(r.JSON, "error", "code") != "transition_forbidden" {
		t.Fatalf("403: %s", r.Body)
	}
	if r := do(rep, 409, draft, "ajukan", nil); get(r.JSON, "error", "code") != "state_changed" {
		t.Fatalf("409: %s", r.Body)
	}
	if r := do(mgr, 422, draft, "tolak", map[string]any{"alasan": "x", "perihal": "lain"}); get(r.JSON, "error", "code") != "field_not_allowed" {
		t.Fatalf("422 field: %s", r.Body)
	}
	if r := do(mgr, 422, draft, "tolak", nil); get(r.JSON, "error", "code") != "transition_condition" {
		t.Fatalf("422 require: %s", r.Body)
	}
	if r := do(mgr, 422, draft, "terbang", nil); get(r.JSON, "error", "code") != "unknown_transition" {
		t.Fatalf("422 unknown: %s", r.Body)
	}
	if r := e.must(400, "POST", "/api/v1/r/izin/"+draft+"/transition", map[string]any{"values": map[string]any{}}); get(r.JSON, "error", "code") != "bad_request" {
		t.Fatalf("400 without a transition: %s", r.Body)
	}
	// an approval-held transition answers 202 like a held submit, and the record has not moved
	big := get(rep.must(201, "POST", "/api/v1/r/izin", map[string]any{"perihal": "Besar", "nominal": 5000}).JSON, "name").(string)
	do(rep, 200, big, "ajukan", nil)
	r = do(mgr, 202, big, "setujui", nil)
	if get(r.JSON, "approval", "state") != "pending" || get(r.JSON, "approval", "verb") != "transition:setujui" || get(r.JSON, "record", "tahap") != "diajukan" {
		t.Fatalf("202 body: %s", r.Body)
	}
	if got := e.must(200, "GET", "/api/v1/r/izin/"+big, nil).JSON; get(got, "tahap") != "diajukan" || get(got, "docstatus") != float64(0) {
		t.Fatalf("held record moved: %v", got)
	}
	// a small one runs straight through to submitted
	if r := do(mgr, 200, draft, "tolak", map[string]any{"alasan": "kurang"}); get(r.JSON, "tahap") != "draft" {
		t.Fatalf("tolak: %s", r.Body)
	}
	do(rep, 200, draft, "ajukan", nil)
	if r := do(mgr, 200, draft, "setujui", nil); get(r.JSON, "tahap") != "disetujui" || get(r.JSON, "docstatus") != float64(1) {
		t.Fatalf("setujui: %s", r.Body)
	}
	// a record outside the caller's row scope is a 404, on the verb and on the list
	if r := do(cab, 404, draft, "batalkan", nil); get(r.JSON, "error", "code") != "not_found" {
		t.Fatalf("404: %s", r.Body)
	}
	cab.must(404, "GET", "/api/v1/r/izin/"+draft+"/transitions", nil)
}

// Contract 0107 §6: the list holds what the caller may run now, by role and state.
func TestRESTTransitionsList(t *testing.T) {
	e, mgr, rep, _ := izinEnv(t)
	draft := get(rep.must(201, "POST", "/api/v1/r/izin", map[string]any{"perihal": "Uji", "nominal": 5000}).JSON, "name").(string)
	if got := transitionNames(t, rep, draft); strings.Join(got, ",") != "ajukan" {
		t.Fatalf("rep, draft: %v", got)
	}
	if got := transitionNames(t, mgr, draft); strings.Join(got, ",") != "ajukan" {
		t.Fatalf("manager, draft: %v", got)
	}
	rep.must(200, "POST", "/api/v1/r/izin/"+draft+"/transition", map[string]any{"transition": "ajukan"})
	if got := transitionNames(t, rep, draft); len(got) != 0 {
		t.Fatalf("rep, diajukan: %v", got)
	}
	list := mgr.must(200, "GET", "/api/v1/r/izin/"+draft+"/transitions", nil).JSON["data"].([]any)
	if len(list) != 2 || get(list[0], "name") != "tolak" || get(list[1], "name") != "setujui" ||
		get(list[0], "require", 0) != "alasan" || get(list[0], "fields", 0) != "alasan" || get(list[0], "held") != false ||
		get(list[1], "held") != true || get(list[1], "to") != "disetujui" || get(list[1], "label") != "Setujui" {
		t.Fatalf("manager, diajukan: %v", list)
	}
	// the owner may run none of the manager's, and batalkan only once submitted
	if got := transitionNames(t, e, draft); len(got) != 0 {
		t.Fatalf("owner, diajukan: %v", got)
	}
	// the list does not sit under the {verb} route of the record
	mgr.must(404, "GET", "/api/v1/r/izin/NONE-1/transitions", nil)
}

// Contract 0107 §6: /meta shows the workflow without the CEL, and serving it leaves the registry's rule alone.
func TestMetaStripsWorkflowCEL(t *testing.T) {
	_, mgr, rep, _ := izinEnv(t)
	m := mgr.must(200, "GET", "/api/v1/meta", nil).JSON
	trs, _ := get(m, "models", "izin", "workflow", "transitions").([]any)
	if len(trs) != 4 {
		t.Fatalf("transitions: %v", get(m, "models", "izin", "workflow"))
	}
	for _, x := range trs {
		tr := x.(map[string]any)
		if _, ok := tr["if"]; ok {
			t.Fatalf("if served: %v", tr)
		}
		if ap, ok := tr["approve"].(map[string]any); ok {
			if _, has := ap["when"]; has {
				t.Fatalf("approve.when served: %v", tr)
			}
			if get(tr, "approve", "approvers", 0) != "owner" {
				t.Fatalf("approvers dropped: %v", tr)
			}
		}
	}
	if get(m, "models", "izin", "workflow", "field") != "tahap" || get(trs[0], "label") != "Ajukan" || get(trs[0], "from", 0) != "draft" {
		t.Fatalf("workflow shape: %v", get(m, "models", "izin", "workflow"))
	}
	// served twice, and the rule still holds: setujui with nominal 0 fails its if
	draft := get(rep.must(201, "POST", "/api/v1/r/izin", map[string]any{"perihal": "Nol", "nominal": 0}).JSON, "name").(string)
	rep.must(200, "POST", "/api/v1/r/izin/"+draft+"/transition", map[string]any{"transition": "ajukan"})
	mgr.must(200, "GET", "/api/v1/meta", nil)
	r := mgr.must(422, "POST", "/api/v1/r/izin/"+draft+"/transition", map[string]any{"transition": "setujui"})
	if get(r.JSON, "error", "code") != "transition_condition" {
		t.Fatalf("if no longer enforced: %s", r.Body)
	}
}

// Contract 0107 §6: a token limited to the member API gets scope_limited on both routes.
func TestScopedTokenTransition(t *testing.T) {
	e, _, rep, _ := izinEnv(t)
	draft := get(rep.must(201, "POST", "/api/v1/r/izin", map[string]any{"perihal": "Uji", "nominal": 5}).JSON, "name").(string)
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "anggota", "scopes": []any{auth.ScopeMembersWrite}}).JSON["token"].(string)
	h := &env{t: t, ts: e.ts, token: tok}
	if r := h.must(403, "POST", "/api/v1/r/izin/"+draft+"/transition", map[string]any{"transition": "ajukan"}); get(r.JSON, "error", "code") != "scope_limited" {
		t.Fatalf("transition: %s", r.Body)
	}
	if r := h.must(403, "GET", "/api/v1/r/izin/"+draft+"/transitions", nil); get(r.JSON, "error", "code") != "scope_limited" {
		t.Fatalf("list: %s", r.Body)
	}
	if got := e.must(200, "GET", "/api/v1/r/izin/"+draft, nil).JSON; get(got, "tahap") != "draft" {
		t.Fatalf("record moved: %v", got)
	}
	// the host's secrets token reads records as a member with no role, so it is no scope_limited one: the transition's
	// roles refuse it
	hs := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "host", "scopes": []any{"secrets:host"}}).JSON["token"].(string)
	hh := &env{t: t, ts: e.ts, token: hs}
	if r := hh.do("POST", "/api/v1/r/izin/"+draft+"/transition", map[string]any{"transition": "ajukan"}); r.Status != 403 || get(r.JSON, "error", "code") != "transition_forbidden" {
		t.Fatalf("secrets:host token: %d %s, want 403 transition_forbidden", r.Status, r.Body)
	}
}

// Contract 0107 §6: MCP lists and runs transitions for a person; the assistant gets the list but not the write.
func TestMCPTransition(t *testing.T) {
	e, mgr, rep, _ := izinEnv(t)
	tok := func(u *env) *env {
		return &env{t: t, ts: e.ts, token: u.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "mcp"}).JSON["token"].(string)}
	}
	r, m := tok(rep), tok(mgr)
	draft := get(rep.must(201, "POST", "/api/v1/r/izin", map[string]any{"perihal": "Uji", "nominal": 5000}).JSON, "name").(string)

	l := call(r, "rangka_transitions", map[string]any{"model": "izin", "name": draft})
	if get(l, "data", 0, "name") != "ajukan" || len(l["data"].([]any)) != 1 {
		t.Fatalf("transitions: %v", l)
	}
	out := call(r, "rangka_transition", map[string]any{"model": "izin", "name": draft, "transition": "ajukan", "values": map[string]any{"catatan": "via mcp"}})
	if get(out, "record", "tahap") != "diajukan" || get(out, "held") != false {
		t.Fatalf("transition: %v", out)
	}
	if got := e.must(200, "GET", "/api/v1/r/izin/"+draft, nil).JSON; get(got, "tahap") != "diajukan" || get(got, "catatan") != "via mcp" {
		t.Fatalf("stored: %v", got)
	}
	// held: the approval comes back and the record stays put
	held := call(m, "rangka_transition", map[string]any{"model": "izin", "name": draft, "transition": "setujui"})
	if get(held, "held") != true || get(held, "approvals", 0, "state") != "pending" || get(held, "record", "tahap") != "diajukan" {
		t.Fatalf("held: %v", held)
	}
	// a refusal is a tool error with the engine's code
	res := rpc(r, 9, "tools/call", map[string]any{"name": "rangka_transition", "arguments": map[string]any{"model": "izin", "name": draft, "transition": "tolak", "values": map[string]any{"alasan": "x"}}})
	if res["isError"] != true || !strings.Contains(get(res, "content", 0, "text").(string), "transition_forbidden") {
		t.Fatalf("refusal: %v", res)
	}

	// values of the wrong type are a 400 bad_json, as over REST (final review fix 10)
	res = rpc(r, 10, "tools/call", map[string]any{"name": "rangka_transition", "arguments": map[string]any{"model": "izin", "name": draft, "transition": "tolak", "values": "alasan=x"}})
	if res["isError"] != true || !strings.Contains(get(res, "content", 0, "text").(string), `"bad_json"`) {
		t.Fatalf("values not an object: %v", res)
	}

	// the assistant lists them but cannot move a record
	ai := assistantEnv(t, e, 10*time.Minute)
	var names []string
	for _, tl := range rpc(ai, 2, "tools/list", nil)["tools"].([]any) {
		names = append(names, get(tl, "name").(string))
	}
	all := strings.Join(names, ",")
	if strings.Contains(all, "rangka_transition,") || strings.HasSuffix(all, "rangka_transition") || !strings.Contains(all, "rangka_transitions") {
		t.Fatalf("assistant tools: %s", all)
	}
	bad := rpcRaw(ai, "tools/call", map[string]any{"name": "rangka_transition", "arguments": map[string]any{"model": "izin", "name": draft, "transition": "batalkan"}})
	if get(bad, "error", "data", "code") != "ai_forbidden" {
		t.Fatalf("assistant transition: %v", bad)
	}
}

// wfMemoModel has a 0 → 0 transition and a warn rule on save (final review fix 7).
const wfMemoModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: memo
label: {id: Memo}
fields:
  - {name: perihal, type: data, label: {id: Perihal}}
  - name: tahap
    type: select
    label: {id: Tahap}
    options:
      - {value: draft, label: {id: Draft}}
      - {value: dicek, label: {id: Dicek}}
rules:
  - {name: perihal_kosong, on: save, check: "perihal != ''", level: warn, message: {id: Perihal sebaiknya diisi}}
workflow:
  field: tahap
  initial: draft
  states:
    - {name: draft, label: Draft, docstatus: 0}
    - {name: dicek, label: Dicek, docstatus: 0}
  transitions:
    - {name: cek, label: Cek, from: [draft], to: dicek, roles: [owner]}
`

// Final review fix 7: a transition's 200 carries the save's warnings as _warnings, as a save does.
func TestRESTTransitionWarnings(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		if err := os.WriteFile(filepath.Join(apps, "crm", "models", "memo.rk"), []byte(wfMemoModel), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	draft := get(e.must(201, "POST", "/api/v1/r/memo", map[string]any{"perihal": ""}).JSON, "name").(string)
	r := e.must(200, "POST", "/api/v1/r/memo/"+draft+"/transition", map[string]any{"transition": "cek"})
	if get(r.JSON, "tahap") != "dicek" || get(r.JSON, "_warnings", 0, "rule") != "perihal_kosong" {
		t.Fatalf("200 body: %s", r.Body)
	}
}
