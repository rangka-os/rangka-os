# 0115 Many-to-many fields: `multilink`, its join table, `has` and `has_any`

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
store and migrator, engine, CEL, REST, imports and exports, saved views, web app form and list, docs and the modelling
skill) · Affects: rangka-apps (may declare `type: multilink` on document models; nothing changes for apps that do not),
rangka-ai (none: Zafdoz reads the field type from `rangka_meta` and the value as a list) · Builds on: 0010 (row scope,
row-level security), 0026 (append-only ledgers), 0030 (`set_once`), 0088 (filter budget), 0101 (record history), 0102
(saved views), 0104 (Sampah), 0106 (`on_delete`, what links to a record) · Issue: rangka-os/rangka-os#343 (epic #331)

## Context

- A link field holds one record. A product with several tags, or a staff member serving several outlets, needs a
  hand-made child model today (`item_tag_row` with one `link`), a table on the form for what is one choice, and a
  filter like `tags.exists(r, r.tag == 'kopi')` that no list screen offers.
- `multiselect` holds several values, but only of a fixed option list in the model file: the owner cannot add a tag,
  and the values are not records (no title, no history, no "what uses this tag").
- 0106 made a delete aware of what links a record. A hand-made child row is covered by it; anything new must be too.

## Decision

### 1. The field type

```yaml
fields:
  - {name: tags, type: multilink, to: item_tag, label: {id: Label}, in_list: true, on_delete: set_null}
```

`multilink` takes `to` (required, as for `link`) and the common keys (`label`, `required`, `default`, `compute`,
`depends_on`, `read_only`, `hidden`, `in_list`, `in_filter`, `help`, `read_only_for`, `hidden_for`, `track_changes`).
Both validators check it with the same codes, on a model's fields and on fields an overlay adds:

| Code | When |
| --- | --- |
| `multilink_child` | a multilink on a child model: a table row holds no multilink (its rows are rewritten with every save of the document, so a join keyed on a row name would churn) |
| `multilink_to_child` | `to` is a child model: its rows belong to their document and are not picked on their own |
| `multilink_unique` | `unique: true` on a multilink: it holds a list |
| `multilink_table_clash` | the join table `r_<model>__<field>` (§2) is the table of a model the file can see (a model called `<model>__<field>`) |
| `on_delete_cascade_multilink` | `on_delete: cascade` on a multilink (§5) |
| `set_once_type` | `set_once` on a multilink: its empty value (an empty list) is a value, as for `multiselect` |
| `on_delete_not_link` | now reads "on_delete is for link and multilink fields" |

`schema/0.5/model.json` gets `multilink` in the type enum, `to` required for it, and the `on_delete` description. An
import's `match:` (contract 0012) may name a multilink as it names a link.

### 2. Storage: a join table the migrator makes

- A multilink has no column on the model's table. Its values live in `r_<model>__<field>` (shortened past 63 bytes
  with the same stable hash suffix as every identifier):

  | Column | Type | |
  | --- | --- | --- |
  | `org_id` | text not null | |
  | `parent` | text not null | the record's name |
  | `value` | text not null | the linked record's name |
  | `idx` | integer not null default 0 | the order the names were given in |

  Primary key `(org_id, parent, value)`, index `(org_id, value)`.
- It is a desired table of `store.Tables` like a model table, so everything the migrator does to `r_` tables applies:
  created in a low-risk step together with row-level security (policy `rk_org` on `org_id`, enabled and forced), its
  index in a low-risk step, `rangka migrate --dry-run` shows both, a rollback drops it. A field removed from the
  model leaves the table as a note without `--allow-destructive` and soft-deletes it (`_del_<YYYYMMDD>_…`, dropped 30
  days later) with it, exactly as a removed column. A detached unit's model keeps its join tables with its own
  table (contract 0004 §7).
- A company overlay's `x_` multilink gets a join table too (`r_sales_invoice__x_tags`); its value is never written to
  the `x` column.
- Backups, restores and the ruang coba carry the table like every table with an `org_id` column; nothing to declare.

### 3. The value

- In a record (REST, MCP, flows, hooks, rules, the web app) a multilink is a list of record names, `["TAG-0001",
  "TAG-0007"]`, `[]` when empty. Names are trimmed; blanks and repeats are dropped, the first keeping its place; the
  order is kept.
- A write accepts that list, a list of `{name: …}` objects, or one text of names separated by commas
  (`"TAG-0001, TAG-0007"`). Anything else is `bad_value`.
- A save checks every name as a link's is checked: each target is read `for key share` (0106 §6) and a missing one is
  `link_not_found` on the field. More than 100 names is `multilink_too_many` ("Label: maksimal 100 pilihan").
  `required` means at least one name. A hook's write holds its targets the same way.
- Every read path loads it (one query per multilink field per read: `Get`, `All`, `Page`, flow `find`, hook `find`):
  lists, filters, flows, exports and the history see the same value.
- An update rewrites the list (the rows of the old list go, the new ones are written); a rename of the record
  (a draft getting its final name) moves its rows. When a linked record is renamed (a submitted draft's final name,
  `RenameRecordLinks`), each list holding it follows, once.
- The record history (0101) records the list like any value; Sampah (0104) keeps it in the deleted record and a
  restore writes it back, refusing (`link_gone`) a name that no longer exists, as for a link.

### 4. Filtering: `has` and `has_any`

- Two CEL methods on any list, in the kernel and in the web app's `engine.js` (the shared parity fixture covers both):
  `list.has(x)` is true when the list holds `x`; `list.has_any(xs)` when it holds one of `xs`. A null list, and a
  null `xs`, hold nothing; anything but a list is an evaluation error. `has_any` is charged one evaluation step per
  pair compared (contract 0088), so `big.has_any(big)` stops within the filter budget.
- REST: `GET /api/v1/r/item?filter=tags.has('TAG-0001')`, `?filter=tags.has_any(['TAG-0001','TAG-0007'])`; the same in
  aggregates, exports, `rangka_query`, rules, flow `where:` and saved views. `?q=` also matches the names a multilink
  holds.
- Saved views (0102) get a filter row op `has_any` (a list of 1 to 100 values, only on a multilink field); it compiles
  to `field.has_any([...])`. `contains` is refused on a multilink.
- The membership check reads the record's own list: it reveals nothing about the linked records (their titles stay
  behind the target's read grant, as a link's do).
- To a tree model (0112): `descendant_of(tags, 'X')` and `ancestor_of(tags, 'X')` are true when one of the records the
  list holds is strictly below, or above, `X` (each read as the field's `to` model, the anchor readable by the caller as
  for a link).

### 4a. With the other field and flow contracts

- `required_if` (0111 §5) treats an empty list as missing, as `required` does.
- A single model (0112 §5) may hold a multilink; `settings.<model>.<field>` reads it as a list (`[]` before the first
  save).
- A flow's `delete` step (0117 §2) deletes as by hand: the holder's join rows go, `restrict` refuses, `set_null` takes the
  record out of every list.
- A `changed` flow (0116 §1) may watch a multilink: it fires when the list differs (order included) and reads
  `before.<field>` as the previous list. A message placeholder `{record.tags}` renders the names joined with `, `.

### 5. Deleting a linked record

A multilink is a referrer like a link field (0106 §2): `store.LinkRefs` lists it, and the delete of a record it holds
follows its `on_delete`:

| `on_delete` | The delete of a record the list holds |
| --- | --- |
| `restrict` (default) | is refused (409 `linked`) while a live record holds it, counted as in 0106 §3; the group's filter is `tags.has('TAG-0001')` |
| `set_null` | takes the record out of every list holding it: the join row goes, the holder's `modified_at` moves, it gets one updated version, its pending approvals are voided and its event goes out (0106 §5) |
| `cascade` | refused by the validator (`on_delete_cascade_multilink`); a registry built otherwise restricts |

`GET /api/v1/r/{model}/{name}/links` and `rangka_links` show a multilink as a group (`field: "tags"`, filter
`tags.has('…')`), and the form's Terkait panel opens that filtered list.

### 6. Imports and exports

- An import cell of a multilink is a comma-separated list. Each part is found as a link's cell is (by name, or by the
  field `match:` names), repeats dropped; one part not found fails the row with the link's message (`Label barang "Teh"
  tidak ditemukan`). An empty cell leaves the field out. The import template's note says "pisahkan dengan koma".
- An export writes the names joined with `, `, so an export imports back unchanged.

### 7. Web app

- The form shows a multilink as a multi-select: it loads up to 200 records of the target (the switched-off ones left
  out, as a link picker does), searchable, the picked ones as tags with **Hapus <judul>** buttons. A picked record
  outside those 200 keeps showing. Keyboard and screen reader: the field is a button that opens a listbox of
  `role=option` buttons with a search box.
- Read-only places (the form of a submitted document, peek cards) show the records as tags that open the record when
  the person may read the target model.
- The list shows the column as tags (titles). With `in_list` or `in_filter`, the field is a quick filter like a link:
  one value sends `tags.has('…')`, several send `tags.has_any([...])`, and a saved view keeps it as a `has_any` row.
  On a phone the card shows the first columns only, as for every type.
- The record history writes the names joined with commas.

## Decisions made while building

- **Join table naming `r_<model>__<field>`.** Keeping the `r_` prefix gives the join table everything the migrator
  already does for model tables (introspection, row-level security repair, soft deletes, kept tables, backups,
  rollback) without a second code path. The one cost is a possible clash with a model literally named
  `<model>__<field>`, which the validator refuses (`multilink_table_clash`) among the models the file can see.
- **No separate `tag_name` in the join row.** The join holds names only; titles come from the target as for a link,
  so renaming a tag's title needs no rewrite.
- **`restrict` stays the default.** Every link restricts unless it says otherwise (0106); a multilink follows the same
  rule so a delete behaves the same through every relation. Tags that should simply fall off write
  `on_delete: set_null`.
- **No `cascade`.** Deleting a tag must never delete the products it is on.
- **Not on child models.** A child row's name is regenerated when a client sends rows without names, so a join keyed
  on it would be rewritten with every save; the use cases (tags, outlets) belong to the record.
- **Limit of 100 names per field**, to bound a save's key-share reads and a list row's size. A value past it is
  refused, never cut.
- **The picker loads 200 records**, client-side search over them. Masters with more records are picked through import
  or the API; a server-searching multi-picker is left for later.
- **Export writes names, not titles**, so a file round-trips; a link exports its title because it imports by
  `match:` on whatever field the import names, which a comma-separated list of titles could not do safely.
- **`has` / `has_any` work on every list**, not only multilinks: `multiselect` values and child-row maps benefit too.

## Known limits

- A list filter is evaluated in memory like every other filter (0088); `has` is not translated to SQL yet. The join
  table's `(org_id, value)` index already serves the delete's referrer scan and renames.
- A flow `find` with a `where:` on a multilink reads candidate rows and evaluates the clause on each (no push-down).
- Portal intake forms refuse a multilink (as a link): a visitor cannot pick from the business's records.
- Kanban, group-by and aggregate grouping do not group by a multilink (a record would be in several groups).

## Consequences

- Modules can model tags, outlets served, skills of a staff member or areas of a route with one field, no child
  model, and filter by them in every channel.
- Hand-made child models kept for this stay valid; nothing migrates them automatically.
- The modelling skill recommends `multilink` for a many-to-many relation without data of its own, and a child model
  with a `link` when the relation carries a quantity, a role or a date.

## Tests

- Kernel store (`internal/store/multilink_test.go`, DB): the join table's DDL; migration (create with row-level
  security and index, idempotent second migrate, a note without and a soft delete with `--allow-destructive`);
  values written, read in order without repeats through `Get`, `All`, `Page`, `Scan` and `Find`, rewritten by an update
  and a rename, following a target's rename once, removed with the record; the relation helpers (count, presence,
  clear); row-level security for another org's values.
- Kernel engine (`internal/engine/multilink_test.go`, DB): save with `link_not_found` and `multilink_too_many`; a rule
  reading `has`; list filters `has`, `has_any`, `!has` and `size`, and `q` over the names; update and emptying; delete
  refused through `restrict` with the `has` filter in the blockers and the Terkait group; `set_null` taking a customer
  out of the list; Sampah and restore with the list; saved view rows `has_any`.
- CEL (`internal/cel/has_test.go`, `web/app/test/fixtures/cel-parity.json`): truth table, errors, null lists, the
  step budget of `has_any`; the same cases in `engine.js`.
- Imports (`internal/imports/mapper_test.go`): a comma-separated cell with `match:`, repeats and a name not found.
- Validators: `testdata/broken-apps` (`crm/models/label_doc.rk`, `label_doc__peserta.rk`, `label_baris.rk`) and
  `testdata/broken-site` (`custom/sales_invoice.rk` `x_customers`) give every new code; goldens regenerated,
  `make compare-python` identical.
- Web app: node tests for `hasClause`, `buildFilter` with a multilink, `multilinkNames`, the saved view round trip;
  Playwright `test_multilink_tag_and_filter` (tag an item with two labels in its form, see the tags in the list,
  filter by one label with `has` and by two with `has_any`), at 1280 and 400 px.
