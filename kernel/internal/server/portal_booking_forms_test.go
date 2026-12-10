package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Booking pages beside public web forms (contract 0130 beside 0129 §3, §4): a booking page may ask for consent, which
// the kernel requires before it books and records as a hash, its visitor keys carry the personal mark, and its notify
// roles get kernel.portal.submitted titled "Reservasi masuk".
func TestPortalBookingConsentAndNotify(t *testing.T) {
	f := bookingEnvWith(t, func(dir string) {
		edit := func(rel, old, new string) {
			p := filepath.Join(dir, rel)
			b, err := os.ReadFile(p)
			if err != nil || !strings.Contains(string(b), old) {
				t.Fatalf("%s: %v (no %q)", rel, err, old)
			}
			if err := os.WriteFile(p, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		edit("modules/reservasi/models/kelas_daftar.rk", "{name: hp, type: phone, label: {id: HP}}", "{name: hp, type: phone, label: {id: HP}, personal: true}")
		edit("modules/reservasi/portal/kelas.rk", "daily_max: 50\n", "daily_max: 50\n"+
			"consent: {id: Saya setuju nomor HP saya dipakai untuk pendaftaran kelas ini.}\n") // notify: [kasir] is the fixture's
	})
	kasir := addMember(f.env, "kasir@contoh.test", "kopi-senja", "kasir")
	f.must(201, "POST", "/api/v1/portal/kelas/open", map[string]any{})
	const page = "/p/kopi-senja/kelas"
	d := f.at("10.7.0.1").must(200, "GET", page+"/data", nil).JSON
	if d["consent"] != "Saya setuju nomor HP saya dipakai untuk pendaftaran kelas ini." || get(d, "visitor", "phone", "personal") != true ||
		get(d, "visitor", "name", "personal") != nil {
		t.Fatalf("data = %v", d)
	}
	book := func(addr string, consent any) *resp {
		b := map[string]any{"start": "2026-10-31T07:00:00+07:00", "visitor": map[string]any{"phone": "0857 4000 0001"},
			"form": f.formAt(page, addr, f.base.Add(-3*time.Second))}
		if consent != nil {
			b["consent"] = consent
		}
		return f.at(addr).do("POST", page+"/book", b)
	}
	for _, c := range []any{nil, false} {
		if r := book("10.7.1.1", c); r.Status != 400 || get(r.JSON, "error", "code") != "portal_consent" || get(r.JSON, "error", "key") != "consent" {
			t.Fatalf("consent %v = %d %s", c, r.Status, r.Body)
		}
	}
	if c := f.count("r_kelas_daftar"); c != 0 {
		t.Fatalf("%d bookings written without consent", c)
	}
	r := book("10.7.1.2", true)
	if r.Status != 201 {
		t.Fatalf("book = %d %s", r.Status, r.Body)
	}
	name := fmt.Sprint(r.JSON["name"])
	ctx := context.Background()
	res, err := f.s.DB.Query(ctx, `select data::text from rk_audit where kind = 'portal.open.create'`)
	if err != nil || len(res.Rows) != 1 || !strings.Contains(fmt.Sprint(res.Rows[0][0]), `"consent": "`) ||
		strings.Contains(fmt.Sprint(res.Rows[0][0]), "0857") {
		t.Fatalf("audit = %v %v", res, err)
	}
	n, err := f.s.DB.Query(ctx, `select user_id, title, text, link from rk_notices where kind = 'kernel.portal.submitted'`)
	if err != nil || len(n.Rows) != 1 {
		t.Fatalf("notices = %v %v", n, err)
	}
	if row := n.Rows[0]; row[0] != kasir || row[1] != "Reservasi masuk: Kelas yoga" || row[2] != name+" dari halaman publik" ||
		row[3] != "/app/#/r/kelas_daftar/"+name || strings.Contains(fmt.Sprint(row), "0857") {
		t.Fatalf("notice = %v (kasir %d)", row, kasir)
	}
}

// Booking routes are public: a visitor outside the owner's IP allowlist (0114) lists slots and books while the owner at
// that address cannot open Halaman publik; a booking into a sensitive model writes no access entry (0123); and neither
// the page, its slots nor its book route is in the data API's OpenAPI document (0133).
func TestPortalBookingIPAllowlistAccessOpenAPI(t *testing.T) {
	f := bookingEnvWith(t, func(dir string) {
		p := filepath.Join(dir, "modules/reservasi/models/reservasi.rk")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), "name: reservasi\n", "name: reservasi\nsensitive: true\n", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	f.hdr = http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	f.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"owner": []any{"10.20.0.0/16"}}})
	before := f.scalar(`select count(*) from rk_audit where kind like 'access.%'`)
	f.hdr = nil
	if sl := f.slots("203.0.113.7", "date=2026-10-30&service="+f.potong+"&resource="+f.kursiA); len(sl) == 0 {
		t.Fatal("no slots for a visitor outside the allowlist")
	}
	if r := f.book(bookingPage, "203.0.113.7", nil); r.Status != 201 {
		t.Fatalf("a visitor outside the allowlist books = %d %s", r.Status, r.Body)
	}
	if n := f.scalar(`select count(*) from rk_audit where kind like 'access.%'`); n != before {
		t.Errorf("a booking into a sensitive model wrote access entries: %v -> %v", before, n)
	}
	f.hdr = http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	if r := f.do("GET", "/api/v1/portal", nil); r.Status != 403 || code(r) != "ip_not_allowed" {
		t.Fatalf("the owner's Halaman publik from home = %d %s", r.Status, r.Body)
	}
	f.hdr = http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	doc := f.must(200, "GET", "/api/v1/openapi.json", nil).JSON
	for path := range doc["paths"].(map[string]any) {
		if strings.HasPrefix(path, "/p/") || strings.Contains(path, "portal") || strings.HasSuffix(path, "/slots") || strings.HasSuffix(path, "/book") {
			t.Errorf("a public booking route is in the data API document: %s", path)
		}
	}
}
