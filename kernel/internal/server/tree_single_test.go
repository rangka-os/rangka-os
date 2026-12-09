package server

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Tree and single models over REST (contract 0112 §4, §5).

const kategoriModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: kategori\nlabel: {id: Kategori}\ntitle_field: nama\ntree: {parent: induk, leaf_field: kelompok}\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: induk, type: link, to: kategori, label: {id: Induk}}\n" +
	"  - {name: kelompok, type: check, label: {id: Kelompok}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

const barangModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: barang\nlabel: {id: Barang}\ntitle_field: nama\nfields:\n" +
	"  - {name: nama, type: data, label: {id: Nama}, required: true}\n" +
	"  - {name: kategori, type: link, to: kategori, label: {id: Kategori}}\n" +
	"  - {name: nilai_stok, type: currency, label: {id: Nilai stok}}\n" +
	"rules:\n  - {name: batas, on: save, check: \"settings.pengaturan.batas == 0 || nilai_stok <= settings.pengaturan.batas\", message: {id: Melewati batas}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

const pengaturanModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: pengaturan\nlabel: {id: Pengaturan}\nsingle: true\nfields:\n" +
	"  - {name: nama_toko, type: data, label: {id: Nama toko}, default: \"'Toko'\"}\n" +
	"  - {name: batas, type: currency, label: {id: Batas}, default: \"0\"}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

func treeSingleEnv(t *testing.T) (owner, staff *env) {
	t.Helper()
	return scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for n, c := range map[string]string{"kategori": kategoriModel, "barang": barangModel, "pengaturan": pengaturanModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestTreeOverHTTP(t *testing.T) {
	owner, staff := treeSingleEnv(t)
	mk := func(nama, induk string, group bool) string {
		return owner.must(201, "POST", "/api/v1/r/kategori", map[string]any{"nama": nama, "induk": induk, "kelompok": group}).JSON["name"].(string)
	}
	semua := mk("Semua", "", true)
	minuman := mk("Minuman", semua, true)
	kopi := mk("Kopi", minuman, false)
	roti := mk("Roti", semua, false)
	names := func(e *env, path string) map[string]bool {
		out := map[string]bool{}
		for _, r := range rowsOf(e.must(200, "GET", path, nil)) {
			out[r.(map[string]any)["nama"].(string)] = true
		}
		return out
	}
	if got := names(owner, "/api/v1/r/kategori?descendants_of="+url.QueryEscape(semua)); len(got) != 3 || !got["Kopi"] || !got["Roti"] || !got["Minuman"] {
		t.Fatalf("descendants_of = %v", got)
	}
	if got := names(owner, "/api/v1/r/kategori?ancestors_of="+url.QueryEscape(kopi)); len(got) != 2 || !got["Semua"] || !got["Minuman"] {
		t.Fatalf("ancestors_of = %v", got)
	}
	if got := names(staff, "/api/v1/r/kategori?descendants_of="+url.QueryEscape(minuman)); len(got) != 1 || !got["Kopi"] {
		t.Fatalf("staff descendants_of = %v", got)
	}
	if r := owner.must(400, "GET", "/api/v1/r/barang?descendants_of=x", nil); get(r.JSON, "error", "code") != "not_a_tree" {
		t.Fatalf("not a tree: %s", r.Body)
	}
	if r := owner.must(422, "PATCH", "/api/v1/r/kategori/"+url.PathEscape(semua), map[string]any{"induk": minuman}); get(r.JSON, "errors", 0, "code") != "tree_cycle" {
		t.Fatalf("cycle: %s", r.Body)
	}
	if r := owner.must(422, "POST", "/api/v1/r/barang", map[string]any{"nama": "X", "kategori": minuman}); get(r.JSON, "errors", 0, "code") != "tree_group_posting" {
		t.Fatalf("group posting: %s", r.Body)
	}
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Arabika", "kategori": kopi, "nilai_stok": 100000})
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Tawar", "kategori": roti, "nilai_stok": 30000})
	agg := owner.must(200, "GET", "/api/v1/aggregate/barang?group=kategori&rollup=1&fn=count,sum:nilai_stok", nil).JSON
	groups := agg["groups"].([]any)
	if len(groups) != 4 || get(groups, 0, "label") != "Semua" || get(groups, 0, "values", "sum:nilai_stok") != float64(130000) ||
		get(groups, 1, "label") != "Minuman" || get(groups, 1, "parent") != semua || get(groups, 1, "depth") != float64(1) ||
		get(groups, 2, "label") != "Kopi" || get(groups, 3, "label") != "Roti" {
		t.Fatalf("roll-up = %v", groups)
	}
	sub := owner.must(200, "GET", "/api/v1/aggregate/barang?fn=count&filter="+url.QueryEscape("descendant_of(kategori, '"+minuman+"')"), nil).JSON
	if sub["count"] != float64(1) {
		t.Fatalf("subtree count = %v", sub)
	}
	if r := owner.must(400, "GET", "/api/v1/aggregate/barang?group=nama&rollup=1", nil); get(r.JSON, "error", "code") != "not_a_tree" {
		t.Fatalf("roll-up over a non-tree field: %s", r.Body)
	}
}

func TestSingleOverHTTP(t *testing.T) {
	owner, staff := treeSingleEnv(t)
	r := owner.must(200, "GET", "/api/v1/r/pengaturan", nil).JSON
	if r["_unsaved"] != true || r["name"] != "pengaturan" || r["nama_toko"] != "Toko" {
		t.Fatalf("unsaved = %v", r)
	}
	if r := owner.must(201, "PUT", "/api/v1/r/pengaturan", map[string]any{"batas": 50000}).JSON; r["name"] != "pengaturan" || r["batas"] != float64(50000) {
		t.Fatalf("first put = %v", r)
	}
	if r := owner.must(409, "POST", "/api/v1/r/pengaturan", map[string]any{"nama_toko": "Lagi"}); get(r.JSON, "error", "code") != "single_exists" {
		t.Fatalf("second insert: %s", r.Body)
	}
	if r := owner.must(200, "PUT", "/api/v1/r/pengaturan", map[string]any{"nama_toko": "Toko Senja"}).JSON; r["batas"] != float64(50000) || r["nama_toko"] != "Toko Senja" {
		t.Fatalf("second put = %v", r)
	}
	if r := owner.must(200, "GET", "/api/v1/r/pengaturan", nil).JSON; r["_unsaved"] != nil || r["nama_toko"] != "Toko Senja" {
		t.Fatalf("saved = %v", r)
	}
	owner.must(200, "GET", "/api/v1/r/pengaturan/pengaturan", nil)
	// a rule reads the saved settings
	if r := owner.must(422, "POST", "/api/v1/r/barang", map[string]any{"nama": "Mahal", "nilai_stok": 60000}); get(r.JSON, "errors", 0, "rule") != "batas" {
		t.Fatalf("rule: %s", r.Body)
	}
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Pas", "nilai_stok": 50000})
	// staff read it, and cannot save it
	if r := staff.must(200, "GET", "/api/v1/r/pengaturan", nil).JSON; r["batas"] != float64(50000) {
		t.Fatalf("staff read = %v", r)
	}
	staff.must(403, "PUT", "/api/v1/r/pengaturan", map[string]any{"batas": 1})
	if r := owner.must(400, "PUT", "/api/v1/r/barang", map[string]any{}); get(r.JSON, "error", "code") != "not_single" {
		t.Fatalf("PUT on a list model: %s", r.Body)
	}
}

const kunciModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: kunci_toko\nlabel: {id: Kunci toko}\nsingle: true\nfields:\n" +
	"  - {name: nama_toko, type: data, label: {id: Nama toko}, default: \"'Toko'\"}\n" +
	"  - {name: h_kunci, type: heading, label: {id: Kunci kasir}}\n" +
	"  - {name: pin, type: password, label: {id: PIN manajer}, min_length: 4}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n"

// storedPin is the stored value of kunci_toko.pin, as the database keeps it (the kernel never answers it).
func storedPin(t *testing.T, e *env) any {
	t.Helper()
	m := e.s.Engine.Reg().Model("kunci_toko")
	rec, err := store.Get(context.Background(), e.s.DB, e.s.Engine.Reg(), "kopi-senja", m, "kunci_toko")
	if err != nil {
		t.Fatal(err)
	}
	return rec["pin"]
}

// Contract 0111 on a single model of 0112, and 0113's assignments on it: the settings record keeps a password hashed
// and write-only through GET and PUT /r/<model>, its heading has no value, a client filter reads the password through
// settings as "", and the settings record can be assigned without its hash reaching anyone.
func TestSingleModelPasswordHeadingAndAssignment(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for n, c := range map[string]string{"kunci_toko": kunciModel, "kategori": kategoriModel} {
			if err := os.WriteFile(filepath.Join(apps, "crm", "models", n+".rk"), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
	noHash := func(r *resp, what string) {
		t.Helper()
		if strings.Contains(string(r.Body), "$2a$") {
			t.Fatalf("%s carries the hash: %s", what, r.Body)
		}
	}
	r := owner.must(200, "GET", "/api/v1/r/kunci_toko", nil)
	if _, ok := r.JSON["h_kunci"]; ok || r.JSON["_unsaved"] != true || r.JSON["pin"] != "" || r.JSON["nama_toko"] != "Toko" {
		t.Fatalf("unsaved = %v", r.JSON)
	}
	if bad := owner.must(422, "PUT", "/api/v1/r/kunci_toko", map[string]any{"pin": "12"}); get(errorsOf(bad)["pin"], "code") == nil {
		t.Fatalf("short pin: %s", bad.Body)
	}
	r = owner.must(201, "PUT", "/api/v1/r/kunci_toko", map[string]any{"pin": "1234"})
	noHash(r, "the first save")
	if _, ok := r.JSON["h_kunci"]; ok || r.JSON["pin"] != "" {
		t.Fatalf("first put = %v", r.JSON)
	}
	hash, _ := storedPin(t, owner).(string)
	if !strings.HasPrefix(hash, "$2") {
		t.Fatalf("stored pin = %q, want a bcrypt hash", hash)
	}
	// "" and a missing key keep the hash; null clears it
	owner.must(200, "PUT", "/api/v1/r/kunci_toko", map[string]any{"nama_toko": "Toko Senja"})
	owner.must(200, "PUT", "/api/v1/r/kunci_toko", map[string]any{"pin": ""})
	if got := storedPin(t, owner); got != hash {
		t.Fatalf("pin after saves without it = %v, want the first hash", got)
	}
	noHash(owner.must(200, "GET", "/api/v1/r/kunci_toko", nil), "GET")
	noHash(staff.must(200, "GET", "/api/v1/r/kunci_toko/kunci_toko", nil), "the staff's GET")

	// a client filter reads settings.kunci_toko.pin as "", never the hash
	owner.must(201, "POST", "/api/v1/r/kategori", map[string]any{"nama": "Semua", "kelompok": true})
	if l := owner.must(200, "GET", "/api/v1/r/kategori?filter="+url.QueryEscape("settings.kunci_toko.pin != ''"), nil); len(rowsOf(l)) != 0 {
		t.Fatalf("a filter read the hash: %s", l.Body)
	}
	if l := owner.must(200, "GET", "/api/v1/r/kategori?filter="+url.QueryEscape("settings.kunci_toko.nama_toko == 'Toko Senja'"), nil); len(rowsOf(l)) != 1 {
		t.Fatalf("a filter reads the settings: %s", l.Body)
	}

	// the settings record handed to the staff: Tugas saya and the record's assignments carry no hash
	staffID := userID(t, owner, "staff@example.test")
	a := owner.must(201, "POST", "/api/v1/r/kunci_toko/kunci_toko/assignments", map[string]any{"assignees": []any{staffID}, "note": "ganti PIN"})
	noHash(a, "assign")
	mine := staff.must(200, "GET", "/api/v1/assignments", nil)
	noHash(mine, "Tugas saya")
	if d := mine.JSON["data"].([]any); len(d) != 1 || get(d, 0, "model") != "kunci_toko" || get(d, 0, "record") != "kunci_toko" {
		t.Fatalf("Tugas saya = %s", mine.Body)
	}
	noHash(staff.must(200, "GET", "/api/v1/r/kunci_toko/kunci_toko/assignments", nil), "the record's assignments")

	owner.must(200, "PUT", "/api/v1/r/kunci_toko", map[string]any{"pin": nil})
	if got := storedPin(t, owner); got != nil && got != "" {
		t.Fatalf("pin after null = %v, want cleared", got)
	}
}

// Contract 0112's subtree filters and roll-ups next to 0113's assigned_to=me (both narrow the same list), and 0114's
// IP allowlist over the tree and single routes.
func TestTreeFiltersWithAssignedToAndIPAllowlist(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	owner, staff := treeSingleEnv(t)
	mk := func(nama, induk string, group bool) string {
		return owner.must(201, "POST", "/api/v1/r/kategori", map[string]any{"nama": nama, "induk": induk, "kelompok": group}).JSON["name"].(string)
	}
	semua := mk("Semua", "", true)
	minuman := mk("Minuman", semua, true)
	kopi := mk("Kopi", minuman, false)
	roti := mk("Roti", semua, false)
	arabika := owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Arabika", "kategori": kopi, "nilai_stok": 100000}).JSON["name"].(string)
	owner.must(201, "POST", "/api/v1/r/barang", map[string]any{"nama": "Tawar", "kategori": roti, "nilai_stok": 30000})
	staffID := userID(t, owner, "staff@example.test")
	for _, n := range []string{minuman, kopi} {
		owner.must(201, "POST", "/api/v1/r/kategori/"+url.PathEscape(n)+"/assignments", map[string]any{"assignees": []any{staffID}})
	}
	owner.must(201, "POST", "/api/v1/r/barang/"+url.PathEscape(arabika)+"/assignments", map[string]any{"assignees": []any{staffID}})

	names := func(e *env, path string) map[string]bool {
		t.Helper()
		out := map[string]bool{}
		for _, r := range rowsOf(e.must(200, "GET", path, nil)) {
			out[r.(map[string]any)["nama"].(string)] = true
		}
		return out
	}
	if got := names(staff, "/api/v1/r/kategori?assigned_to=me&descendants_of="+url.QueryEscape(semua)); len(got) != 2 || !got["Minuman"] || !got["Kopi"] {
		t.Fatalf("assigned_to=me&descendants_of = %v", got)
	}
	if got := names(staff, "/api/v1/r/kategori?assigned_to=me&descendants_of="+url.QueryEscape(minuman)); len(got) != 1 || !got["Kopi"] {
		t.Fatalf("assigned_to=me under Minuman = %v", got)
	}
	if got := names(staff, "/api/v1/r/kategori?assigned_to=me&ancestors_of="+url.QueryEscape(kopi)); len(got) != 1 || !got["Minuman"] {
		t.Fatalf("assigned_to=me&ancestors_of = %v", got)
	}
	if got := names(owner, "/api/v1/r/kategori?assigned_to=me&descendants_of="+url.QueryEscape(semua)); len(got) != 0 {
		t.Fatalf("the owner has no tasks: %v", got)
	}
	if agg := staff.must(200, "GET", "/api/v1/aggregate/kategori?fn=count&assigned_to=me&descendants_of="+url.QueryEscape(semua), nil).JSON; agg["count"] != float64(2) {
		t.Fatalf("aggregate = %v", agg)
	}
	roll := staff.must(200, "GET", "/api/v1/aggregate/barang?group=kategori&rollup=1&fn=count,sum:nilai_stok&assigned_to=me", nil).JSON
	if gs := roll["groups"].([]any); get(gs, 0, "label") != "Semua" || get(gs, 0, "values", "sum:nilai_stok") != float64(100000) || get(gs, 0, "count") != nil && get(gs, 0, "count") != float64(1) {
		t.Fatalf("roll-up with assigned_to=me = %v", gs)
	}
	if r := staff.must(400, "GET", "/api/v1/r/kategori?assigned_to=semua&descendants_of="+url.QueryEscape(semua), nil); r.Status != 400 {
		t.Fatalf("assigned_to=semua: %s", r.Body)
	}

	// the staff limited to the office: the tree and settings routes answer 403 ip_not_allowed from elsewhere
	owner.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"outlet_staff": []any{"10.20.0.0/16"}}})
	staff.hdr = http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	staff.must(200, "GET", "/api/v1/r/pengaturan", nil)
	staff.must(200, "GET", "/api/v1/r/kategori?assigned_to=me&descendants_of="+url.QueryEscape(semua), nil)
	staff.hdr = http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	for _, rt := range [][2]string{{"GET", "/api/v1/r/pengaturan"}, {"PUT", "/api/v1/r/pengaturan"}, {"GET", "/api/v1/r/pengaturan/pengaturan"},
		{"GET", "/api/v1/r/kategori?descendants_of=" + url.QueryEscape(semua)}, {"GET", "/api/v1/r/kategori?ancestors_of=" + url.QueryEscape(kopi)},
		{"GET", "/api/v1/aggregate/barang?group=kategori&rollup=1"}, {"GET", "/api/v1/export/r/kategori?descendants_of=" + url.QueryEscape(semua)}} {
		var body any
		if rt[0] == "PUT" {
			body = map[string]any{"batas": 1}
		}
		if r := staff.do(rt[0], rt[1], body); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("%s %s from outside: %d %s", rt[0], rt[1], r.Status, r.Body)
		}
	}
}
