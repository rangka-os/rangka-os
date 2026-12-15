package engine

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Pivot (contract 0120 §2): the rows the list matches, grouped by up to three row axes and two column axes, with
// count/sum/avg/min/max per cell, per row, per column and overall. It reuses the list's matching (grants with their
// if:, row scope, filter and q), so it answers exactly what the list shows.

// Limits of contract 0120 §2.4.
const (
	PivotMaxRowKeys = 500
	PivotMaxColKeys = 60
)

// PivotSpec is what a pivot groups by and computes: axes (field or field:grain) and values (count, sum:<field>, …).
type PivotSpec struct {
	Rows   []string `json:"rows"`
	Cols   []string `json:"cols"`
	Values []string `json:"values"`
}

// PivotKey is one row or column of the pivot: the axis values and their labels.
type PivotKey struct {
	Keys   []any    `json:"keys"`
	Labels []string `json:"labels"`
}

// PivotResult is the answer of Pivot (contract 0120 §2).
type PivotResult struct {
	Rows      []string           `json:"rows"`
	Cols      []string           `json:"cols"`
	Values    []string           `json:"values"`
	RowKeys   []PivotKey         `json:"row_keys"`
	ColKeys   []PivotKey         `json:"col_keys"`
	Cells     [][]map[string]any `json:"cells"`
	RowTotals []map[string]any   `json:"row_totals"`
	ColTotals []map[string]any   `json:"col_totals"`
	Total     map[string]any     `json:"total"`
	Count     int64              `json:"count"`
	Truncated bool               `json:"truncated"`
}

// splitList splits a comma-separated parameter, dropping empty parts.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ParsePivotSpec reads the rows, cols and values parameters (comma-separated).
func ParsePivotSpec(rows, cols, values string) PivotSpec {
	return PivotSpec{Rows: splitList(rows), Cols: splitList(cols), Values: splitList(values)}
}

// Empty reports whether the spec names nothing (a saved view's or a report's applies then).
func (s PivotSpec) Empty() bool { return len(s.Rows) == 0 && len(s.Cols) == 0 && len(s.Values) == 0 }

// pivotAxis is a checked axis.
type pivotAxis struct {
	field, grain, typ string
	f                 *meta.Field // nil for a kernel column (status, created_at, …)
}

// axisType is the type a pivot of m groups name by, and whether it may: a field of ReportAxisTypes, or a kernel
// column (created_at, modified_at, created_by; status and docstatus of a submittable model).
func axisType(m *meta.Model, name string) (string, *meta.Field, bool) {
	if f := m.Field(name); f != nil {
		return f.Type, f, meta.ReportAxisTypes[f.Type]
	}
	t, ok := meta.ReportSystemAxis(map[string]any{"is_submittable": m.IsSubmittable}, name)
	return t, nil, ok
}

// pivot reference states, as the views' (refOK, refMissing, refHidden)
func (e *Engine) axisState(a Actor, m *meta.Model, axis string) int {
	name, grain := meta.SplitAxis(axis)
	t, f, ok := axisType(m, name)
	if !ok || (grain != "" && (!contains(meta.ReportGrains, grain) || t != "date" && t != "datetime")) {
		return refMissing
	}
	if f != nil && e.FieldConcealed(a, m, f) { // nor masked (contract 0143)
		return refHidden
	}
	return refOK
}

func (e *Engine) valueState(a Actor, m *meta.Model, value string) int {
	kind, field, has := strings.Cut(value, ":")
	if kind == "count" && !has {
		return refOK
	}
	if !has || field == "" || (kind != "sum" && kind != "avg" && kind != "min" && kind != "max") {
		return refMissing
	}
	f := m.Field(field)
	if f == nil || !meta.ReportValueTypes[f.Type] {
		return refMissing
	}
	if e.FieldConcealed(a, m, f) {
		return refHidden
	}
	return refOK
}

// checkPivot refuses a spec the pivot cannot compute (400) or one that groups or totals a field hidden from a (403
// field_hidden, contract 0027 §3), and returns its axes.
func (e *Engine) checkPivot(a Actor, m *meta.Model, spec PivotSpec) ([]pivotAxis, []pivotAxis, error) {
	if m.IsChild {
		return nil, nil, badRequest(m.Name + " rows are read through their parent document")
	}
	if m.Single { // one record per organisation (contract 0112 §5): nothing to group; a query report reads it
		return nil, nil, badRequest(m.Name + " is a single (settings) model: it holds one record, so there is nothing to pivot")
	}
	switch {
	case len(spec.Rows) > meta.ReportMaxRows:
		return nil, nil, badRequest(fmt.Sprintf("rows: at most %d", meta.ReportMaxRows))
	case len(spec.Cols) > meta.ReportMaxCols:
		return nil, nil, badRequest(fmt.Sprintf("cols: at most %d", meta.ReportMaxCols))
	case len(spec.Values) > meta.ReportMaxValues:
		return nil, nil, badRequest(fmt.Sprintf("values: at most %d", meta.ReportMaxValues))
	case len(spec.Values) == 0:
		return nil, nil, badRequest("values: name at least one (count, sum:<field>, avg:<field>, min:<field>, max:<field>)")
	}
	hidden := func(name string) error {
		return &StatusError{Status: 403, Code: "field_hidden", Msg: "Kolom " + name + " tidak bisa kamu lihat"}
	}
	seen := map[string]bool{}
	axes := func(key string, in []string) ([]pivotAxis, error) {
		var out []pivotAxis
		for _, ax := range in {
			name, grain := meta.SplitAxis(ax)
			switch e.axisState(a, m, ax) {
			case refHidden:
				return nil, hidden(name)
			case refMissing:
				return nil, badRequest(fmt.Sprintf("%s: %s is not a field %s can be grouped by (a text, number, yes/no, select, link or date field; a grain only on a date)", key, ax, m.Name))
			}
			if seen[name] {
				return nil, badRequest(key + ": " + name + " is used twice")
			}
			seen[name] = true
			t, f, _ := axisType(m, name)
			if grain == "" && (t == "date" || t == "datetime") {
				grain = "day"
			}
			out = append(out, pivotAxis{field: name, grain: grain, typ: t, f: f})
		}
		return out, nil
	}
	rows, err := axes("rows", spec.Rows)
	if err != nil {
		return nil, nil, err
	}
	cols, err := axes("cols", spec.Cols)
	if err != nil {
		return nil, nil, err
	}
	for _, v := range spec.Values {
		switch e.valueState(a, m, v) {
		case refHidden:
			_, field, _ := strings.Cut(v, ":")
			return nil, nil, hidden(field)
		case refMissing:
			return nil, nil, badRequest("values: " + v + " is not count or sum|avg|min|max of a number field of " + m.Name)
		}
	}
	return rows, cols, nil
}

// pivotAcc accumulates the values of one cell, row, column or the whole pivot.
type pivotAcc struct {
	n             int64
	sum, min, max []float64
	fields, kinds []string
	minSet        []bool
}

func newAcc(values []string) *pivotAcc {
	a := &pivotAcc{sum: make([]float64, len(values)), min: make([]float64, len(values)), max: make([]float64, len(values)),
		minSet: make([]bool, len(values))}
	for _, v := range values {
		k, f, _ := strings.Cut(v, ":")
		a.kinds, a.fields = append(a.kinds, k), append(a.fields, f)
	}
	return a
}

func (a *pivotAcc) add(r store.Record) {
	a.n++
	for i, f := range a.fields {
		if a.kinds[i] == "count" {
			continue
		}
		x := num(r[f]) // an empty value counts as 0 (contract 0018 clarifications)
		a.sum[i] += x
		if !a.minSet[i] || x < a.min[i] {
			a.min[i] = x
		}
		if !a.minSet[i] || x > a.max[i] {
			a.max[i] = x
		}
		a.minSet[i] = true
	}
}

// values are the accumulated values keyed as the spec names them, with the types of the dashboard aggregate.
func (a *pivotAcc) values(keys []string) map[string]any {
	out := make(map[string]any, len(keys))
	for i, k := range keys {
		switch a.kinds[i] {
		case "count":
			out[k] = a.n
		case "sum":
			out[k] = a.sum[i]
		case "avg":
			if a.n == 0 {
				out[k] = float64(0)
			} else {
				out[k] = a.sum[i] / float64(a.n)
			}
		case "min":
			out[k] = a.min[i]
		case "max":
			out[k] = a.max[i]
		}
	}
	return out
}

// Pivot groups the rows List matches for opts (contract 0120 §2).
func (e *Engine) Pivot(ctx context.Context, a Actor, model string, opts ListOpts, spec PivotSpec) (*PivotResult, error) {
	m, err := e.model(model)
	if err != nil {
		return nil, err
	}
	rowAxes, colAxes, err := e.checkPivot(a, m, spec)
	if err != nil {
		return nil, err
	}
	recs, err := e.matching(ctx, a, m, opts)
	if err != nil {
		return nil, err
	}
	loc := e.Location()
	type group struct {
		key  PivotKey
		acc  *pivotAcc
		sort []string
	}
	rowsBy, colsBy := map[string]*group{}, map[string]*group{}
	cells := map[[2]string]*pivotAcc{}
	total := newAcc(spec.Values)
	lc := &labelCtx{e: e, ctx: ctx, a: a, rs: e.RowScope(a), titles: map[string]string{}, links: map[string]map[string]any{}}
	keyOf := func(axes []pivotAxis, r store.Record, by map[string]*group) (string, *group) {
		var b strings.Builder
		keys := make([]any, len(axes))
		for i, ax := range axes {
			keys[i] = axisKey(ax, r[ax.field], loc)
			fmt.Fprintf(&b, "%T:%v\x00", keys[i], keys[i])
		}
		k := b.String()
		g := by[k]
		if g == nil {
			g = &group{key: PivotKey{Keys: keys, Labels: make([]string, len(axes))}, acc: newAcc(spec.Values)}
			by[k] = g
		}
		return k, g
	}
	for _, r := range recs {
		rk, rg := keyOf(rowAxes, r, rowsBy)
		ck, cg := keyOf(colAxes, r, colsBy)
		rg.acc.add(r)
		cg.acc.add(r)
		total.add(r)
		c := cells[[2]string{rk, ck}]
		if c == nil {
			c = newAcc(spec.Values)
			cells[[2]string{rk, ck}] = c
		}
		c.add(r)
	}
	order := func(axes []pivotAxis, by map[string]*group, limit int) ([]string, []*group, bool) {
		ids := make([]string, 0, len(by))
		for id, g := range by {
			for i, ax := range axes {
				g.key.Labels[i] = lc.label(m, ax, g.key.Keys[i])
			}
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool {
			a, b := by[ids[i]].key, by[ids[j]].key
			for k, ax := range axes {
				if c := compareAxis(ax, a.Keys[k], b.Keys[k], a.Labels[k], b.Labels[k]); c != 0 {
					return c < 0
				}
			}
			return ids[i] < ids[j]
		})
		cut := false
		if len(ids) > limit {
			ids, cut = ids[:limit], true
		}
		gs := make([]*group, len(ids))
		for i, id := range ids {
			gs[i] = by[id]
		}
		return ids, gs, cut
	}
	if len(recs) == 0 { // no row: one empty row and column key only when the pivot has no axis there
		if len(rowAxes) == 0 {
			keyOf(rowAxes, store.Record{}, rowsBy)
		}
		if len(colAxes) == 0 {
			keyOf(colAxes, store.Record{}, colsBy)
		}
	}
	rowIDs, rowGs, rowCut := order(rowAxes, rowsBy, PivotMaxRowKeys)
	colIDs, colGs, colCut := order(colAxes, colsBy, PivotMaxColKeys)
	res := &PivotResult{Rows: orEmptyList(spec.Rows), Cols: orEmptyList(spec.Cols), Values: spec.Values, Count: int64(len(recs)),
		Truncated: rowCut || colCut, Total: total.values(spec.Values)}
	res.RowKeys, res.RowTotals = make([]PivotKey, len(rowGs)), make([]map[string]any, len(rowGs))
	for i, g := range rowGs {
		res.RowKeys[i], res.RowTotals[i] = g.key, g.acc.values(spec.Values)
	}
	res.ColKeys, res.ColTotals = make([]PivotKey, len(colGs)), make([]map[string]any, len(colGs))
	for j, g := range colGs {
		res.ColKeys[j], res.ColTotals[j] = g.key, g.acc.values(spec.Values)
	}
	res.Cells = make([][]map[string]any, len(rowIDs))
	for i, rk := range rowIDs {
		res.Cells[i] = make([]map[string]any, len(colIDs))
		for j, ck := range colIDs {
			if c := cells[[2]string{rk, ck}]; c != nil {
				res.Cells[i][j] = c.values(spec.Values)
			}
		}
	}
	return res, nil
}

func orEmptyList(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// axisKey is the group key of value v on axis ax: nil for an empty value, a date bucket for a date axis, else v.
func axisKey(ax pivotAxis, v any, loc *time.Location) any {
	if ax.typ == "check" { // an unset yes/no field is Tidak, as the list's group view folds it (contract 0120 §2.3)
		b, _ := v.(bool)
		return b
	}
	if v == nil || v == "" {
		return nil
	}
	switch ax.typ {
	case "date", "datetime":
		s := str(v)
		if ax.typ == "datetime" || len(s) > 10 {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				if len(s) < 10 {
					return s
				}
				s = s[:10]
			} else {
				s = t.In(loc).Format("2006-01-02")
			}
		}
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			return s
		}
		switch ax.grain {
		case "week":
			return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7)).Format("2006-01-02")
		case "month":
			return d.Format("2006-01")
		case "quarter":
			return d.Format("2006") + "-Q" + strconv.Itoa((int(d.Month())+2)/3)
		case "year":
			return d.Format("2006")
		}
		return s
	}
	return v
}

// compareAxis orders two keys of an axis: the empty group last, dates and numbers by value, the rest by label.
func compareAxis(ax pivotAxis, a, b any, la, lb string) int {
	if (a == nil) != (b == nil) {
		if a == nil {
			return 1
		}
		return -1
	}
	if a == nil {
		return 0
	}
	switch ax.typ {
	case "date", "datetime", "int", "rating", "time":
		return compareValues(a, b)
	case "check": // Ya before Tidak
		if a == b {
			return 0
		}
		if a == true {
			return -1
		}
		return 1
	}
	if c := strings.Compare(strings.ToLower(la), strings.ToLower(lb)); c != 0 {
		return c
	}
	return compareValues(a, b)
}

// labelCtx resolves axis labels for one request (link titles are cached).
type labelCtx struct {
	e      *Engine
	ctx    context.Context
	a      Actor
	rs     *RowScope
	titles map[string]string
	links  map[string]map[string]any
}

// label is the words for key on axis ax: link titles the caller could read (contract 0018 §3), option labels,
// Ya/Tidak, the derived status, date buckets in Indonesian.
func (lc *labelCtx) label(m *meta.Model, ax pivotAxis, key any) string {
	if key == nil {
		return emptyGroupLabel
	}
	s := str(key)
	switch {
	case ax.typ == "date" || ax.typ == "datetime":
		return BucketLabel(s, ax.grain)
	case ax.typ == "check":
		if key == true {
			return "Ya"
		}
		return "Tidak"
	case ax.f == nil && ax.field == "status":
		return StatusLabel(s)
	case ax.f != nil && ax.f.Type == "link":
		if t := lc.e.linkTitle(lc.ctx, lc.a, lc.rs, ax.f.To, s, lc.titles, lc.links); t != "" {
			return t
		}
	case ax.f != nil && ax.f.Type == "select":
		for _, o := range ax.f.Options {
			if o.Value == s {
				if t := o.Label.Text(); t != "" {
					return t
				}
			}
		}
	}
	return fmt.Sprint(key)
}

// BucketLabel is the Indonesian label of a date bucket key: 3 Des 2026 (day, week), Des 2026, K4 2026, 2026.
func BucketLabel(key, grain string) string {
	switch grain {
	case "month":
		if d, err := time.Parse("2006-01", key); err == nil {
			return months[d.Month()-1] + " " + d.Format("2006")
		}
	case "quarter":
		if y, q, ok := strings.Cut(key, "-Q"); ok {
			return "K" + q + " " + y
		}
	case "year":
		return key
	default:
		if d, err := time.Parse("2006-01-02", key); err == nil {
			return strconv.Itoa(d.Day()) + " " + months[d.Month()-1] + " " + d.Format("2006")
		}
	}
	return key
}
