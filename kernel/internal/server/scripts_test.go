package server

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Contract 0108 (#364): server scripts. The site of these tests carries one script of each kind and a call-grant
// block; the crm app gets a workflow model (pengajuan) and a ledger (crew_ledger) to try what a script may never do.

const scriptHead = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/script.json\n"

const scriptSecret = "supersecret-script-token-0108"

var testScripts = map[string]string{
	"kota_besar.rk": scriptHead + "script: kota_besar\nmodel: customer\non: before_save\n",
	"kota_besar.js": `function before_save(doc, ctx) {
  if (doc.city) return { city: doc.city.toUpperCase() };
  if (doc.customer_name === "Tambal kunci") return { outstanding: 5 };
  if (doc.customer_name === "Tambal salah") return { error: "Kota wajib diisi.", field: "city" };
}`,
	"cek_pelanggan.rk": scriptHead + "script: cek_pelanggan\nmodel: customer\non: validate\nruns: [form, server]\n",
	"cek_pelanggan.js": `function validate(doc, ctx) {
  const n = doc.customer_name;
  if (n === "Tolak") return { error: "Nama ini ditolak skrip.", field: "customer_name" };
  if (n === "Tolak dua") return [{ error: "Satu", field: "city" }, { error: "Dua", field: "npwp" }];
  if (n === "Putar") { while (true) {} }
  if (n === "Boros") { const a = []; for (;;) a.push(new Float64Array(1 << 17)); }
  if (n === "Cerewet") { for (let i = 0; i < 60; i++) rk.log("baris " + i); }
  if (n === "Gemuk") { rk.get("customer", "x".repeat(70000)); }
  if (n === "Eval") { return eval("1"); }
  if (n === "Rahasia") { rk.log("token ` + scriptSecret + `"); throw new Error("bocor ` + scriptSecret + `"); }
  if (n === "Baris") { rk.find("customer", "", { limit: 200 }); }
  if (n === "Tulis") { rk["create"]("lead", { lead_name: "dari form", phone: "0811" }); }
}`,
	"hitung_peluang.rk": scriptHead + "script: hitung_peluang\nmodel: customer\non: after_save\n",
	"hitung_peluang.js": `function after_save(doc, ctx) {
  if (doc.customer_name === "Lihat peluang") rk.log("peluang " + rk.find("deal", "", { limit: 200 }).length);
}`,
	"catat_prospek.rk": scriptHead + "script: catat_prospek\nmodel: lead\non: after_save\n",
	"catat_prospek.js": `function after_save(doc, ctx) {
  if (doc.lead_name === "Gagal setelah") { rk.create("customer", { customer_name: "Dari skrip gagal" }); throw new Error("sengaja gagal"); }
  if (doc.lead_name === "Buat pelanggan" && ctx.before === null) rk.create("customer", { customer_name: "Pelanggan " + doc.name });
}`,
	"ajukan_faktur.rk": scriptHead + "script: ajukan_faktur\nmodel: sales_invoice\non: after_submit\n",
	"ajukan_faktur.js": `function after_submit(doc, ctx) {
  rk.log("diajukan " + doc.name + " dari " + ctx.before.docstatus);
  rk.notify("owner", "Faktur diajukan", doc.name);
}`,
	"batal_faktur.rk":    scriptHead + "script: batal_faktur\nmodel: sales_invoice\non: after_cancel\n",
	"batal_faktur.js":    `function after_cancel(doc, ctx) { rk.log("batal " + doc.name + " " + doc.docstatus); }`,
	"antre_pelanggan.rk": scriptHead + "script: antre_pelanggan\nmodel: customer\non: after_save\nasync: true\n",
	"antre_pelanggan.js": `function after_save(doc, ctx) {
  if (doc.customer_name === "Selalu gagal") throw new Error("tidak pernah bisa");
  if (doc.customer_name !== "Antre") return;
  if (rk.find("customer", "customer_name == 'GAGAL'", {}).length > 0) throw new Error("belum bisa");
  const tag = "Jejak " + ctx.run_id;
  if (rk.find("lead", "lead_name == '" + tag + "'", {}).length === 0) rk.create("lead", { lead_name: tag, phone: "0811" });
}`,
	"rekap.rk": scriptHead + "script: rekap\non: api\nrun_as: sales_manager\n",
	"rekap.js": `function api(body, ctx) {
  return { deals: rk.find("deal", "", { limit: 200, fields: ["value"] }).length, echo: body, caller: ctx.caller,
    user: rk.user().id, org: rk.org().id, tz: rk.tz(), now: rk.now(), run: ctx.run_id.slice(0, 4) };
}`,
	"uji_larangan.rk": scriptHead + "script: uji_larangan\non: api\nrun_as: sales_manager\n",
	"uji_larangan.js": `function api(body, ctx) {
  switch (body.case) {
    case "sql": return { sql: typeof rk["sql"], query: typeof rk["query"], keys: Object.getOwnPropertyNames(rk).sort().join(","), form: typeof form };
    case "submit": return rk.update("sales_invoice", body.name, { docstatus: 1 });
    case "submitted": return rk.update("sales_invoice", body.name, { notes: "x" });
    case "ledger": return rk.create("crew_ledger", { amount: 5 });
    case "workflow": return rk.update("pengajuan", body.name, { tahap: "disetujui" });
    case "transition": return rk.transition("pengajuan", body.name, "setujui", {});
    case "other_org": return { get: rk.get("customer", body.name), find: rk.find("customer", "customer_name == 'Milik toko lain'", {}).length };
    case "eval": return eval("1 + 1");
    case "function": return Function("return 1")();
    case "catch": try { rk.create("crew_ledger", { amount: 1 }); } catch (e) { return "caught"; } return "after";
    case "big": return "x".repeat(2 * 1024 * 1024);
  }
}`,
	"harian.rk": scriptHead + "script: harian\non: schedule\nrun_as: sales_manager\nschedule: \"0 2 * * *\"\n",
	"harian.js": `function schedule(_, ctx) { rk.create("lead", { lead_name: "Harian " + ctx.run_id, phone: "0811" }); }`,
}

const scriptGrants = `
scripts:
  grants:
    - {role: sales_manager, call: [rekap, uji_larangan]}
    - {role: owner, call: [rekap, uji_larangan]}
`

// scriptEnv is kopi-senja with testScripts, the call grants, the crm app's pengajuan (workflow) and crew_ledger
// (append_only) models, and a second org pt_beta whose customer no kopi-senja script may see.
func scriptEnv(t *testing.T) *env {
	t.Helper()
	logx.RegisterSecret(scriptSecret)
	e := newEnv(t, false, func(apps, site string) {
		writeTree(t, filepath.Join(site, "scripts"), testScripts)
		writeTree(t, filepath.Join(apps, "crm", "models"), map[string]string{"pengajuan.rk": pengajuanModel, "crew_ledger.rk": ledgerModel})
		appendFile(t, filepath.Join(site, "system.rk"), scriptGrants)
	})
	ctx := context.Background()
	if err := auth.EnsureOrgCode(ctx, e.s.DB, "pt_beta", "PT Beta", "BETA"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Engine.Create(pg.WithOrg(ctx, "pt_beta"), engine.Actor{Org: "pt_beta", ID: "system", System: true}, "customer",
		map[string]any{"customer_name": "Milik toko lain"}); err != nil {
		t.Fatal(err)
	}
	e.login()
	return e
}

// scriptRuns reads the newest runs of script in kopi-senja.
func (e *env) scriptRuns(script string) []any {
	e.t.Helper()
	return e.must(200, "GET", "/api/v1/scripts/"+script+"/runs", nil).JSON["runs"].([]any)
}

func scriptFailed(t *testing.T, r *resp, script string) map[string]any {
	t.Helper()
	if r.Status != 422 || get(r.JSON, "error", "code") != "script_failed" || get(r.JSON, "error", "script") != script {
		t.Fatalf("want 422 script_failed of %s: %d %s", script, r.Status, r.Body)
	}
	return r.JSON["error"].(map[string]any)
}

// Each on: kind runs where contract 0108 §2 puts it: before_save patches, validate refuses field by field,
// after_save, after_submit and after_cancel see the saved record and ctx.before, api answers its caller, schedule
// runs from the scheduler.
func TestScriptKinds(t *testing.T) {
	e := scriptEnv(t)
	// before_save: the patch is applied and the record recomputed before the declared checks
	c := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Toko Baru", "city": "bandung"}).JSON
	if c["city"] != "BANDUNG" {
		t.Fatalf("before_save patch not applied: %v", c)
	}
	up := e.must(200, "PATCH", "/api/v1/r/customer/"+c["name"].(string), map[string]any{"city": "garut"}).JSON
	if up["city"] != "GARUT" {
		t.Fatalf("before_save on update: %v", up)
	}
	// before_save may not write a read-only field, and its {error, field} refuses the save
	if er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tambal kunci"}), "kota_besar"); er["field"] != "outstanding" {
		t.Fatalf("read-only patch: %v", er)
	}
	if er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tambal salah"}), "kota_besar"); er["field"] != "city" || er["message"] != "Kota wajib diisi." {
		t.Fatalf("before_save error: %v", er)
	}
	// validate: one error, then a list, each on its field (the form shows them there)
	er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tolak"}), "cek_pelanggan")
	if er["field"] != "customer_name" || er["message"] != "Nama ini ditolak skrip." || get(er, "errors", 0, "field") != "customer_name" {
		t.Fatalf("validate: %v", er)
	}
	er = scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tolak dua"}), "cek_pelanggan")
	if get(er, "errors", 1, "field") != "npwp" || get(er, "errors", 1, "code") != "script_failed" {
		t.Fatalf("validate list: %v", er)
	}
	// after_save, sync, as the person, in the save's transaction
	l := e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Buat pelanggan", "phone": "081234567890"}).JSON
	if n := e.scalar("select count(*) from r_customer where org_id = 'kopi-senja' and customer_name = $1", "Pelanggan "+l["name"].(string)); n != int64(1) {
		t.Fatalf("after_save created %v customers", n)
	}
	// after_submit and after_cancel, with ctx.before
	inv := e.newInvoice()
	sub := e.must(200, "POST", "/api/v1/r/sales_invoice/"+inv+"/submit", map[string]any{"force": true}).JSON
	name := sub["name"].(string)
	runs := e.scriptRuns("ajukan_faktur")
	if len(runs) != 1 || get(runs, 0, "outcome") != "ok" || get(runs, 0, "log") != "diajukan "+name+" dari 0" || get(runs, 0, "actor") != "ceo@saga.co.id" ||
		get(runs, 0, "trigger") != "event" || get(runs, 0, "record") != name || get(runs, 0, "version") == "" {
		t.Fatalf("after_submit run: %v", runs)
	}
	if n := e.scalar("select count(*) from rk_notices where org_id = 'kopi-senja' and kind = 'site.ajukan_faktur'"); n.(int64) < 1 {
		t.Fatalf("rk.notify raised %v notices", n)
	}
	e.must(200, "POST", "/api/v1/r/sales_invoice/"+name+"/cancel", map[string]any{})
	if runs := e.scriptRuns("batal_faktur"); len(runs) != 1 || get(runs, 0, "log") != "batal "+name+" 2" {
		t.Fatalf("after_cancel run: %v", runs)
	}
	// api: the caller is logged beside the run_as identity
	r := e.must(200, "POST", "/api/v1/m/rekap", map[string]any{"a": 1}).JSON
	if r["caller"] != "ceo@saga.co.id" || r["user"] != "script:rekap (run_as sales_manager)" || r["org"] != "kopi-senja" || get(r, "echo", "a") != 1.0 ||
		get(r, "tz", "name") != "Asia/Jakarta" || get(r, "tz", "offset_minutes") != 420.0 || r["run"] != "run_" || r["deals"].(float64) < 1 {
		t.Fatalf("api: %v", r)
	}
	if runs := e.scriptRuns("rekap"); get(runs, 0, "trigger") != "api" || get(runs, 0, "caller") != "ceo@saga.co.id" || get(runs, 0, "actor") != "script:rekap (run_as sales_manager)" {
		t.Fatalf("api run: %v", runs)
	}
	// schedule: the scheduler lists it, and a slot's job runs it as run_as with a stable run id
	found := false
	for _, it := range e.s.Sched.Status(context.Background(), "kopi-senja") {
		if it["name"] == "harian" && it["kind"] == "script" && it["cron"] == "0 2 * * *" {
			found = true
		}
	}
	if !found {
		t.Fatalf("schedule not listed: %v", e.s.Sched.Status(context.Background(), "kopi-senja"))
	}
	ctx := context.Background()
	id, err := e.s.Queue.Enqueue(ctx, nil, engine.ScriptJobKind, "kopi-senja", map[string]any{"script": "harian", "scheduled_at": "2026-12-10T02:00:00+07:00"}, engine.EnqueueOpts{MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	waitScriptJob(t, e, id, "completed")
	if n := e.scalar("select count(*) from r_lead where org_id = 'kopi-senja' and lead_name = $1 and created_by = $2", fmt.Sprintf("Harian job_%d", id), "script:harian (run_as sales_manager)"); n != int64(1) {
		t.Fatalf("schedule run wrote %v leads", n)
	}
	if runs := e.scriptRuns("harian"); get(runs, 0, "trigger") != "schedule" || get(runs, 0, "run_id") != fmt.Sprintf("job_%d", id) {
		t.Fatalf("schedule run: %v", runs)
	}
}

// waitJob waits until job id reaches state (the queue's workers run it).
func waitScriptJob(t *testing.T, e *env, id int64, state string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		res := e.sql("select state, attempt, scheduled_at, errors from rk_jobs where id = $1", id)
		if len(res.Rows) == 1 && res.Rows[0][0] == state {
			return map[string]any{"attempt": res.Rows[0][1], "scheduled_at": res.Rows[0][2], "errors": res.Rows[0][3]}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d: %v, want %s", id, res.Rows, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitScriptAttempt waits until job id is in state after attempt n.
func waitScriptAttempt(t *testing.T, e *env, id int64, state string, n int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		j := waitScriptJob(t, e, id, state)
		if j["attempt"] == int64(n) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d: attempt %v, want %d", id, j["attempt"], n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Contract 0108 §4: an event script cannot read past its person; an api script reads what its run_as role reads.
func TestScriptIdentity(t *testing.T) {
	e := scriptEnv(t)
	all := int(e.scalar("select count(*) from r_deal where org_id = 'kopi-senja'").(int64))
	rep := repEnv(t, e) // sales_rep, USR-001's deals only (deal: if owner == user.name)
	own := int(e.scalar("select count(*) from r_deal where org_id = 'kopi-senja' and owner = 'USR-001'").(int64))
	if own == all {
		t.Fatalf("fixture: the rep owns every deal (%d)", all)
	}
	rep.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Lihat peluang"})
	if runs := e.scriptRuns("hitung_peluang"); get(runs, 0, "log") != fmt.Sprintf("peluang %d", own) || get(runs, 0, "actor") != "rep@example.test" {
		t.Fatalf("event script read past its person: %v (own %d, all %d)", runs, own, all)
	}
	e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Lihat peluang"})
	if runs := e.scriptRuns("hitung_peluang"); get(runs, 0, "log") != fmt.Sprintf("peluang %d", all) {
		t.Fatalf("owner's event script: %v", runs)
	}
	if r := e.must(200, "POST", "/api/v1/m/rekap", nil).JSON; r["deals"] != float64(all) {
		t.Fatalf("run_as sales_manager reads %v deals, want %d", r["deals"], all)
	}
}

// Contract 0108 §3: what a script may never do is refused, whatever it tries, and the save fails closed.
func TestScriptForbidden(t *testing.T) {
	e := scriptEnv(t)
	call := func(body map[string]any) *resp { return e.do("POST", "/api/v1/m/uji_larangan", body) }
	if r := e.must(200, "POST", "/api/v1/m/uji_larangan", map[string]any{"case": "sql"}).JSON; r["sql"] != "undefined" || r["query"] != "undefined" ||
		r["keys"] != "connector,create,find,get,log,notify,now,org,transition,tz,update,user" || r["form"] != "undefined" {
		t.Fatalf("the realm has more than rk: %v", r)
	}
	inv := e.newInvoice()
	refusal := func(c, want string, extra map[string]any) {
		t.Helper()
		body := map[string]any{"case": c}
		for k, v := range extra {
			body[k] = v
		}
		er := scriptFailed(t, call(body), "uji_larangan")
		if !strings.Contains(er["message"].(string), want) {
			t.Fatalf("%s: %v, want %q", c, er, want)
		}
	}
	refusal("submit", "cannot set docstatus", map[string]any{"name": inv})
	if ds := e.scalar("select docstatus from r_sales_invoice where name = $1", inv); ds != int64(0) {
		t.Fatalf("the invoice moved to %v", ds)
	}
	refusal("ledger", "is a ledger", nil)
	p := get(e.must(201, "POST", "/api/v1/r/pengajuan", map[string]any{"perihal": "Uji"}).JSON, "name").(string)
	refusal("workflow", "workflow field", map[string]any{"name": p})
	refusal("transition", "submits or cancels", map[string]any{"name": p})
	refusal("eval", "eval is not defined", nil)
	refusal("function", "Function is not defined", nil)
	// a refused write cannot be caught: the run ends there
	refusal("catch", "is a ledger", nil)
	if n := e.scalar("select count(*) from r_crew_ledger"); n != int64(0) {
		t.Fatalf("%v ledger rows", n)
	}
	sub := get(e.must(200, "POST", "/api/v1/r/sales_invoice/"+inv+"/submit", map[string]any{"force": true}).JSON, "name").(string)
	refusal("submitted", "is submitted", map[string]any{"name": sub})
	// a form-and-server script that reaches a server call by another spelling is still refused on the server
	er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tulis"}), "cek_pelanggan")
	if !strings.Contains(er["message"].(string), "runs on the server only") {
		t.Fatalf("shared script wrote: %v", er)
	}
	// fail closed: after_save created a customer, then threw; the lead and the customer are both rolled back
	scriptFailed(t, e.do("POST", "/api/v1/r/lead", map[string]any{"lead_name": "Gagal setelah", "phone": "081234567890"}), "catat_prospek")
	if n := e.scalar("select count(*) from r_lead where lead_name = 'Gagal setelah'"); n != int64(0) {
		t.Fatalf("the save survived its failed script: %v", n)
	}
	if n := e.scalar("select count(*) from r_customer where customer_name = 'Dari skrip gagal'"); n != int64(0) {
		t.Fatalf("the script's write survived: %v", n)
	}
	if runs := e.scriptRuns("catat_prospek"); get(runs, 0, "outcome") != "failed" || get(runs, 0, "error") != "sengaja gagal" || get(runs, 0, "line") != 2.0 {
		t.Fatalf("a rolled-back run is still logged: %v", runs)
	}
}

// Acceptance of #364: scripts cannot bypass RLS. A script of kopi-senja, whatever its identity, never sees pt_beta's
// rows: rk.get of its record is null, rk.find leaves them out.
func TestScriptsCannotBypassRLS(t *testing.T) {
	e := scriptEnv(t)
	other := e.scalar("select name from r_customer where org_id = 'pt_beta' and customer_name = 'Milik toko lain'").(string)
	if mine := e.scalar("select count(*) from r_customer where org_id = 'kopi-senja' and name = $1", other); mine != int64(0) {
		t.Skipf("the fixture names a kopi-senja customer %s too", other)
	}
	r := e.must(200, "POST", "/api/v1/m/uji_larangan", map[string]any{"case": "other_org", "name": other}).JSON
	if r["get"] != nil || r["find"] != 0.0 {
		t.Fatalf("a script read another org: %v", r)
	}
}

// Contract 0108 §5: each limit ends the run with script_limit {kind}, and the save fails closed.
func TestScriptLimits(t *testing.T) {
	e := scriptEnv(t)
	for name, kind := range map[string]string{"Putar": "cpu", "Boros": "memory", "Cerewet": "calls", "Gemuk": "payload"} {
		start := time.Now()
		er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": name}), "cek_pelanggan")
		if er["limit"] != kind {
			t.Fatalf("%s: %v, want limit %s", name, er, kind)
		}
		if kind == "cpu" && time.Since(start) > 3*time.Second {
			t.Fatalf("the CPU cut took %v", time.Since(start))
		}
		if n := e.scalar("select count(*) from r_customer where customer_name = $1", name); n != int64(0) {
			t.Fatalf("%s saved", name)
		}
	}
	if runs := e.scriptRuns("cek_pelanggan"); get(runs, 0, "outcome") != "limit" || !strings.HasPrefix(get(runs, 0, "error").(string), "script_limit") {
		t.Fatalf("limit run: %v", runs)
	}
	// rows read: lowered for the test so a find of the fixture's customers passes it
	was := meta.ScriptKernelLimits[meta.ScriptValidate]
	low := was
	low.Rows = 3
	meta.ScriptKernelLimits[meta.ScriptValidate] = low
	defer func() { meta.ScriptKernelLimits[meta.ScriptValidate] = was }()
	if er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Baris"}), "cek_pelanggan"); er["limit"] != "rows" {
		t.Fatalf("rows: %v", er)
	}
	// an api script's answer is at most 1 MiB
	if er := scriptFailed(t, e.do("POST", "/api/v1/m/uji_larangan", map[string]any{"case": "big"}), "uji_larangan"); er["limit"] != "payload" {
		t.Fatalf("big answer: %v", er)
	}
}

// Contract 0108 §3: POST /api/v1/m/<name> needs a signed-in caller holding call, takes at most 256 KiB, and refuses
// scope-limited tokens.
func TestScriptAPIAuth(t *testing.T) {
	e := scriptEnv(t)
	if r := (&env{t: t, ts: e.ts}).do("POST", "/api/v1/m/rekap", nil); r.Status != 401 {
		t.Fatalf("anonymous: %d", r.Status)
	}
	rep := repEnv(t, e)
	if r := rep.do("POST", "/api/v1/m/rekap", nil); r.Status != 403 || get(r.JSON, "error", "code") != "forbidden" {
		t.Fatalf("no call grant: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/m/harian", nil); r.Status != 404 {
		t.Fatalf("a schedule script is no endpoint: %d", r.Status)
	}
	if r := e.do("POST", "/api/v1/m/tidak_ada", nil); r.Status != 404 {
		t.Fatalf("unknown: %d", r.Status)
	}
	if r := e.do("POST", "/api/v1/m/rekap", map[string]any{"x": strings.Repeat("a", 300<<10)}); r.Status != 413 || get(r.JSON, "error", "code") != "too_large" {
		t.Fatalf("over 256 KiB: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/m/rekap", map[string]any{"x": strings.Repeat("a", 200<<10)}); r.Status != 200 {
		t.Fatalf("under 256 KiB: %d %s", r.Status, r.Body)
	}
	// an unscoped API token of the owner calls it; a members:write token is scope-limited
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "skrip"}).JSON["token"].(string)
	if r := (&env{t: t, ts: e.ts, token: tok}).do("POST", "/api/v1/m/rekap", nil); r.Status != 200 {
		t.Fatalf("token: %d %s", r.Status, r.Body)
	}
	scoped := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "anggota", "scopes": []any{"members:write"}}).JSON["token"].(string)
	if r := (&env{t: t, ts: e.ts, token: scoped}).do("POST", "/api/v1/m/rekap", nil); r.Status != 403 || get(r.JSON, "error", "code") != "scope_limited" {
		t.Fatalf("scoped token: %d %s", r.Status, r.Body)
	}
	ai := assistantEnv(t, e, 10*time.Minute)
	if r := ai.do("POST", "/api/v1/m/rekap", nil); r.Status != 403 || get(r.JSON, "error", "code") != "scope_limited" && get(r.JSON, "error", "code") != "ai_forbidden" {
		t.Fatalf("assistant token: %d %s", r.Status, r.Body)
	}
}

// Contract 0108 §6: an async after_* run is queued in the save's transaction, retried 1 min later on failure, runs
// with a stable ctx.run_id (so a second delivery changes nothing), gives up after four attempts with an owner notice,
// and fails with actor_gone when its person left.
func TestScriptAsync(t *testing.T) {
	e := scriptEnv(t)
	e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "GAGAL"})
	c := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Antre"}).JSON
	id := e.scalar(`select max(id) from rk_jobs where kind = 'script' and args->>'script' = 'antre_pelanggan' and args->>'name' = $1`, c["name"]).(int64)
	j := waitScriptJob(t, e, id, "retryable")
	if at := j["scheduled_at"].(time.Time); time.Until(at) < 50*time.Second || time.Until(at) > 70*time.Second {
		t.Fatalf("first retry at %v, want in 1 min", at)
	}
	if !strings.Contains(fmt.Sprint(j["errors"]), "belum bisa") {
		t.Fatalf("errors: %v", j["errors"])
	}
	e.sql("delete from r_customer where customer_name = 'GAGAL'")
	e.sql("update rk_jobs set scheduled_at = now() where id = $1", id)
	waitScriptJob(t, e, id, "completed")
	tag := fmt.Sprintf("Jejak job_%d", id)
	if n := e.scalar("select count(*) from r_lead where lead_name = $1 and created_by = 'ceo@saga.co.id'", tag); n != int64(1) {
		t.Fatalf("leads %v", n)
	}
	// at least once: a second delivery of the same job runs with the same run id and changes nothing
	e.sql("update rk_jobs set state = 'available', scheduled_at = now() where id = $1", id)
	waitScriptJob(t, e, id, "completed")
	if n := e.scalar("select count(*) from r_lead where lead_name = $1", tag); n != int64(1) {
		t.Fatalf("not idempotent: %v leads", n)
	}
	runs := e.scriptRuns("antre_pelanggan")
	seen := 0
	for _, r := range runs {
		if get(r, "run_id") == fmt.Sprintf("job_%d", id) {
			seen++
		}
	}
	if seen != 3 {
		t.Fatalf("runs of job %d: %d, want 3 (failed, ok, ok)", id, seen)
	}
	// give up: the fourth failure is final and tells the owner
	g := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Selalu gagal"}).JSON
	gid := e.scalar(`select max(id) from rk_jobs where kind = 'script' and args->>'name' = $1`, g["name"]).(int64)
	for attempt := 1; attempt <= engine.ScriptAsyncRetries+1; attempt++ {
		state := "retryable"
		if attempt == engine.ScriptAsyncRetries+1 {
			state = "discarded"
		}
		j := waitScriptAttempt(t, e, gid, state, attempt)
		if attempt <= len(engine.ScriptRetryDelays) {
			want := engine.ScriptRetryDelays[attempt-1]
			if d := time.Until(j["scheduled_at"].(time.Time)); d < want-15*time.Second || d > want+15*time.Second {
				t.Fatalf("attempt %d waits %v, want %v", attempt, d, want)
			}
			e.sql("update rk_jobs set scheduled_at = now() where id = $1", gid)
		}
	}
	if n := e.scalar("select count(*) from rk_notices where org_id = 'kopi-senja' and kind = $1", engine.ScriptGaveUpKind); n.(int64) < 1 {
		t.Fatalf("no gave-up notice")
	}
	// actor_gone: the person is no member any more
	_, err := e.s.Engine.RunScriptJob(context.Background(), engine.ScriptJob{ID: 999999, Org: "kopi-senja", Attempt: 1, MaxAttempts: 4,
		Args: map[string]any{"script": "antre_pelanggan", "event": "after_save", "model": "customer", "name": c["name"],
			"actor": map[string]any{"id": "pergi@example.test", "roles": []any{"sales_rep"}}}})
	var se *engine.StatusError
	if !asStatus(err, &se) || se.Code != "actor_gone" {
		t.Fatalf("actor gone: %v", err)
	}
}

func asStatus(err error, se **engine.StatusError) bool {
	for err != nil {
		if x, ok := err.(*engine.StatusError); ok {
			*se = x
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// Contract 0108 §6: the owner switches a script off from its page (audited, no change set): a disabled validate no
// longer refuses saves. A change set that touches the script switches it on again.
func TestScriptDisableSwitch(t *testing.T) {
	e := scriptEnv(t)
	scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tolak"}), "cek_pelanggan")
	rep := repEnv(t, e)
	if r := rep.do("POST", "/api/v1/scripts/cek_pelanggan/disable", nil); r.Status != 403 {
		t.Fatalf("rep disables: %d", r.Status)
	}
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "t"}).JSON["token"].(string)
	if r := (&env{t: t, ts: e.ts, token: tok}).do("POST", "/api/v1/scripts/cek_pelanggan/disable", nil); r.Status != 403 {
		t.Fatalf("a token disables: %d", r.Status)
	}
	d := e.must(200, "POST", "/api/v1/scripts/cek_pelanggan/disable", nil).JSON
	if d["disabled"] != true || d["changed"] != true {
		t.Fatalf("disable: %v", d)
	}
	if n := e.scalar("select count(*) from rk_audit where kind = 'script.disabled' and target = 'script/cek_pelanggan' and actor = 'ceo@saga.co.id'"); n != int64(1) {
		t.Fatalf("audit %v", n)
	}
	e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tolak"})
	info := e.must(200, "GET", "/api/v1/scripts/cek_pelanggan", nil).JSON
	if get(info, "disabled", "disabled_by") != "ceo@saga.co.id" || !strings.Contains(info["code"].(string), "function validate") || get(info, "manifest", "on") != "validate" {
		t.Fatalf("script page: %v", info)
	}
	// switching it on is a change set, and a high-risk one
	code := testScripts["cek_pelanggan.js"] + "\n// diperbaiki\n"
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Perbaiki cek pelanggan",
		"ops": []any{map[string]any{"op": "replace", "path": "scripts/cek_pelanggan.js", "content": code}}}).JSON
	if cs["risk"] != "high" {
		t.Fatalf("script change set risk %v", cs["risk"])
	}
	e.must(200, "POST", "/api/v1/changesets/"+cs["id"].(string)+"/preview", nil)
	approveApply(e, cs["id"].(string))
	if n := e.scalar("select count(*) from rk_script_state where script = 'cek_pelanggan'"); n != int64(0) {
		t.Fatalf("still off after the change set")
	}
	if n := e.scalar("select count(*) from rk_audit where kind = 'script.enabled' and target = 'script/cek_pelanggan'"); n != int64(1) {
		t.Fatalf("enable audit %v", n)
	}
	scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tolak"}), "cek_pelanggan")
}

// Contract 0108 §2: the preview compiles changed scripts with the kernel's QuickJS build: a syntax error the
// validators' lexical check does not see makes the change set invalid; a patch op cannot touch a script's code.
func TestScriptChangeSetCompile(t *testing.T) {
	e := scriptEnv(t)
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Skrip rusak",
		"ops": []any{map[string]any{"op": "replace", "path": "scripts/batal_faktur.js", "content": "function after_cancel(doc) { let let = 1; }\n"}}}).JSON
	r := e.do("POST", "/api/v1/changesets/"+cs["id"].(string)+"/validate", nil)
	errs := fmt.Sprint(get(r.JSON, "validation", "errors"))
	if !strings.Contains(errs, "script_compile") || !strings.Contains(errs, "scripts/batal_faktur.js") {
		t.Fatalf("validate: %d %s", r.Status, r.Body)
	}
	bad := e.do("POST", "/api/v1/changesets", map[string]any{"title": "Tambal kode",
		"ops": []any{map[string]any{"op": "patch", "path": "scripts/batal_faktur.js", "patch": []any{map[string]any{"op": "add", "path": "/x", "value": 1}}}}})
	if bad.Status == 201 {
		v := e.do("POST", "/api/v1/changesets/"+bad.JSON["id"].(string)+"/validate", nil)
		if !strings.Contains(string(v.Body), "use replace") {
			t.Fatalf("patch on code: %s", v.Body)
		}
	}
}

// Contract 0108 §7: the run log scrubs secrets from the log and the error, and the error that leaves too.
func TestScriptLogScrubbing(t *testing.T) {
	e := scriptEnv(t)
	r := e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Rahasia"})
	scriptFailed(t, r, "cek_pelanggan")
	if strings.Contains(string(r.Body), scriptSecret) {
		t.Fatalf("the answer carries the secret: %s", r.Body)
	}
	runs := e.scriptRuns("cek_pelanggan")
	lg, er := get(runs, 0, "log").(string), get(runs, 0, "error").(string)
	if strings.Contains(lg, scriptSecret) || strings.Contains(er, scriptSecret) || !strings.Contains(lg, logx.Redacted) || !strings.Contains(er, logx.Redacted) {
		t.Fatalf("log %q error %q", lg, er)
	}
	if n := e.scalar("select count(*) from rk_script_runs where log like $1 or error like $1", "%"+scriptSecret+"%"); n != int64(0) {
		t.Fatalf("%v rows hold the secret", n)
	}
}

// Contract 0108 §6, §7: the scripts' pages are the owner's and head office's; more than half of the last 20 runs
// failing raises kernel.script.failing once.
func TestScriptPagesAndFailingNotice(t *testing.T) {
	e := scriptEnv(t)
	list := e.must(200, "GET", "/api/v1/scripts", nil).JSON["scripts"].([]any)
	names := map[string]map[string]any{}
	for _, x := range list {
		names[get(x, "name").(string)] = x.(map[string]any)
	}
	if len(names) != len(testScripts)/2 || get(names["rekap"], "path") != "/api/v1/m/rekap" || get(names["rekap"], "callers", 0) != "owner" ||
		get(names["cek_pelanggan"], "limits", "CPUMs") != 200.0 || get(names["harian"], "schedule") != "0 2 * * *" {
		t.Fatalf("scripts: %v", list)
	}
	if got := call(e, "rangka_scripts", nil); !sameJSON(t, got, map[string]any{"scripts": list}) {
		t.Fatalf("rangka_scripts = %v", got)
	}
	rep := repEnv(t, e)
	for _, p := range []string{"/api/v1/scripts", "/api/v1/scripts/rekap", "/api/v1/scripts/rekap/runs"} {
		if r := rep.do("GET", p, nil); r.Status != 403 {
			t.Fatalf("rep %s: %d", p, r.Status)
		}
	}
	for i := 0; i < 11; i++ {
		scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Eval"}), "cek_pelanggan")
	}
	if n := e.scalar("select count(*) from rk_notices where kind = $1", engine.ScriptFailingKind); n != int64(0) {
		t.Fatalf("notice before 20 runs")
	}
	for i := 0; i < 9; i++ {
		e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": fmt.Sprintf("Biasa %d", i)})
	}
	scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Eval"}), "cek_pelanggan")
	if n := e.scalar("select count(distinct event_id) from rk_notices where kind = $1", engine.ScriptFailingKind); n != int64(1) {
		t.Fatalf("failing notices %v", n)
	}
	st := e.must(200, "GET", "/api/v1/scripts/cek_pelanggan", nil).JSON
	if get(st, "stats", "failures").(float64) < 12 || get(st, "stats", "last_outcome") != "failed" {
		t.Fatalf("stats %v", st["stats"])
	}
	// the tick's chore prunes runs past 14 days
	e.sql("update rk_script_runs set started_at = $1 where script = 'cek_pelanggan'", e.s.Engine.Now().Add(-15*24*time.Hour))
	e.s.pruneScriptRuns(context.Background())
	if n := e.scalar("select count(*) from rk_script_runs where script = 'cek_pelanggan'"); n != int64(0) {
		t.Fatalf("%v old runs kept", n)
	}
}

// Contract 0108 §6, 0040: a schedule script's job inside a tick takes its CPU from the tick's budget.
func TestScriptScheduleInTick(t *testing.T) {
	e := scriptEnv(t)
	id, err := e.s.Queue.Enqueue(context.Background(), nil, engine.ScriptJobKind, "kopi-senja", map[string]any{"script": "harian"}, engine.EnqueueOpts{MaxAttempts: 1, RunAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := jobs.WithTickDeadline(context.Background(), time.Now().Add(-time.Second))
	out, err := e.s.runScriptJob(ctx, &jobs.Job{ID: id, Kind: engine.ScriptJobKind, Org: "kopi-senja", Args: map[string]any{"script": "harian"}, Attempt: 1, MaxAttempts: 1})
	if err == nil {
		t.Fatalf("a run past its tick's end succeeded: %v", out)
	}
}

// Contract 0108 (#365): form scripts. Form events never run on the server; /meta hands a model's form scripts (form
// events and runs: [form, server] checks, with the form's limit) to who may read the model, without the ones the owner
// turned off, plus what rk.user, rk.org and rk.tz answer in the form.
func TestFormScriptsServed(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		writeTree(t, filepath.Join(site, "scripts"), map[string]string{
			"cek_pelanggan.rk": testScripts["cek_pelanggan.rk"], "cek_pelanggan.js": testScripts["cek_pelanggan.js"],
			"kota_besar.rk": testScripts["kota_besar.rk"], "kota_besar.js": testScripts["kota_besar.js"],
			"isi_awal.rk":     scriptHead + "script: isi_awal\nmodel: customer\non: form_load\n",
			"isi_awal.js":     `function form_load(doc) { rk.log("form only"); throw new Error("a form event ran on the server"); }`,
			"ubah_kota.rk":    scriptHead + "script: ubah_kota\nmodel: customer\non: form_change\nfields: [city]\n",
			"ubah_kota.js":    `function form_change(doc) { form.set("city", String(doc.city).toUpperCase()); }`,
			"tombol_rekap.rk": scriptHead + "script: tombol_rekap\nmodel: customer\non: form_button\nbutton: {label: {id: Rekap}, call: rekap}\n",
			"tombol_rekap.js": `function form_button(doc, ctx) { if (ctx.reply) form.message("ok", "ok"); return {}; }`,
			"prospek_awal.rk": scriptHead + "script: prospek_awal\nmodel: lead\non: form_load\n",
			"prospek_awal.js": `function form_load(doc) { form.hide("email"); }`,
			"rekap.rk":        testScripts["rekap.rk"], "rekap.js": testScripts["rekap.js"],
		})
		appendFile(t, filepath.Join(site, "system.rk"), "\nscripts:\n  grants:\n    - {role: owner, call: [rekap]}\n")
	})
	e.login()
	// saves never run form events: the throwing form_load is not even logged
	e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Toko Form", "city": "bogor"})
	if n := e.scalar("select count(*) from rk_script_runs where script in ('isi_awal', 'ubah_kota', 'tombol_rekap')"); n != int64(0) {
		t.Fatalf("a form event ran on the server: %v runs", n)
	}
	m := e.must(200, "GET", "/api/v1/meta", nil).JSON
	list, _ := get(m, "models", "customer", "scripts").([]any)
	byName := map[string]map[string]any{}
	for _, x := range list {
		byName[x.(map[string]any)["name"].(string)] = x.(map[string]any)
	}
	for _, want := range []string{"cek_pelanggan", "isi_awal", "ubah_kota", "tombol_rekap"} {
		if byName[want] == nil {
			t.Fatalf("customer scripts %v, missing %s", list, want)
		}
	}
	if byName["kota_besar"] != nil {
		t.Fatal("a server-only before_save is sent to the form")
	}
	if get(byName["isi_awal"], "limits", "cpu_ms") != 100.0 || get(byName["isi_awal"], "limits", "calls") != 20.0 {
		t.Fatalf("limits %v", byName["isi_awal"]["limits"])
	}
	if get(byName["tombol_rekap"], "button", "call") != "rekap" || get(byName["ubah_kota"], "fields", 0) != "city" ||
		!strings.Contains(byName["cek_pelanggan"]["code"].(string), "function validate") {
		t.Fatalf("form scripts %v", byName)
	}
	if get(m, "scripts_env", "user", "id") != "ceo@saga.co.id" || get(m, "scripts_env", "org") != "kopi-senja" || get(m, "scripts_env", "timezone") != "Asia/Jakarta" {
		t.Fatalf("scripts_env %v", m["scripts_env"])
	}
	// who may not read a model gets none of its scripts
	rm := repEnv(t, e).must(200, "GET", "/api/v1/meta", nil).JSON
	for _, model := range []string{"customer", "lead"} {
		mm, _ := get(rm, "models", model).(map[string]any)
		if mm == nil {
			continue
		}
		read, _ := get(mm, "can", "read").(bool)
		if _, has := mm["scripts"]; has != read {
			t.Fatalf("rep: %s can.read %v, scripts sent %v", model, read, has)
		}
	}
	// a script the owner turned off is not sent to the form either
	e.must(200, "POST", "/api/v1/scripts/isi_awal/disable", nil)
	m = e.must(200, "GET", "/api/v1/meta", nil).JSON
	for _, x := range get(m, "models", "customer", "scripts").([]any) {
		if x.(map[string]any)["name"] == "isi_awal" {
			t.Fatal("a disabled form script is still sent")
		}
	}
}
