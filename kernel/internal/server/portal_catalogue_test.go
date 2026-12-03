package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Catalogue pages (contract 0109 §3): a visitor sends one order from the open page and gets a receipt link.

var receiptURLRe = regexp.MustCompile(`/p/kopi-senja/katalog/([A-Za-z0-9_-]{43})$`)

func catalogueEnv(t *testing.T) *env {
	t.Helper()
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnv(t)
	e.login()
	e.must(201, "POST", "/api/v1/portal/katalog/open", map[string]any{})
	return e
}

// barang makes one item of the menu and returns its name.
func (e *env) barang(fields map[string]any) string {
	e.t.Helper()
	return e.must(201, "POST", "/api/v1/r/barang", fields).JSON["name"].(string)
}

// formAt is the form token of path's /data made at t, for a visitor on addr.
func (e *env) formAt(path, addr string, at time.Time) string {
	e.t.Helper()
	was := e.s.Engine.Now
	e.s.Engine.Now = func() time.Time { return at }
	defer func() { e.s.Engine.Now = was }()
	return e.at(addr).must(200, "GET", path+"/data", nil).JSON["form"].(string)
}

func (e *env) pesanan() []any {
	e.t.Helper()
	return e.must(200, "GET", "/api/v1/r/pesanan_web", nil).JSON["data"].([]any)
}

func TestPortalCatalogueOrder(t *testing.T) {
	e := catalogueEnv(t)
	long := strings.Repeat("é", 300)
	kopi := e.barang(map[string]any{"nama": "Kopi", "harga": 20000, "grup": "Minum", "keterangan": long})
	teh := e.barang(map[string]any{"nama": "Teh", "harga": 8000})
	roti := e.barang(map[string]any{"nama": "Roti", "harga": 15000, "habis": true})
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base }
	const page = "/p/kopi-senja/katalog"

	d := e.at("10.0.0.1").must(200, "GET", page+"/data", nil).JSON
	desc := map[string]any{}
	for _, x := range d["menu"].([]any) {
		row := x.(map[string]any)
		desc[row["name"].(string)] = row["description"]
		if _, has := row["description"]; !has && row["name"] == kopi {
			t.Fatalf("kopi has no description: %v", row)
		}
		if _, has := row["description"]; has && row["name"] == teh {
			t.Fatalf("teh has a description: %v", row)
		}
	}
	if s, _ := desc[kopi].(string); utf8.RuneCountInString(s) != 280 {
		t.Fatalf("description = %d runes", utf8.RuneCountInString(s))
	}
	if get(d, "fulfilment", "values", 0, "value") != "ambil" || get(d, "fulfilment", "values", 0, "label") != "Ambil sendiri" ||
		get(d, "fulfilment", "values", 1, "value") != "antar" || get(d, "fulfilment", "address", "when") != "antar" ||
		get(d, "fulfilment", "address", "label") != "Alamat" || get(d, "visitor", "phone", "required") != true ||
		get(d, "fields", "estimate") != true || get(d, "fields", "note") != true || get(d, "fields", "line_note") != true ||
		get(d, "limits", "body") != 16384.0 || get(d, "limits", "cancel_seconds") != 120.0 || get(d, "limits", "lines") != 30.0 ||
		get(d, "limits", "text") != 1000.0 || d["form"] == "" || d["currency"] != "IDR" || get(d, "page", "type") != "catalogue" || d["anchor"] != nil {
		t.Fatalf("data = %v", d)
	}

	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	est := e.at("10.0.0.2").must(200, "POST", page+"/estimate", map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 2}},
		"fulfilment": "antar", "address": "Jl. A"}).JSON
	vals := map[string]any{}
	for _, x := range est["estimate"].([]any) {
		vals[get(x, "name").(string)] = get(x, "value")
	}
	if vals["ongkir"] != 10000.0 || vals["total"] != 50000.0 {
		t.Fatalf("estimate = %v", est)
	}

	if r := e.at("10.0.0.3").do("POST", page+"/estimate", map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 1}}, "fulfilment": "kirim"}); r.Status != 400 || get(r.JSON, "error", "code") != "fulfilment_value" {
		t.Fatalf("estimate kirim = %d %s", r.Status, r.Body)
	}
	if r := e.at("10.0.0.4").do("POST", page+"/estimate", map[string]any{"lines": []any{}, "note": strings.Repeat("a", 17<<10)}); r.Status != 413 || get(r.JSON, "error", "code") != "portal_body_too_large" {
		t.Fatalf("estimate big = %d %s", r.Status, r.Body)
	}

	lines := []any{map[string]any{"item": kopi, "qty": 2, "harga": 1, "note": "tanpa gula"}}
	order := func(addr string, b map[string]any) *resp {
		t.Helper()
		body := map[string]any{"lines": lines, "visitor": map[string]any{"name": "Budi", "phone": "0812-3456-7890"},
			"fulfilment": "antar", "address": "Jl. A 1", "form": e.formAt(page, addr, base)}
		for k, v := range b {
			if v == nil {
				delete(body, k)
			} else {
				body[k] = v
			}
		}
		return e.at(addr).do("POST", page+"/order", body)
	}
	r := order("10.0.1.1", map[string]any{"note": "cepat", "harga": 1, "total": 1})
	if r.Status != 201 || len(r.JSON) != 2 || !receiptURLRe.MatchString(fmt.Sprint(r.JSON["url"])) {
		t.Fatalf("order = %d %s", r.Status, r.Body)
	}
	name := r.JSON["name"].(string)
	rec := e.must(200, "GET", "/api/v1/r/pesanan_web/"+name, nil).JSON
	if rec["hp"] != "+6281234567890" || rec["pengiriman"] != "antar" || rec["alamat"] != "Jl. A 1" || rec["catatan"] != "cepat" ||
		rec["nama_pelanggan"] != "Budi" || rec["total"] != 50000.0 || rec["status"] != "baru" ||
		!strings.HasPrefix(fmt.Sprint(rec["created_by"]), "portal:open:pl_") || get(rec, "baris", 0, "catatan") != "tanpa gula" {
		t.Fatalf("record = %v", rec)
	}

	refuse := func(n int, status int, code, key string, b map[string]any) {
		t.Helper()
		r := order(fmt.Sprintf("10.0.2.%d", n), b)
		if r.Status != status || get(r.JSON, "error", "code") != code || (key != "" && get(r.JSON, "error", "key") != key) {
			t.Fatalf("refusal %d = %d %s, want %d %s %s", n, r.Status, r.Body, status, code, key)
		}
	}
	refuse(1, 400, "fulfilment_address", "", map[string]any{"address": nil})
	refuse(2, 400, "fulfilment_value", "", map[string]any{"fulfilment": "kirim"})
	refuse(3, 400, "fulfilment_value", "", map[string]any{"fulfilment": nil})
	refuse(4, 400, "visitor_required", "phone", map[string]any{"visitor": map[string]any{"name": "Budi"}})
	refuse(5, 400, "order_empty", "", map[string]any{"lines": []any{}})
	refuse(6, 400, "order_qty", "", map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 1.5}}})
	refuse(7, 409, "order_item_sold_out", "", map[string]any{"lines": []any{map[string]any{"item": roti, "qty": 1}}})
	refuse(8, 400, "portal_text", "", map[string]any{"address": strings.Repeat("a", 1001)})
	if n := len(e.pesanan()); n != 1 {
		t.Fatalf("records after refusals = %d", n)
	}

	// per phone: three open orders, the fourth refused; another phone still goes through
	phone2 := map[string]any{"name": "Sari", "phone": "0813 1111 2222"}
	for i := 1; i <= 4; i++ {
		r := order(fmt.Sprintf("10.0.3.%d", i), map[string]any{"visitor": phone2, "fulfilment": "ambil", "address": nil})
		if i < 4 && r.Status != 201 {
			t.Fatalf("phone2 order %d = %d %s", i, r.Status, r.Body)
		}
		if i == 4 && (r.Status != 409 || get(r.JSON, "error", "code") != "order_too_many_open") {
			t.Fatalf("phone2 order 4 = %d %s", r.Status, r.Body)
		}
	}
	if r := order("10.0.3.5", map[string]any{"visitor": map[string]any{"name": "Rina", "phone": "+65 9123 4567"}}); r.Status != 201 {
		t.Fatalf("another phone = %d %s", r.Status, r.Body)
	}

	// no per-link bucket: five visitors in one second
	for i := 1; i <= 5; i++ {
		v := map[string]any{"name": "Tamu", "phone": fmt.Sprintf("0857 0000 000%d", i)}
		if r := order(fmt.Sprintf("10.0.4.%d", i), map[string]any{"visitor": v}); r.Status != 201 {
			t.Fatalf("visitor %d = %d %s", i, r.Status, r.Body)
		}
	}
	const made = 1 + 3 + 1 + 5

	// honeypot: the same shape, a token no row holds, nothing written
	hp := order("10.0.5.1", map[string]any{"website": "https://x"})
	m := receiptURLRe.FindStringSubmatch(fmt.Sprint(hp.JSON["url"]))
	if hp.Status != 201 || len(hp.JSON) != 2 || m == nil || !regexp.MustCompile(`^PW-[0-9]{5}$`).MatchString(fmt.Sprint(hp.JSON["name"])) {
		t.Fatalf("honeypot = %d %s", hp.Status, hp.Body)
	}
	if n := len(e.pesanan()); n != made {
		t.Fatalf("records = %d, want %d", n, made)
	}
	e.customer().must(404, "GET", page+"/"+m[1]+"/data", nil)

	// receipts: one per order, only the token's hash, 30 days, made by the open link
	open, err := e.s.DB.Query(context.Background(), `select id from rk_portal_links where kind = 'open' and page = 'katalog'`)
	if err != nil || len(open.Rows) != 1 {
		t.Fatalf("open = %v, %v", open.Rows, err)
	}
	res, err := e.s.DB.Query(context.Background(), `select count(*), count(distinct record), min(model), max(model), min(created_by), max(created_by),
		min(expires_at), max(expires_at), min(length(token_hash)), bool_and(slug is null) from rk_portal_links where kind = 'receipt'`)
	if err != nil {
		t.Fatal(err)
	}
	row := res.Rows[0]
	wantExp := base.Add(3 * time.Second).Add(30 * 24 * time.Hour)
	if row[0] != int64(made) || row[1] != int64(made) || row[2] != "pesanan_web" || row[3] != "pesanan_web" ||
		row[4] != "portal:open:"+fmt.Sprint(open.Rows[0][0]) || row[5] != row[4] ||
		!row[6].(time.Time).Equal(wantExp) || !row[7].(time.Time).Equal(wantExp) || fmt.Sprint(row[8]) != "32" || row[9] != true {
		t.Fatalf("receipts = %v (want %d, expires %v)", row, made, wantExp)
	}
	tok := receiptURLRe.FindStringSubmatch(r.JSON["url"].(string))[1]
	sum := sha256.Sum256([]byte(tok))
	res, err = e.s.DB.Query(context.Background(), `select record from rk_portal_links where kind = 'receipt' and token_hash = $1`, sum[:])
	if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != name {
		t.Fatalf("receipt of %s = %v, %v", name, res.Rows, err)
	}
	if n := auditCount(e, "portal.open.create"); n != made {
		t.Fatalf("portal.open.create = %d, want %d", n, made)
	}
}

func TestPortalCatalogueAnchored(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnv(t)
	e.login()
	blokM := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	other := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Kemang"}).JSON["name"].(string)
	e.must(201, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": blokM})
	kopi := e.barang(map[string]any{"nama": "Kopi", "harga": 20000, "keterangan": "Enak"})
	const page = "/p/kopi-senja/katalog_cabang/@blok-m"
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base }
	d := e.at("10.8.0.1").must(200, "GET", page+"/data", nil).JSON
	if get(d, "anchor", "title") != "Blok M" || d["fulfilment"] != nil || get(d, "fields", "estimate") != false ||
		get(d, "menu", 0, "description") != nil {
		t.Fatalf("data = %v", d)
	}
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	e.at("10.8.0.2").must(404, "POST", page+"/estimate", map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 1}}})
	r := e.at("10.8.0.3").do("POST", page+"/order", map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 1}},
		"visitor": map[string]any{"name": "Budi", "phone": "0812 3456 7890"}, "cabang": other, "form": e.formAt(page, "10.8.0.3", base)})
	if r.Status != 201 || !regexp.MustCompile(`/p/kopi-senja/katalog_cabang/[A-Za-z0-9_-]{43}$`).MatchString(fmt.Sprint(r.JSON["url"])) {
		t.Fatalf("order = %d %s", r.Status, r.Body)
	}
	if rec := e.must(200, "GET", "/api/v1/r/pesanan_web/"+r.JSON["name"].(string), nil).JSON; rec["cabang"] != blokM {
		t.Fatalf("record = %v", rec)
	}
}

func TestPortalCatalogueIdempotentReceipt(t *testing.T) {
	e := catalogueEnv(t)
	kopi := e.barang(map[string]any{"nama": "Kopi", "harga": 20000})
	const page = "/p/kopi-senja/katalog"
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	addr := "10.9.0.1"
	body := map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 1}}, "visitor": map[string]any{"name": "Budi", "phone": "0812 3456 7890"},
		"fulfilment": "ambil", "form": e.formAt(page, addr, base)}
	c := e.at(addr)
	c.hdr.Set("Idempotency-Key", "k-1")
	first := c.must(201, "POST", page+"/order", body).JSON
	again := c.must(201, "POST", page+"/order", body)
	if again.JSON["name"] != first["name"] || again.JSON["url"] == first["url"] || again.Header.Get("Idempotency-Replayed") != "true" ||
		!receiptURLRe.MatchString(fmt.Sprint(again.JSON["url"])) {
		t.Fatalf("resend = %s, first %v", again.Body, first)
	}
	if n := len(e.pesanan()); n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
	// the receipt row now holds the new token's hash: the first URL no longer opens anything
	hashOf := func(url any) []byte {
		s := sha256.Sum256([]byte(receiptURLRe.FindStringSubmatch(fmt.Sprint(url))[1]))
		return s[:]
	}
	count := func(q string, args ...any) int64 {
		t.Helper()
		res, err := e.s.DB.Query(context.Background(), q, args...)
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows[0][0].(int64)
	}
	if n := count(`select count(*) from rk_portal_links where kind = 'receipt' and token_hash = $1 and record = $2`, hashOf(again.JSON["url"]), first["name"]); n != 1 {
		t.Fatalf("receipt with the new token = %d", n)
	}
	if n := count(`select count(*) from rk_portal_links where kind = 'receipt'`); n != 1 {
		t.Fatalf("receipt rows = %d, want 1", n)
	}
	e.customer().must(404, "GET", page+"/"+receiptURLRe.FindStringSubmatch(fmt.Sprint(first["url"]))[1]+"/data", nil)
	if n := count(`select count(*) from rk_idempotency where response::text like '%/p/%'`); n != 0 {
		t.Fatalf("idempotency rows with a URL = %d", n)
	}

	// a claim that committed but never stored its answer: the resend answers the order with a working receipt
	c.hdr.Set("Idempotency-Key", "k-stale")
	body["form"] = e.formAt(page, addr, base)
	stale := c.must(201, "POST", page+"/order", body).JSON
	if _, err := e.s.DB.Query(context.Background(), `update rk_idempotency set state = 'committed', status = 0, response = 'null', created_at = now() - interval '10 minutes' where key = 'k-stale'`); err != nil {
		t.Fatal(err)
	}
	re := c.must(201, "POST", page+"/order", body)
	if re.JSON["name"] != stale["name"] || re.JSON["url"] == stale["url"] || re.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("stale replay = %s, first %v", re.Body, stale)
	}
	if n := count(`select count(*) from rk_portal_links where kind = 'receipt' and record = $1 and token_hash = $2`, stale["name"], hashOf(re.JSON["url"])); n != 1 {
		t.Fatalf("stale receipt = %d", n)
	}
	// a stale claim whose receipt was never made: the replay makes it
	c.hdr.Set("Idempotency-Key", "k-lost")
	body["form"] = e.formAt(page, addr, base)
	lost := c.must(201, "POST", page+"/order", body).JSON
	if _, err := e.s.DB.Query(context.Background(), `delete from rk_portal_links where kind = 'receipt' and record = $1`, lost["name"]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DB.Query(context.Background(), `update rk_idempotency set state = 'committed', status = 0, response = 'null', created_at = now() - interval '10 minutes' where key = 'k-lost'`); err != nil {
		t.Fatal(err)
	}
	re = c.must(201, "POST", page+"/order", body)
	if re.JSON["name"] != lost["name"] || count(`select count(*) from rk_portal_links where kind = 'receipt' and record = $1 and token_hash = $2`, lost["name"], hashOf(re.JSON["url"])) != 1 {
		t.Fatalf("lost receipt replay = %s", re.Body)
	}
	if n := len(e.pesanan()); n != 3 {
		t.Fatalf("records = %d, want 3", n)
	}

	// a honeypot resend answers a fresh fake, never a real receipt
	c.hdr.Set("Idempotency-Key", "k-hp")
	body["website"] = "x"
	hp1 := c.must(201, "POST", page+"/order", body).JSON
	hp2 := c.must(201, "POST", page+"/order", body).JSON
	if hp1["name"] != hp2["name"] || hp1["url"] == hp2["url"] || count(`select count(*) from rk_portal_links where kind = 'receipt' and token_hash = $1`, hashOf(hp2["url"])) != 0 {
		t.Fatalf("honeypot resend = %v, first %v", hp2, hp1)
	}
	if n := count(`select count(*) from rk_idempotency where response::text like '%/p/%'`); n != 0 {
		t.Fatalf("idempotency rows with a URL = %d", n)
	}
}
