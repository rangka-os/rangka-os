# 0106 Relations: `on_delete` on link fields, and what links to a record

Status: implemented in rangka-os (30 Nov 2026) · Owner of the change: rangka-os (kernel store and engine, REST, MCP,
schema 0.5 and both validators, Sampah, web app form and list) · Affects: rangka-apps (may set `on_delete` on link
fields; without it every link restricts, which is what a delete did before) · Builds on: 0010 (row scope), 0025
(retried units of work), 0026 (append-only ledgers), 0027 (field visibility), 0040 §5 (no session state), 0101 (record
history, `_rid`), 0104 (Sampah, `deleteSteps`, `restoreSteps`) · Issue: rangka-os/rangka-os#340 · Merges after: #422
(record history), #416 (cookie-auth CSRF), #425 (Sampah)

## Context

- A link field stores the target's name in a text column (or in the `x` JSONB column for a company `x_` field). There
  are no database foreign keys. A save checks that every link target exists (`link_not_found`).
- Since 0104 a delete refuses while a live record links the target (`store.LiveReferrer`): 409 `linked`, naming one
  referrer when the caller may read it, else "record lain". It reports one referrer, never how many, and cannot say
  "delete these with it" or "clear the link".
- The link check on save is a plain `select`. A save that links a customer while another transaction deletes that
  customer can commit after the delete: the invoice then points at a name that no longer exists.
- A record cannot show what links to it.

## Decision

### 1. The field key

`on_delete` on a `link` field: `restrict` (the default), `cascade` or `set_null`. It says what happens to a record that
links through this field when the record it links is deleted:

| Value | The delete of the target |
| --- | --- |
| `restrict` | is refused while such a record exists (§3) |
| `cascade` | deletes such records too, each into Sampah (§4) |
| `set_null` | empties the field on such records (§5) |

Both validators check it with the same codes, on a model's fields and on fields an overlay adds:

| Code | When |
| --- | --- |
| `on_delete_not_link` | `on_delete` on a field that is not `type: link` |
| `on_delete_required` | `set_null` on a `required` field: it would leave the record invalid |
| `on_delete_set_once` | `set_null` on a `set_once` field: once emptied, `set_once` reads it as "not filled" and the next edit could point it at another record |
| `on_delete_cascade_submittable` | `cascade` on a field of a submittable model: documents are never deleted as a side effect, a submitted one cannot be deleted at all, and a draft is someone's work in progress |
| `on_delete_cascade_child` | `cascade` on a field of a child model: a row is part of its document, and dropping a line silently would change the document's totals. Use `restrict` or `set_null` |
| `on_delete_ledger` | `cascade` or `set_null` on a field of an `append_only` model: nobody deletes or edits a ledger row by hand (0026) |

The value set is in `schema/0.5/model.json` (`field.on_delete`, an enum). The key changes nothing on save.

### 2. What counts as a referrer

A referrer of record T is a record R of an installed document model (not a child model) that holds T's name in a link
field to T's model, through:

- a field of R (a column, or an `x_` company field), or
- a field of one of R's child rows. R is the referrer, counted once however many rows link.

Not referrers, as before this contract:

- T itself (a self link, its own child rows);
- a cancelled document (docstatus 2). It is history: no mode touches it and it never blocks. Its links stay as they
  were; a restore from Sampah of such a document already checks its links (0104 §4);
- records the same delete removes (§4). A record that is cascaded through one field and links T through another
  field marked `restrict` is deleted, not a blocker.

### 3. `restrict` and the refusal

A delete is refused with 409 `linked` while any referrer through a `restrict` field exists, **including records the
caller cannot see** (another outlet's invoices, a model they cannot read, a field hidden from them). Integrity does not
depend on who presses the button.

The answer tells the caller what they can act on and nothing else:

```json
{"error": {"code": "linked",
  "message": "Tidak bisa dihapus: masih ditautkan oleh 3 Faktur, dan record lain yang tidak bisa kamu lihat.",
  "blockers": [{"model": "sales_invoice", "model_label": "Faktur", "field": "customer", "field_label": "Pelanggan",
                "count": 3, "more": false, "reason": "linked", "record": "CUST-0012",
                "filter": "customer == 'CUST-0012'"}],
  "hidden": true}}
```

- **Counts, never names.** A group is one linking model and field (a child row field is `items.item`), with how many
  of its records the caller can see, and a CEL `filter` that opens exactly those in the model's list. The list applies
  the caller's permissions again, so the filter shows no more than the count says. `record` is the record they link
  (T, or a record the delete would cascade, §4).
- **What "can see" means**: the model's `read` grant (its `if:` evaluated on the record), the row scope (0010 §5), and
  the link field itself visible (0027; for a row field, the table field too). A record that fails any of these is not
  counted in a group.
- **Hidden referrers are one flag**, `hidden: true`, shown as "dan record lain yang tidak bisa kamu lihat". It has no
  number and no model. The refusal already tells the caller that something blocks the delete; that cannot be avoided
  without breaking integrity. A number would add information the caller cannot act on (how busy a customer is at
  another outlet, how many payroll lines name an employee) and could be watched over time; a model name would tell
  them which hidden data exists. One bit is the least a correct refusal can say.
- `reason` is `linked` for a `restrict` field. `submitted`, `denied` and `ledger` come from §4 and §5.
- **Cost.** One indexed `count(*)` per linking model and field gives the total. The visible count is SQL too when the
  read grant needs no `if:` (the row scope is a predicate on the scope fields). With a conditional grant, at most 200
  in-scope records per group, and at most 500 over the whole request, are loaded and evaluated. A record that fails
  the `if:` is hidden, like one outside the row scope: it sets `hidden` and is never a count. Records left
  unevaluated (past the 200, or past the request's 500) may fail it too, so they also set `hidden`. `more` ("200+")
  is set only when every evaluated record passed and more are left, so it describes visible records alone. A group
  with no visible record is never shown, not even as "0+".

### 4. `cascade`

- **Who may.** The caller needs `delete` on every cascaded record (the grant with its `if:`, and the row scope for
  writes). A cascaded record the caller may not delete is a blocker with `reason: denied`, counted in its group. One
  hidden from the caller (§3) refuses the delete as `hidden`, never deleted unseen.
- **Never documents.** The validator refuses `cascade` into a submittable model (§1). A registry built otherwise is
  still safe: the engine treats such a referrer as `restrict` (`reason: submitted` when it is submitted, else
  `linked`). An `append_only` referrer is `reason: ledger`.
- **Depth and size.** Cascades follow the cascaded records' own referrers, breadth first, at most **3 levels** below T,
  and at most **1,000 records** changed in one delete (cascaded plus `set_null`, §5). A delete that would go deeper or
  further is refused with 409 `cascade_too_large`, saying the limit. Nothing is deleted. The bounds count only records
  the caller can see: a hidden referrer is the `hidden` flag (§3) wherever it sits, so `cascade_too_large` never tells
  how many hidden records there are or how deep they go. A blocker count cut at the query's limit has `more`.
- **Payload.** What one delete removes or empties besides T may weigh at most **64 MiB**. That is the records as text,
  child rows included, uncompressed, measured in SQL before any is loaded. Past it the delete is refused with 409
  `cascade_too_large` ("lebih dari 64 MB"). Only records the delete would keep count, after the hidden check, so the
  bound says nothing about hidden data. The first planning pass, which only finds what to lock, keeps no payload, and a
  cascaded record's payload is released once it is binned and its flows have run. A delete therefore holds a small
  multiple of 64 MiB at most, whatever the records weigh (each Sampah entry is also capped at 8 MiB, 0104 §2).
- **Cycles.** A record already in the delete is not visited again, so a loop of cascades (an employee's `manager`
  cascading to their reports) ends.
- **Each cascaded record runs the same delete as T**: its `deleteSteps` (0104 §2: its own Sampah entry when its model
  keeps a bin, its attachment rows moved there), a `deleted` version (0101), its pending approvals voided, its
  `<model>.deleted` flows, its realtime event. Deeper records go first and T last. Each record's flows run right after
  its own row is gone, while the records around it still exist, so a flow that maintains the parent (a counter, a
  balance, a status) works in a cascade as it does on its own. Before the delete commits, a final check asks, with one
  presence query per link (field, `x_` field or table-row field) over every removed name of its model, whether any live
  record links a record the delete removed. If a flow linked one, the delete is refused
  with 409 `linked` and the `hidden` flag, naming nothing, and everything rolls back. The Sampah size cap applies per
  entry.
- **Sampah: one entry per record, tied to T's.** A cascaded record's entry has `cascade_of` = T's uid. One entry per
  record keeps 0104 whole: an entry is one record, restored by its uid, masked by its own model's rules, purged by
  its own size. The tie gives the consistency:
  - **Restoring T restores every entry tied to it**, in the order they were deleted (outer levels first), in the same
    transaction. Their uids and sizes are read and locked first, then their payloads in chunks of at most 1 MiB (one
    entry when a single one is larger), restored one by one. Each one passes the checks a restore makes (0104 §4: the caller's `delete` grant and row scope, its
    name still free, its links present, its values valid). If one fails, nothing is restored and the answer names the
    entry when the caller can see it ("Alamat ALM-0003: nama sudah dipakai"), else "record terkait yang tidak bisa
    kamu lihat". The owner can purge the entry that blocks and restore again.
  - **A tied entry alone** is refused with 409 `restore_with_parent` while T's entry is in Sampah ("Pulihkan
    Pelanggan CUST-0012; record ini ikut kembali bersamanya", or "… record asalnya" when T is hidden from the caller).
    Once T's entry is gone it is an entry like any other, and its links decide (0104 §4: `link_gone`).
  - **Purging T purges its tied entries** (one purge, a selection, Kosongkan Sampah). They share T's `deleted_at`, so
    retention takes them in the same run or the next.
  - The list item of a tied entry has `cascade_of: {uid, model, name}`, with `model` and `name` only when the caller
    can see T's entry. The roots of a page's tied entries are read by size, within the list's payload budget (0104 §5:
    at most 1 MiB, or one entry, per fetch), and only their names are kept. T's own entry (`GET /trash/{model}/{uid}`) lists `cascaded: [{uid, model, model_label, name}]`
    for the tied entries the caller can see, and `cascaded_hidden: true` when there are others.
- A cascaded record of a model with `trash: false` is deleted for good, as its own delete would be; its attachments
  and unused blobs go after the commit.

### 5. `set_null`

- **Who may.** The caller needs `write` on each referrer (the grant with its `if:`, and the row scope for writes). A
  referrer they may not write is a blocker with `reason: denied`; one hidden from them refuses as `hidden`.
- **Documents.** A draft's field is emptied. A submitted document is immutable, so it blocks with `reason:
  submitted` ("batalkan dulu"). Cancelled documents are not referrers (§2).
- **The write.** Only the link value changes, on the record or in each child row that holds it, and `modified_at`.
  It is not a save: no recompute, no rules, no hooks, no flows. Never on a `set_once` field (§1; the engine restricts). A computed field that read the link keeps its value
  until the record is next saved. Each changed record gets one `updated` version (0101) attributed to whoever deleted T,
  its pending approval requests are voided (the approved content changed, 0007), and its realtime event goes out.
- **Restoring T does not re-link.** The records it emptied may have been edited since, linked elsewhere, or deleted;
  putting the old value back would overwrite a person's later decision. Their history shows the value that was
  cleared and by which delete, and a person can set it again.

### 6. Concurrency

- **A save holds what it links.** The link check on save reads the target with `select … for key share`. The lock lasts
  until the save's transaction ends.
- **A delete takes the target with `for update`**, which waits for every transaction holding `for key share` on it.
  Transactions are READ COMMITTED, so the referrer scan that follows the lock sees every save that committed while it
  waited. A save that starts after the lock waits on its `for key share` until the delete ends, then finds the row gone
  and answers 422 `link_not_found`. Either way no link is left pointing at a deleted name.
- **The same holds for every record a cascade removes.** It is taken `for update` before its own referrers are planned,
  so a save linking an address that is about to be cascaded is either seen (refusal) or finds the address gone.
- **Hook writes hold what they link too.** A hook that sets a link field (`SetSubmitted`, on the record or its rows)
  takes the target `for key share`, as a save does.
- **Edits do not wait for saves that link them.** The record lock that update, submit, cancel and actions take
  (`lockLoad`), and a hook's `Find`/`Lock`, become `select … for no key update`, which does not conflict with
  `for key share`: editing a customer never waits for an invoice being saved. Changing the name (a submit's DRAFT rename) or a unique field upgrades the
  lock to `for update` inside Postgres, so a rename also waits for in-flight links, and `RenameRecordLinks` then sees them.
- **Lock order.** Every record writer takes the record's transaction advisory lock, then its row (0104, `lockLoad`). A
  delete with `cascade` or `set_null` referrers does:
  1. T's advisory lock;
  2. plans the referrers without row locks;
  3. takes the row lock of each referrer it will change, sorted by model and name (`for update` for a record it
     removes, `for no key update` for one whose link it empties). There are no per-referrer advisory locks: the row
     lock alone orders the delete against a writer of the referrer, which takes its advisory lock and then the row.
     Row locks live in the tuples, so a delete of 1,000 referrers takes one advisory lock from Postgres's shared lock
     table, not 1,000;
  4. takes T's row `for update` and plans again under it.
  A save of a referrer locks the referrer, then asks `for key share` on T, so it never waits on a lock the delete took
  before T's row while the delete waits on it. A referrer that appears between steps 2 and 4 (it committed in between)
  is locked after T's row. In that small window a deadlock is possible; Postgres detects it and the unit of work runs
  again (0025), now with that referrer in the plan.
- **Approvals on a referrer.** Approve takes the record's advisory lock, then the approval row, then the record row.
  A delete takes a referrer's row (no advisory lock, see step 3) and then voids its approval rows. If both run on the
  same referrer at once they can deadlock. Postgres detects it after `deadlock_timeout` (1 s, below the delete's
  `lock_timeout`), and `run` retries the loser (0025). Nothing is lost; one of the two waits about a second longer.
- **No unbounded waits.** A delete's transaction sets `lock_timeout` to 5 seconds with `set_config('lock_timeout', …,
  true)`. A lock it cannot get in time fails it with 409 `busy` ("Coba lagi sebentar lagi"), instead of it holding
  its locks, and the saves queued behind them, indefinitely.
- Only row locks, `pg_advisory_xact_lock` and transaction-local settings are used, all released at commit: nothing
  outlives the transaction, so it works behind PgBouncer transaction pooling (0040 §5).

### 7. What links to a record: `GET /api/v1/r/{model}/{name}/links`

The caller must be able to read the record (the same 403 or 404 as `GET /r/{model}/{name}`).

```json
{"data": [{"model": "sales_invoice", "model_label": "Faktur", "field": "customer", "field_label": "Pelanggan",
           "count": 12, "more": false, "on_delete": "restrict", "filter": "customer == 'CUST-0012'"},
          {"model": "deal", "model_label": "Peluang", "field": "contacts.customer", "field_label": "Kontak · Pelanggan",
           "count": 2, "more": false, "on_delete": "set_null", "filter": "contacts.exists(r, r.customer == 'CUST-0012')"}]}
```

- One group per linking model and field (a child row field is `<table>.<field>`, labelled "<table> · <field>"), with the records the caller can see (§3), cancelled documents included: it
  answers "what points here", and the filter opens the same records.
- **Hidden records are not counted and not flagged.** The panel is information, not a refusal, so it says nothing
  about records the caller cannot see. A model the caller cannot read and a field hidden from them give no group at
  all, not even a zero. Groups with no visible record are left out.
- **Cost.** At most one indexed count per link field that points at the model (fixed by the metadata, not by the data),
  with the same bounds for conditional grants (200 per group, 500 per request, `more`). An `x_` company field has no
  index; its count scans the org's rows of that model.

### 8. MCP

`rangka_links` (`model`, `name`) answers the same groups. It is a read tool, so the embedded assistant may use it.

### 9. Web app

- **Terkait** is a section of the form's side panel (below the form on a phone) for a saved record: each group as
  "Faktur · Pelanggan" with its count ("200+" with `more`), linking to the model's list opened with the group's filter.
  The section is left out when nothing visible links to the record, or when the kernel has no links route.
- The list opened from it shows "Menampilkan Faktur yang menautkan CUST-0012" above the rows, with **Hapus saringan**.
  The filter travels in the route (`#/r/<model>?filter=…&ket=…`), so the link can be shared.
- **A refused delete** opens a dialog "Belum bisa dihapus" that lists the groups ("12 Faktur · Pelanggan", "1 Alamat
  tidak boleh kamu hapus", "2 Penjualan sudah diajukan, batalkan dulu"), each linking to its filtered list, and
  "Ada juga record lain yang tidak bisa kamu lihat; minta pemilik memeriksanya" when `hidden` is true.

### 10. Backups

`rk_deleted_records.cascade_of` is a column of an org table, so archives and restores carry it (0104 §11).

## Known limits

- A delete plans twice (once to find what to lock, once under the lock). The second pass makes one `count(*)` per
  restrict link per record in the delete (at most 1,000 records times the links to their models) while it holds T,
  and one size query per batch of referrers. The
  record loads for conditional grants are bounded per request (500), the counts are not.
- A hook that writes link fields outside `SetSubmitted` (raw SQL in a hook) is not covered by §6.

## What stays out

- Re-linking on restore (§5), cascading a document or a table row, `on_delete` on `dynamic_link`, and a per-delete
  choice ("delete these too?"). The mode belongs to the field, so every channel (app, API, flows) behaves the same.
