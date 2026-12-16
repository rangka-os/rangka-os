package server

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Background report runs (contract 0154).

// waitRun polls a report run until it is ready or failed.
func waitRun(t *testing.T, u *env, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		x := u.must(200, "GET", "/api/v1/report-runs/"+id, nil).JSON
		switch x["state"] {
		case "ready", "failed":
			return x
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("report run %s did not end", id)
	return nil
}

// startRun starts a run and answers it with the status the kernel gave.
func startRun(t *testing.T, u *env, path string) (map[string]any, int) {
	t.Helper()
	r := u.do("POST", path, nil)
	if r.Status != 200 && r.Status != 202 {
		t.Fatalf("POST %s: %d %s", path, r.Status, r.Body)
	}
	return r.JSON, r.Status
}

func TestReportRunsQueryReport(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	const path = "/api/v1/reports/umur_piutang/runs?p.per_tanggal=2027-12-31"
	sync := owner.must(200, "GET", "/api/v1/reports/umur_piutang?p.per_tanggal=2027-12-31", nil).JSON
	run, status := startRun(t, owner, path)
	if status != 202 || run["state"] != "queued" || run["cached"] != false || get(run, "params", "params", "per_tanggal") != "2027-12-31" {
		t.Fatalf("start: %d %v", status, run)
	}
	id := run["id"].(string)
	done := waitRun(t, owner, id)
	if done["state"] != "ready" || done["row_count"] != float64(len(sync["rows"].([]any))) || done["finished_at"] == nil {
		t.Fatalf("run: %v (sync rows %d)", done, len(sync["rows"].([]any)))
	}
	// the result is what the request path answers: rows, totals, link titles, parameters
	res := owner.must(200, "GET", "/api/v1/report-runs/"+id+"/result", nil).JSON
	if fmt.Sprint(res["rows"]) != fmt.Sprint(sync["rows"]) || fmt.Sprint(res["totals"]) != fmt.Sprint(sync["totals"]) ||
		fmt.Sprint(res["labels"]) != fmt.Sprint(sync["labels"]) || fmt.Sprint(res["columns"]) != fmt.Sprint(sync["columns"]) ||
		get(res, "params", "per_tanggal") != "2027-12-31" || res["total"] != done["row_count"] {
		t.Fatalf("result %v\nsync %v", res, sync)
	}
	// pages
	page := owner.must(200, "GET", "/api/v1/report-runs/"+id+"/result?offset=1&limit=1", nil).JSON
	if rows := page["rows"].([]any); len(rows) != 1 || fmt.Sprint(rows[0]) != fmt.Sprint(sync["rows"].([]any)[1]) || page["offset"] != 1.0 {
		t.Fatalf("page: %v", page)
	}
	// the ready notice, in the person's inbox, linking to the result
	found := false
	for _, n := range owner.must(200, "GET", "/api/v1/notices", nil).JSON["data"].([]any) {
		m := n.(map[string]any)
		if m["kind"] == engine.ReportRunReadyKind && m["link"] == "/app/#/laporan-latar/"+id && strings.Contains(m["title"].(string), "Umur piutang") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no ready notice")
	}
	// cached by parameters: the same input answers the same run; fresh=1 and another parameter make new ones
	again, status := startRun(t, owner, path)
	if status != 200 || again["id"] != id || again["cached"] != true {
		t.Fatalf("cached: %d %v", status, again)
	}
	// the date default resolves first: per_tanggal left out is today, a key of its own
	other, status := startRun(t, owner, "/api/v1/reports/umur_piutang/runs?p.per_tanggal=2026-01-01")
	if status != 202 || other["id"] == id {
		t.Fatalf("another parameter: %d %v", status, other)
	}
	waitRun(t, owner, other["id"].(string))
	fresh, status := startRun(t, owner, path+"&fresh=1")
	if status != 202 || fresh["id"] == id {
		t.Fatalf("fresh: %d %v", status, fresh)
	}
	waitRun(t, owner, fresh["id"].(string))
	if again, _ := startRun(t, owner, path); again["id"] != fresh["id"] {
		t.Fatalf("the newest ready run is the cached one: %v", again)
	}
	// downloads: CSV with the rows and the totals line, XLSX
	c := owner.must(200, "GET", "/api/v1/report-runs/"+id+"/export", nil)
	cr := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(c.Body), "\uFEFF")))
	cr.FieldsPerRecord = -1
	lines, err := cr.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	// title, the parameters line, (a blank line the reader skips), the header, the rows, the totals
	if len(lines) != 3+len(sync["rows"].([]any))+1 || lines[0][0] != "Umur piutang" || !strings.Contains(lines[1][0], "Per tanggal: 2027-12-31") ||
		lines[len(lines)-1][0] != "Total" || !strings.HasPrefix(c.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("csv: %q", lines)
	}
	x := owner.must(200, "GET", "/api/v1/report-runs/"+id+"/export?format=xlsx", nil)
	if !strings.Contains(x.Header.Get("Content-Type"), "spreadsheetml") || len(x.Body) < 100 {
		t.Fatalf("xlsx: %v", x.Header)
	}
	if r := owner.do("GET", "/api/v1/report-runs/"+id+"/export?format=pdf", nil); r.Status != 400 {
		t.Fatalf("pdf of a run: %d", r.Status)
	}
	// the list: the person's runs, newest first
	l := owner.must(200, "GET", "/api/v1/report-runs?source=report&name=umur_piutang", nil).JSON["data"].([]any)
	if len(l) != 3 || l[0].(map[string]any)["id"] != fresh["id"] || l[0].(map[string]any)["label"] != "Umur piutang" {
		t.Fatalf("list: %v", l)
	}

	// another member: never served the owner's run, not even with the same input; their result is their scope
	staff.must(404, "GET", "/api/v1/report-runs/"+id, nil)
	staff.must(404, "GET", "/api/v1/report-runs/"+id+"/result", nil)
	staff.must(404, "GET", "/api/v1/report-runs/"+id+"/export", nil)
	if l := staff.must(200, "GET", "/api/v1/report-runs", nil).JSON["data"].([]any); len(l) != 0 {
		t.Fatalf("staff sees runs: %v", l)
	}
	sr, status := startRun(t, staff, path)
	if status != 202 || sr["id"] == id {
		t.Fatalf("staff start: %d %v", status, sr)
	}
	waitRun(t, staff, sr["id"].(string))
	sres := staff.must(200, "GET", "/api/v1/report-runs/"+sr["id"].(string)+"/result", nil).JSON
	ssync := staff.must(200, "GET", "/api/v1/reports/umur_piutang?p.per_tanggal=2027-12-31", nil).JSON
	if fmt.Sprint(sres["totals"]) != fmt.Sprint(ssync["totals"]) || fmt.Sprint(sres["totals"]) == fmt.Sprint(res["totals"]) {
		t.Fatalf("staff totals %v, staff sync %v, owner %v", sres["totals"], ssync["totals"], res["totals"])
	}

	// refusals at start, as the request path answers them
	owner.must(404, "POST", "/api/v1/reports/nihil/runs", nil)
	if r := owner.do("POST", "/api/v1/reports/umur_piutang/runs?p.per_tanggal=kemarin", nil); r.Status != 422 || get(r.JSON, "error", "code") != "report_param_invalid" {
		t.Fatalf("bad parameter: %d %s", r.Status, r.Body)
	}
	if r := owner.do("POST", "/api/v1/pivot/sales_invoice/runs?rows=items&values=count", nil); r.Status != 400 {
		t.Fatalf("bad axis: %d %s", r.Status, r.Body)
	}
	// a paired device cannot start or read runs (its grants may depend on the device)
	a := engine.Actor{Org: "kopi-senja", ID: "ceo@saga.co.id", Roles: []string{"owner"}, Device: &engine.DeviceRef{ID: "dev1", Code: "K1"}}
	if _, _, err := owner.s.Engine.StartReportRun(context.Background(), a, engine.ReportRunInput{Report: "umur_piutang"}); !isCode(err, "session_required") {
		t.Fatalf("device start: %v", err)
	}
	if _, err := owner.s.Engine.ReportRunFor(context.Background(), a, id); !isCode(err, "session_required") {
		t.Fatalf("device read: %v", err)
	}
}

func isCode(err error, code string) bool {
	var se *engine.StatusError
	return errors.As(err, &se) && se.Code == code
}

// A result is bound to the scope it was computed under: a change of outlets refuses it on read, fails a run still
// queued, and makes a new cache key.
func TestReportRunsScopeChange(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	const path = "/api/v1/reports/umur_piutang/runs?p.per_tanggal=2027-12-31"
	run, _ := startRun(t, staff, path)
	id := run["id"].(string)
	waitRun(t, staff, id)
	staff.must(200, "GET", "/api/v1/report-runs/"+id+"/result", nil)
	owner.sql(`update rk_members set outlets = '{OUT-01,OUT-02}' where org_id = 'kopi-senja'
		and user_id = (select id from rk_users where email = 'staff@example.test')`)
	staff.loginAs("staff@example.test") // a new session reads the new outlets
	if r := staff.do("GET", "/api/v1/report-runs/"+id+"/result", nil); r.Status != 409 || get(r.JSON, "error", "code") != "report_run_stale" {
		t.Fatalf("stale result: %d %s", r.Status, r.Body)
	}
	if r := staff.do("GET", "/api/v1/report-runs/"+id+"/export", nil); r.Status != 409 {
		t.Fatalf("stale export: %d %s", r.Status, r.Body)
	}
	again, status := startRun(t, staff, path)
	if status != 202 || again["id"] == id {
		t.Fatalf("a new scope is a new key: %d %v", status, again)
	}
	waitRun(t, staff, again["id"].(string))
	// a run queued under one scope and run under another fails, never computes for the new one
	e := owner.s.Engine
	a, ok, err := e.MemberActor(context.Background(), "kopi-senja", "staff@example.test")
	if err != nil || !ok {
		t.Fatal(err)
	}
	a.Outlets = []string{"OUT-01"} // the scope at start, before the change above
	if e.Queue == nil {
		t.Fatal("no queue")
	}
	x, _, err := e.StartReportRun(context.Background(), a, engine.ReportRunInput{Report: "umur_piutang", Params: map[string]string{"per_tanggal": "2027-11-30"}})
	if err != nil {
		t.Fatal(err)
	}
	done := waitRun(t, staff, x.ID)
	if done["state"] != "failed" || get(done, "error", "code") != "scope_changed" {
		t.Fatalf("scope changed under a queued run: %v", done)
	}
	if r := staff.do("GET", "/api/v1/report-runs/"+x.ID+"/result", nil); r.Status != 409 {
		t.Fatalf("result of a failed run: %d %s", r.Status, r.Body)
	}
	found := false
	for _, n := range staff.must(200, "GET", "/api/v1/notices", nil).JSON["data"].([]any) {
		if m := n.(map[string]any); m["kind"] == engine.ReportRunFailedKind && m["severity"] == "warn" {
			found = true
		}
	}
	if !found {
		t.Fatal("no failed notice")
	}
}

// Pivots in the background: a pivot report and the pivot of a model equal the request path; members of one role with
// other outlets get their own; downloads need the export grant.
func TestReportRunsPivots(t *testing.T) {
	w := viewsEnv(t)
	sync := w.owner.must(200, "GET", "/api/v1/reports/penjualan_bulanan", nil).JSON
	run, _ := startRun(t, w.owner, "/api/v1/reports/penjualan_bulanan/runs")
	waitRun(t, w.owner, run["id"].(string))
	res := w.owner.must(200, "GET", "/api/v1/report-runs/"+run["id"].(string)+"/result", nil).JSON
	if res["type"] != "pivot" || fmt.Sprint(res["pivot"]) != fmt.Sprint(sync["pivot"]) {
		t.Fatalf("pivot report run %v\nsync %v", res, sync)
	}
	c := w.owner.must(200, "GET", "/api/v1/report-runs/"+run["id"].(string)+"/export", nil)
	if !strings.Contains(string(c.Body), "Total") {
		t.Fatalf("pivot csv: %s", c.Body)
	}
	const pq = "/api/v1/pivot/crew/runs?rows=outlet&values=count"
	got := map[string]string{}
	for name, u := range map[string]*env{"staff1": w.staff1, "staff2": w.staff2} {
		r, status := startRun(t, u, pq)
		if status != 202 {
			t.Fatalf("%s: %d", name, status)
		}
		waitRun(t, u, r["id"].(string))
		p := u.must(200, "GET", "/api/v1/report-runs/"+r["id"].(string)+"/result", nil).JSON
		direct := u.must(200, "GET", "/api/v1/pivot/crew?rows=outlet&values=count", nil).JSON
		if fmt.Sprint(p["pivot"]) != fmt.Sprint(direct) {
			t.Fatalf("%s: run %v, pivot %v", name, p["pivot"], direct)
		}
		got[name] = r["id"].(string)
	}
	if got["staff1"] == got["staff2"] {
		t.Fatal("two members shared one run")
	}
	w.staff1.must(404, "GET", "/api/v1/report-runs/"+got["staff2"]+"/result", nil)
	// a field hidden from the caller is refused at start, as the pivot refuses it
	if r := w.staff1.do("POST", "/api/v1/pivot/crew/runs?rows=shift&values=sum:pay", nil); r.Status != 403 || get(r.JSON, "error", "code") != "field_hidden" {
		t.Fatalf("hidden value: %d %s", r.Status, r.Body)
	}
	// head office reads crew but may not export it: the run reads, its download is refused
	o, _ := startRun(t, w.office, "/api/v1/pivot/crew/runs?rows=outlet&values=sum:pay")
	waitRun(t, w.office, o["id"].(string))
	w.office.must(200, "GET", "/api/v1/report-runs/"+o["id"].(string)+"/result", nil)
	if r := w.office.do("GET", "/api/v1/report-runs/"+o["id"].(string)+"/export", nil); r.Status != 403 {
		t.Fatalf("export without the grant: %d %s", r.Status, r.Body)
	}
}

// Limits, the hourly purge and erasure.
func TestReportRunsLimitsAndPurge(t *testing.T) {
	owner, _ := scopedEnv(t, []string{"OUT-01"})
	e := owner.s.Engine
	ctx := pg.WithOrg(context.Background(), "")
	// open runs are bounded per person: stop the workers' view of them by marking two runs running
	for i, d := range []string{"2027-01-01", "2027-02-01"} {
		r, _ := startRun(t, owner, "/api/v1/reports/umur_piutang/runs?p.per_tanggal="+d)
		waitRun(t, owner, r["id"].(string))
		owner.sql("update rk_report_runs set state = 'running' where id = $1", r["id"])
		_ = i
	}
	if r := owner.do("POST", "/api/v1/reports/umur_piutang/runs?p.per_tanggal=2027-03-01", nil); r.Status != 409 || get(r.JSON, "error", "code") != "report_run_busy" {
		t.Fatalf("per person: %d %s", r.Status, r.Body)
	}
	owner.sql("update rk_report_runs set state = 'ready'")
	// a result not ready yet
	owner.sql("update rk_report_runs set state = 'queued' where ctid = (select ctid from rk_report_runs limit 1)")
	var queued string
	if v := owner.scalar("select id from rk_report_runs where state = 'queued'"); v != nil {
		queued = v.(string)
	}
	if r := owner.do("GET", "/api/v1/report-runs/"+queued+"/result", nil); r.Status != 409 || get(r.JSON, "error", "code") != "report_run_not_ready" {
		t.Fatalf("not ready: %d %s", r.Status, r.Body)
	}
	// expired runs are gone for the person at once and deleted by the hourly purge
	owner.sql("update rk_report_runs set expires_at = $2 where id = $1", queued, e.Now().Add(-time.Minute))
	owner.must(404, "GET", "/api/v1/report-runs/"+queued, nil)
	n, err := store.PurgeReportRuns(ctx, owner.s.DB, e.Now(), time.Time{})
	if err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if v := owner.scalar("select count(*) from rk_report_runs"); v != int64(1) {
		t.Fatalf("left after the purge: %v", v)
	}
	// the purge job: enqueued once per hour by the scheduler, and its handler
	res, err := owner.s.runReportRunPurgeJob(context.Background(), nil)
	if err != nil || fmt.Sprint(res) != "map[deleted:0]" {
		t.Fatalf("purge job: %v %v", res, err)
	}
	if v := owner.scalar("select count(*) from rk_report_runs"); v != int64(1) {
		t.Fatalf("runs: %v", v)
	}
	if err := store.DropReportRuns(ctx, owner.s.DB, "kopi-senja"); err != nil {
		t.Fatal(err)
	}
	if v := owner.scalar("select count(*) from rk_report_runs"); v != int64(0) {
		t.Fatalf("after drop: %v", v)
	}
}

// An erasure (contract 0128) drops every background result of the organisation: a cached copy must not outlive the
// person's data.
func TestReportRunsDroppedByErasure(t *testing.T) {
	e, mgr := pdpEnv(t)
	mine, _ := startRun(t, e, "/api/v1/reports/umur_piutang/runs?p.per_tanggal=2027-12-31")
	waitRun(t, e, mine["id"].(string))
	theirs, _ := startRun(t, mgr, "/api/v1/pivot/sales_invoice/runs?rows=customer&values=count")
	waitRun(t, mgr, theirs["id"].(string))
	if v := e.scalar("select count(*) from rk_report_runs"); v != int64(2) {
		t.Fatalf("runs: %v", v)
	}
	req := e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031",
		"requester": "Bu Sari lewat WhatsApp"}).JSON
	e.must(200, "POST", "/api/v1/data-requests/"+req["id"].(string)+"/complete", nil)
	if v := e.scalar("select count(*) from rk_report_runs"); v != int64(0) {
		t.Fatalf("runs after the erasure: %v", v)
	}
	e.must(404, "GET", "/api/v1/report-runs/"+mine["id"].(string), nil)
}
