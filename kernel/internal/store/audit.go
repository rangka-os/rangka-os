package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// EventsChannel is the NOTIFY channel for record, change set and job events.
const EventsChannel = "rk_events"

// Event is published with NOTIFY (inside the writing transaction, so it is delivered on commit).
type Event struct {
	Type  string `json:"type"` // record, changeset, job, approval, appearance, notice, timeline, locale
	Org   string `json:"org,omitempty"`
	Model string `json:"model,omitempty"`
	Name  string `json:"name,omitempty"`
	// Was is the record's name before this event renamed it (a submit numbering a draft), so a viewer of the old
	// name can follow it (contract 0105 §5)
	Was       string `json:"was,omitempty"`
	Op        string `json:"op,omitempty"`
	Docstatus *int64 `json:"docstatus,omitempty"`
	ID        string `json:"id,omitempty"`
	Status    string `json:"status,omitempty"`
	Kind      string `json:"kind,omitempty"`
	State     string `json:"state,omitempty"`
	// Fields carries the values of the row-scope fields of a record event (outlet), so subscribers can be
	// filtered without reading the record. Never sent to clients.
	Fields map[string]string `json:"fields,omitempty"`
	// Notice is the inbox item of a notice event (contract 0066 §4.1); ID is then the recipient's email.
	Notice map[string]any `json:"notice,omitempty"`
}

// Notify publishes an event.
func Notify(ctx context.Context, q pg.Querier, ev Event) error {
	b, _ := json.Marshal(ev)
	_, err := q.Query(ctx, "select pg_notify($1, $2)", EventsChannel, string(b))
	return err
}

// Audit writes an audit entry. Written while impersonating, data carries who is behind it (contract 0152 §5).
func Audit(ctx context.Context, q pg.Querier, org, actor, kind, target, summary string, data any) error {
	data = withImpersonation(ctx, data)
	var d any
	if data != nil {
		d = pg.JSON{V: data}
	}
	_, err := q.Query(ctx, "insert into rk_audit (org_id, actor, kind, target, summary, data) values ($1, $2, $3, $4, $5, $6)",
		org, actor, kind, target, summary, d)
	return err
}

// AuditEntry is one audit row.
type AuditEntry struct {
	At      string `json:"at"`
	Org     string `json:"org"`
	Actor   string `json:"actor"`
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Summary string `json:"summary"`
	Data    any    `json:"data,omitempty"`
}

// AuditFilter narrows ListAudit.
type AuditFilter struct {
	Orgs  []string // visible organisations ("" = installation-wide entries are always included)
	Org   string   // ?org=
	Kind  string   // ?kind= prefix
	Actor string   // ?actor=
	// HideRecordsOf leaves out entries about records (record.*, attachment.*, approval.*, action.*,
	// automation.run, hook.skipped) whose target model is in the list (row-scoped members).
	HideRecordsOf []string
	// HideAccess leaves out the access log and its exports (access.*, audit.*; contract 0123 §3.1): for callers who
	// are not an owner of the organisation read.
	HideAccess bool
	Limit      int
}

// ListAudit returns the newest entries.
func ListAudit(ctx context.Context, q pg.Querier, f AuditFilter) ([]AuditEntry, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 500 {
		f.Limit = 500
	}
	if f.HideRecordsOf == nil {
		f.HideRecordsOf = []string{} // a NULL array would hide every record entry
	}
	res, err := q.Query(ctx, `select at, actor, kind, target, summary, data, org_id from rk_audit
		where (org_id = '' or org_id = any($1)) and ($2 = '' or org_id = $2) and ($3 = '' or kind like $3 || '%') and ($4 = '' or actor = $4 or data->'impersonation'->>'by' = $4)
		and not ((kind like 'record.%' or kind like 'attachment.%' or kind like 'approval.%' or kind like 'action.%'
			or kind in ('automation.run', 'hook.skipped')) and split_part(target, '/', 1) = any($6))
		and not ($7 and (kind like 'access.%' or kind like 'audit.%'))
		order by id desc limit $5`, pg.Array(f.Orgs), f.Org, f.Kind, f.Actor, f.Limit, pg.Array(f.HideRecordsOf), f.HideAccess)
	if err != nil {
		return nil, err
	}
	out := []AuditEntry{}
	for _, r := range res.Rows {
		out = append(out, AuditEntry{At: ts(r[0]), Actor: str(r[1]), Kind: str(r[2]), Target: str(r[3]), Summary: str(r[4]), Data: r[5], Org: str(r[6])})
	}
	return out, nil
}

// AccessCollapse is how long a repeated view, list or report of one target by one actor is not written again
// (contract 0123 §2).
const AccessCollapse = 5 * time.Minute

// AuditOnce writes an access entry (kind access.*) unless the same actor wrote the same kind on the same target, with
// the same data.what, in the last window; it reports whether it wrote. The check reads rk_audit_access_idx.
func AuditOnce(ctx context.Context, q pg.Querier, org, actor, kind, target, what, summary string, data any, window time.Duration) (bool, error) {
	data = withImpersonation(ctx, data)
	var d any
	if data != nil {
		d = pg.JSON{V: data}
	}
	res, err := q.Query(ctx, `insert into rk_audit (org_id, actor, kind, target, summary, data)
		select $1, $2, $3, $4, $5, $6
		where not exists (select 1 from rk_audit where org_id = $1 and actor = $2 and target = $4 and kind = $3
			and kind like 'access.%' and at > now() - $7::int * interval '1 second' and coalesce(data->>'what', '') = $8)
		returning id`, org, actor, kind, target, summary, d, int(window/time.Second), what)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// AuditQuery narrows QueryAudit (contract 0123 §3.2). Every filter is optional except Org.
type AuditQuery struct {
	Org   string
	Actor string   // exact
	Model string   // the target's first segment, or a dashboard or report entry whose data.models has it
	Kinds []string // kinds or kind prefixes (each matches kind like <k>%)
	// From and To bound at (From inclusive, To exclusive); zero = open
	From, To time.Time
	Before   int64 // id cursor: entries older than it; 0 = from the newest
	Limit    int
}

// AuditRow is one entry of QueryAudit.
type AuditRow struct {
	ID      int64          `json:"id"`
	At      time.Time      `json:"-"`
	Actor   string         `json:"actor"`
	Kind    string         `json:"kind"`
	Target  string         `json:"target"`
	Summary string         `json:"summary"`
	Data    map[string]any `json:"data"`
}

// QueryAudit returns the organisation's entries newest first.
func QueryAudit(ctx context.Context, q pg.Querier, f AuditQuery) ([]AuditRow, error) {
	pats := make([]string, 0, len(f.Kinds))
	for _, k := range f.Kinds {
		pats = append(pats, likePrefix(k))
	}
	from, to := "", ""
	if !f.From.IsZero() {
		from = f.From.UTC().Format(time.RFC3339Nano)
	}
	if !f.To.IsZero() {
		to = f.To.UTC().Format(time.RFC3339Nano)
	}
	res, err := q.Query(ctx, `select id, at, actor, kind, target, summary, data from rk_audit
		where org_id = $1 and ($2 = '' or actor = $2 or data->'impersonation'->>'by' = $2)
		and ($3 = '' or split_part(target, '/', 1) = $3 or ((target like 'dashboard/%' or target like 'report/%') and coalesce(data->'models', '[]'::jsonb) ? $3))
		and (cardinality($4::text[]) = 0 or kind like any($4::text[]))
		and ($5 = '' or at >= $5::timestamptz) and ($6 = '' or at < $6::timestamptz)
		and ($7::bigint = 0 or id < $7::bigint)
		order by id desc limit $8`, f.Org, f.Actor, f.Model, pg.Array(pats), from, to, f.Before, f.Limit)
	if err != nil {
		return nil, err
	}
	out := make([]AuditRow, 0, len(res.Rows))
	for _, r := range res.Rows {
		row := AuditRow{ID: r[0].(int64), Actor: str(r[2]), Kind: str(r[3]), Target: str(r[4]), Summary: str(r[5])}
		row.At, _ = r[1].(time.Time)
		row.Data, _ = r[6].(map[string]any)
		out = append(out, row)
	}
	return out, nil
}
