package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Config and reference data for paired devices (contract 0058 §7, kernel side of 0006 §4).
//
// GET /api/v1/edge/config answers {version, outlet, device, screens, data_sets, sync, connectors, update?}; version is a hash of the rest
// and the ETag, so If-None-Match with it answers 304. GET /api/v1/edge/data/<set>?cursor= answers
// {items: [{name, deleted, row}], next_cursor, done} in pages of edgePage rows ordered by name; a missing cursor
// starts a full copy. Every pull is a full copy, so deleted is always false: the device swaps its copy of a set only
// when done (0006 §4), which drops rows deleted since.
//
// Which screens and sets. The outlet's staff roles are the roles of its members (non-owner, outlets naming it) that
// may use a PIN: only they can work on the device (0058 §2). The screens are the work screens those roles may open
// (0030 §3, Engine.Work). The data sets are the models the reference slots of their counter screens name
// (catalogue.model, catalogue.options.model and its group model per 0048 §1, catalogue.available.model per 0039,
// customer.table.model per 0048 §2, the targets of document.checkout link fields per 0069 §4), then tax (the org's
// tax settings, the CEL tax global) and staff. A model a staff role may not read unconditionally is left out. Slot filters are not applied: a set is the whole model (the device
// filters as the screen says), so two screens over one model share one set.
//
// What the rows carry. Rows are read through the engine as the system actor, then: a model with an outlet scope
// field (outlet, or a role's scope field, 0010 §5) keeps the device outlet's rows only; a field hidden_for (0027) any
// staff role is dropped, inside table rows too, and a field mask_for (0143) any staff role arrives masked. Hiding for
// any role, not every role, is stricter than a member's own reads: the device is shared, so what one staff role may
// not see never reaches it. staff carries {id, name, role} of
// the members who can unlock the device (auth.PinStaff): no e-mail, no PIN material.

const (
	edgePage       = 500
	edgeSetTax     = "tax"
	edgeSetStaff   = "staff"
	edgeCursorPfx  = "c1."
	msgEdgeNoSet   = "Data ini tidak dikirim ke perangkat ini."
	msgEdgeBadPage = "Penanda halaman tidak dikenal; mulai salin ulang tanpa cursor."
)

// edgePlan is what a device gets: its outlet's staff roles, screens and data sets.
type edgePlan struct {
	roles   []string
	screens []string
	sets    []string
	// outlet fields the counter documents' defaults and computes read through their outlet link (a sale's
	// outlet.pbjt_pct): edge config carries them so an offline device computes the kernel's totals
	outletFields []string
}

// addOutletFields notes the outlet fields that model (and its child tables) reads in a default or compute through a
// link to outlet, e.g. outlet.service_pct on a sale (rangka-apps#121 audit F3).
func (p *edgePlan) addOutletFields(reg *meta.Registry, model string) {
	m := reg.Model(model)
	if m == nil {
		return
	}
	links := map[string]bool{}
	for _, f := range m.Fields {
		if f.Type == "link" && f.To == "outlet" {
			links[f.Name] = true
		}
	}
	for _, f := range m.Fields {
		if f.Type == "table" && f.Of != model {
			p.addOutletFields(reg, f.Of)
		}
		for _, src := range []string{f.Default, f.Compute} {
			for _, r := range cel.Idents(src) {
				if r.Kind == "ref" && links[r.Head] && r.Member != "" && !slices.Contains(p.outletFields, r.Member) {
					p.outletFields = append(p.outletFields, r.Member)
				}
			}
		}
	}
}

// edgeStaffRoles lists the roles of the outlet's members that may use a PIN, sorted.
func (s *Server) edgeStaffRoles(ctx context.Context, d *auth.Device) ([]string, error) {
	res, err := s.DB.Query(ctx, `select distinct role from rk_members where org_id = $1 and $2 = any(outlets) and role <> 'owner'`,
		d.Org, d.Outlet)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range res.Rows {
		if role, _ := r[0].(string); role != "" && s.pinRole(role) {
			out = append(out, role)
		}
	}
	slices.Sort(out)
	return out, nil
}

func edgeDeviceRef(d *auth.Device) *engine.DeviceRef {
	return &engine.DeviceRef{ID: d.ID, Code: d.Code, Outlet: d.Outlet}
}

func (s *Server) edgePlan(ctx context.Context, d *auth.Device) (*edgePlan, error) {
	roles, err := s.edgeStaffRoles(ctx, d)
	if err != nil {
		return nil, err
	}
	p := &edgePlan{roles: roles, screens: []string{}, sets: []string{}}
	if len(roles) == 0 {
		p.sets = append(p.sets, edgeSetStaff)
		return p, nil
	}
	reg := s.Engine.Reg()
	staff := engine.Actor{Org: d.Org, ID: "device:" + d.ID, Roles: roles, Outlets: []string{d.Outlet}, Device: edgeDeviceRef(d)}
	add := func(model string) {
		if model == "" || slices.Contains(p.sets, model) || model == edgeSetTax || model == edgeSetStaff {
			return
		}
		m := reg.Model(model)
		if m == nil || m.IsChild || !s.edgeReadable(d, roles, model) {
			return
		}
		p.sets = append(p.sets, model)
	}
	for _, w := range s.Engine.Work(staff) {
		p.screens = append(p.screens, w.Screen)
		sc := reg.Screen(w.Screen)
		if sc == nil || sc.Type != "counter" {
			continue
		}
		b := sc.Block()
		cat := mapOf(b["catalogue"])
		add(str(cat["model"]))
		if opt := mapOf(cat["options"]); opt != nil {
			om := str(opt["model"])
			add(om)
			if m := reg.Model(om); m != nil {
				if f := m.Field(str(opt["link"])); f != nil && f.Type == "link" {
					add(f.To) // the option group model
				}
			}
		}
		add(str(mapOf(cat["available"])["model"]))
		add(str(mapOf(mapOf(b["customer"])["table"])["model"]))
		// the records a checkout link field picks (contract 0069 §4: a promotion, a customer), so the device computes
		// the same totals offline; a data field (a coupon code) needs the connection
		doc := mapOf(b["document"])
		p.addOutletFields(reg, str(doc["model"]))
		p.addOutletFields(reg, str(mapOf(b["session"])["model"]))
		if dm := reg.Model(str(doc["model"])); dm != nil {
			for _, x := range asAnyList(doc["checkout"]) {
				if o := mapOf(x); o != nil {
					x = o["field"]
				}
				if f := dm.Field(str(x)); f != nil && f.Type == "link" {
					add(f.To)
				}
			}
			// the records rows of the document's other tables link (contract 0048 §1: options a guest chose on the
			// table QR, priced into the lines), so a paired device prices a bill that carries them as the kernel does
			for _, tf := range dm.Fields {
				if tf.Type != "table" || tf.Name == str(doc["lines"]) {
					continue
				}
				if cm := reg.Model(tf.Of); cm != nil {
					for _, cf := range cm.Fields {
						if cf.Type == "link" {
							add(cf.To)
						}
					}
				}
			}
		}
	}
	if len(p.screens) > 0 {
		p.sets = append(p.sets, edgeSetTax)
	}
	p.sets = append(p.sets, edgeSetStaff)
	return p, nil
}

// edgeReadable: some staff role reads every record of model (no if: on its grant).
func (s *Server) edgeReadable(d *auth.Device, roles []string, model string) bool {
	for _, r := range roles {
		if s.Engine.Unconditional(engine.Actor{Org: d.Org, Roles: []string{r}}, model, "read") {
			return true
		}
	}
	return false
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// GET /api/v1/edge/config
func (s *Server) edgeConfig(w http.ResponseWriter, r *http.Request, d *auth.Device) {
	if !edgeVersion(w, r) {
		return
	}
	ctx := r.Context()
	p, err := s.edgePlan(ctx, d)
	if err != nil {
		fail(w, err)
		return
	}
	outlet := map[string]any{"code": d.Outlet, "name": d.Outlet, "timezone": s.Engine.Location().String()}
	codeSet := false // the outlet record has a code of its own (the fallback above is only a label)
	if s.Engine.Reg().Model("outlet") != nil {
		sys := engine.Actor{Org: d.Org, ID: "system", System: true}
		rec, err := s.Engine.Get(ctx, sys, "outlet", d.Outlet)
		if err == nil && rec != nil {
			if c := str(rec["code"]); c != "" {
				outlet["code"], codeSet = c, true
			}
			if t := s.Engine.Title(ctx, sys, "outlet", rec, 0); t != "" {
				outlet["name"] = t
			}
			for _, f := range p.outletFields {
				if _, set := outlet[f]; !set && rec[f] != nil {
					outlet[f] = rec[f]
				}
			}
		}
	}
	// the number patterns of the documents the device names itself (contract 0058 §3): the counter screens' document
	// and session models with naming_on: device, after the org's numbering override. A pattern with {outlet.code} is
	// left out while the outlet has no code: the kernel would refuse every such name (device_name_invalid), so the
	// device writes through the REST path until head office sets the code.
	naming, numbers := map[string]any{}, map[string]any{}
	if len(p.screens) > 0 {
		for _, m := range s.Engine.Reg().InstalledModels() {
			if pat := s.Engine.DevicePattern(m.Name, d.Org); pat != "" && (codeSet || !strings.Contains(pat, "{outlet.code}")) {
				naming[m.Name] = pat
				// the last numbers the kernel accepted from this device in the periods it may still name in ("2026-11"
				// and "2026-10", "2026" and "2025", or ""): a counter that fell behind the kernel (its storage restored
				// from an older copy, a counter lost while the pairing stayed) continues after them, not into duplicate_name
				periods := store.SeedPeriods(store.DefaultReset(pat), s.Engine.Now().In(s.Engine.Location()))
				lasts, err := store.DeviceNumberLasts(ctx, s.DB, d.Org, "device:"+d.ID+":"+m.Name, periods)
				if err != nil {
					fail(w, err)
					return
				}
				if len(lasts) > 0 {
					numbers[m.Name] = lasts
				}
			}
		}
	}
	// the receipt's head (contract 0058 §8): the org's letterhead as module pos's HTML receipt prints it (legal name,
	// address, phone, NPWP), text only; a logo path, bank accounts and signatory stay on the server
	header := map[string]any{}
	if lh := s.Engine.Reg().Letterhead(d.Org); lh != nil {
		for _, k := range []string{"legal_name", "address", "phone", "npwp"} {
			if v := str(lh[k]); v != "" {
				header[k] = v
			}
		}
	}
	// the site's installed device connectors (0006 §4, contract 0138 §2): rangka-edge runs a scanner or a scale only when
	// its connector is listed, so the list is always sent (empty when none is installed)
	conns := []map[string]any{}
	reg := s.Engine.Reg()
	for _, n := range InstalledConnectors(reg) {
		doc := reg.Connectors[n]
		if c := meta.AsMap(doc.Data); meta.IsDeviceConnector(c) {
			conns = append(conns, map[string]any{"name": n, "version": meta.Str(c, "version"), "rk": doc.Text})
		}
	}
	body := map[string]any{
		"connectors":     conns,
		"receipt_header": header,
		"naming":         naming,
		"numbers":        numbers,
		"outlet":         outlet,
		"device":         map[string]any{"id": d.ID, "code": d.Code},
		"screens":        p.screens,
		"data_sets":      p.sets,
		"sync":           edgeSync,
	}
	// how the outlet's Edge devices update themselves (contract 0138 §2): sent only once the owner set it
	if u, err := store.EdgeUpdateOf(ctx, s.DB, d.Org, d.Outlet); err != nil {
		fail(w, err)
		return
	} else if u != nil {
		body["update"] = map[string]any{"manifest_url": u.ManifestURL, "version": u.Version}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		fail(w, err)
		return
	}
	sum := sha256.Sum256(raw)
	version := "cfg_" + hex.EncodeToString(sum[:])[:20]
	w.Header().Set("ETag", `"`+version+`"`)
	w.Header().Set("Cache-Control", "no-cache")
	if etagMatch(r.Header.Get("If-None-Match"), version) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body["version"] = version
	writeJSON(w, http.StatusOK, body)
}

// etagMatch reports whether an If-None-Match header names version ("v", W/"v", a list, or *).
func etagMatch(h, version string) bool {
	for _, t := range strings.Split(h, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == "*" || (t != "" && strings.Trim(t, `"`) == version) {
			return true
		}
	}
	return false
}

type edgeItem struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
	Row     any    `json:"row"`
}

// GET /api/v1/edge/data/{set}?cursor=
func (s *Server) edgeData(w http.ResponseWriter, r *http.Request, d *auth.Device) {
	if !edgeVersion(w, r) {
		return
	}
	ctx := r.Context()
	set := r.PathValue("set")
	after := ""
	if c := r.URL.Query().Get("cursor"); c != "" {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(c, edgeCursorPfx))
		if !strings.HasPrefix(c, edgeCursorPfx) || err != nil || len(b) == 0 {
			writeError(w, http.StatusBadRequest, "bad_cursor", msgEdgeBadPage)
			return
		}
		after = string(b)
	}
	p, err := s.edgePlan(ctx, d)
	if err != nil {
		fail(w, err)
		return
	}
	if !slices.Contains(p.sets, set) {
		writeError(w, http.StatusNotFound, "not_found", msgEdgeNoSet)
		return
	}
	var items []edgeItem
	switch set {
	case edgeSetStaff:
		staff, err := s.Auth.PinStaff(ctx, d, s.pinRole)
		if err != nil {
			fail(w, err)
			return
		}
		for _, st := range staff {
			items = append(items, edgeItem{Name: strconv.FormatInt(st.ID, 10), Row: st})
		}
	case edgeSetTax:
		items = []edgeItem{{Name: edgeSetTax, Row: s.Engine.Reg().TaxVar(d.Org)}}
	default:
		items, err = s.edgeRows(ctx, d, p.roles, set)
		if err != nil {
			fail(w, err)
			return
		}
		// a sensitive model copied to a paired device is a list read by the device (contract 0123 §2), once per copy
		if after == "" {
			src := engine.Source{Via: "device", Kind: "device", IP: s.ClientIP(r)}
			dev := engine.Actor{Org: d.Org, ID: "device:" + d.ID, Device: edgeDeviceRef(d)}
			if err := s.Engine.RecordAccess(engine.WithSource(ctx, src), dev, engine.Access{Action: "list", Model: set, What: "device",
				Data: map[string]any{"rows": len(items)}}); err != nil {
				fail(w, err)
				return
			}
		}
	}
	slices.SortStableFunc(items, func(a, b edgeItem) int { return strings.Compare(a.Name, b.Name) })
	start := 0
	if after != "" {
		start, _ = slices.BinarySearchFunc(items, after, func(it edgeItem, n string) int {
			if it.Name <= n {
				return -1
			}
			return 1
		})
	}
	page := items[start:]
	done := len(page) <= edgePage
	if !done {
		page = page[:edgePage]
	}
	var next any
	if !done {
		next = edgeCursorPfx + base64.RawURLEncoding.EncodeToString([]byte(page[len(page)-1].Name))
	}
	if page == nil {
		page = []edgeItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": page, "next_cursor": next, "done": done})
}

// edgeRows reads every row of model for the device: system read, the outlet's rows only, fields hidden from any
// staff role dropped.
func (s *Server) edgeRows(ctx context.Context, d *auth.Device, roles []string, model string) ([]edgeItem, error) {
	if s.Engine.Reg().Model(model).IsVirtual() { // contract 0157 §5: read live, never copied to a device
		return []edgeItem{}, nil
	}
	sys := engine.Actor{Org: d.Org, ID: "system", System: true}
	recs, _, err := s.Engine.List(ctx, sys, model, engine.ListOpts{Limit: 1 << 30, Children: true})
	if err != nil {
		return nil, err
	}
	m := s.Engine.Reg().Model(model)
	scope := s.Engine.OutletScope(d.Outlet)
	out := make([]edgeItem, 0, len(recs))
	for _, rec := range recs {
		if !scope.Visible(m, rec) {
			continue
		}
		edgeRedact(s.Engine, d, roles, m, rec)
		out = append(out, edgeItem{Name: str(rec["name"]), Row: rec})
	}
	return out, nil
}

// edgeRedact drops from rec the fields hidden from any of roles (contract 0027) and masks those masked for any of
// them (contract 0143; masking a masked value again changes nothing).
func edgeRedact(e *engine.Engine, d *auth.Device, roles []string, m *meta.Model, rec store.Record) {
	for _, r := range roles {
		e.Redact(engine.Actor{Org: d.Org, Roles: []string{r}}, m, rec)
	}
}

func asAnyList(v any) []any {
	l, _ := v.([]any)
	return l
}
