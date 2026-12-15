// Package scaffold writes the starting .rk files of `rangka new module | model | flow | report` (contract 0149): files
// that validate with 0 errors and 0 warnings in both validators, every key commented with what to change. It follows
// the connector scaffold of contract 0089 (internal/connkit): the same name rules, and nothing is ever overwritten.
package scaffold

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/connkit"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Kinds are what `rangka new` makes.
var Kinds = []string{"module", "model", "flow", "report"}

// Events are the model events a scaffolded flow can start on (meta flowEvents without transitioned, which needs a
// workflow the scaffold cannot know).
var Events = []string{"created", "updated", "changed", "submitted", "cancelled", "deleted", "date"}

// nameRe is schema 0.5 model.json $defs/name.
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// reserved are names a file or folder may not take: Windows device names, and site as a module (the company module,
// contract 0016).
var reserved = func() map[string]bool {
	m := map[string]bool{"con": true, "aux": true, "nul": true, "prn": true, "clock": true}
	for i := 1; i <= 9; i++ {
		m[fmt.Sprintf("com%d", i)], m[fmt.Sprintf("lpt%d", i)] = true, true
	}
	return m
}()

// ErrExists is returned when a file the scaffold would write is already there: nothing is overwritten.
var ErrExists = connkit.ErrExists

// CheckName refuses a name the schema or the file system would not take.
func CheckName(kind, name string) error {
	if !nameRe.MatchString(name) || strings.Contains(name, "__") || strings.HasSuffix(name, "_") {
		return fmt.Errorf("%s name %q: use lower case letters, digits and single underscores, starting with a letter, at most 63 characters", kind, name)
	}
	if reserved[name] || (kind == "module" && name == meta.SiteUnit) {
		return fmt.Errorf("%s name %q is reserved (a device name on Windows, or the company module): pick another", kind, name)
	}
	return nil
}

// Label is the default label of a name: the words of the name without the x_ prefix, in sentence case
// (tiket_servis → "Tiket servis").
func Label(name string) string {
	s := strings.ReplaceAll(strings.TrimPrefix(name, "x_"), "_", " ")
	if s == "" {
		return name
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// quote is a YAML single-quoted scalar. Labels are one line.
func quote(s string) (string, error) {
	if strings.ContainsAny(s, "\n\r\t") || strings.TrimSpace(s) == "" || len(s) > 200 {
		return "", fmt.Errorf("label %q: one line of plain text, at most 200 characters", s)
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}

// WriteModule writes a new module folder, which must not exist or be empty (connkit.WriteScaffold).
func WriteModule(dir string, files map[string]string) error { return connkit.WriteScaffold(dir, files) }

// WriteFile writes one new file, creating its folder; an existing file is ErrExists and stays as it is.
func WriteFile(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s: %w", path, ErrExists)
		}
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ModuleOptions are the choices of `rangka new module`.
type ModuleOptions struct {
	Title    string   // default Label(name)
	Category string   // catalogue group (default other)
	Requires []string // modules it builds on, each at ^1.0 unless Versions says otherwise
	Versions map[string]string
}

// Module returns the files of a new module, by path relative to its folder.
func Module(name string, o ModuleOptions) (map[string]string, error) {
	if err := CheckName("module", name); err != nil {
		return nil, err
	}
	if o.Category == "" {
		o.Category = "other"
	}
	if !contains(connkit.Categories, o.Category) {
		return nil, fmt.Errorf("--category %q: use %s", o.Category, strings.Join(connkit.Categories, ", "))
	}
	if o.Title == "" {
		o.Title = Label(name)
	}
	title, err := quote(o.Title)
	if err != nil {
		return nil, err
	}
	req := []string{"rangka: '>=0.5'"}
	for _, r := range o.Requires {
		if err := CheckName("module", r); err != nil {
			return nil, fmt.Errorf("--requires: %w", err)
		}
		if r == name {
			return nil, fmt.Errorf("--requires: a module does not require itself")
		}
		v := o.Versions[r]
		if v == "" {
			v = "^1.0"
		}
		req = append(req, r+": '"+v+"'")
	}
	text := `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/module.json
# Module ` + name + ` (made by rangka new module, contract 0149). A module holds models (models/), flows (flows/),
# reports (reports/), roles (roles/) and tests (tests/). Start one of each with:
#   rangka new model <name> --module ` + name + `
#   rangka new flow <name> --module ` + name + ` --on <model>.created
#   rangka new report <name> --module ` + name + ` --model <model>
# A site uses it once its config.rk lists it (modules: {` + name + `: ^0.1}) and its plan in features.rk allows it,
# or once an app's modules: lists it.
name: ` + name + `
# semver: raise the minor for new fields and flows, the major when a site has to change with it
version: 0.1.0
# what the catalogue and the Console show; add en: for English (rangka translations missing lists what has none)
title: {id: ` + title + `}
summary: {id: ` + title + `}
# catalogue group: ` + strings.Join(connkit.Categories, ", ") + `
category: ` + o.Category + `
# the kernel version and the modules whose models this module links to, each with a version range
requires: {` + strings.Join(req, ", ") + `}
`
	return map[string]string{"module.rk": text}, nil
}

// ModelOptions are the choices of `rangka new model`.
type ModelOptions struct {
	Label       string // default Label(name)
	Site        bool   // a company model (<site>/models, contract 0016): the name starts with x_
	Submittable bool   // a document with draft, submitted and cancelled
}

// Model returns the text of models/<name>.rk.
func Model(name string, o ModelOptions) (string, error) {
	if err := CheckName("model", name); err != nil {
		return "", err
	}
	if o.Site && !strings.HasPrefix(name, "x_") {
		return "", fmt.Errorf("model name %q: a company model in the site starts with x_ (x_%s), contract 0016; pass --module <m> for a module's model", name, name)
	}
	if !o.Site && strings.HasPrefix(name, "x_") {
		return "", fmt.Errorf("model name %q: x_ is the prefix of company models in the site; a module's model takes a plain name", name)
	}
	if o.Label == "" {
		o.Label = Label(name)
	}
	label, err := quote(o.Label)
	if err != nil {
		return "", err
	}
	where := "a model of its module"
	if o.Site {
		where = "a company model (contract 0016): the site's own table, which a module upgrade never touches"
	}
	submit := ""
	if o.Submittable {
		submit = `# a document: saved as draft, then submitted (read-only) and maybe cancelled; flows can start on submitted
is_submittable: true
`
	}
	return `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
# Model ` + name + ` (made by rangka new model, contract 0149), ` + where + `.
# The example fields show the common types; rename, remove or add your own (field types: website/concepts/models).
name: ` + name + `
# the name people see; add en: for English
label: {id: ` + label + `}
` + submit + `# record names: without naming the kernel numbers records itself. A number series, e.g.:
# naming: ` + series(name) + `-{YYYY}-{#####}
# the field that names a record in links, lists and search
title_field: title
fields:
  - {name: title, type: data, label: {id: Judul}, required: true, in_list: true}
  # default: a CEL expression, evaluated when a record is created
  - {name: entry_date, type: date, label: {id: Tanggal}, default: today(), in_list: true}
  - name: status
    type: select
    label: {id: Status}
    default: "'open'"
    in_list: true
    options:
      - {value: open, label: {id: Terbuka}}
      - {value: done, label: {id: Selesai}}
  # money is integer rupiah
  - {name: amount, type: currency, label: {id: Nilai}}
  - {name: notes, type: text, label: {id: Catatan}}
  # a link to another model's record, e.g. a customer (its module must be in requires:):
  # - {name: customer, type: link, to: customer, label: {id: Pelanggan}}
# rules: checks on save, e.g.
# rules:
#   - {name: amount_not_negative, on: save, check: amount >= 0, message: {id: Nilai tidak boleh minus}}
views:
  list: {columns: [name, title, entry_date, status], sort: -entry_date}
  form:
    layout:
      - {section: {id: Umum}, fields: [title, entry_date, status, amount]}
      - {section: {id: Catatan}, fields: [notes]}
# permissions: who may read and change records. Without it every role has full access; e.g.
# permissions:
#   - {role: owner, read: true, create: true, write: true, delete: true}
`, nil
}

// series is a number series prefix for a model name: its first letters in upper case.
func series(name string) string {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimPrefix(name, "x_"), "_", ""))
	if len(s) > 3 {
		s = s[:3]
	}
	return s
}

// FlowOptions are the choices of `rangka new flow`.
type FlowOptions struct {
	Label    string
	On       string      // <model>.<event>; "" with Schedule
	Schedule string      // a cron; "" with On
	Model    *meta.Model // the model of On, or the one a scheduled flow looks at (may be nil then)
}

// Flow returns the text of flows/<name>.rk.
func Flow(name string, o FlowOptions) (string, error) {
	if err := CheckName("flow", name); err != nil {
		return "", err
	}
	if (o.On == "") == (o.Schedule == "") {
		return "", fmt.Errorf("a flow starts on an event or on a schedule: pass --on <model>.<event> or --schedule '<cron>'")
	}
	if o.Label == "" {
		o.Label = Label(name)
	}
	label, err := quote(o.Label)
	if err != nil {
		return "", err
	}
	head := `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
# Flow ` + name + ` (made by rangka new flow, contract 0149). Steps run in order, in one transaction, through the queue;
# every value is CEL. Steps: find, find_all, create, update, notify, call, set, if/then/else, for_each, wait, approve
# (website/concepts/flows).
name: ` + name + `
label: {id: ` + label + `}
`
	if o.Schedule != "" {
		if strings.ContainsAny(o.Schedule, "\n\r'") || len(strings.Fields(o.Schedule)) != 5 {
			return "", fmt.Errorf("--schedule %q: a cron of five fields, e.g. '0 8 * * 1-5'", o.Schedule)
		}
		text := head + `# cron in system.rk scheduler.timezone: minute hour day-of-month month day-of-week
schedule: '` + o.Schedule + `'
steps:
`
		if o.Model == nil {
			return text + `  # tell the owner in the app's notifications
  - {notify: owner, channel: in_app, template: {id: 'Pengingat terjadwal ` + strings.ReplaceAll(o.Label, "'", "''") + `'}}
`, nil
		}
		m := o.Model.Name
		where := ""
		if o.Model.IsSubmittable {
			where = `, where: "docstatus != 2"`
		}
		return text + `  # the records to look at (where: CEL over one record, e.g. "status == 'open'"), at most limit:
  - {find_all: ` + m + where + `, limit: 100, as: records}
  # every step may carry an if:; size() counts a list
  - if: size(records) > 0
    notify: owner
    channel: in_app
    template: {id: 'Ada {size(records)} ` + strings.ToLower(strings.ReplaceAll(Label(m), "'", "''")) + `'}
`, nil
	}
	model, event, ok := strings.Cut(o.On, ".")
	if !ok || !contains(Events, event) {
		return "", fmt.Errorf("--on %q: <model>.<event>, the event one of %s", o.On, strings.Join(Events, ", "))
	}
	if o.Model == nil || o.Model.Name != model {
		return "", fmt.Errorf("--on %q: model %s not found", o.On, model)
	}
	if (event == "submitted" || event == "cancelled") && !o.Model.IsSubmittable {
		return "", fmt.Errorf("--on %q: %s is not a document (is_submittable), so it is never %s", o.On, model, event)
	}
	text := head + `# the event: event.<field> holds the record as it was saved (on changed, before.<field> as it was before)
on: ` + o.On + `
`
	if event == "date" {
		f := firstField(o.Model, "date")
		if f == nil {
			return "", fmt.Errorf("--on %q: %s has no date field", o.On, model)
		}
		text += `# runs once a day for each record whose ` + f.Name + ` is offset_days from today (-3: three days before)
field: ` + f.Name + `
offset_days: 0
`
	}
	if event == "changed" {
		text += `# changed: only when one of these fields got another value (without fields: any field)
# fields: [status]
`
	}
	title := o.Model.TitleField
	if title == "" || o.Model.Field(title) == nil {
		title = "name"
	}
	text += "steps:\n"
	if event != "deleted" {
		text += `  # load the record (find: the first match; where is CEL over each record)
  - {find: ` + model + `, where: "name == event.name", as: record}
  # change it, e.g.: - {update: record, set: {status: "'done'"}}
  # tell people: a role (owner), a field naming a member, or an email
  - {notify: owner, channel: in_app, template: {id: '` + strings.ReplaceAll(Label(model), "'", "''") + ` {record.` + title + `}'}}
`
	} else {
		text += `  # the record is gone: event holds it as it was
  - {notify: owner, channel: in_app, template: {id: '` + strings.ReplaceAll(Label(model), "'", "''") + ` {event.name} dihapus'}}
`
	}
	return text, nil
}

// ReportOptions are the choices of `rangka new report`.
type ReportOptions struct {
	Label string
	Type  string // pivot (default) or query
	Model *meta.Model
}

// Report returns the text of reports/<name>.rk over one model.
func Report(name string, o ReportOptions) (string, error) {
	if err := CheckName("report", name); err != nil {
		return "", err
	}
	if o.Model == nil {
		return "", fmt.Errorf("a report reads a model: pass --model <model>")
	}
	if o.Type == "" {
		o.Type = "pivot"
	}
	if o.Label == "" {
		o.Label = Label(name)
	}
	label, err := quote(o.Label)
	if err != nil {
		return "", err
	}
	m := o.Model
	head := `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json
# Report ` + name + ` (made by rangka new report, contract 0149) over ` + m.Name + `. It runs as the viewer: their read
# grants, row scope and field visibility apply (contract 0120).
name: ` + name + `
label: {id: ` + label + `}
# roles: [owner]   # who may open it (the owner always can); without it everyone who may read ` + m.Name + `
`
	date, num := firstField(m, "date"), firstField(m, "currency", "int", "float", "percent")
	sel := firstField(m, "select", "link")
	switch o.Type {
	case "pivot":
		text := head + `# pivot: groups the records of one model into rows and columns with totals
type: pivot
model: ` + m.Name + `
`
		if m.IsSubmittable {
			text += "# filter: CEL over one record; only matching records count (docstatus 2: cancelled)\nfilter: docstatus != 2\n"
		} else {
			text += "# filter: CEL over one record; only matching records count, e.g. status == 'open'\n"
		}
		var rows, cols string
		switch {
		case date != nil:
			rows = date.Name + ":month"
			if sel != nil {
				cols = sel.Name
			}
		case sel != nil:
			rows = sel.Name
		case m.TitleField != "" && m.Field(m.TitleField) != nil:
			rows = m.TitleField
		default:
			f := firstField(m, "data")
			if f == nil {
				return "", fmt.Errorf("model %s has no date, select, link or data field to group by: write the report by hand", m.Name)
			}
			rows = f.Name
		}
		text += "# rows and columns: fields, a date field with its grain (:day, :week, :month, :quarter, :year)\nrows: [" + rows + "]\n"
		if cols != "" {
			text += "columns: [" + cols + "]\n"
		}
		vals := "count"
		if num != nil {
			vals += ", sum:" + num.Name
		}
		return text + "# values: count, or sum|avg|min|max:<number field>\nvalues: [" + vals + "]\n", nil
	case "query":
		title := m.TitleField
		if title == "" || m.Field(title) == nil {
			title = ""
		}
		cols := []string{"name"}
		colDefs := []string{"  - {name: name, label: {id: Nomor}, format: link, to: " + m.Name + "}"}
		if title != "" {
			cols = append(cols, title)
			colDefs = append(colDefs, "  - {name: "+title+", label: {id: "+mustQuote(fieldLabel(m.Field(title)))+"}}")
		}
		if date != nil {
			cols = append(cols, date.Name)
			colDefs = append(colDefs, "  - {name: "+date.Name+", label: {id: "+mustQuote(fieldLabel(date))+"}, format: date}")
		}
		if num != nil {
			f := map[string]string{"currency": "currency", "int": "int", "float": "number", "percent": "percent"}[num.Type]
			tot := ""
			if num.Type == "currency" || num.Type == "int" {
				tot = ", total: true"
			}
			colDefs = append(colDefs, "  - {name: "+num.Name+", label: {id: "+mustQuote(fieldLabel(num))+"}, format: "+f+tot+"}")
			cols = append(cols, num.Name)
		}
		text := head + `# query: one read-only SELECT over the models it lists, each under its own name, with :name parameters
type: query
models: [` + m.Name + `]
`
		var conds []string
		if m.IsSubmittable {
			conds = append(conds, "docstatus <> 2")
		}
		order := "name"
		if date != nil {
			text += `params:
  - {name: from_date, label: {id: Dari tanggal}, type: date, required: true, default: today}
`
			conds = append(conds, date.Name+" >= :from_date")
			order = date.Name + ", name"
		}
		text += "query: |\n  select " + strings.Join(cols, ", ") + "\n  from " + m.Name + "\n"
		if len(conds) > 0 {
			text += "  where " + strings.Join(conds, " and ") + "\n"
		}
		text += "  order by " + order + "\n"
		return text + "# columns: what the statement returns, in order, with how each is shown\ncolumns:\n" + strings.Join(colDefs, "\n") + "\n", nil
	}
	return "", fmt.Errorf("--type %q: pivot or query", o.Type)
}

func fieldLabel(f *meta.Field) string {
	if s := f.Label["id"]; s != "" {
		return s
	}
	return Label(f.Name)
}

func mustQuote(s string) string {
	q, err := quote(s)
	if err != nil {
		return "'" + Label("field") + "'"
	}
	return q
}

// firstField is the model's first stored field of one of the types (a computed field has no column for a query).
func firstField(m *meta.Model, types ...string) *meta.Field {
	for _, f := range m.Fields {
		if contains(types, f.Type) && f.Compute == "" {
			return f
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
