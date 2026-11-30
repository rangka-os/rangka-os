package server

import (
	"context"
	"net/http"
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
