package server

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Booking pages (contract 0130): a visitor books a service on a resource at a start of the page's grid; no two visitors
// get one slot. fixedNow is Friday 30 October 2026, 10:00 in Jakarta; the page's lead is 60 minutes.

var bookingReceiptRe = regexp.MustCompile(`/p/kopi-senja/reservasi/([A-Za-z0-9_-]{43})$`)

type bookingFix struct {
	*env
	cabang, potong, creambath, off, kursiA, kursiB, kursiC string
	base                                                   time.Time
	side                                                   *pg.Pool // the test's own connections while it holds a lock
}

const bookingPage = "/p/kopi-senja/reservasi/@blok-m"

func bookingEnv(t *testing.T) *bookingFix { return bookingEnvWith(t, nil) }

// bookingEnvWith is bookingEnv on a copy of the fixture that change edits first (nil: as it is).
func bookingEnvWith(t *testing.T, change func(dir string)) *bookingFix {
	t.Helper()
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := newEnvFrom(t, func(dir string) (string, string) {
		src := filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "booking-portal")
		if err := exec.Command("cp", "-r", src+"/.", dir).Run(); err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(dir)
		}
		return filepath.Join(dir, "apps"), filepath.Join(dir, "site")
	})
	e.login()
	f := &bookingFix{env: e, base: fixedNow()}
	mk := func(model string, body map[string]any) string {
		return e.must(201, "POST", "/api/v1/r/"+model, body).JSON["name"].(string)
	}
	f.cabang = mk("cabang", map[string]any{"nama": "Blok M"})
	other := mk("cabang", map[string]any{"nama": "Kemang"})
	f.potong = mk("layanan", map[string]any{"nama": "Potong", "durasi": 30, "harga": 50000, "modal": 20000})
	f.creambath = mk("layanan", map[string]any{"nama": "Creambath", "durasi": 90, "harga": 120000})
	f.off = mk("layanan", map[string]any{"nama": "Lama", "durasi": 30, "harga": 1, "active": false})
	mk("layanan", map[string]any{"nama": "Rusak", "durasi": 1000})
	f.kursiA = mk("kursi", map[string]any{"nama": "Kursi A", "cabang": f.cabang})
	f.kursiB = mk("kursi", map[string]any{"nama": "Kursi B", "cabang": f.cabang})
	f.kursiC = mk("kursi", map[string]any{"nama": "Kursi C", "cabang": other})
	mk("hari_libur", map[string]any{"tanggal": "2026-11-02", "keterangan": "Libur"})
	open := e.must(201, "POST", "/api/v1/portal/reservasi/open", map[string]any{"record": f.cabang}).JSON
	if open["path"] != bookingPage {
		t.Fatalf("open = %v", open)
	}
	e.s.Engine.Now = func() time.Time { return f.base }
	return f
}

// book posts a booking from addr with a fresh form token; fields of b replace the defaults, nil removes one.
func (f *bookingFix) book(page, addr string, b map[string]any) *resp {
	f.t.Helper()
	body := map[string]any{"start": "2026-10-30T11:00:00+07:00", "service": f.potong, "resource": f.kursiA,
		"visitor": map[string]any{"name": "Budi", "phone": "0812 3456 7890"}, "form": f.formAt(page, addr, f.base.Add(-3*time.Second))}
	for k, v := range b {
		if v == nil {
			delete(body, k)
		} else {
			body[k] = v
		}
	}
	return f.at(addr).do("POST", page+"/book", body)
}

func (f *bookingFix) slots(addr, q string) []any {
	f.t.Helper()
	return f.at(addr).must(200, "GET", bookingPage+"/slots?"+q, nil).JSON["slots"].([]any)
}

// slotFree is the free flag of the slot starting at start (RFC 3339, +07:00).
func slotFree(t *testing.T, slots []any, start string) bool {
	t.Helper()
	for _, x := range slots {
		if get(x, "start") == start {
			return get(x, "free") == true
		}
	}
	t.Fatalf("no slot %s in %v", start, slots)
	return false
}

func (f *bookingFix) reservasi() []any {
	f.t.Helper()
	return f.must(200, "GET", "/api/v1/r/reservasi", nil).JSON["data"].([]any)
}

func TestPortalBookingFlow(t *testing.T) {
	f := bookingEnv(t)
	d := f.at("10.1.0.1").must(200, "GET", bookingPage+"/data", nil).JSON
	if get(d, "page", "type") != "booking" || get(d, "anchor", "title") != "Blok M" || d["any"] != true || d["resource_label"] != "Kursi" ||
		get(d, "fields", "note") != true || d["cancel_before"] != 120.0 || get(d, "slots", "length") != 60.0 || get(d, "slots", "step") != 30.0 ||
		get(d, "slots", "timezone") != "Asia/Jakarta" || get(d, "visitor", "phone", "required") != true || d["form"] == "" || d["currency"] != "IDR" {
		t.Fatalf("data = %v", d)
	}
	svc := d["services"].([]any)
	if len(svc) != 2 || get(svc[0], "title") != "Creambath" || get(svc[0], "duration") != 90.0 || get(svc[1], "price") != 50000.0 ||
		len(svc[1].(map[string]any)) != 4 {
		t.Fatalf("services = %v", svc)
	}
	res := d["resources"].([]any)
	if len(res) != 2 || get(res, 0, "title") != "Kursi A" || get(res, 1, "name") != f.kursiB {
		t.Fatalf("resources = %v", res)
	}
	days := d["slots"].(map[string]any)["days"].([]any)
	if len(days) != 13 || days[0] != "2026-10-30" || days[2] != "2026-11-01" || days[3] != "2026-11-03" || days[12] != "2026-11-12" {
		t.Fatalf("days = %v", days)
	}

	// Friday 09:00-21:00 every 30 minutes for a 30-minute service; the lead keeps the first hour away
	sl := f.slots("10.1.0.2", "date=2026-10-30&service="+f.potong)
	if len(sl) != 24 || get(sl, 0, "start") != "2026-10-30T09:00:00+07:00" || get(sl, 0, "end") != "2026-10-30T09:30:00+07:00" ||
		get(sl, 23, "start") != "2026-10-30T20:30:00+07:00" || slotFree(t, sl, "2026-10-30T10:30:00+07:00") || !slotFree(t, sl, "2026-10-30T11:00:00+07:00") {
		t.Fatalf("slots = %v", sl)
	}
	if sl := f.slots("10.1.0.3", "date=2026-10-30&service="+f.creambath); len(sl) != 22 || get(sl, 21, "start") != "2026-10-30T19:30:00+07:00" {
		t.Fatalf("creambath slots = %v", sl)
	}
	if sl := f.slots("10.1.0.4", "date=2026-11-02&service="+f.potong); len(sl) != 0 {
		t.Fatalf("a closed date has slots: %v", sl)
	}
	if r := f.at("10.1.0.5").do("GET", bookingPage+"/slots?date=2026-10-30", nil); r.Status != 400 || get(r.JSON, "error", "code") != "booking_service" {
		t.Fatalf("slots without a service = %d %s", r.Status, r.Body)
	}

	// a booking: the anchor, service, resource, start, end, visitor and note; never a price from the request
	r := f.book(bookingPage, "10.2.0.1", map[string]any{"note": "rapikan saja", "harga": 1, "cabang": "CB-999", "status": "selesai"})
	if r.Status != 201 || len(r.JSON) != 2 || !bookingReceiptRe.MatchString(fmt.Sprint(r.JSON["url"])) {
		t.Fatalf("book = %d %s", r.Status, r.Body)
	}
	name := r.JSON["name"].(string)
	first := bookingReceiptRe.FindStringSubmatch(r.JSON["url"].(string))[1]
	rec := f.must(200, "GET", "/api/v1/r/reservasi/"+name, nil).JSON
	if rec["mulai"] != "2026-10-30T04:00:00Z" || rec["selesai"] != "2026-10-30T04:30:00Z" || rec["kursi"] != f.kursiA || rec["cabang"] != f.cabang ||
		rec["layanan"] != f.potong || rec["harga"] != 50000.0 || rec["status"] != "baru" || rec["hp"] != "+6281234567890" ||
		rec["catatan"] != "rapikan saja" || !strings.HasPrefix(fmt.Sprint(rec["created_by"]), "portal:open:pl_") {
		t.Fatalf("record = %v", rec)
	}
	if sl := f.slots("10.1.0.6", "date=2026-10-30&service="+f.potong+"&resource="+f.kursiA); slotFree(t, sl, "2026-10-30T11:00:00+07:00") ||
		!slotFree(t, sl, "2026-10-30T11:30:00+07:00") {
		t.Fatalf("kursi A slots = %v", sl)
	}
	if sl := f.slots("10.1.0.7", "date=2026-10-30&service="+f.potong); !slotFree(t, sl, "2026-10-30T11:00:00+07:00") {
		t.Fatal("11:00 is not free on any chair while kursi B is")
	}

	refuse := func(n int, status int, code string, b map[string]any) {
		t.Helper()
		r := f.book(bookingPage, fmt.Sprintf("10.3.0.%d", n), b)
		if r.Status != status || get(r.JSON, "error", "code") != code {
			t.Fatalf("refusal %d = %d %s, want %d %s", n, r.Status, r.Body, status, code)
		}
	}
	phone := func(p string) map[string]any { return map[string]any{"name": "Tamu", "phone": p} }
	refuse(1, 409, "booking_taken", map[string]any{"visitor": phone("0813 0000 0001")})
	refuse(2, 400, "booking_slot", map[string]any{"start": "2026-10-30T10:30:00+07:00"}) // inside the lead
	refuse(3, 400, "booking_slot", map[string]any{"start": "2026-10-30T11:15:00+07:00"}) // off the step
	refuse(4, 400, "booking_slot", map[string]any{"start": "2026-10-30T20:00:00+07:00", "service": f.creambath})
	refuse(5, 400, "booking_slot", map[string]any{"start": "2026-11-02T11:00:00+07:00"}) // closed
	refuse(6, 400, "booking_slot", map[string]any{"start": "2026-11-20T11:00:00+07:00"}) // past the days
	refuse(7, 400, "booking_slot", map[string]any{"start": "besok jam 11"})
	refuse(8, 400, "booking_service", map[string]any{"service": nil})
	refuse(9, 400, "booking_service", map[string]any{"service": "LY-999"})
	refuse(10, 409, "booking_service_unavailable", map[string]any{"service": f.off})
	refuse(11, 400, "booking_resource", map[string]any{"resource": f.kursiC})
	refuse(12, 400, "visitor_required", map[string]any{"visitor": map[string]any{"name": "Budi"}})
	refuse(13, 409, "booking_refused", map[string]any{"note": "tolak", "start": "2026-10-30T12:00:00+07:00"})
	if r := f.book(bookingPage, "10.3.0.14", map[string]any{"note": "tolak", "start": "2026-10-30T12:00:00+07:00"}); get(r.JSON, "error", "message") != "Catatan itu tidak bisa kami terima." {
		t.Fatalf("refusal message = %s", r.Body)
	}
	// 11:00 on kursi A is UTC 04:00; the same instant written in UTC is the same slot
	refuse(15, 409, "booking_taken", map[string]any{"start": "2026-10-30T04:00:00Z", "visitor": phone("0813 0000 0002")})

	// any: the kernel takes the first free chair by title, then no chair is left
	r = f.book(bookingPage, "10.4.0.1", map[string]any{"resource": nil, "visitor": phone("0813 0000 0003")})
	if r.Status != 201 {
		t.Fatalf("any = %d %s", r.Status, r.Body)
	}
	if rec := f.must(200, "GET", "/api/v1/r/reservasi/"+r.JSON["name"].(string), nil).JSON; rec["kursi"] != f.kursiB {
		t.Fatalf("any took %v, want kursi B", rec["kursi"])
	}
	refuse(16, 409, "booking_taken", map[string]any{"resource": nil, "visitor": phone("0813 0000 0004")})
	if sl := f.slots("10.1.0.8", "date=2026-10-30&service="+f.potong); slotFree(t, sl, "2026-10-30T11:00:00+07:00") {
		t.Fatal("11:00 still free with both chairs held")
	}
	// a 90-minute creambath on kursi A at 11:30 fits after 11:00; a potong at 12:00 then overlaps it
	if r := f.book(bookingPage, "10.4.0.2", map[string]any{"start": "2026-10-30T11:30:00+07:00", "service": f.creambath, "visitor": phone("0813 0000 0005")}); r.Status != 201 {
		t.Fatalf("creambath 11:30 = %d %s", r.Status, r.Body)
	}
	refuse(17, 409, "booking_taken", map[string]any{"start": "2026-10-30T12:00:00+07:00", "visitor": phone("0813 0000 0006")})

	// three upcoming bookings per phone on the link
	urls := map[string]string{}
	for i, at := range []string{"13:00", "14:00"} {
		r := f.book(bookingPage, fmt.Sprintf("10.5.0.%d", i), map[string]any{"start": "2026-10-30T" + at + ":00+07:00"})
		if r.Status != 201 {
			t.Fatalf("booking at %s = %d %s", at, r.Status, r.Body)
		}
		urls[at] = bookingReceiptRe.FindStringSubmatch(r.JSON["url"].(string))[1]
	}
	refuse(18, 409, "booking_too_many", map[string]any{"start": "2026-10-30T15:00:00+07:00"})
	if n := len(f.reservasi()); n != 5 {
		t.Fatalf("bookings = %d, want 5", n)
	}

	// the receipt: status, time, service and chair by title, the receipt fields; never the visitor's contact
	c := f.customer()
	shell := c.must(200, "GET", "/p/kopi-senja/reservasi/"+first, nil)
	if !strings.Contains(string(shell.Body), "/portal/booking.js") {
		t.Fatal("the shell does not load booking.js")
	}
	rd := c.must(200, "GET", "/p/kopi-senja/reservasi/"+first+"/data", nil)
	v := rd.JSON["receipt"].(map[string]any)
	if v["name"] != name || v["status"] != "baru" || v["label"] != "Menunggu konfirmasi" || v["service"] != "Potong" || v["resource"] != "Kursi A" ||
		v["start"] != "2026-10-30T04:00:00Z" || v["end"] != "2026-10-30T04:30:00Z" || v["can_cancel"] != false || v["open"] != true ||
		get(rd.JSON, "anchor", "title") != "Blok M" || get(v, "fields", 0, "value") != 50000.0 || rd.JSON["timezone"] != "Asia/Jakarta" {
		t.Fatalf("receipt = %s", rd.Body)
	}
	if strings.Contains(string(rd.Body), "6281234567890") || strings.Contains(string(rd.Body), "Budi") || strings.Contains(string(rd.Body), "rapikan") {
		t.Fatalf("the receipt shows the visitor's details: %s", rd.Body)
	}
	// 11:00 is less than 120 minutes away: too late to cancel here
	if r := c.do("POST", "/p/kopi-senja/reservasi/"+first+"/cancel", map[string]any{}); r.Status != 409 || get(r.JSON, "error", "code") != "booking_not_cancellable" {
		t.Fatalf("late cancel = %d %s", r.Status, r.Body)
	}
	// 13:00 is three hours away: it can go, and frees its slot
	lt := urls["13:00"]
	if v := c.must(200, "GET", "/p/kopi-senja/reservasi/"+lt+"/data", nil).JSON["receipt"].(map[string]any); v["can_cancel"] != true {
		t.Fatalf("13:00 receipt = %v", v)
	}
	if sl := f.slots("10.1.0.9", "date=2026-10-30&service="+f.potong+"&resource="+f.kursiA); slotFree(t, sl, "2026-10-30T13:00:00+07:00") {
		t.Fatal("13:00 free before the cancel")
	}
	cr := c.must(200, "POST", "/p/kopi-senja/reservasi/"+lt+"/cancel", map[string]any{})
	if get(cr.JSON, "booking", "status") != "batal" || get(cr.JSON, "booking", "cancelled") != true || get(cr.JSON, "booking", "can_cancel") != false {
		t.Fatalf("cancel = %s", cr.Body)
	}
	if sl := f.slots("10.1.0.10", "date=2026-10-30&service="+f.potong+"&resource="+f.kursiA); !slotFree(t, sl, "2026-10-30T13:00:00+07:00") {
		t.Fatal("13:00 not free after the cancel")
	}
	if n := auditCount(f.env, "portal.booking.cancel"); n != 1 {
		t.Fatalf("portal.booking.cancel = %d", n)
	}
	if n := auditCount(f.env, "portal.open.create"); n != 5 {
		t.Fatalf("portal.open.create = %d", n)
	}

	// a member moves the 14:00 booking on: the receipt can no longer cancel it
	f.must(200, "PATCH", "/api/v1/r/reservasi/"+f.bookingAt("2026-10-30T07:00:00Z"), map[string]any{"status": "selesai"})
	if r := c.do("POST", "/p/kopi-senja/reservasi/"+urls["14:00"]+"/cancel", map[string]any{}); r.Status != 409 || get(r.JSON, "error", "code") != "booking_not_cancellable" {
		t.Fatalf("cancel after a member's change = %d %s", r.Status, r.Body)
	}
	// a receipt is not a booking page: no slots, no book
	c.must(404, "GET", "/p/kopi-senja/reservasi/"+first+"/slots?date=2026-10-30", nil)
	c.must(404, "POST", "/p/kopi-senja/reservasi/"+first+"/book", map[string]any{})
	// a booking page takes no token links, and the catalogue routes do not open it
	f.must(409, "POST", "/api/v1/portal/reservasi/links", map[string]any{"record": f.cabang})
	f.at("10.1.0.11").must(404, "POST", bookingPage+"/order", map[string]any{})
}

// bookingAt is the name of the held booking that starts at start (UTC RFC 3339).
func (f *bookingFix) bookingAt(start string) string {
	f.t.Helper()
	for _, x := range f.reservasi() {
		if get(x, "mulai") == start && get(x, "status") != "batal" {
			return get(x, "name").(string)
		}
	}
	f.t.Fatalf("no booking at %s", start)
	return ""
}

// holdBookingLock takes the booking lock of key (contract 0130 §4) in a transaction of the test's own and returns its
// release: while it is held, a visitor's create of that thing must wait.
func (f *bookingFix) holdBookingLock(key string) func() {
	f.t.Helper()
	ctx := context.Background()
	// a pool of the test's own: the visitors waiting at the lock may hold every connection of the kernel's
	pool, err := pg.NewPool(ctx, f.s.Cfg.DatabaseURL, 2)
	if err != nil {
		f.t.Fatal(err)
	}
	f.side = pool
	tx, err := pool.Begin(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 130))", key); err != nil {
		f.t.Fatal(err)
	}
	return func() { tx.Rollback(ctx); pool.Close(); f.side = nil }
}

func (f *bookingFix) count(table string) int {
	f.t.Helper()
	db := f.s.DB
	if f.side != nil {
		db = f.side
	}
	res, err := db.Query(context.Background(), "select count(*) from "+table)
	if err != nil {
		f.t.Fatal(err)
	}
	n, _ := res.Rows[0][0].(int64)
	return int(n)
}

func TestPortalBookingConcurrent(t *testing.T) {
	f := bookingEnv(t)
	// every form token is made at base-3s, so each post is fresh enough
	const n = 12
	forms := make([]string, n)
	for i := range forms {
		forms[i] = f.formAt(bookingPage, fmt.Sprintf("10.9.0.%d", i), f.base.Add(-3*time.Second))
	}
	run := func(resource any, start string, hold string) (created, taken int) {
		var wg sync.WaitGroup
		release := func() {}
		if hold != "" {
			release = f.holdBookingLock(hold)
		}
		var mu sync.Mutex
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				body := map[string]any{"start": start, "service": f.potong, "resource": resource,
					"visitor": map[string]any{"name": "Tamu", "phone": fmt.Sprintf("0857 1000 %04d", i)}, "form": forms[i]}
				if resource == nil {
					delete(body, "resource")
				}
				r := f.at(fmt.Sprintf("10.9.0.%d", i)).do("POST", bookingPage+"/book", body)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Status == 201:
					created++
				case r.Status == 409 && get(r.JSON, "error", "code") == "booking_taken":
					taken++
				default:
					t.Errorf("visitor %d = %d %s", i, r.Status, r.Body)
				}
			}(i)
		}
		if hold != "" {
			// every visitor's create waits at the lock the test holds: nothing is written until it lets go
			time.Sleep(400 * time.Millisecond)
			if c := f.count("r_reservasi"); c != 0 {
				t.Errorf("%d bookings written while the booking lock was held", c)
			}
			release()
		}
		wg.Wait()
		return
	}
	// one chair, one slot: exactly one visitor gets it
	if c, tk := run(f.kursiA, "2026-10-30T11:00:00+07:00", "rk_booking|kopi-senja|reservasi|r:"+f.kursiA); c != 1 || tk != n-1 {
		t.Fatalf("one chair: %d created, %d taken", c, tk)
	}
	// any chair at 12:00, both chairs free: exactly two visitors get one
	if c, tk := run(nil, "2026-10-30T12:00:00+07:00", ""); c != 2 || tk != n-2 {
		t.Fatalf("any chair: %d created, %d taken", c, tk)
	}
	res, err := f.s.DB.Query(context.Background(), `select count(*), count(distinct (kursi, mulai)) from r_reservasi where status <> 'batal'`)
	if err != nil || res.Rows[0][0] != int64(3) || res.Rows[0][1] != int64(3) {
		t.Fatalf("bookings = %v %v", res.Rows, err)
	}
}

func TestPortalBookingCapacity(t *testing.T) {
	f := bookingEnv(t)
	f.must(201, "POST", "/api/v1/portal/kelas/open", map[string]any{})
	const page = "/p/kopi-senja/kelas"
	// the class meets Saturday and Sunday 07:00-09:00, an hour each, no lead; two seats
	d := f.at("10.6.0.1").must(200, "GET", page+"/data", nil).JSON
	if d["services"] != nil || d["resources"] != nil || d["anchor"] != nil || get(d, "slots", "days", 0) != "2026-10-31" || d["cancel_before"] != 0.0 {
		t.Fatalf("data = %v", d)
	}
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	forms := make([]string, n) // made before any request: formAt swaps the engine's clock
	for i := range forms {
		forms[i] = f.formAt(page, fmt.Sprintf("10.6.1.%d", i), f.base.Add(-3*time.Second))
	}
	release := f.holdBookingLock("rk_booking|kopi-senja|kelas_daftar")
	for i, form := range forms {
		wg.Add(1)
		go func(i int, form string) {
			defer wg.Done()
			r := f.at(fmt.Sprintf("10.6.1.%d", i)).do("POST", page+"/book", map[string]any{"start": "2026-10-31T07:00:00+07:00",
				"visitor": map[string]any{"phone": fmt.Sprintf("0857 2000 %04d", i)}, "form": form, "consent": true})
			mu.Lock()
			defer mu.Unlock()
			if r.Status == 201 {
				created++
			} else if r.Status != 409 || get(r.JSON, "error", "code") != "booking_taken" {
				t.Errorf("visitor %d = %d %s", i, r.Status, r.Body)
			}
		}(i, form)
	}
	// the class has no resource and no anchor: its lock is the model's, and every visitor waits at it
	time.Sleep(400 * time.Millisecond)
	if c := f.count("r_kelas_daftar"); c != 0 {
		t.Errorf("%d bookings written while the booking lock was held", c)
	}
	release()
	wg.Wait()
	if created != 2 {
		t.Fatalf("created %d, want the class's 2 seats", created)
	}
	sl := f.at("10.6.0.2").must(200, "GET", page+"/slots?date=2026-10-31", nil).JSON["slots"].([]any)
	if len(sl) != 2 || slotFree(t, sl, "2026-10-31T07:00:00+07:00") || !slotFree(t, sl, "2026-10-31T08:00:00+07:00") {
		t.Fatalf("slots = %v", sl)
	}
	// a booking page without services or resources still refuses a slot off its grid
	r := f.at("10.6.0.3").do("POST", page+"/book", map[string]any{"start": "2026-10-31T07:30:00+07:00",
		"visitor": map[string]any{"phone": "0857 3000 0001"}, "form": f.formAt(page, "10.6.0.3", f.base.Add(-3*time.Second)), "consent": true})
	if r.Status != 400 || get(r.JSON, "error", "code") != "booking_slot" {
		t.Fatalf("off grid = %d %s", r.Status, r.Body)
	}
}

func TestPortalBookingIdempotentAndHoneypot(t *testing.T) {
	f := bookingEnv(t)
	body := map[string]any{"start": "2026-10-30T11:00:00+07:00", "service": f.potong, "resource": f.kursiA,
		"visitor": map[string]any{"name": "Budi", "phone": "0812 3456 7890"}, "form": f.formAt(bookingPage, "10.7.0.1", f.base.Add(-3*time.Second))}
	c := f.at("10.7.0.1")
	c.hdr.Set("Idempotency-Key", "bk-1")
	r1 := c.do("POST", bookingPage+"/book", body)
	body["form"] = f.formAt(bookingPage, "10.7.0.1", f.base.Add(-3*time.Second)) // a refetched token is the same write
	r2 := c.do("POST", bookingPage+"/book", body)
	if r1.Status != 201 || r2.Status != 201 || r1.JSON["name"] != r2.JSON["name"] || r2.Header.Get("Idempotency-Replayed") != "true" ||
		r1.JSON["url"] == r2.JSON["url"] {
		t.Fatalf("resend = %d %s / %d %s", r1.Status, r1.Body, r2.Status, r2.Body)
	}
	// the first receipt token was replaced by the resend's
	old := bookingReceiptRe.FindStringSubmatch(r1.JSON["url"].(string))[1]
	cur := bookingReceiptRe.FindStringSubmatch(r2.JSON["url"].(string))[1]
	f.customer().must(404, "GET", "/p/kopi-senja/reservasi/"+old+"/data", nil)
	f.customer().must(200, "GET", "/p/kopi-senja/reservasi/"+cur+"/data", nil)

	hp := f.book(bookingPage, "10.7.0.2", map[string]any{"start": "2026-10-30T12:00:00+07:00", "website": "https://x"})
	if hp.Status != 201 || !regexp.MustCompile(`^RS-[0-9]{5}$`).MatchString(fmt.Sprint(hp.JSON["name"])) || !bookingReceiptRe.MatchString(fmt.Sprint(hp.JSON["url"])) {
		t.Fatalf("honeypot = %d %s", hp.Status, hp.Body)
	}
	if n := len(f.reservasi()); n != 1 {
		t.Fatalf("bookings = %d, want 1", n)
	}
	// a stale form token
	if r := f.book(bookingPage, "10.7.0.3", map[string]any{"start": "2026-10-30T12:00:00+07:00", "form": "1.x"}); r.Status != 400 || get(r.JSON, "error", "code") != "portal_form_stale" {
		t.Fatalf("stale form = %d %s", r.Status, r.Body)
	}
}
