# 0120 Pivot, saved and query reports

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both validators, kernel engine
and store, REST, MCP, change sets, web app) · Affects: rangka-apps (modules and apps may ship `reports/`; nothing breaks
without it), rangka-ai (Zafdoz may run pivots and reports over MCP and propose `reports/<name>.rk` through a change
set) · Builds on: 0010 (row scope, row-level security), 0018 (aggregates), 0024 (export), 0027 (field visibility),
0094 (the read-only statement checker), 0102 (saved views), 0015/0045 (change sets and their risk) · Issues:
rangka-os/rangka-os#373 (pivot and saved reports), #374 (query reports with parameters), epic #336

## Context

- **Aggregates stop at one group.** `GET /aggregate/{model}` (0018) counts and sums the rows of a list, overall and per
  value of one field. "Sales per customer per month", the table every owner asks for first, needs two groupings at once
  plus totals both ways. The list's Laporan view adds a footer to a page of rows; it is not a pivot.
- **Nothing is kept.** Saved views (0102) keep a list's filter, columns and sort, but not a grouping, and nothing in an
  app can say "this business comes with these reports".
- **Joins have no home.** Receivables aging (open invoices bucketed by days past due) and margin per item join several
  models and compute per group. Today only an agent can approximate them, record by record, through MCP `rangka_query`.
  The kernel already has a checker for one read-only SQL statement (0094, database connectors); nothing uses it against
  the kernel's own data.

## Decision

### 1. A report file (kind `report`, schema 0.5 `report.json`)

A module, an app or the site ships `reports/<name>.rk`. Two types share the file:

```yaml
# a pivot report
name: penjualan_bulanan
label: {id: Penjualan per bulan}
type: pivot
model: sales_invoice
filter: docstatus == 1            # optional CEL, the list's filter dialect
rows: [customer]                  # up to 3 axes, outermost first
columns: [posting_date:month]     # up to 2 axes
values: [sum:grand_total, count]  # 1 to 6, as GET /aggregate's fn
roles: [finance]                  # optional: who may open it (the owner always may)
```

```yaml
# a query report
name: umur_piutang
label: {id: Umur piutang}
type: query
models: [sales_invoice]           # every model the statement reads, under its own name (a child model too)
params:
  - {name: per_tanggal, label: {id: Per tanggal}, type: date, required: true, default: today}
  - {name: pelanggan, label: {id: Pelanggan}, type: link, to: customer}
query: |
  select i.customer, sum(i.grand_total - coalesce(i.paid_amount, 0)) as total
  from sales_invoice i
  where i.docstatus = 1 and i.posting_date <= :per_tanggal and (:pelanggan is null or i.customer = :pelanggan)
  group by i.customer
columns:
  - {name: customer, label: {id: Pelanggan}, format: link, to: customer}
  - {name: total, label: {id: Total piutang}, format: currency, total: true}
```

- **Axes** are a field, or a date field with its grain: `field:day|week|month|quarter|year` (a date or datetime axis
  without a grain groups by day). A row or column may group by a `data`, `int`, `check`, `select`, `link`, `date`,
  `datetime`, `rating`, `email`, `phone`, `npwp`, `barcode` or `time` field, or by `created_at`, `modified_at`,
  `created_by`, and on a submittable model `status` and `docstatus`. A field appears once across rows and columns.
- **Values** are `count` or `sum|avg|min|max:<field>` on a `currency`, `int`, `float` or `percent` field, computed as
  the aggregate computes them (0018 clarifications: an empty value counts as 0).
- **Parameters** have a `type`: `text`, `int`, `number`, `currency`, `date`, `check`, `select` (with `options`) or
  `link` (with `to`). `default` is a literal of that type; a date may also default to `today`, `month_start` or
  `year_start` (in the organisation's time zone). At most 20.
- **Columns** name the statement's output columns in order, each with a `format` (`text` by default, `int`, `number`,
  `currency`, `percent`, `date`, `datetime`, `check`, `link` with `to`) and `total: true` for a sum under the rows (int,
  number, currency only). Output columns the file does not list are not shown.
- **Where it lives:** `modules/<m>/reports/`, `apps/<a>/reports/` and the site's `reports/`. A site report replaces a
  unit's report of the same name, so a company adjusts a module's report without editing the module. Two units
  shipping one name: `duplicate_report`, the first (modules first, by name) keeps it. A report is offered when its unit
  is installed and every model it reads is installed; no manifest lists it.

### 2. Pivot

`GET /api/v1/pivot/{model}?rows=&cols=&values=&filter=&q=&view=` (axes comma-separated, `values` as `fn`):

```json
{
  "rows": ["customer"], "cols": ["posting_date:month"], "values": ["sum:grand_total", "count"],
  "row_keys": [{"keys": ["CUST-0001"], "labels": ["CV Maju Jaya"]}],
  "col_keys": [{"keys": ["2026-11"], "labels": ["Nov 2026"]}],
  "cells": [[{"sum:grand_total": 3900000, "count": 4}]],
  "row_totals": [{"sum:grand_total": 3900000, "count": 4}],
  "col_totals": [{"sum:grand_total": 3900000, "count": 4}],
  "total": {"sum:grand_total": 3900000, "count": 4},
  "count": 4, "truncated": false
}
```

1. **Same rows as the list.** The pivot matches exactly the rows `GET /r/{model}` matches for the same `q`, `filter`
   and `view` (read grant with its `if:`, row scope, the filter evaluation budget of 0088). `count` equals the list's
   total. There is no paging.
2. **Cells.** `cells[i][j]` holds the values of the rows in row key `i` and column key `j`, or `null` when none
   falls there. `row_totals`, `col_totals` and `total` are over every matched row. With no `cols` there is one column
   key (`keys: []`); with no `rows`, one row key.
3. **Keys and labels.** Keys are sorted: dates and numbers ascending, other values by label, the empty group
   (`key: null`, label `(kosong)`) last. Labels follow the list: a link's title only when the caller could read that
   record (0018 §3, else its code), a select's option label, `Ya`/`Tidak`, the derived status in the list's words, and
   date buckets as `3 Des 2026` (day and week: the week's Monday), `Des 2026`, `K4 2026`, `2026`.
4. **Limits.** At most 500 row keys and 60 column keys; past either the keys after the limit are cut, `truncated` is
   true, and every total still counts every matched row.
5. **Field visibility (0027).** An axis or a value on a field hidden from the caller is refused with 403
   `field_hidden`, as the aggregate refuses it. No preview variant exists (0018 §5).
6. **Errors.** 400 for an axis that is not a field the pivot can group by, a grain on a field that is not a date, a
   value on a field that is not a number, more than 3 row, 2 column or 6 value axes, a field used twice, a bad
   `filter`, a child model; 404 for an unknown model; 403 without read.

### 3. Query reports

`GET /api/v1/reports/{name}?p.<param>=<value>…` runs a report (a pivot report runs §2 with its own model, filter and
axes; `filter` and `q` may narrow it). A query report answers:

```json
{"name": "umur_piutang", "type": "query", "params": {"per_tanggal": "2026-12-10", "pelanggan": null},
 "columns": [{"name": "customer", "label": "Pelanggan", "format": "link", "to": "customer"}, …],
 "rows": [["CUST-0001", 1250000, …]], "labels": {"0": {"CUST-0001": "CV Maju Jaya"}},
 "totals": {"total": 51250000}, "truncated": false}
```

**What a statement may be (validators and kernel, the same checker).** It passes the 0094 checker (one `SELECT` or
`WITH … SELECT`; no comment, `;`, `$`, `?`, braces or backslash; no write, lock, `INTO` or session word; no
administration function) and, on top of it:

- no name that starts with `pg_` (the catalog), `rk_` (kernel tables) or `r_` (model tables), and not
  `information_schema`, quoted or not;
- no schema-qualified name (`public.x`) and no three-part name (`a.b.c`); at run time every schema of the database
  counts, not only `public`;
- no `current_setting`, `currval`, `lastval`, `inet_server_addr`/`_port`, `inet_client_addr`/`_port`, `version`;
- every `:name` is a declared parameter.

**How it runs (the view layer).** The kernel never runs the file's text against the tables. Per run it:

1. Checks the caller may open the report (§5) and holds an **unconditional** read grant on every listed model (a child
   model: its parent's). A grant with `if:` cannot be applied inside SQL, so such a caller is refused (403
   `report_denied`) rather than shown more or less than their grant says.
2. Opens a **read-only** transaction on the request's connection and sets, for that transaction only, `rangka.org` to
   the caller's organisation (row-level security, 0010 §4), `search_path` to `pg_catalog` alone (no kernel or model
   table resolves by a plain name), `statement_timeout` to 10 s and `lock_timeout` to 1 s.
3. Puts one common table expression per listed model in front of the statement, named after the model:
   `select <columns> from <schema>.r_<model> where org_id = $1 and <row scope>`. Columns are `name`, `created_at`,
   `modified_at`, `created_by`, `docstatus` and `amended_from` (submittable), `parent` and `idx` (child) and every
   stored field; a field hidden from the caller (0027) reads as `null`. Row scope (0010 §5) becomes the same test as
   `RowScope.Visible`: a model with scope fields keeps rows whose scope field holds one of the caller's values, a scope
   target model keeps the caller's own records, and a child model keeps rows whose parent is visible in its parent's
   expression. The organisation filter is explicit, so it holds even for a database role that bypasses row-level
   security.
4. Binds every parameter by number with its SQL type (`$n::date`, `::bigint`, `::numeric`, `::boolean`, `::text`);
   values are never joined into the text. A missing required parameter is 422 `report_param_required`, a value that
   does not parse as its type 422 `report_param_invalid`, a select value outside the options 422 too.
5. Runs `with <views> select * from (<statement>) as rk_q limit 10001`: at most 10,000 rows (`truncated: true` past
   them). It always rolls back, and ends the transaction before link titles are looked up.

A statement that fails in the database answers 422 `report_failed` with the database's message; one past the timeout
422 `report_timeout`. Numbers come back as JSON numbers, dates as `YYYY-MM-DD`, times as RFC 3339. A link column's `labels` are the titles the caller could read (§2.3).

### 4. Saved reports (personal and shared)

A pivot is saved as a **saved view** (0102) with `view_type: pivot` and a new key `pivot`:
`{"rows": ["customer"], "cols": ["posting_date:month"], "values": ["sum:grand_total"]}`. Everything of 0102 holds:
personal by default, shared by a view manager with roles, role defaults, evaluated as the viewer, the same limits.

- On save the axes and values are checked like §2.6 against what the saver sees (422 `unknown_field`, the same words
  as a hidden field, 0102 §4.2), at most 3, 2 and 6.
- For a viewer, an axis or value on a field hidden from them or gone is dropped (as a hidden column, 0102 §4.2, §4.3);
  whoever may edit the view gets a problem `column_missing`. A pivot left with no value is unusable (409
  `view_unusable`).
- `GET /pivot/{model}?view=<id>` applies the view's filter (and-ed with the request's) and, when the request sends no
  `rows`, `cols` or `values`, the view's.
- Storage: `rk_views.pivot jsonb not null default '{}'` (idempotent `add column if not exists`); the table's row-level
  security, backups and member moves are unchanged.

### 5. Who may open a report

- A report with `roles` opens for an actor holding one of them, and for the owner; others get 403
  `permission_denied` and `GET /reports` leaves it out (like a dashboard, 0027 §5).
- A pivot report needs read on its model; a query report needs an unconditional read on every listed model (§3.1).
- An API token or OIDC token acts as its person; the embedded assistant only reads (REST GET, MCP).

### 6. Export

| Method | Path | Needs |
| --- | --- | --- |
| GET | `/export/pivot/{model}?…&format=` | the model's `export` grant without `if:` |
| GET | `/export/reports/{name}?…&format=` | an `export` grant without `if:` on every model the report reads |

`format` is `csv` (default, 0024 §3), `xlsx` (0024 §8), `html` (a printable page) or `pdf` (the same page through the
kernel's Chromium, 0008; 501 `pdf_unavailable` with a hint to `format=html` when the server has none). A pivot file is
its header rows (the column keys' labels), one line per row key (its labels, then each cell's values), the column
totals line and the grand total; a query report file is its column labels, its rows and the totals line. Cells follow
0024 §5 (numbers plain, links as titles, CSV injection guarded). Like a dashboard's numbers (0024 §2), a pivot counts
rows under read, so a conditional export grant cannot export it.

Amended by 0148 §2: the `html` and `pdf` files are the printed sheet (letterhead, worded filters and axes, header row
repeated per page, totals once), and a PDF counts toward `pdf_month`.

### 7. REST and meta

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/pivot/{model}` | §2 |
| GET | `/reports` | `{data: [{name, label, description, type, model?, models?, params?, columns?, rows?, cols?, values?}]}` of the reports the caller may open, by name |
| GET | `/reports/{name}` | §2 (pivot) or §3 (query) |
| GET | `/export/pivot/{model}`, `/export/reports/{name}` | §6 |

`GET /meta` gains `reports: {<name>: {label, type}}` (the same set as `GET /reports`) so the app can show its menu.

### 8. MCP

- `rangka_pivot {model, rows?, cols?, values?, filter?, view?}`: §2 for the caller.
- `rangka_report {name?, params?}`: without `name`, the list of `GET /reports`; with it, the run of `GET /reports/{name}`.
- Both read only; the assistant may call them. No MCP tool writes a report: a report file goes through a change set.

### 9. Change sets

- Paths `reports/<name>.rk` (site, **layer 4**, like `mappings/`: a query report reads across models) and
  `modules/<m>/reports/<name>.rk`, `apps/<a>/reports/<name>.rk` (layer 5). `changeset.json`'s path pattern is extended.
- Risk: a **query report is high** whether created, edited or deleted (it is SQL over the organisation's data, even if
  read-only and fenced by §3), and so is a pivot report edited from or into a query report (a site file replacing a
  unit's pivot report with a query report included); a pivot report is **low** (like a dashboard). Unit files keep the
  existing rule (a new one by content, editing one high).

### 10. Web app

- **List · Pivot.** The list's Laporan tab gets a switch "Rincian | Pivot" (Bentuk laporan): the pivot is the second
  form of the report view, so the list bar keeps one row on a desktop. A bar picks Baris (up to 3 fields), Kolom (up
  to 2), Nilai (count, or sum/avg/min/max of a number field) and the grain of a date axis; the table shows labels,
  cells, row and column totals and the grand total, with sticky headers and a horizontal scroll on a phone. "Unduh"
  offers Excel, CSV (also with `;` for an Indonesian Excel) and PDF of what is on screen; without Chromium on the
  server the printable page opens instead. The view picker saves it as a pivot view (§4); quick filters and
  search apply as on the list.
- **Laporan.** The sidebar gains "Laporan" when `meta.reports` is not empty: `#/laporan` lists the reports the caller
  may open, `#/laporan/<name>` opens one. A pivot report shows the pivot table; a query report shows its parameters as a
  form ("Tampilkan"), the rows with the column formats (Rp, dates, link titles that open the record, Ya/Tidak) and the
  totals line, plus "Unduh".
- Indonesian copy: "Pivot", "Baris", "Kolom", "Nilai", "Jumlah data", "Jumlah", "Rata-rata", "Terkecil", "Terbesar",
  "Per hari", "Per minggu", "Per bulan", "Per kuartal", "Per tahun", "Total", "Laporan", "Tampilkan", "Unduh".

## Decisions made while writing this contract

1. **One `report` kind with a `type`, not two kinds.** Both answer "a table an app ships"; one directory, one list in
   the app and one change-set path keep it simple. The schema's `if/then` keeps the keys of the two types apart.
2. **Pivots are computed by the list's own matching**, not by SQL `group by`, so a pivot answers exactly what the list
   shows under every grant `if:`, filter and computed status. On the demo dataset 100,000 invoices pivot in about
   1.5 s (the `matching` path; the test asserts under 2 s).
3. **Saved pivots are saved views**, not a new table: 0102 already has personal and shared, role defaults, limits,
   audit, backups and member moves, and its "Later" names reports.
4. **A query report reads models, never tables.** The models are listed in the file so the validators can check them,
   the kernel exposes only those, and `search_path` makes every other plain name fail to resolve. Static rules close
   the qualified and catalog names around it; the explicit `org_id` filter and row-level security make cross-org reads
   impossible even if a name slipped through.
5. **Conditional read grants refuse a query report** instead of being approximated: an `if:` is CEL over one record
   and has no SQL twin. Callers with such grants still have pivots and lists.
6. **Hidden fields read as null in the view layer** (not a 403 as in the pivot): a statement names columns in free
   text, so the kernel cannot tell which a statement uses; null shows nothing and keeps the report usable.
7. **The aging example ships in the kernel's demo catalogue** (`testdata/catalogue-v0/apps/sales/reports/`, what `make
   run-demo` serves), next to a pivot example; rangka-apps may copy them.
8. **A report needs no manifest entry.** Unlike dashboards, no `app.rk` key lists reports: a report the caller cannot
   open is simply not listed, and the validators check each file on its own.
9. **Limits:** 3 row axes, 2 column axes, 6 values, 500 × 60 keys, 20 parameters, 20 models, 10,000 rows, 10 s per
   statement, 16 KB of SQL.
10. **Beside field types (0111), trees and single models (0112) and multilinks (0115)** (settled when the branches
    met):
    - **A multilink is never a pivot axis or value** (400 in the pivot, `report_axis_type` in the validators, refused
      in a saved pivot view). Exploding a row once per linked name would make the totals stop adding up to the list's
      count, and a row with no name would fall in "(kosong)"; filter by it instead (`tags.has(…)`). In a query report a
      multilink is not a column of its model's view (its values live in a join table, and `r_` names are refused).
    - **`password` is never selectable**: not an axis or value, and not even a column of a query report's view (a
      statement naming it fails with `report_failed`). **`heading`** has no column at all. `richtext` and `markdown`
      are text columns of the view (not axes).
    - **A tree link groups flat**: a pivot row per linked record, with no roll-up of a parent's subtree (rows,
      columns and cells would each need the tree walk). The roll-up is the Kelompok view and
      `GET /aggregate/{model}?group=<link>&rollup=1` (0112 §4).
    - **A single model is not pivoted** (400; the validators' `report_single_model`): it holds one record. A query
      report may list it and reads its one row (a target or a rate beside the data).
    - **Saved views:** `view_type` `pivot` sits beside `tree`, `calendar` and `gantt`; a pivot view keeps `pivot`, a
      Gantt view its lane in `group_by`, a tree view nothing more.

## Consequences

- Apps can ship receivables aging, margin per item and sales pivots as files; owners get pivots on any list without
  configuration and keep them as views.
- A query report author is trusted to write SQL but not to escape the caller's grants: the view layer is the boundary,
  and a change set adding or editing one is always high risk.
- A query report's statement depends on the stored column names of the models it lists; a model change that renames a
  column breaks the report at run time (422 `report_failed`), not at validation.

## As built (10 Dec 2026)

- `sqlcheck.CheckReport` (and its Python twin `check_report_query`) holds the rules of §3; `engine/reports.go` the view
  layer; `engine/pivot.go` the pivot; `api/reports.go` the routes and exports; `web/app/pivot.js` the Pivot view and
  Laporan.
- The pivot of 100,000 demo invoices with a filter and a month grain takes about 1.5 to 1.8 s on a loaded 4-core
  machine, nearly all of it reading the rows (`store.All`). The target stays 2 s on an unloaded 4-core machine.
  `TestPivot100kUnder2s` runs up to three rounds, each timing a calibration (fixed work in Go and in the database that
  shares no code with the pivot) right before and after the pivot, and passes when one round's pivot fits 2 s scaled by how much
  slower the calibration ran than on the reference machine (never below 2 s, at most 6 s): a loaded machine slows both
  and passes, a slower pivot slows only the pivot and fails.
- A query report's `rangka.org`, `search_path`, timeouts and read-only mode are set with `set_config(…, true)` and
  `set transaction read only` inside the transaction, so a pooled connection never keeps them.

## Tests

- Validators: `testdata/broken-reports` (every new code; golden `broken-reports.expected.txt`) and the catalogue's two
  reports in `make compare-python`; `sqlcheck` unit tests and a random parity test against the Python twin.
- Engine (Postgres): pivot cells and totals equal the aggregate's, date grains, labels, limits, hidden fields, row
  scope; a 100,000-invoice pivot under 2 s; query reports: the aging example's buckets, parameters and defaults, row
  scope and hidden fields in the view layer, conditional grants refused, DML and catalog names refused before running,
  a write inside the statement refused by the read-only transaction, another organisation's rows never returned (also
  through a plain role with row-level security), the timeout.
- Views: a pivot view's checks, dropping hidden axes for a viewer, applying it.
- With other contracts (`internal/server/reports_glue_test.go`): multilink, password and heading axes refused, a
  single model's pivot refused, a pivot by a tree link flat, a query report reading a single model and a richtext, a
  statement naming a password or a multilink failing, pivot and tree views on one tree model; validators:
  `kontak_pivot` and `setelan_pivot` in `testdata/broken-reports`.
- REST: every route with its permissions, exports (CSV, XLSX, HTML; PDF when Chromium is present), meta `reports`.
- Change sets: layers and risk of `reports/` paths.
- Web: node tests for the pivot and report helpers; Playwright: build a pivot from a list, save it as a view, run the
  aging report with a parameter.
