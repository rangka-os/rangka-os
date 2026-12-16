package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Personal reminders on records (contract 0145). A member sets a time and a note on a record for themselves; at that
// time the scheduler queues one "reminder" job (jobs/reminders.go) and FireReminder tells them once: a notice (inbox,
// push, mail by their choice) and, when asked, a WhatsApp message to their member record's phone.

const (
	// ReminderJob fires one reminder (§5).
	ReminderJob = "reminder"
	// ReminderDueKind is the notice of §6.
	ReminderDueKind = "kernel.reminder.due"
	// ReminderNoteMax is the longest note in characters (§4).
	ReminderNoteMax = 500
	// ReminderPerMember and ReminderPerOrg bound the pending reminders (§4).
	ReminderPerMember = 50
	ReminderPerOrg    = 1000
	// ReminderMaxAhead is how far ahead a reminder may be set (§3).
	ReminderMaxAhead = 366 * 24 * time.Hour
	// ReminderJobAttempts is how often the queue tries one reminder: with the queue's backoff (attempt² seconds) the
	// last try comes about 140 seconds after the first, past the per-minute notice cap (§5).
	ReminderJobAttempts = 8
	// ReminderKept is how long a reminder that fired or was cancelled is kept (§2).
	ReminderKept = 90 * 24 * time.Hour
)

// Outcome reasons of §5.
const (
	ReminderNotMember   = "not_member"
	ReminderCannotOpen  = "cannot_open"
	ReminderRateLimited = "rate_limited"
	ReminderNoPhone     = "no_phone"
)

// ReminderOut is a reminder as the API and MCP show it (§8).
type ReminderOut struct {
	ID        string  `json:"id"`
	Model     string  `json:"model"`
	Record    string  `json:"record"`
	Title     string  `json:"title"`
	At        string  `json:"at"`
	Local     string  `json:"local"`
	Timezone  string  `json:"timezone"`
	Note      string  `json:"note"`
	WhatsApp  bool    `json:"whatsapp"`
	State     string  `json:"state"`
	Reason    string  `json:"reason"`
	CreatedAt string  `json:"created_at"`
	SentAt    *string `json:"sent_at"`
}

// ReminderList is a record's reminders of the caller.
type ReminderList struct {
	Data []ReminderOut `json:"data"`
}

// MyRemindersPage is one page of the caller's reminders (GET /reminders).
type MyRemindersPage struct {
	Data              []ReminderOut `json:"data"`
	Next              *int          `json:"next"`
	Now               string        `json:"now"`
	Timezone          string        `json:"timezone"`
	WhatsAppAvailable bool          `json:"whatsapp_available"`
	HasPhone          bool          `json:"has_phone"`
}

// ReminderInput is a new reminder (§4).
type ReminderInput struct {
	At       string
	Note     string
	WhatsApp bool
}

func reminderInvalid(field, code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: field, Code: code, Message: msg}}, Warnings: []Issue{}}
}

// ParseRemindAt reads a reminder's time (§3): a wall time YYYY-MM-DDTHH:MM (seconds allowed) in loc, or an RFC 3339
// instant with an offset.
func ParseRemindAt(at string, loc *time.Location) (time.Time, bool) {
	at = strings.TrimSpace(at)
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02T15:04Z07:00", at); err == nil { // RFC 3339 without seconds
		return t, true
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, at, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// reminderOut is a stored reminder as its member sees it.
func reminderOut(x store.Reminder, title string) ReminderOut {
	out := ReminderOut{ID: x.ID, Model: x.Model, Record: x.Record, Title: title, At: x.RemindAt.UTC().Format(time.RFC3339),
		Timezone: x.Timezone, Note: x.Note, WhatsApp: x.WhatsApp, State: x.State, Reason: x.Reason, CreatedAt: x.CreatedAt.UTC().Format(time.RFC3339)}
	loc, ok := locale.Zone(x.Timezone)
	if !ok {
		loc = time.UTC
	}
	out.Local = x.RemindAt.In(loc).Format("2006-01-02T15:04")
	if out.State == store.ReminderQueued { // being sent: still pending to the person
		out.State = store.ReminderPending
	}
	if x.SentAt != nil {
		s := x.SentAt.UTC().Format(time.RFC3339)
		out.SentAt = &s
	}
	return out
}

// reminderSelf is the caller's user id, or 403 for an actor that is no person (a flow, the kernel).
func (o *op) reminderSelf() (int64, error) {
	self, err := selfID(o.ctx, o.tx, o.actor)
	if err != nil {
		return 0, err
	}
	if self == 0 {
		return 0, &StatusError{Status: 403, Code: "permission_denied", Msg: "Pengingat hanya untuk anggota tim."}
	}
	return self, nil
}

// memberZone is a member's effective time zone (contract 0125): their saved choice, else the business's.
func (o *op) memberZone(user int64) *time.Location {
	u, _, err := store.LoadUserLocale(o.ctx, o.tx, user)
	if err != nil {
		return o.e.Location()
	}
	return o.e.EffectiveLocale(u).Zone()
}

// SetReminder is POST /r/{model}/{name}/reminders: a reminder for the caller on a record they may read (§3, §4).
func (e *Engine) SetReminder(ctx context.Context, a Actor, model, name string, in ReminderInput) (*ReminderOut, error) {
	if err := e.VirtualRefusal(model, false); err != nil { // contract 0157 §5
		return nil, err
	}
	if len(in.Note) > 4*ReminderNoteMax+256 {
		return nil, reminderInvalid("note", "too_long", fmt.Sprintf("Catatan paling panjang %d karakter.", ReminderNoteMax))
	}
	note := NormalizeCommentBody(in.Note)
	if utf8.RuneCountInString(note) > ReminderNoteMax {
		return nil, reminderInvalid("note", "too_long", fmt.Sprintf("Catatan paling panjang %d karakter.", ReminderNoteMax))
	}
	hasPhone := false
	if in.WhatsApp { // read before the transaction (no second connection under its locks)
		hasPhone = e.memberHasPhone(ctx, a)
	}
	var out *ReminderOut
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		self, err := o.reminderSelf()
		if err != nil {
			return err
		}
		loc := o.memberZone(self)
		if strings.TrimSpace(in.At) == "" {
			return reminderInvalid("at", "required", "Pilih kapan kamu ingin diingatkan.")
		}
		at, ok := ParseRemindAt(in.At, loc)
		if !ok {
			return reminderInvalid("at", "invalid", "Waktu harus berbentuk TTTT-BB-HHTjj:mm.")
		}
		now := e.Now()
		if !at.After(now) {
			return reminderInvalid("at", "in_past", "Waktunya sudah lewat. Pilih waktu nanti.")
		}
		if at.Sub(now) > ReminderMaxAhead {
			return reminderInvalid("at", "too_far", "Pengingat paling jauh setahun dari sekarang.")
		}
		if in.WhatsApp && !hasPhone {
			return reminderInvalid("whatsapp", "no_phone", "Data anggotamu belum punya nomor HP, jadi WhatsApp tidak bisa dikirim.")
		}
		all, own, err := store.CountPendingReminders(o.ctx, o.tx, a.Org, self)
		if err != nil {
			return err
		}
		if own >= ReminderPerMember || all >= ReminderPerOrg {
			return conflict("reminder_limit", fmt.Sprintf("Batas pengingat tercapai (%d yang menunggu per orang).", ReminderPerMember))
		}
		x := store.Reminder{Org: a.Org, Model: m.Name, Record: name, Member: self, RemindAt: at.UTC(), Timezone: loc.String(), Note: note,
			WhatsApp: in.WhatsApp, CreatedAt: now}
		if err := store.InsertReminder(o.ctx, o.tx, &x); err != nil {
			return err
		}
		r := reminderOut(x, o.recordTitle(m, rec))
		out = &r
		return nil
	})
	return out, err
}

// RecordReminders is GET /r/{model}/{name}/reminders: the caller's own on a record they may read.
func (e *Engine) RecordReminders(ctx context.Context, a Actor, model, name string) (*ReminderList, error) {
	out := &ReminderList{Data: []ReminderOut{}}
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		self, err := o.reminderSelf()
		if err != nil {
			return err
		}
		list, err := store.RecordReminders(o.ctx, o.tx, a.Org, m.Name, name, self, 20)
		if err != nil {
			return err
		}
		title := o.recordTitle(m, rec)
		for _, x := range list {
			out.Data = append(out.Data, reminderOut(x, title))
		}
		return nil
	})
	return out, err
}

// MyReminders is GET /reminders: the caller's own, pending (soonest first) or done (newest first). A reminder on a
// record they can no longer read shows without its title.
func (e *Engine) MyReminders(ctx context.Context, a Actor, state string, limit, offset int) (*MyRemindersPage, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	if state != "" && state != "pending" && state != "done" {
		return nil, badRequest("state must be pending or done")
	}
	out := &MyRemindersPage{Data: []ReminderOut{}, Now: e.Now().UTC().Format(time.RFC3339), WhatsAppAvailable: e.deliveryConnectorOn("whatsapp"),
		HasPhone: e.memberHasPhone(ctx, a)}
	err := e.run(ctx, a, func(o *op) error {
		self, err := o.reminderSelf()
		if err != nil {
			return err
		}
		out.Timezone = o.memberZone(self).String()
		list, err := store.MemberReminders(o.ctx, o.tx, a.Org, self, state != "done", limit+1, offset)
		if err != nil {
			return err
		}
		if len(list) > limit {
			list = list[:limit]
			n := offset + limit
			out.Next = &n
		}
		for _, x := range list {
			title := ""
			if m := o.registry().Model(x.Model); m != nil {
				if rec, ok := o.readable(m, x.Record); ok {
					title = o.recordTitle(m, rec)
				}
			}
			out.Data = append(out.Data, reminderOut(x, title))
		}
		return nil
	})
	return out, err
}

// CancelReminder is DELETE /reminders/{id}: the caller's own pending reminder (§4).
func (e *Engine) CancelReminder(ctx context.Context, a Actor, id string) error {
	return e.run(ctx, a, func(o *op) error {
		self, err := o.reminderSelf()
		if err != nil {
			return err
		}
		x, err := store.GetReminder(o.ctx, o.tx, a.Org, id, true)
		if errors.Is(err, store.ErrNotFound) || (err == nil && x.Member != self) {
			return &StatusError{Status: 404, Code: "reminder_not_found", Msg: "Pengingat ini tidak ada."}
		}
		if err != nil {
			return err
		}
		ok, err := store.CancelReminder(o.ctx, o.tx, a.Org, id, self)
		if err != nil {
			return err
		}
		if !ok {
			return conflict("not_pending", "Pengingat ini sudah dikirim atau dibatalkan.")
		}
		return nil
	})
}

// memberHasPhone reports whether a's member record has a phone WhatsApp can go to (contract 0121 §2).
func (e *Engine) memberHasPhone(ctx context.Context, a Actor) bool {
	ma, ok, err := e.MemberActor(ctx, a.Org, a.ID)
	return err == nil && ok && e.MemberPhone(ctx, ma) != ""
}

// ReminderJobOpts: one job per reminder across instances and ticks (§5).
func ReminderJobOpts(org, id string) EnqueueOpts {
	return EnqueueOpts{MaxAttempts: ReminderJobAttempts, UniqueKey: "reminder:" + org + ":" + id}
}

// errReminderDropped is a notice the per-minute cap did not let through: the job retries later (§5).
var errReminderDropped = errors.New("reminder: the notice cap is full this minute; trying again")

// FireReminder tells a queued reminder's member, once (§5, §6): the notice, the WhatsApp call and the reminder's
// state are written in one transaction that holds the reminder's row, so a retry, a restart or a second worker never
// tells twice. last is the job's last attempt: a notice the cap still holds back then is given up (rate_limited).
func (e *Engine) FireReminder(ctx context.Context, org, id string, last bool) (map[string]any, error) {
	ctx = pg.WithOrg(ctx, org)
	x, err := store.GetReminder(ctx, e.DB, org, id, false)
	if errors.Is(err, store.ErrNotFound) {
		return map[string]any{"reminder": id, "gone": true}, nil
	}
	if err != nil {
		return nil, err
	}
	if x.State != store.ReminderQueued {
		return map[string]any{"reminder": id, "state": x.State, "done": true}, nil
	}
	// who they are now, read before the transaction takes the row (no second connection under its lock)
	email := ""
	if r, err := e.DB.Query(ctx, "select lower(email) from rk_users where id = $1", x.Member); err != nil {
		return nil, err
	} else if len(r.Rows) > 0 {
		email = str(r.Rows[0][0])
	}
	var actor Actor
	member := false
	if email != "" {
		if actor, member, err = e.MemberActor(ctx, org, email); err != nil {
			return nil, err
		}
	}
	phone := ""
	if member && x.WhatsApp {
		phone = e.MemberPhone(ctx, actor)
	}
	l := e.PersonLocale(ctx, e.DB, x.Member)
	res := map[string]any{"reminder": id}
	err = e.run(ctx, Actor{Org: org, ID: "system", System: true}, func(o *op) error {
		cur, err := store.GetReminder(o.ctx, o.tx, org, id, true)
		if err != nil {
			return err
		}
		if cur.State != store.ReminderQueued {
			res["state"], res["done"] = cur.State, true
			return nil
		}
		finish := func(state, reason string, job *int64) error {
			res["state"], res["reason"] = state, reason
			return store.FinishReminder(o.ctx, o.tx, org, id, state, reason, job, o.e.Now())
		}
		if !member {
			return finish(store.ReminderSkipped, ReminderNotMember, nil)
		}
		m := o.registry().Model(cur.Model)
		if m == nil {
			return finish(store.ReminderSkipped, ReminderCannotOpen, nil)
		}
		rec, err := o.load(m, cur.Record)
		if IsNotFound(err) {
			return finish(store.ReminderSkipped, ReminderCannotOpen, nil)
		}
		if err != nil {
			return err
		}
		out := o.e.Output(m, copyRecord(rec))
		if o.e.authorizeIn(o.registry(), o.ctx, o.tx, nil, actor, m.Name, "read", out) != nil ||
			o.e.guardIn(o.registry(), o.ctx, actor, m.Name, out, "read") != nil {
			return finish(store.ReminderSkipped, ReminderCannotOpen, nil)
		}
		evID := ReminderDueKind + ":" + id
		var push *pushTally
		if o.e.Notices.Push && o.e.Queue != nil && PushSiteOn(o.registry()) {
			push = &pushTally{}
		}
		name, note := cur.Record, cur.Note
		title, text := reminderTexts(locale.ID, name, note)
		sent, err := o.emit(NoticeEvent{ID: evID, Kind: ReminderDueKind, Severity: "info", To: NoticeTo{Emails: []string{email}},
			Title: title, Text: text, Local: func(l locale.Locale) (string, string) { return reminderTexts(l.Language(), name, note) },
			Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "reminder": id}},
			noticeOpts{record: &noticeRecord{model: m.Name, name: name}, mail: boolPtr(true), push: push})
		if err != nil {
			return err
		}
		if sent == 0 {
			told, err := o.tx.Query(o.ctx, "select 1 from rk_notices where org_id = $1 and event_id = $2 and user_id = $3", org, evID, cur.Member)
			if err != nil {
				return err
			}
			if len(told.Rows) == 0 { // the cap held it back (§5)
				if !last {
					return errReminderDropped
				}
				return finish(store.ReminderSkipped, ReminderRateLimited, nil)
			}
		}
		reason := ""
		var job *int64
		if cur.WhatsApp {
			if phone == "" {
				reason = ReminderNoPhone
			} else {
				msg := reminderWhatsApp(l.Language(), name, note, o.e.Notices.BaseURL+"/app/#/r/"+m.Name+"/"+name)
				ref := "reminder:" + org + ":" + id
				j, queued, err := o.e.queueText(o.ctx, o.tx, "whatsapp", org, phone, msg, map[string]any{"reminder": id}, ref, ref+":whatsapp")
				if err != nil {
					return err
				}
				if queued {
					job = &j
				} else {
					o.e.Log("reminder[whatsapp/log] %s %s: %s", id, phone, msg)
					reason = "log"
				}
			}
		}
		return finish(store.ReminderSent, reason, job)
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// reminderTexts are the notice's title and text in lang (§6).
func reminderTexts(lang, record, note string) (string, string) {
	a := map[string]string{"record": record}
	title := locale.T(lang, "Pengingat: {record}", a)
	if note == "" {
		return title, locale.T(lang, "Kamu minta diingatkan tentang {record}.", a)
	}
	return title, note
}

// reminderWhatsApp is the WhatsApp text in lang (§6).
func reminderWhatsApp(lang, record, note, link string) string {
	a := map[string]string{"record": record, "note": note, "link": link}
	if note == "" {
		return locale.T(lang, "Pengingat Rangka: {record}\n{link}", a)
	}
	return locale.T(lang, "Pengingat Rangka: {record} — {note}\n{link}", a)
}

// PruneReminders deletes reminders that fired or were cancelled long ago (§2), for every org.
func (e *Engine) PruneReminders(ctx context.Context) error {
	return store.PruneReminders(pg.WithOrg(ctx, ""), e.DB, e.Now().Add(-ReminderKept))
}
