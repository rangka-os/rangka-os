package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Relations (contract 0106): what a delete does to the records that link the deleted one (on_delete restrict, cascade,
// set_null), and which records link a record (GET /r/{model}/{name}/links).

// Bounds of one delete (contract 0106 §4): cascade levels below the deleted record, and records a delete changes besides
// it (cascaded plus set_null). Variables only so a test can make them bind with a few records; such a test must not run
// in parallel.
var (
	cascadeMaxDepth   = 3
	cascadeMaxRecords = 1000
)

// linkEvalCap bounds the records loaded to evaluate a conditional read grant for one group (contract 0106 §3, §7).
var linkEvalCap = 200

// LinkGroup is one linking model and field with the number of its records the caller can see (contract 0106 §3, §7).
// Reason and Record are set on a refused delete's blockers; OnDelete on the links route.
type LinkGroup struct {
	Model      string `json:"model"`
	ModelLabel string `json:"model_label"`
	Field      string `json:"field"`
	FieldLabel string `json:"field_label"`
	Count      int    `json:"count"`
	More       bool   `json:"more"`
	OnDelete   string `json:"on_delete,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Record     string `json:"record,omitempty"`
	Filter     string `json:"filter"`
}

// LinkedError refuses a delete while records link the record (contract 0106 §3): 409 linked with the groups the caller
// can see and whether others exist that they cannot.
type LinkedError struct {
	Msg      string
	Blockers []LinkGroup
	Hidden   bool
}

func (e *LinkedError) Error() string { return e.Msg }

// Unwrap answers as the 409 linked status, so a caller matching *StatusError (codes, the device outbox, MCP) sees it.
func (e *LinkedError) Unwrap() error { return &StatusError{409, "linked", e.Msg} }

// celString quotes s as a CEL string literal.
func celString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// linkFilter is the list filter (CEL) that selects the records linking name through r.
func linkFilter(r store.LinkRef, name string) string {
	if r.Table != nil {
		return fmt.Sprintf("%s.exists(r, r.%s == %s)", r.Table.Name, r.Field.Name, celString(name))
	}
	return r.Field.Name + " == " + celString(name)
}

func linkGroup(r store.LinkRef, name string) LinkGroup {
	fl := labelOr(r.Field)
	if r.Table != nil {
		fl = labelOr(r.Table) + " · " + fl
	}
	return LinkGroup{Model: r.Model.Name, ModelLabel: labelOrModel(r.Model), Field: r.Path(), FieldLabel: fl, Filter: linkFilter(r, name)}
}

// linkFieldHidden reports whether r's link field is hidden from a (the table field too, for a row field).
func (e *Engine) linkFieldHidden(a Actor, r store.LinkRef) bool {
	if r.Table != nil {
		return e.FieldHidden(a, r.Model, r.Table) || e.FieldHidden(a, r.Child, r.Field)
	}
	return e.FieldHidden(a, r.Model, r.Field)
}

// scopeSQL is a's row scope on model m as a predicate, or nil when it does not narrow m.
func scopeSQL(s *RowScope, m *meta.Model) *store.ScopeSQL {
	if s == nil || !s.Limits(m) {
		return nil
	}
	out := &store.ScopeSQL{Values: store.SortedKeys(s.Values)}
	for _, fn := range s.Fields {
		if f := m.Field(fn); f != nil && store.IsColumn(f) {
			out.Cols = append(out.Cols, fn)
		}
	}
	if len(out.Cols) == 0 {
		has := false
		for _, fn := range s.Fields {
			if m.Field(fn) != nil {
				has = true
			}
		}
		if has { // scope fields that are not columns (x_): nothing is in scope, as Visible would find no value
			out.Values = []string{}
			out.Cols = []string{"name"}
			return out
		}
		out.ByName = true
	}
	if out.Values == nil {
		out.Values = []string{}
	}
	return out
}

// countVisible counts the records linking name through r that a can see (contract 0106 §3): the read grant with its
// if:, the row scope and the link field visible. total is every record q selects, seen or not; more means the
// conditional grant was evaluated on linkEvalCap records only, so visible is a lower bound.
func (e *Engine) countVisible(ctx context.Context, q pg.Querier, reg *meta.Registry, a Actor, r store.LinkRef, name string, lq store.LinkQuery) (visible int, total int64, more bool, err error) {
	rs := e.rowScopeIn(reg, a)
	lq.Scope = scopeSQL(rs, r.Model)
	total, inScope, err := store.CountLinks(ctx, q, a.Org, r, name, lq)
	if err != nil || total == 0 {
		return 0, total, false, err
	}
	pm := e.permModelIn(reg, r.Model.Name)
	if pm == nil {
		return 0, total, false, nil
	}
	d := e.decide(a, pm, "read")
	if !d.maybe() || e.linkFieldHidden(a, r) {
		return 0, total, false, nil
	}
	if d.all {
		return int(inScope), total, false, nil
	}
	names, err := store.LinkingNames(ctx, q, a.Org, r, name, lq, linkEvalCap)
	if err != nil {
		return 0, 0, false, err
	}
	links := map[string]map[string]any{}
	for _, n := range names {
		rec, err := store.Get(ctx, q, reg, a.Org, r.Model, n)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, 0, false, err
		}
		if e.recordAllowed(ctx, q, a, r.Model, d, e.Output(r.Model, rec), links) {
			visible++
		}
	}
	return visible, total, inScope > int64(linkEvalCap), nil
}

// Links answers GET /r/{model}/{name}/links (contract 0106 §7): per linking model and field, how many records a can
// see link the record, cancelled documents included. Models a cannot read and fields hidden from a give no group;
// groups without a visible record are left out. a must be able to read the record.
func (e *Engine) Links(ctx context.Context, a Actor, model, name string) ([]LinkGroup, error) {
	if _, err := e.Get(ctx, a, model, name); err != nil {
		return nil, err
	}
	reg := e.Reg()
	out := []LinkGroup{}
	for _, r := range store.LinkRefs(reg, model) {
		lq := store.LinkQuery{}
		if r.Model.Name == model {
			lq.Exclude = []string{name}
		}
		n, _, more, err := e.countVisible(ctx, e.DB, reg, a, r, name, lq)
		if err != nil {
			return nil, err
		}
		if n == 0 && !more {
			continue
		}
		g := linkGroup(r, name)
		g.Count, g.More, g.OnDelete = n, more, r.Field.OnDelete()
		out = append(out, g)
	}
	return out, nil
}

// ---------- the delete plan (contract 0106 §2–§5)

// delNode is a record a delete removes: the deleted one (depth 0) or one it cascades to.
type delNode struct {
	m     *meta.Model
	name  string
	depth int
	rec   store.Record
}

// nullEdit empties r's field on the referrer where it holds target.
type nullEdit struct {
	r      store.LinkRef
	target string
}

// nullTarget is a referrer whose link fields a delete empties.
type nullTarget struct {
	m     *meta.Model
	name  string
	rec   store.Record
	edits []nullEdit
}

// deletePlan is what a delete changes besides its record, and what refuses it.
type deletePlan struct {
	del      []*delNode // cascaded records, breadth first
	inDel    map[string]bool
	nulls    map[string]*nullTarget
	order    []string // keys of nulls, in the order they were found
	groups   []*LinkGroup
	byKey    map[string]*LinkGroup
	hidden   bool
	tooLarge string
}

func recKey(model, name string) string { return model + "/" + name }

func (p *deletePlan) changed() int { return len(p.del) + len(p.nulls) }

// block counts one record (or n) of r linking target as a blocker with reason.
func (p *deletePlan) block(r store.LinkRef, target, reason string, n int, more bool) {
	k := r.Model.Name + "\x00" + r.Path() + "\x00" + target + "\x00" + reason
	g := p.byKey[k]
	if g == nil {
		x := linkGroup(r, target)
		x.Reason, x.Record = reason, target
		g = &x
		p.byKey[k] = g
		p.groups = append(p.groups, g)
	}
	g.Count += n
	g.More = g.More || more
}

// effMode is the mode the engine applies for r (contract 0106 §4, §5): cascade never into a document, a table row or a
// ledger, set_null never on a ledger or a required field (the validator refuses those; a registry built otherwise
// restricts).
func effMode(r store.LinkRef) string {
	switch od := r.Field.OnDelete(); {
	case od == "cascade" && (r.Table != nil || r.Model.IsSubmittable || r.Model.AppendOnly):
		return "restrict"
	case od == "set_null" && (r.Model.AppendOnly || r.Field.Required):
		return "restrict"
	default:
		return od
	}
}

// refsActing reports whether any link to model has a mode other than restrict (a delete then plans before locking).
func refsActing(reg *meta.Registry, model string) bool {
	for _, r := range store.LinkRefs(reg, model) {
		if effMode(r) != "restrict" {
			return true
		}
	}
	return false
}

// canSee reports whether a may see referrer rec of r: the read grant with its if:, the row scope and the link field.
func (o *op) canSee(r store.LinkRef, rec store.Record) bool {
	if unrestricted(o.actor) {
		return true
	}
	if o.e.linkFieldHidden(o.actor, r) {
		return false
	}
	out := o.e.Output(r.Model, copyRecord(rec))
	if o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, r.Model.Name, "read", out) != nil {
		return false
	}
	return o.e.guardIn(o.registry(), o.ctx, o.actor, r.Model.Name, out, "read") == nil
}

// canChange reports whether a may do action (delete, write) on referrer rec of model m: the grant with its if: and the
// row scope for writes.
func (o *op) canChange(m *meta.Model, rec store.Record, action string) bool {
	out := o.e.Output(m, copyRecord(rec))
	if o.authorize(m, action, out) != nil {
		return false
	}
	return o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, out, action) == nil
}

// lockRow takes record name's advisory lock then its row (the order every record writer uses) and loads it; nil when it
// is gone.
func (o *op) lockRow(m *meta.Model, name string) (store.Record, error) {
	if err := o.lockRecord(m.Name, name); err != nil {
		return nil, err
	}
	rec, err := store.GetForUpdate(o.ctx, o.tx, o.registry(), o.actor.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return rec, err
}

// stillLinks reports whether rec still holds target in r's field (a referrer may have changed before it was locked).
func stillLinks(r store.LinkRef, rec store.Record, target string) bool {
	if r.Table == nil {
		return str(rec[r.Field.Name]) == target
	}
	for _, row := range rows(rec[r.Table.Name]) {
		if str(row[r.Field.Name]) == target {
			return true
		}
	}
	return false
}

// planDelete plans the delete of record name of m (contract 0106 §2–§5): the records it cascades to (breadth first,
// at most cascadeMaxDepth levels), the referrers whose fields it empties, and the blockers. With lock, every referrer it
// would change is locked (advisory lock, then row) before it is judged, and judged on what is stored then.
func (o *op) planDelete(m *meta.Model, name string, root store.Record, lock bool) (*deletePlan, error) {
	reg := o.registry()
	p := &deletePlan{inDel: map[string]bool{recKey(m.Name, name): true}, nulls: map[string]*nullTarget{}, byKey: map[string]*LinkGroup{}}
	refs := map[string][]store.LinkRef{}
	refsTo := func(model string) []store.LinkRef {
		if r, ok := refs[model]; ok {
			return r
		}
		refs[model] = store.LinkRefs(reg, model)
		return refs[model]
	}
	load := func(rm *meta.Model, n string) (store.Record, error) {
		if lock {
			return o.lockRow(rm, n)
		}
		rec, err := store.Get(o.ctx, o.tx, reg, o.actor.Org, rm, n)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return rec, err
	}
	room := func() int { return cascadeMaxRecords - p.changed() }
	exclude := func(rm *meta.Model) []string {
		var out []string
		for k := range p.inDel {
			if strings.HasPrefix(k, rm.Name+"/") {
				out = append(out, strings.TrimPrefix(k, rm.Name+"/"))
			}
		}
		sort.Strings(out)
		return out
	}
	tooLarge := func() *deletePlan {
		p.tooLarge = fmt.Sprintf("Tidak bisa dihapus: penghapusan ini akan ikut menghapus atau mengubah lebih dari %d record atau lebih dari %d tingkat tautan. Lepaskan sebagian tautannya dulu.",
			cascadeMaxRecords, cascadeMaxDepth)
		return p
	}
	queue := []*delNode{{m: m, name: name, depth: 0, rec: root}}
	for i := 0; i < len(queue); i++ {
		x := queue[i]
		for _, r := range refsTo(x.m.Name) {
			if effMode(r) != "cascade" {
				continue
			}
			names, err := store.LinkingNames(o.ctx, o.tx, o.actor.Org, r, x.name, store.LinkQuery{Exclude: exclude(r.Model), Live: true}, room()+1)
			if err != nil {
				return nil, err
			}
			for _, n := range names {
				k := recKey(r.Model.Name, n)
				if p.inDel[k] {
					continue
				}
				if x.depth+1 > cascadeMaxDepth || room() <= 0 {
					return tooLarge(), nil
				}
				rec, err := load(r.Model, n)
				if err != nil {
					return nil, err
				}
				if rec == nil || !stillLinks(r, rec, x.name) {
					continue
				}
				switch {
				case !o.canSee(r, rec):
					p.hidden = true
				case !o.canChange(r.Model, rec, "delete"):
					p.block(r, x.name, "denied", 1, false)
				default:
					p.inDel[k] = true
					node := &delNode{m: r.Model, name: n, depth: x.depth + 1, rec: rec}
					p.del = append(p.del, node)
					queue = append(queue, node)
				}
			}
		}
	}
	for _, x := range queue {
		for _, r := range refsTo(x.m.Name) {
			lq := store.LinkQuery{Exclude: exclude(r.Model), Live: true}
			switch effMode(r) {
			case "cascade":
				continue
			case "set_null":
				names, err := store.LinkingNames(o.ctx, o.tx, o.actor.Org, r, x.name, lq, room()+1)
				if err != nil {
					return nil, err
				}
				for _, n := range names {
					k := recKey(r.Model.Name, n)
					t := p.nulls[k]
					if t == nil && room() <= 0 {
						return tooLarge(), nil
					}
					var rec store.Record
					if t != nil {
						rec = t.rec
					} else if rec, err = load(r.Model, n); err != nil {
						return nil, err
					}
					if rec == nil || !stillLinks(r, rec, x.name) {
						continue
					}
					switch {
					case !o.canSee(r, rec):
						p.hidden = true
					case r.Model.IsSubmittable && toInt(rec["docstatus"]) == 1:
						p.block(r, x.name, "submitted", 1, false)
					case !o.canChange(r.Model, rec, "write"):
						p.block(r, x.name, "denied", 1, false)
					default:
						if t == nil {
							t = &nullTarget{m: r.Model, name: n, rec: rec}
							p.nulls[k] = t
							p.order = append(p.order, k)
						}
						t.edits = append(t.edits, nullEdit{r: r, target: x.name})
					}
				}
			default: // restrict: every live referrer blocks, seen or not; the caller is told what they can see
				visible, total, more, err := o.e.countVisible(o.ctx, o.tx, reg, o.actor, r, x.name, lq)
				if err != nil {
					return nil, err
				}
				if total == 0 {
					continue
				}
				if visible > 0 || more {
					p.block(r, x.name, "linked", visible, more)
				}
				if !more && int64(visible) < total {
					p.hidden = true
				} else if more {
					if _, inScope, err := store.CountLinks(o.ctx, o.tx, o.actor.Org, r, x.name, store.LinkQuery{Exclude: lq.Exclude, Live: true, Scope: scopeSQL(o.e.rowScopeIn(reg, o.actor), r.Model)}); err != nil {
						return nil, err
					} else if inScope < total {
						p.hidden = true
					}
				}
			}
		}
	}
	return p, nil
}

// refusal is the error a plan with blockers answers (contract 0106 §3), or nil.
func (p *deletePlan) refusal() error {
	if p.tooLarge != "" {
		return conflict("cascade_too_large", p.tooLarge)
	}
	if len(p.groups) == 0 && !p.hidden {
		return nil
	}
	var parts []string
	out := make([]LinkGroup, 0, len(p.groups))
	for _, g := range p.groups {
		out = append(out, *g)
		n := fmt.Sprint(g.Count)
		if g.More {
			n += "+"
		}
		switch g.Reason {
		case "submitted":
			parts = append(parts, fmt.Sprintf("%s %s yang sudah diajukan (batalkan dulu)", n, g.ModelLabel))
		case "denied":
			parts = append(parts, fmt.Sprintf("%s %s yang tidak boleh kamu ubah atau hapus", n, g.ModelLabel))
		default:
			parts = append(parts, fmt.Sprintf("%s %s", n, g.ModelLabel))
		}
	}
	msg := "Tidak bisa dihapus: masih ditautkan oleh "
	switch {
	case len(parts) > 0 && p.hidden:
		msg += strings.Join(parts, ", ") + ", dan record lain yang tidak bisa kamu lihat."
	case len(parts) > 0:
		msg += strings.Join(parts, ", ") + "."
	default:
		msg += "record lain yang tidak bisa kamu lihat. Minta pemilik memeriksanya."
	}
	return &LinkedError{Msg: msg, Blockers: out, Hidden: p.hidden}
}

// lockPlan takes the advisory lock and the row of every record p would change, in model and name order (contract 0106
// §6), before the deleted record's row is taken.
func (o *op) lockPlan(p *deletePlan) error {
	keys := map[string]*meta.Model{}
	for _, n := range p.del {
		keys[recKey(n.m.Name, n.name)] = n.m
	}
	for k, t := range p.nulls {
		keys[k] = t.m
	}
	order := make([]string, 0, len(keys))
	for k := range keys {
		order = append(order, k)
	}
	sort.Strings(order)
	for _, k := range order {
		m := keys[k]
		if _, err := o.lockRow(m, strings.TrimPrefix(k, m.Name+"/")); err != nil {
			return err
		}
	}
	return nil
}

// applyNulls empties the planned link fields (contract 0106 §5): only the value and modified_at change; each record gets
// one updated version, its pending approvals are voided and its event goes out.
func (o *op) applyNulls(p *deletePlan) error {
	for _, k := range p.order {
		t := p.nulls[k]
		after := cloneRecord(t.rec)
		changed := false
		for _, ed := range t.edits {
			ok, err := store.ClearLink(o.ctx, o.tx, o.actor.Org, ed.r, t.name, ed.target)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			changed = true
			if ed.r.Table == nil {
				after[ed.r.Field.Name] = nil
				continue
			}
			for _, row := range rows(after[ed.r.Table.Name]) {
				if str(row[ed.r.Field.Name]) == ed.target {
					row[ed.r.Field.Name] = nil
				}
			}
		}
		if !changed {
			continue
		}
		o.version(t.m, "updated", t.rec, after)
		if err := o.voidApprovals(t.m.Name, t.name, ""); err != nil {
			return err
		}
		if err := o.event(t.m, after, "updated"); err != nil {
			return err
		}
	}
	return nil
}

// deleteCascaded deletes one record a delete cascades to, as its own delete would (contract 0106 §4): its delete steps
// (its Sampah entry tied to the root's uid), the row, a deleted version, its approvals voided, its flows, its event.
func (o *op) deleteCascaded(n *delNode, root string) error {
	cur := n.rec
	if str(cur[store.RIDKey]) == "" {
		rid, err := store.FillRID(o.ctx, o.tx, o.actor.Org, n.m.Name, n.name)
		if err != nil {
			return err
		}
		cur[store.RIDKey] = rid
	}
	o.cascadeOf = root
	for _, step := range deleteSteps {
		if err := step(o, n.m, cur); err != nil {
			o.cascadeOf = ""
			return err
		}
	}
	o.cascadeOf = ""
	if err := store.Delete(o.ctx, o.tx, o.registry(), o.actor.Org, n.m, n.name); err != nil {
		return err
	}
	if !n.m.Trash {
		o.unbinned = append(o.unbinned, RecordRef{Model: n.m.Name, Name: n.name})
	}
	o.version(n.m, "deleted", cur, nil)
	if err := o.voidApprovals(n.m.Name, n.name, ""); err != nil {
		return err
	}
	if _, err := o.recordFlows(n.m, cur, cur, "deleted"); err != nil {
		return err
	}
	return o.event(n.m, cur, "deleted")
}

// RecordRef names one record.
type RecordRef struct {
	Model string `json:"model"`
	Name  string `json:"name"`
}
