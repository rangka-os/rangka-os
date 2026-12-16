package meta

import (
	"fmt"
	"strings"
)

// portalRefused are field types a portal page never shows (contract 0073 §2).
var portalRefused = map[string]bool{"attach": true, "image": true, "json": true, "signature": true, "geo": true,
	"dynamic_link": true, "table": true, "password": true, "richtext": true, "heading": true}

// portalIntakeRefused are the types an intake page refuses beyond portalRefused: a visitor cannot fill them from a
// public form (contract 0109 §4). Mirrors PORTAL_INTAKE_REFUSED in rangka_validate.py.
var portalIntakeRefused = map[string]bool{"link": true, "multilink": true, "multiselect": true, "daterange": true, "money": true, "markdown": true, "barcode": true}

// validatePortals checks portal page files (contract 0073 "Validation"): the same checks as check_portals in
// rangka_validate.py.
func (v *validator) validatePortals() {
	all := v.allModels()
	roles := map[string]bool{"owner": true}
	for _, a := range v.reg.Apps {
		for _, r := range a.Roles {
			roles[r] = true
		}
	}
	seen := map[string]string{}
	unitType := map[string]string{} // the first unit page's type by name, for a site page that replaces it
	for _, p := range v.reg.portalFiles {
		first, dup := "", false
		if p.App != "" { // the site is never a second unit: its page replaces (contract 0129 §1)
			first, dup = seen[p.Name]
			if !dup {
				seen[p.Name] = p.App
				unitType[p.Name] = p.Type
			}
		}
		if v.skip(p.App) {
			continue
		}
		if dup {
			v.rep.extra("error", p.Doc.Path, "(root)", "duplicate_portal", fmt.Sprintf(`portal page "%s" is already shipped by %s; page names are unique per site`, p.Name, first))
			continue
		}
		if p.App == "" {
			t, ok := p.Raw["type"].(string)
			if ok && t != "intake" && t != "page" { // a form (contract 0129 §1) or a web page (contract 0158 §1)
				v.rep.extra("error", p.Doc.Path, "type", "portal_site_type", fmt.Sprintf(`a site portal page must be an intake or web page, not %s; catalogues and order pages come with a module`, t))
				continue
			}
			if ut, found := unitType[p.Name]; found && t == "page" && ut != "page" {
				v.rep.extra("error", p.Doc.Path, "(root)", "portal_site_type", fmt.Sprintf(`site page "%s" replaces %s's %s page; a site web page may only replace a web page`, p.Name, seen[p.Name], ut))
				continue
			}
			if ut, found := unitType[p.Name]; found && t != "page" && ut != "intake" {
				v.rep.extra("error", p.Doc.Path, "(root)", "portal_site_type", fmt.Sprintf(`site page "%s" replaces %s's %s page; a site page may only replace an intake page`, p.Name, seen[p.Name], ut))
				continue
			}
		}
		v.portal(p, all, roles)
	}
	v.webHomes() // contract 0158 §1
}

func (v *validator) portal(p *Portal, all map[string]vis, roles map[string]bool) {
	d, raw, path := p.Doc, p.Raw, p.Doc.Path
	v.schemaErr("portal", d)
	if t, ok := raw["type"].(string); ok && !PortalBuilt[t] && contains(PortalTypes, t) {
		v.rep.extra("error", path, "type", "portal_type_unbuilt", fmt.Sprintf(`page type "%s" is reserved and not built yet; use document`, t))
	}
	for _, slot := range []string{"share", "notify"} {
		if slot == "notify" && !portalSlots[portalKey(p.Type)]["notify"] {
			continue // reported as portal_slot_unused
		}
		for i, r := range strList(raw[slot]) {
			if !roles[r] {
				v.rep.extra("error", path, fmt.Sprintf("%s/%d", slot, i), "portal_unknown_role", fmt.Sprintf(`role "%s" is not a role of any module or app%s`, r, suggest(r, keys(roles))))
			}
		}
	}
	if p.Type == "page" { // a web page has no model (contract 0158 §1)
		ok := v.portalSlots(p)
		if _, has := raw["model"]; has {
			v.rep.extra("error", path, "model", "portal_slot_unused", `"model" is not a slot of page pages`)
		}
		if ok {
			v.webPage(p)
		}
		return
	}
	mv, ok := all[p.Model]
	if _, has := raw["model"].(string); has && !ok {
		v.rep.extra("error", path, "model", "portal_unknown_model", fmt.Sprintf(`"%s" is not a model%s`, p.Model, suggest(p.Model, keys(all))))
	}
	if !v.portalSlots(p) || !ok {
		return
	}
	m := mv.m
	if p.Type == "order_page" || p.Type == "catalogue" {
		v.menuPage(p, m, all)
		return
	}
	if p.Type == "intake" {
		v.intakePage(p, m, all)
		return
	}
	if p.Type == "booking" {
		v.bookingPage(p, m, all)
		return
	}
	if f := v.portalField(path, "customer", m, raw["customer"]); f != nil && f.Type != "link" {
		v.rep.extra("error", path, "customer", "portal_field_type", fmt.Sprintf(`customer "%s" must be a link field, not %s`, f.Name, f.Type))
	}
	if f := v.portalField(path, "amount", m, raw["amount"]); f != nil && !f.IsNumeric() {
		v.rep.extra("error", path, "amount", "portal_field_type", fmt.Sprintf(`amount "%s" must be a number field, not %s`, f.Name, f.Type))
	}
	if f := v.portalField(path, "due", m, raw["due"]); f != nil && f.Type != "date" && f.Type != "datetime" {
		v.rep.extra("error", path, "due", "portal_field_type", fmt.Sprintf(`due "%s" must be a date field, not %s`, f.Name, f.Type))
	}
	for i, x := range asList(raw["fields"]) {
		if _, ok := x.(string); !ok {
			v.rep.extra("error", path, fmt.Sprintf("fields/%d", i), "portal_field_type", "fields of a document page are field names")
			continue
		}
		v.portalField(path, fmt.Sprintf("fields/%d", i), m, x)
	}
	if l := asMap(raw["lines"]); l != nil {
		if fn, ok := l["field"].(string); ok {
			f := m.Field(fn)
			switch {
			case f == nil:
				v.rep.extra("error", path, "lines/field", "portal_unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, fn, m.Name))
			case f.Type != "table":
				v.rep.extra("error", path, "lines/field", "portal_field_type", fmt.Sprintf(`lines "%s" must be a table field, not %s`, fn, f.Type))
			default:
				if cv, ok := all[f.Of]; ok {
					for i, x := range asList(l["columns"]) {
						v.portalField(path, fmt.Sprintf("lines/columns/%d", i), cv.m, x)
					}
				}
			}
		}
	}
	if pn, ok := raw["print"].(string); ok {
		found := false
		for _, pf := range v.reg.printFiles {
			if pf.Name == pn && pf.Model == m.Name {
				found = true
			}
		}
		if !found {
			v.rep.extra("error", path, "print", "portal_print_model", fmt.Sprintf(`"%s" is not a print format of %s`, pn, m.Name))
		}
		for _, pf := range v.reg.printFiles {
			if pf.Name == pn && pf.Model == m.Name && !PortalPrintAnchored(pf) {
				v.rep.extra("error", path, "print", "portal_print_related", fmt.Sprintf(`print "%s" has a related list not matched on the document name; a portal page cannot show it`, pn))
				break
			}
		}
	}
	pay := asMap(raw["payment"])
	if pay == nil {
		return
	}
	pmn, _ := pay["model"].(string)
	pv, ok := all[pmn]
	if !ok {
		if _, has := pay["model"].(string); has {
			v.rep.extra("error", path, "payment/model", "portal_unknown_model", fmt.Sprintf(`"%s" is not a model%s`, pmn, suggest(pmn, keys(all))))
		}
		return
	}
	if f := v.portalField(path, "payment/link", pv.m, pay["link"]); f != nil && (f.Type != "link" || f.To != m.Name) {
		v.rep.extra("error", path, "payment/link", "portal_field_type", fmt.Sprintf(`payment link "%s" must be a link to %s`, f.Name, m.Name))
	}
	for i, x := range asList(pay["fields"]) {
		v.portalField(path, fmt.Sprintf("payment/fields/%d", i), pv.m, x)
	}
	if f := v.portalField(path, "payment/qris", pv.m, pay["qris"]); f != nil && f.Type != "text" && f.Type != "data" {
		v.rep.extra("error", path, "payment/qris", "portal_field_type", fmt.Sprintf(`qris "%s" must be a text field, not %s`, f.Name, f.Type))
	}
	for i, x := range asList(pay["qris_label"]) {
		v.portalField(path, fmt.Sprintf("payment/qris_label/%d", i), pv.m, x)
	}
}

// portalField checks one field a page shows: it exists, is not hidden from anyone, and is of a type a page shows.
// It returns the field when it exists (x a string), else nil.
func (v *validator) portalField(path, where string, m *Model, x any) *Field {
	name, ok := x.(string)
	if !ok {
		return nil
	}
	f := m.Field(name)
	if f == nil {
		v.rep.extra("error", path, where, "portal_unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, name, m.Name))
		return nil
	}
	// a masked field (mask_for, contract 0143) is limited by role like a hidden one: a customer holds none of the roles
	hiddenFor := len(strList(f.Raw["hidden_for"])) > 0 || len(strList(f.Raw["mask_for"])) > 0
	if base := f.MoneyOf(); base != "" { // an IDR twin follows its money field
		if bf := m.Field(base); bf != nil && (len(strList(bf.Raw["hidden_for"])) > 0 || len(strList(bf.Raw["mask_for"])) > 0) {
			hiddenFor = true
		}
	}
	if hiddenFor || boolean(f.Raw, "hidden") {
		v.rep.extra("error", path, where, "portal_field_hidden", fmt.Sprintf(`"%s" of %s is hidden in the app; a portal page never shows it`, name, m.Name))
	}
	if portalRefused[f.Type] {
		v.rep.extra("error", path, where, "portal_field_type", fmt.Sprintf(`"%s" is a %s field; a portal page does not show %s fields`, name, f.Type, f.Type))
	}
	return f
}

// The slot tables mirror PORTAL_SLOT_ORDER, PORTAL_SLOTS, PORTAL_NEED and PORTAL_LINES in rangka_validate.py
// (contract 0073 §1, §9, 0109 §1, 0130 §1). A reserved type is held to the document rules until it is built.
var (
	portalSlotOrder = []string{"customer", "amount", "due", "fields", "print", "payment", "anchor", "menu", "guest", "note", "status",
		"options", "requests", "estimate", "session", "index", "visitor", "fulfilment", "receipt", "intro", "prefill", "thanks",
		"daily_max", "service", "resource", "slots", "closed", "cancel_before", "lifetime_days", "lines", "attachments", "consent", "notify",
		"home", "nav", "seo", "blocks", "blog"}
	portalSlots = map[string]map[string]bool{
		"document": slotSet("customer", "amount", "due", "fields", "print", "payment", "lines", "lifetime_days"),
		"order_page": slotSet("anchor", "menu", "lines", "guest", "note", "status", "options", "requests", "estimate", "session",
			"visitor", "lifetime_days"),
		"catalogue": slotSet("index", "anchor", "menu", "lines", "options", "visitor", "fulfilment", "note", "status", "estimate", "receipt"),
		"intake":    slotSet("anchor", "visitor", "fields", "prefill", "intro", "thanks", "daily_max", "attachments", "consent", "notify"),
		"booking": slotSet("anchor", "visitor", "note", "status", "receipt", "daily_max", "service", "resource", "slots", "closed",
			"cancel_before", "consent", "notify"),
		"page": slotSet("home", "nav", "seo", "blocks", "blog"), // contract 0158 §1
	}
	portalNeed = map[string][]string{"document": {}, "order_page": {"anchor", "menu", "lines", "status"},
		"catalogue": {"menu", "lines", "status", "visitor"}, "intake": {"fields", "thanks"}, "booking": {"slots", "status", "visitor"}, "page": {"blocks"}}
	portalLineSlots = map[string][2][]string{ // need, unused
		"document":   {{"columns"}, {"item", "qty", "note", "key", "later"}},
		"order_page": {{"item", "qty"}, {"columns"}},
		"catalogue":  {{"item", "qty"}, {"columns", "later"}},
	}
)

func slotSet(k ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range k {
		m[s] = true
	}
	return m
}

// portalKey is the slot-table key of a page type.
func portalKey(t string) string {
	if _, ok := portalSlots[t]; ok {
		return t
	}
	return "document"
}

// portalSlots checks that a page fills the slots of its type and none of another (portal_slot_missing,
// portal_slot_unused, portal_slot_conflict), and the document lifetime cap. It reports whether the slot checks can
// go on.
func (v *validator) portalSlots(p *Portal) bool {
	raw, path := p.Raw, p.Doc.Path
	if _, ok := raw["type"].(string); !ok {
		return false
	}
	key := portalKey(p.Type)
	allowed, need := portalSlots[key], portalNeed[key]
	lines := asMap(raw["lines"])
	if key == "document" {
		if n := integer(raw, "lifetime_days"); n > PortalMaxLifetimeDays {
			v.rep.extra("error", path, "lifetime_days", "schema", fmt.Sprintf("a document link lives at most %d days", PortalMaxLifetimeDays))
		}
	}
	okay := true
	for _, k := range portalSlotOrder {
		if _, has := raw[k]; has && !allowed[k] {
			v.rep.extra("error", path, k, "portal_slot_unused", fmt.Sprintf(`"%s" is not a slot of %s pages`, k, p.Type))
		}
	}
	for _, k := range need {
		if _, has := raw[k]; !has {
			v.rep.extra("error", path, "(root)", "portal_slot_missing", fmt.Sprintf(`%s pages need "%s"`, p.Type, k))
			okay = false
		}
	}
	if ls, ok := portalLineSlots[key]; ok && lines != nil {
		for _, k := range ls[1] {
			if _, has := lines[k]; has {
				v.rep.extra("error", path, "lines/"+k, "portal_slot_unused", fmt.Sprintf(`"lines.%s" is not a slot of %s pages`, k, p.Type))
			}
		}
		for _, k := range ls[0] {
			if _, has := lines[k]; !has {
				v.rep.extra("error", path, "lines", "portal_slot_missing", fmt.Sprintf(`%s pages need "lines.%s"`, p.Type, k))
				okay = false
			}
		}
	}
	visitor := asMap(raw["visitor"])
	if a := asMap(raw["anchor"]); a != nil && allowed["anchor"] {
		for _, k := range []string{"model", "field"} {
			if _, has := a[k]; !has {
				v.rep.extra("error", path, "anchor", "portal_slot_missing", fmt.Sprintf(`%s pages need "anchor.%s"`, p.Type, k))
				okay = false
			}
		}
		if _, has := a["title"]; !has && (p.Type == "catalogue" || p.Type == "intake" || p.Type == "booking") {
			v.rep.extra("error", path, "anchor", "portal_slot_missing", fmt.Sprintf(`%s pages need "anchor.title"`, p.Type))
		}
	}
	if _, has := raw["guest"]; has && allowed["guest"] {
		if _, named := visitor["name"]; named {
			v.rep.extra("error", path, "guest", "portal_slot_conflict", `"guest" and "visitor.name" both name the visitor; keep one`)
		}
	}
	return okay
}

// menuPage checks the slots of an order_page (contract 0073 §9) or catalogue (contract 0109): every named field
// exists, is shown to nobody it is hidden from, and has the type its slot needs.
func (v *validator) menuPage(p *Portal, m *Model, all map[string]vis) {
	path := p.Doc.Path
	typeErr := func(where, name, want, got string) {
		v.rep.extra("error", path, where, "portal_field_type", fmt.Sprintf(`%s "%s" must be %s, not %s`, where, name, want, got))
	}
	text := func(t string) bool { return t == "data" || t == "text" || t == "small_text" }
	if _, has := p.Raw["anchor"]; has {
		v.portalAnchor(p, m, all, typeErr, text)
	}
	mv, mok := all[p.MenuModel]
	var mm *Model
	if !mok {
		v.rep.extra("error", path, "menu/model", "portal_unknown_model", fmt.Sprintf(`"%s" is not a model%s`, p.MenuModel, suggest(p.MenuModel, keys(all))))
	} else {
		mm = mv.m
		if f := v.portalField(path, "menu/title", mm, p.MenuTitle); f != nil && !text(f.Type) {
			typeErr("menu/title", f.Name, "a text field", f.Type)
		}
		if f := v.portalField(path, "menu/price", mm, p.MenuPrice); f != nil && !f.IsNumeric() {
			typeErr("menu/price", f.Name, "a number field", f.Type)
		}
		if p.MenuGroup != "" {
			if f := v.portalField(path, "menu/group_by", mm, p.MenuGroup); f != nil && f.Type != "link" && f.Type != "select" && !text(f.Type) {
				typeErr("menu/group_by", f.Name, "a link, select or text field", f.Type)
			}
		}
		if p.MenuSoldOut != "" {
			if f := v.portalField(path, "menu/sold_out", mm, p.MenuSoldOut); f != nil && f.Type != "check" {
				typeErr("menu/sold_out", f.Name, "a check field", f.Type)
			}
		}
	}
	if md, ok := asMap(p.Raw["menu"])["description"].(string); ok && mok {
		if f := v.portalField(path, "menu/description", mm, md); f != nil && !text(f.Type) {
			typeErr("menu/description", f.Name, "a text field", f.Type)
		}
	}
	if f := m.Field(p.LinesField); f == nil {
		v.rep.extra("error", path, "lines/field", "portal_unknown_field", fmt.Sprintf(`"%s" is not a field of %s`, p.LinesField, m.Name))
	} else if f.Type != "table" {
		typeErr("lines/field", f.Name, "a table field", f.Type)
	} else if cv, ok := all[f.Of]; ok {
		if lf := v.portalField(path, "lines/item", cv.m, p.LinesItem); lf != nil && (lf.Type != "link" || lf.To != p.MenuModel) {
			typeErr("lines/item", lf.Name, "a link to "+p.MenuModel, lf.Type)
		}
		if lf := v.portalField(path, "lines/qty", cv.m, p.LinesQty); lf != nil && !lf.IsNumeric() {
			typeErr("lines/qty", lf.Name, "a number field", lf.Type)
		}
		if p.LinesNote != "" {
			if lf := v.portalField(path, "lines/note", cv.m, p.LinesNote); lf != nil && !text(lf.Type) {
				typeErr("lines/note", lf.Name, "a text field", lf.Type)
			}
		}
	}
	v.orderPageMore(p, m, all, typeErr, text)
	for _, slot := range [][2]string{{"guest", p.Guest}, {"note", p.Note}} {
		if slot[1] == "" {
			continue
		}
		if f := v.portalField(path, slot[0], m, slot[1]); f != nil && !text(f.Type) {
			typeErr(slot[0], f.Name, "a text field", f.Type)
		}
	}
	if f := v.portalField(path, "status/field", m, p.StatusField); f != nil {
		if f.Type != "select" {
			typeErr("status/field", f.Name, "a select field", f.Type)
		} else {
			vals := append([]string{}, p.StatusOpen...) // an empty open value is checked too: it is no option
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
	if p.Type == "catalogue" {
		v.catalogue(p, m, typeErr)
	}
}

// portalAnchor checks the anchor record of an order_page, catalogue or intake: a model, a link to it, a text title.
func (v *validator) portalAnchor(p *Portal, m *Model, all map[string]vis, typeErr func(where, name, want, got string), text func(string) bool) {
	path := p.Doc.Path
	av, ok := all[p.AnchorModel]
	if !ok {
		v.rep.extra("error", path, "anchor/model", "portal_unknown_model", fmt.Sprintf(`"%s" is not a model%s`, p.AnchorModel, suggest(p.AnchorModel, keys(all))))
		return
	}
	if f := v.portalField(path, "anchor/field", m, p.AnchorField); f != nil && (f.Type != "link" || f.To != p.AnchorModel) {
		typeErr("anchor/field", f.Name, "a link to "+p.AnchorModel, f.Type)
	}
	if p.AnchorTitle != "" {
		if f := v.portalField(path, "anchor/title", av.m, p.AnchorTitle); f != nil && !text(f.Type) {
			typeErr("anchor/title", f.Name, "a text field", f.Type)
		}
	}
}

// visitor checks visitor.name, phone and email: text or phone fields of the page's model (contract 0109 §1).
func (v *validator) visitor(p *Portal, m *Model, typeErr func(where, name, want, got string)) {
	vis := asMap(p.Raw["visitor"])
	for _, k := range []string{"name", "phone", "email"} {
		e := asMap(vis[k])
		if e == nil {
			continue
		}
		if f := v.portalField(p.Doc.Path, "visitor/"+k+"/field", m, e["field"]); f != nil && !portalVisitorType(f.Type) {
			typeErr("visitor/"+k, f.Name, "a text or phone field", f.Type)
		}
	}
}

func portalVisitorType(t string) bool {
	return t == "data" || t == "text" || t == "small_text" || t == "phone" || t == "email"
}

// catalogue checks the visitor phone, fulfilment and receipt of a catalogue (contract 0109 §1).
func (v *validator) catalogue(p *Portal, m *Model, typeErr func(where, name, want, got string)) {
	path, raw := p.Doc.Path, p.Raw
	if ph := asMap(asMap(raw["visitor"])["phone"]); ph == nil || ph["required"] != true {
		v.rep.extra("error", path, "visitor", "portal_visitor_contact", "catalogue pages need a required visitor.phone: an order is fulfilled away from the counter")
	}
	if fu := asMap(raw["fulfilment"]); fu != nil {
		values := asList(fu["values"])
		offered := strList(fu["values"])
		if f := v.portalField(path, "fulfilment/field", m, fu["field"]); f != nil {
			if f.Type != "select" {
				typeErr("fulfilment/field", f.Name, "a select field", f.Type)
			} else {
				for i, x := range values {
					if s, ok := x.(string); !ok || f.Option(s) == nil {
						v.rep.extra("error", path, fmt.Sprintf("fulfilment/values/%d", i), "portal_unknown_field", fmt.Sprintf(`"%v" is not an option of %s.%s`, x, m.Name, f.Name))
					}
				}
			}
		}
		if ad := asMap(fu["address"]); ad != nil {
			if f := v.portalField(path, "fulfilment/address/field", m, ad["field"]); f != nil && !portalText(f.Type) {
				typeErr("fulfilment/address/field", f.Name, "a text field", f.Type)
			}
			if w, ok := ad["when"].(string); ok && !contains(offered, w) {
				v.rep.extra("error", path, "fulfilment/address/when", "portal_unknown_field", fmt.Sprintf(`"%s" is not one of fulfilment.values`, w))
			}
		}
	}
	for i, x := range asList(raw["receipt"]) {
		v.portalField(path, fmt.Sprintf("receipt/%d", i), m, x)
	}
}

func portalText(t string) bool { return t == "data" || t == "text" || t == "small_text" }

// intakePage checks an intake page (contract 0109 §1): anchor, visitor, the fields a visitor fills and prefill.
func (v *validator) intakePage(p *Portal, m *Model, all map[string]vis) {
	path, raw := p.Doc.Path, p.Raw
	typeErr := func(where, name, want, got string) {
		v.rep.extra("error", path, where, "portal_field_type", fmt.Sprintf(`%s "%s" must be %s, not %s`, where, name, want, got))
	}
	if _, has := raw["anchor"]; has {
		v.portalAnchor(p, m, all, typeErr, portalText)
	}
	v.visitor(p, m, typeErr)
	names := map[string]bool{}
	for i, x := range asList(raw["fields"]) {
		e := asMap(x)
		if e == nil {
			v.rep.extra("error", path, fmt.Sprintf("fields/%d", i), "portal_field_type", "fields of an intake page are {field, required}")
			continue
		}
		if s, ok := e["field"].(string); ok {
			names[s] = true
		}
		where := fmt.Sprintf("fields/%d/field", i)
		if f := v.portalField(path, where, m, e["field"]); f != nil && portalIntakeRefused[f.Type] {
			typeErr(where, f.Name, "a field that does not name records", f.Type)
		}
	}
	for i, x := range asList(raw["prefill"]) {
		if s, ok := x.(string); ok && !names[s] {
			v.rep.extra("error", path, fmt.Sprintf("prefill/%d", i), "portal_prefill_field", fmt.Sprintf(`"%s" is not one of the page's fields`, s))
		}
	}
	if _, has := raw["consent"]; !has {
		if personal := portalPersonal(p, m, v.overlayPersonal(m.Name)); len(personal) > 0 {
			v.rep.extra("warning", path, "(root)", "portal_personal_consent", fmt.Sprintf(`the page writes personal fields (%s); declare consent so the visitor agrees before sending`, strings.Join(personal, ", ")))
		}
	}
}

// overlayPersonal are the fields the site overlay of model name overrides to personal: true (contract 0126 §1), which
// the kernel's merge marks personal. Mirrors overlay_personal in rangka_validate.py.
func (v *validator) overlayPersonal(name string) map[string]bool {
	out := map[string]bool{}
	d := v.reg.Overlays[name]
	if d == nil || v.reg.Site == nil {
		return out
	}
	o, ok := d.Data.(map[string]any)
	if !ok || o["model"] != name {
		return out
	}
	for k, x := range asMap(o["overrides"]) {
		if asMap(x)["personal"] == true {
			out[k] = true
		}
	}
	return out
}

// portalPersonal are the personal fields (contract 0128 §1) an intake or booking page writes, visitor keys first, each once
// (contract 0129 §3); also are the fields an overlay's overrides make personal (contract 0126). Mirrors intake_personal
// in rangka_validate.py.
func portalPersonal(p *Portal, m *Model, also map[string]bool) []string {
	var names []string
	vis := asMap(p.Raw["visitor"])
	for _, k := range []string{"name", "phone", "email"} {
		if s, ok := asMap(vis[k])["field"].(string); ok {
			names = append(names, s)
		}
	}
	for _, x := range asList(p.Raw["fields"]) {
		if s, ok := asMap(x)["field"].(string); ok {
			names = append(names, s)
		}
	}
	if s, ok := p.Raw["note"].(string); ok && p.Type == "booking" { // a booking's note (contract 0130 §1)
		names = append(names, s)
	}
	var out []string
	for _, n := range names {
		if f := m.Field(n); f != nil && (f.IsPersonal() || also[n] && f.MoneyOf() == "") && !contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// orderPageMore checks the slots of an order_page beyond the menu and lines: lines.key and lines.later, options,
// requests, estimate and session (contract 0073 §9). The same checks as check_order_page_more in rangka_validate.py.
func (v *validator) orderPageMore(p *Portal, m *Model, all map[string]vis, typeErr func(where, name, want, got string), text func(string) bool) {
	path := p.Doc.Path
	model := func(where, name string) *Model {
		if mv, ok := all[name]; ok {
			return mv.m
		}
		v.rep.extra("error", path, where, "portal_unknown_model", fmt.Sprintf(`"%s" is not a model%s`, name, suggest(name, keys(all))))
		return nil
	}
	var line *Model
	if f := m.Field(p.LinesField); f != nil && f.Type == "table" {
		if cv, ok := all[f.Of]; ok {
			line = cv.m
		}
	}
	if line != nil && p.LinesKey != "" {
		if f := v.portalField(path, "lines/key", line, p.LinesKey); f != nil && f.Type != "data" {
			typeErr("lines/key", f.Name, "a data field", f.Type)
		}
	}
	if line != nil && p.LinesLater != "" {
		if f := v.portalField(path, "lines/later", line, p.LinesLater); f != nil && f.Type != "check" {
			typeErr("lines/later", f.Name, "a check field", f.Type)
		}
	}
	if o := p.Opt; asMap(p.Raw["options"]) != nil {
		if p.LinesKey == "" {
			v.rep.extra("error", path, "options", "portal_slot_missing", "options need lines.key")
		}
		om, gm := model("options/model", o.Model), model("options/group/model", o.GroupModel)
		if f := m.Field(o.Table); f == nil || f.Type != "table" {
			v.rep.extra("error", path, "options/table", "portal_field_type", fmt.Sprintf(`options table "%s" must be a table field of %s`, o.Table, m.Name))
		} else if cv, ok := all[f.Of]; ok {
			if lf := cv.m.Field(o.Line); lf == nil || lf.Type != "data" {
				v.rep.extra("error", path, "options/line", "portal_field_type", fmt.Sprintf(`options line "%s" must be a data field of %s`, o.Line, f.Of))
			}
			if lf := cv.m.Field(o.Option); lf == nil || lf.Type != "link" || lf.To != o.Model {
				v.rep.extra("error", path, "options/option", "portal_field_type", fmt.Sprintf(`options option "%s" must be a link to %s`, o.Option, o.Model))
			}
		}
		if om != nil {
			if f := om.Field(o.Link); f == nil || f.Type != "link" || f.To != o.GroupModel {
				v.rep.extra("error", path, "options/link", "portal_field_type", fmt.Sprintf(`options link "%s" must be a link to %s`, o.Link, o.GroupModel))
			}
			if f := v.portalField(path, "options/title", om, o.Title); f != nil && !text(f.Type) {
				typeErr("options/title", f.Name, "a text field", f.Type)
			}
			if f := v.portalField(path, "options/price", om, o.Price); f != nil && !f.IsNumeric() {
				typeErr("options/price", f.Name, "a number field", f.Type)
			}
		}
		if gm != nil {
			if f := v.portalField(path, "options/group/title", gm, o.GroupTitle); f != nil && !text(f.Type) {
				typeErr("options/group/title", f.Name, "a text field", f.Type)
			}
			for _, c := range [][3]string{{"required", o.GroupRequired, "check"}, {"multi", o.GroupMulti, "check"}, {"max", o.GroupMax, "int"}} {
				if c[1] == "" {
					continue
				}
				if f := v.portalField(path, "options/group/"+c[0], gm, c[1]); f != nil && f.Type != c[2] {
					typeErr("options/group/"+c[0], f.Name, "a "+c[2]+" field", f.Type)
				}
			}
		}
		if mv, ok := all[p.MenuModel]; ok {
			if f := mv.m.Field(o.GroupsTable); f == nil || f.Type != "table" {
				v.rep.extra("error", path, "options/groups/table", "portal_field_type", fmt.Sprintf(`options groups "%s" must be a table field of %s`, o.GroupsTable, p.MenuModel))
			} else if cv, ok := all[f.Of]; ok {
				if lf := cv.m.Field(o.GroupsLink); lf == nil || lf.Type != "link" || lf.To != o.GroupModel {
					v.rep.extra("error", path, "options/groups/link", "portal_field_type", fmt.Sprintf(`options groups link "%s" must be a link to %s`, o.GroupsLink, o.GroupModel))
				}
			}
		}
	}
	if asMap(p.Raw["requests"]) != nil && portalSlots[portalKey(p.Type)]["requests"] {
		if f := m.Field(p.ReqField); f == nil || f.Type != "select" {
			v.rep.extra("error", path, "requests/field", "portal_field_type", fmt.Sprintf(`requests field "%s" must be a select field of %s`, p.ReqField, m.Name))
		} else {
			for _, x := range append([]string{p.ReqOrder}, p.ReqValues...) {
				if f.Option(x) == nil {
					v.rep.extra("error", path, "requests", "portal_unknown_field", fmt.Sprintf(`"%s" is not an option of %s.%s`, x, m.Name, f.Name))
				}
			}
		}
		if p.ReqAbout != "" {
			if f := v.portalField(path, "requests/about", m, p.ReqAbout); f != nil && f.Type != "data" {
				typeErr("requests/about", f.Name, "a data field", f.Type)
			}
		}
	}
	for i, n := range p.Estimate {
		if f := v.portalField(path, fmt.Sprintf("estimate/%d", i), m, n); f != nil && !f.IsNumeric() {
			typeErr(fmt.Sprintf("estimate/%d", i), f.Name, "a number field", f.Type)
		}
	}
	if asMap(p.Raw["session"]) != nil && portalSlots[portalKey(p.Type)]["session"] {
		se := p.Sess
		sm := model("session/model", se.Model)
		if f := m.Field(se.OrderLink); f == nil || f.Type != "link" || f.To != se.Model {
			v.rep.extra("error", path, "session/order_link", "portal_field_type", fmt.Sprintf(`session order_link "%s" must be a link of %s to %s`, se.OrderLink, m.Name, se.Model))
		}
		if sm == nil {
			return
		}
		if f := sm.Field(se.Link); f == nil || f.Type != "link" || f.To != p.AnchorModel {
			v.rep.extra("error", path, "session/link", "portal_field_type", fmt.Sprintf(`session link "%s" must be a link of %s to %s`, se.Link, se.Model, p.AnchorModel))
		}
		if f := sm.Field(se.LinesField); f == nil || f.Type != "table" {
			v.rep.extra("error", path, "session/lines/field", "portal_field_type", fmt.Sprintf(`session lines "%s" must be a table field of %s`, se.LinesField, se.Model))
		} else if cv, ok := all[f.Of]; ok {
			for _, c := range [][2]string{{"title", se.LinesTitle}, {"qty", se.LinesQty}, {"amount", se.LinesAmount}, {"key", se.LinesKey}} {
				if c[1] != "" {
					v.portalField(path, "session/lines/"+c[0], cv.m, c[1])
				}
			}
		}
		for i, n := range se.Totals {
			if f := v.portalField(path, fmt.Sprintf("session/totals/%d", i), sm, n); f != nil && !f.IsNumeric() {
				typeErr(fmt.Sprintf("session/totals/%d", i), f.Name, "a number field", f.Type)
			}
		}
	}
}
