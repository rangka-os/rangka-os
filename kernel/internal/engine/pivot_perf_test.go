package engine

import (
	"context"
	"testing"
	"time"
)

// Acceptance (#373): a pivot of 100,000 invoices of the demo dataset answers in under 2 s (the matching path, with a
// date grain and a filter). Skipped with -short.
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
	best := time.Duration(1 << 62)
	for i := 0; i < 2; i++ { // the faster of two runs: a loaded test machine may stall one
		t0 := time.Now()
		res, err := e.RunPivotReport(ctx, a, r, ListOpts{})
		d := time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		if res.Count < 50000 || len(res.ColKeys) < 10 {
			t.Fatalf("count %d, %d months", res.Count, len(res.ColKeys))
		}
		best = min(best, d)
	}
	t.Logf("pivot of 100k invoices: %v", best)
	if best > 2*time.Second {
		t.Fatalf("pivot took %v, want under 2 s", best)
	}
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
