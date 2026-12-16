# 0155 Request profiler

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel pg layer, REST, realtime hub,
Console) · Affects: owners (a Console screen, *Profil permintaan*), operators (nothing to configure) · Builds on: 0010 §4
(row-level security), 0123 §3.1 (who may read the audit screen), 0131 (error log, request ids, the Console's Log galat),
0136 §3 (events across instances) · Issue: rangka-os/rangka-os#403 (part of #339)

## Context

- "Kasir bilang layar Penjualan lambat" has no answer today. The slow-request log line (`docs/logging.md`) says a
  route took more than a second, not why: whether it ran 3 statements or 300, or which one took the time.
- Every database statement the kernel runs goes through `internal/pg` (`query` and `exec`, for the pool, a held
  connection and a transaction alike), and every signed-in request through the API's `authed` wrapper, which knows the
  organisation. Those two places see everything a profiler needs.
- A profiler that is always on costs every request of every organisation. The issue's acceptance is that the recorder
  adds no overhead when it is off.

## Decision

### 1. Words

- **Recording** (UI: *rekaman*): a time-boxed window in which the kernel records the requests of one organisation. A
  row of `rk_profiles`: who started it, when, until when (`ends_at`), and when and by whom it was stopped (`stopped_at`,
  `stopped_by`; `stop_reason` `stopped` or `expired`).
- **Recorded request**: one request of that organisation served while the recording ran: route, status, total time,
  the number of statements and their time, and the statements themselves (§3). A row of `rk_profile_requests`.

### 2. Who records what, and for how long

1. **Owner only.** Starting, stopping, reading and deleting recordings is for an owner of the organisation, with the
   guard of the error log (0131 §1.4, 0123 §3.1): an owner by browser session, API token or OIDC token. The embedded
   assistant, a cashier PIN session, a chat relay and a paired device get **403 `forbidden`** ("Profil permintaan hanya
   bisa dibuka pemilik usaha."). Statement text names tables and columns, and a request's timing tells who did what.
2. **Time-boxed.** `minutes` 1 to 30 (default 10; **400 `invalid`** outside). At most one running recording per
   organisation (**409 `profile_running`**, also when two owners start at once: a unique index decides). It ends by
   itself at `ends_at` or when the owner stops it.
3. **Every member's requests.** While a recording runs, every signed-in REST request of that organisation is recorded,
   whoever makes it (the cashier's slow screen is the point). Requests of other organisations are not. Not recorded: the
   profiler's own routes (`/api/v1/system/profiles…`), event streams (`GET /api/v1/events` and any `text/event-stream`
   answer), requests no one signed in to (no organisation), MCP calls and queued jobs (§8).
4. **Across instances.** Starting and stopping publish an internal `profile` event on the realtime channel (0136 §3,
   like `session_end`, never sent to a client): every kernel instance reloads that organisation's running recording.
   A kernel loads the running recordings when it starts. A request-only kernel (0040 §4) knows the recordings that ran
   when it started and those started through it.

### 3. What a recorded request holds

| Field | What |
| --- | --- |
| `at` | when the request started |
| `method`, `route` | the ServeMux pattern (`GET /api/v1/r/{model}`), never the raw path: it carries record names |
| `status` | the HTTP status answered (500 for a panic) |
| `duration_ms` | wall time from when the API's handler chain took the request (before sign-in is resolved) to the handler's return |
| `sql_count`, `sql_ms` | every statement the request ran, kept or not, and their summed time |
| `request_id`, `actor` | the request id (`X-Request-Id`, 0131) and the member's id |
| `statements` | up to 200: `seq` (order in the request), `sql`, `ms`, `rows`, `params` (how many), `error` (the SQLSTATE) |
| `trimmed` | how many statements were not kept |

- **No values, ever.** Parameters are never recorded: a statement keeps only how many it had (`params`). The statement
  text is redacted before it is stored: string literals (`'…'`, `E'…'`, dollar-quoted bodies) become `'?'`, numeric
  literals `?`, comments are dropped and white space folds to one space. Placeholders (`$1`), identifiers and keywords
  stay. A failed statement keeps its SQLSTATE, never the server's message (a unique violation's detail quotes the
  value). The text is cut at 2,000 characters.
- `rows` is what the command tag says (rows returned or changed).
- `begin` and `commit` are statements too: a transaction's round trips are part of the time.
- Beyond 200 statements, the slowest are kept (a faster kept one makes room) and `trimmed` counts the rest; `sql_count`
  and `sql_ms` still count every one.

### 4. Limits and memory

| What | Limit |
| --- | --- |
| A recording | 1 to 30 minutes, default 10; one running per organisation |
| Requests per recording | 2,000; beyond, counted in `dropped` and not stored |
| Statements kept per request | 200 (the slowest when more ran) |
| Statement text | 2,000 characters after redaction (4,000 held while the request runs) |
| Requests waiting to be stored | 256 per kernel process; beyond, counted in `dropped` |
| Recordings kept | 10 per organisation, each 7 days after it ended |

- Nothing grows without bound in memory: a request in flight holds at most 200 statements, and finished requests wait
  in a queue of 256 for one writer goroutine that stores them. The writer runs only while a recording ran recently and
  stops when the queue is empty.
- The cap of 2,000 is kept by the database (the insert happens only while `rk_profiles.requests` is under it), so
  several instances together never pass it.
- **Purged:** recordings that ended more than 7 days ago, and every recording beyond an organisation's newest 10, are
  deleted with their requests when a recording starts, when a kernel starts and at most once an hour while recordings
  are stored. The owner can delete a recording that is not running.

### 5. No overhead when off

- `internal/pg` gates on one process-wide atomic counter of running recordings: `query` and `exec` read it, and only
  when it is not zero look at the context for a recorder. With no recording running, the statement path does one
  atomic load and nothing else: no allocation, no context lookup, no clock read.
- The HTTP side gates the same way: the profiling middleware and the `authed` hook each read one atomic flag of the
  process's profiler and call straight through when it is off.
- Tests prove it (§10): `testing.AllocsPerRun` is 0 for the statement gate and for the middleware with the profiler
  off, and the benchmarks compare the gate off, on for another organisation, and on.
- While some organisation records, the other organisations' requests pay a little: four small allocations per
  request (about 600 bytes: the record, the status writer, the context) and a check per statement, until their
  caller is known and the recorder lets go of them. Measured on a 4-core i5-6500: the statement gate off 2.3 ns, on
  without a recorder 8 ns; the middleware off 6.8 ns against 2 ns for the bare handler, 0 allocations either way.

### 6. API

| Route | What |
| --- | --- |
| `GET /api/v1/system/profiles` | `{data: [recording], running: recording \| null, limits}`: the organisation's recordings, newest first (at most 10) |
| `POST /api/v1/system/profiles {minutes?}` | starts a recording → `201` the recording; audited `profile.started` |
| `POST /api/v1/system/profiles/{id}/stop` | stops it → the recording (a recording already over answers as it is); audited `profile.stopped` |
| `DELETE /api/v1/system/profiles/{id}` | deletes a recording that is not running and its requests → `204` (`409 profile_running` while it runs); audited `profile.deleted` |
| `GET /api/v1/system/profiles/{id}` | the recording with `routes` (per method and route: `count`, `avg_ms`, `p95_ms`, `max_ms`, `avg_sql_count`, `avg_sql_ms`, `errors`, slowest total first, at most 50) and `statements` (the same text across requests: `count`, `requests`, `total_ms`, `avg_ms`, `max_ms`, most total time first, at most 20) |
| `GET /api/v1/system/profiles/{id}/requests` | the recorded requests without statements. `route` (exact pattern), `sort` (`slowest` default, `newest`, `sql`: most statement time), `min_ms`, `limit` (default 50, at most 200), `offset`; an unknown `sort` or a bad number → **400 `bad_filter`** |
| `GET /api/v1/system/profiles/{id}/requests/{rid}` | one request with its `statements` in order |

A recording:

```json
{"id": 4, "started_by": "ceo@saga.co.id", "started_at": "…", "ends_at": "…", "stopped_at": null, "stopped_by": "",
 "stop_reason": "", "state": "running", "requests": 213, "dropped": 0}
```

`state` is `running` or `ended`. Another organisation's recording is **404 `not_found`**. The routes sit behind the IP
allowlist (0114 §5) like every member route. While an owner views as a member (0152) the member is no owner, so every
route answers 403.

### 7. Console

*Profil permintaan* (`#/profiler`, in *Lapis 0–2 · Kernel dan sistem*, next to *Log galat*):

- The running recording with its end time and **Hentikan**, or **Mulai merekam** with the length (5, 10, 15 or 30
  minutes). The screen says that values are never recorded and that other members' requests are recorded too.
- Under a recording: the routes (slowest total first), the statements that took the most time across requests, and
  the requests (sort by slowest, newest or most statement time; filter by route). A request opens a drawer: route,
  status, total time, the share spent in the database, statements grouped by text with their count ("dipanggil 48×":
  the N+1 sign), then every kept statement in order with its time, slowest marked.
- Earlier recordings are listed with **Hapus**. A member who is not an owner sees "Hanya pemilik usaha".

## Decisions made while building (the issue left them open)

1. **Stored in the database, not in one process's memory.** The issue says "Console view" for "N minutes": a kernel
   runs as several instances (k3s pods, request-only processes), and the owner's view must show the requests whichever
   instance served them. Memory holds only the request in flight and the write queue.
2. **One gate in `internal/pg`, not a pgx tracer.** pgx's `QueryTracer` is per pool and runs for every statement once
   set; the kernel's own `query`/`exec` wrappers are where an atomic check costs nothing and where the request's
   context is at hand. `COPY` and `LISTEN` are not recorded (backups, imports and the realtime listener, not screens).
3. **The org is known late, so the recorder starts early.** The middleware starts a record before sign-in is resolved
   (so the session lookup's statements count) and the `authed` wrapper tells it the organisation; a request of an
   organisation that is not recording is let go of there, and its statements stop being collected.
4. **Every member's requests**, not only the owner's: the slow screen is usually someone else's.
5. **Owner only, with the error log's guard**, because statement text and timings describe the business's data and
   people; no `.rk` key (a site that never records behaves exactly as before).
6. **The slowest 200 statements are kept** when a request ran more, rather than the first 200: the slow one is what the
   owner is looking for, and `seq` keeps their order.
7. **Redaction is lexical and conservative**: every literal goes, whatever it was. The kernel passes values as
   parameters, so redaction rarely changes anything; it is the backstop for SQL built with quoted literals.
8. **Recordings are in backups like the error log** (`rk_profiles`, `rk_profile_requests` have `org_id` and travel
   with the organisation): they hold no values and are purged after 7 days anyway.
9. **No MCP tools.** The error log, its closest neighbour, has none; the Console is the surface.

## What stays out

- **Queued jobs, flows waiting and MCP calls** are not recorded: the issue is about screens. A job queued by a recorded
  request shows as the statement that queued it.
- **The staff console** (the host's) does not show recordings; an operator uses `/metrics` and the log.
- **Query plans** (`EXPLAIN`) are not taken: running a statement again with its values would need the values.

## Consequences

- New tables `rk_profiles` and `rk_profile_requests` (org data under RLS, no foreign key, in both archives like
  `rk_errors`). Additive.
- `internal/pg` gains `Profiling`, `WithRecorder` and the `Recorder` interface; `query`, `exec`, `Begin` and `Commit`
  check the gate.
- `realtime.Hub` gains `OnProfile`: a `profile` event is no client event.
- `api.Server` gains `Profiler`; `Handler` wraps the mux in the profiling middleware.

## Tests

- `kernel/internal/pg/profile_test.go`: the gate allocates nothing and finds no recorder when off; with a recorder, a
  query, an exec, a transaction's begin and commit and a failed statement reach it with SQLSTATE and row counts
  (database); benchmarks `BenchmarkGateOff`, `BenchmarkGateOnNoRecorder`, `BenchmarkGateOn`.
- `kernel/internal/profiler/*_test.go`: redaction (strings, escapes, dollar quotes, numbers, comments, placeholders,
  identifiers with digits); the request record (slowest 200 kept, trimmed, concurrent statements); the middleware's
  zero allocations when off and its benchmark; start, the one-running rule, stop, expiry, the request cap, the write
  queue's cap, purge, other organisations untouched (database).
- `kernel/internal/server/profiler_test.go` (database): owner only (member 403, token owner allowed), start → requests
  recorded with route, status, statements and no values (a record saved with a distinctive value: the value appears in
  no stored row), another organisation's requests not recorded, stop, summary and request lists, filters and
  `bad_filter`, delete, 404 across organisations, the `profile` event reaching the realtime hub (another instance's
  reload is `Changed`, tested in the profiler package).
- `web/console/test/profiler.test.js`: grouping statements, formatting; `web/console/test_console.py`: the screen in
  demo mode at 1440 and 390 px, start, a request's drawer, stop.
