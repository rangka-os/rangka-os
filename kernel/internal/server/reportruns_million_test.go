package server

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// The acceptance of rangka-os#376 (contract 0154): a report over a million rows completes as a job, where the request
// path stops at its limits.

const mutasiModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: mutasi
label: {id: Mutasi}
naming: MTS-{#######}
fields:
  - {name: kode, type: data, label: {id: Kode}, in_list: true}
  - {name: nilai, type: currency, label: {id: Nilai}, in_list: true}
`

// every row of the model: a million lines out of the statement
const mutasiDetail = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json
name: mutasi_rinci
label: {id: Mutasi rinci}
type: query
models: [mutasi]
query: select m.name, m.kode, m.nilai from mutasi m
columns:
  - {name: name, label: {id: Nomor}}
  - {name: kode, label: {id: Kode}}
  - {name: nilai, label: {id: Nilai}, format: currency, total: true}
`

// one line per code, after reading every row
const mutasiSummary = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json
name: mutasi_ringkas
label: {id: Mutasi ringkas}
type: query
models: [mutasi]
query: select m.kode, count(*) as jumlah, sum(m.nilai) as total from mutasi m group by m.kode
columns:
  - {name: kode, label: {id: Kode}}
  - {name: jumlah, label: {id: Jumlah}, format: int, total: true}
  - {name: total, label: {id: Total}, format: currency, total: true}
`

func TestReportRunMillionRows(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds a million rows")
	}
	e := newEnv(t, false, func(apps, site string) {
		dir := filepath.Join(apps, "crm", "reports")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for p, c := range map[string]string{
			filepath.Join(apps, "crm", "models", "mutasi.rk"): mutasiModel,
			filepath.Join(dir, "mutasi_rinci.rk"):             mutasiDetail,
			filepath.Join(dir, "mutasi_ringkas.rk"):           mutasiSummary,
		} {
			if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	e.login()
	const n = 1000000
	seeded := time.Now()
	// nilai = 1..1000 repeating: the total is n/1000 * (1000*1001/2)
	e.sql(`insert into r_mutasi (org_id, name, kode, nilai)
		select 'kopi-senja', 'MTS-' || lpad(g::text, 7, '0'), 'K' || (g % 50), (g - 1) % 1000 + 1 from generate_series(1, $1) g`, n)
	e.sql("analyze r_mutasi")
	const wantTotal = float64(n/1000) * 500500
	t.Logf("seeded %d rows in %s", n, time.Since(seeded).Round(time.Millisecond))

	// the request path stops at its row limit: 10,000 rows of a million, truncated
	sync := e.must(200, "GET", "/api/v1/reports/mutasi_rinci", nil).JSON
	if len(sync["rows"].([]any)) != engine.ReportMaxRows || sync["truncated"] != true {
		t.Fatalf("request path: %d rows, truncated %v", len(sync["rows"].([]any)), sync["truncated"])
	}

	// the run completes with every row and the right total
	began := time.Now()
	run, status := startRun(t, e, "/api/v1/reports/mutasi_rinci/runs")
	if status != 202 {
		t.Fatalf("start: %d", status)
	}
	id := run["id"].(string)
	done := waitRun(t, e, id)
	took := time.Since(began)
	t.Logf("run of %d rows ready in %s, %v bytes stored", n, took.Round(time.Millisecond), done["size"])
	if done["state"] != "ready" || done["row_count"] != float64(n) || done["truncated"] != false {
		t.Fatalf("run: %v", done)
	}
	page := e.must(200, "GET", "/api/v1/report-runs/"+id+"/result?offset=999990&limit=50", nil).JSON
	rows := page["rows"].([]any)
	if len(rows) != 10 || page["total"] != float64(n) || get(page, "totals", "nilai") != wantTotal {
		t.Fatalf("last page: %d rows, total %v, totals %v", len(rows), page["total"], page["totals"])
	}
	// the whole result as CSV: title, the line saying when it was prepared, a blank line, the header, a million rows,
	// the totals line
	csv := e.must(200, "GET", "/api/v1/report-runs/"+id+"/export", nil)
	if lines := bytes.Count(csv.Body, []byte("\n")); lines != n+5 {
		t.Fatalf("csv lines: %d", lines)
	}
	if !strings.Contains(string(csv.Body[len(csv.Body)-200:]), "Total") {
		t.Fatalf("csv totals line: %q", csv.Body[len(csv.Body)-200:])
	}
	// the request path's statement limit: an aggregate that reads every row. A real 10 s overrun cannot be timed
	// reliably on a shared machine, so the request's limit is set below what any machine needs to read a million rows
	// (20 ms): the request answers report_timeout, the run, under its own limit, completes.
	sumRun, _ := startRun(t, e, "/api/v1/reports/mutasi_ringkas/runs")
	began = time.Now()
	sumDone := waitRun(t, e, sumRun["id"].(string))
	if sumDone["state"] != "ready" || sumDone["row_count"] != 50.0 {
		t.Fatalf("summary run: %v", sumDone)
	}
	res := e.must(200, "GET", "/api/v1/report-runs/"+sumRun["id"].(string)+"/result", nil).JSON
	if get(res, "totals", "jumlah") != float64(n) || get(res, "totals", "total") != wantTotal {
		t.Fatalf("summary totals: %v", res["totals"])
	}
	old := engine.ReportTimeout
	engine.ReportTimeout = 20 * time.Millisecond // a full read of a million rows takes longer than this anywhere
	t.Cleanup(func() { engine.ReportTimeout = old })
	r := e.do("GET", "/api/v1/reports/mutasi_ringkas", nil)
	if r.Status != 422 || get(r.JSON, "error", "code") != "report_timeout" {
		t.Fatalf("request path past its limit: %d %s", r.Status, r.Body)
	}
	fresh, status := startRun(t, e, "/api/v1/reports/mutasi_ringkas/runs?fresh=1")
	if status != 202 {
		t.Fatalf("fresh: %d", status)
	}
	if again := waitRun(t, e, fresh["id"].(string)); again["state"] != "ready" || again["row_count"] != 50.0 {
		t.Fatalf("the run is not bound by the request's limit: %v", again)
	}
	t.Logf("summary run in %s", time.Since(began).Round(time.Millisecond))
}
