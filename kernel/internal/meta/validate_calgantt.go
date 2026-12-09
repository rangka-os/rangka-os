package meta

import "fmt"

// isDateType reports whether a field type is a calendar date: date or datetime (contract 0118 §1).
func isDateType(t string) bool { return t == "date" || t == "datetime" }

// ImplicitCalendarField is the field the calendar of a model without views.calendar uses: the first visible (not
// hidden) date or datetime field in field order, or "" (contract 0118 §1). A submittable document has none: its dates
// are for the books, so it shows a calendar only with views.calendar. web/app/calendar.js calendarSpec mirrors it.
func ImplicitCalendarField(raw map[string]any) string {
	if boolean(raw, "is_submittable") {
		return ""
	}
	for _, fv := range asList(raw["fields"]) {
		f := asMap(fv)
		if f == nil || boolean(f, "hidden") {
			continue
		}
		if isDateType(pyStr(f["type"])) {
			return pyStr(f["name"])
		}
	}
	return ""
}

// validateCalGantt checks views.calendar, views.gantt and a views.default that names them (contract 0118 §3;
// rangka_validate.py check_cal_gantt). Problems are reported in key order: calendar, gantt, default.
func validateCalGantt(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any) {
	views := asMap(m.Raw["views"])
	if views == nil {
		return
	}
	names := keys(fields)
	// field returns the named field of key k under where, or nil after reporting unknown_field
	field := func(where string, v map[string]any, k string) map[string]any {
		x, has := v[k]
		if !has {
			return nil
		}
		n := pyStr(x)
		f, ok := fields[n]
		if !ok {
			add("error", p, where+"/"+k, "unknown_field", fmt.Sprintf(`"%s" is not a field%s`, n, suggest(n, names)))
			return nil
		}
		return f
	}
	// dates checks start and end of a calendar or gantt: date or datetime fields of one type
	dates := func(where, view string, v map[string]any) {
		start, end := field(where, v, "start"), field(where, v, "end")
		for _, kv := range []struct {
			k string
			f map[string]any
		}{{"start", start}, {"end", end}} {
			if kv.f != nil && !isDateType(str(kv.f, "type")) {
				add("error", p, where+"/"+kv.k, "not_date", fmt.Sprintf(`"%s" is %s; %s dates need a date or datetime field`, pyStr(kv.f["name"]), pyStr(kv.f["type"]), view))
			}
		}
		if start != nil && end != nil && isDateType(str(start, "type")) && isDateType(str(end, "type")) && str(start, "type") != str(end, "type") {
			add("error", p, where+"/end", "date_mismatch", fmt.Sprintf(`start "%s" is %s and end "%s" is %s; use two fields of one type`,
				pyStr(start["name"]), pyStr(start["type"]), pyStr(end["name"]), pyStr(end["type"])))
		}
	}
	grouping := func(t string) bool { return t == "select" || t == "link" || t == "check" }
	if c := asMap(views["calendar"]); c != nil {
		dates("views/calendar", "calendar", c)
		field("views/calendar", c, "title")
		if f := field("views/calendar", c, "color_by"); f != nil && !grouping(str(f, "type")) {
			add("error", p, "views/calendar/color_by", "bad_color_by", fmt.Sprintf(`colours come from a select, link or check field; "%s" is %s`, pyStr(f["name"]), pyStr(f["type"])))
		}
	}
	if g := asMap(views["gantt"]); g != nil {
		dates("views/gantt", "gantt", g)
		field("views/gantt", g, "title")
		if f := field("views/gantt", g, "progress"); f != nil {
			if t := str(f, "type"); t != "int" && t != "float" && t != "percent" {
				add("error", p, "views/gantt/progress", "not_numeric", fmt.Sprintf(`"%s" is %s; progress needs an int, float or percent field (0 to 100)`, pyStr(f["name"]), pyStr(f["type"])))
			}
		}
		// a link waits for one task; a multilink (contract 0115) to the same model waits for each task it names
		if f := field("views/gantt", g, "depends_on"); f != nil && (str(f, "type") != "link" && str(f, "type") != "multilink" || pyStr(f["to"]) != m.Name) {
			add("error", p, "views/gantt/depends_on", "bad_depends_on", fmt.Sprintf(`"%s" must be a link or multilink field to %s (the tasks this one waits for)`, pyStr(f["name"]), m.Name))
		}
		if f := field("views/gantt", g, "group_by"); f != nil && !grouping(str(f, "type")) {
			add("error", p, "views/gantt/group_by", "bad_group_by", fmt.Sprintf(`gantt lanes need a select, link or check field; "%s" is %s`, pyStr(f["name"]), pyStr(f["type"])))
		}
	}
	switch d := views["default"]; {
	case d == "gantt" && asMap(views["gantt"]) == nil:
		add("warn", p, "views/default", "no_view", "views.default is gantt but the model has no views.gantt; the list opens instead")
	case d == "calendar" && asMap(views["calendar"]) == nil && ImplicitCalendarField(m.Raw) == "":
		add("warn", p, "views/default", "no_view", "views.default is calendar but the model has no views.calendar and no implicit calendar (a visible date or datetime field on a model that is not submittable); the list opens instead")
	}
}
