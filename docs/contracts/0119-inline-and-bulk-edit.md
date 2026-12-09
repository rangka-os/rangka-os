# 0119 Inline list editing and bulk field edit

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (kernel store, engine and queue, REST,
web app list) · Affects: rangka-apps (none: no `.rk` key changes; what a list may edit follows from each model's fields
and permissions), rangka-ai (none: no MCP tool, §7), rangka-cloud (private: one more built-in notice kind reaches the
host as any other, 0066 §3) · Builds on: 0010 (row scope), 0027 (field visibility, `read_only_for`), 0040 (request-only
kernels run the queue on the tick), 0066 (notices), 0101 §5 (`via`), 0107 (workflows: the state lock and per-state
edit rights), 0111 (checks on a field: `pattern`, `min`/`max`, `required_if`, `read_only_if`) · Issue:
rangka-os/rangka-os#372 (epic #336)

## Context

- Changing a price on 40 items means opening 40 forms, changing one box in each and saving 40 times.
- The list (Daftar) already selects rows and submits drafts in bulk (`POST /r/{model}/submit`, at most 100, answered
  in the request). A field change has nothing alike, and 1,000 records do not fit in one request: each save runs rules,
  computes, automations, record flows and history, and takes tens of milliseconds.
- The kernel has one save path for a client write, `Engine.Update` (REST `PATCH /r/{model}/{name}`): the model's write
  grant with its `if:` before and after the change, row scope, hidden fields kept (0027), `read_only` and
  `read_only_for` dropped, the workflow field lock and per-state edit rights (0107 §2, §4), a field's checks,
  `required_if` and `read_only_if` (0111 §5, §6), save rules, `set_once`, the plan's read-only state (0028). Inline and
  bulk edits must not have a second one.

## Decision

### 1. Which fields a list may edit

A field is **list-editable** for a caller when all of these hold:

- it is a field of the model (not `name` or another system field, not an IDR twin);
- its type is one of `data text int float currency percent rating check select link date datetime time phone npwp
  email url barcode color`. Tables, attachments, images, signatures, `json`, `money`, `geo`, `multiselect`,
  `dynamic_link`, `daterange`, `duration`, `password`, `richtext`, `markdown` and `heading` need the form;
- it has no `compute`, is not `read_only`, not `read_only_for` the caller and not hidden from the caller (0027);
- it is not the model's workflow field (0107 §2: that one moves only through a transition).

And the model:

- is a document model (not a child model), not `single` (0112 §5) and not `append_only` (0026);
- grants the caller `write` (a conditional grant counts here; its `if:` is evaluated per record on the save).

A **record** is editable from a list only while it is a draft: `docstatus` 0 on a submittable model, any record of a
model that is not submittable. Everything else (`set_once`, `read_only_if`, the workflow state's `editable` and
`editable_by`, rules, `required_if`, row scope, the `if:` of the write grant) is decided by the save itself, record by
record.

The web app computes list-editable from `GET /meta` (which already serves `read_only: true` for `read_only_for` and
leaves out hidden fields); the kernel checks it again when a bulk edit starts (§3), so the two agree.

### 2. Inline editing (Daftar and Laporan)

- An inline change is `PATCH /api/v1/r/{model}/{name}` with one key, `{<field>: <value>}`. Nothing new in the kernel:
  every rule above applies because it is the form's own save.
- The list header gets **Ubah langsung** (a toggle with `aria-pressed` beside the search box, kept with the list's other
  preferences; in the header so the view toolbar keeps one row on a laptop), shown in Daftar and Laporan when the
  model has at least one list-editable column among the shown columns and the caller may write. While it is on:
  - a cell of a list-editable column on a draft row shows its value as a button with a dashed outline (label "Ubah
    <kolom> <nomor>"); a click, or Enter or Space on it, opens the field's editor in place (the form's `FieldEditor`, its label kept for
    screen readers) with **Simpan** and **Batal**. Enter in a one-line input saves, Escape cancels and returns focus
    to the cell button;
  - only one cell is open at a time; while it saves the cell shows "Menyimpan…" and its buttons are disabled;
  - the kernel's answer replaces the row (so computed columns such as a total follow); a refusal keeps the editor
    open with the kernel's message for that field (`errors[].message` whose `field` is the column, else the first
    error, else the error's message), read by screen readers (`role=alert`);
  - a row click does not open the record while Ubah langsung is on; the number column stays a link that does.
- Under 490 px a list shows cards (K-A8) and never edits inline: bulk and inline work is laptop work, as the
  selection column already is (P7).

### 3. Bulk edit

Set one field to one value on many records, as a queued job.

**Start.** `POST /api/v1/bulk-edits`:

```json
{"model": "item", "field": "rate", "value": 27500, "names": ["BRG-0001", "BRG-0002"]}
{"model": "item", "field": "rate", "value": 27500, "where": {"filter": "uom == 'Kg'", "q": "kopi", "assigned_to": "me"}}
```

- `names`: 1 to 1,000 distinct record names (each 1 to 140 characters), or `where`: the records the list would show
  for that `filter`, `q` and `assigned_to` (each optional, as `GET /r/{model}`), drafts only (§1), resolved to names
  when the bulk edit starts. Exactly one of the two; anything else is 400 `bad_request`.
- More than 1,000 matching drafts is 422 `too_many_records` ("Paling banyak 1.000 data sekali ubah. Saring dulu
  daftarnya."); none is 422 `no_records`.
- The model must exist (404 `not_found`) and grant `write` (403 `permission_denied`, as a save).
- The field must be list-editable for the caller (§1). A field that does not exist or is hidden from the caller and
  one that may not be edited from a list get the same 422 `field_not_editable` ("<label> tidak bisa diubah massal")
  (the label of a hidden or unknown field is its name as sent, so nothing hidden is described).
- **The value is checked once, before anything is queued**: the field's type (`bad_value`), its text checks
  (`pattern`, `min_length`, `max_length`), its bounds (`min`, `max`) and `required` (an empty value on a required
  field) are record-independent and answer 422 with the usual `errors` list. Checks that read the record
  (`required_if`, `read_only_if`, rules) run per record.
- Only a person signed in with a browser session starts one (`Principal.Human`). Tokens (CLI, integration keys, the
  assistant) get 403 `session_required` "Ubah massal hanya bisa dijalankan dari aplikasi oleh orang yang masuk.": a
  change to a thousand records is made by a person, as an import commit is (0012 §3).
- At most one queued or running bulk edit per person (409 `bulk_edit_busy` "Ubah massal sebelumnya masih berjalan.")
  and three per organisation (409 `bulk_edit_busy` "Masih ada 3 ubah massal yang berjalan di organisasi ini.").
- A request body over 256 KB is 413 `too_long`.
- The answer is 202 with the bulk edit (state `queued`) and `Location: /api/v1/bulk-edits/{id}`.

**Run.** One job of kind `bulk_edit` per bulk edit; its args carry only `{"bulk_edit": "<id>"}` (the value never
shows in the job list).

- Records are edited in the order given, each with `Engine.UpdateDraft`: `Engine.Update` with one more check, under
  the record's row lock and after the write grant and row scope: a submittable record whose `docstatus` is not 0 is
  409 `not_draft` ("Data ini sudah bukan draf"). Each record is its own transaction: a refused record does not stop
  or roll back the others.
- It runs **as the person who started it, with their role, record and outlets as they are when each slice starts**
  (re-read from `rk_members`): a member demoted meanwhile gets their new grants; one who left stops the bulk edit, and
  every record not yet edited fails with 403 `not_member`. `via` is `job` (0101 §5), so the history says "dari
  antrean" and names the person.
- A slice runs for at most 20 seconds; the job then hands itself back to the queue (a deferred run that does not use
  up an attempt, 0092 §8) and the next slice continues where it stopped, so a request-only kernel's tick (0040 §3) is
  never held longer. Progress (`done`, `updated`, `failed`, `errors`) is written every 25 records and at the end of a
  slice; a crash re-does at most the last 24 records, and setting the same value again is the same save.
- An error that is not the record's (the database is gone) fails the slice; the queue retries it (3 retries). After the
  last attempt the bulk edit ends `failed` and its remaining records count as `skipped`.
- **Cancel** (`POST /api/v1/bulk-edits/{id}/cancel`, the person who started it) stops it before the next record; what
  was edited stays edited; the rest count as `skipped`; the state is `cancelled`.

**Result.** The bulk edit as answered by `GET /api/v1/bulk-edits/{id}`:

```json
{"id": "blk_…", "model": "item", "field": "rate", "value": 27500, "state": "done",
 "total": 1000, "done": 1000, "updated": 997, "failed": 3, "skipped": 0,
 "errors": [{"name": "BRG-0042", "status": 422, "code": "validation",
             "message": "Harga jual maksimal 10.000.000",
             "issues": [{"field": "rate", "code": "max", "message": "Harga jual maksimal 10.000.000"}]},
            {"name": "BRG-0077", "status": 409, "code": "not_draft", "message": "Data ini sudah bukan draf"}],
 "created_at": "2026-12-10T03:04:05Z", "started_at": "2026-12-10T03:04:06Z", "finished_at": "2026-12-10T03:04:41Z",
 "can_cancel": false}
```

- `state`: `queued`, `running`, `done`, `cancelled` or `failed`. `done` counts records processed (edited or refused).
- `errors` has one entry per refused record, in order: the HTTP status and the error code the same
  `PATCH /r/{model}/{name}` would have answered (`validation` for a 422 with `issues`, which are the save's `errors`;
  `not_found`, `permission_denied`, `read_only`, `state_locked`, `write_conflict`, `not_draft`, `not_member`, …) and a
  message in Bahasa Indonesia (the first issue's message for a 422; "Data <name> tidak ditemukan" for `not_found`). A
  record the caller may not read answers `not_found` or `permission_denied` exactly as the PATCH would, so nothing more
  leaks.
- `GET /api/v1/bulk-edits?model=&limit=20` lists the caller's own newest bulk edits (at most 50, `errors` left out);
  `GET /api/v1/bulk-edits/{id}` answers the caller's own only, else 404. Nobody else, the owner included, reads
  another person's bulk edit: its `value` and its errors are what that person could see.

**When it ends** (done, cancelled or failed), the person who started it gets the notice
`kernel.bulk_edit.finished` (info, mail off): title "Ubah massal <model label> selesai" ("… dibatalkan", "… gagal"),
text "<label> diubah di 997 data, 3 gagal." (failed and skipped parts left out when 0), link
`/app/#/ubah-massal/<id>`, data `{bulk_edit, model}`. It counts against the system budget (0066 §3).

### 4. Storage

```sql
create table rk_bulk_edits (
  id          text primary key,              -- blk_<random>
  org_id      text not null,
  model       text not null,
  field       text not null,
  value       jsonb,                         -- the value as sent (null clears)
  names       jsonb not null default '[]',   -- the records, in order
  state       text not null default 'queued',-- queued | running | done | cancelled | failed
  total       int not null default 0,
  done        int not null default 0,        -- records processed; the next slice starts at names[done]
  updated     int not null default 0,
  failed      int not null default 0,
  skipped     int not null default 0,
  errors      jsonb not null default '[]',
  actor       jsonb not null,                -- {id, user, roles, outlets, via} at start (the fallback of §3 Run)
  created_by  text not null,                 -- the actor id (e-mail)
  job_id      bigint,
  created_at  timestamptz not null default now(),
  started_at  timestamptz,
  finished_at timestamptz
);
create index rk_bulk_edits_mine_idx on rk_bulk_edits (org_id, created_by, created_at desc);
create index rk_bulk_edits_open_idx on rk_bulk_edits (org_id, created_by) where state in ('queued', 'running');
create index rk_bulk_edits_finished_idx on rk_bulk_edits (finished_at) where finished_at is not null;
```

- Row-level security per org (`rk_org_ok(org_id)`), like `rk_assignments`.
- Org and whole-database archives carry it as any org table; `rename_model` moves its rows and a model purge deletes
  them (it names a model).
- The notice chores delete bulk edits finished more than 90 days ago.
- Audit: `bulk_edit.started` (target `<model>`, data `{id, field, total}`) and `bulk_edit.finished` (data `{id, state,
  updated, failed, skipped}`), never the value. Each record's own save writes its usual `record.updated` entry and
  history version.

### 5. API

Session of a person for the start; any caller for reading and cancelling their own (`/api/v1`).

| Method | Path | Notes |
| --- | --- | --- |
| POST | `/bulk-edits` | §3. 202 the bulk edit; 400 `bad_request`, `bad_json`; 403 `session_required`, `permission_denied`; 404 `not_found`; 409 `bulk_edit_busy`; 413 `too_long`; 422 `field_not_editable`, `too_many_records`, `no_records`, or `errors` for the value |
| GET | `/bulk-edits` | `?model=&limit=20` → `{data: [bulk edit without errors]}`, the caller's own, newest first |
| GET | `/bulk-edits/{id}` | → the bulk edit; 404 for someone else's |
| POST | `/bulk-edits/{id}/cancel` | → the bulk edit; 404 for someone else's; 409 `finished` once it ended |

### 6. Web app

- **Ubah langsung**: §2.
- **Ubah massal**: the bulk bar of Daftar (shown when rows are selected) gets "Ubah kolom" while the caller may write
  and the model has a list-editable field. When every row of the page is selected and the list has more matching
  records, the bar offers "Pilih semua <n> yang cocok" (the list's filter, search and "Ditugaskan ke saya" become
  `where`); "Pilih halaman ini saja" goes back.
- The **Ubah kolom** dialog: "Kolom" (a select of the list-editable fields, by label), the field's editor
  (`FieldEditor`), a line "Akan mengubah <n> data. Data yang sudah diajukan dilewati." (the second sentence on
  submittable models), and **Terapkan**. A 422 shows the kernel's messages under the editor.
- Once started, the dialog shows the progress (`role=progressbar` with `aria-valuenow`, "<done> dari <total>"),
  polling `GET /bulk-edits/{id}` every second while queued or running, and **Hentikan** (cancel). It may be closed
  meanwhile ("Tutup, lanjut di latar"); the notice links back. When it ends: "<n> diubah · <m> gagal · <k> dilewati",
  and the failures as a list: the record (a link that opens it), the message. The list reloads.
- **#/ubah-massal/<id>** shows the same result on a page of its own (the notice's link), with the model and field.
- At 400 px wide the dialog and the result page fit, buttons are at least 40 px high, every control has a label.

### 7. MCP

None. The MCP surface writes records only through transitions (0107 §6); a bulk change is made by a person in the app
(§3).

## Decisions made for this contract

1. **No `.rk` key.** What a list may edit follows from each field's type, `compute`, `read_only`, `read_only_for`,
   `hidden_for` and the workflow field, the same facts the form uses; an app does not have to name columns twice. A
   model key to switch inline editing off can come later if an app needs one.
2. **Inline edit is the form's PATCH.** No endpoint of its own, so it cannot drift from the form.
3. **Drafts only, for both.** The issue asks it for inline editing; bulk editing a submitted record would only ever
   work for a workflow state's `editable` fields (0107 §4), which are reviewed one record at a time. The kernel enforces
   it for bulk edits (`not_draft`, under the row lock); inline it is the list's choice of cells, and a submitted
   record's PATCH is refused by the save as before.
4. **A table of its own plus a queue job**, rather than the job row alone: progress per slice, a result per record,
   cancel, a person-scoped read and RLS, and a job whose args never carry a value of a field other members may not see.
5. **Selection by names or by the list's query**, at most 1,000 records, resolved when the bulk edit starts, so "all
   40 items of this supplier" does not depend on paging.
6. **The value is checked once up front** for what does not depend on the record, so a typo does not produce a
   thousand identical failures. Everything else is the per-record save.
7. **The starter's current role, per slice.** A queued action replays the roles captured at enqueue (0002); a bulk
   edit can take minutes, so it re-reads the membership and stops for a person who left.
8. **People only, from a session.** As import commits: a thousand changes are applied by someone signed in to the app.
9. **One running bulk edit per person, three per organisation**, so one person cannot fill the queue and two edits of
   the same person never race on the same records.
10. **20-second slices with a deferred hand-back**, so a request-only kernel's tick and the other jobs are never held
    behind one bulk edit.
11. **A notice when it ends**, mail off: a long edit can be left running; the inbox links back to the result.
12. **No MCP tool** (§7).
13. **Beside the field types of 0111, multilink (0115) and trees (0112)** (settled when the branches met):
    - `password`, `richtext`, `markdown` and `heading` stay out of both inline and bulk edits and are refused up front
      (`field_not_editable`): a password is write-only and never shown in a list or set from one, a formatted body is
      the form's job, and a heading holds no value. The save path would take richtext and markdown, but one body
      pasted into many records is not a list job.
    - A `multilink` is **bulk-editable but never inline**: Ubah kolom picks the names in the form's picker and the bulk
      edit replaces each record's whole list (not "add a tag"), through the same `UpdateDraft` save, so the join
      table, the 100-name limit, the link targets (checked once up front) and the history behave as on the form.
      `required` on a multilink refuses an empty list up front. Kernel `engine.BulkEditableType`, web
      `bulkedit.js` `isBulkEditable`.
    - A tree's parent link is list-editable like any link; every record's move runs the save's tree checks: a parent
      that is not a group is refused once up front (`tree_parent_not_group`, record-independent), and a move under the
      record itself or its own descendant fails that record alone with `tree_cycle`.

## Not in this contract

- Bulk edit of several fields at once, of child-table rows, or with a formula (`rate * 1.1`).
- Undo of a bulk edit (the record history keeps each record's previous value).
- Inline editing on phone cards, in the group-by view, on the board (it already moves cards) or in the tree view.
- A realtime progress event (the dialog polls).

## Consequences

- A price change on 40 items is one dialog; on 1,000 a job that reports each refusal.
- One more kernel table, one job kind and one notice kind. Every record's save is unchanged, so automations, record
  flows and webhooks fire once per edited record, as for an import.

## Tests

- Kernel (DB, `internal/server/bulkedit_test.go`): 1,000 items edited by one job with per-row failures from a field's
  `max` (0111) only where the per-record check refuses, a rule refusal, `read_only_if`, a workflow state lock (0107 §4)
  and a submitted record (`not_draft`); the value precheck (type, pattern, bounds, required); `field_not_editable` for
  computed, read-only, `read_only_for`, hidden, workflow and table fields; row scope (a record of someone else answers
  as the PATCH would); `where` selection with the 1,000 cap; session only; one per person and three per organisation;
  cancel; a job that gives up; someone else's bulk edit is 404; the finished and cancelled notices; the starter demoted
  and removed mid-way; an inline PATCH refused by `read_only_if`; the IP allowlist (0114) on every route.
- Engine unit (`internal/engine/bulkedit_test.go`): list-editable types and fields.
- Kernel (DB, `internal/server/bulkedit_glue_test.go`): password, richtext, markdown and heading refused up front; a
  multilink replaced on every record and an unknown name refused up front; a tree parent bulk edit with one record
  failing `tree_cycle` and a leaf parent refused up front.
- Backup (`internal/backup/bulkedit_test.go`): org archives carry `rk_bulk_edits`.
- Web (`web/app/test/bulkedit.test.js`): list-editable fields from meta, the editable-cell rule, the error text of a
  refused save, the result summary, the request body of a selection and of "all matching"; Playwright
  (`web/app/test_app.py`): an inline price change in Daftar, a refused inline change showing the message, a bulk edit
  of selected rows to its result, and the result page at phone and laptop width.
