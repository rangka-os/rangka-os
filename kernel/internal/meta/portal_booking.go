package meta

import (
	"strconv"
	"strings"
)

// Booking pages (contract 0130): an open page where a visitor books a service, on a resource, at a start of the page's
// slot grid. This file holds the slots of the page file; the routes are in api/portal_booking.go.

// Booking defaults and bounds (contract 0130 §1, Limits).
const (
	PortalBookingLength     = 60
	PortalBookingMinMinutes = 5
	PortalBookingMaxMinutes = 720
	PortalBookingDays       = 30
	PortalBookingMaxDays    = 180
	PortalBookingLead       = 60
	PortalBookingMaxLead    = 10080
	PortalBookingCancel     = 120
	PortalBookingMaxCancel  = 10080
	PortalBookingMaxCap     = 100
	PortalBookingDailyMax   = 200
)

// PortalWeekdays are the keys of slots.hours, Monday first; index i is time.Weekday (i+1)%7.
var PortalWeekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// PortalWindow is one opening window of a day, in minutes after midnight; End may be 1440 (24:00).
type PortalWindow struct{ Start, End int }

// PortalBooking is the booking slots of a page.
type PortalBooking struct {
	ServiceModel, ServiceField, ServiceTitle, ServiceDuration, ServicePrice, ServiceFilter string
	ResourceModel, ResourceField, ResourceTitle, ResourceFilter, ResourceAnchor            string
	ResourceAny                                                                            bool
	Start, End                                                                             string
	Length, Step, Days, Lead, Capacity, CancelBefore                                       int
	Hours                                                                                  map[string][]PortalWindow // weekday key -> windows, valid ones only
	ClosedModel, ClosedDate                                                                string
}

// HasService and HasResource report whether the page declares those slots.
func (b PortalBooking) HasService() bool  { return b.ServiceModel != "" }
func (b PortalBooking) HasResource() bool { return b.ResourceModel != "" }

// ParsePortalWindow reads "HH:MM-HH:MM" (24:00 allowed as an end). ok is false for any other shape or an end not
// after the start.
func ParsePortalWindow(s string) (PortalWindow, bool) {
	a, b, found := strings.Cut(s, "-")
	if !found {
		return PortalWindow{}, false
	}
	start, ok1 := portalClock(a, false)
	end, ok2 := portalClock(b, true)
	if !ok1 || !ok2 || end <= start {
		return PortalWindow{}, false
	}
	return PortalWindow{start, end}, true
}

// portalClock is "HH:MM" in minutes; "24:00" only when end.
func portalClock(s string, end bool) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	h, err1 := strconv.Atoi(s[:2])
	m, err2 := strconv.Atoi(s[3:])
	if err1 != nil || err2 != nil || s[0] == '+' || s[3] == '+' || m < 0 || m > 59 || h < 0 {
		return 0, false
	}
	if h == 24 && m == 0 && end {
		return 1440, true
	}
	if h > 23 {
		return 0, false
	}
	return h*60 + m, true
}

// bounded is raw[k] when it is given and within [lo, hi], else def (the schema refuses the rest).
func bounded(raw map[string]any, k string, lo, hi, def int) int {
	if _, has := raw[k]; !has {
		return def
	}
	if n := integer(raw, k); n >= lo && n <= hi {
		return n
	}
	return def
}

// parseBooking reads the booking slots (service, resource, slots, closed, cancel_before) of a page file.
func parseBooking(p *Portal, raw map[string]any) {
	b := PortalBooking{Length: PortalBookingLength, Days: PortalBookingDays, Lead: PortalBookingLead, Capacity: 1,
		CancelBefore: PortalBookingCancel, Hours: map[string][]PortalWindow{}}
	if s := asMap(raw["service"]); s != nil {
		b.ServiceModel, b.ServiceField, b.ServiceTitle = str(s, "model"), str(s, "field"), str(s, "title")
		b.ServiceDuration, b.ServicePrice, b.ServiceFilter = str(s, "duration"), str(s, "price"), str(s, "filter")
	}
	if r := asMap(raw["resource"]); r != nil {
		b.ResourceModel, b.ResourceField, b.ResourceTitle = str(r, "model"), str(r, "field"), str(r, "title")
		b.ResourceFilter, b.ResourceAnchor, b.ResourceAny = str(r, "filter"), str(r, "anchor"), boolean(r, "any")
	}
	if sl := asMap(raw["slots"]); sl != nil {
		b.Start, b.End = str(sl, "start"), str(sl, "end")
		b.Length = bounded(sl, "length", PortalBookingMinMinutes, PortalBookingMaxMinutes, PortalBookingLength)
		b.Step = bounded(sl, "step", PortalBookingMinMinutes, PortalBookingMaxMinutes, b.Length)
		b.Days = bounded(sl, "days", 1, PortalBookingMaxDays, PortalBookingDays)
		b.Lead = bounded(sl, "lead", 0, PortalBookingMaxLead, PortalBookingLead)
		b.Capacity = bounded(sl, "capacity", 1, PortalBookingMaxCap, 1)
		hours := asMap(sl["hours"])
		for _, day := range PortalWeekdays {
			for _, w := range strList(hours[day]) {
				if win, ok := ParsePortalWindow(w); ok {
					b.Hours[day] = append(b.Hours[day], win)
				}
			}
		}
	}
	if c := asMap(raw["closed"]); c != nil {
		b.ClosedModel, b.ClosedDate = str(c, "model"), str(c, "date")
	}
	b.CancelBefore = bounded(raw, "cancel_before", 0, PortalBookingMaxCancel, PortalBookingCancel)
	p.Booking = b
	if p.Type == "booking" && p.DailyMax == 0 {
		p.DailyMax = PortalBookingDailyMax
	}
}
