package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Virtual models (contract 0157): no table; the rows come from a connector action or a read-only statement each
// time, and then go through the list's own matching (read grant with if:, row scope, filter, q, sort, paging) and
// Redact like a stored model's rows.

// ErrVirtualNotFound is what VirtualCall answers for a vendor's HTTP 404: the record a get action asked for is gone.
var ErrVirtualNotFound = errors.New("virtual: not found")

// VirtualCallTimeout bounds one connector source call within a request (contract 0157 §3).
var VirtualCallTimeout = 15 * time.Second

// virtualCacheMax is how many connector source answers the cache keeps (the oldest dropped first).
const virtualCacheMax = 512

// virtualCache keeps the rows of recent connector source calls per organisation, model and exact input, before the
// gate (contract 0157 §3): every caller is still filtered as themselves.
type virtualCache struct {
	mu      sync.Mutex
	entries map[string]virtualEntry
}

type virtualEntry struct {
	rows []map[string]any
	at   time.Time
}

func (c *virtualCache) get(key string, ttl time.Duration, now time.Time) ([]map[string]any, bool) {
	if ttl <= 0 {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= ttl {
		return nil, false
	}
	return e.rows, true
}

func (c *virtualCache) put(key string, ttl time.Duration, now time.Time, rows []map[string]any) {
	if ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]virtualEntry{}
	}
	if len(c.entries) >= virtualCacheMax {
		oldest, at := "", now
		for k, e := range c.entries {
			if e.at.Before(at) || oldest == "" {
				oldest, at = k, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = virtualEntry{rows: rows, at: now}
}

// ResetVirtualCache empties the connector source cache (tests).
func (e *Engine) ResetVirtualCache() {
	e.virtual.mu.Lock()
	e.virtual.entries = nil
	e.virtual.mu.Unlock()
}

// virtualReadOnly is the refusal of every write to a virtual model (contract 0157 §5).
func virtualReadOnly(m *meta.Model) error {
	return conflict("virtual_read_only", "Data "+strings.ToLower(m.Label.Text())+" dibaca langsung dari sumbernya dan tidak bisa dibuat, diubah, atau dihapus di sini.")
}

// VirtualUnsupported is the refusal of a feature that keeps a row about a record (comments, attachments, history, ...)
// on a virtual model (contract 0157 §5).
func VirtualUnsupported(m *meta.Model) error {
	return conflict("virtual_unsupported", m.Label.Text()+" dibaca langsung dari sumbernya: komentar, riwayat, lampiran, tugas, dan fitur lain yang butuh data tersimpan tidak tersedia.")
}

// VirtualRefusal is the error a request on model gets when model is virtual and the route keeps or writes a row about
// it: virtual_read_only for a write (write true), virtual_unsupported for anything else; nil for a stored model.
func (e *Engine) VirtualRefusal(model string, write bool) error {
	m := e.Reg().Model(model)
	if !m.IsVirtual() {
		return nil
	}
	if write {
		return virtualReadOnly(m)
	}
	return VirtualUnsupported(m)
}

func virtualFailed(status int, m *meta.Model, from, msg string) error {
	return &StatusError{Status: status, Code: "virtual_source_failed", Msg: "Data " + strings.ToLower(m.Label.Text()) + " tidak bisa diambil dari " + from + ": " + msg}
}

// virtualRows reads every row of a virtual model for opts (contract 0157 §2): the connector's list pages or the
// statement's rows, as records. byVendor is true when the vendor searched q itself (list.input maps q), so the kernel
// does not match it again.
func (e *Engine) virtualRows(ctx context.Context, a Actor, m *meta.Model, opts ListOpts) (rows []store.Record, byVendor bool, err error) {
	v := m.Virtual
	if v.Source == "query" {
		rows, err = e.virtualQuery(ctx, a, m)
		return rows, false, err
	}
	in := virtualListInput(m, opts)
	for _, x := range v.List.Input {
		if k, _ := meta.VirtualInputWord(x); k == "q" {
			byVendor = true
		}
	}
	raw, err := e.virtualList(ctx, a, m, in)
	if err != nil {
		return nil, false, err
	}
	return e.virtualRecords(m, raw), byVendor, nil
}

// virtualListInput is the list action's input for opts: q, the values the filter pins, the fixed values.
func virtualListInput(m *meta.Model, opts ListOpts) map[string]any {
	in := map[string]any{}
	var pinned map[string]any
	for k, x := range m.Virtual.List.Input {
		switch kind, arg := meta.VirtualInputWord(x); kind {
		case "q":
			if q := strings.TrimSpace(opts.Q); q != "" {
				in[k] = q
			}
		case "filter":
			if pinned == nil {
				pinned = pinnedValues(opts.Filter)
			}
			if val, ok := pinned[arg]; ok {
				in[k] = val
			}
		case "fixed":
			in[k] = meta.VirtualFixed(x)
		}
	}
	return in
}

// pinnedValues reads the fields a list filter pins with field == literal (or literal == field), alone or joined by
// &&; anything else pins nothing. The kernel still applies the whole filter to what comes back.
func pinnedValues(src string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(src) == "" {
		return out
	}
	x, err := cel.Parse(src)
	if err != nil {
		return out
	}
	var walk func(cel.Expr)
	walk = func(n cel.Expr) {
		b, ok := n.(*cel.Binary)
		if !ok {
			return
		}
		switch b.Op {
		case "&&":
			walk(b.L)
			walk(b.R)
		case "==":
			id, lit := b.L, b.R
			if _, isLit := id.(*cel.Lit); isLit {
				id, lit = lit, id
			}
			i, ok1 := id.(*cel.Ident)
			l, ok2 := lit.(*cel.Lit)
			if ok1 && ok2 && l.V != nil {
				out[i.Name] = l.V
			}
		}
	}
	walk(x)
	return out
}

// virtualList calls the list action, page after page, through the cache.
func (e *Engine) virtualList(ctx context.Context, a Actor, m *meta.Model, in map[string]any) ([]map[string]any, error) {
	v := m.Virtual
	pages, size := 1, 0
	if v.Page != nil {
		pages, size = v.Page.Max, v.Page.Size
	}
	var out []map[string]any
	for p := 0; p < pages; p++ {
		input := make(map[string]any, len(in)+2)
		for k, x := range in {
			input[k] = x
		}
		if v.Page != nil {
			if v.Page.Offset {
				input[v.Page.Input] = int64(p * size)
			} else {
				input[v.Page.Input] = int64(p + 1)
			}
			if v.Page.SizeInput != "" {
				input[v.Page.SizeInput] = int64(size)
			}
		}
		got, err := e.virtualCall(ctx, a, m, v.List, input, true)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
		if len(out) >= meta.VirtualMaxRows {
			return out[:meta.VirtualMaxRows], nil
		}
		if v.Page == nil || len(got) < size {
			break
		}
	}
	return out, nil
}

// virtualCall sends one action of a connector source (or answers it from the cache) and returns its rows: the list
// field's objects, or the get field's one object (none when it is empty).
func (e *Engine) virtualCall(ctx context.Context, a Actor, m *meta.Model, call meta.VirtualCall, input map[string]any, list bool) ([]map[string]any, error) {
	v := m.Virtual
	kind := "get"
	if list {
		kind = "list"
	}
	kb, _ := json.Marshal(input) // map keys are sorted: one key per exact input
	key := a.Org + "\x00" + m.Name + "\x00" + kind + "\x00" + string(kb)
	now := e.Now()
	if rows, ok := e.virtual.get(key, v.Cache, now); ok {
		return rows, nil
	}
	label := v.Connector
	if d := e.Reg().Connectors[v.Connector]; d != nil {
		if l := meta.LabelOf(meta.AsMap(d.Data)["label"]); l.Text() != "" {
			label = l.Text()
		}
	}
	if e.VirtualCall == nil {
		return nil, virtualFailed(502, m, label, "penghubung tidak tersedia di server ini")
	}
	cctx, cancel := context.WithTimeout(ctx, VirtualCallTimeout)
	defer cancel()
	out, err := e.VirtualCall(cctx, a.Org, v.Connector, call.Action, input)
	if err != nil {
		if errors.Is(err, ErrVirtualNotFound) && !list {
			e.virtual.put(key, v.Cache, now, []map[string]any{})
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, requestCancelled()
		}
		_, msg := SplitCallError(err.Error())
		return nil, virtualFailed(502, m, label, msg)
	}
	var rows []map[string]any
	val := out[call.Rows]
	if list {
		l, ok := val.([]any)
		if !ok && val != nil {
			return nil, virtualFailed(502, m, label, fmt.Sprintf("jawaban %s bukan daftar", call.Rows))
		}
		for _, x := range l {
			r, ok := x.(map[string]any)
			if !ok {
				return nil, virtualFailed(502, m, label, fmt.Sprintf("baris di %s bukan objek", call.Rows))
			}
			rows = append(rows, r)
		}
	} else if val != nil {
		r, ok := val.(map[string]any)
		if !ok {
			return nil, virtualFailed(502, m, label, fmt.Sprintf("jawaban %s bukan objek", call.Rows))
		}
		if len(r) > 0 {
			rows = []map[string]any{r}
		}
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	e.virtual.put(key, v.Cache, now, rows)
	return rows, nil
}

// virtualRecords turns a connector source's rows into records: each field read at its path and converted to its type,
// the name from key; a row without a name is left out, and the first row of a name wins.
func (e *Engine) virtualRecords(m *meta.Model, raw []map[string]any) []store.Record {
	v := m.Virtual
	out := make([]store.Record, 0, len(raw))
	seen := map[string]bool{}
	for _, row := range raw {
		rec := store.Record{}
		for _, f := range m.Fields {
			path := f.Name
			if p, ok := v.Fields[f.Name]; ok {
				path = p
			}
			rec[f.Name] = virtualValue(f, virtualPath(row, path))
		}
		var name string
		if v.Key != "" {
			name = virtualName(rec[v.Key])
		} else {
			name = virtualName(virtualPath(row, "name"))
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		rec["name"] = name
		out = append(out, rec)
	}
	return out
}

// virtualPath reads a dot path in a row ("stock.available").
func virtualPath(row map[string]any, path string) any {
	var cur any = row
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

func virtualName(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return fmt.Sprint(v)
}

// virtualValue converts a source's value to field f's type (contract 0157 §1); what does not convert is null.
func virtualValue(f *meta.Field, v any) any {
	if v == nil {
		return nil
	}
	switch f.Type {
	case "int", "currency", "rating", "duration":
		n, ok := virtualNumber(v)
		if !ok || n != math.Trunc(n) || math.Abs(n) > 9e15 {
			return nil
		}
		return int64(n)
	case "float", "percent":
		if n, ok := virtualNumber(v); ok {
			return n
		}
		return nil
	case "check":
		switch x := v.(type) {
		case bool:
			return x
		case string:
			switch strings.ToLower(strings.TrimSpace(x)) {
			case "true", "1", "ya", "yes":
				return true
			case "false", "0", "tidak", "no", "":
				return false
			}
		case float64:
			return x != 0
		case int64:
			return x != 0
		}
		return nil
	case "date":
		s, ok := v.(string)
		if !ok || len(s) < 10 || !cel.IsDate(s[:10]) {
			return nil
		}
		return s[:10]
	case "json", "geo", "multiselect", "daterange":
		return v
	}
	switch x := v.(type) {
	case string:
		return x
	case map[string]any, []any:
		b, _ := json.Marshal(x)
		return string(b)
	}
	return virtualName(v)
}

func virtualNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return n, err == nil
	}
	return 0, false
}

// virtualGet reads one record of a virtual model (contract 0157 §2.4): through the get action when there is one, else
// from the list (fetched without q or filter). nil when there is none.
func (e *Engine) virtualGet(ctx context.Context, a Actor, m *meta.Model, name string) (store.Record, error) {
	v := m.Virtual
	var recs []store.Record
	switch {
	case v.Source == "query":
		all, err := e.virtualQuery(ctx, a, m)
		if err != nil {
			return nil, err
		}
		recs = all
	case v.Get != nil:
		in := map[string]any{}
		for k, x := range v.Get.Input {
			switch kind, _ := meta.VirtualInputWord(x); kind {
			case "name":
				in[k] = name
			case "fixed":
				in[k] = meta.VirtualFixed(x)
			}
		}
		raw, err := e.virtualCall(ctx, a, m, *v.Get, in, false)
		if err != nil {
			return nil, err
		}
		recs = e.virtualRecords(m, raw)
	default:
		raw, err := e.virtualList(ctx, a, m, virtualListInput(m, ListOpts{}))
		if err != nil {
			return nil, err
		}
		recs = e.virtualRecords(m, raw)
	}
	for _, r := range recs {
		if r["name"] == name {
			return r, nil
		}
	}
	return nil, nil
}

// virtualQuery runs a query source's statement as a (contract 0157 §4): the query report's view layer with :today and
// :user bound by the kernel, at most VirtualMaxRows rows. Each row is a record: its name from the key field's column
// (else name), the columns named after fields converted to their types.
func (e *Engine) virtualQuery(ctx context.Context, a Actor, m *meta.Model) ([]store.Record, error) {
	v := m.Virtual
	for _, mn := range v.Models {
		if tm := e.Reg().Model(mn); tm == nil || tm.IsVirtual() {
			return nil, virtualFailed(422, m, "data lain", mn+" bukan model tersimpan")
		}
	}
	r := &meta.ReportDef{Name: "virtual:" + m.Name, Type: "query", Models: v.Models, Query: v.Query,
		Params: []meta.ReportParam{{Name: "today", Type: "date", Default: "today", HasDefault: true}, {Name: "user", Type: "text"}}}
	check := func(sql string, schemas map[string]bool) (*sqlcheck.Statement, error) {
		st, err := sqlcheck.CheckReport(sql, schemas)
		if err != nil {
			return nil, err
		}
		for _, n := range st.Names() {
			if !meta.VirtualQueryParams[n] {
				return nil, fmt.Errorf(":%s is not bound; a virtual model's statement may use only :today and :user", n)
			}
		}
		return st, nil
	}
	var res *pg.Result
	_, err := e.execQuery(ctx, a, r, map[string]string{"user": a.UserName}, check, meta.VirtualMaxRows-1, ReportTimeout, func(tx *pg.Tx, sql string, args []any) error {
		var err error
		res, err = tx.Query(ctx, sql, args...)
		return err
	})
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) {
			switch se.Code {
			case "report_denied":
				return nil, &StatusError{Status: 403, Code: "virtual_denied", Msg: m.Label.Text() + " dihitung dari data yang hanya sebagian boleh kamu lihat, jadi tidak bisa kamu buka. Minta pemilik usaha memberi izin baca penuh kalau perlu."}
			case "report_failed", "report_timeout":
				msg := se.Msg
				for _, p := range []string{"Laporan ini tidak bisa dijalankan: ", "Laporan ini gagal dijalankan: "} {
					msg = strings.TrimPrefix(msg, p)
				}
				return nil, virtualFailed(422, m, "data lain", msg)
			}
		}
		return nil, err
	}
	byField := map[string]*meta.Field{}
	for _, f := range m.Fields {
		byField[f.Name] = f
	}
	keyCol := "name"
	if v.Key != "" {
		keyCol = v.Key
	}
	out := make([]store.Record, 0, len(res.Rows))
	seen := map[string]bool{}
	for _, row := range res.Maps() {
		rec := store.Record{}
		for _, f := range m.Fields {
			val := row[f.Name]
			if t, ok := val.(time.Time); ok {
				if f.Type == "date" {
					val = t.Format("2006-01-02")
				} else {
					val = t.UTC().Format(time.RFC3339)
				}
			}
			rec[f.Name] = virtualValue(f, virtualSQLValue(val))
		}
		name := virtualName(virtualSQLValue(row[keyCol]))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		rec["name"] = name
		out = append(out, rec)
	}
	if len(out) > meta.VirtualMaxRows {
		out = out[:meta.VirtualMaxRows]
	}
	return out, nil
}

// virtualSQLValue is a statement's value as a source value: numbers as float64 or int64, bytes as text.
func virtualSQLValue(v any) any {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case int32:
		return int64(x)
	case int16:
		return int64(x)
	case float32:
		return float64(x)
	case string:
		return x
	}
	if s, ok := v.(fmt.Stringer); ok { // numeric types the driver keeps as text
		if n, err := strconv.ParseFloat(s.String(), 64); err == nil {
			return n
		}
		return s.String()
	}
	return v
}

// getVirtual is getFor on a virtual model: the record from its source, then the read grant with its if:, row scope
// and Redact as for a stored record. Only read is answered: every other action keeps or writes a row about it.
func (e *Engine) getVirtual(ctx context.Context, a Actor, m *meta.Model, name, action string) (store.Record, error) {
	if action != "read" {
		return nil, e.VirtualRefusal(m.Name, action != "print" && action != "export")
	}
	rec, err := e.virtualGet(ctx, a, m, name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFound(m.Name + " " + name)
	}
	rec = e.Output(m, rec)
	if err := e.authorize(ctx, e.DB, nil, a, m.Name, "read", rec); err != nil {
		return nil, err
	}
	if err := e.Guard(ctx, a, m.Name, rec, "read"); err != nil {
		return nil, err
	}
	return e.Redact(a, m, rec), nil
}
