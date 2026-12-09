# 0080 Connector health and quota

Status: proposed (27 Nov 2026) · Owner of the change: rangka-os (kernel, Console) · Affects: rangka-connectors (none:
`limits.rate` is read as it is written), rangka-apps (none) · Builds on: 0002, 0017, 0033, 0063, 0066, 0068

## Context

- The kernel audits every connector call (`connector.call`), every failure (`connector.error`, with a `code` such as
  `connector_needs_auth`, `call_failed`, `webhook_refused`), every accepted webhook or poll event (`connector.event`)
  and every OAuth2 refresh that failed (`connector.needs_auth`). Calls run as `call` jobs, polls as `poll` jobs, and
  each poll moves a cursor in `rk_poll_cursors`.
- Owners have no single place that says whether a connector is working. `/system/status` has `connectors[]` with
  24-hour counts (0002 §A.5), but it is installation-wide, says only `ok` or not, and scans the audit table without an
  index. The Console's Konektor screen shows those counts; `/catalogue` turns them into `state: error`.
- Connector files declare `limits: {rate, note}`. `rate` is free text ("120/minute", "per Midtrans account"). Vendors
  answer 429 when it is passed, and a 429 is retried by default (0002), so the owner never sees it.
- Neither the duration of a call nor its HTTP status is in the audit entry.

## Decision

### 1. What the kernel records (additions)

- `connector.call` data gains `duration_ms` (from just before the request is sent to the end of reading the answer;
  mail actions: the whole fetch or send).
- `connector.error` data gains `status` (the vendor's HTTP status, when there was one) and `duration_ms` (when a
  request was sent, a mail login or send included). Nothing else changes: messages stay scrubbed as before (0017 §7).
- No new table. Health is computed per request from `rk_audit`, `rk_jobs` and `rk_poll_cursors`, through new indexes
  (§5). A rollup table is a follow-up if a site's volume makes this slow; the indexes keep every query bounded.

### 2. Health of one connector in one org

Only entries written by the runtime count (actor `connector:<name>`): a flow's own audit lines about a connector do
not. Windows are the last 24 hours and the last 7 days.

| Field | Meaning |
| --- | --- |
| `state` | §3 |
| `reason` | why that state, a short code (§3) |
| `connector`, `label`, `installed` | the name, the connector's label, and whether the org's site installs it |
| `last_success_at` | newest `connector.call` or `connector.event`, any age |
| `last_error` | newest `connector.error` that is a failed call (not one of the codes below), any age: `{at, code, action, trigger, status, message}`, message scrubbed again with the org's current keys and cut to 300 characters |
| `window_24h`, `window_7d` | `{calls, errors, error_rate, rate_limited, p50_ms, p95_ms}`. `errors` leaves out the codes that are not a failed call: `webhook_refused` (anyone can send one), `connector_untested` (nothing was sent), `poll_pages_truncated` (the poll succeeded) and `webhook_unconfirmed` (the confirming call already wrote its own error). Counts are attempts: each retry of a call is one more call or error; `error_rate` = errors / (calls + errors), null without either; `rate_limited` counts errors with status 429; `p50_ms`/`p95_ms` over the successful calls that recorded a duration, null without any |
| `webhooks` | `{received_24h, refused_24h, last_at}` for a connector with a `via: webhook` trigger, else null. `refused` are signature or token failures (`webhook_refused`) |
| `polls` | per polled trigger (a `via: poll` trigger an installed flow listens to): `{trigger, every_s, last_run_at, last_state, next_run_at, cursor_at, cursor_age_s}`. `last_run_at`/`last_state` are the newest poll job that started in the last 7 days; `next_run_at` is the next scheduler slot (aligned to `every`); `cursor_at` the newest cursor move of the trigger (or of its items for `each:`) |
| `quota` | §4, or null without `limits:` |
| `queue` | `{pending, failed_7d}`: `call` and `poll` jobs of the connector still `available`, `retryable` or `running`, and those dead-lettered (`discarded`) that were created in the last 7 days |

### 3. State

Evaluated in this order; the first that holds wins.

| State | When | `reason` |
| --- | --- | --- |
| `disabled` | the connector cannot run in this org: it is not installed, a host connector this kernel does not serve (0063), a company connector whose current content is not tested (0033 §3), or the ruang coba (0052), where nothing is sent | `not_installed`, `host_unavailable`, `untested`, `sandbox` |
| `needs_auth` | the stored keys were refused and nothing has worked since: a required key is unset and the newest `connector.needs_auth` is newer than the last success (an OAuth2 refresh failed and the kernel dropped the token); or the keys are set and the newest failed call is a refusal, newer than both the last success and the last key change (the newest `secret.set` of the connector, the owner's or an OAuth2 refresh's). A refusal is `mail_auth`, or HTTP 401 from a connector that declares auth fields. A 403 is not: it usually means a missing scope or a resource the key may not see, so it is an ordinary error (below). `connector_needs_auth` is not a refusal: it says a key was missing, which `not_configured` reports while it lasts, so putting the key back ends it | `oauth2_refresh_failed`, `vendor_refused` |
| `not_configured` | a required key is unset | `keys_missing` |
| `failing` | in the last 24 hours at least 3 errors, an error rate of 50 % or more, and the newest outcome is an error | `vendor_forbidden` when the newest failed call was a 403 (check the key's permissions or scopes), else `errors` |
| `degraded` | in the last 24 hours any error (a 429 is an error with status 429) | `rate_limited` when every one was a 429, else `vendor_forbidden` or `errors` as for `failing` |
| `healthy` | otherwise, also when there was no traffic | `ok`, `idle` (no call, error or event in 7 days) |

A refused webhook does not change the state: anyone on the internet can send one. It is shown in `webhooks`.

### 4. Quota

`quota` = `{rate, note, limit, used_peak_24h, near}`. `rate` and `note` are the connector's `limits:` as written.
`limit` is `{count, per}` (`per`: `second`, `minute`, `hour` or `day`) when `rate` starts with a plain limit:
`120/minute`, `1 requests/s`, `5000 per day`, `60 calls/min` (a number, an optional word, `/` or `per`, a unit).
Anything else (`per Midtrans account`, `vendor ceiling 30 messages per minute …`) is `limit: null`: the text is shown,
nothing is compared. `used_peak_24h` is the most calls (successes and errors) in one `per` bucket over the last 24
hours (for `day`: the calls in the last 24 hours). `near` is true from 80 % of the limit. The kernel does not throttle:
this only shows how close the org came.

### 5. Indexes (kernel tables, `system.sql`)

```sql
create index if not exists rk_audit_connector_idx on rk_audit (org_id, target, kind, at desc) where target like 'connector/%';
create index if not exists rk_jobs_connector_idx on rk_jobs (org_id, (args->>'connector'), state, created_at desc) where kind in ('call', 'poll');
```

Every health query names the org, the connector targets (`target = any(…)`) with the index's `like` predicate, a kind,
and either a time bound or `limit 1` per target. The list endpoint asks for every connector at once: five queries for
the whole org, plus one per connector with a sub-day `limit` and two per polled trigger (before: about six per
connector). `/system/status` `connectors[]` is not covered: it has no org, so it stays a scan of the audit table until
it is org-scoped (Later). Created at boot like every kernel
table (`create … if not exists`); on a large audit table the first boot after the upgrade builds them once.

### 6. API

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/api/v1/connectors/health` | `{org, at, connectors: [health]}` for every installed connector of the org (§2 without `recent_errors`), sorted by name |
| GET | `/api/v1/connectors/{connector}/health` | one health with `recent_errors`: the 20 newest `connector.error` entries of the last 7 days (refused webhooks included), each `{at, code, action, trigger, status, message}`, scrubbed as `last_error`. A connector that is not installed answers `disabled` (`not_installed`) with what the audit still holds; an unknown name `404` |

Same access as reading connector keys (0017 §3): the org's `owner` and roles named in `config.rk` `connector_auth`;
others `403 forbidden`, Zafdoz and OIDC helpers `403 ai_forbidden`. API tokens may read. Unlike the keys routes they
answer without a secrets driver. Nothing in the answer holds a secret value: messages are the scrubbed audit text,
`limits` is from the connector file.

### 7. Console

The Konektor screen (Lapis 3) reads `/connectors/health`. On `403` (not the owner) or `404` (an older kernel) it falls
back to the `/system/status` counts; any other failure is said above the table:
- the Kesehatan column shows the state as a word with a tone (`Sehat`, `Terganggu`, `Gagal`, `Perlu disambung ulang`,
  `Belum diatur`, `Nonaktif`), never colour alone;
- the drawer's **Kesehatan** section shows the reason in a sentence, the last success and last error, both windows,
  latency, webhooks, polls, quota and the queue, and the recent errors.

### 8. Notices

The kernel raises `kernel.connector.needs_auth` (severity `warn`, to the owner, link `/console/#/connectors`) when the
stored keys of a connector are refused:
- an OAuth2 refresh fails (`refreshIfDue`, for a call and for a poll alike);
- the vendor answers 401 to a request that carried a key (a 403 raises nothing: it is a permission or scope, not a dead key);
- a mail server refuses the login (`mail_auth`).

Only for a connector that has had a successful call or event from the runtime before (`connector.call` or
`connector.event`, any age): keys that never worked are not news. A key that is simply missing (`connector_needs_auth`,
the owner removed it or never set it) raises nothing; the Console shows `not_configured`. The test run of 0033 never
raises it. At most one per connector, org and day in the site's time zone (`config.rk` `timezone`; `id`
`kernel.connector.needs_auth:<connector>:<YYYY-MM-DD>`). The kernel looks the day's id up (a memo in the process that holds the current day only, then
the inbox, then whether the connector ever worked) before it builds the notice, so a burst of refused calls takes one slot of the org's per-minute notice
budget (0066 §3), not one per call; workers racing on the first refusal may take one each. Title "`<label>` perlu
disambung ulang", text "Panggilan ke `<label>` ditolak karena kuncinya tidak berlaku lagi." It is listed in Pengaturan ›
Notifikasi like the other kernel notices (0066 §5). Never in the ruang coba.

## Later

- A `kernel.connector.failing` notice (needs a cheap failing check on the error path or a periodic sweep).
- A rollup table (`rk_connector_stats` per org, connector and hour) if the per-request queries get slow on large sites,
  with the same answer.
- Health on the web app's "Modul dan sambungan" cards (0036 §6) for the owner.
- Throttling calls to a parsed `limit` before the vendor answers 429.
- `/system/status` `connectors[]` scoped to the caller's org, so it can use `rk_audit_connector_idx`.
