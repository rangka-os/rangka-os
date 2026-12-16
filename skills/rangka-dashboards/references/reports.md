# Reports (contract 0120)

A report is a table an owner opens from **Laporan**, downloads (Excel, CSV, PDF) and an agent runs with
`rangka_report`. It lives in `reports/<name>.rk` of a module, an app or the site (a site file replaces a unit's report
of the same name). Schema: `schema/0.5/report.json`. Two types:

## Pivot report: one model, rows by columns, with totals

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/report.json
name: penjualan_bulanan
label: {id: Penjualan per bulan}
type: pivot
model: sales_invoice
filter: docstatus == 1          # submitted documents only, as a money widget
rows: [customer]                # up to 3: select, link, check, text, number or date fields, status, created_at
columns: [posting_date:month]   # up to 2; a date takes a grain: day, week, month, quarter, year
values: [sum:grand_total, count] # 1 to 6: count, sum|avg|min|max:<currency, int, float or percent field>
roles: [finance]                # optional: who may open it (the owner always may)
```

- Any person can also build a pivot on a list ("Pivot" tab) and save it as a view: a pivot report is for a table the
  business should have from day one.
- Never an axis: a `multilink` (filter by it instead), `password` or `heading`. A tree link groups flat (no roll-up;
  that is the Kelompok view). A single (settings) model is not pivoted (`report_single_model`).
- Change-set risk: **low**.

## Query report: a read-only SELECT over the models it lists

For tables that join models (aging, margin per item). The statement reads each listed model under its own name; the
kernel runs it read-only as the person who opens it (their organisation, row scope, hidden fields read as null; a password or multilink field is no column),
with a 10 s limit and at most 10,000 rows.

```yaml
name: umur_piutang
label: {id: Umur piutang}
type: query
models: [sales_invoice]
params:
  - {name: per_tanggal, label: {id: Per tanggal}, type: date, required: true, default: today}
  - {name: pelanggan, label: {id: Pelanggan}, type: link, to: customer}
query: |
  select i.customer,
         sum(case when :per_tanggal - i.due_date between 1 and 30 then i.grand_total - coalesce(i.paid_amount, 0) else 0 end) as hari_1_30,
         sum(i.grand_total - coalesce(i.paid_amount, 0)) as total
  from sales_invoice i
  where i.docstatus = 1 and i.posting_date <= :per_tanggal and (:pelanggan is null or i.customer = :pelanggan)
  group by i.customer
columns:
  - {name: customer, label: {id: Pelanggan}, format: link, to: customer}
  - {name: hari_1_30, label: {id: 1-30 hari}, format: currency, total: true}
  - {name: total, label: {id: Total piutang}, format: currency, total: true}
```

Rules the validators enforce (code `report_query`):

- one `select` or `with … select`; no comment, `;`, `$`, `?`, braces or backslash; no write, lock or session word;
- names only the listed models: no `pg_*`, `rk_*`, `r_*` or `information_schema` name, no `schema.table`, no `a.b.c`;
- no `current_setting`, `currval`, `lastval`, `version` or server-address functions;
- every `:name` is a declared parameter (`report_param_unknown`); a parameter the statement never uses is a warning.

Columns are read by name from the statement; give every output column an alias that matches `columns[].name`.
Parameter types: `text`, `int`, `number`, `currency`, `date` (default may be `today`, `month_start`, `year_start`),
`check`, `select` (with `options`), `link` (with `to`). Column formats: `text`, `int`, `number`, `currency`,
`percent`, `date`, `datetime`, `check`, `link` (with `to`); `total: true` on an int, number or currency column.

- A person whose read grant on a listed model has an `if:` cannot open a query report (the condition has no SQL form):
  say so and offer a pivot on the list instead.
- Change-set risk: **high**, always (new, edited or deleted): only the owner approves it.

## Running one

- `rangka_report {}` → the reports the person may open; `rangka_report {name, params}` → `columns`, `rows` (arrays in
  column order), `labels` (link titles by column index), `totals`, `truncated`. A pivot report answers its pivot.
- `rangka_pivot {model, rows, cols, values, filter, view}` → `row_keys`, `col_keys`, `cells[row][col]`, `row_totals`,
  `col_totals`, `total`, `count`.
- Read the numbers the kernel returns; never add them up yourself.

## Big reports in the background (contract 0154)

When a query report answers `truncated: true` (the first 10,000 rows only) or 422 `report_timeout` (past 10 seconds),
the full result is a **background run**: the person presses "Siapkan di latar" on the report page, sees "Sedang
disiapkan", gets a notification when it is ready and opens or downloads it (Excel, CSV) within 24 hours. A run keeps
up to 1,000,000 rows and may take up to 10 minutes. You cannot start one (MCP only reads): tell the person where the
button is. A run is the person's own: nobody else opens it, and it is computed with their outlets and hidden fields.

## Sending on a schedule (contract 0121)

"Kirim ringkasan ini ke WhatsApp saya tiap Senin jam 7" is a **delivery schedule**, not a flow and not a change set.
A person makes it in the app: "Jadwalkan kiriman" on the dashboard, the report on Laporan or the saved view, and
manages it under Kiriman terjadwal (`#/kiriman`).

- You cannot create, change or run one: no tool writes a schedule. Tell the person where the button is and what to
  pick (Setiap minggu, Senin, 07.00, WhatsApp, Ringkasan teks). `rangka_schedules {}` lists the schedules they own or
  receive, to answer "apa saja yang dikirim ke saya?".
- WhatsApp sends a summary text only, to the phone on the member's user record, through `system.rk`
  `notify.whatsapp.call`; e-mail sends PDF, Excel or the text through `notify.email`.
- Each recipient gets what they may see when it is sent (their outlets, their hidden fields); a recipient who cannot
  open the source, or may not download its data for a file, is skipped. Only the owner and head office send to others.
