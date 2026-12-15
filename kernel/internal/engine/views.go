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
	ViewMaxValue     = 1000 // characters of one text value of a row
	ViewMaxColumns   = 50
	ViewMaxPageSize  = 200
	viewEveryoneRole = "*"
)

// ViewTypes are the list view types a view may open (web/app/list.js VIEWS): calendar and gantt from contract 0118, a
// gantt view keeping its lane field in group_by; gallery (contract 0146); tree (contract 0112 §7) only on a tree model;
// pivot (contract 0120 §4).
var ViewTypes = []string{"list", "tree", "kanban", "calendar", "gantt", "gallery", "group", "report", "pivot"}

// viewManagerRoles may share views and set role defaults (§5): the roles that already run the team and devices.
var viewManagerRoles = []string{"owner", "head_office"}

// viewOps are the operators of a filter row.
var viewOps = map[string]string{"in": "in", "not_in": "in", "has_any": "has_any", "eq": "==", "ne": "!=", "gt": ">", "gte": ">=", "lt": "<", "lte": "<=", "contains": "contains"}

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
	Pivot      *PivotSpec   `json:"pivot"` // contract 0120 §4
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
	Pivot      PivotSpec     `json:"pivot"` // the axes and values the viewer may use (contract 0120 §4)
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
}

// ViewList is GET /views/{model}.
type ViewList struct {
	Data     []ViewOut `json:"data"`
	Default  *string   `json:"default"`
	CanShare bool      `json:"can_share"`
}

const msgViewUnavailable = "Tampilan ini memakai kolom yang tidak ada atau tidak bisa kamu lihat, jadi tidak bisa kamu pakai."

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
// opts has none and its page size when limitSet is false. A view a cannot use (§4.2–§4.4) is 409 view_unusable.
func (e *Engine) ApplyView(ctx context.Context, a Actor, model, id string, opts ListOpts, limitSet bool) (ListOpts, *ViewOut, error) {
	out, err := e.GetView(ctx, a, model, id)
	if err != nil {
		return opts, nil, err
	}
	if !out.Usable {
		var msgs []string
		for _, p := range out.Problems {
			if p.Code != "column_missing" {
				msgs = append(msgs, p.Message)
			}
		}
		return opts, out, &StatusError{Status: 409, Code: "view_unusable", Msg: strings.Join(msgs, " ")}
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

// viewCheck names the keys a save checks (§4.2): a create checks every key; an update only the keys it sends, so a
// view manager may rename, unshare or share again a view whose untouched filter reads a field hidden from them, and
// no answer names a field the stored view reads. share is set when shared_with changes.
type viewCheck struct {
	filter, rows, columns, sort, group, board, share, viewType, pivot bool
}

var checkAll = viewCheck{true, true, true, true, true, true, true, true, true}

func checkOf(in ViewInput) viewCheck {
	// the filter and its rows are one filter: whoever sends either becomes its author (filter_by), so both are checked
	// as theirs (§4.3)
	f := in.Filter != nil || in.FilterRows != nil
	return viewCheck{filter: f, rows: f, columns: in.Columns != nil, sort: in.Sort != nil,
		group: in.GroupBy != nil, board: in.Board != nil, share: in.SharedWith != nil, viewType: in.ViewType != nil, pivot: in.Pivot != nil}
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
	v := store.View{ID: store.NewViewID(), Model: m.Name, Owner: a.ID, FilterBy: a.ID, ViewType: "list", FilterRows: json.RawMessage("[]")}
	if in.Name == nil {
		in.Name = new(string)
	}
	if err := applyViewInput(&v, in); err != nil {
		return nil, err
	}
	if len(v.SharedWith) > 0 && !IsViewManager(a) {
		return nil, errViewShare
	}
	warnings, err := e.checkView(a, m, &v, checkAll)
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
	if v.FilterBy == "" {
		v.FilterBy = v.Owner // a row written without the column (contract 0102 §4.3)
	}
	if err := applyViewInput(&v, in); err != nil {
		return nil, err
	}
	nowShared := len(v.SharedWith) > 0
	if in.Filter != nil || in.FilterRows != nil {
		v.FilterBy = a.ID // whoever writes the filter is its author from now on
	}
	if (wasShared || nowShared) && !IsViewManager(a) {
		return nil, errViewShare
	}
	if wasShared && !nowShared {
		v.Owner = a.ID // an unshared view becomes the personal view of whoever unshared it (§5)
	}
	warnings, err := e.checkView(a, m, &v, checkOf(in))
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
	dropped, err := store.DropViewDefaultsExcept(ctx, tx, a.Org, m.Name, v.ID, v.SharedWith)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if wasShared || nowShared {
		e.auditView(ctx, a, map[bool]string{true: "view.updated", false: "view.shared"}[wasShared], v)
	}
	e.auditDropped(ctx, a, v, dropped, "unshared")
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
	dropped, err := store.DeleteView(ctx, tx, a.Org, m.Name, v.ID)
	if err != nil {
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
	e.auditDropped(ctx, a, v, dropped, "deleted")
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
	// a shared view is always traceable when saved; one stored before that rule is refused as a default too (§4.4)
	if _, untraceable, err := e.filterRefs(m, v.Filter); v.Filter != "" && (err != nil || untraceable) {
		return &ValidationError{Errors: []Issue{{Field: "view", Code: "filter_untraceable", Message: msgUntraceable}}, Warnings: []Issue{}}
	}
	before, err := store.ViewDefaults(ctx, e.DB, a.Org, m.Name)
	if err != nil {
		return err
	}
	if err := store.SetViewDefault(ctx, e.DB, a.Org, m.Name, role, v.ID, a.ID, e.Now()); err != nil {
		return err
	}
	if old := before[role]; old != "" && old != v.ID {
		store.Audit(ctx, e.DB, a.Org, a.ID, "view.default_cleared", "view/"+old, fmt.Sprintf("%s: default of %s replaced", m.Name, role),
			map[string]any{"model": m.Name, "roles": []string{role}, "reason": "replaced"})
	}
	store.Audit(ctx, e.DB, a.Org, a.ID, "view.default_set", "view/"+v.ID, fmt.Sprintf("%s: default of %s is %q", m.Name, role, v.Name), map[string]any{"model": m.Name, "roles": []string{role}})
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
	id, err := store.ClearViewDefault(ctx, e.DB, a.Org, m.Name, role)
	if err != nil {
		return err
	}
	if id != "" {
		store.Audit(ctx, e.DB, a.Org, a.ID, "view.default_cleared", "view/"+id, m.Name+": default of "+role+" cleared",
			map[string]any{"model": m.Name, "roles": []string{role}, "reason": "cleared"})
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

// auditDropped records the role defaults an unshare or a delete took with it (§5).
func (e *Engine) auditDropped(ctx context.Context, a Actor, v store.View, roles []string, reason string) {
	if len(roles) == 0 {
		return
	}
	store.Audit(ctx, e.DB, a.Org, a.ID, "view.default_cleared", "view/"+v.ID, fmt.Sprintf("%s: default of %s cleared (view %s)", v.Model, strings.Join(roles, ", "), reason),
		map[string]any{"model": v.Model, "roles": roles, "reason": reason})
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
	if in.Pivot != nil {
		p := *in.Pivot
		if len(p.Rows) > meta.ReportMaxRows || len(p.Cols) > meta.ReportMaxCols || len(p.Values) > meta.ReportMaxValues {
			bad("pivot", "too_many", fmt.Sprintf("Pivot paling banyak %d baris, %d kolom dan %d nilai.", meta.ReportMaxRows, meta.ReportMaxCols, meta.ReportMaxValues))
		}
		p.Rows, p.Cols, p.Values = orEmptyList(p.Rows), orEmptyList(p.Cols), orEmptyList(p.Values)
		b, _ := json.Marshal(p)
		v.Pivot = b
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

// decodePivot reads a view's stored pivot (bad JSON reads as none).
func decodePivot(b json.RawMessage) PivotSpec {
	var p PivotSpec
	if len(b) > 0 {
		json.Unmarshal(b, &p)
	}
	return p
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
	// a masked column shows its masked form; a row filter cannot test a masked field (contract 0143)
	if e.FieldHidden(a, m, f) || docstatus && e.FieldMasked(a, m, f) {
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
	model *meta.Model
	field string
	path  string
}

// viewBound maps the loop variables of the macros around an expression to the child model of the table they range
// over (nil when the range is not a table field).
type viewBound map[string]*meta.Model

// viewGlobals are the globals a filter may select members of (user.roles, org.pkp): never a record of the model.
var viewGlobals = map[string]bool{"user": true, "device": true, "org": true, "tax": true}

// filterRefs returns the fields a filter expression reads, in the order found: top-level names that are fields of m,
// link.field on every hop, x.field on the loop variable of a macro over a table, items[i].field, index reads with a
// literal key, and option('field', …). A name that is neither a field nor a kernel name comes back too (its model has
// no such field: it is gone).
//
// untraceable is the allowlist of §4.4, closed by construction: it is false only when every member or index read is
// traced to a field (or is on a global, a number into a table's rows, or a literal of literals), and every whole-row
// value (a table field's rows, one row, the loop variable of a macro over anything but a table or a literal) appears
// only as the base of a traced read, the range of a macro, or the argument of size(). Anything else (string(r),
// join, in, ==, matches, a map key, any other call, a macro over a record's keys) is untraceable. Such a filter is
// still evaluated with fields hidden from the viewer read as zero (contract 0027), so it never shows a value; it may
// not be shared.
func (e *Engine) filterRefs(m *meta.Model, src string) (refs []viewRef, untraceable bool, err error) {
	p, err := cel.Compile(src)
	if err != nil {
		return nil, false, err
	}
	reg := e.Reg()
	var out []viewRef
	member := func(mm *meta.Model, name, path string) {
		if mm.Field(name) == nil && viewKernelNames[name] {
			return
		}
		out = append(out, viewRef{model: mm, field: name, path: path})
	}
	var field func(x cel.Expr, b viewBound) (*meta.Model, string, string)
	var rowsOf func(x cel.Expr, b viewBound) *meta.Model
	// recordOf is the model of a record-valued expression (a link, a table row variable, items[i]) and its path
	recordOf := func(x cel.Expr, b viewBound) (*meta.Model, string) {
		switch n := x.(type) {
		case *cel.Ident:
			if cm, ok := b[n.Name]; ok {
				return cm, n.Name
			}
		case *cel.Index:
			if cm := rowsOf(n.X, b); cm != nil {
				return cm, "[]"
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
	rowsOf = func(x cel.Expr, b viewBound) *meta.Model {
		mm, name, _ := field(x, b)
		if mm == nil {
			return nil
		}
		if f := mm.Field(name); f != nil && f.Type == "table" {
			return reg.Models[f.Of]
		}
		return nil
	}
	// global is a member chain rooted at a global (user.roles): its members are not record fields
	var global func(x cel.Expr, b viewBound) bool
	global = func(x cel.Expr, b viewBound) bool {
		switch n := x.(type) {
		case *cel.Ident:
			_, isVar := b[n.Name]
			return !isVar && viewGlobals[n.Name] && m.Field(n.Name) == nil
		case *cel.Select:
			return global(n.X, b)
		}
		return false
	}
	var walk func(x cel.Expr, b viewBound)
	walk = func(x cel.Expr, b viewBound) {
		switch n := x.(type) {
		case *cel.Ident:
			if mm, name, path := field(x, b); mm != nil {
				member(mm, name, path)
			}
		case *cel.Select:
			if mm, name, path := field(x, b); mm != nil {
				member(mm, name, path)
			} else if !global(n.X, b) {
				untraceable = true
			}
			walk(n.X, b)
		case *cel.Has:
			if mm, name, path := field(x, b); mm != nil {
				member(mm, name, path)
			} else if !global(n.X, b) {
				untraceable = true
			}
			walk(n.X, b)
		case *cel.Index:
			// closed rule: an index read is traced, or it is on a global, a number into a table's rows, or a literal
			// list or map of literals; anything else (a key computed at run time, a value built at run time, a loop
			// variable over anything but a table) is untraceable
			if mm, name, path := field(x, b); mm != nil {
				member(mm, name, path)
			} else if !global(n.X, b) && rowsOf(n.X, b) == nil && !literal(n.X) {
				untraceable = true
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
					} else {
						untraceable = true
					}
				} else {
					untraceable = true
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
			if rm, _ := recordOf(n.Range, b); rm != nil {
				untraceable = true // a macro over a record's keys
			}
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

	// the allowlist pass (§4.4): kinds of loop variables and of values
	const (
		kScalar = iota // not record-derived: literals, globals, scalar fields, links (they read as their name)
		kRows          // a table's rows
		kRow           // one row
		kOpaque        // anything else record-derived
	)
	kinds := map[string]int{}
	var kind func(x cel.Expr, b viewBound) int
	kind = func(x cel.Expr, b viewBound) int {
		switch n := x.(type) {
		case *cel.Ident:
			if _, ok := b[n.Name]; ok {
				return kinds[n.Name]
			}
		case *cel.Index:
			if rowsOf(n.X, b) != nil {
				if l, ok := n.I.(*cel.Lit); !ok {
					return kRow
				} else if _, key := l.V.(string); !key {
					return kRow
				}
			}
		case *cel.Comp:
			switch n.Kind {
			case "filter":
				return kind(n.Range, b)
			case "map":
				// a list of the body's values: scalar when the body is scalar for the loop variable
				inner := viewBound{}
				for k, v := range b {
					inner[k] = v
				}
				inner[n.Var] = rowsOf(n.Range, b)
				saved, had := kinds[n.Var]
				kinds[n.Var] = map[int]int{kRows: kRow, kScalar: kScalar}[kind(n.Range, b)]
				if rk := kind(n.Range, b); rk != kRows && rk != kScalar {
					kinds[n.Var] = kOpaque
				}
				k := kind(n.Body, inner)
				if had {
					kinds[n.Var] = saved
				} else {
					delete(kinds, n.Var)
				}
				if k != kScalar {
					return kOpaque
				}
			}
			return kScalar
		case *cel.Cond:
			for _, y := range []cel.Expr{n.T, n.F} {
				if k := kind(y, b); k != kScalar {
					return kOpaque
				}
			}
			return kScalar
		case *cel.List:
			for _, y := range n.Elems {
				if kind(y, b) != kScalar {
					return kOpaque
				}
			}
			return kScalar
		}
		if mm, name, _ := field(x, b); mm != nil {
			if f := mm.Field(name); f != nil && f.Type == "table" {
				return kRows
			}
		}
		return kScalar
	}
	var use, base func(x cel.Expr, b viewBound)
	// use is a value position: a record-derived value there is untraceable
	use = func(x cel.Expr, b viewBound) {
		if kind(x, b) != kScalar {
			untraceable = true
		}
		base(x, b)
	}
	// base walks x's children; x itself may be record-derived (the base of a traced read, a macro's range, size())
	base = func(x cel.Expr, b viewBound) {
		switch n := x.(type) {
		case *cel.Select:
			if mm, _, _ := field(x, b); mm == nil && !global(n.X, b) {
				untraceable = true
			}
			base(n.X, b)
		case *cel.Has:
			if mm, _, _ := field(x, b); mm == nil && !global(n.X, b) {
				untraceable = true
			}
			base(n.X, b)
		case *cel.Index:
			if mm, _, _ := field(x, b); mm == nil && !global(n.X, b) && rowsOf(n.X, b) == nil && !literal(n.X) {
				untraceable = true
			}
			base(n.X, b)
			use(n.I, b)
		case *cel.Call:
			sized := n.Fn == "size" && (n.Target == nil && len(n.Args) == 1 || n.Target != nil && len(n.Args) == 0)
			if n.Target != nil {
				if sized {
					base(n.Target, b)
				} else {
					use(n.Target, b)
				}
			}
			for _, y := range n.Args {
				if sized {
					base(y, b)
				} else {
					use(y, b)
				}
			}
		case *cel.Comp:
			rk := kind(n.Range, b)
			if rm, _ := recordOf(n.Range, b); rm != nil || rk == kRow || rk == kOpaque {
				untraceable = true // a macro over a record's or a row's keys, or over values built from rows
			}
			base(n.Range, b)
			inner := viewBound{}
			for k, v := range b {
				inner[k] = v
			}
			saved, had := kinds[n.Var]
			inner[n.Var] = rowsOf(n.Range, b)
			switch rk {
			case kRows:
				kinds[n.Var] = kRow
			case kScalar:
				kinds[n.Var] = kScalar
			default:
				kinds[n.Var] = kOpaque
			}
			if n.Filter != nil {
				use(n.Filter, inner)
			}
			if n.Body != nil {
				use(n.Body, inner)
			}
			if had {
				kinds[n.Var] = saved
			} else {
				delete(kinds, n.Var)
			}
		case *cel.List:
			for _, y := range n.Elems {
				use(y, b)
			}
		case *cel.MapLit:
			for i := range n.Keys {
				use(n.Keys[i], b)
				use(n.Vals[i], b)
			}
		case *cel.Unary:
			use(n.X, b)
		case *cel.Binary:
			use(n.L, b)
			use(n.R, b)
		case *cel.Cond:
			use(n.C, b)
			use(n.T, b)
			use(n.F, b)
		}
	}
	use(p.Root, viewBound{})
	return out, untraceable, nil
}

// literal reports whether x is a literal, or a list or map of literals only: nothing in it can be a record.
func literal(x cel.Expr) bool {
	switch n := x.(type) {
	case *cel.Lit:
		return true
	case *cel.List:
		for _, y := range n.Elems {
			if !literal(y) {
				return false
			}
		}
		return true
	case *cel.MapLit:
		for i := range n.Keys {
			if !literal(n.Keys[i]) || !literal(n.Vals[i]) {
				return false
			}
		}
		return true
	}
	return false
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
		case "has_any": // a multilink holds one of the values (contract 0115 §4)
			vals, _ := r.Value.([]any)
			lits := make([]string, 0, len(vals))
			for _, v := range vals {
				lits = append(lits, celLiteral(v))
			}
			parts = append(parts, r.Field+".has_any(["+strings.Join(lits, ", ")+"])")
		case "contains":
			parts = append(parts, r.Field+".contains("+celLiteral(r.Value)+")")
		default:
			parts = append(parts, r.Field+" "+viewOps[r.Op]+" "+celLiteral(r.Value))
		}
	}
	return strings.Join(parts, " && ")
}

// celQuote is the one way a text becomes a CEL string literal: single-quoted, with \ and ' escaped, \n \r \t as
// escapes and every other control character (C0, DEL, C1) and the line and paragraph separators as \uXXXX, so a
// value can never end the literal or the line. Other characters are kept as they are (UTF-8).
func celQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\'':
			b.WriteString(`\'`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// celLiteral writes a string, number or boolean as a CEL literal.
func celLiteral(v any) string {
	switch x := v.(type) {
	case string:
		return celQuote(x)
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

// scalar reports whether v is a value a filter row may compare with: a string of at most ViewMaxValue characters, a
// finite number or a boolean.
func scalar(v any) bool {
	switch x := v.(type) {
	case string:
		return utf8.RuneCountInString(x) <= ViewMaxValue
	case bool:
		return true
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0) && math.Abs(x) < 1e15
	}
	return false
}

var msgRowValue = fmt.Sprintf("Nilai filter harus teks (paling panjang %d karakter), angka atau ya/tidak.", ViewMaxValue)

// checkRows checks the shape of filter rows (ops and values; contains only on a text field of m) and returns the
// issues. The field type is checked only for a field seen(name) says the saver sees, so a hidden field answers
// exactly as one that does not exist (§4.2).
func checkRows(m *meta.Model, rows []FilterRow, seen func(string) bool) []Issue {
	var issues []Issue
	for i, r := range rows {
		at := fmt.Sprintf("filter_rows[%d]", i)
		if _, ok := viewOps[r.Op]; !ok {
			issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Operator filter tidak dikenal: " + r.Op + "."})
			continue
		}
		switch r.Op {
		case "in", "not_in", "has_any":
			if f := m.Field(r.Field); r.Op == "has_any" && f != nil && seen(r.Field) && f.Type != "multilink" {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Filter \"berisi salah satu\" hanya untuk kolom dengan banyak pilihan."})
				continue
			}
			vals, ok := r.Value.([]any)
			if !ok || len(vals) == 0 || len(vals) > ViewMaxInValues {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: fmt.Sprintf("Pilih 1 sampai %d nilai.", ViewMaxInValues)})
				continue
			}
			for _, v := range vals {
				if !scalar(v) {
					issues = append(issues, Issue{Field: at, Code: "bad_value", Message: msgRowValue})
					break
				}
			}
		case "contains":
			s, ok := r.Value.(string)
			if !ok || utf8.RuneCountInString(s) > ViewMaxValue {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: fmt.Sprintf("Nilai filter \"berisi\" harus teks, paling panjang %d karakter.", ViewMaxValue)})
			} else if f := m.Field(r.Field); f != nil && seen(r.Field) && (f.IsNumeric() || f.Type == "check" || f.Type == "table" || f.Type == "multilink") {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: "Filter \"berisi\" hanya untuk kolom teks."})
			}
		default:
			if !scalar(r.Value) {
				issues = append(issues, Issue{Field: at, Code: "bad_value", Message: msgRowValue})
			}
		}
	}
	return issues
}

const (
	msgColumnUnavailable = "Kolom ini tidak ada atau tidak bisa kamu lihat."
	msgFilterUnavailable = "Filter memakai kolom yang tidak ada atau tidak bisa kamu lihat."
	msgUntraceable       = "Filter tampilan tim harus menyebut setiap kolom secara langsung (mis. pelanggan.batas_kredit atau items.all(b, b.qty > 0)), tanpa kunci yang dihitung atau nilai bentukan. Simpan sebagai tampilan pribadi, atau tulis ulang filternya."
)

// checkView checks the keys of v that chk names, as saved by a (§4.2): every field exists and a sees it, and the
// filter the view runs (rows and filter) compiles within ViewMaxFilter. A field that does not exist and one hidden
// from a get the same code and words, and the words never name the field, so a save is no oracle for hidden field
// names. A shared view's filter must be traceable (§4.4). It returns the warnings for the roles v is shared with that
// cannot use it.
func (e *Engine) checkView(a Actor, m *meta.Model, v *store.View, chk viewCheck) ([]Issue, error) {
	var issues []Issue
	bad := func(field, code, msg string) { issues = append(issues, Issue{Field: field, Code: code, Message: msg}) }
	state := func(key string, st int) {
		if st != refOK {
			bad(key, "unknown_field", msgColumnUnavailable)
		}
	}
	if chk.columns {
		for i, c := range v.Columns {
			state(fmt.Sprintf("columns[%d]", i), e.columnState(a, m, c, false))
		}
	}
	if chk.sort && v.Sort != "" {
		state("sort", e.columnState(a, m, strings.TrimPrefix(v.Sort, "-"), false))
	}
	if chk.group && v.GroupBy != "" {
		state("group_by", e.groupState(a, m, v.GroupBy))
	}
	if chk.board && v.Board != "" {
		state("board", e.boardState(a, m, v.Board))
	}
	if chk.viewType && v.ViewType == "tree" && m.Tree == nil {
		bad("view_type", "bad_value", "Tampilan pohon hanya untuk model pohon.")
	}
	if chk.pivot { // contract 0120 §4: axes and values the saver may group and total, each field once
		p := decodePivot(v.Pivot)
		seen := map[string]bool{}
		for _, ax := range [][2]any{{"pivot.rows", p.Rows}, {"pivot.cols", p.Cols}} {
			for i, x := range ax[1].([]string) {
				name, _ := meta.SplitAxis(x)
				st := e.axisState(a, m, x)
				if st == refOK && seen[name] {
					st = refMissing
				}
				seen[name] = true
				state(fmt.Sprintf("%s[%d]", ax[0], i), st)
			}
		}
		for i, x := range p.Values {
			state(fmt.Sprintf("pivot.values[%d]", i), e.valueState(a, m, x))
		}
		if v.ViewType == "pivot" && len(p.Values) == 0 {
			bad("pivot", "bad_value", "Pivot perlu paling sedikit satu nilai.")
		}
	}
	rows := decodeRows(v.FilterRows)
	if chk.rows {
		issues = append(issues, checkRows(m, rows, func(f string) bool { return e.columnState(a, m, f, true) == refOK })...)
		for i, r := range rows {
			state(fmt.Sprintf("filter_rows[%d]", i), e.columnState(a, m, r.Field, true))
		}
	}
	var refs []viewRef
	var untraceable bool
	if v.Filter != "" {
		var err error
		refs, untraceable, err = e.filterRefs(m, v.Filter)
		if err != nil && chk.filter {
			bad("filter", "bad_filter", "Filter tidak bisa dibaca: "+err.Error())
		}
		if chk.filter {
			for _, r := range refs {
				if f := r.model.Field(r.field); f == nil || e.FieldConcealed(a, r.model, f) {
					bad("filter", "unknown_field", msgFilterUnavailable)
					break
				}
			}
		}
	}
	if (chk.filter || chk.rows) && len(issues) == 0 {
		eff := andCEL(rowsCEL(rows), v.Filter)
		if utf8.RuneCountInString(eff) > ViewMaxFilter {
			bad("filter", "too_long", fmt.Sprintf("Filter tampilan ini, baris filter termasuk, paling panjang %d karakter.", ViewMaxFilter))
		} else if eff != "" {
			if _, err := cel.Compile(eff); err != nil {
				bad("filter", "bad_filter", "Filter tampilan ini tidak bisa dibaca.")
			}
		}
	}
	shared := len(v.SharedWith) > 0
	if shared && (chk.filter || chk.share) && untraceable {
		bad("filter", "filter_untraceable", msgUntraceable)
	}
	if shared && chk.share {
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
	if !chk.filter && !chk.rows && !chk.share {
		return nil, nil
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
			if f := r.model.Field(r.field); f != nil && e.FieldConcealed(ra, r.model, f) {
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

// resolveView is v as a sees it (§4.2–§4.4). A filter that reads a field hidden from a or gone, or (for anyone but its
// author) a filter the reference check cannot follow, makes the view unusable for a with the same code and words;
// only its author learns which fields are gone, and only when none is hidden from them. The filter text and rows are
// shown when the view is usable, or to its author when nothing it reads is hidden from them.
func (e *Engine) resolveView(a Actor, m *meta.Model, v store.View, defaults map[string]string) ViewOut {
	// the author is whoever wrote the current filter and rows: not a manager who only unshared the view, nor whoever
	// took over a departed member's address (§4.3)
	author := v.FilterBy == a.ID || v.FilterBy == "" && v.Owner == a.ID
	out := ViewOut{ID: v.ID, Model: v.Model, Owner: v.Owner, Name: v.Name, ViewType: v.ViewType, Filter: v.Filter, PageSize: v.PageSize,
		SharedWith: append([]string{}, v.SharedWith...), Mine: v.Owner == a.ID, CanEdit: canEditView(a, v), Usable: true,
		Problems: []ViewProblem{}, DefaultFor: []string{}, Columns: []string{}, FilterRows: []FilterRow{}, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
	if !contains(ViewTypes, out.ViewType) || out.ViewType == "tree" && m.Tree == nil { // a model that is no longer a tree
		out.ViewType = "list"
	}
	keep := func(name string, st int) bool {
		if st == refMissing && out.CanEdit { // whoever can fix it learns which column is gone
			out.Problems = append(out.Problems, ViewProblem{Code: "column_missing", Field: name, Message: "Kolom " + name + " sudah tidak ada, jadi tidak dipakai di tampilan ini."})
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
	p := decodePivot(v.Pivot) // contract 0120 §4: an axis or value hidden from the viewer or gone is dropped
	out.Pivot = PivotSpec{Rows: []string{}, Cols: []string{}, Values: []string{}}
	for _, x := range p.Rows {
		if name, _ := meta.SplitAxis(x); keep(name, e.axisState(a, m, x)) {
			out.Pivot.Rows = append(out.Pivot.Rows, x)
		}
	}
	for _, x := range p.Cols {
		if name, _ := meta.SplitAxis(x); keep(name, e.axisState(a, m, x)) {
			out.Pivot.Cols = append(out.Pivot.Cols, x)
		}
	}
	for _, x := range p.Values {
		if _, field, _ := strings.Cut(x, ":"); keep(field, e.valueState(a, m, x)) {
			out.Pivot.Values = append(out.Pivot.Values, x)
		}
	}
	var missing []string
	hidden, broken, opaque := false, false, false
	rows := decodeRows(v.FilterRows)
	if len(checkRows(m, rows, func(f string) bool { return e.columnState(a, m, f, true) == refOK })) > 0 {
		broken = true
	}
	for _, r := range rows {
		switch e.columnState(a, m, r.Field, true) {
		case refMissing:
			missing = append(missing, r.Field)
		case refHidden:
			hidden = true
		}
	}
	if v.Filter != "" {
		refs, untraceable, err := e.filterRefs(m, v.Filter)
		if err != nil {
			broken = true
		}
		opaque = untraceable && !author
		for _, r := range refs {
			f := r.model.Field(r.field)
			switch {
			case f == nil:
				missing = append(missing, r.path)
			case e.FieldConcealed(a, r.model, f):
				hidden = true
			}
		}
	}
	if !broken && !hidden && !opaque && len(missing) == 0 {
		eff := andCEL(rowsCEL(rows), v.Filter)
		if _, err := cel.Compile(eff); eff != "" && err != nil {
			broken = true
		}
	}
	switch {
	case hidden || opaque || len(missing) > 0 && !author:
		out.Usable = false
		out.Problems = append(out.Problems, ViewProblem{Code: "field_unavailable", Message: msgViewUnavailable})
	case len(missing) > 0:
		out.Usable = false
		for _, f := range missing {
			out.Problems = append(out.Problems, ViewProblem{Code: "field_missing", Field: f, Message: "Kolom " + f + " sudah tidak ada. Ubah atau hapus tampilan ini."})
		}
	case broken:
		out.Usable = false
		out.Problems = append(out.Problems, ViewProblem{Code: "bad_filter", Message: "Filter tampilan ini tidak bisa dibaca. Ubah atau hapus tampilan ini."})
	}
	if out.Usable && out.ViewType == "pivot" && len(out.Pivot.Values) == 0 {
		out.Usable = false
		out.Problems = append(out.Problems, ViewProblem{Code: "field_unavailable", Message: msgViewUnavailable})
	}
	switch {
	case out.Usable:
		out.FilterRows = rows
		out.effective = andCEL(rowsCEL(rows), v.Filter)
	case author && !hidden:
		out.FilterRows = rows // its author fixes it
	default:
		out.Filter = "" // the viewer learns that the view exists, not what it tests
	}
	for role, id := range defaults {
		if id == v.ID {
			out.DefaultFor = append(out.DefaultFor, role)
		}
	}
	sort.Strings(out.DefaultFor)
	return out
}
