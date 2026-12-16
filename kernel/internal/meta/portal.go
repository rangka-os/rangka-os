package meta

import (
	"path/filepath"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Portal pages (contract 0073): portal/<name>.rk in a module. A page is one customer-facing view, rendered by the
// kernel from a closed set of types; v1 builds document (one record opened by a customer link).

// PortalTypes are the page types of contract 0073 §1; only PortalBuilt are rendered, the rest are reserved.
var PortalTypes = []string{"document", "documents", "catalogue", "booking", "intake", "order_page", "page"}

// PortalBuilt are the page types this kernel renders.
var PortalBuilt = map[string]bool{"document": true, "order_page": true, "catalogue": true, "intake": true, "booking": true, "page": true}

// Open-page creates per link per day (contract 0109 §5): an intake's default, its ceiling, a catalogue's fixed limit.
const (
	PortalIntakeDailyMax    = 200
	PortalIntakeDailyMaxCap = 2000
	PortalCatalogueDailyMax = 500
)

// PortalVisitorKey is one visitor key (name, phone, email): the order or record field it fills and whether it is required.
type PortalVisitorKey struct {
	Field    string
	Required bool
}

// PortalVisitor is the visitor slot of an open page (contract 0109 §2).
type PortalVisitor struct{ Name, Phone, Email PortalVisitorKey }

// Declared reports whether any visitor key names a field.
func (v PortalVisitor) Declared() bool {
	return v.Name.Field != "" || v.Phone.Field != "" || v.Email.Field != ""
}

// PortalFulfilment is the fulfilment slot of a catalogue: a select of the order model, the values the page offers, and
// the address field required when the visitor picks AddressWhen.
type PortalFulfilment struct {
	Field        string
	Values       []string
	AddressField string
	AddressWhen  string
}

// PortalInput is one object entry of an intake's fields. RequiredSet is true when the file declares required;
// otherwise the field's own reqd decides.
type PortalInput struct {
	Field                 string
	Required, RequiredSet bool
}

// PortalAttachments is the attachments slot of an intake page (contract 0129 §2). Declared is false when the page
// has no such slot; the other fields then stay zero.
type PortalAttachments struct {
	Declared        bool
	Label           Label
	MaxFiles, MaxMB int
	Accept          []string // "image", "pdf"
	Required        bool
}

// Attachment limits of an intake page (contract 0129 §2): defaults and ceilings.
const (
	PortalAttachFiles    = 3
	PortalAttachFilesMax = 5
	PortalAttachMB       = 5
	PortalAttachMBMax    = 10
)

// PortalLifetimeDays is the default link lifetime (contract 0073 §3); PortalMaxLifetimeDays the longest.
const (
	PortalLifetimeDays    = 30
	PortalMaxLifetimeDays = 90
	// an order_page link is a QR printed on a table: it lives until it is rotated (contract 0073 §9)
	PortalOrderLifetimeDays    = 365
	PortalOrderMaxLifetimeDays = 3650
)

// PortalOptions is the options slot of an order_page (contract 0073 §9, the shape of 0048 §1): groups listed on the
// menu row, options of a group, and the order's table that records the chosen ones per line.
type PortalOptions struct {
	Table, Line, Option                 string // order model: table of choices, its line-key field, its option link
	Model, Link, Title, Price, Filter   string // option model, its link to the group, label, price delta, CEL filter
	GroupsTable, GroupsLink             string // menu model table of groups, its row's link to the group model
	GroupModel, GroupTitle, GroupFilter string
	GroupRequired, GroupMulti, GroupMax string
}

// PortalSession is the session slot of an order_page: the anchor's open document (a table's open bill), whose lines
// and totals every phone at the table sees, and the order field that names it.
type PortalSession struct {
	Model, Link, Filter, OrderLink   string
	LinesField, LinesTitle, LinesQty string
	LinesAmount, LinesKey            string
	Totals                           []string
}

// Portal is one portal page file.
type Portal struct {
	Name, App, Type, Model string
	Label                  Label
	Customer, Amount, Due  string
	Fields                 []string
	LinesField             string
	LinesColumns           []string
	Print                  string
	PayModel, PayLink      string
	PayFields              []string
	PayQRIS                string
	PayQRISLabel           []string
	Share                  []string
	LifetimeDays           int
	// order_page (contract 0073 §9)
	AnchorModel, AnchorField, AnchorTitle                  string
	MenuModel, MenuFilter, MenuTitle, MenuPrice, MenuGroup string
	MenuSoldOut                                            string
	LinesItem, LinesQty, LinesNote                         string
	Guest, Note                                            string
	StatusField, StatusCancel                              string
	StatusOpen                                             []string
	LinesKey, LinesLater                                   string
	Opt                                                    PortalOptions
	ReqField, ReqOrder, ReqAbout                           string
	ReqValues                                              []string
	Estimate                                               []string
	Sess                                                   PortalSession
	// open pages (contract 0109)
	Index           bool
	Visitor         PortalVisitor
	Fulfil          PortalFulfilment
	Receipt         []string
	MenuDescription string
	Intro, Thanks   Label
	Inputs          []PortalInput
	Prefill         []string
	DailyMax        int
	// intake (contract 0129)
	Attach  PortalAttachments
	Consent Label
	Notify  []string
	Booking PortalBooking // booking (contract 0130)
	Web     PortalWeb     // page (contract 0158)
	Raw     map[string]any
	Doc     *rk.Doc
	File    string // registry Docs key: <unit prefix>/portal/<name>.rk
}

func parsePortal(app, stem, file string, doc *rk.Doc) *Portal {
	raw := asMap(doc.Data)
	if raw == nil {
		raw = map[string]any{}
	}
	p := &Portal{Name: stem, App: app, Type: str(raw, "type"), Model: str(raw, "model"), Label: label(raw["label"]),
		Customer: str(raw, "customer"), Amount: str(raw, "amount"), Due: str(raw, "due"), Fields: strList(raw["fields"]),
		Print: str(raw, "print"), Share: strList(raw["share"]), LifetimeDays: PortalLifetimeDays, Raw: raw, Doc: doc, File: file}
	if l := asMap(raw["lines"]); l != nil {
		p.LinesField, p.LinesColumns = str(l, "field"), strList(l["columns"])
		p.LinesItem, p.LinesQty, p.LinesNote = str(l, "item"), str(l, "qty"), str(l, "note")
		p.LinesKey, p.LinesLater = str(l, "key"), str(l, "later")
	}
	if o := asMap(raw["options"]); o != nil {
		p.Opt = PortalOptions{Table: str(o, "table"), Line: str(o, "line"), Option: str(o, "option"), Model: str(o, "model"),
			Link: str(o, "link"), Title: str(o, "title"), Price: str(o, "price"), Filter: str(o, "filter")}
		if g := asMap(o["groups"]); g != nil {
			p.Opt.GroupsTable, p.Opt.GroupsLink = str(g, "table"), str(g, "link")
		}
		if g := asMap(o["group"]); g != nil {
			p.Opt.GroupModel, p.Opt.GroupTitle, p.Opt.GroupFilter = str(g, "model"), str(g, "title"), str(g, "filter")
			p.Opt.GroupRequired, p.Opt.GroupMulti, p.Opt.GroupMax = str(g, "required"), str(g, "multi"), str(g, "max")
		}
	}
	if r := asMap(raw["requests"]); r != nil {
		p.ReqField, p.ReqOrder, p.ReqAbout, p.ReqValues = str(r, "field"), str(r, "order"), str(r, "about"), strList(r["values"])
	}
	p.Estimate = strList(raw["estimate"])
	if se := asMap(raw["session"]); se != nil {
		p.Sess = PortalSession{Model: str(se, "model"), Link: str(se, "link"), Filter: str(se, "filter"), OrderLink: str(se, "order_link"),
			Totals: strList(se["totals"])}
		if l := asMap(se["lines"]); l != nil {
			p.Sess.LinesField, p.Sess.LinesTitle, p.Sess.LinesQty = str(l, "field"), str(l, "title"), str(l, "qty")
			p.Sess.LinesAmount, p.Sess.LinesKey = str(l, "amount"), str(l, "key")
		}
	}
	if a := asMap(raw["anchor"]); a != nil {
		p.AnchorModel, p.AnchorField, p.AnchorTitle = str(a, "model"), str(a, "field"), str(a, "title")
	}
	if mn := asMap(raw["menu"]); mn != nil {
		p.MenuModel, p.MenuFilter, p.MenuTitle = str(mn, "model"), str(mn, "filter"), str(mn, "title")
		p.MenuPrice, p.MenuGroup, p.MenuSoldOut = str(mn, "price"), str(mn, "group_by"), str(mn, "sold_out")
		p.MenuDescription = str(mn, "description")
	}
	if st := asMap(raw["status"]); st != nil {
		p.StatusField, p.StatusOpen, p.StatusCancel = str(st, "field"), strList(st["open"]), str(st, "cancel")
	}
	p.Guest, p.Note = str(raw, "guest"), str(raw, "note")
	if pay := asMap(raw["payment"]); pay != nil {
		p.PayModel, p.PayLink, p.PayFields = str(pay, "model"), str(pay, "link"), strList(pay["fields"])
		p.PayQRIS, p.PayQRISLabel = str(pay, "qris"), strList(pay["qris_label"])
	}
	parseOpenSlots(p, raw)
	parseBooking(p, raw)
	parseWeb(p, raw)
	maxDays := PortalMaxLifetimeDays
	if p.Type == "order_page" {
		p.LifetimeDays, maxDays = PortalOrderLifetimeDays, PortalOrderMaxLifetimeDays
	}
	if n := integer(raw, "lifetime_days"); n >= 1 && n <= maxDays {
		p.LifetimeDays = n
	}
	return p
}

// parseOpenSlots reads the slots of catalogue and intake pages (contract 0109). The order_page `guest` field is the
// visitor name when visitor.name is not declared.
func parseOpenSlots(p *Portal, raw map[string]any) {
	p.Index = boolean(raw, "index")
	key := func(m map[string]any, k string) PortalVisitorKey {
		e := asMap(m[k])
		return PortalVisitorKey{Field: str(e, "field"), Required: boolean(e, "required")}
	}
	if v := asMap(raw["visitor"]); v != nil {
		p.Visitor = PortalVisitor{Name: key(v, "name"), Phone: key(v, "phone"), Email: key(v, "email")}
	}
	if p.Visitor.Name.Field == "" && p.Guest != "" {
		p.Visitor.Name = PortalVisitorKey{Field: p.Guest}
	}
	if f := asMap(raw["fulfilment"]); f != nil {
		p.Fulfil = PortalFulfilment{Field: str(f, "field"), Values: strList(f["values"])}
		if a := asMap(f["address"]); a != nil {
			p.Fulfil.AddressField, p.Fulfil.AddressWhen = str(a, "field"), str(a, "when")
		}
	}
	p.Receipt, p.Prefill = strList(raw["receipt"]), strList(raw["prefill"])
	p.Intro, p.Thanks = label(raw["intro"]), label(raw["thanks"])
	for _, x := range asList(raw["fields"]) {
		if m := asMap(x); m != nil {
			_, set := m["required"].(bool)
			p.Inputs = append(p.Inputs, PortalInput{Field: str(m, "field"), Required: boolean(m, "required"), RequiredSet: set})
		}
	}
	if p.Type == "intake" {
		p.DailyMax = PortalIntakeDailyMax
	}
	if a := asMap(raw["attachments"]); a != nil {
		p.Attach = PortalAttachments{Declared: true, Label: label(a["label"]), MaxFiles: PortalAttachFiles, MaxMB: PortalAttachMB,
			Accept: []string{"image", "pdf"}, Required: boolean(a, "required")}
		if n := integer(a, "max_files"); n >= 1 && n <= PortalAttachFilesMax {
			p.Attach.MaxFiles = n
		}
		if n := integer(a, "max_mb"); n >= 1 && n <= PortalAttachMBMax {
			p.Attach.MaxMB = n
		}
		var acc []string
		for _, x := range strList(a["accept"]) {
			if (x == "image" || x == "pdf") && !contains(acc, x) {
				acc = append(acc, x)
			}
		}
		if len(acc) > 0 {
			p.Attach.Accept = acc
		}
	}
	p.Consent, p.Notify = label(raw["consent"]), strList(raw["notify"])
	if _, ok := raw["daily_max"]; ok {
		p.DailyMax = PortalIntakeDailyMax
		if n := integer(raw, "daily_max"); n >= 1 && n <= PortalIntakeDailyMaxCap {
			p.DailyMax = n
		}
	}
}

// loadPortals reads dir/portal/*.rk of a unit or of the site (app ""). The first unit (modules first, by name) that
// ships a name keeps it; a later one is reported by validate (duplicate_portal). A site page replaces a unit's of the
// same name (contract 0129 §1); the site loads after every unit.
func (r *Registry) loadPortals(ld *loader, app, root, docPrefix string) {
	for _, e := range rk.ListDir(filepath.Join(root, "portal")) {
		if d := ld.load(e.Path); d != nil {
			key := docPrefix + "portal/" + e.Stem + ".rk"
			p := parsePortal(app, e.Stem, key, d)
			r.portalFiles = append(r.portalFiles, p)
			if r.Portals == nil {
				r.Portals = map[string]*Portal{}
			}
			if r.Portals[e.Stem] == nil || app == "" {
				r.Portals[e.Stem] = p
			}
			r.Docs[key] = d
		}
	}
}

// Portal returns a page of an installed unit whose type this kernel renders, or nil. An order_page also needs its
// anchor and menu models.
func (r *Registry) Portal(name string) *Portal {
	p := r.Portals[name]
	if p == nil || (p.App != "" && !r.Installed[p.App]) || !PortalBuilt[p.Type] || (p.Type != "page" && r.Model(p.Model) == nil) {
		return nil
	}
	if p.App == "" && p.Type != "intake" && p.Type != "page" { // a site page is a form (contract 0129 §1) or a web page (0158)
		return nil
	}
	if p.Type == "order_page" && (r.Model(p.AnchorModel) == nil || r.Model(p.MenuModel) == nil) {
		return nil
	}
	if p.Type == "catalogue" && r.Model(p.MenuModel) == nil {
		return nil
	}
	if p.Open() && p.Anchored() && r.Model(p.AnchorModel) == nil {
		return nil
	}
	if b := p.Booking; p.Type == "booking" && ((b.HasService() && r.Model(b.ServiceModel) == nil) ||
		(b.HasResource() && r.Model(b.ResourceModel) == nil) || (b.ClosedModel != "" && r.Model(b.ClosedModel) == nil)) {
		return nil
	}
	return p
}

// Open reports whether the page is a public one (catalogue or intake, contract 0109; booking, contract 0130; page,
// contract 0158).
func (p *Portal) Open() bool {
	return p.Type == "catalogue" || p.Type == "intake" || p.Type == "booking" || p.Type == "page"
}

// Receipts reports whether a created record answers a receipt link (contract 0109 §3, 0130 §3).
func (p *Portal) Receipts() bool { return p.Type == "catalogue" || p.Type == "booking" }

// Anchored reports whether the page declares an anchor model.
func (p *Portal) Anchored() bool { return p.AnchorModel != "" }

// LinkModel is the model a link of the page names: the document itself, an order_page's or anchored open page's
// anchor (a table, an outlet), or "" for an unanchored open page.
func (p *Portal) LinkModel() string {
	switch {
	case p.Type == "order_page", p.Open():
		return p.AnchorModel
	}
	return p.Model
}

// PortalNames are the names of the pages Portal returns, sorted.
func (r *Registry) PortalNames() []string {
	var out []string
	for _, n := range sortedKeysM(r.Portals) {
		if r.Portal(n) != nil {
			out = append(out, n)
		}
	}
	return out
}

// PortalPrintAnchored reports whether every related list of print format f is matched on the document's name, so
// the portal print reads no other document of the organisation (contract 0073 §2).
func PortalPrintAnchored(f *Print) bool {
	for _, rel := range f.Related {
		anchored := false
		for _, docField := range rel.Match {
			if docField == "name" {
				anchored = true
			}
		}
		if !anchored {
			return false
		}
	}
	return true
}
