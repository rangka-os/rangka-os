package engine

import "testing"

// Contract 0080 §8: the needs_auth memo holds one day only; a new day starts empty.
func TestDayMemoExpiresAtTheDayBoundary(t *testing.T) {
	var m dayMemo
	m.mark("2026-11-27", "o|c")
	if !m.seen("2026-11-27", "o|c") || m.seen("2026-11-27", "o|d") {
		t.Fatal("same day")
	}
	if m.seen("2026-11-28", "o|c") {
		t.Fatal("yesterday's key seen today")
	}
	m.mark("2026-11-28", "o|d")
	if len(m.keys) != 1 || m.seen("2026-11-27", "o|c") {
		t.Fatalf("old day kept: %v", m.keys)
	}
}
