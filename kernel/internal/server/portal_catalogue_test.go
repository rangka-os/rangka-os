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
	if sh := e.customer().must(200, "GET", "/p/kopi-senja/katalog/"+tok, nil); sh.Header.Get("X-Robots-Tag") != "noindex, nofollow" ||
		strings.Contains(string(sh.Body), "og:") || strings.Contains(string(sh.Body), "index, follow") {
		t.Fatalf("receipt shell must stay noindex: %v", sh.Header)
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
	// the claim is kept under a hash of the address, never the address
	if n := count(`select count(*) from rk_idempotency where key = 'k-1' and actor ~ '^portal:open:pl_[^|]+[|][0-9a-f]{16}$' and strpos(actor, $1) = 0`, addr); n != 1 {
		t.Fatalf("idempotency actor with a hashed address = %d, want 1", n)
	}
	// a resend after the page refetched its form token is the same order, not idempotency_conflict
	body["form"] = e.formAt(page, addr, base.Add(time.Second))
	if r := c.must(201, "POST", page+"/order", body); r.JSON["name"] != first["name"] || r.Header.Get("Idempotency-Replayed") != "true" {
		t.Fatalf("resend with a new form token = %s", r.Body)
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

// catalogueOrder sends one order of item on page (a catalogue address) for a visitor on addr and returns the order's
// name and its receipt's path.
func (e *env) catalogueOrder(page, addr, phone, item string, extra map[string]any) (name, receipt string) {
	e.t.Helper()
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base.Add(3 * time.Second) }
	body := map[string]any{"lines": []any{map[string]any{"item": item, "qty": 2}}, "visitor": map[string]any{"name": "Budi", "phone": phone},
		"form": e.formAt(page, addr, base)}
	for k, v := range extra {
		body[k] = v
	}
	r := e.at(addr).must(201, "POST", page+"/order", body).JSON
	url := fmt.Sprint(r["url"])
	i := strings.Index(url, "/p/")
	if i < 0 {
		e.t.Fatalf("receipt url = %q", url)
	}
	return r["name"].(string), url[i:]
}

// pesananMadeAt sets an order's created_at: the database stamps it with its own clock, the cancel window reads the
// engine's (fixed in these tests).
func (e *env) pesananMadeAt(order string, at time.Time) {
	e.t.Helper()
	if _, err := e.s.DB.Exec(context.Background(), `update r_pesanan_web set created_at = $2 where name = $1`, order, at); err != nil {
		e.t.Fatal(err)
	}
}

func TestPortalReceipt(t *testing.T) {
	e := catalogueEnv(t)
	kopi := e.barang(map[string]any{"nama": "Kopi", "harga": 20000})
	const page = "/p/kopi-senja/katalog"
	name, rp := e.catalogueOrder(page, "10.10.0.1", "0812 3456 7890", kopi,
		map[string]any{"fulfilment": "antar", "address": "Jl. Rahasia 9", "visitor": map[string]any{"name": "Budi", "phone": "0812 3456 7890", "email": "budi@contoh.id"}})
	if !receiptURLRe.MatchString(rp) {
		t.Fatalf("receipt path = %q", rp)
	}
	madeAt := e.pesananMadeAt
	madeAt(name, fixedNow().Add(3*time.Second))
	c := e.at("10.10.1.1")
	d := c.must(200, "GET", rp+"/data", nil)
	rc := d.JSON["receipt"].(map[string]any)
	if rc["name"] != name || rc["status"] != "baru" || rc["label"] != "Baru" || rc["can_cancel"] != true || rc["open"] != true ||
		get(rc, "lines", 0, "title") != "Kopi" || get(rc, "lines", 0, "qty") != 2.0 ||
		get(d.JSON, "page", "type") != "catalogue" || get(d.JSON, "page", "name") != "katalog" || d.JSON["currency"] != "IDR" ||
		d.JSON["anchor"] != nil || d.JSON["expires_at"] != fixedNow().Add(3*time.Second).Add(30*24*time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("receipt = %s", d.Body)
	}
	fields := rc["fields"].([]any)
	if len(fields) != 2 || get(fields, 0, "name") != "pengiriman" || get(fields, 0, "value") != "Diantar" ||
		get(fields, 1, "name") != "total" || get(fields, 1, "value") != 50000.0 {
		t.Fatalf("fields = %v", fields)
	}
	// only the declared fields: never the visitor's contact or address, nor the page's menu or form token
	for _, k := range []string{"hp", "email", "alamat", "guest", "catatan"} {
		if _, has := rc[k]; has {
			t.Fatalf("receipt has %q: %s", k, d.Body)
		}
	}
	for _, k := range []string{"menu", "form", "visitor", "fulfilment", "options"} {
		if _, has := d.JSON[k]; has {
			t.Fatalf("data has %q: %s", k, d.Body)
		}
	}
	for _, s := range []string{"Jl. Rahasia", "budi@contoh.id", "6281234567890"} {
		if strings.Contains(string(d.Body), s) {
			t.Fatalf("receipt shows %q: %s", s, d.Body)
		}
	}

	// C12: a receipt token opens /data and /cancel only; every create, estimate, request and print route answers 404
	before := len(e.pesanan())
	form := e.formAt(page, "10.10.2.1", fixedNow())
	orderBody := map[string]any{"lines": []any{map[string]any{"item": kopi, "qty": 1}}, "visitor": map[string]any{"name": "Budi", "phone": "0812 9999 0000"},
		"fulfilment": "ambil", "form": form}
	for i, rt := range []struct{ method, path string }{
		{"POST", rp + "/order"},
		{"POST", rp + "/estimate"},
		{"POST", rp + "/submit"},
		{"POST", rp + "/request"},
		{"POST", rp + "/order/" + name + "/cancel"},
		{"GET", rp + "/print"},
	} {
		var body any
		if rt.method == "POST" {
			body = orderBody
		}
		r := e.at(fmt.Sprintf("10.10.2.%d", i+1)).do(rt.method, rt.path, body)
		if r.Status != 404 || get(r.JSON, "error", "code") != "portal_link_unknown" {
			t.Fatalf("%s %s = %d %s", rt.method, rt.path, r.Status, r.Body)
		}
	}
	if n := len(e.pesanan()); n != before {
		t.Fatalf("records after receipt-token routes = %d, want %d", n, before)
	}
	if rec := e.must(200, "GET", "/api/v1/r/pesanan_web/"+name, nil).JSON; rec["status"] != "baru" {
		t.Fatalf("record after receipt-token routes = %v", rec)
	}

	// cancel: once, then refused
	cn := c.must(200, "POST", rp+"/cancel", nil).JSON
	if get(cn, "order", "status") != "batal" || get(cn, "order", "can_cancel") != false || get(cn, "order", "name") != name {
		t.Fatalf("cancel = %v", cn)
	}
	if rec := e.must(200, "GET", "/api/v1/r/pesanan_web/"+name, nil).JSON; rec["status"] != "batal" {
		t.Fatalf("record = %v", rec)
	}
	if r := c.do("POST", rp+"/cancel", nil); r.Status != 409 || get(r.JSON, "error", "code") != "order_not_cancellable" {
		t.Fatalf("cancel again = %d %s", r.Status, r.Body)
	}
	tok := receiptURLRe.FindStringSubmatch(rp)[1]
	sum := sha256.Sum256([]byte(tok))
	res, err := e.s.DB.Query(context.Background(), `select id from rk_portal_links where kind = 'receipt' and token_hash = $1`, sum[:])
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("receipt row = %v, %v", res, err)
	}
	rid := fmt.Sprint(res.Rows[0][0])
	res, err = e.s.DB.Query(context.Background(), `select actor, target from rk_audit where kind = 'portal.order.cancel'`)
	if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != "portal:"+rid || res.Rows[0][1] != "pesanan_web/"+name {
		t.Fatalf("cancel audit = %v, %v", res, err)
	}
	if d := c.must(200, "GET", rp+"/data", nil).JSON; get(d, "receipt", "status") != "batal" || get(d, "receipt", "cancelled") != true {
		t.Fatalf("receipt after cancel = %v", d)
	}

	// another order, made 3 minutes ago: too late to cancel
	late, lp := e.catalogueOrder(page, "10.10.3.1", "0813 1111 2222", kopi, map[string]any{"fulfilment": "ambil"})
	madeAt(late, fixedNow().Add(3*time.Second).Add(-3*time.Minute))
	if d := c.must(200, "GET", lp+"/data", nil).JSON; get(d, "receipt", "can_cancel") != false || get(d, "receipt", "name") != late {
		t.Fatalf("late receipt = %v", d)
	}
	if r := c.do("POST", lp+"/cancel", nil); r.Status != 409 || get(r.JSON, "error", "code") != "order_not_cancellable" {
		t.Fatalf("late cancel = %d %s", r.Status, r.Body)
	}
	// one receipt never reaches another order: the late receipt shows the late order only
	if d := c.must(200, "GET", lp+"/data", nil); strings.Contains(string(d.Body), name) {
		t.Fatalf("late receipt names %s: %s", name, d.Body)
	}

	// closing the shop's open link keeps receipts
	openID, err := e.s.DB.Query(context.Background(), `select id from rk_portal_links where kind = 'open' and page = 'katalog'`)
	if err != nil || len(openID.Rows) != 1 {
		t.Fatalf("open link = %v, %v", openID, err)
	}
	e.must(200, "POST", "/api/v1/portal/katalog/open/close", map[string]any{"id": fmt.Sprint(openID.Rows[0][0])})
	e.customer().must(410, "GET", page+"/data", nil)
	c.must(200, "GET", rp+"/data", nil)

	// members list and revoke the receipts of one order
	l := e.must(200, "GET", "/api/v1/portal/katalog/links?record="+name, nil).JSON["data"].([]any)
	if len(l) != 1 || get(l, 0, "kind") != "receipt" || get(l, 0, "id") != rid {
		t.Fatalf("links = %v", l)
	}
	if rv := e.must(200, "POST", "/api/v1/portal/katalog/links/revoke", map[string]any{"record": name}).JSON; rv["revoked"] != 1.0 {
		t.Fatalf("revoke = %v", rv)
	}
	if r := c.do("GET", rp+"/data", nil); r.Status != 410 || get(r.JSON, "error", "code") != "portal_link_expired" {
		t.Fatalf("revoked receipt = %d %s", r.Status, r.Body)
	}
	if r := c.do("POST", rp+"/cancel", nil); r.Status != 410 {
		t.Fatalf("revoked cancel = %d %s", r.Status, r.Body)
	}
	c.must(200, "GET", lp+"/data", nil)

	// expired: 30 days on
	e.s.Engine.Now = func() time.Time { return fixedNow().Add(31 * 24 * time.Hour) }
	if r := c.do("GET", lp+"/data", nil); r.Status != 410 {
		t.Fatalf("expired receipt = %d %s", r.Status, r.Body)
	}
}

func TestPortalReceiptSurvivesAnchorOff(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnv(t)
	e.login()
	blokM := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	e.must(201, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": blokM})
	kopi := e.barang(map[string]any{"nama": "Kopi", "harga": 20000})
	const page = "/p/kopi-senja/katalog_cabang/@blok-m"
	name, rp := e.catalogueOrder(page, "10.11.0.1", "0812 3456 7890", kopi, nil)
	if !regexp.MustCompile(`^/p/kopi-senja/katalog_cabang/[A-Za-z0-9_-]{43}$`).MatchString(rp) {
		t.Fatalf("receipt path = %q", rp)
	}
	e.pesananMadeAt(name, fixedNow().Add(3*time.Second))
	c := e.at("10.11.1.1")
	if d := c.must(200, "GET", rp+"/data", nil).JSON; get(d, "anchor", "title") != "Blok M" || get(d, "receipt", "name") != name {
		t.Fatalf("receipt = %v", d)
	}
	e.must(200, "PATCH", "/api/v1/r/cabang/"+blokM, map[string]any{"active": false})
	c.must(404, "GET", page+"/data", nil)
	d := c.must(200, "GET", rp+"/data", nil).JSON
	if get(d, "receipt", "status") != "baru" || get(d, "receipt", "name") != name || get(d, "anchor", "title") != "Blok M" {
		t.Fatalf("receipt with the outlet off = %v", d)
	}
	if r := c.do("POST", rp+"/order", map[string]any{}); r.Status != 404 {
		t.Fatalf("receipt order = %d %s", r.Status, r.Body)
	}
	if cn := c.must(200, "POST", rp+"/cancel", nil).JSON; get(cn, "order", "status") != "batal" {
		t.Fatalf("cancel with the outlet off = %v", cn)
	}
}
