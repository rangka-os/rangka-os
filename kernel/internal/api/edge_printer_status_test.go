package api

import (
	"reflect"
	"testing"
	"time"
)

func TestPrinterStatusKeepsKnownValues(t *testing.T) {
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	on := true
	got := printerStatus(heartbeatPrinter{Name: "  Kasir 80 ", Status: "ok", Paper: "near_end", Cover: "open", Online: on,
		CheckedAt: "2026-12-16T09:59:30+07:00"}, now)
	want := map[string]any{"name": "Kasir 80", "status": "ok", "error": "", "paper": "near_end", "cover": "open", "online": true,
		"checked_at": "2026-12-16T02:59:30Z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	got = printerStatus(heartbeatPrinter{Name: "x", Status: "jammed", Paper: "OUT", Cover: true, Online: "true", CheckedAt: "2026-12-16T03:06:00Z"}, now)
	if !reflect.DeepEqual(got, map[string]any{"name": "x", "status": "unknown", "error": ""}) {
		t.Fatalf("unknown values kept: %v", got)
	}
	long := make([]byte, 65)
	for i := range long {
		long[i] = '1'
	}
	if got := printerStatus(heartbeatPrinter{CheckedAt: string(long)}, now); got["checked_at"] != nil {
		t.Fatalf("over-long checked_at kept: %v", got)
	}
}

func TestPaperRanOut(t *testing.T) {
	prev := map[string]any{"printers": []any{
		map[string]any{"name": "Dapur", "paper": "out"}, map[string]any{"name": "Kasir", "paper": "ok"}}}
	now := []map[string]any{{"name": "Dapur", "paper": "out"}, {"name": "Kasir", "paper": "out"}, {"name": "Bar", "paper": "out"},
		{"name": "Bar", "paper": "out"}, {"name": "Lain"}}
	if got := paperRanOut(prev, now); !reflect.DeepEqual(got, []string{"Kasir", "Bar"}) {
		t.Fatalf("got %v", got)
	}
	if got := paperRanOut(nil, []map[string]any{{"name": "Kasir", "paper": "out"}}); !reflect.DeepEqual(got, []string{"Kasir"}) {
		t.Fatalf("first heartbeat: %v", got)
	}
}
