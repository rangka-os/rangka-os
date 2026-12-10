# 0131: Error log, job monitor, Prometheus metrics and OTLP export

Status: as built (10 Dec 2026) · Owner of the change: rangka-os (kernel, Console) · Affects: operators (`/metrics`,
`RANGKA_METRICS_TOKEN`, `RANGKA_OTLP_*`), rangka-cloud (it may scrape `/metrics` and joins its router log to the
error log by request id) · Builds on: the kernel log contract (`docs/logging.md`, request ids and redaction), 0002
§A.5 (dead-letter replay), 0040 (request-only kernels), 0092 (webhook delivery jobs) · Issue: rangka-os#397 (part of
#339).

## Context

- A failure goes to stdout only: an HTTP 5xx is one `component=http` line, a failed job is one `component=queue`
  line, a failed flow is whatever its caller logs. An owner has no place to see what failed in their business, and an
  operator has to grep the log of every kernel instance.
- The Console's system page lists queue jobs, but the list is the newest 200, filtered in the browser, and it cannot
  replay the dead-lettered job the REST API (0002 §A.5) already replays.
- `system.rk` has `observability.otlp_endpoint`, `observability.metrics` and `observability.log_level` since 0.4.
  None of them does anything.
- A job does not know the request that queued it, so a flow that waits and fails later cannot be joined to the
  request that started it.

## Decision

### 1. The error log

#### 1.1 What is entered

| Source | When | Kind (grouping key) |
| --- | --- | --- |
| `flow` | a flow run fails: inline in a request (a record event, `POST /flows/{name}/run`, an approval decision) or in a queued job (a resumed `wait:`); entered once the unit of work's retries are over | the flow name |
| `job` | a queued job attempt fails (any kind other than a flow job, whose failure is the flow entry) | the job kind |
| `http` | a request answers 5xx or panics and nothing below it was entered | the route pattern (`POST /api/v1/r/{model}/{name}/{verb}`), never the raw path |

- One failure is one entry. A capture marks the request (or job run) it belongs to, and the layers above do not enter
  it again: a flow that fails inside a request is a `flow` entry, not also an `http` one; a flow job's failure is a
  `flow` entry, not also a `job` one.
- A flow run cut short by its caller (`context canceled`) is not entered. A write conflict that a retry fixed is no
  failure; one that ran out of retries is the `write_conflict` answer, not a flow fault.
- **Level:** `error`, except a job attempt that will be retried (`warn`).
- **Organisation:** a `flow` and a `job` entry belong to the organisation the run was for; an `http` entry to the
  organisation of the signed-in caller. A request that failed before anyone signed in (no organisation) is not stored:
  its log line has it.

#### 1.2 What an entry holds

An occurrence: time, level, message, `request_id`, `trace_id` (when traces are on, §4), `job_id` and `attempt` (a job),
`flow`, `model` and `record` (the record whose event started the flow), `actor` (the member's id), `status` (an http
entry). Its group: source, kind, code (the API error code: `validation_failed`, `permission_denied`, a
`StatusError` code, `panic`, the 5xx body's `error.code`), the latest message and level, the count, first and last
seen, the last request id, and resolved at/by.

- **Request id.** An http and an inline flow entry carry the request's id (`X-Request-Id`, `docs/logging.md`). A job
  carries the id of the request that queued it (§2.1): a flow that waits and fails a day later is entered under the
  id of the request that started it. A job queued by no request (the scheduler, the kernel) runs under a fresh id, which
  its log lines carry too.
- **Secrets never reach it.** Every message, kind, code, flow, model and record passes `logx.RedactString` before it is
  stored: registered secrets (`logx.RegisterSecret`: the database URL, the internal and master keys, connector and
  push credentials, `RANGKA_METRICS_TOKEN`, the OTLP headers), URL passwords, sensitive `key=value` pairs, bearer and
  basic credentials, and e-mail addresses. The actor is the member's id (an e-mail address), kept as `rk_audit` keeps
  it. A job's stored errors (`rk_jobs.errors`) are redacted the same way when written, and again when the job monitor
  reads them (rows written before this contract).
- An http entry's message is the 5xx body's `error.message` (the first 4 KB of the body are kept while a 5xx is
  written), else the status text; a panic's is `panic: <value>`.

#### 1.3 Grouping, budgets and retention

- **Group** = (organisation, fingerprint). The fingerprint is 16 hex characters of the sha256 of source, kind, code and
  the normalised message: UUIDs and hexadecimal runs of 8 or more characters that hold a digit become `#`, every run
  of digits `0`, white space one space. Words and quoted names stay, so `record SO-0001: stok kurang` and
  `record SO-0002: stok kurang` are one group, `field "amount"` and `field "total"` two.
- A new occurrence of a resolved group opens it again.
- **Budgets per kernel process:** at most 10 occurrence rows per group and minute (beyond, only the group's count and
  last seen move), and at most 600 captures a minute in all (beyond, the capture is dropped and counted in
  `rangka_errors_dropped_total`).
- **Retention:** at most 100 occurrences per group (the oldest go at each new one), occurrences 30 days, a group 90
  days after it was last seen; pruned at most once an hour per process.
- Tables `rk_error_groups (org_id, fingerprint unique)` and `rk_errors` (no foreign key, so an organisation archive
  restores in any table order), under row-level security like the other per-organisation tables. Both are in both
  archives, like `rk_jobs` and `rk_audit`: they are the business's operational record.

#### 1.4 API (owner only)

| Route | What |
| --- | --- |
| `GET /api/v1/system/errors` | `{data: [group], open: {http, flow, job, script}}`, the most recently seen first. Filters: `source` (`http`, `flow`, `job`, `script`), `state` (`open`, `resolved`), `level` (`error`, `warn`), `q` (a case-insensitive substring of the message, kind or code, at most 200 characters), `request_id` (groups with an occurrence of that request), `limit` (default 50, at most 200). A value it does not know is **400 `bad_filter`** |
| `GET /api/v1/system/errors/{id}` | the group with `occurrences`: its newest 50 |
| `POST /api/v1/system/errors/{id}/resolve` · `/reopen` | marks the group resolved by the caller, or open again → the group; audited `error.resolved` / `error.reopened` |

- Only an owner of the organisation (**403 `forbidden`** "Log galat hanya bisa dibuka pemilik usaha."): an entry can
  quote any record, a sensitive one (0123) included. The guard is the audit screen's (0123 §3.1): an owner by browser
  session, API token or OIDC token; the embedded assistant, a cashier PIN session, a chat relay and a paired device
  are refused like there. Another organisation's group is **404 `not_found`**.
- The routes sit behind the IP allowlist (0114 §5) like every member route; `GET /metrics` is the operator's scraper,
  no member's, and no organisation's list applies to it. A refusal (403) is not a failure and is not entered.
- An erasure (0128 §6.3) replaces the subject's values in the groups' and occurrences' messages; fingerprints stay.
- Sign-in material is redacted as a sensitive key: the `rk_session` and `rk_device` cookies, a passkey ceremony's
  `challenge_id` and its signed answer (`clientDataJSON`, `signature`, `userHandle`, `authenticatorData`,
  `attestationObject`), the account's `passkey_handle`, and enrolment and recovery codes (0127).

A group:

```json
{"id": 12, "source": "flow", "kind": "kirim_tagihan", "level": "error", "code": "validation_failed",
 "message": "flow kirim_tagihan: Nomor WhatsApp wajib diisi", "count": 3, "first_seen": "…", "last_seen": "…",
 "last_request_id": "7f3c…", "state": "open", "resolved_at": null, "resolved_by": ""}
```

### 2. The job monitor

#### 2.1 The request that queued a job

`rk_jobs.request_id` (text, default `''`) is the request id on the context that enqueued the job. A job's run carries
`request_id` (that one, or a fresh one) and `job_id` on its context: its log lines and error log entries name both.

#### 2.2 API

`GET /api/v1/system/jobs` keeps its access (every member; a member with a row scope sees only jobs they queued) and
gains filters and paging:

| Parameter | What |
| --- | --- |
| `state` | one of `available`, `running`, `retryable`, `completed`, `discarded`, `cancelled` (else **400 `bad_filter`**) |
| `kind`, `queue`, `request_id` | exact |
| `q` | a case-insensitive substring of the job id, kind or last error |
| `since` | RFC 3339: created at or after (else 400) |
| `before` | a job id: only older jobs (the next page; else 400) |
| `limit` | default 50, at most 500 |
| `facets=1` | adds `counts` (per state), `kinds` and `queues` of the caller's jobs, for the filter menus |

The answer is `{data, next}`: `next` is the `before` of the next page, `null` at the end. A job adds `request_id`,
`attempted_at` and `replay_of`; `GET /system/jobs/{id}` adds `errors` (every failed attempt: `at`, `attempt`, `error`,
redacted). Replay is unchanged (0002 §A.5): a new job with the same kind and args and `replay_of`, owner or a
`connector_auth` role.

### 3. Prometheus metrics

`GET /metrics` serves the Prometheus text format (0.0.4) when `system.rk observability.metrics` is not `false` **and**
the operator set `RANGKA_METRICS_TOKEN`; the scraper sends it as `Authorization: Bearer <token>`. Without the token
configured, or with `metrics: false`, the route is **404**; a missing or wrong bearer is **401**. The metrics are the
whole installation's, so no organisation's credential reads them.

| Metric | Type | Labels |
| --- | --- | --- |
| `rangka_http_requests_total` | counter | `method`, `route` (pattern or `unmatched`), `code` |
| `rangka_http_request_duration_seconds` | histogram | `method`, `route` (event streams and upgraded connections left out) |
| `rangka_job_runs_total` | counter | `kind`, `outcome` (`completed`, `retryable`, `discarded`, `deferred`) |
| `rangka_job_duration_seconds` | histogram | `kind` |
| `rangka_jobs` | gauge | `state` (the whole installation, read at each scrape) |
| `rangka_errors_total`, `rangka_errors_dropped_total` | counter | `source` / none |
| `rangka_script_runs_total` | counter | `trigger` (`event`, `async`, `api`, `schedule`), `outcome` (`ok`, `failed`, `limit`) (contract 0108) |
| `rangka_script_cpu_seconds` | histogram | `trigger` (script time of a run) |
| `rangka_db_pool_connections` | gauge | `state` (`open`, `idle`) |
| `rangka_realtime_connections` | gauge | none |
| `rangka_cache_up`, `rangka_realtime_up` | gauge (1/0) | `driver` (0136: `memory`/`valkey`, `postgres`/`valkey`) |
| `rangka_cache_fallback`, `rangka_realtime_relay` | gauge (1/0) | none (0136 §2: the fallback serves; §3: this instance relays) |
| `rangka_cache_requests_total` | counter | `driver`, `result` (`hit`, `miss`, `skipped`) |
| `rangka_otlp_spans_exported_total`, `rangka_otlp_spans_dropped_total`, `rangka_otlp_export_failures_total` | counter | none / `signal` (only with OTLP on) |
| `rangka_build_info` | gauge (1) | `version`, `go_version` |
| `process_start_time_seconds`, `go_goroutines`, `go_memstats_heap_alloc_bytes` | gauge | none |

Duration buckets: 5 ms to 30 s. Counters are per process: each kernel instance is scraped on its own.

### 4. OTLP export

Off by default. The operator turns it on in the environment:

| Variable | What |
| --- | --- |
| `RANGKA_OTLP_ENDPOINT` | the collector's base URL (`http` or `https`, no credentials, query or fragment); `/v1/traces` and `/v1/metrics` are appended. `OTEL_EXPORTER_OTLP_ENDPOINT` is read when it is unset |
| `RANGKA_OTLP_HEADERS` | `key=value,key2=value2`, values percent-decoded (an ingest key); `OTEL_EXPORTER_OTLP_HEADERS` is read when it is unset. The values are registered as log secrets |
| `RANGKA_OTLP_SIGNALS` | `traces`, `metrics` or both (default) |
| `RANGKA_OTLP_TRACES_SAMPLE` | 0 to 1, the share of new traces exported (default 1); a trace continued from an incoming `traceparent` follows its sampled flag |

- `system.rk observability.otlp_endpoint` counts only as a `${VAR}` reference, read from the environment; a literal is
  ignored with a start-up log line. A bad value of any variable is logged and leaves export off; the kernel starts.
- **Protocol:** OTLP/HTTP with JSON bodies (`Content-Type: application/json`, ids as hex), the encoding the OTLP
  specification defines for HTTP; every collector (the OpenTelemetry Collector, Grafana Alloy, vendors' endpoints)
  accepts it.
- **Traces.** A server span per HTTP request (name `METHOD route`; `http.request.method`, `http.route`,
  `http.response.status_code`, `rangka.request_id`; status error on 5xx), continuing the request's W3C `traceparent`
  when it has one; a consumer span per job run (`rangka.job.id`, `.kind`, `.attempt`, `rangka.request_id`); an internal
  span per flow run (`rangka.flow`). The trace id goes on the context's log fields (`trace_id`), so log lines and error
  log entries name it. Spans hold no record data: names are route patterns, flow names and job kinds.
- **Metrics.** The registry of §3 every 60 seconds: counters as cumulative monotonic sums, histograms as cumulative
  explicit-bucket histograms, gauges as gauges. Resource: `service.name` `rangka-kernel`, `service.version`,
  `service.instance.id` (the host name).
- **Never slows a request.** Spans wait in a buffer of 4096 and leave in batches of up to 512 at least every 5 seconds;
  a full buffer drops the span (counted). Requests time out after 10 seconds; a failed export is counted, not retried.
  Shutdown flushes once more (at most 5 seconds). A request-only kernel (0040) runs the exporter on its own and flushes
  spans at the end of each tick.

### 5. What the status reports, and the log level

- `/system/status` `capabilities.observability`: `{ok, log_level, metrics, otlp: {enabled, traces, metrics},
  errors_open}`: `metrics` is whether `/metrics` answers, `errors_open` the caller's organisation's open groups. Never
  the endpoint, the headers or the token.
- `observability.log_level` sets the structured (JSON) log's level at start and at every reload; the text format is
  unchanged.

### 6. Console

- **Log galat** (Lapis 0–2): open groups per source as counts, filters (status, source, level), a search that asks the
  kernel (a message, a flow, a route, or a request id: a value that looks like one is sent as `request_id`), and the
  group's drawer with its occurrences (time, request id, job, record, actor, message); **Tandai selesai** and **Buka
  lagi**; an occurrence of a job opens the job. The sidebar shows the open count. A non-owner sees why they cannot
  open it.
- **Monitor job** (Lapis 0–2): counts per state, filters (status, kind, queue) and a kernel search, paged with **Muat
  lebih banyak**; the job's drawer (times, attempts and each failed attempt's error, request id, args, result, the job
  it replays); **Ulangi job** on a dead-lettered job after a confirmation that says the call is sent again; a link to
  the error log of the job's request. The system page's queue card links to it, and its observability card shows
  Prometheus, OTLP and the open errors.
- `#/errors?request_id=…` and `#/jobs?request_id=…` open either screen on one request.

## Decisions

- **The error log lives in the kernel's database, per organisation, not in an external tracker.** The owner must see
  it from the Console of a self-hosted kernel with nothing else running, under the same row-level security and
  archives as the rest of the business's data; operators who want an external tracker have the log lines and OTLP.
- **No OpenTelemetry SDK, a small exporter instead.** The Go SDK with its OTLP exporters adds about a dozen modules
  (and gRPC with protobuf through the default exporters) to a kernel whose only dependencies are a database driver and
  a few format libraries. What the kernel needs is a counter, a histogram, a gauge and a span with attributes;
  `internal/telemetry` is about 700 lines of standard library, speaks OTLP/HTTP JSON (part of the specification, not
  an extension) and writes the Prometheus text format itself. Not covered: span events and links, exemplars,
  exponential histograms, gzip, retries of a failed export, OTLP logs.
- **`/metrics` needs the operator's token.** One kernel can host many businesses, and its metrics (route counts, job
  kinds, the pool) are the installation's, so neither an owner's session nor an API token reads them; a dedicated
  bearer token is what Prometheus `authorization` supports. `metrics: true` stays the default, so the token alone turns
  the endpoint on; `metrics: false` keeps it off even with a token.
- **OTLP is the environment's, and a literal in `system.rk` is ignored.** On a hosted kernel `system.rk` belongs to the
  business; an endpoint written there would send the installation's spans and metrics, every business's routes and job
  kinds, to a URL the business chose. A `${VAR}` reference is still read, from the operator's environment. No
  validator change follows: the schema already allows both shapes; its description now says how the kernel reads them.
- **The request id carries into jobs, and a job queued by no request gets a fresh one.** The acceptance of #397 is a
  failing flow with its request id; a flow that waits fails in a job, so the job must know its request. A fresh id for
  the scheduler's jobs keeps every entry and log line of one run joinable, rather than an empty field.
- **A flow failure is entered after the retries of its unit of work,** by wrapping the run's error in `FlowError` and
  capturing where `Engine.run` returns; capturing inside the run would enter serialization conflicts that the retry
  then fixed.
- **Entries without an organisation are not stored.** A 5xx before sign-in has no owner to show it to; storing it
  under an installation-wide row would show one business's failure to another on a hosted kernel. The log line keeps
  it.
- **The actor is not redacted,** although it is an e-mail address: the owner already sees member ids in the audit log,
  and an anonymous actor would make the entry useless. Messages are redacted, e-mail addresses in them included.
- **Every failed job attempt is an entry, retries as `warn`.** The owner sees a connector failing before the job is
  dead-lettered; grouping keeps the list short.
- **The existing jobs route keeps its access.** Members already list their jobs; filters and paging do not widen what
  they see. The error log is new and holds messages of every model, so it is owner-only.
- **No MCP tools.** Neither the audit log nor the jobs have one; an assistant session reads the error log over REST as
  the owner it acts for.
- **No skill changes.** No skill covers operations or `system.rk observability`.

## Limits

| What | Limit |
| --- | --- |
| stored message | 2000 characters (kind, code, flow, model, record, actor: 200) |
| 5xx body kept for the message | 4 KB |
| occurrences per group | 100, and 30 days |
| group without occurrences | removed 90 days after it was last seen |
| occurrence rows per group and minute (per process) | 10 |
| captures per minute (per process) | 600 |
| groups per list | 200; occurrences per group answer 50 |
| jobs per page | 500 |
| `q` | 200 characters |
| OTLP span buffer / batch / flush | 4096 / 512 / 5 s; metrics every 60 s; request timeout 10 s |

## Consequences

- Rangka Cloud can join a router 5xx to the business's error log by `request_id`, and scrape `/metrics` with the token
  it sets.
- The error log grows with failures, not with traffic: a storm of one failure is bounded by the per-group budget and a
  storm of many by the per-process one.
- A job row is a little wider (`request_id`); listing jobs by organisation uses a new index `(org_id, id desc)`.

## Tests

- `internal/errlog`: normalisation and fingerprints, redaction and limits of an entry, the capture mark, grouping,
  filters, another organisation's group, resolve and reopen by a new occurrence, the per-group and per-process
  budgets, the 100-per-group cap and retention (database).
- `internal/telemetry`: the Prometheus text (escaping, cumulative buckets), `traceparent` parsing and ratio sampling,
  the environment (fallbacks, `${VAR}` only from `system.rk`, refused values), the exporter's OTLP JSON for spans and
  metrics against a test collector (headers, hex ids, parent and child), the full buffer and a failing collector
  counted, the middleware's route-pattern counting and the pattern handed back to `logx.HTTP`.
- `internal/server`: a failing flow is in the error log with its request id, inline and from a queued job started by a
  request (and not a second time as an http or job entry); 5xx and panics are http entries in the caller's
  organisation, a request without an organisation is not stored; a registered secret and an e-mail address reach
  neither `rk_jobs.errors`, the error log nor the job monitor; owner-only routes, 400 and 404; resolve, audit, reopen by
  a new occurrence; the status' observability; the job monitor's filters, search, paging and facets; `/metrics` 404
  without a token, 401 without or with a wrong bearer, the metrics with it, 404 with `metrics: false`.
- `web/console/test_console.py`: both screens at every width and theme; the error log's open list, a group's drawer,
  Tandai selesai, the request-id search; the monitor's state filter, a replay after its confirmation opening the new
  job, a retryable job refused; a non-owner sees the owner-only notice.
