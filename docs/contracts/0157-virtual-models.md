# 0157 Virtual models (no table)

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both validators,
kernel meta, store, engine, REST, MCP, migrator, web app, skills) · Affects: rangka-apps (a module may declare a model
read from a connector or from its own models, such as marketplace stock or a live bank balance; nothing changes for a
model without `virtual:`), rangka-connectors (a connector action that lists or gets rows can back a model) · Builds
on: 0002 §A (connector runtime), 0010 (row scope, row-level security), 0017 §6 (scrubbing), 0026 (append_only, the
refusal it set for writes), 0027 (field visibility), 0094 (the read-only statement checker), 0120 §3 (the query
report's view layer), 0143 (masking) · Issue: rangka-os/rangka-os#348 (epic #331)

## Context

- Some data lives elsewhere or is computed: a marketplace's stock per SKU, a bank account's live balance, the
  receivables per customer summed from invoices. Today an app either copies it into a table on a schedule (stale, and
  one more thing to keep in step) or cannot show it with the normal list and form at all.
- The kernel already reads such data in two safe ways: a connector action with declared `output:` fields, scrubbed of
  secrets (0002, 0017 §6, 0139 §3), and a query report's read-only statement run over a view layer limited to the
  caller's organisation, row scope and visible fields (0120 §3). Neither can stand behind a model's list and form.
- The list already applies the read grant (with its `if:`), row scope, the client filter, `q`, sort and paging in the
  kernel over the rows it loaded (`Engine.matching`), so rows that come from elsewhere can go through the same gate.

## Decision

### 1. `.rk`: the `virtual:` key

A virtual model has no table. Its records are read from a source each time (with a short cache for a connector):

```yaml
# a model read from a connector action
name: marketplace_stock
label: {id: Stok marketplace}
title_field: title
virtual:
  source: connector
  connector: shop_mock
  key: sku                          # the field whose value names a record
  list:
    action: list_products           # an action of the connector
    rows: products                  # the action's output field that holds the rows (a list of objects)
    input:                          # optional: action inputs from the list request
      search: q                     #   the list's search text
      status: filter.status         #   the value the list filter pins with status == '<value>'
    page:                           # optional: fetch more than one page
      input: page                   #   the input that takes the page (1, 2, ...) or the offset (0, size, ...)
      style: page                   #   page (default) or offset
      size_input: per_page          #   optional: the input that takes the page size
      size: 50                      #   rows per page (1 to 500, default 50)
      max: 4                        #   pages at most (1 to 20, default 1)
  get:                              # optional: read one record; without it a record is found in the list
    action: get_product
    input: {sku: name}              #   name: the record's name
    row: product                    #   the action's output field that holds the row (an object)
  fields: {title: name, stock: stock.available}   # optional: field <- path in a row (a field not listed reads its own name)
  cache: 30s                        # 0s to 300s, default 30s
fields:
  - {name: sku, type: data, label: {id: SKU}}
  - {name: title, type: data, label: {id: Nama produk}}
  - {name: stock, type: int, label: {id: Stok}}
  - {name: price, type: currency, label: {id: Harga}}
permissions:
  - {role: sales, read: true}
```

```yaml
# a model read from a statement over the organisation's own models
name: customer_balance
label: {id: Saldo pelanggan}
virtual:
  source: query
  models: [customer, sales_invoice]  # every model the statement reads, as in a query report (0120 §1)
  query: |
    select c.name, c.customer_name, coalesce(sum(i.grand_total - coalesce(i.paid_amount, 0)), 0) as outstanding
    from customer c left join sales_invoice i on i.customer = c.name and i.docstatus = 1
    group by c.name, c.customer_name
fields:
  - {name: customer_name, type: data, label: {id: Pelanggan}}
  - {name: outstanding, type: currency, label: {id: Piutang}}
```

| Key | Source | Meaning |
|---|---|---|
| `source` | both | `connector` or `query` (required). |
| `key` | both | Optional. The field whose value is a record's name. Without it the name is the row's `name` (a connector row's property, a statement's column). A row without a name is left out. |
| `connector`, `list`, `get`, `fields`, `cache` | connector | As in the example. `list.action` and `list.rows` are required. |
| `models`, `query` | query | Required. The statement and the models it reads, as a query report's (0120 §1, §3). |

- **Input words.** An input value is one of `q` (the list's search text), `name` (the record's name, in `get`),
  `filter.<field>` (the value the list's filter pins for a field of this model with `<field> == <literal>`, alone or
  joined by `&&`; empty when the filter does not pin it), or a fixed value: a number, `true`/`false` or a quoted text
  `'aktif'`. Paging fills `page.input` and `page.size_input` itself.
- **Fields.** A field reads the row's value at its path in `fields` (dot-separated: `stock.available`), else the row's
  property of its own name; for a query source, the statement's column of its name. The value is converted to the
  field's type: whole numbers for `int` and `currency` (integer rupiah; a value with a fraction or that does not read as
  a number is null), numbers for `float` and `percent`, `true`/`false` for `check`, the first 10 characters of a text
  for `date`, text for the text types, and as it is for `json`. Nothing is computed: a virtual model's fields take no
  `compute`.
- **No table.** The migrator creates none (a model that turns virtual has its table set aside like a model that is
  removed); backups hold none; nothing joins it.

### 2. Reads

`GET /r/{model}`, `GET /r/{model}/{name}`, `GET /aggregate/{model}`, `GET /pivot/{model}`, `GET /export/r/{model}` (and
the pivot export), saved views of the model (0102) and MCP `rangka_query`, `rangka_get_record`, `rangka_pivot` and
`rangka_views` work on a virtual model as on any other:

1. **Fetch.** The kernel reads the source's rows (§3, §4).
2. **Gate, after the fetch.** The same matching as a stored model: the model's read grant with its `if:` per row, the
   caller's row scope on the virtual model's own scope fields, the client filter (with its evaluation budget, 0088),
   `q`, sort and paging, then `Redact` (hidden and masked fields, 0027, 0143). A sensitive model's reads are recorded
   (0123). The list's `total` counts the rows that passed.
3. **`q`.** When `list.input` maps `q`, the vendor's search is the search: the kernel does not match `q` again on the
   rows it gets back (the vendor may match on what the model does not show). Otherwise `q` is matched by the kernel.
4. **Get.** With `get`, the get action is called with its input; its `row` is the record (a vendor answer with HTTP
   404, or an empty `row`, is 404 here). Without `get`, the record is the list row (fetched without `q` or filter)
   whose name matches. Then the read grant with its `if:`, row scope and `Redact`, as for a stored record. A record
   shared one by one (0151) does not apply: a virtual record cannot be shared.

### 3. Connector sources

- **The call.** The action is sent through the connector runtime as a flow's call is (environment, credentials, gate,
  egress, scrubbing of the mapped output, audit `connector.call`), within the request, once, never retried; a sandbox
  organisation gets the action's simulated answer. It reads only declared `output:` fields.
- **Paging.** Without `page`, one call. With it, pages `1..max` (or offsets `0, size, ...`) one after the other,
  stopping at a page with fewer than `size` rows. At most 20 pages and 10,000 rows (past them the rest is not read).
- **Cache.** The rows of one call are kept for `cache` (default 30 s, 0 s turns it off) per organisation, model and
  exact action input, in the kernel's memory (at most 512 entries, the oldest dropped first). They are kept before the
  gate of §2, so every caller is still filtered as themselves; a cached row never crosses organisations.
- **Failure.** A call that fails (the vendor's error, keys not set, a refused host, a timeout of 15 s) is `502
  virtual_source_failed` with the scrubbed message ("Data <model> tidak bisa diambil dari <connector>: ..."). A rows
  field that is not a list (or a row that is not an object) is the same error.

### 4. Query sources

The statement is a query report's (0120 §3), run with that report's view layer as the caller:

- **Statically**, by both validators and again by the kernel before it runs: the 0120 checker (one `SELECT` or `WITH
  ... SELECT`, no write, lock, `INTO`, session word or administration function, no comment or `;`), no catalog,
  kernel, `r_` or schema-qualified name, and no parameter except the two the kernel binds: `:today` (the organisation's
  date) and `:user` (the caller's user name). Values are bound by number, never joined into the text.
- **At run time**: a read-only transaction with `rangka.org` set (row-level security), `search_path` empty of kernel
  and model tables, a 10 s statement timeout; one view per listed model limited to the caller's organisation, row
  scope and visible fields (a hidden or masked field is null). The caller needs an unconditional read grant on every
  listed model (as a query report does), else `403 virtual_denied`. At most 10,000 rows.
- The statement's `name` column (or the `key` field's column) names each record; columns that are not fields are not
  shown. A statement that fails in the database is `422 virtual_source_failed` with the database's message; past the
  timeout, `422 virtual_source_failed` too. Query sources are not cached: their rows depend on who asks.

### 5. Read-only, every write path

A virtual model is read-only in v1, for everyone (the owner, flows, hooks, seed and scripts included):

- **Records:** create, update, delete, submit, cancel, amend, rename, merge, model actions, import (preview and run),
  bulk edit (Ubah kolom), inline edit, `PUT` of a single model and the form's compute preview answer `409
  virtual_read_only` ("Data <model> dibaca langsung dari sumbernya dan tidak bisa dibuat, diubah, atau dihapus di
  sini."). A flow or hook step that writes one fails with the same error. `GET /meta` answers `can` with `create`,
  `write`, `delete`, `import`, `submit`, `cancel`, `amend`, `rename`, `print` and `customize` false (nothing is
  printed from a record kept nowhere, and Ubah adds no stored field to it).
- **Everything that keeps a row about a record** needs a stored record and answers `409 virtual_unsupported` on a
  virtual model, read or write: comments, assignments, attachments, versions and the timeline, links (what links to
  it), follow, tags, shares, reminders, auto-repeat, prints, transitions, Sampah, the record uid routes and background
  pivot runs (`POST /pivot/{model}/runs`). The REST layer lets only the read routes of §2 reach a virtual model (and
  its saved views); the engine refuses the writes again for flows, hooks, scripts, imports and bulk edits. MCP tools
  that act on one record other than `rangka_get_record` (`rangka_comment_add`, `rangka_assign`, `rangka_follow`,
  `rangka_tags_set`, `rangka_remind`, `rangka_transition`, `rangka_comments`, `rangka_links`,
  `rangka_record_versions`, `rangka_record_timeline`) refuse the same way.
- **Links.** A link field of a stored model may point to a virtual model: the value is kept as plain text, with no
  existence check, foreign key, key-share lock or `on_delete`; its title is the stored code (no source is called per
  linked row). A filter or an expression that reads through such a link (`product.stock`) sees only `name`. Table
  fields, multilinks and `on_delete` into a virtual model are refused by the validators (they need a stored row), as
  is a table field on a virtual model.
- **Edge devices** do not receive a virtual model's rows; a **query report** cannot list a virtual model (there is no
  view to build).

### 6. Validator

Both validators print the same (`make compare-python`). Fixtures `kernel/testdata/virtual-models` (valid) and
`kernel/testdata/broken-virtual-models` (every code).

| Code | Level | When |
|---|---|---|
| `virtual_conflict` | error | a virtual model also declares a key that needs a table or a write: `is_child`, `is_submittable`, `append_only`, `single`, `tree`, `workflow`, `naming`, `naming_on`, `allow_rename`, `valuation`, `stock`, `approvals`, `assign`, `actions`, `automations`, `on_submit`, `on_cancel`, `rules`, `track_changes`, `trash`, `realtime` |
| `virtual_field` | error | a field of a type with no plain value from a source (`table`, `multilink`, `dynamic_link`, `attach`, `image`, `signature`, `password`, `money`), or with `compute` |
| `virtual_key` | error | `key` is not a field of the model, or not a `data`, `int`, `barcode`, `email`, `phone`, `select` or `link` field |
| `virtual_fields` | error | `fields` names a field the model does not have |
| `virtual_input` | error | an input value is not `q`, `name` (only in `get`), `filter.<field of the model>` or a fixed value |
| `virtual_connector` | error | (needs `--connectors`) the connector or an action does not exist, the action declares no `output:` or not the `rows`/`row` field, or an input names no declared input of the action |
| `virtual_query` | error | the statement fails the checker of §4, a listed model does not exist, or a listed model is itself virtual |
| `virtual_link` | error | a table field, a multilink or `on_delete` into a virtual model, from any model |
| `virtual_write` | error | a flow's `create:` step, an import or a query report names a virtual model |

The schema (`model.json`) holds the shape: `source` required; `connector`, `list`, `get`, `fields`, `cache` only with
`source: connector` (then `connector` and `list` required); `models` and `query` only with `source: query` (then both
required); `page.size` 1 to 500, `page.max` 1 to 20, `cache` `0s` to `300s` (pattern; the kernel caps at 300 s).

### 7. Web app

- The list and the record open as for any model, with a note under the title: "Dibaca langsung dari <connector
  label>" (a connector source) or "Dihitung dari data lain" (a query source), and "Hanya baca". There is no Buat,
  no edit, delete, Ubah kolom, inline edit, import or print (`can` says so), a board's cards do not move, and the
  list has no "Ditugaskan ke saya" or label filter. The record has no Linimasa or Riwayat tab and its panel shows
  Info only: no comments, attachments, tasks, reminders, share, approvals or Terkait. `web/app/virtual.js` holds the
  helpers.
- A failed source shows the server's message in the list's error state with "Coba lagi".

## Decisions made while writing this contract

1. **Filter after fetch, for both sources.** The list's own matching (`Engine.matching`) gates the rows a source gives
   exactly as it gates a table's rows, so grants with `if:`, row scope, filters, masking and the list's numbers mean
   the same thing on a virtual model. Pushing a CEL filter into a vendor's query language is not possible in general;
   `filter.<field>` passes only a pinned equality, and the kernel applies the whole filter again on what comes back.
2. **A mapped `q` is the vendor's search.** Matching it again in the kernel would drop rows the vendor found on text
   the model does not show (a description, a variant name), so the list would look broken. Unmapped, the kernel
   searches as it does for any model.
3. **Fetch the pages up front, then page in the kernel.** A vendor's page 3 is not the kernel's page 3 once grants
   and row scope have dropped rows; reading up to `max` pages and paging after the gate keeps `total` and the pages
   right. The 20 pages × 500 rows cap bounds the cost.
4. **The cache holds raw rows, keyed by organisation and exact input, before the gate.** Each caller is still gated
   as themselves; a cache keyed by caller would hold one copy per person for the same vendor answer. 30 s by default
   is short enough for stock and balances shown on a screen and long enough to absorb the list, search and record
   opens of one person.
5. **The query source reuses the query report's view layer** (0120 §3) instead of a new SQL path: the static checker,
   the read-only transaction, the per-model views with org, row scope and hidden columns, and the timeout already
   exist and are tested. A query source has no parameters of its own; `:today` and `:user` are bound by the kernel so
   a balance "as of today" or "my outlet's" can be written without joining text.
6. **Not cached for query sources.** The view layer already depends on the caller (row scope, hidden fields), and
   the database answers in milliseconds.
7. **Read-only means everyone.** A stored model's writes have a table, rows, locks, history and Sampah behind them; a
   virtual record has none, so even flows, hooks and the owner are refused (unlike append_only, which lets flows
   write). Writing back to a vendor is a flow's `call` step (0139).
8. **Side tables are refused, not emulated.** Comments, assignments, attachments and the rest are keyed by a record
   that may not exist tomorrow at the vendor; keeping them would leave orphans nobody can open. `409
   virtual_unsupported` is a clear answer the web app avoids by not offering them.
9. **Links into a virtual model are plain values.** No title lookup per row: a list of 50 orders would otherwise call
   the vendor up to 50 times. The person opens the linked record to see it.
10. **`fields` is a map under `virtual:`, not a key on each field.** The mapping is part of the source; a field stays
    a plain field that a model could keep if it later becomes stored.
11. **409 for writes**, as append_only refuses writes (0026): the request is understood, the resource cannot take it.

## Limits

- The vendor's answer must fit the runtime's response limit and 10,000 rows; past `max` pages the rest is not read
  (a filter or search narrows it).
- A connector list action is called per list request and cache miss; a vendor with tight rate limits needs a longer
  `cache`.
- `created_at`, `modified_at` and `created_by` are empty on a virtual record unless the source maps fields of its own.
- Dashboard widgets read stored rows: a widget over a virtual model counts nothing in v1. Background pivot runs are
  refused (§5). Calendar, Gantt, map and gallery views, saved views and scheduled deliveries of a saved view go through
  the list and work as the list does (each read may call the source).

## Consequences

- Apps can show live data with the normal list and record screens, under the same grants, row scope and masking.
- A connector action becomes part of an app's data model: changing its `output:` can break a virtual model's
  mapping; the validators catch a missing output field when run with `--connectors`.
- Backups and migrations stay unaware of virtual models.

## Tests

- `kernel/internal/meta/validate_virtual_test.go`: the valid fixture (`kernel/testdata/virtual-models`, with the mock
  connector) loads with no problem and parses `Model.Virtual`; the broken fixture raises every code (golden
  `kernel/testdata/broken-virtual-models.expected.txt`, Python identical; both fixtures in `make compare-python`);
  input words.
- `kernel/internal/engine/virtual_test.go`: pinned filter values, type conversion, rows to records (paths, key, names
  left out or repeated), the cache (time, keys, size, 0 s).
- `kernel/internal/server/virtual_test.go` (Postgres; crm models of `testdata/virtual-models/server`, the mock
  connector over a fake transport): the list reads three pages, maps and converts fields, keeps one answer for 30 s
  and asks again after; `q` is sent and not matched again; `filter.status` is sent and the filter applied again; sort
  and paging in the kernel; a record through the get action, 404 from the vendor's 404; aggregate and CSV export;
  `connector.call` audited without the key. Row scope (an outlet's member) and a grant's `if:` on list and record; a
  failing vendor is 502 `virtual_source_failed`, called once. Every REST write route is `virtual_read_only`, every
  per-record route `virtual_unsupported`, bulk edit refused, MCP `rangka_comment_add`, `rangka_tags_set` and
  `rangka_record_timeline` refused while `rangka_query` and `rangka_get_record` answer, `Engine.CreateMany` (the path
  of imports, seeds and flows' creates) refused; `GET /meta` serves the source without its mapping and `can` without
  writes; a stored model links to a virtual record as a plain value; no table exists and `backup.Sums` lists none.
  A query source sums under the caller's row scope with `:today` bound, opens one record, and refuses a caller with a
  conditional grant (403 `virtual_denied`).
- `web/app/test/virtual.test.js`: the source and the note, the record panel's sections, a board that does not move.
- `web/app/test_app.py::test_virtual_model`: a sales manager lists Stok marketplace read live from a marketplace mock on
  loopback (three products over two pages) and opens one record read-only, at 1280 and 400 px, with no failed request.
