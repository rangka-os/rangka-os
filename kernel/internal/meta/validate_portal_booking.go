package meta

import (
	"fmt"
	"sort"
	"strings"
)

// bookingPage checks a booking page (contract 0130 §1): anchor, service, resource, slots, closed dates, note, status,
// visitor and receipt. The same checks, in the same order, as check_booking in rangka_validate.py.
func (v *validator) bookingPage(p *Portal, m *Model, all map[string]vis) {
	path, raw := p.Doc.Path, p.Raw
	typeErr := func(where, name, want, got string) {
		v.rep.extra("error", path, where, "portal_field_type", fmt.Sprintf(`%s "%s" must be %s, not %s`, where, name, want, got))
	}
	model := func(where string, x any) *Model {
		name, ok := x.(string)
		if !ok {
			return nil
		}
		if mv, ok := all[name]; ok {
			return mv.m
		}
		v.rep.extra("error", path, where, "portal_unknown_model", fmt.Sprintf(`"%s" is not a model%s`, name, suggest(name, keys(all))))
		return nil
	}
	if _, has := raw["anchor"]; has {
		v.portalAnchor(p, m, all, typeErr, portalText)
	}
	// service and resource: a model, the booking's link to it, its text title
	for _, slot := range []string{"service", "resource"} {
		e := asMap(raw[slot])
		if e == nil {
			continue
		}
		sm := model(slot+"/model", e["model"])
		if sm == nil {
			continue
		}
		if f := v.portalField(path, slot+"/field", m, e["field"]); f != nil && (f.Type != "link" || f.To != sm.Name) {
			typeErr(slot+"/field", f.Name, "a link to "+sm.Name, f.Type)
		}
		if f := v.portalField(path, slot+"/title", sm, e["title"]); f != nil && !portalText(f.Type) {
			typeErr(slot+"/title", f.Name, "a text field", f.Type)
		}
		if slot == "service" {
			if f := v.portalField(path, "service/duration", sm, e["duration"]); f != nil && f.Type != "int" {
				typeErr("service/duration", f.Name, "an int field (minutes)", f.Type)
			}
			if f := v.portalField(path, "service/price", sm, e["price"]); f != nil && !f.IsNumeric() {
				typeErr("service/price", f.Name, "a number field", f.Type)
			}
			continue
		}
		if an, ok := e["anchor"].(string); ok {
			if _, anchored := raw["anchor"]; !anchored {
				v.rep.extra("error", path, "resource/anchor", "portal_slot_missing", `"resource.anchor" needs the page's "anchor"`)
			} else if f := v.portalField(path, "resource/anchor", sm, an); f != nil && (f.Type != "link" || f.To != p.AnchorModel) {
				typeErr("resource/anchor", f.Name, "a link to "+p.AnchorModel, f.Type)
			}
		}
	}
	if sl := asMap(raw["slots"]); sl != nil {
		for _, k := range []string{"start", "end"} {
			if f := v.portalField(path, "slots/"+k, m, sl[k]); f != nil && f.Type != "datetime" {
				typeErr("slots/"+k, f.Name, "a datetime field", f.Type)
			}
		}
		v.bookingHours(p, asMap(sl["hours"]))
	}
	if c := asMap(raw["closed"]); c != nil {
		if cm := model("closed/model", c["model"]); cm != nil {
			if f := v.portalField(path, "closed/date", cm, c["date"]); f != nil && f.Type != "date" {
				typeErr("closed/date", f.Name, "a date field", f.Type)
			}
		}
	}
	if f := v.portalField(path, "note", m, raw["note"]); f != nil && !portalText(f.Type) {
		typeErr("note", f.Name, "a text field", f.Type)
	}
	if f := v.portalField(path, "status/field", m, p.StatusField); f != nil {
		if f.Type != "select" {
			typeErr("status/field", f.Name, "a select field", f.Type)
		} else {
			vals := append([]string{}, p.StatusOpen...)
			if p.StatusCancel != "" {
				vals = append(vals, p.StatusCancel)
			}
			for _, s := range vals {
				if f.Option(s) == nil {
					v.rep.extra("error", path, "status", "portal_unknown_field", fmt.Sprintf(`"%s" is not an option of %s.%s`, s, m.Name, f.Name))
				}
			}
		}
	}
	v.visitor(p, m, typeErr)
	if ph := asMap(asMap(raw["visitor"])["phone"]); ph == nil || ph["required"] != true {
		v.rep.extra("error", path, "visitor", "portal_visitor_contact", "booking pages need a required visitor.phone: a booking is kept or moved over the phone")
	}
	for i, x := range asList(raw["receipt"]) {
		v.portalField(path, fmt.Sprintf("receipt/%d", i), m, x)
	}
	// consent and notify as on an intake page (contract 0129 §3, §4 beside 0130): a booking writes the visitor's name,
	// phone and note
	if _, has := raw["consent"]; !has {
		if personal := portalPersonal(p, m, v.overlayPersonal(m.Name)); len(personal) > 0 {
			v.rep.extra("warning", path, "(root)", "portal_personal_consent", fmt.Sprintf(`the page writes personal fields (%s); declare consent so the visitor agrees before sending`, strings.Join(personal, ", ")))
		}
	}
}

// bookingHours checks slots.hours (portal_booking_hours): each window parses with its end after its start, the windows
// of a day do not overlap, and without a service at least one window is as long as slots.length.
func (v *validator) bookingHours(p *Portal, hours map[string]any) {
	path := p.Doc.Path
	longest := 0
	for _, day := range PortalWeekdays {
		var wins []PortalWindow
		for i, x := range asList(hours[day]) {
			s, _ := x.(string)
			w, ok := ParsePortalWindow(s)
			if !ok {
				v.rep.extra("error", path, fmt.Sprintf("slots/hours/%s/%d", day, i), "portal_booking_hours", fmt.Sprintf(`"%s" is not a window HH:MM-HH:MM that ends after it starts`, s))
				continue
			}
			wins = append(wins, w)
			if w.End-w.Start > longest {
				longest = w.End - w.Start
			}
		}
		sort.SliceStable(wins, func(i, j int) bool { return wins[i].Start < wins[j].Start })
		for i := 1; i < len(wins); i++ {
			if wins[i].Start < wins[i-1].End {
				v.rep.extra("error", path, "slots/hours/"+day, "portal_booking_hours", fmt.Sprintf("the windows of %s overlap", day))
				break
			}
		}
	}
	if b := p.Booking; !b.HasService() && longest > 0 && longest < b.Length {
		v.rep.extra("error", path, "slots/hours", "portal_booking_hours", fmt.Sprintf("no window is as long as slots.length (%d minutes)", b.Length))
	}
}
