# 0132 Imports that update records, child rows and link values

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `import.json` and both
validators, kernel engine and imports, REST, web app import wizard, docs and the imports skill) · Affects: rangka-apps
(may add `mode: update` or `upsert` imports, `lines.mode`, and `create` or `values` on link columns; nothing changes for
imports that do not), rangka-ai (none: imports have no MCP tool, 0012), rangka-cloud (none) · Builds on: 0005
(permissions), 0010 (row scope), 0012 (imports), 0027 (field visibility), 0101 §5 (`via`), 0107 (workflows), 0111
(field checks, `read_only_if`), 0112 (trees), 0115 (multilink), 0119 (bulk edit: drafts only, `UpdateDraft`) · Issue:
rangka-os/rangka-os#399 (epic #339)

## Context

- Imports only create (0012 "Not in this contract"). A price list change, a corrected opening stock count or a new
  column of supplier codes means opening every record by hand, or importing duplicates.
- A document's child rows (stock count lines, price list lines) arrive as a file of "parent key + row" lines; an import
  can build them only for a new document.
- A link column must name a record that already exists, spelled exactly (`Satuan` "pcs" against the unit "PCS"), so a
  first import of items fails on every new group or unit. The owner then imports groups first, or edits the file.
- The kernel already has one save path for a person's change (`Engine.Update`, 0119 §Context) and a drafts-only
  variant for bulk changes (`UpdateDraft`, 0119 §3). Imports must not add a second one.

## Decision

### 1. `.rk` keys (schema 0.5 `import.json`)

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/import.json
name: item_prices
label: {id: Harga barang}
model: item
mode: upsert              # create (default) | update | upsert
match: sku                # update/upsert: the field that finds the existing record
map:
  sku: SKU
  item_name: Nama
  rate: Harga
  group: {value: Grup, match: group_name, create: true}       # a missing group is created
  unit: {value: Satuan, match: unit_name, values: {pcs: PCS, buah: PCS}}
```

```yaml
name: stock_count_lines
model: stock_count
mode: update
match: code
map:
  code: Kode
lines:
  field: lines
  mode: update            # replace (default) | append | update
  key: item               # lines mode update: the child field that finds an existing row
  map:
    item: {value: SKU, match: sku}
    qty: Qty
```

| Key | Meaning |
| --- | --- |
| `mode` | `create`: every record is new (0012, unchanged). `update`: every record must already exist; a row whose record is not found is an error. `upsert`: an existing record is updated, a missing one created. |
| `match` | `update` and `upsert` only, and required there. `name` or a field of the model of type `data`, `int`, `barcode`, `phone`, `email`, `npwp` or `url`, mapped in `map`. Its value, converted as the field's cell (0012 §2), finds the one record whose field equals it (text compare, as a link's `match`). With `per: outlet` only records of the upload's outlet are searched. |
| `lines.mode` | How file rows meet the existing child rows of an updated record. `replace`: the file's rows become the table. `append`: they are added after the existing rows. `update`: a file row whose `lines.key` value equals an existing row's updates that row's mapped fields; the others are appended; existing rows not in the file stay. A created record (create, or upsert of a missing record) always gets exactly the file's rows. |
| `lines.key` | `lines.mode: update` only, and required there: a child field mapped in `lines.map`. A link compares by the record name the cell resolves to. |
| `create` (on a link or multilink column) | `true`: a value no record matches creates one, with `match` set to the cell's value, in the same transaction and through the same create as a form's (the target's `create` grant, rules and required fields). Needs `match`. Equal values create one record. |
| `values` (on any column in object form) | A fixed map from cell text to the value used instead, applied to the trimmed cell before conversion or lookup (each name of a multilink cell on its own). Keys compare without case. |

Grouping: with `mode: update` or `upsert`, `lines` and no `group`, rows are grouped by the `match` column, so a file of
"parent key + row" lines updates each parent once. In those modes a row whose child cells are all empty adds no line,
and a record none of whose rows has child cells leaves its lines as they are (in every `lines.mode`). Two records of one file that find the same existing record, or
carry the same `match` value, are an error on the later row ("Baris ganda: sama dengan baris 4").

### 2. Updates go through the save path

Each update is the record's `UpdateDraft` (0119 §3) inside the import's transaction, with the import as the caller:

- the model's `write` grant with its `if:` before and after the change, row scope (0010), hidden fields kept (0027),
  `read_only` and `read_only_for` dropped, `set_once`, the workflow field lock and the state's `editable` and
  `editable_by` (0107 §2, §4), a field's checks, `required_if` and `read_only_if` (0111 §5, §6), tree checks (0112 §2:
  `tree_cycle`, `tree_parent_not_group`), multilink rules (0115: the cell replaces the whole list, at most 100 names),
  save rules, automations, record flows, history (`via` `import`, 0101 §5) and webhooks, once per changed record;
- **drafts only**: a submittable record that is no longer a draft is refused for that row (`not_draft`, "Data ini sudah
  bukan draf"), as a bulk edit. Corrections of submitted documents stay cancel and amend;
- **an empty cell leaves the field as it is**. A file cannot clear a field; the form does that.
- A row's refusal (validation, `not_draft`, `state_locked`, `immutable`, `permission_denied`, `not_found`) is a row
  error in the preview, with the save's own message, on the row and the column the issue names (0012 §3 rules, line
  issues on their source row). It is never a 4xx for the whole upload.

The import's own permission is unchanged: `import` on the model (0012 §3). `GET /meta` lists an import when the caller
has `import` plus `create` (mode `create`), `write` (`update`) or both (`upsert`).

### 3. Preview: what changes, row by row

`POST /imports/{import}` maps every row, finds each record, and dry-runs every write, link target creates included, in
one transaction that is rolled back (0012 §3), so a preview changes nothing: no record, no created link target, no
history version, no event or job. Before and after are the caller's view (`Engine.Get` and the save's answer, redacted
as a read, 0027), so a preview shows nothing the caller could not read.

The entry gains (beside 0012's keys):

```json
{"mode": "upsert", "created": 1, "updated": 2, "unchanged": 5,
 "changes": [
   {"row": 2, "rows": [2], "action": "update", "name": "BRG-0001", "match": "TH-ORI-10",
    "fields": [{"field": "rate", "from": 20000, "to": 25000}]},
   {"row": 3, "rows": [3], "action": "create", "match": "TH-BARU",
    "fields": [{"field": "item_name", "from": null, "to": "Tahu Baru"}, {"field": "rate", "from": null, "to": 9000}]},
   {"row": 4, "rows": [4, 5], "action": "update", "name": "HS-0001", "match": "OPN-1",
    "fields": [],
    "lines": [{"index": 2, "row": 5, "action": "changed", "fields": [{"field": "qty", "from": 4, "to": 6}]},
              {"index": 3, "row": 4, "action": "added", "fields": [{"field": "item", "from": null, "to": "BRG-0003"}]}],
    "lines_count": {"added": 1, "changed": 1, "removed": 0}}],
 "creates": [{"field": "group", "model": "item_group", "match": "group_name", "value": "Minuman", "rows": [3]}],
 "unresolved": [{"field": "unit", "column": "Satuan", "model": "uom", "match": "unit_name", "value": "lusin", "rows": [7, 9]}]}
```

- `mode`: the import's mode. `created`, `updated`, `unchanged`: records the commit would create, change, or leave alone
  (an update whose dry run changes no field). Counted over every record without a row error.
- `changes`: one entry per record, in file order, at most 200 (the counts cover all). `action` is `create`, `update`
  or `unchanged`; `name` is the record found (updates); `match` the value that found it. `fields` lists, in the model's
  field order, every field whose value differs between before and after the dry run, computed fields included
  (a total that follows), each `{field, from, to}` with values as the record API answers them (links as names, money
  as integer rupiah). A create lists its non-empty fields with `from: null`. Table fields are not in `fields`:
  `lines` lists child rows that were `added`, `changed` (with their fields) or `removed`, at most 50 per record
  (`lines_count` counts all). Rows are paired by position for `lines.mode: replace` and by the stored row otherwise.
  `index` is the row's 1-based position after the change (before it, for a removed row); `row` the sheet row it came
  from, 0 for a row kept from the record.
- `creates`: the link targets the commit would create (`create: true`), one per distinct value.
- `unresolved`: link values no record matched where the column does not create (§4); each is also a row error.
- `preview` keeps 0012's shape for created records; for updates it holds the patch sent.
- Rows whose record has a mapping error are left out of the dry run; the others still get their changes.

### 4. Link values: create missing or map

- `create: true` (§1) creates missing targets automatically; a target's own refusal (a required field the file does not
  give) is a row error on the first row that names the value: `Gagal membuat Grup barang "Minuman": Kode wajib diisi`.
  Records that use that value are not tried.
- Otherwise a value no record matches is a row error as before (`Satuan "lusin" tidak ditemukan`) and is listed in
  `unresolved`. The person maps it in the wizard to an existing record, and the wizard uploads the file again with the
  form value `values`:

  ```json
  {"unit": {"lusin": "UOM-0004"}, "lines.item": {"TH-LAMA": "BRG-0007"}}
  ```

  Keys are a link or multilink field of `map`, or `<lines field>.<field>` of `lines.map`; inner keys are the value as
  `unresolved` reports it; values are record names, checked as a link cell without `match` is (the record must exist
  in the org: `Satuan "UOM-0099" tidak ditemukan`). A chosen record wins over the lookup. At most 64 KB and 500 values
  in all; an unknown key, a wrong shape or a bad JSON is 400 `bad_values` ("Pemetaan nilai tidak valid"). The entry
  keeps the mapping it was previewed with (`values`), so a commit applies exactly what was shown.
- `values:` in the `.rk` (§1) is the import author's fixed version of the same map.

### 5. Commit

`POST /imports/{import}/{id}/commit` (people only, 0012 §3) runs, in one transaction: the link target creates, then
every `create` and `update` of the plan (`unchanged` records are not written), with 0012's duplicate rules (the file
hash in every mode, the row keys when `key` is set). Any row refused rolls everything back and answers 422
`import_errors` with the rows (0012).

- **Stale preview.** Each update carries a fingerprint of the stored record as previewed (SHA-256 of its fields and
  child rows; `modified_at` alone has whole seconds). A record saved since is refused under its row lock and the commit
  answers 409 `import_stale` ("Sebagian data berubah sejak pratinjau, unggah ulang file"); nothing is written. The
  person re-uploads and sees the new diff.
- `records` lists every record created or updated, in plan order (link targets not included); `created`, `updated` and
  `unchanged` are those of the preview.
- The same file committed twice is refused in every mode (0012 §4): a second identical upload would change nothing.

### 6. Storage

```sql
alter table rk_imports add column if not exists review jsonb not null default '{}';   -- §3: mode, counts, changes, creates, unresolved, values
alter table rk_imports add column if not exists targets jsonb not null default '[]';  -- §4: link targets to create at commit
```

Each planned record (`rk_imports.plan`) gains `name` (the record to update, empty for a create), `stamp` (the record's
fingerprint, §5), `action` and `line_rows` (the sheet row of each line of the patch, 0 for a kept row). Entries from
before this contract have `review = {}` and read as `mode: create`. Row-level security, archives and the 7-day purge of
previewed entries are 0012's.

### 7. Validator (Go and Python, identical reports)

| Code | When |
| --- | --- |
| `import_match` | `mode: update` or `upsert` without `match`; `match` with `mode: create`; `match` of a type that cannot identify a record; `match` not in `map`; with `lines` and no `group`, `match` mapped by a formula (rows cannot be grouped by it) |
| `unknown_field` | `match` is not a field of the model (or `name`); `lines.key` is not a field of the child model |
| `import_lines_mode` | `lines.mode` `append` or `update` with `mode: create`; `lines.mode: update` without `lines.key`; `lines.key` with another `lines.mode`; `lines.key` not in `lines.map` |
| `import_link_create` | `create: true` on a column whose field is not a `link` or `multilink`, or without `match` |

Schema: `mode` enum, `match` and `lines.key` names, `lines.mode` enum, `create` boolean and `values` (an object of
strings) on the object form of a column.

### 8. Web app (Pengaturan › Impor data, `#/import/<name>`)

- Step 1 says what the import does, after the usual line: `Data dicocokkan lewat kolom "<kolom>": yang sudah ada
  diubah, yang belum ada dibuat.` (upsert) or `Hanya mengubah <data> yang sudah ada, dicari lewat kolom "<kolom>".`
  (update), then "Sel yang kosong tidak mengubah isi." (`GET /meta` gives `mode` and `match_column`).
- Step 2 (Periksa), when the import is `update` or `upsert`: a summary "<n> baru · <n> diubah · <n> tidak berubah"
  (parts that are 0 left out) in a `role=status` region, and in this order:
  - **Nilai yang belum dikenali**: one link picker per `unresolved` value (the form's `FieldEditor`, labelled
    `<kolom> "<nilai>" (baris 4, 7)`) and **Periksa ulang**, which uploads the same file again with `values`. The
    picks are kept for later checks until the person picks another file;
  - **Akan dibuat**: the link targets from `creates` ("Grup barang: Minuman (baris 3)");
  - **Perubahan**: a list, one card per record (so it stacks at any width): "Baris 2" and the match value with the
    record's name ("Baru" for a create), then one line per changed field, "<label>: <dari> → <ke>" formatted as the
    preview cells (rupiah, dates, Ya/Tidak, "(kosong)"), and per child row "Baris 3 ditambah (Barang: …)",
    "Baris 2: Qty 4 → 6", "Baris 4 dihapus", then "…dan <n> perubahan baris lain" past 50. A checkbox "Tampilkan yang
    tidak berubah" (off) shows unchanged records too. Past 200 records: "Hanya 200 data pertama yang ditampilkan."
  - Impor stays disabled while there are errors or when nothing would change ("Tidak ada data yang berubah.").
  The 0012 preview table stays for create imports only.
- Step 3: "<n> data dibuat · <m> data diubah"; a 409 `import_stale` says the data changed since the preview.
- At 400 px nothing scrolls sideways; every picker and the checkbox have a label.

## Decisions made for this contract

1. **`mode` and `match` on the import, not chosen at upload.** Whether a file may change existing records is the import
   author's decision, like `key`; the person cannot turn a create import into an update.
2. **`match` is a new key, not `key`.** `key` (0012 §4) is a hash of row columns for re-upload detection and may span
   several columns of a line; `match` names one field of the record. A composite match can come later.
3. **Drafts only, like a bulk edit (0119 decision 3).** An import is a bulk change; submitted documents are corrected by
   cancel and amend, one at a time. A workflow state's `editable` fields of a submitted record are not reachable from
   an import either.
4. **Empty cells leave the value.** A sparse file (only the price column filled for some rows) is the common case;
   clearing many fields by accident is worse than not being able to clear them.
5. **The diff comes from the dry run, not from comparing the file with the record.** It then includes computed fields,
   defaults and what rules or flows change, and it is exactly what the commit writes.
6. **Unchanged records are not written** at commit, so automations, history and webhooks do not fire for them.
7. **A stale preview refuses the whole commit (`import_stale`)** rather than overwriting a change someone made after
   the preview: the diff the person approved must be the diff applied.
8. **Child rows: three explicit modes**, `replace` as the default because a file of a document's lines usually is the
   whole document; `update` with a key for corrections of single lines (opening stock counts per item).
9. **Value mapping in two places**: fixed `values:` in the `.rk` for spellings an app knows, and a per-upload mapping
   in the wizard for the owner's own data. The wizard does not create targets for links whose import does not allow
   it: whether a file may add groups or units is the author's decision (`create`).
10. **Created link targets need `match`**, because the new record is given the value in that field. Targets named by
    their `name` would need naming control an import does not have.
11. **The file hash check stays for every mode.** An identical file applied again changes nothing; refusing it keeps
    one rule for all imports.
12. **No MCP tool** (as 0012): commits are made by people.

### Beside waves 1-5

- **Access log (0123).** The review of an update or upsert import on a sensitive model shows the stored values of the
  records it changes: its preview and `GET /imports/{import}/{id}` write `access.list` on the model with `what:
  import`, `import`, `entry` and `rows` (records read), collapsed like other list reads; a create import reads no
  stored record and writes none. When the entry cannot be written the answer is refused (500 `audit_failed`).
- **Rename and merge (0124).** A record renamed, merged away or deleted since the preview is `409 import_stale` at
  commit, like one saved since: the stamp's record is gone.
- **Personal data (0128).** An erasure replaces the subject's values in the entry's `review`, `plan` and `targets` as in
  its preview, errors and records.
- **Language (0125).** The wizard's words go through `T()` with English in `i18n/en.js` (`tools/i18n_report.py
  --strict`: 0 missing); the kernel's row errors stay Indonesian like other server messages.

## Not in this contract

- Deleting records or child rows missing from a file (except what `lines.mode: replace` implies), clearing a field from
  a cell, matching on several fields, updating submitted documents, an undo of an import (each record's history keeps
  its previous values), mapping a value to "create" in the wizard for imports without `create`.

## Consequences

- A price list, a supplier code column or opening stock corrections are one upload with a reviewed diff.
- Every update is a normal save, so nothing an app relies on (rules, flows, workflows, history) is bypassed.
- Two `rk_imports` columns; no new table or job kind.

## Tests

- Validators: `testdata/broken-apps/sales/imports/bad_update*.rk` (every `import_match`, `import_lines_mode` and
  `import_link_create` case, `unknown_field` for `match` and `lines.key`); golden `broken-apps.expected.txt`;
  `make compare-python` identical.
- Imports unit (`internal/imports/update_map_test.go`): grouping by `match`, `values`, a chosen mapping, `create`
  targets and their placeholders, `unresolved`, duplicate match values, line rows.
- Imports DB (`internal/imports/update_test.go`): an update preview lists from/to per row and unchanged records and
  writes nothing (records, link targets, history); commit applies, skips unchanged and lists the records; upsert
  creates missing records and link targets; unresolved values mapped through `values`; lines `replace`, `append` and
  `update` with their line diffs; row errors from a field check (0111), `read_only_if`, a workflow state lock (0107),
  `not_draft`, a tree cycle (0112) and a multilink replaced (0115); row scope; a stale preview answers
  `import_stale` and writes nothing.
- REST (`internal/server/import_update_test.go`, DB): `values` form value, `bad_values`, `/meta` listing by mode.
- Web: node tests (`test/import.test.js`) for the change summary, the change text of fields and lines, the unresolved
  mapping body; Playwright (`test_app.py`) an upsert preview with its changes, a mapped unresolved value and the commit,
  at 1280 and 400 px.
