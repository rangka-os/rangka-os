package cel

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/money"
)

// Duration is a CEL duration. duration(7) and duration('7d') are seven days.
type Duration struct{ D time.Duration }

// Link is the value of a non-empty link field: it equals its record name as a string and loads the linked
// record on member access (customer.payment_days).
type Link struct {
	Model, Name string
	Load        func() (map[string]any, error)
	once        sync.Once
	rec         map[string]any
	err         error
}

// Record loads the linked record (memoised).
func (l *Link) Record() (map[string]any, error) {
	l.once.Do(func() {
		if l.Load == nil {
			l.rec = map[string]any{"name": l.Name}
			return
		}
		l.rec, l.err = l.Load()
	})
	return l.rec, l.err
}

func (l *Link) String() string { return l.Name }

// Env supplies variables and the context-dependent functions of the dialect.
type Env struct {
	Vars   func(name string) (any, bool)
	Today  func() string
	Now    func() time.Time
	Loc    *time.Location                        // the site's timezone for clock() (UTC when nil)
	Option func(field, attr string) (any, error) // option('stage', 'probability')
	Apps   func(name string) bool                // app_installed('sales')
	// Tree answers descendant_of(x, other) (descendant true) and ancestor_of(x, other) (contract 0112 §4): whether record
	// name of model (a tree; "" = the model the expression runs on) is strictly below, or strictly above, record other
	// of the same model. nil: both are false.
	Tree func(descendant bool, model, name, other string) (bool, error)
	// ListTarget names the model a list field links (a multilink, contract 0115), "" for any other name: with it,
	// descendant_of(tags, root) is true when one of the records the list holds is below root (contract 0112 §4).
	ListTarget func(field string) string
	// MaxSteps, when above 0, bounds the work of an evaluation: one step per node evaluated, plus the size of every
	// value a node yields (a string's length / 64, a list's or map's items), so building large strings or lists costs
	// what it allocates. With a budget, no value may exceed MaxString bytes or MaxItems items. Past either the
	// evaluation fails with ErrBudget. Steps, when set, is the counter, shared by several evaluations (one budget for
	// a whole mapping preview); else each evaluation counts on its own. Ctx, when set, stops it once cancelled. For
	// expressions a caller supplies over a caller-supplied payload (the mapping preview, contract 0081 §5).
	MaxSteps int64
	Steps    *int64
	Ctx      context.Context
}

// MaxString and MaxItems cap any value of a budgeted evaluation (Env.MaxSteps > 0).
const (
	MaxString = 1 << 20
	MaxItems  = 100_000
)

// ErrBudget is the error of an evaluation that went past Env.MaxSteps.
var ErrBudget = errors.New("expression does too much work")

// Program is a compiled expression.
type Program struct {
	Src  string
	Root Expr
}

// Compile parses src (memoised in a bounded cache, see CacheSize). What Parse's limits guarantee: MaxDepth counts
// nesting constructs (brackets, calls, arguments, conditionals, unary operators); a flat left-associative chain
// (1+1+…, a && b && …, x.trim().trim()…) is not counted, so long ones stay valid, and is bounded by MaxSource only:
// its evaluation may recurse some 50,000 levels deep (tens of MB of goroutine stack, far below Go's 1 GB limit).
func Compile(src string) (*Program, error) {
	if p, ok := cachedProgram(src); ok {
		return p, nil
	}
	e, err := Parse(src)
	if err != nil {
		return nil, err
	}
	p := &Program{Src: src, Root: e}
	cacheProgram(p)
	return p, nil
}

// Eval compiles and evaluates src.
func Eval(src string, env *Env) (any, error) {
	p, err := Compile(src)
	if err != nil {
		return nil, err
	}
	return p.Eval(env)
}

// EvalError is a runtime error. Cause, when set, is the underlying error (money.ErrRange for decimal
// arithmetic out of range), so callers can test it with errors.Is.
type EvalError struct {
	Msg   string
	Cause error
}

func (e *EvalError) Error() string { return e.Msg }

func (e *EvalError) Unwrap() error { return e.Cause }

func errf(format string, a ...any) error { return &EvalError{Msg: fmt.Sprintf(format, a...)} }

// wrapErr is an EvalError carrying err as its cause.
func wrapErr(err error) error { return &EvalError{Msg: err.Error(), Cause: err} }

// Eval evaluates the program.
func (p *Program) Eval(env *Env) (any, error) {
	if env == nil {
		env = &Env{}
	}
	e := &evaluator{env: env}
	v, err := e.eval(p.Root, nil)
	if err != nil {
		return nil, fmt.Errorf("%w in `%s`", err, p.Src)
	}
	return Unwrap(v), nil
}

// Unwrap turns links into their names so results are plain values.
func Unwrap(v any) any {
	if l, ok := v.(*Link); ok {
		return l.Name
	}
	return v
}

type frame struct {
	name string
	val  any
	up   *frame
}

type evaluator struct {
	env   *Env
	steps int64
}

// step counts n units of work against the budget and checks the context every 1024 units.
func (e *evaluator) step(n int64) error {
	c := &e.steps
	if e.env.Steps != nil {
		c = e.env.Steps
	}
	before := *c
	*c += n
	if e.env.MaxSteps > 0 && *c > e.env.MaxSteps {
		return wrapErr(ErrBudget)
	}
	if e.env.Ctx != nil && (*c>>10) != (before>>10) {
		if err := e.env.Ctx.Err(); err != nil {
			return wrapErr(err)
		}
	}
	return nil
}

// charge counts the size of a value a node yielded and refuses one past MaxString or MaxItems (budgeted only).
func (e *evaluator) charge(v any) error {
	switch t := v.(type) {
	case string:
		if len(t) > MaxString {
			return wrapErr(ErrBudget)
		}
		return e.step(int64(len(t)) / 64)
	case []any:
		if len(t) > MaxItems {
			return wrapErr(ErrBudget)
		}
		return e.step(int64(len(t)))
	case map[string]any:
		if len(t) > MaxItems {
			return wrapErr(ErrBudget)
		}
		return e.step(int64(len(t)))
	}
	return nil
}

func (e *evaluator) lookup(name string, f *frame) (any, error) {
	for x := f; x != nil; x = x.up {
		if x.name == name {
			return x.val, nil
		}
	}
	if e.env.Vars != nil {
		if v, ok := e.env.Vars(name); ok {
			return v, nil
		}
	}
	return nil, errf("undeclared reference to '%s'", name)
}

func (e *evaluator) eval(x Expr, f *frame) (any, error) {
	if err := e.step(1); err != nil {
		return nil, err
	}
	v, err := e.eval0(x, f)
	if err == nil && e.env.MaxSteps > 0 {
		if err := e.charge(v); err != nil {
			return nil, err
		}
	}
	return v, err
}

func (e *evaluator) eval0(x Expr, f *frame) (any, error) {
	switch n := x.(type) {
	case *Lit:
		return n.V, nil
	case *Ident:
		return e.lookup(n.Name, f)
	case *Select:
		obj, err := e.eval(n.X, f)
		if err != nil {
			return nil, err
		}
		return selectField(obj, n.Field)
	case *Has:
		obj, err := e.eval(n.X, f)
		if err != nil {
			return nil, err
		}
		if l, ok := obj.(*Link); ok {
			rec, err := l.Record()
			if err != nil {
				return nil, err
			}
			obj = rec
		}
		m, ok := obj.(map[string]any)
		if !ok {
			return nil, errf("has() needs a map or record, got %s", typeName(obj))
		}
		v, ok := m[n.Field]
		return ok && v != nil, nil
	case *Index:
		obj, err := e.eval(n.X, f)
		if err != nil {
			return nil, err
		}
		idx, err := e.eval(n.I, f)
		if err != nil {
			return nil, err
		}
		if err := e.printable(idx); err != nil {
			return nil, err
		}
		return index(obj, idx)
	case *List:
		out := make([]any, len(n.Elems))
		for i, el := range n.Elems {
			v, err := e.eval(el, f)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case *MapLit:
		out := make(map[string]any, len(n.Keys))
		for i := range n.Keys {
			k, err := e.eval(n.Keys[i], f)
			if err != nil {
				return nil, err
			}
			v, err := e.eval(n.Vals[i], f)
			if err != nil {
				return nil, err
			}
			if err := e.printable(k); err != nil {
				return nil, err
			}
			out[fmt.Sprint(Unwrap(k))] = v
		}
		return out, nil
	case *Unary:
		v, err := e.eval(n.X, f)
		if err != nil {
			return nil, err
		}
		switch n.Op {
		case "!":
			b, ok := v.(bool)
			if !ok {
				return nil, errf("no such overload: !%s", typeName(v))
			}
			return !b, nil
		case "-":
			switch y := v.(type) {
			case int64:
				return -y, nil
			case float64:
				return -y, nil
			case Duration:
				return Duration{-y.D}, nil
			case money.Decimal:
				return y.Neg(), nil
			}
			return nil, errf("no such overload: -%s", typeName(v))
		}
	case *Binary:
		switch n.Op {
		case "&&", "||":
			return e.logic(n, f)
		}
		l, err := e.eval(n.L, f)
		if err != nil {
			return nil, err
		}
		r, err := e.eval(n.R, f)
		if err != nil {
			return nil, err
		}
		if n.Op == "in" {
			if err := e.printable(l); err != nil { // a map's key
				return nil, err
			}
		}
		return binary(n.Op, l, r)
	case *Cond:
		c, err := e.eval(n.C, f)
		if err != nil {
			return nil, err
		}
		b, ok := c.(bool)
		if !ok {
			return nil, errf("condition must be bool, got %s", typeName(c))
		}
		if b {
			return e.eval(n.T, f)
		}
		return e.eval(n.F, f)
	case *Comp:
		return e.comp(n, f)
	case *Call:
		return e.call(n, f)
	}
	return nil, errf("unsupported expression")
}

func (e *evaluator) logic(n *Binary, f *frame) (any, error) {
	l, lerr := e.eval(n.L, f)
	lb, lok := l.(bool)
	if lerr == nil && !lok {
		lerr = errf("no such overload: %s %s ...", typeName(l), n.Op)
	}
	short := n.Op == "||"
	if lerr == nil && lb == short {
		return short, nil
	}
	r, rerr := e.eval(n.R, f)
	rb, rok := r.(bool)
	if rerr == nil && !rok {
		rerr = errf("no such overload: ... %s %s", n.Op, typeName(r))
	}
	if rerr == nil && rb == short {
		return short, nil
	}
	if lerr != nil {
		return nil, lerr
	}
	if rerr != nil {
		return nil, rerr
	}
	return !short, nil
}

func (e *evaluator) comp(n *Comp, f *frame) (any, error) {
	rv, err := e.eval(n.Range, f)
	if err != nil {
		return nil, err
	}
	var items []any
	switch r := rv.(type) {
	case []any:
		items = r
	case map[string]any:
		keys := make([]string, 0, len(r))
		for k := range r {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			items = append(items, k)
		}
	case nil:
		items = nil
	default:
		return nil, errf("%s() needs a list or map, got %s", n.Kind, typeName(rv))
	}
	switch n.Kind {
	case "map", "filter":
		out := []any{}
		for _, it := range items {
			fr := &frame{n.Var, it, f}
			if n.Filter != nil {
				ok, err := e.eval(n.Filter, fr)
				if err != nil {
					return nil, err
				}
				if b, _ := ok.(bool); !b {
					continue
				}
			}
			if n.Kind == "filter" {
				out = append(out, it)
				continue
			}
			v, err := e.eval(n.Body, fr)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case "all", "exists", "exists_one":
		count := 0
		var firstErr error
		for _, it := range items {
			v, err := e.eval(n.Body, &frame{n.Var, it, f})
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			b, ok := v.(bool)
			if !ok {
				return nil, errf("%s() predicate must be bool", n.Kind)
			}
			if n.Kind == "all" && !b {
				return false, nil
			}
			if n.Kind == "exists" && b {
				return true, nil
			}
			if b {
				count++
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
		switch n.Kind {
		case "all":
			return true, nil
		case "exists":
			return false, nil
		}
		return count == 1, nil
	}
	return nil, errf("unknown macro %s", n.Kind)
}

func selectField(obj any, field string) (any, error) {
	switch o := obj.(type) {
	case *Link:
		rec, err := o.Record()
		if err != nil {
			return nil, err
		}
		return selectField(rec, field)
	case map[string]any:
		v, ok := o[field]
		if !ok {
			return nil, errf("no such key: %s", field)
		}
		return v, nil
	case nil:
		return nil, errf("cannot read '%s' of null", field)
	case string:
		if o == "" {
			// an empty link: every field of the missing record is empty
			return "", nil
		}
	}
	return nil, errf("cannot read '%s' of %s", field, typeName(obj))
}

func index(obj, idx any) (any, error) {
	if l, ok := obj.(*Link); ok {
		rec, err := l.Record()
		if err != nil {
			return nil, err
		}
		obj = rec
	}
	switch o := obj.(type) {
	case []any:
		i, ok := toInt(idx)
		if !ok {
			return nil, errf("list index must be int, got %s", typeName(idx))
		}
		if i < 0 || int(i) >= len(o) {
			return nil, errf("index %d out of range", i)
		}
		return o[i], nil
	case map[string]any:
		v, ok := o[fmt.Sprint(Unwrap(idx))]
		if !ok {
			return nil, errf("no such key: %v", idx)
		}
		return v, nil
	}
	return nil, errf("cannot index %s", typeName(obj))
}

// inIntRange: f truncated fits int64. -2^63 is exact as a double; 2^63 is the first double past MaxInt64. NaN
// fails both comparisons, ±Inf one of them.
func inIntRange(f float64) bool {
	return f >= -9223372036854775808.0 && f < 9223372036854775808.0
}

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
	case float64:
		if x == math.Trunc(x) && inIntRange(x) {
			return int64(x), true
		}
	case int:
		return int64(x), true
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		return x, true
	case int:
		return float64(x), true
	}
	return 0, false
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case int64, int:
		return "int"
	case uint64:
		return "uint"
	case float64:
		return "double"
	case string:
		return "string"
	case []any:
		return "list"
	case map[string]any:
		return "map"
	case money.Decimal:
		return "decimal"
	case Duration:
		return "duration"
	case time.Time:
		return "timestamp"
	case *Link:
		return "link"
	}
	return reflect.TypeOf(v).String()
}

// parseInstant reads an RFC 3339 datetime (fraction optional), a datetime without zone (UTC), or an ISO date
// (midnight UTC).
func parseInstant(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errf("not a datetime")
}

// IsDate reports whether s is an ISO date (YYYY-MM-DD).
func IsDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// AddDays adds n days to an ISO date.
func AddDays(iso string, n int) string {
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return iso
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

func addDuration(s string, d time.Duration, sign int) (string, bool) {
	if IsDate(s) {
		days := int(d / (24 * time.Hour))
		return AddDays(s, sign*days), true
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.Add(time.Duration(sign) * d).Format(time.RFC3339), true
	}
	return "", false
}

// Equal implements CEL heterogeneous equality (numbers compare across types; a link equals its name).
func Equal(l, r any) bool {
	if ll, ok := l.(*Link); ok {
		if rl, ok := r.(*Link); ok {
			return ll.Model == rl.Model && ll.Name == rl.Name
		}
		l = ll.Name
	}
	if rl, ok := r.(*Link); ok {
		r = rl.Name
	}
	if a, b, ok := decimalPair(l, r); ok {
		return a.Cmp(b) == 0
	}
	if _, ok := l.(money.Decimal); ok {
		return false
	}
	if lf, ok := toFloat(l); ok {
		if rf, ok := toFloat(r); ok {
			return lf == rf
		}
		return false
	}
	switch a := l.(type) {
	case []any:
		b, ok := r.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !Equal(a[i], b[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		b, ok := r.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for k, v := range a {
			w, ok := b[k]
			if !ok || !Equal(v, w) {
				return false
			}
		}
		return true
	case time.Time:
		b, ok := r.(time.Time)
		return ok && a.Equal(b)
	}
	return l == r
}

// equalOrEmpty is ==: a comparison with null also matches an empty string, since a record stores an empty field as
// either (the list's `field == null` finds the same rows as the aggregate's "(kosong)" group, contract 0018).
func equalOrEmpty(l, r any) bool {
	if l == nil || r == nil {
		return (l == nil || l == "") && (r == nil || r == "")
	}
	return Equal(l, r)
}

func binary(op string, l, r any) (any, error) {
	switch op {
	case "==":
		return equalOrEmpty(l, r), nil
	case "!=":
		return !equalOrEmpty(l, r), nil
	case "in":
		switch c := r.(type) {
		case []any:
			for _, x := range c {
				if Equal(l, x) {
					return true, nil
				}
			}
			return false, nil
		case map[string]any:
			_, ok := c[fmt.Sprint(Unwrap(l))]
			return ok, nil
		}
		return nil, errf("no such overload: %s in %s", typeName(l), typeName(r))
	case "<", "<=", ">", ">=":
		c, err := compare(Unwrap(l), Unwrap(r))
		if err != nil {
			return nil, err
		}
		switch op {
		case "<":
			return c < 0, nil
		case "<=":
			return c <= 0, nil
		case ">":
			return c > 0, nil
		}
		return c >= 0, nil
	}
	l, r = Unwrap(l), Unwrap(r)
	// date/timestamp arithmetic
	if d, ok := r.(Duration); ok {
		switch a := l.(type) {
		case string:
			if op == "+" || op == "-" {
				sign := 1
				if op == "-" {
					sign = -1
				}
				if s, ok := addDuration(a, d.D, sign); ok {
					return s, nil
				}
			}
		case Duration:
			switch op {
			case "+":
				return Duration{a.D + d.D}, nil
			case "-":
				return Duration{a.D - d.D}, nil
			}
		case time.Time:
			switch op {
			case "+":
				return a.Add(d.D), nil
			case "-":
				return a.Add(-d.D), nil
			}
		}
	}
	if op == "+" {
		if d, ok := l.(Duration); ok {
			if s, ok := r.(string); ok {
				if v, ok := addDuration(s, d.D, 1); ok {
					return v, nil
				}
			}
		}
		switch a := l.(type) {
		case string:
			if b, ok := r.(string); ok {
				return a + b, nil
			}
		case []any:
			if b, ok := r.([]any); ok {
				out := make([]any, 0, len(a)+len(b))
				return append(append(out, a...), b...), nil
			}
		}
	}
	if a, b, ok := decimalPair(l, r); ok {
		return decimalArith(op, a, b, l, r)
	}
	li, lInt := l.(int64)
	ri, rInt := r.(int64)
	if lInt && rInt {
		switch op {
		case "+":
			s := li + ri
			if (s > li) != (ri > 0) {
				return nil, errf("integer overflow")
			}
			return s, nil
		case "-":
			s := li - ri
			if (s < li) != (ri > 0) {
				return nil, errf("integer overflow")
			}
			return s, nil
		case "*":
			if li != 0 && (li*ri)/li != ri {
				return nil, errf("integer overflow")
			}
			return li * ri, nil
		case "/":
			if ri == 0 {
				return nil, errf("division by zero")
			}
			return li / ri, nil
		case "%":
			if ri == 0 {
				return nil, errf("modulus by zero")
			}
			return li % ri, nil
		}
	}
	lf, lok := toFloat(l)
	rf, rok := toFloat(r)
	if lok && rok {
		switch op {
		case "+":
			return lf + rf, nil
		case "-":
			return lf - rf, nil
		case "*":
			return lf * rf, nil
		case "/":
			return lf / rf, nil
		case "%":
			if rf == 0 {
				return nil, errf("modulus by zero")
			}
			return math.Mod(lf, rf), nil
		}
	}
	return nil, errf("no such overload: %s %s %s", typeName(l), op, typeName(r))
}

func compare(l, r any) (int, error) {
	if a, b, ok := decimalPair(l, r); ok {
		return a.Cmp(b), nil
	}
	if lf, ok := toFloat(l); ok {
		if rf, ok := toFloat(r); ok {
			switch {
			case lf < rf:
				return -1, nil
			case lf > rf:
				return 1, nil
			}
			return 0, nil
		}
	}
	switch a := l.(type) {
	case string:
		if b, ok := r.(string); ok {
			return strings.Compare(a, b), nil
		}
	case bool:
		if b, ok := r.(bool); ok {
			switch {
			case a == b:
				return 0, nil
			case !a:
				return -1, nil
			}
			return 1, nil
		}
	case Duration:
		if b, ok := r.(Duration); ok {
			return cmpInt(int64(a.D), int64(b.D)), nil
		}
	case time.Time:
		if b, ok := r.(time.Time); ok {
			return a.Compare(b), nil
		}
	}
	return 0, errf("no such overload: %s < %s", typeName(l), typeName(r))
}

// decimalPair returns the exact values of l and r when at least one is a
// money.Decimal and the other is a Decimal, int64, int or float64 (never a string).
func decimalPair(l, r any) (*big.Rat, *big.Rat, bool) {
	_, ld := l.(money.Decimal)
	_, rd := r.(money.Decimal)
	if !ld && !rd {
		return nil, nil, false
	}
	a, ok := decimalOperand(l)
	if !ok {
		return nil, nil, false
	}
	b, ok := decimalOperand(r)
	if !ok {
		return nil, nil, false
	}
	return a, b, true
}

func decimalOperand(v any) (*big.Rat, bool) {
	switch v.(type) {
	case money.Decimal, int64, int, float64:
		return money.Rat(v)
	}
	return nil, false
}

func decimalArith(op string, a, b *big.Rat, l, r any) (any, error) {
	z := new(big.Rat)
	switch op {
	case "+":
		z.Add(a, b)
	case "-":
		z.Sub(a, b)
	case "*":
		z.Mul(a, b)
	case "/":
		if b.Sign() == 0 {
			return nil, errf("division by zero")
		}
		z.Quo(a, b)
	default:
		return nil, errf("no such overload: %s %s %s", typeName(l), op, typeName(r))
	}
	d, err := money.FromRat(z)
	if err != nil {
		return nil, wrapErr(err)
	}
	return d, nil
}

// roundDouble rounds f to places decimals, half away from zero, using the shortest decimal form of f.
func roundDouble(f float64, places int) float64 {
	rat, ok := money.Rat(f)
	if !ok {
		return f
	}
	scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil))
	rat.Mul(rat, scale)
	neg := rat.Sign() < 0
	rat.Abs(rat)
	rat.Add(rat, big.NewRat(1, 2))
	n := new(big.Int).Quo(rat.Num(), rat.Denom())
	if neg {
		n.Neg(n)
	}
	out, _ := new(big.Rat).Quo(new(big.Rat).SetInt(n), scale).Float64()
	return out
}

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

var durRe = regexp.MustCompile(`^(-?)((?:\d+(?:\.\d+)?(?:d|h|m|s|ms|us|ns))+)$`)
var durPart = regexp.MustCompile(`(\d+(?:\.\d+)?)(d|h|ms|us|ns|m|s)`)

// ParseDuration parses '7d', '24h', '1h30m', '90s'.
func ParseDuration(s string) (time.Duration, error) {
	m := durRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, errf("invalid duration '%s' (use 7d, 24h, 30m, 90s)", s)
	}
	var total float64
	for _, p := range durPart.FindAllStringSubmatch(m[2], -1) {
		n, _ := strconv.ParseFloat(p[1], 64)
		unit := map[string]float64{"d": float64(24 * time.Hour), "h": float64(time.Hour), "m": float64(time.Minute), "s": float64(time.Second),
			"ms": float64(time.Millisecond), "us": float64(time.Microsecond), "ns": 1}[p[2]]
		total += n * unit
	}
	if m[1] == "-" {
		total = -total
	}
	return time.Duration(total), nil
}

// JSRound rounds half up like JavaScript's Math.round (the prototype's round()).
func JSRound(f float64) float64 { return math.Floor(f + 0.5) }

// methodSize refuses, before it is built, a text a method would make past MaxString (budgeted only): replace and
// join can return far more than their arguments, which charge (after the fact) would only see once allocated.
func (e *evaluator) methodSize(name string, t any, args []any) error {
	var n int
	switch name {
	case "replace":
		s, ok1 := t.(string)
		if !ok1 || len(args) != 2 {
			return nil
		}
		old, ok2 := Unwrap(args[0]).(string)
		nw, ok3 := Unwrap(args[1]).(string)
		if !ok2 || !ok3 || old == "" || len(nw) <= len(old) {
			return nil
		}
		k := strings.Count(s, old)
		if k > 0 && (len(nw)-len(old)) > (MaxString-len(s))/k {
			return wrapErr(ErrBudget)
		}
		n = len(s) + k*(len(nw)-len(old))
	case "has_any": // every pair compared: charged as steps, not as text (contract 0115 §4)
		l, ok1 := t.([]any)
		var xs []any
		if len(args) == 1 {
			xs, _ = args[0].([]any)
		}
		if !ok1 || len(l) == 0 || len(xs) == 0 {
			return nil
		}
		return e.step(int64(len(l)) * int64(len(xs)))
	case "join":
		l, ok := t.([]any)
		if !ok || len(args) > 1 {
			return nil
		}
		if len(args) == 1 {
			sep, _ := Unwrap(args[0]).(string)
			if len(l) > 1 && len(sep) > MaxString/(len(l)-1) {
				return wrapErr(ErrBudget)
			}
			n = len(sep) * max(len(l)-1, 0)
		}
		for _, x := range l {
			if n += textSize(x, MaxString-n); n > MaxString {
				return wrapErr(ErrBudget)
			}
		}
	default:
		return nil
	}
	if n > MaxString {
		return wrapErr(ErrBudget)
	}
	return nil
}

// printable refuses, in a budgeted evaluation, a list or map whose text (fmt.Sprint, as string() and map keys
// write it) would pass MaxString: its items were charged when built, but one list can hold the same long text many
// times.
func (e *evaluator) printable(vs ...any) error {
	if e.env.MaxSteps <= 0 {
		return nil
	}
	for _, v := range vs {
		switch Unwrap(v).(type) {
		case []any, map[string]any:
			if textSize(v, MaxString) > MaxString {
				return wrapErr(ErrBudget)
			}
		}
	}
	return nil
}

// textSize estimates the length of v written as text, stopping once it passes limit: a text's length, a fixed 24
// per other scalar, and a list's or map's items (keys too) plus 2 per item for brackets and separators.
func textSize(v any, limit int) int {
	switch t := Unwrap(v).(type) {
	case string:
		return len(t)
	case []any:
		n := 2
		for _, x := range t {
			if n += 2 + textSize(x, limit-n); n > limit {
				return n
			}
		}
		return n
	case map[string]any:
		n := 2
		for k, x := range t {
			if n += 2 + len(k) + textSize(x, limit-n); n > limit {
				return n
			}
		}
		return n
	}
	return 24
}

func (e *evaluator) call(n *Call, f *frame) (any, error) {
	args := make([]any, len(n.Args))
	for i, a := range n.Args {
		v, err := e.eval(a, f)
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	if n.Target != nil {
		t, err := e.eval(n.Target, f)
		if err != nil {
			return nil, err
		}
		t = Unwrap(t)
		if s, ok := t.(string); ok && n.Fn == "matches" && len(args) == 1 {
			if p, ok := Unwrap(args[0]).(string); ok {
				return e.matches(s, p)
			}
		}
		if e.env.MaxSteps > 0 {
			if err := e.methodSize(n.Fn, t, args); err != nil {
				return nil, err
			}
		}
		return method(n.Fn, t, args)
	}
	need := func(k int) error {
		if len(args) != k {
			return errf("%s() takes %d argument(s), got %d", n.Fn, k, len(args))
		}
		return nil
	}
	switch n.Fn {
	case "today":
		if e.env.Today != nil {
			return e.env.Today(), nil
		}
		return time.Now().Format("2006-01-02"), nil
	case "now":
		t := time.Now()
		if e.env.Now != nil {
			t = e.env.Now()
		}
		return t.Format(time.RFC3339), nil
	case "random_code":
		// random_code(n): n characters from the pairing-code alphabet (no 0/O, 1/I/L; contract 0006 §2) from crypto/rand,
		// for single-use coupon codes made by a flow (contract 0069 §3). Validators refuse it outside flows.
		if err := need(1); err != nil {
			return nil, err
		}
		n, ok := toFloat(Unwrap(args[0]))
		if !ok || n < 1 || n > 32 || n != math.Trunc(n) {
			return nil, errf("random_code() takes a length from 1 to 32, got %v", args[0])
		}
		return randomCode(int(n))
	case "clock":
		// clock(): the wall clock of now() in the site's timezone as "HH:MM" (contract 0069 §3), so a time window
		// such as a happy hour compares as text: clock() >= '14:00' && clock() < '16:00'.
		if err := need(0); err != nil {
			return nil, err
		}
		t := time.Now()
		if e.env.Now != nil {
			t = e.env.Now()
		}
		loc := e.env.Loc
		if loc == nil {
			loc = time.UTC
		}
		return t.In(loc).Format("15:04"), nil
	case "duration":
		if err := need(1); err != nil {
			return nil, err
		}
		switch a := Unwrap(args[0]).(type) {
		case string:
			if a == "" {
				return Duration{}, nil
			}
			d, err := ParseDuration(a)
			if err != nil {
				return nil, err
			}
			return Duration{d}, nil
		case Duration:
			return a, nil
		default:
			if days, ok := toFloat(a); ok {
				return Duration{time.Duration(days * float64(24*time.Hour))}, nil
			}
			if a == nil {
				return Duration{}, nil
			}
		}
		return nil, errf("duration() needs a number of days or text like '7d'")
	case "add_months":
		// add_months(date, n): the date (YYYY-MM-DD) n calendar months later, |n| <= 12000; a day past the end of the
		// target month becomes its last day (2026-01-31 + 1 = 2026-02-28), as Xendit's recurring anchor does. To
		// keep a billing anchor, always add to the anchor (add_months(start, k)), never to the previous result.
		if err := need(2); err != nil {
			return nil, err
		}
		if Unwrap(args[0]) == nil || Unwrap(args[0]) == "" {
			return "", nil
		}
		d, err := celDate(args[0])
		if err != nil {
			return nil, err
		}
		n, ok := toInt(Unwrap(args[1]))
		if !ok || n > maxMonths || n < -maxMonths {
			return nil, errf("add_months() needs a whole number of months between -%d and %d, got %v", maxMonths, maxMonths, Unwrap(args[1]))
		}
		return AddMonths(d, int(n)).Format("2006-01-02"), nil
	case "days_between":
		// days_between(a, b): whole calendar days from date a to date b (negative when b is earlier); 0 when either
		// is empty.
		if err := need(2); err != nil {
			return nil, err
		}
		if Unwrap(args[0]) == nil || Unwrap(args[0]) == "" || Unwrap(args[1]) == nil || Unwrap(args[1]) == "" {
			return int64(0), nil
		}
		a, err := celDate(args[0])
		if err != nil {
			return nil, err
		}
		b, err := celDate(args[1])
		if err != nil {
			return nil, err
		}
		return b.Unix()/86400 - a.Unix()/86400, nil // both midnight UTC: whole days, no duration saturation
	case "distance_m":
		// distance_m(a, b): metres between two positions ({lat, lng}, the geo field type, contract 0030 §4) on the
		// earth's mean radius (haversine). Without a position it is NoPositionM (1e9, farther than any two points on
		// earth): "unknown" counts as far, so `distance_m(p, site) <= r` fails and `> r` holds without a position.
		if err := need(2); err != nil {
			return nil, err
		}
		pa, oka, err := geoArg(args[0])
		if err != nil {
			return nil, err
		}
		pb, okb, err := geoArg(args[1])
		if err != nil {
			return nil, err
		}
		if !oka || !okb {
			return NoPositionM, nil
		}
		return Haversine(pa[0], pa[1], pb[0], pb[1]), nil
	case "epoch":
		// epoch(t): a datetime (RFC 3339, with or without seconds' fraction) or an ISO date (midnight UTC) as whole
		// Unix seconds; null for null or "". A poll cursor kept as a datetime becomes a vendor's since in seconds.
		if err := need(1); err != nil {
			return nil, err
		}
		switch a := Unwrap(args[0]).(type) {
		case nil:
			return nil, nil
		case time.Time:
			return a.Unix(), nil
		case string:
			if a == "" {
				return nil, nil
			}
			if t, err := parseInstant(a); err == nil {
				return t.Unix(), nil
			}
			return nil, errf("epoch() needs a datetime like '2026-11-11T08:00:00Z' or a date, got '%s'", a)
		}
		return nil, errf("epoch() needs a datetime, got %s", typeName(args[0]))
	case "timestamp":
		// timestamp(n): Unix seconds (a number or numeric text; fractions dropped) as an RFC 3339 UTC datetime;
		// null for null or "".
		if err := need(1); err != nil {
			return nil, err
		}
		a := Unwrap(args[0])
		if s, ok := a.(string); ok {
			if s == "" {
				return nil, nil
			}
			n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if err != nil {
				return nil, errf("timestamp() needs Unix seconds, got '%s'", s)
			}
			a = n
		}
		if a == nil {
			return nil, nil
		}
		f, ok := toFloat(a)
		if !ok || math.IsNaN(f) || math.Abs(f) > 253402300799 { // year 9999
			return nil, errf("timestamp() needs Unix seconds, got %v", a)
		}
		return time.Unix(int64(f), 0).UTC().Format(time.RFC3339), nil
	case "round":
		if len(args) < 1 || len(args) > 2 {
			return nil, errf("round() takes 1 or 2 arguments, got %d", len(args))
		}
		places := 0
		if len(args) == 2 {
			p, ok := args[1].(int64)
			if !ok || p < 0 || p > 4 {
				return nil, errf("round() places must be a whole number from 0 to 4")
			}
			places = int(p)
		}
		switch a := args[0].(type) {
		case money.Decimal:
			return a.Round(places), nil
		case int64:
			return a, nil
		case nil:
			return 0.0, nil
		}
		x, ok := toFloat(args[0])
		if !ok {
			return nil, errf("round() needs a number, got %s", typeName(args[0]))
		}
		if len(args) == 2 {
			return roundDouble(x, places), nil
		}
		return JSRound(x), nil
	case "size":
		if err := need(1); err != nil {
			return nil, err
		}
		return size(Unwrap(args[0]))
	case "sum":
		if err := need(1); err != nil {
			return nil, err
		}
		return sum(args[0])
	case "truncate":
		if len(args) < 1 || len(args) > 2 {
			return nil, errf("truncate() takes text and a length")
		}
		if err := e.printable(args[0]); err != nil {
			return nil, err
		}
		s := fmt.Sprint(Unwrap(args[0]))
		if args[0] == nil {
			s = ""
		}
		n := int64(80)
		if len(args) == 2 {
			if v, ok := toInt(args[1]); ok {
				n = v
			}
		}
		if n < 0 { // a length computed from a short text (size(s) - 3 on "") is empty text, never a panic
			n = 0
		}
		if int64(utf8.RuneCountInString(s)) > n {
			s = string([]rune(s)[:n])
		}
		return s, nil
	case "option":
		if err := need(2); err != nil {
			return nil, err
		}
		if e.env.Option == nil {
			return nil, nil
		}
		if err := e.printable(args...); err != nil {
			return nil, err
		}
		return e.env.Option(fmt.Sprint(args[0]), fmt.Sprint(args[1]))
	case "descendant_of", "ancestor_of":
		// descendant_of(x, root), ancestor_of(x, node): x is a link to a tree model or, on the tree model itself, a record
		// name (contract 0112 §4); strict, so a record is neither its own descendant nor its own ancestor
		if err := need(2); err != nil {
			return nil, err
		}
		other, ok := Unwrap(args[1]).(string)
		if !ok {
			return nil, errf("%s() takes a record name as its second argument, got %v", n.Fn, args[1])
		}
		model, name := "", ""
		switch x := args[0].(type) {
		case *Link:
			model, name = x.Model, x.Name
		case string:
			name = x
		case nil:
		case []any:
			// a multilink (contract 0115): true when one of the records it holds is a relative; its items are names of
			// the model the field links, which ListTarget gives for a field read by name
			if id, isIdent := n.Args[0].(*Ident); isIdent && e.env.ListTarget != nil {
				model = e.env.ListTarget(id.Name)
			}
			if other == "" || e.env.Tree == nil {
				return false, nil
			}
			for _, it := range x {
				im, in := model, ""
				switch y := it.(type) {
				case *Link:
					im, in = y.Model, y.Name
				case string:
					in = y
				default:
					return nil, errf("%s() takes a list of record names, got %v", n.Fn, it)
				}
				if in == "" {
					continue
				}
				hit, err := e.env.Tree(n.Fn == "descendant_of", im, in, other)
				if err != nil || hit {
					return hit, err
				}
			}
			return false, nil
		default:
			return nil, errf("%s() takes a link, a record name or a multilink, got %v", n.Fn, args[0])
		}
		if name == "" || other == "" || e.env.Tree == nil {
			return false, nil
		}
		return e.env.Tree(n.Fn == "descendant_of", model, name, other)
	case "app_installed":
		if err := need(1); err != nil {
			return nil, err
		}
		if e.env.Apps == nil {
			return false, nil
		}
		if err := e.printable(args[0]); err != nil {
			return nil, err
		}
		return e.env.Apps(fmt.Sprint(args[0])), nil
	case "int":
		if err := need(1); err != nil {
			return nil, err
		}
		switch a := Unwrap(args[0]).(type) {
		case string:
			v, err := strconv.ParseInt(a, 10, 64)
			if err != nil {
				return nil, errf("cannot convert '%s' to int", a)
			}
			return v, nil
		case float64:
			// CEL: a double outside int's range (or NaN, ±Inf) is an error, never a platform-dependent int64
			if !inIntRange(a) {
				return nil, errf("cannot convert %v to int: out of range", a)
			}
			return int64(a), nil
		case money.Decimal:
			r := a.Rat()
			q := new(big.Int).Quo(r.Num(), r.Denom()) // truncates toward zero, like int(double)
			if !q.IsInt64() {
				return nil, errf("cannot convert %s to int: out of range", a.String())
			}
			return q.Int64(), nil
		case int64:
			return a, nil
		case bool:
			if a {
				return int64(1), nil
			}
			return int64(0), nil
		}
		return nil, errf("cannot convert %s to int", typeName(args[0]))
	case "double":
		if err := need(1); err != nil {
			return nil, err
		}
		if a, ok := Unwrap(args[0]).(string); ok {
			v, err := strconv.ParseFloat(a, 64)
			if err != nil {
				return nil, errf("cannot convert '%s' to double", a)
			}
			return v, nil
		}
		if d, ok := Unwrap(args[0]).(money.Decimal); ok {
			v, _ := d.Rat().Float64()
			return v, nil
		}
		if v, ok := toFloat(args[0]); ok {
			return v, nil
		}
		return nil, errf("cannot convert %s to double", typeName(args[0]))
	case "string":
		if err := need(1); err != nil {
			return nil, err
		}
		switch a := Unwrap(args[0]).(type) {
		case nil:
			return "", nil
		case float64:
			return strconv.FormatFloat(a, 'f', -1, 64), nil
		case Duration:
			return a.D.String(), nil
		default:
			if err := e.printable(a); err != nil {
				return nil, err
			}
			return fmt.Sprint(a), nil
		}
	case "bool":
		if err := need(1); err != nil {
			return nil, err
		}
		switch a := Unwrap(args[0]).(type) {
		case bool:
			return a, nil
		case string:
			return strconv.ParseBool(a)
		}
		return nil, errf("cannot convert %s to bool", typeName(args[0]))
	case "max", "min":
		if len(args) == 1 {
			if l, ok := args[0].([]any); ok {
				args = l
			}
		}
		if len(args) == 0 {
			return nil, errf("%s() needs values", n.Fn)
		}
		best := args[0]
		for _, a := range args[1:] {
			c, err := compare(a, best)
			if err != nil {
				return nil, err
			}
			if (n.Fn == "max" && c > 0) || (n.Fn == "min" && c < 0) {
				best = a
			}
		}
		return best, nil
	}
	if out, ok, err := textFunc(n.Fn, args); ok {
		return out, err
	}
	if strings.HasPrefix(n.Fn, "edi_") {
		return e.ediCall(n.Fn, args)
	}
	return nil, errf("unknown function %s()", n.Fn)
}

func size(v any) (any, error) {
	switch a := v.(type) {
	case string:
		return int64(utf8.RuneCountInString(a)), nil
	case []any:
		return int64(len(a)), nil
	case map[string]any:
		return int64(len(a)), nil
	case nil:
		return int64(0), nil
	}
	return nil, errf("size() needs text, a list or a map, got %s", typeName(v))
}

func sum(v any) (any, error) {
	l, ok := v.([]any)
	if !ok {
		if v == nil {
			return int64(0), nil
		}
		return nil, errf("sum() needs a list, got %s", typeName(v))
	}
	for _, x := range l {
		if _, ok := x.(money.Decimal); ok {
			return sumDecimal(l)
		}
	}
	allInt := true
	var fi int64
	var ff float64
	for _, x := range l {
		switch y := x.(type) {
		case int64:
			fi += y
			ff += float64(y)
		case nil:
		default:
			f, ok := toFloat(y)
			if !ok {
				return nil, errf("sum() needs numbers, got %s", typeName(x))
			}
			allInt = false
			ff += f
		}
	}
	if allInt {
		return fi, nil
	}
	return ff, nil
}

func sumDecimal(l []any) (any, error) {
	total := new(big.Rat)
	for _, x := range l {
		if x == nil {
			continue
		}
		r, ok := decimalOperand(x)
		if !ok {
			return nil, errf("sum() needs numbers, got %s", typeName(x))
		}
		total.Add(total, r)
	}
	d, err := money.FromRat(total)
	if err != nil {
		return nil, wrapErr(err)
	}
	return d, nil
}

// join concatenates a list's items with an optional separator (the CEL strings extension's list.join): text items
// as they are, others as Format writes them; null joins as an empty list.
func join(t any, args []any) (any, error) {
	sep := ""
	if len(args) > 1 {
		return nil, errf("join() takes at most one separator")
	}
	if len(args) == 1 {
		s, ok := Unwrap(args[0]).(string)
		if !ok {
			return nil, errf("join() needs a text separator")
		}
		sep = s
	}
	if t == nil {
		return "", nil
	}
	l, ok := t.([]any)
	if !ok {
		return nil, errf("join() needs a list, got %s", typeName(t))
	}
	parts := make([]string, len(l))
	for i, x := range l {
		parts[i] = Format(x)
	}
	return strings.Join(parts, sep), nil
}

// listHas is list.has(x) (x is an item of the list) and list.has_any(xs) (one item of xs is): the filters of a multilink
// field (contract 0115 §4), on any list. A null list or a null xs holds nothing.
func listHas(name string, t any, args []any) (any, error) {
	if len(args) != 1 {
		return nil, errf("%s() takes one argument", name)
	}
	if t == nil {
		return false, nil
	}
	l, ok := t.([]any)
	if !ok {
		return nil, errf("%s() needs a list, got %s", name, typeName(t))
	}
	in := func(x any) bool {
		for _, y := range l {
			if Equal(Unwrap(y), Unwrap(x)) {
				return true
			}
		}
		return false
	}
	if name == "has" {
		return in(args[0]), nil
	}
	if args[0] == nil {
		return false, nil
	}
	xs, ok := args[0].([]any)
	if !ok {
		return nil, errf("has_any() needs a list of values, got %s", typeName(args[0]))
	}
	for _, x := range xs {
		if in(x) {
			return true, nil
		}
	}
	return false, nil
}

func method(name string, t any, args []any) (any, error) {
	switch name {
	case "size":
		return size(t)
	case "sum":
		return sum(t)
	case "join":
		return join(t, args)
	case "has", "has_any":
		return listHas(name, t, args)
	}
	s, isStr := t.(string)
	if isStr {
		if out, ok, err := textMethod(name, s, args); ok {
			return out, err
		}
	}
	if isStr && len(args) == 1 {
		a, ok := Unwrap(args[0]).(string)
		if !ok {
			return nil, errf("%s() needs text", name)
		}
		switch name {
		case "contains":
			return strings.Contains(s, a), nil
		case "startsWith":
			return strings.HasPrefix(s, a), nil
		case "endsWith":
			return strings.HasSuffix(s, a), nil
		case "matches":
			re, err := regexp.Compile(a)
			if err != nil {
				return nil, errf("invalid regex: %v", err)
			}
			return re.MatchString(s), nil
		case "emvcoTag":
			return emvcoTag(s, a)
		}
	}
	if isStr && len(args) == 2 && name == "replace" {
		old, ok1 := Unwrap(args[0]).(string)
		nw, ok2 := Unwrap(args[1]).(string)
		if !ok1 || !ok2 {
			return nil, errf("replace() needs two texts")
		}
		if old == "" {
			return nil, errf("replace() needs a non-empty text to replace")
		}
		return strings.ReplaceAll(s, old, nw), nil
	}
	if isStr && len(args) == 0 {
		switch name {
		case "lowerAscii":
			return strings.ToLower(s), nil
		case "upperAscii":
			return strings.ToUpper(s), nil
		case "trim":
			return strings.TrimSpace(s), nil
		case "emvcoValid":
			return emvcoValid(s), nil
		}
	}
	if l, ok := t.([]any); ok && name == "contains" && len(args) == 1 {
		for _, x := range l {
			if Equal(x, args[0]) {
				return true, nil
			}
		}
		return false, nil
	}
	return nil, errf("no such method %s() on %s", name, typeName(t))
}

// Truthy reports whether a rule/filter result counts as true.
func Truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case nil:
		return false
	case string:
		return x != ""
	case money.Decimal:
		return !x.IsZero()
	}
	if f, ok := toFloat(v); ok {
		return f != 0
	}
	return true
}

// celDate reads a calendar date written exactly YYYY-MM-DD (date fields). A datetime is refused: its date depends on
// the time zone (the store keeps datetimes in UTC), so add_months and days_between take dates only (contract 0031).
func celDate(v any) (time.Time, error) {
	s, ok := Unwrap(v).(string)
	if !ok {
		return time.Time{}, errf("needs a date like '2026-11-08', got %s", typeName(v))
	}
	d, err := time.Parse("2006-01-02", s)
	if err != nil || len(s) != 10 {
		return time.Time{}, errf("needs a date like '2026-11-08' (a date field, not a datetime), got '%s'", s)
	}
	return d, nil
}

// maxMonths bounds add_months (a thousand years either way), so the arithmetic never overflows.
const maxMonths = 12000

// AddMonths is d plus n calendar months, the day clamped to the last day of the target month.
func AddMonths(d time.Time, n int) time.Time {
	y, m, day := d.Date()
	first := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC).AddDate(0, n, 0)
	last := first.AddDate(0, 1, -1).Day()
	if day > last {
		day = last
	}
	return time.Date(first.Year(), first.Month(), day, 0, 0, 0, 0, time.UTC)
}

// codeAlphabet is the pairing-code alphabet (auth.PairingAlphabet, contract 0006 §2): no 0/O, 1/I/L.
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// randomCode draws n characters of codeAlphabet uniformly (rejection sampling over crypto/rand bytes).
func randomCode(n int) (any, error) {
	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	limit := byte(256 - 256%len(codeAlphabet))
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return nil, errf("random_code(): %v", err)
		}
		for _, b := range buf {
			if b < limit && len(out) < n {
				out = append(out, codeAlphabet[int(b)%len(codeAlphabet)])
			}
		}
	}
	return string(out), nil
}
