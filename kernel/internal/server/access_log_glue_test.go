package server

import (
	"net/url"
	"path/filepath"
	"testing"
)

// Contract 0123 beside the reads added since it was written: pivots and reports (0120), dashboard filters and
// drill-down (0122), calendar and Gantt loads (0118), a bulk edit's result (0119), a merge (0124), a message preview
// (0116) and multilink values (0115) of a sensitive model are access entries.

const salaryRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: salary
label: {id: Gaji}
naming: GJ-{###}
title_field: employee
sensitive: true
allow_rename: true
fields:
  - {name: employee, type: data, label: {id: Karyawan}, required: true, in_list: true}
  - {name: pay_date, type: date, label: {id: Tanggal bayar}, in_list: true}
  - {name: amount, type: currency, label: {id: Jumlah}}
  - {name: tags, type: multilink, to: salary_tag, label: {id: Label}}
permissions:
  - {role: owner, read: true, create: true, write: true, delete: true, export: true, rename: true}
  - {role: sales_manager, read: true, export: true}
`

const salaryTagRK = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: salary_tag
label: {id: Label gaji}
naming: TAG-{###}
fields:
  - {name: note, type: data, label: {id: Catatan}}
permissions:
  - {role: owner, read: true, create: true, write: true, delete: true}
  - {role: sales_manager, read: true}
`

const salaryNoteMessage = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json\n" +
	"name: salary_note\nlabel: {id: Kabar gaji}\nmodel: salary\nchannel: email\n" +
	"subject: 'Gaji {record.employee}'\nbody: 'Jumlah {record.amount}'\n"

func accessGlueEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		writeFile(t, filepath.Join(apps, "crm", "models", "salary.rk"), salaryRK)
		writeFile(t, filepath.Join(apps, "crm", "models", "salary_tag.rk"), salaryTagRK)
		writeFile(t, filepath.Join(apps, "crm", "messages", "salary_note.rk"), salaryNoteMessage)
		writeFile(t, filepath.Join(site, "custom", "sales_invoice.rk"), "model: sales_invoice\nsensitive: true\n")
	})
	e.login()
	edgeMemberRole(e, managerEmail, "sales_manager")
	return e
}

// accessOf is the owner's access entries of kind k by actor.
func accessOf(e *env, kind, actor string) []map[string]any {
	e.t.Helper()
	return auditLog(e, "kind="+kind+"&actor="+url.QueryEscape(actor))
}

func TestAccessLogPivotsReportsDashboards(t *testing.T) {
	t.Setenv("RANGKA_CHROMIUM", "off")
	e := accessGlueEnv(t)
	mgr := e.userEnv(managerEmail, "rahasia-123")

	// a pivot is a report of the model, its export an export; never collapsed into the list's entry
	mgr.must(200, "GET", "/api/v1/pivot/sales_invoice?rows=customer&values=count&filter="+url.QueryEscape("docstatus == 1"), nil)
	mgr.must(200, "GET", "/api/v1/pivot/sales_invoice?rows=outlet&values=count", nil)
	r := accessOf(e, "access.report", managerEmail)
	if len(r) != 1 || r[0]["target"] != "sales_invoice" || get(r[0], "data", "what") != "pivot" || get(r[0], "data", "pivot", "rows", 0) != "customer" ||
		get(r[0], "data", "filter") != "docstatus == 1" || r[0]["summary"] != "Menjalankan pivot faktur penjualan" {
		t.Fatalf("pivot entries (one per 5 minutes): %v", r)
	}
	mgr.must(200, "GET", "/api/v1/export/pivot/sales_invoice?rows=customer&values=count&format=xlsx", nil)
	x := accessOf(e, "access.export", managerEmail)
	if len(x) != 1 || x[0]["target"] != "sales_invoice" || get(x[0], "data", "format") != "xlsx" || x[0]["summary"] != "Mengekspor pivot faktur penjualan (xlsx)" {
		t.Fatalf("pivot export entry: %v", x)
	}

	// a report over a sensitive model: target report/<name>, its models; the owner filters it by model
	e.must(200, "GET", "/api/v1/reports/umur_piutang?p.per_tanggal=2027-12-31", nil)
	e.must(200, "GET", "/api/v1/reports/penjualan_bulanan", nil)
	e.must(200, "GET", "/api/v1/export/reports/umur_piutang?p.per_tanggal=2027-12-31", nil)
	owner := "ceo@saga.co.id"
	rr := accessOf(e, "access.report", owner)
	if len(rr) != 2 || rr[1]["target"] != "report/umur_piutang" || get(rr[1], "data", "models", 0) != "sales_invoice" ||
		get(rr[1], "data", "params", "per_tanggal") != "2027-12-31" || rr[1]["summary"] != "Menjalankan laporan Umur piutang" || rr[0]["target"] != "report/penjualan_bulanan" {
		t.Fatalf("report entries: %v", rr)
	}
	if ex := accessOf(e, "access.export", owner); len(ex) != 1 || ex[0]["target"] != "report/umur_piutang" || ex[0]["summary"] != "Mengekspor laporan Umur piutang (csv)" {
		t.Fatalf("report export entry: %v", ex)
	}
	byModel := auditLog(e, "kind=access.&model=sales_invoice&actor="+url.QueryEscape(owner))
	if len(byModel) != 3 {
		t.Fatalf("model filter finds report entries: %v", byModel)
	}

	// a dashboard keeps the filters it was read with; its drill-down is a list read with the drill filter
	d := mgr.must(200, "GET", "/api/v1/dashboards/sales_overview?from=2026-10-01&to=2026-10-28&outlet=OUT-01", nil)
	dr := accessOf(e, "access.report", managerEmail)
	if len(dr) != 2 || dr[0]["target"] != "dashboard/sales_overview" || get(dr[0], "data", "from") != "2026-10-01" || get(dr[0], "data", "to") != "2026-10-28" ||
		get(dr[0], "data", "outlet") != "OUT-01" {
		t.Fatalf("dashboard entry: %v", dr)
	}
	drill, _ := get(d.JSON, "widgets", 0, "drill").(string)
	if drill == "" {
		t.Fatalf("no drill filter: %s", d.Body)
	}
	mgr.must(200, "GET", "/api/v1/r/sales_invoice?filter="+url.QueryEscape(drill), nil)
	if l := accessOf(e, "access.list", managerEmail); len(l) != 1 || get(l[0], "data", "filter") != drill {
		t.Fatalf("drill-down list entry: %v", l)
	}
	mgr.must(200, "GET", "/api/v1/export/dashboards/sales_overview?outlet=OUT-02", nil)
	if ex := accessOf(e, "access.export", managerEmail); len(ex) != 2 || ex[0]["target"] != "dashboard/sales_overview" || get(ex[0], "data", "outlet") != "OUT-02" {
		t.Fatalf("dashboard export entry: %v", ex)
	}

	// MCP: rangka_pivot and rangka_report record as REST does (via mcp); another member, so nothing collapses
	edgeMemberRole(e, "analis@saga.co.id", "sales_manager")
	an := e.userEnv("analis@saga.co.id", "rahasia-123")
	tok := an.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "zafdoz"}).JSON["token"].(string)
	m := &env{t: t, ts: e.ts, token: tok}
	call(m, "rangka_pivot", map[string]any{"model": "sales_invoice", "rows": []any{"customer"}, "values": []any{"count"}, "filter": "docstatus == 0"})
	call(m, "rangka_report", map[string]any{"name": "umur_piutang", "params": map[string]any{"per_tanggal": "2027-12-31"}})
	var viaMCP []string
	for _, x := range accessOf(e, "access.report", "analis@saga.co.id") {
		if get(x, "data", "via") == "mcp" {
			viaMCP = append(viaMCP, x["target"].(string))
		}
	}
	if len(viaMCP) != 2 || viaMCP[0] != "report/umur_piutang" || viaMCP[1] != "sales_invoice" {
		t.Fatalf("MCP entries: %v", viaMCP)
	}
	// a model that is not sensitive records nothing
	before := len(auditLog(e, "kind=access."))
	e.must(200, "GET", "/api/v1/r/lead", nil)
	if n := len(auditLog(e, "kind=access.")); n != before {
		t.Fatalf("a model that is not sensitive was recorded")
	}
}

func TestAccessLogCalendarBulkEditMergeMessageMultilink(t *testing.T) {
	e := accessGlueEnv(t)
	owner := "ceo@saga.co.id"
	var tags []any
	for _, note := range []string{"bonus", "lembur"} {
		tags = append(tags, e.must(201, "POST", "/api/v1/r/salary_tag", map[string]any{"note": note}).JSON["name"])
	}
	a := e.must(201, "POST", "/api/v1/r/salary", map[string]any{"employee": "Budi", "pay_date": "2026-12-01", "amount": 5000000, "tags": tags}).JSON["name"].(string)
	b := e.must(201, "POST", "/api/v1/r/salary", map[string]any{"employee": "Budi S.", "pay_date": "2026-12-15", "amount": 5100000, "tags": tags[:1]}).JSON["name"].(string)
	mgr := e.userEnv(managerEmail, "rahasia-123")

	// multilink values come with the record and the list; a has() filter is in the list's entry
	rec := mgr.must(200, "GET", "/api/v1/r/salary/"+a, nil)
	if len(asList(rec.JSON["tags"])) != 2 {
		t.Fatalf("multilink value: %s", rec.Body)
	}
	if v := accessOf(e, "access.view", managerEmail); len(v) != 1 || v[0]["target"] != "salary/"+a {
		t.Fatalf("view entry: %v", v)
	}
	// the calendar's month (and the Gantt's window) is a list read over a date range
	cal := "pay_date != '' && pay_date < '2027-01-05' && (pay_date >= '2026-11-30')" // calendar.js rangeClause of December
	mgr.must(200, "GET", "/api/v1/r/salary?limit=500&filter="+url.QueryEscape(cal), nil)
	if l := accessOf(e, "access.list", managerEmail); len(l) != 1 || get(l[0], "data", "filter") != cal || get(l[0], "data", "rows") != 2.0 {
		t.Fatalf("calendar list entry: %v", l)
	}
	e.must(200, "GET", "/api/v1/r/salary?filter="+url.QueryEscape("tags.has('"+tags[1].(string)+"')"), nil)
	if l := accessOf(e, "access.list", owner); len(l) != 1 || get(l[0], "data", "rows") != 1.0 {
		t.Fatalf("multilink filter list entry: %v", l)
	}

	// a bulk edit's result names the records it changed: a list read of the model, what: bulk_edit
	job := e.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "salary", "field": "amount", "value": 5200000, "names": []any{a, b}}).JSON["id"].(string)
	e.must(200, "GET", "/api/v1/bulk-edits/"+job, nil)
	e.must(200, "GET", "/api/v1/bulk-edits/"+job, nil)
	var bulk []map[string]any
	for _, x := range accessOf(e, "access.list", owner) {
		if get(x, "data", "what") == "bulk_edit" {
			bulk = append(bulk, x)
		}
	}
	if len(bulk) != 1 || bulk[0]["target"] != "salary" || get(bulk[0], "data", "bulk_edit") != job || bulk[0]["summary"] != "Membuka hasil ubah massal gaji" {
		t.Fatalf("bulk edit entries: %v", bulk)
	}

	// a message preview with a stored record is a view of it; a made-up sample is not
	e.must(200, "POST", "/api/v1/messages/salary_note/preview", map[string]any{"record": a})
	var msg []map[string]any
	for _, x := range accessOf(e, "access.view", owner) {
		if get(x, "data", "what") == "message" {
			msg = append(msg, x)
		}
	}
	if len(msg) != 1 || msg[0]["target"] != "salary/"+a || get(msg[0], "data", "message") != "salary_note" {
		t.Fatalf("message preview entry: %v", msg)
	}

	// a merge answers the target record: a view of it, what: merge
	e.must(200, "POST", "/api/v1/r/salary/"+b+"/rename", map[string]any{"name": a, "merge": true})
	var mg []map[string]any
	for _, x := range accessOf(e, "access.view", owner) {
		if get(x, "data", "what") == "merge" {
			mg = append(mg, x)
		}
	}
	if len(mg) != 1 || mg[0]["target"] != "salary/"+a || get(mg[0], "data", "merged") != b || mg[0]["summary"] != "Menggabungkan gaji "+b+" ke "+a {
		t.Fatalf("merge entry: %v", mg)
	}
	// a plain rename answers the record its caller just wrote: no entry
	e.must(200, "POST", "/api/v1/r/salary/"+a+"/rename", map[string]any{"name": "GJ-BUDI"})
	for _, x := range auditLog(e, "kind=access.view") {
		if x["target"] == "salary/GJ-BUDI" {
			t.Fatalf("a rename wrote an access entry: %v", x)
		}
	}
}
