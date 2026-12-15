package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Auto-repeat on a record (contract 0144). A repeat copies one submittable record (the template) on a calendar
// cycle anchored to its day: copy k is made on start_on + k cycles, never on copy k-1 + one cycle, so a 31st stays the
// 31st. The scheduler enqueues one "repeat" job per copy (jobs/repeats.go); RunRepeat makes the copy as the repeat's
// owner, with their rights then, in one transaction with the copy's claim.

const (
	// RepeatJob is the job that makes one copy (§5).
	RepeatJob = "repeat"
	// RepeatMadeKind and RepeatFailedKind are the notices of §5.
	RepeatMadeKind   = "kernel.repeat.made"
	RepeatFailedKind = "kernel.repeat.failed"
	// RepeatPerOwner and RepeatPerOrg bound the repeats (§6).
	RepeatPerOwner = 50
	RepeatPerOrg   = 500
	// RepeatMaxFailures turns a repeat off after this many failed copies in a row (§5).
	RepeatMaxFailures = 3
	// RepeatRunsKept is how long a repeat's runs are kept (§2).
	RepeatRunsKept = 400 * 24 * time.Hour
	// RepeatJobAttempts is how often the queue tries one copy.
	RepeatJobAttempts = 3
)

// RepeatFrequencies are the cycles of §3, with their length in months (0 for the day cycles) and days.
var RepeatFrequencies = map[string]struct{ Months, Days int }{
	"daily": {0, 1}, "weekly": {0, 7}, "monthly": {1, 0}, "quarterly": {3, 0}, "half_yearly": {6, 0}, "yearly": {12, 0},
}

// Outcome reasons of §5.
const (
	RepeatOwnerLeft       = "owner_left"
	RepeatSourceGone      = "source_gone"
	RepeatSourceCancelled = "source_cancelled"
	RepeatCannotOpen      = "cannot_open"
	RepeatPaused          = "paused"
	RepeatEnded           = "ended"
	RepeatFailing         = "failing"
)

const isoDay = "2006-01-02"

func parseDay(s string) (time.Time, bool) {
	t, err := time.Parse(isoDay, s)
	return t, err == nil && t.Format(isoDay) == s
}

// RepeatShift moves a calendar day by k cycles of freq (§3, §4): add_months for the month cycles, days for the others.
// "" for a day that does not parse or an unknown frequency.
func RepeatShift(day, freq string, k int) string {
	f, ok := RepeatFrequencies[freq]
	t, good := parseDay(day)
	if !ok || !good {
		return ""
	}
	if f.Months > 0 {
		return cel.AddMonths(t, f.Months*k).Format(isoDay)
	}
	return t.AddDate(0, 0, f.Days*k).Format(isoDay)
}

// RepeatDay is the day of copy k of a repeat that starts on start (§3).
func RepeatDay(start, freq string, k int) string { return RepeatShift(start, freq, k) }

// RepeatNext is the next copy at or after copy seq whose day is on or after from (a day; "" means no lower bound),
// and its day; day is "" when that copy falls after end (the repeat has ended). At most 100000 cycles are walked.
func RepeatNext(start, freq, end string, seq int, from string) (int, string) {
	if seq < 1 {
		seq = 1
	}
	// jump close to from first: a daily repeat started years ago must not walk every day
	if from != "" {
		if s, ok1 := parseDay(start); ok1 {
			if f, ok2 := parseDay(from); ok2 && f.After(s) {
				fr := RepeatFrequencies[freq]
				guess := 1
				switch {
				case fr.Months > 0:
					guess = ((f.Year()-s.Year())*12 + int(f.Month()-s.Month())) / fr.Months
				case fr.Days > 0:
					guess = int(f.Sub(s).Hours()/24) / fr.Days
				}
				if guess-1 > seq {
					seq = guess - 1
				}
			}
		}
	}
	for i := 0; i < 100000; i++ {
		day := RepeatDay(start, freq, seq)
		if day == "" {
			return seq, ""
		}
		if from == "" || day >= from {
			if end != "" && day > end {
				return seq, ""
			}
			return seq, day
		}
		seq++
	}
	return seq, ""
}

// RepeatAt is 00:00 of day in loc: when a copy is due (§3).
func RepeatAt(day string, loc *time.Location) *time.Time {
	t, ok := parseDay(day)
	if !ok {
		return nil
	}
	if loc == nil {
		loc = time.UTC
	}
	at := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return &at
}

// repeatLoc is the zone copies fall due in: system.rk scheduler.timezone (§3).
func (e *Engine) repeatLoc() *time.Location {
	if loc := loadLocation(e.scheduleTimezone()); loc != nil {
		return loc
	}
	return time.UTC
}

// RepeatPerson is a repeat's owner as the API shows them.
type RepeatPerson struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// RepeatOut is a repeat as the API and MCP show it (§8).
type RepeatOut struct {
	ID         string         `json:"id"`
	Model      string         `json:"model"`
	Record     string         `json:"record"`
	Title      string         `json:"title"`
	Owner      RepeatPerson   `json:"owner"`
	Frequency  string         `json:"frequency"`
	StartOn    string         `json:"start_on"`
	EndOn      *string        `json:"end_on"`
	Submit     bool           `json:"submit"`
	Notify     bool           `json:"notify"`
	Enabled    bool           `json:"enabled"`
	NextOn     *string        `json:"next_on"`
	Upcoming   []string       `json:"upcoming"`
	Timezone   string         `json:"timezone"`
	LastRunAt  *string        `json:"last_run_at"`
	LastResult map[string]any `json:"last_result"`
	CanEdit    bool           `json:"can_edit"`
	Mine       bool           `json:"mine"`
	CreatedAt  string         `json:"created_at"`
	UpdatedAt  string         `json:"updated_at"`
}

// RecordRepeatOut is GET /r/{model}/{name}/repeat.
type RecordRepeatOut struct {
	Data      *RepeatOut `json:"data"`
	CanCreate bool       `json:"can_create"`
}

// RepeatList is GET /repeats.
type RepeatList struct {
	Data []RepeatOut `json:"data"`
}

// RepeatInput is PUT /r/{model}/{name}/repeat: nil keeps the stored value (or the default on set up).
type RepeatInput struct {
	Frequency *string
	StartOn   *string
	EndOn     *string // "" clears it
	Submit    *bool
	Notify    *bool
	Enabled   *bool
}

func repeatInvalid(field, code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: field, Code: code, Message: msg}}, Warnings: []Issue{}}
}

// repeatOut is a stored repeat as the caller (user id self) sees it.
func (e *Engine) repeatOut(a Actor, x store.Repeat, self int64, ownerName, title string) RepeatOut {
	out := RepeatOut{ID: x.ID, Model: x.Model, Record: x.Record, Title: title, Owner: RepeatPerson{ID: x.Owner, Name: ownerName},
		Frequency: x.Frequency, StartOn: x.StartOn, Submit: x.Submit, Notify: x.Notify, Enabled: x.Enabled, Upcoming: []string{},
		Timezone: e.scheduleTimezone(), LastResult: x.LastResult, CreatedAt: x.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt: x.UpdatedAt.UTC().Format(time.RFC3339)}
	if out.LastResult == nil {
		out.LastResult = map[string]any{}
	}
	if x.EndOn != "" {
		v := x.EndOn
		out.EndOn = &v
	}
	if x.NextOn != "" {
		v := x.NextOn
		out.NextOn = &v
		for k := x.Seq; len(out.Upcoming) < 3; k++ {
			d := RepeatDay(x.StartOn, x.Frequency, k)
			if d == "" || (x.EndOn != "" && d > x.EndOn) {
				break
			}
			out.Upcoming = append(out.Upcoming, d)
		}
	}
	if x.LastRunAt != nil {
		v := x.LastRunAt.UTC().Format(time.RFC3339)
		out.LastRunAt = &v
	}
	out.Mine = self != 0 && self == x.Owner
	out.CanEdit = out.Mine || unrestricted(a)
	return out
}

// userName is a user's display name (commentName rules).
func userName(ctx context.Context, q pg.Querier, id int64) string {
	res, err := q.Query(ctx, "select coalesce(full_name, '') from rk_users where id = $1", id)
	if err != nil || len(res.Rows) == 0 {
		return commentName("", id)
	}
	return commentName(str(res.Rows[0][0]), id)
}

// repeatRecord loads the record a repeat is on for the caller (read permission, row scope), as GET /r/{model}/{name};
// a model that is not submittable is 422 not_submittable.
func (o *op) repeatRecord(model, name string, lock bool) (*meta.Model, store.Record, error) {
	m, rec, err := o.commentRecord(model, name, lock)
	if err != nil {
		return nil, nil, err
	}
	if !m.IsSubmittable {
		return nil, nil, repeatInvalid("model", "not_submittable", "Hanya dokumen yang bisa diajukan yang bisa diulang otomatis.")
	}
	return m, rec, nil
}

// canSetUpRepeat reports whether the caller may set up a repeat of rec: create permission on its model, and submit
// permission when submit (§6).
func (o *op) canSetUpRepeat(m *meta.Model, rec store.Record, submit bool) error {
	if err := o.authorize(m, "create", rec); err != nil {
		return err
	}
	if submit {
		if err := o.authorize(m, "submit", rec); err != nil {
			return err
		}
	}
	return nil
}

// GetRecordRepeat is GET /r/{model}/{name}/repeat for a caller who may read the record.
func (e *Engine) GetRecordRepeat(ctx context.Context, a Actor, model, name string) (*RecordRepeatOut, error) {
	var out *RecordRepeatOut
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.repeatRecord(model, name, false)
		if err != nil {
			return err
		}
		out = &RecordRepeatOut{CanCreate: toInt(rec["docstatus"]) != 2 && o.canSetUpRepeat(m, rec, false) == nil}
		x, err := store.RecordRepeat(o.ctx, o.tx, a.Org, m.Name, name, false)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		r := e.repeatOut(a, x, self, userName(o.ctx, o.tx, x.Owner), o.recordTitle(m, rec))
		out.Data = &r
		return nil
	})
	return out, err
}

// SaveRepeat is PUT /r/{model}/{name}/repeat: it sets a repeat up (created true) or changes the record's repeat (only
// the keys given). Whoever saves becomes its owner (§6). The next copy is the first one from today on (§3).
func (e *Engine) SaveRepeat(ctx context.Context, a Actor, model, name string, in RepeatInput) (*RepeatOut, bool, error) {
	var out *RepeatOut
	created := false
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.repeatRecord(model, name, true)
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		if self == 0 {
			return &StatusError{Status: 403, Code: "permission_denied", Msg: "Pengulangan dibuat oleh anggota tim."}
		}
		now := e.Now()
		x, err := store.RecordRepeat(o.ctx, o.tx, a.Org, m.Name, name, true)
		switch {
		case errors.Is(err, store.ErrNotFound):
			created = true
			x = store.Repeat{ID: store.NewRepeatID(), Org: a.Org, Model: m.Name, Record: name, Notify: true, Enabled: true, CreatedAt: now}
		case err != nil:
			return err
		case x.Owner != self && !unrestricted(a):
			return &StatusError{Status: 403, Code: "permission_denied", Msg: "Hanya yang membuat pengulangan ini dan pemilik usaha yang bisa mengubahnya."}
		}
		oldFreq, oldStart, oldSeq, wasOn := x.Frequency, x.StartOn, x.Seq, x.Enabled && x.NextOn != ""
		if created && (in.Frequency == nil || in.StartOn == nil) {
			field := "frequency"
			if in.Frequency != nil {
				field = "start_on"
			}
			return repeatInvalid(field, "required", "Pilih seberapa sering dan mulai dari tanggal berapa.")
		}
		if in.Frequency != nil {
			x.Frequency = strings.TrimSpace(*in.Frequency)
		}
		if _, ok := RepeatFrequencies[x.Frequency]; !ok {
			return repeatInvalid("frequency", "invalid", "Pilih tiap hari, minggu, bulan, 3 bulan, 6 bulan, atau tahun.")
		}
		if in.StartOn != nil {
			x.StartOn = strings.TrimSpace(*in.StartOn)
		}
		if _, ok := parseDay(x.StartOn); !ok {
			return repeatInvalid("start_on", "invalid", "Tanggal mulai harus berbentuk TTTT-BB-HH.")
		}
		if in.EndOn != nil {
			x.EndOn = strings.TrimSpace(*in.EndOn)
		}
		if x.EndOn != "" {
			if _, ok := parseDay(x.EndOn); !ok {
				return repeatInvalid("end_on", "invalid", "Tanggal selesai harus berbentuk TTTT-BB-HH.")
			}
			if x.EndOn < RepeatDay(x.StartOn, x.Frequency, 1) {
				return repeatInvalid("end_on", "end_before_start", "Tanggal selesai harus sesudah salinan pertama ("+RepeatDay(x.StartOn, x.Frequency, 1)+").")
			}
		}
		if in.Submit != nil {
			x.Submit = *in.Submit
		}
		if in.Notify != nil {
			x.Notify = *in.Notify
		}
		if in.Enabled != nil {
			x.Enabled = *in.Enabled
		}
		if x.Submit && m.Workflow != nil {
			return repeatInvalid("submit", "workflow_submit", "Dokumen ini maju lewat alur kerjanya: salinan disimpan sebagai draf.")
		}
		if x.Enabled && toInt(rec["docstatus"]) == 2 {
			return conflict("cancelled", "Dokumen yang dibatalkan tidak bisa diulang.")
		}
		if err := o.canSetUpRepeat(m, rec, x.Submit); err != nil {
			return err
		}
		if created || x.Owner != self {
			all, own, err := store.CountRepeats(o.ctx, o.tx, a.Org, self)
			if err != nil {
				return err
			}
			if own >= RepeatPerOwner || (created && all >= RepeatPerOrg) {
				return conflict("repeat_limit", fmt.Sprintf("Batas pengulangan tercapai (%d per orang, %d per usaha).", RepeatPerOwner, RepeatPerOrg))
			}
		}
		x.Owner, x.Failures = self, 0
		x.Seq, x.NextOn, x.NextAt = 1, "", nil
		if x.Enabled {
			from := 1
			if wasOn && x.Frequency == oldFreq && x.StartOn == oldStart {
				from = oldSeq // the same cycle: never back to a copy the scheduler already took
			}
			seq, day := RepeatNext(x.StartOn, x.Frequency, x.EndOn, from, e.Today())
			if day == "" {
				return repeatInvalid("end_on", "end_passed", "Tidak ada salinan lagi sebelum tanggal selesai. Ubah atau kosongkan tanggal selesai.")
			}
			x.Seq, x.NextOn, x.NextAt = seq, day, RepeatAt(day, e.repeatLoc())
		}
		if x.LastResult != nil {
			delete(x.LastResult, "reason") // owner_left, ended: what turned it off no longer holds
		}
		if err := store.SaveRepeat(o.ctx, o.tx, x, now); err != nil {
			return err
		}
		saved, err := store.GetRepeat(o.ctx, o.tx, a.Org, x.ID, false)
		if err != nil {
			return err
		}
		kind := "repeat.updated"
		if created {
			kind = "repeat.created"
		}
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, kind, m.Name+"/"+name, fmt.Sprintf("%s from %s, next %s", x.Frequency, x.StartOn, x.NextOn),
			map[string]any{"id": x.ID, "frequency": x.Frequency, "start_on": x.StartOn, "end_on": x.EndOn, "submit": x.Submit, "notify": x.Notify,
				"enabled": x.Enabled}); err != nil {
			return err
		}
		r := e.repeatOut(a, saved, self, userName(o.ctx, o.tx, self), o.recordTitle(m, rec))
		out = &r
		return nil
	})
	return out, created, err
}

// repeatForEdit loads a record's repeat, locked, for a change by its owner or the role owner (the caller checks who).
func (o *op) repeatForEdit(model, name string) (*meta.Model, store.Repeat, error) {
	return o.recordRepeatOf(model, name, true)
}

// recordRepeatOf loads a record's repeat for a caller who may read the record (lock: the record and the repeat row
// for a change); 404 repeat_not_found when it has none.
func (o *op) recordRepeatOf(model, name string, lock bool) (*meta.Model, store.Repeat, error) {
	m, _, err := o.repeatRecord(model, name, lock)
	if err != nil {
		return nil, store.Repeat{}, err
	}
	x, err := store.RecordRepeat(o.ctx, o.tx, o.actor.Org, m.Name, name, lock)
	if errors.Is(err, store.ErrNotFound) {
		return nil, store.Repeat{}, &StatusError{Status: 404, Code: "repeat_not_found", Msg: name + " tidak diulang otomatis."}
	}
	if err != nil {
		return nil, store.Repeat{}, err
	}
	return m, x, nil
}

// DeleteRepeat is DELETE /r/{model}/{name}/repeat: the repeat's owner or the role owner.
func (e *Engine) DeleteRepeat(ctx context.Context, a Actor, model, name string) error {
	return e.run(ctx, a, func(o *op) error {
		m, x, err := o.repeatForEdit(model, name)
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		if x.Owner != self && !unrestricted(a) {
			return &StatusError{Status: 403, Code: "permission_denied", Msg: "Hanya yang membuat pengulangan ini dan pemilik usaha yang bisa menghapusnya."}
		}
		if err := store.DeleteRepeat(o.ctx, o.tx, a.Org, x.ID); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "repeat.deleted", m.Name+"/"+name, x.Frequency+" from "+x.StartOn,
			map[string]any{"id": x.ID, "frequency": x.Frequency, "start_on": x.StartOn})
	})
}

// RepeatRuns is GET /r/{model}/{name}/repeat/runs for a caller who may read the record.
func (e *Engine) RepeatRuns(ctx context.Context, a Actor, model, name string) ([]store.RepeatRun, error) {
	var out []store.RepeatRun
	err := e.run(ctx, a, func(o *op) error {
		_, x, err := o.recordRepeatOf(model, name, false)
		if err != nil {
			return err
		}
		out, err = store.ListRepeatRuns(o.ctx, o.tx, a.Org, x.ID, 100)
		return err
	})
	return out, err
}

// ListRepeats is GET /repeats: the caller's own, every one for the role owner (§6). A repeat on a record the caller can
// no longer read is left out.
func (e *Engine) ListRepeats(ctx context.Context, a Actor) (*RepeatList, error) {
	out := &RepeatList{Data: []RepeatOut{}}
	err := e.run(ctx, a, func(o *op) error {
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		if self == 0 && !unrestricted(a) {
			return nil
		}
		owner := self
		if unrestricted(a) {
			owner = 0
		}
		list, err := store.ListRepeats(o.ctx, o.tx, a.Org, owner, RepeatPerOrg)
		if err != nil {
			return err
		}
		names := map[int64]string{}
		for _, x := range list {
			m := o.registry().Model(x.Model)
			if m == nil {
				continue
			}
			rec, ok := o.readable(m, x.Record)
			if !ok {
				continue
			}
			if _, ok := names[x.Owner]; !ok {
				names[x.Owner] = userName(o.ctx, o.tx, x.Owner)
			}
			out.Data = append(out.Data, e.repeatOut(a, x, self, names[x.Owner], o.recordTitle(m, rec)))
		}
		return nil
	})
	return out, err
}

// repeatSkipped is a copy that will not be made, and why (§5). off turns the repeat off.
type repeatSkipped struct {
	reason string
	off    bool
}

func (s *repeatSkipped) Error() string { return "repeat skipped: " + s.reason }

// repeatDone stops a job whose copy already has its claim.
var repeatDone = errors.New("repeat: copy already claimed")

// RepeatCopy is the input of copy k of template (§4): the fields the copy carries, date fields moved by k cycles of
// freq, child rows without their row names.
func (e *Engine) RepeatCopy(reg *meta.Registry, m *meta.Model, tpl store.Record, freq string, k int) map[string]any {
	return repeatFields(reg, m, tpl, freq, k, true)
}

// repeatSkipTypes are the field types a copy leaves out (§4): files belong to their record, a datetime takes its
// default, a password is never read back.
var repeatSkipTypes = map[string]bool{"attach": true, "image": true, "signature": true, "datetime": true, "password": true}

func repeatFields(reg *meta.Registry, m *meta.Model, rec map[string]any, freq string, k int, top bool) map[string]any {
	out := map[string]any{}
	for _, f := range m.Fields {
		if f.Compute != "" || f.ReadOnly || repeatSkipTypes[f.Type] {
			continue
		}
		if top && m.Workflow != nil && f.Name == m.Workflow.Field {
			continue
		}
		v, ok := rec[f.Name]
		if !ok || v == nil {
			continue
		}
		switch f.Type {
		case "table":
			child := reg.Model(f.Of)
			if child == nil {
				continue
			}
			list := []any{}
			for _, row := range rows(v) {
				list = append(list, repeatFields(reg, child, row, freq, k, false))
			}
			out[f.Name] = list
		case "date":
			day := ""
			switch t := v.(type) {
			case time.Time:
				day = t.Format(isoDay)
			case string:
				day = t
				if len(day) > 10 {
					day = day[:10]
				}
			}
			if moved := RepeatShift(day, freq, k); moved != "" {
				out[f.Name] = moved
			}
		default:
			out[f.Name] = v
		}
	}
	return out
}

// RepeatJobArgs are the args of the job that makes copy seq, due on day.
func RepeatJobArgs(id string, seq int, day string) map[string]any {
	return map[string]any{"repeat": id, "seq": seq, "on": day}
}

// RepeatJobOpts: one job per repeat and copy across instances (§5).
func RepeatJobOpts(org, id string, seq int) EnqueueOpts {
	return EnqueueOpts{MaxAttempts: RepeatJobAttempts, UniqueKey: "repeat:" + org + ":" + id + ":" + strconv.Itoa(seq)}
}

// refusalText is a refused write in words: the validation messages, a permission refusal, a status message.
func refusalText(err error) string {
	var ve *ValidationError
	var se *StatusError
	var pe *PermissionError
	msg := ""
	switch {
	case errors.As(err, &ve):
		parts := []string{}
		for _, is := range ve.Errors {
			parts = append(parts, is.Message)
		}
		msg = strings.Join(parts, " ")
	case errors.As(err, &pe):
		msg = pe.Error()
	case errors.As(err, &se):
		msg = se.Msg
	default:
		msg = err.Error()
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// repeatRefused reports whether err is a refusal that a retry would meet again (a rule, permission, a conflict), not a
// transient failure.
func repeatRefused(err error) bool {
	var ve *ValidationError
	var se *StatusError
	var pe *PermissionError
	return errors.As(err, &ve) || errors.As(err, &pe) || (errors.As(err, &se) && se.Status >= 400 && se.Status < 500)
}

// RunRepeat makes copy seq (due on day) of repeat id in org (§5). It answers what happened; an error is transient and
// the queue retries the job (last: this is its last attempt, so a transient failure is claimed failed instead).
func (e *Engine) RunRepeat(ctx context.Context, org, id string, seq int, day string, last bool) (map[string]any, error) {
	ctx = pg.WithOrg(ctx, org)
	x, err := store.GetRepeat(ctx, e.DB, org, id, false)
	if errors.Is(err, store.ErrNotFound) {
		return map[string]any{"repeat": id, "gone": true}, nil
	}
	if err != nil {
		return nil, err
	}
	res := map[string]any{"repeat": id, "seq": seq, "on": day}
	if _, ok, err := store.RepeatRunFor(ctx, e.DB, org, id, seq); err != nil || ok {
		res["done"] = true
		return res, err
	}
	// turned off, or changed (another start or cycle) after the tick enqueued this copy: it is no copy of it any more
	if !x.Enabled || seq >= x.Seq || RepeatDay(x.StartOn, x.Frequency, seq) != day {
		res["stale"] = true
		return res, nil
	}
	reg := e.Reg()
	m := reg.Model(x.Model)
	ownerEmail := ""
	if r, err := e.DB.Query(ctx, "select lower(email) from rk_users where id = $1", x.Owner); err != nil {
		return nil, err
	} else if len(r.Rows) > 0 {
		ownerEmail = str(r.Rows[0][0])
	}
	var actor Actor
	member := false
	if ownerEmail != "" {
		if actor, member, err = e.MemberActor(ctx, org, ownerEmail); err != nil {
			return nil, err
		}
	}
	var made store.Record
	var warns []Issue
	held := false
	switch {
	case !member:
		err = &repeatSkipped{reason: RepeatOwnerLeft, off: true}
	case m == nil || !m.IsSubmittable || !reg.IsInstalled(m.App):
		err = &repeatSkipped{reason: RepeatSourceGone, off: true}
	default:
		err = e.run(ctx, actor, func(o *op) error {
			if _, err := store.GetRepeat(o.ctx, o.tx, org, id, true); err != nil { // one copy at a time per repeat
				return err
			}
			if _, ok, err := store.RepeatRunFor(o.ctx, o.tx, org, id, seq); err != nil {
				return err
			} else if ok {
				return repeatDone
			}
			tpl, err := o.load(m, x.Record)
			if IsNotFound(err) {
				return &repeatSkipped{reason: RepeatSourceGone, off: true}
			}
			if err != nil {
				return err
			}
			out := o.e.Output(m, copyRecord(tpl))
			if o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, m.Name, "read", out) != nil ||
				o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, out, "read") != nil {
				return &repeatSkipped{reason: RepeatCannotOpen, off: true}
			}
			if toInt(tpl["docstatus"]) == 2 {
				return &repeatSkipped{reason: RepeatSourceCancelled, off: true}
			}
			r, err := o.create(m.Name, o.e.RepeatCopy(o.registry(), m, tpl, x.Frequency, seq), CreateOpts{authorize: true, Guard: true, client: true})
			if err != nil {
				return err
			}
			made, warns = r.Record, r.Warnings
			if x.Submit {
				s, err := o.submit(m.Name, str(r.Record["name"]), true)
				if err != nil {
					return err
				}
				made, held = s.Record, s.Held
				warns = append(warns, s.Warnings...)
			}
			name := str(made["name"])
			reason := ""
			if held {
				reason = "held"
			}
			if len(warns) > 0 {
				parts := []string{}
				for _, w := range warns {
					parts = append(parts, w.Message)
				}
				reason = strings.TrimPrefix(reason+"; warnings: "+strings.Join(parts, " "), "; ")
			}
			if _, err := store.ClaimRepeatRun(o.ctx, o.tx, org, id, m.Name, store.RepeatRun{Seq: seq, On: day, State: "made", Record: name,
				Reason: reason, At: o.e.Now()}); err != nil {
				return err
			}
			res["state"], res["record"], res["reason"] = "made", name, reason
			if x.Notify {
				tplName := x.Record
				if err := o.notice(NoticeEvent{ID: RepeatMadeKind + ":" + id + ":" + strconv.Itoa(seq), Kind: RepeatMadeKind, Severity: "info",
					To: NoticeTo{Emails: []string{ownerEmail}}, Title: name + " dibuat otomatis", Text: "Salinan " + tplName + " untuk " + day + ".",
					Local: func(l locale.Locale) (string, string) {
						a := map[string]string{"name": name, "template": tplName, "day": repeatDayText(l, day)}
						return locale.T(l.Language(), "{name} dibuat otomatis", a), locale.T(l.Language(), "Salinan {template} untuk {day}.", a)
					},
					Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "repeat": id}},
					noticeOpts{record: &noticeRecord{model: m.Name, name: name}}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if errors.Is(err, repeatDone) {
		res["done"] = true
		return res, nil
	}
	off, state, reason := false, "", ""
	var sk *repeatSkipped
	switch {
	case err == nil:
	case errors.As(err, &sk):
		state, reason, off = "skipped", sk.reason, sk.off
	case repeatRefused(err) || last:
		state, reason = "failed", refusalText(err)
	default:
		return nil, err // transient: the queue retries the job
	}
	failures := 0
	if state != "" {
		if _, err := store.ClaimRepeatRun(ctx, e.DB, org, id, x.Model, store.RepeatRun{Seq: seq, On: day, State: state, Reason: reason, At: e.Now()}); err != nil {
			return nil, err
		}
		res["state"], res["reason"] = state, reason
		if state == "failed" {
			failures = x.Failures + 1
			if failures >= RepeatMaxFailures {
				off = true
			}
		}
		e.repeatFailedNotice(ctx, org, x, ownerEmail, seq, day, state, reason)
	}
	result := map[string]any{"seq": seq, "on": day, "state": res["state"], "record": res["record"], "reason": res["reason"]}
	if off && state == "failed" {
		result["reason"] = RepeatFailing
		result["error"] = reason
	}
	if err := store.FinishRepeatRun(ctx, e.DB, org, id, e.Now(), result, failures, off); err != nil {
		return nil, err
	}
	if err := store.PruneRepeatRuns(ctx, e.DB, org, id, e.Now().Add(-RepeatRunsKept)); err != nil {
		return nil, err
	}
	data := map[string]any{"repeat": id, "seq": seq, "on": day, "state": res["state"], "record": res["record"], "reason": res["reason"]}
	if err := store.Audit(ctx, e.DB, org, "system", "repeat.run", x.Model+"/"+x.Record, fmt.Sprintf("copy %d on %s: %v", seq, day, res["state"]), data); err != nil {
		e.Log("repeat: audit: %v", err)
	}
	return res, nil
}

// repeatDayText is a copy's day in a reader's language ("28 Feb 2027").
func repeatDayText(l locale.Locale, day string) string {
	t, ok := parseDay(day)
	if !ok {
		return day
	}
	return locale.Date(l.Language(), t, false)
}

// repeatReasonText is an outcome's reason in words (§5).
func repeatReasonText(lang, reason string) string {
	switch reason {
	case RepeatOwnerLeft:
		return locale.T(lang, "Pembuat pengulangan sudah tidak di tim ini; pengulangan dimatikan.", nil)
	case RepeatSourceGone:
		return locale.T(lang, "Dokumen sumbernya sudah tidak ada; pengulangan dimatikan.", nil)
	case RepeatSourceCancelled:
		return locale.T(lang, "Dokumen sumbernya dibatalkan; pengulangan dimatikan.", nil)
	case RepeatCannotOpen:
		return locale.T(lang, "Pembuat pengulangan tidak bisa lagi membuka dokumen sumbernya; pengulangan dimatikan.", nil)
	case RepeatPaused:
		return locale.T(lang, "Jadwal usaha sedang dijeda.", nil)
	}
	return reason
}

// repeatFailedNotice tells the owner a copy failed or was skipped (§5), whatever notify says. Errors are logged.
func (e *Engine) repeatFailedNotice(ctx context.Context, org string, x store.Repeat, ownerEmail string, seq int, day, state, reason string) {
	if ownerEmail == "" {
		return
	}
	err := e.run(pg.WithOrg(ctx, org), Actor{Org: org, ID: "system", System: true}, func(o *op) error {
		return o.notice(NoticeEvent{ID: RepeatFailedKind + ":" + x.ID + ":" + strconv.Itoa(seq), Kind: RepeatFailedKind, Severity: "warn",
			To: NoticeTo{Emails: []string{ownerEmail}}, Title: "Salinan otomatis " + x.Record + " gagal", Text: repeatReasonText(locale.ID, reason),
			Local: func(l locale.Locale) (string, string) {
				return locale.T(l.Language(), "Salinan otomatis {template} gagal", map[string]string{"template": x.Record}), repeatReasonText(l.Language(), reason)
			},
			Link: "/app/#/r/" + x.Model + "/" + x.Record, Data: map[string]any{"model": x.Model, "name": x.Record, "repeat": x.ID, "on": day, "state": state}},
			noticeOpts{record: &noticeRecord{model: x.Model, name: x.Record}, mail: boolPtr(true)})
	})
	if err != nil {
		e.Log("repeat %s: notice: %v", x.ID, err)
	}
}

func boolPtr(b bool) *bool { return &b }

// SkipRepeatCopy claims copy seq of a due repeat skipped because the scheduler is paused (§5, contract 0070): it is
// never made later.
func (e *Engine) SkipRepeatCopy(ctx context.Context, q pg.Querier, org, id, model string, seq int, day string) error {
	_, err := store.ClaimRepeatRun(ctx, q, org, id, model, store.RepeatRun{Seq: seq, On: day, State: "skipped", Reason: RepeatPaused, At: e.Now()})
	return err
}

// renameRecordSchedules moves a record's repeat and reminders to its new name (a submit, a rename, or a merge into
// another record), contracts 0144 §7 and 0145 §7.
func (o *op) renameRecordSchedules(m *meta.Model, from, to string, merge bool) error {
	var err error
	if merge {
		err = store.MergeRecordRepeat(o.ctx, o.tx, o.actor.Org, m.Name, from, to)
	} else {
		err = store.RenameRecordRepeat(o.ctx, o.tx, o.actor.Org, m.Name, from, to)
	}
	if err != nil {
		return err
	}
	return store.RenameRecordReminders(o.ctx, o.tx, o.actor.Org, m.Name, from, to)
}

// deleteRecordSchedules is the delete step of repeats and reminders (contract 0104 §2): they go with the record.
func (o *op) deleteRecordSchedules(m *meta.Model, cur store.Record) error {
	if err := store.DeleteRecordRepeat(o.ctx, o.tx, o.actor.Org, m.Name, str(cur["name"])); err != nil {
		return err
	}
	return store.DeleteRecordReminders(o.ctx, o.tx, o.actor.Org, m.Name, str(cur["name"]))
}
