package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// SystemKeys are record keys the client cannot set.
var SystemKeys = map[string]bool{"name": true, "docstatus": true, "amended_from": true, "created_by": true, "created_at": true, "modified_at": true,
	"status": true, "idx": true, "parent": true, "parent_field": true}

// normalize keeps known fields (and x_ company fields) of input, coerced to their types. Missing fields stay
// missing so defaults can apply.
//
// client marks a write from outside the kernel (REST create and update, imports): read_only fields are not
// writable there, on the document and on its child rows. A client-sent read_only value is dropped, so a new
// record or row gets its default and a stored one keeps its value: a row keeps the read_only values of the
// stored row of the same name (base), and a row whose name is not among the stored rows is a new row (its
// name is dropped, so defaults apply). Hooks, automations and flows write read_only fields (client false).
func (e *Engine) normalize(m *meta.Model, input map[string]any, base store.Record, client bool) (store.Record, []Issue) {
	return e.normalizeIn(e.Reg(), m, input, base, client)
}

// normalizeIn is normalize against reg (a unit of work's pinned registry).
func (e *Engine) normalizeIn(reg *meta.Registry, m *meta.Model, input map[string]any, base store.Record, client bool) (store.Record, []Issue) {
	rec := store.Record{}
	for k, v := range base {
		rec[k] = v
	}
	var issues []Issue
	for k, v := range input {
		f := m.Field(k)
		if f == nil {
			if strings.HasPrefix(k, "x_") {
				rec[k] = v
			}
			continue
		}
		if SystemKeys[k] && f == nil {
			continue
		}
		if f.MoneyOf() != "" {
			continue // IDR twins are computed by the kernel; a client-sent value is ignored
		}
		if client && f.ReadOnly {
			continue // the stored value (base) or the default stays
		}
		if f.IsPassword() { // contract 0111 §2: "" keeps the stored hash, null clears, a new value is checked and hashed
			h, set, is := passwordIn(f, v)
			issues = append(issues, is...)
			if set {
				rec[k] = h
			}
			continue
		}
		if f.Type == "table" {
			cm := reg.Models[f.Of]
			if cm == nil {
				continue
			}
			stored := map[string]map[string]any{}
			for _, sr := range rows(base[k]) {
				if n := str(sr["name"]); n != "" {
					stored[n] = sr
				}
			}
			var out []any
			list, _ := v.([]any)
			if v != nil && list == nil {
				issues = append(issues, Issue{Field: k, Code: "bad_value", Message: f.Label.Text() + " harus berupa daftar baris"})
				continue
			}
			for i, rv := range list {
				row, _ := rv.(map[string]any)
				if row == nil {
					continue
				}
				nr, is := e.normalizeIn(reg, cm, row, nil, client)
				for j := range is { // the row's path, as checkValues reports it (a form points at the row)
					is[j].Field = fmt.Sprintf("%s.%d.%s", k, i, is[j].Field)
				}
				if n := str(row["name"]); n != "" {
					if sr, ok := stored[n]; client && ok {
						for _, cf := range cm.Fields {
							if cf.ReadOnly && cf.Type != "table" {
								if v, ok := sr[cf.Name]; ok {
									nr[cf.Name] = v
								}
							}
						}
						nr["name"] = n
					} else if !client {
						nr["name"] = n
					}
					if sr, ok := stored[n]; ok { // a password the row did not send keeps the stored row's hash
						for _, cf := range cm.Fields {
							if _, sent := nr[cf.Name]; cf.IsPassword() && !sent {
								nr[cf.Name] = sr[cf.Name]
							}
						}
					}
				}
				issues = append(issues, is...)
				out = append(out, map[string]any(nr))
			}
			if out == nil {
				out = []any{}
			}
			rec[k] = out
			continue
		}
		c, err := store.Coerce(f, v)
		if err != nil {
			issues = append(issues, Issue{Field: k, Code: "bad_value", Message: err.Error()})
			continue
		}
		rec[k] = c
	}
	return rec, issues
}

// prepare applies defaults (newOnly: only for a new record or new child rows), fills zero values and computes.
func (o *op) prepare(m *meta.Model, rec store.Record, isNew bool) {
	s := o.scope(m, rec)
	if isNew {
		s.applyDefaults()
	}
	for _, f := range m.Fields {
		if f.Type != "table" {
			continue
		}
		cm := o.registry().Models[f.Of]
		if cm == nil {
			continue
		}
		for _, row := range rows(rec[f.Name]) {
			cs := o.scope(cm, row)
			cs.parent = s
			if isNew || str(row["name"]) == "" {
				cs.applyDefaults()
			}
			fill(cm, row)
		}
	}
	fill(m, rec)
	s.fillRates() // contract 0159 §4: an empty rate of a foreign-currency document from the org's exchange rates
	pins, drift := o.pins, o.drift && !o.driftDone
	o.pins, o.drift = nil, false
	if pins == nil {
		s.compute()
		o.settleMoney(m, rec)
		return
	}
	// a device write's own document (contract 0058 §10): the kernel's values in shadow, the device's stored
	var shadow store.Record
	if drift {
		shadow = cloneRecord(rec)
		o.scope(m, shadow).compute()
	}
	s.pins = pins
	s.compute()
	o.settleMoney(m, rec)
	if drift {
		o.driftDone = true
		o.recordDrift(pins, rec, shadow, "")
	}
}

// check runs rules (on save, or on submit = submit + save rules), required fields, required_if and the field checks
// of contract 0111 §5, min_rows (submit; a client save checks it in create and update), link targets and select options.
func (o *op) check(m *meta.Model, rec store.Record, on string) (errs, warns []Issue, err error) {
	s := o.scope(m, rec)
	var req []Issue
	for _, f := range m.Fields {
		v := rec[f.Name]
		if f.Required && (missing(v) || f.Type == "multilink" && len(store.MultilinkNames(v)) == 0) { // a multilink: at least one name (contract 0115 §3)
			lbl := f.Label.Text()
			if lbl == "" {
				lbl = f.Name
			}
			req = append(req, Issue{Field: f.Name, Code: "required", Message: lbl + " wajib diisi"})
		}
	}
	req = append(req, o.fieldChecks(m, rec, s, "", "")...) // contract 0111 §5: required_if and the value checks
	if on == "submit" {
		errs = append(errs, minRows(m, rec, nil)...)
	}
	errs = append(req, errs...)
	for _, r := range m.Rules {
		if r.On != on && !(on == "submit" && r.On == "save") {
			continue
		}
		v, e := s.eval(r.Check)
		// a rule that cannot be evaluated counts as failed (fail closed): a guard on money or stock must not pass
		// because its expression broke on this record (audit cel-emvco F5). The issue says it could not be checked.
		if e != nil || !cel.Truthy(v) {
			is := Issue{Rule: r.Name, Code: "rule", Message: r.Message.Text()}
			if e != nil {
				is.Code = "rule_error"
				// the CEL error is logged, not sent: its text can carry values of records the caller may not read
				o.e.Log("rule %s.%s could not be evaluated on %v: %v", m.Name, r.Name, rec["name"], e)
				is.Message = strings.TrimSpace(r.Message.Text() + " (aturan " + r.Name + " tidak bisa diperiksa)")
			}
			if r.Level == "warn" {
				warns = append(warns, is)
			} else {
				errs = append(errs, is)
			}
		}
	}
	errs = o.overrideRules(m, errs) // a device write's rule failures go to head office (contract 0058 §10)
	more, err := o.checkValues(m, rec, "")
	errs = append(errs, more...)
	return append(errs, s.checkMoney("", "", "", map[string]bool{})...), warns, err
}

// checkExpect compares the locked record with the caller's precondition (UpdateIf).
func (o *op) checkExpect(m *meta.Model, cur store.Record) error {
	keys := make([]string, 0, len(o.expect))
	for k := range o.expect {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := m.Field(k)
		if f == nil || o.e.FieldConcealed(o.actor, m, f) { // a masked value cannot be compared either (contract 0143)
			return badRequest("_if: " + k + " is not a field of " + m.Name + " the caller can compare")
		}
		if f.Type == "table" { // contract 0077 §1: {row name: {child field: value}}
			if err := o.checkExpectRows(f, cur[k], o.expect[k]); err != nil {
				return err
			}
			continue
		}
		got := cur[k]
		if got == nil {
			got = store.Zero(f)
		}
		if !cel.Equal(got, o.expect[k]) {
			return conflict("precondition_failed", "Data ini sudah diubah di perangkat lain ("+labelOr(f)+"). Muat ulang lalu coba lagi.")
		}
	}
	return nil
}

// checkExpectRows compares the stored rows of a table field with a precondition {row name: {child field: value}}
// (contract 0077 §1): every named row must exist, every named child field must hold the value, and every stored row
// must be named (a row another device added since the caller loaded the record is a conflict, not a silent delete by
// a PATCH that rewrites the table). A field the caller cannot see is refused like a document field.
func (o *op) checkExpectRows(f *meta.Field, stored any, want any) error {
	cm := o.registry().Models[f.Of]
	byRow, ok := want.(map[string]any)
	if cm == nil || !ok {
		return badRequest("_if: " + f.Name + " takes {row name: {field: value}}")
	}
	have := map[string]map[string]any{}
	for _, r := range rows(stored) {
		have[str(r["name"])] = r
	}
	names := make([]string, 0, len(byRow))
	for n := range byRow {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fields, ok := byRow[n].(map[string]any)
		if !ok {
			return badRequest("_if: " + f.Name + "." + n + " takes {field: value}")
		}
		row, found := have[n]
		if !found {
			return conflict("precondition_failed", "Data ini sudah diubah di perangkat lain ("+labelOr(f)+"). Muat ulang lalu coba lagi.")
		}
		ks := make([]string, 0, len(fields))
		for k := range fields {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			cf := cm.Field(k)
			if cf == nil || cf.Type == "table" || o.e.FieldConcealed(o.actor, cm, cf) {
				return badRequest("_if: " + f.Name + "." + k + " is not a field of " + cm.Name + " the caller can compare")
			}
			got, want := row[k], fields[k]
			if got == nil {
				got = store.Zero(cf)
			}
			if want == nil { // a row field the device never had a value for (null) is its zero value
				want = store.Zero(cf)
			}
			if !cel.Equal(got, want) {
				return conflict("precondition_failed", "Data ini sudah diubah di perangkat lain ("+labelOr(f)+"). Muat ulang lalu coba lagi.")
			}
		}
	}
	for n := range have {
		if _, named := byRow[n]; !named {
			return conflict("precondition_failed", "Data ini sudah diubah di perangkat lain ("+labelOr(f)+"). Muat ulang lalu coba lagi.")
		}
	}
	return nil
}

// cancelRules evaluates the rules with on: cancel over the submitted record (fail closed, like check). Required
// fields, rows and other rules are not checked again: the record was valid when it was submitted.
func (o *op) cancelRules(m *meta.Model, rec store.Record) (errs, warns []Issue) {
	var s *scope
	for _, r := range m.Rules {
		if r.On != "cancel" {
			continue
		}
		if s == nil {
			s = o.scope(m, rec)
		}
		v, e := s.eval(r.Check)
		if e != nil || !cel.Truthy(v) {
			is := Issue{Rule: r.Name, Code: "rule", Message: r.Message.Text()}
			if e != nil {
				is.Code = "rule_error"
				o.e.Log("rule %s.%s could not be evaluated on %v: %v", m.Name, r.Name, rec["name"], e)
				is.Message = strings.TrimSpace(r.Message.Text() + " (aturan " + r.Name + " tidak bisa diperiksa)")
			}
			if r.Level == "warn" {
				warns = append(warns, is)
			} else {
				errs = append(errs, is)
			}
		}
	}
	return errs, warns
}

// minRows reports the table fields of rec with fewer rows than their min_rows. only limits the check to
// some table fields (nil: all of them).
func minRows(m *meta.Model, rec store.Record, only func(field string) bool) []Issue {
	var errs []Issue
	for _, f := range m.Fields {
		if f.Type != "table" || f.MinRows <= 0 || (only != nil && !only(f.Name)) {
			continue
		}
		if len(rows(rec[f.Name])) < f.MinRows {
			errs = append(errs, Issue{Field: f.Name, Code: "min_rows", Message: fmt.Sprintf("Tambahkan minimal %d baris %s", f.MinRows, strings.ToLower(labelOr(f)))})
		}
	}
	return errs
}

func (o *op) checkValues(m *meta.Model, rec store.Record, prefix string) ([]Issue, error) {
	var errs []Issue
	for _, f := range m.Fields {
		v := str(rec[f.Name])
		switch f.Type {
		case "link":
			if v == "" {
				continue
			}
			tm := o.registry().Model(f.To)
			if tm == nil || tm.IsVirtual() { // contract 0157 §5: a link into a virtual model is a plain value
				continue
			}
			// for key share (contract 0106 §6): a delete of the target waits for this save and then sees its link
			ok, err := store.LockForKey(o.ctx, o.tx, o.actor.Org, tm.Name, v)
			if err != nil {
				return nil, err
			}
			if !ok {
				errs = append(errs, Issue{Field: prefix + f.Name, Code: "link_not_found", Message: fmt.Sprintf("%s: %s %s tidak ditemukan", labelOr(f), tm.Label.Text(), v)})
				continue
			}
			is, err := o.treeLinkIssue(m, f, tm, v, prefix+f.Name) // contract 0112 §3: groups take no postings
			if err != nil {
				return nil, err
			}
			if is != nil {
				errs = append(errs, *is)
			}
		case "dynamic_link": // contract 0142 §2: into the model the row's select picks
			is, err := o.dynamicLinkIssue(m, rec, f, prefix+f.Name)
			if err != nil {
				return nil, err
			}
			if is != nil {
				errs = append(errs, *is)
			}
		case "multilink":
			tm := o.registry().Model(f.To)
			names := store.MultilinkNames(rec[f.Name])
			if tm == nil || tm.IsVirtual() || len(names) == 0 {
				continue
			}
			if len(names) > store.MultilinkMax {
				errs = append(errs, Issue{Field: prefix + f.Name, Code: "multilink_too_many", Message: fmt.Sprintf("%s: maksimal %d pilihan", labelOr(f), store.MultilinkMax)})
				continue
			}
			for _, n := range names {
				// each target is held for key share like a link's (contract 0106 §6, 0115 §3)
				ok, err := store.LockForKey(o.ctx, o.tx, o.actor.Org, tm.Name, n)
				if err != nil {
					return nil, err
				}
				if !ok {
					errs = append(errs, Issue{Field: prefix + f.Name, Code: "link_not_found", Message: fmt.Sprintf("%s: %s %s tidak ditemukan", labelOr(f), tm.Label.Text(), n)})
				}
			}
		case "select":
			if v != "" && f.Option(v) == nil {
				errs = append(errs, Issue{Field: prefix + f.Name, Code: "bad_option", Message: fmt.Sprintf("%s: pilihan %q tidak ada", labelOr(f), v)})
			}
		case "table":
			cm := o.registry().Models[f.Of]
			if cm == nil {
				continue
			}
			for i, row := range rows(rec[f.Name]) {
				var req []Issue
				for _, cf := range cm.Fields {
					if cf.Required && missing(row[cf.Name]) {
						req = append(req, Issue{Field: fmt.Sprintf("%s%s.%d.%s", prefix, f.Name, i, cf.Name), Code: "required",
							Message: fmt.Sprintf("%s baris %d: %s wajib diisi", labelOr(f), i+1, labelOr(cf))})
					}
				}
				rs := o.scope(cm, row)
				rs.parent = o.scope(m, rec)
				req = append(req, o.fieldChecks(cm, row, rs, fmt.Sprintf("%s%s.%d.", prefix, f.Name, i), fmt.Sprintf("%s baris %d: ", labelOr(f), i+1))...)
				errs = append(errs, req...)
				more, err := o.checkValues(cm, row, fmt.Sprintf("%s%s.%d.", prefix, f.Name, i))
				if err != nil {
					return nil, err
				}
				errs = append(errs, more...)
			}
		}
	}
	return errs, nil
}

func labelOr(f *meta.Field) string {
	if l := f.Label.Text(); l != "" {
		return l
	}
	return f.Name
}

var uniqRe = regexp.MustCompile(`^r_[a-z0-9_]+?_([a-z0-9_]+)_uniq$`)

// dbIssue turns a unique violation into a validation error, and a tree write the store refused into the parent
// field's (contract 0112 §2).
func dbIssue(m *meta.Model, err error) error {
	if te := treeIssue(m, err); te != nil {
		return te
	}
	var pe *pg.Error
	if errors.As(err, &pe) && pe.Code == "23505" && m.Single && (pe.Constraint == store.SingleIndex(m.Name) || pe.Constraint == store.TableName(m.Name)+"_pkey") {
		return singleExists(m) // contract 0112 §5: one record per organisation
	}
	if errors.As(err, &pe) && pe.Code == "23505" {
		field := ""
		if mm := uniqRe.FindStringSubmatch(pe.Constraint); mm != nil {
			field = strings.TrimPrefix(pe.Constraint, store.TableName(m.Name)+"_")
			field = strings.TrimSuffix(field, "_uniq")
		}
		msg := "Nilai ini sudah dipakai"
		if f := m.Field(field); f != nil {
			msg = labelOr(f) + " sudah dipakai oleh data lain"
		}
		if pe.Constraint == store.TableName(m.Name)+"_pkey" {
			field, msg = "name", "Nama ini sudah dipakai"
		}
		return &ValidationError{Errors: []Issue{{Field: field, Code: "unique", Message: msg}}, Warnings: []Issue{}}
	}
	return err
}

func validation(errs, warns []Issue) *ValidationError {
	if errs == nil {
		errs = []Issue{}
	}
	if warns == nil {
		warns = []Issue{}
	}
	return &ValidationError{Errors: errs, Warnings: warns}
}

// Output decorates a record for clients: derived status for submittable models.
func (e *Engine) Output(m *meta.Model, rec store.Record) store.Record {
	if st := Status(m, rec, e.Today()); st != "" {
		rec["status"] = st
	}
	return rec
}

// CreateOpts tune Create.
type CreateOpts struct {
	KeepName  bool // use input["name"] (seeding, imports)
	Docstatus int64
	authorize bool // check create on the new record (public entry points; hooks run inside an allowed op)
	Guard     bool // check the new record against the actor's row scope (public Create, not automations)
	client    bool // a client write (public Create, imports): read_only fields are dropped, min_rows is checked
}

// Result of a write: the record and any warnings. Held is set when the verb waits for approval (0007);
// Approvals then lists every request of the call.
type Result struct {
	Record    store.Record
	Warnings  []Issue
	Held      bool             `json:"-"`
	Approvals []store.Approval `json:"-"`
}

// appendOnly refuses a write to a ledger row (contract 0026): it is never edited or deleted, by anyone, and only
// flows, hooks and seed create it; the correction is a reversing row written when the source document is cancelled.
func appendOnly(m *meta.Model) error {
	return conflict("append_only", "Baris "+strings.ToLower(m.Label.Text())+" dicatat otomatis dari dokumen sumbernya dan tidak bisa dibuat, diubah, atau dihapus manual. Untuk koreksi, batalkan dokumen sumbernya.")
}

// Create saves a new record: defaults, compute, save rules, name (DRAFT-xxxxx for submittable models).
// The actor needs create, decided on the new record after defaults.
func (e *Engine) Create(ctx context.Context, a Actor, model string, input map[string]any) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		if lock := insertLockFor(ctx, model); lock != nil { // first in the transaction (WithInsertLock)
			if err := lock(o.ctx, o.tx); err != nil {
				return err
			}
		}
		o.deviceCreate = deviceWriteFor(ctx, model) != nil
		o.insertCheck = insertCheckFor(ctx, model)
		res, err = o.create(model, input, CreateOpts{authorize: true, Guard: true, client: true})
		return err
	})
	return e.redactResult(a, model, res), err
}

func (o *op) create(model string, input map[string]any, opts CreateOpts) (*Result, error) {
	own := o.deviceCreate // the device write's own record: the first create of the unit (Engine.Create)
	o.deviceCreate = false
	check := o.insertCheck // contract 0130 §4: only the record Engine.Create itself makes
	o.insertCheck = nil
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsChild {
		return nil, badRequest(model + " rows are saved through their parent document")
	}
	if m.IsVirtual() { // contract 0157 §5: read-only for everyone
		return nil, virtualReadOnly(m)
	}
	if m.AppendOnly && (opts.client || o.manualRun) {
		return nil, appendOnly(m)
	}
	if err := o.lockTree(m); err != nil { // contract 0112 §2: before any row lock
		return nil, err
	}
	// contract 0107 §2: the workflow field as sent, read before read_only and hidden fields are dropped
	wfSent := workflowSent(m, input)
	if opts.client { // contract 0027: a client (form, import) does not set a field hidden from it
		input = o.e.dropHiddenIn(o.registry(), o.actor, m, input)
	}
	rec, issues := o.e.normalizeIn(o.registry(), m, input, nil, opts.client)
	if len(issues) > 0 {
		return nil, validation(issues, nil)
	}
	workflowFillInitial(m, rec)
	// the device write's own document of a naming_on: device model (contract 0058 §10): its money is the device's
	// and its rule failures go to head office
	paid := own && m.NamingOn == "device" && deviceWriteFor(o.ctx, m.Name) != nil
	if dw := deviceWriteFor(o.ctx, m.Name); paid && dw.Money != nil {
		o.pins, o.drift = o.visiblePins(m, dw.Money), true
	}
	o.prepare(m, rec, true)
	if opts.authorize {
		if err := o.authorize(m, "create", rec); err != nil {
			return nil, err
		}
	}
	// after the grant, so a caller who may not create learns nothing from the field lock (contract 0107 §2)
	if err := o.workflowSentLocked(m, wfSent, workflowInitial(m), true, false); err != nil {
		return nil, err
	}
	if err := o.workflowCreateGate(m, rec); err != nil {
		return nil, err
	}
	if err := o.deviceLinks(m, rec); err != nil {
		return nil, err
	}
	if rec, err = o.beforeSave(m, rec, nil); err != nil { // contract 0108: before_save scripts patch the record
		return nil, err
	}
	o.override = paid
	errs, warns, err := o.check(m, rec, "save")
	o.override = false
	if err != nil {
		return nil, err
	}
	if opts.client { // a client cannot save a document with fewer rows than min_rows; a hook's draft may start empty
		errs = append(errs, minRows(m, rec, nil)...)
		more, err := o.checkAttachFields(m, rec, nil, "")
		if err != nil {
			return nil, err
		}
		errs = append(errs, more...)
	}
	if len(errs) > 0 {
		return nil, validation(errs, warns)
	}
	if err := o.validateScripts(m, rec, nil); err != nil { // contract 0108: after the declared checks passed
		return nil, err
	}
	if opts.Guard {
		if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, "create"); err != nil {
			return nil, err
		}
	}
	rec["created_by"] = o.actor.ID
	switch {
	case m.Single: // contract 0112 §5: the one record is named after its model
		rec["name"] = m.Name
		if ok, err := store.Exists(o.ctx, o.tx, o.actor.Org, m.Name, m.Name); err != nil {
			return nil, err
		} else if ok {
			return nil, singleExists(m)
		}
	case opts.KeepName && str(input["name"]) != "":
		rec["name"] = str(input["name"])
	case m.IsSubmittable:
		rec["name"] = "DRAFT-" + store.RandomName(5)
	default:
		n, err := o.docName(m, rec, own)
		if err != nil {
			return nil, err
		}
		rec["name"] = n
	}
	if m.IsSubmittable {
		rec["docstatus"] = opts.Docstatus
		if opts.KeepName {
			rec["amended_from"] = str(input["amended_from"])
		}
	}
	if err := o.planOutlet(m, nil, rec); err != nil {
		return nil, err
	}
	if d := o.actor.Device; d != nil && m.NamingOn == "device" { // the device it was made on (contract 0058 §6)
		rec["created_device"] = d.ID
	}
	if m.Tree != nil { // contract 0112 §2: no loop through the name just given, no tree deeper than the limit
		if cyc, err := store.TreeCycle(o.ctx, o.tx, o.actor.Org, m, str(rec["name"]), str(rec[m.Tree.Parent])); err != nil {
			return nil, dbIssue(m, err)
		} else if cyc {
			return nil, dbIssue(m, store.ErrTreeCycle)
		}
	}
	if check != nil {
		if err := check(o.ctx, o.tx); err != nil {
			return nil, err
		}
	}
	err = store.Insert(o.ctx, o.tx, o.registry(), o.actor.Org, m, rec)
	delete(rec, "created_device")
	if err != nil {
		return nil, dbIssue(m, err)
	}
	o.version(m, "created", nil, rec)
	if err := o.event(m, rec, "created"); err != nil {
		return nil, err
	}
	if err := o.automations(m, nil, rec, "created"); err != nil {
		return nil, err
	}
	ran, err := o.recordFlows(m, nil, rec, "created")
	if err != nil {
		return nil, err
	}
	if err := o.afterScripts(m, rec, nil, meta.ScriptAfterSave); err != nil { // contract 0108
		return nil, err
	}
	if ran || len(o.registry().ScriptsOn(m.Name, meta.ScriptAfterSave)) > 0 { // a flow or script may have written it
		if rec, err = o.load(m, str(rec["name"])); err != nil {
			return nil, err
		}
	}
	return &Result{Record: o.e.Output(m, rec), Warnings: warns}, nil
}

// Get loads a record the actor may read.
func (e *Engine) Get(ctx context.Context, a Actor, model, name string) (store.Record, error) {
	return e.GetFor(ctx, a, model, name, "read")
}

// GetFor is Get that also authorizes action (print, attachments, ...) on the stored record before it is redacted:
// a grant's if: may read a field hidden from the caller (a member's payslip grant reads payroll_run, contract 0074),
// so deciding on the redacted copy would refuse what the grant allows.
func (e *Engine) GetFor(ctx context.Context, a Actor, model, name, action string) (store.Record, error) {
	return e.getFor(ctx, a, model, name, action, false)
}

// GetShared is Get for the record read itself (GET /r/{model}/{name}, MCP rangka_get_record): when the role's grant or
// row scope refuses, a live share of exactly this record to the caller lets it through (contract 0151 §4.2). Every
// other read of a record (its history, timeline, attachments, prints, links) keeps using Get.
func (e *Engine) GetShared(ctx context.Context, a Actor, model, name string) (store.Record, error) {
	return e.getFor(ctx, a, model, name, "read", true)
}

func (e *Engine) getFor(ctx context.Context, a Actor, model, name, action string, share bool) (store.Record, error) {
	m, err := e.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsVirtual() { // contract 0157 §2.4
		return e.getVirtual(ctx, a, m, name, action)
	}
	rec, err := store.Get(ctx, e.DB, e.Reg(), a.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound(model + " " + name)
	}
	if err != nil {
		return nil, err
	}
	e.refreshClock(ctx, a, m, rec, true, nil)
	rec = e.Output(m, rec)
	if share {
		// the role's grant and row scope, else a live share of exactly this record (contract 0151 §4.2)
		if err := e.readGrantOrShare(e.Reg(), ctx, e.DB, nil, a, m, rec); err != nil {
			return nil, err
		}
	} else {
		if err := e.authorize(ctx, e.DB, nil, a, m.Name, "read", rec); err != nil {
			return nil, err
		}
		if err := e.Guard(ctx, a, m.Name, rec, "read"); err != nil {
			return nil, err
		}
	}
	if action != "read" {
		if err := e.Authorize(ctx, a, m.Name, action, rec); err != nil {
			return nil, err
		}
	}
	return e.Redact(a, m, rec), nil
}

// lockLoad loads a record with its row locked until the transaction ends (select … for update). Submit,
// cancel, update and actions use it, so a hook writing the same row in another transaction (an allocation
// raising paid_amount) is either seen or waits; the full-record write that follows cannot lose it.
//
// The record's advisory lock (approvals' lockRecord) is taken first, so every path locks in the same order,
// advisory lock then row: a re-submit of a held document racing its Approve (which locks the record, then the
// approval, then the row) queues instead of deadlocking.
func (o *op) lockLoad(m *meta.Model, name string) (store.Record, error) {
	if err := o.lockRecord(m.Name, name); err != nil {
		return nil, err
	}
	rec, err := store.GetForUpdate(o.ctx, o.tx, o.registry(), o.actor.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound(m.Name + " " + name)
	}
	return rec, err
}

func (o *op) load(m *meta.Model, name string) (store.Record, error) {
	rec, err := store.Get(o.ctx, o.tx, o.registry(), o.actor.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound(m.Name + " " + name)
	}
	return rec, err
}

// Update merges patch into a draft (or non-submittable) record, recomputes and runs save rules. The actor
// needs write on the stored record and on the record after the patch.
func (e *Engine) Update(ctx context.Context, a Actor, model, name string, patch map[string]any) (*Result, error) {
	return e.UpdateIf(ctx, a, model, name, patch, nil)
}

// UpdateDraft is Update for a bulk edit (contract 0119 §3): under the record's row lock, after the write grant and
// the row scope, a submittable record that is no longer a draft is 409 not_draft. Every other check is Update's.
func (e *Engine) UpdateDraft(ctx context.Context, a Actor, model, name string, patch map[string]any) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		o.draftOnly = true
		res, err = o.update(model, name, patch, true, true)
		return err
	})
	return e.redactResult(a, model, res), err
}

// UpdateIf is Update that first checks, under the record's row lock, that every field of expect holds that value
// (contract 0030 §2 queue: a step or its undo never overwrites a change another device made meanwhile). A
// mismatch is 409 precondition_failed; a field the caller cannot see or that does not exist is 400.
func (e *Engine) UpdateIf(ctx context.Context, a Actor, model, name string, patch, expect map[string]any) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		o.expect = expect
		res, err = o.update(model, name, patch, true, true)
		return err
	})
	return e.redactResult(a, model, res), err
}

// update merges patch into a record. authorize checks write on the stored and the patched record (public
// Update, flow steps); guard marks the public Update: both records are checked against the actor's row scope,
// read_only fields of the patch are dropped and a table sent in the patch must keep min_rows rows.
// Automations and hooks pass false for both.
func (o *op) update(model, name string, patch map[string]any, authorize, guard bool) (*Result, error) {
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsVirtual() { // contract 0157 §5
		return nil, virtualReadOnly(m)
	}
	if m.AppendOnly {
		return nil, appendOnly(m)
	}
	if err := o.lockTree(m); err != nil { // contract 0112 §2: before the row lock
		return nil, err
	}
	cur, err := o.lockLoad(m, name)
	if err != nil {
		if o.stamp != "" && IsNotFound(err) {
			// the previewed record was renamed, merged away or deleted since the preview (contract 0132 x 0124)
			o.stamp = ""
			return nil, conflict("import_stale", "Data ini berubah sejak pratinjau; unggah ulang file")
		}
		return nil, err
	}
	curStamp := ""
	if o.stamp != "" { // the stored record as loaded, before anything below reads it (contract 0132 §5)
		curStamp = RecordStamp(cur)
	}
	// contract 0107 §2: the workflow field as sent, read before keepHidden restores a hidden field
	wfSent := workflowSent(m, patch)
	if guard { // contract 0027: a client save keeps the stored values of fields hidden from it, rows included
		patch = o.e.keepHiddenIn(o.registry(), o.actor, m, patch, cur)
	}
	// a public update the role's grant or row scope refuses may still go through a live write share of exactly this
	// record (contract 0151 §4.2); the checks after the patch then hold by the same share
	viaShare := false
	shared := func(err error) bool {
		return authorize && guard && isPermissionErr(err) && o.e.shareAllows(o.ctx, o.tx, o.actor, m, name, "write")
	}
	if authorize {
		if err := o.authorize(m, "write", o.e.Output(m, copyRecord(cur))); err != nil {
			if !shared(err) {
				return nil, err
			}
			viaShare = true
		}
	}
	if guard && !viaShare {
		if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, cur, "update"); err != nil {
			if !shared(err) {
				return nil, err
			}
			viaShare = true
		}
	}
	// an import updates the record it previewed (contract 0132 §5), told after the grant and the row scope
	if o.stamp != "" {
		stamp := o.stamp
		o.stamp = "" // flows the update starts write without it
		if curStamp != stamp {
			return nil, conflict("import_stale", "Data ini berubah sejak pratinjau; unggah ulang file")
		}
	}
	// a bulk edit changes drafts only (contract 0119 §3), told after the grant and the row scope like the state below
	if o.draftOnly {
		o.draftOnly = false // flows the update starts write as usual
		if m.IsSubmittable && toInt(cur["docstatus"]) != 0 {
			return nil, conflict("not_draft", "Data ini sudah bukan draf")
		}
	}
	// after the grant and the row scope, so the answer cannot tell an outsider the stored state (contract 0107 §2)
	if err := o.workflowSentLocked(m, wfSent, str(cur[workflowField(m)]), false, guard); err != nil {
		return nil, err
	}
	if o.expect != nil {
		if err := o.checkExpect(m, cur); err != nil {
			return nil, err
		}
		o.expect = nil // flows the update starts write without the precondition
	}
	// a submitted record stays immutable, unless its workflow state leaves fields editable (contract 0107 §4)
	if m.IsSubmittable && toInt(cur["docstatus"]) != 0 && !o.workflowSubmittedSave(m, cur) {
		return nil, conflict("immutable", "Dokumen yang sudah diajukan tidak bisa diubah; batalkan lalu ubah (amend)")
	}
	rec, issues := o.e.normalizeIn(o.registry(), m, patch, cur, guard)
	if guard { // contract 0111 §6: a field whose read_only_if holds on the stored record keeps its value
		issues = append(issues, o.readOnlyIfChanged(m, cur, rec)...)
	}
	if len(issues) > 0 {
		return nil, validation(issues, nil)
	}
	if err := o.workflowSaveGate(m, cur, rec); err != nil {
		return nil, err
	}
	o.prepare(m, rec, false)
	// a submitted workflow state's editable fields may not move money through a recompute (contract 0107 §4)
	if m.Workflow != nil && m.IsSubmittable && toInt(cur["docstatus"]) == 1 {
		if err := o.sensitiveMoved(m, m.WorkflowState(str(cur[m.Workflow.Field])), cur, rec); err != nil {
			return nil, err
		}
	}
	if authorize && !viaShare { // write must also hold after the patch (no handing a record to someone else)
		if err := o.authorize(m, "write", o.e.Output(m, copyRecord(rec))); err != nil {
			return nil, err
		}
	}
	if err := o.deviceLinks(m, rec); err != nil {
		return nil, err
	}
	if rec, err = o.beforeSave(m, rec, cur); err != nil { // contract 0108: before_save scripts patch the record
		return nil, err
	}
	errs, warns, err := o.check(m, rec, "save")
	if err != nil {
		return nil, err
	}
	if guard { // a client patch that sends a table must leave at least min_rows rows in it
		errs = append(errs, minRows(m, rec, func(f string) bool { _, sent := patch[f]; return sent })...)
		more, err := o.checkAttachFields(m, rec, cur, name)
		if err != nil {
			return nil, err
		}
		errs = append(errs, more...)
		errs = append(errs, checkSetOnce(m, rec, cur)...)
	}
	more, err := o.treeSaveIssues(m, cur, rec)
	if err != nil {
		return nil, err
	}
	errs = append(errs, more...)
	if len(errs) > 0 {
		return nil, validation(errs, warns)
	}
	if err := o.validateScripts(m, rec, cur); err != nil { // contract 0108: after the declared checks passed
		return nil, err
	}
	if guard && !viaShare {
		if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, "update"); err != nil {
			return nil, err
		}
	}
	if err := o.planOutlet(m, cur, rec); err != nil {
		return nil, err
	}
	if err := store.Update(o.ctx, o.tx, o.registry(), o.actor.Org, m, name, rec); err != nil {
		return nil, dbIssue(m, err)
	}
	o.inTransition = false // a transition's own write is done: what the save starts writes under the usual gates
	o.version(m, "updated", cur, rec)
	if err := o.voidApprovals(m.Name, name, ""); err != nil {
		return nil, err
	}
	if err := o.event(m, rec, "updated"); err != nil {
		return nil, err
	}
	if err := o.automations(m, cur, rec, "updated"); err != nil {
		return nil, err
	}
	ran, err := o.recordFlows(m, cur, rec, "updated")
	if err != nil {
		return nil, err
	}
	if err := o.afterScripts(m, rec, cur, meta.ScriptAfterSave); err != nil { // contract 0108
		return nil, err
	}
	if ran || len(o.registry().ScriptsOn(m.Name, meta.ScriptAfterSave)) > 0 { // a flow or script may have written it
		if rec, err = o.load(m, name); err != nil {
			return nil, err
		}
	}
	return &Result{Record: o.e.Output(m, rec), Warnings: warns}, nil
}

// Delete removes a record (not a submitted one). A model that keeps a bin moves it into Sampah (contract 0104).
func (e *Engine) Delete(ctx context.Context, a Actor, model, name string) error {
	_, err := e.DeleteRecord(ctx, a, model, name)
	return err
}

// DeleteRecord is Delete that also reports the records it deleted for good, without a bin (contract 0104 §8): the
// record itself and those its delete cascaded to (contract 0106 §4). The caller removes their attachments after the
// commit; a record that went to Sampah keeps its attachments there.
func (e *Engine) DeleteRecord(ctx context.Context, a Actor, model, name string) (unbinned []RecordRef, err error) {
	err = e.run(ctx, a, func(o *op) error {
		o.unbinned = nil
		if err := o.deleteRecord(model, name); err != nil {
			return err
		}
		unbinned = append([]RecordRef{}, o.unbinned...)
		return nil
	})
	var pe *pg.Error
	if errors.As(err, &pe) && pe.Code == "55P03" { // lock_timeout (review M3)
		return nil, conflict("busy", "Data ini sedang dipakai proses lain, jadi belum bisa dihapus. Coba lagi sebentar lagi.")
	}
	if err != nil {
		return nil, err
	}
	return unbinned, nil
}

// deleteRecord is the delete of DeleteRecord inside o's unit of work: the record, the records its links cascade to and
// the links it empties (contract 0106), each into Sampah when its model keeps a bin (contract 0104), with its
// <model>.deleted flows and the final link check. The records deleted for good, without a bin, are added to
// o.unbinned. It sets the transaction's lock_timeout (deleteLockTimeout) for the rest of the unit.
func (o *op) deleteRecord(model, name string) error {
	m, err := o.model(model)
	if err != nil {
		return err
	}
	if m.IsVirtual() { // contract 0157 §5
		return virtualReadOnly(m)
	}
	if m.AppendOnly {
		return appendOnly(m)
	}
	if _, err := o.tx.Exec(o.ctx, "select set_config('lock_timeout', $1, true)", deleteLockTimeout); err != nil {
		return err
	}
	// lock order (contract 0106 §6): the record's advisory lock, then the referrers this delete would change
	// (advisory lock and row, sorted), then the record's row for update, which waits for saves linking it
	if err := o.lockRecord(m.Name, name); err != nil {
		return err
	}
	if refsActing(o.registry(), m.Name) {
		if pre, err := o.load(m, name); err == nil {
			first, err := o.planDelete(m, name, pre, false)
			if err != nil {
				return err
			}
			if err := o.lockPlan(first); err != nil {
				return err
			}
		} else if !IsNotFound(err) {
			return err
		}
	}
	cur, err := o.lockLoad(m, name) // advisory lock, then row: the same order as Approve
	if err != nil {
		return err
	}
	if err := store.LockForDelete(o.ctx, o.tx, o.actor.Org, m, name); err != nil {
		return err
	}
	if err := o.authorize(m, "delete", o.e.Output(m, copyRecord(cur))); err != nil {
		return err
	}
	if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, cur, "delete"); err != nil {
		return err
	}
	if m.IsSubmittable && toInt(cur["docstatus"]) == 1 {
		return conflict("immutable", "Dokumen yang sudah diajukan tidak bisa dihapus; batalkan dulu")
	}
	// A cancelled document with an amended copy is the copy's history (amended_from points at it), and apps key
	// uniqueness on that chain; deleting it, even as owner, would orphan the copy and free its keys.
	if m.IsSubmittable && toInt(cur["docstatus"]) == 2 {
		copies, err := store.Find(o.ctx, o.tx, o.registry(), o.actor.Org, m, map[string]any{"amended_from": name}, store.FindOpts{})
		if err != nil {
			return err
		}
		if len(copies) > 0 {
			return conflict("has_amendments", "Dokumen ini sudah diubah menjadi "+str(copies[0]["name"])+"; dokumen batal yang punya salinan tidak bisa dihapus")
		}
	}
	// records linking this one (contract 0106): restrict refuses, cascade deletes them too, set_null empties the
	// link; planned again under the row lock, every referrer it changes locked before it is judged
	plan, err := o.planDelete(m, name, cur, true)
	if err != nil {
		return err
	}
	if err := plan.refusal(); err != nil {
		return err
	}
	if str(cur[store.RIDKey]) == "" { // a row the uid backfill has not reached: its bin entry and versions share one
		rid, err := store.FillRID(o.ctx, o.tx, o.actor.Org, m.Name, name)
		if err != nil {
			return err
		}
		cur[store.RIDKey] = rid
	}
	if o.first == "" {
		o.first = m.Name + "/" + name
	}
	if err := o.applyNulls(plan); err != nil {
		return err
	}
	// deeper records first, this one last; each record's <model>.deleted flows run right after its own row, while the
	// records around it still exist, so a flow that maintains its parent works (review R1). A flow that links a record
	// the delete removes is caught by the final check below.
	for i := len(plan.del) - 1; i >= 0; i-- {
		n := plan.del[i]
		if err := o.deleteCascadedRow(n, str(cur[store.RIDKey])); err != nil {
			return err
		}
		if err := o.afterDelete(n.m, n.rec); err != nil {
			return err
		}
		n.rec = nil // binned, versioned and its flows run: release its payload
	}
	for _, step := range deleteSteps {
		if err := step(o, m, cur); err != nil {
			return err
		}
	}
	if err := store.Delete(o.ctx, o.tx, o.registry(), o.actor.Org, m, name); err != nil {
		return err
	}
	if into := o.mergeInto[m.Name+"/"+name]; into != "" { // a merge's source (contract 0124 §5): why it went
		o.versionNote(m, "merged", cur, nil, &MergeNote{Into: into})
	} else {
		o.version(m, "deleted", cur, nil)
	}
	if err := o.voidApprovals(m.Name, name, ""); err != nil {
		return err
	}
	// flows on <model>.deleted run in the delete's transaction (contract 0031): one that refuses (a guard record
	// whose rule fails) rolls the delete back; the event is the record as it was
	if err := o.afterDelete(m, cur); err != nil {
		return err
	}
	// no link may be left pointing at a removed record, whatever a flow did meanwhile (review H2, R1)
	if err := o.noLinksLeft(plan); err != nil {
		return err
	}
	if !m.Trash {
		o.unbinned = append(o.unbinned, RecordRef{Model: m.Name, Name: name})
	}
	return nil
}

// Submit validates a draft with submit rules, names it with the naming pattern and makes it immutable.
// Warnings block unless force is set. A matching approval policy holds the draft instead (Result.Held).
func (e *Engine) Submit(ctx context.Context, a Actor, model, name string, force bool) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		if deviceWriteFor(ctx, model) != nil {
			o.deviceSubmit = model + "/" + name
		}
		res, err = o.submit(model, name, force)
		return err
	})
	return e.redactResult(a, model, res), err
}

// CreateAndSubmit creates a draft of the submittable model and submits it in one unit of work: a sale paid on a
// paired device (contract 0058 §4, §10), sent as one screen.write create with submit: true. With a device write in
// ctx the submit takes the device's name.
func (e *Engine) CreateAndSubmit(ctx context.Context, a Actor, model string, input map[string]any, force bool) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		device := deviceWriteFor(ctx, model) != nil
		o.deviceCreate = device
		draft, err := o.create(model, input, CreateOpts{authorize: true, Guard: true, client: true})
		if err != nil {
			return err
		}
		name := str(draft.Record["name"])
		if device {
			o.deviceSubmit = model + "/" + name
		}
		res, err = o.submit(model, name, force)
		return err
	})
	return e.redactResult(a, model, res), err
}

func (o *op) submit(model, name string, force bool) (*Result, error) {
	own := o.deviceSubmit == model+"/"+name // the device write's own document (Engine.Submit)
	o.deviceSubmit = ""
	e, a := o.e, o.actor
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsVirtual() { // contract 0157 §5
		return nil, virtualReadOnly(m)
	}
	if m.AppendOnly { // validation refuses append_only with is_submittable; kept for a registry built otherwise
		return nil, appendOnly(m)
	}
	if !m.IsSubmittable {
		return nil, badRequest(model + " is not submittable")
	}
	rec, err := o.lockLoad(m, name)
	if err != nil {
		return nil, err
	}
	// a workflow transition entering a submitted state (contract 0107 §3): its state and values are in the record
	// submit checks, holds and writes; the transition checked the submit grant and the write row scope
	// (transitionGrants), so they are not checked again here
	orig := o.takeOverlay(m, name, rec)
	if orig == nil && m.Workflow != nil { // contract 0107 §2: only a transition moves its docstatus
		return nil, transitionRequired(m, "submit")
	}
	if orig == nil {
		if err := o.authorize(m, "submit", e.Output(m, copyRecord(rec))); err != nil {
			return nil, err
		}
		if err := o.guard(m, rec, "submit"); err != nil {
			return nil, err
		}
	}
	if toInt(rec["docstatus"]) != 0 {
		return nil, conflict("not_draft", "Hanya draf yang bisa diajukan")
	}
	if af := str(rec["amended_from"]); af != "" { // before any approval request is held
		if err := o.oneLiveAmendment(m, af, name); err != nil {
			return nil, err
		}
	}
	stored := cloneRecord(rec) // snapshot and approval when: read the stored record (0007 §2, §3)
	before := stored           // the history and flows: the record as it was before this write
	if orig != nil {
		before = orig
	}
	paid := own && m.NamingOn == "device" && deviceWriteFor(o.ctx, m.Name) != nil
	if dw := deviceWriteFor(o.ctx, m.Name); paid {
		// the device's money stays binding at submit (contract 0058 §10): what it sent with this write, checked
		// against the kernel's; else what the draft stored when this device made it. A draft made elsewhere (online,
		// another device) is recomputed.
		if dw.Money != nil {
			o.pins, o.drift = o.visiblePins(m, dw.Money), true
		} else if mine, err := o.madeHere(m, name); err != nil {
			return nil, err
		} else if mine {
			o.pins = o.visiblePins(m, deviceMoney(o.registry(), m, stored))
		}
	}
	o.prepare(m, rec, false)
	if err := o.deviceLinks(m, rec); err != nil {
		return nil, err
	}
	o.override = paid
	errs, warns, err := o.check(m, rec, "submit")
	o.override = false
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, validation(errs, warns)
	}
	if len(warns) > 0 && !force {
		v := validation(nil, warns)
		v.NeedsForce = true
		return nil, v
	}
	if err := o.validateScripts(m, rec, stored); err != nil { // contract 0108: a submit saves the document too
		return nil, err
	}
	if orig == nil { // a transition asked for the submit policies itself, as its own requests (0107 §3 step 6)
		pending, all, err := o.hold(m, stored, Snapshot(m, stored), "submit", map[string]any{"force": force})
		if err != nil {
			return nil, err
		}
		if len(pending) > 0 {
			return &Result{Record: e.Output(m, rec), Warnings: warns, Held: true, Approvals: all}, nil
		}
	}
	newName := name
	if strings.HasPrefix(name, "DRAFT-") {
		if af := str(rec["amended_from"]); af != "" {
			newName, err = o.amendName(m, af)
		} else {
			newName, err = o.docName(m, rec, own)
		}
		if err != nil {
			return nil, err
		}
	}
	rec["name"], rec["docstatus"] = newName, int64(1)
	if err := store.Update(o.ctx, o.tx, o.registry(), a.Org, m, name, rec); err != nil {
		return nil, dbIssue(m, err)
	}
	o.version(m, "submitted", before, rec) // the record keeps its _rid: its history follows the new name
	if newName != name {
		if err := store.RenameRecordAttachments(o.ctx, o.tx, a.Org, m.Name, name, newName, str(stored[store.RIDKey])); err != nil {
			return nil, err
		}
		if err := store.RenameRecordApprovals(o.ctx, o.tx, a.Org, m.Name, name, newName, str(stored[store.RIDKey])); err != nil {
			return nil, err
		}
		if err := store.RenameRecordComments(o.ctx, o.tx, a.Org, m.Name, name, newName); err != nil { // contract 0103 §6
			return nil, err
		}
		if err := store.RenameRecordAssignments(o.ctx, o.tx, a.Org, m.Name, name, newName); err != nil { // contract 0113 §6
			return nil, err
		}
		if err := o.renameRecordSchedules(m, name, newName, false); err != nil { // contracts 0144 §7, 0145 §7
			return nil, err
		}
		if err := store.RenameRecordFollowShare(o.ctx, o.tx, a.Org, m.Name, name, newName); err != nil { // contract 0151 §1
			return nil, err
		}
		held, err := o.heldReferrers(m.Name, name, newName)
		if err != nil {
			return nil, err
		}
		// links to the draft (fields and child rows of any model) follow it, so none is left on a name that is gone
		if err := store.RenameRecordLinks(o.ctx, o.tx, o.registry(), a.Org, m.Name, name, newName); err != nil {
			return nil, err
		}
		if err := store.RenameFlowKeyDocs(o.ctx, o.tx, a.Org, m.Name, name, newName); err != nil {
			return nil, err
		}
		if err := store.RenameDataRequests(o.ctx, o.tx, a.Org, m.Name, name, newName, "", false); err != nil { // contract 0128
			return nil, err
		}
		if err := o.restampReferrers(held); err != nil { // a corrected name does not void a request
			return nil, err
		}
		renameSelfLinks(o.registry(), m, rec, name, newName)
		o.forgetLinks(m.Name, name, newName)
	}
	if err := o.runHooks(m, rec, m.OnSubmit); err != nil {
		return nil, err
	}
	if err := o.eventWas(m, rec, "submitted", name); err != nil { // was: a viewer of the draft follows it (contract 0105 §5)
		return nil, err
	}
	if err := o.automations(m, rec, rec, "submitted"); err != nil {
		return nil, err
	}
	if _, err := o.recordFlows(m, before, rec, "submitted"); err != nil {
		return nil, err
	}
	if err := o.afterScripts(m, rec, before, meta.ScriptAfterSubmit); err != nil { // contract 0108
		return nil, err
	}
	return &Result{Record: e.Output(m, rec), Warnings: warns}, nil
}

// oneLiveAmendment keeps the amendments of a document a single chain, so one business document has one live
// version. Amend (self == "") is refused once the document has any copy (amended_from = it), whatever the copy's
// state: a draft or submitted copy is the live one, and a cancelled copy is where the chain goes on (amend that
// copy instead). Submitting a draft copy (self) is refused when another copy of the same document was ever
// submitted (docstatus 1 or 2), which only chains branched before this rule can have. The original is locked
// first, so two amends or submits at the same time see each other.
func (o *op) oneLiveAmendment(m *meta.Model, original, self string) error {
	if _, err := store.GetForUpdate(o.ctx, o.tx, o.registry(), o.actor.Org, m, original); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	copies, err := store.Find(o.ctx, o.tx, o.registry(), o.actor.Org, m, map[string]any{"amended_from": original}, store.FindOpts{})
	if err != nil {
		return err
	}
	for _, c := range copies {
		cn, ds := str(c["name"]), toInt(c["docstatus"])
		switch {
		case cn == self:
			continue
		case self == "" && ds == 2:
			return conflict("already_amended", "Dokumen "+original+" sudah diubah menjadi "+cn+" yang juga dibatalkan; ubah (amend) "+cn+", bukan dokumen ini")
		case self == "" || ds != 0:
			return conflict("already_amended", "Dokumen "+original+" sudah diubah menjadi "+cn+"; lanjutkan atau batalkan salinan itu dulu")
		}
	}
	return nil
}

func (o *op) amendName(m *meta.Model, base string) (string, error) {
	for i := 1; i < 1000; i++ {
		n := fmt.Sprintf("%s-%d", base, i)
		ok, err := store.Exists(o.ctx, o.tx, o.actor.Org, m.Name, n)
		if err != nil {
			return "", err
		}
		if !ok {
			return n, nil
		}
	}
	return "", conflict("naming", "too many amendments of "+base)
}

// Cancel turns a submitted document into a cancelled one (docstatus 2), unless an approval policy holds it.
func (e *Engine) Cancel(ctx context.Context, a Actor, model, name string) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		res, err = o.cancel(model, name)
		return err
	})
	return e.redactResult(a, model, res), err
}

func (o *op) cancel(model, name string) (*Result, error) {
	e, a := o.e, o.actor
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsVirtual() { // contract 0157 §5
		return nil, virtualReadOnly(m)
	}
	if m.AppendOnly { // validation refuses append_only with is_submittable; kept for a registry built otherwise
		return nil, appendOnly(m)
	}
	if !m.IsSubmittable {
		return nil, badRequest(model + " is not submittable")
	}
	rec, err := o.lockLoad(m, name)
	if err != nil {
		return nil, err
	}
	// a workflow transition entering a cancelled state (contract 0107 §3), as in submit
	orig := o.takeOverlay(m, name, rec)
	if orig == nil && m.Workflow != nil { // contract 0107 §2: only a transition moves its docstatus
		return nil, transitionRequired(m, "cancel")
	}
	if orig == nil {
		if err := o.authorize(m, "cancel", e.Output(m, copyRecord(rec))); err != nil {
			return nil, err
		}
		if err := o.guard(m, rec, "cancel"); err != nil {
			return nil, err
		}
	}
	if toInt(rec["docstatus"]) != 1 {
		return nil, conflict("not_submitted", "Hanya dokumen yang sudah diajukan yang bisa dibatalkan")
	}
	if err := o.cancelHere(m, name); err != nil {
		return nil, err
	}
	// rules with on: cancel guard the cancel itself (same-day void, own shift); they run before an approval is
	// asked for, so a refused cancel never waits in the inbox (contract 0030 §10)
	if errs, warns := o.cancelRules(m, rec); len(errs) > 0 {
		return nil, validation(errs, warns)
	}
	if orig == nil { // as in submit: a transition asked for the cancel policies itself
		pending, all, err := o.hold(m, rec, Snapshot(m, rec), "cancel", map[string]any{})
		if err != nil {
			return nil, err
		}
		if len(pending) > 0 {
			return &Result{Record: e.Output(m, rec), Held: true, Approvals: all}, nil
		}
	}
	before := copyRecord(rec)
	if orig != nil {
		before = orig
	}
	rec["docstatus"] = int64(2)
	if err := store.Update(o.ctx, o.tx, o.registry(), a.Org, m, name, rec); err != nil {
		return nil, err
	}
	o.version(m, "cancelled", before, rec)
	if err := o.runHooks(m, rec, m.OnCancel); err != nil {
		return nil, err
	}
	if err := o.event(m, rec, "cancelled"); err != nil {
		return nil, err
	}
	if err := o.automations(m, rec, rec, "cancelled"); err != nil {
		return nil, err
	}
	if _, err := o.recordFlows(m, before, rec, "cancelled"); err != nil {
		return nil, err
	}
	if err := o.afterScripts(m, rec, before, meta.ScriptAfterCancel); err != nil { // contract 0108
		return nil, err
	}
	return &Result{Record: e.Output(m, rec)}, nil
}

// Amend copies a cancelled document into a new draft with amended_from set; read-only stored values
// (like paid_amount) start again from zero.
func (e *Engine) Amend(ctx context.Context, a Actor, model, name string) (*Result, error) {
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		res, err = o.amend(model, name)
		return err
	})
	return e.redactResult(a, model, res), err
}

func (o *op) amend(model, name string) (*Result, error) {
	e, a := o.e, o.actor
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	if m.IsVirtual() { // contract 0157 §5
		return nil, virtualReadOnly(m)
	}
	if m.AppendOnly { // validation refuses append_only with is_submittable; kept for a registry built otherwise
		return nil, appendOnly(m)
	}
	if !m.IsSubmittable {
		return nil, badRequest(model + " is not submittable")
	}
	old, err := o.load(m, name)
	if err != nil {
		return nil, err
	}
	if err := o.authorize(m, "amend", e.Output(m, copyRecord(old))); err != nil {
		return nil, err
	}
	if err := e.guardIn(o.registry(), o.ctx, a, m.Name, old, "amend"); err != nil {
		return nil, err
	}
	if toInt(old["docstatus"]) != 2 {
		return nil, conflict("not_cancelled", "Hanya dokumen yang dibatalkan yang bisa di-amend")
	}
	if err := o.oneLiveAmendment(m, name, ""); err != nil {
		return nil, err
	}
	rec := store.Record{}
	for k, v := range old {
		rec[k] = v
	}
	for _, f := range m.Fields {
		if f.ReadOnly && f.Compute == "" {
			rec[f.Name] = store.Zero(f)
		}
		if f.Type == "table" {
			var copied []any
			for _, row := range rows(old[f.Name]) {
				nr := map[string]any{}
				for k, v := range row {
					if k != "name" && k != "parent" && k != "parent_field" && k != "idx" {
						nr[k] = v
					}
				}
				copied = append(copied, nr)
			}
			if copied == nil {
				copied = []any{}
			}
			rec[f.Name] = copied
		}
	}
	rec["name"], rec["docstatus"], rec["amended_from"] = "DRAFT-"+store.RandomName(5), int64(0), name
	if w := m.Workflow; w != nil { // the amendment is a new draft in the workflow's initial state (contract 0107 §3)
		rec[w.Field] = w.Initial
	}
	rec["created_by"] = a.ID
	o.prepare(m, rec, false)
	// a unique value the cancelled original still holds (the index covers cancelled rows) is a validation error,
	// as on create, not a database error
	if err := store.Insert(o.ctx, o.tx, o.registry(), a.Org, m, rec); err != nil {
		return nil, dbIssue(m, err)
	}
	o.version(m, "created", nil, rec)
	if err := o.event(m, rec, "created"); err != nil {
		return nil, err
	}
	return &Result{Record: e.Output(m, rec)}, nil
}

// copyRecord is a shallow copy (permission checks decorate it with the derived status).
func copyRecord(r store.Record) store.Record {
	out := make(store.Record, len(r)+1)
	for k, v := range r {
		out[k] = v
	}
	return out
}

// runHooks runs on_submit/on_cancel hooks; core hooks without an implementation are recorded as skipped.
func (o *op) runHooks(m *meta.Model, rec store.Record, hooks []string) error {
	for _, h := range hooks {
		fn := o.e.Hooks[h]
		if fn == nil {
			if err := store.Audit(o.ctx, o.tx, o.actor.Org, o.actor.ID, "hook.skipped", m.Name+"/"+str(rec["name"]), "hook "+h+" is not implemented in this kernel", nil); err != nil {
				return err
			}
			continue
		}
		if _, err := callHook(h, fn, &HookCtx{op: o, Model: m, Record: rec}); err != nil {
			return fmt.Errorf("hook %s: %w", h, err)
		}
	}
	return nil
}
