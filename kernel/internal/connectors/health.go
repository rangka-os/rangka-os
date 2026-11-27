package connectors

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Connector health (contract 0080): computed per request from the audit trail (rk_audit), the queue (rk_jobs) and
// the poll cursors, through the indexes rk_audit_connector_idx and rk_jobs_connector_idx. Every query names the org,
// the connector and a kind, and is bounded by a time window or limit 1. Only entries the runtime wrote count (actor
// connector:<name>): a flow's own audit lines about a connector do not.

// Health is one connector's health in one org (§2).
type Health struct {
	Connector     string          `json:"connector"`
	Label         any             `json:"label"`
	Installed     bool            `json:"installed"`
	State         string          `json:"state"`
	Reason        string          `json:"reason"`
	LastSuccessAt *string         `json:"last_success_at"`
	LastError     *HealthError    `json:"last_error"`
	Window24h     HealthWindow    `json:"window_24h"`
	Window7d      HealthWindow    `json:"window_7d"`
	Webhooks      *HealthWebhooks `json:"webhooks"`
	Polls         []HealthPoll    `json:"polls"`
	Quota         *HealthQuota    `json:"quota"`
	Queue         HealthQueue     `json:"queue"`
	// RecentErrors is only in the detail answer (nil leaves it out)
	RecentErrors []HealthError `json:"recent_errors,omitempty"`
}

// HealthWindow counts one window (§2).
type HealthWindow struct {
	Calls       int64    `json:"calls"`
	Errors      int64    `json:"errors"`
	ErrorRate   *float64 `json:"error_rate"`
	RateLimited int64    `json:"rate_limited"`
	P50ms       *float64 `json:"p50_ms"`
	P95ms       *float64 `json:"p95_ms"`
}

func (w *HealthWindow) finish() {
	if n := w.Calls + w.Errors; n > 0 {
		r := float64(w.Errors) / float64(n)
		w.ErrorRate = &r
	}
}

// HealthError is one connector.error entry, its message scrubbed again with the org's current keys.
type HealthError struct {
	At      string `json:"at"`
	Code    string `json:"code"`
	Action  string `json:"action,omitempty"`
	Trigger string `json:"trigger,omitempty"`
	Status  int64  `json:"status,omitempty"`
	Message string `json:"message"`
}

// HealthWebhooks counts webhook receipts and refusals in the last 24 hours.
type HealthWebhooks struct {
	Received24h int64   `json:"received_24h"`
	Refused24h  int64   `json:"refused_24h"`
	LastAt      *string `json:"last_at"`
}

// HealthPoll is one polled trigger.
type HealthPoll struct {
	Trigger    string  `json:"trigger"`
	EveryS     int64   `json:"every_s"`
	LastRunAt  *string `json:"last_run_at"`
	LastState  string  `json:"last_state"`
	NextRunAt  string  `json:"next_run_at"`
	CursorAt   *string `json:"cursor_at"`
	CursorAgeS *int64  `json:"cursor_age_s"`
}

// HealthQuota is the connector's limits: and how close the org came (§4).
type HealthQuota struct {
	Rate        string     `json:"rate"`
	Note        any        `json:"note"`
	Limit       *RateLimit `json:"limit"`
	UsedPeak24h *int64     `json:"used_peak_24h"`
	Near        bool       `json:"near"`
}

// RateLimit is a limit read from limits.rate: Count calls per second, minute, hour or day.
type RateLimit struct {
	Count int64  `json:"count"`
	Per   string `json:"per"`
}

// HealthQueue counts the connector's call and poll jobs.
type HealthQueue struct {
	Pending  int64 `json:"pending"`
	Failed7d int64 `json:"failed_7d"`
}

var rateRe = regexp.MustCompile(`(?i)^\s*(\d[\d,]*)\s*(?:[a-z]+\s*)?(?:/|\bper\s+)\s*(seconds?|secs?|s|minutes?|mins?|m|hours?|hrs?|h|days?|d)\b`)

// ParseRate reads a limit from the start of limits.rate (120/minute, 1 requests/s, 5000 per day); nil otherwise.
func ParseRate(s string) *RateLimit {
	m := rateRe.FindStringSubmatch(s)
	if m == nil {
		return nil
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	per := ""
	switch u := strings.ToLower(m[2]); {
	case strings.HasPrefix(u, "s"):
		per = "second"
	case strings.HasPrefix(u, "m"):
		per = "minute"
	case strings.HasPrefix(u, "h"):
		per = "hour"
	default:
		per = "day"
	}
	return &RateLimit{Count: n, Per: per}
}

// healthFacts are what classify needs.
type healthFacts struct {
	disabled      string // a reason the connector cannot run here, or ""
	keysMissing   bool
	lastSuccess   time.Time
	lastNeedsAuth time.Time // newest connector.needs_auth (a failed OAuth2 refresh)
	lastErrorAt   time.Time
	lastErrorCode string
	w24           HealthWindow
	active7d      bool
}

// authCodes are the errors that say the vendor or the kernel needs the owner's keys again.
var authCodes = map[string]bool{"connector_needs_auth": true, "oauth2_refresh_failed": true, "mail_auth": true}

// classify is §3: the first state that holds wins.
func classify(f healthFacts) (state, reason string) {
	newer := func(a, b time.Time) bool { return !a.IsZero() && a.After(b) }
	switch {
	case f.disabled != "":
		return "disabled", f.disabled
	case f.keysMissing && !f.lastSuccess.IsZero() && newer(f.lastNeedsAuth, f.lastSuccess):
		return "needs_auth", "oauth2_refresh_failed"
	case f.keysMissing:
		return "not_configured", "keys_missing"
	case authCodes[f.lastErrorCode] && newer(f.lastErrorAt, f.lastSuccess):
		return "needs_auth", "auth_error"
	}
	w := f.w24
	w.finish()
	lastIsError := newer(f.lastErrorAt, f.lastSuccess)
	switch {
	case w.Errors >= 3 && w.ErrorRate != nil && *w.ErrorRate >= 0.5 && lastIsError:
		return "failing", "errors"
	case w.Errors > 0 && w.RateLimited == w.Errors:
		return "degraded", "rate_limited"
	case w.Errors > 0:
		return "degraded", "errors"
	case !f.active7d && f.w24.Calls == 0:
		return "healthy", "idle"
	}
	return "healthy", "ok"
}

// HealthOpts are what the caller knows about the connector beyond the runtime.
type HealthOpts struct {
	Installed       bool
	HostUnavailable bool // a host connector this kernel does not serve (contract 0063)
	Detail          bool // add recent_errors
}

const healthMaxMessage = 300

// Health computes one connector's health in org (contract 0080 §2, §3).
func (rt *Runtime) Health(ctx context.Context, org, name string, o HealthOpts) (*Health, error) {
	c, ok := rt.connector(name)
	if !ok {
		return nil, fmt.Errorf("%w: connector %s", ErrUnknown, name)
	}
	now := rt.now().UTC()
	d1, d7 := now.Add(-24*time.Hour), now.Add(-7*24*time.Hour)
	h := &Health{Connector: name, Label: c["label"], Installed: o.Installed, Polls: []HealthPoll{}}
	target, actor := "connector/"+name, "connector:"+name
	f := healthFacts{}
	switch {
	case !o.Installed:
		f.disabled = "not_installed"
	case o.HostUnavailable:
		f.disabled = "host_unavailable"
	}
	if f.disabled == "" {
		if sb, err := store.IsSandbox(ctx, rt.DB, org); err != nil {
			return nil, err
		} else if sb {
			f.disabled = "sandbox"
		}
	}
	if f.disabled == "" && meta.IsCompanyConnector(name) {
		if _, tested, _, err := rt.checked(ctx, org, name); err != nil {
			return nil, err
		} else if !tested {
			f.disabled = "untested"
		}
	}
	missing, err := rt.missingAuth(ctx, org, name, c)
	if err != nil {
		return nil, err
	}
	f.keysMissing = len(missing) > 0

	webhookTriggers := []string{}
	for _, x := range meta.AsList(c["triggers"]) {
		t := meta.AsMap(x)
		if meta.Str(t, "via") == "webhook" {
			webhookTriggers = append(webhookTriggers, meta.Str(t, "name"))
		}
	}
	// the windows, from the audit entries of the last 7 days
	res, err := rt.DB.Query(ctx, `select
		count(*) filter (where kind = 'connector.call' and at > $4),
		count(*) filter (where kind = 'connector.error' and at > $4 and coalesce(data->>'code', '') not in ('webhook_refused', 'connector_untested')),
		count(*) filter (where kind = 'connector.error' and at > $4 and data->>'status' = '429'),
		percentile_cont(0.5) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call' and at > $4),
		percentile_cont(0.95) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call' and at > $4),
		count(*) filter (where kind = 'connector.call'),
		count(*) filter (where kind = 'connector.error' and coalesce(data->>'code', '') not in ('webhook_refused', 'connector_untested')),
		count(*) filter (where kind = 'connector.error' and data->>'status' = '429'),
		percentile_cont(0.5) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call'),
		percentile_cont(0.95) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call'),
		count(*) filter (where kind = 'connector.event' and at > $4 and data->>'trigger' = any($6)),
		count(*) filter (where kind = 'connector.error' and at > $4 and data->>'code' = 'webhook_refused'),
		max(at) filter (where kind = 'connector.event' and data->>'trigger' = any($6)),
		count(*) filter (where kind = 'connector.event')
		from rk_audit where org_id = $1 and target = $2 and target like 'connector/%'
		and kind in ('connector.call', 'connector.error', 'connector.event') and actor = $3 and at > $5`,
		org, target, actor, d1, d7, webhookTriggers)
	if err != nil {
		return nil, fmt.Errorf("connector health: %w", err)
	}
	r := res.Rows[0]
	h.Window24h = HealthWindow{Calls: i64(r[0]), Errors: i64(r[1]), RateLimited: i64(r[2]), P50ms: f64(r[3]), P95ms: f64(r[4])}
	h.Window7d = HealthWindow{Calls: i64(r[5]), Errors: i64(r[6]), RateLimited: i64(r[7]), P50ms: f64(r[8]), P95ms: f64(r[9])}
	h.Window24h.finish()
	h.Window7d.finish()
	f.w24 = h.Window24h
	f.active7d = h.Window7d.Calls+h.Window7d.Errors+i64(r[13]) > 0
	if len(webhookTriggers) > 0 {
		h.Webhooks = &HealthWebhooks{Received24h: i64(r[10]), Refused24h: i64(r[11]), LastAt: tsPtr(r[12])}
	}

	// the newest success, OAuth2 refusal and error, any age: limit 1 on the index (org, target, kind, at desc)
	newest := func(kind, extra string) string {
		return `(select at from rk_audit where org_id = $1 and target = $2 and target like 'connector/%' and kind = '` + kind +
			`' and actor = $3` + extra + ` order by at desc limit 1)`
	}
	res, err = rt.DB.Query(ctx, "select "+newest("connector.call", "")+", "+newest("connector.event", "")+", "+
		newest("connector.needs_auth", ""), org, target, actor)
	if err != nil {
		return nil, fmt.Errorf("connector health: %w", err)
	}
	for _, x := range res.Rows[0][:2] {
		if t, ok := x.(time.Time); ok && t.After(f.lastSuccess) {
			f.lastSuccess = t
		}
	}
	if t, ok := res.Rows[0][2].(time.Time); ok {
		f.lastNeedsAuth = t
	}
	if !f.lastSuccess.IsZero() {
		s := f.lastSuccess.UTC().Format(time.RFC3339)
		h.LastSuccessAt = &s
	}
	scrub, _ := rt.Scrubber(ctx, org, name)
	errRows := func(where string, args ...any) ([]HealthError, error) {
		res, err := rt.DB.Query(ctx, `select at, summary, data from rk_audit where org_id = $1 and target = $2 and target like 'connector/%'
			and kind = 'connector.error' and actor = $3 `+where, append([]any{org, target, actor}, args...)...)
		if err != nil {
			return nil, fmt.Errorf("connector health: %w", err)
		}
		out := []HealthError{}
		for _, r := range res.Rows {
			at, _ := r[0].(time.Time)
			data := meta.AsMap(r[2])
			msg := scrub.String(fmt.Sprint(r[1]))
			if rs := []rune(msg); len(rs) > healthMaxMessage {
				msg = string(rs[:healthMaxMessage]) + "…"
			}
			out = append(out, HealthError{At: at.UTC().Format(time.RFC3339), Code: meta.Str(data, "code"), Action: meta.Str(data, "action"),
				Trigger: meta.Str(data, "trigger"), Status: i64(data["status"]), Message: msg})
		}
		return out, nil
	}
	last, err := errRows(`and coalesce(data->>'code', '') <> 'webhook_refused' order by at desc limit 1`)
	if err != nil {
		return nil, err
	}
	if len(last) == 1 {
		h.LastError = &last[0]
		f.lastErrorAt, _ = time.Parse(time.RFC3339, last[0].At)
		f.lastErrorCode = last[0].Code
	}
	if o.Detail {
		if h.RecentErrors, err = errRows(`and at > $4 order by at desc limit 20`, d7); err != nil {
			return nil, err
		}
	}

	// the queue: open jobs, and those dead-lettered in the last 7 days (index rk_jobs_connector_idx)
	res, err = rt.DB.Query(ctx, `select
		(select count(*) from rk_jobs where kind in ('call', 'poll') and org_id = $1 and args->>'connector' = $2
			and state in ('available', 'retryable', 'running')),
		(select count(*) from rk_jobs where kind in ('call', 'poll') and org_id = $1 and args->>'connector' = $2
			and state = 'discarded' and created_at > $3)`, org, name, d7)
	if err != nil {
		return nil, fmt.Errorf("connector health: %w", err)
	}
	h.Queue = HealthQueue{Pending: i64(res.Rows[0][0]), Failed7d: i64(res.Rows[0][1])}

	// polls: the triggers an installed flow listens to
	for _, p := range Polls(rt.Reg()) {
		if p.Connector != name {
			continue
		}
		hp := HealthPoll{Trigger: p.Trigger, EveryS: int64(p.Every / time.Second),
			NextRunAt: now.Truncate(p.Every).Add(p.Every).Format(time.RFC3339)}
		res, err := rt.DB.Query(ctx, `select state, attempted_at from rk_jobs where kind in ('call', 'poll') and org_id = $1
			and args->>'connector' = $2 and kind = 'poll' and args->>'trigger' = $3 and attempted_at is not null and created_at > $4
			order by created_at desc limit 1`, org, name, p.Trigger, d7)
		if err != nil {
			return nil, fmt.Errorf("connector health: %w", err)
		}
		if len(res.Rows) == 1 {
			hp.LastState = fmt.Sprint(res.Rows[0][0])
			hp.LastRunAt = tsPtr(res.Rows[0][1])
		}
		res, err = rt.DB.Query(ctx, `select max(updated_at) from rk_poll_cursors where org_id = $1 and connector = $2
			and (trigger = $3 or trigger like $3 || '@%')`, org, name, p.Trigger)
		if err != nil {
			return nil, fmt.Errorf("connector health: %w", err)
		}
		if t, ok := res.Rows[0][0].(time.Time); ok {
			s := t.UTC().Format(time.RFC3339)
			age := int64(now.Sub(t) / time.Second)
			hp.CursorAt, hp.CursorAgeS = &s, &age
		}
		h.Polls = append(h.Polls, hp)
	}

	// quota: limits: as written, compared when the rate starts with a plain limit
	limits := meta.AsMap(c["limits"])
	if limits == nil {
		limits = meta.AsMap(meta.AsMap(c["experimental"])["limits"])
	}
	if limits != nil {
		q := &HealthQuota{Rate: meta.Str(limits, "rate"), Note: limits["note"], Limit: ParseRate(meta.Str(limits, "rate"))}
		if q.Limit != nil {
			var peak int64
			if q.Limit.Per == "day" {
				peak = h.Window24h.Calls + h.Window24h.Errors
			} else {
				res, err := rt.DB.Query(ctx, `select coalesce(max(n), 0) from (select count(*) n from rk_audit
					where org_id = $1 and target = $2 and target like 'connector/%' and kind in ('connector.call', 'connector.error')
					and actor = $3 and at > $4 and coalesce(data->>'code', '') not in ('webhook_refused', 'connector_untested')
					group by date_trunc($5, at)) x`, org, target, actor, d1, q.Limit.Per)
				if err != nil {
					return nil, fmt.Errorf("connector health: %w", err)
				}
				peak = i64(res.Rows[0][0])
			}
			q.UsedPeak24h = &peak
			q.Near = peak*5 >= q.Limit.Count*4
		}
		h.Quota = q
	}
	h.State, h.Reason = classify(f)
	return h, nil
}

func i64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case string:
		x, _ := strconv.ParseInt(n, 10, 64)
		return x
	}
	return 0
}

func f64(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	case int64:
		x := float64(n)
		return &x
	}
	return nil
}

func tsPtr(v any) *string {
	if t, ok := v.(time.Time); ok {
		s := t.UTC().Format(time.RFC3339)
		return &s
	}
	return nil
}
