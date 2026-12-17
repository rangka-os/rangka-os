# Dashboards

A dashboard is a `.rk` file in `apps/<app>/dashboards/`, listed in `app.rk` under `dashboards:` (the web app opens on
the first one). A site can add its own in `dashboards/<name>.rk`. Widgets are computed from records when the page opens; nothing is stored.
Reference: [dashboard.rk](/reference/schema/dashboard).

```yaml
name: sales_overview
label: {id: Ringkasan penjualan}
default_period: 90
cache: 5m
widgets:
  - {name: revenue, type: number, label: {id: Penjualan}, model: sales_invoice, aggregate: sum, field: grand_total,
     filter: docstatus == 1, period: posting_date, compact: true, span: 4}
  - {name: receivable, type: number, label: {id: Piutang}, model: sales_invoice, aggregate: sum, field: grand_total,
     filter: docstatus == 1 && paid_amount < grand_total, good_when: down, compact: true, span: 4}
  - {name: by_week, type: chart, chart: line, label: {id: Penjualan per minggu}, model: sales_invoice,
     group_by: posting_date, grain: week, aggregate: sum, field: grand_total, filter: docstatus == 1, span: 8}
  - {name: unpaid, type: list, label: {id: Belum lunas}, model: sales_invoice, filter: paid_amount < grand_total,
     sort: due_date, limit: 5, columns: [name, customer, due_date, grand_total], span: 12}
```

| Widget | Key properties |
| --- | --- |
| `number` | `aggregate` (count, sum, avg, min, max), `field`, `compact` (Rp 51,1 jt), `good_when` |
| `chart` | `chart` (bar, line, donut, funnel, pie, area, stacked_bar with `stack_by`, heatmap, percent_bar, table), `group_by` (select, link, check, date with `grain`, data; a datetime for heatmap), `sort: -value`, `limit` |
| `list` | `columns`, `sort`, `limit` |
| all | `model`, `filter` (CEL), `period` (follows the 7/30/90-day switch and compares with the period before), `span` of 12, `if` |

A widget's `if:` hides it when false: `if: app_installed('sales')`, `if: "'owner' in user.roles"`, or a setting the
owner chose, `if: settings.pengaturan_toko.batas_nilai > 0` (the viewer's organisation's single record, its defaults
before the first save; [contract 0163](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0163-settings-in-dashboards-and-body-secrets.md)).
`settings.<model>` must name a single model of the app or its dependencies (`unknown_settings`).

`GET /api/v1/dashboards/sales_overview?period=30` returns every widget computed; with `cache:` it sets `X-Cache: hit|miss`.

## Chart types

| `chart` | Shows |
| --- | --- |
| `bar`, `line` | a value per group; `line` reads as a trend, so group by a date |
| `donut`, `pie`, `percent_bar` | shares of a total (use `count` or `sum`), with a legend of value and share |
| `funnel` | stages of a select in option order |
| `area` | a line with its area filled |
| `stacked_bar` | one bar per group split by `stack_by` (a select, link, check or data field); at most 8 parts, the rest in `Lainnya` |
| `heatmap` | day of the week by hour of a datetime `group_by` (or `created_at`), in the site timezone |
| `table` | the groups as rows: label, value, number of records and share |

## Filters and drill-down

`filters: [date_range, outlet]` adds controls under the dashboard's header ([contract 0122](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0122-dashboard-widgets-filters-and-drill-down.md)):

- **date_range**: a first and last day (inclusive) instead of the 7/30/90 period, for every widget with `period:`. A
  number compares with the same number of days just before.
- **outlet**: one outlet. A widget over `outlet` keeps that record; a widget over a model with link fields to `outlet`
  keeps the records where any of them holds it; other widgets say "Tidak mengikuti saringan outlet".

```yaml
name: sales_overview
filters: [date_range, outlet]
```

`GET /api/v1/dashboards/sales_overview?from=2026-11-01&to=2026-11-15&outlet=OUT-02`. Each widget answers with `drill`,
the list filter of the records it counted, and each chart point (and stacked part) with its own: clicking a bar, slice,
segment, point or row, or a number card, opens the list filtered to exactly those records. A heatmap cell has none.

## Pivots and reports

A dashboard answers "how are we doing" at a glance; a **report** is a table to read and download (contract
[0120](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0120-pivot-and-query-reports.md)).

- **Pivot on any list.** Under the list's Laporan tab, "Pivot" groups the rows it shows into Baris (up to 3 fields) and Kolom (up to
  2; a date per day, week, month, quarter or year), with count, sum, average, minimum or maximum per cell and totals
  both ways. It is saved with "Simpan tampilan…" as a pivot view, personal or shared like any saved view, and
  downloads as Excel, CSV or PDF.
- **Report files.** A module, an app or the site ships `reports/<name>.rk` ([report.rk](/reference/schema/report)):
  a `pivot` report fixes a model, filter, rows, columns and values; a `query` report runs one read-only `select` over
  the models it lists, with typed parameters and column formats, for tables that join models such as receivables
  aging. People open them under **Laporan**.

```yaml
name: umur_piutang
label: {id: Umur piutang}
type: query
models: [sales_invoice]
params:
  - {name: per_tanggal, label: {id: Per tanggal}, type: date, required: true, default: today}
query: |
  select i.customer, sum(i.grand_total - coalesce(i.paid_amount, 0)) as total
  from sales_invoice i
  where i.docstatus = 1 and i.posting_date <= :per_tanggal
  group by i.customer
columns:
  - {name: customer, label: {id: Pelanggan}, format: link, to: customer}
  - {name: total, label: {id: Total piutang}, format: currency, total: true}
```

Everything runs as the person who opens it: their read grants, outlet scope and hidden fields. A query report reads
only its listed models, never the kernel's tables or another organisation's rows; its statement is checked by both
validators and run read-only with a time limit. A change set that adds or edits a query report is always high risk.

## Scheduled delivery

"Kirim ringkasan penjualan ke WhatsApp saya tiap Senin jam 7" needs no flow (contract
[0121](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0121-scheduled-delivery.md)). A dashboard, a
report on Laporan and a saved view have **Jadwalkan kiriman**: when (every day, a weekday or a date of the month at an
hour, or a cron), how (e-mail or WhatsApp) and in what form (PDF, Excel or a summary text). **Kiriman terjadwal** lists
the schedules a person owns or receives, with the last run's counts, pause, send now and "Berhenti menerima".

- Recipients are members only. The owner and head office may send to others; everyone else schedules for themselves.
- Each recipient's copy is computed as that recipient at send time, so one schedule gives each outlet head their own
  outlet's numbers, and a member who lost access is skipped, not sent the owner's view.
- WhatsApp sends the summary text through the connector action in `system.rk` `notify.whatsapp.call`, to the phone on
  the member's user record; e-mail goes through `notify.email` with the file attached.
