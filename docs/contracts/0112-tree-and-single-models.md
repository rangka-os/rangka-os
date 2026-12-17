# 0112 Tree models (hierarchies) and single (settings) models

Status: implemented in rangka-os (9 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both validators,
kernel store and engine, CEL, REST, MCP, web app list and form) · Affects: rangka-apps (models may add `tree:` or
`single: true`; the existing `*_setting` one-row models move to `single: true` in a follow-up issue there; nothing breaks
without it), rangka-ai (Zafdoz may filter subtrees and read settings over MCP) · Builds on: 0010 (row scope, row-level
security, the CEL globals), 0018 (aggregates), 0027 (field visibility), 0058 §10 (devices compute offline), 0101 (the
record uid `_rid`), 0104 (Sampah), 0106 (link `on_delete`) · Issues: rangka-os/rangka-os#341 (trees), #342 (single
models), epic #331

## Context

- **Hierarchies are flat lists.** Charts of accounts, item categories, locations and org units are trees. Today a model
  adds its own `parent` link and nothing more: no query reaches a whole subtree, nothing stops a record becoming its own
  grandparent, totals cannot roll up, and the web app shows a flat list.
- **Settings re-invent "only one row".** Per-app settings live in `config.rk` (which a person cannot edit in the app)
  or in one-row models (`fixed_asset_setting`, `appointment_setting`, `summary_setting`), each with its own guard
  against a second row, a list screen with one row in it, and no way for a rule to read the value without a hook.

## Decision

### 1. The `tree:` key

```yaml
name: account
tree: {parent: parent_account, leaf_field: is_group}
fields:
  - {name: account_name, type: data, required: true}
  - {name: parent_account, type: link, to: account}
  - {name: is_group, type: check}
```

| Key | Meaning |
|---|---|
| `parent` | A link field of this model to this same model. Empty means a root. |
| `leaf_field` | Optional. A `check` field that is true on a **group**: a node that may have children and takes no postings. Rows where it is false or empty are **leaves**. Without it every node may have children and take postings. |

**Validator (Go and Python alike, `make compare-python` identical)**

- `tree_parent`: `parent` is not a field, or not a link field to this model.
- `tree_leaf_field`: `leaf_field` is not a `check` field of this model.
- `tree_child`: a child model (`is_child: true`) has no `tree:`.
- `tree_allow_group`: `allow_group` (§3) on a field that is not a link to a tree model with a `leaf_field`.

### 2. Materialised path and loops

- Each tree model's table gets the kernel column `_tree_path` (text, never in API output): the record uids (`_rid`, 0101)
  from the root down to the record, each followed by `/`. It has an index on `(org_id, _tree_path text_pattern_ops)`, so
  a subtree is one prefix match. Record uids never change, so a rename never touches a path.
- The parent link is the truth and the path is derived. The store recomputes it on every insert (a restore from Sampah
  included, which also repaths records already below the restored one) and on every update that changes the parent:
  one recursive statement walks the subtree from the parent links. A parent that does not exist (yet) makes the record
  a root until that parent is written.
- **Loops.** A save whose parent is the record itself, or a record below it, is `422 tree_cycle` on the parent field.
  The check walks up the parent links (not the path), so it holds even for rows written behind the kernel's back.
- **Depth.** A tree is at most 64 levels deep (`422 tree_depth`), which also bounds every walk.
- **Concurrency.** Every write to a tree model takes the tree's advisory lock for its organisation
  (`rk_tree|<org>|<model>`) before any row lock, so two concurrent re-parents cannot close a loop between them and the
  lock order is always tree, then row.
- **Migration.** `rangka migrate` recomputes every path of every tree model in every organisation after its DDL, so a
  model that just became a tree, or whose `parent` field changed, gets correct paths. Rows in a loop keep no path.
  Removing `tree:` keeps the column and its data (the usual "no longer in the model" note), as for any field.

### 3. Groups and postings (`leaf_field`)

With a `leaf_field`, the engine checks on every save (REST, form, import, MCP, flows, hooks):

| Code | When |
|---|---|
| `422 tree_parent_not_group` | The parent of a tree record is a leaf. |
| `422 tree_group_posting` | A link field of any other model (or a link of the tree model other than its parent) points at a group. A link field with `allow_group: true` may point at groups (a report filter, a budget per account group). |
| `422 tree_group_has_children` | A group with children is turned into a leaf. |
| `422 tree_leaf_has_postings` | A leaf that a link (other than `allow_group` fields and the tree's own parent) points at is turned into a group. |

### 4. Subtree queries

- **REST and MCP.** `GET /api/v1/r/{model}`, `GET /api/v1/aggregate/{model}`, `GET /api/v1/export/r/{model}` and
  `rangka_query` take `descendants_of=<name>` or `ancestors_of=<name>` on a tree model: only the records strictly below,
  or strictly above, that record. One at a time (`400` otherwise); on a model without `tree:` it is `400 not_a_tree`.
  The anchor must be a record the caller could read with `GET /r/{model}/{name}`; otherwise nothing matches, so the
  filter cannot tell a hidden record from a missing one. Row scope and the read grant apply to every row as always.
- **CEL.** `descendant_of(x, root)` and `ancestor_of(x, node)`, strict (a record is neither its own descendant nor its
  own ancestor). `x` is a link field to a tree model, or a record name on the tree model itself
  (`descendant_of(name, 'ACC-1000')`), or a multilink to a tree model (0115: one of its records is a relative). In a list filter the anchor must be readable by the caller (as above). The set of
  relatives is loaded once per anchor per request. Inclusive is `kategori == 'X' || descendant_of(kategori, 'X')`.
- **Roll-up totals.** `GET /api/v1/aggregate/{model}?group=<field>&rollup=1` where `<field>` is a link to a tree model,
  or `name` on a tree model itself: each group sums the rows of its record and of every record below it. Groups carry
  `parent` (the key of the parent group) and `depth`, parents come before children, siblings by label, and the rows
  with an empty group field make the last group (key `null`). Only tree records the caller may read are groups; a row
  under a record the caller cannot read counts toward its nearest readable ancestor. At most 1,000 groups
  (`truncated: true` past it); there is no `other` group in a roll-up.

### 5. The `single: true` key

```yaml
name: shop_setting
single: true
fields:
  - {name: credit_limit, type: currency, default: "0"}
```

- One record per organisation, **named after the model** (`shop_setting`). A unique index on `org_id` holds it in the
  database too; a second insert under any name is refused (`409 single_exists`).
- `GET /api/v1/r/<model>` answers the record itself (not a list). Before the first save it answers the record as a save
  would start it, with its defaults and `_unsaved: true`. The read grant applies either way.
- `PUT /api/v1/r/<model>` saves it: the first save creates it (`201`, the create grant), later ones update it (`200`,
  the write grant). `POST /api/v1/r/<model>` works for the first record and is `409 single_exists` after.
  `GET`/`PATCH`/`DELETE /api/v1/r/<model>/<model>` work as for any record. Integration keys treat `PUT` as a write.
- MCP `rangka_get_record` with `name` = the model name answers the defaults before the first save.
- **Validator** `single_conflict`: a single model has no `is_child`, `is_submittable`, `append_only`, `tree`, `workflow`,
  `naming` or `naming_on`.

### 6. `settings.<model>.<field>` in CEL

- `settings` is a global of every expression (rules, grants' `if:`, computes, defaults, flows, list filters,
  dashboards): `settings.<model>` is the organisation's record of that single model, loaded when read; a record not
  saved yet reads as its defaults. A field named `settings` wins over the global, as for the other globals.
- In a list filter (the caller's expression) a saved record the caller cannot read reads as a missing record, as any
  link does.
- **In a flow** (fixed 16 Dec 2026: the validator accepted `settings` in flow expressions but the flow runtime did not
  provide it, so a step failed with "undeclared reference to 'settings'"): every flow expression (`if:`, `set:`,
  `where:`, `with:`, ...) reads `settings.<model>` as above, for the run's organisation, in the run's transaction.
- **In a dashboard widget's `if:` and a work screen's `if:` and `set:`** (contract 0163 §1, 17 Dec 2026: the same gap;
  the widget and the screen were always hidden): the viewer's organisation's record, checked by both validators.
- **Validator:** `unknown_settings` when `settings.<model>` names no visible single model; `unknown_field` when the
  field is not one of its fields.
- **Devices.** A paired device computes `naming_on: device` models (and the rows of their tables) offline with engine.js
  (0058 §10), which has no database: `device_server_only` refuses `settings` and the tree functions in the `default`
  and `compute` of those models. Rules and flows of the same models may use them; they run on the server.

### 7. Web app

- **Tree view (Pohon).** A tree model offers the view "Pohon" and opens with it. It loads up to 1,000 records (a note
  says when there are more; search and filters narrow it) and shows them as an ARIA tree (`role=tree`, `treeitem` with
  `aria-level`, `aria-setsize`, `aria-posinset`, `aria-expanded`), roots unfolded. Keyboard: up and down move, right
  unfolds or steps in, left folds or steps out, Home and End, Enter opens the record.
  - **Tambah anak** on a group (every node without a `leaf_field`) opens a new form with the parent filled in.
  - **Drag** a node onto a group to move it there, or onto the zone under the tree to make it a root. **Pindahkan**
    does the same with a list of the allowed parents (not the node, nothing below it, groups only) for keyboard and
    touch. A move is an ordinary `PATCH` of the parent field; a refusal shows the kernel's message.
  - A record whose parent is filtered out or hidden from the caller shows as a root.
- **Kelompok view rolls up.** Grouping a list by a link to a tree model asks the aggregate with `rollup=1`: groups show
  indented under their parent, with the subtree's totals, and opening one lists the rows of its whole subtree.
- **Settings form.** A single model's menu entry and any `#/r/<model>` link open straight to its form (no list), titled
  with the model's label, showing the defaults before the first save; "Simpan" sends `PUT`. Files, comments, links,
  print and history appear once it is saved.

## Decisions made while implementing

1. **The path is made of record uids, not names.** Names can change (a rename on submit, a restore under a new name);
   `_rid` never does and has no separator or `LIKE` wildcard in it.
2. **The path is kept by the store, not by database triggers.** Every write path (engine, seed, restore, cascades)
   already goes through `store.Insert` and `store.Update`, and migrations diff tables and indexes only.
3. **`leaf_field` keeps the issue's name, but names the group marker.** The field is true on a group (`is_group`), as
   charts of accounts usually have it; leaves are the rows where it is false.
4. **Strict relatives everywhere.** `descendants_of`, `ancestors_of`, `descendant_of()` and `ancestor_of()` leave the
   anchor out; the roll-up is the only inclusive one (a group includes its own record's rows).
5. **Roll-up groups are only readable tree records**, so a roll-up never reveals the name or place of a record the
   caller cannot read; their rows (which the caller can read) still count, toward the nearest readable ancestor.
6. **Turning a used leaf into a group is refused** (`tree_leaf_has_postings`) rather than leaving postings that fail
   on their next save.
7. **`GET /r/<model>` of a single model answers the record, not a one-row list**, as the issue specifies; the defaults
   come with `_unsaved: true` instead of a `404`, so a form and a rule both see the same values before the first save.
8. **The single record's name is the model name**, which makes `settings.<model>` a plain link and lets the primary
   key and the `org_id` unique index both hold the "one row" rule.
9. **Settings and tree functions are refused only where a device computes offline.** Shipping single records to
   devices is left for when a device-computed model needs it.
10. **The roll-up cap is 1,000 groups and the tree view's 1,000 records**, against the aggregate's 50: a chart of
    accounts has hundreds of nodes.

## What stays out

- Ordering siblings by hand (a `position` field), moving a whole subtree to another organisation, and a tree picker in
  link fields (the link search lists every record; groups are refused on save).
- Dashboard widgets that roll up a tree (they can filter with `descendant_of()`).
- Migrating rangka-apps' `*_setting` models to `single: true` (follow-up issue in rangka-apps, #342 scope 3).
- Settings on paired devices (§6).
- Shared saved views whose filter reads `settings` or calls `descendant_of()` / `ancestor_of()`: such a filter is not
  traceable under 0102 §4.4, so it stays personal (a person's own view may use it).

## Consequences

- rangka-apps can declare charts of accounts, item categories, locations and org units as trees and drop hand-made
  loop checks; settings become `single: true` models a rule reads directly.
- Every write to a tree model is serialised per organisation by the tree lock. Trees are master data with few writes;
  a busy one would queue its writers.
- `GET /api/v1/r/<model>` answers an object for single models; clients that list every model generically must check
  `single` in `/api/v1/meta` first.

## Tests

- Validators: `testdata/tree-single` (valid) and `testdata/broken-tree-single` (every new code) in `make compare-python`
  and the `meta` golden test.
- Engine (Postgres): paths, `descendants_of`/`ancestors_of`, `descendant_of()`/`ancestor_of()` in filters and
  `Holds`; loop and depth refusals; re-parenting a subtree; delete to Sampah and restore; group and posting rules;
  subtree queries under row-level security (a plain role) and row scope; the roll-up of a three-level category tree's
  stock value, for the owner and an outlet member; the migration's repath; the single model's defaults, first and later
  saves, the refused second insert (engine and database), another organisation's own record, a rule and a list filter
  reading `settings`, and grants.
- REST (`internal/server`): the same over HTTP, `PUT`, `409 single_exists`, `400 not_a_tree`, the roll-up's
  `parent`/`depth`; integration keys treat `PUT /r/<model>` as a write.
- Web: node tests for the tree helpers, the Pohon view's availability and default, the roll-up group filter and
  `api.single`/`putSingle`; Playwright: `test_tree_category_rollup` (build a three-level tree with Tambah anak, drag
  and Pindahkan, roll up stock value in Kelompok) and `test_settings_single` (the settings page saves and a rule reads
  it).
