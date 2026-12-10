# 0124 Rename and merge records

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
store and engine, REST, web app form and history, docs and the modelling skill) · Affects: rangka-apps (may set
`allow_rename: true` on master models and grant `rename`; nothing changes for apps that do not), rangka-ai (none: no
MCP tool, Zafdoz reads `allow_rename` and `can.rename` from `rangka_meta`) · Builds on: 0005 (permissions), 0007
(approvals), 0009 (number schemes), 0010 (row scope, row-level security), 0026 (append-only ledgers), 0058 (paired
devices), 0092 (outbound webhooks), 0101 (record history, `_rid`), 0103 (comments), 0104 (Sampah), 0105 (timeline),
0106 (what links to a record), 0109 (portal links), 0112 (trees and single models), 0113 (assignments), 0115
(multilink) · Issue: rangka-os/rangka-os#347 (epic #331)

## Context

- A record's name is its key. Every link field, child row, multilink join table (0115), comment (0103), assignment
  (0113), attachment, approval request, portal link (0109), flow key and Sampah entry (0104) points at it by name.
  The only rename today is the one a submit makes (`DRAFT-xxxx` → its number), which moves links, comments,
  assignments, attachments and approvals in its transaction.
- Nobody can correct a name once given (a customer created as `CUST-00012` that the business calls `PT-SINAR`), and two
  records for one real thing (two customers for one buyer) cannot be joined: their invoices stay split.
- Every model is numbered by the kernel: a model without `naming` gets `<MODEL>-{#####}` (0009 §3 step 5), so every
  document model has a number series.

## Decision

### 1. The `.rk` keys

```yaml
name: customer
allow_rename: true            # records of this model may be renamed and merged
permissions:
  - {role: admin, read: true, write: true, delete: true, rename: true}
fields:
  - {name: ref_model, type: select, options: [{value: customer}, {value: supplier}]}
  - {name: ref, type: dynamic_link, model_field: ref_model}
```

- **`allow_rename`** (model, boolean, default `false`). Rename and merge are refused without it (409
  `rename_not_allowed`): every model has a number series (Context), and a numbered name is printed on paper, quoted by
  customers and kept by paired devices, so changing it is the app's explicit choice. Validator code
  `rename_not_allowed`, in both validators: `allow_rename: true` on a child model (its rows belong to their document),
  a single model (its one record is named after the model, 0112 §5), an `append_only` ledger (0026: nothing rewrites a
  ledger row) or a `naming_on: device` model (a paired device holds the names it made offline, 0058 §3).
- **Permission `rename`** (in `permissions:`, as `delete`): who may rename and merge. Not a member action (0074):
  a member grant with `rename: true` is `member_grant_action`. A model without `permissions:` lets everyone, as for
  every other action. The owner always may.
- **`model_field` on `dynamic_link`**: the field of the same model that holds the name of the model the dynamic link
  points at (a `select` or `data` field). Until now a `dynamic_link` was a text column nobody could follow; with
  `model_field` a rename and a merge rewrite it (§4). Validator code `dynamic_model_field`, in both validators:
  `model_field` on a field that is not a `dynamic_link`, or naming something that is not a `select` or `data` field
  of the model. A `dynamic_link` without `model_field` stays as before and is never rewritten.

`schema/0.5/model.json` (and its kernel copy) gets `allow_rename`, `rename` in `$defs.permission` and `model_field` on
fields. `GET /meta` serves `allow_rename` as written and `can.rename` from the grants.

### 2. API: `POST /api/v1/r/{model}/{name}/rename`

Body `{name: "<new name>", merge?: false}`. A cookie-authenticated write like every record verb (CSRF and CORS rules
of #416), idempotent with `Idempotency-Key` like the other lifecycle verbs.

| Answer | When |
| --- | --- |
| 200 `{data: record}` | renamed (the record under its new name), or merged (the target record) |
| 202 held | a merge that needs the owner's approval (§5), answered as a held submit is |
| 400 `bad_request` | `name` missing or not a string, `merge` not a boolean |
| 403 `permission_denied` | the caller may not read the record (or the target), has no `rename` grant on it (its `if:` evaluated on it), is outside its row scope for `write`, or (merge) has no `delete` grant on the record or no `rename` grant on the target. As on every record route, a record the caller may not read answers 403, never 404 |
| 404 `not_found` | the record (or, with `merge`, the target) does not exist |
| 409 `rename_not_allowed` | the model has no `allow_rename: true`, or is a child, single or append-only model |
| 409 `name_taken` | a record already has the new name and `merge` is not set: "Nama X sudah dipakai record lain" (with "Pilih Gabungkan untuk menyatukan keduanya" when the model can merge) |
| 409 `merge_submittable` | `merge` on a submittable model: documents are never merged, only masters |
| 409 `link_unique` | a `unique` link field would hold the new name twice (a merge of two customers that each have the one profile such a field allows): nothing changes; the person changes one of them first |
| 409 `busy` | a lock was not granted within the delete's lock timeout (a long write holds a referrer) |
| 422 `validation` | the new name is empty, longer than 140 characters, has a `/`, a control character or leading or trailing spaces, starts with `DRAFT-` (submit's reserved prefix), or equals the current name; and the tree rules of §6 |

### 3. Rename

One transaction, on the record read under its row lock (`lockLoad`; a tree model takes the tree lock first, 0112 §2):

1. **Checks**: `allow_rename`, the `rename` grant on the stored record, the caller's row scope for `write`, the new
   name's form, and no live record with the new name. A name only Sampah holds is free (a restore of that entry is
   then refused with `name_taken`, 0104 §4.3).
2. **The row**: the record keeps its uid (`_rid`), its child rows, its multilink values and every field; only `name`
   and `modified_at` change (`store.Update`, as a submit's numbering). No save rules, computes, hooks, automations or
   flows run: nothing in the record changed.
3. **Every reference follows it** (§4), in the same transaction.
4. **History** (0101): one version `renamed` with `{fields: {name: {old, new}}}`, under the record's uid, so the
   history and the timeline (0105, read by uid) read on without a gap. Each earlier version keeps the name it was
   written under.
5. **Event and audit**: the realtime event `record` with op `renamed` and `was` (the old name), so a form or timeline
   open on the old name follows it (0105 §5); the audit gets `record.renamed`, target `<model>/<new name>`, summary
   `<model> <new> renamed from <old>`, data `{was: <old>}`. Outbound webhooks deliver `<model>.renamed` (0092); the
   webhook catalogue offers it for models with `allow_rename`.

Approval requests on records whose links the rename touches are carried over to their new snapshot (the rename
corrects a name, it changes nothing anyone approved), exactly as a submit's draft rename does (`heldReferrers`).

### 4. What follows a rename or a merge

| Reference | Rename (old → new, same uid) | Merge (source → target) |
| --- | --- | --- |
| Link fields of every installed model, child models included, and company `x_` links | rewritten | rewritten |
| Multilink join tables (0115) | rewritten; a list that already holds the new name keeps one row | the same: a list holding both keeps the target once |
| `dynamic_link` with `model_field` (§1) | rows whose `model_field` holds the model are rewritten | the same |
| Tree paths (0112) | untouched: paths are made of uids, which do not change; the children's parent links follow as links | the source's children move under the target (their parent link is a link), and the target's subtree is re-pathed |
| Comments (0103) | moved to the new name | moved to the target, with the target's uid, so the target's timeline shows them |
| Assignments (0113) | moved | moved; an open assignment of a person who already has one open on the target is cancelled (`closed_by` `system`) |
| Attachments | moved | moved, with the target's uid |
| Approval requests (0007) | moved; snapshots unchanged (a name is not in a snapshot) | the source's pending requests are void with its delete; requests of referrers are void at their approval when the referrer's snapshot no longer matches |
| Notices (0066) | links `/app/#/r/<model>/<old>` and `data.name` rewritten | rewritten to the target, with the target's uid |
| Portal links (0109) | moved; an open link that would collide with one the new name already has is closed and stays on the old name | the same |
| Flow keys (0110 `key:` docs) | rewritten | rewritten |
| Sampah entries (0104) of other records that link the record | their stored record's links rewritten, so a restore links the right record | rewritten to the target |
| History (0101) | a `renamed` version; earlier versions untouched | the target gets a `merged` version `{merge: {from}}`; the source's last version is `merged` `{merge: {into}}` |
| Timeline (0105) | reads on (by uid) | the target's timeline shows the moved comments, attachments and notices and the `merged` version |
| Audit | `record.renamed` | `record.merged` (target, `was` = source), and the source's `record.deleted` |
| Date-flow claims (0116 §3, `rk_flow_date_runs`) | moved, so a record that ran today does not run again under its new name | moved; a claim the target already has for that flow and day is kept and the source's dropped |
| Bulk edits still to run (0119, `rk_bulk_edits` queued or running) | the record names they will still edit (in place) and the value they set when it links the record (a link, a multilink entry) | the same; a multilink value holding both keeps the target once. Ended jobs are not rewritten |
| Gantt `depends_on` (0118) | a multilink's join table or a link, as above | the same |
| Saved views (0102), pivot views (0120) and dashboard drills (0122) whose filter names the record | not rewritten: a filter is CEL text; `customer == 'OLD'` then matches nothing, and the owner edits the view | the same |
| Previewed imports (0132, `rk_imports`) | not rewritten: the commit of an update previewed under the old name answers `409 import_stale` (the person uploads again); a link value naming the old name is a row error | the same: the merged-away source is gone, so `409 import_stale` |
| Personal data requests (0128, `rk_data_requests`) | the open ones follow (record and uid kept) | the open ones move to the target, with its uid; done and rejected ones keep the name they were handled under |
| Message files (0116) | nothing to rewrite: they name fields, never records; a send reads the record under its name then | the same |
| Saved views, audit rows, versions of other records, webhook deliveries already sent or pending | not rewritten: they record what was | the same |

The rewrites change only the link value: the linking records are not saved again (no hooks, flows, `modified_at` or
versions), as for a submit's rename (0101 §2). So no `<model>.changed` flow runs either (0116 §1): its `before`
would hold the old name and the record the new one, a change of a name rather than of what the record says. They run over the whole organisation whatever the caller can see, so no
link is left on a name that is gone, and only inside the caller's organisation: every statement carries `org_id` and
runs under row-level security with `rangka.org` set, so another organisation's records of the same name are never
touched.

### 5. Merge: `merge: true`

Merge renames the source onto an existing record of the same model: every reference of §4 moves to the target, then the
source is deleted.

1. **Checks**: those of §3 on the source; the target exists and differs from the source; the model is not submittable
   (409 `merge_submittable`); the caller holds `rename` on the target (its `if:` on it) and `delete` on the source,
   and both are inside their row scope (`write` on the target, `delete` on the source).
2. **Owner approval for submitted links.** When any submitted or cancelled document (docstatus 1 or 2) links the source
   (a field, a child row, a multilink or a dynamic link, counted over the whole organisation), the merge would rewrite
   documents nobody may edit any more. Unless the caller is the owner, the merge is held: one approval request, verb
   `merge`, policy `owner`, approvers `[owner]`, label "Penggabungan record (persetujuan pemilik)", args `{into:
   <target>}`, bound to the source's snapshot (0007 §3). The answer is 202 as for a held submit. When the owner
   approves, the merge runs as the person who asked, every check again (a source changed since the request voids it,
   0007); rejected, nothing happens. An owner's own merge runs at once (self-approval, 0007).
3. **Locks**: the tree lock (tree models), then both records' advisory locks and rows in name order, so two merges of
   the same pair in opposite directions queue instead of deadlocking.
4. **Effects**, one transaction: the references of §4; the tree re-path; then the source is deleted through the normal
   delete (`deleteRecord`): its child rows and its own multilink values go with it into Sampah when the model keeps a
   bin (0104), its `<model>.deleted` flows run, its pending approval requests are void. Nothing links it any more, so
   no `on_delete` applies. A restore of that entry brings back the duplicate alone, without the links that moved.
5. The answer is the target record; the event `record` op `merged` on the target carries `was` = the source, so a form
   open on the source follows to the target.

### 6. Trees (0112)

A rename never touches a path. A merge of tree records also checks, on the stored tree:

- the target is the source or below it: 422 `tree_cycle` (its children would move under a record below them);
- the source has children and the target is a leaf of a tree with a `leaf_field`: 422 `tree_parent_not_group`;
- a link other than the tree's parent and `allow_group` fields points at the source and the target is a group: 422
  `tree_group_posting`.

After the move the target's subtree is re-pathed, and a result deeper than 64 levels refuses the merge (`tree_depth`).

### 7. Web app

- The form's ⋯ menu offers **Ganti nama** on a saved record when the model has `allow_rename` and `can.rename` is not
  `false`. Its dialog asks for the new name (label "Nama baru", the current name filled in and selected) and, on a
  model that is not submittable, a checkbox "Gabungkan ke record yang sudah ada dengan nama ini". The confirmation text
  says what happens: "Semua tautan, komentar, tugas, dan lampiran ikut pindah ke nama baru." for a rename; "… pindah
  ke X, lalu <name> dipindahkan ke Sampah" for a merge. Errors show in the kernel's words in the dialog; a `name_taken`
  on a mergeable model ticks the checkbox for the person to confirm. A rename or merge opens the record under its new
  name; a held merge shows "Menunggu persetujuan pemilik".
- Riwayat reads `renamed` as "mengganti nama dari A menjadi B", `merged` as "menggabungkan A ke record ini" on the
  target and "digabung ke B" on the source.
- The dialog is a labelled modal (focus on the name field, Enter submits, Escape closes) and works from 320 px up.

### 8. What it does not do

- **Number series** are not touched: a renamed record's old number stays used (series only go up, 0009), and a new
  name that looks like a later number is caught by the numbering's taken-name catch-up when the counter reaches it.
- **Bulk rename or merge**, a merge of more than two records in one call, a `<model>.renamed` / `<model>.merged` flow
  trigger, an MCP tool (MCP has no record writes, 0104 §9) and renaming child rows.
- **Paired devices** (0058): records of `naming_on: device` models cannot be renamed (§1). Master records a device
  caches under the old name are refreshed by the device's next data pull; a device write that names the old name
  answers `link_not_found` until then.

## Decisions made for this contract

- **`allow_rename` is required on every model**, not only on models with an explicit `naming:`: the issue refuses
  models with a number series unless `allow_rename`, and every model has one (0009 §3 step 5 numbers a model without
  `naming` as `<MODEL>-{#####}`). An app opts each model in.
- **A new `rename` permission** rather than reusing `write`: renaming changes what every document shows for the
  record, which a clerk who edits a customer's phone number should not do by default. Merge reuses `rename` plus
  `delete` on the source (the source disappears) instead of a third action.
- **Owner approval through the approvals table** (verb `merge`, approvers `[owner]`), not a refusal: it gives a
  non-owner a way to ask, the owner a place to decide (Persetujuan), and reuses snapshot binding, single use, audit and
  notices of 0007.
- **The owner approves a pending merge rather than starting another**: as for every held verb (0007), a call with
  the same snapshot and args reuses the pending request, so the owner's own merge of a pair someone already asked to
  merge answers 202 with that request, which the owner then approves in Persetujuan.
- **"Submitted links" counts cancelled documents too** (docstatus 2): they are as immutable as submitted ones.
- **Documents are never merged** (`merge_submittable`): merging two invoices has no meaning; renaming one does (with
  `allow_rename`).
- **The merged source goes to Sampah** through the ordinary delete, so a mistaken merge leaves the duplicate
  recoverable, and the delete's checks, flows and history apply unchanged. Its last version is `merged`, not
  `deleted`, so the history says why it went.
- **No versions on the linking records**, as for a submit's rename (0101 §2): a customer with 10,000 invoices would
  otherwise write 10,000 versions. The `merged` version on the target and the audit entry record the change.
- **Dynamic links get `model_field`**: a `dynamic_link` had no way to say which model it points at, so nothing could
  rewrite it. A field of the same model holding the model name is the smallest addition that makes it followable.
- **Portal link collisions close the old link** rather than refusing the rename: an open link is per record and per
  page, and a closed link keeps its slug taken, so moving both would break the unique index.

## Consequences

- Apps opt masters in (`customer`, `supplier`, `item`) with `allow_rename: true` and grant `rename` to the roles that
  manage them. Two customers for one buyer become one, with every invoice on the survivor.
- A rename of a record with many referrers is one transaction that updates every linking row; it holds those rows
  until it commits. It sets the delete's lock timeout, so it answers 409 `busy` rather than queueing behind a long
  write.

## Tests

- Validators: `testdata/rename` (valid: `allow_rename`, `rename` grants, `dynamic_link` with `model_field`) and
  `testdata/broken-rename` (every `rename_not_allowed` case, both `dynamic_model_field` cases and a member grant with
  `rename`); golden `broken-rename.expected.txt`; `make compare-python` identical.
- Kernel engine (`internal/engine/rename_test.go`, DB): a rename rewrites link fields, `x_` links, child-row links,
  multilinks (with the dedupe), dynamic links (and leaves a dynamic link to another model alone), comments,
  assignments, attachments, approvals, notices, portal links, flow keys and Sampah entries; keeps the uid; writes the
  `renamed` version and the `record.renamed` audit with both names; leaves another organisation's records of the same
  names alone (row-level security); refuses without `allow_rename`, without the grant or outside its `if:`, onto a
  taken name, with a bad name. A merge moves everything to the target (multilink dedupe, assignment collision),
  deletes the source into Sampah with a `merged` version, holds for the owner when a submitted document links the
  source and runs on approval, runs at once for the owner, refuses submittable models; tree merges move children,
  re-path and refuse `tree_cycle`, `tree_parent_not_group` and `tree_group_posting`; a unique link field refuses a
  merge with `link_unique`; a name JSON would escape (`&`, `<`) still finds the Sampah entries that link it.
- REST (`internal/server/rename_test.go`, DB): the route's answers 200, 202 (and the owner's approval running it), 400,
  403, 404, 409 and 422, and `/meta` `allow_rename` and `can.rename`.
- Web app: node tests for `api.rename`, the dialog's helpers (`renameOffered`, `renameNameError`, `renameNote`,
  `renameFailure`) and Riwayat's `historyAction` for `renamed` and `merged`; Playwright `test_rename_and_merge` (rename a customer from its form, see
  the new name; merge a duplicate and land on the target) at 1280 and 400 px.
- Integration with 0116, 0118, 0119 (`internal/engine/rename_test.go`, DB): `TestRenameFollowsDateRunsBulkEditsAndGantt`
  (date-flow claims, queued and running bulk edits' names and link or multilink values, an ended job untouched, a
  Gantt `depends_on` multilink) and `TestRenameRunsNoChangedFlow` (a changed flow watching the link does not run).
