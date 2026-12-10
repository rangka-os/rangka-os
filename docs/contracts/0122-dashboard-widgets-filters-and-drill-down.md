# 0122 Dashboard widgets, filters and drill-down

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `dashboard.json`, both
validators, the dashboard engine, REST, export and MCP, the design system's charts, the web app dashboard, docs and the
`rangka-dashboards` skill) · Affects: rangka-apps (may use the new chart types, `stack_by` and `filters:`; nothing
existing changes meaning), rangka-ai (Zafdoz drafts dashboards through the skill and reads them over MCP) · Builds on:
0010 (row scope), 0024 (dashboard export), 0027 (hidden fields and dashboard roles), 0106 §9 (a list opened with
`?filter=&ket=`) · Issue: rangka-os/rangka-os#377 (part of #336)

## Context

- A widget is a number, a chart (bar, line, donut, funnel) or a list. Owners ask for the shapes their spreadsheets
  already have: a pie of payment methods, sales stacked by status per week, the busy hours of a shop, a share bar, and
  a plain table of groups.
- The only dashboard-wide control is the 7/30/90-day period. An owner with two outlets cannot see one outlet's numbers,
  and cannot look at "1 to 15 November".
- A number card opens its model's whole list; a bar or slice opens nothing. The owner sees "Kopi Kenangan Rp 12 jt"
  and has to rebuild the filter by hand to see which invoices those are.

## Decision

### 1. Chart types (`chart:`)

| `chart` | Shows | Data |
| --- | --- | --- |
| `bar`, `line`, `donut`, `funnel` | as before | `data` |
| `pie` | a full pie with a legend (value and share) | `data`, as donut |
| `area` | a line with its area filled; a trend over time | `data`, as line |
| `stacked_bar` | one bar per group, split by a second field `stack_by` | `data` with `parts`, plus `series` |
| `heatmap` | day of the week (rows, Senin first) by hour (columns, 0 to 23) of a datetime field | `data` with `day`, `hour` |
| `percent_bar` | one horizontal bar of 100%, a segment per group, with a legend | `data`, as donut |
| `table` | a table of groups: label, value, number of records, share of the total | `data`, as bar |

- **`stack_by`** (new widget key, `stacked_bar` only and required there): a select, link, check or data field. Each
  point of `data` carries `parts: [{key, value, count, drill}]` in `series` order, and the widget carries
  `series: [{key, label, color?}]` (select options in option order with their tone colour, other values by their
  number of records, most first). At most 8 series: past that the first 7 stay and the rest fold into one `Lainnya`
  series (key `""`). The point's `value` is the aggregate of the whole group.
- **`heatmap`** groups by a `datetime` field (a model field of type datetime, or the system fields `created_at`,
  `modified_at`) read in the site timezone (`config.timezone`). Each non-empty cell is one point
  `{key: "<day>-<hour>", label: "Sen 14.00", day: 0..6, hour: 0..23, value, count}`, ordered by day then hour.
  `sort`, `limit` and `grain` do not apply.
- `pie`, `percent_bar` and `table` take `sort` and `limit` as bar does; `area` as line.

### 2. Dashboard filters (`filters:`)

```yaml
name: sales_overview
filters: [date_range, outlet]
widgets: ...
```

- `filters` is a list of `date_range` and `outlet`, each at most once. A dashboard offers only the filters it lists;
  without `filters` it has the period switch alone, as before.
- **`date_range`**: the viewer picks a first and last day (inclusive) instead of a 7/30/90 period. Every widget with a
  `period:` field counts records whose date is in the range; a number compares with the same number of days just
  before it (`prev`, `trend`, `delta` as for a period). Widgets without `period:` ignore it, as they ignore the period.
- **`outlet`**: the viewer picks one outlet (a record of the model `outlet`). A widget over `outlet` keeps that record;
  a widget over a model with one or more link fields to `outlet` keeps the records where any of them holds it (a
  transfer from Braga to Dago counts under both); a widget over any other model ignores the filter. The viewer's own row
  scope (0010 §5) still applies first, so a member scoped to Dago who picks Braga sees nothing.
- A widget that ignores a filter in effect says so: its result carries `ignores: ["outlet"]` and/or
  `ignores: ["date_range"]`, and the web app shows "Tidak mengikuti saringan outlet" under its title.
- Queue widgets (`source:`) ignore both filters and say so.

### 3. Drill-down

- Every widget over a model answers with `drill`: the list filter (CEL) that selects the records it counted: its
  `filter`, the period or date range on its `period` field, and the outlet. Every chart point carries its own `drill`
  (the widget's `drill` and the point's group), and each `parts` entry of a stacked bar carries the point's `drill` and
  its stack value. A heatmap cell has none (the dialect has no hour or weekday function).
- Group clauses: a select, data or link value `f == 'v'`, an empty value `f == null`, a check `f == true` or
  `f != true`, a date bucket `f >= 'start' && f < 'end'` (day, Monday-start week or month), the `Lainnya` series
  `s != 'a' && s != 'b' …`. A date range on a datetime field compares with the UTC instants of the local midnights
  (`created_at >= '2026-11-30T17:00:00Z'`), as records store datetimes in UTC.
- The web app opens `#/r/<model>?filter=<drill>&ket=<words>` (0106 §9): a click or Enter on a bar, slice, segment, line
  point or table row; a number card opens its widget's `drill` (it used to open the whole list); a chart or list card
  has "Lihat daftar" for the widget's `drill`. The list shows "Menampilkan faktur penjualan yang dihitung di Pelanggan
  teratas: Kopi Kenangan" with "Hapus saringan".
- The list runs `drill` as a caller's filter: the viewer's permissions, row scope and link reads apply there as on any
  list, so a drill never shows more than the list would.

### 4. API

- `GET /api/v1/dashboards/{name}?period=30&from=2026-11-01&to=2026-11-15&outlet=OUT-02`. `from` and `to` come
  together; `period` is ignored when they are set. The answer adds `from`, `to` (when set), `outlet` and
  `outlet_label` (the outlet's title, or its code when the viewer may not read it) and, per widget, `drill`, `ignores`,
  `series` and per point `drill` / `parts` as above. `period` is the number of days counted (the range's length).
- 400 `bad_request` (Indonesian message) for a filter the dashboard does not list, `from` without `to` (or the
  reverse), a date that is not `YYYY-MM-DD`, `from` after `to`, a range longer than 366 days, and an outlet longer
  than 140 characters.
- The cache key (`cache:`) includes the range and the outlet.
- `GET /api/v1/export/dashboards/{name}` takes the same parameters; the sheet says the range and the outlet, and a
  stacked bar adds one column per series.
- `GET /api/v1/preview/{id}/dashboards/{name}` takes them too.
- MCP `rangka_dashboard {name, period?, from?, to?, outlet?}`.

### 5. Validators (Go and Python, identical output)

| Code | Level | When |
| --- | --- | --- |
| `bad_field_type` | error | `stack_by` is not a select, link, check or data field |
| `heatmap_needs_datetime` | error | a heatmap's `group_by` is not a datetime field (or `created_at`, `modified_at`) |
| `ignored` | warn | `stack_by` on a chart other than `stacked_bar` |
| `share_aggregate` | warn | `donut`, `pie`, `percent_bar` or `stacked_bar` with `avg`, `min` or `max` (shares of averages do not add up) |
| `line_without_time` | warn | now also `area` grouped by a field that is not a date |
| `no_outlet_model` | error | `filters` lists `outlet` and no model `outlet` is in the app or its dependencies (installed, for a site dashboard) |
| `no_value_field` | error | a password or heading as a widget's `field`, `group_by`, `stack_by`, `period`, column or sort |
| `widget_single_model` | error | a chart over a single (settings) model |
| `filter_unused` | warn | `date_range` and no widget has `period`; `outlet` and no widget's model is `outlet` or links to it |

The schema requires `stack_by` for `stacked_bar` and checks the `filters` enum.

### 6. Web app and design system

- `Chart` in the design system draws the six new types and takes `onPick(datum, part)`: bars, stacked segments, line
  and area points, funnel rows, table rows and the legend entries of donut, pie and percent bar become buttons (keyboard focus, Enter and Space, an `aria-label` "<label>: <value>,
  buka daftar"). Every chart keeps its screen-reader table.
- Under the dashboard header, when the dashboard lists them: an outlet picker ("Semua outlet" and the outlets the viewer
  may read, by code) and a date range form (Dari, Sampai, "Terapkan", and "Hapus rentang" while one is in effect). A
  range the kernel would refuse (reversed, longer than 366 days) is said under Sampai before asking. While a range is in
  effect the period switch in the header gives way to the range ("1 Agu – 31 Okt 2026"). The chosen filters live in the route (`#/d/<name>?outlet=OUT-02&dari=…&sampai=…`), so drilling down and
  coming back keeps them.

## Decisions made while building (owner unavailable)

1. **Filters are declared** (`filters:`), not offered on every dashboard: an outlet picker on a CRM dashboard with no
   outlet would change nothing, and the validator can then tell the author when a filter moves no widget.
2. **The outlet filter follows link fields to `outlet`**, not the role scope's field names: it is a fact of the model
   the validator can check, and it covers `from_outlet` / `to_outlet` without a role. The kernel already treats the
   model named `outlet` as the outlet (imports `per: outlet`, device outlet scope, 0058).
3. **Any link holding the outlet counts** (as reads under row scope, 0010 §5), so a transfer shows under both outlets.
4. **The range replaces the period** rather than adding to it, and the previous range has the same length, so trends
   mean the same thing as with a period. Its upper bound is inclusive and real (a period has none).
5. **At most 366 days** in a range: a year fits, and the comparison window then reads two years of rows at most.
6. **Widgets that ignore a filter say so** (`ignores`) instead of being hidden: hiding "Lead belum dihubungi" when an
   outlet is picked would hide a real number; leaving it unexplained would look like a bug.
7. **Drill filters are built by the kernel** from the same groups it counted, so the list opened from a bar holds
   the same records the bar counted (with the list's own permission rules applied).
8. **No drill for heatmap cells**: hours and weekdays have no CEL function, and adding two to the dialect for one chart
   is a larger change than this issue. "Lihat daftar" opens the widget's records.
9. **`period:` on a datetime field now works**: the engine read only `YYYY-MM-DD` values, so a datetime period counted
   nothing. It now uses the record's local date (site timezone), as stock moves do.
10. **Stacked bars fold beyond 8 series** into `Lainnya`: the chart palette has six colours plus two neutrals, and
    more slices than that cannot be told apart.
11. **`share_aggregate` is a warning**, also on `donut`: an existing donut of averages keeps validating.
12. **A group value that is a number** (`docstatus`, a system field grouped as data) drills with a number literal
    (`docstatus == 1`), since the list compares types.
13. **Legend entries are the keyboard path into donut, pie and percent bar** (slices and segments stay mouse targets):
    an SVG arc has no useful focus order, a legend button reads its label, value and share.

14. **With the field types, trees and single models (0111, 0112, 0115, integration).** A password or a heading is
    never a widget's `field`, `group_by`, `stack_by`, `period`, column or sort (`no_value_field`, as in lists and
    titles); a multilink is not a `group_by` or `stack_by` (`bad_field_type`, as a pivot refuses it as an axis: one
    record in several groups would make the parts add up to more than the records). A chart over a single (settings)
    model is `widget_single_model` (one record, nothing to group; a number widget may show its value). A link to a
    tree model groups flat, one bar per linked record; its drill names that record (`kategori == 'KAT-003'`), not its
    branch. The outlet filter follows `link` fields to `outlet` only, not a multilink.
15. **A drilled list shows what was counted.** A list opened with `?filter=` (a drill, Terkait) starts on Semua data in
    the list: the remembered saved view, "Ditugaskan ke saya" and the calendar's month or the Gantt's window would each
    hide counted records. A remembered pivot stays and pivots the drilled records. The remembered settings are not
    overwritten until the person picks again, and "Simpan tampilan…" there saves the drill's filter with the view
    (list or pivot).
16. **The filters sit behind the IP allowlist (0114 §5)** like every route: the dashboard with `from`, `to` and
    `outlet`, its export, the MCP tool and the outlet list behind the picker answer 403 `ip_not_allowed` outside a
    limited role's list; a role with no list (`[]`) is not limited.

## Limits

- One outlet at a time; one range of at most 366 days.
- At most 8 stack series (the rest in `Lainnya`); a heatmap has at most 7 × 24 cells.

## Consequences

- Apps can draw pies, areas, stacked bars, heatmaps, share bars and group tables, and an owner can read one outlet or a
  custom range on any dashboard that lists the filters.
- Every bar, slice, segment and row of a chart leads to its records; a number card opens the records it counted
  instead of the whole list.
- Existing dashboards keep their numbers. A dashboard with a datetime `period:` starts counting (it showed zero).
- The dashboard answer gains `drill`, `ignores`, `series`, `parts`, `from`, `to`, `outlet`, `outlet_label`; existing
  clients ignore them.

## Tests

- **Go, engine (DB):** each new chart type's shape (pie, area, table, percent bar as data; stacked parts, series order,
  the `Lainnya` fold and its drill; heatmap cells in the site timezone); the date range (inclusive bounds, previous
  window, datetime period); the outlet filter (a model with one link, two links, the outlet model itself, a model it
  ignores and its `ignores`, the row scope still applied); every drill filter run through `List` returns exactly the
  records the widget counted; the cache key with filters; the 400 refusals.
- **Go, meta:** the codes on `testdata/broken-apps` and `testdata/broken-site` (goldens regenerated).
- **Go, server:** REST parameters, export header lines and stacked columns, MCP arguments.
- **Python twin:** `make compare-python` identical, including the new fixtures.
- **Web, node:** filter query round trip, drill hashes and words, chart pick helpers.
- **Web, Playwright:** changing the outlet updates every widget of the demo `sales_overview` (each number, chart and
  list matches the API for that outlet); a date range; clicking a bar opens the list filtered to it with the same
  count; the new chart types render and are reachable by keyboard.
