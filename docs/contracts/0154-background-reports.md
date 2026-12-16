# 0154 Background reports for large data

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel store, engine, queue and
scheduler, REST, backups, web app, docs) · Affects: nobody has to change anything; a report or pivot that is never run
in the background behaves exactly as before · Builds on: 0120 (pivots and query reports, their view layer and limits),
0024 (export), 0066 (notices), 0119 (bulk edits, the job-with-a-result pattern this follows), 0123 (access log), 0128
(erasure), 0140 (the hourly purge pattern), 0057 (plan limits) · Issue: rangka-os/rangka-os#376 (epic #336)

## Context

- A report runs inside the request (0120 §3): a query report has 10 s and 10,000 rows, a pivot reads every matched
  row before it answers. A big business hits both: a ledger detail of a year, a stock movement report over every
  outlet. The answer is a timeout (422 `report_timeout`), a cut table (`truncated: true`), or a browser tab that waits
  a minute behind a proxy and gives up.
- The kernel already has the pieces: the queue runs jobs as a person (bulk edits, 0119), notices tell a person when
  something of theirs ended (0066), exports write CSV and XLSX (0024), and retention jobs purge hourly (0140).
- Nothing keeps a report's result. Opening the same heavy report twice runs it twice.

## Decision

### 1. A report run

A **report run** is one report or pivot computed by a `report_run` job as the person who asked, kept for **24 hours**,
and announced by a notice when it is ready. Two sources:

- a **report** (0120 §1, pivot or query) with its parameters (`p.<name>`) and, for a pivot report, `filter` and `q`;
- a **pivot of a model** (0120 §2) with `rows`, `cols`, `values`, `filter`, `q`, `view`, `assigned_to`,
  `descendants_of`, `ancestors_of`, as `GET /pivot/{model}` takes them.

A run computes exactly what the request path computes for the same input, by the same code, with these differences:

| | Request (0120) | Run |
| --- | --- | --- |
| Query report statement time | 10 s | 10 minutes (`statement_timeout`), and never past the job's deadline |
| Query report rows | 10,000 | 1,000,000 (`truncated: true` past them) |
| Where rows go | the answer, built in memory | streamed from the database into a compressed result, row by row |
| Pivot | in the request | in the job (same limits of 500 × 60 keys) |

Everything else of 0120 holds unchanged: the read-only transaction, `search_path`, the organisation and row scope in
the view layer, hidden fields as null, parameters bound by type, conditional read grants refused, pivots matched by
the list's own rules.

### 2. Who and whose

- Starting a run needs what running the report needs (0120 §5: its `roles`, read on its models, an unconditional read
  for a query report). Every refusal of the request path comes back at start, synchronously (403, 404, 422 for a bad
  parameter, 400 for a bad axis), so a run is only queued when it can run.
- A paired device (a PIN session, 0058) cannot start or read runs (403 `session_required`): its grants may depend on
  the device, which a job cannot replay. The embedded assistant cannot start one (it only reads, 0020 §4). People
  signed in and their API tokens can.
- A run belongs to **the person who started it**. Nobody else reads it, not even the owner (404 for anyone else, the
  bulk edit rule of 0119).
- **Scope fingerprint.** At start the kernel records a fingerprint of what decides the person's rows and fields: their
  e-mail, user record, roles and outlets (`sha256`, never the values in clear). The job resolves the person's
  membership again when it runs (0119 §3 Run) and fails the run with `scope_changed` when the fingerprint differs, or
  `not_member` when they left. Reading a result recomputes the reader's fingerprint: a different one is 409
  `report_run_stale` ("Peran atau cakupan datamu berubah sejak laporan ini disiapkan. Jalankan ulang."). Reading also
  checks again that the person may still open the report (403/404 as the request path).
- So a result is only ever shown to the person it was computed for, with the roles and outlets it was computed under.

### 3. Cached by parameters

A run has a **cache key**: `sha256` over the organisation, the person, the scope fingerprint, the source (report name
or model), a hash of the report's definition as loaded (a change set editing the report makes a new key), and the
**resolved** input: a query report's parameter values after defaults (`today` is the day it resolves to), a pivot's
axes and list options after a saved view is applied.

- Starting a run whose key matches a **ready** run that has not expired answers that run (200, `cached: true`); one
  that matches a **queued or running** run answers it (200). Otherwise a new run is queued (202).
- `fresh=1` skips a ready match (the person wants today's numbers again); an open run is still reused.
- The key includes the person and their fingerprint, so one member's result is never served to another, nor to the
  same person after their roles or outlets change.

### 4. Storage: `rk_report_runs`

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | text | `rrn_<random>` |
| `org_id` | text | The organisation |
| `source` | text | `report` or `pivot` |
| `name` | text | The report's name, or the pivot's model |
| `input` | jsonb | The resolved input (§3), what the job runs |
| `cache_key`, `scope` | text | §3 and the fingerprint of §2 |
| `state` | text | `queued`, `running`, `ready` or `failed` |
| `error` | jsonb | `{code, message}` of a failed run |
| `meta` | jsonb | A query report's `{name, label, type, params, columns, labels, totals}`; a pivot's `{name, label, type, model}` |
| `row_count` | bigint | Rows in the result (a pivot: the matched rows, `count`) |
| `truncated` | boolean | 0120's `truncated` |
| `result` | bytea | gzip: a query report's rows as JSON lines (one array per row, the declared columns in order); a pivot's whole answer as JSON |
| `size` | bigint | Bytes of `result` |
| `created_by` | text | The person (actor id) |
| `job_id` | bigint | The `report_run` job |
| `created_at`, `started_at`, `finished_at` | timestamptz | |
| `expires_at` | timestamptz | `created_at` + 24 h while open, `finished_at` + 24 h once ended |

Row-level security like the model tables. **No backup carries it** (a cache that rebuilds and can hold tens of
megabytes; like `rk_portal_uploads`). An erasure (0128 §6) deletes every run of the organisation in its transaction:
a cached copy must not outlive the person's data. A rename or merge (0124) does not rewrite results; they are
snapshots that expire within a day.

### 5. Limits and quotas

- At most **2** queued or running runs per person and **5** per organisation (409 `report_run_busy`), so long reports
  never fill the queue's workers for everyone.
- A stored result is at most **64 MiB** compressed; past it the run fails with `report_run_too_large` ("Persempit
  parameternya").
- Starting a run is refused with 403 `plan_limit` when the plan's database storage is full (0057 §1), as an import
  is. A stored result is database storage: it counts toward `db_mb` while it is kept.
- Downloading a run is an export (0024): it needs the `export` grant without `if:` on every model the report reads
  (on the pivot's model). Reading the result is a report read and downloading it an export in the access log (0123),
  as the request path records them.
- Runs are purged **hourly** (§6), so storage given to results is back within the hour after they expire.

### 6. Job, notice and purge

- `report_run` job, args `{report_run: id}`, 3 attempts. A refusal the request path would answer (a 4xx: the report
  is gone, a bad statement, the timeout, a parameter that no longer fits) fails the run at once; a database or network
  error is retried by the queue, and the last attempt fails the run.
- On ready: notice `kernel.report_run.ready` (info, mail off by default) to the person: title "Laporan <label> siap",
  text "<n> baris. Tersimpan sampai <time>.", link `/app/#/laporan-latar/<id>`. On failure: `kernel.report_run.failed`
  (warn) with the reason. Both are written in the reader's language (0125 §3).
- `report_run_purge`: an installation-wide job the scheduler enqueues once per hour (unique per hour, skipped while
  the scheduler is paused, 0070), deleting runs whose `expires_at` has passed, in batches of 500.

### 7. REST

All under `/api/v1`.

| Method | Path | Answer |
| --- | --- | --- |
| POST | `/reports/{name}/runs` | `?p.<param>=…&filter=&q=&fresh=1` → 202 a new run, 200 a cached or open one |
| POST | `/pivot/{model}/runs` | `?rows=&cols=&values=&filter=&q=&view=&fresh=1` → as above |
| GET | `/report-runs` | `?source=report\|pivot&name=&limit=1..50(20)` → `{data: [run]}`, the caller's runs not expired, newest first |
| GET | `/report-runs/{id}` | The run |
| GET | `/report-runs/{id}/result` | A ready run's result: a query report `{name, label, type, params, columns, rows, labels, totals, truncated, total, offset}` with `?offset=0&limit=1..1000(200)`; a pivot `{name, label, type: "pivot", model, pivot}` |
| GET | `/report-runs/{id}/export` | `?format=csv\|xlsx&sep=semicolon` → the whole result as a file (0120 §6 layout) |

A run: `{id, source, name, label, state, cached, params, row_count, truncated, size, error, created_at, started_at,
finished_at, expires_at}` (`params` is the resolved input). The result of a run not ready yet is 409
`report_run_not_ready`; of a failed one 409 `report_run_failed` with its message. XLSX of more than 1,048,000 rows is
422 `too_many_rows` (CSV has no such limit). HTML and PDF stay on the request path (0120 §6): a printable page of a
million rows helps nobody.

No MCP tool: MCP's report tools only read (0120 §8) and a run is started by a write.

### 8. Web app

- A report page (`#/laporan/<name>`) gets **"Siapkan di latar"** under its parameters (with the current parameter
  values). When a query report answers `truncated: true` or `report_timeout`, the page says why and makes it the
  primary button.
- Starting a run shows **"Sedang disiapkan"** (a status line with `role="status"`, polled every 2 s while the page is
  open). When it is ready the page shows "Laporan siap" with **"Buka hasil"**; the notice in Notifikasi links to the
  same place.
- `#/laporan-latar/<id>`: the result. A query report shows the rows in pages of 200 ("Sebelumnya", "Berikutnya"),
  totals and link titles as the report page shows them, "Unduh" (Excel, CSV, CSV untuk Excel Indonesia) and when it
  expires; a pivot shows its table. A failed run says why; a stale one asks to run it again ("Jalankan ulang").
- `#/laporan` lists the person's runs that are kept ("Laporan di latar"), with their state.

## Decisions made while writing this contract

1. **Results live in the database, not in files.** A compressed result of a million rows is a few megabytes; the
   database keeps it under row-level security, counts it toward `db_mb` and drops it with one `delete`. Files would
   need their own scope checks, quota counting and cleanup.
2. **The request path keeps its limits.** Raising 10 s and 10,000 rows for everyone would move the timeout to the
   proxy and the memory to the browser; the background run is the way past them, and the page offers it exactly when
   the request path stops.
3. **One code path.** The job runs the same view layer and pivot as the request (the query is streamed instead of
   buffered); no second SQL builder exists to drift from the first.
4. **The person, not the role, owns a cache entry.** Sharing results between members of the same role would save
   work, but two members of one role can differ in outlets, user record and future grants; the key includes the person
   and the fingerprint so the question never arises.
5. **Revalidated on read, not only at start.** A result computed under yesterday's roles is refused, not shown, once
   the roles change; the person runs it again.
6. **24 hours, hourly purge.** Long enough to open the result tomorrow morning, short enough that a cache never
   becomes a second copy of the data. The purge follows 0140's pattern (scheduler tick, unique per hour, a job).
7. **Not in backups.** A restore that brought back cached copies would bring back what erasure deleted.
8. **No PDF and HTML of a run.** The parallel list and report PDF work (0148) is unrelated; a run offers the formats
   that scale (CSV, XLSX).
9. **Limits:** 2 open runs per person, 5 per organisation, 1,000,000 rows, 10 minutes, 64 MiB compressed, 24 hours,
   result pages of at most 1,000 rows.

## Consequences

- A report that times out or is cut in the request can be prepared in the background and downloaded whole.
- A heavy report opened twice in a day by the same person runs once.
- Stored results take database storage for at most a day (plus up to an hour until the purge).
- A query report author still cannot escape the caller's grants: the run is the same view layer, and the result is
  bound to the caller and their fingerprint.

## Tests

- Engine and REST (Postgres, `internal/server/reportruns_test.go`): start, poll, ready notice, result pages, CSV and
  XLSX downloads, the cache (same input reused, `fresh=1`, another parameter a new run), another member never served
  (own run 404, same input a different key, outlet staff's totals stay theirs), a fingerprint change refused on read
  and failed in the job, the open-run limits, export grants, refusals at start (unknown report, bad parameter, a
  hidden field, a device session), a pivot report run and pivot runs equal to the pivot, the purge of expired runs
  (and its hourly tick in `internal/jobs`), erasure dropping runs.
- The acceptance (`TestReportRunMillionRows`, skipped with `-short`): one million rows seeded with `generate_series`;
  the request path stops at its limits (10,000 rows, `truncated: true`; with the statement time the run measured
  as the request's limit, `report_timeout`) while the run completes with every row, the right total and a CSV of a
  million lines.
- Backups: `rk_report_runs` in no archive.
- Web: node tests for the run helpers; Playwright: prepare a report in the background, see "Sedang disiapkan", open the
  result.
