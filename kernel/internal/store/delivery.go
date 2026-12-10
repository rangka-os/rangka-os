package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Schedule is one delivery schedule (contract 0121 §3) as stored. The engine checks it and renders it per recipient.
type Schedule struct {
	ID         string         `json:"id"`
	Owner      string         `json:"owner"`
	Name       string         `json:"name"`
	Kind       string         `json:"kind"`   // dashboard | report | view
	Source     string         `json:"source"` // the dashboard, report or view id
	Model      string         `json:"model"`  // a view's model
	Params     map[string]any `json:"params"`
	Cron       string         `json:"cron"`
	Channel    string         `json:"channel"`
	Format     string         `json:"format"`
	Recipients []string       `json:"recipients"`
	Enabled    bool           `json:"enabled"`
	NextRunAt  *time.Time     `json:"next_run_at"`
	LastRunAt  *time.Time     `json:"last_run_at"`
	LastResult map[string]any `json:"last_result"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// NewScheduleID is dlv_<random>.
func NewScheduleID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "dlv_" + hex.EncodeToString(b)
}

const scheduleCols = `id, owner, name, kind, source, model, params, cron, channel, format, recipients, enabled, next_run_at, last_run_at,
	last_result, created_at, updated_at`

func scheduleOf(r []any) Schedule {
	s := Schedule{ID: str(r[0]), Owner: str(r[1]), Name: str(r[2]), Kind: str(r[3]), Source: str(r[4]), Model: str(r[5]),
		Cron: str(r[7]), Channel: str(r[8]), Format: str(r[9]), Recipients: strList(r[10])}
	s.Params = jsonMap(r[6])
	s.Enabled, _ = r[11].(bool)
	if t, ok := r[12].(time.Time); ok {
		s.NextRunAt = &t
	}
	if t, ok := r[13].(time.Time); ok {
		s.LastRunAt = &t
	}
	s.LastResult = jsonMap(r[14])
	s.CreatedAt, _ = r[15].(time.Time)
	s.UpdatedAt, _ = r[16].(time.Time)
	return s
}

// jsonMap reads a jsonb object column; {} for anything else.
func jsonMap(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case []byte:
		var out map[string]any
		if json.Unmarshal(m, &out) == nil && out != nil {
			return out
		}
	case string:
		var out map[string]any
		if json.Unmarshal([]byte(m), &out) == nil && out != nil {
			return out
		}
	}
	return map[string]any{}
}

func paramsJSON(m map[string]any) pg.JSON {
	if m == nil {
		m = map[string]any{}
	}
	return pg.JSON{V: m}
}

// ListSchedules returns every schedule of org, newest first. The engine narrows them to what a caller sees.
func ListSchedules(ctx context.Context, q pg.Querier, org string) ([]Schedule, error) {
	res, err := q.Query(ctx, `select `+scheduleCols+` from rk_delivery_schedules where org_id = $1 order by created_at desc, id`, org)
	if err != nil {
		return nil, err
	}
	out := make([]Schedule, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scheduleOf(r))
	}
	return out, nil
}

// GetSchedule returns one schedule, ErrNotFound when org has none of that id.
func GetSchedule(ctx context.Context, q pg.Querier, org, id string) (Schedule, error) {
	res, err := q.Query(ctx, `select `+scheduleCols+` from rk_delivery_schedules where org_id = $1 and id = $2`, org, id)
	if err != nil {
		return Schedule{}, err
	}
	if len(res.Rows) == 0 {
		return Schedule{}, ErrNotFound
	}
	return scheduleOf(res.Rows[0]), nil
}

// CountSchedules counts org's schedules, and those owner owns.
func CountSchedules(ctx context.Context, q pg.Querier, org, owner string) (all, own int64, err error) {
	res, err := q.Query(ctx, `select count(*), count(*) filter (where owner = $2) from rk_delivery_schedules where org_id = $1`, org, owner)
	if err != nil {
		return 0, 0, err
	}
	all, _ = res.Rows[0][0].(int64)
	own, _ = res.Rows[0][1].(int64)
	return all, own, nil
}

// InsertSchedule writes a new schedule.
func InsertSchedule(ctx context.Context, q pg.Querier, org string, s Schedule, now time.Time) error {
	_, err := q.Exec(ctx, `insert into rk_delivery_schedules (id, org_id, owner, name, kind, source, model, params, cron, channel, format,
		recipients, enabled, next_run_at, created_at, updated_at) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15)`,
		s.ID, org, s.Owner, s.Name, s.Kind, s.Source, s.Model, paramsJSON(s.Params), s.Cron, s.Channel, s.Format, orEmpty(s.Recipients),
		s.Enabled, timeOrNil(s.NextRunAt), now)
	return err
}

// timeOrNil passes a nil time as SQL null.
func timeOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// UpdateSchedule writes every changeable column of s.
func UpdateSchedule(ctx context.Context, q pg.Querier, org string, s Schedule, now time.Time) error {
	res, err := q.Query(ctx, `update rk_delivery_schedules set name = $3, kind = $4, source = $5, model = $6, params = $7, cron = $8,
		channel = $9, format = $10, recipients = $11, enabled = $12, next_run_at = $13, updated_at = $14 where org_id = $1 and id = $2 returning id`,
		org, s.ID, s.Name, s.Kind, s.Source, s.Model, paramsJSON(s.Params), s.Cron, s.Channel, s.Format, orEmpty(s.Recipients), s.Enabled,
		timeOrNil(s.NextRunAt), now)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSchedule removes a schedule and its sends; ErrNotFound when there was none.
func DeleteSchedule(ctx context.Context, q pg.Querier, org, id string) error {
	res, err := q.Query(ctx, `delete from rk_delivery_schedules where org_id = $1 and id = $2 returning id`, org, id)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	_, err = q.Exec(ctx, `delete from rk_delivery_sends where org_id = $1 and schedule = $2`, org, id)
	return err
}

// RemoveScheduleRecipient takes email out of a schedule's recipients; a schedule left with nobody is disabled.
func RemoveScheduleRecipient(ctx context.Context, q pg.Querier, org, id, email string, now time.Time) error {
	_, err := q.Exec(ctx, `update rk_delivery_schedules set recipients = array_remove(recipients, $3::text),
		enabled = enabled and cardinality(array_remove(recipients, $3::text)) > 0,
		next_run_at = case when cardinality(array_remove(recipients, $3::text)) > 0 then next_run_at end, updated_at = $4
		where org_id = $1 and id = $2`, org, id, email, now)
	return err
}

// DueSchedule is a schedule whose next run has come (contract 0121 §6).
type DueSchedule struct {
	Org, ID, Cron string
	Next          time.Time
}

// DueSchedules lists up to limit enabled schedules of every org whose next_run_at is at or before now, oldest first.
// The caller's context carries no org (rangka.org empty), so row-level security lets every org's rows through.
func DueSchedules(ctx context.Context, q pg.Querier, now time.Time, limit int) ([]DueSchedule, error) {
	res, err := q.Query(ctx, `select org_id, id, cron, next_run_at from rk_delivery_schedules where enabled and next_run_at <= $1
		order by next_run_at, id limit $2`, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DueSchedule, 0, len(res.Rows))
	for _, r := range res.Rows {
		t, _ := r[3].(time.Time)
		out = append(out, DueSchedule{Org: str(r[0]), ID: str(r[1]), Cron: str(r[2]), Next: t})
	}
	return out, nil
}

// AdvanceSchedule moves a due schedule's next run from was to next, only when no one else moved it first; ok is false
// when another tick (or a change of the schedule) already did.
func AdvanceSchedule(ctx context.Context, q pg.Querier, org, id string, was, next time.Time) (ok bool, err error) {
	res, err := q.Query(ctx, `update rk_delivery_schedules set next_run_at = $4 where org_id = $1 and id = $2 and enabled and next_run_at = $3
		returning id`, org, id, was, next)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// DisableSchedule turns a schedule off (a cron that no longer parses).
func DisableSchedule(ctx context.Context, q pg.Querier, org, id string) error {
	_, err := q.Exec(ctx, `update rk_delivery_schedules set enabled = false, next_run_at = null where org_id = $1 and id = $2`, org, id)
	return err
}

// FinishScheduleRun records a run's outcome on its schedule.
func FinishScheduleRun(ctx context.Context, q pg.Querier, org, id string, at time.Time, result map[string]any) error {
	_, err := q.Exec(ctx, `update rk_delivery_schedules set last_run_at = $3, last_result = $4 where org_id = $1 and id = $2`,
		org, id, at, pg.JSON{V: result})
	return err
}

// Send is one recipient's outcome of a run.
type Send struct {
	Slot      time.Time `json:"slot"`
	Recipient string    `json:"recipient"`
	State     string    `json:"state"`
	Reason    string    `json:"reason"`
	Job       *int64    `json:"job,omitempty"`
	At        time.Time `json:"at"`
}

// RunSends returns the sends already written for a run, by recipient.
func RunSends(ctx context.Context, q pg.Querier, org, id string, slot time.Time) (map[string]Send, error) {
	res, err := q.Query(ctx, `select recipient, state, reason, job, at from rk_delivery_sends where org_id = $1 and schedule = $2 and slot = $3`,
		org, id, slot)
	if err != nil {
		return nil, err
	}
	out := map[string]Send{}
	for _, r := range res.Rows {
		s := Send{Slot: slot, Recipient: str(r[0]), State: str(r[1]), Reason: str(r[2])}
		if j, ok := r[3].(int64); ok {
			s.Job = &j
		}
		s.At, _ = r[4].(time.Time)
		out[s.Recipient] = s
	}
	return out, nil
}

// ClaimSend writes a recipient's outcome of a run; fresh is false when a row was already there (another worker
// wrote it first), and then nothing changes.
func ClaimSend(ctx context.Context, q pg.Querier, org, id string, slot time.Time, s Send) (fresh bool, err error) {
	var job any
	if s.Job != nil {
		job = *s.Job
	}
	res, err := q.Query(ctx, `insert into rk_delivery_sends (org_id, schedule, slot, recipient, state, reason, job, at)
		values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing returning recipient`, org, id, slot, s.Recipient, s.State, s.Reason, job, s.At)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// ListSends returns a schedule's latest sends, newest first.
func ListSends(ctx context.Context, q pg.Querier, org, id string, limit int) ([]Send, error) {
	res, err := q.Query(ctx, `select slot, recipient, state, reason, job, at from rk_delivery_sends where org_id = $1 and schedule = $2
		order by slot desc, at desc, recipient limit $3`, org, id, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Send, 0, len(res.Rows))
	for _, r := range res.Rows {
		s := Send{Recipient: str(r[1]), State: str(r[2]), Reason: str(r[3])}
		s.Slot, _ = r[0].(time.Time)
		s.Slot = s.Slot.UTC()
		if j, ok := r[4].(int64); ok {
			s.Job = &j
		}
		s.At, _ = r[5].(time.Time)
		s.At = s.At.UTC()
		out = append(out, s)
	}
	return out, nil
}

// PruneSends deletes a schedule's sends of runs before cutoff.
func PruneSends(ctx context.Context, q pg.Querier, org, id string, cutoff time.Time) error {
	_, err := q.Exec(ctx, `delete from rk_delivery_sends where org_id = $1 and schedule = $2 and slot < $3`, org, id, cutoff)
	return err
}

// MoveScheduleMember follows a member's e-mail change in org (contract 0121 §3): the schedules they own and the
// recipient lists that name them take the new address.
func MoveScheduleMember(ctx context.Context, q pg.Querier, org, from, to string) error {
	if _, err := q.Exec(ctx, `update rk_delivery_schedules set owner = $3 where org_id = $1 and owner = $2`, org, from, to); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `update rk_delivery_schedules set recipients = (select coalesce(array_agg(distinct x order by x), '{}')
		from unnest(array_replace(recipients, lower($2::text), lower($3::text))) x) where org_id = $1 and lower($2::text) = any(recipients)`, org, from, to)
	return err
}

// DeleteMemberSchedules follows a member leaving org (contract 0121 §3): the schedules they own are deleted, they are
// taken out of every other recipient list, and a schedule left with nobody is disabled.
func DeleteMemberSchedules(ctx context.Context, q pg.Querier, org string, userID int64) error {
	email := `(select lower(email) from rk_users where id = $2)`
	owned := `lower(owner) = ` + email
	if _, err := q.Exec(ctx, `delete from rk_delivery_sends where org_id = $1 and schedule in
		(select id from rk_delivery_schedules where org_id = $1 and `+owned+`)`, org, userID); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `delete from rk_delivery_schedules where org_id = $1 and `+owned, org, userID); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `update rk_delivery_schedules set recipients = array_remove(recipients, `+email+`),
		enabled = enabled and cardinality(array_remove(recipients, `+email+`)) > 0,
		next_run_at = case when cardinality(array_remove(recipients, `+email+`)) > 0 then next_run_at end
		where org_id = $1 and `+email+` = any(recipients)`, org, userID)
	return err
}

// RemoveMembersFromSchedules takes the members of org whose member record is record (contract 0056) out of every
// recipient list and deletes their sends (contract 0128 x 0121: an erased member's address and phone are personal
// data); a schedule left with nobody is disabled. The schedules they own stay theirs: the owner is the account, not
// the member record. It reports how many schedules changed.
func RemoveMembersFromSchedules(ctx context.Context, q pg.Querier, org, record string) (int64, error) {
	er, err := q.Query(ctx, `select lower(u.email) from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 and m.record = $2`, org, record)
	if err != nil || len(er.Rows) == 0 {
		return 0, err
	}
	emails := make([]string, 0, len(er.Rows))
	for _, r := range er.Rows {
		emails = append(emails, str(r[0]))
	}
	if _, err := q.Exec(ctx, `delete from rk_delivery_sends where org_id = $1 and lower(recipient) = any($2::text[])`, org, pg.Array(emails)); err != nil {
		return 0, err
	}
	res, err := q.Query(ctx, `update rk_delivery_schedules s set
			recipients = coalesce((select array_agg(x order by x) from unnest(s.recipients) x where not (x = any($2::text[]))), '{}'),
			enabled = s.enabled and exists (select 1 from unnest(s.recipients) x where not (x = any($2::text[]))),
			next_run_at = case when exists (select 1 from unnest(s.recipients) x where not (x = any($2::text[]))) then s.next_run_at end
		where s.org_id = $1 and s.recipients && $2::text[] returning s.id`, org, pg.Array(emails))
	if err != nil {
		return 0, err
	}
	return int64(len(res.Rows)), nil
}
