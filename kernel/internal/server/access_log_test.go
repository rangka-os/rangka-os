package server

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Contract 0123: reads of sensitive models are recorded in rk_audit (access.*), and the owner reads and exports the
// log, the export itself audited.

const payslipRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: payslip
label: {id: Slip gaji}
naming: SLIP-{####}
title_field: employee
sensitive: true
fields:
  - {name: employee, type: data, label: {id: Karyawan}, required: true, in_list: true}
  - {name: period, type: data, label: {id: Periode}, in_list: true}
  - {name: net_pay, type: currency, label: {id: Gaji bersih}}
permissions:
  - {role: owner, read: true, create: true, write: true, delete: true, export: true}
  - {role: sales_manager, read: true, export: true}
`

const managerEmail = "manajer@saga.co.id"

// accessEnv is the demo site with a sensitive payslip model in the crm app and the deal model marked sensitive by a
// company overlay; the owner is signed in and a sales manager exists (password rahasia-123).
func accessEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		writeFile(t, filepath.Join(apps, "crm", "models", "payslip.rk"), payslipRK)
		writeFile(t, filepath.Join(site, "custom", "deal.rk"), "model: deal\nsensitive: true\n")
	})
	e.login()
	edgeMemberRole(e, managerEmail, "sales_manager")
	return e
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// auditLog is the owner's GET /api/v1/audit with query q.
func auditLog(e *env, q string) []map[string]any {
	e.t.Helper()
	var out []map[string]any
	for _, x := range e.must(200, "GET", "/api/v1/audit?"+q, nil).JSON["data"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return out
}

func (e *env) payslip(employee string) string {
	e.t.Helper()
	return e.must(201, "POST", "/api/v1/r/payslip", map[string]any{"employee": employee, "period": "2026-11", "net_pay": 5250000}).JSON["name"].(string)
}

// The issue's acceptance: a payslip view by a manager appears in the log.
func TestPayslipViewByManagerIsLogged(t *testing.T) {
	e := accessEnv(t)
	slip := e.payslip("Budi Santoso")
	other := e.payslip("Sari Dewi")
	if m := e.must(200, "GET", "/api/v1/meta", nil).JSON; get(m, "models", "payslip", "sensitive") != true || get(m, "models", "lead", "sensitive") != false ||
		get(m, "models", "deal", "sensitive") != true {
		t.Fatalf("meta sensitive: payslip %v lead %v deal %v", get(m, "models", "payslip", "sensitive"), get(m, "models", "lead", "sensitive"), get(m, "models", "deal", "sensitive"))
	}
	if n := len(auditLog(e, "kind=access.")); n != 0 {
		t.Fatalf("creating payslips wrote %d access entries", n)
	}

	mgr := e.userEnv(managerEmail, "rahasia-123")
	mgr.must(200, "GET", "/api/v1/r/payslip/"+slip, nil)
	views := auditLog(e, "kind=access.view&actor="+url.QueryEscape(managerEmail))
	if len(views) != 1 {
		t.Fatalf("views: %v", views)
	}
	v := views[0]
	if v["target"] != "payslip/"+slip || v["model"] != "payslip" || v["actor"] != managerEmail || v["summary"] != "Membuka slip gaji "+slip ||
		get(v, "data", "via") != "api" || get(v, "data", "actor_kind") != "person" || get(v, "data", "ip") == nil || get(v, "data", "what") != nil {
		t.Fatalf("view entry: %v", v)
	}
	// within 5 minutes the same open is one entry
	mgr.must(200, "GET", "/api/v1/r/payslip/"+slip, nil)
	if n := len(auditLog(e, "kind=access.view&actor="+url.QueryEscape(managerEmail))); n != 1 {
		t.Fatalf("a second open within 5 minutes wrote another entry (%d)", n)
	}

	// a model that is not sensitive leaves nothing; a refused read leaves nothing
	e.must(200, "GET", "/api/v1/r/lead", nil)
	edgeMemberRole(e, "rep@saga.co.id", "sales_rep")
	rep := e.userEnv("rep@saga.co.id", "rahasia-123")
	rep.must(403, "GET", "/api/v1/r/payslip/"+slip, nil)
	for _, x := range auditLog(e, "kind=access.") {
		if x["actor"] == "rep@saga.co.id" || x["model"] == "lead" {
			t.Fatalf("unexpected entry: %v", x)
		}
	}

	// list, export and a report
	mgr.must(200, "GET", "/api/v1/r/payslip?q=Budi", nil)
	l := auditLog(e, "kind=access.list")
	if len(l) != 1 || l[0]["target"] != "payslip" || get(l[0], "data", "rows") != 1.0 || get(l[0], "data", "q") != "Budi" || l[0]["summary"] != "Melihat daftar slip gaji" {
		t.Fatalf("list entry: %v", l)
	}
	mgr.must(200, "GET", "/api/v1/r/payslip?q=Sari", nil) // paging and searching a list is one visit
	if n := len(auditLog(e, "kind=access.list")); n != 1 {
		t.Fatalf("list entries %d", n)
	}
	mgr.must(200, "GET", "/api/v1/export/r/payslip", nil)
	mgr.must(200, "GET", "/api/v1/export/r/payslip?format=xlsx", nil)
	ex := auditLog(e, "kind=access.export")
	if len(ex) != 2 || get(ex[0], "data", "format") != "xlsx" || get(ex[1], "data", "format") != "csv" || get(ex[1], "data", "rows") != 2.0 ||
		ex[1]["summary"] != "Mengekspor 2 baris slip gaji (csv)" {
		t.Fatalf("export entries (never collapsed): %v", ex)
	}
	mgr.must(200, "GET", "/api/v1/aggregate/payslip?fn=count", nil)
	if r := auditLog(e, "kind=access.report"); len(r) != 1 || r[0]["target"] != "payslip" || get(r[0], "data", "fn") != "count" {
		t.Fatalf("report entry: %v", r)
	}

	// the owner's history and timeline of the other payslip: one entry for each, again within 5 minutes nothing more
	e.must(200, "GET", "/api/v1/r/payslip/"+other+"/versions", nil)
	e.must(200, "GET", "/api/v1/r/payslip/"+other+"/timeline", nil)
	e.must(200, "GET", "/api/v1/r/payslip/"+other+"/versions", nil)
	ov := auditLog(e, "kind=access.view&actor=ceo%40saga.co.id")
	if len(ov) != 2 || ov[0]["target"] != "payslip/"+other || get(ov[0], "data", "what") != "timeline" || get(ov[1], "data", "what") != "versions" ||
		ov[0]["summary"] != "Membuka linimasa slip gaji "+other {
		t.Fatalf("owner views: %v", ov)
	}

	// a file attached to a payslip is read like the payslip; the later ranges of the same download are not entries
	up := e.upload("/api/v1/r/payslip/"+slip+"/attachments", "slip.pdf", pdfBytes)
	if up.Status != 201 {
		t.Fatalf("upload: %s", up.Body)
	}
	attURL := e.must(200, "GET", "/api/v1/r/payslip/"+slip+"/attachments", nil).JSON["data"].([]any)[0].(map[string]any)["url"].(string)
	mgr.must(200, "GET", attURL, nil)
	mgr.hdr = http.Header{"Range": {"bytes=10-20"}}
	mgr.must(206, "GET", attURL, nil)
	mgr.hdr = nil
	at := auditLog(e, "kind=access.view&actor="+url.QueryEscape(managerEmail)+"&model=payslip")
	if len(at) != 2 || get(at[0], "data", "what") != "attachment" || get(at[0], "data", "file") != "slip.pdf" || at[0]["target"] != "payslip/"+slip ||
		at[0]["summary"] != "Membuka lampiran slip.pdf dari slip gaji "+slip {
		t.Fatalf("attachment entries: %v", at)
	}

	// MCP with the manager's token
	tok := personToken(e, managerEmail, "kopi-senja")
	if got := call(tok, "rangka_get_record", map[string]any{"model": "payslip", "name": other}); got["name"] != other {
		t.Fatalf("mcp get: %v", got)
	}
	mv := auditLog(e, "kind=access.view&actor="+url.QueryEscape(managerEmail)+"&model=payslip")
	if len(mv) != 3 || mv[0]["target"] != "payslip/"+other || get(mv[0], "data", "via") != "mcp" || get(mv[0], "data", "actor_kind") != "token" ||
		get(mv[0], "data", "token_id") == nil {
		t.Fatalf("mcp view: %v", mv)
	}
	call(tok, "rangka_query", map[string]any{"model": "lead"})
	for _, x := range auditLog(e, "kind=access.list") {
		if x["target"] == "lead" {
			t.Fatalf("a lead query was logged: %v", x)
		}
	}
}

// A print of a sensitive model is access.print (no record.print); a dashboard over a sensitive model is a report, its
// export an export (contract 0123 §2).
func TestSensitivePrintAndDashboard(t *testing.T) {
	e := printEnv(t, func(apps, site string) {
		writeFile(t, filepath.Join(site, "custom", "sales_invoice.rk"), "model: sales_invoice\nsensitive: true\n")
		writeFile(t, filepath.Join(site, "custom", "deal.rk"), "model: deal\nsensitive: true\n")
	})
	name := e.submittedInvoice("CUST-0012")
	e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/print", nil)
	e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/print", nil)
	if n := dbOne(e, "select count(*) from rk_audit where kind = 'record.print'"); n != int64(0) {
		t.Fatalf("record.print entries for a sensitive model: %v", n)
	}
	pr := auditLog(e, "kind=access.print")
	if len(pr) != 2 || pr[0]["target"] != "sales_invoice/"+name || pr[0]["summary"] != "sales_invoice (html)" || get(pr[0], "data", "as") != "html" ||
		get(pr[0], "data", "format") != "sales_invoice" || get(pr[0], "data", "via") != "api" {
		t.Fatalf("print entries (never collapsed): %v", pr)
	}
	// the screen's "Mencetak" asks for both kinds
	if both := auditLog(e, "kind=access.print,record.print"); len(both) != 2 {
		t.Fatalf("print kinds: %v", both)
	}

	e.must(200, "GET", "/api/v1/dashboards/crm_overview", nil)
	e.must(200, "GET", "/api/v1/dashboards/crm_overview", nil) // the cache's answer: still seen, collapsed
	d := auditLog(e, "kind=access.report")
	if len(d) != 1 || d[0]["target"] != "dashboard/crm_overview" || d[0]["model"] != "" || !strings.Contains(strings.Join(strs(get(d[0], "data", "models")), ","), "deal") {
		t.Fatalf("dashboard entry: %v", d)
	}
	if byModel := auditLog(e, "kind=access.report&model=deal"); len(byModel) != 1 {
		t.Fatalf("model filter misses a dashboard entry: %v", byModel)
	}
	e.must(200, "GET", "/api/v1/export/dashboards/crm_overview", nil)
	if x := auditLog(e, "kind=access.export"); len(x) != 1 || x[0]["target"] != "dashboard/crm_overview" || get(x[0], "data", "format") != "csv" {
		t.Fatalf("dashboard export entry: %v", x)
	}
}

// The issue's acceptance: the export of the audit is itself audited.
func TestAuditExportIsAudited(t *testing.T) {
	e := accessEnv(t)
	slip := e.payslip("Budi Santoso")
	mgr := e.userEnv(managerEmail, "rahasia-123")
	mgr.must(200, "GET", "/api/v1/r/payslip/"+slip, nil)
	mgr.must(200, "GET", "/api/v1/export/r/payslip", nil)

	r := e.must(200, "GET", "/api/v1/audit/export?kind=access.&actor="+url.QueryEscape(managerEmail), nil)
	if ct := r.Header.Get("Content-Type"); ct != "text/csv; charset=utf-8" || !strings.Contains(r.Header.Get("Content-Disposition"), "log-audit-") {
		t.Fatalf("headers: %v", r.Header)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(r.Body), "\xef\xbb\xbf"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || strings.Join(rows[0], "|") != "Waktu|Pengguna|Aksi|Jenis data|Sasaran|Ringkasan|Lewat|Alamat IP|Data" {
		t.Fatalf("csv: %v", rows)
	}
	if rows[1][2] != "access.export" || rows[2][1] != managerEmail || rows[2][2] != "access.view" || rows[2][3] != "payslip" ||
		rows[2][4] != "payslip/"+slip || rows[2][6] != "api" || rows[2][7] == "" || !strings.Contains(rows[2][8], `"actor_kind":"person"`) {
		t.Fatalf("csv rows: %v", rows[1:])
	}
	if _, err := time.Parse("2006-01-02 15:04:05", rows[1][0]); err != nil {
		t.Fatalf("time column %q", rows[1][0])
	}

	ex := auditLog(e, "kind=audit.exported")
	if len(ex) != 1 || ex[0]["actor"] != "ceo@saga.co.id" || ex[0]["target"] != "audit" || get(ex[0], "data", "rows") != 2.0 ||
		get(ex[0], "data", "filters", "actor") != managerEmail || get(ex[0], "data", "filters", "kind") != "access." || get(ex[0], "data", "format") != "csv" ||
		ex[0]["summary"] != "Mengunduh log audit (2 baris)" {
		t.Fatalf("audit.exported: %v", ex)
	}
	// the next file has the first download in it
	r2 := e.must(200, "GET", "/api/v1/audit/export?kind=audit.&sep=semicolon", nil)
	if b := string(r2.Body); !strings.Contains(b, "audit.exported;") || !strings.Contains(b, "Mengunduh log audit (2 baris)") {
		t.Fatalf("second export: %s", b)
	}
	if n := len(auditLog(e, "kind=audit.exported")); n != 2 {
		t.Fatalf("audit.exported entries %d, want 2", n)
	}
	// a manager may not download it
	if r := mgr.do("GET", "/api/v1/audit/export", nil); r.Status != 403 || errCode(r) != "forbidden" {
		t.Fatalf("manager export: %d %s", r.Status, r.Body)
	}
}

func TestAuditRouteGuardsAndFilters(t *testing.T) {
	e := accessEnv(t)
	slip := e.payslip("Budi Santoso")
	mgr := e.userEnv(managerEmail, "rahasia-123")
	mgr.must(200, "GET", "/api/v1/r/payslip/"+slip, nil)

	for _, who := range []*env{mgr, assistantEnv(t, e, 10*time.Minute)} {
		if r := who.do("GET", "/api/v1/audit", nil); r.Status != 403 || errCode(r) != "forbidden" {
			t.Fatalf("guard: %d %s", r.Status, r.Body)
		}
	}
	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	if l := tok.must(200, "GET", "/api/v1/audit?kind=access.view", nil).JSON["data"].([]any); len(l) != 1 {
		t.Fatalf("owner token: %v", l)
	}

	// /system/audit hides the access log from anyone who is not an owner
	for _, x := range mgr.must(200, "GET", "/api/v1/system/audit?limit=500", nil).JSON["data"].([]any) {
		if k := get(x, "kind").(string); strings.HasPrefix(k, "access.") || strings.HasPrefix(k, "audit.") {
			t.Fatalf("manager sees %s on /system/audit", k)
		}
	}
	if l := e.must(200, "GET", "/api/v1/system/audit?kind=access.", nil).JSON["data"].([]any); len(l) != 1 {
		t.Fatalf("owner /system/audit: %v", l)
	}

	// filters: model, actor, kinds (prefixes and several), dates in the organisation's zone
	if l := auditLog(e, "model=payslip"); len(l) < 2 { // the owner's two creates and the manager's view
		t.Fatalf("model filter: %v", l)
	}
	for _, x := range auditLog(e, "model=payslip&kind=record.") {
		if !strings.HasPrefix(x["kind"].(string), "record.") || x["model"] != "payslip" {
			t.Fatalf("model+kind filter: %v", x)
		}
	}
	if l := auditLog(e, "kind=access.view,record.created&model=payslip"); len(l) != 2 {
		t.Fatalf("two kinds: %v", l)
	}
	today := time.Now().In(e.s.Engine.Location()).Format("2006-01-02")
	tomorrow := time.Now().In(e.s.Engine.Location()).AddDate(0, 0, 1).Format("2006-01-02")
	if l := auditLog(e, "kind=access.&from="+today+"&to="+today); len(l) != 1 {
		t.Fatalf("today: %v", l)
	}
	if l := auditLog(e, "kind=access.&from="+tomorrow); len(l) != 0 {
		t.Fatalf("from tomorrow: %v", l)
	}
	if l := auditLog(e, "actor=nobody%40saga.co.id"); len(l) != 0 {
		t.Fatalf("unknown actor: %v", l)
	}
	// paging
	all := auditLog(e, "limit=200")
	if len(all) < 3 {
		t.Fatalf("all: %d", len(all))
	}
	p1 := e.must(200, "GET", "/api/v1/audit?limit=2", nil).JSON
	next, _ := p1["next"].(string)
	p2 := e.must(200, "GET", "/api/v1/audit?limit=2&before="+next, nil).JSON
	if next == "" || get(p2, "data", 0, "id") != all[2]["id"] {
		t.Fatalf("paging: next %q p2 %v all %v", next, p2["data"], all[:3])
	}
	// bad requests
	for _, q := range []string{"from=10-12-2026", "to=2026-13-01", "from=2026-12-10&to=2026-12-01", "before=x",
		"kind=" + strings.Repeat("a,", 11) + "a", "actor=" + strings.Repeat("x", 201)} {
		if r := e.do("GET", "/api/v1/audit?"+q, nil); r.Status != 400 {
			t.Fatalf("%s: %d %s", q, r.Status, r.Body)
		}
	}
}

// A sensitive read that cannot be recorded is refused; other reads go on (contract 0123 §2, fail closed).
func TestAccessLogFailsClosed(t *testing.T) {
	e := accessEnv(t)
	slip := e.payslip("Budi Santoso")
	ctx := context.Background()
	for _, sql := range []string{`create function rk_test_no_access() returns trigger language plpgsql as $$
		begin if new.kind like 'access.%' then raise exception 'access log down'; end if; return new; end $$`,
		`create trigger rk_test_no_access before insert on rk_audit for each row execute function rk_test_no_access()`} {
		if _, err := e.s.DB.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	r := e.do("GET", "/api/v1/r/payslip/"+slip, nil)
	if r.Status != 500 || errCode(r) != "audit_failed" || strings.Contains(string(r.Body), "Budi") {
		t.Fatalf("sensitive read with the log down: %d %s", r.Status, r.Body)
	}
	if r := e.do("GET", "/api/v1/export/r/payslip", nil); r.Status != 500 || strings.Contains(string(r.Body), "Budi") {
		t.Fatalf("export with the log down: %d %s", r.Status, r.Body)
	}
	e.must(200, "GET", "/api/v1/r/lead", nil)
	for _, sql := range []string{"drop trigger rk_test_no_access on rk_audit", "drop function rk_test_no_access()"} {
		if _, err := e.s.DB.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	e.must(200, "GET", "/api/v1/r/payslip/"+slip, nil)
}

// A sensitive model copied to a paired device is recorded once per copy, by the device (contract 0123 §2).
func TestSensitiveDeviceCopyIsLogged(t *testing.T) {
	owner := newEnvFrom(t, func(dir string) (string, string) {
		if out, err := exec.Command("cp", "-r", "../../testdata/device-apps/.", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		writeFile(t, filepath.Join(dir, "site", "custom", "menu.rk"), "model: menu\nsensitive: true\n")
		return filepath.Join(dir, "apps"), filepath.Join(dir, "site")
	})
	owner.login()
	edgeMember(owner, "kasir@toko.test", "OUT-01")
	owner.must(201, "POST", "/api/v1/r/menu", map[string]any{"menu_name": "Kopi susu", "price": 18000})
	dev, _ := owner.pair("OUT-01", "Kasir 1")
	dev.hdr = http.Header{"Rangka-Edge-Sync": {"v1"}}
	dev.must(200, "GET", "/api/v1/edge/data/menu", nil)
	l := auditLog(owner, "kind=access.list&model=menu")
	if len(l) != 1 || !strings.HasPrefix(l[0]["actor"].(string), "device:") || get(l[0], "data", "via") != "device" ||
		get(l[0], "data", "actor_kind") != "device" || get(l[0], "data", "device") != "K1" || get(l[0], "data", "what") != "device" ||
		get(l[0], "data", "rows") != 1.0 {
		t.Fatalf("device copy entry: %v", l)
	}
}
