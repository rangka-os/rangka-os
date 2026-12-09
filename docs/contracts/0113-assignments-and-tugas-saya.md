# 0113 Assignments and the Tugas saya inbox

Status: implemented in rangka-os (9 Dec 2026) · Owner of the change: rangka-os (kernel store and engine, REST, MCP,
web app form, list and Tugas saya screen) · Affects: rangka-apps (none: no `.rk` key changes), rangka-ai (the assistant
may list, assign and complete over MCP), rangka-cloud (private: two new built-in notice kinds reach the host as any
other, 0066 §3) · Builds on: 0010 (row scope), 0066 (notices), 0103 (comments: the per-record side table, the member
picker and the person-to-person notice budget), 0104 (delete steps) · Issue: rangka-os/rangka-os#354 (epic #333)

## Context

- Work on a record is handed over by word of mouth or in a chat group: "Budi, tolong cek PO-0012 sebelum Jumat". The
  record does not show who has it or by when, and nobody has one place that lists what is theirs to do.
- The kernel already has the pieces around it: read permissions with row scope (0010 §5), an inbox with per-person mail
  choices (0066), the member picker of comments (0103 §8: the members who may read a record) and per-record side tables
  that follow a record's submit rename and delete (0103 §6, 0104 §2).
- An assignment changes nothing in the record. Like a comment it needs no model key, no change set and no field.

## Decision

### 1. Storage

```sql
create table rk_assignments (
  id           text primary key,                -- asg_<random>
  org_id       text not null,
  model        text not null,                   -- a document model (not a child model)
  record       text not null,                   -- the record's current name
  assignee     bigint not null,                 -- rk_users id of the member who has the task
  assigned_by  text not null,                   -- the actor id (e-mail) who handed it over
  by_kind      text not null default 'user',    -- user | assistant
  due_on       date,                            -- the due date; null = none
  note         text not null default '',        -- plain text, up to 500 characters
  state        text not null default 'open',    -- open | done | cancelled
  created_at   timestamptz not null default now(),
  closed_at    timestamptz,
  closed_by    text not null default '',        -- the actor id who closed it; 'system' for a member who left (§6)
  overdue_told boolean not null default false,  -- the overdue notice for the current due_on went out (§5)
  seq          bigserial
);
create unique index rk_assignments_open_uq on rk_assignments (org_id, model, record, assignee) where state = 'open';
create index rk_assignments_mine_idx on rk_assignments (org_id, assignee, state, due_on);
create index rk_assignments_record_idx on rk_assignments (org_id, model, record, seq desc);
create index rk_assignments_by_idx on rk_assignments (org_id, assigned_by, created_at desc);
create index rk_assignments_overdue_idx on rk_assignments (due_on) where state = 'open' and not overdue_told;
```

- Row-level security per org (`rk_org_ok(org_id)`), like `rk_comments`.
- **The assignee is a user id, not an e-mail.** The person keeps their tasks when their address changes (0043), with
  no move step. The column is not called `user_id`, so an org archive does not narrow it to current members (0103 §1).
  `assigned_by` and `closed_by` are actor ids, as `rk_comments.author` is.
- One row per person: handing one record to three people writes three rows, each closed on its own.
- **At most one open assignment per person per record** (the partial unique index). Assigning someone who already has
  one changes nothing and answers the open one (§7).

### 2. Permissions

| Act | Who |
| --- | --- |
| List a record's assignments, assign | Anyone who may **read** the record: the model's read permission with its `if:` and the row scope (0010 §5), as `GET /r/{model}/{name}` |
| Be assigned | A member of the organisation who may read the record at assign time (the same check, for them) |
| Mark done | The assignee, the person who assigned it, or a member with role `owner` |
| Cancel, change the due date or note | The person who assigned it, or the owner |
| Tugas saya | The caller's own assignments only |

- A record the caller may not read, or that does not exist, answers as `GET /r/{model}/{name}` does (403 or 404).
- An assignee who is not a member, a member of another organisation, or a member who may not read the record gets one
  answer that names nobody: 422 `assignee_refused` "Ada orang yang dipilih yang tidak bisa membuka <record> atau tidak
  ada di tim ini. Pilih orang dari daftar." Nothing is saved. Every id gets the same checks before the answer (0103 §5).
- Assigning and changing are refused while the plan makes the person or the record read-only (0028 §4, action
  `assign`). Done and cancel are not: closing work never stops.
- Only an open assignment can be changed, done or cancelled (409 `closed`). There is no reopen: assign again.
- Every listed assignment carries `can_done`, `can_cancel` and `can_edit` for the caller.
- A token minted for the member API (`members:write`) or the host's secrets gets 403 `scope_limited`, as comments.

### 3. Input

- `assignees`: 1 to 10 distinct user ids (422 `required`, `too_many_assignees`).
- `due_on`: `YYYY-MM-DD` or null (422 `invalid` otherwise). A date before today (the kernel's location, `Engine.Today`) is 422 `due_in_past`
  when it is set or changed; keeping an overdue date while changing the note is allowed.
- `note`: 0 to 500 characters after the normalisation of 0103 §3 (line breaks, control and hidden format characters
  removed), 422 `too_long`. Plain text: clients show it as text, never as markup.
- A request body over 16 KB is 413 `too_long`.

### 4. Rate

Counted from `rk_assignments` itself (rows by `assigned_by` and `created_at`), under a transaction advisory lock per
assigner that is tried, never waited for (429 `assign_busy` while another assignment of the same person is being
written, 0103 §5):

- at most 10 new assignments per assigner per minute and 100 per rolling hour (429 `assign_rate`);
- at most 5 an hour per organisation for the embedded assistant's assignments (429 `assign_rate`).

Deleting a record removes its assignments (§6), so a member who may delete records can reset their own count. That
needs delete permission and leaves an audit entry per delete, so no ledger of its own is kept.

### 5. Notices

Two built-in kinds, listed in Pengaturan › Notifikasi:

| Kind | When | To | Severity, mail default | Budget |
| --- | --- | --- | --- | --- |
| `kernel.assignment.assigned` | A new assignment, unless the assignee assigned themselves | The assignee | info, mail on (addressed to one person) | The person-to-person budget of mentions (0103 §5: 30 a minute per organisation) |
| `kernel.assignment.overdue` | Once per assignment and due date, when today is past `due_on` and it is still open | The assignee | warn, mail on | The system budget (0066 §3) |

- **Assigned:** id `kernel.assignment.assigned:<id>`; title "<name> menugaskanmu di <record>"; text "Tenggat 12 Des
  2026. <note>" (the note cut to 140 characters; without a due date only the note; without both "Buka <record> untuk
  melihat tugasnya."); link `/app/#/r/<model>/<record>`; data `{model, name, assignment}`; record = the record, so 0066
  §4.1 checks read access again. Nothing else of the record. An assignment the embedded assistant made is inbox only
  (never mailed or posted to the host), titled "Asisten (atas nama <name>) menugaskanmu di <record>", and the addresses
  in its note become "[tautan]" (0103 §5).
- **Overdue:** id `kernel.assignment.overdue:<id>:<due_on>`; title "Tugas di <record> lewat tenggat"; text "Tenggatnya
  12 Des 2026. <note>"; same link and data. The notice chores (`rangka serve` every minute, the tick of a request-only
  kernel) send at most 20 per organisation per run, oldest due date first, as the kernel; each assignment is marked
  `overdue_told` in the same transaction whether or not the notice reached the inbox (the assignee may have lost read
  access; past the budget it is dropped and counted, 0066 §3). Changing `due_on` clears `overdue_told`, so a new date
  that passes tells again under a new id.
- The person who assigned is not told when a task is done or overdue: the record's Tugas section shows it.

### 6. Lifecycle

| Event | Assignments |
| --- | --- |
| Submit renames `DRAFT-xxxx` to its number | Moved to the new name in the submit's transaction, as comments are |
| Cancel, amend | Stay on the original record; the amended draft starts without any |
| Delete | Deleted in the record delete's transaction (a delete step, 0104 §2), closed ones included, so a record created again under the name starts without them. A record restored from Sampah comes back without them |
| A member leaves the organisation (Tim, member API) | Their open assignments there are cancelled in the same transaction, `closed_by` = `system` |

Adding an assignment locks the record row `for key share` (0103 §6), so a delete or a submit rename running at the same
time waits and then moves or deletes it too. Org and whole-database archives carry `rk_assignments` as any org table;
`rename_model` moves its rows and a model purge deletes them (it names a model, as `rk_comments`).

Audit kinds: `assignment.added`, `assignment.edited`, `assignment.done`, `assignment.cancelled`, target
`<model>/<record>`, data `{id, assignee, due_on}` (never the note).

### 7. API

Session or token of a person (`/api/v1`).

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/assignments` | `{data: [assignment]}`: open first (by due date, none last), then closed, newest first; at most 200 |
| POST | `/r/{model}/{name}/assignments` | `{assignees: [id], due_on?, note?}` → 201 `{data: [assignment], created: n}`: one per assignee; an assignee who already has an open one gets it back unchanged and no notice. 422 `required`, `too_many_assignees`, `assignee_refused`, `due_in_past`, `too_long`; 429 `assign_rate`, `assign_busy` |
| PATCH | `/r/{model}/{name}/assignments/{id}` | `{due_on?, note?}` → the assignment. 403 `not_assigner`, 409 `closed` |
| POST | `/r/{model}/{name}/assignments/{id}/done` | → the assignment. 403 `not_allowed`, 409 `closed` |
| POST | `/r/{model}/{name}/assignments/{id}/cancel` | → the assignment. 403 `not_assigner`, 409 `closed` |
| GET | `/r/{model}/{name}/assignments/assignable` | `?q=&limit=20&offset=0` → `{data: [{id, name}], next}`: the members who may read the record, as `…/comments/mentionable` |
| GET | `/assignments` | Tugas saya: `?state=open\|closed&limit=50&offset=0` → `{data: [assignment], next, open, overdue}`: the caller's own. Open: overdue first, then by due date (none last), then oldest first; closed: newest closed first. `open` and `overdue` count the caller's open assignments |

`GET /r/{model}` (and `/aggregate/{model}`, `/export/{model}`) take `assigned_to=me`: only the records with an open
assignment of the caller, and-ed with every other filter. Any other value is 400 `bad_request`: a list never shows
someone else's queue.

An assignment:

```json
{"id": "asg_…", "model": "purchase_order", "record": "PO-0012", "title": "Kopi Gayo 20 kg",
 "assignee": {"id": 7, "name": "Budi"}, "assigned_by": {"id": "rina@toko.id", "name": "Rina", "kind": "user"},
 "due_on": "2026-12-12", "overdue": false, "note": "Cek stok sebelum dikirim", "state": "open",
 "created_at": "2026-12-09T03:04:05Z", "closed_at": null, "closed_by": null,
 "can_done": true, "can_cancel": false, "can_edit": false}
```

- `title` is the record's title field when the caller may see it, else "". `overdue` is `due_on` before today while
  open. `closed_by` is `{id, name}` once closed.
- In Tugas saya an assignment whose record the caller can no longer read (a role or row scope changed since) is left out
  of `data`; `open` and `overdue` still count it, so the counts never need a read check per row.

**MCP:**

| Tool | Arguments | Result |
| --- | --- | --- |
| `rangka_tasks` | `state?` (`open`, `closed`) | The caller's newest 50, as `GET /assignments` |
| `rangka_assign` | `model`, `name`, `assignees`, `due_on?`, `note?` | As `POST …/assignments`. From the embedded assistant, `assigned_by.kind` is `assistant` (§4, §5) |
| `rangka_task_done` | `model`, `name`, `id` | As `POST …/assignments/{id}/done` |

All three are open to the embedded assistant.

### 8. Web app

- **Tugas** is a section of the form's side panel (after Komentar) on a saved record: each assignment with the
  assignee, the due date ("Tenggat 12 Des", red "Lewat tenggat" when overdue), the note as text, who assigned it, and
  "Selesai" / "Batalkan" while `can_done` / `can_cancel`. Closed ones are folded under "Selesai dan dibatalkan (n)".
  "Tugaskan" opens a small form: people (a search box over `…/assignments/assignable`, picked people as removable
  chips), "Tenggat" (a date input, not before today) and "Catatan".
- **Tugas saya** (`#/tugas`) is pinned in the sidebar with the open count as its badge. Tabs "Terbuka" and "Selesai";
  each row shows the record (model label, title or name, a link to it), the due date or "Tanpa tenggat", who assigned
  it and the note; overdue rows come first with a "Lewat tenggat" tag. "Selesai" on a row closes it and it leaves the
  list at once. Empty: "Tidak ada tugas terbuka. Tugas yang diberikan kepadamu muncul di sini."
- **List filter:** the list toolbar has a "Ditugaskan ke saya" toggle (`aria-pressed`) that adds `assigned_to=me`; it is
  kept with the list's other preferences.
- At 400 px wide every control fits and buttons are at least 40 px high; every control has a label for screen readers.

## Decisions made for this contract

1. **A kernel side table, no `.rk` key.** Every document model takes assignments, as every one takes comments. A model
   key to switch them off can come later if a business asks; nothing in the record changes.
2. **One row per assignee.** "Assignee(s)" in the issue is several rows, so each person closes their own and Tugas saya
   stays a simple per-person query.
3. **A date, not a time.** Small businesses hand over work "by Friday"; overdue is the day after `due_on` in the
   kernel's location.
4. **Done and cancel are different people.** The assignee says they did it; only the person who handed it over (or the
   owner) withdraws it, so a task cannot quietly disappear from someone's queue by their own hand.
5. **The picker is the comment picker.** `…/assignments/assignable` answers what `…/comments/mentionable` answers; it
   has its own path so a client of assignments does not depend on comments.
6. **Notices to the assignee only.** The issue asks for a notice on assign and on overdue; the person who assigned sees
   the state on the record and is not told again.
7. **The assigned notice shares the mention budget**, so handing out work in bulk never drops an approval request;
   overdue notices are paced by the chores (20 per organisation per run) and count against the system budget.
8. **No timeline entries.** The record timeline (0105) is not extended in this contract.
9. **`assigned_to` takes `me` only**, as a query parameter, not a saved-view field: saved views (0102) are unchanged and
   the toggle is a list preference.

## Not in this contract

- Reassigning (cancel and assign again), reopening, recurring tasks, reminders before the due date.
- Assigning a role or a team; assigning from a flow step.
- Timeline entries, realtime assignment events on the event stream, assignment fields in saved views.

## Consequences

- People see what is theirs in one place, across apps, without anyone writing a model for it.
- Two more built-in notice kinds; the notice chores grow one indexed query per run.
- A later contract can let a flow step assign (with the same table and notices).

## Tests

- Kernel (DB, `internal/server/assignments_test.go`): assign, list, done, cancel, edit and who may do each; read
  permission and row scope on the record and for the assignee (one refusal answer); input limits; the rate limits;
  the assigned notice (and none for self); the overdue notice once per due date via the chores, again after a new date;
  `assigned_to=me` on list and aggregate; submit rename, record delete and a member leaving; the MCP tools; tokens
  limited to the member API.
- Backup (`internal/backup/assignments_test.go`): whole and org archives carry assignments.
- Web (`web/app/test/assignments.test.js`): due date text, overdue, sorting helpers, error texts, the Tugas saya hash;
  Playwright (`web/app/test_app.py`): assign on a record, see it in Tugas saya, mark it done and see it leave the inbox.
