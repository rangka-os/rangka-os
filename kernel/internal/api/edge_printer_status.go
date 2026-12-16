package api

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// A printer's real-time status in the heartbeat (contract 0162 §1, rangka-edge#12): rangka-edge adds paper, cover,
// online and checked_at to a printer that answered DLE EOT. Each is kept only when it is one of the values below
// (anything else, or a value of another JSON type, is left out as if not sent), so a heartbeat of an older agent or a
// browser, which sends none of them, is stored exactly as before.

type heartbeatPrinter struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	Paper     any    `json:"paper"`
	Cover     any    `json:"cover"`
	Online    any    `json:"online"`
	CheckedAt any    `json:"checked_at"`
}

var (
	hbPaper = map[string]bool{"ok": true, "near_end": true, "out": true}
	hbCover = map[string]bool{"closed": true, "open": true}
)

// maxCheckedAhead is how far past the kernel's clock a printer's checked_at may be (a PC clock a little fast); later
// is left out rather than shown as a check in the future.
const maxCheckedAhead = 5 * time.Minute

// printerStatus is the stored form of one printer of a heartbeat.
func printerStatus(p heartbeatPrinter, now time.Time) map[string]any {
	st := p.Status
	if st != "ok" && st != "error" {
		st = "unknown"
	}
	out := map[string]any{"name": clip(p.Name, 64), "status": st, "error": clip(p.Error, 200)}
	if v, ok := p.Paper.(string); ok && hbPaper[v] {
		out["paper"] = v
	}
	if v, ok := p.Cover.(string); ok && hbCover[v] {
		out["cover"] = v
	}
	if v, ok := p.Online.(bool); ok {
		out["online"] = v
	}
	if v, ok := p.CheckedAt.(string); ok && len(v) <= 64 {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil && !t.After(now.Add(maxCheckedAhead)) {
			out["checked_at"] = t.UTC().Format(time.RFC3339)
		}
	}
	return out
}

// paperRanOut lists the printers whose paper is out now and was not in the device's previous heartbeat (a printer
// of the same name), in heartbeat order: each transition is told once (contract 0162 §1).
func paperRanOut(prev map[string]any, printers []map[string]any) []string {
	was := map[string]bool{}
	if ps, ok := prev["printers"].([]any); ok {
		for _, x := range ps {
			if p, ok := x.(map[string]any); ok && p["paper"] == "out" {
				if n, ok := p["name"].(string); ok {
					was[n] = true
				}
			}
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range printers {
		n, _ := p["name"].(string)
		if p["paper"] == "out" && !was[n] && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// noticePaperOut tells the outlet and head office about each printer that ran out of paper. It never fails the
// heartbeat: an error is logged.
func (s *Server) noticePaperOut(ctx context.Context, org, device string, before store.DeviceBefore, printers []map[string]any, now time.Time) {
	if !before.Found {
		return
	}
	for _, name := range paperRanOut(before.Status, printers) {
		err := s.Engine.NoticePaperOut(context.WithoutCancel(ctx), org, engine.PaperOut{Device: device, DeviceName: before.Name,
			DeviceCode: before.Code, Outlet: before.Outlet, Printer: name, At: now})
		if err != nil && s.Log != nil {
			s.Log("heartbeat: paper-out notice %s %s: %v", device, name, err)
		}
	}
}
