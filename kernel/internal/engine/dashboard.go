package engine

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/cache"
	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// the types a dashboard result holds besides plain maps, slices and numbers, so the Valkey cache stores them
// (contract 0136 §2)
func init() { cache.Register(meta.Label{}) }

var months = []string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

var toneColor = map[string]string{"ok": "var(--chart-5)", "bad": "var(--bad-solid)", "warn": "var(--chart-4)"}

// DashFilter is what the viewer picked on a dashboard (contract 0122 §2, §4): the period in days (0 = default_period),
// a date range From..To (inclusive ISO dates, both or neither; it replaces the period) and one outlet.
type DashFilter struct {
	Period   int
	From, To string
	Outlet   string
}

// DashMaxRange is the longest date range a dashboard counts, in days (contract 0122 §4).
const DashMaxRange = 366

// DashMaxOutlet is the longest outlet name a dashboard filter takes, in characters.
const DashMaxOutlet = 140

// Dashboard computes every widget of a dashboard over the last period days (default_period when 0).
// The shapes follow the prototype's computeWidget(). cached reports a cache hit (dashboards with cache:).
func (e *Engine) Dashboard(ctx context.Context, a Actor, name string, period int) (out map[string]any, cached bool, err error) {
	return e.DashboardFiltered(ctx, a, name, DashFilter{Period: period})
}

// DashboardFiltered is Dashboard with the viewer's filters (contract 0122).
func (e *Engine) DashboardFiltered(ctx context.Context, a Actor, name string, f DashFilter) (out map[string]any, cached bool, err error) {
	out, cached, _, err = e.DashboardWith(ctx, a, name, f)
	return out, cached, err
}

// dashWindow is the dates a dashboard counts: rows of a widget with period: from (inclusive) up to to (exclusive, ""
// = no upper bound), and the window before it of the same length for a number's comparison.
type dashWindow struct {
	days             int
	from, to         string
	prevFrom, prevTo string
	ranged           bool // a date range (contract 0122 §2), not a 7/30/90 period
}

// window checks f against what d offers and returns the dates to count (400 bad_request for a filter d does not list
// or a malformed one).
func (e *Engine) window(d *meta.Dashboard, f DashFilter) (dashWindow, error) {
	offers := func(n string) bool { return contains(d.Filters, n) }
	if f.Outlet != "" {
		if !offers("outlet") {
			return dashWindow{}, badRequest("Dasbor ini tidak punya saringan outlet")
		}
		if utf8.RuneCountInString(f.Outlet) > DashMaxOutlet {
			return dashWindow{}, badRequest("Outlet paling panjang " + formatInt(DashMaxOutlet) + " karakter")
		}
	}
	if f.From != "" || f.To != "" {
		if !offers("date_range") {
			return dashWindow{}, badRequest("Dasbor ini tidak punya saringan rentang tanggal")
		}
		if f.From == "" || f.To == "" {
			return dashWindow{}, badRequest("from dan to harus diisi bersama")
		}
		if !cel.IsDate(f.From) || !cel.IsDate(f.To) {
			return dashWindow{}, badRequest("Tanggal harus berformat YYYY-MM-DD")
		}
		if f.From > f.To {
			return dashWindow{}, badRequest("Tanggal awal tidak boleh setelah tanggal akhir")
		}
		a, _ := time.Parse("2006-01-02", f.From)
		b, _ := time.Parse("2006-01-02", f.To)
		n := int(b.Sub(a).Hours()/24) + 1
		if n > DashMaxRange {
			return dashWindow{}, badRequest("Rentang tanggal paling panjang " + formatInt(DashMaxRange) + " hari")
		}
		return dashWindow{days: n, from: f.From, to: cel.AddDays(f.To, 1), prevFrom: cel.AddDays(f.From, -n), prevTo: f.From, ranged: true}, nil
	}
	days := f.Period
	if days <= 0 {
		days = d.DefaultPeriod
	}
	today := e.Today()
	from := cel.AddDays(today, -days)
	return dashWindow{days: days, from: from, prevFrom: cel.AddDays(today, -2*days), prevTo: from}, nil
}

// DashboardWith is DashboardFiltered that also returns the registry it was computed with, so a caller that pairs the
// result with the dashboard's definition (the export: widget i of the result is widget i of the definition) reads the
// same one, also across a metadata reload (card t_0214482d A2).
func (e *Engine) DashboardWith(ctx context.Context, a Actor, name string, f DashFilter) (out map[string]any, cached bool, reg *meta.Registry, err error) {
	// one registry for the whole dashboard, and a result computed before a reload is cached before the reload drops
	// the dash: entries, never after (card t_da045e65 N5)
	ctx, leave, err := e.gate.enter(ctx)
	if err != nil {
		return nil, false, nil, err
	}
	defer leave()
	reg = e.Reg()
	// the org's write generation before any row is read: a write that commits while the widgets are computed bumps
	// it, and the result is then not left in the cache (card t_0214482d A1)
	gen := e.dashGen(a.Org)
	d := reg.Dashboard(name)
	if d == nil {
		return nil, false, nil, notFound("dashboard " + name)
	}
	if !e.DashboardAllowed(a, d) { // contract 0027: roles: limits who opens it
		return nil, false, nil, Denied("dashboard", "read")
	}
	win, err := e.window(d, f)
	if err != nil {
		return nil, false, nil, err
	}
	period := win.days
	rs := e.RowScope(a)
	// permissions and row scope both decide what the widgets count
	key := "dash:" + a.Org + ":" + name + ":" + formatInt(int64(period)) + ":" + e.Today() + ":" + permKey(a) + ":" + scopeKey(rs) +
		":" + f.From + ":" + f.To + ":" + url.QueryEscape(f.Outlet) // contract 0122 §4
	ttl := cache.ParseTTL(d.Cache)
	for _, w := range d.Widgets {
		if w.Source != "" { // approvals and exceptions change without a model write: never serve them from the cache
			ttl = 0
		}
	}
	if ttl > 0 && e.Cache != nil {
		if v, ok := e.Cache.Get(key); ok {
			return v.(map[string]any), true, reg, nil
		}
	}
	dc := &dashCtx{e: e, ctx: ctx, a: a, scope: rs, rows: map[string][]store.Record{}, links: map[string]map[string]any{}, titles: map[string]titleInfo{},
		win: win, outlet: f.Outlet, loc: e.Location()}
	widgets := []any{}
	for _, w := range d.Widgets {
		wo := map[string]any{}
		for k, v := range w.Raw {
			if k != "filter" && k != "if" {
				wo[k] = v
			}
		}
		res, err := dc.widget(w)
		if err != nil && e.TolerateMissingTables && pg.IsCode(err, "42P01") {
			wo["error"] = "Tabel belum ada sampai perubahan diterapkan" // a live preview of a model not migrated yet
			widgets = append(widgets, wo)
			continue
		}
		if err != nil {
			return nil, false, nil, err
		}
		for k, v := range res {
			wo[k] = v
		}
		widgets = append(widgets, wo)
	}
	out = map[string]any{"name": d.Name, "label": d.Label, "period": period, "widgets": widgets}
	if win.ranged {
		out["from"], out["to"] = f.From, f.To
	}
	if f.Outlet != "" {
		out["outlet"] = f.Outlet
		out["outlet_label"], _ = dc.title("outlet", f.Outlet)
	}
	if ttl > 0 && e.Cache != nil {
		e.Cache.Set(key, out, ttl)
		// a write that bumped the generation after the rows were read: its DeletePrefix may have run before this Set,
		// so drop the entry here (if it runs after, it drops it itself)
		if e.dashGen(a.Org) != gen {
			e.Cache.Delete(key)
		}
	}
	return out, false, reg, nil
}

type dashCtx struct {
	e      *Engine
	ctx    context.Context
	a      Actor
	scope  *RowScope // rows outside it are left out of every widget
	rows   map[string][]store.Record
	links  map[string]map[string]any
	titles map[string]titleInfo
	win    dashWindow
	outlet string // the outlet filter (contract 0122 §2), "" = every outlet
	loc    *time.Location
}

// outletLinks tells how the outlet filter narrows model m (contract 0122 §2): self for the model outlet itself, else
// the names of m's link fields to outlet (a record is kept when any holds the outlet). Neither: m ignores the filter.
func outletLinks(m *meta.Model) (self bool, fields []string) {
	if m.Name == "outlet" {
		return true, nil
	}
	for _, f := range m.Fields {
		if f.Type == "link" && f.To == "outlet" {
			fields = append(fields, f.Name)
		}
	}
	return false, fields
}

// outletKeeps reports whether rec of m passes the outlet filter.
func (dc *dashCtx) outletKeeps(m *meta.Model, rec store.Record) bool {
	if dc.outlet == "" {
		return true
	}
	self, fields := outletLinks(m)
	if self {
		return str(rec["name"]) == dc.outlet
	}
	if len(fields) == 0 {
		return true
	}
	for _, f := range fields {
		if str(rec[f]) == dc.outlet {
			return true
		}
	}
	return false
}

// isDatetime reports whether field name of m holds a timestamp: a datetime field or the system created_at, modified_at.
func isDatetime(m *meta.Model, name string) bool {
	if f := m.Field(name); f != nil {
		return f.Type == "datetime"
	}
	return name == "created_at" || name == "modified_at"
}

// localTime reads a stored timestamp (UTC RFC 3339, or a time.Time) in the site timezone.
func (dc *dashCtx) localTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.In(dc.loc), true
	case string:
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t.In(dc.loc), true
		}
	}
	return time.Time{}, false
}

// periodDate is the date a widget's period field holds on rec: the value of a date field, the local date of a
// datetime (contract 0122 decision 9).
func (dc *dashCtx) periodDate(m *meta.Model, field string, rec store.Record) string {
	if isDatetime(m, field) {
		if t, ok := dc.localTime(rec[field]); ok {
			return t.Format("2006-01-02")
		}
		return ""
	}
	return str(rec[field])
}

func (dc *dashCtx) all(m *meta.Model) ([]store.Record, error) {
	if r, ok := dc.rows[m.Name]; ok {
		return r, nil
	}
	all, err := store.All(dc.ctx, dc.e.DB, dc.e.Reg(), dc.a.Org, m, false)
	if err != nil {
		return nil, err
	}
	readable := dc.e.decide(dc.a, m, "read")
	var r []store.Record
	for _, rec := range all {
		if !dc.scope.Visible(m, rec) {
			continue
		}
		dc.e.refreshClock(dc.ctx, dc.a, m, rec, false, dc.links)
		dc.e.Output(m, rec)
		if dc.e.recordAllowed(dc.ctx, dc.e.DB, dc.a, m, readable, rec, dc.links) {
			r = append(r, rec)
		}
	}
	dc.rows[m.Name] = r
	return r, nil
}

func (dc *dashCtx) widgetRows(w *meta.Widget, m *meta.Model, from, to string) ([]store.Record, error) {
	all, err := dc.all(m)
	if err != nil {
		return nil, err
	}
	var out []store.Record
	for _, r := range all {
		if !dc.outletKeeps(m, r) {
			continue
		}
		if w.Filter != "" {
			v, err := dc.e.newScope(dc.ctx, dc.e.DB, dc.a, m, r, dc.links).eval(w.Filter)
			if err != nil || !cel.Truthy(v) {
				continue
			}
		}
		if w.Period != "" && from != "" {
			d := dc.periodDate(m, w.Period, r)
			if !cel.IsDate(d) || d < from || (to != "" && d >= to) {
				continue
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func aggregate(rows []store.Record, kind, field string) any {
	if kind == "count" || kind == "" {
		return int64(len(rows))
	}
	if len(rows) == 0 {
		return float64(0)
	}
	xs := make([]float64, len(rows))
	for i, r := range rows {
		xs[i] = num(r[field])
	}
	switch kind {
	case "sum", "avg":
		s := 0.0
		for _, x := range xs {
			s += x
		}
		if kind == "avg" {
			return s / float64(len(xs))
		}
		return s
	case "min":
		m := xs[0]
		for _, x := range xs {
			if x < m {
				m = x
			}
		}
		return m
	}
	m := xs[0]
	for _, x := range xs {
		if x > m {
			m = x
		}
	}
	return m
}

func (dc *dashCtx) widget(w *meta.Widget) (map[string]any, error) {
	out, err := dc.widgetBody(w)
	if err != nil || out == nil || out["hidden"] == true {
		return out, err
	}
	// a filter in effect that this widget does not follow (contract 0122 §2)
	var ignores []string
	m := dc.e.Reg().Model(w.Model)
	if dc.win.ranged && (w.Source != "" || w.Period == "") {
		ignores = append(ignores, "date_range")
	}
	if dc.outlet != "" {
		follows := false
		if w.Source == "" && m != nil {
			self, fields := outletLinks(m)
			follows = self || len(fields) > 0
		}
		if !follows {
			ignores = append(ignores, "outlet")
		}
	}
	if len(ignores) > 0 {
		out["ignores"] = ignores
	}
	return out, nil
}

func (dc *dashCtx) widgetBody(w *meta.Widget) (map[string]any, error) {
	if w.If != "" { // before the model: a widget of an optional app is guarded by app_installed() (schema dashboard.json)
		v, err := cel.Eval(w.If, &cel.Env{Today: dc.e.Today, Apps: dc.e.Reg().IsInstalled, Vars: func(n string) (any, bool) {
			if n == "settings" { // contract 0112 §6, 0163 §1: the viewer's organisation's single records
				return dc.e.newScope(dc.ctx, dc.e.DB, dc.a, nil, nil, dc.links).settingsVar(), true
			}
			return GlobalVar(dc.e.Reg(), dc.a, n)
		}})
		if err != nil || !cel.Truthy(v) {
			return map[string]any{"hidden": true}, nil
		}
	}
	if w.Source != "" {
		return dc.sourceWidget(w.Source, w.Type, w.Limit)
	}
	m := dc.e.Reg().Model(w.Model)
	if m == nil {
		return map[string]any{"error": "Model " + w.Model + " tidak terpasang"}, nil
	}
	if err := dc.e.Authorize(dc.ctx, dc.a, m.Name, "read", nil); err != nil {
		return map[string]any{"error": map[string]any{"code": "permission_denied", "message": err.Error(), "model": m.Name, "action": "read"}}, nil
	}
	// contract 0027: a widget that totals, groups or lists a field hidden from the actor is not shown to them; one that
	// totals, groups or sorts by a field masked for them neither (contract 0143), while a list column of a masked field
	// shows its masked form
	if concealed := dc.e.concealedFields(dc.a, m); concealed != nil {
		// a chart sorts its groups by their aggregate or label ('value', 'label'), never by a field of the model: only a
		// list's sort names a field
		if concealed[w.Field] || concealed[w.GroupBy] || concealed[w.StackBy] || (w.Type == "list" && concealed[strings.TrimPrefix(w.Sort, "-")]) {
			return map[string]any{"hidden": true}, nil
		}
		hidden := dc.e.hiddenFields(dc.a, m)
		for _, c := range w.Columns {
			if hidden[c] {
				return map[string]any{"hidden": true}, nil
			}
		}
	}
	from, to := "", ""
	if w.Period != "" {
		from, to = dc.win.from, dc.win.to
	}
	rows, err := dc.widgetRows(w, m, from, to)
	if err != nil {
		return nil, err
	}
	drill := dc.drill(w, m, from, to)
	var f *meta.Field
	if w.Field != "" {
		f = m.Field(w.Field)
	}
	money := f != nil && f.Type == "currency"
	switch w.Type {
	case "number":
		v := aggregate(rows, w.Aggregate, w.Field)
		out := map[string]any{"value": v, "rupiah": money, "count": len(rows), "drill": drill}
		if w.Period != "" {
			prevRows, err := dc.widgetRows(w, m, dc.win.prevFrom, dc.win.prevTo)
			if err != nil {
				return nil, err
			}
			prev := aggregate(prevRows, w.Aggregate, w.Field)
			vf, pf := num(v), num(prev)
			out["prev"] = prev
			switch {
			case vf > pf:
				out["trend"] = "up"
			case vf < pf:
				out["trend"] = "down"
			default:
				out["trend"] = "flat"
			}
			switch {
			case pf != 0:
				out["delta"] = formatInt(int64(cel.JSRound(abs(vf-pf)/pf*100))) + "%"
			case vf != 0:
				out["delta"] = "baru"
			default:
				out["delta"] = nil
			}
		}
		return out, nil
	case "chart":
		out, err := dc.chart(w, m, rows, money, drill)
		if out != nil {
			out["drill"] = drill
		}
		return out, err
	case "list":
		list := append([]store.Record{}, rows...)
		if w.Sort != "" {
			dir := 1
			if strings.HasPrefix(w.Sort, "-") {
				dir = -1
			}
			k := strings.Replace(w.Sort, "-", "", 1)
			sort.SliceStable(list, func(i, j int) bool { return compareValues(list[i][k], list[j][k])*dir < 0 })
		}
		limit := w.Limit
		if limit == 0 {
			limit = 10
		}
		if limit < len(list) {
			list = list[:limit]
		}
		outRows := make([]any, len(list))
		for i, r := range list {
			outRows[i] = dc.e.Redact(dc.a, m, copyRecord(r)) // contract 0027
		}
		return map[string]any{"rows": outRows, "total": len(rows), "drill": drill}, nil
	}
	return map[string]any{"error": "Jenis widget tidak dikenal: " + w.Type}, nil
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func bucket(iso, grain string) (string, string, bool) {
	if !cel.IsDate(iso) {
		return "", "", false
	}
	d, _ := time.Parse("2006-01-02", iso)
	switch grain {
	case "month":
		return iso[:7], months[d.Month()-1] + " " + d.Format("2006"), true
	case "week":
		wd := (int(d.Weekday()) + 6) % 7
		d = d.AddDate(0, 0, -wd)
		return d.Format("2006-01-02"), formatInt(int64(d.Day())) + " " + months[d.Month()-1], true
	}
	return iso, formatInt(int64(d.Day())) + " " + months[d.Month()-1], true
}

type group struct {
	key, label, color string
	empty             bool   // no value: the drill clause is field == null
	lit               string // the value as a CEL literal for the drill clause
	rows              []store.Record
}

type titleInfo struct {
	title  string
	exists bool
}

// title returns the label of a linked record: its title when the actor could read it (readableLink, row scope
// dc.scope), else the stored code, so a chart never shows the title of a record outside the actor's scope. ok is
// false only for an empty value.
func (dc *dashCtx) title(model, name string) (string, bool) {
	if name == "" {
		return "", false
	}
	k := model + "/" + name
	if t, ok := dc.titles[k]; ok {
		return t.title, t.exists
	}
	t := titleInfo{name, true}
	if rec, ok := dc.e.readableLink(dc.ctx, dc.a, dc.scope, model, name, dc.links); ok {
		if v := dc.e.title(dc.ctx, dc.a, dc.scope, model, rec, 0, dc.links); v != "" {
			t.title = v
		}
	}
	dc.titles[k] = t
	return t.title, t.exists
}

// heatDays names the heatmap rows, Monday first (contract 0122 §1).
var heatDays = []string{"Sen", "Sel", "Rab", "Kam", "Jum", "Sab", "Min"}

// DashMaxSeries is the most series a stacked bar shows; the rest fold into Lainnya (contract 0122 §1).
const DashMaxSeries = 8

// groupOf places raw (the value of field g on a record) in a group: its key, label, tone colour and whether it is
// empty. ok is false for a value the chart leaves out (a date that is not a date).
func (dc *dashCtx) groupOf(g *meta.Field, raw any, grain string) (gr group, ok bool) {
	key, label, color, empty, ok := dc.groupKey(g, raw, grain)
	lit := celQuote(key)
	switch raw.(type) {
	case int, int64, float64:
		lit = celLiteral(raw) // a number (docstatus) compares as a number
	}
	return group{key: key, label: label, color: color, empty: empty, lit: lit}, ok
}

func (dc *dashCtx) groupKey(g *meta.Field, raw any, grain string) (key, label, color string, empty, ok bool) {
	rs := str(raw)
	switch g.Type {
	case "date":
		k, l, ok := bucket(rs, grain)
		return k, l, "", false, ok
	case "select":
		o := g.Option(rs)
		key = or(rs, "—").(string)
		switch {
		case o != nil:
			label = o.Label.Text()
			color = toneColor[o.Tone]
		case rs != "":
			label = rs
		default:
			label = "Tanpa nilai"
		}
	case "link":
		key = or(rs, "—").(string)
		if t, ok := dc.title(g.To, rs); ok {
			label = t
		} else {
			label = "Tanpa " + strings.ToLower(g.Label.Text())
		}
	case "check":
		if b, _ := raw.(bool); b {
			return "1", "Ya", "", false, true
		}
		return "0", "Tidak", "", false, true
	default:
		key = or(rs, "—").(string)
		label = or(rs, "Tanpa nilai").(string)
	}
	return key, label, color, rs == "", true
}

// groupClause is the list filter (CEL) that selects the records of group gr of field g (contract 0122 §3).
func groupClause(g *meta.Field, gr *group, grain string) string {
	n, key := g.Name, gr.key
	switch {
	case g.Type == "date":
		start, end := key, ""
		switch grain {
		case "month":
			start = key + "-01"
			t, _ := time.Parse("2006-01-02", start)
			end = t.AddDate(0, 1, 0).Format("2006-01-02")
		case "week":
			end = cel.AddDays(key, 7)
		default:
			end = cel.AddDays(key, 1)
		}
		return n + " >= " + celQuote(start) + " && " + n + " < " + celQuote(end)
	case g.Type == "check":
		if key == "1" {
			return n + " == true"
		}
		return n + " != true"
	case gr.empty:
		return n + " == null"
	}
	return n + " == " + gr.lit
}

// and joins list filters with &&, parenthesising a part that has || so the precedence holds.
func and(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p == "" {
			continue
		}
		if strings.Contains(p, "||") {
			p = "(" + p + ")"
		}
		out = append(out, p)
	}
	return strings.Join(out, " && ")
}

// drill is the list filter that selects the records widget w counted (contract 0122 §3): its filter, the dates
// from..to (exclusive; "" = open) on its period field, and the outlet.
func (dc *dashCtx) drill(w *meta.Widget, m *meta.Model, from, to string) string {
	var parts []string
	if w.Filter != "" {
		parts = append(parts, "("+w.Filter+")")
	}
	if w.Period != "" && from != "" {
		lit := celQuote
		if isDatetime(m, w.Period) {
			// datetimes are stored in UTC: compare with the instants of the local midnights
			lit = func(d string) string {
				t, err := time.ParseInLocation("2006-01-02", d, dc.loc)
				if err != nil {
					return celQuote(d)
				}
				return celQuote(t.UTC().Format(time.RFC3339))
			}
		}
		parts = append(parts, w.Period+" >= "+lit(from))
		if to != "" {
			parts = append(parts, w.Period+" < "+lit(to))
		}
	}
	if dc.outlet != "" {
		self, fields := outletLinks(m)
		if self {
			parts = append(parts, "name == "+celQuote(dc.outlet))
		} else if len(fields) > 0 {
			var or []string
			for _, f := range fields {
				or = append(or, f+" == "+celQuote(dc.outlet))
			}
			parts = append(parts, strings.Join(or, " || "))
		}
	}
	return and(parts...)
}

func (dc *dashCtx) chart(w *meta.Widget, m *meta.Model, rows []store.Record, money bool, drill string) (map[string]any, error) {
	g := m.Field(w.GroupBy)
	if g == nil {
		g = &meta.Field{Name: w.GroupBy, Type: "data"}
		if isDatetime(m, w.GroupBy) {
			g.Type = "datetime"
		}
	}
	if w.Chart == "heatmap" {
		return dc.heatmap(w, rows, money)
	}
	groups := map[string]*group{}
	var order []string
	grain := w.Grain
	if grain == "" {
		grain = "day"
	}
	for _, r := range rows {
		ng, ok := dc.groupOf(g, r[w.GroupBy], grain)
		if !ok {
			continue
		}
		gr := groups[ng.key]
		if gr == nil {
			gr = &ng
			groups[ng.key] = gr
			order = append(order, ng.key)
		}
		gr.rows = append(gr.rows, r)
	}
	type point struct {
		g     *group
		value any
	}
	data := make([]point, 0, len(order))
	for _, k := range order {
		gr := groups[k]
		data = append(data, point{gr, aggregate(gr.rows, w.Aggregate, w.Field)})
	}
	switch g.Type {
	case "select":
		idx := map[string]int{}
		for i, o := range g.Options {
			idx[o.Value] = i
		}
		pos := func(k string) int {
			if i, ok := idx[k]; ok {
				return i
			}
			return -1
		}
		sort.SliceStable(data, func(i, j int) bool { return pos(data[i].g.key) < pos(data[j].g.key) })
	case "date":
		sort.SliceStable(data, func(i, j int) bool { return data[i].g.key < data[j].g.key })
	}
	if w.Sort != "" {
		dir := 1
		if strings.HasPrefix(w.Sort, "-") {
			dir = -1
		}
		k := strings.Replace(w.Sort, "-", "", 1)
		sort.SliceStable(data, func(i, j int) bool {
			if k == "label" {
				return strings.Compare(data[i].g.label, data[j].g.label)*dir < 0
			}
			return compareValues(data[i].value, data[j].value)*dir < 0
		})
	}
	if w.Limit > 0 && w.Limit < len(data) {
		data = data[:w.Limit]
	}
	var st *stacks
	if w.Chart == "stacked_bar" && w.StackBy != "" {
		var all []store.Record
		for _, p := range data {
			all = append(all, p.g.rows...)
		}
		st = dc.stackSeries(m, w, all)
	}
	out := make([]any, len(data))
	for i, p := range data {
		pdrill := and(drill, groupClause(g, p.g, grain))
		pm := map[string]any{"key": p.g.key, "label": p.g.label, "value": p.value, "count": len(p.g.rows), "drill": pdrill}
		if p.g.color != "" {
			pm["color"] = p.g.color
		}
		if st != nil {
			pm["parts"] = st.parts(p.g.rows, w, pdrill)
		}
		out[i] = pm
	}
	res := map[string]any{"data": out, "rupiah": money}
	if st != nil {
		res["series"] = st.series()
	}
	return res, nil
}

// stacks are the series of a stacked bar (contract 0122 §1): the kept stack groups in order, and whether the rest
// fold into Lainnya.
type stacks struct {
	dc    *dashCtx
	f     *meta.Field
	kept  []*group
	index map[string]int // key → position in kept
	other bool
}

// stackSeries orders the stack values of rows: select options in option order, others by their number of records
// (most first, then first appearance); past DashMaxSeries the last kept place is Lainnya.
func (dc *dashCtx) stackSeries(m *meta.Model, w *meta.Widget, rows []store.Record) *stacks {
	f := m.Field(w.StackBy)
	if f == nil {
		f = &meta.Field{Name: w.StackBy, Type: "data"}
	}
	byKey := map[string]*group{}
	var order []*group
	for _, r := range rows {
		ng, ok := dc.groupOf(f, r[w.StackBy], "")
		if !ok {
			continue
		}
		gr := byKey[ng.key]
		if gr == nil {
			gr = &ng
			byKey[ng.key] = gr
			order = append(order, gr)
		}
		gr.rows = append(gr.rows, r)
	}
	if f.Type == "select" {
		idx := map[string]int{}
		for i, o := range f.Options {
			idx[o.Value] = i
		}
		pos := func(k string) int {
			if i, ok := idx[k]; ok {
				return i
			}
			return -1
		}
		sort.SliceStable(order, func(i, j int) bool { return pos(order[i].key) < pos(order[j].key) })
	} else {
		sort.SliceStable(order, func(i, j int) bool { return len(order[i].rows) > len(order[j].rows) })
	}
	st := &stacks{dc: dc, f: f, index: map[string]int{}}
	if len(order) > DashMaxSeries {
		order = order[:DashMaxSeries-1]
		st.other = true
	}
	st.kept = order
	for i, gr := range order {
		st.index[gr.key] = i
	}
	return st
}

func (st *stacks) series() []any {
	out := make([]any, 0, len(st.kept)+1)
	for _, gr := range st.kept {
		sm := map[string]any{"key": gr.key, "label": gr.label}
		if gr.color != "" {
			sm["color"] = gr.color
		}
		out = append(out, sm)
	}
	if st.other {
		out = append(out, map[string]any{"key": "", "label": "Lainnya"})
	}
	return out
}

// parts splits the rows of one bar over the series, each with its value, count and drill (the bar's and its stack
// value's; Lainnya excludes every kept value).
func (st *stacks) parts(rows []store.Record, w *meta.Widget, pdrill string) []any {
	n := len(st.kept)
	if st.other {
		n++
	}
	split := make([][]store.Record, n)
	for _, r := range rows {
		key, _, _, _, ok := st.dc.groupKey(st.f, r[w.StackBy], "")
		if !ok {
			continue
		}
		i, kept := st.index[key]
		if !kept {
			i = n - 1
		}
		split[i] = append(split[i], r)
	}
	out := make([]any, n)
	for i := range split {
		var key, clause string
		if i < len(st.kept) {
			gr := st.kept[i]
			key, clause = gr.key, groupClause(st.f, gr, "")
		} else {
			var not []string
			for _, gr := range st.kept {
				if gr.empty {
					not = append(not, st.f.Name+" != null")
				} else {
					not = append(not, st.f.Name+" != "+gr.lit)
				}
			}
			clause = strings.Join(not, " && ")
		}
		out[i] = map[string]any{"key": key, "value": aggregate(split[i], w.Aggregate, w.Field), "count": len(split[i]), "drill": and(pdrill, clause)}
	}
	return out
}

// heatmap counts rows by the local day of the week and hour of the group_by timestamp (contract 0122 §1): one point
// per non-empty cell, Monday first, by hour. A cell has no drill (the dialect has no weekday or hour function).
func (dc *dashCtx) heatmap(w *meta.Widget, rows []store.Record, money bool) (map[string]any, error) {
	var cells [7][24][]store.Record
	for _, r := range rows {
		t, ok := dc.localTime(r[w.GroupBy])
		if !ok {
			continue
		}
		day := (int(t.Weekday()) + 6) % 7
		cells[day][t.Hour()] = append(cells[day][t.Hour()], r)
	}
	out := []any{}
	for d := 0; d < 7; d++ {
		for h := 0; h < 24; h++ {
			rs := cells[d][h]
			if len(rs) == 0 {
				continue
			}
			hh := formatInt(int64(h))
			if h < 10 {
				hh = "0" + hh
			}
			out = append(out, map[string]any{"key": formatInt(int64(d)) + "-" + formatInt(int64(h)), "label": heatDays[d] + " " + hh + ".00",
				"day": d, "hour": h, "value": aggregate(rs, w.Aggregate, w.Field), "count": len(rs)})
		}
	}
	return map[string]any{"data": out, "rupiah": money}, nil
}

// dashGen is the write generation of org's dashboards: bumped (with the engine-wide one, on a reload) before the
// org's dash: entries are dropped, so a dashboard computed across a write does not stay cached (card t_0214482d A1).
func (e *Engine) dashGen(org string) [2]uint64 {
	v, _ := e.dashGens.LoadOrStore(org, new(atomic.Uint64))
	return [2]uint64{e.dashGenAll.Load(), v.(*atomic.Uint64).Load()}
}

// bumpDashGen marks a write of org (every org when org is "") before its dash: entries are dropped.
func (e *Engine) bumpDashGen(org string) {
	if org == "" {
		e.dashGenAll.Add(1)
		return
	}
	v, _ := e.dashGens.LoadOrStore(org, new(atomic.Uint64))
	v.(*atomic.Uint64).Add(1)
}
