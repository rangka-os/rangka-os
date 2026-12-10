package api

import (
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// The slot grid of a booking page (contract 0130 §1, §3), without a database.

func bookingTestPage() meta.PortalBooking {
	return meta.PortalBooking{Length: 60, Step: 30, Days: 7, Lead: 60, Capacity: 1, Hours: map[string][]meta.PortalWindow{
		"fri": {{Start: 9 * 60, End: 12 * 60}, {Start: 13 * 60, End: 15 * 60}},
		"sat": {{Start: 22 * 60, End: 1440}},
	}}
}

func TestBookingStarts(t *testing.T) {
	jkt, _ := time.LoadLocation("Asia/Jakarta")
	b := bookingTestPage()
	fri := time.Date(2026, 10, 30, 15, 0, 0, 0, jkt)
	got := bookingStarts(b, fri, 60)
	var want []string
	for _, s := range []string{"09:00", "09:30", "10:00", "10:30", "11:00", "13:00", "13:30", "14:00"} {
		want = append(want, "2026-10-30T"+s+":00+07:00")
	}
	if len(got) != len(want) {
		t.Fatalf("starts = %v", got)
	}
	for i, sl := range got {
		if sl.Start.Format(time.RFC3339) != want[i] || sl.End.Sub(sl.Start) != time.Hour {
			t.Fatalf("start %d = %v, want %s", i, sl, want[i])
		}
	}
	// a longer booking fits fewer starts; one longer than every window none
	if n := len(bookingStarts(b, fri, 150)); n != 2 {
		t.Fatalf("150-minute starts = %d", n)
	}
	if n := len(bookingStarts(b, fri, 200)); n != 0 {
		t.Fatalf("200-minute starts = %d", n)
	}
	// a window to 24:00 ends at the next midnight
	sat := bookingStarts(b, fri.AddDate(0, 0, 1), 60)
	if len(sat) != 3 || sat[2].End.Format(time.RFC3339) != "2026-11-01T00:00:00+07:00" {
		t.Fatalf("saturday = %v", sat)
	}
	if n := len(bookingStarts(b, fri.AddDate(0, 0, 2), 60)); n != 0 {
		t.Fatalf("sunday has no hours, got %d starts", n)
	}
}

func TestBookingDaysAndSlotOK(t *testing.T) {
	jkt, _ := time.LoadLocation("Asia/Jakarta")
	b := bookingTestPage()
	now := time.Date(2026, 10, 30, 10, 0, 0, 0, jkt) // a Friday
	days := bookingDays(b, now, map[string]bool{"2026-10-31": true})
	if len(days) != 1 || days[0] != "2026-10-30" { // the next Friday is day 8, outside 7 days
		t.Fatalf("days = %v", days)
	}
	b.Days = 8
	if days := bookingDays(b, now, nil); len(days) != 3 || days[1] != "2026-10-31" || days[2] != "2026-11-06" {
		t.Fatalf("days = %v", days)
	}
	ok := func(s string, length int) bool {
		st, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		_, good := bookingSlotOK(b, now, st, length, map[string]bool{"2026-11-06": true})
		return good
	}
	for s, want := range map[string]bool{
		"2026-10-30T11:00:00+07:00": true,  // the lead's edge
		"2026-10-30T04:00:00Z":      true,  // the same instant in UTC
		"2026-10-30T10:30:00+07:00": false, // inside the lead
		"2026-10-30T11:15:00+07:00": false, // off the step
		"2026-10-30T11:30:00+07:00": false, // runs past 12:00
		"2026-10-30T12:00:00+07:00": false, // the break
		"2026-10-31T23:00:00+07:00": true,
		"2026-11-01T10:00:00+07:00": false, // no hours
		"2026-11-06T09:00:00+07:00": false, // closed
		"2026-11-07T22:00:00+07:00": false, // past the days
	} {
		if got := ok(s, 60); got != want {
			t.Errorf("%s = %v, want %v", s, got, want)
		}
	}
	if !ok("2026-10-30T11:30:00+07:00", 30) {
		t.Error("a 30-minute booking at 11:30 fits")
	}
}

func TestBookingFree(t *testing.T) {
	jkt, _ := time.LoadLocation("Asia/Jakarta")
	at := func(h, m int) time.Time { return time.Date(2026, 10, 30, h, m, 0, 0, jkt) }
	spans := []bookingSpan{{at(11, 0), at(12, 0), "A"}, {at(11, 30), at(12, 30), "B"}}
	sl := bookingSlot{at(12, 0), at(13, 0)}
	if !bookingFree(spans, sl, "A", 1) || bookingFree(spans, sl, "B", 1) {
		t.Fatal("an end touching a start does not overlap; an hour into B does")
	}
	if bookingFree(spans, bookingSlot{at(11, 15), at(11, 45)}, "", 2) || !bookingFree(spans, bookingSlot{at(11, 15), at(11, 45)}, "", 3) {
		t.Fatal("without a resource every held booking counts toward the capacity")
	}
	if k := (bookingThing{Resource: "KR-1", Anchor: "CB-1"}).key("o", "m"); k != "rk_booking|o|m|r:KR-1" {
		t.Fatalf("key = %s", k)
	}
	if k := (bookingThing{Anchor: "CB-1"}).key("o", "m"); k != "rk_booking|o|m|a:CB-1" {
		t.Fatalf("key = %s", k)
	}
}
