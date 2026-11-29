package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Saved views (contract 0102): a person's or a team's list settings for one model, kept as org data. A view holds no
// access of its creator: applying it is the list request its viewer could send themselves (§4).

// Limits of contract 0102 §3.
const (
	ViewMaxPerOwner  = 50   // views per person and model, shared ones counted for their creator
	ViewMaxShared    = 200  // shared views per model
	ViewMaxName      = 80   // characters
	ViewMaxFilter    = 4096 // characters of CEL
	ViewMaxRows      = 20   // filter rows
	ViewMaxInValues  = 100  // values of an in / not_in row
	ViewMaxColumns   = 50
	ViewMaxPageSize  = 200
	viewEveryoneRole = "*"
)

// ViewTypes are the list view types a view may open (web/app/list.js VIEWS).
var ViewTypes = []string{"list", "kanban", "group", "report"}

// viewManagerRoles may share views and set role defaults (§5): the roles that already run the team and devices.
var viewManagerRoles = []string{"owner", "head_office"}

// viewOps are the operators of a filter row.
var viewOps = map[string]string{"in": "in", "not_in": "in", "eq": "==", "ne": "!=", "gt": ">", "gte": ">=", "lt": "<", "lte": "<=", "contains": "contains"}

// viewKernelNames are names a view's filter may read that are not fields (CEL lookup and globals).
var viewKernelNames = map[string]bool{"name": true, "created_by": true, "created_at": true, "modified_at": true, "amended_from": true,
	"docstatus": true, "status": true, "user": true, "device": true, "org": true, "tax": true}

// FilterRow is one structured filter clause of a view (the web app's quick filters).
type FilterRow struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value,omitempty"`
}

// ViewInput is the body of a create (every key optional but name) or an update (only the keys sent change).
type ViewInput struct {
	Name       *string      `json:"name"`
	ViewType   *string      `json:"view_type"`
	Filter     *string      `json:"filter"`
	FilterRows *[]FilterRow `json:"filter_rows"`
	Columns    *[]string    `json:"columns"`
	Sort       *string      `json:"sort"`
	GroupBy    *string      `json:"group_by"`
	Board      *string      `json:"board"`
	PageSize   *int         `json:"page_size"`
	SharedWith *[]string    `json:"shared_with"`
}

// ViewProblem is something of a view that does not work for its viewer (§4.2, §4.3).
type ViewProblem struct {
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

// ViewOut is a view as one viewer sees it: hidden and missing columns, sort and group removed, and what of it works.
type ViewOut struct {
	ID         string        `json:"id"`
	Model      string        `json:"model"`
	Owner      string        `json:"owner"`
	Name       string        `json:"name"`
	ViewType   string        `json:"view_type"`
	Filter     string        `json:"filter"`
	FilterRows []FilterRow   `json:"filter_rows"`
	Columns    []string      `json:"columns"`
	Sort       string        `json:"sort"`
	GroupBy    string        `json:"group_by"`
	Board      string        `json:"board"`
	PageSize   int           `json:"page_size"`
	SharedWith []string      `json:"shared_with"`
	Mine       bool          `json:"mine"`
	CanEdit    bool          `json:"can_edit"`
	Usable     bool          `json:"usable"`
	Problems   []ViewProblem `json:"problems"`
	DefaultFor []string      `json:"default_for"`
	CreatedAt  any           `json:"created_at"`
	UpdatedAt  any           `json:"updated_at"`
	Warnings   []Issue       `json:"warnings,omitempty"`
	// effective is the filter the view applies (rows and filter), set only when the view is usable
	effective string
	hidden    bool // the filter reads a field hidden from the viewer
}

// ViewList is GET /views/{model}.
type ViewList struct {
	Data     []ViewOut `json:"data"`
	Default  *string   `json:"default"`
	CanShare bool      `json:"can_share"`
}

const msgViewHidden = "Tampilan ini menyaring kolom yang tidak bisa kamu lihat, jadi tidak bisa kamu pakai."

var errViewNotFound = &StatusError{Status: 404, Code: "view_not_found", Msg: "Tampilan tidak ditemukan."}

// IsViewManager reports whether a may share views and set role defaults (§5).
func IsViewManager(a Actor) bool {
	for _, r := range viewManagerRoles {
		if hasRole(a, r) {
			return true
		}
	}
	return false
}

// viewsModel returns the model whose views a may read: anyone who may read its records.
func (e *Engine) viewsModel(a Actor, model string) (*meta.Model, error) {
	m, err := e.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsChild {
		return nil, badRequest(m.Name + " rows are read through their parent document")
	}
	if !e.decide(a, m, "read").maybe() {
		return nil, e.Deny(m.Name, "read")
	}
	return m, nil
}

// viewVisible reports whether a sees v: their own, or shared with one of their roles or everyone; a view manager
// sees every shared view.
func viewVisible(a Actor, v store.View) bool {
	if v.Owner == a.ID {
		return true
	}
	if len(v.SharedWith) == 0 {
		return false
	}
	if IsViewManager(a) {
		return true
	}
	for _, r := range v.SharedWith {
		if r == viewEveryoneRole || hasRole(a, r) {
			return true
		}
	}
	return false
}

func sharedWithRole(v store.View, role string) bool {
	for _, r := range v.SharedWith {
		if r == viewEveryoneRole || r == role {
			return true
		}
	}
	return false
}

// ListViews answers GET /views/{model}: the views a sees, their own first, and the default their roles give them.
func (e *Engine) ListViews(ctx context.Context, a Actor, model string) (*ViewList, error) {
	m, err := e.viewsModel(a, model)
	if err != nil {
		return nil, err
	}
	rows, err := store.ListViews(ctx, e.DB, a.Org, m.Name, a.ID)
	if err != nil {
		return nil, err
	}
	defaults, err := store.ViewDefaults(ctx, e.DB, a.Org, m.Name)
	if err != nil {
		return nil, err
	}
	out := &ViewList{Data: []ViewOut{}, CanShare: IsViewManager(a)}
	for _, v := range rows {
		if viewVisible(a, v) {
			out.Data = append(out.Data, e.resolveView(a, m, v, defaults))
		}
	}
	sort.SliceStable(out.Data, func(i, j int) bool { return out.Data[i].Mine && !out.Data[j].Mine })
	for _, r := range a.Roles {
		id := defaults[r]
		for i := range out.Data {
			if out.Data[i].ID == id && out.Data[i].Usable {
				out.Default = &out.Data[i].ID
				break
			}
		}
		if out.Default != nil {
			break
		}
	}
	return out, nil
}

// GetView returns one view as a sees it, or 404 view_not_found.
func (e *Engine) GetView(ctx context.Context, a Actor, model, id string) (*ViewOut, error) {
	m, v, err := e.visibleView(ctx, a, model, id)
	if err != nil {
		return nil, err
	}
	defaults, err := store.ViewDefaults(ctx, e.DB, a.Org, m.Name)
	if err != nil {
		return nil, err
	}
	out := e.resolveView(a, m, v, defaults)
	return &out, nil
}

func (e *Engine) visibleView(ctx context.Context, a Actor, model, id string) (*meta.Model, store.View, error) {
	m, err := e.viewsModel(a, model)
	if err != nil {
		return nil, store.View{}, err
	}
	v, err := store.GetView(ctx, e.DB, a.Org, m.Name, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !viewVisible(a, v) {
		return nil, store.View{}, errViewNotFound
	}
	return m, v, err
}

// ApplyView narrows opts by view id as a sees it (§4.1, §6): the view's filter and-ed with opts.Filter, its sort when
// opts has none and its page size when limitSet is false. A view whose filter reads a field hidden from a is 403
// field_hidden; one whose filter reads a field that is gone is 409 view_stale.
func (e *Engine) ApplyView(ctx context.Context, a Actor, model, id string, opts ListOpts, limitSet bool) (ListOpts, *ViewOut, error) {
	out, err := e.GetView(ctx, a, model, id)
	if err != nil {
		return opts, nil, err
	}
	if !out.Usable {
		if out.hidden {
			return opts, out, &StatusError{Status: 403, Code: "field_hidden", Msg: msgViewHidden}
		}
		var msgs []string
		for _, p := range out.Problems {
			msgs = append(msgs, p.Message)
		}
		return opts, out, &StatusError{Status: 409, Code: "view_stale", Msg: strings.Join(msgs, " ")}
	}
	opts.Filter = andCEL(out.effective, opts.Filter)
	if opts.Sort == "" {
		opts.Sort = out.Sort
	}
	if !limitSet && out.PageSize > 0 {
		opts.Limit = out.PageSize
	}
	return opts, out, nil
}

func andCEL(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return "(" + a + ") && (" + b + ")"
}

// CreateView saves a new view owned by a.
func (e *Engine) CreateView(ctx context.Context, a Actor, model string, in ViewInput) (*ViewOut, error) {
	m, err := e.viewsModel(a, model)
	if err != nil {
		return nil, err
	}
	if a.ID == "" {
		return nil, &StatusError{Status: 403, Code: "view_forbidden", Msg: "Tampilan hanya bisa disimpan oleh anggota yang masuk."}
	}
	v := store.View{ID: store.NewViewID(), Model: m.Name, Owner: a.ID, ViewType: "list", FilterRows: json.RawMessage("[]")}
	if in.Name == nil {
		in.Name = new(string)
	}
	if err := applyViewInput(&v, in); err != nil {
		return nil, err
	}
	if len(v.SharedWith) > 0 && !IsViewManager(a) {
		return nil, errViewShare
	}
	warnings, err := e.checkView(a, m, &v)
	if err != nil {
		return nil, err
	}
	own, shared, err := store.CountViews(ctx, e.DB, a.Org, m.Name, a.ID)
	if err != nil {
		return nil, err
	}
	if own >= ViewMaxPerOwner {
		return nil, &StatusError{Status: 409, Code: "view_limit", Msg: fmt.Sprintf("Kamu sudah punya %d tampilan untuk daftar ini. Hapus yang tidak dipakai dulu.", ViewMaxPerOwner)}
	}
	if len(v.SharedWith) > 0 && shared >= ViewMaxShared {
		return nil, &StatusError{Status: 409, Code: "view_limit", Msg: fmt.Sprintf("Sudah ada %d tampilan tim untuk daftar ini. Hapus yang tidak dipakai dulu.", ViewMaxShared)}
	}
	if err := store.InsertView(ctx, e.DB, a.Org, v, e.Now()); err != nil {
		return nil, viewStoreErr(err)
	}
	if len(v.SharedWith) > 0 {
		e.auditView(ctx, a, "view.shared", v)
	}
	return e.viewAnswer(ctx, a, m, v.ID, warnings)
}

// UpdateView changes the keys in sent; a personal view by its owner, a shared one by a view manager (§5).
func (e *Engine) UpdateView(ctx context.Context, a Actor, model, id string, in ViewInput) (*ViewOut, error) {
	m, v, err := e.visibleView(ctx, a, model, id)
	if err != nil {
		return nil, err
	}
	if !canEditView(a, v) {
		return nil, errViewEdit
	}
	wasShared := len(v.SharedWith) > 0
	if err := applyViewInput(&v, in); err != nil {
		return nil, err
	}
	nowShared := len(v.SharedWith) > 0
	if (wasShared || nowShared) && !IsViewManager(a) {
		return nil, errViewShare
	}
	if wasShared && !nowShared {
		v.Owner = a.ID // an unshared view becomes the personal view of whoever unshared it (§5)
	}
	warnings, err := e.checkView(a, m, &v)
	if err != nil {
		return nil, err
	}
	if nowShared && !wasShared {
		_, shared, err := store.CountViews(ctx, e.DB, a.Org, m.Name, a.ID)
		if err != nil {
			return nil, err
		}
		if shared >= ViewMaxShared {
			return nil, &StatusError{Status: 409, Code: "view_limit", Msg: fmt.Sprintf("Sudah ada %d tampilan tim untuk daftar ini. Hapus yang tidak dipakai dulu.", ViewMaxShared)}
		}
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := store.UpdateView(ctx, tx, a.Org, v, e.Now()); err != nil {
		return nil, viewStoreErr(err)
	}
	if err := store.DropViewDefaultsExcept(ctx, tx, a.Org, m.Name, v.ID, v.SharedWith); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if wasShared || nowShared {
		e.auditView(ctx, a, map[bool]string{true: "view.updated", false: "view.shared"}[wasShared], v)
	}
	return e.viewAnswer(ctx, a, m, v.ID, warnings)
}

// DeleteView removes a view and its role defaults.
func (e *Engine) DeleteView(ctx context.Context, a Actor, model, id string) error {
	m, v, err := e.visibleView(ctx, a, model, id)
	if err != nil {
		return err
	}
	if !canEditView(a, v) {
		return errViewEdit
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.DeleteView(ctx, tx, a.Org, m.Name, v.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errViewNotFound
		}
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if len(v.SharedWith) > 0 {
		e.auditView(ctx, a, "view.deleted", v)
	}
	return nil
}

// SetViewDefault makes view id the default of role for model (§6); a view manager only, and the view must be shared
// with that role or everyone.
func (e *Engine) SetViewDefault(ctx context.Context, a Actor, model, role, id string) error {
	if !IsViewManager(a) {
		return errViewDefault
	}
	m, err := e.viewsModel(a, model)
	if err != nil {
		return err
	}
	if !e.knownRoles()[role] {
		return &ValidationError{Errors: []Issue{{Field: "role", Code: "unknown_role", Message: "Peran " + role + " tidak dikenal."}}, Warnings: []Issue{}}
	}
	v, err := store.GetView(ctx, e.DB, a.Org, m.Name, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !viewVisible(a, v) {
		return errViewNotFound
	}
	if err != nil {
		return err
	}
	if !sharedWithRole(v, role) {
		return &ValidationError{Errors: []Issue{{Field: "view", Code: "not_shared_with_role", Message: "Bagikan tampilan ini ke peran " + role + " dulu sebelum menjadikannya bawaan."}}, Warnings: []Issue{}}
	}
	if err := store.SetViewDefault(ctx, e.DB, a.Org, m.Name, role, v.ID, a.ID, e.Now()); err != nil {
		return err
	}
	store.Audit(ctx, e.DB, a.Org, a.ID, "view.default_set", "view/"+v.ID, fmt.Sprintf("%s: default of %s is %q", m.Name, role, v.Name), map[string]any{"model": m.Name, "role": role})
	return nil
}

// ClearViewDefault removes role's default view of model; a view manager only.
func (e *Engine) ClearViewDefault(ctx context.Context, a Actor, model, role string) error {
	if !IsViewManager(a) {
		return errViewDefault
	}
	m, err := e.viewsModel(a, model)
	if err != nil {
		return err
	}
	had, err := store.ClearViewDefault(ctx, e.DB, a.Org, m.Name, role)
	if err != nil {
		return err
	}
	if had {
		store.Audit(ctx, e.DB, a.Org, a.ID, "view.default_cleared", "view/"+m.Name, m.Name+": default of "+role+" cleared", map[string]any{"model": m.Name, "role": role})
	}
	return nil
}

var (
	errViewShare   = &StatusError{Status: 403, Code: "view_share_forbidden", Msg: "Hanya pemilik usaha atau kantor pusat yang bisa membagikan atau mengubah tampilan tim."}
	errViewEdit    = &StatusError{Status: 403, Code: "view_forbidden", Msg: "Kamu tidak bisa mengubah tampilan ini."}
	errViewDefault = &StatusError{Status: 403, Code: "view_share_forbidden", Msg: "Hanya pemilik usaha atau kantor pusat yang bisa mengatur tampilan bawaan peran."}
)

func canEditView(a Actor, v store.View) bool {
	if len(v.SharedWith) > 0 {
		return IsViewManager(a)
	}
	return v.Owner == a.ID
}

func viewStoreErr(err error) error {
	switch {
	case errors.Is(err, store.ErrViewNameTaken):
		return &StatusError{Status: 409, Code: "view_name_taken", Msg: "Kamu sudah punya tampilan dengan nama ini untuk daftar ini."}
	case errors.Is(err, store.ErrNotFound):
		return errViewNotFound
	}
	return err
}

func (e *Engine) viewAnswer(ctx context.Context, a Actor, m *meta.Model, id string, warnings []Issue) (*ViewOut, error) {
	out, err := e.GetView(ctx, a, m.Name, id)
	if err != nil {
		return nil, err
	}
	out.Warnings = warnings
	return out, nil
}

func (e *Engine) auditView(ctx context.Context, a Actor, kind string, v store.View) {
	summary := fmt.Sprintf("%s: %q shared with %s", v.Model, v.Name, strings.Join(v.SharedWith, ", "))
	if len(v.SharedWith) == 0 {
		summary = fmt.Sprintf("%s: %q no longer shared", v.Model, v.Name)
	}
	store.Audit(ctx, e.DB, a.Org, a.ID, kind, "view/"+v.ID, summary, map[string]any{"model": v.Model, "shared_with": v.SharedWith})
}

// applyViewInput copies the keys sent in in onto v and checks their shape (lengths, sizes, kinds); field references
// are checked by checkView.
func applyViewInput(v *store.View, in ViewInput) error {
	var issues []Issue
	bad := func(field, code, msg string) { issues = append(issues, Issue{Field: field, Code: code, Message: msg}) }
	if in.Name != nil {
		v.Name = strings.TrimSpace(*in.Name)
		if n := utf8.RuneCountInString(v.Name); n == 0 || n > ViewMaxName {
			bad("name", "bad_value", fmt.Sprintf("Nama tampilan wajib diisi, paling panjang %d karakter.", ViewMaxName))
		}
	}
	if in.ViewType != nil {
		v.ViewType = *in.ViewType
		if !contains(ViewTypes, v.ViewType) {
			bad("view_type", "bad_value", "Jenis tampilan harus "+strings.Join(ViewTypes, ", ")+".")
		}
	}
	if in.Filter != nil {
		v.Filter = strings.TrimSpace(*in.Filter)
		if utf8.RuneCountInString(v.Filter) > ViewMaxFilter {
			bad("filter", "too_long", fmt.Sprintf("Filter paling panjang %d karakter.", ViewMaxFilter))
		}
	}
	if in.FilterRows != nil {
		rows := *in.FilterRows
		if rows == nil {
			rows = []FilterRow{}
		}
		if len(rows) > ViewMaxRows {
			bad("filter_rows", "too_many", fmt.Sprintf("Paling banyak %d baris filter.", ViewMaxRows))
		}
		b, _ := json.Marshal(rows)
		v.FilterRows = b
	}
	if in.Columns != nil {
		v.Columns = append([]string{}, (*in.Columns)...)
		if len(v.Columns) > ViewMaxColumns {
			bad("columns", "too_many", fmt.Sprintf("Paling banyak %d kolom.", ViewMaxColumns))
		}
	}
	if in.Sort != nil {
		v.Sort = strings.TrimSpace(*in.Sort)
	}
	if in.GroupBy != nil {
		v.GroupBy = strings.TrimSpace(*in.GroupBy)
	}
	if in.Board != nil {
		v.Board = strings.TrimSpace(*in.Board)
	}
	if in.PageSize != nil {
		v.PageSize = *in.PageSize
		if v.PageSize < 0 || v.PageSize > ViewMaxPageSize {
			bad("page_size", "bad_value", fmt.Sprintf("Jumlah baris per halaman 1 sampai %d.", ViewMaxPageSize))
		}
	}
	if in.SharedWith != nil {
		seen := map[string]bool{}
		v.SharedWith = []string{}
		for _, r := range *in.SharedWith {
			r = strings.TrimSpace(r)
			if r != "" && !seen[r] {
				seen[r] = true
				v.SharedWith = append(v.SharedWith, r)
			}
		}
		sort.Strings(v.SharedWith)
		if seen[viewEveryoneRole] {
			v.SharedWith = []string{viewEveryoneRole}
		}
	}
	if len(issues) > 0 {
		return &ValidationError{Errors: issues, Warnings: []Issue{}}
	}
	return nil
}

// decodeRows reads a view's stored filter rows (bad JSON reads as none).
func decodeRows(b json.RawMessage) []FilterRow {
	var rows []FilterRow
	if len(b) > 0 {
		json.Unmarshal(b, &rows)
	}
	if rows == nil {
		rows = []FilterRow{}
	}
	return rows
}

// field states of a view's reference for one viewer
const (
	refOK = iota
	refMissing
	refHidden
)

// columnState is the state of a column, sort or row field name for a: name, the derived status of a submittable
// model, docstatus (rows only) and every field that is not a table exist.
func (e *Engine) columnState(a Actor, m *meta.Model, name string, docstatus bool) int {
	switch {
	case name == "name", name == "status" && m.IsSubmittable, docstatus && name == "docstatus" && m.IsSubmittable:
		return refOK
	}
	f := m.Field(name)
	if f == nil || f.Type == "table" {
		return refMissing
	}
	if e.FieldHidden(a, m, f) {
		return refHidden
	}
	return refOK
}

// groupState checks a group-by field: the derived status, or a select, link or check field.
func (e *Engine) groupState(a Actor, m *meta.Model, name string) int {
	if name == "status" && m.IsSubmittable {
		return refOK
	}
	f := m.Field(name)
	if f == nil || f.Type != "select" && f.Type != "link" && f.Type != "check" {
		return refMissing
	}
	if e.FieldHidden(a, m, f) {
		return refHidden
	}
	return refOK
}

// boardState checks a board field: a select field.
func (e *Engine) boardState(a Actor, m *meta.Model, name string) int {
	f := m.Field(name)
	if f == nil || f.Type != "select" {
		return refMissing
	}
	if e.FieldHidden(a, m, f) {
		return refHidden
	}
	return refOK
}

// viewRef is a field a view's filter reads: model's field, found at path (customer.credit_limit, items.qty).
type viewRef struct {
	model *meta.Model // nil when the field's model is unknown (the name is gone)
	field string
	path  string
}

// viewBound maps the loop variables of the macros around an expression to the child model of the table they range
// over (nil when the range is not a table field).
type viewBound map[string]*meta.Model

// filterRefs returns the fields a filter expression reads, in the order found: top-level names that are fields of m,
// link.field on every hop, x.field on the loop variable of a macro over a table, index reads with a literal key,
// and option('field', …). A name that is neither a field nor a kernel name comes back too (its model has no such
// field: it is gone). An expression it cannot follow further (a value computed at run time) is still evaluated with
// fields hidden from the viewer read as zero (contract 0027), so a missed reference never shows a value.
func (e *Engine) filterRefs(m *meta.Model, src string) ([]viewRef, error) {
	p, err := cel.Compile(src)
	if err != nil {
		return nil, err
	}
	reg := e.Reg()
	var out []viewRef
	member := func(mm *meta.Model, name, path string) {
		if mm.Field(name) == nil && viewKernelNames[name] {
			return
		}
		out = append(out, viewRef{model: mm, field: name, path: path})
	}
	// field is the field an expression names and the model it belongs to: a top-level name, x.f on a link or a
	// table row variable, or x['f'] on one
	var field func(x cel.Expr, b viewBound) (*meta.Model, string, string)
	// recordOf is the model of a record-valued expression (a link, a row variable) and its path
	recordOf := func(x cel.Expr, b viewBound) (*meta.Model, string) {
		if id, ok := x.(*cel.Ident); ok {
			if cm, ok := b[id.Name]; ok {
				return cm, id.Name
			}
		}
		mm, name, path := field(x, b)
		if mm == nil {
			return nil, ""
		}
		if f := mm.Field(name); f != nil && f.Type == "link" {
			if tm := reg.Models[f.To]; tm != nil {
				return tm, path
			}
		}
		return nil, ""
	}
	field = func(x cel.Expr, b viewBound) (*meta.Model, string, string) {
		switch n := x.(type) {
		case *cel.Ident:
			if _, ok := b[n.Name]; ok {
				return nil, "", ""
			}
			return m, n.Name, n.Name
		case *cel.Select:
			if mm, path := recordOf(n.X, b); mm != nil {
				return mm, n.Field, path + "." + n.Field
			}
		case *cel.Has:
			if mm, path := recordOf(n.X, b); mm != nil {
				return mm, n.Field, path + "." + n.Field
			}
		case *cel.Index:
			if l, ok := n.I.(*cel.Lit); ok {
				if key, ok := l.V.(string); ok {
					if mm, path := recordOf(n.X, b); mm != nil {
						return mm, key, path + "." + key
					}
				}
			}
		}
		return nil, "", ""
	}
	// rowsOf is the child model of a table-valued expression
	rowsOf := func(x cel.Expr, b viewBound) *meta.Model {
		mm, name, _ := field(x, b)
		if mm == nil {
			return nil
		}
		if f := mm.Field(name); f != nil && f.Type == "table" {
			return reg.Models[f.Of]
		}
		return nil
	}
	var walk func(x cel.Expr, b viewBound)
	walk = func(x cel.Expr, b viewBound) {
		switch n := x.(type) {
		case *cel.Ident, *cel.Select, *cel.Has:
			if mm, name, path := field(x, b); mm != nil {
				member(mm, name, path)
			}
			switch n := x.(type) {
			case *cel.Select:
				walk(n.X, b)
			case *cel.Has:
				walk(n.X, b)
			}
		case *cel.Index:
			if mm, name, path := field(x, b); mm != nil {
				member(mm, name, path)
			}
			walk(n.X, b)
			walk(n.I, b)
		case *cel.List:
			for _, y := range n.Elems {
				walk(y, b)
			}
		case *cel.MapLit:
			for i := range n.Keys {
				walk(n.Keys[i], b)
				walk(n.Vals[i], b)
			}
		case *cel.Unary:
			walk(n.X, b)
		case *cel.Binary:
			walk(n.L, b)
			walk(n.R, b)
		case *cel.Cond:
			walk(n.C, b)
			walk(n.T, b)
			walk(n.F, b)
		case *cel.Call:
			if n.Fn == "option" && n.Target == nil && len(n.Args) > 0 {
				if l, ok := n.Args[0].(*cel.Lit); ok {
					if f, ok := l.V.(string); ok {
						member(m, f, f)
					}
				}
			}
			if n.Target != nil {
				walk(n.Target, b)
			}
			for _, y := range n.Args {
				walk(y, b)
			}
		case *cel.Comp:
			walk(n.Range, b)
			inner := viewBound{}
			for k, v := range b {
				inner[k] = v
			}
			inner[n.Var] = rowsOf(n.Range, b)
			if n.Filter != nil {
				walk(n.Filter, inner)
			}
			if n.Body != nil {
				walk(n.Body, inner)
			}
		}
	}
	walk(p.Root, viewBound{})
	return out, nil
}

// rowsCEL compiles filter rows to CEL clauses joined with &&.
func rowsCEL(rows []FilterRow) string {
	var parts []string
	for _, r := range rows {
		switch r.Op {
		case "in", "not_in":
			vals, _ := r.Value.([]any)
			lits := make([]string, 0, len(vals))
			for _, v := range vals {
				lits = append(lits, celLiteral(v))
			}
			c := r.Field + " in [" + strings.Join(lits, ", ") + "]"
			if r.Op == "not_in" {
				c = "!(" + c + ")"
			}
			parts = append(parts, c)
		case "contains":
			parts = append(parts, r.Field+".contains("+celLiteral(r.Value)+")")
		default:
			parts = append(parts, r.Field+" "+viewOps[r.Op]+" "+celLiteral(r.Value))
		}
	}
	return strings.Join(parts, " && ")
}

// celLiteral writes a string, number or boolean as a CEL literal (strings single-quoted, \ and ' escaped).
func celLiteral(v any) string {
	switch x := v.(type) {
	case string:
		return "'" + strings.ReplaceAll(strings.ReplaceAll(x, `\`, `\\`), "'", `\'`) + "'"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return "''"
}

// scalar reports whether v is a value a filter row may compare with: a string, a finite number or a boolean.
func scalar(v any) bool {
	switch x := v.(type) {
	case string, bool:
		return true
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0) && math.Abs(x) < 1e15
	}
	return false
}

// checkRows checks the shape of filter rows (ops and values) and returns the issues.
func checkRows(rows []FilterRow) []Issue {
	var issues []Issue
	for i, r := range rows {
		at := fmt.Sprintf("filter_rows[%d]", i)
		if _, ok := viewOps[r.Op]; !ok {
			issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Operator filter tidak dikenal: " + r.Op + "."})
			continue
		}
		switch r.Op {
		case "in", "not_in":
			vals, ok := r.Value.([]any)
			if !ok || len(vals) == 0 || len(vals) > ViewMaxInValues {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: fmt.Sprintf("Pilih 1 sampai %d nilai.", ViewMaxInValues)})
				continue
			}
			for _, v := range vals {
				if !scalar(v) {
					issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Nilai filter harus teks, angka atau ya/tidak."})
					break
				}
			}
		case "contains":
			if _, ok := r.Value.(string); !ok {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Nilai filter \"berisi\" harus teks."})
			}
		default:
			if !scalar(r.Value) {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Nilai filter harus teks, angka atau ya/tidak."})
			}
		}
	}
	return issues
}

// checkView checks v's references as saved by a (§4.2): every field exists and a sees it. It returns the warnings
// for the roles v is shared with that cannot use it.
func (e *Engine) checkView(a Actor, m *meta.Model, v *store.View) ([]Issue, error) {
	var issues []Issue
	bad := func(field, code, msg string) { issues = append(issues, Issue{Field: field, Code: code, Message: msg}) }
	state := func(key, name string, st int) {
		switch st {
		case refMissing:
			bad(key, "unknown_field", "Kolom "+name+" tidak ada di daftar ini.")
		case refHidden:
			bad(key, "field_hidden", "Kolom "+name+" tidak bisa kamu lihat.")
		}
	}
	for i, c := range v.Columns {
		state(fmt.Sprintf("columns[%d]", i), c, e.columnState(a, m, c, false))
	}
	if v.Sort != "" {
		state("sort", strings.TrimPrefix(v.Sort, "-"), e.columnState(a, m, strings.TrimPrefix(v.Sort, "-"), false))
	}
	if v.GroupBy != "" {
		state("group_by", v.GroupBy, e.groupState(a, m, v.GroupBy))
	}
	if v.Board != "" {
		state("board", v.Board, e.boardState(a, m, v.Board))
	}
	rows := decodeRows(v.FilterRows)
	issues = append(issues, checkRows(rows)...)
	for i, r := range rows {
		state(fmt.Sprintf("filter_rows[%d]", i), r.Field, e.columnState(a, m, r.Field, true))
	}
	var refs []viewRef
	if v.Filter != "" {
		var err error
		if refs, err = e.filterRefs(m, v.Filter); err != nil {
			bad("filter", "bad_filter", "Filter tidak bisa dibaca: "+err.Error())
		}
		for _, r := range refs {
			switch {
			case r.model.Field(r.field) == nil:
				bad("filter", "unknown_field", "Kolom "+r.path+" tidak ada.")
			case e.FieldHidden(a, r.model, r.model.Field(r.field)):
				bad("filter", "field_hidden", "Kolom "+r.path+" tidak bisa kamu lihat.")
			}
		}
	}
	if len(v.SharedWith) > 0 {
		known := e.knownRoles()
		for _, r := range v.SharedWith {
			if r != viewEveryoneRole && !known[r] {
				bad("shared_with", "unknown_role", "Peran "+r+" tidak dikenal.")
			}
		}
	}
	if len(issues) > 0 {
		return nil, &ValidationError{Errors: issues, Warnings: []Issue{}}
	}
	return e.shareWarnings(a, m, v, rows, refs), nil
}

// shareWarnings names the roles v is shared with that cannot read the model or a field its filter reads (§4.2).
func (e *Engine) shareWarnings(a Actor, m *meta.Model, v *store.View, rows []FilterRow, refs []viewRef) []Issue {
	if len(v.SharedWith) == 0 {
		return nil
	}
	roles := v.SharedWith
	if roles[0] == viewEveryoneRole {
		roles = nil
		for r := range e.knownRoles() {
			if r != "owner" {
				roles = append(roles, r)
			}
		}
		sort.Strings(roles)
	}
	var out []Issue
	for _, role := range roles {
		ra := Actor{Org: a.Org, ID: "role:" + role, Roles: []string{role}}
		if !e.decide(ra, m, "read").maybe() {
			out = append(out, Issue{Field: "shared_with", Code: "model_hidden_for_role", Message: "Peran " + role + " tidak bisa melihat daftar ini."})
			continue
		}
		hidden := false
		for _, r := range rows {
			if e.columnState(ra, m, r.Field, true) == refHidden {
				hidden = true
			}
		}
		for _, r := range refs {
			if f := r.model.Field(r.field); f != nil && e.FieldHidden(ra, r.model, f) {
				hidden = true
			}
		}
		if hidden {
			out = append(out, Issue{Field: "shared_with", Code: "field_hidden_for_role", Message: "Peran " + role + " tidak bisa melihat kolom yang disaring tampilan ini, jadi tidak bisa memakainya."})
		}
	}
	return out
}

// knownRoles are the roles a view may be shared with or be the default of: the installation's role files, every role
// a model's permissions name, owner and head_office.
func (e *Engine) knownRoles() map[string]bool {
	out := map[string]bool{"owner": true, "head_office": true}
	reg := e.Reg()
	for r := range reg.Roles {
		out[r] = true
	}
	for _, m := range reg.InstalledModels() {
		for _, g := range e.perms(m).grants {
			if g.role != MemberRole {
				out[g.role] = true
			}
		}
	}
	return out
}

// resolveView is v as a sees it (§4.2, §4.3).
func (e *Engine) resolveView(a Actor, m *meta.Model, v store.View, defaults map[string]string) ViewOut {
	out := ViewOut{ID: v.ID, Model: v.Model, Owner: v.Owner, Name: v.Name, ViewType: v.ViewType, Filter: v.Filter, PageSize: v.PageSize,
		SharedWith: append([]string{}, v.SharedWith...), Mine: v.Owner == a.ID, CanEdit: canEditView(a, v), Usable: true,
		Problems: []ViewProblem{}, DefaultFor: []string{}, Columns: []string{}, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	if !contains(ViewTypes, out.ViewType) {
		out.ViewType = "list"
	}
	gone := func(name, msg string) {
		out.Problems = append(out.Problems, ViewProblem{Code: "field_missing", Field: name, Message: msg})
	}
	keep := func(name string, st int) bool {
		if st == refMissing {
			gone(name, "Kolom "+name+" sudah tidak ada, jadi tidak dipakai di tampilan ini.")
		}
		return st == refOK
	}
	for _, c := range v.Columns {
		if keep(c, e.columnState(a, m, c, false)) {
			out.Columns = append(out.Columns, c)
		}
	}
	if s := strings.TrimPrefix(v.Sort, "-"); s != "" && keep(s, e.columnState(a, m, s, false)) {
		out.Sort = v.Sort
	}
	if v.GroupBy != "" && keep(v.GroupBy, e.groupState(a, m, v.GroupBy)) {
		out.GroupBy = v.GroupBy
	}
	if v.Board != "" && keep(v.Board, e.boardState(a, m, v.Board)) {
		out.Board = v.Board
	}
	stale := func(name string) {
		out.Usable = false
		out.Problems = append(out.Problems, ViewProblem{Code: "field_missing", Field: name, Message: "Kolom " + name + " sudah tidak ada. Ubah atau hapus tampilan ini."})
	}
	rows := decodeRows(v.FilterRows)
	if len(checkRows(rows)) > 0 {
		out.Usable = false
		out.Problems = append(out.Problems, ViewProblem{Code: "bad_filter", Message: "Filter tampilan ini tidak bisa dibaca. Ubah atau hapus tampilan ini."})
	}
	for _, r := range rows {
		switch e.columnState(a, m, r.Field, true) {
		case refMissing:
			stale(r.Field)
		case refHidden:
			out.hidden = true
		}
	}
	if v.Filter != "" {
		refs, err := e.filterRefs(m, v.Filter)
		if err != nil {
			out.Usable = false
			out.Problems = append(out.Problems, ViewProblem{Code: "bad_filter", Message: "Filter tampilan ini tidak bisa dibaca. Ubah atau hapus tampilan ini."})
		}
		for _, r := range refs {
			f := r.model.Field(r.field)
			switch {
			case f == nil:
				stale(r.path)
			case e.FieldHidden(a, r.model, f):
				out.hidden = true
			}
		}
	}
	if out.hidden {
		out.Usable = false
		out.Problems = append(out.Problems, ViewProblem{Code: "field_hidden", Message: msgViewHidden})
	}
	if out.Usable {
		out.FilterRows = rows
		out.effective = andCEL(rowsCEL(rows), v.Filter)
	} else {
		// the viewer learns that the view exists, not what it tests (§4.2); a stale view's owner still sees it to fix
		out.FilterRows = []FilterRow{}
		if out.hidden {
			out.Filter = ""
		} else {
			out.FilterRows = rows
		}
	}
	for role, id := range defaults {
		if id == v.ID {
			out.DefaultFor = append(out.DefaultFor, role)
		}
	}
	sort.Strings(out.DefaultFor)
	return out
}
