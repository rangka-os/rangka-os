// Package meta loads apps and a site into a typed registry and checks their meaning (rangka validate).
package meta

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// ReservedFields are columns the kernel keeps on records but not in expressions: a field may not take the name
// (rangka_validate.py RESERVED_FIELDS; created_device, contract 0058 §6).
var ReservedFields = map[string]bool{"created_device": true}

// SystemFields exist on every record (rangka_validate.py SYSTEM_FIELDS).
var SystemFields = map[string]bool{"name": true, "status": true, "created_by": true, "created_at": true, "modified_at": true,
	"company": true, "docstatus": true, "amended_from": true}

// Methods of the CEL dialect (rangka_validate.py METHODS): the macros (cel parse.go macro()) and what cel
// eval.go method() runs. Keep the three in step.
var Methods = []string{"all", "exists", "exists_one", "map", "filter", "size", "sum", "join", "contains", "startsWith", "endsWith", "matches", "replace", "lowerAscii", "upperAscii", "trim", "emvcoTag", "emvcoValid", "split", "substring", "indexOf", "lastIndexOf", "has", "has_any"}

// Functions of the CEL dialect (rangka_validate.py FUNCTIONS). The edi_* helpers (contract 0095) are for connectors
// and flows only (ediModelCall).
var Functions = []string{"today", "round", "duration", "size", "sum", "map", "option", "app_installed", "truncate", "now", "add_months", "days_between", "distance_m", "epoch", "timestamp", "int", "double", "string", "min", "max", "clock", "random_code", "sha256", "sha512", "sha1", "md5", "base64_encode", "base64url_encode", "base64_decode", "url_encode", "url_decode", "url_query", "edi_parse", "edi_render", "edi_segments", "edi_loops", "edi_value", "edi_ack", "descendant_of", "ancestor_of"}

// Globals readable in expressions (org and tax: contract 0010 §8).
var Globals = map[string]bool{"user": true, "org": true, "tax": true, "true": true, "false": true, "null": true, "event": true, "settings": true}

// CoreHooks are hooks the kernel provides to every app.
var CoreHooks = []string{"stock.post_moves", "ledger.post_receivable", "tax.efaktur_queue"}

// Numeric field types.
var Numeric = map[string]bool{"currency": true, "int": true, "float": true, "percent": true, "rating": true}

// Label is a translated text ({id: ..., en: ...}).
type Label map[string]string

// Text returns the Indonesian text, else English.
func (l Label) Text() string {
	if l == nil {
		return ""
	}
	if v := l["id"]; v != "" {
		return v
	}
	return l["en"]
}

type Option struct {
	Value string
	Label Label
	Tone  string
	Attrs map[string]any
}

type Field struct {
	Name, Type, To, Of        string
	Label                     Label
	Default, Compute, Depends string
	Required, ReadOnly        bool
	SetOnce                   bool // contract 0030 §4: a client fills it once; a set value stays (kernel writes are free)
	Unique, Index             bool
	Options                   []Option
	MinRows                   int
	Checks                    FieldChecks // contract 0111 §5: pattern, bounds, lengths, required_if, read_only_if
	Raw                       map[string]any
}

// ValuesTracked reports whether the record history keeps the field's values (contract 0101 §4): false with
// track_changes: false, whose changes are recorded as changed only.
func (f *Field) ValuesTracked() bool { return f.Raw["track_changes"] != false && f.Type != "password" }

// IsPersonal reports whether the field holds data about a person (contract 0128 §1): a personal data request copies,
// corrects or replaces it.
func (f *Field) IsPersonal() bool { return f.Raw["personal"] == true && f.MoneyOf() == "" }

// IsSensitive reports whether an app key needs its own right for the field (contract 0164 §6).
func (f *Field) IsSensitive() bool { return f.Raw["sensitive"] == true }

// KeptIn is the model that keeps this field's real figure, "" when the field does (contract 0164 §7).
func (f *Field) KeptIn() string { s, _ := f.Raw["kept_in"].(string); return s }

// IsPassword reports whether the field is a write-only secret (contract 0111 §2): stored as a hash, never answered.
func (f *Field) IsPassword() bool { return f.Type == "password" }

// OnDelete is what a delete of the record a link field points at does to records that link it through this field
// (contract 0106 §1): "restrict" (the default), "cascade" or "set_null".
func (f *Field) OnDelete() string {
	switch v, _ := f.Raw["on_delete"].(string); v {
	case "cascade", "set_null":
		return v
	}
	return "restrict"
}

// IsNumeric reports whether the field holds a number.
func (f *Field) IsNumeric() bool { return Numeric[f.Type] }

// Option returns the option with value v.
func (f *Field) Option(v string) *Option {
	for i := range f.Options {
		if f.Options[i].Value == v {
			return &f.Options[i]
		}
	}
	return nil
}

type Rule struct {
	Name, On, Level, Check string
	Message                Label
}

// Approval is one approval policy of a model (0007 §1): a verb (submit, cancel or an action) that waits for
// a person holding one of Approvers when When matches.
type Approval struct {
	Name, On, When string
	Approvers      []string
	Label          Label
	Raw            map[string]any
}

type Action struct {
	Name, Hook, If string
	// Flow is the flow a flow action runs instead of a hook (contract 0139 §5): the pressed record is its event
	Flow  string
	Label Label
	Queue map[string]any
}

type Model struct {
	Name, App, Naming, TitleField string
	Label                         Label
	IsSubmittable, IsChild        bool
	Realtime                      bool
	// AppendOnly (contract 0026): rows are written only by flows, hooks and seed; nobody, the owner included,
	// creates them through the API or updates or deletes them. A correction is a new (reversing) row.
	AppendOnly bool
	// TrackChanges (contract 0101 §6): the model's writes leave field-level versions (rk_record_versions). False
	// with track_changes: false and for append_only models. A child model's rows follow their document.
	TrackChanges bool
	// Trash (contract 0104 §8): a deleted record goes to Sampah (rk_deleted_records) and can be restored. False with
	// trash: false and for append_only models (their rows cannot be deleted). A child model's rows follow their document.
	Trash bool
	// Sensitive (contract 0123 §1): every read of the model's data is written to the audit log. Never on a child model.
	Sensitive bool
	// Valuation (contract 0141): this model's records value stock moves for the documents that made them; nil
	// when the model does not declare valuation:.
	Valuation          *Valuation
	Fields             []*Field
	Rules              []Rule
	Actions            []Action
	Approvals          []Approval // app's own first, then the company overlay's
	OnSubmit, OnCancel []string
	Workflow           *Workflow      // contract 0107: the declared state machine; nil without a workflow: key
	Raw                map[string]any // merged with the company overlay, when there is one
	Doc                *rk.Doc        // the app's model file
	Overlay            string         // custom/<model>.rk merged into Raw ("" without)
	byName             map[string]*Field

	// From a map naming {series, pattern?, reset?} (contract 0009); Naming is then "".
	NamingSeries, NamingPattern, NamingReset string
	// NamingOn is "device" when the name comes with the write from a paired device and the kernel checks it
	// instead of making it (contract 0058 §3); "" = the kernel names.
	NamingOn string

	// Tree (contract 0112 §1): the model is a hierarchy over a link field to itself; nil without a tree: key.
	Tree *Tree
	// Single (contract 0112 §5): one record per organisation, named after the model (settings).
	Single bool
	// Virtual (contract 0157): the model has no table; its records are read from a connector action or a read-only
	// statement. nil for a stored model.
	Virtual *Virtual
}

// Tree is a model's hierarchy (contract 0112 §1): Parent is the link field to the same model that holds each record's
// parent; LeafField, when set, is the check field that marks a group (a node that may have children but takes no
// postings).
type Tree struct {
	Parent    string
	LeafField string
}

// IsGroup reports whether rec is a group node of a tree with a leaf_field (always false without one).
func (t *Tree) IsGroup(rec map[string]any) bool {
	if t == nil || t.LeafField == "" {
		return false
	}
	b, _ := rec[t.LeafField].(bool)
	return b
}

// TreePath is the kernel column of a tree model's table that holds each record's materialised path (contract 0112 §2):
// the record uids from the root down to the record, each followed by "/". It never leaves the kernel.
const TreePath = "_tree_path"

// Workflow is a model's declared state machine (contract 0107 §1).
type Workflow struct {
	Field            string
	Initial          string
	States           []WorkflowState
	Transitions      []Transition
	Migrate          map[string]string // old value → state
	MigrateDocstatus map[int]string    // from `migrate: {docstatus: {...}}`: docstatus → state
}

// WorkflowState is one state of a workflow. EditableBy and Editable are nil when the state does not narrow.
type WorkflowState struct {
	Name, Label string
	Docstatus   int
	EditableBy  []string // nil = no narrowing
	Editable    []string // nil = no narrowing
}

// Transition is one move between workflow states.
type Transition struct {
	Name, Label string
	From        []string
	To          string
	Roles       []string
	Auto        bool
	If          string
	Fields      []string
	Require     []string
	Primary     bool
	Approve     *TransitionApproval
}

// TransitionApproval holds a transition behind a document approval (contract 0007).
type TransitionApproval struct {
	When      string
	Approvers []string
	Label     string
}

// WorkflowState returns the state called name, or nil.
func (m *Model) WorkflowState(name string) *WorkflowState {
	if m.Workflow == nil {
		return nil
	}
	for i := range m.Workflow.States {
		if m.Workflow.States[i].Name == name {
			return &m.Workflow.States[i]
		}
	}
	return nil
}

// Transition returns the transition called name, or nil.
func (w *Workflow) Transition(name string) *Transition {
	for i := range w.Transitions {
		if w.Transitions[i].Name == name {
			return &w.Transitions[i]
		}
	}
	return nil
}

// optStrList is strList that keeps absent (nil) apart from an empty list.
func optStrList(m map[string]any, k string) []string {
	if _, ok := m[k]; !ok {
		return nil
	}
	if l := strList(m[k]); l != nil {
		return l
	}
	return []string{}
}

func parseWorkflow(raw map[string]any) *Workflow {
	wm := asMap(raw["workflow"])
	if wm == nil {
		return nil
	}
	w := &Workflow{Field: str(wm, "field"), Initial: str(wm, "initial")}
	for _, sv := range asList(wm["states"]) {
		sm := asMap(sv)
		if sm == nil {
			continue
		}
		w.States = append(w.States, WorkflowState{Name: str(sm, "name"), Label: str(sm, "label"), Docstatus: integer(sm, "docstatus"),
			EditableBy: optStrList(sm, "editable_by"), Editable: optStrList(sm, "editable")})
	}
	for _, tv := range asList(wm["transitions"]) {
		tm := asMap(tv)
		if tm == nil {
			continue
		}
		t := Transition{Name: str(tm, "name"), Label: str(tm, "label"), From: strList(tm["from"]), To: str(tm, "to"), Roles: strList(tm["roles"]),
			Auto: boolean(tm, "auto"), If: celText(tm["if"]), Fields: strList(tm["fields"]), Require: strList(tm["require"]), Primary: boolean(tm, "primary")}
		if am := asMap(tm["approve"]); am != nil {
			t.Approve = &TransitionApproval{When: celText(am["when"]), Approvers: strList(am["approvers"]), Label: str(am, "label")}
		}
		w.Transitions = append(w.Transitions, t)
	}
	if mm := asMap(wm["migrate"]); mm != nil {
		w.Migrate = map[string]string{}
		for k, v := range mm {
			if k != "docstatus" {
				if s, ok := v.(string); ok {
					w.Migrate[k] = s
				}
			}
		}
		if dm := asMap(mm["docstatus"]); dm != nil {
			w.MigrateDocstatus = map[int]string{}
			for k, v := range dm {
				if n, err := strconv.Atoi(k); err == nil {
					if s, ok := v.(string); ok {
						w.MigrateDocstatus[n] = s
					}
				}
			}
		}
	}
	return w
}

// ApprovalsFor returns the policies whose verb is verb, in declaration order.
func (m *Model) ApprovalsFor(verb string) []Approval {
	var out []Approval
	for _, a := range m.Approvals {
		if a.On == verb {
			out = append(out, a)
		}
	}
	return out
}

// Field returns the field called name, or nil. It only reads: the registry is shared by every request and job,
// so the index is built when the model is parsed (a lazy fill raced into concurrent map writes, card t_63054d4b);
// a Model built by hand without it is searched field by field.
func (m *Model) Field(name string) *Field {
	if m.byName != nil {
		return m.byName[name]
	}
	for i := len(m.Fields) - 1; i >= 0; i-- {
		if m.Fields[i].Name == name {
			return m.Fields[i]
		}
	}
	return nil
}

// indexFields is Model.byName for fields: a later field of the same name wins, as Field's scan does.
func indexFields(fields []*Field) map[string]*Field {
	out := make(map[string]*Field, len(fields))
	for _, f := range fields {
		out[f.Name] = f
	}
	return out
}

// Action returns the action called name.
func (m *Model) Action(name string) *Action {
	for i := range m.Actions {
		if m.Actions[i].Name == name {
			return &m.Actions[i]
		}
	}
	return nil
}

type Widget struct {
	Name, Type, Chart, Model string
	Aggregate, Field, Filter string
	GroupBy, Grain, Period   string
	StackBy                  string // chart: stacked_bar (contract 0122 §1)
	Sort, If, Source         string
	Limit, Span              int
	Label                    Label
	Columns                  []string
	Raw                      map[string]any
}

type Dashboard struct {
	Name, App     string
	Label         Label
	DefaultPeriod int
	Cache         string
	Filters       []string // date_range, outlet (contract 0122 §2)
	Widgets       []*Widget
	Raw           map[string]any
	Doc           *rk.Doc
}

type Flow struct {
	Name, App, On, Schedule, If, Idempotency string
	Label                                    Label
	Steps                                    []map[string]any
	Raw                                      map[string]any
	Doc                                      *rk.Doc
	// Fields are the watched fields of an on: <model>.changed flow (nil: every field); DateField and OffsetDays the
	// date field and offset of an on: <model>.date flow (contract 0116 §1, §3)
	Fields     []string
	DateField  string
	OffsetDays int
	// Extends is <model>.<event> of a flow that extends another unit's model (contract 0156); On then holds the same
	// value, so the flow reads its event as an on: flow does
	Extends string
}

// DefaultDateSchedule is when in the day an on: <model>.date flow without schedule: runs (contract 0116 §3).
const DefaultDateSchedule = "0 7 * * *"

// Trigger splits on: <model>.<event> when head is a model of reg ("", "" otherwise).
func (f *Flow) Trigger(reg *Registry) (model, event string) {
	head, tail, ok := strings.Cut(f.On, ".")
	if !ok || reg == nil || reg.Models[head] == nil {
		return "", ""
	}
	return head, tail
}

// IsDateFlow reports whether f runs once a day per record (on: <model>.date).
func (f *Flow) IsDateFlow(reg *Registry) bool {
	_, ev := f.Trigger(reg)
	return ev == "date"
}

// Cron is the flow's schedule: its schedule:, else DefaultDateSchedule for a date flow, else "".
func (f *Flow) Cron(reg *Registry) string {
	if f.Schedule != "" {
		return f.Schedule
	}
	if f.IsDateFlow(reg) {
		return DefaultDateSchedule
	}
	return ""
}

// App is a unit of metadata: a module (modules/<m>/module.rk), an app (apps/<a>/app.rk with modules), a
// legacy 0.4 app (apps/<a>/app.rk without modules: a module and an app in one), contract 0001, or the site
// company module (<site>/models and <site>/flows, no manifest), contract 0016.
type App struct {
	Name, Version, Dir string
	File               string // module.rk or app.rk
	Kind               string // KindModule, KindApp or KindLegacy
	Prefix             string // docs key prefix: modules/<m> or apps/<a>
	Title              Label
	Requires, Optional map[string]any
	Modules            map[string]any // an app's modules: name → version range
	Hooks              []string
	Dashboards         []string
	Raw                map[string]any
	Doc                *rk.Doc
	Models             []string
	Roles              []string
	Flows              []string
	// Package fields (contract 0004 §3): where the unit was read from, and for a package unit its lock entry.
	Source    string // SourceDirectory, SourceBundled, SourceIndex or SourceLocal; "" for the site company module
	Tree      string
	Key       string
	Detached  bool // a detached package unit: its models are known to the validators but never installed (§7)
	DataSteps []DataStep
}

// Unit kinds (contract 0001).
const (
	KindModule = "module"
	KindApp    = "app"
	KindLegacy = "legacy"
	KindSite   = "site" // the site company module: <site>/models and <site>/flows (contract 0016)
)

// SiteUnit is the name of the site company module (contract 0016).
const SiteUnit = "site"

// DocKey is the registry docs key of a file of the unit: <prefix>/<rel>, or rel for the site company module.
func (a *App) DocKey(rel string) string {
	if a.Prefix == "" {
		return rel
	}
	return a.Prefix + "/" + rel
}

// IsModule reports whether other units can depend on the unit (a module or a legacy app).
func (a *App) IsModule() bool { return a.Kind == KindModule || a.Kind == KindLegacy }

// IsApp reports whether a site can install the unit by name (an app or a legacy app).
func (a *App) IsApp() bool { return a.Kind == KindApp || a.Kind == KindLegacy }

// Site is one installation: system.rk, features.rk, config.rk, themes, layouts and letterheads.
type Site struct {
	Dir         string
	Name        string
	System      map[string]any
	Features    map[string]any
	Config      map[string]any
	Themes      map[string]*rk.Doc
	Layouts     map[string]*rk.Doc
	Letterheads map[string]*rk.Doc    // "" = letterhead.rk, else the org of letterheads/<org>.rk
	Docs        map[string]*rk.Doc    // by site-relative path
	Dashboards  map[string]*Dashboard // dashboards/<name>.rk by name; one that names no installed dashboard is unknown_dashboard
}

// ---------- raw data helpers

func str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[k].(string); ok {
		return s
	}
	return ""
}

func boolean(m map[string]any, k string) bool {
	b, _ := m[k].(bool)
	return b
}

func integer(m map[string]any, k string) int {
	switch x := m[k].(type) {
	case int64:
		return int(x)
	case float64:
		return int(x)
	case int:
		return x
	}
	return 0
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func strList(v any) []string {
	var out []string
	for _, x := range asList(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func label(v any) Label {
	m := asMap(v)
	if m == nil {
		return nil
	}
	l := Label{}
	for k, x := range m {
		l[k] = fmt.Sprint(x)
	}
	return l
}

// celText returns an expression field as text (defaults written as numbers are CEL literals too).
func celText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return fmt.Sprint(v)
}

func parseModel(app string, doc *rk.Doc) *Model {
	raw := withTwinsRaw(asMap(doc.Data)) // the IDR twins of money fields are fields too (contract 0013)
	m := &Model{Name: str(raw, "name"), App: app, Naming: str(raw, "naming"), NamingOn: str(raw, "naming_on"), TitleField: str(raw, "title_field"),
		Label: label(raw["label"]), IsSubmittable: boolean(raw, "is_submittable"), IsChild: boolean(raw, "is_child"),
		Realtime: boolean(raw, "realtime"), AppendOnly: boolean(raw, "append_only"), Raw: raw, Doc: doc,
		OnSubmit: strList(raw["on_submit"]), OnCancel: strList(raw["on_cancel"])}
	// contract 0101 §6: tracked unless track_changes: false; a ledger row is its own history
	m.TrackChanges = raw["track_changes"] != false && !m.AppendOnly
	// contract 0104 §8: deletes go to Sampah unless trash: false; a ledger row cannot be deleted
	m.Trash = raw["trash"] != false && !m.AppendOnly && !m.IsChild
	// contract 0123 §1: reads are recorded; a child's rows are read with their document
	m.Sensitive = raw["sensitive"] == true && !m.IsChild
	// contract 0141 §1: a record of this model is the document value of the stock move its move field names
	if vm := asMap(raw["valuation"]); vm != nil && !m.IsChild && str(vm, "move") != "" && str(vm, "value") != "" {
		m.Valuation = &Valuation{Move: str(vm, "move"), Value: str(vm, "value")}
	}
	if nm := asMap(raw["naming"]); nm != nil {
		m.NamingSeries, m.NamingPattern, m.NamingReset = str(nm, "series"), str(nm, "pattern"), str(nm, "reset")
	}
	for _, fv := range asList(raw["fields"]) {
		fm := asMap(fv)
		if fm == nil || str(fm, "name") == "" {
			continue
		}
		if str(fm, "type") == "heading" {
			continue // layout only (contract 0111 §4): no column, no value, not a field of the kernel's model
		}
		f := &Field{Name: str(fm, "name"), Type: str(fm, "type"), To: str(fm, "to"), Of: str(fm, "of"), Label: label(fm["label"]),
			Default: celText(fm["default"]), Compute: celText(fm["compute"]), Depends: celText(fm["depends_on"]),
			Required: boolean(fm, "required"), ReadOnly: boolean(fm, "read_only"), SetOnce: boolean(fm, "set_once"), Unique: boolean(fm, "unique"),
			Index: boolean(fm, "index"), MinRows: integer(fm, "min_rows"), Checks: parseChecks(fm), Raw: fm}
		for _, ov := range asList(fm["options"]) {
			om := asMap(ov)
			if om == nil {
				continue
			}
			f.Options = append(f.Options, Option{Value: fmt.Sprint(om["value"]), Label: label(om["label"]), Tone: str(om, "tone"), Attrs: om})
		}
		m.Fields = append(m.Fields, f)
	}
	for _, rv := range asList(raw["rules"]) {
		rm := asMap(rv)
		if rm == nil {
			continue
		}
		r := Rule{Name: str(rm, "name"), On: str(rm, "on"), Level: str(rm, "level"), Check: celText(rm["check"]), Message: label(rm["message"])}
		if r.On == "" {
			r.On = "save"
		}
		if r.Level == "" {
			r.Level = "error"
		}
		m.Rules = append(m.Rules, r)
	}
	for _, av := range asList(raw["actions"]) {
		am := asMap(av)
		if am == nil {
			continue
		}
		m.Actions = append(m.Actions, Action{Name: str(am, "name"), Hook: str(am, "hook"), Flow: str(am, "flow"), If: celText(am["if"]), Label: label(am["label"]), Queue: asMap(am["queue"])})
	}
	for _, av := range asList(raw["approvals"]) {
		am := asMap(av)
		if am == nil {
			continue
		}
		m.Approvals = append(m.Approvals, Approval{Name: str(am, "name"), On: str(am, "on"), When: celText(am["when"]),
			Approvers: strList(am["approvers"]), Label: label(am["label"]), Raw: am})
	}
	m.Workflow = parseWorkflow(raw)
	if tm := asMap(raw["tree"]); tm != nil && str(tm, "parent") != "" {
		m.Tree = &Tree{Parent: str(tm, "parent"), LeafField: str(tm, "leaf_field")}
	}
	m.Single = boolean(raw, "single") && !m.IsChild
	m.Virtual = parseVirtual(raw) // contract 0157
	if m.Virtual != nil {         // no table: no history, no Sampah (contract 0157 §5)
		m.TrackChanges, m.Trash = false, false
	}
	m.byName = indexFields(m.Fields)
	return m
}

func parseDashboard(app string, doc *rk.Doc) *Dashboard {
	raw := asMap(doc.Data)
	d := &Dashboard{Name: str(raw, "name"), App: app, Label: label(raw["label"]), DefaultPeriod: integer(raw, "default_period"),
		Cache: str(raw, "cache"), Filters: strList(raw["filters"]), Raw: raw, Doc: doc}
	if d.DefaultPeriod == 0 {
		d.DefaultPeriod = 30
	}
	for _, wv := range asList(raw["widgets"]) {
		wm := asMap(wv)
		if wm == nil {
			continue
		}
		d.Widgets = append(d.Widgets, &Widget{Name: str(wm, "name"), Type: str(wm, "type"), Chart: str(wm, "chart"), Model: str(wm, "model"),
			Aggregate: str(wm, "aggregate"), Field: str(wm, "field"), Filter: celText(wm["filter"]), GroupBy: str(wm, "group_by"),
			Grain: str(wm, "grain"), Period: str(wm, "period"), StackBy: str(wm, "stack_by"), Sort: str(wm, "sort"), If: celText(wm["if"]), Source: str(wm, "source"), Limit: integer(wm, "limit"),
			Span: integer(wm, "span"), Label: label(wm["label"]), Columns: strList(wm["columns"]), Raw: wm})
	}
	return d
}

func parseFlow(app string, doc *rk.Doc) *Flow {
	raw := asMap(doc.Data)
	f := &Flow{Name: str(raw, "name"), App: app, On: str(raw, "on"), Schedule: str(raw, "schedule"), If: celText(raw["if"]),
		Idempotency: str(raw, "idempotency"), Label: label(raw["label"]), Raw: raw, Doc: doc,
		Fields: strList(raw["fields"]), DateField: str(raw, "field"), OffsetDays: integer(raw, "offset_days")}
	for _, s := range asList(raw["steps"]) {
		if sm := asMap(s); sm != nil {
			f.Steps = append(f.Steps, sm)
		}
	}
	if m, e := extendsOf(raw, ExtendFlowEvents, "on", "schedule"); m != "" { // contract 0156
		f.Extends = m + "." + e
		f.On = f.Extends
	}
	return f
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Valuation is a model's valuation: block (contract 0141 §1): Move names its unique link to stock_move, Value the
// currency field that holds the move's value for its document, signed as stock_move.value.
type Valuation struct {
	Move  string
	Value string
}
