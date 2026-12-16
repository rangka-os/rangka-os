package server

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"
)

// Contract 0162 §1: rangka-edge's real-time printer status in the heartbeat (paper, cover, online, checked_at,
// rangka-edge#12) is kept, shown in GET /api/v1/devices, and a printer whose paper runs out tells the outlet and head
// office once per transition.

func printerBeat(printers ...map[string]any) map[string]any {
	list := []any{}
	for _, p := range printers {
		list = append(list, p)
	}
	return map[string]any{"version": "rangka-edge 1.6.0", "platform": "windows/amd64", "shift_open": true,
		"queue": map[string]any{"pending": 0, "rejected": 0}, "printers": list}
}

func storedPrinters(t *testing.T, x *edgeEnv) []any {
	t.Helper()
	list := x.owner.must(200, "GET", "/api/v1/devices", nil)
	ps, _ := get(list.JSON, "items", 0, "status", "printers").([]any)
	return ps
}

// paperNotices are the paper-out notices per recipient email.
func paperNotices(t *testing.T, x *edgeEnv) map[string]int {
	t.Helper()
	res, err := x.owner.s.DB.Query(context.Background(), `select u.email, count(*) from rk_notices n join rk_users u on u.id = n.user_id
		where n.org_id = 'kopi-senja' and n.kind = 'kernel.devices.paper_out' group by u.email`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, r := range res.Rows {
		out[r[0].(string)] = int(r[1].(int64))
	}
	return out
}

func total(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func TestHeartbeatPrinterRealtimeStatus(t *testing.T) {
	x := newEdgeEnv(t)
	checked := fixedNow().UTC().Add(-30 * time.Second)
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(
		map[string]any{"name": "Kasir 80", "status": "ok", "error": "", "paper": "near_end", "cover": "closed", "online": true,
			"checked_at": checked.In(time.FixedZone("WIB", 7*3600)).Format(time.RFC3339Nano)},
		// values the kernel does not know, of another type, or a check in the future are left out
		map[string]any{"name": "Dapur", "status": "error", "error": "printer cover is open", "paper": "kosong", "cover": 1, "online": "yes",
			"checked_at": fixedNow().Add(time.Hour).Format(time.RFC3339), "tray": "x"},
		map[string]any{"name": "Bar", "status": "ok", "error": "", "paper": 5, "checked_at": "kemarin"},
	))
	got := storedPrinters(t, x)
	want := []any{
		map[string]any{"name": "Kasir 80", "status": "ok", "error": "", "paper": "near_end", "cover": "closed", "online": true,
			"checked_at": checked.Format(time.RFC3339)},
		map[string]any{"name": "Dapur", "status": "error", "error": "printer cover is open"},
		map[string]any{"name": "Bar", "status": "ok", "error": ""},
	}
	if !reflect.DeepEqual(got, want) {
		a, _ := json.Marshal(got)
		t.Fatalf("stored printers %s", a)
	}
	// an older agent (or a browser) sends name, status and error only: stored as before 0162, no new key
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", heartbeat(true, 0))
	if got := storedPrinters(t, x); !reflect.DeepEqual(got, []any{map[string]any{"name": "Kasir 58", "status": "error", "error": "Bluetooth terputus"}}) {
		t.Fatalf("old heartbeat stored %v", got)
	}
	if n := total(paperNotices(t, x)); n != 0 {
		t.Fatalf("%d paper notices without paper out", n)
	}
	// offline with the cover open
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(map[string]any{"name": "Kasir 80", "status": "error",
		"error": "printer cover is open", "paper": "ok", "cover": "open", "online": false}))
	if p := storedPrinters(t, x)[0].(map[string]any); p["cover"] != "open" || p["online"] != false || p["paper"] != "ok" {
		t.Fatalf("cover open: %v", p)
	}
}

func TestHeartbeatPaperOutNoticeOncePerTransition(t *testing.T) {
	x := newEdgeEnv(t)
	now := fixedNow()
	x.owner.s.Engine.Now = func() time.Time { return now }
	out := map[string]any{"name": "Kasir 80", "status": "error", "error": "printer paper is out", "paper": "out", "cover": "closed", "online": true}
	ok := map[string]any{"name": "Kasir 80", "status": "ok", "error": "", "paper": "ok", "cover": "closed", "online": true}
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(ok))
	if n := total(paperNotices(t, x)); n != 0 {
		t.Fatalf("paper ok told %d", n)
	}
	// six heartbeats of the device at once that all say paper out: one transition, one notice per person
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(out)) }()
	}
	wg.Wait()
	got := paperNotices(t, x)
	// the owner, and the outlet's kasir (a member of OUT-01); nobody twice
	if got["kasir@toko.test"] != 1 || len(got) < 2 {
		t.Fatalf("notices after paper out: %v", got)
	}
	for who, n := range got {
		if n != 1 {
			t.Fatalf("%s told %d times", who, n)
		}
	}
	first := total(got)
	// still out a minute later: nothing new
	now = now.Add(time.Minute)
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(out))
	// paper back and out again within the hour: the hour's notice was given, nothing new (rate limit)
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(ok))
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(out))
	if n := total(paperNotices(t, x)); n != first {
		t.Fatalf("told again within the hour: %d, want %d", n, first)
	}
	// back, and out again two hours later: a new transition is told
	now = now.Add(2 * time.Hour)
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(ok))
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(out))
	if n := total(paperNotices(t, x)); n != 2*first {
		t.Fatalf("second transition: %d notices, want %d", n, 2*first)
	}
	// an older agent's paper out (status error and its message only) tells nobody, as before
	now = now.Add(2 * time.Hour)
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(ok))
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", printerBeat(map[string]any{"name": "Kasir 80", "status": "error", "error": "printer paper is out"}))
	if n := total(paperNotices(t, x)); n != 2*first {
		t.Fatalf("old agent's paper out told: %d", n)
	}
	res, err := x.owner.s.DB.Query(context.Background(), `select title, link, data->>'printer' from rk_notices where org_id = 'kopi-senja' and kind = 'kernel.devices.paper_out' limit 1`)
	if err != nil || len(res.Rows) == 0 {
		t.Fatal(err)
	}
	if r := res.Rows[0]; r[0] != "Kertas printer habis di OUT-01" || r[1] != "/app/#/pengaturan/perangkat" || r[2] != "Kasir 80" {
		t.Fatalf("notice %v", r)
	}
}
