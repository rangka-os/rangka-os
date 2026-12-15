package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Reminder is one row of rk_reminders (contract 0145 §2): one member's own time and note on a record.
type Reminder struct {
	ID        string
	Org       string
	Model     string
	Record    string
	Member    int64 // rk_users id
	RemindAt  time.Time
	Timezone  string
	Note      string
	WhatsApp  bool
	State     string // pending | queued | sent | skipped | cancelled
	Reason    string
	Job       *int64
	CreatedAt time.Time
	SentAt    *time.Time
	Seq       int64
}

// Reminder states (contract 0145 §2).
const (
	ReminderPending   = "pending"
	ReminderQueued    = "queued"
	ReminderSent      = "sent"
	ReminderSkipped   = "skipped"
	ReminderCancelled = "cancelled"
)

// NewReminderID is rem_<random>.
func NewReminderID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "rem_" + hex.EncodeToString(b)
}

const reminderCols = "id, org_id, model, record, member, remind_at, timezone, note, whatsapp, state, reason, job, created_at, sent_at, seq"

func scanReminder(r []any) Reminder {
	x := Reminder{ID: str(r[0]), Org: str(r[1]), Model: str(r[2]), Record: str(r[3]), Member: toInt(r[4]), Timezone: str(r[6]),
		Note: str(r[7]), WhatsApp: r[8] == true, State: str(r[9]), Reason: str(r[10]), Seq: toInt(r[14])}
	x.RemindAt, _ = r[5].(time.Time)
	if r[11] != nil {
		j := toInt(r[11])
		x.Job = &j
	}
	x.CreatedAt, _ = r[12].(time.Time)
	if t, ok := r[13].(time.Time); ok {
		x.SentAt = &t
	}
	return x
}

func scanReminders(res *pg.Result) []Reminder {
	out := make([]Reminder, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanReminder(r))
	}
	return out
}

// InsertReminder writes a new pending reminder; it fills ID and Seq.
func InsertReminder(ctx context.Context, q pg.Querier, x *Reminder) error {
	if x.ID == "" {
		x.ID = NewReminderID()
	}
	res, err := q.Query(ctx, `insert into rk_reminders (id, org_id, model, record, member, remind_at, timezone, note, whatsapp, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) returning seq`,
		x.ID, x.Org, x.Model, x.Record, x.Member, x.RemindAt, x.Timezone, x.Note, x.WhatsApp, x.CreatedAt)
	if err != nil {
		return err
	}
	x.State = ReminderPending
	x.Seq = toInt(res.Rows[0][0])
	return nil
}

// GetReminder is one reminder by id, ErrNotFound when there is none. lock takes the row for update.
func GetReminder(ctx context.Context, q pg.Querier, org, id string, lock bool) (Reminder, error) {
	sql := "select " + reminderCols + " from rk_reminders where org_id = $1 and id = $2"
	if lock {
		sql += " for update"
	}
	res, err := q.Query(ctx, sql, org, id)
	if err != nil {
		return Reminder{}, err
	}
	if len(res.Rows) == 0 {
		return Reminder{}, ErrNotFound
	}
	return scanReminder(res.Rows[0]), nil
}

// RecordReminders lists one member's reminders on a record: pending and queued first (soonest first), then the last
// `others` of the rest, newest first.
func RecordReminders(ctx context.Context, q pg.Querier, org, model, record string, member int64, others int) ([]Reminder, error) {
	res, err := q.Query(ctx, `(select `+reminderCols+` from rk_reminders where org_id = $1 and model = $2 and record = $3 and member = $4
		and state in ('pending', 'queued') order by remind_at, seq)
		union all
		(select `+reminderCols+` from rk_reminders where org_id = $1 and model = $2 and record = $3 and member = $4
		and state not in ('pending', 'queued') order by remind_at desc, seq desc limit $5)`, org, model, record, member, others)
	if err != nil {
		return nil, err
	}
	return scanReminders(res), nil
}

// MemberReminders lists one member's reminders in org: pending ones (pending and queued) soonest first, or done ones
// (sent, skipped, cancelled) newest first.
func MemberReminders(ctx context.Context, q pg.Querier, org string, member int64, pending bool, limit, offset int) ([]Reminder, error) {
	sql := "select " + reminderCols + " from rk_reminders where org_id = $1 and member = $2 and "
	if pending {
		sql += "state in ('pending', 'queued') order by remind_at, seq"
	} else {
		sql += "state not in ('pending', 'queued') order by remind_at desc, seq desc"
	}
	res, err := q.Query(ctx, sql+" limit $3 offset $4", org, member, limit, offset)
	if err != nil {
		return nil, err
	}
	return scanReminders(res), nil
}

// CountPendingReminders counts org's pending reminders and those of member (the limits of §4).
func CountPendingReminders(ctx context.Context, q pg.Querier, org string, member int64) (all, own int64, err error) {
	res, err := q.Query(ctx, `select count(*), count(*) filter (where member = $2) from rk_reminders where org_id = $1
		and state in ('pending', 'queued')`, org, member)
	if err != nil {
		return 0, 0, err
	}
	return toInt(res.Rows[0][0]), toInt(res.Rows[0][1]), nil
}

// CancelReminder cancels a pending reminder of member; ok is false when it is not pending any more.
func CancelReminder(ctx context.Context, q pg.Querier, org, id string, member int64) (ok bool, err error) {
	res, err := q.Query(ctx, `update rk_reminders set state = 'cancelled' where org_id = $1 and id = $2 and member = $3 and state = 'pending'
		returning id`, org, id, member)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// DueReminder is a pending reminder whose time has come.
type DueReminder struct {
	Org string
	ID  string
}

// DueReminders lists up to limit pending reminders of every org whose time is at or before now, oldest first. The
// caller's context carries no org, so row-level security lets every org's rows through.
func DueReminders(ctx context.Context, q pg.Querier, now time.Time, limit int) ([]DueReminder, error) {
	res, err := q.Query(ctx, `select org_id, id from rk_reminders where state = 'pending' and remind_at <= $1 order by remind_at, seq limit $2`, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DueReminder, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, DueReminder{Org: str(r[0]), ID: str(r[1])})
	}
	return out, nil
}

// QueueReminder marks a pending reminder queued; ok is false when it is not pending any more (another tick took it).
func QueueReminder(ctx context.Context, q pg.Querier, org, id string) (ok bool, err error) {
	res, err := q.Query(ctx, "update rk_reminders set state = 'queued' where org_id = $1 and id = $2 and state = 'pending' returning id", org, id)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// FinishReminder records a queued reminder's outcome (sent or skipped).
func FinishReminder(ctx context.Context, q pg.Querier, org, id, state, reason string, job *int64, at time.Time) error {
	var j any
	if job != nil {
		j = *job
	}
	_, err := q.Exec(ctx, "update rk_reminders set state = $3, reason = $4, job = $5, sent_at = $6 where org_id = $1 and id = $2",
		org, id, state, reason, j, at)
	return err
}

// PruneReminders deletes reminders that fired or were cancelled before cutoff, for every org (contract 0145 §2).
func PruneReminders(ctx context.Context, q pg.Querier, cutoff time.Time) error {
	_, err := q.Exec(ctx, `delete from rk_reminders where state in ('sent', 'skipped', 'cancelled') and coalesce(sent_at, remind_at) < $1`, cutoff)
	return err
}

// RenameRecordReminders moves a record's reminders to its new name (a submit, a rename or a merge).
func RenameRecordReminders(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	_, err := q.Exec(ctx, "update rk_reminders set record = $4 where org_id = $1 and model = $2 and record = $3", org, model, from, to)
	return err
}

// DeleteRecordReminders removes every reminder of a record (the record is deleted).
func DeleteRecordReminders(ctx context.Context, q pg.Querier, org, model, record string) error {
	_, err := q.Exec(ctx, "delete from rk_reminders where org_id = $1 and model = $2 and record = $3", org, model, record)
	return err
}

// DeleteMemberReminders removes a member's reminders in org (they leave it, contract 0145 §7).
func DeleteMemberReminders(ctx context.Context, q pg.Querier, org string, user int64) error {
	_, err := q.Exec(ctx, "delete from rk_reminders where org_id = $1 and member = $2", org, user)
	return err
}
