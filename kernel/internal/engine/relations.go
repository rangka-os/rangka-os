package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// cascadeMaxBytes bounds the size as text (uncompressed, child rows included) of everything one delete removes or
	// empties besides its record, measured in SQL before anything is loaded (review N1): what the delete holds in memory
	// (its plan, the versions, the Sampah entries) stays a small multiple of it.
	cascadeMaxBytes int64 = 64 << 20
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
func (e *LinkedError) Unwrap() error { return &StatusError{Status: 409, Code: "linked", Msg: e.Msg} }

// celString quotes s as a CEL string literal.
func celString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// linkFilter is the list filter (CEL) that selects the records linking name through r.
func linkFilter(r store.LinkRef, name string) string {
	if r.Multi() {
		return fmt.Sprintf("%s.has(%s)", r.Field.Name, celString(name))
	}
	if r.Dyn != "" { // contract 0142: the model field names the model too
		mf := r.Field.ModelField()
		if r.Table != nil {
			return fmt.Sprintf("%s.exists(r, r.%s == %s && r.%s == %s)", r.Table.Name, mf, celString(r.Dyn), r.Field.Name, celString(name))
		}
		return fmt.Sprintf("%s == %s && %s == %s", mf, celString(r.Dyn), r.Field.Name, celString(name))
	}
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

// linkCount is how many records linking a record through one ref a caller can see (contract 0106 §3, §7). Total is every
// record the query selects, seen or not. More: every record evaluated for a conditional grant passed and more were left
// unevaluated, so Visible is a lower bound of visible records only. Hidden: some selected record is not visible to the
// caller (outside the row scope, failing the grant's if:, an unreadable model or field), or may not be (left unevaluated
// after a record failed, or past the request's load budget).
type linkCount struct {
	Visible int
	Total   int64
	More    bool
	Hidden  bool
}

// loadBudget bounds the records one request loads to evaluate conditional read grants, over every group (contract 0106
// §3, §7, review L1). A variable only so a test can make it bind; such a test must not run in parallel.
var linkLoadBudget = 500

// countVisible counts the records linking name through r that a can see: the read grant with its if:, the row scope and
// the link field visible. A conditional grant is evaluated on at most linkEvalCap records of the group and at most
// *budget records over the request.
func (e *Engine) countVisible(ctx context.Context, q pg.Querier, reg *meta.Registry, a Actor, r store.LinkRef, name string, lq store.LinkQuery, budget *int) (linkCount, error) {
	var c linkCount
	rs := e.rowScopeIn(reg, a)
	lq.Scope = scopeSQL(rs, r.Model)
	total, inScope, err := store.CountLinks(ctx, q, a.Org, r, name, lq)
	c.Total = total
	if err != nil || total == 0 {
		return c, err
	}
	c.Hidden = inScope < total
	pm := e.permModelIn(reg, r.Model.Name)
	if pm == nil {
		c.Hidden = true
		return c, nil
	}
	d := e.decide(a, pm, "read")
	if !d.maybe() || e.linkFieldHidden(a, r) {
		c.Hidden = true
		return c, nil
	}
	if d.all {
		c.Visible = int(inScope)
		return c, nil
	}
	limit := linkEvalCap
	if *budget < limit {
		limit = *budget
	}
	if limit <= 0 { // the request's budget is spent: nothing of this group is told, it counts as hidden
		c.Hidden = true
		return c, nil
	}
	names, err := store.LinkingNames(ctx, q, a.Org, r, name, lq, limit)
	if err != nil {
		return c, err
	}
	*budget -= len(names)
	links := map[string]map[string]any{}
	failed := false
	for _, n := range names {
		rec, err := store.Get(ctx, q, reg, a.Org, r.Model, n)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return c, err
		}
		if e.recordAllowed(ctx, q, a, r.Model, d, e.Output(r.Model, rec), links) {
			c.Visible++
		} else {
			failed = true
		}
	}
	// records left unevaluated may fail the if:, so they count as hidden (a flag without a number); More is set only
	// when every evaluated record passed, so it describes visible records alone (review M1)
	unevaluated := inScope > int64(len(names))
	c.Hidden = c.Hidden || failed || unevaluated
	c.More = unevaluated && !failed && len(names) == linkEvalCap
	return c, nil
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
	budget := linkLoadBudget
	// dynamic links whose select lists the model show here too (contract 0142 §2); a delete does not follow them
	for _, r := range append(store.LinkRefs(reg, model), store.DynamicLinkRefs(reg, model)...) {
		lq := store.LinkQuery{}
		if r.Model.Name == model {
			lq.Exclude = []string{name}
		}
		c, err := e.countVisible(ctx, e.DB, reg, a, r, name, lq, &budget)
		if err != nil {
			return nil, err
		}
		if c.Visible == 0 {
			continue
		}
		g := linkGroup(r, name)
		g.Count, g.More = c.Visible, c.More
		if r.Dyn == "" {
			g.OnDelete = r.Field.OnDelete()
		}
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
	bytes    int64 // stored size of the records in del and nulls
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

// markMore sets More on the blocker groups of r linking target: the names were cut at the query's limit, so their
// counts are lower bounds (review L3).
func (p *deletePlan) markMore(r store.LinkRef, target string) {
	prefix := r.Model.Name + "\x00" + r.Path() + "\x00" + target + "\x00"
	for k, g := range p.byKey {
		if strings.HasPrefix(k, prefix) {
			g.More = true
		}
	}
}

// effMode is the mode the engine applies for r (contract 0106 §4, §5): cascade never into a document, a table row or a
// ledger, set_null never on a ledger, a required field or a set_once field (emptying it would let the next edit point
// it elsewhere). The validator refuses those; a registry built otherwise restricts.
func effMode(r store.LinkRef) string {
	switch od := r.Field.OnDelete(); {
	case od == "cascade" && (r.Table != nil || r.Model.IsSubmittable || r.Model.AppendOnly || r.Multi()):
		return "restrict"
	case od == "set_null" && (r.Model.AppendOnly || r.Field.Required || r.Field.SetOnce):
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

// lockRow takes a referrer's row and loads it; nil when it is gone. A record the delete removes (forDelete) is taken
// for update, which waits for every save holding it for key share, so the scan of its own referrers that follows sees
// their links (review H1); one whose link it empties, for no key update. No advisory lock: the row lock alone orders the
// delete against a writer of the referrer (which takes its advisory lock, then the row), and row locks live in the
// tuples, not in the shared lock table (review M3).
func (o *op) lockRow(m *meta.Model, name string, forDelete bool) (store.Record, error) {
	if forDelete {
		if err := store.LockForDelete(o.ctx, o.tx, o.actor.Org, m, name); errors.Is(err, store.ErrNotFound) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	}
	rec, err := store.GetForUpdate(o.ctx, o.tx, o.registry(), o.actor.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return rec, err
}

// stillLinks reports whether rec still holds target in r's field (a referrer may have changed before it was locked).
func stillLinks(r store.LinkRef, rec store.Record, target string) bool {
	if r.Multi() {
		return slices.Contains(store.MultilinkNames(rec[r.Field.Name]), target)
	}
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
// would change is locked before it is judged (a cascaded record for update), and judged on what is stored then; without
// it (the first pass, which only finds what to lock) restrict referrers are not counted.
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
	load := func(rm *meta.Model, n string, forDelete bool) (store.Record, error) {
		if lock {
			return o.lockRow(rm, n, forDelete)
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
	tooHeavy := func() *deletePlan {
		p.tooLarge = fmt.Sprintf("Tidak bisa dihapus: data yang ikut terhapus atau berubah lebih dari %d MB. Hapus sebagian data terkait dulu, lalu coba lagi.", cascadeMaxBytes>>20)
		return p
	}
	// sizes of a batch of referrers, measured in SQL before any is loaded; only records the delete keeps count
	sizesOf := func(rm *meta.Model, names []string) (map[string]int64, error) {
		return store.RecordSizes(o.ctx, o.tx, reg, o.actor.Org, rm, names)
	}
	// keep says whether the delete may hold one more record of size n, adding it to the plan's total
	keep := func(n int64) bool {
		if p.bytes+n > cascadeMaxBytes {
			return false
		}
		p.bytes += n
		return true
	}
	// a referrer is judged in this order: gone or no longer linking, hidden (one flag, never counted toward the bounds:
	// review L2), then the bounds and what the caller may do
	queue := []*delNode{{m: m, name: name, depth: 0, rec: root}}
	for i := 0; i < len(queue); i++ {
		x := queue[i]
		for _, r := range refsTo(x.m.Name) {
			if effMode(r) != "cascade" {
				continue
			}
			limit := room() + 1
			names, err := store.LinkingNames(o.ctx, o.tx, o.actor.Org, r, x.name, store.LinkQuery{Exclude: exclude(r.Model), Live: true}, limit)
			if err != nil {
				return nil, err
			}
			sizes, err := sizesOf(r.Model, names)
			if err != nil {
				return nil, err
			}
			for _, n := range names {
				k := recKey(r.Model.Name, n)
				if p.inDel[k] {
					continue
				}
				rec, err := load(r.Model, n, true)
				if err != nil {
					return nil, err
				}
				if rec == nil || !stillLinks(r, rec, x.name) {
					continue
				}
				switch {
				case !o.canSee(r, rec):
					p.hidden = true
				case x.depth+1 > cascadeMaxDepth:
					return tooLarge(), nil
				case !o.canChange(r.Model, rec, "delete"):
					p.block(r, x.name, "denied", 1, false)
				case room() <= 0:
					return tooLarge(), nil
				case !keep(sizes[n]):
					return tooHeavy(), nil
				default:
					p.inDel[k] = true
					if !lock { // the first pass only finds what to lock: it keeps no payload
						rec = nil
					}
					node := &delNode{m: r.Model, name: n, depth: x.depth + 1, rec: rec}
					p.del = append(p.del, node)
					queue = append(queue, node)
				}
			}
			if len(names) == limit {
				p.markMore(r, x.name)
			}
		}
	}
	budget := linkLoadBudget
	for _, x := range queue {
		for _, r := range refsTo(x.m.Name) {
			lq := store.LinkQuery{Exclude: exclude(r.Model), Live: true}
			switch effMode(r) {
			case "cascade":
				continue
			case "set_null":
				limit := room() + 1
				names, err := store.LinkingNames(o.ctx, o.tx, o.actor.Org, r, x.name, lq, limit)
				if err != nil {
					return nil, err
				}
				sizes, err := sizesOf(r.Model, names)
				if err != nil {
					return nil, err
				}
				for _, n := range names {
					k := recKey(r.Model.Name, n)
					t := p.nulls[k]
					if t != nil && t.rec == nil { // the first pass keeps no payload; this target is planned already
						continue
					}
					var rec store.Record
					if t != nil {
						rec = t.rec
					} else if rec, err = load(r.Model, n, false); err != nil {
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
							if room() <= 0 {
								return tooLarge(), nil
							}
							if !keep(sizes[n]) {
								return tooHeavy(), nil
							}
							t = &nullTarget{m: r.Model, name: n, rec: rec}
							p.nulls[k] = t
							p.order = append(p.order, k)
						}
						t.edits = append(t.edits, nullEdit{r: r, target: x.name})
						if !lock {
							t.rec = nil
						}
					}
				}
				if len(names) == limit {
					p.markMore(r, x.name)
				}
			default: // restrict: every live referrer blocks, seen or not; the caller is told what they can see
				if !lock {
					continue
				}
				c, err := o.e.countVisible(o.ctx, o.tx, reg, o.actor, r, x.name, lq, &budget)
				if err != nil {
					return nil, err
				}
				if c.Total == 0 {
					continue
				}
				if c.Visible > 0 {
					p.block(r, x.name, "linked", c.Visible, c.More)
				}
				if c.Hidden {
					p.hidden = true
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

// lockPlan takes the row of every record p would change, in model and name order (contract 0106 §6), before the
// deleted record's row is taken: for update for the records it removes, for no key update for those whose link it
// empties.
func (o *op) lockPlan(p *deletePlan) error {
	keys := map[string]*meta.Model{}
	del := map[string]bool{}
	for _, n := range p.del {
		keys[recKey(n.m.Name, n.name)] = n.m
		del[recKey(n.m.Name, n.name)] = true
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
		if _, err := o.lockRow(m, strings.TrimPrefix(k, m.Name+"/"), del[k]); err != nil {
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
			if ed.r.Multi() {
				var kept []any
				for _, n := range store.MultilinkNames(after[ed.r.Field.Name]) {
					if n != ed.target {
						kept = append(kept, n)
					}
				}
				if kept == nil {
					kept = []any{}
				}
				after[ed.r.Field.Name] = kept
				continue
			}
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

// deleteCascadedRow removes one record a delete cascades to, as its own delete would (contract 0106 §4): its delete
// steps (its Sampah entry tied to the root's uid), the row, a deleted version, its approvals voided. Its flows and event
// run later, once every record of the delete is gone (afterDelete), so a flow cannot link a record still to be deleted
// (review H2).
func (o *op) deleteCascadedRow(n *delNode, root string) error {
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
	return o.voidApprovals(n.m.Name, n.name, "")
}

// afterDelete runs a deleted record's <model>.deleted flows (in the delete's transaction, contract 0031: one that
// refuses, or that links a record the delete removed, rolls everything back) and its event.
func (o *op) afterDelete(m *meta.Model, cur store.Record) error {
	if _, err := o.recordFlows(m, cur, cur, "deleted"); err != nil {
		return err
	}
	return o.event(m, cur, "deleted")
}

// noLinksLeft is a delete's last check before it commits (contract 0106 §4, review H2 and R1): no live record links any
// record the delete removed. A flow that ran in the delete (a removed record's <model>.deleted flow, which runs while
// the records around it still exist) could have linked one. It counts totals only (one indexed count per link to each
// removed record's model), and a refusal names nothing: 409 linked with the hidden flag, and the delete rolls back.
func (o *op) noLinksLeft(p *deletePlan) error {
	byModel := map[string][]string{}
	for k := range p.inDel {
		i := strings.Index(k, "/")
		byModel[k[:i]] = append(byModel[k[:i]], k[i+1:])
	}
	for model, names := range byModel {
		sort.Strings(names)
		for _, r := range store.LinkRefs(o.registry(), model) {
			// one presence query per link (a field, an x_ field or a table's row field) over every removed name of the
			// model (review N2)
			found, err := store.AnyLinks(o.ctx, o.tx, o.actor.Org, r, names, store.LinkQuery{Exclude: byModel[r.Model.Name], Live: true})
			if err != nil {
				return err
			}
			if found {
				return &LinkedError{Msg: "Tidak bisa dihapus: sebuah alur yang berjalan saat menghapus menautkan lagi data yang sedang dihapus. Periksa alur pada model terkait, lalu coba lagi.",
					Blockers: []LinkGroup{}, Hidden: true}
			}
		}
	}
	return nil
}

// deleteLockTimeout bounds every lock wait of a delete's transaction (review M3), set with set_config(…, true) so it
// ends with the transaction (contract 0040 §5): a delete stuck behind a long writer fails with 409 busy instead of
// holding its locks, and the saves queued behind them, indefinitely. A variable only so a test can shorten it.
var deleteLockTimeout = "5s"

// RecordRef names one record.
type RecordRef struct {
	Model string `json:"model"`
	Name  string `json:"name"`
}
