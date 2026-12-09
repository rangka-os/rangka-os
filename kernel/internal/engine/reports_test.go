package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0120: pivots and query reports over a small shop: outlets, customers, invoices (a margin hidden from the
// cashier, a conditional grant, an outlet row scope) and their lines.
var reportFiles = map[string]string{
	"toko/app.rk":                unitHead + "app.json\nname: toko\nversion: 1.0.0\ntitle: {id: Toko}\n",
	"toko/roles/outlet_staff.rk": unitHead + "role.json\nname: outlet_staff\nlabel: {id: Staf outlet}\nscope: {field: outlet, from: user.outlets}\n",
	"toko/roles/kasir.rk":        unitHead + "role.json\nname: kasir\nlabel: {id: Kasir}\n",
	"toko/roles/terbatas.rk":     unitHead + "role.json\nname: terbatas\nlabel: {id: Terbatas}\n",
	"toko/roles/staff.rk":        unitHead + "role.json\nname: staff\nlabel: {id: Staf}\n",
	"toko/models/outlet.rk": unitHead + `model.json
name: outlet
label: {id: Outlet}
naming: OUT-{##}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}}
`,
	"toko/models/pelanggan.rk": unitHead + `model.json
name: pelanggan
label: {id: Pelanggan}
naming: PLG-{###}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: kota, type: data, label: {id: Kota}}
`,
	"toko/models/faktur.rk": unitHead + `model.json
name: faktur
label: {id: Faktur}
is_submittable: true
naming: FKT-{####}
title_field: pelanggan
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}, required: true}
  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}
  - {name: tanggal, type: date, label: {id: Tanggal}, required: true}
  - {name: jatuh_tempo, type: date, label: {id: Jatuh tempo}}
  - {name: total, type: currency, label: {id: Total}}
  - {name: dibayar, type: currency, label: {id: Dibayar}}
  - {name: margin, type: currency, label: {id: Margin}, hidden_for: [kasir]}
  - {name: lunas, type: check, label: {id: Lunas}}
  - name: tahap
    type: select
    label: {id: Tahap}
    options:
      - {value: baru, label: {id: Baru}}
      - {value: kirim, label: {id: Dikirim}}
  - {name: baris, type: table, of: faktur_baris, label: {id: Baris}}
permissions:
  - {role: staff, read: true, create: true, write: true, submit: true, export: true}
  - {role: outlet_staff, read: true}
  - {role: kasir, read: true}
  - {role: terbatas, read: true, if: "total > 100000"}
`,
	"toko/models/faktur_baris.rk": unitHead + `model.json
name: faktur_baris
label: {id: Baris faktur}
is_child: true
fields:
  - {name: barang, type: data, label: {id: Barang}}
  - {name: jumlah, type: currency, label: {id: Jumlah}}
  - {name: modal, type: currency, label: {id: Modal}, hidden_for: [kasir]}
`,
	"toko/reports/umur.rk": unitHead + `report.json
name: umur
label: {id: Umur piutang}
type: query
models: [faktur]
params:
  - {name: per_tanggal, type: date, required: true, default: today}
  - {name: pelanggan, type: link, to: pelanggan}
query: |
  select f.pelanggan,
         sum(case when :per_tanggal - f.jatuh_tempo <= 0 then f.total - coalesce(f.dibayar, 0) else 0 end) as belum,
         sum(case when :per_tanggal - f.jatuh_tempo between 1 and 30 then f.total - coalesce(f.dibayar, 0) else 0 end) as h30,
         sum(case when :per_tanggal - f.jatuh_tempo > 30 then f.total - coalesce(f.dibayar, 0) else 0 end) as lewat,
         sum(f.total - coalesce(f.dibayar, 0)) as sisa
  from faktur f
  where f.docstatus = 1 and f.tanggal <= :per_tanggal and f.total - coalesce(f.dibayar, 0) > 0
    and (:pelanggan is null or f.pelanggan = :pelanggan)
  group by f.pelanggan
  order by sisa desc
columns:
  - {name: pelanggan, format: link, to: pelanggan}
  - {name: belum, format: currency, total: true}
  - {name: h30, format: currency, total: true}
  - {name: lewat, format: currency, total: true}
  - {name: sisa, format: currency, total: true}
`,
	"toko/reports/margin_barang.rk": unitHead + `report.json
name: margin_barang
label: {id: Margin per barang}
type: query
models: [faktur, faktur_baris]
query: |
  select b.barang, sum(b.jumlah) as jumlah, sum(b.jumlah - coalesce(b.modal, 0)) as margin, count(*) as baris
  from faktur_baris b join faktur f on f.name = b.parent
  group by b.barang order by b.barang
columns:
  - {name: barang}
  - {name: jumlah, format: currency, total: true}
  - {name: margin, format: currency}
  - {name: baris, format: int}
`,
	"toko/reports/per_bulan.rk": unitHead + `report.json
name: per_bulan
label: {id: Penjualan per bulan}
type: pivot
model: faktur
filter: docstatus == 1
rows: [pelanggan]
columns: [tanggal:month]
values: [sum:total, count]
roles: [staff]
`,
}

type reportFix struct {
	e     *Engine
	ctx   context.Context
	reg   *meta.Registry
	url   string
	staff Actor
	names map[string]string // label → record name
}

func setupReports(t *testing.T) *reportFix {
	t.Helper()
	dir := writeUnitApp(t, reportFiles)
	reg, rep := meta.Validate(dir, "", nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("fixture: %v", rep.All())
	}
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := store.Migrate(ctx, db, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	e := New(db, reg)
	e.Now = FixedNow
	f := &reportFix{e: e, ctx: ctx, reg: reg, url: url, names: map[string]string{},
		staff: Actor{Org: "a", ID: "staf@a.test", UserName: "staf", Roles: []string{"staff"}, Human: true}}
	return f
}

func (f *reportFix) create(t *testing.T, a Actor, model string, in map[string]any) string {
	t.Helper()
	res, err := f.e.Create(f.ctx, a, model, in)
	if err != nil {
		t.Fatalf("create %s %v: %v", model, in, err)
	}
	return str(res.Record["name"])
}

// seed: two outlets, two customers, and invoices in org a (four submitted, one draft) plus one in org b.
func (f *reportFix) seed(t *testing.T) {
	t.Helper()
	a := f.staff
	f.names["o1"] = f.create(t, a, "outlet", map[string]any{"nama": "Braga"})
	f.names["o2"] = f.create(t, a, "outlet", map[string]any{"nama": "Dago"})
	f.names["maju"] = f.create(t, a, "pelanggan", map[string]any{"nama": "CV Maju"})
	f.names["jaya"] = f.create(t, a, "pelanggan", map[string]any{"nama": "PT Jaya"})
	for i, inv := range []struct {
		cust, outlet, tanggal, jt string
		total, dibayar, margin    int
		submit                    bool
	}{
		{"maju", "o1", "2026-10-01", "2026-10-15", 500000, 0, 100000, true},     // 25 days past due on 2026-11-09
		{"maju", "o2", "2026-11-01", "2026-11-30", 300000, 100000, 50000, true}, // not yet due
		{"jaya", "o1", "2026-08-01", "2026-08-15", 200000, 0, 40000, true},      // long past due
		{"jaya", "o2", "2026-11-05", "2026-11-20", 50000, 50000, 10000, true},   // paid
		{"jaya", "o1", "2026-11-06", "2026-11-20", 999000, 0, 1, false},         // draft
	} {
		in := map[string]any{"pelanggan": f.names[inv.cust], "outlet": f.names[inv.outlet], "tanggal": inv.tanggal, "jatuh_tempo": inv.jt,
			"total": inv.total, "dibayar": inv.dibayar, "margin": inv.margin, "lunas": inv.dibayar >= inv.total, "tahap": "baru",
			"baris": []any{map[string]any{"barang": "kopi", "jumlah": inv.total / 2, "modal": inv.total / 4},
				map[string]any{"barang": "teh", "jumlah": inv.total / 2, "modal": inv.total / 8}}}
		n := f.create(t, a, "faktur", in)
		f.names[fmt.Sprintf("inv%d", i)] = n
		if inv.submit {
			if _, err := f.e.Submit(f.ctx, a, "faktur", n, true); err != nil {
				t.Fatalf("submit %s: %v", n, err)
			}
		}
	}
	b := a
	b.Org = "b"
	ob := f.create(t, b, "pelanggan", map[string]any{"nama": "Org B"})
	nb := f.create(t, b, "faktur", map[string]any{"pelanggan": ob, "tanggal": "2026-10-01", "jatuh_tempo": "2026-10-02", "total": 7777777})
	if _, err := f.e.Submit(f.ctx, b, "faktur", nb, true); err != nil {
		t.Fatal(err)
	}
}

func (f *reportFix) run(t *testing.T, a Actor, name string, in map[string]string) *QueryResult {
	t.Helper()
	r, err := f.e.Report(a, name)
	if err != nil {
		t.Fatalf("report %s: %v", name, err)
	}
	res, err := f.e.RunQueryReport(f.ctx, a, r, in)
	if err != nil {
		t.Fatalf("run %s %v: %v", name, in, err)
	}
	return res
}

func statusOf(err error) (int, string) {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Status, se.Code
	}
	var pe *PermissionError
	if errors.As(err, &pe) {
		return 403, "permission_denied"
	}
	return 0, ""
}

// Acceptance (#374): the aging report buckets open submitted invoices by days past due, as of a date parameter.
func TestQueryReportAging(t *testing.T) {
	f := setupReports(t)
	f.seed(t)
	res := f.run(t, f.staff, "umur", map[string]string{"per_tanggal": "2026-11-09"})
	if res.Truncated || len(res.Rows) != 2 {
		t.Fatalf("rows: %+v", res.Rows)
	}
	byCust := map[string][]any{}
	for _, r := range res.Rows {
		byCust[str(r[0])] = r
	}
	maju, jaya := byCust[f.names["maju"]], byCust[f.names["jaya"]]
	// maju: 500000 25 days past due, 200000 left on the one not yet due; jaya: 200000 86 days past due (paid and draft left out)
	if fmt.Sprint(maju[1:]) != "[200000 500000 0 700000]" || fmt.Sprint(jaya[1:]) != "[0 0 200000 200000]" {
		t.Fatalf("maju %v, jaya %v", maju, jaya)
	}
	if res.Totals["sisa"] != float64(900000) || res.Totals["h30"] != float64(500000) {
		t.Fatalf("totals %v", res.Totals)
	}
	if res.Labels["0"][f.names["maju"]] != "CV Maju" || res.Params["per_tanggal"] != "2026-11-09" || res.Params["pelanggan"] != nil {
		t.Fatalf("labels %v params %v", res.Labels, res.Params)
	}
	// the link parameter narrows it; the default date is today (FixedNow) when none is given
	one := f.run(t, f.staff, "umur", map[string]string{"per_tanggal": "2026-11-09", "pelanggan": f.names["jaya"]})
	if len(one.Rows) != 1 || str(one.Rows[0][0]) != f.names["jaya"] {
		t.Fatalf("one customer: %+v", one.Rows)
	}
	def := f.run(t, f.staff, "umur", nil)
	if def.Params["per_tanggal"] != f.e.Today() {
		t.Fatalf("default per_tanggal %v, today %s", def.Params["per_tanggal"], f.e.Today())
	}
	r, _ := f.e.Report(f.staff, "umur")
	for in, code := range map[string]string{"bukan-tanggal": "report_param_invalid", "2026-13-40": "report_param_invalid"} {
		_, err := f.e.RunQueryReport(f.ctx, f.staff, r, map[string]string{"per_tanggal": in})
		if st, c := statusOf(err); st != 422 || c != code {
			t.Errorf("per_tanggal %q: %v", in, err)
		}
	}
}

// Row scope, field visibility and grants apply inside the view layer (contract 0120 §3.1, §3.3).
func TestQueryReportAsTheCaller(t *testing.T) {
	f := setupReports(t)
	f.seed(t)
	// an outlet member reads only their outlet's invoices, and the lines of those invoices
	member := Actor{Org: "a", ID: "o1@a.test", UserName: "o1", Roles: []string{"outlet_staff"}, Outlets: []string{f.names["o1"]}, Human: true}
	res := f.run(t, member, "umur", map[string]string{"per_tanggal": "2026-11-09"})
	if res.Totals["sisa"] != float64(700000) { // braga: 500000 (maju) + 200000 (jaya); dago's 200000 left out
		t.Fatalf("member totals %v rows %v", res.Totals, res.Rows)
	}
	lines := f.run(t, member, "margin_barang", nil)
	if res := lines.Totals["jumlah"]; res != float64(500000+200000+999000) {
		t.Fatalf("member's lines (braga's three invoices): %v", lines.Rows)
	}
	// the cashier may not see modal: it reads as null, so the margin equals the amount
	kasir := Actor{Org: "a", ID: "k@a.test", UserName: "k", Roles: []string{"kasir"}, Human: true}
	km := f.run(t, kasir, "margin_barang", nil)
	for _, r := range km.Rows {
		if r[1] != r[2] {
			t.Fatalf("cashier sees modal: %v", km.Rows)
		}
	}
	sm := f.run(t, f.staff, "margin_barang", nil)
	if sm.Rows[0][1] == sm.Rows[0][2] {
		t.Fatalf("staff margin should differ from the amount: %v", sm.Rows)
	}
	// a conditional read grant cannot be applied in SQL: refused, and the report is not listed
	terbatas := Actor{Org: "a", ID: "t@a.test", UserName: "t", Roles: []string{"terbatas"}, Human: true}
	if _, err := f.e.Report(terbatas, "umur"); err == nil {
		t.Fatal("a conditional grant opened a query report")
	} else if st, code := statusOf(err); st != 403 || code != "report_denied" {
		t.Fatalf("conditional grant: %v", err)
	}
	for _, ri := range f.e.Reports(terbatas) {
		if ri.Type == "query" {
			t.Fatalf("listed for a conditional grant: %+v", ri)
		}
	}
	// roles: per_bulan is for staff (and the owner)
	if _, err := f.e.Report(kasir, "per_bulan"); err == nil {
		t.Fatal("a report with roles opened for another role")
	}
	owner := Actor{Org: "a", ID: "o@a.test", Roles: []string{"owner"}, Human: true}
	if _, err := f.e.Report(owner, "per_bulan"); err != nil {
		t.Fatalf("owner: %v", err)
	}
	if _, err := f.e.Report(f.staff, "nihil"); err == nil {
		t.Fatal("unknown report")
	}
}

// Acceptance (#374): attempted DML or cross-org access is refused.
func TestQueryReportRefusesWritesAndOtherOrgs(t *testing.T) {
	f := setupReports(t)
	f.seed(t)
	a := f.staff
	// org a never sees org b's 7,777,777, and org b sees only its own
	res := f.run(t, a, "umur", map[string]string{"per_tanggal": "2026-12-31"})
	if res.Totals["sisa"] == float64(7777777) || strings.Contains(fmt.Sprint(res.Rows), "7777777") {
		t.Fatalf("org a read org b: %v", res.Rows)
	}
	b := a
	b.Org = "b"
	rb := f.run(t, b, "umur", map[string]string{"per_tanggal": "2026-12-31"})
	if len(rb.Rows) != 1 || rb.Totals["sisa"] != float64(7777777) {
		t.Fatalf("org b: %v", rb.Rows)
	}
	base := *f.reg.Report("umur")
	try := func(q string) error {
		r := base
		r.Query, r.Params = q, nil
		_, err := f.e.RunQueryReport(f.ctx, a, &r, nil)
		return err
	}
	// the checker refuses before anything runs
	for _, q := range []string{
		"update faktur set total = 0",
		"with x as (delete from faktur returning *) select * from x",
		"select * from public.r_faktur",
		"select * from r_faktur",
		"select email from rk_users",
		`select * from "public"."rk_sessions"`,
		"select set_config('rangka.org', 'b', false)",
		"select current_setting('rangka.org')",
		"select * from faktur; select 1",
		"select * from pg_catalog.pg_class",
		"select * from information_schema.tables",
	} {
		if st, code := statusOf(try(q)); st != 422 || code != "report_failed" {
			t.Errorf("%q ran: %d %s", q, st, code)
		}
	}
	// past the checker (a statement it would refuse, let through): search_path finds no table by a plain name, a
	// write is refused by the read-only transaction, and nothing of org b comes back
	let := func(q string, _ map[string]bool) (*sqlcheck.Statement, error) {
		return &sqlcheck.Statement{Text: q}, nil
	}
	raw := func(q string) (*QueryResult, error) {
		r := base
		r.Query, r.Params = q, nil
		r.Columns = []meta.ReportColumn{{Name: "x", Format: "text"}}
		return f.e.runQuery(f.ctx, a, &r, nil, let)
	}
	if _, err := raw("select name as x from r_faktur"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a model table by its plain name: %v", err)
	}
	if _, err := raw("select email as x from rk_users"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a kernel table by its plain name: %v", err)
	}
	if _, err := f.e.DB.Exec(f.ctx, "create sequence if not exists public.report_test_seq"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw("select nextval('public.report_test_seq')::text as x"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("a write in the statement: %v", err)
	}
	if out, err := raw("select current_setting('rangka.org') as x"); err != nil || len(out.Rows) != 1 || out.Rows[0][0] != "a" {
		t.Fatalf("rangka.org in the transaction: %v %v", out, err)
	}
	if out, err := raw("select count(*)::text as x from faktur where total = 7777777"); err != nil || out.Rows[0][0] != "0" {
		t.Fatalf("org b through the view: %v %v", out, err)
	}
	// the timeout ends a long statement
	if _, err := raw("select pg_sleep(30)::text as x"); err == nil {
		t.Fatal("pg_sleep finished")
	} else if st, code := statusOf(err); st != 422 || code != "report_timeout" {
		t.Fatalf("timeout: %v", err)
	}
	// a plain database role, which row-level security binds: org a's run still reads only org a
	plain := plainReportPool(t, f)
	pe := New(plain, f.reg)
	pe.Now = FixedNow
	r, _ := pe.Report(a, "umur")
	out, err := pe.RunQueryReport(pg.WithOrg(f.ctx, "a"), a, r, map[string]string{"per_tanggal": "2026-12-31"})
	if err != nil || out.Totals["sisa"] == float64(7777777) || len(out.Rows) != 2 {
		t.Fatalf("plain role: %v %v", out, err)
	}
}

// plainReportPool connects as a new non-superuser role (row-level security binds it).
func plainReportPool(t *testing.T, f *reportFix) *pg.Pool {
	t.Helper()
	return plainPool(t, &treeFix{e: f.e, ctx: f.ctx, url: f.url})
}

func TestPivotCellsAndTotals(t *testing.T) {
	f := setupReports(t)
	f.seed(t)
	spec := PivotSpec{Rows: []string{"pelanggan"}, Cols: []string{"tanggal:month"}, Values: []string{"sum:total", "count"}}
	res, err := f.e.Pivot(f.ctx, f.staff, "faktur", ListOpts{Filter: "docstatus == 1"}, spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.Count != 4 || res.Total["sum:total"] != float64(1050000) || res.Total["count"] != int64(4) {
		t.Fatalf("total %v count %d", res.Total, res.Count)
	}
	var cols []string
	for _, k := range res.ColKeys {
		cols = append(cols, fmt.Sprint(k.Keys[0])+"="+k.Labels[0])
	}
	if strings.Join(cols, ",") != "2026-08=Agu 2026,2026-10=Okt 2026,2026-11=Nov 2026" {
		t.Fatalf("columns %v", cols)
	}
	if len(res.RowKeys) != 2 || res.RowKeys[0].Labels[0] != "CV Maju" || res.RowKeys[1].Labels[0] != "PT Jaya" {
		t.Fatalf("rows %+v", res.RowKeys)
	}
	// CV Maju: Okt 500000, Nov 300000; PT Jaya: Agu 200000, Nov 50000
	if res.Cells[0][0] != nil || res.Cells[0][1]["sum:total"] != float64(500000) || res.Cells[1][2]["sum:total"] != float64(50000) {
		t.Fatalf("cells %v", res.Cells)
	}
	if res.RowTotals[0]["sum:total"] != float64(800000) || res.ColTotals[2]["count"] != int64(2) {
		t.Fatalf("row totals %v col totals %v", res.RowTotals, res.ColTotals)
	}
	// the totals equal the aggregate's for the same rows
	agg, err := f.e.Aggregate(f.ctx, f.staff, "faktur", ListOpts{Filter: "docstatus == 1"}, "pelanggan", []AggFn{{Kind: "sum", Field: "total"}})
	if err != nil || agg.Values["sum:total"] != res.Total["sum:total"] || agg.Count != res.Count {
		t.Fatalf("aggregate %v %v", agg, err)
	}
	// grains, a select, a check and the derived status; avg/min/max
	res, err = f.e.Pivot(f.ctx, f.staff, "faktur", ListOpts{}, PivotSpec{Rows: []string{"status", "lunas"}, Cols: []string{"tanggal:quarter"},
		Values: []string{"avg:total", "min:total", "max:total"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ColKeys) != 2 || res.ColKeys[0].Labels[0] != "K3 2026" || res.ColKeys[1].Labels[0] != "K4 2026" {
		t.Fatalf("quarters %+v", res.ColKeys)
	}
	labels := map[string]bool{}
	for _, k := range res.RowKeys {
		labels[strings.Join(k.Labels, "/")] = true
	}
	if !labels["Draf/Tidak"] || !labels["Diajukan/Ya"] {
		t.Fatalf("row labels %v", labels)
	}
	if res.Total["max:total"] != float64(999000) || res.Total["min:total"] != float64(50000) {
		t.Fatalf("min/max %v", res.Total)
	}
	for _, g := range []string{"day", "week", "year"} {
		if _, err := f.e.Pivot(f.ctx, f.staff, "faktur", ListOpts{}, PivotSpec{Rows: []string{"tanggal:" + g}, Values: []string{"count"}}); err != nil {
			t.Fatalf("grain %s: %v", g, err)
		}
	}
	// no axes: one row and one column holding the total
	res, err = f.e.Pivot(f.ctx, f.staff, "faktur", ListOpts{}, PivotSpec{Values: []string{"count"}})
	if err != nil || len(res.RowKeys) != 1 || len(res.ColKeys) != 1 || res.Cells[0][0]["count"] != int64(5) {
		t.Fatalf("no axes %+v %v", res, err)
	}
}

func TestPivotRefusals(t *testing.T) {
	f := setupReports(t)
	f.seed(t)
	kasir := Actor{Org: "a", ID: "k@a.test", UserName: "k", Roles: []string{"kasir"}, Human: true}
	for _, c := range []struct {
		a    Actor
		spec PivotSpec
		st   int
	}{
		{f.staff, PivotSpec{Rows: []string{"baris"}, Values: []string{"count"}}, 400},
		{f.staff, PivotSpec{Rows: []string{"pelanggan:month"}, Values: []string{"count"}}, 400},
		{f.staff, PivotSpec{Rows: []string{"tanggal:decade"}, Values: []string{"count"}}, 400},
		{f.staff, PivotSpec{Rows: []string{"pelanggan"}, Cols: []string{"pelanggan"}, Values: []string{"count"}}, 400},
		{f.staff, PivotSpec{Rows: []string{"pelanggan"}, Values: []string{"sum:tahap"}}, 400},
		{f.staff, PivotSpec{Rows: []string{"pelanggan"}}, 400},
		{f.staff, PivotSpec{Rows: []string{"a", "b", "c", "d"}, Values: []string{"count"}}, 400},
		{kasir, PivotSpec{Rows: []string{"pelanggan"}, Values: []string{"sum:margin"}}, 403},
	} {
		_, err := f.e.Pivot(f.ctx, c.a, "faktur", ListOpts{}, c.spec)
		if st, _ := statusOf(err); st != c.st {
			t.Errorf("%+v: %v, want %d", c.spec, err, c.st)
		}
	}
	if _, err := f.e.Pivot(f.ctx, f.staff, "faktur_baris", ListOpts{}, PivotSpec{Values: []string{"count"}}); err == nil {
		t.Error("a child model pivoted")
	}
	// row scope: an outlet member's pivot counts their outlet's invoices only
	member := Actor{Org: "a", ID: "o1@a.test", UserName: "o1", Roles: []string{"outlet_staff"}, Outlets: []string{f.names["o1"]}, Human: true}
	res, err := f.e.Pivot(f.ctx, member, "faktur", ListOpts{}, PivotSpec{Rows: []string{"outlet"}, Values: []string{"count"}})
	if err != nil || len(res.RowKeys) != 1 || res.RowKeys[0].Labels[0] != "Braga" || res.Count != 3 {
		t.Fatalf("member pivot %+v %v", res, err)
	}
	// the pivot report applies its own filter and axes
	r, err := f.e.Report(f.staff, "per_bulan")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := f.e.RunPivotReport(f.ctx, f.staff, r, ListOpts{Filter: "outlet == '" + f.names["o1"] + "'"})
	if err != nil || pr.Count != 2 || len(pr.ColKeys) != 2 {
		t.Fatalf("pivot report %+v %v", pr, err)
	}
}

// Saved pivots are saved views (contract 0120 §4): checked as the saver, axes hidden from a viewer dropped.
func TestPivotSavedView(t *testing.T) {
	f := setupReports(t)
	f.seed(t)
	sp := func(s string) *string { return &s }
	sl := func(l ...string) *[]string { return &l }
	owner := Actor{Org: "a", ID: "o@a.test", Roles: []string{"owner"}, Human: true}
	in := ViewInput{Name: sp("Margin per pelanggan"), ViewType: sp("pivot"), Filter: sp("docstatus == 1"), SharedWith: sl("*"),
		Pivot: &PivotSpec{Rows: []string{"pelanggan"}, Cols: []string{"tanggal:month"}, Values: []string{"sum:margin", "count"}}}
	v, err := f.e.CreateView(f.ctx, owner, "faktur", in)
	if err != nil {
		t.Fatal(err)
	}
	if v.ViewType != "pivot" || len(v.Pivot.Values) != 2 || v.Pivot.Cols[0] != "tanggal:month" {
		t.Fatalf("saved %+v", v)
	}
	// the cashier may not see margin: the value is dropped, count stays, and the view applies
	kasir := Actor{Org: "a", ID: "k@a.test", UserName: "k", Roles: []string{"kasir"}, Human: true}
	kv, err := f.e.GetView(f.ctx, kasir, "faktur", v.ID)
	if err != nil || !kv.Usable || len(kv.Pivot.Values) != 1 || kv.Pivot.Values[0] != "count" {
		t.Fatalf("cashier's view %+v %v", kv, err)
	}
	opts, out, err := f.e.ApplyView(f.ctx, kasir, "faktur", v.ID, ListOpts{}, false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.e.Pivot(f.ctx, kasir, "faktur", opts, out.Pivot)
	if err != nil || res.Count != 4 {
		t.Fatalf("cashier's pivot %+v %v", res, err)
	}
	// a view of margin alone is unusable for the cashier
	only, err := f.e.CreateView(f.ctx, owner, "faktur", ViewInput{Name: sp("Margin saja"), ViewType: sp("pivot"), SharedWith: sl("*"),
		Pivot: &PivotSpec{Rows: []string{"pelanggan"}, Values: []string{"sum:margin"}}})
	if err != nil {
		t.Fatal(err)
	}
	if kv, _ := f.e.GetView(f.ctx, kasir, "faktur", only.ID); kv == nil || kv.Usable {
		t.Fatalf("margin-only view for the cashier: %+v", kv)
	}
	// the cashier cannot save a pivot over margin, nor a bad axis; a pivot view needs a value
	for _, p := range []*PivotSpec{{Values: []string{"sum:margin"}}, {Rows: []string{"baris"}, Values: []string{"count"}},
		{Rows: []string{"pelanggan"}, Cols: []string{"pelanggan"}, Values: []string{"count"}}, {Rows: []string{"pelanggan"}}} {
		_, err := f.e.CreateView(f.ctx, kasir, "faktur", ViewInput{Name: sp("x"), ViewType: sp("pivot"), Pivot: p})
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%+v saved: %v", p, err)
		}
	}
}
