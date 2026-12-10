# 0123: Access log for sensitive models, and the audit screen with its export

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
engine and REST, MCP, web app) · Affects: rangka-apps (may set `sensitive: true` on models that hold personal or pay
data, such as a payslip or an employee's bank details; nothing breaks without it), operators (`rk_audit` gains rows for
reads) · Builds on: 0010 (row scope; `/system/audit` hides record entries of scoped models), 0027 (field visibility),
0029 (prints), 0101 (record history: the attribution of a write, `via` and `actor_kind`), 0104 (Sampah), 0105
(record timeline), 0114 (the client address the kernel sees, `RANGKA_TRUSTED_PROXIES` aware) · Issue:
rangka-os/rangka-os#351 (epic #332)

## Context

- `rk_audit` records every write (`record.<op>`), sign-ins, settings changes and prints (`record.print`), but no read:
  nobody can tell who opened an employee's payslip, who exported the customer list, or who ran a report on salaries.
- `GET /api/v1/system/audit` lists entries by `kind` prefix and `actor`, newest 500 at most, with no date range, no
  model and no paging. There is no audit screen in the web app and no way to hand the log to an accountant or an
  auditor.
- Reads happen in many places: the record route, a single model's record, its versions and timeline, a Sampah entry,
  lists, totals (`/aggregate`), dashboards, exports of a list or a dashboard, prints (HTML, PDF, XML, a PDF a flow
  mails), and the same reads over MCP.

## Decision

### 1. `.rk`: `sensitive: true`

```yaml
name: payslip
label: {id: Slip gaji}
sensitive: true       # reads of these records are written to the audit log (contract 0123)
fields: …
```

- Model key `sensitive` (boolean, default `false`). `true`: every read of the model's data by a person, a token, the
  assistant or a paired device is written to `rk_audit` (§2).
- Not on a child model: its rows are read with their document, and the document's key covers them. Both validators
  report **`sensitive_child`** (error) at `sensitive`.
- **A company marks a module's model** in its overlay (`custom/<model>.rk`): `sensitive: true`. The overlay can only
  turn it on (the schema allows `true` alone): a business cannot hide the reads a module author wanted recorded. An
  overlay on a child model is `sensitive_child` too.
- `GET /api/v1/meta` gives every document model `sensitive: true|false`, so the web app says so on the form (§4.2).
- **Change sets:** dropping `sensitive: true` from a model or an overlay is **high** risk ("stops recording reads of
  …"); adding it is low.

### 2. What is recorded

One `rk_audit` row per read, kind `access.<action>`, actor the member's email, in the organisation of the request:

| Action | Kind | Reads | Target | `data` beyond the common keys |
| --- | --- | --- | --- | --- |
| Open a record | `access.view` | `GET /r/{model}/{name}`, a single model's `GET /r/{model}`, `GET /r/{model}/{name}/versions`, `GET /r/{model}/{name}/timeline`, `GET /trash/{model}/{uid}`, the owner's `GET /versions/{model}/{uid}` (target `<model>/<uid>`), a file of the record `GET /attachments/{id}` (a whole download or its first range); a message preview rendered with a stored record (`POST /messages/{name}/preview`, MCP `rangka_message_preview`, 0116); the target record a merge answers (`POST /r/{model}/{name}/rename` with `merge`, 0124); MCP `rangka_get_record`, `rangka_record_versions`, `rangka_record_timeline`, `rangka_trash` with a `uid` | `<model>/<name>` | `what`: absent for the record, else `versions`, `timeline`, `trash`, `attachment` (with `file`, `attachment`), `message` (with `message`) or `merge` (with `merged`, the source) |
| Read a list | `access.list` | `GET /r/{model}` (a list, the link pickers' searches too); MCP `rangka_query`; a paired device's copy of a data set (`GET /edge/data/{set}`, its first page; actor `device:<id>`); a calendar's or Gantt's window and a dashboard's drill-down are list reads with their filter (0118, 0122); a bulk edit's result (`GET /bulk-edits/{id}`, 0119); an update or upsert import's review (its preview and `GET /imports/{import}/{id}`, 0132), which shows the stored values of the records it changes | `<model>` | `rows` (on the page), `total`, `filter`, `q`, `view` when given; `what: device` for a device's copy; `what: bulk_edit` with `bulk_edit`, `total`, `failed` for a bulk edit; `what: import` with `import`, `entry`, `rows` (records read) for an import's review |
| Export | `access.export` | `GET /export/r/{model}`; `GET /export/dashboards/{name}` when a widget reads a sensitive model; `GET /export/pivot/{model}`; `GET /export/reports/{name}` when the report reads a sensitive model (0120) | `<model>`, `dashboard/<name>` or `report/<name>` | `format`, `rows`, `truncated`, `filter`, `columns`; for a dashboard `models` and its filters; for a pivot `what: pivot`, `pivot`; for a report `models`, `params` |
| Print | `access.print` | every print of a record (`GET /r/{model}/{name}/print` as HTML, PDF or XML; the PDF a flow attaches to a mail) | `<model>/<name>` | `format`, `as`, `via: notify_email` for a mailed PDF (as `record.print`) |
| Run a report | `access.report` | `GET /aggregate/{model}` (totals and groups, the report view); `GET /dashboards/{name}` and MCP `rangka_dashboard` when a widget reads a sensitive model; a pivot (`GET /pivot/{model}`, MCP `rangka_pivot`); a report (`GET /reports/{name}`, MCP `rangka_report`) when it reads a sensitive model (0120) | `<model>`, `dashboard/<name>` or `report/<name>` | `fn`, `group`; for a dashboard `models`, `period` and the `from`, `to`, `outlet` it was filtered to (0122); for a pivot `what: pivot`, `pivot` (rows, cols, values); for a report `models`, `params` |

- **Common keys** in `data`: `via` (`api`, `mcp`), `actor_kind` (`person`, `token`, `assistant`, `device`, as 0101 §5),
  `token_id` (an API token's id, never its secret) when there is one, `ip` (the client address the kernel sees, 0114
  §1) and `device` (a paired device's code) when there is one.
- `summary` is short Indonesian text for the screen: `Membuka slip gaji SLIP-0007`, `Mengekspor 120 baris slip gaji
  (csv)`.
- **A print of a sensitive model is written as `access.print`** in place of `record.print` (same target, summary and
  `format`/`as`), so a print is one entry, never two. Prints of other models stay `record.print`.
- **Repeated reads collapse.** `access.view`, `access.list` and `access.report` by the same actor of the same target
  within **5 minutes** of an entry are not written again: a form that reloads on every live event, or a list that is
  paged and searched, leaves one entry per visit. The key is actor, kind, target and `what`: opening a payslip, then
  its timeline, then its PDF is three entries; reloading any of them within 5 minutes adds none. Exports and prints are always written: each is a copy that leaves the
  kernel.
- **Only successful reads are written**: a refused read (403, 404) shows nothing and is not an access.
- **Written before the answer leaves.** The entry is inserted after the read and before the response is sent. When it
  cannot be written, the read is refused: **500 `audit_failed`** ("Akses ke data sensitif tidak bisa dicatat, jadi
  datanya tidak ditampilkan. Coba lagi."); an MCP tool answers the same error. A mailed PDF that cannot be recorded is
  not mailed (the flow step fails as on a PDF error).
- **Not recorded:** reads the kernel makes for itself (flows, hooks, rules, computed values, notices, link titles and
  pickers' labels shown inside another record), the row counts of `GET /meta` and Sampah's list (names and titles
  only), public pages (0109 records `portal.view` already), and models without `sensitive: true`.

Index: `rk_audit_access_idx on rk_audit (org_id, actor, target, at desc) where kind like 'access.%'` (the 5-minute
check). No new table and no new column: the rows are audit entries, kept, backed up and restored with the rest of
`rk_audit`.

### 3. Reading and exporting the log

#### 3.1 Who

**The owner** of the organisation, signed in with a browser session, or with an API token or OIDC token of an owner.
The assistant (`ai`), a cashier PIN session and a paired device are refused (**403 `forbidden`**: "Log audit hanya bisa
dibuka pemilik usaha."). The log says who read what; it is as sensitive as the data.

`GET /api/v1/system/audit` (v0) keeps its callers, but **leaves out `access.*` and `audit.*` entries for anyone who is
not an owner** of the organisation it reads.

#### 3.2 `GET /api/v1/audit`

| Parameter | What |
| --- | --- |
| `actor` | exact email (or `system`, `flow:<name>`, …) |
| `model` | entries about that model: the target's first segment (`payslip/SLIP-0007`, `payslip`), or a dashboard or report entry whose `data.models` has it |
| `kind` | comma-separated kinds or kind prefixes: `access.view`, `access.`, `record.`, `auth.login`; at most 10, each at most 64 characters |
| `from`, `to` | dates `YYYY-MM-DD`, inclusive, in the organisation's time zone (`config.timezone`) |
| `before` | the `next` of the previous page |
| `limit` | 1–200, default 50 |

→ `200 {data: [{id, at, actor, kind, model, target, summary, data}], next}`, newest first. `model` is the target's
model (`""` when the target is not a record, a model or a dashboard). `next` is set when a full page came back. A
filter longer than 200 characters, a date that is not `YYYY-MM-DD`, `from` after `to`, too many kinds or a bad cursor is
**400 `bad_request`**.

#### 3.3 `GET /api/v1/audit/export`

The same filters (without `before`/`limit`), `format=csv` (default) or `xlsx`, `sep=semicolon` for a spreadsheet set to
Indonesian. → a download `log-audit-<today>.csv`, newest first, at most **50,000 rows** (more: the first 50,000 and
`X-Export-Truncated: 50000`, as a list export). Columns: `Waktu` (in the organisation's zone, `2026-12-10 14:03:05`),
`Pengguna`, `Aksi` (the kind), `Jenis data` (the model), `Sasaran` (the target), `Ringkasan`, `Lewat` (`data.via`),
`Alamat IP` (`data.ip`), `Data` (the whole `data` as JSON). Cells that start with `=`, `+`, `-` or `@` are written as
text (as every export).

**The export is audited:** `audit.exported`, target `audit`, summary `Mengunduh log audit (N baris)`, `data`
`{format, rows, truncated, filters: {actor, model, kind, from, to}}` plus the common keys of §2. It is written after
the rows are read and before the file is sent, so it is not in its own file and shows in the next one; when it cannot
be written the download is refused (500 `audit_failed`). Opening the screen or paging the list is not audited.

### 4. Web app

#### 4.1 Pengaturan → Log audit (`#/pengaturan/audit`)

For the owner (menu "Log audit" beside Tim and Keamanan):

- Filters: **Pengguna** (the team's emails offered, any text accepted), **Jenis data** (the organisation's models,
  sensitive ones marked "sensitif"), **Aksi** (Semua aksi · Membuka data · Melihat daftar · Mengekspor · Mencetak ·
  Menjalankan laporan · Mengubah data · Masuk dan keamanan · Mengunduh log audit), **Dari** and **Sampai** (dates).
  "Mencetak" covers `access.print` and `record.print`; "Mengubah data" `record.created` … `record.restored`.
- Each entry: when, who, the action in words, what (a link to the record when the target is one that still exists),
  the summary, and how ("lewat aplikasi", "lewat MCP", the address).
- "Muat lebih banyak" pages back; **Unduh CSV** downloads the export of §3.3 with the filters on screen, then the list
  reloads (the `audit.exported` entry shows at the top).
- Phone to desktop: the filters wrap, entries stack; every control has a label; the list is a list with its count
  announced.

#### 4.2 The form of a sensitive model

A quiet line under the header: "Data sensitif: membuka, mencetak, dan mengekspor data ini tercatat di log audit."

### 5. Skills and docs

The modelling skill (`rangka-modelling`) says when to set `sensitive: true` (pay, personal identity, health, bank
details, customer lists a business guards) and that a company sets it in an overlay. The docs site's models concept
and REST reference describe the key, the entries and the routes.

## Decisions

- **Reads go to `rk_audit`, not a new table.** An access is an audit entry like a print already is: one place to filter,
  export, back up and restore, and the `org_id`/`kind`/`target` shape fits (target `<model>/<name>` as `record.*`). A
  separate table would need its own archive rules and a second screen.
- **The flag is on the model, not on fields.** The issue names records (payslips, customer lists); field visibility
  (0027) already hides fields, and a per-field flag would have to be checked against every list column and export.
- **An overlay may turn it on, never off.** The business that holds the data decides that its reads are recorded; a
  module author who marked a model keeps that guarantee.
- **List reads are recorded** (`access.list`), because a customer list is the case the issue names, but collapsed like
  views: every page, search and live reload of a list is one entry per 5 minutes per person. Exports and prints are
  never collapsed.
- **5 minutes** for the collapse: long enough to cover a visit with live reloads (the form refetches on each event),
  short enough that a later visit is a new entry. Fixed, not a setting.
- **Fail closed.** A read of sensitive data that cannot be recorded is refused (500 `audit_failed`). The entry is one
  insert on a database the read just used; when it fails the log would have a hole exactly where it matters.
- **A sensitive print replaces `record.print`** instead of adding a second row: the log stays one entry per print,
  and "Mencetak" on the screen covers both kinds.
- **Dashboards count as reports** when any widget reads a sensitive model (`access.report`, target
  `dashboard/<name>`, `data.models`), also when the widget values come from the cache: someone saw them.
- **Owner only** for the log (§3.1), by session or by an owner's token: an accountant's tool can pull it with a token;
  the assistant cannot (no LLM ever reads who looked at payslips). No new permission or role key: the change is
  contained, and a later contract can add an auditor role.
- **`/system/audit` hides access entries from non-owners** instead of becoming owner-only, so existing Console and
  test callers keep working; contract 0027 already says that route is meant for owners.
- **The screen's list is not audited; the export is** (the issue's acceptance). Paging a list on screen leaves no
  copy; a file does.
- **No MCP tool for the log.** There is none for `/system/audit` either, and an MCP client is a token or the assistant;
  an owner's token reads the REST route.
- **A list's totals are a report.** The list view asks `/aggregate` for its totals row, so opening a sensitive list
  leaves `access.list` and `access.report` (each once per 5 minutes): the totals are figures someone saw.
- **A device's copy is a list read by the device** (`actor` `device:<id>`, `actor_kind` `device`, `what: device`),
  written once per copy (the first page) and collapsed like any list: a counter that keeps a sensitive customer list
  offline shows up, without a row per page or per pull.
- **Dates are the organisation's**, so "10 Des" on the screen is the business day the owner means, as on every other
  date filter.

## Limits

| What | Limit |
| --- | --- |
| collapse window for view, list and report | 5 minutes per actor and target |
| `GET /audit` page | 200 entries (default 50) |
| export | 50,000 rows |
| filter text | 200 characters; `kind` at most 10 entries of 64 characters |
| `data.filter` / `data.q` kept in an entry | 500 characters each, cut on a character boundary |

## Consequences

- An owner sees who opened, listed, exported, printed or ran reports on payslips and other sensitive data, and hands
  the log to an auditor as CSV; the hand-over is itself in the log.
- `rk_audit` grows with reads of sensitive models (about one row per person per record per visit). Nothing purges
  `rk_audit` yet (`audit.retention_days` is still only a schema key); release notes say so.
- A database that refuses writes makes sensitive records unreadable until it recovers (fail closed).
- rangka-apps: an HR module should mark its payslip and employee identity models `sensitive: true`.

## Tests

- **Validators:** `kernel/testdata/broken-apps/crm/models/history_line.rk` (child model) and
  `broken-site/custom/history_line.rk` (overlay on a child) report `sensitive_child`; goldens regenerated, `make
  compare-python` identical. `internal/meta/sensitive_test.go`: `Sensitive` from a company model and from an overlay,
  never on a child.
- **Change sets:** `internal/changeset/sensitive_risk_test.go`: dropping `sensitive` from a model and from an overlay is
  high, adding it low.
- **HTTP (`internal/server/access_log_test.go`, against a real kernel and Postgres):**
  - `TestPayslipViewByManagerIsLogged` (the issue's acceptance): a sales manager opens a payslip (`sensitive: true`)
    and the owner finds `access.view` by that manager on `payslip/<name>` with `via`, `actor_kind` and `ip`; a second
    open within 5 minutes adds nothing; a read of a non-sensitive model adds nothing; a refused read adds nothing;
    list, export (never collapsed), aggregate, versions, timeline and an attachment (once for a download and its
    later ranges) give their entries; MCP
    `rangka_get_record` with a token gives `via: mcp`, `actor_kind: token`, `token_id`.
  - `TestSensitivePrintAndDashboard`: an overlay marks `sales_invoice` sensitive; its print is `access.print` (no
    `record.print`), a dashboard over a sensitive model is `access.report` with `data.models`, its export
    `access.export`.
  - `TestAuditExportIsAudited` (the issue's acceptance): the CSV holds the filtered entries in the right columns; the
    export adds `audit.exported` with the row count and filters, shown in the next list and the next file.
  - `TestAuditRouteGuardsAndFilters`: a manager and the assistant get 403; an owner's API token 200; actor, model,
    kind (several, prefixes), from/to in the org zone, paging with `next`; 400 for a bad date, `from` after `to`, too
    many kinds; `/system/audit` hides `access.*` and `audit.*` from the manager but not from the owner.
  - `TestSensitiveDeviceCopyIsLogged`: a paired device's copy of a model marked sensitive by an overlay is one
    `access.list` by `device:<id>` with `via: device` and the device's code.
  - `TestAccessLogFailsClosed`: with the insert made to fail, a sensitive read answers 500 `audit_failed` and a
    non-sensitive read still answers.
- **Web app:** `web/app/test/audit.test.js` (action words, filter query, targets and links, channel words, the route,
  the owner's menu entry, the API calls); `web/app/test_app.py` `test_audit_log` at 1280 and 400 px: a manager opens a
  payslip, the owner sees the note on its form, filters the log by the manager and the action, downloads the CSV
  (which holds the entry) and finds the download at the top of the log.
