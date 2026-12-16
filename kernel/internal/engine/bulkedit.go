package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Inline list editing and bulk field edit (contract 0119). An inline change is the form's own PATCH; a bulk edit sets
// one field to one value on up to MaxBulkEdit records, each through UpdateDraft, from a bulk_edit job that runs in
// slices as the person who started it.

const (
	// BulkEditNoticeKind tells the person who started a bulk edit that it ended (§3).
	BulkEditNoticeKind = "kernel.bulk_edit.finished"
	// BulkEditJob is the queue job kind; its args carry only {"bulk_edit": id}.
	BulkEditJob = "bulk_edit"
	// MaxBulkEdit is the most records one bulk edit changes.
	MaxBulkEdit = 1000
	// maxBulkName bounds a record name in names.
	maxBulkName = 140
	// bulkPerPerson and bulkPerOrg bound the queued or running bulk edits.
	bulkPerPerson, bulkPerOrg = 1, 3
	// bulkFlushEvery is how often a slice writes its progress.
	bulkFlushEvery = 25
)

// BulkSlice is how long one slice of a bulk edit runs before the job hands itself back to the queue (§3 Run).
var BulkSlice = 20 * time.Second

// listEditableTypes are the field types a list edits in place and a bulk edit sets (§1).
var listEditableTypes = map[string]bool{"data": true, "text": true, "int": true, "float": true, "currency": true, "percent": true,
	"rating": true, "check": true, "select": true, "link": true, "date": true, "datetime": true, "time": true, "phone": true,
	"npwp": true, "email": true, "url": true, "barcode": true, "color": true}

// bulkOnlyTypes are set by a bulk edit but never edited in a list cell: a multilink (contract 0115) is picked in the
// form's picker in the Ubah kolom dialog and the bulk edit replaces the whole list, through the same save as a PATCH.
// password, richtext, markdown and heading stay out of both (refused up front as field_not_editable): a password is
// never shown or set from a list, a formatted body belongs to the form, a heading holds no value.
var bulkOnlyTypes = map[string]bool{"multilink": true}

// ListEditableType reports whether a field of type t can be edited from a list.
func ListEditableType(t string) bool { return listEditableTypes[t] }

// BulkEditableType reports whether a bulk edit may set a field of type t: the list-editable types and multilink.
func BulkEditableType(t string) bool { return listEditableTypes[t] || bulkOnlyTypes[t] }

// listEditableModel reports whether a list may edit records of m at all: a document model, not single, not a ledger.
func listEditableModel(m *meta.Model) bool {
	return m != nil && !m.IsChild && !m.Single && !m.AppendOnly && !m.IsVirtual()
}

// ListEditable reports whether a may edit field f of m from a list (§1): its type, no compute, not read-only (for
// everyone or for a's roles), not hidden from a, not the workflow field. The model's write grant is checked apart.
func (e *Engine) ListEditable(a Actor, m *meta.Model, f *meta.Field) bool {
	return f != nil && listEditableTypes[f.Type] && e.editableFromList(a, m, f)
}

// BulkEditable reports whether a bulk edit by a may set field f of m: ListEditable, or a multilink under the same rules.
func (e *Engine) BulkEditable(a Actor, m *meta.Model, f *meta.Field) bool {
	return f != nil && BulkEditableType(f.Type) && e.editableFromList(a, m, f)
}

// editableFromList is the part of ListEditable that is not the type.
func (e *Engine) editableFromList(a Actor, m *meta.Model, f *meta.Field) bool {
	if !listEditableModel(m) || f.Name == "name" || f.MoneyOf() != "" {
		return false
	}
	// a dynamic link's select model field (contract 0142) changes with the link, in the form
	if f.Compute != "" || f.ReadOnly || f.Name == workflowField(m) || m.IsDynamicModelField(f.Name) {
		return false
	}
	// a masked field is not edited from a list: its stored value stays (contract 0143)
	return !e.FieldConcealed(a, m, f) && !e.FieldReadOnlyFor(a, m, f)
}

// BulkEditInput is a request to start a bulk edit: Names, or the list query of Where.
type BulkEditInput struct {
	Model, Field string
	Value        any
	Names        []string
	Where        *BulkWhere
}

// BulkWhere is the list query a bulk edit takes its records from (GET /r/{model}'s filter, q and assigned_to).
type BulkWhere struct {
	Filter, Q, AssignedTo string
}

// BulkEditError is one refused record of a bulk edit: the status and code the record's PATCH would have answered.
type BulkEditError struct {
	Name    string  `json:"name"`
	Status  int     `json:"status"`
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Issues  []Issue `json:"issues,omitempty"`
}

// BulkEdit is a bulk edit as the API answers it (§3 Result).
type BulkEdit struct {
	ID         string  `json:"id"`
	Model      string  `json:"model"`
	Field      string  `json:"field"`
	Value      any     `json:"value"`
	State      string  `json:"state"`
	Total      int     `json:"total"`
	Done       int     `json:"done"`
	Updated    int     `json:"updated"`
	Failed     int     `json:"failed"`
	Skipped    int     `json:"skipped"`
	Errors     *[]any  `json:"errors,omitempty"`
	CreatedAt  string  `json:"created_at"`
	StartedAt  *string `json:"started_at"`
	FinishedAt *string `json:"finished_at"`
	CanCancel  bool    `json:"can_cancel"`
}

func tsOut(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func bulkEditOut(b *store.BulkEdit, withErrors bool) *BulkEdit {
	out := &BulkEdit{ID: b.ID, Model: b.Model, Field: b.Field, Value: b.Value, State: b.State, Total: b.Total, Done: b.Done,
		Updated: b.Updated, Failed: b.Failed, Skipped: b.Skipped, CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339),
		StartedAt: tsOut(b.StartedAt), FinishedAt: tsOut(b.FinishedAt), CanCancel: !store.BulkEditEnded(b.State)}
	if withErrors {
		errs := b.Errors
		if errs == nil {
			errs = []any{}
		}
		out.Errors = &errs
	}
	return out
}

func bulkInvalid(field, code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: field, Code: code, Message: msg}}, Warnings: []Issue{}}
}

// bulkNotEditable is the one answer for a field that does not exist, is hidden, or may not be edited from a list.
func bulkNotEditable(f *meta.Field, sent string) error {
	label := sent
	if f != nil {
		label = labelOr(f)
	}
	return bulkInvalid(sent, "field_not_editable", label+" tidak bisa diubah massal")
}

// StartBulkEdit checks a bulk edit request (§3 Start), stores it and queues its job. via is the caller's principal kind
// (session, dev): the job falls back to the actor captured here only for the dev-open user, who is no member.
func (e *Engine) StartBulkEdit(ctx context.Context, a Actor, via string, in BulkEditInput) (*BulkEdit, error) {
	if err := e.VirtualRefusal(in.Model, true); err != nil { // contract 0157 §5
		return nil, err
	}
	ctx = pg.WithOrg(ctx, a.Org)
	m := e.Reg().Model(in.Model)
	if m == nil || m.IsChild {
		return nil, notFound("model " + in.Model)
	}
	if !e.Allowed(a, m.Name)["write"] {
		return nil, e.Deny(m.Name, "write")
	}
	f := m.Field(in.Field)
	if f != nil && e.FieldHidden(a, m, f) {
		f = nil // described like a field that does not exist (contract 0027)
	}
	if f == nil || !e.BulkEditable(a, m, f) {
		return nil, bulkNotEditable(f, in.Field)
	}
	if e.Queue == nil {
		return nil, &StatusError{Status: 503, Code: "queue_unavailable", Msg: "Antrean tugas latar tidak berjalan di server ini."}
	}
	names, err := e.bulkNames(ctx, a, m, in)
	if err != nil {
		return nil, err
	}
	var row *store.BulkEdit
	err = e.run(ctx, a, func(o *op) error {
		if err := o.bulkValueCheck(m, f, in.Value); err != nil {
			return err
		}
		// one person's bulk edits never race each other; the organisation's are bounded (§3)
		if _, err := o.tx.Query(o.ctx, "select pg_advisory_xact_lock(hashtext('rk_bulk_edits:' || $1))", a.Org); err != nil {
			return err
		}
		all, mine, err := store.OpenBulkEdits(o.ctx, o.tx, a.Org, a.ID)
		if err != nil {
			return err
		}
		if mine >= bulkPerPerson {
			return conflict("bulk_edit_busy", "Ubah massal sebelumnya masih berjalan.")
		}
		if all >= bulkPerOrg {
			return conflict("bulk_edit_busy", "Masih ada 3 ubah massal yang berjalan di organisasi ini.")
		}
		actor := a.JobArgs()
		actor["via"] = via
		row = &store.BulkEdit{Org: a.Org, Model: m.Name, Field: f.Name, Value: in.Value, Names: names, Actor: actor, CreatedBy: a.ID, CreatedAt: e.Now()}
		if err := store.InsertBulkEdit(o.ctx, o.tx, row); err != nil {
			return err
		}
		job, err := e.Queue.Enqueue(o.ctx, o.tx, BulkEditJob, a.Org, map[string]any{"bulk_edit": row.ID}, EnqueueOpts{MaxAttempts: 4})
		if err != nil {
			return err
		}
		row.JobID = job
		if err := store.SetBulkEditJob(o.ctx, o.tx, row.ID, job); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "bulk_edit.started", m.Name, fmt.Sprintf("%s pada %d data", labelOr(f), len(names)),
			map[string]any{"id": row.ID, "field": f.Name, "total": len(names)})
	})
	if err != nil {
		return nil, err
	}
	return bulkEditOut(row, true), nil
}

// bulkNames is the records of a bulk edit: Names as given (distinct, in order) or the drafts Where matches.
func (e *Engine) bulkNames(ctx context.Context, a Actor, m *meta.Model, in BulkEditInput) ([]string, error) {
	if (len(in.Names) > 0) == (in.Where != nil) {
		return nil, badRequest("send names or where, not both")
	}
	if in.Where == nil {
		seen := map[string]bool{}
		out := make([]string, 0, len(in.Names))
		for _, n := range in.Names {
			if n == "" || len(n) > maxBulkName {
				return nil, badRequest("names: each name is 1 to 140 characters")
			}
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		if len(out) > MaxBulkEdit {
			return nil, bulkInvalid("names", "too_many_records", "Paling banyak 1.000 data sekali ubah. Saring dulu daftarnya.")
		}
		return out, nil
	}
	filter := in.Where.Filter
	if m.IsSubmittable { // drafts only (§1)
		if filter != "" {
			filter = "(" + filter + ") && docstatus == 0"
		} else {
			filter = "docstatus == 0"
		}
	}
	rows, total, err := e.List(ctx, a, m.Name, ListOpts{Filter: filter, Q: in.Where.Q, AssignedTo: in.Where.AssignedTo, Limit: MaxBulkEdit})
	if err != nil {
		return nil, err
	}
	if total > MaxBulkEdit {
		return nil, bulkInvalid("where", "too_many_records", "Paling banyak 1.000 data sekali ubah. Saring dulu daftarnya.")
	}
	if total == 0 {
		return nil, bulkInvalid("where", "no_records", "Tidak ada draf yang cocok untuk diubah.")
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, str(r["name"]))
	}
	return out, nil
}

// bulkValueCheck checks what of a bulk edit's value does not depend on the record (§3): the type, the text checks,
// the bounds, required, a link target and a select option. A failure is the save's 422.
func (o *op) bulkValueCheck(m *meta.Model, f *meta.Field, value any) error {
	rec, issues := o.e.normalizeIn(o.registry(), m, map[string]any{f.Name: value}, store.Record{}, true)
	var errs []Issue
	keep := func(is []Issue) {
		for _, i := range is {
			if i.Field == f.Name {
				errs = append(errs, i)
			}
		}
	}
	keep(issues)
	if len(errs) == 0 {
		v := rec[f.Name]
		if f.Required && (missing(v) || f.Type == "multilink" && len(store.MultilinkNames(v)) == 0) {
			errs = append(errs, Issue{Field: f.Name, Code: "required", Message: labelOr(f) + " wajib diisi"})
		}
		if s, ok := v.(string); ok {
			errs = append(errs, textChecks(f, s, "", "")...)
		}
		if !missing(v) || meta.Numeric[f.Type] {
			errs = append(errs, boundChecks(f, v, "", "")...)
		}
		more, err := o.checkValues(m, store.Record{f.Name: v}, "")
		if err != nil {
			return err
		}
		keep(more)
	}
	if len(errs) > 0 {
		return validation(errs, nil)
	}
	return nil
}

// GetBulkEdit answers one of the caller's own bulk edits; someone else's is 404 (§3 Result).
func (e *Engine) GetBulkEdit(ctx context.Context, a Actor, id string) (*BulkEdit, error) {
	b, err := store.GetBulkEdit(pg.WithOrg(ctx, a.Org), e.DB, a.Org, id)
	if err != nil {
		return nil, err
	}
	if b == nil || b.CreatedBy != a.ID {
		return nil, notFound("bulk edit")
	}
	return bulkEditOut(b, true), nil
}

// ListBulkEdits lists the caller's newest bulk edits (of model, when given), without their errors.
func (e *Engine) ListBulkEdits(ctx context.Context, a Actor, model string, limit int) ([]*BulkEdit, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := store.ListBulkEdits(pg.WithOrg(ctx, a.Org), e.DB, a.Org, a.ID, model, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*BulkEdit, 0, len(rows))
	for _, b := range rows {
		out = append(out, bulkEditOut(b, false))
	}
	return out, nil
}

// CancelBulkEdit stops one of the caller's own bulk edits before its next record (§3 Run). An ended one is 409 finished.
func (e *Engine) CancelBulkEdit(ctx context.Context, a Actor, id string) (*BulkEdit, error) {
	ctx = pg.WithOrg(ctx, a.Org)
	b, err := store.GetBulkEdit(ctx, e.DB, a.Org, id)
	if err != nil {
		return nil, err
	}
	if b == nil || b.CreatedBy != a.ID {
		return nil, notFound("bulk edit")
	}
	ok, err := store.CancelBulkEdit(ctx, e.DB, a.Org, id, e.Now())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, conflict("finished", "Ubah massal ini sudah selesai.")
	}
	if b, err = store.GetBulkEdit(ctx, e.DB, a.Org, id); err != nil || b == nil {
		return nil, err
	}
	// told now, with the counters saved so far; a slice running meanwhile writes its last ones when it sees the cancel
	e.bulkEnded(ctx, b)
	return bulkEditOut(b, true), nil
}

// bulkActor is the person a slice runs as (§3 Run): the starter with their membership as it is now. ok is false
// when they are no longer a member (the dev-open user, who is none, runs as captured).
func (e *Engine) bulkActor(ctx context.Context, b *store.BulkEdit) (Actor, bool, error) {
	captured := JobActor(b.Org, b.Actor)
	captured.System, captured.Human = false, true
	res, err := e.DB.Query(ctx, `select m.role, coalesce(m.record, ''), m.outlets, u.email from rk_members m join rk_users u on u.id = m.user_id
		where m.org_id = $1 and lower(u.email) = lower($2)`, b.Org, b.CreatedBy)
	if err != nil {
		return Actor{}, false, err
	}
	if len(res.Rows) == 0 {
		return captured, meta.Str(b.Actor, "via") == "dev", nil
	}
	r := res.Rows[0]
	a := Actor{Org: b.Org, ID: str(r[3]), UserName: str(r[1]), Roles: []string{str(r[0])}, Outlets: meta.StrList(r[2]), Human: true}
	if a.UserName == "" {
		a.UserName = a.ID
	}
	return a, true, nil
}

// RunBulkEditSlice runs a bulk edit until it ends or deadline passes; more is true when records are left for the
// next slice. An error that is not a record's own (the database went away) fails the slice, which the queue retries
// from the last saved progress.
func (e *Engine) RunBulkEditSlice(ctx context.Context, org, id string, deadline time.Time) (more bool, err error) {
	ctx = pg.WithOrg(ctx, org)
	b, err := store.GetBulkEdit(ctx, e.DB, org, id)
	if err != nil || b == nil || store.BulkEditEnded(b.State) {
		return false, err
	}
	if err := store.StartBulkEdit(ctx, e.DB, id, e.Now()); err != nil {
		return false, err
	}
	a, member, err := e.bulkActor(ctx, b)
	if err != nil {
		return false, err
	}
	if !member { // the person left: every record not yet edited fails, and the bulk edit ends (§3 Run)
		for i := b.Done; i < b.Total; i++ {
			b.Errors = append(b.Errors, BulkEditError{Name: b.Names[i], Status: 403, Code: "not_member", Message: "Yang memulai ubah massal ini sudah bukan anggota tim."})
			b.Failed++
		}
		b.Done = b.Total
		return false, e.finishBulk(ctx, b, store.BulkDone)
	}
	work := WithVia(ctx, "job") // contract 0101 §5
	sinceFlush := 0
	for b.Done < b.Total {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !time.Now().Before(deadline) {
			state, err := store.SaveBulkEditProgress(ctx, e.DB, b)
			if err != nil {
				return false, err
			}
			if state == store.BulkCancelled {
				return false, e.settleCancelled(ctx, b)
			}
			return true, nil
		}
		name := b.Names[b.Done]
		_, uerr := e.UpdateDraft(work, a, b.Model, name, map[string]any{b.Field: b.Value})
		if uerr != nil {
			be, own := e.bulkRowError(ctx, name, uerr)
			if !own {
				return false, uerr
			}
			b.Errors = append(b.Errors, be)
			b.Failed++
		} else {
			b.Updated++
		}
		b.Done++
		if sinceFlush++; sinceFlush >= bulkFlushEvery && b.Done < b.Total {
			sinceFlush = 0
			state, err := store.SaveBulkEditProgress(ctx, e.DB, b)
			if err != nil {
				return false, err
			}
			if state == store.BulkCancelled {
				return false, e.settleCancelled(ctx, b)
			}
		}
	}
	return false, e.finishBulk(ctx, b, store.BulkDone)
}

// FailBulkEdit ends a bulk edit whose job gave up (§3 Run): the records left count as skipped.
func (e *Engine) FailBulkEdit(ctx context.Context, org, id string) error {
	ctx = pg.WithOrg(ctx, org)
	b, err := store.GetBulkEdit(ctx, e.DB, org, id)
	if err != nil || b == nil || store.BulkEditEnded(b.State) {
		return err
	}
	return e.finishBulk(ctx, b, store.BulkFailed)
}

func (e *Engine) finishBulk(ctx context.Context, b *store.BulkEdit, state string) error {
	ended, err := store.FinishBulkEdit(ctx, e.DB, b, state, e.Now())
	if err != nil {
		return err
	}
	if !ended { // cancelled meanwhile: keep the counters this slice reached
		return e.settleCancelled(ctx, b)
	}
	e.bulkEnded(ctx, b)
	return nil
}

// settleCancelled writes the counters a slice reached after the bulk edit was cancelled under it (CancelBulkEdit
// already audited and told).
func (e *Engine) settleCancelled(ctx context.Context, b *store.BulkEdit) error {
	return store.SettleCancelledBulkEdit(ctx, e.DB, b)
}

// bulkEnded audits the end of a bulk edit and tells the person who started it (§3, §4). It never fails its caller.
func (e *Engine) bulkEnded(ctx context.Context, b *store.BulkEdit) {
	reg := e.Reg()
	label, field := b.Model, b.Field
	if m := reg.Model(b.Model); m != nil {
		label = m.Label.Text()
		if label == "" {
			label = m.Name
		}
		if f := m.Field(b.Field); f != nil {
			field = labelOr(f)
		}
	}
	verb := map[string]string{store.BulkDone: "selesai", store.BulkCancelled: "dibatalkan", store.BulkFailed: "gagal"}[b.State]
	parts := []string{fmt.Sprintf("%s diubah di %s data", field, thousands(b.Updated))}
	if b.Failed > 0 {
		parts = append(parts, thousands(b.Failed)+" gagal")
	}
	if b.Skipped > 0 {
		parts = append(parts, thousands(b.Skipped)+" dilewati")
	}
	text := strings.Join(parts, ", ") + "."
	err := e.run(ctx, Actor{Org: b.Org, ID: "system", System: true}, func(o *op) error {
		if err := store.Audit(o.ctx, o.tx, b.Org, b.CreatedBy, "bulk_edit.finished", b.Model, "Ubah massal "+verb+": "+text,
			map[string]any{"id": b.ID, "state": b.State, "updated": b.Updated, "failed": b.Failed, "skipped": b.Skipped}); err != nil {
			return err
		}
		return o.notice(NoticeEvent{ID: BulkEditNoticeKind + ":" + b.ID, Kind: BulkEditNoticeKind, Severity: "info",
			To: NoticeTo{Emails: []string{strings.ToLower(b.CreatedBy)}}, Title: "Ubah massal " + strings.ToLower(label) + " " + verb, Text: text,
			Local: func(l locale.Locale) (string, string) { return bulkEndedText(reg, l.Language(), b) },
			Link:  "/app/#/ubah-massal/" + b.ID, Data: map[string]any{"bulk_edit": b.ID, "model": b.Model}}, noticeOpts{})
	})
	if err != nil {
		e.Log("bulk edit %s: end notice: %v", b.ID, err)
	}
}

// bulkEndedText is the end notice of a bulk edit in lang (contract 0125 §3): the model and field labels in that
// language (their en:, else the translation files), the counts as the kernel writes them (1.000) in every language.
func bulkEndedText(reg *meta.Registry, lang string, b *store.BulkEdit) (string, string) {
	label, field := b.Model, b.Field
	if m := reg.Model(b.Model); m != nil {
		if l := reg.In(lang, m.Label); l != "" {
			label = l
		}
		if f := m.Field(b.Field); f != nil {
			if l := reg.In(lang, f.Label); l != "" {
				field = l
			}
		}
	}
	title := map[string]string{store.BulkDone: "Ubah massal {model} selesai", store.BulkCancelled: "Ubah massal {model} dibatalkan",
		store.BulkFailed: "Ubah massal {model} gagal"}[b.State]
	a := map[string]string{"model": strings.ToLower(label), "field": field, "updated": thousands(b.Updated), "failed": thousands(b.Failed), "skipped": thousands(b.Skipped)}
	parts := []string{locale.T(lang, "{field} diubah di {updated} data", a)}
	if b.Failed > 0 {
		parts = append(parts, locale.T(lang, "{failed} gagal", a))
	}
	if b.Skipped > 0 {
		parts = append(parts, locale.T(lang, "{skipped} dilewati", a))
	}
	return locale.T(lang, title, a), strings.Join(parts, ", ") + "."
}

// thousands writes n with dots between thousands (1.000).
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "." + s[i:]
	}
	return s
}

// bulkRowError turns a record's refusal into its result entry: the status and code its PATCH would answer. own is
// false for an error that is not the record's (the request was cancelled, the database is unreachable): the slice
// stops and is retried.
func (e *Engine) bulkRowError(ctx context.Context, name string, err error) (BulkEditError, bool) {
	out := BulkEditError{Name: name}
	var ve *ValidationError
	var se *StatusError
	var pe *PermissionError
	var le *LinkedError
	switch {
	case errors.As(err, &ve):
		out.Status, out.Code, out.Issues = 422, "validation", ve.Errors
		if len(ve.Errors) > 0 {
			out.Message = ve.Errors[0].Message
		} else {
			out.Message = ve.Error()
		}
	case errors.As(err, &pe):
		out.Status, out.Code, out.Message = 403, "permission_denied", pe.Error()
	case errors.As(err, &le):
		out.Status, out.Code, out.Message = 409, "linked", le.Msg
	case errors.As(err, &se):
		if se.Status >= 500 {
			return out, false
		}
		out.Status, out.Code, out.Message = se.Status, se.Code, se.Msg
	case errors.Is(err, store.ErrNotFound):
		out.Status, out.Code, out.Message = 404, "not_found", "Data "+name+" tidak ditemukan"
	default:
		if ctx.Err() != nil {
			return out, false
		}
		if _, perr := e.DB.Query(ctx, "select 1"); perr != nil {
			return out, false
		}
		e.Log("bulk edit: %s: %v", name, err)
		out.Status, out.Code, out.Message = 500, "internal", "Data ini tidak bisa disimpan karena kesalahan sistem."
	}
	if out.Status == 404 && out.Code == "not_found" {
		out.Message = "Data " + name + " tidak ditemukan"
	}
	return out, true
}
