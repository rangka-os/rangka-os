package apptest

import (
	"strings"
	"testing"
)

// Contract 0137 beside 0108: a step writes as a person does, so a unit's event scripts run on it (a before_save
// patch is checked, a validate refusal is what error: expects); a data patch is not a person's write and runs none.
func TestStepsRunEventScripts(t *testing.T) {
	apps, site := copySite(t, map[string]string{
		"modules/kontak/scripts/kota_rapi.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/script.json
script: kota_rapi
model: customer
on: before_save
`,
		"modules/kontak/scripts/kota_rapi.js": `function before_save(doc, ctx) {
  if (doc.customer_name === "Ditolak") return { error: "Nama ini ditolak skrip.", field: "customer_name" };
  if (doc.city) return { city: doc.city.toUpperCase() };
}`,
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
		"skrip.rk": `name: skrip
today: '2026-03-16'
records:
  customer:
    - {name: CUST-S1, customer_name: Tanpa Kota}
    - {name: CUST-S2, customer_name: Ada Kota, city: bogor}
members:
  - {email: sales@uji.test, role: sales_rep, name: Sari Sales}
cases:
  - name: skrip before_save merapikan kota
    steps:
      - create: customer
        as: c
        user: sales@uji.test
        set: {customer_name: Baru, city: depok}
      - check: c
        fields: {city: DEPOK}
      - update: customer/CUST-S2
        set: {city: bandung}
      - check: customer/CUST-S2
        fields: {city: BANDUNG}
  - name: penolakan skrip adalah error langkah
    steps:
      - create: customer
        set: {customer_name: Ditolak, city: solo}
        error: Nama ini ditolak skrip.
      - count: customer
        match: {customer_name: Ditolak}
        equals: 0
  - name: patch tidak menjalankan skrip
    steps:
      - check: customer/CUST-S1
        fields: {city: Belum diisi}
`})
	res, out := run(t, apps, site, Options{Run: "skrip"})
	if res.Bad() || res.OK != 3 {
		t.Fatalf("result:\n%s", out)
	}
	if strings.Contains(out, "FAIL") {
		t.Errorf("report:\n%s", out)
	}
}
