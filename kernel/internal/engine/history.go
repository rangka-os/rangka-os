package engine

import (
	"bytes"
	"context"
	"encoding/json"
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
}

type changeSet struct {
	Fields    map[string]*fieldChange `json:"fields,omitempty"`
	Tables    map[string]*tableChange `json:"tables,omitempty"`
	Truncated bool                    `json:"truncated,omitempty"`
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
	if after == nil {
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

// version records one store write of document m (contract 0101 §2). before is nil for a create, after nil for a
// delete. Nothing is recorded for a model that opts out.
func (o *op) version(m *meta.Model, opName string, before, after store.Record) {
	if m == nil || !m.TrackChanges || m.IsChild {
		return
	}
	cs := diffRecord(o.registry(), m, opName, before, after)
	if opName == "updated" && cs.empty() {
		return // a save that changed nothing the history keeps
	}
	b, err := json.Marshal(cs)
	if err != nil {
		b = []byte("{}")
	}
	name := ""
	if after != nil {
		name = str(after["name"])
	} else if before != nil {
		name = str(before["name"])
	}
	src := sourceOf(o.ctx)
	v := store.NewVersion{Model: m.Name, Name: name, Op: opName, Actor: o.actor.ID, Via: src.Via, Flow: o.flow, RunID: o.flowRun,
		Hook: o.hook, Changes: b}
	if src.TokenID != 0 {
		id := src.TokenID
		v.TokenID = &id
	}
	if d := o.actor.Device; d != nil {
		v.Device = d.Code
		if deviceWriteOf(o.ctx) != nil {
			v.Via = "device"
		}
	}
	switch {
	case o.actor.System:
		v.ActorKind = "system"
	case src.Kind != "":
		v.ActorKind = src.Kind
	default:
		v.ActorKind = "person"
	}
	o.versions = append(o.versions, v)
}

// renameVersions makes the versions of model/from, stored and pending, follow a rename to to (a submit).
func (o *op) renameVersions(m *meta.Model, from, to string) {
	if m == nil || !m.TrackChanges {
		return
	}
	for i := range o.versions {
		if o.versions[i].Model == m.Name && o.versions[i].Name == from {
			o.versions[i].Name = to
		}
	}
	o.renames = append(o.renames, store.VersionRename{Model: m.Name, From: from, To: to})
}

// flushVersions writes the unit's versions (and renames) in one statement; runOnce calls it before commit.
func (o *op) flushVersions() error {
	if len(o.versions) == 0 && len(o.renames) == 0 {
		return nil
	}
	err := store.WriteVersions(o.ctx, o.tx, o.actor.Org, o.versions, o.renames)
	o.versions, o.renames = nil, nil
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

// VersionTable is the row changes of one table field.
type VersionTable struct {
	Field string       `json:"field"`
	Label string       `json:"label"`
	Rows  []VersionRow `json:"rows"`
}

// VersionItem is one version as a caller sees it.
type VersionItem struct {
	ID        string         `json:"id"`
	At        string         `json:"at"`
	Op        string         `json:"op"`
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
}

// VersionPage is a page of a record's history, newest first; Next is the cursor of the following page (nil on the
// last).
type VersionPage struct {
	Data []VersionItem `json:"data"`
	Next *string       `json:"next"`
}

// Versions lists the history of model/name for a, newest first: limit 1 to 100 (default 50), before the id cursor of
// the previous page. a must be able to read the record now (the same check and the same errors as Get); every field
// hidden from a by the current rules is left out, and an update left with nothing a may see is left out whole.
func (e *Engine) Versions(ctx context.Context, a Actor, model, name string, before int64, limit int) (*VersionPage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	if _, err := e.Get(ctx, a, model, name); err != nil {
		return nil, err
	}
	reg := e.Reg()
	m := reg.Model(model)
	page := &VersionPage{Data: []VersionItem{}}
	cursor := before
	batch := limit + 1
	if batch < 50 {
		batch = 50
	}
	for round := 0; round < 20; round++ {
		vs, err := store.ListVersions(ctx, e.DB, a.Org, m.Name, name, cursor, batch)
		if err != nil {
			return nil, err
		}
		for i, v := range vs {
			cursor = v.ID
			item, ok := e.versionFor(reg, a, m, v)
			if !ok {
				continue
			}
			page.Data = append(page.Data, item)
			if len(page.Data) == limit {
				if i < len(vs)-1 || len(vs) == batch {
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
	next := strconv.FormatInt(cursor, 10) // bounded work per request: the caller goes on from here
	page.Next = &next
	return page, nil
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
		} else {
			vf.Changed, vf.Truncated = true, false
		}
		out = append(out, vf)
	}
	return out
}

// maskValues keeps the values of a row a may see.
func (e *Engine) maskValues(a Actor, m *meta.Model, in map[string]json.RawMessage) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for k, v := range in {
		if _, visible, values := e.fieldFor(a, m, k); visible && values {
			if out == nil {
				out = map[string]json.RawMessage{}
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
	item := VersionItem{ID: strconv.FormatInt(v.ID, 10), At: v.At.UTC().Format(time.RFC3339), Op: v.Op, Actor: v.Actor,
		ActorKind: v.ActorKind, Via: v.Via, Flow: v.Flow, RunID: v.RunID, Hook: v.Hook, TokenID: v.TokenID, Device: v.Device,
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
		if len(vt.Rows) > 0 {
			item.Tables = append(item.Tables, vt)
		}
	}
	if v.Op == "updated" && len(item.Fields) == 0 && len(item.Tables) == 0 {
		return item, false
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

// PurgeHistory deletes, per organisation, the versions older than its retention, and reports how many went. ctx must
// not be limited to one org (pg.WithOrg(ctx, "")).
func (e *Engine) PurgeHistory(ctx context.Context, now time.Time) (int64, error) {
	orgs, err := store.VersionOrgs(ctx, e.DB)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, org := range orgs {
		cutoff := now.Add(-time.Duration(e.HistoryRetentionDays(org)) * 24 * time.Hour)
		n, err := store.PruneVersions(ctx, e.DB, org, cutoff)
		if err != nil {
			return total, err
		}
		total += n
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
