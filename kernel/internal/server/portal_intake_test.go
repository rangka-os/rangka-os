package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Intake pages (contract 0109 §4): a visitor's message becomes one draft record of the page's model.

func intakeEnv(t *testing.T) *env {
	t.Helper()
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnv(t)
	e.login()
	e.must(201, "POST", "/api/v1/portal/kontak/open", map[string]any{})
	return e
}

// at is a visitor on its own address.
func (e *env) at(addr string) *env {
	c := e.customer()
	c.hdr = http.Header{"X-Forwarded-For": {addr}}
	return c
}

func (e *env) kontakForm(addr string) string {
	e.t.Helper()
	return e.at(addr).must(200, "GET", "/p/kopi-senja/kontak/data", nil).JSON["form"].(string)
}

func (e *env) prospek() []any {
	e.t.Helper()
	return e.must(200, "GET", "/api/v1/r/prospek", nil).JSON["data"].([]any)
}

func TestPortalIntake(t *testing.T) {
	e := intakeEnv(t)
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base }

	d := e.at("10.0.1.1").must(200, "GET", "/p/kopi-senja/kontak/data", nil).JSON
	f0 := get(d, "fields", 0)
	if get(f0, "name") != "subjek" || get(f0, "required") != true || len(get(f0, "options").([]any)) != 3 ||
		get(d, "visitor", "name", "required") != true || d["form"] == "" || get(d, "page", "type") != "intake" ||
		get(d, "limits", "text") != 1000.0 || get(d, "limits", "body") != 8192.0 {
		t.Fatalf("data = %v", d)
	}
	if get(d, "intro") != "Tulis pesan Anda." || get(d, "prefill", 0) != "subjek" {
		t.Fatalf("data = %v", d)
	}

	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	submit := func(addr string, form string, visitor, fields map[string]any, extra map[string]any) *resp {
		b := map[string]any{"visitor": visitor, "fields": fields, "form": form}
		for k, v := range extra {
			b[k] = v
		}
		return e.at(addr).do("POST", "/p/kopi-senja/kontak/submit", b)
	}
	// the extra field is ignored, not refused
	r := submit("10.0.2.1", e.kontakFormAt("10.0.2.1", base), map[string]any{"name": "Budi", "phone": "0812 3456 7890"},
		map[string]any{"subjek": "harga", "pesan": "Halo\nharga?", "nama_internal": "RAHASIA"}, nil)
	if r.Status != 201 || r.JSON["thanks"] != "Terima kasih, kami hubungi Anda." || len(r.JSON) != 1 {
		t.Fatalf("submit = %d %s", r.Status, r.Body)
	}
	list := e.prospek()
	if len(list) != 1 {
		t.Fatalf("records = %v", list)
	}
	rec := list[0].(map[string]any)
	if rec["hp"] != "+6281234567890" || rec["pesan"] != "Halo\nharga?" || rec["nama"] != "Budi" || (rec["docstatus"] != nil && rec["docstatus"] != 0.0) ||
		!strings.HasPrefix(fmt.Sprint(rec["created_by"]), "portal:open:pl_") || rec["nama_internal"] != nil {
		t.Fatalf("record = %v", rec)
	}

	refuse := func(n int, status int, code, key string, visitor, fields map[string]any) {
		t.Helper()
		addr := fmt.Sprintf("10.0.3.%d", n)
		r := submit(addr, e.kontakFormAt(addr, base), visitor, fields, nil)
		if r.Status != status || get(r.JSON, "error", "code") != code || (key != "" && get(r.JSON, "error", "key") != key) {
			t.Fatalf("refusal %d = %d %s, want %d %s %s", n, r.Status, r.Body, status, code, key)
		}
	}
	ok := map[string]any{"name": "Budi"}
	refuse(1, 400, "portal_field_value", "subjek", ok, map[string]any{"subjek": "x", "pesan": "a"})
	refuse(2, 400, "portal_required", "pesan", ok, map[string]any{"subjek": "harga", "pesan": ""})
	refuse(3, 400, "portal_text", "pesan", ok, map[string]any{"subjek": "harga", "pesan": strings.Repeat("é", 1001)})
	refuse(4, 400, "visitor_name", "name", map[string]any{"name": "B"}, map[string]any{"subjek": "harga", "pesan": "a"})
	refuse(5, 400, "portal_field_value", "anggaran", ok, map[string]any{"subjek": "harga", "pesan": "a", "anggaran": "banyak"})
	refuse(6, 400, "portal_field_value", "jadwal", ok, map[string]any{"subjek": "harga", "pesan": "a", "jadwal": "besok"})

	// form token: missing, and the same token one second after it was made
	fields := map[string]any{"subjek": "harga", "pesan": "a"}
	if r := e.at("10.0.4.1").do("POST", "/p/kopi-senja/kontak/submit", map[string]any{"visitor": ok, "fields": fields}); r.Status != 400 || get(r.JSON, "error", "code") != "portal_form_stale" {
		t.Fatalf("no form = %d %s", r.Status, r.Body)
	}
	tok := e.kontakFormAt("10.0.4.2", base.Add(2*time.Second))
	if r := submit("10.0.4.2", tok, ok, fields, nil); r.Status != 400 || get(r.JSON, "error", "code") != "portal_form_stale" {
		t.Fatalf("young form = %d %s", r.Status, r.Body)
	}

	// honeypot: the same 201, nothing written
	hp := submit("10.0.5.1", e.kontakFormAt("10.0.5.1", base), ok, fields, map[string]any{"website": "x"})
	if hp.Status != 201 || hp.JSON["thanks"] != "Terima kasih, kami hubungi Anda." || len(hp.JSON) != 1 {
		t.Fatalf("honeypot = %d %s", hp.Status, hp.Body)
	}
	if n := len(e.prospek()); n != 1 {
		t.Fatalf("records after honeypot = %d, want 1", n)
	}
	if n := auditCount(e, "portal.open.create"); n != 1 {
		t.Fatalf("portal.open.create = %d, want 1 (honeypot writes none)", n)
	}

	// audit: the address as a hash, never a phone
	res, err := e.s.DB.Query(context.Background(), `select data::text, summary, target from rk_audit where kind = 'portal.open.create'`)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("audit = %v, %v", res.Rows, err)
	}
	row := fmt.Sprint(res.Rows[0]...)
	if strings.Contains(row, "0812") || strings.Contains(row, "+62812") || strings.Contains(row, "10.0.2.1") ||
		!regexp.MustCompile(`"addr": ?"[0-9a-f]{16}"`).MatchString(fmt.Sprint(res.Rows[0][0])) {
		t.Fatalf("audit row = %s", row)
	}
}

// kontakFormAt is a form token made at t, for a visitor on addr.
func (e *env) kontakFormAt(addr string, at time.Time) string {
	e.t.Helper()
	was := e.s.Engine.Now
	e.s.Engine.Now = func() time.Time { return at }
	defer func() { e.s.Engine.Now = was }()
	return e.kontakForm(addr)
}

func TestPortalIntakeDailyMax(t *testing.T) {
	e := intakeEnv(t)
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	for i := 1; i <= 4; i++ {
		addr := fmt.Sprintf("10.1.0.%d", i)
		r := e.at(addr).do("POST", "/p/kopi-senja/kontak/submit", map[string]any{"visitor": map[string]any{"name": "Budi"},
			"fields": map[string]any{"subjek": "harga", "pesan": "a"}, "form": e.kontakFormAt(addr, base)})
		if i < 4 && r.Status != 201 {
			t.Fatalf("submit %d = %d %s", i, r.Status, r.Body)
		}
		if i == 4 && (r.Status != 429 || get(r.JSON, "error", "code") != "portal_daily_max" ||
			get(r.JSON, "error", "message") != "Halaman ini sedang ramai, coba lagi besok atau hubungi kami") {
			t.Fatalf("submit 4 = %d %s", r.Status, r.Body)
		}
	}
	if n := len(e.prospek()); n != 3 {
		t.Fatalf("records = %d, want 3", n)
	}
}

func TestPortalOpenCreateBucket(t *testing.T) {
	e := intakeEnv(t)
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	form := e.kontakFormAt("10.2.0.1", base)
	call := func(addr string, extra map[string]any) *resp {
		b := map[string]any{"visitor": map[string]any{"name": "Budi"}, "fields": map[string]any{"subjek": "harga", "pesan": "a"}, "form": form}
		for k, v := range extra {
			b[k] = v
		}
		return e.at(addr).do("POST", "/p/kopi-senja/kontak/submit", b)
	}
	// honeypots spend tokens of the address without touching the day's count
	for i := 1; i <= 5; i++ {
		if r := call("10.2.0.1", map[string]any{"website": "x"}); r.Status != 201 {
			t.Fatalf("honeypot %d = %d %s", i, r.Status, r.Body)
		}
	}
	r := call("10.2.0.1", map[string]any{"website": "x"})
	if r.Status != 429 || get(r.JSON, "error", "code") != "rate_limited" {
		t.Fatalf("6th = %d %s", r.Status, r.Body)
	}
	if n, _ := time.ParseDuration(r.Header.Get("Retry-After") + "s"); n < time.Second {
		t.Fatalf("Retry-After = %q", r.Header.Get("Retry-After"))
	}
	if r := call("10.2.0.2", nil); r.Status != 201 {
		t.Fatalf("another address = %d %s", r.Status, r.Body)
	}
}

func TestPortalIntakeBody(t *testing.T) {
	e := intakeEnv(t)
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	big := map[string]any{"visitor": map[string]any{"name": "Budi"}, "fields": map[string]any{"subjek": "harga", "pesan": strings.Repeat("a", 9<<10)}}
	if r := e.at("10.3.0.1").do("POST", "/p/kopi-senja/kontak/submit", big); r.Status != 413 || get(r.JSON, "error", "code") != "portal_body_too_large" {
		t.Fatalf("big = %d %s", r.Status, r.Body)
	}

	addr := "10.3.0.2"
	body := map[string]any{"visitor": map[string]any{"name": "Budi"}, "fields": map[string]any{"subjek": "harga", "pesan": "a"}, "form": e.kontakFormAt(addr, base)}
	c := e.at(addr)
	c.hdr.Set("Idempotency-Key", "k-1")
	first := c.must(201, "POST", "/p/kopi-senja/kontak/submit", body)
	again := c.must(201, "POST", "/p/kopi-senja/kontak/submit", body)
	if string(first.Body) != string(again.Body) || again.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("resend = %s, first %s", again.Body, first.Body)
	}
	if n := len(e.prospek()); n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
	// a resend after the page refetched its form token is the same write: the form token is not part of it
	was := body["form"]
	body["form"] = e.kontakFormAt(addr, base.Add(time.Second))
	if body["form"] == was {
		t.Fatal("form token did not change")
	}
	refreshed := c.must(201, "POST", "/p/kopi-senja/kontak/submit", body)
	if string(refreshed.Body) != string(first.Body) || refreshed.Header.Get("Idempotency-Replayed") != "true" || len(e.prospek()) != 1 {
		t.Fatalf("resend with a new form token = %s", refreshed.Body)
	}
	// the claim is kept under a hash of the address, never the address
	res, err := e.s.DB.Query(context.Background(), `select actor from rk_idempotency where key = 'k-1'`)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("idempotency rows = %v, %v", res.Rows, err)
	}
	if actor := fmt.Sprint(res.Rows[0][0]); strings.Contains(actor, addr) || !regexp.MustCompile(`^portal:open:pl_[^|]+\|[0-9a-f]{16}$`).MatchString(actor) {
		t.Fatalf("idempotency actor = %q", actor)
	}
	// another body under the key is refused
	body["fields"] = map[string]any{"subjek": "harga", "pesan": "b"}
	c.must(409, "POST", "/p/kopi-senja/kontak/submit", body)
}

func TestPortalIntakeRefusedAndReplay(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnvWith(t, func(dir string) {
		p := dir + "/modules/jual/models/prospek.rk"
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		rule := "rules:\n  - name: hubungi\n    on: save\n    check: hp != '' || email != ''\n    message: {id: Isi nomor telepon atau email supaya kami bisa menghubungi.}\n"
		if err := os.WriteFile(p, append(b, []byte(rule)...), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	e.must(201, "POST", "/api/v1/portal/kontak/open", map[string]any{})
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	fields := map[string]any{"subjek": "harga", "pesan": "a"}
	r := e.at("10.6.0.1").do("POST", "/p/kopi-senja/kontak/submit", map[string]any{"visitor": map[string]any{"name": "Budi"}, "fields": fields, "form": e.kontakFormAt("10.6.0.1", base)})
	if r.Status != 409 || get(r.JSON, "error", "code") != "intake_refused" || get(r.JSON, "error", "message") != "Isi nomor telepon atau email supaya kami bisa menghubungi." {
		t.Fatalf("refused = %d %s", r.Status, r.Body)
	}

	// a claim that committed but never stored its answer: the resend finds this visitor's record and thanks again
	addr := "10.6.0.2"
	body := map[string]any{"visitor": map[string]any{"name": "Budi", "phone": "0812 3456 7890"}, "fields": fields, "form": e.kontakFormAt(addr, base)}
	c := e.at(addr)
	c.hdr.Set("Idempotency-Key", "k-stale")
	c.must(201, "POST", "/p/kopi-senja/kontak/submit", body)
	if _, err := e.s.DB.Query(context.Background(), `update rk_idempotency set state = 'committed', status = 0, response = 'null', created_at = now() - interval '10 minutes' where key = 'k-stale'`); err != nil {
		t.Fatal(err)
	}
	again := c.must(201, "POST", "/p/kopi-senja/kontak/submit", body)
	if again.JSON["thanks"] == nil || again.Header.Get("Idempotency-Replayed") != "true" || len(e.prospek()) != 1 {
		t.Fatalf("stale replay = %s", again.Body)
	}
}

func TestPortalIntakeAnchoredAndCheck(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnvWith(t, func(dir string) {
		p := dir + "/modules/jual/models/prospek.rk"
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		b = []byte(strings.Replace(string(b), "fields:\n", "fields:\n  - {name: cabang, type: link, to: cabang, label: {id: Cabang}}\n  - {name: setuju, type: check, label: {id: Setuju}}\n", 1))
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		portal := "type: intake\nmodel: prospek\nlabel: {id: Kontak cabang}\nanchor: {model: cabang, field: cabang, title: nama}\nvisitor:\n  name: {field: nama, required: true}\nfields:\n  - {field: pesan, required: true}\n  - {field: setuju, required: true}\nthanks: {id: Terima kasih.}\n"
		if err := os.WriteFile(dir+"/modules/jual/portal/kontak_cabang.rk", []byte(portal), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	blokM := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	other := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Kemang"}).JSON["name"].(string)
	e.must(201, "POST", "/api/v1/portal/kontak_cabang/open", map[string]any{"record": blokM})
	base := fixedNow()
	d := e.at("10.7.0.1").must(200, "GET", "/p/kopi-senja/kontak_cabang/@blok-m/data", nil).JSON
	if get(d, "anchor", "title") != "Blok M" {
		t.Fatalf("data = %v", d)
	}
	form := func(addr string) string {
		was := e.s.Engine.Now
		e.s.Engine.Now = func() time.Time { return base }
		defer func() { e.s.Engine.Now = was }()
		return e.at(addr).must(200, "GET", "/p/kopi-senja/kontak_cabang/@blok-m/data", nil).JSON["form"].(string)
	}
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	send := func(addr string, fields map[string]any) *resp {
		return e.at(addr).do("POST", "/p/kopi-senja/kontak_cabang/@blok-m/submit", map[string]any{
			"visitor": map[string]any{"name": "Budi", "cabang": other}, "cabang": other, "fields": fields, "form": form(addr)})
	}
	for i, setuju := range []any{false, nil} {
		r := send(fmt.Sprintf("10.7.1.%d", i), map[string]any{"pesan": "a", "setuju": setuju})
		if r.Status != 400 || get(r.JSON, "error", "code") != "portal_required" || get(r.JSON, "error", "key") != "setuju" {
			t.Fatalf("setuju %v = %d %s", setuju, r.Status, r.Body)
		}
	}
	if r := send("10.7.1.5", map[string]any{"pesan": "a", "setuju": "ya"}); r.Status != 400 || get(r.JSON, "error", "code") != "portal_field_value" {
		t.Fatalf("setuju text = %d %s", r.Status, r.Body)
	}
	if r := send("10.7.1.6", map[string]any{"pesan": "a", "setuju": true, "cabang": other}); r.Status != 201 {
		t.Fatalf("submit = %d %s", r.Status, r.Body)
	}
	list := e.prospek()
	if len(list) != 1 || get(list[0], "cabang") != blokM || get(list[0], "setuju") != true {
		t.Fatalf("records = %v", list)
	}
}

// npwp and colour are text a visitor types; a duration is a number (contract 0109 §4).
func TestPortalIntakeTextAndDurationTypes(t *testing.T) {
	e := intakeEnv(t)
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	send := func(addr string, fields map[string]any) *resp {
		return e.at(addr).do("POST", "/p/kopi-senja/kontak/submit", map[string]any{
			"visitor": map[string]any{"name": "Budi"}, "fields": fields, "form": e.kontakFormAt(addr, base)})
	}
	if r := send("10.8.0.1", map[string]any{"subjek": "harga", "pesan": "a", "lama": "lama sekali"}); r.Status != 400 ||
		get(r.JSON, "error", "code") != "portal_field_value" || get(r.JSON, "error", "key") != "lama" {
		t.Fatalf("duration text = %d %s", r.Status, r.Body)
	}
	if r := send("10.8.0.2", map[string]any{"subjek": "harga", "pesan": "a", "npwp": 123}); r.Status != 400 ||
		get(r.JSON, "error", "code") != "portal_field_value" || get(r.JSON, "error", "key") != "npwp" {
		t.Fatalf("npwp number = %d %s", r.Status, r.Body)
	}
	r := send("10.8.0.3", map[string]any{"subjek": "harga", "pesan": "a", "npwp": " 01.234.567.8-901.000 ", "warna": "#aabbcc", "lama": 90.0})
	if r.Status != 201 {
		t.Fatalf("submit = %d %s", r.Status, r.Body)
	}
	list := e.prospek()
	if len(list) != 1 {
		t.Fatalf("records = %v", list)
	}
	rec := list[0].(map[string]any)
	if rec["npwp"] != "01.234.567.8-901.000" || rec["warna"] != "#aabbcc" || fmt.Sprint(rec["lama"]) != "90" {
		t.Fatalf("record = %v", rec)
	}
}
