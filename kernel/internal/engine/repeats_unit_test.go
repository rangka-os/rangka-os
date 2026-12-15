package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Copy days are anchored to start_on (contract 0144 §3): a 31st repeats monthly on the last day of shorter months
// and comes back to the 31st, in common and leap years; every frequency has its own step.
func TestRepeatDays(t *testing.T) {
	cases := []struct {
		start, freq string
		want        []string
	}{
		{"2027-01-31", "monthly", []string{"2027-01-31", "2027-02-28", "2027-03-31", "2027-04-30", "2027-05-31"}},
		{"2028-01-31", "monthly", []string{"2028-01-31", "2028-02-29", "2028-03-31"}},
		{"2026-11-30", "monthly", []string{"2026-11-30", "2026-12-30", "2027-01-30", "2027-02-28", "2027-03-30"}},
		{"2027-01-31", "quarterly", []string{"2027-01-31", "2027-04-30", "2027-07-31", "2027-10-31"}},
		{"2027-08-31", "half_yearly", []string{"2027-08-31", "2028-02-29", "2028-08-31"}},
		{"2028-02-29", "yearly", []string{"2028-02-29", "2029-02-28", "2030-02-28", "2031-02-28", "2032-02-29"}},
		{"2026-12-30", "weekly", []string{"2026-12-30", "2027-01-06", "2027-01-13"}},
		{"2026-12-30", "daily", []string{"2026-12-30", "2026-12-31", "2027-01-01"}},
	}
	for _, c := range cases {
		for k, want := range c.want {
			if got := RepeatDay(c.start, c.freq, k); got != want {
				t.Errorf("%s %s copy %d: %s, want %s", c.freq, c.start, k, got, want)
			}
		}
	}
	if RepeatDay("2027-02-30", "monthly", 1) != "" || RepeatDay("2027-01-31", "fortnightly", 1) != "" {
		t.Fatal("a bad day or frequency gave a day")
	}
}

// The next copy from a day: the first one on or after it, never copy 0, "" past the end day.
func TestRepeatNext(t *testing.T) {
	cases := []struct {
		start, freq, end string
		seq              int
		from             string
		wantSeq          int
		wantDay          string
	}{
		{"2027-01-31", "monthly", "", 1, "2027-01-31", 1, "2027-02-28"},
		{"2027-01-31", "monthly", "", 1, "2027-03-01", 2, "2027-03-31"},
		{"2027-01-31", "monthly", "", 1, "2027-03-31", 2, "2027-03-31"},
		{"2027-01-31", "monthly", "2027-03-30", 1, "2027-03-01", 2, ""},
		{"2027-01-31", "monthly", "2027-03-31", 1, "2027-03-01", 2, "2027-03-31"},
		{"2020-01-01", "daily", "", 1, "2027-06-15", 2722, "2027-06-15"},
		{"2027-01-31", "monthly", "", 3, "", 3, "2027-04-30"},
		{"2027-01-31", "monthly", "", 5, "2027-02-01", 5, "2027-06-30"},
	}
	for _, c := range cases {
		seq, day := RepeatNext(c.start, c.freq, c.end, c.seq, c.from)
		if day != c.wantDay || (day != "" && seq != c.wantSeq) {
			t.Errorf("%+v: %d %q", c, seq, day)
		}
	}
	at := RepeatAt("2027-02-28", time.FixedZone("WIB", 7*3600))
	if at == nil || at.UTC().Format(time.RFC3339) != "2027-02-27T17:00:00Z" {
		t.Fatalf("due at %v", at)
	}
}

// A copy carries the fields a person writes, moves every date by k cycles from its own value (in rows too), and
// leaves out computed, read-only, datetime and file fields and the workflow field (contract 0144 §4).
func TestRepeatCopyFields(t *testing.T) {
	reg := &meta.Registry{Models: map[string]*meta.Model{}, Installed: map[string]bool{"billing": true}}
	line := &meta.Model{Name: "inv_line", App: "billing", IsChild: true, Fields: []*meta.Field{{Name: "item", Type: "data"}, {Name: "period_end", Type: "date"},
		{Name: "amount", Type: "currency", Compute: "1"}}}
	inv := &meta.Model{Name: "inv", App: "billing", IsSubmittable: true, Workflow: &meta.Workflow{Field: "stage"}, Fields: []*meta.Field{
		{Name: "customer", Type: "link"}, {Name: "posting_date", Type: "date"}, {Name: "due_date", Type: "date"},
		{Name: "lines", Type: "table", Of: "inv_line"}, {Name: "total", Type: "currency", Compute: "sum"},
		{Name: "paid_amount", Type: "currency", ReadOnly: true}, {Name: "sent_at", Type: "datetime"}, {Name: "scan", Type: "attach"},
		{Name: "stage", Type: "select"}, {Name: "notes", Type: "text"}}}
	reg.Models["inv"], reg.Models["inv_line"] = inv, line
	tpl := store.Record{"name": "INV-1", "docstatus": int64(1), "customer": "C-1", "posting_date": "2027-01-31", "due_date": "2027-02-14",
		"total": 100, "paid_amount": 100, "sent_at": "2027-01-31T03:00:00Z", "scan": "f.pdf", "stage": "paid", "notes": "Retainer",
		"lines": []any{map[string]any{"name": "row1", "parent": "INV-1", "item": "Jasa", "period_end": time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC), "amount": 100}}}
	e := &Engine{}
	got := e.RepeatCopy(reg, inv, tpl, "monthly", 1)
	want := map[string]any{"customer": "C-1", "posting_date": "2027-02-28", "due_date": "2027-03-14", "notes": "Retainer"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	for _, k := range []string{"name", "docstatus", "total", "paid_amount", "sent_at", "scan", "stage"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s copied", k)
		}
	}
	rows, _ := got["lines"].([]any)
	if len(rows) != 1 {
		t.Fatalf("lines %v", got["lines"])
	}
	row := rows[0].(map[string]any)
	if row["item"] != "Jasa" || row["period_end"] != "2027-02-28" || row["name"] != nil || row["amount"] != nil {
		t.Fatalf("row %v", row)
	}
	if two := e.RepeatCopy(reg, inv, tpl, "monthly", 2); two["posting_date"] != "2027-03-31" || two["due_date"] != "2027-04-14" {
		t.Fatalf("copy 2: %v", two)
	}
}

// A reminder's time is a wall time in the member's zone, or an instant with an offset (contract 0145 §3).
func TestParseRemindAt(t *testing.T) {
	jayapura, _ := time.LoadLocation("Asia/Jayapura")
	for in, want := range map[string]string{
		"2026-10-31T09:00":          "2026-10-31T00:00:00Z",
		"2026-10-31T09:00:30":       "2026-10-31T00:00:30Z",
		"2026-10-31 09:00":          "2026-10-31T00:00:00Z",
		"2026-10-31T09:00:00+07:00": "2026-10-31T02:00:00Z",
		" 2026-10-31T09:00Z ":       "2026-10-31T09:00:00Z",
	} {
		got, ok := ParseRemindAt(strings.TrimSpace(in), jayapura)
		if !ok || got.UTC().Format(time.RFC3339) != want {
			t.Errorf("%q: %v %v, want %s", in, got.UTC(), ok, want)
		}
	}
	for _, bad := range []string{"", "besok", "31/10/2026 09:00", "2026-10-31"} {
		if _, ok := ParseRemindAt(bad, jayapura); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}
