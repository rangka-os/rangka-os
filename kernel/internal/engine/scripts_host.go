package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/jsrt"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// scriptHost answers one run's rk.* calls (contract 0108 §3) through the engine, as the run's identity, in its unit
// of work's transaction. What a script can never do is refused here, whatever the validator saw: SQL (there is no
// call for it), submit, cancel or amend, a ledger or stock row, a workflow field, another org (every read and write
// is o.actor.Org's, under RLS), and for a runs: [form, server] script anything but the shared calls.
type scriptHost struct {
	o          *op
	s          *meta.Script
	t          scriptTrigger
	now        time.Time
	rows       int
	maxRows    int
	logBuf     strings.Builder
	logCut     bool
	connectors []string
	notices    int
}

// refused is a call a script may never make: it ends the run (jsrt.Fatal), so nothing half-done commits.
func refused(format string, args ...any) error {
	return &jsrt.Fatal{Err: fmt.Errorf(format, args...)}
}

func argStr(args []any, i int) string {
	if i < len(args) {
		if s, ok := args[i].(string); ok {
			return s
		}
	}
	return ""
}

func argMap(args []any, i int) map[string]any {
	if i < len(args) {
		if m, ok := args[i].(map[string]any); ok {
			return m
		}
	}
	return nil
}

// sharedCalls are the calls a runs: [form, server] script may make on the server too.
var sharedCalls = map[jsrt.Op]bool{jsrt.OpGet: true, jsrt.OpFind: true, jsrt.OpNow: true, jsrt.OpUser: true, jsrt.OpOrg: true, jsrt.OpTZ: true}

func (h *scriptHost) call(ctx context.Context, op jsrt.Op, args []any) (any, error) {
	o := h.o
	if h.s.Shared() && !sharedCalls[op] {
		return nil, refused("%s runs on the server only; a runs: [form, server] script calls only the shared calls (contract 0108 §2)", op)
	}
	switch op {
	case jsrt.OpGet:
		return h.get(argStr(args, 0), argStr(args, 1))
	case jsrt.OpFind:
		return h.find(argStr(args, 0), argStr(args, 1), argMap(args, 2))
	case jsrt.OpCreate:
		return h.create(argStr(args, 0), argMap(args, 1))
	case jsrt.OpUpdate:
		return h.update(argStr(args, 0), argStr(args, 1), argMap(args, 2))
	case jsrt.OpTransition:
		return h.transition(argStr(args, 0), argStr(args, 1), argStr(args, 2), argMap(args, 3))
	case jsrt.OpNotify:
		return h.notify(args)
	case jsrt.OpConnector:
		return h.connector(ctx, argStr(args, 0), argStr(args, 1), argMap(args, 2))
	case jsrt.OpNow:
		return h.now.UTC().Format("2006-01-02T15:04:05.000Z07:00"), nil
	case jsrt.OpUser:
		u := map[string]any{"id": o.actor.ID, "name": o.actor.UserName, "roles": append([]string{}, o.actor.Roles...), "outlets": append([]string{}, o.actor.Outlets...)}
		if h.t.caller != "" {
			u["caller"] = h.t.caller
		}
		return u, nil
	case jsrt.OpOrg:
		return map[string]any{"id": o.actor.Org}, nil
	case jsrt.OpTZ:
		loc := o.e.Location()
		_, off := h.now.In(loc).Zone()
		return map[string]any{"name": loc.String(), "offset_minutes": off / 60}, nil
	}
	return nil, fmt.Errorf("%s is not available on the server", op)
}

// readModel is model as the run may read it: installed, not a child table, and with some read grant.
func (h *scriptHost) readModel(model string) (*meta.Model, error) {
	m, err := h.o.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsChild {
		return nil, fmt.Errorf("%s rows are read through their parent document", model)
	}
	if !h.o.e.decide(h.o.actor, m, "read").maybe() {
		return nil, h.o.e.Deny(m.Name, "read")
	}
	return m, nil
}

// count adds n rows read and ends the run past its rows limit (contract 0108 §5).
func (h *scriptHost) count(n int) error {
	h.rows += n
	if h.maxRows > 0 && h.rows > h.maxRows {
		return jsrt.ErrRowsLimit
	}
	return nil
}

// get is rk.get: the record as the run's identity reads it (grant, row scope, field visibility), or null when it
// does not exist or that identity may not read it (the two are not told apart). A single (settings) model's record is
// rk.get(model) or rk.get(model, model); before its first save it is the model's defaults with _unsaved: true.
func (h *scriptHost) get(model, name string) (any, error) {
	o := h.o
	m, err := h.readModel(model)
	if err != nil {
		return nil, err
	}
	if err := h.count(1); err != nil {
		return nil, err
	}
	unsaved := false
	if m.Single && (name == "" || name == m.Name) { // a settings model (0112 §5): rk.get("pengaturan") is its one record
		name = m.Name
	}
	rec, err := o.load(m, name)
	if IsNotFound(err) && m.Single && name == m.Name { // before its first save: the defaults, as GET /r/<model> answers
		var issues []Issue
		if rec, issues = o.e.normalize(m, map[string]any{}, nil, true); len(issues) > 0 {
			return nil, validation(issues, nil)
		}
		o.prepare(m, rec, true)
		rec["name"], unsaved, err = m.Name, true, nil
	}
	if IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := o.e.Output(m, rec)
	if o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, m.Name, "read", out) != nil {
		return nil, nil
	}
	if o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, out, "read") != nil {
		return nil, nil
	}
	if err := h.access(Access{Action: "view", Model: m.Name, Name: name}); err != nil {
		return nil, err
	}
	res := map[string]any(o.e.Redact(o.actor, m, out))
	if unsaved {
		res["_unsaved"] = true
	}
	return res, nil
}

// access records a script's read of a sensitive model (contract 0123 x 0108): as the run's identity (the person of
// an event script, script:<name> (run_as <role>) of an api or schedule script), what: script, the script named in
// its data. An entry that cannot be written ends the run, as a refused read would (fail closed).
func (h *scriptHost) access(x Access) error {
	o := h.o
	if !o.e.Sensitive(x.Model) || o.dryRun {
		return nil
	}
	x.What = "script"
	if x.Data == nil {
		x.Data = map[string]any{}
	}
	x.Data["script"] = h.s.Name
	ctx := o.ctx
	if strings.HasPrefix(o.actor.ID, "script:") {
		src := sourceOf(ctx)
		src.Kind = "script"
		ctx = WithSource(ctx, src)
	}
	if err := o.e.RecordAccess(ctx, o.actor, x); err != nil {
		return &jsrt.Fatal{Err: err}
	}
	return nil
}

// findDefault is rk.find's limit when the script gives none.
const findDefault = 50

// find is rk.find(model, filter, {fields, limit, order}): the records the run's identity may read that match the
// CEL filter (with the 0088 budget), at most 200.
func (h *scriptHost) find(model, filter string, opts map[string]any) (any, error) {
	o := h.o
	m, err := h.readModel(model)
	if err != nil {
		return nil, err
	}
	limit := findDefault
	if f, ok := opts["limit"].(float64); ok && f > 0 {
		limit = int(min(f, jsrt.MaxFindLimit))
	}
	rows, err := o.e.matchingIn(o.ctx, o.tx, o.actor, m, ListOpts{Filter: filter})
	if err != nil {
		return nil, err
	}
	hidden := o.e.concealedFields(o.actor, m) // no order by a hidden or masked field (contracts 0027, 0143)
	if order, _ := opts["order"].(string); order != "" {
		key := strings.TrimPrefix(order, "-")
		if f := m.Field(key); (f != nil || key == "name") && !hidden[key] && (f == nil || !f.IsPassword()) {
			desc := strings.HasPrefix(order, "-")
			sort.SliceStable(rows, func(i, j int) bool {
				c := compareValues(rows[i][key], rows[j][key])
				if desc {
					return c > 0
				}
				return c < 0
			})
		}
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	if err := h.count(len(rows)); err != nil {
		return nil, err
	}
	if err := h.access(Access{Action: "list", Model: m.Name, Data: map[string]any{"rows": len(rows), "filter": filter}}); err != nil {
		return nil, err
	}
	var fields []string
	for _, f := range meta.AsList(opts["fields"]) {
		if s, ok := f.(string); ok {
			fields = append(fields, s)
		}
	}
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		r = o.e.Redact(o.actor, m, r)
		if len(fields) > 0 {
			p := map[string]any{"name": r["name"]}
			for _, f := range fields {
				if v, ok := r[f]; ok {
					p[f] = v
				}
			}
			out = append(out, p)
			continue
		}
		out = append(out, map[string]any(r))
	}
	return out, nil
}

// writeModel is model as a script may write it: not a ledger or stock row (append_only, contract 0026; posting stays
// with the lifecycle and stock:), and never from a script that also runs in the form.
func (h *scriptHost) writeModel(op, model string) (*meta.Model, error) {
	m, err := h.o.model(model)
	if err != nil {
		return nil, refused("%s: %v", op, err)
	}
	if m.IsVirtual() { // contract 0157 §5
		return nil, refused("%s: %s is a virtual model; it is read-only (contract 0157 §5)", op, model)
	}
	if m.AppendOnly {
		return nil, refused("%s: %s is a ledger; a script never writes a ledger or stock row (contract 0108 §3)", op, model)
	}
	return m, nil
}

// checkValues refuses values a script may never write: the workflow field (0107 §2), docstatus (no submit, cancel
// or amend) and the record's name.
func checkWriteValues(op string, m *meta.Model, values map[string]any) error {
	for _, k := range []string{"docstatus", "amended_from", "name"} {
		if _, ok := values[k]; ok {
			return refused("%s: a script cannot set %s; submit, cancel and amend stay with people (contract 0108 §3)", op, k)
		}
	}
	if wf := workflowField(m); wf != "" {
		if _, ok := values[wf]; ok {
			return refused("%s: %s is the workflow field of %s; only a transition moves it (contract 0108 §3)", op, wf, m.Name)
		}
	}
	return nil
}

// eventRecord reports whether model/name is the record whose save runs this before_save or validate script: it is
// changed through before_save's patch, never through rk.update.
func (h *scriptHost) eventRecord(model, name string) bool {
	return (h.s.On == meta.ScriptBeforeSave || h.s.On == meta.ScriptValidate) && h.t.model == model && h.t.record == name
}

// create is rk.create: a full engine create as the run's identity (rules, validation, permissions, row scope), in
// the same transaction. A refused create ends the run.
func (h *scriptHost) create(model string, values map[string]any) (any, error) {
	o := h.o
	m, err := h.writeModel("rk.create", model)
	if err != nil {
		return nil, err
	}
	if err := checkWriteValues("rk.create", m, values); err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]any{}
	}
	res, err := o.create(model, values, CreateOpts{authorize: true, Guard: true, client: true})
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.create %s: %w", model, err)}
	}
	return map[string]any(o.e.Redact(o.actor, m, res.Record)), nil
}

// update is rk.update: a full engine update as the run's identity. It refuses submitted records and workflow fields.
func (h *scriptHost) update(model, name string, values map[string]any) (any, error) {
	o := h.o
	m, err := h.writeModel("rk.update", model)
	if err != nil {
		return nil, err
	}
	if err := checkWriteValues("rk.update", m, values); err != nil {
		return nil, err
	}
	if h.eventRecord(model, name) {
		return nil, refused("rk.update: %s %s is the record being saved; return a patch from before_save instead", model, name)
	}
	cur, err := o.load(m, name)
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.update %s %s: %w", model, name, err)}
	}
	if m.IsSubmittable && toInt(cur["docstatus"]) != 0 {
		return nil, refused("rk.update: %s %s is submitted; a script changes drafts only (contract 0108 §3)", model, name)
	}
	res, err := o.update(model, name, values, true, true)
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.update %s %s: %w", model, name, err)}
	}
	return map[string]any(o.e.Redact(o.actor, m, res.Record)), nil
}

// transition is rk.transition: an auto: true transition (0107 §5), on a record the run's identity may read, that
// does not submit or cancel the document.
func (h *scriptHost) transition(model, name, transition string, values map[string]any) (any, error) {
	o := h.o
	m, err := h.writeModel("rk.transition", model)
	if err != nil {
		return nil, err
	}
	t, err := workflowTransition(m, transition)
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.transition: %w", err)}
	}
	if h.eventRecord(model, name) {
		return nil, refused("rk.transition: %s %s is the record being saved", model, name)
	}
	cur, err := o.load(m, name)
	if err == nil {
		out := o.e.Output(m, cloneRecord(cur))
		if err = o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, m.Name, "read", out); err == nil {
			err = o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, out, "read")
		}
	}
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.transition %s %s: %w", model, name, err)}
	}
	if from, to := transitionDocstatus(m, cur, t); from != to {
		return nil, refused("rk.transition: %s submits or cancels %s; submit, cancel and amend stay with people (contract 0108 §3)", transition, model)
	}
	res, err := o.transition(m, name, t, values, true)
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.transition %s %s: %w", model, name, err)}
	}
	out := map[string]any{"held": len(res.Held) > 0}
	if res.Record != nil {
		out["record"] = map[string]any(o.e.Redact(o.actor, m, res.Record))
	}
	return out, nil
}

// scriptNoticeMax is how many notices one run may raise; the org's per-minute budget (0066 §3) applies besides.
const scriptNoticeMax = 20

// notify is rk.notify(to, title, body): a notice through the kernel notice path (0066) to roles ("owner" or a role
// name) and members (e-mail addresses), with its budgets. An event script's notice is about its record: only those
// who may read it get it.
func (h *scriptHost) notify(args []any) (any, error) {
	o := h.o
	h.notices++
	if h.notices > scriptNoticeMax {
		return nil, refused("rk.notify: at most %d notices per run", scriptNoticeMax)
	}
	var targets []string
	if len(args) > 0 {
		switch v := args[0].(type) {
		case string:
			targets = []string{v}
		case []any:
			for _, t := range v {
				if s, ok := t.(string); ok {
					targets = append(targets, s)
				}
			}
		}
	}
	to := NoticeTo{}
	for _, t := range targets {
		switch {
		case t == "owner":
			to.Owner = true
		case strings.Contains(t, "@"):
			to.Emails = append(to.Emails, strings.ToLower(t))
		case t != "":
			to.Roles = append(to.Roles, t)
		}
	}
	if !to.Owner && len(to.Roles) == 0 && len(to.Emails) == 0 {
		return nil, errors.New("rk.notify: name a role, owner or a member's e-mail")
	}
	kind := "site." + h.s.Name
	if h.s.Unit != meta.SiteUnit {
		kind = "app." + h.s.Unit + "." + h.s.Name
	}
	ev := NoticeEvent{ID: fmt.Sprintf("script:%s:%s:%d", h.s.Name, h.t.runID, h.notices), Kind: kind, Severity: "info", To: to,
		Title: argStr(args, 1), Text: argStr(args, 2), Data: map[string]any{"script": h.s.Name}}
	var opt noticeOpts
	if h.t.model != "" && h.t.record != "" {
		ev.Link = "/app/#/r/" + h.t.model + "/" + h.t.record
		ev.Data["model"], ev.Data["name"] = h.t.model, h.t.record
		opt.record = &noticeRecord{model: h.t.model, name: h.t.record}
	}
	sent, err := o.emit(ev, opt)
	if err != nil {
		return nil, &jsrt.Fatal{Err: fmt.Errorf("rk.notify: %w", err)}
	}
	return map[string]any{"sent": sent}, nil
}

// connector is rk.connector(name, op, args): a declared connector's action (0002), for after_*, api and schedule
// scripts, with the connector runtime's egress policy, timeout, size cap and scrubbing. Its errors are the
// script's to catch: nothing was written in the transaction.
func (h *scriptHost) connector(ctx context.Context, name, action string, input map[string]any) (any, error) {
	o := h.o
	if h.s.On == meta.ScriptBeforeSave || h.s.On == meta.ScriptValidate {
		return nil, refused("rk.connector is for after_*, api and schedule scripts (contract 0108 §3)")
	}
	if o.dryRun {
		return nil, errors.New("rk.connector: no connector call in a preview")
	}
	if o.e.Scripts.Connector == nil {
		return nil, errors.New("rk.connector: connectors are not available in this kernel")
	}
	if _, ok := o.registry().Connectors[name]; !ok {
		return nil, fmt.Errorf("rk.connector: %s is not a declared connector", name)
	}
	if !containsStr(h.connectors, name) {
		h.connectors = append(h.connectors, name)
	}
	if input == nil {
		input = map[string]any{}
	}
	return o.e.Scripts.Connector(ctx, o.actor.Org, name, action, input)
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// log keeps rk.log and console.log lines, up to ScriptLogMax bytes per run.
func (h *scriptHost) log(_ context.Context, line string) {
	if h.logCut {
		return
	}
	if h.logBuf.Len()+len(line)+1 > ScriptLogMax {
		room := ScriptLogMax - h.logBuf.Len() - 1
		if room > 0 {
			h.logBuf.WriteString(strings.ToValidUTF8(line[:room], ""))
		}
		h.logBuf.WriteString("\n… (log cut at 16 KiB)")
		h.logCut = true
		return
	}
	h.logBuf.WriteString(line)
	h.logBuf.WriteByte('\n')
}

func (h *scriptHost) logText() string { return strings.TrimSuffix(h.logBuf.String(), "\n") }

// scrubText removes secrets from a text the run leaves behind: the connector secrets of every connector the run
// called (0002), then the kernel's redaction (registered secrets, credentials in URLs and key=value pairs).
func (h *scriptHost) scrubText(s string) string {
	if s == "" {
		return s
	}
	if f := h.o.e.Scripts.Scrubber; f != nil && len(h.connectors) > 0 {
		if sc := f(context.WithoutCancel(h.o.ctx), h.o.actor.Org, h.connectors); sc != nil {
			s = sc(s)
		}
	}
	return logx.RedactString(s)
}

// scrub scrubs a run's log and error before they are written (contract 0108 §7).
func (h *scriptHost) scrub(r *store.ScriptRun) {
	r.Log = h.scrubText(r.Log)
	r.Error = h.scrubText(r.Error)
}
