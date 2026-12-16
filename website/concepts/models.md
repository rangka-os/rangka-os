# Models and fields

A **model** is the centre of everything: it becomes a table, an API resource, a list, a form and, if you ask, a
kanban board. It lives in a module, `modules/<module>/models/<name>.rk` (a company's own tables live in the site,
`models/x_<name>.rk`). Full property list: [model.rk reference](/reference/schema/model).

```yaml
name: customer
label: {id: Pelanggan, en: Customer}
naming: CUST-{####}
title_field: customer_name
fields:
  - {name: customer_name, type: data, label: {id: Nama}, required: true, in_list: true}
  - {name: phone, type: phone, label: {id: Telepon}, unique: true}
  - {name: npwp, type: npwp, label: {id: NPWP}}
  - {name: payment_days, type: int, label: {id: Tempo (hari)}, default: '14'}
```

## Field types

| Group | Types |
| --- | --- |
| Text | `data` (one line), `text` (long), `phone`, `npwp` (16 digits), `email`, `url`, `password` (write-only, stored as a hash), `richtext` (sanitised HTML), `markdown`, `barcode` (Code 128, or QR with `symbology: qr`), `color` |
| Numbers | `int`, `float`, `currency` (the organisation's base currency in whole minor units: rupiah for IDR), `money` (any currency, see below), `percent`, `rating`, `duration` |
| Choice | `check`, `select`, `multiselect` |
| Dates | `date`, `datetime`, `daterange`, `time` (`HH:MM` or `HH:MM:SS`) |
| Relations | `link`, `multilink` (many to many), `dynamic_link`, `table` (child rows) — see [Relations](./relations) |
| Files | `attach`, `image`, `signature` (an `image` or `signature` holds the id of an image attachment of the same record) |
| Place | `geo` (`{lat, lng, accuracy_m, at}`; `distance_m(a, b)` in expressions). A text, date, link, geo, image or signature field of the document may say `set_once: true`: a client fills it once, never rewrites it |
| Other | `json`; `heading` (no value: a sub-heading in the form) |

### Checks on a field

`pattern`, `min_length` and `max_length` (text types), `min` and `max` (numbers, `date` as `"YYYY-MM-DD"`, `time`
as `"HH:MM"`), with an optional `message`, check a value on every save and live in the form. `required_if` makes a
field required when an expression is true; `read_only_if` stops a client changing it while an expression is true on
the stored record. A company overlay adds checks to an app's fields with `checks: {<field>: {...}}`, never replacing
one the app set ([contract 0111](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0111-field-types-and-field-checks.md)).
It can also make an app field required, hidden or read-only, give it a starting value or another label, note or list
place with `overrides: {<field>: {...}}`; a field the app marks `locked: true`, and every money and stock field, only
gets stricter ([contract 0126](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0126-overlay-field-overrides.md)).

```yaml
  - {name: code, type: data, label: {id: Kode}, pattern: "KJ-[0-9]{4}", message: {id: Kode seperti KJ-0001}}
  - {name: qty, type: int, label: {id: Jumlah}, min: 1}
  - {name: npwp, type: npwp, label: {id: NPWP}, required_if: "customer_type == 'company'"}
```

## Money in other currencies

`currency` is the organisation's base currency (rupiah unless `config.currency` says otherwise, [contract
0159](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0159-base-currencies-and-exchange-rates.md)). For documents in another currency use `money`:

```yaml
fields:
  - {name: currency, type: link, to: currency, default: "'IDR'"}
  - {name: rate, type: float, label: {id: Kurs}}
  - {name: total, type: money, currency_field: currency, compute: "sum(items.map(i, i.amount))"}
```

- `currency_field` holds the ISO code: a `link` (to the currency model, whose record names are ISO codes) or `data`. A `select` cannot hold upper-case ISO codes, because option values must be lower case. `rate_field` (default `rate`) holds rupiah per
  one unit of the foreign currency. An empty currency means IDR.
- The kernel adds a read-only twin `total_idr`: whole rupiah, `round(total × rate)`, half away from zero. Use the
  twin in lists, dashboards and reports. A foreign document without a positive rate is refused.
- On a child row, such as an invoice line, the rate comes from the parent document only. A line's own `rate`
  (often its unit price) is ignored, so put `rate` on the header. A row of a row also reads the top-level
  document's rate.
- Computes may read twins: `outstanding_idr: "grand_total_idr - paid_amount_idr"` or
  `sum(items.map(i, i.amount_idr))` see the twin of the current amount and rate.
- A money value stored into another field type is converted: `float`/`percent`/`currency` get the nearest double,
  `int` rounds half away from zero, text gets the decimal string. In CEL, `int(x)` truncates toward zero and
  `double(x)` converts.
- `round(x)` and `round(x, n)` on money, and `round(x, n)` on doubles, round half away from zero. `round(x)` on a
  plain double keeps JavaScript rounding: `round(-2.5)` is `-2` on a double, `-3` on money.
- A header's twin is `round(header amount × rate)`, not the sum of the line twins. The two may differ by at most
  half a rupiah per line.
- A money compute that fails (too large, division by zero) blocks the save.
- Twins are read-only and carry `money_of` in `/api/v1/meta`. Clients drop them when writing a model back, and a
  sent `total_idr` is ignored.
- IDR documents stay whole rupiah. Foreign values keep up to 4 decimals; more is refused, not rounded. A default
  that yields a fraction in an IDR document is refused at save too.
- Money fields added by an overlay work in expressions, but overlay views cannot show their twins in v0 (the
  validator reports `unknown_field`).
- In JSON a `money` value is a string (`"total": "1250.5"`) and the twin is an integer (`"total_idr": 19849812`).
  Input accepts a string or a number; send large amounts as strings, because a JSON number above about 15
  significant digits loses precision. Never do money arithmetic in client floats.

Full rules: [contract 0013](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0013-money-and-currency.md).

In an organisation whose base currency is not IDR ([contract 0159](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0159-base-currencies-and-exchange-rates.md)) read "rupiah" above as
"the base currency": the twin is whole minor units of it (`round(total × rate × 100)` for USD), a document in the base
currency rounds its money to the base's decimals (USD 2, JPY 0, KWD 3), and a money decimal written into a `currency`
field is scaled to minor units. A document whose rate is empty takes the organisation's newest rate on or before its
`posting_date` or `date` (Pengaturan → Kurs mata uang, or a flow's `fx_rate` step).

## Common field properties

`label` (Bahasa Indonesia required, English optional), `required`, `default` and `compute` (CEL), `read_only`,
`hidden`, `in_list`, `in_filter`, `unique`, `index`, `help`, `depends_on` (CEL: show the field only when true).
`money: true` and `stock: true` mark fields whose changes are high risk; `currency` and `money` fields are money by default.
`track_changes: false` keeps a field's values out of the [change history](/concepts/documents#change-history) (it reads
"changed"); on the model it turns the history off for that model.
On a model, `trash: false` makes deletes permanent instead of moving the record to
[Sampah](/concepts/documents#sampah-restoring-a-deleted-record).
`allow_rename: true` lets people with the `rename` permission rename a record and merge duplicates
([Renaming and merging](/concepts/relations#renaming-and-merging-a-record)); not on child, single, `append_only` or
`naming_on: device` models.
On a model, `sensitive: true` records every read of its data (opening a record, lists, exports, prints, totals and
dashboards over it) in the owner's audit log, with who, when, how and from which address; the form says so
([contract 0123](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0123-access-log-and-audit-export.md)).
Not on a child model. A company marks a module's model in its overlay (`custom/<model>.rk`: `sensitive: true`), and
an overlay cannot turn it off. Dropping it is a high-risk change set.
`personal: true` marks a field that holds a person's own data, which a
[personal data request](/concepts/documents#personal-data-requests-uu-pdp) copies, corrects or replaces on erasure
(text-like, date, select, file and password fields; a required one must be data, text, email, markdown or richtext; never part of
the naming pattern).

`hidden_for: [roles]` keeps a field from those roles entirely; `read_only_for: [roles]` lets them read it but not set it
([contract 0027](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0027-field-visibility-and-dashboard-roles.md)).
`mask_for: [roles]` shows those roles that a value exists without showing it: the kernel sends them `****7890`, never
the value, everywhere a value leaves it (forms and lists, REST and MCP, exports, prints, history, webhooks)
([contract 0143](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0143-field-masking.md)).
`mask: {first, last}` says how many characters stay readable (default the last 4 of a text, nothing of a number or a
date: a salary reads `****`). The rule is that of `hidden_for`: masked for an actor whose every role is listed, never
for the owner. Those roles cannot filter, search, sort, group or total by the field; they can fill an empty one (a new
customer's phone) but not change a stored value, and a masked text sent back is ignored. On data, text, phone, npwp,
email, url, barcode, number and date fields; never part of the naming pattern.

```yaml
fields:
  - {name: phone, type: phone, label: {id: Nomor WhatsApp}, mask_for: [cashier]}                     # ****7890
  - {name: nik, type: data, label: {id: NIK}, mask_for: [cashier], mask: {first: 2, last: 2}}         # 31****01
  - {name: salary, type: currency, label: {id: Gaji}, mask_for: [outlet_staff]}                       # ****
```

A client (REST, imports) cannot write a `read_only` field, on the document or on a child row: the value it sends
is dropped and the default or the stored value stays. A table's `min_rows` is checked when a client saves the
document and again on submit. A compute that reads `today()` or `now()` is recomputed whenever the record is read,
so a flag like `expired` stays current without a save.

## Views

Every model gets a list and a form without configuration. The `views` block only overrides them:

```yaml
views:
  list: {columns: [name, customer, stage, value], sort: -modified_at}
  kanban: {group_by: stage, sum: value, card: [customer, expected_close, owner]}
  form:
    layout:
      - section: {id: Rincian}
        columns: [[deal_name, customer], [stage, value, expected_close]]
```

The web app offers the board (Papan) on any model with a writable, visible `select` field that has options, even
without `views.kanban`: its columns are that field's options, and people pick the field per person when there is more
than one. `views.kanban` sets the default field, the card, the sum and the column order.

### Calendar and Gantt

```yaml
views:
  default: calendar            # or gantt
  calendar: {start: starts_at, end: ends_at, title: customer, color_by: service}
  gantt: {start: start_date, end: end_date, title: task_name, progress: done_pct, depends_on: after_task, group_by: project}
```

- **Kalender** shows records by day: Bulan, Minggu and Hari (a time grid for `datetime` fields). `start` is a `date` or
  `datetime` field and `end` an optional field of the same type; `title` defaults to the model's title; `color_by` (a
  `select`, `link` or `check` field) colours the events, a select option's `tone` first. A model without
  `views.calendar` still gets a calendar on its first visible `date` or `datetime` field, unless it is a submittable
  document (its dates are for the books; declare `views.calendar` on a document that is scheduled).
- **Gantt** draws a bar from `start` to `end` (two `date` or two `datetime` fields), the `progress` (an `int`, `float`
  or `percent` field, 0 to 100) filled, an arrow from each task named by `depends_on` (a `link` or `multilink` to the same model), and
  lanes per value of `group_by` (a `select`, `link` or `check` field). There is no Gantt without `views.gantt`.
- Dragging an event or a bar, stretching a bar's edge, or "Ubah jadwal" saves the new dates with an ordinary update, so
  permissions, row scope, rules and workflows apply as on the form. The views are read only for people who may not
  write the model, when a date field is `read_only` or computed, and (the Gantt) on phones.
- Both can be saved as views (`view_type` `calendar` or `gantt`; a Gantt view keeps its lane in `group_by`). The
  validators check the keys (`not_date`, `date_mismatch`, `bad_color_by`, `not_numeric`, `bad_depends_on`,
  `bad_group_by`, and the warning `no_view` for a `views.default` the model cannot open). Full rules:
  [contract 0118](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0118-calendar-and-gantt-views.md).

### Gallery

```yaml
views:
  default: gallery
  gallery: {image: photo, title: item_name, sub: price}
```

- **Galeri** shows records as cards with a photo: `image` is an `image` field (an attachment of the record) or a `url`
  field (an `http(s)` address of the photo); `title` defaults to the model's title; `sub` is a second line,
  shown as the list shows that field. Cards are links to the record, photos load only when scrolled near, and pages
  of 48 cards append as the end of the grid comes near.
- There is no gallery without `views.gallery`. It can be saved as a view (`view_type: gallery`). The validators check
  the keys (`not_image`, `bad_card_field`, `no_value_field`, and the warning `no_view`). Full rules:
  [contract 0146](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0146-gallery-view.md).

### Filter panel and keyboard shortcuts

Every list has **Saring**: a panel with the five most common values of the model's select and link fields (and a
document's status) and how many records have each, counted by the list aggregate under the viewer's permissions and
row scope. Clicking a value filters the list. On a computer, `?` shows the keyboard shortcuts: `/` search, `n` new
record, `Ctrl+S` save, `Ctrl+Enter` submit, `j`/`k` next and previous record. They never fire while typing in a field
(the two `Ctrl` chords work in the form's own fields).
[Contract 0147](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0147-filter-panel-and-keyboard-shortcuts.md).

## Trees

A hierarchy (chart of accounts, item categories, locations, org units) declares its parent link
([contract 0112](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0112-tree-and-single-models.md)):

```yaml
name: account
tree: {parent: parent_account, leaf_field: is_group}
fields:
  - {name: account_name, type: data, required: true}
  - {name: parent_account, type: link, to: account}
  - {name: is_group, type: check}
```

The kernel keeps a materialised path for every record, refuses a parent that would close a loop, and answers subtree
queries: `?descendants_of=` and `?ancestors_of=` on the list, `descendant_of(link, 'X')` and `ancestor_of(link, 'X')` in
expressions, and roll-up totals (`/aggregate/{model}?group=<link>&rollup=1`). With `leaf_field` (a check field, true on
a group) a group may have children but takes no postings: a link from another model must point at a leaf unless the
field sets `allow_group: true`, and a parent must be a group. The web app opens a tree model in the Pohon view: fold
and unfold, Tambah anak, drag a node onto another (or Pindahkan) to move it. The Pohon view can be saved as a view
(`view_type: tree`, only on a tree model).

## Settings (single models)

`single: true` makes a model hold one record per organisation, named after the model: settings the owner edits in the
app, which rules read as `settings.<model>.<field>`. Its menu entry opens straight to the form, `GET` and `PUT
/api/v1/r/<model>` read and save it, and a second record is refused. Before the first save the record reads as its
defaults. A single model has no `naming`, `is_submittable`, `tree` or `workflow`.

## Virtual models (no table)

`virtual:` makes a model whose records live elsewhere: a marketplace's stock, a bank's live balance, or a sum over the
organisation's own records ([contract 0157](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0157-virtual-models.md)).
No table is created and nothing is backed up; the list and the record open as for any model, and the read grant (with
its `if:`), row scope, filters, search, sort, masking and exports apply to the rows the source gives. Everything is
read-only: create, update, delete, import, bulk edit and flows' writes answer `409 virtual_read_only`, and comments,
attachments, history, tasks, follow, tags, shares and prints answer `409 virtual_unsupported`.

```yaml
name: marketplace_stock
title_field: title
virtual:
  source: connector              # or query
  connector: shop
  key: sku                       # the field that names a record
  list: {action: list_products, rows: products, input: {search: q, status: filter.status},
         page: {input: page, size_input: per_page, size: 50, max: 4}}
  get: {action: get_product, row: product, input: {sku: name}}
  fields: {stock: stock.available}   # field <- path in a row
  cache: 30s
```

- **Connector source.** The list action is called within the request (pages one after the other, at most 20 pages and
  10,000 rows), its rows kept for `cache` per organisation and input. Input words: `q` (the search text: the vendor's
  search is then the search), `name` (in `get`), `filter.<field>` (a value the list filter pins with `==`) or a fixed
  value. A vendor that fails is `502 virtual_source_failed`.
- **Query source.** `models:` and `query:` as a [query report](/concepts/dashboards#pivots-and-reports): one read-only `SELECT` over views
  of the listed models limited to the caller's organisation, row scope and visible fields, with only `:today` and
  `:user` bound. The caller needs a read grant without `if:` on every listed model (else `403 virtual_denied`).
- A link from a stored model to a virtual model is kept as a plain value (no existence check, no `on_delete`); table
  fields and multilinks into a virtual model are refused by the validator, as are keys that need a table
  (`virtual_conflict`), computed fields (`virtual_field`) and writes from flows, imports and query reports
  (`virtual_write`).

## Assignment rules

`assign:` hands a record to a person as it starts matching, inside the same write (contract 0150). Each rule names a
`role` (its members in the order they joined) or `members` (addresses in turn order), a `strategy` (`round_robin`, the
default, or `least_open`: the fewest open assignments on the model), and optionally `if` (the rule assigns when this
becomes true: on create, or an edit that makes it true), `unassign_if` (cancels the rule's open assignment) and
`due_days`:

```yaml
assign:
  - name: complaint_cs
    label: {id: Keluhan ke tim CS}
    if: kind == 'complaint' && status == 'open'
    role: customer_service
    unassign_if: status == 'closed'
    due_days: 2
```

Only members who may read the record are picked, so a role limited to outlets hands each record to someone of its
outlet; a record nobody may read stays unassigned and is audited. The turn is kept in the database and taken under a
row lock, so records created at the same moment never go to the same person out of turn. A company adds rules to an
app's model in its overlay (`custom/<model>.rk`), after the app's. The assignment is an ordinary one: it shows in the
record's Tugas section and in Tugas saya, and its notice reads "Aturan Keluhan ke tim CS menugaskanmu di …".

## System fields

Every record has `name` (its id, from `naming`), `created_by`, `created_at` and `modified_at`, and is stored per
organisation (an `org_id` column the API does not return). Document models add `docstatus` and `amended_from`, and a
derived `status` unless they define their own. Models may define their own
`owner` or `status` fields.

## Naming

`naming: INV-{YYYY}-{#####}` numbers records per organisation; documents get their number at submit and carry
`DRAFT-…` before that. A site's `config.rk` may override the pattern per model.

A string `naming` may also carry a field token, `{field}` or `{link.field}`, for a number per outlet or per branch:
`naming: STRK-{outlet.code}-{YY}{MM}-{####}` gives `STRK-DGO-2611-0001` and `STRK-BDG-2611-0001`. A token is always
followed by `-`; its value must already be `A-Z`, `0-9` and `-` between them (nothing is changed to fit), and since
the counter is kept per rendered prefix each value counts on its own. A document whose token is empty or of another
shape cannot be numbered (409 `numbering`). Field tokens are not allowed in series patterns.

### Number series

Firms often number documents their own way, such as `INV/PTA/26/0012`, and restart every year or month. A site
describes this in `config.rk` under `numbering:`, and models point at a series by name:

```yaml
# config.rk
numbering:
  invoice:
    pattern: "INV/{ORG}/{YY}/{####}"
    reset: yearly                       # yearly | monthly | never
  purchase_order: {pattern: "PO/{ORG}/{YY}{MM}/{###}", reset: monthly}
  sales_invoice: INV-{YYYY}-{#####}     # a string is the older per-model override

# model
naming: {series: invoice, pattern: "INV-{YYYY}-{#####}"}   # pattern is the app's default
```

| Token | Value |
| --- | --- |
| `{YYYY}` `{YY}` `{MM}` | year, 2-digit year and month of the submit time, in the site timezone |
| `{ORG}` | the org's short code: `orgs.<id>.code` in `config.rk`, else the org id in upper case |
| `{#…}` | the counter, zero-padded to the number of `#` (1 to 9); exactly one per pattern |

`reset` defaults from the pattern: `monthly` with `{MM}`, `yearly` with `{YYYY}` or `{YY}`, otherwise `never`. A series
must repeat its reset period in the number: `yearly` needs `{YY}` or `{YYYY}`, `monthly` needs `{MM}` and a year token.
A counter that outgrows its width is printed in full.

A series may set `start: 1001`, the lowest number it issues in every period (default 1). To continue a client's own
numbering once at go-live, run `rangka numbering set <org> <series> <next>` instead: the series then issues `<next>`
in the current period (or in `--period 2026`). It never lowers a counter and never reissues an existing number; the
earlier numbers stay in the client's old system.

A new number always continues after the highest existing matching name, so data opened with real numbers mid-period is skipped over, never reissued. Changing a pattern or org code mid-period keeps counting, because the counter is per org, series and period.

A model's number is resolved in this order:

1. `numbering.<model>` is a string: the older per-model override.
2. The model names `series: S` and `numbering.S` is an object: that series.
3. `numbering.<model>` is an object: a series named after the model.
4. The model names `series: S` with a default `pattern`: that pattern.
5. The model's string `naming`, else `<MODEL>-{#####}`.

Numbers are gap-free and kept per organisation: each org has its own counter, taken in the same transaction as the
submit, so a rolled-back submit skips nothing and no number is issued twice. See
[contract 0009](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0009-number-schemes.md).
