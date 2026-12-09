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
| `chart` | `chart` (bar, line, donut, funnel), `group_by` (select, link, check, date with `grain`, data), `sort: -value`, `limit` |
| `list` | `columns`, `sort`, `limit` |
| all | `model`, `filter` (CEL), `period` (follows the 7/30/90-day switch and compares with the period before), `span` of 12, `if` |

`GET /api/v1/dashboards/sales_overview?period=30` returns every widget computed; with `cache:` it sets `X-Cache: hit|miss`.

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
