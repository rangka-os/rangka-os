package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Reports (contract 0120): report files a module, an app or the site ships. A pivot report runs Pivot with its own
// model, filter and axes; a query report runs one read-only statement over a view layer the kernel builds per run
// from the models the report lists, as the caller (§3).

// Limits of contract 0120 §3.
const (
	ReportMaxRows       = 10000
	reportLockTimeout   = "1s"
	reportMaxParamText  = 1000 // characters of one text parameter
	reportMaxLinkTitles = 2000 // distinct values of one link column whose titles are looked up
)

// ReportTimeout is how long a query report's statement may run in a request (contract 0120 §3). A background run has
// its own (ReportRunTimeout, contract 0154 §1). A variable so a test can show a statement past it.
var ReportTimeout = 10 * time.Second

// ReportInfo is a report as GET /reports lists it.
type ReportInfo struct {
	Name        string         `json:"name"`
	Label       string         `json:"label"`
	Description string         `json:"description,omitempty"`
	Type        string         `json:"type"`
	App         string         `json:"app,omitempty"`
	Model       string         `json:"model,omitempty"`
	Rows        []string       `json:"rows,omitempty"`
	Cols        []string       `json:"cols,omitempty"`
	Values      []string       `json:"values,omitempty"`
	Filter      string         `json:"filter,omitempty"`
	Models      []string       `json:"models,omitempty"`
	Params      []ReportParam  `json:"params,omitempty"`
	Columns     []ReportColumn `json:"columns,omitempty"`
}

// ReportParam is a query report's parameter as a client shows it.
type ReportParam struct {
	Name     string           `json:"name"`
	Label    string           `json:"label"`
	Type     string           `json:"type"`
	Required bool             `json:"required,omitempty"`
	Default  any              `json:"default,omitempty"`
	To       string           `json:"to,omitempty"`
	Options  []map[string]any `json:"options,omitempty"`
}

// ReportColumn is a query report's column as a client shows it.
type ReportColumn struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Format string `json:"format"`
	To     string `json:"to,omitempty"`
	Total  bool   `json:"total,omitempty"`
}

// QueryResult is the answer of a query report (contract 0120 §3).
type QueryResult struct {
	Name      string                       `json:"name"`
	Label     string                       `json:"label"`
	Type      string                       `json:"type"`
	Params    map[string]any               `json:"params"`
	Columns   []ReportColumn               `json:"columns"`
	Rows      [][]any                      `json:"rows"`
	Labels    map[string]map[string]string `json:"labels"`
	Totals    map[string]any               `json:"totals"`
	Truncated bool                         `json:"truncated"`
}

var errReportNotFound = &StatusError{Status: 404, Code: "not_found", Msg: "Laporan tidak ditemukan."}

// canOpenReport reports whether a may open r (§5): its roles (the owner always), and read on its models; a query
// report needs a read grant without if: on every model it lists (§3.1).
func (e *Engine) canOpenReport(a Actor, r *meta.ReportDef) error {
	if len(r.Roles) > 0 && !unrestricted(a) {
		ok := false
		for _, role := range r.Roles {
			ok = ok || hasRole(a, role)
		}
		if !ok {
			return &StatusError{Status: 403, Code: "permission_denied", Msg: "Laporan ini bukan untuk peranmu."}
		}
	}
	if r.Type == "pivot" {
		m := e.Reg().Model(r.Model)
		if m == nil || !e.decide(a, m, "read").maybe() {
			return e.Deny(r.Model, "read")
		}
		return nil
	}
	for _, mn := range r.Models {
		if !e.Unconditional(a, mn, "read") {
			return &StatusError{Status: 403, Code: "report_denied",
				Msg: "Laporan ini membaca data yang hanya sebagian boleh kamu lihat, jadi tidak bisa kamu buka. Minta pemilik usaha memberi izin baca penuh kalau perlu."}
		}
	}
	return nil
}

// Report returns the report name if a may open it (404 when there is none, 403 when a may not).
func (e *Engine) Report(a Actor, name string) (*meta.ReportDef, error) {
	r := e.Reg().Report(name)
	if r == nil {
		return nil, errReportNotFound
	}
	if err := e.canOpenReport(a, r); err != nil {
		return nil, err
	}
	return r, nil
}

// Reports lists the reports a may open, by name (GET /reports).
func (e *Engine) Reports(a Actor) []ReportInfo {
	out := []ReportInfo{}
	for _, r := range e.Reg().ReportList() {
		if e.canOpenReport(a, r) == nil {
			out = append(out, e.ReportInfo(r))
		}
	}
	return out
}

// ReportInfo describes r for a client.
func (e *Engine) ReportInfo(r *meta.ReportDef) ReportInfo {
	ri := ReportInfo{Name: r.Name, Label: r.Label.Text(), Description: r.Description.Text(), Type: r.Type, App: r.App}
	if ri.Label == "" {
		ri.Label = r.Name
	}
	if r.Type == "pivot" {
		ri.Model, ri.Rows, ri.Cols, ri.Values, ri.Filter = r.Model, orEmptyList(r.Rows), orEmptyList(r.Cols), r.Values, r.Filter
		return ri
	}
	ri.Models, ri.Params, ri.Columns = r.Models, []ReportParam{}, reportColumns(r)
	for _, p := range r.Params {
		rp := ReportParam{Name: p.Name, Label: p.Label.Text(), Type: p.Type, Required: p.Required, To: p.To}
		if rp.Label == "" {
			rp.Label = p.Name
		}
		if p.HasDefault {
			rp.Default = e.paramDefault(p)
		}
		for _, o := range p.Options {
			rp.Options = append(rp.Options, map[string]any{"value": o.Value, "label": o.Label.Text()})
		}
		ri.Params = append(ri.Params, rp)
	}
	return ri
}

func reportColumns(r *meta.ReportDef) []ReportColumn {
	out := make([]ReportColumn, len(r.Columns))
	for i, c := range r.Columns {
		out[i] = ReportColumn{Name: c.Name, Label: c.Label.Text(), Format: c.Format, To: c.To, Total: c.Total}
		if out[i].Label == "" {
			out[i].Label = c.Name
		}
	}
	return out
}

// paramDefault resolves a parameter's default: the date words in the organisation's time zone, numbers as JSON gives.
func (e *Engine) paramDefault(p meta.ReportParam) any {
	if s, ok := p.Default.(string); ok && p.Type == "date" {
		today := e.Today()
		switch s {
		case "today":
			return today
		case "month_start":
			return today[:8] + "01"
		case "year_start":
			return today[:5] + "01-01"
		}
	}
	return p.Default
}

// RunPivotReport runs a pivot report (§3: its own model, filter and axes; opts may narrow it).
func (e *Engine) RunPivotReport(ctx context.Context, a Actor, r *meta.ReportDef, opts ListOpts) (*PivotResult, error) {
	opts.Filter = andCEL(r.Filter, opts.Filter)
	return e.Pivot(ctx, a, r.Model, opts, PivotSpec{Rows: r.Rows, Cols: r.Cols, Values: r.Values})
}

func paramError(code, msg string) error { return &StatusError{Status: 422, Code: code, Msg: msg} }

// reportParamValues checks the request's values against r's parameters and gives each one as the text the
// statement binds (nil for none), and as the answer shows it.
func (e *Engine) reportParamValues(r *meta.ReportDef, in map[string]string) (map[string]any, map[string]any, error) {
	bind, shown := map[string]any{}, map[string]any{}
	for _, p := range r.Params {
		raw, given := in[p.Name]
		raw = strings.TrimSpace(raw)
		label := p.Label.Text()
		if label == "" {
			label = p.Name
		}
		if !given || raw == "" {
			if p.HasDefault {
				raw = fmt.Sprint(e.paramDefault(p))
			} else {
				if p.Required {
					return nil, nil, paramError("report_param_required", label+" wajib diisi.")
				}
				bind[p.Name], shown[p.Name] = nil, nil
				continue
			}
		}
		bad := func(what string) error {
			return paramError("report_param_invalid", label+" harus "+what+".")
		}
		var v any = raw
		switch p.Type {
		case "int":
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return nil, nil, bad("bilangan bulat")
			}
			v = n
		case "number", "currency":
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
				return nil, nil, bad("angka")
			}
			v = f
		case "date":
			if _, err := time.Parse("2006-01-02", raw); err != nil {
				return nil, nil, bad("tanggal (YYYY-MM-DD)")
			}
		case "check":
			switch raw {
			case "true", "1", "ya":
				raw, v = "true", true
			case "false", "0", "tidak":
				raw, v = "false", false
			default:
				return nil, nil, bad("ya atau tidak")
			}
		case "select":
			ok := false
			for _, o := range p.Options {
				ok = ok || o.Value == raw
			}
			if !ok {
				return nil, nil, bad("salah satu pilihannya")
			}
		default: // text, link
			if utf8.RuneCountInString(raw) > reportMaxParamText {
				return nil, nil, bad(fmt.Sprintf("paling panjang %d karakter", reportMaxParamText))
			}
		}
		bind[p.Name], shown[p.Name] = raw, v
	}
	return bind, shown, nil
}

// reportParamSQL is the SQL type a parameter of typ is bound as.
func reportParamSQL(typ string) string {
	switch typ {
	case "int":
		return "bigint"
	case "number", "currency":
		return "numeric"
	case "date":
		return "date"
	case "check":
		return "boolean"
	}
	return "text"
}

// argList numbers the arguments of one statement.
type argList struct{ args []any }

func (l *argList) add(v any) string {
	l.args = append(l.args, v)
	return "$" + strconv.Itoa(len(l.args))
}

// reportView is the common table expression that stands for model m in a query report (§3.3): its stored columns
// (a field hidden from a, and every password, read as null) limited to a's organisation and row scope.
func (e *Engine) reportView(a Actor, m *meta.Model, schema string, rs *RowScope, org string, args *argList, scopeArg *string) string {
	col := func(expr, name string) string { return expr + " as " + pg.QuoteIdent(name) }
	cols := []string{col("t.name", "name"), col("t.created_at", "created_at"), col("t.modified_at", "modified_at")}
	if m.IsChild {
		cols = append(cols, col("t.parent", "parent"), col("t.parent_field", "parent_field"), col("t.idx", "idx"))
	} else {
		cols = append(cols, col("t.created_by", "created_by"))
		if m.IsSubmittable {
			cols = append(cols, col("t.docstatus", "docstatus"), col("t.amended_from", "amended_from"))
		}
	}
	hidden := e.concealedFields(a, m) // a masked column is null too: a statement could group or total it (contract 0143)
	for _, f := range m.Fields {
		typ := store.ColumnType(f)
		switch {
		case typ == "":
			continue // a table field (its rows are the child model's view) or a multilink (its join table is no view, contract 0115)
		case f.IsPassword():
			continue // a password is never read back (contract 0111 §2), not even as a null column a statement could name
		case hidden[f.Name]:
			cols = append(cols, col("null::"+typ, f.Name))
		case store.IsColumn(f):
			cols = append(cols, col("t."+pg.QuoteIdent(f.Name), f.Name))
		case strings.HasPrefix(f.Name, "x_"): // a company field, kept in the x column (contract 0016)
			if typ == "jsonb" {
				cols = append(cols, col("t.x -> "+pg.QuoteLiteral(f.Name), f.Name))
			} else {
				cols = append(cols, col("(t.x ->> "+pg.QuoteLiteral(f.Name)+")::"+typ, f.Name))
			}
		}
	}
	scope := func(alias string, sm *meta.Model) string {
		if rs == nil || !rs.Limits(sm) {
			return ""
		}
		if *scopeArg == "" {
			vals := make([]string, 0, len(rs.Values))
			for v := range rs.Values {
				vals = append(vals, v)
			}
			sort.Strings(vals)
			*scopeArg = args.add(pg.Array(vals))
		}
		var ors []string
		for _, fn := range rs.Fields {
			if sm.Field(fn) != nil && store.IsColumn(sm.Field(fn)) {
				ors = append(ors, alias+"."+pg.QuoteIdent(fn)+"::text = any("+*scopeArg+"::text[])")
			}
		}
		if len(ors) == 0 && rs.targets[sm.Name] {
			ors = append(ors, alias+".name = any("+*scopeArg+"::text[])")
		}
		if len(ors) == 0 { // a scope field that is no column (a company x_ field) shows nothing: fail closed
			return " and false"
		}
		return " and (" + strings.Join(ors, " or ") + ")"
	}
	orgArg := args.add(org)
	where := "t.org_id = " + orgArg + scope("t", m)
	if m.IsChild {
		if pm := e.permModel(m.Name); pm != nil && pm != m && rs != nil && rs.Limits(pm) {
			where += " and exists (select 1 from " + pg.QuoteIdent(schema) + "." + pg.QuoteIdent(store.TableName(pm.Name)) +
				" p where p.org_id = " + orgArg + " and p.name = t.parent" + scope("p", pm) + ")"
		}
	}
	return pg.QuoteIdent(m.Name) + " as (select " + strings.Join(cols, ", ") + " from " + pg.QuoteIdent(schema) + "." +
		pg.QuoteIdent(store.TableName(m.Name)) + " t where " + where + ")"
}

// RunQueryReport runs a query report as a with the parameter values in (§3).
func (e *Engine) RunQueryReport(ctx context.Context, a Actor, r *meta.ReportDef, in map[string]string) (*QueryResult, error) {
	return e.runQuery(ctx, a, r, in, sqlcheck.CheckReport)
}

// runQuery is RunQueryReport with the statement checker passed in (the tests pass one that lets a statement through,
// to show what the transaction and the view layer refuse on their own).
func (e *Engine) runQuery(ctx context.Context, a Actor, r *meta.ReportDef, in map[string]string,
	check func(string, map[string]bool) (*sqlcheck.Statement, error)) (*QueryResult, error) {
	var out *pg.Result
	shown, err := e.execQuery(ctx, a, r, in, check, ReportMaxRows, ReportTimeout, func(tx *pg.Tx, sql string, args []any) error {
		var err error
		out, err = tx.Query(ctx, sql, args...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return e.queryResult(ctx, a, r, shown, out)
}

// execQuery checks a query report for a, opens its read-only transaction with the view layer (§3) and hands the
// statement, limited to maxRows+1 rows and timeout, to run, which reads it in the transaction (buffered in a request,
// streamed by a background run, contract 0154 §1). It answers the parameter values as shown.
func (e *Engine) execQuery(ctx context.Context, a Actor, r *meta.ReportDef, in map[string]string,
	check func(string, map[string]bool) (*sqlcheck.Statement, error), maxRows int, timeout time.Duration,
	run func(tx *pg.Tx, sql string, args []any) error) (map[string]any, error) {
	if r.Type != "query" {
		return nil, badRequest(r.Name + " is not a query report")
	}
	if err := e.canOpenReport(a, r); err != nil {
		return nil, err
	}
	bind, shown, err := e.reportParamValues(r, in)
	if err != nil {
		return nil, err
	}
	reg := e.Reg()
	models := make([]*meta.Model, 0, len(r.Models))
	for _, mn := range r.Models {
		m := reg.Model(mn)
		if m == nil {
			return nil, errReportNotFound
		}
		models = append(models, m)
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) // a report never writes: always rolled back
	if _, err := tx.Exec(ctx, "set transaction read only"); err != nil {
		return nil, err
	}
	res, err := tx.Query(ctx, `select current_schema(), coalesce(array_agg(lower(nspname::text)), '{}') from pg_namespace`)
	if err != nil {
		return nil, err
	}
	schema := str(res.Rows[0][0])
	schemas := map[string]bool{}
	if l, ok := res.Rows[0][1].([]any); ok {
		for _, s := range l {
			schemas[str(s)] = true
		}
	}
	st, err := check(r.Query, schemas)
	if err != nil {
		return nil, &StatusError{Status: 422, Code: "report_failed", Msg: "Laporan ini tidak bisa dijalankan: " + err.Error()}
	}
	if _, err := tx.Exec(ctx, `select set_config('rangka.org', $1, true), set_config('search_path', 'pg_catalog', true),
		set_config('statement_timeout', $2, true), set_config('lock_timeout', $3, true)`,
		a.Org, strconv.FormatInt(timeout.Milliseconds(), 10), reportLockTimeout); err != nil {
		return nil, err
	}
	args := &argList{}
	scopeArg := ""
	rs := e.RowScope(a)
	views := make([]string, len(models))
	for i, m := range models {
		views[i] = e.reportView(a, m, schema, rs, a.Org, args, &scopeArg)
	}
	types := map[string]string{}
	for _, p := range r.Params {
		types[p.Name] = reportParamSQL(p.Type)
	}
	nums := map[string]string{}
	var body strings.Builder
	last := 0
	for _, p := range st.Params {
		typ, ok := types[p.Name]
		if !ok {
			return nil, &StatusError{Status: 422, Code: "report_failed", Msg: "Laporan ini tidak bisa dijalankan: :" + p.Name + " is not a declared parameter"}
		}
		n, ok := nums[p.Name]
		if !ok {
			n = args.add(bind[p.Name])
			nums[p.Name] = n
		}
		body.WriteString(st.Text[last:p.Start])
		body.WriteString("(" + n + "::text)::" + typ)
		last = p.End
	}
	body.WriteString(st.Text[last:])
	sql := "with " + strings.Join(views, ",\n") + "\nselect * from (\n" + body.String() + "\n) as rk_q limit " + strconv.Itoa(maxRows+1)
	err = run(tx, sql, args.args)
	tx.Rollback(context.WithoutCancel(ctx)) // free the connection before link titles are looked up on the pool
	if err != nil {
		if pg.IsCode(err, "57014") {
			return nil, &StatusError{Status: 422, Code: "report_timeout", Msg: fmt.Sprintf("Laporan ini terlalu lama (lebih dari %s). Persempit parameternya lalu coba lagi.", reportDuration(timeout))}
		}
		if ctx.Err() != nil {
			return nil, requestCancelled()
		}
		var pe *pg.Error
		if errors.As(err, &pe) {
			return nil, &StatusError{Status: 422, Code: "report_failed", Msg: "Laporan ini gagal dijalankan: " + pe.Message}
		}
		return nil, err
	}
	return shown, nil
}

// reportDuration writes a statement's time limit in words: "10 detik", "10 menit".
func reportDuration(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d menit", int(d.Minutes()))
	}
	if d < time.Second {
		return fmt.Sprintf("%d milidetik", d.Milliseconds())
	}
	return fmt.Sprintf("%d detik", int(d.Seconds()))
}

// queryResult turns the statement's rows into the answer: the declared columns in order, totals and link titles.
func (e *Engine) queryResult(ctx context.Context, a Actor, r *meta.ReportDef, shown map[string]any, out *pg.Result) (*QueryResult, error) {
	idx := map[string]int{}
	for i, c := range out.Columns {
		if _, dup := idx[c]; !dup {
			idx[c] = i
		}
	}
	cols := reportColumns(r)
	for _, c := range cols {
		if _, ok := idx[c.Name]; !ok {
			return nil, &StatusError{Status: 422, Code: "report_failed", Msg: "Laporan ini gagal dijalankan: the statement returns no column " + c.Name}
		}
	}
	res := &QueryResult{Name: r.Name, Label: r.Label.Text(), Type: "query", Params: shown, Columns: cols, Rows: [][]any{},
		Labels: map[string]map[string]string{}, Totals: map[string]any{}}
	rows := out.Rows
	if len(rows) > ReportMaxRows {
		rows, res.Truncated = rows[:ReportMaxRows], true
	}
	sums := make([]float64, len(cols))
	for _, row := range rows {
		line := make([]any, len(cols))
		for j, c := range cols {
			v := reportValue(row[idx[c.Name]])
			line[j] = v
			if c.Total {
				sums[j] += num(v)
			}
		}
		res.Rows = append(res.Rows, line)
	}
	for j, c := range cols {
		if c.Total {
			res.Totals[c.Name] = sums[j]
		}
	}
	rs := e.RowScope(a)
	titles, links := map[string]string{}, map[string]map[string]any{}
	for j, c := range cols {
		if c.Format != "link" || c.To == "" {
			continue
		}
		got := map[string]string{}
		for _, line := range res.Rows {
			code := str(line[j])
			if code == "" {
				continue
			}
			if _, done := got[code]; done || len(got) >= reportMaxLinkTitles {
				continue
			}
			got[code] = e.linkTitle(ctx, a, rs, c.To, code, titles, links)
		}
		for k, t := range got {
			if t == "" {
				delete(got, k)
			}
		}
		res.Labels[strconv.Itoa(j)] = got
	}
	return res, nil
}

// reportValue is a statement's value as a report answers it: times as RFC 3339 in UTC, bytes as text.
func reportValue(v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	case []byte:
		return string(x)
	}
	return v
}
