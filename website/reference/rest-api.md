# REST API

JSON over HTTP at `/api/v1`. Authenticate with the `rk_session` cookie (from `/auth/login`) or
`Authorization: Bearer rk_…` (an API token) or an OIDC access token.

## OpenAPI document and docs page

`GET /api/v1/openapi.json` is an OpenAPI 3.1 document of the data API, generated from the installed models, actions and
flows for the caller ([contract 0133](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0133-openapi-from-models.md)):
only the models it may read or write, only the fields it may see (hidden fields are left out, read-only ones marked
`readOnly`, a field masked for the caller is a string) and only the operations its role, and an integration key's scopes, allow. Two callers can get two
documents, so it is never cached (`Cache-Control: private, no-store`).

| Part | What it holds |
| --- | --- |
| Paths | List, get, create, update and delete of each model (`GET` and `PUT` on a single model's path); `submit`, `cancel`, submit of several drafts, `amend`, `rename`, a workflow's `transition` and `transitions`, each action; `/aggregate/{model}`; `/flows/{flow}/run` for each flow the caller may start (not for an integration key) |
| Schemas | `<model>` (as read), `<model>Input` (create, or a single model's `PUT`), `<model>Update` (`PATCH`, with `_if`); `Error`, `ValidationError`, `Held`, `Queued`, `Approval`, `AggResult`, `FlowResult`, `SubmitManyResult`, `AvailableTransition` |
| Field types | Every type mapped: a `money` field is a decimal text and its `_idr` twin an integer (whole rupiah, or whole minor units of the organisation's base currency, contract 0159); a `password` reads as `""` and is written `writeOnly`; a `multilink` is a list of at most 100 names; a `heading` is never a property; a field's `pattern`, `min_length`, `max_length`, `min` and `max` become JSON Schema keywords |
| Security | `bearerAuth` (an `rk_` token, an integration key or an OIDC access token) or `sessionCookie` (`rk_session`) |
| Responses | 400, 401, 403, 404, 409, 422 and 429 (with `Retry-After`) as each operation can answer them; 202 for a verb held for approval or a queued action |

`GET /api/v1/docs` shows the same document as a page (sign-in, operations by model with their parameters, bodies and
answers, every schema) with a link to download `openapi.json`. An integration key reads the document but not the page.

```bash
curl -s -H "Authorization: Bearer rk_…" https://<kernel>/api/v1/openapi.json -o openapi.json
```

## Records

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/meta` | Apps, models (with `app`, merged overlays and `can`), dashboards, flows, roles, `screens` and `work` (the work screens the caller may open, in order, `home` marking theirs; contract 0030), connectors, theme tokens (light + dark), layout, `site` (config, features, redacted system), `installed`, `user`, `today`, `currency` (the caller's organisation's base currency: `{code, minor_units, rupiah}`; currency fields and twins are whole minor units of it, contract 0159). A model the caller may read carries `scripts`: what its form runs (form events and `runs: [form, server]` checks: `{name, label, on, runs, fields, button, code, version, limits: {cpu_ms, memory_mb, calls, rows}}`, without scripts the owner switched off), and `scripts_env` is what `rk.user`, `rk.org` and `rk.tz` answer in the form (contract 0108) |
| GET | `/r/{model}` | `?filter=<CEL>&sort=-field&limit=50&offset=0&q=text&view=<id>&assigned_to=me` → `{data, total}`; `view` applies a [saved view](#saved-views); `assigned_to=me` keeps the records with an open [assignment](#assignments-and-tugas-saya) of yours (any other value is 400). On a [tree model](#trees-and-settings), `descendants_of=<name>` or `ancestors_of=<name>` keeps the records below or above one record (both combine with `assigned_to=me`). `tag=<label>` keeps the records carrying that [tag](#follow-tags-and-share) (`tag=a,b`: both), and `tags=1` adds `tags: {name: [label]}` for the page's rows. A single (settings) model answers its one record instead of a list. A `multilink` filters with `tags.has('kopi')` or `tags.has_any(['kopi', 'promo'])` and is written as a list of names (contract 0115) |
| GET | `/aggregate/{model}` | `?filter=<CEL>&q=text&view=<id>&assigned_to=me&tag=<label>&group=<field>&fn=count,sum:<field>&rollup=1` → `{count, values, groups, other?}` over the same rows as the list, no paging ([below](#list-aggregates)); `rollup=1` rolls the groups up a tree |
| POST | `/r/{model}` | Create → 201. Defaults and computed fields applied, save rules run |
| PUT | `/r/{model}` | A single (settings) model's record: created on the first save (201), updated after (200) ([below](#trees-and-settings)) |
| GET · PATCH · DELETE | `/r/{model}/{name}` | PATCH merges. Submitted documents return 409 |
| POST | `/r/{model}/{name}/submit` · `cancel` · `amend` | Document lifecycle; `submit` takes `{"force": true}` to accept warnings; `amend` → 201. 202 `{approval, approvals, record}` when the verb waits for [approval](#approvals) |
| POST | `/r/{model}/{name}/rename` | `{name, merge?}` on a model with `allow_rename`: the record under its new name, every link, comment, assignment and attachment following ([Renaming and merging](/concepts/relations#renaming-and-merging-a-record)). With `merge: true` the record is merged into the existing record `name` and deleted into Sampah → 200 with that record; 202 when the merge rewrites submitted documents and waits for the owner. 409 `rename_not_allowed`, `name_taken`, `merge_submittable`; 422 for a bad name |
| POST | `/r/{model}/{name}/actions/{action}` | Runs the hook; 202 `{job_id}` when the action has `queue:`, 202 as above when it waits for approval. A flow action ([contract 0139](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0139-action-calls.md)) answers `{record, flow, message}`, 202 with `waiting_call` while a call it waits on has not answered, 502 `call_failed` when that call failed without `on_fail`, 422 `flow_failed` when the rest of the run failed |
| GET | `/r/{model}/{name}/print` | `?format=<print>&as=html\|pdf`: the record as a document ([Print formats](/guide/print-formats)); 501 `pdf_unavailable` without Chromium |
| GET | `/r/{model}/{name}/links` | What [links to the record](#links-and-on_delete): per linking model and field, how many records the caller can see → `{data: [{model, model_label, field, field_label, count, more, on_delete, filter}]}` |
| GET | `/r/{model}/{name}/versions` | The record's [change history](#record-history), newest first: `?limit=` (1–100, default 50) and `?before=<next>` → `{data, next}` |
| GET | `/dashboards/{name}?period=30` | Every widget computed; `X-Cache: hit\|miss` when cached. With `from`, `to` (inclusive dates, both) and `outlet` when the dashboard lists `filters` (contract 0122): the answer adds `from`, `to`, `outlet`, `outlet_label`, and per widget `drill` (the list filter of what it counted), `ignores`, a chart's `series` and per point `drill` and `parts`; a filter it does not list is 400 |
| POST | `/compute/{model}` | The record as the model would save it (defaults, computes, child totals), without saving or numbering ([contract 0034](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0034-counter-compute-and-summary.md)) |
| GET | `/export/r/{model}` | `?filter=&q=&sort=&view=&assigned_to=me&tag=&columns=a,b&sep=semicolon`: the list as CSV (UTF-8 with BOM, plain numbers, select labels, Ya/Tidak); `format=xlsx` a workbook; `format=html` or `pdf` the list printed on A4 with the letterhead, the filters worded, the header row on every page and a totals line (at most 10,000 printed rows; 501 `pdf_unavailable` without Chromium, [contract 0148](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0148-print-formats-for-lists-and-reports.md)). Needs the model's `export` permission on top of read ([contract 0024](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0024-list-and-dashboard-export.md)) |
| GET | `/export/dashboards/{name}` | `?period=`: every widget the caller may export, one CSV block per widget |
| GET | `/pivot/{model}` | `?rows=a,b:month&cols=c&values=count,sum:<field>&filter=&q=&view=` → a [pivot](#pivots-and-reports) of the rows the list matches |
| GET | `/reports` · `/reports/{name}` | The [reports](#pivots-and-reports) the caller may open; one run, `?p.<param>=<value>` for a query report |
| GET | `/export/pivot/{model}` · `/export/reports/{name}` | The same as a file: `format=csv` (default), `xlsx`, `html` or `pdf` (the printed sheet of contract 0148: letterhead, filters and axes, header row on every page; a PDF counts toward `pdf_month`; 501 `pdf_unavailable` without Chromium). Needs an `export` grant without `if:` on every model read |
| POST | `/reports/{name}/runs` · `/pivot/{model}/runs` | The same in the [background](#background-reports): 202 a new run, 200 a kept one with the same input (`cached: true`) or one still running; `fresh=1` skips a kept result |
| GET | `/report-runs` · `/report-runs/{id}` · `/report-runs/{id}/result` · `/report-runs/{id}/export` | The caller's [background runs](#background-reports), one run, its rows (`offset`, `limit` up to 1,000) or pivot, its file (`format=csv\|xlsx`) |
| (header) | `Idempotency-Key` on `POST /r/{model}`, `/submit`, `/cancel`, `/amend`, `/rename`, `/actions/{action}` | A retry with the same key answers the stored result (`Idempotency-Replayed: true`) and writes nothing; another body is 409 `idempotency_conflict`, the same request still running 409 `idempotency_in_progress`. Body `_occurred_at` (RFC 3339) goes to the audit ([contract 0030](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0030-work-screens.md) §6, §7) |
| (body) | `_if` on `PATCH /r/{model}/{name}` | `{field: value}` checked under the row lock; a mismatch is 409 `precondition_failed` (contract 0030 §6a) |
| GET | `/screens/{name}` | A work screen the caller may open: `{name, screen, set}`, `set` = the screen's `set:` evaluated for the caller now; 404 otherwise ([contract 0030](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0030-work-screens.md)) |
| POST | `/flows/{name}/run` | Run a flow now with `{event: {…}}` (or the event as the body) → `{flow, steps, created, updated, calls, notifications, …}`. A flow on a connector event only for the owner; a member with a row scope runs none. A `call` with `answer:` is waited for within the request, at most its `timeout` (contract 0139); a slower one leaves `waiting_call` |

## Trees and settings

Contract [0112](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0112-tree-and-single-models.md).

- **Tree models** (`tree: {parent, leaf_field?}`): `GET /r/{model}?descendants_of=<name>` (or `ancestors_of`) keeps the
  records strictly below (above) one record; with `/aggregate/{model}` and `/export/r/{model}` too. The anchor must be a
  record the caller can read, else nothing matches; on another model it is 400 `not_a_tree`. Saves answer 422
  `tree_cycle` (the parent is the record or one below it), `tree_depth` (over 64 levels), and with a `leaf_field`
  `tree_parent_not_group`, `tree_group_posting` (a link to a group without `allow_group`), `tree_group_has_children` and
  `tree_leaf_has_postings`.
- **Roll-ups:** `GET /aggregate/{model}?group=<link to a tree model, or name on the tree>&rollup=1&fn=…` sums each
  group's own rows and every row below it. Groups come parents first with `parent` and `depth`; only tree records the
  caller may read are groups (a hidden record's rows count toward its nearest readable ancestor); empty values make the
  last group (`key: null`); at most 1,000 groups (`truncated: true`), no `other`.
- **Single models** (`single: true`): `GET /r/{model}` answers the organisation's one record, named after the model, or
  before the first save its defaults with `_unsaved: true`. `PUT /r/{model}` saves it (201 the first time, needs
  `create`; 200 after, needs `write`). A second record is 409 `single_exists`; `/r/{model}/{model}` works as for any
  record. Expressions read it as `settings.<model>.<field>`.

## Virtual models

Contract [0157](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0157-virtual-models.md). A model with
`virtual:` has no table: `GET /r/{model}`, `GET /r/{model}/{name}`, `/aggregate/{model}`, `/pivot/{model}`,
`/export/r/{model}`, `/export/pivot/{model}` and saved views read its source each time (a connector action, its rows
kept up to `cache` per organisation and input; or a read-only statement under the caller's row scope), then apply the
read grant, row scope, filter, `q` (unless the vendor searched it), sort and paging. `GET /meta` serves `virtual:
{source, connector?, connector_label?}` and `can` without writes.

- Every write (`POST`, `PUT`, `PATCH`, `DELETE`, the lifecycle verbs, actions, bulk edit, imports, the form's compute
  preview) answers 409 `virtual_read_only`; every route kept per record (comments, assignments, attachments, versions,
  timeline, links, follow, tags, shares, reminders, repeat, print, transitions, background pivot runs) answers 409
  `virtual_unsupported`. MCP `rangka_query`, `rangka_get_record`, `rangka_pivot` and `rangka_views` read it; the
  per-record tools refuse the same way.
- A source that fails is 502 `virtual_source_failed` (a connector: the vendor's scrubbed message) or 422 (a statement);
  a caller whose read grant on a model the statement lists has `if:` is 403 `virtual_denied`. A get action answering
  HTTP 404 is 404 here.

## Record history

Every write to a document leaves a version with who, when, how and the before and after of each field it changed,
child rows included ([contract 0101](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0101-record-history.md)).
`GET /r/{model}/{name}/versions` answers them newest first:

```json
{"uid": "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f",
 "data": [{"id": "812", "at": "2026-11-29T03:12:09Z", "op": "updated", "name": "JUAL-00012", "actor": "kasir@kopi.id", "actor_kind": "person",
           "via": "api", "flow": "", "run_id": "", "hook": "", "token_id": null, "device": "",
           "fields": [{"field": "buyer", "label": "Pembeli", "old": "Budi", "new": "Bu Sari"}],
           "tables": [{"field": "items", "label": "Barang", "rows": [
             {"op": "changed", "row": "g7h8i9", "idx": 1, "fields": [{"field": "qty", "label": "Jml", "old": 1, "new": 2}]},
             {"op": "added", "row": "a1b2c3", "idx": 3, "values": {"menu": "MNU-0004", "qty": 1}}]}],
           "truncated": false}],
 "next": "811"}
```

| Field | Meaning |
| --- | --- |
| `op` | `created` (fields hold only `new`, the values it started with), `updated`, `submitted`, `cancelled`, `deleted` |
| `actor`, `actor_kind` | Who: a member's email, or `system` / `flow:<name>`; `person`, `token`, `assistant`, `device`, `guest` or `system` |
| `via` | `api`, `mcp`, `import`, `device` (a paired device's outbox), `portal`, `schedule`, `job`, `connector`, or `""` |
| `flow`, `run_id`, `hook` | The flow run or the hook that wrote it |
| `token_id`, `device` | The API token's id; the paired device's code |
| `fields[].changed` | The field changed but its values are not kept (`track_changes: false`) |
| `name` | The record's name when the version was written (a draft's, before its number) |
| `truncated` | A value over 4 KiB, or a version over 64 KiB, was cut; a table then answers `rows: []` and `counts: {added, removed, changed}` |
| `uid` | The record's incarnation. A record created again with a deleted record's name is another incarnation and never shows the old one's history |

- **Who may read it:** whoever may read the record now (the model's `read` grant with its `if:` on the record as it is
  now, and the row scope): the same 403 and 404 as `GET /r/{model}/{name}`.
- **Masking:** fields hidden from the caller (`hidden_for`) by the current rules are left out of every version, rows
  included, and an update with nothing left to show is left out whole; a field masked for the caller (`mask_for`,
  [contract 0143](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0143-field-masking.md)) shows its old
  and new values masked (`****7890`).
- **Left out:** computed fields, system columns, demo seeds and migrations; models with `track_changes: false` and
  `append_only` ledgers keep no history.
- **Current permissions, both ways:** a record moved to another outlet shows its earlier history to the new outlet; a
  table field `hidden_for` the caller hides all its rows. One request reads at most 2,000 versions or 2 MiB of history and
  answers `next` when it stops early, even with no version shown.
- **Retention:** `config.rk` `history: {retention_days}` (default 3650, at least 30, per org under `orgs.<id>.config`);
  older versions are purged hourly, in batches. Lowering the value erases the older history at the next purge, so a
  change set that lowers it is high risk (the owner approves it) and is audited as `history.retention_changed`. A
  deleted record keeps its versions until then.

The owner reaches any incarnation, deleted ones too, by its uid:

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/versions/{model}?name=<name>` | `{data: [{uid, names, first_at, last_at, versions, deleted}]}`: every incarnation ever called that name |
| GET | `/versions/{model}/{uid}` | That incarnation's history, paged as above |
| DELETE | `/versions/{model}/{uid}` | Erases it, audited as `history.erased` → `{erased: n}`; a browser session only (403 `human_required` for tokens, devices and PIN sessions) |

Others get 403 `permission_denied`; a malformed uid is 400.

## Links and `on_delete`

A `link` field's `on_delete` (contract 0106) decides what deleting the linked record does to records that link it:
`restrict` (the default) refuses, `cascade` deletes them too (each into Sampah, restored and purged with the record),
`set_null` empties the field and writes a version. A refused delete answers 409:

```json
{"error": {"code": "linked", "message": "Tidak bisa dihapus: masih ditautkan oleh 3 Faktur, dan record lain yang tidak bisa kamu lihat.",
  "blockers": [{"model": "sales_invoice", "model_label": "Faktur", "field": "customer", "field_label": "Pelanggan",
                "count": 3, "more": false, "reason": "linked", "record": "CUST-0012", "filter": "customer == 'CUST-0012'"}],
  "hidden": true}}
```

Counts are of records the caller can see; `hidden` says others exist, without a number. `reason` is `linked`,
`submitted` (a submitted document a cascade or set_null would change) or `denied` (the caller may not delete or write
it). `filter` is a CEL filter for `GET /r/{model}`. A delete that would cascade past 3 levels or change more than 1,000
records answers 409 `cascade_too_large`. A Sampah entry a cascade made has `cascade_of`; restoring it alone answers
409 `restore_with_parent` while the record it went with is in Sampah.

## Sampah (restore bin)

A delete moves the record, its child rows and its attachments into Sampah (contract 0104), unless the model sets
`trash: false`; `append_only` ledgers cannot be deleted at all. `GET /meta` tells per model with `trash`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/trash` | `?model=&q=&limit=&before=` → `{data: [{id, uid, model, model_label, name, title, deleted_at, deleted_by, actor_kind, via, purge_at, attachments, can_restore, can_purge}], next, retention_days}`, newest first |
| GET | `/trash/{model}/{uid}` | One entry plus `record` (child rows included) and `files` |
| POST | `/trash/{model}/{uid}/restore` | The record back under its name and uid → 200 with the record. 409 `name_taken` when another record has the name now, 409 `link_gone` when a linked record is gone, 422 like a save when a check fails |
| DELETE | `/trash/{model}/{uid}` | The owner purges it for good, audited as `trash.purged` → `{purged: true}`; a browser session only (403 `human_required` otherwise) |
| POST | `/trash/purge` | The owner purges `{entries: [{model, uid}]}` (1–500) or empties Sampah with `{all: true, model?}`, audited as `trash.purged` / `trash.emptied` → `{purged: n, more, partial?}` (`more`: the 20-second budget ran out, ask again); a browser session only |

- **Who sees an entry:** whoever could have read the record as it was (the `read` grant with its `if:`, then the row
  scope); fields hidden from the caller are left out, in the record, the title and restore errors. `q` matches only
  the name or a visible title and never reaches the database, so a page may be empty with `next` while the scan moves
  on.
- **Restore** needs the model's `delete` grant on the record as it was. It keeps the record's uid, so its history reads
  on (`created … deleted, restored`), and re-runs the save checks (a cancelled document: its links only, its IDR twins
  kept as stored); a value that no longer fits its field is a 422, and a model made `append_only` refuses. Naming
  series are not touched; approvals a delete voided stay void; flows do not run.
- **Retention:** `config.rk` `trash: {retention_days}` (default 30, 1 to 3650, per org under `orgs.<id>.config`);
  older entries are purged hourly with their unused files, audited as `trash.expired`. Lowering the value is a high
  risk change set, audited as `trash.retention_changed`.


## Personal data requests (UU PDP)

The owner's register of a person's requests to get a copy of their data, correct it or erase it (contract 0128). A
request's subject is a record of a model with `personal: true` fields; it reaches that record and every record that
links it (invoices, orders), live and in Sampah. Owner only (403 `permission_denied`); the copy and completing also need
a browser session (403 `human_required` for a token).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/data-requests` | `?state=open\|done\|rejected&limit=&before=` → `{data: [request], next, counts: {open, due_soon, overdue}}`, newest first |
| POST | `/data-requests` | `{kind: access\|correction\|erasure, model, record, requester, notes?, received_at?, corrections?}` → 201. `due_at` is `received_at` + 72 hours with `due_basis` `uu_pdp_32_2` (access), `uu_pdp_30_1` (correction) or `target` (erasure: the law sets no hour limit). 422 `not_personal` for a model without personal fields; `corrections` (correction only) name personal fields of the subject |
| GET | `/data-requests/{id}` | The request plus `scope`: the subject, the linking records per model and field (`count`, `in_trash`, `names`), the personal fields, `too_large` |
| GET | `/data-requests/{id}/export` | Access only: a ZIP with `permintaan.json`, `data/<model>/<name>.json`, `sampah/`, `riwayat/` (versions), `komentar/`, `audit.json`, `lampiran/` (up to 200 MiB), `ringkasan.html` and `ringkasan.pdf` when Chromium is there; audited as `data_request.exported` |
| POST | `/data-requests/{id}/complete` | Access: after the export (409 `not_exported`). Correction: one update through the engine (save checks; a submitted document refuses). Erasure: personal fields replaced in place (text with `Dihapus-<hex>`, others emptied) on the subject and linked records, their history, Sampah entries, comments, files and other kept copies; 409 `request_too_large` past 5,000 records. Audited as `data_request.completed` |
| POST | `/data-requests/{id}/reject` | `{reason}` (1–1000 characters) → `state: rejected` |
| POST | `/data-requests/{id}/notified` | Marks that the person was told the result (UU PDP Pasal 30 ayat (2), Pasal 45); a closed request only (409 `still_open`) |

## Saved views

A person's or a team's list settings for one model ([contract 0102](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0102-saved-views.md)):
view type, filter (structured `filter_rows` and/or a CEL `filter`), columns, sort, group, board and page size. Org data,
not metadata: no change set. A personal view is its owner's alone; `owner` and `head_office` share views with roles
(`shared_with`, `["*"]` = every member), change or delete shared views and set a role's default view.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/views/{model}` | `{data: [view], default: id\|null, can_share}`: the caller's own views first, then the shared views they see; `default` is the first of their roles' defaults they can use. Needs `read` on the model |
| GET | `/views/{model}/{id}` | One view as the caller sees it; 404 `view_not_found` for a view they cannot see |
| POST | `/views/{model}` | `{name, view_type?, filter?, filter_rows?, columns?, sort?, group_by?, board?, page_size?, shared_with?}` → 201 the view, plus `warnings` (`field_hidden_for_role`, `model_hidden_for_role`) when a role it is shared with cannot use it. `view_type` is `list`, `tree` (a tree model only, contract 0112), `kanban`, `calendar`, `gantt`, `gallery` (contract 0146), `group` or `report` (a `gantt` view keeps its lane field in `group_by`, contract 0118) |
| PATCH | `/views/{model}/{id}` | Any keys above → 200. A personal view by its owner; a shared one, and any sharing, by `owner` or `head_office` (403 `view_share_forbidden`, `view_forbidden`) |
| DELETE | `/views/{model}/{id}` | 204; the view's role defaults go with it |
| PUT · DELETE | `/views/{model}/defaults/{role}` | `{view: id}` makes it the role's default (the view must be shared with the role: 422 `not_shared_with_role`); DELETE clears it. `owner` and `head_office` only |

A view in an answer carries `mine`, `can_edit`, `usable`, `problems: [{code, field?, message}]` and `default_for`, as
the caller sees it: columns, sort, group and board on fields hidden from them or gone are left out. `filter_rows` are
`{field, op, value}` with `op` `in` / `not_in` (a list), `has_any` (a list, on a `multilink`: contract 0115), `eq`, `ne`, `gt`, `gte`, `lt`, `lte` or `contains`; they
compile to clauses joined with `&&`, and-ed with `filter`. Limits: 50 views per person and model, 200 shared per
model, names up to 80 characters, 20 rows with text values up to 1,000 characters, the filter the view runs (rows
included) up to 4,096 characters and compiling, page size up to 200. A save refuses (422 `unknown_field`, the same
words for both, never naming the field) a filter, row, column, sort or group on a field the saver cannot see or that
does not exist; it checks only the keys it sends. A shared view's filter must name every field directly (422
`filter_untraceable`, [contract 0102](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0102-saved-views.md) §4.4).
A member's views follow an e-mail change; their personal views are deleted when they leave.

**Applying** (`?view=<id>` on `/r/{model}`, `/aggregate/{model}`, `/export/r/{model}`, and `view` on the MCP tool
`rangka_query`) is the request the caller could send with the view's filter: their grants, row scope and field
visibility apply. The view's filter is and-ed with the request's `filter`; its `sort` and `page_size` apply when the
request sends none, and on export its columns when `columns` is not sent. A view the caller cannot use (its filter
reads a field hidden from them or gone) is 409 `view_unusable`; the field is named only to the view's author, and
only when it is gone.

## Attachments

Files on records (contract 0011). Not to be confused with `/files`, which serves the `.rk` files.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/attachments` | `{data: [{id, filename, content_type, size, sha256, created_by, created_at, url}]}`, newest first |
| POST | `/r/{model}/{name}/attachments` | Multipart, part `file` → 201 with the item. 413 `too_large` over `files.max_upload_mb` (default 20) |
| GET | `/attachments/{id}` | The bytes; inline for images and PDF, a download otherwise |
| DELETE | `/attachments/{id}` | 204. 409 `submitted` once a submittable record is submitted |

`files: {enabled: false}` in `system.rk` answers 501 `files_disabled`.

## Comments

Comments and @mentions on a document record (contract 0103). Listing and adding need read permission on the record, row
scope included; a record the caller may not read answers 403 or 404 as `GET /r/{model}/{name}` does. Session or token of
a person; a `members:write` token gets 403 `scope_limited`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/timeline` | `?limit=30&before=<cursor>` → `{data: [entry], next}`, newest first (contract 0105). Each entry is `{id, kind, at}` plus one payload by kind: `version` and `status` (the history item, fields hidden from you left out), `comment`, `approval` (`event` requested, approved or rejected), `attachment`, `notice` (your own notices about the record only, with `mail` when the kernel mailed you). A page can be shorter than `limit`, even empty, and still have `next`. A cursor of another record is 400. Live: the event stream sends `timeline {model, name}` when a comment or file changes, and `record` events carry `was` when a submit renamed the draft |
| GET | `/r/{model}/{name}/comments` | `?limit=50&before=<id>` → `{data: [comment], next}`, newest first; `next` is the id to pass as `before`, null at the end |
| POST | `/r/{model}/{name}/comments` | `{body}` → 201 comment. 422 `required`, `too_long` (over 4,000 characters; 413 for a request over 64 KB), `mention_refused` (a member who may not read the record, or nobody of this team: one answer, no name), `too_many_mentions` (over 10 members or 20 tokens); 429 `mention_rate` (over 50 mention notices an hour or 10 a minute per author, 5 an hour for the assistant's comments per organisation; deleting the comment or the record does not reset the count; `mention_busy` while another of your mention comments is still being sent: try again) |
| PATCH | `/r/{model}/{name}/comments/{id}` | `{body}` → the comment. The author only, within 15 minutes: 403 `not_author`, 409 `edit_window_passed`, 409 `deleted` |
| DELETE | `/r/{model}/{name}/comments/{id}` | 204; the comment stays as a tombstone. The author within 15 minutes, or the owner at any time (audited) |
| GET | `/r/{model}/{name}/comments/mentionable` | `?q=&limit=20&offset=0` → `{data: [{id, name}], next}`: the members who may read the record whose name contains `q`, names only |

A comment is `{id, model, record, author: {id, name, kind: user|assistant|system}, body, mentions, created_at, edited_at,
edited, deleted, can_edit, can_delete}`. `body` is a markdown subset (`**bold**`, `*italic*`, `` `code` ``,
`[text](https://…)`, `-` and `1.` lists); clients draw it as text and elements, never as HTML, and open only http, https
and mailto links. A mention is `@[Name](user:<id>)`; the kernel rewrites the name to the member's own. Each newly
mentioned member is told once per comment with a notice of kind `kernel.comment.mentioned` (mail on by default, per their notice choices; the assistant's mentions are inbox only, without links in the excerpt). Mentions have their own budget of 30 notices per minute per organisation, apart from the 60 of every other notice. A
submit moves a record's comments to its number; a delete removes them.

## Assignments and Tugas saya

Hand a document record to people with an optional due date and note (contract 0113). Listing and assigning need read
permission on the record, row scope included, and every assignee must be a member who may read it (one refusal,
`assignee_refused`, that names nobody). The assignee, the person who assigned it or the owner mark it done; only the
person who assigned it or the owner change or cancel it. Session or token of a person; a `members:write` token gets 403
`scope_limited`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/assignments` | `{data: [assignment]}`: open first (by due date, none last), then closed, newest first; at most 200 |
| POST | `/r/{model}/{name}/assignments` | `{assignees: [user id], due_on?: "YYYY-MM-DD", note?}` → 201 `{data, created}`: one per assignee; someone who already has an open one on the record gets it back unchanged. 422 `required`, `too_many_assignees` (over 10), `assignee_refused`, `invalid` / `due_in_past` (due date), `too_long` (note over 500 characters; 413 for a request over 16 KB); 429 `assign_rate` (over 10 a minute or 100 an hour per person, 5 an hour for the assistant per organisation), `assign_busy` |
| PATCH | `/r/{model}/{name}/assignments/{id}` | `{due_on?, note?}` (null clears the due date) → the assignment. 403 `not_assigner`, 409 `closed` |
| POST | `/r/{model}/{name}/assignments/{id}/done` | → the assignment. 403 `not_allowed`, 409 `closed` |
| POST | `/r/{model}/{name}/assignments/{id}/cancel` | → the assignment. 403 `not_assigner`, 409 `closed` |
| GET | `/r/{model}/{name}/assignments/assignable` | `?q=&limit=20&offset=0` → `{data: [{id, name}], next}`: the members who may read the record |
| GET | `/assignments` | Tugas saya: `?state=open\|closed&limit=50&offset=0` → `{data: [assignment], next, open, overdue}`, your own; open ones overdue first, then by due date. An assignment on a record you can no longer read is left out of `data` but counted |

An assignment is `{id, model, record, title, assignee: {id, name}, assigned_by: {id, name, kind}, due_on, overdue, note,
state: open|done|cancelled, created_at, closed_at, closed_by, can_done, can_cancel, can_edit}`. The note is plain text.
A new assignment tells the assignee (`kernel.assignment.assigned`, mail on by default; not when you assign yourself; the
assistant's are inbox only), and once a due date has passed the kernel tells them once per due date
(`kernel.assignment.overdue`). A submit moves a record's assignments to its number; a delete removes them; a member who
leaves has their open ones cancelled.

## Auto-repeat on a record

"Ulangi": copy one submittable record (the template) on a calendar cycle (contract
[0144](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0144-auto-repeat-on-a-record.md)). Copy k is made
on `start_on` + k cycles, never chained, so a template of 31 January repeats monthly on 28 February (29 in a leap year)
and 31 March; every date field of the copy moves by the same k cycles from its own value. The scheduler makes each copy
at 00:00 of its day (`scheduler.timezone`) as the repeat's owner, with their rights then, and submits it or keeps it a
draft. One repeat per record; seeing it needs read permission on the record, setting it up also create (and submit)
permission; only its owner or the role `owner` change or delete it, and whoever saves it becomes its owner. A
`members:write` token gets 403 `scope_limited`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/repeat` | `{data: repeat \| null, can_create}` |
| PUT | `/r/{model}/{name}/repeat` | `{frequency: daily\|weekly\|monthly\|quarterly\|half_yearly\|yearly, start_on: "YYYY-MM-DD", end_on?, submit?, notify?, enabled?}` → 201 set up, 200 changed (only the keys sent; `end_on: null` clears it). The next copy is the first from today on. 400 `bad_json` (unknown key); 422 `not_submittable`, `required`, `invalid`, `end_before_start`, `end_passed`, `workflow_submit`; 409 `cancelled`, `repeat_limit` (50 per owner, 500 per organisation) |
| DELETE | `/r/{model}/{name}/repeat` | 204; 404 `repeat_not_found` |
| GET | `/r/{model}/{name}/repeat/runs` | `{data: [{seq, on, state: made\|failed\|skipped, record, reason, at}]}`, the latest 100 |
| GET | `/repeats` | `{data: [repeat]}`: your own, every one for the owner; next copy first |

A repeat is `{id, model, record, title, owner: {id, name}, frequency, start_on, end_on, submit, notify, enabled, next_on,
upcoming: [day], timezone, last_run_at, last_result: {seq, on, state, record, reason}, can_edit, mine, created_at,
updated_at}`. Missed copies (the kernel was down) are each made; a copy due while the scheduler is paused is skipped
(`paused`). A repeat turns itself off when its owner leaves, its template is deleted or cancelled, its owner can no
longer read it, or after three failed copies in a row (`failing`). Each copy tells the owner when `notify` is on
(`kernel.repeat.made`); a failed or skipped one always does (`kernel.repeat.failed`, mail on).

## Personal reminders

"Ingatkan saya": a time and a note one member sets on a record for themselves (contract
[0145](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0145-personal-reminders-on-records.md)). At that
time they get one notice (`kernel.reminder.due`: inbox, push, mail by their choice) and, when asked, one WhatsApp
message to their member record's phone through `notify.whatsapp.call`, exactly once whatever retries, restarts and
workers do. Setting one needs read permission on the record; nobody else sees your reminders.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/reminders` | `{data: [reminder]}`: yours on the record, pending first, then the last 20 others |
| POST | `/r/{model}/{name}/reminders` | `{at, note?, whatsapp?}` → 201 the reminder. `at` is `YYYY-MM-DDTHH:MM` read in your time zone (your choice, else the business's) or RFC 3339 with an offset; after now and at most a year ahead. 422 `required`, `invalid`, `in_past`, `too_far`, `too_long` (note over 500 characters), `no_phone`; 409 `reminder_limit` (50 pending per member, 1000 per organisation); 413 over 16 KB |
| GET | `/reminders` | `?state=pending\|done&limit=50&offset=0` → `{data, next, now, timezone, whatsapp_available, has_phone}`: yours; `now` is the kernel's clock |
| DELETE | `/reminders/{id}` | cancel a pending one: 204; 404 `reminder_not_found`, 409 `not_pending` |

A reminder is `{id, model, record, title, at (UTC), local (YYYY-MM-DDTHH:MM in timezone), timezone, note, whatsapp,
state: pending|sent|skipped|cancelled, reason, created_at, sent_at}`. A reminder due while the scheduler is paused waits
and fires when the pause ends. A submit moves a record's repeat and reminders to its number, a rename or merge moves
them, a delete removes them; a member who leaves has their repeats turned off and their reminders deleted.

A model's [assignment rules](/concepts/models#assignment-rules) (`assign:`, contract 0150) write the same assignments
inside the write that makes a record match: `assigned_by` is `{id: "rule:<name>", name: "Aturan <label>", kind: "rule"}`,
the assignee may mark it done and only the owner cancels or changes it.

## Follow, tags and share

Follow a record, label records freely, and share one record with one member (contract 0151). Session or token of a
person; a `members:write` token gets 403 `scope_limited`.

| Method | Path | Notes |
|---|---|---|
| GET, PUT, DELETE | `/r/{model}/{name}/follow` | `{following, followers}`. Needs read on the record; at most 20 followers (422 `too_many_followers`). A follower is told when someone else changes the record (`kernel.follow.changed`) or comments on it (`kernel.follow.commented`, not when the comment mentions them); the notices name who and which record, never a field or value |
| GET | `/r/{model}/{name}/tags` | `{data: ["vip"], can_edit}` |
| PUT | `/r/{model}/{name}/tags` | `{tags: [label]}` → `{data, can_edit}`: the whole list, stored trimmed and lowercased. Needs write on the record. 422 `bad_tag` (1 to 32 letters, digits, spaces, `-`, `_`), `too_many_tags` (over 10), `too_many_org_tags` (over 1,000 in the organisation) |
| GET | `/tags` | `?model=&q=` → `{data: [label]}`: the organisation's tags on models you may read, most used first, at most 50 |
| GET | `/r/{model}/{name}/shares` | `{data: [share], can_share, mine, mine_id}`: the live shares for who may share (read and write by role, or the owner), else `[]`; `mine` is your own share's access |
| POST | `/r/{model}/{name}/shares` | `{user, access: read\|write}` → 201 the share, 200 when that person's access changed. 403 `not_allowed`; 422 `share_refused` (not a member, or yourself), `too_many_shares` (over 50) |
| DELETE | `/r/{model}/{name}/shares/{id}` | Revokes it (the person who shared it, the owner, who may write the record by role, or the person it is shared with); the row stays with `revoked_at`. 409 `revoked` |
| GET | `/r/{model}/{name}/shares/candidates` | `?q=` → `{data: [{id, name}]}`: up to 20 members, for who may share |
| GET | `/shared` | `?limit=50&offset=0` → `{data: [share], next}`: what is shared with you, newest first |

A share is `{id, model, record, title, user: {id, name}, access, shared_by: {id, name}, created_at, revoked_at,
can_revoke}`. It opens **exactly that record**: `GET /r/{model}/{name}` (its own child rows included), its comments,
assignments, follow and tags, and for `write` the record's `PATCH` and its tags. Lists, search, aggregates, pivots,
exports, dashboards, links (Terkait), history, timeline, attachments, prints, verbs and every linked record keep your
role's grants. Revoking works on the next request; a member who leaves loses their shares and follows.

## Web pages and posts

Posts of blog pages and pictures of web pages (contract 0158 §4). A post's writer is the owner or a role in the blog
page's `share`; pictures and the preview are for those, or for a member who may propose change sets. The pages
themselves are site files written by change sets (`portal/<name>.rk`, `type: page`).

| Method | Path | Notes |
|---|---|---|
| GET | `/web/posts?page=` | `{data: [post], total}`: every post of the blog page, newest change first. 404 `web_page_unknown` (not a blog page), 403 `portal_share_forbidden` |
| POST | `/web/posts` | `{page, title, slug?, summary?, body?, category?, cover?, status?}` → 201 the post. `slug` defaults to the title (`-2`, `-3` on a clash); `status` `draft` (default) or `published`. 400 `web_post_title`, `web_post_slug`, `web_post_category`, `web_post_text`, `web_image`; 409 `web_post_slug_taken`, `web_posts_full` (2,000 a blog) |
| GET, PATCH, DELETE | `/web/posts/{id}` | PATCH takes the keys given; publishing sets `published_at` once; the slug is fixed after the first publish (409 `web_post_slug_fixed`). DELETE → 204 |
| GET | `/web/media` | `{data: [{id, url, content_type, size, width, height, created_by, created_at}]}` newest first |
| POST | `/web/media` | multipart `file` → 201 the picture. JPEG, PNG or WebP by its bytes (415 `web_media_type`), at most 1 MB and 4,000 px a side (413 `web_media_too_large`), 500 an org (409 `web_media_full`) |
| DELETE | `/web/media/{id}` | 204; a page or post naming it shows no picture there |
| POST | `/web/preview` | `{name, page?: <the page file as JSON>, post?: {title, body, …}}` → `text/html`: the page or post as it would render for your org, nothing saved. 422 `web_preview` names the first block problem |

A post is `{id, page, slug, title, summary, body, category, cover, cover_url, status, published_at, created_by,
created_at, updated_by, updated_at, path, url}`. Audit: `web.post.create`, `.update`, `.publish`, `.unpublish`,
`.delete`, `web.media.upload`, `.delete`.

The public side is not under `/api/v1`: `GET /p/{org}` (the home page), `/p/{org}/{page}` (`?kategori=`, `?hal=` on a
blog), `/p/{org}/{page}/@{slug}` (a post), `/p/{org}/-/{media id}` (a picture), `/p/{org}/sitemap.xml` and
`/robots.txt`.

## Bulk edit

Set one field to one value on up to 1,000 records as a queued job (contract 0119). Inline editing in a list is the
form's own `PATCH /r/{model}/{name}` with one key; nothing else is needed for it.

A field can be bulk edited when it is list-editable for you: a field of type `data text int float currency percent
rating check select link date datetime time phone npwp email url barcode color`, without `compute`, not `read_only`,
not `read_only_for` your roles, not hidden from you and not the model's workflow field, on a document model (not a
child, `single` or `append_only` model) that grants you `write`. Only drafts are edited: a submitted record answers
`not_draft`. Each record goes through its own save, so rules, `required_if`, `read_only_if`, the workflow state's edit
rights, row scope and the `if:` of the write grant decide per record, and a refused record does not stop the others.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/bulk-edits` | `{model, field, value, names: [name]}` or `{model, field, value, where: {filter?, q?, assigned_to?}}` (the drafts the list matches) → 202 the bulk edit, `Location: /api/v1/bulk-edits/{id}`. The value is checked once first (type, `pattern`, lengths, `min`/`max`, `required`, link target, option): 422 with `errors`. 400 `bad_request` (both or neither of `names` and `where`); 403 `session_required` (a token, device or the assistant: only a person signed in to the app), `permission_denied`; 404 `not_found` (model); 409 `bulk_edit_busy` (one queued or running per person, three per organisation); 413 `too_long` (over 256 KB); 422 `field_not_editable` (also for `password`, `richtext`, `markdown` and `heading`), `too_many_records` (over 1,000), `no_records`. A `multilink` may be bulk edited (never inline): `value` is the whole new list of names. A tree's parent moves each record through the cycle check (`tree_cycle` per record) |
| GET | `/bulk-edits` | `?model=&limit=20` → `{data: [bulk edit]}`, your own, newest first, without `errors` |
| GET | `/bulk-edits/{id}` | → the bulk edit; someone else's (the owner's too) is 404 |
| POST | `/bulk-edits/{id}/cancel` | → the bulk edit, `cancelled`: no record after the current one is edited, the rest count as `skipped`. 409 `finished` once it ended |

A bulk edit is `{id, model, field, value, state: queued|running|done|cancelled|failed, total, done, updated, failed,
skipped, errors: [{name, status, code, message, issues?}], created_at, started_at, finished_at, can_cancel}`. Each entry
of `errors` is the status and code the record's `PATCH` would have answered (`validation` with the save's `issues` for a
422). It runs as you, with your role as it is when each 20-second slice starts; if you leave the team the rest fails with
`not_member`. History versions carry `via: job`. When it ends you get the notice `kernel.bulk_edit.finished` (mail off by
default), linking to `/app/#/ubah-massal/<id>`.

## Approvals

Document approvals (contract 0007). A `submit`, `cancel` or action that matches an approval policy does not run; it
answers 202 and creates a request. When the last pending request is approved, the verb runs as the requester.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/approvals` | `?state=pending\|approved\|rejected\|void&model=&name=&limit=50&offset=0` → `{data, total}`; each item has `can_decide` |
| GET | `/approvals/{id}` | One request |
| POST | `/approvals/{id}/approve` · `reject` | `{}` or `{reason}`; reject needs a reason. 200 with `approval`, plus `record` (or `action`, `flow`) when the verb ran. People only |

SSE sends `event: approval` with `{id, model, name, state}` on every change.

## Notices

The person's own inbox of kernel notices (contract 0066): an approval waiting for them, a flow's `notify` step, a
module's declared notice. Every notice reaches the people it names by role (`owner` always may), narrowed to those who
can read its record and who work at its outlet. Session or token of the person; a `members:write` token gets 403
`scope_limited`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/notices` | `?limit=50&before=<cursor>&unread=1` → `{data: [{id, kind, severity, title, text, link, at, read}], unread, next}`; newest first, `next` is the cursor of the next page (null at the end) |
| POST | `/notices/read` | `{ids}` marks those read; no ids marks all. → `{marked, unread}` |
| GET | `/notices/prefs` | `{mail: {available, managed_by: kernel\|host}, kinds: [{kind, label, severity, mail}]}`: whether a kind also goes to the person's email |
| PUT | `/notices/prefs` | `{kinds: {<kind>: true\|false}}` (`*` for every kind) → the prefs. 409 `managed_by_host` when a host runs the kernel (it keeps the choices) |

`kind` is `kernel.approval.requested`, `kernel.approval.decided`, `kernel.comment.mentioned`, `kernel.assignment.assigned`, `kernel.assignment.overdue`, `kernel.follow.changed`, `kernel.follow.commented`, `kernel.share.granted`, `kernel.bulk_edit.finished`, `app.<module>.<notice or flow>` or `site.<flow>`;
`severity` is `info`, `warn` or `high`; `link` is a path of the web app (`/app/#/approvals`). SSE sends `event: notice`
with the item to its recipient only. Notices are kept 90 days.

### Message files

Messages a `notify` step sends ([contract 0116](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0116-notification-rules-and-message-files.md)):
`messages/<name>.rk` in a module, an app or the site, with the company's words in `custom/message.<name>.rk`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/messages` | `{data: [{name, label, model, channel, subject, body, attach, app, overridden, path, base_subject?, base_body?}]}`: the installed messages whose model the caller may read, with the company's words when it has some (`overridden`); `path` is the file Ubah writes. `/meta` carries the same list as `messages` |
| POST | `/messages/{name}/preview` | `{record?, subject?, body?, language?}` → `{message, channel, model, record, sample, subject, body, language, problems: [{part, expr, error}]}`; `language` (`id` or `en`, contract 0125) renders the words a reader of that language gets, the business's language by default. The record named (read with the caller's rights), else the newest the caller can read, else a made-up one (`sample: true`); `subject` and `body` (a text or `{id, en}`, at most 4000 characters) replace the texts for this preview only. Needs `read` on the model (403); nothing is sent, stored or audited |
| GET | `/print-designer/{format}` | The print format as the designer opens it (contract 0135): `{name, model, label, paper, default, output, unit, site, raw, template, design, manual, design_error?, files: {rk, html}}`; `files` gives the site files' change-set `path` and `base`, null where the site has none. Only for callers who may propose change sets (403); 404 `no_print_format`, 409 `xml_format` |
| POST | `/print-designer/render` | `{model, record?, format?, paper?, label?, design \| template}` → `{template, html, record, sample}`: the template the design generates (or the one sent, at most 1 MB) rendered with a record, the page `GET /r/{model}/{name}/print?as=html` would serve. The record named (read with the caller's `print` right: 404, 403), else the caller's newest, else an empty sample. 422 `bad_design` (`block`, `column`), `template_error`, `render_failed`; 413 `too_large`. Only for callers who may propose change sets; nothing is stored or audited as a print (a sensitive model's record is an access entry) |

### Language, time zone and translations

A person's own language and time zone, and the labels that have no English yet
([contract 0125](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0125-person-language-timezone-and-translations.md)).
Notices, push, the kernel's mail and a notify step's e-mail to a member are written in that member's language and
zone; WhatsApp, the host event and prints keep the business's (`config.locale`, `config.timezone`).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/me/locale` | `{language, timezone, personal: {language, timezone}, business: {language, timezone}, languages: [{code, name}]}`: the effective pair, the person's own choice (`null` follows the business) and the business's |
| PUT | `/me/locale` | `{language: "id"\|"en"\|null, timezone: "<IANA zone>"\|null}`; no approval. 400 `bad_language`, `bad_timezone`, `bad_request`. Answers as GET; the person's other tabs get event `locale` |
| DELETE | `/me/locale` | follow the business again; 204 |
| GET | `/translations/missing?language=en` | owner: `{language, missing: [{text, where}], count, translated, files, site_file}`, the Indonesian texts of the installed apps, modules and the site with neither their own `en:` nor a `translations/en.rk` entry |

`/meta` carries `locale` (as GET `/me/locale`) and `translations`: the translation files' texts for the person's
language (`{}` for Indonesian).

### Push devices

The person's own devices for push notifications ([contract 0098](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0098-push-notifications.md)):
a flow's `notify` step with `channel: push` reaches every device of each person who gets the notice. Session or
token of the person; a `members:write` token gets 403 `scope_limited`. No route takes a user id: nobody reads or
removes another person's devices, and a device belongs to one organisation.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/me/push` | `{enabled, webpush: {available, public_key}, fcm: {available}, max_devices, devices: [{id, kind, platform, label, host, created_at, last_used_at, failing}]}`; `public_key` is the VAPID key for `pushManager.subscribe` |
| POST | `/me/push/devices` | `{kind: "webpush", endpoint, keys: {p256dh, auth}, label?}` or `{kind: "fcm", token, platform: android\|ios\|web, label?}` → 201 new, 200 known. 400 `bad_endpoint` (not https, not a known push service, not a public address) or `bad_subscription`; 409 `push_unavailable` when the server has no push configured; 429 past 10 in a burst, then one a minute |
| POST | `/me/push/devices/remove` | `{endpoint}` or `{token}` → `{removed}`: a browser forgets its own subscription |
| POST | `/me/push/devices/check` | `{endpoint, auth}` (`auth` = the subscription's `keys.auth`) or `{token}` → `{mine, expired, stale}`. `mine`: the caller's subscription here, and a push goes to it now; `expired`: it exists but nothing goes to it (session past its grace, transport off); `stale`: made with an older VAPID key and removed, subscribe again. When it is the caller's, it is tied to the caller's current session (a token's check leaves a session's device on its session). For a caller that may register a device, other people's subscriptions of the same browser are removed: in this organisation always, in other organisations only Web Push ones whose `auth` matches. 401 when the session goes away meanwhile |
| DELETE | `/me/push/devices/{id}` | 204; 404 for an id that is not the caller's in this organisation |

At most 10 devices per person per organisation (a new one replaces the least recently used). The same browser
subscribed by another member of the organisation moves to them. Only a person's own browser session or an unscoped
personal API token registers a device (`403 push_credential` for PIN sessions, paired devices, OIDC and scoped
tokens); the device is deleted with that session or token, and when a new password is set. After its session
expires a browser subscription is still delivered to for 3 days and an FCM device for 7; the app's next check
re-attaches it. A subscribe or check that races the sign-out of its session gets `401 unauthenticated`. Push devices
are in no backup archive.

### Outlet devices and rangka-edge updates

Paired till devices and rangka-edge PCs per outlet ([contract 0058](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0058-offline-outlet.md) §2, §11) and how
rangka-edge updates itself per outlet ([contract 0138](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0138-edge-scanners-scales-and-self-update.md) §2). Owner and head office; writes need a person fully signed in.

| Method | Path | |
| --- | --- | --- |
| GET | `/devices?outlet=` | `{items: [{id, outlet, code, name, kind, revoked_at, last_seen_at, status, status_at}]}`; `status` is the last heartbeat: version, queue, printers, and from rangka-edge `devices` (scanners and scales: name, driver, status, error, last_read_at) and `update` (state, version, error, checked_at); a printer rangka-edge asks for its real-time status also has `paper` (ok, near_end, out), `cover` (closed, open), `online` and `checked_at` (contract 0162) |
| GET | `/devices/updates` | `{items: [{outlet, mode: rollout \| hold, manifest_url, version, updated_by, updated_at}]}` |
| PUT | `/devices/updates/{outlet}` | `{mode, version?, manifest_url?}` → the setting; a hold needs a version like `1.4.2`, a manifest must be `https://`; 422 `update_invalid`, `unknown_outlet`; rangka-edge reads it from `/edge/config` as `update: {manifest_url, version}` |
| DELETE | `/devices/updates/{outlet}` | `204`: the outlet's devices follow their own release source again |

## Imports

Spreadsheet imports declared in `imports/<name>.rk` (contract 0012). `GET /meta` lists them under `imports`.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/imports/{import}` | Multipart `file` (CSV or XLSX), form `outlet` when the import is per outlet, form `values` (JSON `{field: {value: record name}}`, the person's mapping of link values no record matched; 400 `bad_values`). Checks every row in a dry run → `{id, import, rows, preview, errors, skipped, duplicate, mode, created, updated, unchanged, changes, creates, unresolved, values}`. 413 `too_large` over 20 MB |
| POST | `/imports/{import}/{id}/commit` | Writes every record in one transaction (creates, and for `mode: update`/`upsert` the drafts-only updates; unchanged records are not written). People only. 422 `import_errors` / `import_empty`, 409 `already_imported`, 409 `import_stale` when a record was saved after the preview |
| GET | `/imports/{import}` · `/imports/{import}/{id}` | The 50 most recent entries as `{data, total}`; one entry |
| GET | `/imports/{import}/template?format=csv\|xlsx` | A file to fill in: the columns, one example row and (XLSX) a `Petunjuk` sheet. Default format: the import's `source` |

Imports with `mode: update` or `upsert` (contract 0132) find each record by the import's `match` field and save it as
a form would, drafts only, an empty cell leaving the field as it is. The preview's `changes` has one entry per record
(at most 200): `{row, rows, action: create|update|unchanged, name, match, fields: [{field, from, to}], lines:
[{index, row, action: added|changed|removed, fields}], lines_count}`. `creates` lists the link targets the commit
creates (`create: true` on a column), `unresolved` the link values no record matched (each also a row error), as
`{field, column, model, match, value, rows}`. `GET /meta` lists such an import with `mode`, `match`, `match_column`
and `lines_mode` when the caller has `import` and `write` (and `create` for an upsert).

## List aggregates

`GET /aggregate/{model}` answers totals and group summaries for a list view in one request (contract 0018). It
matches exactly the rows `GET /r/{model}` returns for the same `q` and `filter`, under the same read grant and row
scope, so `count` always equals the list's `total`.

- `fn` is a comma-separated list of `count`, `sum:<field>`, `avg:<field>`, `min:<field>` and `max:<field>`
  (default `count`). Values are keyed `count` and `<kind>:<field>`.
- `group` names a field of the model or a system column such as `status` or `docstatus`. The 50 largest groups by
  count are returned, ties broken by key; the rest are summed into `other`, which is left out when nothing
  overflowed. Empty values share one group with `key: null, label: "(kosong)"`. For a link field, `label` is the
  linked record's title.

```json
{
  "count": 142,
  "values": {"count": 142, "sum:grand_total": 51250000},
  "groups": [
    {"key": "CUST-0012", "label": "CV Maju Jaya", "count": 4, "values": {"count": 4, "sum:grand_total": 3900000}}
  ]
}
```

With `rollup=1` the groups roll up a tree instead ([Trees and settings](#trees-and-settings)).

Errors: 400 for an unknown or table `group`, a `sum|avg|min|max` over a field that is not currency, int, float or percent, a
bad `fn`, a `filter` that does not compile, or a child model; 404 for an unknown model; 403 without a read grant.
There is no preview variant.

## Pivots and reports

Contract [0120](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0120-pivot-and-query-reports.md).

**Pivot.** `GET /pivot/{model}` groups the rows `GET /r/{model}` matches for the same `q`, `filter` and `view` (read
grant with its `if:`, row scope) into up to 3 `rows` and 2 `cols` axes. An axis is a field (select, link, check,
data, int, date, …, `status`, `created_at`); a date takes a grain: `posting_date:day|week|month|quarter|year`.
`values` are 1 to 6 of `count` and `sum|avg|min|max:<number field>`.

```json
{
  "rows": ["customer"], "cols": ["posting_date:month"], "values": ["sum:grand_total"],
  "row_keys": [{"keys": ["CUST-0001"], "labels": ["CV Maju Jaya"]}],
  "col_keys": [{"keys": ["2026-11"], "labels": ["Nov 2026"]}],
  "cells": [[{"sum:grand_total": 3900000}]], "row_totals": [{"sum:grand_total": 3900000}],
  "col_totals": [{"sum:grand_total": 3900000}], "total": {"sum:grand_total": 3900000}, "count": 4, "truncated": false
}
```

`cells[i][j]` is `null` where no row falls. At most 500 row keys and 60 column keys (`truncated: true` past them; totals
still count every row). An axis or value on a field hidden from the caller is 403 `field_hidden`; a bad axis, grain
or value 400 (a `multilink`, `password` or `heading` is never an axis; a tree link groups flat, without roll-up; a
single model is not pivoted). A query report's view of a model has no `password` or `multilink` column. A saved view with `view_type: pivot` keeps `pivot: {rows, cols, values}` ([saved views](#saved-views));
`?view=` applies its filter and, when the request sends none, its axes.

**Reports.** `reports/<name>.rk` files ([report.rk](/reference/schema/report)) are pivots or query reports.
`GET /reports` lists `{name, label, description, type, …}` of the reports the caller may open (their `roles`, and
read on the models). `GET /reports/{name}` runs one: a pivot report answers `{type: "pivot", pivot}`; a query report
takes `?p.<param>=<value>` (defaults fill the rest) and answers:

```json
{"name": "umur_piutang", "type": "query", "params": {"per_tanggal": "2026-12-10", "pelanggan": null},
 "columns": [{"name": "customer", "label": "Pelanggan", "format": "link", "to": "customer"}, {"name": "total", "label": "Total piutang", "format": "currency", "total": true}],
 "rows": [["CUST-0001", 1250000]], "labels": {"0": {"CUST-0001": "CV Maju Jaya"}}, "totals": {"total": 1250000}, "truncated": false}
```

A query report runs read-only, as the caller: one view per listed model (the caller's organisation and row scope;
fields hidden from them read as null), parameters bound by type, 10 s at most, 10,000 rows at most. 403
`report_denied` when the caller's read grant on a listed model has an `if:`; 422 `report_param_required`,
`report_param_invalid`, `report_failed` (the database's message) and `report_timeout`.

### Background reports

Contract [0154](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0154-background-reports.md). A report or
a pivot too big for a request runs as a `report_run` job as the caller: `POST /reports/{name}/runs?p.<param>=…` or
`POST /pivot/{model}/runs?rows=…`, the same query string as the `GET`. Every refusal the `GET` would answer comes back
at once (403, 404, 400, 422). A query report's run has 10 minutes and keeps up to 1,000,000 rows (`truncated` past
them), streamed into a compressed result; a pivot runs as `GET /pivot` does.

```json
{"id": "rrn_3f2a…", "source": "report", "name": "umur_piutang", "label": "Umur piutang", "state": "queued",
 "cached": false, "params": {"params": {"per_tanggal": "2026-12-16"}}, "row_count": 0, "truncated": false,
 "size": 0, "error": null, "created_at": "…", "started_at": null, "finished_at": null, "expires_at": "…"}
```

- `state` goes `queued` → `running` → `ready` or `failed` (`error: {code, message}`). When it ends the caller gets the
  notice `kernel.report_run.ready` (info) or `kernel.report_run.failed` (warn), linking to `/app/#/laporan-latar/<id>`.
- A run is kept **24 hours** and purged hourly. Only the person who started it reads it (404 for anyone else). It is
  bound to their roles, outlets and user record: after a change the result is 409 `report_run_stale`, and a run still
  queued fails with `scope_changed`.
- **Cache:** the same person with the same roles and outlets, the same report definition and the same resolved input
  (parameters after defaults, a pivot after its saved view) gets the kept run back (`cached: true`).
- `GET /report-runs/{id}/result`: a query report answers the `GET /reports/{name}` shape for rows `offset` to
  `offset + limit` (default 200, at most 1,000) plus `total` and `offset`; a pivot `{type: "pivot", model, pivot}`. 409
  `report_run_not_ready` or `report_run_failed` before that.
- `GET /report-runs/{id}/export?format=csv|xlsx&sep=semicolon` needs the `export` grant without `if:` on every model
  read; XLSX of more than 1,048,000 rows is 422 `too_many_rows`.
- Limits: 2 queued or running runs per person, 5 per organisation (409 `report_run_busy`); 64 MiB compressed per
  result (`report_run_too_large`); a start is 403 `plan_limit` when the plan's database storage is full. Runs are in no
  backup, and an erasure (personal data request) deletes every run of the organisation.

## Scheduled delivery

Contract [0121](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0121-scheduled-delivery.md). A schedule
sends a dashboard, a report or a saved view on a cron (in `system.rk` `scheduler.timezone`) to members of the
organisation, by e-mail (`notify.email`) or WhatsApp (`notify.whatsapp.call`), as a PDF, an XLSX or a summary text.
Every recipient's copy is computed **as that recipient when it is sent**: their read grants, the source's `roles`, row
scope and hidden fields. A recipient who cannot open the source then, or (for a file) holds no `export` grant without
`if:`, is skipped with a reason; WhatsApp goes to the phone of the recipient's member record. Each copy is in the
recipient's language and time zone, and a copy of a sensitive source is an `access.export` of theirs. A dashboard
source may carry the dashboard's filters: `outlet`, and `range` (`yesterday`, `this_week`, `last_week`, `this_month`,
`last_month`, relative to each send) instead of `period`.

| Method | Path | Does |
| --- | --- | --- |
| GET | `/schedules` | `{data: [schedule], can_send_to_others, timezone}`: the caller's own and received schedules (every one for `owner` and `head_office`) |
| POST | `/schedules` | create (201); `{name, source, cron, channel, format, recipients, enabled?}` |
| GET · PATCH · DELETE | `/schedules/{id}` | one; change the keys sent (owner of the schedule, `owner`, `head_office`); delete (204) |
| POST | `/schedules/{id}/run` | send now (202 `{job}`) |
| POST | `/schedules/{id}/unsubscribe` | the caller stops receiving it (204) |
| GET | `/schedules/{id}/sends` | the latest 100 outcomes `{slot, recipient, state, reason, at}` (state `sent`, `skipped` or `failed`) |
| POST | `/schedules/preview` | `{source, name?}` → `{subject, text}`: the summary text as the caller would get it now |

`source` is `{kind: "dashboard", name, period?}`, `{kind: "report", name, params?}` or `{kind: "view", model, view}`.
`cron` has one minute in its minute field (at most one run an hour, 422 `cron_too_often`); `channel` is `email` or
`whatsapp`; `format` is `pdf`, `xlsx` or `text` (WhatsApp takes `text` only, 422 `format_channel`); `recipients` are 1
to 20 member e-mails (422 `recipient_not_member`), and anyone but `owner` and `head_office` may name only themselves
(403). A save answers `warnings` for recipients who could not receive it right now (`recipient_cannot_open`,
`recipient_cannot_export`, `recipient_no_phone`). A schedule answers `{id, name, owner, source, source_label, cron,
timezone, channel, format, recipients: [{email, name, member}], enabled, next_run_at, last_run_at, last_result: {slot,
sent, skipped, failed}, mine, receiving, can_edit}`. At most 20 schedules per person and 200 per organisation (409
`schedule_limit`).

## Permissions

Model `permissions:` are enforced on every route below, for people, API tokens and MCP alike. Mapping:

| Request | Action |
| --- | --- |
| `GET` record, list, `/aggregate/{model}`, `/events`; any `/views/{model}` route | `read` |
| `POST /r/{model}` | `create` |
| `PUT /r/{model}` (single model) | `create` on the first save, `write` after |
| `PATCH`, `actions/{action}`, any other lifecycle verb | `write` |
| `DELETE` | `delete` |
| `submit`, `cancel`, `amend` | the same name |
| `rename` | `rename` on the record (and `write` row scope); a merge also `rename` on the target and `delete` on the record |
| `GET /r/{model}/{name}/print` | `print` |
| `GET` attachments of a record | `read` |
| `GET` versions of a record | `read` |
| `GET /trash`, `GET /trash/{model}/{uid}` | `read`, on the record as it was |
| `POST /trash/{model}/{uid}/restore` | `delete`, on the record as it was |
| `POST` attachments of a record, `DELETE /attachments/{id}` | `write` |
| `/imports/{import}` (upload, commit, read, template) | `import` on its model; each created record also needs `create`, each updated record `write` (contract 0132) |

Child models use their parent's permissions. A flow that a person starts runs as that person, so each step is
checked with their roles. A dashboard widget over a model the caller cannot read returns the 403 body in place of
its data. Exports need the `export` permission as well as read.

A refusal is `403`:

```json
{"error": {"code": "permission_denied", "message": "Kamu tidak punya izin untuk cancel voucher", "model": "voucher", "action": "cancel"}}
```

A single record the caller may not read answers 403 too, never 404; the print and attachments routes answer
`action: "read"` when the caller cannot read the record. List rows removed by an `if:` condition are left out and
are not counted in `total`.

`GET /meta` adds `models.<name>.can`, an object with a boolean per action (`read`, `create`, `write`, `delete`,
`submit`, `cancel`, `amend`, `export`, `import`, `print`, `customize`, `rename`) for the caller (`rename` is false on a model without `allow_rename`). A conditional grant reads as
`true`; the record check still applies. Clients such as the web app and the Console can use it to hide actions the caller may not take.

Errors: 422 `{errors:[{field?, rule?, code, message}], warnings?, needs_force?}`; everything else
`{error:{code, message}}`. Successful writes may carry `_warnings`.

Field values (contract 0111): a value its type refuses is `bad_value` (a `time` that is not `HH:MM`, an `email` or `url`
that does not parse, a `barcode` outside its symbology); a field's checks fail as `pattern`, `min_length`,
`max_length`, `min` or `max` with the field's `message` when it sets one; `required_if` fails as `required`; a change
to a field whose `read_only_if` holds on the stored record is `read_only`. A child row's field is `<table>.<row>.<field>`.
A `password` field is write-only: every read answers `""`, a write of `""` (or no key) keeps it, `null` clears it.
`richtext` comes back sanitised. A `heading` field is layout only and never part of a record.

Masked fields (`mask_for`, [contract 0143](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0143-field-masking.md)):
for a caller the field is masked for, every answer holds its masked text instead of its value (`"****7890"`, a string
for every type, `null` and `""` as they are), and `GET /meta` describes the field with `masked: true`. A filter reads it
as its zero value, `q` does not search it, a sort by it is ignored, and `/aggregate`, pivots and rollups that group or
total it answer 403 `field_hidden`. A write may fill an empty masked field; a stored value is kept whatever a `PATCH`
says, and a string holding `****` is never stored.

## Realtime

`GET /events` is a Server-Sent Events stream (`?models=deal,lead` filters record and timeline events), with a heartbeat every 15 s.
Each event goes only to callers who may see it: record and timeline events to readers of the record, `notice` to its
recipient. A `timeline` event says only that a record's timeline changed (contract 0105); read it with
`GET /r/{model}/{name}/timeline`. A kernel run in request-only mode streams nothing and answers `409 realtime_poll`: poll instead.

```text
event: record
data: {"model":"deal","name":"DEAL-00012","op":"updated","docstatus":0}

event: record
data: {"model":"sales_invoice","name":"INV-2026-00047","op":"submitted","docstatus":1,"was":"DRAFT-9XVZD"}

event: timeline
data: {"model":"deal","name":"DEAL-00012"}

event: changeset
data: {"id":"cs_rzlzncahuf","status":"applied"}

event: notice
data: {"id":"ntc_9f2c…","kind":"kernel.approval.requested","severity":"warn","title":"PO-0012 menunggu persetujuanmu","text":"Persetujuan manajer · diajukan oleh Sari","link":"/app/#/approvals","at":"2026-11-18T03:04:05Z","read":false}
```

## Change sets

| Method | Path | Notes |
| --- | --- | --- |
| GET · POST | `/changesets` | List; propose → 201 with `layers`, `risk`, `status: proposed`. An assistant (Zafdoz) proposes over MCP: a change set that touches a part only a person may change (`apps/`, `system.rk`, roles, `config.ai`…) is refused with `ai_forbidden_path` and the paths (sorted, unique) at `structuredContent.detail.paths`. Over REST an assistant's write is refused earlier with 403 `ai_forbidden` |
| GET | `/changesets/{id}` | Full change set with validation, preview (`migrations`, `affected`, `files[{path, before, after}]`) and history. Every change set carries `approvable_by`: the roles that may approve it (`["owner"]` for high risk, else `config.ai.approvers` plus `owner`, sorted) |
| POST | `/changesets/{id}/validate` · `preview` · `approve` · `reject` · `apply` · `revert` | Approve only from `previewed`, by a signed-in approver; high risk owner only (403 `owner_required`) |
| GET | `/patches` | The data patches of the installed modules and apps in run order, with this organisation's record: `{patches: [{unit, name, since, label, file, applied_at, baseline, created, updated, deleted}]}`; `applied_at` is null while pending (contract 0134). Needs the right to propose changes; the assistant may read |

## Scripts

Sandboxed scripts (contract 0108, [Scripts](/concepts/scripts)).

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/m/{name}` | Runs the `api` script `name` with the JSON body (at most 256 KiB, else 413 `too_large`) as its `run_as` role; the answer is the script's JSON value (at most 1 MiB). The caller must be signed in and hold `call` on the script (`system.rk` `scripts.grants`, else 403 `forbidden`); a scope-limited token (scoped API token, integration key, OAuth or assistant token) gets 403 `scope_limited`. A script that throws, refuses or hits a limit answers 422 `script_failed`; a script the owner switched off, 409 `script_disabled` |
| GET | `/scripts` | The installed scripts with this organisation's switch and run figures: `{scripts: [{name, label, unit, model, on, runs, async, run_as, schedule, fields, button, path, callers, limits, version, file, disabled, stats}]}`. Owner and head office |
| GET | `/scripts/{name}` | One script with its `code` and `manifest` |
| GET | `/scripts/{name}/runs` | The run log, newest first, kept 14 days: `{runs: [{id, trigger, event, model, record, caller, actor, run_id, started_at, cpu_us, memory_bytes, calls, outcome, error, line, log}]}`; `?before=<id>&limit=` pages back |
| POST | `/scripts/{name}/disable` | The owner's switch, without a change set (audited `script.disabled`); a person signed in with a browser session. A change set that touches the script's files switches it on again |

The form's engine is served at `/app/rkqjs.wasm`: the kernel's own build, revalidated by its hash (`ETag`), so the
form's Worker always runs what the server runs.

A save, submit or cancel whose script fails answers 422 with `error.code` `script_failed`, `error.script`, and when
known `error.field`, `error.line`, `error.limit` (the `script_limit` kind) and `error.errors` (one `{field, code,
message}` per field). The transaction rolls back.

A preview of a change set after which the organisation has pending data patches carries `preview.patches`: the kernel
rehearses the apply (the migration, then the patches, twice) in a transaction it rolls back, and reports per patch
`created`, `updated`, `deleted`, its `steps`, `idempotent` and any `error`. A patch that fails makes the change set
`invalid` (`patch_failed`); one that still writes on a second run is the warning `patch_not_idempotent`.

### Live preview

`/preview` shows the installation as it would look with a change set applied, read against the live database without
migrating it (contract 0015). Only callers who may propose change sets can use it. Responses carry
`X-Rangka-Preview: <id>`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/preview?changeset=<id>` | `{changeset: {id, title, status, risk, layers}, meta}` |
| GET | `/preview/{id}/meta` · `/preview/{id}/r/{model}` · `/preview/{id}/r/{model}/{name}` · `/preview/{id}/dashboards/{name}` | Like the live routes |
| GET | `/preview/{id}/r/{model}/{name}/print` | Like `GET /r/{model}/{name}/print`, with the change set's print formats (contract 0135) |

Any other method answers 405 `preview_read_only`. A change set that changes permissions has no preview (409
`preview_permissions`).

## Process canvas

A process is a declared `processes/<name>.rk` file or one inferred from an app's menu (contract 0014). The graph shows only stages whose model the caller may read.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/processes` | `{data: [{name, label, inferred, stages, source}]}`, only processes with a stage the caller may read |
| GET | `/processes/{name}` | `{name, label, inferred, source, groups, nodes, edges, layout}`; 404 `not_found` for an unknown process or one with no visible stage. The trigger of an extension another unit declares (contract 0156) carries `extension: {unit, unit_title, event, order, of, after, before}`, and consecutive extensions of one event are joined by edges of kind `extension` |
| POST | `/processes/{name}/ops` | `{edits: [{node, key, value}]}` → `{title, ops}`; compute only. 400 `bad_edit` for an unknown or hidden node or key. Send the result to `POST /changesets` |
| PUT | `/processes/{name}/layout` | `{groups: {id: {collapsed?, x?, y?}}, nodes: {id: {x, y}}}` → 200 layout, written to `site/canvas/<name>.json`. Owner only (403 `permission_denied`); 400 `bad_layout` for other keys |

## System and organisation

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/system/status` | Version, uptime, deploy target, schema version, every capability's driver and health, connectors health, OIDC clients |
| GET | `/system/jobs` | Queue jobs, newest first → `{data, next}`. Filters `state`, `kind`, `queue`, `request_id` (the request that queued the job), `q` (a substring of the id, kind or last error), `since` (RFC 3339), `before` (the `next` of the previous page), `limit` (≤ 500); `facets=1` adds `counts` per state, `kinds` and `queues`. A member with a row scope sees only jobs they queued. An unknown state or a bad `before`/`since` → `400 bad_filter` ([contract 0131](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0131-error-log-job-monitor-and-telemetry.md) §2) |
| GET | `/system/jobs/{id}` | One job with `request_id`, `replay_of` and `errors` (every failed attempt, redacted) |
| POST | `/system/jobs/{id}/replay` | Queue a dead-lettered (`discarded`) job again as a new job → `202 {id, replay_of}`. The dead-letter row stays. A connector call is rendered again with the org's current keys, so set the missing key first, then replay. A second replay of the same job returns the first replay. Owner or a `connector_auth` role only (`403`; Zafdoz and helpers `403 ai_forbidden`); a job that is not dead-lettered → `409 job_not_dead`. Audited as `job.replay` |
| GET | `/system/audit?kind=&actor=&org=&limit=` | Audit log; `access.*` and `audit.*` entries only for an owner |
| GET | `/system/errors` | The error log, owner only (`403 forbidden`): `{data: [group], open: {http, flow, job, script}}`, most recently seen first. A group is one cause (source `http`, `flow`, `job` or `script`, its route, flow, job kind or script, the message with numbers and ids taken out) with `count`, `first_seen`, `last_seen`, `last_request_id`, `state` (`open`, `resolved`). Filters `source`, `state`, `level` (`error`, `warn`), `q`, `request_id`, `limit` (≤ 200); an unknown value → `400 bad_filter`. Messages are redacted before they are stored ([contract 0131](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0131-error-log-job-monitor-and-telemetry.md) §1) |
| GET | `/system/errors/{id}` | The group with `occurrences`, its newest 50: `at`, `level`, `message`, `request_id`, `trace_id`, `job_id`, `attempt`, `flow`, `model`, `record`, `actor`, `status` |
| POST | `/system/errors/{id}/resolve` · `/reopen` | Mark the group resolved, or open again → the group. A new occurrence opens a resolved group by itself. Owner only; audited `error.resolved` / `error.reopened` |
| GET | `/fx-rates?currency=` | The organisation's exchange rates, every signed-in member (not a paired device): `{base, minor_units, data: [{currency, base, date, rate, source, set_by, updated_at}]}`, newest day first, at most 500. `rate` is base-currency units per one unit, an exact decimal text; `source` is `manual` or `flow:<name>` ([contract 0159](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0159-base-currencies-and-exchange-rates.md) §4) |
| POST | `/fx-rates` | Set a rate, owners only (`403`): `{currency, rate, date?}` (date `YYYY-MM-DD`, today when absent) → the rate, replacing that day's. `422 invalid_rate` for the base currency, a rate not above 0 or with more than 10 decimals, a bad date. Audited `fx_rate.saved` |
| DELETE | `/fx-rates/{currency}/{date}` | Remove a rate, owners only → `204`; `404` when there is none. Audited `fx_rate.deleted` |
| GET | `/system/profiles` | The request profiler, owner only (`403 forbidden`): `{data: [recording], running, limits}`, the organisation's recordings (at most 10), newest first. A recording has `id`, `started_by`, `started_at`, `ends_at`, `stopped_at`, `stopped_by`, `stop_reason` (`stopped`, `expired`), `state` (`running`, `ended`), `requests`, `dropped` ([contract 0155](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0155-request-profiler.md)) |
| POST | `/system/profiles` | Start recording every signed-in request of the organisation: `{minutes}` (1 to 30, default 10; `400 invalid`) → `201` the recording. One running per organisation (`409 profile_running`). Audited `profile.started` |
| POST | `/system/profiles/{id}/stop` | Stop it → the recording. Audited `profile.stopped` |
| DELETE | `/system/profiles/{id}` | Delete an ended recording and its requests → `204` (`409 profile_running` while it runs). Audited `profile.deleted` |
| GET | `/system/profiles/{id}` | The recording with `routes` (per method and route: `count`, `avg_ms`, `p95_ms`, `max_ms`, `avg_sql_count`, `avg_sql_ms`, `errors`) and `statements` (the same text across requests: `count`, `requests`, `total_ms`, `avg_ms`, `max_ms`, at most 20) |
| GET | `/system/profiles/{id}/requests` | Recorded requests → `{data, total}`: `at`, `request_id`, `actor`, `method`, `route` (the pattern, never the path), `status`, `duration_ms`, `sql_count`, `sql_ms`, `trimmed`. Filters `route`, `sort` (`slowest`, `newest`, `sql`), `min_ms`, `limit` (≤ 200), `offset`; a bad value → `400 bad_filter` |
| GET | `/system/profiles/{id}/requests/{rid}` | One request with `statements` in order: `seq`, `sql` (every literal replaced by `?`; parameter values are never recorded), `ms`, `rows`, `params`, `error` (the SQLSTATE) |
| GET | `/orgs` · `/orgs/{id}/members` | Organisations (with plan and usage) and members |
| GET | `/files` · `/files/{path}` | Every metadata file with kind and layer; one file's text and parsed form (`/files/meta/…` is an older alias) |
| POST | `/tokens` | Create an API token: `{name, expires_in_days, scopes}` → `201`, the token shown once; scopes are `secrets:write`, `secrets:host` (an owner only), `members:write` and `webhooks:write` (an owner only). Browser sessions only: a token caller gets `403 forbidden` |
| GET | `/plan` | The tenant's plan, every plan of `features.rk`, usage against the limits (`ok`, `near` from 80%, `full`, `over`), notices and what is read-only after a downgrade ([contract 0028](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0028-plan-limits.md)) |
| GET | `/catalogue` | Every module, app and connector this kernel can install, with its state for the site; for people who may propose change sets. Read only for now ([contract 0036](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0036-catalogue-in-the-platform.md)). Module and app entries carry `extends` (`[{kind, name, model, model_label, event, after, before}]`) and `extended_by` (`[{unit, kind, name, model, event}]`, in run order), contract 0156 |

### Audit log and access log (contract 0123)

Reads of a model with `sensitive: true` are written to the audit log before the answer leaves: `access.view` (a
record, a single model's record, its versions or timeline, a Sampah entry, one of its files; MCP `rangka_get_record`,
`rangka_record_versions`, `rangka_record_timeline`, `rangka_trash` with a `uid`), `access.list` (`GET /r/{model}`, MCP
`rangka_query`, a paired device's copy of a data set), `access.export` (`/export/r/{model}`, and `/export/dashboards/{name}` when a widget reads a sensitive
model), `access.print` (every print, in place of `record.print`) and `access.report` (`/aggregate/{model}`, and
`/dashboards/{name}` or MCP `rangka_dashboard` over a sensitive model). `data` carries `via`, `actor_kind`, `token_id`,
`ip` and `device` with what was read. A view, list or report of the same target by the same person within 5 minutes is
one entry. When the entry cannot be written the read answers `500 audit_failed`.

The owner reads the log (a browser session, or an owner's API or OIDC token; the assistant and a PIN session get `403
forbidden`):

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/audit?actor=&model=&kind=&from=&to=&before=&limit=` | `{data: [{id, at, actor, kind, model, target, summary, data}], next}`, newest first. `kind` is comma-separated kinds or prefixes (at most 10: `access.view,record.`), `model` matches the target's model or a dashboard entry's `data.models`, `from`/`to` are `YYYY-MM-DD` in the organisation's time zone, `limit` 1–200 (default 50); `400 bad_request` for a bad date, `from` after `to` or too many kinds |
| GET | `/audit/export?…&format=csv\|xlsx&sep=semicolon` | The same filters as a download `log-audit-<date>.csv` (at most 50,000 rows, `X-Export-Truncated` past that): Waktu, Pengguna, Aksi, Jenis data, Sasaran, Ringkasan, Lewat, Alamat IP, Data. Audited as `audit.exported` with the filters and the row count before the file leaves |

### Ruang coba (sandbox org)

One sandbox org per site, `<org>-coba` (code `COBA`), with demo data. It shares the site's metadata. Connector actions there are `simulated` (audited as `connector.simulated`, nothing sent). Webhooks and polls never reach it. Change sets proposed, approved, applied or reverted from it get `409 sandbox_readonly_meta`. It is not counted in plan limits or whole-database backups. A cookie `rk_org` never signs anyone in to it, and it is deleted after 30 days without a request. `/auth/me` marks it with `sandbox: true`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/sandbox` | The real org's sandbox: `{org, created_at, last_used_at, expires_at}`, or `{}` when there is none |
| POST | `/sandbox` | `{fixtures: {model: [rows]}}` (the `rangka seed` format) → `201 {org, seeded, generated_skipped}`. It creates the sandbox, makes the caller its owner, and seeds the fixtures plus 8 generated rows per company model (`x_*`). Owner of the real org only (`403 owner_required`). One per site (`409 sandbox_exists`) |
| POST | `/sandbox/reset` | `{fixtures?}`: deletes every row (members and sessions stay) and seeds again, with what `create` used when `fixtures` is left out |
| DELETE | `/sandbox` | Deletes the sandbox org and every row of it, append-only ledgers included → `204` |

From inside the sandbox these routes answer `409 sandbox_inside`. CLI: `rangka sandbox create|reset|delete --org <id> --fixtures <dir> --email <owner>`. See [contract 0052](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0052-sandbox-org-and-demo-packs.md).

### Connector secrets

Write-only ([contract 0017](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0017-connector-secrets.md)): no
answer, audit entry, change set, export or log ever holds a secret value, the owner's included. The routes are for the
org's `owner` and roles named in `config.rk` `connector_auth: [role, …]`; a `sales_rep` gets `403 forbidden`, Zafdoz and
OIDC helpers `403 ai_forbidden`. API tokens may read; writing needs a browser session or a token minted with the
`secrets:write` scope (`POST /tokens {"name": "cloud", "scopes": ["secrets:write"]}`, by a person who may manage
secrets; Rangka Cloud provisioning).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/connectors/{connector}/auth` | `{connector, org, driver, writable, fields}`; per field `field`, `label`, `secret`, `required`, `set`, and with the `db` driver `hint` (last 4 characters of a value of 16 or more), `version`, `set_by`, `set_at`. Fields that are not secret also return their `value` |
| PUT | `/connectors/{connector}/auth/{field}` | `{"value": "…"}` → `204`, for the current org. Adds a version; the previous one still verifies inbound webhooks for 24 hours. Audited as `secret.set` |
| DELETE | `/connectors/{connector}/auth/{field}` | `204`; removes every version. Audited as `secret.delete` |

### Connector field mappings (contract 0081)

For callers who may propose change sets (`meta.changesets.propose`), else `403 permission_denied`. A change to a
mapping is a change set writing `mappings/<name>.rk` in the site.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/mappings` | `{data: [{name, label, file, app, source: {connector, trigger \| action}, target, key, fields, used_by}]}`; `?connector=` filters |
| GET | `/mappings/{name}` | the entry plus `source_fields` (the trigger's `emit:` or the action's `output:` keys), `source_declared`, `target_fields` (writable fields: `name, label, type, required, unique, money, options?`), `text`, `sha`, `site_path`, `site_file` and `sample` (`{at, event}` of the newest `connector.event` of that trigger, or `null`) |
| POST | `/mappings/preview` | `{name?, mapping?, sample?}`: runs an installed mapping (`name`) or a draft (`mapping`, the parsed file) on `sample` (else the last event) as the caller, in a transaction that is rolled back. → `{problems, sample, sample_from, values, unmapped, action, match, record, errors, warnings}`; a draft with validator errors answers only `problems` |

`system.rk` `secrets.driver` decides where values live. `db` keeps them in `rk_secrets`, AES-256-GCM per org with a
data key wrapped by `RANGKA_MASTER_KEY` (`rangka keygen`); without that key writes answer `409 secrets_key_missing`.
`RANGKA_MASTER_KEY_VAULT=<transit key>` keeps that key in Vault transit instead.
`env`, `file` and `vault` are read only (`409 secrets_read_only_driver`): bind fields in `system.rk`
`connector_auth: {<connector>: {<field>: "${VAR}"}}`, per org under `connector_auth.orgs.<org>`. `vault` reads key
`VAR` of the KV secret at `secrets.path` (KV v2 `secret/data/rangka` or v1) with `VAULT_ADDR` and `VAULT_TOKEN`. An installed
connector shows `state: ready` in `/catalogue` once every required field is set.

A change set that installs a connector lists its unset required fields in `preview.requires`
(`[{connector, field, label, secret}]`). It can still be applied; the connector stays `needs_auth` until a person sets
them.

**Host connectors** ([contract 0063](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0063-services-provided-by-rangka-cloud.md) §2).
A catalogue connector with `experimental.provided_by: host` gets every auth field from the platform that runs the
kernel (Rangka Cloud), never from the owner:
- The platform names the ones it serves in `RANGKA_HOST_CONNECTORS` (comma separated). Any other host connector is
  `state: host_unavailable` in `/catalogue`, and a change set that installs it is invalid with
  `connector_host_unavailable`. With the variable set, connector secrets use the `db` driver
  (`RANGKA_SECRETS_DRIVER` unset or `db`).
- Only a token with the `secrets:host` scope (minted by an owner with a browser session) may `PUT` or `DELETE` their
  fields. Everyone else who may manage secrets, the owner included, gets `409 secret_host_provided`. A `secrets:host`
  token on any other connector gets `403 forbidden`.
- `GET …/auth` answers `provided_by: "host"`, and each field `source: "host"` without `hint` or `set_by`. Audit
  entries carry `by: host`. `/catalogue` connectors carry `provided_by` (`host` or null), and `preview.requires`
  entries `source: host`.

**Certification tiers** ([contract 0079](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0079-connector-tiers-and-environments.md) §1).
Every connector entry of `/catalogue` (and `rangka catalogue --json`) carries `tier`: `verified` (the Rangka team ran it
against the live vendor; with `verified_at`, `YYYY-MM-DD`), `community` (the default: written from a spec, never run
live by the team) or `unofficial` (an API the vendor does not sanction, such as a WhatsApp gateway that drives a
personal session). A connector declares it as `certification: {tier, verified_at, verified_by, reason}`; an unofficial
one needs a `reason` (`{id, en}`), shown to the owner before they install it. An unofficial connector also carries
`risk: {level: unofficial, reason}`, as before. The older `experimental.risk: {level: unofficial, reason}` is still
read (warning `experimental_risk_deprecated`). A change set after which the site uses an unofficial connector it did
not use before (`config.connectors` of the site or an org names it, or a flow triggers on or calls it) is risk `high`,
so only the owner approves it.

**Environments** (contract 0079 §2). A connector with a sandbox and a production host declares
`environments: [{name, label, test, values}]` and reads the values as `{env.<key>}` in its requests. Its `/catalogue`
entry carries `environments: [{name, label, test}]` and `environment` (the active one; `null` without environments).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/connectors/{connector}/environment` | `{connector, environments, active, default, set_by, set_at}`. Without a stored choice the active one is the default: the first `test: true` environment, else the first listed. `404 no_environments` for a connector without environments |
| PUT | `/connectors/{connector}/environment` | `{"environment": "production"}` → the GET body. Same callers as a secret write; a host connector only with `secrets:host`. `422 unknown_environment`. Audited as `connector.environment` `{connector, from, to}`; a company connector is untested again |

A request to a host that only another environment names is refused with `connector_environment_host_refused` (not
retried), so a run in the sandbox never reaches production; a redirect there is refused too. A flow's call is pinned to
the environment active when the flow ran (its job carries `environment`), so a retry after a switch still goes there,
and an OAuth2 refresh it makes uses that environment too. A job pinned to an environment the connector no longer
declares is refused with `connector_environment_gone` (not retried). `connector.call`, `connector.error`, `connector.simulated`
and `connector.event` audit entries carry `environment`. Keys stay one set per connector for now: after a switch, set
the keys of the new environment.

### Connector health

Whether each installed connector is working, for the org's `owner` and roles named in `config.rk` `connector_auth`
(others `403 forbidden`, Zafdoz and OIDC helpers `403 ai_forbidden`; API tokens may read). Computed from the audit trail,
the queue and the poll cursors; nothing in the answer holds a secret value
([contract 0080](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0080-connector-health-and-quota.md)).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/connectors/health` | `{org, at, connectors: [health]}`, one per installed connector, sorted by name |
| GET | `/connectors/{connector}/health` | One health plus `recent_errors` (the 20 newest `connector.error` entries of the last 7 days). Not installed → `state: disabled`, `reason: not_installed`; unknown → `404` |

A health is `{connector, label, installed, state, reason, last_success_at, last_error, window_24h, window_7d, webhooks,
polls, quota, queue}`:
- `state`: `healthy` (`ok`, `idle`), `degraded` (`errors`, `rate_limited`, `vendor_forbidden`: a 403, check the key's permissions or scopes), `failing` (at least 3 errors in 24 hours,
  an error rate of 50 % or more, and the newest outcome an error), `needs_auth` (`vendor_refused`: HTTP 401 or a
  refused mail login; `oauth2_refresh_failed`; only while nothing worked and no key changed since), `not_configured` (`keys_missing`) or `disabled` (`not_installed`,
  `host_unavailable`, `untested`, `sandbox`). A refused webhook never changes it.
- `last_error` and each recent error: `{at, code, action, trigger, status, message}`, the message scrubbed again with
  the org's current keys and cut to 300 characters.
- `window_24h` and `window_7d`: `{calls, errors, error_rate, rate_limited, p50_ms, p95_ms}`, counting attempts. Refused
  webhooks, untested runs, truncated polls and unconfirmed webhooks are not errors here; `rate_limited` counts 429s; latency is over successful calls.
- `webhooks` (null without a `via: webhook` trigger): `{received_24h, refused_24h, last_at}`.
- `polls`: `[{trigger, every_s, last_run_at, last_state, next_run_at, cursor_at, cursor_age_s}]` for the polled triggers.
- `quota` (null without `limits:`): `{rate, note, limit, used_peak_24h, near}`. `limit` is `{count, per}` when
  `limits.rate` starts with a plain limit (`120/minute`, `1 requests/s`, `5000 per day`), else null; `used_peak_24h` is
  the most calls in one such period over the last 24 hours; `near` from 80 %.
- `queue`: `{pending, failed_7d}` call and poll jobs still queued, and those dead-lettered in the last 7 days.

`connector.call` audit entries carry `duration_ms`; `connector.error` entries carry the vendor's `status` and
`duration_ms` when a request was sent. When a connector that worked before has its keys refused (a failed OAuth2
refresh, a vendor 401, a refused mail login), the owner gets the notice `kernel.connector.needs_auth`, at most once
a day per connector (site time zone). A key that is simply missing raises nothing.

**Account hosts** ([contract 0082](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0082-connector-account-hosts.md) §5).
A connector whose `hosts:` has a pattern such as `'{auth.subdomain}.zendesk.com'` takes the account part from that
non-secret field (a host field):
- `PUT …/auth/<host field>` checks the value against the pattern (one DNS label unless the pattern allows `labels: 2..4`;
  letters, digits and `-`; no `xn--`; a whole public host name for `any_domain`) and answers `400 account_host_invalid`
  otherwise. A different value than the one stored deletes every secret field of the connector for the org (audited
  `secret.delete` with `reason: account_host_changed`): the keys of one account never go to another.
  `DELETE …/auth/<host field>` deletes them too.
- `PUT …/auth/<secret field>` while a host field is unset answers `409 account_host_first`.
- `GET …/auth` answers `account`, a fingerprint of the account the keys are for (null without host fields). A
  `PUT …/auth/<secret field>` of such a connector sends it back: `{"value": "…", "expect_account": "<account>"}`.
  Without it the answer is `428 account_expected`; when the host changed since the GET, `409 account_host_changed`
  and nothing is stored.
- Each secret is bound to the account it was entered for (the host fields, and a tenant named in `auth.token_url`).
  A call sends it only while those fields still hold the same values, read uncached for each request; otherwise the
  call is `connector_needs_auth`. An OAuth2 refresh that finishes after the account changed stores nothing.
- `/catalogue` connectors list `hosts` with the patterns as text, and `host_risk: "any_domain"` when keys may go to a
  domain the owner types.

### Connector OAuth consent

[Contract 0090](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0090-connector-oauth-consent.md): a
connector with `auth.consent` connects from the Console's **Sambungkan** button instead of pasted tokens. The kernel
sends the browser to the vendor's consent screen with a one-use state (10 minutes, bound to the person and the org)
and a PKCE S256 challenge, exchanges the code at the connector's `token_url` (a declared host only) and stores
`access_token`, `refresh_token` and `expires_at` as secrets of the org (`db` driver).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/connectors/{connector}/oauth` | `{supported, app: {source, name} \| null, connected, account, scopes, connected_at, connected_by, via, redirect_uri, revocable, driver_writable}`. Same access as `GET …/auth`; nothing in it is a credential |
| POST | `/connectors/{connector}/oauth/start` | `{return_to?}` → `{authorize_url, expires_at}`. A person with a browser session who may manage secrets (API tokens and helpers `403`). 10 starts per person, then one every 30 s (`429 rate_limited`). `409`: `consent_unsupported`, `oauth_app_missing`, `issuer_not_https`, `secrets_read_only_driver`, `secrets_key_missing`, `secret_host_provided`, `consent_field_missing`, `pkce_required` (a client without secret and `pkce: false`); `502 oauth_unavailable` |
| GET | `/connectors/oauth/callback` | The redirect URI (`auth.issuer` + this path, https only). Always `302` to `return_to` (a `/console/` or `/app/` path, else `/console/#/connectors`) with `oauth=connected`, or `oauth=error&code=<code>`, and `connector=<name>`: `invalid_state`, `signed_out`, `forbidden` (no longer owner or `connector_auth`; the state is kept), `consent_denied`, `provider_error`, `issuer_mismatch` (also a missing `iss` when the connector declares `issuer`), `app_changed`, `account_changed`, `exchange_failed`, `oauth_unavailable`, `secret_host_refused`, `rate_limited`. The request log prints it without its query |
| DELETE | `/connectors/{connector}/oauth` | `{revoked}`: revokes at `auth.consent.revoke_url` (best effort), then deletes the tokens. Audited as `connector.oauth_disconnected` |

The OAuth app (client id and secret) is, in this order: the connector's own `client_id` / `client_secret` set for the
org; the installation's app named by `auth.consent.app`, from `RANGKA_OAUTH_APP_<APP>_CLIENT_ID` and
`RANGKA_OAUTH_APP_<APP>_CLIENT_SECRET`, else `system.rk` `oauth_apps.<app>: {client_id, client_secret: "${VAR}",
connectors?}`; the host's app (`RANGKA_OAUTH_HOST`, `RANGKA_OAUTH_HOST_TOKEN`, `RANGKA_OAUTH_HOST_APPS`), whose client
secret stays at the host: the kernel keeps the state and the PKCE verifier, the host exchanges the code (a one-time
`handoff` on the callback), refreshes and revokes. Company connectors (`x_`) use their own app only. The refresh uses
the app that obtained the token; a pasted `client_id`, `client_secret`, `access_token` or `refresh_token` makes the
tokens the owner's own again. Audit: `connector.oauth_connected`, `connector.oauth_failed`,
`connector.oauth_disconnected`, never a token, code or state. `/catalogue` connectors carry `consent: {app,
connected}` (null without `auth.consent`), and a consent connector needs auth until it holds a token.

### Members

For the host that decides who is a member (Rangka Cloud), keyed by the upstream provider's subject
([contract 0043](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0043-member-api.md)). Only an API token
with the `members:write` scope reaches these routes; a browser session, the owner's included, or a token without the
scope gets `403 forbidden`. An owner mints it with their own browser session, and it acts in that owner's organisation:

```http
POST /api/v1/tokens
{"name": "cloud-members", "expires_in_days": 0, "scopes": ["members:write"]}
```

A non-owner minting it gets `403 forbidden`; a token never mints a token (`POST /tokens` from any token is `403 forbidden`). The token reaches only these two routes: anything else answers `403 scope_limited`. Rotate by minting a new token and deleting the old.

| Method | Path | Notes |
| --- | --- | --- |
| PUT | `/members/{upstream}/{subject}` | `{email, name?, role, outlets?}` → `200 {user_id, created}`. Creates the person without a password when new, links `{subject}` of upstream `{upstream}` (an `auth.upstream` id), and sets the role and outlets in the token's organisation; omitted `outlets` keep a member's outlets. A changed e-mail of a linked subject updates the account. A real change of role or outlets revokes the person's sessions and tokens in this organisation. Audited as `member.upsert` |
| DELETE | `/members/{upstream}/{subject}` | `204`, also when the subject is unknown or not a member here. Removes the membership in the token's organisation and revokes the person's sessions and tokens there; the account and the link stay. Audited as `member.remove` |

Each call is one transaction and refuses before it writes: `404 unknown_upstream`, `409 owner_protected` (an owner of any organisation is
never created, changed or removed here), `422 unknown_role` (also `owner`), `422 unknown_outlet`, `422 bad_request`
(body or e-mail), `409 identity_conflict` (the e-mail's account is linked to another subject at that provider), `409 account_elsewhere` (the e-mail's account has a membership in another organisation, or an e-mail change for an account another organisation also holds),
`409 email_taken`, `403 plan_limit` (a new person past the plan's `users` limit).


`GET /metrics` (outside `/api/v1`) is the installation's metrics in the Prometheus text format, for the operator's
scraper: it answers only when `RANGKA_METRICS_TOKEN` is set and sent as `Authorization: Bearer <token>` (else `401`),
and `system.rk observability.metrics` is not `false` (else `404`, as without the token).
OTLP export of traces and metrics is turned on with `RANGKA_OTLP_ENDPOINT` ([contract
0131](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0131-error-log-job-monitor-and-telemetry.md) §3,
§4).
## Company SSO and SCIM

[Contract 0096](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0096-enterprise-identity.md). The settings
routes take the organisation owner's browser session only (any token: `403 forbidden`).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/sso` | Settings, the SP values for the provider (`sp.entity_id`, `sp.acs_url`, `sp.metadata_url`, `sp.certificate`, `sp.certificate_regenerated_at`: set when the kernel made a new SP key pair after a restore, until acknowledged), `scim.url`, the SCIM tokens (never their values), the roles to map, and `idp_cert_info[{subject, issuer, not_before, not_after, sha256, expired}]` per provider certificate (contract 0153 §7) |
| PUT | `/sso` | `{enabled, label, idp_entity_id, idp_sso_url, idp_certs[], metadata_url, attr_email, attr_name, attr_groups, role_map[{group, role}], require_group, jit, jit_role, domains[], sso_required, scim_role}` (`require_group`, contract 0153 §5: no matching group refuses with `403 sso_no_group` and ends a linked non-owner's membership); `422 bad_request` names the `field`. Turning `sso_required` on ends the password sessions of non-owners. Audited as `sso.updated` (key names, never certificates) |
| DELETE | `/sso` | Settings and SCIM tokens go; identity links stay |
| POST | `/sso/sp-key/ack` | The provider has the regenerated SP certificate: clears `sp.certificate_regenerated_at` → `204`. Regeneration and acknowledgement are audited (`sso.sp_key_regenerated`, `sso.sp_key_acknowledged`) |
| POST | `/sso/metadata` | `{xml}` or `{url}` (https, public addresses only) → `{idp_entity_id, idp_sso_url, idp_certs}`; saves nothing |
| POST | `/sso/scim-tokens` | `{name, expires_in_days?}` → `201 {id, token}` (`rks_…`, shown once) |
| DELETE | `/sso/scim-tokens/{id}` | Revoke |

Browser routes (not under `/api/v1`): `GET /auth/saml/{org}/metadata` (SP metadata XML), `GET /auth/saml/{org}/login?to=`
(SP-initiated sign-in; rate limited per address), `POST /auth/saml/{org}/acs` (HTTP-POST binding; IdP-initiated
responses are refused; only responses the provider signed count against the organisation's limit),
`POST /auth/saml/{org}/link {to, password?}` → `{location}` (a member links their account from a password, sign-in-link
or upstream session at most 10 minutes old, or with their password; never from a SAML session; owners always give the
password: else `403 reauth_required`; wrong passwords: 5 per 15 minutes per account and 10 per address, then
`429 too_many_attempts`). A passwordless account that another organisation also holds cannot be linked (contract 0096
§3.2 lists what the owners do instead). `GET /auth/providers?org=` lists `saml: [{org, label, href}]` for that one
organisation (default: the last-used one, else the site's), never every organisation; the label is the owner's or
`SSO`, never the organisation's name, and an organisation without SAML answers like an unknown one.

LDAP / Active Directory ([contract 0153](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0153-ldap-sign-in-and-saml-group-gate.md)),
same owner-only rule:

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/sso/ldap` | `{saved, settings, roles, plaintext_allowed, login_url}`; `settings.bind_password_set`, never the password |
| PUT | `/sso/ldap` | `{enabled, label, url, start_tls, ca_cert, bind_dn, bind_password?, user_base, user_attr, user_filter, attr_id, attr_email, attr_name, attr_groups, group_base, nested, role_map[{group, role}], require_group, jit, jit_role, domains[], required}`. `bind_password` is write-only (left out keeps it, `""` clears it) and sealed; without `RANGKA_MASTER_KEY` `422 secret_key_missing`. `ldap://` without `start_tls` is `422` (field `url`) unless the kernel runs with `RANGKA_LDAP_PLAINTEXT=dev`. Audited `ldap.updated` |
| DELETE | `/sso/ldap` | Settings and sealed password go; identity links stay. Audited `ldap.removed` |
| POST | `/sso/ldap/test` | `{username?}` → `{ok, found?, user?: {dn, email, name, groups[{dn, name}], role, disabled}}`; a directory failure is `422 ldap_unavailable` with `step`. Service account only; 1 per second per organisation |

Browser routes: `POST /auth/ldap/{org}/login {username, password, to?}` (`Content-Type: application/json` only, else
`415`) answers like `POST /auth/login` (`{user, location}` with the session cookie, or `{step}` for the second step);
refusals `401 bad_login`, `429 too_many_attempts` (the password throttle, keyed by organisation and user name),
`429 rate_limited`, `403 ip_not_allowed`, `403 sso_no_group`, `403 sso_not_member`, `403 sso_link_required`,
`503 ldap_unavailable`, `404 sso_unavailable`. `POST /auth/ldap/{org}/link {username, directory_password, password?}`
→ `204` links the signed-in member's account under the SAML link rules. LDAP sessions (`method: ldap`) stay in their
organisation. `GET /auth/providers?org=` adds `ldap: [{org, label, href}]` only when that organisation has it on.

SCIM 2.0 at `/scim/v2` with `Authorization: Bearer rks_…`: `ServiceProviderConfig`, `ResourceTypes`, `Schemas`,
`Users` (GET with `filter` `userName|externalId|emails.value eq "…"`, POST, GET/PUT/PATCH/DELETE `/{id}`) and `Groups`
(one per role except `owner`; GET, PATCH and PUT members). SCIM sees only the people it provisioned and members no other organisation holds, in `Users` and in group `members` alike. `active: false` and DELETE end the membership and revoke the
person's sessions and tokens there. Owners and other organisations' people are invisible; rate limit 10 per second per
token (`429` with `Retry-After`).

## Connector webhooks and calls

The connector runtime ([contract 0002](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0002-connector-runtime-and-ports.md)).
These routes are not under `/api/v1` and need no sign-in: the org's connector secrets verify each request.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/hooks/{org}/{connector}/{trigger}` | A `via: webhook` trigger. The body is read as the trigger's `body:` declares (`json` object or array, `form` urlencoded or multipart text fields, `text`, `none`; contract 0086). `verify.signature` is an HMAC (or an ECDSA / RSA public-key signature) over the raw body, canonical lines or a `message:` template (`{timestamp}.{body.raw}`, `{request.url}{form.sorted}`), found in a header (with `prefix` or `parse` for `t=..,v1=..`) or a body field, with an optional `max_age` window and `replay` store; `verify.header` + `verify.equals` a shared token; `verify.field` + `verify.equals` a body value. Every accepted version of the key is tried in constant time. Every declared check must pass; a `verify:` that declares no usable check refuses every request. Missing, wrong, stale or replayed → `401`; a body that does not parse → `400`. Body limit 1 MB. Each item of `for_each` is mapped with `emit` (which also sees `headers`, `query` and `received_at`) and starts the installed flows with `on: <connector>.<trigger>`; the same emitted event again starts nothing. A POST `handshake:` (Microsoft Graph `validationToken`, Slack `url_verification`) is answered with its declared status, content type and body |
| GET | `/hooks/{org}/{connector}/{trigger}` | A GET `handshake:` (Dropbox `challenge`) or `verify.challenge` (Meta's `hub.verify_token`): the right request echoes the value, a wrong one is `401`, a trigger without either is `405`. Every hook answer carries `X-Content-Type-Options: nosniff` and `Cache-Control: no-store` |
| POST, GET | `/hooks/{connector}/{trigger}` | The same for the site's default org |

A flow's `call: <connector>.<action>` (or a port such as `payment.qris.create`, mapped by `system.rk` `ports:`)
queues a `call` job holding the action, input, org and connector, never the rendered request. The job renders the
request in memory, sends it and maps `output:`; it retries per the action's `retry:` and is discarded (dead letter)
when retries run out or the status is not retried. A request that carries a secret goes only over https to a host in
`hosts:` (else the hosts the connector's own URLs name), or to an account host pattern resolved with the org's own
value ([contract 0082](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0082-connector-account-hosts.md)),
and follows redirects only to the same host; anything else fails with `secret_host_refused` and nothing is sent. A URL
that writes a pattern is refused the same way when the org's value does not fit it, secret or not. A host from an
`any_domain` pattern is dialled through the public egress policy whatever `RANGKA_CONNECTOR_EGRESS` says
(`connector_host_private` when it resolves to an internal address). `connector.call` and `connector.error` audit
entries carry `host`, the resolved host. Without its keys a call fails with `connector_needs_auth`, at
once. Before audit entries, job errors and stored responses are written, every active secret value of that org and
connector (plain, base64, URL-encoded) is replaced with `[redacted:<field>]`; stored responses are cut to 4 KB.
A failed call can be sent again with `POST /api/v1/system/jobs/{id}/replay` (above).

A `via: poll` trigger names one of the connector's `action:`s. Every `every:` (`5m` by default, `1m` at least) the
scheduler queues one `poll` job per trigger that an installed flow listens to. The slot is aligned to `every`, so
several kernel instances never poll twice. The job sends the action with `input:`, whose values are CEL over `cursor`
(the stored cursor, `null` on the first poll) and `settings`. Its answer (after `output:`) goes through `for_each` and
`emit` like a webhook body, with the same dedupe. The next cursor comes from `cursor:` (CEL over the answer) and is
stored per org in `rk_poll_cursors`. A connector without its keys is skipped (`{"skipped": "needs_auth"}`), not
dead-lettered. A failed poll is not retried: the next slot is the retry.

```yaml
triggers:
  - name: new_orders
    via: poll
    every: 5m
    action: list_orders
    input: {since: cursor, limit: "50"}
    cursor: next_cursor
    for_each: orders[]
    emit: {order_id: item.id, phone: item.phone}
```

`each:` sends the action once per item, such as per outlet. On every poll the kernel first calls `each.action`
(without input). `each.items` (CEL over its answer) is the list, and each item is bound under `each.as` in `input:` and
`emit`. `each.key` (CEL over the item) keys the item's own cursor.

```yaml
    each: {action: list_outlets, items: outlets, as: outlet, key: outlet.id}
    input: {outlet_id: outlet.id, since: "cursor != null ? cursor : today()"}
    cursor: "size(payments) > 0 ? max(payments.map(p, p.created_at)) : null"
```

`auth.type: basic` sends the first secret field as the user name. `auth.type: oauth2` obtains `access_token` at
`auth.token_url` when it is missing or a minute before `expires_at`, and once more when the vendor answers 401
(contract 0084). `auth.grant` is `refresh_token` (the default: the owner's refresh token), `client_credentials` or
`jwt_bearer` (an RS256 assertion signed with a service-account key); `scope`, `audience`, `resource`, `client_auth`
(`post`, `basic`, `none`), `token_body` (`form`, `json`), `token_params`, `token_headers`, `token_sign` and
`token_response` shape the token request and read its answer. A token the endpoint refuses is removed, so the
connector needs auth again (`connector.needs_auth` in the audit trail); an endpoint that is down or answers 429 or 5xx
fails the call with `oauth2_token_unavailable`, retried, and keeps the token. Under the `env`, `file` and `vault`
drivers the token lives in the kernel's memory only.

```yaml
auth:
  type: oauth2
  grant: client_credentials
  token_url: 'https://login.microsoftonline.com/{auth.tenant}/oauth2/v2.0/token'
  scope: https://graph.microsoft.com/.default
  fields:
    - {name: tenant, label: {id: Tenant ID}}
    - {name: client_id, label: {id: Client ID}}
    - {name: client_secret, label: {id: Client secret}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
```

A mail connector (contracts 0068, 0091) logs in with `mail.password` by default. With `mail.auth: xoauth2` or
`oauthbearer` the connector is `auth.type: oauth2` and the kernel sends its `access_token` for `mail.username` over
SASL (IMAP `AUTHENTICATE`, POP3 `AUTH`, SMTP `AUTH`), only over TLS. A refused login refreshes the token once and tries
again; a second refusal drops the token, audits `connector.needs_auth` with code `mail_oauth_refused` and fails
`connector_needs_auth`. The validator reports `mail_oauth_invalid` for a connector that is not oauth2, lacks a secret
`access_token` or `mail.username`, or still sets `mail.password`.

## Outbound webhooks

Signed POSTs of record events to a system the business runs, without a connector
([contract 0092](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0092-outbound-webhooks.md)). Only the
org's owner reaches these routes; Zafdoz and OIDC helpers get `403 ai_forbidden`, PIN sessions `403`. Reads take an
owner's session or API token; writes take an owner's browser session or a token with the `webhooks:write` scope.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/api/v1/webhooks` | `{data, catalogue, roles, secrets_ready}`: every subscription (owner-made `wh_…` and the `site.<name>` ones `system.rk` declares), what can be subscribed, the roles a payload can follow |
| POST | `/api/v1/webhooks` | `{label?, url, events, role, filter?, rate_per_minute?}` → `201` with `secret_value`, the only time the secret is shown. `409 secrets_key_missing` without `RANGKA_MASTER_KEY`; `422 {errors: [{field, code, message}]}` |
| GET, PATCH, DELETE | `/api/v1/webhooks/{id}` | A declared one changes only `enabled` (`409 webhook_declared`). Turning one back on resets its failure count |
| POST | `/api/v1/webhooks/{id}/secret` | New secret (`secret_value`); the old one still signs for 24 hours. For a declared one, the first call activates it |
| POST | `/api/v1/webhooks/{id}/confirm` | A declared one whose `system.rk` declaration changed since this org activated it sends nothing (`declaration_changed: true`, owner notified) until the owner confirms here. It and a declared one's first `/secret` take `{expect_declaration}`, the `declaration_hash` from `GET`; a stale one is `409 declaration_changed` |
| POST | `/api/v1/webhooks/{id}/test` | Queues one `webhook:test` delivery → `202` |
| GET | `/api/v1/webhooks/{id}/deliveries` | The log, newest first (`?status=`, `?limit=` ≤ 200); `/deliveries/{msg}` adds the body, attempts and the first 1 KB of the last answer (scrubbed) |
| POST | `/api/v1/webhooks/{id}/deliveries/{msg}/redeliver` | Sends the same body again with the same `webhook-id` |

- **Events**: `<model>.created|updated|submitted|cancelled|deleted`, `<model>.*`, and `custom:<name>` from a flow's
  `emit:` step. Every write is offered in its own transaction, including writes made by flows and imports. Ordering is
  not guaranteed.
- **Payload**: `{id, type, timestamp, org, webhook, data: {model, name, op, record}}`. `id` is the idempotency key and
  equals the `webhook-id` header. The record is redacted for the subscription's `role` (an event that role may not read
  is not sent; fields hidden from it are dropped), and over 256 KB the record is `null` with `truncated: true`. The
  optional `filter` is CEL over that record without function calls.
- **Signature** ([Standard Webhooks](https://www.standardwebhooks.com/) v1): `webhook-id`, `webhook-timestamp`,
  `webhook-signature: v1,<base64 HMAC-SHA256 of "id.timestamp.body">`, keyed with the base64 bytes after `whsec_`.
  Refuse timestamps more than 5 minutes off and ids you have processed.
- **Delivery**: https to a DNS name only; the address is checked when the connection is dialled (loopback, private,
  link-local and metadata addresses are refused, DNS rebinding included; `RANGKA_CONNECTOR_EGRESS_ALLOW` opens a CIDR);
  no redirects; 10 s timeout. 8 attempts over about 11 hours (30 s, 2 min, 10 min, 30 min, 1 h, 3 h, 6 h), at most
  `rate_per_minute` per minute and 1,200 per org (waits are not attempts). 10 failed deliveries in a row, or more than
  10,000 waiting, turn the subscription off and tell the owner (`kernel.webhook.disabled`). One write makes at most
  1,000 deliveries (`webhook.capped`). In a ruang coba nothing is sent (`simulated`).

`system.rk` may declare subscriptions for the site; each stays inactive in an org until its owner creates the secret:

```yaml
webhooks:
  - name: gudang_pusat
    url: https://wms.contoh.id/rangka/events
    events: [sales_invoice.submitted, sales_invoice.cancelled]
    role: gudang
```

## AI chat

The embedded assistant Zafdoz (contract 0020). The kernel relays the chat to the rangka-ai sidecar set with
`--ai-url`, giving it a 10-minute token that acts as the signed-in person over MCP. Zafdoz reads and proposes change
sets; it never approves, applies or writes records.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/ai/chat` | `{message, history: [{role: user\|assistant, text}], context: {route, title, model, record}}` → `text/event-stream` |

- History keeps the last 20 turns and at most 8,000 characters (oldest dropped first). Another role → 400 `bad_request`.
- `404 not_found` when no sidecar is configured, `403 ai_disabled` when `config.ai.enabled` is false, `403 ai_forbidden`
  for an assistant token.
- Per person: one chat at a time (`429 ai_busy`), 30 chats per 10 minutes (`429 ai_rate_limited`).
- The stream passes the sidecar's events through: `text {delta}`, `tool {name, summary}`, `changeset {id, title,
  risk, status}`, `escalate {reason}`, then `done {}` or `error {code, message}`. The kernel itself ends the stream
  with one `error` event when the sidecar is down or refuses the request (`ai_unavailable`, or `bad_request` when it
  rejects the body) and after 120 seconds (`ai_timeout`).
- `GET /meta` has `features.ai: true` when the sidecar answered `GET /healthz` within the last 30 seconds and
  `config.ai.enabled` is not false.
- Each chat writes one audit entry of kind `ai.chat` with the tools used, change set ids, duration and outcome; the
  message text is not stored.

```text
event: tool
data: {"name":"rangka_query","summary":"Membaca 20 faktur"}

event: text
data: {"delta":"Ada 20 faktur bulan ini."}

event: done
data: {}
```

## Auth

`POST /auth/login`, `POST /auth/logout`, `GET /auth/me` (user with outlets, every org membership, the current org),
`POST /auth/org {"org": "<id>"}` (switch a browser session to another org of the user; tokens have a fixed org: 400
`org_fixed`; a password session into an org whose `auth.password` or SSO-required setting refuses this member's password: 403 `password_disabled`;
a password session without the second step into an org where the role must use two-factor: 403 `two_factor_required`;
a SAML session: 403 `sso_session_pinned`), and the OIDC endpoints in [Rangka ID](/concepts/rangka-id).

### Password policy and login protection

[Contract 0099](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0099-password-policy-and-login-protection.md).
Every password try (`POST /auth/login`, the OAuth form, a second-step code, a wrong current password) is counted in
Postgres under three keys made from the typed email and the client address: the pair (delays after 3 failures, locked at
the 5th), the address (30 failures in 15 minutes) and the account (10 failures, from at least two addresses). Locks last
15 minutes and double up to 4 hours. A refused try answers **`429 too_many_attempts`** with `Retry-After`, the same for an
unknown email and a real one. A browser that finished a full sign-in keeps `rk_known` (180 days; `__Host-rk_known` on
https) and passes every lock for that account (not the pair's delays); a password change, a two-factor reset and
signing out everywhere revoke it. `/system/status` `capabilities.auth.untrusted_forwarding` turns true when requests
carry `X-Forwarded-For` while `RANGKA_TRUSTED_PROXIES` is empty. A password that is set (`POST /auth/link`, `POST /api/v1/me/password`) needs `auth.password_min_length` characters
(default 12; `422 weak_password`) and, with `auth.breached_passwords`, is checked against known leaks (`422
breached_password`; the online check sends only 5 hex characters of the SHA-1 and fails open). `GET /auth/providers`
adds `password_min_length`.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/api/v1/me/password` | `{current, password}` from a browser session → `204`; ends every other session of the account. `401 bad_login`, `409 no_password` (upstream only), `422 weak_password`, `422 breached_password`, `429 too_many_attempts` |
| DELETE | `/api/v1/members/{user_id}/lock` | An owner with a browser session unlocks a member's sign-in → `204`, audited `auth.unlocked`; `403 unlock_elsewhere` when the account belongs to an organisation where the caller is not an owner |
| POST | `/api/v1/me/sign-out-everywhere` | Ends every session of the caller (this one too) and revokes their `rk_known` → `204`; API tokens keep working |

### Sessions and IP allowlist

[Contract 0114](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0114-sessions-and-ip-allowlist.md). A
session records its last client address (`RANGKA_TRUSTED_PROXIES` aware), browser and last use (written at most once a
minute). An ended session answers **`401 unauthenticated`** at its next request, and an open `GET /api/v1/events`
stream of that session (or of a deleted API token) ends at once with `event: session_end` (`data: {}`); every stream
also re-checks its credential each heartbeat (15 s). The session routes need a browser session (`403 forbidden` for
tokens, PIN sessions and devices).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/api/v1/me/sessions` | `{sessions: [{id, current, method, system, pending, two_factor, browser, os, device, ip, created_at, last_seen_at, expires_at, org: {id, name}}]}`: every unexpired session of the account in every organisation, this one first, then the most recently used; at most 200. `id` is 16 hex characters; `browser` is `Edge`, `Opera`, `Samsung Internet`, `Chrome`, `Firefox`, `Safari`, `curl` or `""`; `os` is `Android`, `iPhone`, `iPad`, `Windows`, `macOS`, `ChromeOS`, `Linux` or `""`; `device` is `{id, name}` for a PIN session |
| DELETE | `/api/v1/me/sessions/{id}` | Ends one session → `204` (this one too: the cookie is cleared); `404 not_found`. Audited `auth.session_ended` |
| POST | `/api/v1/me/sessions/end-others` | Ends every other session of the account → `200 {ended}`; audited `auth.sessions_ended` |
| DELETE | `/api/v1/members/{user_id}/sessions` | An owner with a browser session ends every session of a member (not themselves: `403`), in every organisation, and revokes their `rk_known` → `200 {ended}`; API tokens and paired devices stay. Audited `auth.member_sessions_ended`, notice `kernel.auth.sessions_ended` to the member |
| GET | `/api/v1/ip-allowlist` | An owner with a browser session: `{roles: [{role, ranges, updated_by, updated_at}], address}` (`address`: the caller's address as the kernel sees it) |
| PUT | `/api/v1/ip-allowlist` | `{roles: {"<role>": ["203.0.113.0/24", "198.51.100.7", "2001:db8::/32"]}}` replaces the whole list (a role absent or `[]` has no limit) → the new list. `422 bad_ip_range` (`error.entry`), `422 unknown_role`, `422 too_many_ranges` (32 per role), `409 ip_allowlist_locks_out` when the list would refuse the owner saving it from their address. Audited `auth.ip_allowlist_changed` |

A member whose role has a list in the organisation is served only from an address in it (in every such list when they
hold several roles): any other request with their session, PIN session, API token or OIDC token answers **`403
ip_not_allowed`** with `error.address`, over REST, MCP and `/auth/me`, and an open event stream closes at its next
heartbeat. A password sign-in from outside is refused with the same 403 after the password is checked (no session is
opened), and so is `POST /auth/org` into such an organisation. Dev-open and the chat relay's per-chat token are not
limited. `GET /api/v1/team` and `GET /api/v1/orgs/{id}/members` add `sessions` (full sessions open now); `GET
/api/v1/me/security` adds `network: {restricted, address}`; `/system/status` `capabilities.auth.ip_allowlist` is `true`.

### Impersonation (Lihat sebagai)

[Contract 0152](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0152-impersonation-for-support.md). An
owner with a browser session views the app as a member who is not an owner (never themselves), for 5 to 120 minutes,
read only unless `writes` is asked for. The owner's own session carries the view; `GET /auth/me` answers it as
`impersonation: {id, org, user_id, user_email, user_name, by_kind, by_email, by_name, reason, writes, grant_id,
started_at, expires_at, ended_at, ended_by, end_reason, writes_made, refused, active}` (null outside a view), with the
member as `user`.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/api/v1/impersonations` | `{user_id, reason, minutes?, writes?}` → `201 {impersonation}`. `403 impersonation_needs_session` (token, PIN, system session), `403 owner_only`, `403 impersonation_target` (an owner, oneself), `404 not_found`, `400 invalid` (no reason, minutes outside 5 to 120), `409 impersonation_chain`. Audited `impersonation.started`; notice `kernel.auth.impersonation_started` to the member |
| GET | `/api/v1/impersonations` | Owner: `{data}` newest first; `?active=true`, `?user_id=` |
| POST | `/api/v1/impersonations/{id}/end` | Owner ends any active view → `200 {impersonation}`; `404` when none is active |
| DELETE | `/api/v1/impersonation` | The impersonator ends their own view → `204` (a support session's cookie is cleared); `404 not_impersonating` |
| GET | `/api/v1/me/impersonations` | Who viewed the app as the caller in this organisation, newest 50 |
| GET | `/api/v1/support-grants` | Owner: `{data: [{id, granted_by, note, writes, created_at, expires_at, revoked_at, revoked_by, active}], host}` |
| POST | `/api/v1/support-grants` | Owner, browser session: `{hours?, writes?, note?}` (1 to 168 hours, default 24) → `201 {grant}`. Audited `support.granted` |
| DELETE | `/api/v1/support-grants/{id}` | Revokes it and ends the support views open under it → `204`. Audited `support.revoked` |
| POST | `/auth/impersonation` | `{code}` from the host's link → the support session's cookie and `{user, impersonation}`; `401 impersonation_code_invalid` (used, older than 5 minutes, grant gone) |

The hosting side, with `X-Rangka-Internal` (contract 0040 §1): `GET /_rangka/support-grants?org=`, `POST
/_rangka/impersonations {org, grant, user_id | email, by_email, by_name?, reason, minutes?, writes?}` → `201
{impersonation, code, code_expires_at, link}` (`403 support_not_granted`, `403 support_writes_not_granted`), `DELETE
/_rangka/impersonations/{id}?org=`.

While a session views as a member, reads pass with the member's rights; writes answer **`403
impersonation_read_only`**. With `writes`, only the member's work passes (records, attachments, comments,
assignments, saved views, bulk edits, imports, restoring from Sampah, flows and script endpoints), each audited
`impersonation.write`; the rest (approval decisions, change sets, tokens, devices, team, settings, connectors, the
assistant chat, switching organisation) answers **`403 impersonation_forbidden`**, as do the reads of the member's own
security (`/api/v1/me/security`, `/me/sessions`, `/me/passkeys`, `/me/push`, `/api/v1/integration-keys`). MCP lists and
calls only its read-only tools (`-32001`, `data.code impersonation_read_only`). Every audit entry of the view carries
`data.impersonation: {id, by, kind}`, record versions carry `impersonator`, and `?actor=` on the audit log matches the
impersonator too.

### Two-factor sign-in

[Contract 0100](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0100-two-factor-sign-in.md). TOTP (RFC 6238,
SHA-1, 6 digits, 30 s, ±1 step), enforced by `system.rk` `auth.two_factor` (`off`, `optional`, `owners` (default),
`everyone`) and `auth.two_factor_roles`. A password sign-in that needs the second step answers `200 {"step":
"two_factor"}` or `200 {"step": "two_factor_enrol"}` and sets a pending `rk_session` (10 minutes) that only the routes
below accept; every other route treats it as no session. A full password session that never passed the second step,
of a person who now must use it (opened before the upgrade, before a promotion, before a role joined
`two_factor_roles`), is turned into such a pending session and answered **`401 two_factor_required`** with
`error.step` (`two_factor_enrol` or `two_factor`).

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/auth/two-factor/verify` | `{code}`: a 6-digit code or a recovery code → `200 {user, recovery_left?}` and a new full session. `401 two_factor_invalid` (the 5th ends the pending session), `401 two_factor_expired`, `429 too_many_attempts`, `503 two_factor_key_missing` (a sealed secret and no or another `RANGKA_MASTER_KEY`). A code works once |
| POST | `/auth/two-factor/enrol` | `{password?, enrol_code?, email_code?}` → `{secret, uri, qr}` (base32, `otpauth://` URI, PNG data URI). The password only from a full session. From a pending session: the enrolment code an owner or the operator handed over after a reset, owed until an enrolment is confirmed (`403 enrol_code_required`, `422 enrol_code_invalid`, `403 enrol_code_expired` after 72 hours until a new reset), else, when the kernel mails (SMTP), a mailed code (`202 {step: "email_code", to}`, then `{email_code}`; `422 email_code_invalid`; `502 mail_unavailable`; at most 3 mails per account per hour, then `429`), else, for a session held because it never passed the second step, the current password (`403 password_required`, `401 bad_login`). `403 two_factor_off`, `409 two_factor_enabled`, `401 bad_login` |
| POST | `/auth/two-factor/confirm` | `{code}` → `{recovery_codes}` (10, shown once); from a pending session also `{user}` and a full session. `422 two_factor_invalid`. Every confirmation sends the notice `kernel.auth.two_factor_enabled` to the person, and to the other owners when the person is an owner, with the time and the address |
| GET | `/api/v1/me/security` | `{two_factor: {mode, available, enabled, required, confirmed_at, recovery_left, passkey}, password: {min_length, can_change, breached_check}, passkeys: {on, available, rp_id}}` |
| DELETE | `/api/v1/me/two-factor` | `{code}` → `204`; `403 two_factor_required` when the person must use it |
| POST | `/api/v1/me/two-factor/recovery-codes` | `{code}` → `{recovery_codes}`; the old codes stop working |
| DELETE | `/api/v1/members/{user_id}/two-factor` | An owner resets a member (not themselves) → `200 {enrol_code, expires_in}` (the one-time code the member needs to enrol again, 72 hours; hand it over yourself), ends the member's sessions, revokes their `rk_known`, audited `auth.two_factor_reset`, notice `kernel.auth.two_factor_reset` to the member. `403 two_factor_reset_elsewhere` when the account belongs to an organisation where the caller is not an owner |

`GET /api/v1/orgs/{id}/members` and `GET /api/v1/team` report `two_factor` (a confirmed enrolment) and `locked`;
`/system/status` `capabilities.auth` adds `two_factor`, `two_factor_roles`, `password_min_length` and
`breached_passwords: {online, list}`.

### Passkeys

[Contract 0127](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0127-passkeys.md). WebAuthn with the
kernel as relying party: its id is the host of `auth.issuer`, its origin the issuer's (plus the exact origins of
`RANGKA_PASSKEY_ORIGINS` on that host or below it; any `localhost` port when the issuer is `localhost`). `system.rk`
`auth.passkeys` (default `true`) turns them on; an issuer that is an IP address cannot be a relying party, and every
ceremony then answers `409 passkeys_unavailable`. Each ceremony is two calls: the first answers `{challenge_id,
options: {publicKey}}` for `navigator.credentials`, the second takes `{challenge_id, credential}` (the
`PublicKeyCredential` as WebAuthn JSON). A challenge lasts 5 minutes and is used once (`409 passkey_expired`); a
ceremony begun from another origin, or without an `Origin` header, is `403 passkey_origin`. Attestation is `none`; the
sign counter must move forward unless the authenticator keeps none (`401 passkey_cloned` when it went back).

A passkey is a second factor: a password sign-in of a person with one answers `{"step": "two_factor", "methods":
["totp", "recovery", "passkey"]}` (the methods the account has), the same `methods` ride on `401
two_factor_required`, and a person who must use two-factor is covered by a TOTP enrolment or a passkey.

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/auth/passkey/sign-in/options` | A sign-in without a password begins: no account named, user verification required |
| POST | `/auth/passkey/sign-in` | `{challenge_id, credential, org?}` → `200 {user}` and a full session (`method: passkey`, counts as two-factor), as `POST /auth/login`. `401 passkey_invalid`, `401 passkey_cloned`, `403 ip_not_allowed`, `403 password_disabled` (an organisation that requires SSO, for a member who is not an owner), `429 too_many_attempts` (failures count on the address only). `auth.password` does not apply |
| POST | `/auth/two-factor/passkey/options` | The pending session's second step with a passkey (user verification preferred). `401 two_factor_expired`, `409 no_passkeys` |
| POST | `/auth/two-factor/passkey` | `{challenge_id, credential}` → `200 {user}` and a new full session. A refused passkey counts like a wrong code (the 5th ends the pending session) |
| POST | `/auth/passkey/register/options` | From a full browser session `{password}` (an account without one: a sign-in in the last 15 minutes, else `403 recent_sign_in_required`; `403 password_required`, `401 bad_login`); from the pending enrolment the proof of `/auth/two-factor/enrol` (`enrol_code`, `email_code`, `202 {step: "email_code", to}`). `409 passkey_limit` (20 per account) |
| POST | `/auth/passkey/register` | `{challenge_id, credential, name}` → `{passkey: {id, name, created_at, synced}}`; from the pending enrolment also `{user}` and a full session. `422 passkey_invalid` (user not verified, wrong origin or relying party), `409 passkey_exists`. Notice `kernel.auth.passkey_added` to the person, and to the other owners when the person is an owner |
| GET | `/api/v1/me/passkeys` | `{available, max, passkeys: [{id, name, created_at, last_used_at, synced}]}` |
| DELETE | `/api/v1/me/passkeys/{id}` | `{password}` → `204`; ends the sessions the passkey opened. `403 two_factor_required` for the last second factor of a person who must use one, `404 not_found` |

`GET /auth/providers` adds `passkeys` and `passkey_rp_id`; `GET /api/v1/me/security` adds `two_factor.passkey` and
`passkeys: {on, available, rp_id}`; the members lists report `two_factor` true for an account with a passkey;
`/system/status` `capabilities.auth.passkeys`. The owner's two-factor reset removes the member's passkeys too.

## Browsers and CORS

The web app, the Console and the canvas are served by the kernel and call it from its own origin. Another origin
gets credentialed CORS only when it is allowed: the origin of `auth.issuer`, plus the exact origins in
`RANGKA_CORS_ORIGINS` (see [CLI](/reference/cli#settings-from-the-environment)). There are no wildcards and no
suffix matches, so a sibling host under the same domain is not allowed unless it is listed.

- **Allowed origin** on `/api/`, `/mcp`, `/auth/` and `/oauth/`: `Access-Control-Allow-Origin: <origin>`,
  `Access-Control-Allow-Credentials: true`, the allowed headers (`Authorization`, `Content-Type`, `Idempotency-Key`,
  `Mcp-Session-Id`, `Mcp-Protocol-Version`, `Rangka-Edge-Sync`) and methods; a preflight answers `204`.
- **Any other origin**: no `Access-Control-*` headers, and a preflight answers `403 origin_not_allowed`.
  Responses carry `Vary: Origin` either way.
- **Public OpenID endpoints** (`/.well-known/openid-configuration`, `/oauth/jwks`, `/oauth/token`,
  `/oauth/userinfo`): `Access-Control-Allow-Origin: *` without credentials, for any origin. None of them reads a
  cookie.
- **Writes from another origin.** A `POST`, `PUT`, `PATCH` or `DELETE` that does not send `Authorization: Bearer`
  (so it would act through the `rk_session` or `rk_device` cookie, or as the `--dev-open` owner) answers
  `403 origin_not_allowed` unless it comes from the kernel's own origin or an allowed one. The kernel reads
  `Sec-Fetch-Site` (`same-origin` passes) and `Origin` (an allowed origin passes; from a browser without
  `Sec-Fetch-Site`, so does an `Origin` that names the requested host, or the `X-Forwarded-Host` of a
  `RANGKA_TRUSTED_PROXIES` proxy). A request with neither header (curl, servers) is not affected. Bearer requests,
  signed webhooks under `/hooks/`, customer portal routes under `/p/`, `/oauth/token` and `/_rangka/` are exempt.
- `--dev-open` does not widen any of this. It also answers only a `Host` that is `localhost`, `*.localhost`, a
  loopback address or the host of `auth.issuer` (`403 host_not_allowed` otherwise), so a DNS-rebinding page cannot
  act as the owner. To reach a dev-open kernel by another name or a LAN address, set `auth.issuer` to it.

The CRM app's own endpoints, generated from its models with examples, are in the
[CRM API reference](/api/crm/index.html).
