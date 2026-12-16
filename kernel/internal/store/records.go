package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Record is a record as plain values: fields, system fields and child rows ([]map[string]any as []any).
type Record = map[string]any

// ErrNotFound is returned when a record does not exist.
var ErrNotFound = errors.New("record not found")

// Zero is the value of a missing field (CONTRACTS: ” for text/date/link, 0 for numbers, false for check).
func Zero(f *meta.Field) any {
	if f.MoneyOf() != "" {
		return int64(0) // an IDR twin is whole rupiah, like its bigint column
	}
	switch f.Type {
	case "int", "rating":
		return int64(0)
	case "float", "percent", "currency":
		return float64(0)
	case "check":
		return false
	case "money":
		return money.Decimal{}
	case "table", "multiselect", "multilink":
		return []any{}
	case "json", "daterange", "geo":
		return nil
	}
	return ""
}

// MultilinkMax is how many records one multilink field may hold (contract 0115 §3).
const MultilinkMax = 100

// coerceMultilink reads a multilink value (contract 0115 §3): a list of record names, or one text of names separated by
// commas (an import cell, a query parameter). Names are trimmed; empty ones and repeats are dropped, the first
// occurrence keeping its place.
func coerceMultilink(f *meta.Field, v any) (any, error) {
	var items []any
	switch x := v.(type) {
	case []any:
		items = x
	case []string:
		for _, s := range x {
			items = append(items, s)
		}
	case string:
		for _, s := range strings.Split(x, ",") {
			items = append(items, s)
		}
	default:
		return nil, fmt.Errorf("%s needs a list of names", f.Name)
	}
	out := make([]any, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		var s string
		switch y := it.(type) {
		case string:
			s = y
		case int64:
			s = strconv.FormatInt(y, 10)
		case float64:
			s = strconv.FormatFloat(y, 'f', -1, 64)
		case map[string]any: // a linked record as a client may echo it ({name: ...})
			s, _ = y["name"].(string)
		default:
			return nil, fmt.Errorf("%s needs a list of names", f.Name)
		}
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// MultilinkNames is a multilink value as names (nil for anything else).
func MultilinkNames(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, it := range x {
			if s, ok := it.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

// Coerce converts an input value to the Go type of a field (numbers from text, bools, dates as text).
func Coerce(f *meta.Field, v any) (any, error) {
	if v == nil {
		return Zero(f), nil
	}
	switch f.Type {
	case "money":
		return coerceMoney(f, v)
	case "int", "rating":
		switch x := v.(type) {
		case money.Decimal:
			return x.Round(0).Rat().Num().Int64(), nil // half away from zero; a numeric(20,4) whole fits int64
		case int64:
			return x, nil
		case int:
			return int64(x), nil
		case float64:
			return int64(math.Round(x)), nil
		case string:
			if strings.TrimSpace(x) == "" {
				return int64(0), nil
			}
			n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if err != nil {
				return nil, fmt.Errorf("%s needs a whole number", f.Name)
			}
			return int64(math.Round(n)), nil
		case bool:
			if x {
				return int64(1), nil
			}
			return int64(0), nil
		}
	case "float", "percent", "currency":
		switch x := v.(type) {
		case money.Decimal:
			f, _ := x.Rat().Float64()
			return f, nil
		case float64:
			return x, nil
		case int64:
			return float64(x), nil
		case int:
			return float64(x), nil
		case string:
			if strings.TrimSpace(x) == "" {
				return float64(0), nil
			}
			n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if err != nil {
				return nil, fmt.Errorf("%s needs a number", f.Name)
			}
			return n, nil
		case bool:
			if x {
				return float64(1), nil
			}
			return float64(0), nil
		}
	case "check":
		switch x := v.(type) {
		case bool:
			return x, nil
		case string:
			return x == "true" || x == "1" || x == "yes", nil
		case int64:
			return x != 0, nil
		case float64:
			return x != 0, nil
		}
	case "date":
		switch x := v.(type) {
		case string:
			if x != "" && len(x) >= 10 {
				if _, err := time.Parse("2006-01-02", x[:10]); err != nil {
					return nil, fmt.Errorf("%s needs a date (YYYY-MM-DD)", f.Name)
				}
				return x[:10], nil
			}
			return x, nil
		case time.Time:
			return x.Format("2006-01-02"), nil
		}
	case "datetime":
		switch x := v.(type) {
		case string:
			return x, nil
		case time.Time:
			return x.Format(time.RFC3339), nil
		}
	case "geo":
		return CoerceGeo(f.Name, v)
	case "time", "email", "url", "barcode", "richtext":
		var t string
		switch x := v.(type) {
		case string:
			t = x
		case float64:
			t = strconv.FormatFloat(x, 'f', -1, 64)
		case int64:
			t = strconv.FormatInt(x, 10)
		case int:
			t = strconv.Itoa(x)
		default:
			return nil, fmt.Errorf("%s: unexpected value %v", f.Name, v)
		}
		out, _, err := coerceTyped(f, t)
		return out, err
	case "multilink":
		return coerceMultilink(f, v)
	case "multiselect", "json", "daterange", "table":
		return v, nil
	default:
		switch x := v.(type) {
		case string:
			return x, nil
		case money.Decimal:
			return x.String(), nil
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64), nil
		case int64:
			return strconv.FormatInt(x, 10), nil
		case bool:
			return strconv.FormatBool(x), nil
		}
	}
	return nil, fmt.Errorf("%s: unexpected value %v", f.Name, v)
}

func coerceMoney(f *meta.Field, v any) (any, error) {
	var d money.Decimal
	var err error
	switch x := v.(type) {
	case money.Decimal:
		d = x
	case string:
		if strings.TrimSpace(x) == "" {
			return money.Decimal{}, nil
		}
		d, err = money.Parse(x)
	case int64:
		d = money.FromInt(x)
	case int:
		d = money.FromInt(int64(x))
	case float64:
		d, err = money.FromFloat(x)
	default:
		return nil, fmt.Errorf("%s: unexpected value %v", f.Name, v)
	}
	if err != nil && !errors.Is(err, money.ErrRange) {
		return nil, errors.New(fieldLabel(f) + " maksimal 4 angka desimal")
	}
	if err != nil || !money.InRange(d) {
		return nil, &rangeError{fieldLabel(f) + " terlalu besar"}
	}
	return d, nil
}

// rangeError is a user-facing "too large" message whose cause is money.ErrRange.
type rangeError struct{ msg string }

func (e *rangeError) Error() string { return e.msg }
func (e *rangeError) Unwrap() error { return money.ErrRange }

// fieldLabel is the label of f, else its name.
func fieldLabel(f *meta.Field) string {
	if l := f.Label.Text(); l != "" {
		return l
	}
	return f.Name
}

// sqlValue converts a record value into a query parameter ("" becomes NULL).
func sqlValue(f *meta.Field, v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && s == "" {
		return nil
	}
	if f.MoneyOf() != "" {
		// the IDR twin is a bigint column: whole rupiah
		switch x := v.(type) {
		case float64:
			return int64(math.Round(x))
		case int:
			return int64(x)
		}
		return v
	}
	switch f.Type {
	case "money":
		if d, ok := v.(money.Decimal); ok {
			return d.String()
		}
	case "multiselect", "json", "daterange", "geo":
		return pg.JSON{V: v}
	}
	return v
}

func fromSQL(f *meta.Field, v any) any {
	if f.MoneyOf() != "" {
		switch x := v.(type) {
		case int64:
			return x
		case float64:
			return int64(math.Round(x))
		}
		return int64(0)
	}
	if v == nil {
		return Zero(f)
	}
	switch f.Type {
	case "int", "rating":
		switch x := v.(type) {
		case float64:
			return int64(x)
		}
	case "datetime":
		if t, ok := v.(time.Time); ok {
			// pgx decodes timestamptz into time.Local; values are always UTC (Z) whatever the host's TZ
			return t.UTC().Format(time.RFC3339)
		}
	}
	return v
}

// moneyAlias is the select alias under which a money column is also read as text: the pg driver decodes
// numeric into float64, which would lose digits.
const moneyAlias = "rk_text__"

// selectList is the select list for a model's table: every column plus each money column as text.
func selectList(m *meta.Model) string {
	out := "*"
	if !m.IsChild {
		out += ", _rid::text as _rid_text"
	}
	for _, f := range m.Fields {
		if f.Type == "money" && IsColumn(f) {
			out += fmt.Sprintf(", %s::text as %s", pg.QuoteIdent(f.Name), pg.QuoteIdent(moneyAlias+f.Name))
		}
	}
	return out
}

func ts(v any) string {
	if t, ok := v.(time.Time); ok {
		return t.UTC().Format(time.RFC3339)
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// readMoney reads a money column's text. Canonical numeric text parses directly; other numeric text (a
// column still double precision after a retype gives "1e+15" or "0.30000000000000004") is read exactly and
// rounded to 4 dp half away from zero. Anything else is an error, never a silent 0.
func readMoney(m *meta.Model, f *meta.Field, t string) (money.Decimal, error) {
	if d, err := money.Parse(t); err == nil {
		return d, nil
	}
	if r, ok := new(big.Rat).SetString(strings.TrimSpace(t)); ok {
		if d, err := money.FromRat(r); err == nil {
			return d, nil
		}
	}
	return money.Decimal{}, fmt.Errorf("store: %s.%s: cannot read money value %q", m.Name, f.Name, t)
}

// fromRow builds a record from a table row.
// RIDKey is the record key that carries the row's incarnation id (_rid) inside the kernel. Records leave the kernel
// without it (engine.Redact drops it).
const RIDKey = "_rid"

func fromRow(m *meta.Model, row map[string]any) (Record, error) {
	r := Record{"name": row["name"]}
	if !m.IsChild {
		r[RIDKey] = str(row["_rid_text"])
		r["created_by"] = str(row["created_by"])
		r["created_at"] = ts(row["created_at"])
		r["modified_at"] = ts(row["modified_at"])
		if m.IsSubmittable {
			r["docstatus"] = row["docstatus"]
			r["amended_from"] = str(row["amended_from"])
		}
	} else {
		r["idx"] = row["idx"]
	}
	for _, f := range m.Fields {
		if f.Type == "table" {
			r[f.Name] = []any{}
			continue
		}
		if reserved[f.Name] {
			continue
		}
		if strings.HasPrefix(f.Name, "x_") {
			x, _ := row["x"].(map[string]any)
			v, err := Coerce(f, x[f.Name])
			if err != nil {
				v = Zero(f)
			}
			r[f.Name] = v
			continue
		}
		if f.Type == "money" {
			d := money.Decimal{}
			if t, ok := row[moneyAlias+f.Name].(string); ok {
				p, err := readMoney(m, f, t)
				if err != nil {
					return nil, err
				}
				d = p
			}
			r[f.Name] = d
			continue
		}
		r[f.Name] = fromSQL(f, row[f.Name])
	}
	if x, ok := row["x"].(map[string]any); ok {
		for k, v := range x {
			if _, isMoney := r[k].(money.Decimal); isMoney {
				continue
			}
			if strings.HasPrefix(k, "x_") {
				r[k] = v
			}
		}
	}
	return r, nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// xData is the x column of r: its company x_ fields, without x_ multilinks (their values live in a join table).
func xData(m *meta.Model, r Record) map[string]any {
	x := map[string]any{}
	for k, v := range r {
		if strings.HasPrefix(k, "x_") {
			if f := m.Field(k); f != nil && f.Type == "multilink" {
				continue
			}
			x[k] = v
		}
	}
	return x
}

// loadMultilinks fills the multilink fields of recs from their join tables (contract 0115 §2): one query per field, the
// names in the order they were given.
func loadMultilinks(ctx context.Context, q pg.Querier, org string, m *meta.Model, recs []Record) error {
	if len(recs) == 0 || m.IsChild {
		return nil
	}
	fields := Multilinks(m)
	if len(fields) == 0 {
		return nil
	}
	byName := make(map[string]Record, len(recs))
	names := make([]string, 0, len(recs))
	for _, r := range recs {
		n := str(r["name"])
		byName[n] = r
		names = append(names, n)
	}
	for _, f := range fields {
		for _, r := range recs {
			r[f.Name] = []any{}
		}
		res, err := q.Query(ctx, fmt.Sprintf("select parent, value from %s where org_id = $1 and parent = any($2) order by parent, idx, value",
			pg.QuoteIdent(JoinTableName(m.Name, f.Name))), org, pg.Array(names))
		if err != nil {
			return fmt.Errorf("load %s.%s: %w", m.Name, f.Name, err)
		}
		for _, row := range res.Rows {
			if p := byName[str(row[0])]; p != nil {
				p[f.Name] = append(p[f.Name].([]any), str(row[1]))
			}
		}
	}
	return nil
}

// LoadMultilinks fills the multilink fields of recs (records read by a caller's own query).
func LoadMultilinks(ctx context.Context, q pg.Querier, org string, m *meta.Model, recs []Record) error {
	return loadMultilinks(ctx, q, org, m, recs)
}

// writeMultilinks writes r's multilink values into their join tables (rows of a new record, or after
// deleteMultilinks).
func writeMultilinks(ctx context.Context, q pg.Querier, org string, m *meta.Model, r Record) error {
	if m.IsChild {
		return nil
	}
	for _, f := range Multilinks(m) {
		names := MultilinkNames(r[f.Name])
		if len(names) == 0 {
			continue
		}
		if _, err := q.Exec(ctx, fmt.Sprintf(`insert into %s (org_id, parent, value, idx)
			select $1, $2, u.v, u.i from unnest($3::text[]) with ordinality as u(v, i) on conflict do nothing`,
			pg.QuoteIdent(JoinTableName(m.Name, f.Name))), org, r["name"], pg.Array(names)); err != nil {
			return fmt.Errorf("write %s.%s: %w", m.Name, f.Name, err)
		}
	}
	return nil
}

func deleteMultilinks(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) error {
	if m.IsChild {
		return nil
	}
	for _, f := range Multilinks(m) {
		if _, err := q.Exec(ctx, fmt.Sprintf("delete from %s where org_id = $1 and parent = $2", pg.QuoteIdent(JoinTableName(m.Name, f.Name))), org, name); err != nil {
			return fmt.Errorf("delete %s.%s: %w", m.Name, f.Name, err)
		}
	}
	return nil
}

// Get loads one record with its child rows.
func Get(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, name string) (Record, error) {
	if m.IsVirtual() { // contract 0157: no table; the engine reads a virtual record from its source
		return nil, ErrNotFound
	}
	res, err := q.Query(ctx, fmt.Sprintf("select %s from %s where org_id = $1 and name = $2", selectList(m), pg.QuoteIdent(TableName(m.Name))), org, name)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	r, err := fromRow(m, res.Maps()[0])
	if err != nil {
		return nil, err
	}
	if err := loadChildren(ctx, q, reg, org, m, []Record{r}); err != nil {
		return nil, err
	}
	if err := loadMultilinks(ctx, q, org, m, []Record{r}); err != nil {
		return nil, err
	}
	return r, nil
}

// Exists reports whether a record exists.
func Exists(ctx context.Context, q pg.Querier, org, model, name string) (bool, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select 1 from %s where org_id = $1 and name = $2", pg.QuoteIdent(TableName(model))), org, name)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// All loads every record of a model for an org (children when withChildren).
func All(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, withChildren bool) ([]Record, error) {
	if m.IsVirtual() { // contract 0157: no table; the engine reads virtual rows from their source
		return []Record{}, nil
	}
	res, err := q.Query(ctx, fmt.Sprintf("select %s from %s where org_id = $1 order by created_at desc, name desc", selectList(m), pg.QuoteIdent(TableName(m.Name))), org)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(res.Rows))
	for _, row := range res.Maps() {
		r, err := fromRow(m, row)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if withChildren {
		if err := loadChildren(ctx, q, reg, org, m, out); err != nil {
			return nil, err
		}
	}
	if err := loadMultilinks(ctx, q, org, m, out); err != nil {
		return nil, err
	}
	return out, nil
}

// Page reads one page of a model's records for an org, newest first, without children: the owner's read-only view
// of a detached model (contract 0004 §7), read through the cached model definition.
func Page(ctx context.Context, q pg.Querier, m *meta.Model, org string, limit, offset int) ([]Record, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select %s from %s where org_id = $1 order by created_at desc, name desc limit $2 offset $3",
		selectList(m), pg.QuoteIdent(TableName(m.Name))), org, limit, offset)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(res.Rows))
	for _, row := range res.Maps() {
		r, err := fromRow(m, row)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := loadMultilinks(ctx, q, org, m, out); err != nil {
		return nil, err
	}
	return out, nil
}

// Count counts records of a model for an org.
func Count(ctx context.Context, q pg.Querier, org, model string) (int64, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select count(*) from %s where org_id = $1", pg.QuoteIdent(TableName(model))), org)
	if err != nil {
		return 0, err
	}
	return res.Rows[0][0].(int64), nil
}

// CountAllOrgs counts a model's rows in every organisation (row-level security lifted for this count).
func CountAllOrgs(ctx context.Context, q pg.Querier, model string) (int64, error) {
	res, err := q.Query(pg.WithOrg(ctx, ""), fmt.Sprintf("select count(*) from %s", pg.QuoteIdent(TableName(model))))
	if err != nil {
		return 0, err
	}
	return res.Rows[0][0].(int64), nil
}

// CountSubmittedTable counts the submitted rows (docstatus 1) of table in all organisations; 0 when the table has no
// docstatus column. A model's app removed from the site keeps them, but no flow or rule of another app sees them
// any more (a same-day guard of one app on another's documents, audit 14 Nov L1), so removing it says how many.
func CountSubmittedTable(ctx context.Context, q pg.Querier, table string, cols map[string]string) (int64, error) {
	if _, ok := cols["docstatus"]; !ok {
		return 0, nil
	}
	res, err := q.Query(pg.WithOrg(ctx, ""), fmt.Sprintf("select count(*) from %s where docstatus = 1", pg.QuoteIdent(table)))
	if err != nil {
		return 0, err
	}
	return res.Rows[0][0].(int64), nil
}

func loadChildren(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, recs []Record) error {
	if len(recs) == 0 {
		return nil
	}
	for _, f := range m.Fields {
		if f.Type != "table" {
			continue
		}
		cm := reg.Models[f.Of]
		if cm == nil {
			continue
		}
		byName := map[string]Record{}
		names := make([]string, 0, len(recs))
		for _, r := range recs {
			n := str(r["name"])
			byName[n] = r
			names = append(names, n)
		}
		res, err := q.Query(ctx, fmt.Sprintf("select %s from %s where org_id = $1 and parent_field = $2 and parent = any($3) order by parent, idx",
			selectList(cm), pg.QuoteIdent(TableName(cm.Name))), org, f.Name, pg.Array(names))
		if err != nil {
			return err
		}
		for _, row := range res.Maps() {
			p := byName[str(row["parent"])]
			if p == nil {
				continue
			}
			cr, err := fromRow(cm, row)
			if err != nil {
				return err
			}
			l, _ := p[f.Name].([]any)
			p[f.Name] = append(l, cr)
		}
	}
	return nil
}

// RandomName returns a random upper-case name part (DRAFT-XXXXX).
func RandomName(n int) string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func childName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "ROW-" + hex.EncodeToString(b)
}

// Insert writes a new record and its child rows. Its record uid (_rid, contract 0101 §1a) is always left to the column
// default, whatever r carries: a path that copies a record (duplicate, org clone) must go through here, never copy the
// column, or the copy would share the original's history.
func Insert(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, r Record) error {
	return insert(ctx, q, reg, org, m, r, nil)
}

// Restored is what a restore from Sampah keeps of a document's row (contract 0104 §4): its incarnation id, so its
// history reads on, and when it was first created.
type Restored struct {
	RID       string
	CreatedAt string // RFC 3339; "" = now
}

// InsertRestored writes a document back from Sampah with its own record uid and creation time; its child rows are
// written as Insert writes them (their names and order kept). Only a restore may call it: any other path that sets
// _rid would make two records share one history.
func InsertRestored(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, r Record, keep Restored) error {
	return insert(ctx, q, reg, org, m, r, &keep)
}

func insert(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, r Record, keep *Restored) error {
	cols := []string{"org_id", "name", "x"}
	args := []any{org, r["name"], pg.JSON{V: xData(m, r)}}
	if keep != nil && !m.IsChild {
		cols, args = append(cols, RIDColumn), append(args, keep.RID)
		if keep.CreatedAt != "" {
			cols, args = append(cols, "created_at"), append(args, keep.CreatedAt)
		}
	}
	if !m.IsChild {
		cols, args = append(cols, "created_by"), append(args, nilIfEmpty(r["created_by"]))
		if m.NamingOn == "device" {
			cols, args = append(cols, "created_device"), append(args, nilIfEmpty(r["created_device"]))
		}
	}
	if m.IsSubmittable {
		cols, args = append(cols, "docstatus", "amended_from"), append(args, toInt(r["docstatus"]), nilIfEmpty(r["amended_from"]))
	}
	if m.IsChild {
		cols, args = append(cols, "parent", "parent_field", "idx"), append(args, r["parent"], r["parent_field"], toInt(r["idx"]))
	}
	for _, f := range m.Fields {
		if !IsColumn(f) {
			continue
		}
		cols = append(cols, f.Name)
		args = append(args, sqlValue(f, r[f.Name]))
	}
	ph := make([]string, len(cols))
	qc := make([]string, len(cols))
	for i, c := range cols {
		ph[i] = fmt.Sprintf("$%d", i+1)
		qc[i] = pg.QuoteIdent(c)
	}
	ret := "created_at, modified_at"
	if !m.IsChild {
		ret += ", _rid::text"
	}
	sql := fmt.Sprintf("insert into %s (%s) values (%s) returning %s", pg.QuoteIdent(TableName(m.Name)), strings.Join(qc, ", "), strings.Join(ph, ", "), ret)
	res, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	if !m.IsChild {
		r["created_at"], r["modified_at"] = ts(res.Rows[0][0]), ts(res.Rows[0][1])
		r[RIDKey] = str(res.Rows[0][2])
	}
	if err := treeAfterInsert(ctx, q, org, m, r); err != nil {
		return err
	}
	if err := writeMultilinks(ctx, q, org, m, r); err != nil {
		return err
	}
	return writeChildren(ctx, q, reg, org, m, r)
}

func writeChildren(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, r Record) error {
	for _, f := range m.Fields {
		if f.Type != "table" {
			continue
		}
		cm := reg.Models[f.Of]
		if cm == nil {
			continue
		}
		rows, _ := r[f.Name].([]any)
		for i, rv := range rows {
			row, ok := rv.(map[string]any)
			if !ok {
				continue
			}
			if str(row["name"]) == "" {
				row["name"] = childName()
			}
			row["parent"], row["parent_field"], row["idx"] = r["name"], f.Name, int64(i+1)
			if err := Insert(ctx, q, reg, org, cm, row); err != nil {
				return err
			}
		}
	}
	return nil
}

func deleteChildren(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, name string) error {
	for _, f := range m.Fields {
		if f.Type != "table" {
			continue
		}
		if cm := reg.Models[f.Of]; cm != nil {
			if _, err := q.Query(ctx, fmt.Sprintf("delete from %s where org_id = $1 and parent = $2 and parent_field = $3", pg.QuoteIdent(TableName(cm.Name))), org, name, f.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Update rewrites a record (renaming it when r["name"] differs from oldName) and replaces its child rows.
func Update(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, oldName string, r Record) error {
	repath, err := treeBeforeUpdate(ctx, q, org, m, oldName, r)
	if err != nil {
		return err
	}
	sets := []string{"name = $3", "x = $4", "modified_at = now()"}
	args := []any{org, oldName, r["name"], pg.JSON{V: xData(m, r)}}
	ret := "modified_at"
	if !m.IsChild { // a row the uid backfill has not reached gets its uid with this write (contract 0101 §1a)
		sets = append(sets, "_rid = coalesce(_rid, gen_random_uuid())")
		ret += ", _rid::text"
	}
	add := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", pg.QuoteIdent(col), len(args)))
	}
	if m.IsSubmittable {
		add("docstatus", toInt(r["docstatus"]))
		add("amended_from", nilIfEmpty(r["amended_from"]))
	}
	for _, f := range m.Fields {
		if !IsColumn(f) {
			continue
		}
		add(f.Name, sqlValue(f, r[f.Name]))
	}
	sql := fmt.Sprintf("update %s set %s where org_id = $1 and name = $2 returning %s", pg.QuoteIdent(TableName(m.Name)), strings.Join(sets, ", "), ret)
	res, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	r["modified_at"] = ts(res.Rows[0][0])
	if !m.IsChild {
		r[RIDKey] = str(res.Rows[0][1])
	}
	if repath {
		if err := treeRepath(ctx, q, org, m, str(r["name"])); err != nil {
			return err
		}
	}
	if err := deleteChildren(ctx, q, reg, org, m, oldName); err != nil {
		return err
	}
	if err := deleteMultilinks(ctx, q, org, m, oldName); err != nil {
		return err
	}
	if err := writeMultilinks(ctx, q, org, m, r); err != nil {
		return err
	}
	return writeChildren(ctx, q, reg, org, m, r)
}

// Delete removes a record and its child rows.
func Delete(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, name string) error {
	if err := deleteChildren(ctx, q, reg, org, m, name); err != nil {
		return err
	}
	if err := deleteMultilinks(ctx, q, org, m, name); err != nil {
		return err
	}
	res, err := q.Query(ctx, fmt.Sprintf("delete from %s where org_id = $1 and name = $2", pg.QuoteIdent(TableName(m.Name))), org, name)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func nilIfEmpty(v any) any {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && s == "" {
		return nil
	}
	return v
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

// Scan reads a model's records for an org that match conds (SQL over the table's columns, $1 is the org and args
// follow from $2), newest first like All, chunk rows at a time, and hands each to fn until fn says stop. A flow's
// find reads only the rows its where: can match and stops at its first (or limit:) match instead of the whole table.
func Scan(ctx context.Context, q pg.Querier, m *meta.Model, org string, conds []string, args []any, chunk int, fn func(Record) (bool, error)) error {
	return scan(ctx, q, m, org, conds, args, chunk, false, func(batch []Record) (bool, error) {
		for _, r := range batch {
			if stop, err := fn(r); err != nil || stop {
				return true, err
			}
		}
		return false, nil
	})
}

// ScanOldest reads oldest first (created_at, name ascending) and hands fn a batch at a time until it says stop:
// Mulai di sini stops at the oldest matching record (contract 0053 §2 done_at) without reading the rest. The batch
// starts at 200 rows and doubles up to 20,000: a table without an index on created_at is sorted once per batch, so
// a table with no match costs a few sorts, not one per 200 rows (audit 0053 D1).
func ScanOldest(ctx context.Context, q pg.Querier, m *meta.Model, org string, conds []string, args []any, fn func([]Record) (bool, error)) error {
	return scan(ctx, q, m, org, conds, args, 200, true, fn)
}

func scan(ctx context.Context, q pg.Querier, m *meta.Model, org string, conds []string, args []any, chunk int, asc bool, fn func([]Record) (bool, error)) error {
	cmp, dir := "<", "desc"
	if asc {
		cmp, dir = ">", "asc"
	}
	if chunk <= 0 {
		chunk = 200
	}
	where := append([]string{"org_id = $1"}, conds...)
	base := append([]any{org}, args...)
	var lastAt any
	var lastName string
	for {
		w, a := where, base
		if lastAt != nil {
			a = append(append([]any{}, base...), lastAt, lastName)
			w = append(append([]string{}, where...), fmt.Sprintf("(created_at, name) %s ($%d, $%d)", cmp, len(a)-1, len(a)))
		}
		res, err := q.Query(ctx, fmt.Sprintf("select %s from %s where %s order by created_at %s, name %s limit %d",
			selectList(m), pg.QuoteIdent(TableName(m.Name)), strings.Join(w, " and "), dir, dir, chunk), a...)
		if err != nil {
			return err
		}
		rows := res.Maps()
		batch := make([]Record, 0, len(rows))
		for _, row := range rows {
			lastAt, lastName = row["created_at"], str(row["name"])
			r, err := fromRow(m, row)
			if err != nil {
				return err
			}
			batch = append(batch, r)
		}
		if err := loadMultilinks(ctx, q, org, m, batch); err != nil {
			return err
		}
		if len(batch) > 0 {
			stop, err := fn(batch)
			if err != nil || stop {
				return err
			}
		}
		if len(rows) < chunk {
			return nil
		}
		if asc && chunk < 20000 {
			chunk *= 2
		}
	}
}

// CreatedDevice is the paired device a record of a naming_on: device model was made on ("" when it was made without
// one, or before the column existed; contract 0058 §6). A missing record is "" too.
func CreatedDevice(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) (string, error) {
	if m.NamingOn != "device" || m.IsChild {
		return "", nil
	}
	res, err := q.Query(ctx, "select created_device from "+pg.QuoteIdent(TableName(m.Name))+" where org_id = $1 and name = $2", org, name)
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	return str(res.Rows[0][0]), nil
}

// LoadChildren fills the table fields of recs with their child rows (one query per table field).
func LoadChildren(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, recs []Record) error {
	return loadChildren(ctx, q, reg, org, m, recs)
}
