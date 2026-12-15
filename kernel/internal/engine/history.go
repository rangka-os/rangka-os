package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Record history (contract 0101). Every store write of a document of a tracked model leaves one version: the diff of
// the fields that write changed, taken from the records the engine holds in the write's transaction (before: what it
// read under the row lock; after: what it wrote). The versions of a unit of work are written in one statement just
// before it commits (flushVersions), so a rolled-back unit leaves none.

// Caps on a version (contract 0101 §4).
const (
	historyValueBytes   = 4 << 10  // one value's JSON
	historyVersionBytes = 64 << 10 // all values of one version
)

// Source says how a unit of work entered the kernel, for the attribution of its versions (contract 0101 §5).
type Source struct {
	Via     string // api, mcp, import, device, portal, schedule, job, connector; "" for kernel-internal work
	Kind    string // person, token, assistant, device; "" = decided from the actor
	TokenID int64  // rk_tokens.id of an API token
	IP      string // the client address the kernel sees (contract 0114 §1), for the access log (contract 0123 §2)
}

type sourceKey struct{}

// WithSource marks the units of work run under ctx as coming from s.
func WithSource(ctx context.Context, s Source) context.Context {
	return context.WithValue(ctx, sourceKey{}, s)
}

// WithVia is WithSource that only sets the channel, keeping the kind and token of a source already in ctx.
func WithVia(ctx context.Context, via string) context.Context {
	s, _ := ctx.Value(sourceKey{}).(Source)
	s.Via = via
	return WithSource(ctx, s)
}

func sourceOf(ctx context.Context) Source {
	s, _ := ctx.Value(sourceKey{}).(Source)
	return s
}

// ---------- the diff (contract 0101 §3)

// fieldChange is one field's before and after. Old is absent on a created version; Changed alone stands for a
// field whose values are not kept (track_changes: false, or past the version's budget).
type fieldChange struct {
	Old       json.RawMessage `json:"old,omitempty"`
	New       json.RawMessage `json:"new,omitempty"`
	Changed   bool            `json:"changed,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

type rowChange struct {
	Row    string                     `json:"row"`
	Idx    int64                      `json:"idx"`
	Values map[string]json.RawMessage `json:"values,omitempty"`
	Fields map[string]*fieldChange    `json:"fields,omitempty"`
}

type tableChange struct {
	Added   []rowChange `json:"added,omitempty"`
	Removed []rowChange `json:"removed,omitempty"`
	Changed []rowChange `json:"changed,omitempty"`
	// the counts that replace the rows of a version past historyVersionBytes (fitVersion)
	AddedN   int `json:"added_n,omitempty"`
	RemovedN int `json:"removed_n,omitempty"`
	ChangedN int `json:"changed_n,omitempty"`
}

type changeSet struct {
	Fields    map[string]*fieldChange `json:"fields,omitempty"`
	Tables    map[string]*tableChange `json:"tables,omitempty"`
	Truncated bool                    `json:"truncated,omitempty"`
	// Transition is set on the version a workflow transition wrote (contract 0107 §3 step 8)
	Transition *transitionChange `json:"transition,omitempty"`
	// By names what wrote a version outside a unit of work: "workflow migration" for a state migration (0107 §8)
	By string `json:"by,omitempty"`
	// Merge is set on the versions a merge wrote (contract 0124 §4): From on the target, Into on the source
	Merge *MergeNote `json:"merge,omitempty"`
}

// MergeNote is the merge a version records (contract 0124 §4): the target's version names the record merged into
// it (From), the source's last version the record it was merged into (Into).
type MergeNote struct {
	From string `json:"from,omitempty"`
	Into string `json:"into,omitempty"`
}

// transitionChange is the workflow transition a version records: its name and the states it left and entered.
type transitionChange struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

func (c *changeSet) empty() bool { return len(c.Fields) == 0 && len(c.Tables) == 0 }

// differ builds one version's changes within the version's byte budget.
type differ struct {
	reg  *meta.Registry
	left int
	cs   changeSet
}

// historyField reports whether the history looks at field f: stored by a person or a hook, not derived.
func historyField(f *meta.Field) bool {
	return f.Type != "table" && f.Compute == "" && f.MoneyOf() == ""
}

// encodeValue is v as JSON, an empty value read as the field type's zero (so null and "" compare equal).
func encodeValue(f *meta.Field, v any) []byte {
	if v == nil {
		v = store.Zero(f)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return b
}

// zeroValue reports whether b is the empty value of f.
func zeroValue(f *meta.Field, b []byte) bool {
	return string(b) == "null" || bytes.Equal(b, encodeValue(f, store.Zero(f))) || string(b) == `""`
}

// keep returns b as stored: a value over historyValueBytes is cut (a string on a character boundary, anything
// else to null), and the version's budget is spent; past the budget nothing is kept (ok false).
func (d *differ) keep(b []byte) (out json.RawMessage, truncated, ok bool) {
	if len(b) > historyValueBytes {
		truncated = true
		var s string
		if json.Unmarshal(b, &s) == nil {
			for len(s) > historyValueBytes-64 {
				_, size := utf8.DecodeLastRuneInString(s)
				s = s[:len(s)-size]
			}
			b, _ = json.Marshal(s)
		} else {
			b = []byte("null")
		}
	}
	if len(b) > d.left {
		d.cs.Truncated = true
		return nil, truncated, false
	}
	d.left -= len(b)
	if truncated {
		d.cs.Truncated = true
	}
	return json.RawMessage(b), truncated, true
}

// change is the fieldChange of f from old to new (old nil on a created version); nil when nothing changed.
func (d *differ) change(f *meta.Field, old, cur any, created bool) *fieldChange {
	nb := encodeValue(f, cur)
	if created {
		if zeroValue(f, nb) {
			return nil
		}
		if !f.ValuesTracked() {
			return &fieldChange{Changed: true}
		}
		v, tr, ok := d.keep(nb)
		if !ok {
			return &fieldChange{Changed: true}
		}
		return &fieldChange{New: v, Truncated: tr}
	}
	ob := encodeValue(f, old)
	if bytes.Equal(ob, nb) {
		return nil
	}
	if !f.ValuesTracked() {
		return &fieldChange{Changed: true}
	}
	o, tr1, ok1 := d.keep(ob)
	n, tr2, ok2 := d.keep(nb)
	if !ok1 || !ok2 {
		return &fieldChange{Changed: true, Truncated: tr1 || tr2}
	}
	return &fieldChange{Old: o, New: n, Truncated: tr1 || tr2}
}

// fields diffs the history fields of m between before and after into out (allocated on first change).
func (d *differ) fields(m *meta.Model, before, after map[string]any, created bool, out map[string]*fieldChange) map[string]*fieldChange {
	for _, f := range m.Fields {
		if !historyField(f) {
			continue
		}
		var old any
		if before != nil {
			old = before[f.Name]
		}
		if c := d.change(f, old, after[f.Name], created); c != nil {
			if out == nil {
				out = map[string]*fieldChange{}
			}
			out[f.Name] = c
		}
	}
	return out
}

// values are a row's non-empty history values (an added or removed row); fields whose values are not kept are left
// out, and past the budget the row keeps its name and position only.
func (d *differ) values(m *meta.Model, row map[string]any) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for _, f := range m.Fields {
		if !historyField(f) || !f.ValuesTracked() {
			continue
		}
		b := encodeValue(f, row[f.Name])
		if zeroValue(f, b) {
			continue
		}
		v, _, ok := d.keep(b)
		if !ok {
			return out
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[f.Name] = v
	}
	return out
}

// tables diffs the child rows of every table field of m, matched by row name.
func (d *differ) tables(m *meta.Model, before, after map[string]any) {
	for _, f := range m.Fields {
		if f.Type != "table" {
			continue
		}
		cm := d.reg.Model(f.Of)
		if cm == nil {
			continue
		}
		var tc tableChange
		var bRows []map[string]any
		if before != nil {
			bRows = rows(before[f.Name])
		}
		aRows := rows(after[f.Name])
		old := make(map[string]map[string]any, len(bRows))
		for _, r := range bRows {
			old[str(r["name"])] = r
		}
		seen := make(map[string]bool, len(aRows))
		for i, r := range aRows {
			n := str(r["name"])
			seen[n] = true
			idx := toInt(r["idx"])
			if idx == 0 {
				idx = int64(i + 1)
			}
			if o, ok := old[n]; ok && n != "" {
				if fc := d.fields(cm, o, r, false, nil); fc != nil {
					tc.Changed = append(tc.Changed, rowChange{Row: n, Idx: idx, Fields: fc})
				}
				continue
			}
			tc.Added = append(tc.Added, rowChange{Row: n, Idx: idx, Values: d.values(cm, r)})
		}
		for i, r := range bRows {
			n := str(r["name"])
			if seen[n] && n != "" {
				continue
			}
			idx := toInt(r["idx"])
			if idx == 0 {
				idx = int64(i + 1)
			}
			tc.Removed = append(tc.Removed, rowChange{Row: n, Idx: idx, Values: d.values(cm, r)})
		}
		if len(tc.Added)+len(tc.Removed)+len(tc.Changed) > 0 {
			if d.cs.Tables == nil {
				d.cs.Tables = map[string]*tableChange{}
			}
			d.cs.Tables[f.Name] = &tc
		}
	}
}

// diffRecord is the changes of a store write of m from before to after (before nil: created; after nil: deleted).
func diffRecord(reg *meta.Registry, m *meta.Model, opName string, before, after map[string]any) changeSet {
	d := &differ{reg: reg, left: historyVersionBytes}
	if after == nil || opName == "restored" { // the record is in Sampah, or came back from it whole (contract 0104 §4)
		return d.cs
	}
	created := before == nil
	d.cs.Fields = d.fields(m, before, after, created, nil)
	if !created {
		if on, nn := str(before["name"]), str(after["name"]); on != nn && on != "" && nn != "" {
			if d.cs.Fields == nil {
				d.cs.Fields = map[string]*fieldChange{}
			}
			ob, _ := json.Marshal(on)
			nb, _ := json.Marshal(nn)
			d.cs.Fields["name"] = &fieldChange{Old: ob, New: nb}
		}
	}
	d.tables(m, before, after)
	return d.cs
}

// ---------- capture

// historyBuf is the record history a unit of work collects (contract 0101 §2): every op of the unit shares it (an
// approval's inner op too), and runOnce writes it just before the commit.
type historyBuf struct {
	versions []store.NewVersion
}

// fitVersion encodes cs within historyVersionBytes, counting every byte of the stored JSON: past the cap the tables
// keep only how many rows were added, removed and changed, then the fields keep only that they changed, and the
// version is marked truncated.
func fitVersion(cs changeSet) []byte {
	b, err := json.Marshal(cs)
	if err != nil {
		return []byte("{}")
	}
	if len(b) <= historyVersionBytes {
		return b
	}
	cs.Truncated = true
	for name, t := range cs.Tables {
		cs.Tables[name] = &tableChange{AddedN: len(t.Added) + t.AddedN, RemovedN: len(t.Removed) + t.RemovedN, ChangedN: len(t.Changed) + t.ChangedN}
	}
	if b, err = json.Marshal(cs); err == nil && len(b) <= historyVersionBytes {
		return b
	}
	for name, c := range cs.Fields {
		cs.Fields[name] = &fieldChange{Changed: true, Truncated: c.Truncated || c.Old != nil || c.New != nil}
	}
	if b, err = json.Marshal(cs); err == nil && len(b) <= historyVersionBytes {
		return b
	}
	return []byte(`{"truncated":true}`)
}

// ridOf is the incarnation id a write's records carry (after first: a create knows it only after the insert).
func ridOf(before, after store.Record) string {
	if after != nil {
		if r := str(after[store.RIDKey]); r != "" {
			return r
		}
	}
	if before != nil {
		return str(before[store.RIDKey])
	}
	return ""
}

// version records one store write of document m (contract 0101 §2). before is nil for a create, after nil for a
// delete. Nothing is recorded for a model that opts out, or outside a unit of work that keeps history.
func (o *op) version(m *meta.Model, opName string, before, after store.Record) {
	o.versionNote(m, opName, before, after, nil)
}

// versionNote is version with the merge a version records (contract 0124 §4), nil for any other write.
func (o *op) versionNote(m *meta.Model, opName string, before, after store.Record, merge *MergeNote) {
	if o.hist == nil || m == nil || !m.TrackChanges || m.IsChild {
		return
	}
	rid := ridOf(before, after)
	if rid == "" { // a row the background backfill has not reached yet (contract 0101 §1a)
		if after != nil {
			if r, err := store.FillRID(o.ctx, o.tx, o.actor.Org, m.Name, str(after["name"])); err == nil {
				rid = r
			}
		}
		if rid == "" { // a delete of such a row: its history starts and ends with this version
			rid = newUUID()
		}
	}
	cs := diffRecord(o.registry(), m, opName, before, after)
	if tc := o.takeTransitionNote(m, before); tc != nil { // contract 0107 §3 step 8
		cs.Transition = tc
		if opName == "updated" {
			opName = "transitioned"
		}
	}
	if opName == "updated" && cs.empty() {
		return // a save that changed nothing the history keeps
	}
	cs.Merge = merge
	name := ""
	if after != nil {
		name = str(after["name"])
	} else if before != nil {
		name = str(before["name"])
	}
	src := sourceOf(o.ctx)
	kind, via, device := o.attribution()
	v := store.NewVersion{Model: m.Name, RID: rid, Name: name, Op: opName, Actor: o.actor.ID, ActorKind: kind, Via: via, Flow: o.flow,
		RunID: o.flowRun, Hook: o.hook, Device: device, Changes: fitVersion(cs)}
	if src.TokenID != 0 {
		id := src.TokenID
		v.TokenID = &id
	}
	if im, ok := store.ImpersonationFrom(o.ctx); ok { // contract 0152 §5
		v.Impersonator = im.By
	}
	o.hist.versions = append(o.hist.versions, v)
}

// flushVersions writes the unit's versions in one statement; runOnce calls it before commit.
func (o *op) flushVersions() error {
	if o.hist == nil || len(o.hist.versions) == 0 {
		return nil
	}
	err := store.WriteVersions(o.ctx, o.tx, o.actor.Org, o.hist.versions)
	o.hist.versions = nil
	return err
}

// ---------- reading (contract 0101 §7)

// VersionField is one field of a version as a caller sees it.
type VersionField struct {
	Field     string          `json:"field"`
	Label     string          `json:"label"`
	Old       json.RawMessage `json:"old,omitempty"`
	New       json.RawMessage `json:"new,omitempty"`
	Changed   bool            `json:"changed,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// VersionRow is one child row change.
type VersionRow struct {
	Op     string                     `json:"op"` // added, removed, changed
	Row    string                     `json:"row"`
	Idx    int64                      `json:"idx"`
	Values map[string]json.RawMessage `json:"values,omitempty"`
	Fields []VersionField             `json:"fields,omitempty"`
}

// VersionTable is the row changes of one table field. Counts replaces Rows in a version too large to keep its rows
// (contract 0101 §4).
type VersionTable struct {
	Field  string        `json:"field"`
	Label  string        `json:"label"`
	Rows   []VersionRow  `json:"rows"`
	Counts *VersionCount `json:"counts,omitempty"`
}

// VersionCount is how many rows a version added, removed and changed when it was too large to keep them.
type VersionCount struct {
	Added   int `json:"added"`
	Removed int `json:"removed"`
	Changed int `json:"changed,omitempty"`
}

// VersionItem is one version as a caller sees it.
type VersionItem struct {
	ID        string         `json:"id"`
	At        string         `json:"at"`
	Op        string         `json:"op"`
	Name      string         `json:"name"` // the record's name when it was written (a draft's, before its number)
	Actor     string         `json:"actor"`
	ActorKind string         `json:"actor_kind"`
	Via       string         `json:"via"`
	Flow      string         `json:"flow"`
	RunID     string         `json:"run_id"`
	Hook      string         `json:"hook"`
	TokenID   *int64         `json:"token_id"`
	Device    string         `json:"device"`
	Fields    []VersionField `json:"fields"`
	Tables    []VersionTable `json:"tables"`
	Truncated bool           `json:"truncated"`
	// Transition is the workflow transition the version recorded (contract 0107 §3), nil for any other write
	Transition *VersionTransition `json:"transition,omitempty"`
	// By is "workflow migration" on the entry a state migration wrote (contract 0107 §8), "" otherwise
	By string `json:"by,omitempty"`
	// Merge names the other record of a merge on a merged version (contract 0124 §4), nil otherwise
	Merge *MergeNote `json:"merge,omitempty"`
	// Impersonator is who was behind the write while viewing the app as Actor (contract 0152 §5), "" otherwise
	Impersonator string `json:"impersonator,omitempty"`
}

// versionTransition is a stored transition entry as a sees it: nil when the workflow field is hidden from a.
func versionTransition(e *Engine, a Actor, m *meta.Model, tc *transitionChange) *VersionTransition {
	if tc == nil {
		return nil
	}
	if w := m.Workflow; w != nil && e.FieldHidden(a, m, m.Field(w.Field)) {
		return nil
	}
	vt := &VersionTransition{Name: tc.Name, Label: tc.Name, From: tc.From, FromLabel: tc.From, To: tc.To, ToLabel: tc.To}
	if w := m.Workflow; w != nil { // the labels of the workflow as it is now; a state or transition since removed keeps its name
		if t := w.Transition(tc.Name); t != nil {
			vt.Label = transitionLabel(t)
		}
		if st := m.WorkflowState(tc.From); st != nil {
			vt.FromLabel = stateLabel(st)
		}
		if st := m.WorkflowState(tc.To); st != nil {
			vt.ToLabel = stateLabel(st)
		}
	}
	return vt
}

// VersionTransition is a workflow transition as the history shows it, with the labels of the current workflow.
type VersionTransition struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	From      string `json:"from"`
	FromLabel string `json:"from_label"`
	To        string `json:"to"`
	ToLabel   string `json:"to_label"`
}

// VersionPage is a page of a record's history, newest first; UID is the record incarnation's id, Next the cursor of
// the following page (nil on the last).
type VersionPage struct {
	UID  string        `json:"uid"`
	Data []VersionItem `json:"data"`
	Next *string       `json:"next"`
}

// Bounds on one history read (contract 0101 §7): a page stops early, with next, when it has read historyReadRows
// versions or historyReadBytes of stored history, each version charged historyRowCost on top of its size, so many
// small versions hidden from the reader cost as much as a few large ones.
const (
	historyReadBytes = 2 << 20
	historyReadRows  = 2000
	historyRowCost   = 256
)

// Versions lists the history of model/name for a, newest first: limit 1 to 100 (default 50), before the id cursor of
// the previous page. a must be able to read the record now (the same check and the same errors as Get); the history is
// the record's own incarnation (its _rid), never another record's that once had the name. Every field hidden from a by
// the current rules is left out, and an update left with nothing a may see is left out whole.
func (e *Engine) Versions(ctx context.Context, a Actor, model, name string, before int64, limit int) (*VersionPage, error) {
	if _, err := e.Get(ctx, a, model, name); err != nil {
		return nil, err
	}
	m := e.Reg().Model(model)
	rid, err := store.RecordRID(ctx, e.DB, a.Org, m.Name, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound(model + " " + name)
	}
	if err != nil {
		return nil, err
	}
	if rid == "" { // not backfilled yet: no history, never another record's by name (contract 0101 §1a)
		return &VersionPage{Data: []VersionItem{}}, nil
	}
	return e.versionsOf(ctx, a, m, rid, before, limit)
}

// VersionsByUID is the history of the record incarnation uid of model, live or deleted (contract 0101 §7a): the owner
// only, who sees every field.
func (e *Engine) VersionsByUID(ctx context.Context, a Actor, model, uid string, before int64, limit int) (*VersionPage, error) {
	m, err := e.historyModel(a, model, uid)
	if err != nil {
		return nil, err
	}
	return e.versionsOf(ctx, a, m, uid, before, limit)
}

// Incarnations lists, for the owner, the record incarnations of model that were ever called name, newest first, so a
// deleted record's history can be found by its name (contract 0101 §7a).
func (e *Engine) Incarnations(ctx context.Context, a Actor, model, name string) ([]store.Incarnation, error) {
	m, err := e.historyModel(a, model, "")
	if err != nil {
		return nil, err
	}
	return store.ListIncarnations(ctx, e.DB, a.Org, m.Name, name)
}

// EraseVersions deletes every version of the record incarnation uid of model, for the owner, with an audit entry
// history.erased (contract 0101 §10a: a person's data erased on request). It reports how many versions went.
func (e *Engine) EraseVersions(ctx context.Context, a Actor, model, uid string) (int64, error) {
	m, err := e.historyModel(a, model, uid)
	if err != nil {
		return 0, err
	}
	var n int64
	err = e.run(ctx, a, func(o *op) error {
		var err error
		if n, err = store.EraseVersions(o.ctx, o.tx, a.Org, m.Name, uid); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "history.erased", m.Name+"/"+uid,
			fmt.Sprintf("riwayat %s %s dihapus (%d versi)", m.Name, uid, n), map[string]any{"model": m.Name, "uid": uid, "versions": n})
	})
	return n, err
}

var uidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// historyModel checks an owner-only history route: the owner (or a kernel actor), a document model, a well-formed uid
// ("" when the route takes none).
func (e *Engine) historyModel(a Actor, model, uid string) (*meta.Model, error) {
	if !unrestricted(a) {
		return nil, Denied(model, "history")
	}
	m := e.Reg().Model(model)
	if m == nil || m.IsChild {
		return nil, notFound("model " + model)
	}
	if uid != "" && !uidRe.MatchString(uid) {
		return nil, badRequest("uid must be a record uid (from the versions answer or the incarnations list)")
	}
	return m, nil
}

// versionsOf pages the versions of incarnation rid of m for a: up to limit items, and no more than historyReadBytes
// of stored history read.
func (e *Engine) versionsOf(ctx context.Context, a Actor, m *meta.Model, rid string, before int64, limit int) (*VersionPage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	reg := e.Reg()
	page := &VersionPage{UID: rid, Data: []VersionItem{}}
	cursor, read, rows := before, 0, 0
	const batch = 50 // at most 50 × 64 KiB fetched per round; 40 rounds reach historyReadRows
	for {
		vs, err := store.ListVersions(ctx, e.DB, a.Org, m.Name, rid, cursor, batch)
		if err != nil {
			return nil, err
		}
		for i, v := range vs {
			cursor = v.ID
			read += len(v.Changes) + historyRowCost
			rows++
			item, ok := e.versionFor(reg, a, m, v)
			if ok {
				page.Data = append(page.Data, item)
			}
			more := i < len(vs)-1 || len(vs) == batch
			if len(page.Data) == limit || read >= historyReadBytes || rows >= historyReadRows {
				if more {
					next := strconv.FormatInt(v.ID, 10)
					page.Next = &next
				}
				return page, nil
			}
		}
		if len(vs) < batch {
			return page, nil
		}
	}
}

// historyLabel is a field's label for the history ("Nomor" for the name a submit gives).
func historyLabel(f *meta.Field, name string) string {
	if f == nil {
		if name == "name" {
			return "Nomor"
		}
		return name
	}
	return labelOr(f)
}

// fieldFor resolves a stored field name of m for a: the field (nil for the name pseudo-field or a field the model no
// longer has), whether a may see it at all, and whether its values may be shown.
func (e *Engine) fieldFor(a Actor, m *meta.Model, name string) (f *meta.Field, visible, values bool) {
	if name == "name" && m.Field("name") == nil {
		return nil, true, true
	}
	f = m.Field(name)
	if f == nil {
		return nil, unrestricted(a), true // a field the model dropped: the owner only
	}
	if e.FieldHidden(a, m, f) {
		return f, false, false
	}
	return f, true, f.ValuesTracked()
}

// maskFields turns stored field changes into what a sees, in m's field order (unknown fields last, by name).
func (e *Engine) maskFields(a Actor, m *meta.Model, in map[string]*fieldChange) []VersionField {
	if len(in) == 0 {
		return nil
	}
	order := make(map[string]int, len(m.Fields)+1)
	order["name"] = -1
	for i, f := range m.Fields {
		order[f.Name] = i
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		oi, iok := order[keys[i]]
		oj, jok := order[keys[j]]
		switch {
		case iok && jok:
			return oi < oj
		case iok != jok:
			return iok
		}
		return keys[i] < keys[j]
	})
	var out []VersionField
	for _, k := range keys {
		c := in[k]
		f, visible, values := e.fieldFor(a, m, k)
		if !visible {
			continue
		}
		vf := VersionField{Field: k, Label: historyLabel(f, k), Changed: c.Changed, Truncated: c.Truncated}
		if values && !c.Changed {
			vf.Old, vf.New = c.Old, c.New
			if e.FieldMasked(a, m, f) { // contract 0143: a masked field's versions show its masked form
				vf.Old, vf.New = maskRaw(m, f, c.Old), maskRaw(m, f, c.New)
			}
		} else {
			vf.Changed, vf.Truncated = true, false
		}
		out = append(out, vf)
	}
	return out
}

// maskRaw is a stored JSON value of field f as an actor for whom f is masked sees it (contract 0143).
func maskRaw(m *meta.Model, f *meta.Field, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		v = string(raw)
	}
	out, err := json.Marshal(MaskValue(m, f, v))
	if err != nil {
		return json.RawMessage(`"` + MaskFill + `"`)
	}
	return out
}

// maskValues keeps the values of a row a may see.
func (e *Engine) maskValues(a Actor, m *meta.Model, in map[string]json.RawMessage) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for k, v := range in {
		if f, visible, values := e.fieldFor(a, m, k); visible && values {
			if out == nil {
				out = map[string]json.RawMessage{}
			}
			if e.FieldMasked(a, m, f) { // contract 0143
				v = maskRaw(m, f, v)
			}
			out[k] = v
		}
	}
	return out
}

// versionFor is v as a sees it; ok is false when nothing of an update is left to show.
func (e *Engine) versionFor(reg *meta.Registry, a Actor, m *meta.Model, v store.Version) (VersionItem, bool) {
	var cs changeSet
	_ = json.Unmarshal(v.Changes, &cs)
	item := VersionItem{ID: strconv.FormatInt(v.ID, 10), At: v.At.UTC().Format(time.RFC3339), Op: v.Op, Name: v.Name, Actor: v.Actor,
		ActorKind: v.ActorKind, Via: v.Via, Flow: v.Flow, RunID: v.RunID, Hook: v.Hook, TokenID: v.TokenID, Device: v.Device, Impersonator: v.Impersonator,
		Fields: e.maskFields(a, m, cs.Fields), Tables: []VersionTable{}, Truncated: cs.Truncated}
	if item.Fields == nil {
		item.Fields = []VersionField{}
	}
	tables := make([]string, 0, len(cs.Tables))
	for k := range cs.Tables {
		tables = append(tables, k)
	}
	sort.Slice(tables, func(i, j int) bool { return fieldIndex(m, tables[i]) < fieldIndex(m, tables[j]) })
	for _, tn := range tables {
		tf := m.Field(tn)
		if tf == nil && !unrestricted(a) {
			continue
		}
		if tf != nil && e.FieldHidden(a, m, tf) { // a table hidden from a: none of its rows (contract 0027)
			continue
		}
		var cm *meta.Model
		if tf != nil {
			cm = reg.Model(tf.Of)
		}
		if cm == nil {
			cm = &meta.Model{Name: tn} // a table the model dropped (owner only): its fields by name
		}
		tc := cs.Tables[tn]
		vt := VersionTable{Field: tn, Label: historyLabel(tf, tn)}
		for _, r := range tc.Changed {
			if fs := e.maskFields(a, cm, r.Fields); len(fs) > 0 {
				vt.Rows = append(vt.Rows, VersionRow{Op: "changed", Row: r.Row, Idx: r.Idx, Fields: fs})
			}
		}
		for _, r := range tc.Added {
			vt.Rows = append(vt.Rows, VersionRow{Op: "added", Row: r.Row, Idx: r.Idx, Values: e.maskValues(a, cm, r.Values)})
		}
		for _, r := range tc.Removed {
			vt.Rows = append(vt.Rows, VersionRow{Op: "removed", Row: r.Row, Idx: r.Idx, Values: e.maskValues(a, cm, r.Values)})
		}
		if tc.AddedN+tc.RemovedN+tc.ChangedN > 0 {
			vt.Counts = &VersionCount{Added: tc.AddedN, Removed: tc.RemovedN}
			if !e.hidesAny(reg, a, cm) { // a changed row may have changed only fields a cannot see
				vt.Counts.Changed = tc.ChangedN
			}
		}
		if vt.Rows == nil {
			vt.Rows = []VersionRow{}
		}
		if len(vt.Rows) > 0 || (vt.Counts != nil && vt.Counts.Added+vt.Counts.Removed+vt.Counts.Changed > 0) {
			item.Tables = append(item.Tables, vt)
		}
	}
	item.Transition = versionTransition(e, a, m, cs.Transition)
	item.By = cs.By
	item.Merge = cs.Merge
	if v.Op == "updated" && len(item.Fields) == 0 && len(item.Tables) == 0 {
		return item, false
	}
	if v.Op == "transitioned" && item.Transition == nil && len(item.Fields) == 0 && len(item.Tables) == 0 {
		return item, false // a transition of a workflow field hidden from a, with nothing else a may see
	}
	if item.Truncated && e.hidesAny(reg, a, m) {
		// the cut may have been in a field a cannot see: say so only when a visible value was cut
		item.Truncated = false
		for _, f := range item.Fields {
			item.Truncated = item.Truncated || f.Truncated
		}
		for _, t := range item.Tables {
			for _, r := range t.Rows {
				for _, f := range r.Fields {
					item.Truncated = item.Truncated || f.Truncated
				}
			}
		}
	}
	return item, true
}

// hidesAny reports whether a field of m or of one of its child models is hidden from a.
func (e *Engine) hidesAny(reg *meta.Registry, a Actor, m *meta.Model) bool {
	if unrestricted(a) {
		return false
	}
	if len(e.hiddenFields(a, m)) > 0 {
		return true
	}
	for _, f := range m.Fields {
		if f.Type == "table" {
			if cm := reg.Model(f.Of); cm != nil && len(e.hiddenFields(a, cm)) > 0 {
				return true
			}
		}
	}
	return false
}

func fieldIndex(m *meta.Model, name string) int {
	for i, f := range m.Fields {
		if f.Name == name {
			return i
		}
	}
	return len(m.Fields)
}

// ---------- retention (contract 0101 §10)

// historyKeepDays is the default of config.rk history.retention_days: ten years, as Indonesian tax law keeps books.
const historyKeepDays = 3650

// HistoryRetentionDays is config.rk history.retention_days for org (orgs.<id>.config first), at least 30.
func (e *Engine) HistoryRetentionDays(org string) int {
	n := int(toInt(e.Reg().OrgConfig(org, "history.retention_days")))
	if n <= 0 {
		return historyKeepDays
	}
	if n < 30 {
		return 30
	}
	return n
}

// Purge batches (contract 0101 §10): rows per statement, and how long one purge may run before it stops and leaves
// the rest to the next one.
const (
	historyPurgeBatch  = 5000
	historyPurgeBudget = 30 * time.Second
)

// PurgeHistory deletes, per organisation, the versions older than its retention, historyPurgeBatch rows per
// statement, until deadline (at most historyPurgeBudget from now; zero = that), and reports how many went. A lowered
// retention_days erases the older history at the next purges. ctx must not be limited to one org
// (pg.WithOrg(ctx, "")).
func (e *Engine) PurgeHistory(ctx context.Context, now, deadline time.Time) (int64, error) {
	orgs, err := store.VersionOrgs(ctx, e.DB)
	if err != nil {
		return 0, err
	}
	if limit := time.Now().Add(historyPurgeBudget); deadline.IsZero() || deadline.After(limit) {
		deadline = limit
	}
	var total int64
	for _, org := range orgs {
		cutoff := now.Add(-time.Duration(e.HistoryRetentionDays(org)) * 24 * time.Hour)
		for {
			if time.Now().After(deadline) || ctx.Err() != nil {
				return total, ctx.Err()
			}
			n, err := store.PruneVersionsBatch(ctx, e.DB, org, cutoff, historyPurgeBatch)
			if err != nil {
				return total, err
			}
			total += n
			if n < historyPurgeBatch {
				break
			}
		}
	}
	return total, nil
}

// FlowJobVia is the channel a queued flow job's writes are attributed to (contract 0101 §5): schedule for a job the
// scheduler queued, connector for a flow on a connector event, else job.
func (e *Engine) FlowJobVia(flow string, args map[string]any) string {
	if _, ok := args["scheduled_at"]; ok {
		return "schedule"
	}
	if f := e.Reg().Flows[flow]; f != nil && flowConnector(e, f) != "" {
		return "connector"
	}
	return "job"
}

// newUUID is a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
