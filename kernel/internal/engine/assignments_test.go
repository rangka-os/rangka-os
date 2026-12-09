package engine

import (
	"strings"
	"testing"
)

// The input rules and notice texts of contract 0113 §3 and §5 that need no database.
func TestAssignmentInput(t *testing.T) {
	for _, c := range []struct{ in, want, code string }{
		{"", "", ""},
		{" 2026-12-12 ", "2026-12-12", ""},
		{"2026-12-09", "2026-12-09", ""}, // today
		{"2026-12-08", "", "due_in_past"},
		{"2026-02-30", "", "invalid"},
		{"12/12/2026", "", "invalid"},
	} {
		got, err := precheckAssignDue(c.in, "2026-12-09")
		code := ""
		if ve, ok := err.(*ValidationError); ok {
			code = ve.Errors[0].Code
		}
		if got != c.want || code != c.code {
			t.Errorf("due %q: %q %q, want %q %q", c.in, got, code, c.want, c.code)
		}
	}
	if n, err := precheckAssignNote(" a\r\nb​ "); err != nil || n != "a\nb" {
		t.Errorf("note normalised: %q %v", n, err)
	}
	if _, err := precheckAssignNote(strings.Repeat("é", AssignNoteMax)); err != nil {
		t.Errorf("500 characters fit: %v", err)
	}
	if _, err := precheckAssignNote(strings.Repeat("a", AssignNoteMax+1)); err == nil {
		t.Error("501 characters fit")
	}
}

func TestAssignmentNoticeText(t *testing.T) {
	if s := AssignDueText("2026-12-12"); s != "12 Des 2026" {
		t.Errorf("due text: %q", s)
	}
	if s := assignNoticeText("2026-01-05", "Cek  stok\nbesok", "Tenggat", false); s != "Tenggat 5 Jan 2026. Cek stok besok" {
		t.Errorf("text: %q", s)
	}
	if s := assignNoticeText("", "", "Tenggat", false); s != "" {
		t.Errorf("empty: %q", s)
	}
	if s := assignNoticeText("", "buka https://contoh.id/x atau contoh.com/masuk", "Tenggat", true); strings.Contains(s, "contoh") {
		t.Errorf("assistant's links kept: %q", s)
	}
	if s := assignNoticeText("", strings.Repeat("a", 300), "Tenggat", false); len([]rune(s)) > assignExcerpt {
		t.Errorf("not cut: %d", len([]rune(s)))
	}
}
