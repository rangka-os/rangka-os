# 0104 Sampah: deleted records go to a restore bin

Status: implemented in rangka-os (30 Nov 2026) · Owner of the change: rangka-os (kernel store and engine, REST, MCP,
schema 0.5 and both validators, backups, web app) · Affects: rangka-apps (may set `trash: false` on models whose
deletes need no undo; nothing breaks without it) · Builds on: 0010 (orgs, row scope, row-level security), 0011
(attachments), 0026 (append-only ledgers), 0027 (field visibility), 0040 §5 (no session state), 0057 (plan storage),
0101 (record history and the record uid `_rid`) · Issue: rangka-os/rangka-os#350 (epic #332) · Merges after: #349
(record history)

## Context

- `DELETE /api/v1/r/{model}/{name}` removes the row and its child rows in one transaction (`engine.Delete`). After it
  commits, the API removes the record's attachment rows and every blob nothing else points at. Nothing brings the
  record back except a backup, which restores a whole org.
- Contract 0101 keeps every version of a record under its incarnation id `_rid`, including the final `deleted` one,
  and says that #350 restores a deleted record from its uid.
- A delete is refused today for a submitted document, a cancelled document that has an amendment, a record another
  live record still links to, and every `append_only` ledger row (0026).

## Decision

### 1. Storage

One table per installation, under the same row-level security as the model tables, forced:

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | bigserial | Primary key; the list cursor (§5) |
| `org_id` | text | The organisation |
| `model` | text | The record's model |
| `rid` | uuid | The record's incarnation (`_rid`, 0101 §1a). Unique per org: a record is in Sampah at most once |
| `name` | text | The record's name when it was deleted |
| `title` | text | The value of the model's `title_field` then (search, and the list) |
| `record` | jsonb | The whole record as stored: fields, system columns (`created_by`, `created_at`, `docstatus`, `amended_from`, `created_device`) and child rows with their names and order |
| `attachments` | jsonb | The record's `rk_attachments` rows as they were (§3) |
| `size` | integer | Bytes of `record` plus `attachments` |
| `deleted_at` | timestamptz | When the delete's transaction started |
| `deleted_by` | text | The actor's id (a member's email, `system` or `flow:<name>`) |
| `actor_kind`, `via` | text | As in 0101 §5: `person`, `token`, `assistant`, `device`, `guest`, `system`; the channel |

Indexes: `(org_id, rid)` unique, `(org_id, id desc)` for the list, `(org_id, model, name)` for "was this name
deleted", `(org_id, deleted_at)` for the purge, and a `jsonb_path_ops` GIN index on `attachments` so the blob reference
count (§3) stays an index lookup. No foreign keys, like `rk_record_versions`.

### 2. Delete

- A delete of a document of a model that keeps a bin (§8) writes one entry in the delete's transaction, after every
  check the delete already makes (permission, row scope, submitted, amendments, live referrers). The row and its child
  rows leave their tables exactly as before, so a deleted record is invisible to lists, links, reports, the counter
  and flows. Only Sampah sees it.
- The entry's `record` is the record the engine read under its row lock (`lockLoad`), never a value the client sent.
- A row the uid backfill (0101 §1a) has not reached yet is given its uid first, in the same transaction, so the bin
  entry and the final `deleted` version share it.
- The delete's version (0101) is written as before, with `{}` as its changes: the bin holds the record.
- Size cap: an entry over **8 MiB** (record and attachment rows; the bytes of files are not counted) refuses the delete
  with 409 `trash_too_large`. A record that large is not something a business deletes by accident; the owner can
  opt the model out (§8) when such deletes are wanted.
- Extensible: the steps a delete runs once the row is gone live in one list in the engine (`deleteSteps`), and the
  steps a restore runs once the row is back in another (`restoreSteps`). The bin is the first delete step. A later
  feature that keeps data per record (record comments) adds its own pair there instead of editing the delete.

### 3. Attachments

- The record's `rk_attachments` rows move into the entry's `attachments` in the delete's transaction (the same ids,
  file names, sizes and hashes). The blobs stay in the files store. So a record created later with the same name
  never sees them, and an `attach`, `image` or `signature` field that holds an attachment id finds it again after a
  restore.
- A blob is removed only when no `rk_attachments` row **and** no bin entry of its org points at it (the reference count
  the upload and delete paths already use counts both).
- A restore puts the rows back with their ids. A purge (§6, §7) deletes the entry, then the blobs nothing else uses.
- **Plan storage (0057), deliberately counted.** `files_mb` counts the blobs bin entries hold, because they are still
  on disk, and `db_mb` counts the entries (it is the database's size). So a delete alone frees no plan storage. The
  owner frees it by purging (§6: one entry, a selection, or **Kosongkan Sampah**), or retention does. The `plan_limit`
  message for `files_mb` and `db_mb` says so ("… tetap memakai ruang sampai dihapus permanen dari Sampah").
- A model with `trash: false` keeps today's behaviour: its attachment rows and unused blobs go after the delete.

### 4. Restore: `POST /api/v1/trash/{model}/{uid}/restore`

One transaction. A model made `append_only` since the delete refuses every restore, the owner's too, with 409
`append_only` (0026: nobody writes a ledger row by hand). A model set to `trash: false` since then still restores the
entries it already has in Sampah.

1. The entry is read under its row lock (`select … for update`), so a purge or a second restore of it waits or skips.
   No entry: 404 `not_found`.
2. **Permission**: the caller needs the model's `delete` grant, its `if:` evaluated on the record as it was, and the
   row scope for `delete` (0010 §5): who could delete the record can undo that. The owner always can. A record the
   caller cannot see answers 404, exactly as the list hides it.
3. **The name.** The record comes back under its own name. When a live record has that name now (created by hand, an
   import, a counter re-seeded from live names, a colliding draft name), the restore is refused with 409
   `name_taken`: "Nama JUAL-00012 sudah dipakai record lain sejak dihapus". Nothing renames a restored record.
4. **Checks**, on the record as it would be stored now:
   - a draft or a record of a model that is not submittable is recomputed (computed fields, money) and runs the save
     checks a save runs: required fields, `on: save` rules, select options, link targets in the record and its child
     rows. A failure is 422 `validation` with the issues, like a save;
   - a cancelled document (docstatus 2) is not recomputed and its rules do not run (it is immutable, and they held when
     it was live); its link targets are checked. Its stored IDR twins (`money_of` fields, on the document and its rows)
     come back as stored, never recomputed at today's rate;
   - **stored values that no longer fit their field's type** (a field retyped since the delete) refuse the restore with
     422 `validation`, one `bad_value` issue per field. Nothing is dropped silently; the owner sees the stored value in
     the entry view and can fix the model or purge the entry;
   - a link to **the record itself** (its own name, or a child row linking its document) counts as present: the row
     comes back in the same transaction;
   - **a link target that is gone** (deleted since, perhaps in Sampah too) refuses the restore with 409 `link_gone`,
     naming the field and the missing record: "Tidak bisa dipulihkan: Pelanggan CUST-0003 sudah tidak ada. Pulihkan
     dulu record itu dari Sampah, atau ubah tautannya setelah …". A draft amendment whose `amended_from` is gone is
     refused the same way, and one whose original has another live amendment is refused with 409 `already_amended`;
   - a unique field another record now holds answers 422 with the field's `unique` issue (the database decides, as on
     any save);
   - **masking**: an issue on a field hidden from the caller (the field, or the table field above a row field) says
     only "Sebuah isian yang tidak bisa kamu lihat menautkan record yang sudah tidak ada; minta pemilik memulihkannya"
     (a gone link) or "… tidak lolos pemeriksaan …" (any other check), never the value, the linked name or an option,
     and its `field` path becomes the nearest visible ancestor without a row index: the table field for a hidden row
     field (`parts`, not `parts.2.cost`), `record` for a hidden top-level field or table. Visibility is decided from
     the models, whatever the row index. Hidden checks other than a gone link share the code `hidden_check`, and
     hidden issues collapse to one per shown path and code, so neither their kind nor their count is told. A `missing_rate` issue leaves the currency code out for a caller who has
     hidden fields (the code may come from one).
5. The row is inserted with its name, its uid (`_rid`), `created_by`, `created_at`, `docstatus`, `amended_from` and its
   child rows with their row names and order. `modified_at` is the restore's time. The attachment rows go back. The
   entry is deleted.
6. One version `restored` (changes `{}`) is written under the same uid, so the record's history (0101 §7) reads on
   from its `deleted` version: created, …, deleted, restored. The audit gets `record.restored`, and the realtime event
   `record` with op `restored` goes out like any write.

What a restore does **not** do:

- **Naming series** are not touched by a delete or a restore. Series only go up, so a deleted number stays unused
  unless someone types it, which §4.3 refuses.
- **Submitted documents** never reach Sampah: they cannot be deleted (cancel first). A cancelled document comes back
  cancelled; a draft comes back a draft.
- **Approvals** a delete voided stay void; a draft comes back without a pending request, and is submitted again.
- **Flows and automations** do not run on a restore: the record returns as it was, not as a new record. Flows on
  `<model>.deleted` that ran at the delete are not undone, so derived data a flow keeps (a counter it decremented, a
  summary it rebuilt) drifts until something writes it again. A `<model>.restored` trigger is left for later.
- Notices (0066) that link to the record open "not found" while it is in Sampah and work again after a restore.

**Cross-site requests.** Restore (`POST`) and purge (`DELETE`, `POST /trash/purge`) are cookie-authenticated writes. They
rely on the cookie-auth CSRF and CORS protection of rangka-os#416 (an origin allow-list that refuses cross-origin
writes, beyond `SameSite=Lax`), and this contract's routes merge after it.

### 5. Reading: `GET /api/v1/trash` and `GET /api/v1/trash/{model}/{uid}`

- **Who sees an entry.** The same rule as reading the record would be (0101 §7): the model's `read` grant with its
  `if:` evaluated on the record as it was, then the row scope. An entry the caller could not have opened is left out of
  the list and answers 404 on its own route. Entries of a model the site no longer has are shown to the owner only.
- **Masking.** Fields the caller's roles hide (`hidden_for`, 0027) are left out of the record, of its child rows and of
  the title, by the current rules, as the form and the history do. A field the model no longer has is shown to the
  owner only. The title is read at request time from the stored record by the model's `title_field` now (the stored
  title column serves only models the site no longer has), and masked like any field.
- **Search.** `q` never reaches the database. A list request scans the org's entries (of `?model=` when given) newest
  first from the cursor, within the row and byte budget below, decodes each one to decide whether the caller may see
  it, and keeps it when `q` is empty or its name or visible title contains `q` (case-insensitive). So the rows
  scanned, the budget they use, the time the request takes and `next` depend only on the org, the model filter and
  the cursor, never on stored content: neither `data`, `next` nor the timing tells the caller whether text hidden
  from them (a hidden field, a record they cannot read) matches. A full page or a spent row budget sets `next`; a page
  ends without `next` only when the entries run out. A page can therefore be empty with `next` while the scan moves
  through entries the caller cannot see; the web app asks on by itself (up to ten slices) before it shows that.
- **List.** `?model=` (one model), `?q=` (name or title, case-insensitive), `?limit=` 1 to 100 (default 50),
  `?before=<id>` (the `next` of the previous page). Newest first. Each request scans at most 500 entries, counted
  whatever the caller may see and whatever their size, so where a page stops never depends on what hidden entries
  hold or weigh; when it stops early it answers what it has and `next`. Memory stays bounded: the list reads ids and
  sizes first, then fetches payloads in chunks of at most 1 MiB (one entry when a single entry is larger), each
  decoded and released before the next.
- **What a list still shows.** That entries the caller cannot see exist beyond the visible ones (`next` may point
  past them, and the cursor may be such an entry's id), and, with `?model=`, roughly how many a model has, in steps
  of 500. Never what they hold, nor their size.

```json
{"data": [{"id": "41", "uid": "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f", "model": "customer", "model_label": "Pelanggan",
           "name": "CUST-0003", "title": "Bu Sari", "deleted_at": "2026-11-30T03:12:09Z", "deleted_by": "kasir@kopi.id",
           "actor_kind": "person", "via": "api", "purge_at": "2026-12-30T03:12:09Z", "attachments": 2,
           "can_restore": true, "can_purge": false}],
 "next": null, "retention_days": 30}
```

- **One entry** answers the same item plus `record` (the masked record, child rows included) and `files` (each
  attachment's `id`, `filename`, `content_type`, `size`).

### 6. Purge: `DELETE /api/v1/trash/{model}/{uid}` and `POST /api/v1/trash/purge`

- The owner only (403 `permission_denied` otherwise), from a browser session (403 `human_required` for an API or OIDC
  token, a paired device and a cashier PIN session), like erasing a history (0101 §10a). It cannot be undone.
- It deletes the entry, then the blobs no row and no other entry points at. It is audited as `trash.purged` (who, the
  model, the name, the uid). Answer `{purged: true}`.
- **Bulk purge** `POST /api/v1/trash/purge`: `{entries: [{model, uid}]}` (1 to 500) purges a selection, `{all: true}`
  empties Sampah ("Kosongkan Sampah"), `{all: true, model}` one model's entries. The same owner and browser-session
  rule. It runs in transactions of 500 entries, each audited in its own transaction (`trash.purged` for a selection,
  `trash.emptied` for all: who, how many, the first names and uids), for at most 20 seconds per request, then
  removes the unused blobs of every batch that committed. Answer `{purged: n, more: bool}`; `more` means the time ran
  out (or a batch failed after others committed) with entries possibly left, and the app asks again. A batch that
  failed after others committed is logged and answered with `partial: true`. The web app's
  Sampah list offers Kosongkan Sampah to the owner: it follows the model filter, is off while a search is typed (it
  never purges "only the results"), and its confirmation says the scope (every entry, or every entry of the model,
  including those not on screen).
- **Files after a purge** (single, bulk or retention) are removed on a context of their own (not the request's, with
  its own two-minute limit), so a closed tab or a proxy timeout after the commit leaves no file behind, and the
  files lock is taken one file at a time, so uploads never wait for a whole purge. On `rangka serve` a purge request
  answers first and removes its files in the background, tracked so a shutdown waits for it and cut short by the
  shutdown; a request-only kernel (whose process freezes after the answer) removes them before answering. A crash between the commit and the
  removal can still leave a file no row points at; an hourly sweep of unreferenced files is a follow-up (it needs a
  list operation on the files store and an age guard against uploads in flight).
- The record's history (0101) stays until the history retention removes it; the owner erases it by uid with 0101
  §10a when a person's data must go (UU PDP).

### 7. Retention

- `config.rk` `trash: {retention_days}` (1 to 3650, default **30**), settable per org under `orgs.<id>.config` (0010).
  Entries older than that are purged once an hour with the history purge (`rangka serve`'s loop, and the tick of a
  request-only kernel within its budget): 500 entries per statement, for at most 30 seconds per run; the rest waits
  for the next one. Their unused blobs are removed after the batches commit, also those of the batches that committed
before a later one failed. Each org's batch is one transaction that
  first runs `select set_config('rangka.org', <org>, true)`, so a pooled server connection's earlier value never
  matters and no setting outlives the transaction (0040 §5). Rows a restore holds are skipped (`for update skip
  locked`). Each batch is audited as `trash.expired` (how many, the first names and uids) in its own transaction, so a
purge that commits is always audited.
- **Lowering `retention_days` purges sooner.** A change set that lowers the effective value of the site or of an org is
  `high` risk (the owner approves it), with the reason "lowers … from N to M days: deleted records older than that
  leave Sampah for good at the next purge", and every applied change of the effective value (apply or revert) is
  audited as `trash.retention_changed`, as 0101 §10 does for the history.

### 8. Opt-out and models without a bin

- Model key `trash: false` (default `true`): deletes are permanent, as before this contract. Not on a child model: its
  rows go to Sampah with their document (validator error `trash_child`). Both validators check it with the same code;
  the JSON schema carries it in `model.json`.
- `append_only` ledgers (0026) have no bin: their rows cannot be deleted at all.
- `GET /meta` gives every document model `trash` as the kernel decides it (false for `append_only`), so the web app's
  delete prompt says whether the record goes to Sampah.

### 9. MCP

Tool `rangka_trash` (`model?`, `q?`, `uid?`, `limit?`, `before?`) answers the list, or one entry with `uid` and
`model`, under the same rules. It is a read tool, so the embedded assistant may use it. Restore and purge are not MCP
tools: MCP has no record writes, and a purge needs a person.

### 10. Web app: Sampah

- `#/sampah` (a pinned sidebar entry after Impor data, shown when `/meta` gives some model `trash: true`): the entries
  the person may see, newest first, with search, a model filter, who deleted each and when, and "Terhapus permanen
  dalam N hari".
- `#/sampah/<model>/<uid>` opens one entry: the record's fields and child rows read only (fields with `hidden: true`
  left out as on the form), its files, **Pulihkan** (when `can_restore`) and **Hapus permanen** (when `can_purge`, with
  a confirmation that says it cannot be undone). `name_taken`, `link_gone` and validation errors are shown in the
  kernel's words. A restored record opens at its own route.
- The form gets **Hapus** in its menu (a saved record that is not submitted, when `can.delete` is not `false`). Its
  confirmation says "dipindahkan ke Sampah … bisa dipulihkan" for a model with a bin and "dihapus permanen" for one
  without; a record that is not found offers "Cari di Sampah".
- Riwayat (0101 §9) reads a `restored` version as "memulihkan dari Sampah".

### 11. Backups

`rk_deleted_records` has an `org_id` column, so it is in org archives (its org's rows) and whole-database archives
(without the ruang coba), and a restore loads it like any org table, its `id` sequence reset with the others. The blobs
bin entries hold are in the archived files area, and the archive and restore checks that every attachment row has its
blob count bin entries' attachments too. A record restored from Sampah after an archive restore keeps its uid, so its
history still matches.

## What stays out

- Restoring under another name, restoring a record's children alone, bulk restore or purge, a `<model>.restored` flow
  trigger, and a bin for metadata (change sets have their own revert).
