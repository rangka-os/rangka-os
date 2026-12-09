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
	disabled        string // a reason the connector cannot run here, or ""
	keysMissing     bool
	hasAuth         bool // the connector declares auth fields: a vendor 401/403 then means its keys were refused
	lastSuccess     time.Time
	lastNeedsAuth   time.Time // newest connector.needs_auth (a failed OAuth2 refresh)
	lastKeySet      time.Time // newest secret.set of the connector (the owner's or an OAuth2 refresh's)
	lastErrorAt     time.Time
	lastErrorCode   string
	lastErrorStatus int64
	w24             HealthWindow
	active7d        bool
}

// notErrors are connector.error codes that are not a failed call: a refused webhook (anyone can send one), a run
// skipped while untested, a poll cut at MaxPollPages (it succeeded) and webhook_unconfirmed (the confirming call
// already wrote its own error). They never count in the windows, the state or last_error; recent_errors lists them.
var notErrors = []string{"webhook_refused", "connector_untested", "poll_pages_truncated", "webhook_unconfirmed"}

// authRefusal is §3's vendor_refused or oauth2_refresh_failed: the vendor (or the mail server, or the token
// endpoint) refused the stored keys. connector_needs_auth is not one: it says a key was missing at the time, which
// keysMissing reports while it lasts. Nor is a 403: a missing scope or one resource the key may not see
// (vendor_forbidden, an ordinary error).
func authRefusal(code string, status int64, hasAuth bool) (string, bool) {
	switch {
	case code == "oauth2_refresh_failed":
		return "oauth2_refresh_failed", true
	case code == "mail_auth", hasAuth && status == 401:
		return "vendor_refused", true
	}
	return "", false
}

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
	}
	// a refusal counts only while nothing has worked since and the keys have not changed since
	if why, ok := authRefusal(f.lastErrorCode, f.lastErrorStatus, f.hasAuth); ok && newer(f.lastErrorAt, f.lastSuccess) && newer(f.lastErrorAt, f.lastKeySet) {
		return "needs_auth", why
	}
	w := f.w24
	w.finish()
	lastIsError := newer(f.lastErrorAt, f.lastSuccess)
	why := "errors"
	if f.lastErrorStatus == 403 {
		why = "vendor_forbidden" // the newest failed call: check the key's permissions or scopes
	}
	switch {
	case w.Errors >= 3 && w.ErrorRate != nil && *w.ErrorRate >= 0.5 && lastIsError:
		return "failing", why
	case w.Errors > 0 && w.RateLimited == w.Errors:
		return "degraded", "rate_limited"
	case w.Errors > 0:
		return "degraded", why
	case !f.active7d && f.w24.Calls == 0:
		return "healthy", "idle"
	}
	return "healthy", "ok"
}

// HealthOpts are what the caller knows about a connector beyond the runtime.
type HealthOpts struct {
	Installed       bool
	HostUnavailable bool // a host connector this kernel does not serve (contract 0063)
}

const healthMaxMessage = 300

// Health computes one connector's health in org (contract 0080 §2, §3), with its recent errors.
func (rt *Runtime) Health(ctx context.Context, org, name string, o HealthOpts) (*Health, error) {
	out, err := rt.HealthMany(ctx, org, []string{name}, func(string) HealthOpts { return o }, true)
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// HealthMany computes the health of several connectors of org in a fixed number of queries (one per kind of fact,
// over every target at once), plus one quota query per connector with a sub-day limit and two per polled trigger.
// detail adds recent_errors.
func (rt *Runtime) HealthMany(ctx context.Context, org string, names []string, opts func(string) HealthOpts, detail bool) ([]*Health, error) {
	now := rt.now().UTC()
	d1, d7 := now.Add(-24*time.Hour), now.Add(-7*24*time.Hour)
	sandbox, err := store.IsSandbox(ctx, rt.DB, org)
	if err != nil {
		return nil, err
	}
	polls := map[string][]Poll{}
	for _, p := range Polls(rt.Reg()) {
		polls[p.Connector] = append(polls[p.Connector], p)
	}
	scrubOf := func(name string) *Scrubber {
		s, err := rt.Scrubber(ctx, org, name)
		if err != nil {
			rt.logf("connectors: health %s: scrubber: %v", name, err)
		}
		return s
	}

	type one struct {
		h     *Health
		c     map[string]any
		f     healthFacts
		hooks []string
	}
	all := make([]*one, len(names))
	byTarget := map[string]*one{}
	targets := make([]string, len(names))
	for i, name := range names {
		c, ok := rt.connector(name)
		if !ok {
			return nil, fmt.Errorf("%w: connector %s", ErrUnknown, name)
		}
		o := opts(name)
		x := &one{c: c, h: &Health{Connector: name, Label: c["label"], Installed: o.Installed, Polls: []HealthPoll{}}, hooks: []string{}}
		switch {
		case !o.Installed:
			x.f.disabled = "not_installed"
		case o.HostUnavailable:
			x.f.disabled = "host_unavailable"
		case sandbox:
			x.f.disabled = "sandbox"
		}
		if x.f.disabled == "" && meta.IsCompanyConnector(name) {
			if _, tested, _, err := rt.checked(ctx, org, name); err != nil {
				return nil, err
			} else if !tested {
				x.f.disabled = "untested"
			}
		}
		missing, err := rt.missingAuth(ctx, org, name, c)
		if err != nil {
			return nil, err
		}
		x.f.keysMissing = len(missing) > 0
		x.f.hasAuth = len(meta.AsList(meta.AsMap(c["auth"])["fields"])) > 0
		for _, t := range meta.AsList(c["triggers"]) {
			if tm := meta.AsMap(t); meta.Str(tm, "via") == "webhook" {
				x.hooks = append(x.hooks, meta.Str(tm, "name"))
			}
		}
		all[i], targets[i] = x, "connector/"+name
		byTarget[targets[i]] = x
	}
	// rows of the runtime only: actor connector:<name> for target connector/<name>
	runtimeRow := func(alias string) string { return alias + `actor = 'connector:' || substr(` + alias + `target, 11)` }

	// the windows, from the audit entries of the last 7 days, per target
	res, err := rt.DB.Query(ctx, `select target,
		count(*) filter (where kind = 'connector.call' and at > $3),
		count(*) filter (where kind = 'connector.error' and at > $3 and coalesce(data->>'code', '') <> all($5)),
		count(*) filter (where kind = 'connector.error' and at > $3 and data->>'status' = '429'),
		percentile_cont(0.5) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call' and at > $3),
		percentile_cont(0.95) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call' and at > $3),
		count(*) filter (where kind = 'connector.call'),
		count(*) filter (where kind = 'connector.error' and coalesce(data->>'code', '') <> all($5)),
		count(*) filter (where kind = 'connector.error' and data->>'status' = '429'),
		percentile_cont(0.5) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call'),
		percentile_cont(0.95) within group (order by (data->>'duration_ms')::float8) filter (where kind = 'connector.call'),
		count(*) filter (where kind = 'connector.event')
		from rk_audit where org_id = $1 and target = any($2) and target like 'connector/%'
		and kind in ('connector.call', 'connector.error', 'connector.event') and `+runtimeRow("")+` and at > $4
		group by target`, org, targets, d1, d7, notErrors)
	if err != nil {
		return nil, fmt.Errorf("connector health: %w", err)
	}
	for _, r := range res.Rows {
		x := byTarget[fmt.Sprint(r[0])]
		if x == nil {
			continue
		}
		h := x.h
		h.Window24h = HealthWindow{Calls: i64(r[1]), Errors: i64(r[2]), RateLimited: i64(r[3]), P50ms: f64(r[4]), P95ms: f64(r[5])}
		h.Window7d = HealthWindow{Calls: i64(r[6]), Errors: i64(r[7]), RateLimited: i64(r[8]), P50ms: f64(r[9]), P95ms: f64(r[10])}
		x.f.active7d = i64(r[11]) > 0
	}
	// webhook receipts per webhook trigger: a second pass keeps the windows query free of per-connector trigger lists
	hookTargets, hookTrig := []string{}, []string{}
	for i, x := range all {
		for _, t := range x.hooks {
			hookTargets, hookTrig = append(hookTargets, targets[i]), append(hookTrig, t)
		}
		if len(x.hooks) > 0 {
			x.h.Webhooks = &HealthWebhooks{}
		}
	}
	if len(hookTargets) > 0 {
		res, err := rt.DB.Query(ctx, `select a.target,
			count(*) filter (where a.kind = 'connector.event'),
			count(*) filter (where a.kind = 'connector.error' and a.data->>'code' = 'webhook_refused'),
			max(a.at) filter (where a.kind = 'connector.event')
			from rk_audit a join unnest($2::text[], $3::text[]) w(target, trigger) on a.target = w.target and a.data->>'trigger' = w.trigger
			where a.org_id = $1 and a.target = any($2) and a.target like 'connector/%' and a.kind in ('connector.event', 'connector.error')
			and `+runtimeRow("a.")+` and a.at > $4 group by a.target`, org, hookTargets, hookTrig, d1)
		if err != nil {
			return nil, fmt.Errorf("connector health: %w", err)
		}
		for _, r := range res.Rows {
			if x := byTarget[fmt.Sprint(r[0])]; x != nil && x.h.Webhooks != nil {
				x.h.Webhooks = &HealthWebhooks{Received24h: i64(r[1]), Refused24h: i64(r[2]), LastAt: tsPtr(r[3])}
			}
		}
	}

	// the newest success, OAuth2 refusal, key change and error, any age: limit 1 per target on the index
	// (org, target, kind, at desc)
	newest := func(kind, who, extra string) string {
		return `(select at from rk_audit a where a.org_id = $1 and a.target = t.target and a.target like 'connector/%' and a.kind = '` + kind +
			`' and ` + who + extra + ` order by a.at desc limit 1)`
	}
	// the actor is compared with the outer target, so the planner walks the index newest first and stops at one row
	rt1 := `a.actor = 'connector:' || substr(t.target, 11)`
	res, err = rt.DB.Query(ctx, `select t.target, `+newest("connector.call", rt1, "")+`, `+newest("connector.event", rt1, "")+`, `+
		newest("connector.needs_auth", rt1, "")+`, `+newest("secret.set", "true", "")+`, e.at, e.summary, e.data
		from unnest($2::text[]) t(target) left join lateral (select at, summary, data from rk_audit a where a.org_id = $1 and a.target = t.target
			and a.target like 'connector/%' and a.kind = 'connector.error' and `+rt1+` and coalesce(a.data->>'code', '') <> all($3)
			order by a.at desc limit 1) e on true`, org, targets, notErrors)
	if err != nil {
		return nil, fmt.Errorf("connector health: %w", err)
	}
	for _, r := range res.Rows {
		x := byTarget[fmt.Sprint(r[0])]
		if x == nil {
			continue
		}
		for _, v := range r[1:3] {
			if t, ok := v.(time.Time); ok && t.After(x.f.lastSuccess) {
				x.f.lastSuccess = t
			}
		}
		x.f.lastNeedsAuth, _ = r[3].(time.Time)
		x.f.lastKeySet, _ = r[4].(time.Time)
		if at, ok := r[5].(time.Time); ok {
			he := healthError(scrubOf(x.h.Connector), at, r[6], r[7])
			x.h.LastError = &he
			x.f.lastErrorAt, x.f.lastErrorCode, x.f.lastErrorStatus = at, he.Code, he.Status
		}
		if !x.f.lastSuccess.IsZero() {
			s := x.f.lastSuccess.UTC().Format(time.RFC3339)
			x.h.LastSuccessAt = &s
		}
	}
	if detail {
		for i, x := range all {
			res, err := rt.DB.Query(ctx, `select at, summary, data from rk_audit where org_id = $1 and target = $2 and target like 'connector/%'
				and kind = 'connector.error' and actor = $3 and at > $4 order by at desc limit 20`, org, targets[i], "connector:"+x.h.Connector, d7)
			if err != nil {
				return nil, fmt.Errorf("connector health: %w", err)
			}
			scrub := scrubOf(x.h.Connector)
			x.h.RecentErrors = []HealthError{}
			for _, r := range res.Rows {
				at, _ := r[0].(time.Time)
				x.h.RecentErrors = append(x.h.RecentErrors, healthError(scrub, at, r[1], r[2]))
			}
		}
	}

	// the queue: open jobs, and those dead-lettered in the last 7 days (index rk_jobs_connector_idx)
	res, err = rt.DB.Query(ctx, `select args->>'connector',
		count(*) filter (where state in ('available', 'retryable', 'running')),
		count(*) filter (where state = 'discarded')
		from rk_jobs where kind in ('call', 'poll') and org_id = $1 and args->>'connector' = any($2)
		and (state in ('available', 'retryable', 'running') or (state = 'discarded' and created_at > $3))
		group by 1`, org, names, d7)
	if err != nil {
		return nil, fmt.Errorf("connector health: %w", err)
	}
	for _, r := range res.Rows {
		if x := byTarget["connector/"+fmt.Sprint(r[0])]; x != nil {
			x.h.Queue = HealthQueue{Pending: i64(r[1]), Failed7d: i64(r[2])}
		}
	}

	for i, x := range all {
		h, c := x.h, x.c
		h.Window24h.finish()
		h.Window7d.finish()
		x.f.w24 = h.Window24h
		// polls: the triggers an installed flow listens to
		for _, p := range polls[h.Connector] {
			hp := HealthPoll{Trigger: p.Trigger, EveryS: int64(p.Every / time.Second),
				NextRunAt: now.Truncate(p.Every).Add(p.Every).Format(time.RFC3339)}
			res, err := rt.DB.Query(ctx, `select state, attempted_at from rk_jobs where kind in ('call', 'poll') and org_id = $1
				and args->>'connector' = $2 and kind = 'poll' and args->>'trigger' = $3 and attempted_at is not null and created_at > $4
				order by created_at desc limit 1`, org, h.Connector, p.Trigger, d7)
			if err != nil {
				return nil, fmt.Errorf("connector health: %w", err)
			}
			if len(res.Rows) == 1 {
				hp.LastState = fmt.Sprint(res.Rows[0][0])
				hp.LastRunAt = tsPtr(res.Rows[0][1])
			}
			// the trigger's own cursor, or its items' (<trigger>@<item key>, each:)
			res, err = rt.DB.Query(ctx, `select max(updated_at) from rk_poll_cursors where org_id = $1 and connector = $2
				and (trigger = $3 or left(trigger, length($3) + 1) = $3 || '@')`, org, h.Connector, p.Trigger)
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
						and actor = $3 and at > $4 and coalesce(data->>'code', '') <> all($6)
						group by date_trunc($5, at)) x`, org, targets[i], "connector:"+h.Connector, d1, q.Limit.Per, notErrors)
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
		h.State, h.Reason = classify(x.f)
	}
	out := make([]*Health, len(all))
	for i, x := range all {
		out[i] = x.h
	}
	return out, nil
}

// healthError reads one connector.error row, its message scrubbed again with the org's current keys.
func healthError(scrub *Scrubber, at time.Time, summary, data any) HealthError {
	d := meta.AsMap(data)
	msg := scrub.String(fmt.Sprint(summary))
	if rs := []rune(msg); len(rs) > healthMaxMessage {
		msg = string(rs[:healthMaxMessage]) + "…"
	}
	return HealthError{At: at.UTC().Format(time.RFC3339), Code: meta.Str(d, "code"), Action: meta.Str(d, "action"),
		Trigger: meta.Str(d, "trigger"), Status: i64(d["status"]), Message: msg}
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
