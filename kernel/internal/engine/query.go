package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

func formatInt(n int64) string { return strconv.FormatInt(n, 10) }

// FilterBudget and FilterRowSteps size the CEL evaluation budget (cel.Env.MaxSteps) of one request's client filter
// (contract 0088): FilterBudget plus FilterRowSteps for each row the request loads, one counter shared by every row
// the filter is evaluated on, and at most FilterBudget for any one row. An ordinary filter costs 5 to 50 steps a row
// (a 500-value in [...] about 1,000), so it never comes near. An expression that builds large texts or lists stops
// within 1,000,000 steps on a row (about 16 MB of list items or 64 MB of text built), and the request is a 400
// filter_too_costly. Tests may lower them.
var (
	FilterBudget   int64 = 1_000_000
	FilterRowSteps int64 = 1_000
)

// filterTooCostly is the error of a client filter that went past its budget (budget: this request's).
func filterTooCostly(budget int64) error {
	return &StatusError{Status: 400, Code: "filter_too_costly", Msg: "filter: expression does too much work (at most " + formatInt(FilterBudget) +
		" evaluation steps a row and " + formatInt(budget) + " for this request; texts up to 1 MB, lists up to 100,000 items)"}
}

// requestCancelled is the error of a filter whose request context is done (the caller went away, or a deadline).
func requestCancelled() error {
	return &StatusError{Status: 503, Code: "request_cancelled", Msg: "filter: the request was cancelled or ran past its deadline"}
}

// ListOpts are list query options (GET /r/{model}).
type ListOpts struct {
	Filter   string // CEL
	Sort     string // field or -field
	Limit    int
	Offset   int
	Q        string // text search over text fields
	Children bool
	// AssignedTo "me" keeps only the records with an open assignment of the caller (contract 0113 §7); "" = all
	AssignedTo string
	// Tag keeps only the records carrying every tag of it, separated by commas (contract 0151 §3); "" = all
	Tag string
	// DescendantsOf and AncestorsOf keep the records strictly below, or above, one record of a tree model (contract
	// 0112 §4); at most one is set.
	DescendantsOf, AncestorsOf string
}

// List returns matching records the actor may read and the total before paging. Records outside the actor's
// row scope, and rows whose read grant's if: is false, are left out before filtering and paging and are not
// counted. Without a read grant the list is denied. v0 filters in memory with CEL; a CEL→SQL translation for
// simple filters is the next step for large tables.
func (e *Engine) List(ctx context.Context, a Actor, model string, opts ListOpts) ([]store.Record, int, error) {
	m, err := e.model(model)
	if err != nil {
		return nil, 0, err
	}
	out, err := e.matching(ctx, a, m, opts)
	if err != nil {
		return nil, 0, err
	}
	hidden := e.concealedFields(a, m) // a masked field's order tells its values too (contract 0143)
	if sf := m.Field(strings.TrimPrefix(opts.Sort, "-")); sf != nil && sf.IsPassword() {
		opts.Sort = "" // contract 0111 §2: the order of password hashes means nothing and tells something
	}
	if opts.Sort != "" && !hidden[strings.TrimPrefix(opts.Sort, "-")] { // sorting by a hidden field would reveal its order
		desc := strings.HasPrefix(opts.Sort, "-")
		key := strings.TrimPrefix(opts.Sort, "-")
		sort.SliceStable(out, func(i, j int) bool {
			c := compareValues(out[i][key], out[j][key])
			if desc {
				return c > 0
			}
			return c < 0
		})
	}
	total := len(out)
	if opts.Offset > 0 {
		if opts.Offset >= len(out) {
			out = nil
		} else {
			out = out[opts.Offset:]
		}
	}
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	if opts.Limit < len(out) {
		out = out[:opts.Limit]
	}
	if out == nil {
		out = []store.Record{}
	}
	// every row goes through Redact: besides hidden fields and passwords it drops the row's incarnation id, which a
	// model without either used to answer (found by the contract tests of 0133)
	for _, r := range out {
		e.Redact(a, m, r)
	}
	return out, total, nil
}

// matching returns every row List would return for opts before sorting and paging (Sort, Limit and Offset are
// ignored): the actor's read grant, row scope, filter and q all apply. A filter that does not compile is a 400; a
// filter that fails to evaluate on a row leaves that row out.
func (e *Engine) matching(ctx context.Context, a Actor, m *meta.Model, opts ListOpts) ([]store.Record, error) {
	return e.matchingIn(ctx, e.DB, a, m, opts)
}

// matchingIn is matching reading the rows and the grants' linked records through q (a script's rk.find reads in
// its unit of work's transaction, contract 0108 §8).
func (e *Engine) matchingIn(ctx context.Context, q pg.Querier, a Actor, m *meta.Model, opts ListOpts) ([]store.Record, error) {
	if m.IsChild {
		return nil, badRequest(m.Name + " rows are read through their parent document")
	}
	readable := e.decide(a, m, "read")
	if !readable.maybe() {
		return nil, e.Deny(m.Name, "read")
	}
	var prog *cel.Program // parsed once for every row (a filter over cel.CacheMaxSource is not cached)
	if opts.Filter != "" {
		p, err := cel.Compile(opts.Filter)
		if err != nil {
			return nil, badRequest("filter: " + err.Error())
		}
		// a list filter runs on every row without an evaluation budget: split() could turn one text field into
		// thousands of items per row, so it is refused here and stays available to flows, rules and connectors
		// (contract 0087 §1)
		for _, n := range cel.MethodNames(opts.Filter) {
			if n == "split" {
				return nil, badRequest("filter: split() is not available in a list filter (contract 0087)")
			}
		}
		// a list filter is written by the client and runs on every row without an evaluation budget: the EDI
		// helpers build a whole interchange tree from one text field, so they are refused here and stay
		// available to connectors and flows (contract 0095 §4; the split() refusal of 0087 is the same rule)
		for _, fn := range cel.FunctionNames(p) {
			if cel.IsEDIFunction(fn) {
				return nil, badRequest("filter: " + fn + "() is not available in a list filter (contract 0095)")
			}
		}
		prog = p
	}
	var mine map[string]bool // assigned_to=me (contract 0113 §7)
	switch opts.AssignedTo {
	case "":
	case "me":
		got, err := e.assignedTo(ctx, a, m)
		if err != nil {
			return nil, err
		}
		mine = got
	default:
		return nil, badRequest("assigned_to: only me")
	}
	tagged, err := e.taggedWith(ctx, a, m, opts.Tag) // tag= (contract 0151 §3)
	if err != nil {
		return nil, err
	}
	only, err := e.treeOnly(ctx, a, m, opts)
	if err != nil {
		return nil, err
	}
	children := opts.Children || strings.Contains(opts.Filter, ".")
	var all []store.Record
	byVendor := false // contract 0157 §2.3: a vendor that searched q itself is not second-guessed
	if m.IsVirtual() {
		all, byVendor, err = e.virtualRows(ctx, a, m, opts)
	} else {
		all, err = store.All(ctx, q, e.Reg(), a.Org, m, children)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, requestCancelled()
		}
		return nil, err
	}
	links := map[string]map[string]any{}
	titles := map[string]string{}
	var out []store.Record
	text := strings.ToLower(strings.TrimSpace(opts.Q))
	rs := e.RowScope(a)
	hidden := e.concealedFields(a, m) // q never matches the text of a field hidden from the actor, or masked (0143)
	var spent int64                   // one budget for the filter over every row of this request (contract 0088)
	budget := FilterBudget + FilterRowSteps*int64(len(all))
	for _, r := range all {
		if opts.Filter != "" {
			if err := ctx.Err(); err != nil { // the request is gone or past its deadline
				return nil, requestCancelled()
			}
		}
		if mine != nil && !mine[str(r["name"])] {
			continue
		}
		if tagged != nil && !tagged[str(r["name"])] {
			continue
		}
		if !rs.Visible(m, r) || (only != nil && !only[str(r["name"])]) {
			continue
		}
		e.refreshClock(ctx, a, m, r, children, links)
		e.Output(m, r)
		if !e.recordAllowed(ctx, q, a, m, readable, r, links) {
			continue
		}
		if opts.Filter != "" {
			sc := e.newClientScope(ctx, a, m, r, rs, links)
			sc.maxSteps, sc.steps = min(budget, spent+FilterBudget), &spent
			v, err := sc.evalProgram(prog)
			if err != nil {
				if _, ok := err.(*cel.SyntaxError); ok {
					return nil, badRequest(err.Error())
				}
				if errors.Is(err, cel.ErrBudget) {
					return nil, filterTooCostly(budget)
				}
				if ctx.Err() != nil {
					return nil, requestCancelled()
				}
				continue
			}
			if v != true {
				continue
			}
		}
		if text != "" && !byVendor && !matchText(m, r, text, hidden) && !e.matchLinkTitle(ctx, a, rs, m, r, text, titles, links) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// matchLinkTitle reports whether q occurs in the display title of any record a link field points at, so lists are
// searchable by what users see (a customer's name) and not only by the stored key. titles caches model/name → title.
// A target the actor could not read (grant, if: or row scope, on every hop of a linked title) never matches, so q
// cannot reveal its title.
func (e *Engine) matchLinkTitle(ctx context.Context, a Actor, rs *RowScope, m *meta.Model, r store.Record, q string, titles map[string]string, links map[string]map[string]any) bool {
	for _, f := range m.Fields {
		if lf := e.dynamicField(m, f, r); lf != nil { // contract 0142 §2: the title in the model the row picks
			f = lf
		}
		if f.Type != "link" || str(r[f.Name]) == "" {
			continue
		}
		if t := strings.ToLower(e.linkTitle(ctx, a, rs, f.To, str(r[f.Name]), titles, links)); t != "" && strings.Contains(t, q) {
			return true
		}
	}
	return false
}

// linkTitle returns the display title of record name of model to, or "" when it is missing or the actor could not
// read it with GET /r/{to}/{name} (read grant with its if:, row scope rs). titles caches model/name → title.
func (e *Engine) linkTitle(ctx context.Context, a Actor, rs *RowScope, to, name string, titles map[string]string, links map[string]map[string]any) string {
	key := to + "/" + name
	t, ok := titles[key]
	if !ok {
		if l, ok := e.readableLink(ctx, a, rs, to, name, links); ok {
			t = e.title(ctx, a, rs, to, l, 0, links)
		}
		titles[key] = t
	}
	return t
}

// readableLink loads record name of model to when the actor could read it with GET /r/{to}/{name}: it exists, it
// is inside row scope rs and it passes the read grant (its if: included). Otherwise ok is false and nothing of the
// record may be shown; callers show the stored code instead (audit 2026-11-06: titles leaked across outlets).
func (e *Engine) readableLink(ctx context.Context, a Actor, rs *RowScope, to, name string, links map[string]map[string]any) (store.Record, bool) {
	rec, ok, _ := e.readableLinkErr(ctx, a, rs, to, name, links)
	return rec, ok
}

// readableLinkErr is readableLink that also returns a database error (anything but not found): a client filter
// must fail on it instead of reading the record as missing (a predicate like grand_total == 0 would match).
func (e *Engine) readableLinkErr(ctx context.Context, a Actor, rs *RowScope, to, name string, links map[string]map[string]any) (store.Record, bool, error) {
	tm := e.Reg().Models[to]
	if a.Key != nil && !a.Key.Reads[to] { // contract 0164 §6: a filter or search cannot look past a link the key does not reach
		return nil, false, nil
	}
	if tm == nil || name == "" || tm.IsVirtual() { // contract 0157 §5: a link into a virtual model is a plain value
		return nil, false, nil
	}
	rec, err := store.Get(ctx, e.DB, e.Reg(), a.Org, tm, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !rs.Visible(tm, rec) {
		return nil, false, nil
	}
	if err := e.refreshClockErr(ctx, a, tm, rec, true, links); err != nil {
		return nil, false, err
	}
	rec = e.Output(tm, rec)
	pm := e.permModel(tm.Name)
	if pm == nil {
		return nil, false, nil
	}
	if ok, err := e.recordAllowedErr(ctx, e.DB, a, tm, e.decide(a, pm, "read"), rec, links); err != nil || !ok {
		return nil, false, err
	}
	return rec, true, nil
}

func matchText(m *meta.Model, r store.Record, q string, hidden map[string]bool) bool {
	if strings.Contains(strings.ToLower(str(r["name"])), q) {
		return true
	}
	for _, f := range m.Fields {
		if hidden[f.Name] {
			continue
		}
		switch f.Type {
		case "data", "text", "phone", "npwp", "select", "link", "email", "url", "barcode", "markdown":
			if strings.Contains(strings.ToLower(str(r[f.Name])), q) {
				return true
			}
		case "multilink": // the linked records' names (contract 0115 §4)
			for _, n := range store.MultilinkNames(r[f.Name]) {
				if strings.Contains(strings.ToLower(n), q) {
					return true
				}
			}
		}
	}
	return false
}

// compareValues orders numbers numerically (money decimals exactly), everything else as text (missing
// values first).
func compareValues(a, b any) int {
	_, ad := a.(money.Decimal)
	_, bd := b.(money.Decimal)
	if ad || bd {
		ra, aok := exact(a)
		rb, bok := exact(b)
		if aok && bok {
			return ra.Cmp(rb)
		}
	}
	fa, aNum := numeric(a)
	fb, bNum := numeric(b)
	if aNum && bNum {
		switch {
		case fa < fb:
			return -1
		case fa > fb:
			return 1
		}
		return 0
	}
	return strings.Compare(textOf(a), textOf(b))
}

func numeric(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	}
	return 0, false
}

func textOf(v any) string {
	if v == nil {
		return ""
	}
	if b, ok := v.(bool); ok {
		if b {
			return "1"
		}
		return "0"
	}
	return fmt.Sprint(v)
}

// Title returns the display title of a record (title_field, following links), like the prototype title(). A title
// field that is a link is followed (up to 3 hops) only into a record the actor could read (readableLink); otherwise
// the stored code is the title, so a record outside the actor's row scope never lends its title.
func (e *Engine) Title(ctx context.Context, a Actor, model string, rec store.Record, depth int) string {
	return e.title(ctx, a, e.RowScope(a), model, rec, depth, nil)
}

func (e *Engine) title(ctx context.Context, a Actor, rs *RowScope, model string, rec store.Record, depth int, links map[string]map[string]any) string {
	m := e.Reg().Models[model]
	if m == nil || rec == nil {
		return ""
	}
	tf := m.TitleField
	if tf == "" || e.FieldConcealed(a, m, m.Field(tf)) { // a hidden or masked title field: the code is the title (contracts 0027, 0143)
		return str(rec["name"])
	}
	f := m.Field(tf)
	if f != nil {
		if lf := e.dynamicField(m, f, rec); lf != nil { // contract 0142 §2: into the model the record picks
			f = lf
		}
	}
	if f != nil && f.Type == "link" && depth < 3 {
		code := str(rec[tf])
		if code == "" {
			return ""
		}
		l, ok := e.readableLink(ctx, a, rs, f.To, code, links)
		if !ok {
			return code
		}
		return e.title(ctx, a, rs, f.To, l, depth+1, links)
	}
	return str(rec[tf])
}
