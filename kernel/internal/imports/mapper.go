package imports

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// RowError is a problem in one source row (Row is the 1-based sheet row; the header row for file-level problems).
type RowError struct {
	Row     int    `json:"row"`
	Column  string `json:"column"`
	Message string `json:"message"`
}

// Lookup resolves link values inside the caller's org.
type Lookup interface {
	// Find returns the names of the records of model whose field equals value; field "name" matches by name.
	Find(model, field, value string) ([]string, error)
}

// Planned is one record to write. Rows are the source rows it came from; Keys holds one hash per source
// row (see keyer), empty when the import has no key; LineRows is the source row of each line of the lines field.
type Planned struct {
	Input    map[string]any
	Rows     []int
	Keys     []string
	LineRows []int
}

// Target is a link target the import creates because no record matched a value of a column with create: true
// (contract 0132 §4). Records hold engine.TargetRef(i) in its place.
type Target struct {
	Field  string         `json:"field"` // the map key, or "<lines field>.<key>"
	Column string         `json:"column"`
	Model  string         `json:"model"`
	Match  string         `json:"match"`
	Value  string         `json:"value"`
	Rows   []int          `json:"rows"`
	Input  map[string]any `json:"input"`
}

// Unresolved is a link value no record matched, on a column that does not create its targets (contract 0132 §4).
type Unresolved struct {
	Field  string `json:"field"`
	Column string `json:"column"`
	Model  string `json:"model"`
	Match  string `json:"match"`
	Value  string `json:"value"`
	Rows   []int  `json:"rows"`
}

// Mapping is the result of Map. A record with row errors is still returned so the preview can show it.
type Mapping struct {
	Records    []Planned
	Errors     []RowError
	Targets    []Target
	Unresolved []Unresolved
}

// MapOpts are Map's per-upload inputs: fixed parent values (per: outlet) and the person's choices for link values no
// record matched (field path -> value -> record name, contract 0132 §4).
type MapOpts struct {
	Scope  map[string]any
	Chosen map[string]map[string]string
	// Base is the organisation's base currency (contract 0159 §6): a currency column of an org whose base is not IDR
	// is read in major units (12,50) and stored as whole minor units (1250). "" is IDR.
	Base string
}

// maxUnresolvedRows bounds the rows listed per unresolved value or target.
const maxUnresolvedRows = 20

type mapper struct {
	reg        *meta.Registry
	lk         Lookup
	now        time.Time
	errs       []RowError
	found      map[lookupKey]lookupResult // Lookup results of this Map call
	chosen     map[string]map[string]string
	targets    []Target
	targetIdx  map[lookupKey]int
	unresolved []Unresolved
	unresIdx   map[string]int
	base       string // MapOpts.Base
}

// convert is ConvertIn with the upload's base currency.
func (mp *mapper) convert(f *meta.Field, column, cell string) (any, string) {
	return ConvertIn(f, column, cell, mp.base)
}

type lookupKey struct{ model, field, value string }

type lookupResult struct {
	names []string
	err   error
}

// Map turns the rows of t into record inputs for imp.Model. scope holds fixed parent values (per: outlet).
func Map(reg *meta.Registry, imp *meta.Import, t *Table, scope map[string]any, lk Lookup, now time.Time) *Mapping {
	return MapWith(reg, imp, t, lk, now, MapOpts{Scope: scope})
}

// groupColumns are the columns rows are grouped by: group, else for an update or upsert with lines the match
// field's column, so "parent key + row" lines update each parent once (contract 0132 §1).
func groupColumns(imp *meta.Import) []string {
	if len(imp.Group) > 0 || !imp.Updates() || imp.Lines == nil {
		return imp.Group
	}
	if mv, ok := imp.Map[imp.Match]; ok && mv.CEL == "" && mv.Column != "" {
		return []string{mv.Column}
	}
	return nil
}

// MapWith is Map with the per-upload options.
func MapWith(reg *meta.Registry, imp *meta.Import, t *Table, lk Lookup, now time.Time, opts MapOpts) *Mapping {
	out := &Mapping{}
	if errs := checkColumns(imp, t); len(errs) > 0 {
		out.Errors = errs
		return out
	}
	scope := opts.Scope
	mp := &mapper{reg: reg, lk: lk, now: now, found: map[lookupKey]lookupResult{}, chosen: opts.Chosen,
		targetIdx: map[lookupKey]int{}, unresIdx: map[string]int{}, base: opts.Base}
	model, lineModel := models(reg, imp)
	var linesField string
	if imp.Lines != nil {
		linesField = imp.Lines.Field
	}
	kr := newKeyer(reg, imp)
	groupBy := groupColumns(imp)

	var groups [][]Row
	idx := map[string]int{}
	for _, r := range t.Rows {
		if len(groupBy) == 0 {
			groups = append(groups, []Row{r})
			continue
		}
		k := joinCells(r, groupBy)
		if i, ok := idx[k]; ok {
			groups[i] = append(groups[i], r)
			continue
		}
		idx[k] = len(groups)
		groups = append(groups, []Row{r})
	}

	firstSeen := map[string]int{} // key hash -> first row
	for _, g := range groups {
		p := Planned{Input: map[string]any{}}
		for k, v := range scope {
			p.Input[k] = v
		}
		first := g[0]
		for _, name := range imp.MapOrder {
			mp.setValue(p.Input, model, name, name, imp.Map[name], first)
		}
		var lines []map[string]any
		for _, r := range g {
			p.Rows = append(p.Rows, r.Num)
			if len(imp.Key) > 0 {
				kk := kr.hash(r)
				p.Keys = append(p.Keys, kk)
				if prev, ok := firstSeen[kk]; ok {
					mp.errs = append(mp.errs, RowError{Row: r.Num, Column: imp.Key[0], Message: fmt.Sprintf("Baris ganda: sama dengan baris %d", prev)})
				} else {
					firstSeen[kk] = r.Num
				}
			}
			if imp.Lines != nil {
				line := map[string]any{}
				for _, name := range imp.Lines.MapOrder {
					mp.setValue(line, lineModel, name, linesField+"."+name, imp.Lines.Map[name], r)
				}
				if len(line) == 0 && imp.Updates() {
					continue // a row with only parent cells changes the parent, not its lines (contract 0132 §1)
				}
				lines = append(lines, line)
				p.LineRows = append(p.LineRows, r.Num)
			}
		}
		if imp.Lines != nil {
			p.Input[linesField] = lines
		}
		out.Records = append(out.Records, p)
	}
	out.Errors = mp.errs
	out.Targets = mp.targets
	out.Unresolved = mp.unresolved
	return out
}

func checkColumns(imp *meta.Import, t *Table) []RowError {
	count := map[string]int{}
	for _, h := range t.Headers {
		count[h]++
	}
	var cols []string
	add := func(c string) {
		if c == "" {
			return
		}
		for _, x := range cols {
			if x == c {
				return
			}
		}
		cols = append(cols, c)
	}
	for _, n := range imp.MapOrder {
		add(imp.Map[n].Column)
	}
	if imp.Lines != nil {
		for _, n := range imp.Lines.MapOrder {
			add(imp.Lines.Map[n].Column)
		}
	}
	for _, c := range imp.Key {
		add(c)
	}
	for _, c := range imp.Group {
		add(c)
	}
	var errs []RowError
	for _, c := range cols {
		switch {
		case count[c] == 0:
			errs = append(errs, RowError{Row: t.HeaderRow, Column: c, Message: fmt.Sprintf(`Kolom "%s" tidak ada di file`, c)})
		case count[c] > 1:
			errs = append(errs, RowError{Row: t.HeaderRow, Column: c, Message: fmt.Sprintf(`Kolom "%s" ada lebih dari satu di file`, c)})
		}
	}
	return errs
}

func joinCells(r Row, cols []string) string {
	vals := make([]string, len(cols))
	for i, c := range cols {
		vals[i] = r.Cells[c]
	}
	return strings.Join(vals, "\x1f")
}

// models returns the import's model and the model of its lines (nil when unknown or without lines).
func models(reg *meta.Registry, imp *meta.Import) (model, lineModel *meta.Model) {
	model = reg.Models[imp.Model]
	if imp.Lines != nil && model != nil {
		if f := model.Field(imp.Lines.Field); f != nil {
			lineModel = reg.Models[f.Of]
		}
	}
	return model, lineModel
}

// typedKey lists the field types whose cells are normalised before hashing, so a key does not depend on how
// a file writes the value (02/11/2026 in CSV, Excel serial 46328 in XLSX; "1.000" or 1000).
var typedKey = map[string]bool{"int": true, "currency": true, "rating": true, "float": true, "percent": true,
	"date": true, "datetime": true, "check": true, "time": true}

// keyer hashes the key columns of a row: hex SHA-256 of the values joined by "\x1f". A key column that is
// also mapped as a plain column (map or lines.map, no formula) to a typed field contributes the value Convert
// gives (yyyy-mm-dd, canonical integer or decimal); any other column, or a cell Convert rejects, its trimmed
// text.
type keyer struct {
	cols   []string
	fields []*meta.Field // per column; nil = text
}

func newKeyer(reg *meta.Registry, imp *meta.Import) *keyer {
	model, lineModel := models(reg, imp)
	typed := func(m *meta.Model, mv meta.MapValue, name, col string) *meta.Field {
		if m == nil || mv.CEL != "" || mv.Column != col {
			return nil
		}
		if f := m.Field(name); f != nil && typedKey[f.Type] {
			return f
		}
		return nil
	}
	k := &keyer{cols: imp.Key, fields: make([]*meta.Field, len(imp.Key))}
	for i, c := range imp.Key {
		for _, name := range imp.MapOrder {
			if f := typed(model, imp.Map[name], name, c); f != nil {
				k.fields[i] = f
				break
			}
		}
		if k.fields[i] != nil || imp.Lines == nil {
			continue
		}
		for _, name := range imp.Lines.MapOrder {
			if f := typed(lineModel, imp.Lines.Map[name], name, c); f != nil {
				k.fields[i] = f
				break
			}
		}
	}
	return k
}

func (k *keyer) hash(r Row) string {
	vals := make([]string, len(k.cols))
	for i, c := range k.cols {
		cell := strings.TrimSpace(r.Cells[c])
		vals[i] = cell
		if f := k.fields[i]; f != nil {
			if v, msg := Convert(f, c, cell); msg == "" && v != nil {
				vals[i] = fmt.Sprint(v)
			}
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(vals, "\x1f")))
	return hex.EncodeToString(sum[:])
}

// rowKeys returns the key hash of every row of t by row number; nil when the import has no key or the file
// lacks a column Map needs (Map reports that).
func rowKeys(reg *meta.Registry, imp *meta.Import, t *Table) map[int]string {
	if len(imp.Key) == 0 || len(checkColumns(imp, t)) > 0 {
		return nil
	}
	k := newKeyer(reg, imp)
	out := make(map[int]string, len(t.Rows))
	for _, r := range t.Rows {
		out[r.Num] = k.hash(r)
	}
	return out
}

// mapped applies a column's values: map (contract 0132 §1) to a trimmed cell; keys compare without case.
func mapped(mv meta.MapValue, cell string) string {
	if len(mv.Values) == 0 {
		return cell
	}
	if v, ok := mv.Values[strings.ToLower(strings.TrimSpace(cell))]; ok {
		return v
	}
	return cell
}

// setValue resolves one map entry for row r and stores it under name in dst; problems go to mp.errs. path names
// the entry for chosen values, targets and unresolved values ("<field>" or "<lines field>.<field>").
func (mp *mapper) setValue(dst map[string]any, model *meta.Model, name, path string, mv meta.MapValue, r Row) {
	var f *meta.Field
	if model != nil {
		f = model.Field(name)
	}
	if f == nil {
		f = &meta.Field{Name: name, Type: "data"}
	}
	column := mv.Column
	cell := r.Cells[mv.Column]
	if mv.CEL != "" {
		column = name
		env := &cel.Env{
			Vars: func(n string) (any, bool) {
				if n != "row" {
					return nil, false
				}
				m := make(map[string]any, len(r.Cells))
				for k, v := range r.Cells {
					m[k] = v
				}
				return m, true
			},
			Today: func() string { return mp.now.Format("2006-01-02") },
			Now:   func() time.Time { return mp.now },
		}
		v, err := cel.Eval(mv.CEL, env)
		if err != nil {
			mp.fail(r, column, fmt.Sprintf("Rumus untuk %s gagal: %s", name, err))
			return
		}
		if v == nil {
			cell = ""
		} else {
			cell = fmt.Sprint(v)
		}
	}
	if f.Type != "multilink" {
		cell = mapped(mv, cell)
	}
	if f.Type == "multilink" { // names separated by commas, each found as a link's cell is (contract 0115 §6)
		var out []any
		seen := map[string]bool{}
		for _, part := range strings.Split(cell, ",") {
			if part = strings.TrimSpace(mapped(mv, part)); part == "" {
				continue
			}
			v, msg := mp.link(f, mv, part, path, column, r)
			if msg != "" {
				mp.fail(r, column, msg)
				return
			}
			if n := fmt.Sprint(v); !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		if out != nil {
			dst[name] = out
		}
		return
	}
	if f.Type == "link" {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			return
		}
		v, msg := mp.link(f, mv, cell, path, column, r)
		if msg != "" {
			mp.fail(r, column, msg)
			return
		}
		dst[name] = v
		return
	}
	v, msg := mp.convert(f, column, cell)
	if msg != "" {
		mp.fail(r, column, msg)
		return
	}
	if v != nil {
		dst[name] = v
	}
}

func (mp *mapper) fail(r Row, column, msg string) {
	mp.errs = append(mp.errs, RowError{Row: r.Num, Column: column, Message: msg})
}

// find runs (or reuses) one lookup of this Map call.
func (mp *mapper) find(model, field, value string) ([]string, error) {
	lk := lookupKey{model, field, value}
	res, ok := mp.found[lk]
	if !ok {
		res.names, res.err = mp.lk.Find(model, field, value)
		mp.found[lk] = res
	}
	return res.names, res.err
}

func addRow(rows []int, n int) []int {
	if len(rows) >= maxUnresolvedRows || (len(rows) > 0 && rows[len(rows)-1] == n) {
		return rows
	}
	return append(rows, n)
}

// link resolves one link value: the person's choice for it (contract 0132 §4), else the record whose match field (or
// name) equals it; a value no record matches becomes a target when the column creates (create: true), else it is
// listed as unresolved and fails the row.
func (mp *mapper) link(f *meta.Field, mv meta.MapValue, cell, path, column string, r Row) (any, string) {
	target := mp.reg.Models[f.To]
	tname := f.To
	if target != nil && target.Label["id"] != "" {
		tname = target.Label["id"]
	}
	if name, ok := mp.chosen[path][cell]; ok {
		names, err := mp.find(f.To, "name", name)
		if err != nil {
			return nil, fmt.Sprintf("Gagal mencari %s: %s", tname, err)
		}
		if len(names) != 1 {
			return nil, fmt.Sprintf(`%s "%s" tidak ditemukan`, tname, name)
		}
		return names[0], ""
	}
	field := "name"
	if mv.Match != "" {
		field = mv.Match
	}
	names, err := mp.find(f.To, field, cell)
	if err != nil {
		return nil, fmt.Sprintf("Gagal mencari %s: %s", tname, err)
	}
	if len(names) == 0 && mv.Create && mv.Match != "" && target != nil {
		return mp.target(f, mv, target, tname, cell, path, column, r)
	}
	if len(names) == 0 {
		k := path + "\x1f" + cell
		i, seen := mp.unresIdx[k]
		if !seen {
			i = len(mp.unresolved)
			mp.unresIdx[k] = i
			mp.unresolved = append(mp.unresolved, Unresolved{Field: path, Column: column, Model: f.To, Match: field, Value: cell})
		}
		mp.unresolved[i].Rows = addRow(mp.unresolved[i].Rows, r.Num)
	}
	if mv.Match != "" {
		mf := mv.Match
		if target != nil {
			if tf := target.Field(mv.Match); tf != nil && tf.Label["id"] != "" {
				mf = tf.Label["id"]
			}
		}
		mf = strings.ToLower(mf)
		switch len(names) {
		case 0:
			return nil, fmt.Sprintf(`%s dengan %s "%s" tidak ditemukan`, tname, mf, cell)
		case 1:
			return names[0], ""
		}
		return nil, fmt.Sprintf(`%s dengan %s "%s" lebih dari satu`, tname, mf, cell)
	}
	switch len(names) {
	case 0:
		return nil, fmt.Sprintf(`%s "%s" tidak ditemukan`, tname, cell)
	case 1:
		return names[0], ""
	}
	return nil, fmt.Sprintf(`%s "%s" lebih dari satu`, tname, cell)
}

// target registers (or reuses) the creation of a missing link target: a new record of f.To with mv.Match set to the
// cell, converted as that field's cell is.
func (mp *mapper) target(f *meta.Field, mv meta.MapValue, tm *meta.Model, tname, cell, path, column string, r Row) (any, string) {
	k := lookupKey{f.To, mv.Match, cell}
	i, seen := mp.targetIdx[k]
	if !seen {
		var v any = cell
		if tf := tm.Field(mv.Match); tf != nil {
			cv, msg := mp.convert(tf, column, cell)
			if msg != "" {
				return nil, msg
			}
			v = cv
		}
		i = len(mp.targets)
		mp.targetIdx[k] = i
		mp.targets = append(mp.targets, Target{Field: path, Column: column, Model: f.To, Match: mv.Match, Value: cell,
			Input: map[string]any{mv.Match: v}})
	}
	mp.targets[i].Rows = addRow(mp.targets[i].Rows, r.Num)
	return engine.TargetRef(i), ""
}
