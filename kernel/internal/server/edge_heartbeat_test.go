package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// POST /api/v1/edge/heartbeat and the device_offline exception (contract 0058 §11, rangka-edge#8).

func heartbeat(shiftOpen bool, pending int) map[string]any {
	return map[string]any{"version": "web 0.9", "platform": "Android Chrome", "shift_open": shiftOpen,
		"queue":    map[string]any{"pending": pending, "rejected": 0},
		"printers": []any{map[string]any{"name": "Kasir 58", "status": "error", "error": "Bluetooth terputus"}}}
}

func openOffline(t *testing.T, x *edgeEnv) []any {
	t.Helper()
	r := x.owner.must(200, "GET", "/api/v1/exceptions?kind=device_offline&open=1", nil)
	items, _ := r.JSON["items"].([]any)
	if items == nil {
		items, _ = r.JSON["exceptions"].([]any)
	}
	return items
}

func TestHeartbeatStatusAndOffline(t *testing.T) {
	x := newEdgeEnv(t)
	ctx := context.Background()
	r := x.dev.must(200, "POST", "/api/v1/edge/heartbeat", heartbeat(true, 3))
	if r.JSON["ok"] != true || r.JSON["offline_after_s"] != 900.0 {
		t.Fatalf("heartbeat: %s", r.Body)
	}
	list := x.owner.must(200, "GET", "/api/v1/devices", nil)
	d := get(list.JSON, "items", 0)
	if d == nil {
		d = get(list.JSON, "devices", 0)
	}
	if get(d, "status", "queue", "pending") != 3.0 || get(d, "status", "shift_open") != true ||
		get(d, "status", "printers", 0, "status") != "error" || get(d, "status_at") == nil {
		t.Fatalf("device list: %s", list.Body)
	}

	// silent for less than 15 minutes: nothing
	if n, err := store.RaiseOfflineDevices(ctx, x.owner.s.DB, fixedNow().Add(14*time.Minute)); err != nil || n != 0 {
		t.Fatalf("14 min: %d %v", n, err)
	}
	// 16 minutes with a shift open: one exception, raised once
	if n, err := store.RaiseOfflineDevices(ctx, x.owner.s.DB, fixedNow().Add(16*time.Minute)); err != nil || n != 1 {
		t.Fatalf("16 min: %d %v", n, err)
	}
	if n, _ := store.RaiseOfflineDevices(ctx, x.owner.s.DB, fixedNow().Add(30*time.Minute)); n != 0 {
		t.Fatalf("raised twice: %d", n)
	}
	if got := openOffline(t, x); len(got) != 1 || get(got[0], "detail", "pending") != 3.0 {
		t.Fatalf("open device_offline: %v", got)
	}
	// the device comes back: the exception closes with back_at
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", heartbeat(false, 0))
	if got := openOffline(t, x); len(got) != 0 {
		t.Fatalf("still open after a heartbeat: %v", got)
	}
	// quiet with the shift closed and an empty queue (closed for the night): nothing
	if n, _ := store.RaiseOfflineDevices(ctx, x.owner.s.DB, fixedNow().Add(10*time.Hour)); n != 0 {
		t.Fatalf("closed outlet raised %d", n)
	}
}

func TestHeartbeatRefusals(t *testing.T) {
	x := newEdgeEnv(t)
	x.dev.must(400, "POST", "/api/v1/edge/heartbeat", map[string]any{"queue": map[string]any{"pending": -1}})
	x.dev.must(400, "POST", "/api/v1/edge/heartbeat", map[string]any{"printers": make([]any, 9)})
	x.dev.hdr = nil
	x.dev.must(400, "POST", "/api/v1/edge/heartbeat", heartbeat(true, 0))
	x.dev.hdr = http.Header{"Rangka-Edge-Sync": {"v1"}}
	// a signed-in owner without a device is not a device
	x.owner.must(401, "POST", "/api/v1/edge/heartbeat", heartbeat(true, 0))
}

// Audit 2026-11-30 (reports/audit/2026-11-30-audit-device-heartbeat-os.md) F2-F7.
func TestHeartbeatAuditFixes(t *testing.T) {
	x := newEdgeEnv(t)
	ctx := context.Background()
	db := x.owner.s.DB
	// F2: a count no queue holds is refused, so the sweep never casts it
	x.dev.must(400, "POST", "/api/v1/edge/heartbeat", map[string]any{"queue": map[string]any{"pending": 3000000000}})
	// F7: null, trailing junk
	for _, raw := range []string{"null", `{"queue":{"pending":1}} {"x":1}`} {
		if st := rawPost(t, x.dev, "/api/v1/edge/heartbeat", raw); st != 400 {
			t.Fatalf("%s: %d, want 400", raw, st)
		}
	}

	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", heartbeat(true, 2))
	// F3: several kernel processes sweep at once: one open exception
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		go func() { _, err := store.RaiseOfflineDevices(ctx, db, fixedNow().Add(20*time.Minute)); errs <- err }()
	}
	for i := 0; i < 6; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent sweep: %v", err)
		}
	}
	got := openOffline(t, x)
	if len(got) != 1 {
		t.Fatalf("open after concurrent sweeps: %d", len(got))
	}
	// F4: head office resolves it; the same silence does not come back
	id := get(got[0], "id")
	x.owner.must(200, "POST", fmt.Sprintf("/api/v1/exceptions/%v/resolve", id), nil)
	if n, _ := store.RaiseOfflineDevices(ctx, db, fixedNow().Add(2*time.Hour)); n != 0 {
		t.Fatalf("re-raised after a manual resolve: %d", n)
	}
	// a heartbeat after that, then silence again: a new exception (status_at and created_at both on the database clock here)
	if _, err := db.Query(ctx, `update rk_devices set status_at = now() + interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if n, err := store.RaiseOfflineDevices(ctx, db, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("a newer silence should raise once: %d %v", n, err)
	}
	// F5: revoking the device closes its open device_offline
	devID := get(x.owner.must(200, "GET", "/api/v1/devices", nil).JSON, "items", 0, "id")
	x.owner.must(204, "DELETE", fmt.Sprintf("/api/v1/devices/%v", devID), nil)
	if got := openOffline(t, x); len(got) != 0 {
		t.Fatalf("open after revoke: %v", got)
	}
}

// rawPost sends body as it is (not JSON-encoded) with the env's cookies and headers.
func rawPost(t *testing.T, e *env, path, body string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", e.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range e.hdr {
		req.Header[k] = v
	}
	res, err := (&http.Client{Jar: e.jar}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}
