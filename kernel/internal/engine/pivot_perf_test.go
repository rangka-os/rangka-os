package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Acceptance (#373, contract 0120): a pivot of 100,000 invoices of the demo dataset answers in under 2 s (the
// matching path, with a date grain and a filter) on an unloaded 4-core machine. Skipped with -short.
//
// The test shares its machine with other test packages and agents, and a loaded machine stretches a wall-clock run
// past 2 s with no change in the code (2.0 to 2.4 s seen on an unchanged main). So each of pivotRounds rounds times
// a calibration (pivotCalibration: fixed work in Go and in the database that shares no code with the pivot) right
// before and right after the pivot, and the round's budget is 2 s scaled by how much slower the calibration ran
// than on the reference machine (pivotCalibrationRef), never below 2 s and at most pivotMaxScale times it. The test
// passes when one round's pivot fits its budget. A regression in the pivot (or the row reading it relies on) slows
// the pivot and not the calibration, so it still fails; a loaded machine slows both.
func TestPivot100kUnder2s(t *testing.T) {
	if testing.Short() {
		t.Skip("100k rows")
	}
	e, a := setup(t)
	e.Now = time.Now // FixedNow loads the time zone on every call; production caches it
	ctx := context.Background()
	if _, err := e.DB.Exec(ctx, `insert into r_sales_invoice (org_id, name, customer, outlet, posting_date, due_date, grand_total,
		subtotal, ppn, tax_rate, paid_amount, docstatus)
	  select 'kopi-senja', 'PERF-'||g, 'CUST-000'||(g%5+1), 'OUT-01', date '2026-01-01' + (g%300), date '2026-01-15' + (g%300),
	         (g%1000)*1000, 0, 0, 12, 0, g%2 from generate_series(1, 100000) g`); err != nil {
		t.Fatal(err)
	}
	r := e.Reg().Report("penjualan_bulanan")
	if r == nil {
		t.Fatal("the demo catalogue ships penjualan_bulanan")
	}
	var log []string
	for i := 0; i < pivotRounds; i++ {
		before, err := pivotCalibration(ctx, e.DB)
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		res, err := e.RunPivotReport(ctx, a, r, ListOpts{})
		d := time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		if res.Count < 50000 || len(res.ColKeys) < 10 {
			t.Fatalf("count %d, %d months", res.Count, len(res.ColKeys))
		}
		after, err := pivotCalibration(ctx, e.DB)
		if err != nil {
			t.Fatal(err)
		}
		cal := (before + after) / 2 // the load around the pivot
		scale := min(max(1, float64(cal)/float64(pivotCalibrationRef)), pivotMaxScale)
		budget := time.Duration(float64(pivotTarget) * scale)
		log = append(log, fmt.Sprintf("pivot %v, calibration %v (x%.2f), budget %v", d.Round(time.Millisecond),
			cal.Round(time.Millisecond), scale, budget.Round(time.Millisecond)))
		if d <= budget {
			t.Logf("pivot of 100k invoices: %s", strings.Join(log, "; "))
			return
		}
	}
	t.Fatalf("pivot of 100k invoices over its budget in every round (want under %v on an unloaded machine): %s",
		pivotTarget, strings.Join(log, "; "))
}

const (
	pivotTarget = 2 * time.Second // the product target (#373)
	pivotRounds = 3
	// pivotCalibrationRef is pivotCalibration on the reference machine (4 cores, little other load), where the pivot
	// takes about 1.5 s. The pivot takes 4 to 6 times the calibration, loaded or not (measured 2026-12), and the
	// budget is about 6.7 times it, so a pivot half again as slow fails on a loaded machine as on an idle one.
	pivotCalibrationRef = 300 * time.Millisecond
	// pivotMaxScale bounds the budget (6 s): a machine that loaded fails rather than passes anything
	pivotMaxScale = 3.0
)

// pivotSink keeps pivotCalibration's Go work from being optimised away.
var pivotSink int

// pivotCalibration times fixed work that shares no code with the pivot, the same kinds the pivot spends its time on:
// the database hashes and sorts 100,000 generated values (its CPU), then Go builds and sums 300,000 small maps (CPU
// and allocation, as decoding rows does).
func pivotCalibration(ctx context.Context, db *pg.Pool) (time.Duration, error) {
	t0 := time.Now()
	if _, err := db.Exec(ctx, `select count(distinct md5(g::text)) from generate_series(1, 100000) g`); err != nil {
		return 0, err
	}
	rows := make([]map[string]any, 0, 300000)
	for i := 0; i < 300000; i++ {
		rows = append(rows, map[string]any{"name": "PERF-" + strconv.Itoa(i), "customer": "CUST-000" + strconv.Itoa(i%5+1),
			"posting_date": time.Date(2026, 1, 1+i%300, 0, 0, 0, 0, time.UTC), "grand_total": float64(i%1000) * 1000})
	}
	sum := 0
	for _, m := range rows {
		sum += len(m["name"].(string)) + int(m["grand_total"].(float64))%7
	}
	pivotSink = sum
	return time.Since(t0), nil
}

// The demo catalogue's aging report (contract 0120 decision 7) runs on the seeded data.
func TestDemoAgingReport(t *testing.T) {
	e, a := setup(t)
	r, err := e.Report(a, "umur_piutang")
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.RunQueryReport(context.Background(), a, r, map[string]string{"per_tanggal": "2027-12-31"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Columns) != 7 || res.Params["per_tanggal"] != "2027-12-31" {
		t.Fatalf("%+v", res)
	}
	var sum float64
	for _, row := range res.Rows {
		sum += num(row[6])
		if num(row[1])+num(row[2])+num(row[3])+num(row[4])+num(row[5]) != num(row[6]) {
			t.Fatalf("buckets do not add up: %v", row)
		}
	}
	if sum != res.Totals["total"] {
		t.Fatalf("total %v, rows %v", res.Totals, sum)
	}
}
