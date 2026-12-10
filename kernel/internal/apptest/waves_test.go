package apptest

import (
	"context"
	"strings"
	"testing"
)

// Beside the features built with it (contract 0137 "Beside waves 1-7"): a unit's data patch (0134) runs over each
// file's fixtures and records, so a case asserts its effect; an assign step (0113) sends the assignee the notice a
// notice step finds; a password field (0111) can be set; and the steps, which call the engine and not the REST API,
// leave no access log entry (0123) on a sensitive model.
func TestBesideWaves(t *testing.T) {
	apps, site := copySite(t, map[string]string{
		"modules/kontak/models/customer.rk": `name: customer
label: {id: Pelanggan}
naming: CUST-{####}
title_field: customer_name
sensitive: true
fields:
  - {name: customer_name, type: data, label: {id: Nama pelanggan}, required: true, in_list: true}
  - {name: city, type: data, label: {id: Kota}, in_list: true}
  - {name: pin, type: password, label: {id: PIN portal}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
  - {role: viewer, read: true}
`,
		"modules/kontak/patches/isi_kota.rk": `name: isi_kota
since: 1.0.0
label: {id: Isi kota yang kosong}
steps:
  - {find_all: customer, where: "city == ''", as: rows}
  - for_each: rows
    as: c
    do:
      - {update: c, set: {city: "'Belum diisi'"}}
`,
		"gelombang.rk": `name: gelombang
today: '2026-03-16'
records:
  customer:
    - {name: CUST-P1, customer_name: Tanpa Kota}
    - {name: CUST-P2, customer_name: Ada Kota, city: Bogor}
members:
  - {email: sales@uji.test, role: sales_rep, name: Sari Sales}
cases:
  - name: patch mengisi kota yang kosong
    steps:
      - check: customer/CUST-P1
        fields: {city: Belum diisi}
      - check: customer/CUST-P2
        fields: {city: Bogor}
  - name: penugasan mengabari yang ditugasi
    steps:
      - assign: customer/CUST-P2
        to: sales@uji.test
        due: '2026-03-20'
        note: Telepon pelanggan ini
      - notice: kernel.assignment.assigned
        record: customer/CUST-P2
        to: sales@uji.test
        text: Telepon
        equals: 1
      - notice: kernel.assignment.assigned
        to: owner
        equals: 0
  - name: sandi bisa diisi
    steps:
      - create: customer
        as: c
        user: sales@uji.test
        set: {customer_name: Bersandi, city: Depok, pin: rahasia123}
      - check: c
        fields: {customer_name: Bersandi, city: Depok}
`})
	type seen struct{ access, applied, baseline int64 }
	var got seen
	fileDone = func(ctx context.Context, x *fileRun) {
		if x.t.Name != "gelombang" {
			return
		}
		q := func(sql string) int64 {
			r, err := x.s.DB.Query(ctx, sql, x.org)
			if err != nil {
				t.Errorf("%s: %v", sql, err)
				return -1
			}
			return r.Rows[0][0].(int64)
		}
		got.access = q("select count(*) from rk_audit where org_id = $1 and kind like 'access.%'")
		got.applied = q("select count(*) from rk_audit where org_id = $1 and kind = 'patch.applied'")
		got.baseline = q("select count(*) from rk_data_patches where org_id = $1 and baseline")
	}
	defer func() { fileDone = nil }()
	res, out := run(t, apps, site, Options{Run: "gelombang"})
	if res.Bad() || res.OK != 3 {
		t.Fatalf("result:\n%s", out)
	}
	if got != (seen{access: 0, applied: 1, baseline: 0}) {
		t.Errorf("access log entries, patch.applied, baseline patches = %+v, want 0, 1, 0", got)
	}
	if strings.Contains(out, "FAIL") {
		t.Errorf("report:\n%s", out)
	}
}
