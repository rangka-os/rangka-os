package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
	"golang.org/x/crypto/bcrypt"
)

// Contract 0111: the new field types and the checks on a field.

const ftModel = unitHead + `model.json
name: anggota
label: {id: Anggota}
fields:
  - {name: h_identitas, type: heading, label: {id: Identitas}}
  - {name: kode, type: data, label: {id: Kode}, pattern: "[A-Z]{3}-[0-9]{3}", message: {id: Kode seperti ABC-123}}
  - {name: nama, type: data, label: {id: Nama}, min_length: 2, max_length: 10}
  - {name: jenis, type: select, label: {id: Jenis}, options: [{value: pribadi, label: {id: Pribadi}}, {value: usaha, label: {id: Usaha}}]}
  - {name: npwp, type: npwp, label: {id: NPWP}, required_if: "jenis == 'usaha'"}
  - {name: jam_buka, type: time, label: {id: Jam buka}, min: "06:00", max: "22:00"}
  - {name: email, type: email, label: {id: Email}}
  - {name: situs, type: url, label: {id: Situs}}
  - {name: pin, type: password, label: {id: PIN}, pattern: "[0-9]{6}", message: {id: PIN 6 angka}}
  - {name: profil, type: richtext, label: {id: Profil}}
  - {name: catatan, type: markdown, label: {id: Catatan}}
  - {name: sku, type: barcode, label: {id: SKU}}
  - {name: tautan, type: barcode, label: {id: Tautan}, symbology: qr}
  - {name: jumlah, type: int, label: {id: Jumlah}, min: 1, max: 100}
  - {name: mulai, type: date, label: {id: Mulai}, min: "2026-01-01"}
  - {name: lunas, type: check, label: {id: Lunas}}
  - {name: limit_kredit, type: currency, label: {id: Limit kredit}, read_only_if: "lunas"}
  - {name: baris, type: table, of: anggota_baris, label: {id: Baris}}
permissions:
  - {role: staff, read: true, create: true, write: true}
`

const ftChild = unitHead + `model.json
name: anggota_baris
label: {id: Baris anggota}
is_child: true
fields:
  - {name: barang, type: data, label: {id: Barang}, max_length: 5}
  - {name: qty, type: int, label: {id: Qty}, min: 1}
  - {name: kunci, type: password, label: {id: Kunci}}
  - {name: harga, type: currency, label: {id: Harga}, read_only_if: "parent.lunas"}
`

type ftFixture struct {
	e     *Engine
	ctx   context.Context
	staff Actor
	owner Actor
}

func setupFieldTypes(t *testing.T) *ftFixture {
	t.Helper()
	old := auth.BcryptCost
	auth.BcryptCost = bcrypt.MinCost
	t.Cleanup(func() { auth.BcryptCost = old })
	dir := writeUnitApp(t, map[string]string{
		"keu/app.rk":                  unitHead + "app.json\nname: keu\nversion: 1.0.0\ntitle: {id: Keuangan}\n",
		"keu/models/anggota.rk":       ftModel,
		"keu/models/anggota_baris.rk": ftChild,
		"keu/roles/staff.rk":          unitHead + "role.json\nname: staff\nlabel: {id: Staf}\n",
	})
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
	return &ftFixture{e: e, ctx: ctx, staff: Actor{Org: "ft", ID: "staf@ft.test", UserName: "staf@ft.test", Roles: []string{"staff"}, Human: true},
		owner: Actor{Org: "ft", ID: "pemilik@ft.test", UserName: "pemilik@ft.test", Roles: []string{"owner"}, Human: true}}
}

func ftValid() map[string]any {
	return map[string]any{"kode": "ABC-123", "nama": "Sari", "jenis": "pribadi", "jumlah": 5, "mulai": "2026-03-01"}
}

// issues returns the validation issues of err as "field code" lines, or fails.
func issues(t *testing.T, err error) map[string]Issue {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want a validation error, got %v", err)
	}
	out := map[string]Issue{}
	for _, is := range ve.Errors {
		out[is.Field+" "+is.Code] = is
	}
	return out
}

func TestFieldTypesNormalise(t *testing.T) {
	f := setupFieldTypes(t)
	in := ftValid()
	in["jam_buka"], in["email"], in["situs"] = "8.30", "Sari@Kopi.ID", "kopisenja.id"
	in["profil"] = `<p onclick="alert(1)">Halo <b>semua</b><script>alert(2)</script></p><img src=x onerror=alert(3)>`
	in["catatan"], in["sku"], in["tautan"] = "**tebal** <script>", " SKU-001 ", "https://kopisenja.id/menu?meja=4"
	res, err := f.e.Create(f.ctx, f.staff, "anggota", in)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	want := map[string]any{"jam_buka": "08:30", "email": "Sari@kopi.id", "situs": "https://kopisenja.id", "profil": "<p>Halo <b>semua</b></p>",
		"catatan": "**tebal** <script>", "sku": "SKU-001", "tautan": "https://kopisenja.id/menu?meja=4"}
	for k, v := range want {
		if r[k] != v {
			t.Errorf("%s = %q, want %q", k, r[k], v)
		}
	}
	if _, ok := r["h_identitas"]; ok {
		t.Error("a heading is a value of the record")
	}
	for k, v := range map[string]any{"email": "bukan email", "situs": "javascript:alert(1)", "jam_buka": "25:00", "sku": "kopi ☕"} {
		bad := ftValid()
		bad[k] = v
		_, err := f.e.Create(f.ctx, f.staff, "anggota", bad)
		if _, ok := issues(t, err)[k+" bad_value"]; !ok {
			t.Errorf("%s %q: want bad_value, got %v", k, v, err)
		}
	}
}

func TestFieldChecks(t *testing.T) {
	f := setupFieldTypes(t)
	cases := []struct {
		field string
		value any
		code  string
		msg   string
	}{
		{"kode", "abc-123", "pattern", "Kode seperti ABC-123"},
		{"kode", "ABC-1234", "pattern", "Kode seperti ABC-123"}, // the whole value must match
		{"nama", "S", "min_length", "Nama minimal 2 karakter"},
		{"nama", "Sari Wulandari", "max_length", "Nama maksimal 10 karakter"},
		{"jam_buka", "05:59", "min", "Jam buka minimal 06:00"},
		{"jam_buka", "22:00:01", "max", "Jam buka maksimal 22:00"},
		{"jumlah", 0, "min", "Jumlah minimal 1"},
		{"jumlah", 101, "max", "Jumlah maksimal 100"},
		{"mulai", "2025-12-31", "min", "Mulai minimal 1 Jan 2026"},
		{"pin", "12345", "pattern", "PIN 6 angka"},
	}
	for _, c := range cases {
		in := ftValid()
		in[c.field] = c.value
		_, err := f.e.Create(f.ctx, f.staff, "anggota", in)
		is, ok := issues(t, err)[c.field+" "+c.code]
		if !ok {
			t.Errorf("%s=%v: want %s, got %v", c.field, c.value, c.code, err)
			continue
		}
		if is.Message != c.msg {
			t.Errorf("%s=%v: message %q, want %q", c.field, c.value, is.Message, c.msg)
		}
	}
	// empty text, date and time are not checked; the value itself is fine
	in := ftValid()
	in["nama"], in["mulai"], in["jam_buka"] = "", "", ""
	if _, err := f.e.Create(f.ctx, f.staff, "anggota", in); err != nil {
		t.Fatalf("empty values: %v", err)
	}
	// a child row: its path and its row in the message
	in = ftValid()
	in["baris"] = []any{map[string]any{"barang": "kopi", "qty": 1}, map[string]any{"barang": "teh tarik", "qty": 0}}
	_, err := f.e.Create(f.ctx, f.staff, "anggota", in)
	got := issues(t, err)
	if is := got["baris.1.barang max_length"]; is.Message != "Baris baris 2: Barang maksimal 5 karakter" {
		t.Errorf("row length: %+v (all %v)", is, got)
	}
	if _, ok := got["baris.1.qty min"]; !ok {
		t.Errorf("row min: %v", got)
	}
}

func TestRequiredIf(t *testing.T) {
	f := setupFieldTypes(t)
	in := ftValid()
	in["jenis"] = "usaha"
	_, err := f.e.Create(f.ctx, f.staff, "anggota", in)
	if is := issues(t, err)["npwp required"]; is.Message != "NPWP wajib diisi" {
		t.Fatalf("required_if: %+v", is)
	}
	in["npwp"] = "0123456789012345"
	if _, err := f.e.Create(f.ctx, f.staff, "anggota", in); err != nil {
		t.Fatal(err)
	}
	in = ftValid() // pribadi: not required
	if _, err := f.e.Create(f.ctx, f.staff, "anggota", in); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyIf(t *testing.T) {
	f := setupFieldTypes(t)
	in := ftValid()
	in["limit_kredit"] = 1000000
	in["baris"] = []any{map[string]any{"barang": "kopi", "qty": 1, "harga": 5000}}
	res, err := f.e.Create(f.ctx, f.staff, "anggota", in)
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	row := str(rows(res.Record["baris"])[0]["name"])
	// stored lunas is false: the same save may set lunas and change the limit
	if _, err := f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"lunas": true, "limit_kredit": 2000000}); err != nil {
		t.Fatal(err)
	}
	// now stored lunas is true: a change is refused, the stored value is not a change
	_, err = f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"limit_kredit": 3000000})
	if is := issues(t, err)["limit_kredit read_only"]; is.Message != "Limit kredit tidak bisa diubah saat ini" {
		t.Fatalf("read_only_if: %+v", is)
	}
	if _, err := f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"limit_kredit": 2000000, "nama": "Sari W"}); err != nil {
		t.Fatalf("stored value sent back: %v", err)
	}
	// a child row reads parent.lunas on the stored document
	_, err = f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"baris": []any{map[string]any{"name": row, "barang": "kopi", "qty": 1, "harga": 6000}}})
	if _, ok := issues(t, err)["baris.0.harga read_only"]; !ok {
		t.Fatalf("row read_only_if: %v", err)
	}
	// a kernel write (flows, hooks) is not a client write
	err = f.e.run(f.ctx, f.owner, func(o *op) error {
		_, err := o.update("anggota", name, map[string]any{"limit_kredit": 4000000}, false, false)
		return err
	})
	if err != nil {
		t.Fatalf("kernel write: %v", err)
	}
	got, err := f.e.Get(f.ctx, f.staff, "anggota", name)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := ratOf(got["limit_kredit"]); n == nil || n.String() != "4000000/1" {
		t.Errorf("limit_kredit = %v", got["limit_kredit"])
	}
}

func TestPasswordWriteOnly(t *testing.T) {
	f := setupFieldTypes(t)
	in := ftValid()
	in["pin"] = "246810"
	in["baris"] = []any{map[string]any{"barang": "kopi", "qty": 1, "kunci": "rahasia"}}
	res, err := f.e.Create(f.ctx, f.staff, "anggota", in)
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	if res.Record["pin"] != "" || rows(res.Record["baris"])[0]["kunci"] != "" {
		t.Fatalf("the write's answer carries a password: %v", res.Record)
	}
	one := func(sql string) string {
		t.Helper()
		r, err := f.e.DB.Query(f.ctx, sql, name)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Rows) == 0 {
			return ""
		}
		return str(r.Rows[0][0])
	}
	stored := func() (string, string) {
		return one("select coalesce(pin, '') from r_anggota where org_id = 'ft' and name = $1"),
			one("select coalesce(kunci, '') from r_anggota_baris where org_id = 'ft' and parent = $1")
	}
	pin, kunci := stored()
	if !auth.CheckPassword(pin, "246810") || !auth.CheckPassword(kunci, "rahasia") {
		t.Fatalf("not stored as a hash of the value: %q %q", pin, kunci)
	}
	for _, a := range []Actor{f.staff, f.owner} {
		got, err := f.e.Get(f.ctx, a, "anggota", name)
		if err != nil {
			t.Fatal(err)
		}
		if got["pin"] != "" || rows(got["baris"])[0]["kunci"] != "" {
			t.Errorf("%v reads a password: %v %v", a.Roles, got["pin"], got["baris"])
		}
		list, _, err := f.e.List(f.ctx, a, "anggota", ListOpts{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list {
			if r["pin"] != "" {
				t.Errorf("%v lists a password: %v", a.Roles, r["pin"])
			}
		}
		// a filter cannot test the hash
		if l, _, err := f.e.List(f.ctx, a, "anggota", ListOpts{Filter: "pin != ''"}); err != nil || len(l) != 0 {
			t.Errorf("a filter reads the password: %d %v", len(l), err)
		}
	}
	// "" keeps, a row without the key keeps, null clears
	row := str(rows(res.Record["baris"])[0]["name"])
	if _, err := f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"pin": "", "nama": "Sari W",
		"baris": []any{map[string]any{"name": row, "barang": "kopi", "qty": 2}}}); err != nil {
		t.Fatal(err)
	}
	if p, k := stored(); p != pin || k != kunci {
		t.Fatalf("an empty write changed the hash: %q %q", p, k)
	}
	_, err = f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"pin": "12"})
	if is := issues(t, err)["pin pattern"]; is.Message != "PIN 6 angka" {
		t.Fatalf("the plain text is checked: %+v", is)
	}
	if _, err := f.e.Update(f.ctx, f.staff, "anggota", name, map[string]any{"pin": nil}); err != nil {
		t.Fatal(err)
	}
	if p, _ := stored(); p != "" {
		t.Fatalf("null did not clear: %q", p)
	}
	// history notes the change, never a value
	changes := one("select coalesce(string_agg(changes::text, ' '), '') from rk_record_versions where org_id = 'ft' and model = 'anggota' and name = $1")
	if strings.Contains(changes, "$2a$") || strings.Contains(changes, "246810") {
		t.Errorf("history keeps a password value: %s", changes)
	}
}
