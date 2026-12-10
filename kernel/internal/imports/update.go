package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Imports that update records, child rows and link values (contract 0132).

const (
	changesLimit = 200 // changes kept on an entry; the counts cover every record
	lineLimit    = 50  // child row changes kept per record; lines_count covers all
	// MaxValuesBytes and maxValues bound the form value "values" of a preview (§4).
	MaxValuesBytes = 64 << 10
	maxValues      = 500
)

// FieldChange is one field whose value differs between before and after the dry run.
type FieldChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// LineChange is one child row added, changed or removed. Index is its 1-based position after the change (before it,
// for a removed row); Row the sheet row it came from, 0 for a row kept from the record.
type LineChange struct {
	Index  int           `json:"index"`
	Row    int           `json:"row"`
	Action string        `json:"action"`
	Fields []FieldChange `json:"fields,omitempty"`
}

// LineCount counts the child row changes of one record.
type LineCount struct {
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Removed int `json:"removed"`
}

// Change is what the commit would do to one record (§3).
type Change struct {
	Row        int           `json:"row"`
	Rows       []int         `json:"rows"`
	Action     string        `json:"action"` // create | update | unchanged
	Name       string        `json:"name,omitempty"`
	Match      any           `json:"match,omitempty"`
	Fields     []FieldChange `json:"fields"`
	Lines      []LineChange  `json:"lines,omitempty"`
	LinesCount *LineCount    `json:"lines_count,omitempty"`
}

// Create is a link target the commit would create (§4).
type Create struct {
	Field string `json:"field"`
	Model string `json:"model"`
	Match string `json:"match"`
	Value string `json:"value"`
	Rows  []int  `json:"rows"`
}

// review is rk_imports.review: what the preview found beyond 0012's keys.
type review struct {
	Mode       string                       `json:"mode"`
	Created    int                          `json:"created"`
	Updated    int                          `json:"updated"`
	Unchanged  int                          `json:"unchanged"`
	Changes    []Change                     `json:"changes"`
	Creates    []Create                     `json:"creates"`
	Unresolved []Unresolved                 `json:"unresolved"`
	Values     map[string]map[string]string `json:"values"`
}

func parseReview(text string) (review, error) {
	var rv review
	if text == "" || text == "{}" {
		return rv, nil
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber() // money in from/to stays exact
	err := dec.Decode(&rv)
	return rv, err
}

func errBadValues() error {
	return &engine.StatusError{Status: 400, Code: "bad_values", Msg: "Pemetaan nilai tidak valid"}
}

// ParseValues reads the form value "values" of a preview (§4): {<field path>: {<value>: <record name>}} where the
// path is a link or multilink field of map, or "<lines field>.<field>" of lines.map. "" is no mapping.
func ParseValues(reg *meta.Registry, im *meta.Import, raw string) (map[string]map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if len(raw) > MaxValuesBytes {
		return nil, errBadValues()
	}
	var vals map[string]map[string]string
	if err := json.Unmarshal([]byte(raw), &vals); err != nil {
		return nil, errBadValues()
	}
	model, lineModel := models(reg, im)
	isLink := func(m *meta.Model, name string) bool {
		if m == nil {
			return false
		}
		f := m.Field(name)
		return f != nil && (f.Type == "link" || f.Type == "multilink")
	}
	n := 0
	for path, inner := range vals {
		ok := false
		if _, mapped := im.Map[path]; mapped && isLink(model, path) {
			ok = true
		} else if im.Lines != nil {
			if rest, cut := strings.CutPrefix(path, im.Lines.Field+"."); cut {
				_, mapped := im.Lines.Map[rest]
				ok = mapped && isLink(lineModel, rest)
			}
		}
		if !ok || inner == nil {
			return nil, errBadValues()
		}
		for k, v := range inner {
			if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" || len(v) > 140 {
				return nil, errBadValues()
			}
			n++
		}
	}
	if n > maxValues {
		return nil, errBadValues()
	}
	return vals, nil
}

// matchColumn is the column (or field name, for a formula) the match value comes from, for row errors.
func matchColumn(im *meta.Import) string {
	if mv, ok := im.Map[im.Match]; ok && mv.CEL == "" && mv.Column != "" {
		return mv.Column
	}
	return im.Match
}

// matchLabel is "<model label> dengan <field label>" (or the model label for name), lower-cased mid-sentence.
func matchWords(reg *meta.Registry, im *meta.Import) (model string, field string) {
	m := reg.Model(im.Model)
	model = im.Model
	if m != nil && m.Label.Text() != "" {
		model = m.Label.Text()
	}
	if im.Match == "name" || m == nil {
		return model, ""
	}
	field = im.Match
	if f := m.Field(im.Match); f != nil && f.Label.Text() != "" {
		field = f.Label.Text()
	}
	return model, strings.ToLower(field)
}

func notFoundMsg(reg *meta.Registry, im *meta.Import, v string) string {
	model, field := matchWords(reg, im)
	if field == "" {
		return fmt.Sprintf(`%s "%s" tidak ditemukan`, model, v)
	}
	return fmt.Sprintf(`%s dengan %s "%s" tidak ditemukan`, model, field, v)
}

// resolved is how one planned record meets the stored records: a create, or an update of Name.
type resolved struct {
	name     string
	stamp    string
	before   store.Record
	patch    map[string]any
	lineRows []int
	err      *RowError
}

// resolve finds the record a planned input updates (mode update or upsert): the one record whose match field equals
// the input's value (within the upload's outlet for per: outlet), read as the caller may read it. It builds the
// patch: the input without the match field, its lines met with the stored lines per lines.mode. An upsert whose
// value finds nothing is a create (name ""). Row problems come back in err; other errors stop the preview.
func (s *Service) resolve(ctx context.Context, a engine.Actor, im *meta.Import, p Planned, in map[string]any, outlet string) (resolved, error) {
	reg := s.Engine.Reg()
	m := reg.Model(im.Model)
	row := 0
	if len(p.Rows) > 0 {
		row = p.Rows[0]
	}
	fail := func(msg string) (resolved, error) {
		return resolved{err: &RowError{Row: row, Column: matchColumn(im), Message: msg}}, nil
	}
	v := in[im.Match]
	key := ""
	if v != nil {
		key = strings.TrimSpace(fmt.Sprint(v))
	}
	if key == "" {
		return fail(fmt.Sprintf(`Kolom "%s" harus diisi untuk mencari data yang diubah`, matchColumn(im)))
	}
	scopeField, scopeValue := "", ""
	if im.Per == "outlet" {
		scopeField, scopeValue = "outlet", outlet
	}
	names, err := store.FindByIn(ctx, s.DB, reg, a.Org, m, im.Match, key, scopeField, scopeValue)
	if err != nil {
		return resolved{}, err
	}
	switch {
	case len(names) == 0 && im.Mode == "upsert":
		return resolved{patch: in, lineRows: p.LineRows}, nil
	case len(names) == 0:
		return fail(notFoundMsg(reg, im, key))
	case len(names) > 1:
		model, field := matchWords(reg, im)
		return fail(fmt.Sprintf(`%s dengan %s "%s" lebih dari satu`, model, field, key))
	}
	before, err := s.Engine.Get(ctx, a, im.Model, names[0])
	var pe *engine.PermissionError
	switch {
	case engine.IsNotFound(err):
		return fail(notFoundMsg(reg, im, key))
	case errors.As(err, &pe):
		return fail(pe.Error())
	case err != nil:
		return resolved{}, err
	}
	raw, err := store.Get(ctx, s.DB, reg, a.Org, m, names[0]) // unredacted, as the commit's save loads it
	if err != nil {
		return resolved{}, err
	}
	patch := make(map[string]any, len(in))
	for k, val := range in {
		if k != im.Match {
			patch[k] = val
		}
	}
	lineRows := p.LineRows
	if im.Lines != nil && len(rowsOf(in[im.Lines.Field])) == 0 {
		delete(patch, im.Lines.Field) // no child cells: the lines stay as they are, in every lines mode
		lineRows = nil
	} else if im.Lines != nil {
		var rowErr *RowError
		patch[im.Lines.Field], lineRows, rowErr = meetLines(im, rowsOf(before[im.Lines.Field]), rowsOf(in[im.Lines.Field]), p.LineRows)
		if rowErr != nil {
			return resolved{err: rowErr}, nil
		}
	}
	return resolved{name: names[0], stamp: engine.RecordStamp(raw), before: before, patch: patch, lineRows: lineRows}, nil
}

func rowsOf(v any) []map[string]any {
	var out []map[string]any
	switch x := v.(type) {
	case []any:
		for _, r := range x {
			if m, ok := r.(map[string]any); ok {
				out = append(out, m)
			}
		}
	case []map[string]any:
		out = x
	}
	return out
}

// keptRow is a stored child row as sent back in a patch: its name (so hidden fields stay, 0027) and fields.
func keptRow(r map[string]any) map[string]any {
	out := make(map[string]any, len(r))
	for k, v := range r {
		if k != "idx" {
			out[k] = v
		}
	}
	return out
}

// meetLines builds the lines of an update's patch from the stored rows and the file's (contract 0132 §1) and the
// sheet row of each (0 for a kept row).
func meetLines(im *meta.Import, stored, file []map[string]any, fileRows []int) ([]any, []int, *RowError) {
	out := []any{}
	var rows []int
	switch im.Lines.LinesMode() {
	case "append":
		for _, r := range stored {
			out = append(out, keptRow(r))
			rows = append(rows, 0)
		}
	case "update":
		key := im.Lines.Key
		at := map[string]int{}
		for _, r := range stored {
			k := fmt.Sprint(r[key])
			if _, seen := at[k]; !seen && r[key] != nil && k != "" {
				at[k] = len(out)
			}
			out = append(out, keptRow(r))
			rows = append(rows, 0)
		}
		firstRow := map[string]int{}
		for j, fr := range file {
			src := 0
			if j < len(fileRows) {
				src = fileRows[j]
			}
			k := ""
			if fr[key] != nil {
				k = fmt.Sprint(fr[key])
			}
			if k != "" {
				if prev, dup := firstRow[k]; dup {
					col := key
					if mv, ok := im.Lines.Map[key]; ok && mv.CEL == "" && mv.Column != "" {
						col = mv.Column
					}
					return nil, nil, &RowError{Row: src, Column: col, Message: fmt.Sprintf("Baris ganda: sama dengan baris %d", prev)}
				}
				firstRow[k] = src
			}
			if i, ok := at[k]; ok && k != "" {
				merged := out[i].(map[string]any)
				for f, v := range fr {
					merged[f] = v
				}
				rows[i] = src
				continue
			}
			out = append(out, fr)
			rows = append(rows, src)
		}
		return out, rows, nil
	}
	for j, fr := range file { // replace, and append's new rows
		out = append(out, fr)
		src := 0
		if j < len(fileRows) {
			src = fileRows[j]
		}
		rows = append(rows, src)
	}
	return out, rows, nil
}

// sameValue compares two record values as the record API would write them.
func sameValue(a, b any) bool {
	if isEmpty(a) && isEmpty(b) {
		return true
	}
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	}
	return false
}

// skipDiff are child row keys that are not fields.
var skipDiff = map[string]bool{"name": true, "idx": true, "parent": true, "parent_field": true}

// fieldChanges lists, in the model's field order, the fields (tables left out) whose values differ.
func fieldChanges(m *meta.Model, before, after map[string]any) []FieldChange {
	out := []FieldChange{}
	if m == nil {
		return out
	}
	for _, f := range m.Fields {
		if f.Type == "table" || f.Type == "heading" || skipDiff[f.Name] {
			continue
		}
		_, inB := before[f.Name]
		_, inA := after[f.Name]
		if !inB && !inA { // hidden from the caller (0027)
			continue
		}
		if !sameValue(before[f.Name], after[f.Name]) {
			out = append(out, FieldChange{Field: f.Name, From: nilIfEmpty(before[f.Name]), To: nilIfEmpty(after[f.Name])})
		}
	}
	return out
}

func nilIfEmpty(v any) any {
	if isEmpty(v) {
		return nil
	}
	return v
}

// lineChanges compares the stored rows with the rows after the dry run: by position for lines.mode replace, else by
// row name (kept rows keep theirs; new rows get new names). rows is the sheet row of each row after, in order.
func lineChanges(cm *meta.Model, mode string, before, after []map[string]any, rows []int) ([]LineChange, LineCount) {
	var out []LineChange
	var cnt LineCount
	add := func(c LineChange) {
		if len(out) < lineLimit {
			out = append(out, c)
		}
	}
	rowAt := func(i int) int {
		if i < len(rows) {
			return rows[i]
		}
		return 0
	}
	if mode == "replace" {
		for i := 0; i < len(after) || i < len(before); i++ {
			switch {
			case i >= len(before):
				cnt.Added++
				add(LineChange{Index: i + 1, Row: rowAt(i), Action: "added", Fields: fieldChanges(cm, map[string]any{}, after[i])})
			case i >= len(after):
				cnt.Removed++
				add(LineChange{Index: i + 1, Action: "removed"})
			default:
				if fc := fieldChanges(cm, before[i], after[i]); len(fc) > 0 {
					cnt.Changed++
					add(LineChange{Index: i + 1, Row: rowAt(i), Action: "changed", Fields: fc})
				}
			}
		}
		return out, cnt
	}
	byName := map[string]map[string]any{}
	for _, r := range before {
		byName[fmt.Sprint(r["name"])] = r
	}
	kept := map[string]bool{}
	for i, r := range after {
		n := fmt.Sprint(r["name"])
		old, ok := byName[n]
		if !ok {
			cnt.Added++
			add(LineChange{Index: i + 1, Row: rowAt(i), Action: "added", Fields: fieldChanges(cm, map[string]any{}, r)})
			continue
		}
		kept[n] = true
		if fc := fieldChanges(cm, old, r); len(fc) > 0 {
			cnt.Changed++
			add(LineChange{Index: i + 1, Row: rowAt(i), Action: "changed", Fields: fc})
		}
	}
	for i, r := range before {
		if !kept[fmt.Sprint(r["name"])] {
			cnt.Removed++
			add(LineChange{Index: i + 1, Action: "removed"})
		}
	}
	return out, cnt
}

// createChange is a create's entry: its non-empty fields (from the input, in field order) and its rows as added.
func createChange(reg *meta.Registry, im *meta.Import, in map[string]any, rows []int, lineRows []int) Change {
	m := reg.Model(im.Model)
	c := Change{Action: "create", Rows: rows, Fields: fieldChanges(m, map[string]any{}, in)}
	if len(rows) > 0 {
		c.Row = rows[0]
	}
	if im.Updates() {
		c.Match = in[im.Match]
	}
	if im.Lines != nil {
		_, lm := models(reg, im)
		lines, cnt := lineChanges(lm, "replace", nil, rowsOf(in[im.Lines.Field]), lineRows)
		if cnt.Added > 0 {
			c.Lines, c.LinesCount = lines, &cnt
		}
	}
	return c
}

// updateChange is an update's entry from the record before and after the dry run.
func updateChange(reg *meta.Registry, im *meta.Import, name string, match any, before, after map[string]any, rows, lineRows []int) Change {
	m := reg.Model(im.Model)
	c := Change{Action: "update", Name: name, Match: match, Rows: rows, Fields: fieldChanges(m, before, after)}
	if len(rows) > 0 {
		c.Row = rows[0]
	}
	if im.Lines != nil {
		_, lm := models(reg, im)
		lines, cnt := lineChanges(lm, im.Lines.LinesMode(), rowsOf(before[im.Lines.Field]), rowsOf(after[im.Lines.Field]), lineRows)
		if cnt != (LineCount{}) {
			c.Lines, c.LinesCount = lines, &cnt
		}
	}
	if len(c.Fields) == 0 && c.LinesCount == nil {
		c.Action = "unchanged"
	}
	return c
}

// refusalRowErrors turns one record's refusal into row errors: a validation error per issue (as 0012 §3), any other
// refusal (not_draft, state_locked, permission, import_stale, ...) as its message on the record's first row and the
// match column.
func refusalRowErrors(im *meta.Import, err error, p planned) []RowError {
	var ve *engine.ValidationError
	if errors.As(err, &ve) {
		return validationRowErrors(im, []engine.ManyResult{{Err: err}}, []planned{p})
	}
	row := 0
	if len(p.Rows) > 0 {
		row = p.Rows[0]
	}
	col := ""
	if im.Updates() {
		col = matchColumn(im)
	}
	msg := err.Error()
	var se *engine.StatusError
	if errors.As(err, &se) && se.Code == engine.ScriptFailedCode { // a script refused the row (contract 0108): on its fields' columns
		issues, _ := se.Detail["errors"].([]engine.Issue)
		if len(issues) == 0 {
			f, _ := se.Detail["field"].(string)
			issues = []engine.Issue{{Field: f, Message: msg}}
		}
		lineRows := p.LineRows
		if lineRows == nil {
			lineRows = p.Rows
		}
		out := make([]RowError, 0, len(issues))
		for _, is := range issues {
			r, c := row, col
			if is.Field != "" {
				r, c = issueSource(im, is.Field, p.Rows, lineRows)
			}
			out = append(out, RowError{Row: r, Column: c, Message: is.Message})
		}
		return out
	}
	if errors.As(err, &se) && se.Code == "not_found" {
		msg = fmt.Sprintf(`Data "%s" tidak ditemukan`, p.Name)
	}
	return []RowError{{Row: row, Column: col, Message: msg}}
}

// targetRowErrors reports a link target the dry run or commit could not create, on the first row naming its value.
func targetRowErrors(reg *meta.Registry, targets []Target, res []engine.ManyResult) []RowError {
	var out []RowError
	for i, r := range res {
		if r.Err == nil || i >= len(targets) {
			continue
		}
		t := targets[i]
		tname := t.Model
		if m := reg.Model(t.Model); m != nil && m.Label.Text() != "" {
			tname = m.Label.Text()
		}
		row := 0
		if len(t.Rows) > 0 {
			row = t.Rows[0]
		}
		var ve *engine.ValidationError
		msgs := []string{r.Err.Error()}
		if errors.As(r.Err, &ve) && len(ve.Errors) > 0 {
			msgs = msgs[:0]
			for _, is := range ve.Errors {
				msgs = append(msgs, is.Message)
			}
		}
		out = append(out, RowError{Row: row, Column: t.Column, Message: fmt.Sprintf(`Gagal membuat %s "%s": %s`, tname, t.Value, strings.Join(msgs, "; "))})
	}
	return out
}

func targetsOf(ts []Target) []engine.ImportTarget {
	out := make([]engine.ImportTarget, len(ts))
	for i, t := range ts {
		out[i] = engine.ImportTarget{Model: t.Model, Input: t.Input}
	}
	return out
}

func createsOf(ts []Target) []Create {
	out := make([]Create, len(ts))
	for i, t := range ts {
		out[i] = Create{Field: t.Field, Model: t.Model, Match: t.Match, Value: t.Value, Rows: t.Rows}
	}
	return out
}
