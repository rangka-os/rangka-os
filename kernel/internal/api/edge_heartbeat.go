package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// POST /api/v1/edge/heartbeat (contract 0058 §11, rangka-edge#8): a paired device, browser or rangka-edge, says every
// minute that it is alive and how it is doing: its version, the events waiting in its queue, the last push and the
// last complete pull of reference data, whether a cashier's shift is open on it and its printers. The kernel keeps the
// last one on the device (rk_devices.status, status_at), shows it in GET /api/v1/devices, and a device silent for
// store.DeviceOfflineAfter while it had a shift open or events queued becomes a device_offline exception for head
// office (and its hourly notice). A heartbeat closes that exception. Nothing in it changes money or stock.

const (
	maxHeartbeat  = 16 << 10
	maxQueueCount = 1_000_000
)

type heartbeatIn struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Queue    struct {
		Pending         int        `json:"pending"`
		Rejected        int        `json:"rejected"`
		OldestPendingAt *time.Time `json:"oldest_pending_at"`
	} `json:"queue"`
	LastPushAt *time.Time `json:"last_push_at"`
	LastPullAt *time.Time `json:"last_pull_at"`
	ShiftOpen  bool       `json:"shift_open"`
	Printers   []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"printers"`
}

// clip trims s and cuts it to at most n bytes without splitting a character (audit F7).
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func (s *Server) edgeHeartbeat(w http.ResponseWriter, r *http.Request, d *auth.Device) {
	if !edgeVersion(w, r) {
		return
	}
	var hb *heartbeatIn
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHeartbeat))
	if err := dec.Decode(&hb); err != nil || hb == nil || dec.More() {
		writeError(w, http.StatusBadRequest, "payload_invalid", "Isi heartbeat tidak bisa dibaca.")
		return
	}
	in := *hb
	// counts stay far below anything a queue of one till holds, so no cast in the offline sweep can overflow (audit F2)
	if in.Queue.Pending < 0 || in.Queue.Rejected < 0 || in.Queue.Pending > maxQueueCount || in.Queue.Rejected > maxQueueCount ||
		len(in.Printers) > 8 {
		writeError(w, http.StatusBadRequest, "payload_invalid", "Isi heartbeat tidak sah.")
		return
	}
	now := s.Engine.Now().UTC()
	printers := []map[string]any{}
	for _, p := range in.Printers {
		st := p.Status
		if st != "ok" && st != "error" {
			st = "unknown"
		}
		printers = append(printers, map[string]any{"name": clip(p.Name, 64), "status": st, "error": clip(p.Error, 200)})
	}
	queue := map[string]any{"pending": in.Queue.Pending, "rejected": in.Queue.Rejected, "oldest_pending_at": in.Queue.OldestPendingAt}
	status := map[string]any{"version": clip(in.Version, 64), "platform": clip(in.Platform, 64), "queue": queue,
		"last_push_at": in.LastPushAt, "last_pull_at": in.LastPullAt, "shift_open": in.ShiftOpen, "printers": printers}
	if err := store.SetDeviceStatus(r.Context(), s.DB, d.Org, d.ID, status, now); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "server_time": now.Format(time.RFC3339),
		"offline_after_s": int(store.DeviceOfflineAfter / time.Second)})
}
