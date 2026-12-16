package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Tree and single models (contract 0112).

// ---------- tree writes

// lockTree takes m's tree lock for the unit of work before any row lock, so every structure change of one tree in one
// organisation runs one after the other in the same lock order (a re-parent cannot deadlock against an edit below it).
func (o *op) lockTree(m *meta.Model) error {
	if m.Tree == nil || m.IsChild {
		return nil
	}
	return store.LockTree(o.ctx, o.tx, o.actor.Org, m.Name)
}

// treeIssue turns a store tree error into the validation error of the parent field (contract 0112 §2); nil otherwise.
func treeIssue(m *meta.Model, err error) error {
	if m.Tree == nil {
		return nil
	}
	f := m.Field(m.Tree.Parent)
	switch {
	case errors.Is(err, store.ErrTreeCycle):
		return validation([]Issue{{Field: m.Tree.Parent, Code: "tree_cycle", Message: labelOr(f) + ": tidak bisa data ini sendiri atau turunannya"}}, nil)
	case errors.Is(err, store.ErrTreeDepth):
		return validation([]Issue{{Field: m.Tree.Parent, Code: "tree_depth", Message: fmt.Sprintf("%s: pohon paling dalam %d tingkat", labelOr(f), store.MaxTreeDepth)}}, nil)
	}
	return nil
}

// treeLinkIssue checks a link field value that points at a tree with a leaf_field (contract 0112 §3): a tree's own
// parent must be a group; any other link takes leaves only, unless the field says allow_group. nil when it passes.
func (o *op) treeLinkIssue(m *meta.Model, f *meta.Field, tm *meta.Model, value, at string) (*Issue, error) {
	if tm.Tree == nil || tm.Tree.LeafField == "" || tm.IsChild {
		return nil, nil
	}
	own := m == tm && f.Name == tm.Tree.Parent
	if !own && f.Raw["allow_group"] == true {
		return nil, nil
	}
	group, err := store.TreeIsGroup(o.ctx, o.tx, o.actor.Org, tm, value)
	if err != nil {
		return nil, err
	}
	switch {
	case own && !group:
		return &Issue{Field: at, Code: "tree_parent_not_group", Message: fmt.Sprintf("%s: %s bukan kelompok, jadi tidak bisa punya anak", labelOr(f), value)}, nil
	case !own && group:
		return &Issue{Field: at, Code: "tree_group_posting", Message: fmt.Sprintf("%s: %s adalah kelompok; pilih yang paling bawah", labelOr(f), value)}, nil
	}
	return nil, nil
}

// treeSaveIssues are the checks of a save of a tree record that need the stored record (contract 0112 §3): a group
// that has children stays a group, and a leaf that something posts to stays a leaf.
func (o *op) treeSaveIssues(m *meta.Model, cur, rec store.Record) ([]Issue, error) {
	if m.Tree == nil || m.Tree.LeafField == "" || cur == nil {
		return nil, nil
	}
	was, now := m.Tree.IsGroup(cur), m.Tree.IsGroup(rec)
	name := str(cur["name"])
	lf := m.Field(m.Tree.LeafField)
	switch {
	case was && !now:
		has, err := store.TreeHasChildren(o.ctx, o.tx, o.actor.Org, m, name)
		if err != nil {
			return nil, err
		}
		if has {
			return []Issue{{Field: m.Tree.LeafField, Code: "tree_group_has_children", Message: labelOr(lf) + ": kelompok ini masih punya anak; pindahkan anaknya dulu"}}, nil
		}
	case !was && now:
		used, err := o.treePosted(m, name)
		if err != nil {
			return nil, err
		}
		if used != "" {
			return []Issue{{Field: m.Tree.LeafField, Code: "tree_leaf_has_postings", Message: fmt.Sprintf("%s: %s masih dipakai di %s, jadi tidak bisa jadi kelompok", labelOr(lf), name, used)}}, nil
		}
	}
	return nil, nil
}

// treePosted returns the label of a model with a record whose link (other than the tree's own parent and fields with
// allow_group) points at record name of tree model m, or "".
func (o *op) treePosted(m *meta.Model, name string) (string, error) {
	reg := o.registry()
	for _, om := range reg.InstalledModels() {
		if om.IsVirtual() { // contract 0157: no table to search
			continue
		}
		for _, f := range om.Fields {
			if f.Type != "link" || f.To != m.Name || f.Raw["allow_group"] == true || (om == m && f.Name == m.Tree.Parent) || !store.IsColumn(f) {
				continue
			}
			res, err := o.tx.Query(o.ctx, fmt.Sprintf("select 1 from %s where org_id = $1 and %s = $2 limit 1",
				pg.QuoteIdent(store.TableName(om.Name)), pg.QuoteIdent(f.Name)), o.actor.Org, name)
			if err != nil {
				return "", err
			}
			if len(res.Rows) > 0 {
				if l := om.Label.Text(); l != "" {
					return l, nil
				}
				return om.Name, nil
			}
		}
	}
	return "", nil
}

// ---------- tree reads

// notATree is the answer to a tree filter or roll-up on a model without tree:.
func notATree(m *meta.Model) error {
	return &StatusError{Status: 400, Code: "not_a_tree", Msg: m.Name + " is not a tree model (contract 0112)"}
}

// treeOnly returns the names a list's descendants_of or ancestors_of keeps (nil: no tree filter). An anchor the actor
// could not read with GET /r/{model}/{name} keeps nothing, so the filter cannot tell a hidden record from a missing one.
func (e *Engine) treeOnly(ctx context.Context, a Actor, m *meta.Model, opts ListOpts) (map[string]bool, error) {
	if opts.DescendantsOf == "" && opts.AncestorsOf == "" {
		return nil, nil
	}
	if m.Tree == nil {
		return nil, notATree(m)
	}
	if opts.DescendantsOf != "" && opts.AncestorsOf != "" {
		return nil, badRequest("descendants_of and ancestors_of cannot be combined")
	}
	anchor, desc := opts.DescendantsOf, true
	if anchor == "" {
		anchor, desc = opts.AncestorsOf, false
	}
	if _, ok, err := e.readableLinkErr(ctx, a, e.RowScope(a), m.Name, anchor, map[string]map[string]any{}); err != nil {
		return nil, err
	} else if !ok {
		return map[string]bool{}, nil
	}
	return store.TreeRelatives(ctx, e.DB, a.Org, m, anchor, desc)
}

// tree is the scope's descendant_of / ancestor_of (cel.Env.Tree): whether record name of model is strictly below
// (descendant) or above record other. In a client filter the anchor other must be readable by the actor; the set of
// relatives is loaded once per anchor and kept in the scope's link cache, shared by every row of a request.
func (s *scope) tree(descendant bool, model, name, other string) (bool, error) {
	if model == "" {
		model = s.m.Name
	}
	tm := s.e.Reg().Models[model]
	if tm == nil || tm.Tree == nil {
		fn := "ancestor_of"
		if descendant {
			fn = "descendant_of"
		}
		return false, fmt.Errorf("%s(): %s is not a tree model", fn, model)
	}
	key := fmt.Sprintf("tree:%t:%t:%s/%s", descendant, s.client, model, other)
	set, ok := s.links[key]
	if !ok {
		set = map[string]any{}
		readable := true
		if s.client {
			_, okr, err := s.e.readableLinkErr(s.ctx, s.actor, s.rs, model, other, s.links)
			if err != nil {
				return false, &loadError{err}
			}
			readable = okr
		}
		if readable {
			names, err := store.TreeRelatives(s.ctx, s.q, s.org, tm, other, descendant)
			if err != nil {
				return false, &loadError{err}
			}
			for n := range names {
				set[n] = true
			}
		}
		s.links[key] = set
	}
	return set[name] == true, nil
}

// maxRollupGroups is how many groups a roll-up returns (contract 0112 §4); past it the answer says truncated.
const maxRollupGroups = 1000

// AggregateTree is Aggregate rolled up a tree (contract 0112 §4): group is a link field to a tree model, or name on
// a tree model itself, and each group sums the rows of its record and of every record below it. Groups are the tree
// records the caller may read that have at least one row in their subtree, parents before children (siblings by
// label); a row under a record the caller cannot read counts toward its nearest readable ancestor. Rows with an empty
// group field make the last group, key null.
func (e *Engine) AggregateTree(ctx context.Context, a Actor, model string, opts ListOpts, group string, fns []AggFn) (AggResult, error) {
	m, err := e.model(model)
	if err != nil {
		return AggResult{}, err
	}
	if group == "" {
		return AggResult{}, badRequest("rollup needs group: a link field to a tree model, or name on a tree model")
	}
	if err := checkAggregate(m, group, fns); err != nil {
		return AggResult{}, err
	}
	var tm *meta.Model
	if group == "name" && m.Tree != nil {
		tm = m
	} else if f := m.Field(group); f != nil && f.Type == "link" {
		if t := e.Reg().Models[f.To]; t != nil && t.Tree != nil {
			tm = t
		}
	}
	if tm == nil {
		return AggResult{}, &StatusError{Status: 400, Code: "not_a_tree", Msg: "rollup: " + group + " is not a link to a tree model (contract 0112 §4)"}
	}
	hidden := e.concealedFields(a, m) // nor a field masked for the caller (contract 0143)
	if hidden[group] {
		return AggResult{}, &StatusError{Status: 403, Code: "field_hidden", Msg: "Kolom " + group + " tidak bisa kamu lihat"}
	}
	for _, fn := range fns {
		if hidden[fn.Field] {
			return AggResult{}, &StatusError{Status: 403, Code: "field_hidden", Msg: "Kolom " + fn.Field + " tidak bisa kamu lihat"}
		}
	}
	rows, err := e.matching(ctx, a, m, opts)
	if err != nil {
		return AggResult{}, err
	}
	res := AggResult{Count: int64(len(rows)), Values: aggValues(rows, fns), Groups: []AggGroup{}}
	nodes, err := store.TreeNodes(ctx, e.DB, a.Org, tm)
	if err != nil {
		return AggResult{}, err
	}
	// the tree records the caller may read, with their titles
	var visible []store.Record
	if pm := e.permModel(tm.Name); pm != nil && e.decide(a, pm, "read").maybe() {
		if visible, err = e.matching(ctx, a, tm, ListOpts{}); err != nil {
			return AggResult{}, err
		}
	}
	rs := e.RowScope(a)
	labels := map[string]string{}
	for _, r := range visible {
		labels[str(r["name"])] = e.title(ctx, a, rs, tm.Name, r, 0, nil)
	}
	lines := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		lines[n.Name] = n.Line
	}
	byNode := map[string][]store.Record{}
	var empty []store.Record
	for _, r := range rows {
		k := str(r[group])
		if k == "" {
			empty = append(empty, r)
			continue
		}
		line, ok := lines[k]
		if !ok {
			line = []string{k}
		}
		for _, n := range line {
			if _, ok := labels[n]; ok {
				byNode[n] = append(byNode[n], r)
			}
		}
	}
	// the parent of a group is its nearest readable ancestor; children in label order, roots likewise
	parentOf, depthOf := map[string]string{}, map[string]int{}
	kids := map[string][]string{}
	for _, n := range nodes {
		if _, ok := byNode[n.Name]; !ok {
			continue
		}
		p, d := "", 0
		for _, anc := range n.Line[:len(n.Line)-1] {
			if _, ok := byNode[anc]; ok {
				p = anc
				d++
			}
		}
		parentOf[n.Name], depthOf[n.Name] = p, d
		kids[p] = append(kids[p], n.Name)
	}
	for _, l := range kids {
		sort.SliceStable(l, func(i, j int) bool {
			if li, lj := strings.ToLower(labels[l[i]]), strings.ToLower(labels[l[j]]); li != lj {
				return li < lj
			}
			return l[i] < l[j]
		})
	}
	var walk func(p string)
	walk = func(p string) {
		for _, n := range kids[p] {
			if len(res.Groups) >= maxRollupGroups {
				res.Truncated = true
				return
			}
			label := labels[n]
			if label == "" {
				label = n
			}
			res.Groups = append(res.Groups, AggGroup{Key: n, Label: label, Parent: parentOf[n], Depth: depthOf[n], Count: int64(len(byNode[n])), Values: aggValues(byNode[n], fns)})
			walk(n)
		}
	}
	walk("")
	if len(empty) > 0 {
		if len(res.Groups) >= maxRollupGroups {
			res.Truncated = true
		} else {
			res.Groups = append(res.Groups, AggGroup{Key: nil, Label: emptyGroupLabel, Count: int64(len(empty)), Values: aggValues(empty, fns)})
		}
	}
	return res, nil
}

// ---------- single models

// notSingle is the answer to a settings read or save on a model without single: true.
func notSingle(m *meta.Model) error {
	return &StatusError{Status: 400, Code: "not_single", Msg: m.Name + " is not a single (settings) model (contract 0112)"}
}

// singleExists is the answer to a second record of a single model.
func singleExists(m *meta.Model) error {
	return conflict("single_exists", m.Label.Text()+" sudah ada; ubah yang ada")
}

// IsSingle reports whether model is a single (settings) model.
func (e *Engine) IsSingle(model string) bool {
	m := e.Reg().Models[model]
	return m != nil && m.Single
}

// Single reads the organisation's record of single model (contract 0112 §5, GET /r/<model>). Before it is first saved
// the answer is the record as a save would start it (its defaults), with saved false; the read grant applies either
// way.
func (e *Engine) Single(ctx context.Context, a Actor, model string) (rec store.Record, saved bool, err error) {
	m, err := e.model(model)
	if err != nil {
		return nil, false, err
	}
	if !m.Single {
		return nil, false, notSingle(m)
	}
	ok, err := store.Exists(ctx, e.DB, a.Org, m.Name, m.Name)
	if err != nil {
		return nil, false, err
	}
	if ok {
		rec, err := e.Get(ctx, a, m.Name, m.Name)
		return rec, true, err
	}
	ctx, leave, err := e.gate.enter(ctx)
	if err != nil {
		return nil, false, err
	}
	defer leave()
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	o := &op{ctx: ctx, tx: tx, e: e, actor: a, reg: e.Reg(), touched: map[string]bool{}, links: map[string]map[string]any{}}
	rec, issues := e.normalize(m, map[string]any{}, nil, true)
	if len(issues) > 0 {
		return nil, false, validation(issues, nil)
	}
	o.prepare(m, rec, true)
	rec["name"] = m.Name
	rec = e.Output(m, rec)
	if err := o.authorize(m, "read", rec); err != nil {
		return nil, false, err
	}
	if err := e.Guard(ctx, a, m.Name, rec, "read"); err != nil {
		return nil, false, err
	}
	return e.Redact(a, m, rec), false, nil
}

// PutSingle saves the organisation's record of single model (contract 0112 §5, PUT /r/<model>): it creates it on
// the first save (the create grant) and updates it after (the write grant). created reports which.
func (e *Engine) PutSingle(ctx context.Context, a Actor, model string, body map[string]any) (res *Result, created bool, err error) {
	if err := e.VirtualRefusal(model, true); err != nil { // contract 0157 §5
		return nil, false, err
	}
	m, err := e.model(model)
	if err != nil {
		return nil, false, err
	}
	if !m.Single {
		return nil, false, notSingle(m)
	}
	delete(body, "name")
	for attempt := 0; attempt < 2; attempt++ {
		ok, err := store.Exists(ctx, e.DB, a.Org, m.Name, m.Name)
		if err != nil {
			return nil, false, err
		}
		if ok {
			res, err := e.Update(ctx, a, m.Name, m.Name, body)
			return res, false, err
		}
		res, err := e.Create(ctx, a, m.Name, body)
		var se *StatusError
		if errors.As(err, &se) && se.Code == "single_exists" { // another save made it meanwhile: update that one
			continue
		}
		return res, err == nil, err
	}
	return nil, false, singleExists(m)
}

// singlesCache holds the installed single models of the last registry asked about (a reload swaps it).
type singlesCache struct {
	reg    *meta.Registry
	models []*meta.Model
}

var singlesLast atomic.Pointer[singlesCache]

// singlesOf lists the installed single models of a registry.
func singlesOf(reg *meta.Registry) []*meta.Model {
	if c := singlesLast.Load(); c != nil && c.reg == reg {
		return c.models
	}
	var out []*meta.Model
	for _, m := range reg.InstalledModels() {
		if m.Single {
			out = append(out, m)
		}
	}
	singlesLast.Store(&singlesCache{reg: reg, models: out})
	return out
}

// settingsVar is the CEL settings global (contract 0112 §6): settings.<model> is the organisation's record of each
// single model, loaded when read; a record not saved yet reads as its defaults.
func (s *scope) settingsVar() map[string]any {
	out := map[string]any{}
	for _, m := range singlesOf(s.e.Reg()) {
		out[m.Name] = s.link(m.Name, m.Name)
	}
	return out
}
