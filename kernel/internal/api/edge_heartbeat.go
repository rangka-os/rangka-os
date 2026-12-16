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
// last complete pull of reference data, whether a cashier's shift is open on it, its printers and, from rangka-edge,
// its scanners and scales and where its self-update stands (contract 0138 §4). The kernel keeps the
// last one on the device (rk_devices.status, status_at), shows it in GET /api/v1/devices, and a device silent for
// store.DeviceOfflineAfter while it had a shift open or events queued becomes a device_offline exception for head
// office (and its hourly notice). A heartbeat closes that exception. A printer whose paper runs out (rangka-edge's
// real-time status, contract 0162 §1) tells the outlet and head office once. Nothing in it changes money or stock.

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
	LastPushAt *time.Time         `json:"last_push_at"`
	LastPullAt *time.Time         `json:"last_pull_at"`
	ShiftOpen  bool               `json:"shift_open"`
	Printers   []heartbeatPrinter `json:"printers"` // with rangka-edge's real-time status (contract 0162 §1)
	// rangka-edge's scanners and scales and its self-update (contract 0138 §4), optional
	Devices []struct {
		Name       string     `json:"name"`
		Driver     string     `json:"driver"`
		Status     string     `json:"status"`
		Error      string     `json:"error"`
		LastReadAt *time.Time `json:"last_read_at"`
	} `json:"devices"`
	Update *struct {
		State     string     `json:"state"`
		Version   string     `json:"version"`
		Error     string     `json:"error"`
		CheckedAt *time.Time `json:"checked_at"`
	} `json:"update"`
}

// heartbeat values the kernel keeps as sent; anything else becomes unknown (contract 0138 §4)
var (
	hbDeviceDrivers  = map[string]bool{"scanner": true, "scale": true}
	hbDeviceStatuses = map[string]bool{"ok": true, "error": true, "disabled": true}
	hbUpdateStates   = map[string]bool{"current": true, "available": true, "installed": true, "committed": true, "rolled_back": true, "refused": true, "error": true}
)

const maxHeartbeatDevices = 16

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
		len(in.Printers) > 8 || len(in.Devices) > maxHeartbeatDevices {
		writeError(w, http.StatusBadRequest, "payload_invalid", "Isi heartbeat tidak sah.")
		return
	}
	now := s.Engine.Now().UTC()
	printers := []map[string]any{}
	for _, p := range in.Printers {
		printers = append(printers, printerStatus(p, now))
	}
	devices := []map[string]any{}
	for _, x := range in.Devices {
		drv, st := x.Driver, x.Status
		if !hbDeviceDrivers[drv] {
			drv = "unknown"
		}
		if !hbDeviceStatuses[st] {
			st = "unknown"
		}
		devices = append(devices, map[string]any{"name": clip(x.Name, 64), "driver": drv, "status": st, "error": clip(x.Error, 200),
			"last_read_at": x.LastReadAt})
	}
	queue := map[string]any{"pending": in.Queue.Pending, "rejected": in.Queue.Rejected, "oldest_pending_at": in.Queue.OldestPendingAt}
	status := map[string]any{"version": clip(in.Version, 64), "platform": clip(in.Platform, 64), "queue": queue,
		"last_push_at": in.LastPushAt, "last_pull_at": in.LastPullAt, "shift_open": in.ShiftOpen, "printers": printers}
	if in.Devices != nil {
		status["devices"] = devices
	}
	if u := in.Update; u != nil {
		st := u.State
		if !hbUpdateStates[st] {
			st = "unknown"
		}
		status["update"] = map[string]any{"state": st, "version": clip(u.Version, 64), "error": clip(u.Error, 200), "checked_at": u.CheckedAt}
	}
	before, err := store.SwapDeviceStatus(r.Context(), s.DB, d.Org, d.ID, status, now)
	if err != nil {
		fail(w, err)
		return
	}
	s.noticePaperOut(r.Context(), d.Org, d.ID, before, printers, now)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "server_time": now.Format(time.RFC3339),
		"offline_after_s": int(store.DeviceOfflineAfter / time.Second)})
}
