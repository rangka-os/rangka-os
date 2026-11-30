# 0103 Record comments and @mentions

Status: implemented in rangka-os (30 Nov 2026) · Owner of the change: rangka-os (kernel store and engine, REST, MCP,
web app form) · Affects: rangka-apps (none: no `.rk` key changes), rangka-ai (the assistant may list and add comments
over MCP), rangka-cloud (private: a new built-in notice kind reaches the host as any other, 0066 §3) · Builds on: 0007
(approvals), 0010 (row scope), 0011 (attachments), 0027 (field visibility), 0066 (notices) · Issue:
rangka-os/rangka-os#353 (epic #333); the record timeline (#352) will read these rows

## Context

- People talk about a purchase order or an invoice in a WhatsApp group, away from the record. The next person who
  opens the record sees none of it, and the group has people who may not open the record at all.
- The kernel already has what a discussion needs around it: read permissions with row scope (0010 §5), an inbox with
  per-person mail choices (0066), the audit log, and files on records (0011), which are the closest relative of a
  comment: they belong to a record, follow its read permission and move with it when a submit names it.
- Records are identified by `(model, name)`. A submit renames `DRAFT-xxxx` to its number; a deleted record's name can
  be used again. Record history (0101) adds a per-record incarnation id `_rid` to every document table; comments are
  keyed on it as well (§7).

## Decision

### 1. Storage

```sql
create table rk_comments (
  id          text primary key,                 -- cmt_<random>
  org_id      text not null,
  model       text not null,                    -- a document model (not a child model)
  record      text not null,                    -- the record's current name
  rid         uuid,                             -- the record's incarnation (r_<model>._rid, §7)
  author      text not null,                    -- the actor id: the person's e-mail, or 'system'
  author_kind text not null default 'user',     -- user | assistant | system
  body        text not null default '',         -- the markdown subset of §3; '' once deleted
  mentions    bigint[] not null default '{}',   -- rk_users ids of the members the body mentions
  notified    bigint[] not null default '{}',   -- every member ever told about this comment; only grows (§5)
  created_at  timestamptz not null default now(),
  edited_at   timestamptz,                      -- the last edit; null = never edited
  deleted     boolean not null default false,   -- a tombstone (§4)
  deleted_at  timestamptz,
  deleted_by  text not null default '',
  seq         bigserial                         -- arrival order: the list's sort and cursor
);
create index rk_comments_record_idx on rk_comments (org_id, model, record, seq desc);
create index rk_comments_author_idx on rk_comments (org_id, author, created_at desc);
create index rk_comments_rid_idx on rk_comments (org_id, rid, seq desc);           -- §7
create index rk_comments_norid_idx on rk_comments (model) where rid is null;      -- §7, the backfill's probe
```

- Row-level security per org (`rk_org_ok(org_id)`), like `rk_notices` and the model tables.
- **No foreign keys and no `user_id` column.** The author is the actor id (the member's e-mail), as `rk_tours` and
  `rk_views` keep it: a backup reads a `user_id` column as `rk_members.user_id` and would drop the comments of a member
  who left, and a reference to `rk_sessions` or `rk_users` breaks restores (loaded in foreign-key order). `mentions` holds
  user ids but is not called `user_id`, so it does not narrow archives.
- **Author kinds.** `user`: a person, by session or token. `assistant`: the embedded assistant (auth `Via ai`) writing
  for the person it acts for; `author` is that person, so their own rights apply and the comment shows as the
  assistant's. `system`: kernel-internal actors; no route writes it yet (reserved for flows, #352). An external MCP
  client signed in through OIDC (an AI tool the person connected) writes as `user`: the person chose to act through
  it, and only the embedded assistant runs on text the person did not write.

### 2. Permissions

| Act | Who |
| --- | --- |
| List, add | Anyone who may **read** the record: the model's read permission with its `if:` and the row scope (0010 §5), evaluated on the stored record, as `GET /r/{model}/{name}` |
| Edit | The author only, within **15 minutes** of `created_at`, while not deleted |
| Delete | The author within 15 minutes; a member with role `owner` at any time. Both audited |
| Mentionable list | Anyone who may read the record |

- A record the caller may not read, or that does not exist, answers as `GET /r/{model}/{name}` does (403
  `permission_denied` or 404). Its comments are never returned anywhere: not in the list, not over MCP, not in a
  notice (§5 re-checks every recipient).
- Adding and editing are refused while the plan makes the person or the record read-only (0028 §4, action
  `comment`). Deleting is not, so an owner can always remove a comment.
- Comments are allowed on drafts, submitted and cancelled documents alike: a comment changes nothing in the record.
- Only document models (not child models) take comments: a child model answers 404.
- The 15 minutes and the right to edit or delete are decided by the kernel's clock; every listed comment carries
  `can_edit` and `can_delete` for the caller, so a client never computes them.

### 3. The body

- **Size:** 1 to 4,000 characters after trimming (422 `required`, `too_long`), counted before mentions are relabelled,
  and checked before any lock is taken or any mention is resolved. A request body over 64 KB is 413 `too_long` unread.
  At most 20 mention tokens (repeats included) and 10 distinct members (422 `too_many_mentions`).
- **Characters.** Carriage returns become `\n`; other control characters except `\n` and `\t` are removed, NUL
  included. Hidden format characters (Unicode `Cf`: bidi embeddings, overrides and isolates, zero-width spaces, the
  BOM, the soft hyphen, tag characters) are removed from bodies, names and notice texts, so they cannot disguise a link
  text or a name. The zero-width joiner (emoji sequences) and non-joiner (Persian and several Indic scripts) stay. The
  web app strips the same set again when it draws an older body.
- **The markdown subset** the web app renders: `**bold**`, `*italic*` or `_italic_`, `` `code` ``, `[text](url)`,
  bulleted (`- `, `* `) and numbered (`1. `) lists, paragraphs and line breaks, and mentions. Anything else (headings,
  tables, images, quotes, raw HTML) is shown as the text it is.
- **Rendering is strict.** Clients draw the subset as elements and text nodes, never as HTML: a `<script>` in a
  comment is the text `<script>`. A link opens only `http:`, `https:` or `mailto:` addresses, in a new tab with
  `rel="noopener noreferrer"`; any other target (`javascript:`, `data:`, a relative path) shows the link text only.
- **No unfurling.** The kernel never fetches a link in a comment (no previews, no SSRF surface), and neither does the
  web app.
- **Mentions** are written `@[Label](user:<id>)`, where `<id>` is the member's `rk_users` id. The kernel replaces every
  label with the member's current name (their full name, else "Anggota #<id>"; never any part of an e-mail) when it
  saves, so a label cannot claim to be someone else. The web app's composer shows `@Name` and writes the token for the members
  picked from the list (§6).

### 4. Editing and deleting

- `PATCH` replaces the body (same rules as §3) and sets `edited_at`; the API shows `edited: true`. The previous text is
  not kept (an edit within 15 minutes corrects a typo; the timeline of #352 shows the comment as it is now).
- `DELETE` makes the comment a tombstone: `deleted`, `deleted_at`, `deleted_by`, the body emptied. The list keeps the
  tombstone in its place (`deleted: true`, no body), so a reply below it still reads in order. Mentions stay on the row
  (ids only) so a delete cannot reset the mention rate (§5).
- Audit kinds: `comment.added`, `comment.edited`, `comment.deleted`, target `<model>/<record>`, data `{id, mentions,
  chars}` (never the body); a delete by the owner of someone else's comment adds `{by_owner: true, author}`.

### 5. Mentions and notices

- **Resolution.** Every `user:<id>` in a body must be a member of the organisation who may read the record at mention
  time (role permission, `if:`, row scope). Anything else (no such user, a user of another organisation, a member
  who may not read the record) is refused with one answer that names nobody, 422 `mention_refused` "Ada orang yang
  disebut yang tidak bisa membuka <record> atau tidak ada di tim ini. Pilih orang dari daftar saat mengetik @." The
  comment is not saved. A member who may not read the record is never in the caller's picker for it, so naming them
  would tell the caller something they could not see; nobody learns whether a user exists elsewhere. Every id is
  checked before the answer, and an id that is no member gets a read check of the same kind (the caller's own), so a
  refusal takes about as long whatever the reason.
- **No role or everyone mentions.** `@semua` or a role would tell many people at once and bypass the per-person read
  check that makes a mention safe; a flow's `notify` step (0066) is the tool for telling a role.
- **Told once per comment.** `notified` holds every member a notice about the comment was written for; it only grows.
  A write tells the mentioned members not in it (and never the author); removing a mention and adding it back tells
  nobody again and takes no notice slot.
- **Rate limits** are counted in notices sent, by send time, in a ledger the comment and the record do not own:
  `rk_mention_sends (org_id, author, author_kind, at)`, one row per mention notice written, in the same transaction,
  RLS per org, pruned after a day with the other notice chores. Neither an edit, nor deleting the comment, nor deleting
  the record (which removes its comments) resets them, and a notice sent by an edit counts from the moment it was sent:
  - at most 50 per author per rolling hour (429 `mention_rate`);
  - at most 10 per author per minute: one member's share of the organisation's mention budget (below), so one member
    never uses up everyone's (429 `mention_rate`, "Tunggu sebentar");
  - at most 5 per organisation per rolling hour for the assistant's comments (429 `mention_rate`), on top of the
    author's limits;
  - each count runs under a transaction-level advisory lock (per author; per organisation for the assistant;
    contract 0040 allows no session locks), so concurrent writes are counted one after another. The lock is tried,
    never waited for: a write that finds another write of the same author (or another assistant mention in the
    organisation) still being sent is refused with 429 `mention_busy` "Komentar dengan sebutan sebelumnya masih
    dikirim. Coba kirim lagi sebentar lagi.", so no request holds a pool connection while it waits.
- **The notice.** Each member to tell gets one notice of the built-in kind `kernel.comment.mentioned` through 0066:
  - id `kernel.comment.mentioned:<comment id>:<user id>`;
  - severity `info`; to `emails: [<member>]`; record = the comment's record, so 0066 §4.1 checks read access again
    when it writes the row;
  - title "<author> menyebutmu di <record>"; text: the comment as plain text, markup removed, cut to 140 characters.
    Nothing else from the record: no field values;
  - link `/app/#/r/<model>/<record>`; data `{model, name, comment}`;
  - **mail** goes out per the recipient's notice choices (Pengaturan › Notifikasi). The kind's default is **on**: a
    mention is addressed to one person. With a host configured, the host mails per its own preferences (0066 §4.2);
  - **WhatsApp** is not sent by the kernel (0066 "Not in this contract"). A host that forwards notices to WhatsApp does
    so for this kind like any other.
- **The assistant's mentions** (author kind `assistant`) are inbox only: never mailed, whatever the recipient chose,
  and never posted to the host (which would mail them). The title says so: "Asisten (atas nama <author>) menyebutmu di
  <record>", and every address in the excerpt (`scheme://…`, `www.…`, `mailto:…`, a bare domain such as
  `contoh.com/masuk`) becomes "[tautan]". Text the
  assistant reads (a customer's note, a received mail) can steer it, so its reach is the inbox of people who may
  already open the record, five times an hour. The MCP layer has no confirm step to borrow (only `rangka_approve`
  needs a person, and it decides, it does not confirm); a later contract may turn an assistant's mention into a
  proposal the person confirms.
- **A budget of their own.** Mention notices count against a per-organisation budget of 30 per minute, separate from
  the 60 of every other notice (0066 §3 as amended): a mention flood never drops an
  approval request, and with each member held to 10 a minute it takes three members to fill it. Like every notice
  budget it is exact while no two units emit at once and soft otherwise (0066 §3 as built). Past the budget
  the mention is dropped and counted (`notice.dropped`); the member is not added to `notified`, so a later edit can
  still tell them.
- 0066 §4.1 said "No tool can create a notice". A mention in `rangka_comment_add` (§8) is the one way an MCP call
  raises one, under every rule above.

### 6. Lifecycle of the record

| Record event | Comments |
| --- | --- |
| Submit renames `DRAFT-xxxx` to its number | Moved to the new name in the submit's transaction, as attachments and approvals are |
| Cancel | Stay; commenting goes on |
| Amend | Stay on the cancelled original. The amended draft is a new record and starts without comments; its Info links the original |
| Delete | Deleted in the record delete's transaction, tombstones included, so a record created again under the same name never shows them |

- **Concurrency.** Adding a comment locks the record row `for key share` in its transaction, so a delete or a submit
  rename running at the same time waits for it, and then moves or deletes the new comment too.
- **Retention.** Comments live as long as their record. Tombstones are kept with it. Org and whole-database archives
  carry `rk_comments` like any other org table (no special handling).

### 7. The record incarnation (`_rid`)

`_rid` (a uuid every document row gets on insert, kept by a submit's rename, contract 0101 §1a) gives a comment the
record's incarnation, not just its name:

1. `rk_comments.rid uuid` (nullable), set on insert from the record row read under the `for key share` lock of §6.
   A record whose own uid the 0101 backfill has not reached yet gives `null`.
2. **Backfill.** The record uid backfill (`BackfillRIDs`: `rangka serve` at start and every minute, the request-only
   tick, `rangka migrate`, a restore) fills the comments after the record tables, in the same run, with the 0101 §1a
   pattern: the one connection the run holds, batches of 1,000 rows in short transactions that first clear the
   row-level org (`set_config('rangka.org', '', true)`) and take the transaction advisory lock
   `hashtextextended('rk_rid_backfill|rk_comments', 101)` (skipped while another runner holds it), rows writers hold
   skipped (`for update skip locked`). It is exact by name: a delete removes a record's comments, so a comment's
   `(org_id, model, record)` is its live record's. It takes only comments whose record already has a uid; the others
   wait for their record table's backfill. Comments are human-written, so this is small next to the record tables;
   whether any is left is one probe of the partial index `rk_comments (model) where rid is null`. Comments that can
   never get a uid (a model whose table is gone) never hold the backfill's `done` back.
3. **Listing** is by `rid` (index `(org_id, rid, seq desc)`) merged with the rows still without one by name (the
   record index, `rid is null`), each an ordered scan, newest first. A row of another incarnation under the same
   name is never listed. A record without a uid yet lists by name only.
4. The submit move stays (it keeps `record`, the name shown and audited, current), and so does the delete. If #350
   (restore a deleted record) wants deleted records' comments back, the delete becomes a tombstone by `rid`.

No API shape changes: `rid` stays inside the kernel, as 0101 keeps `_rid`.

### 8. API

Session or token of a person (`/api/v1`). A `members:write` or `secrets:host` token gets 403 `scope_limited`.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/r/{model}/{name}/comments` | `?limit=50&before=<id>` → `{data: [comment], next}`, newest first; `next` is the id to pass as `before` for older comments, null at the end. `limit` 1–200 |
| POST | `/r/{model}/{name}/comments` | `{body}` → 201 comment. 422 `required`, `too_long`, `mention_refused`, `too_many_mentions`; 413 `too_long` (request over 64 KB); 429 `mention_rate`, `mention_busy` |
| PATCH | `/r/{model}/{name}/comments/{id}` | `{body}` → the comment. 403 `not_author`, 409 `edit_window_passed`, 409 `deleted` |
| DELETE | `/r/{model}/{name}/comments/{id}` | 204. 403 `not_author`, 409 `edit_window_passed` |
| GET | `/r/{model}/{name}/comments/mentionable` | `?q=&limit=20&offset=0` → `{data: [{id, name}], next}`: the members who may read the record whose name contains `q`, by name, `limit` 1–50, the caller included; `next` is the next offset, null at the end. Names only, never e-mails |

A comment:

```json
{"id": "cmt_…", "model": "purchase_order", "record": "PO-0012",
 "author": {"id": "rina@toko.id", "name": "Rina", "kind": "user"},
 "body": "@[Budi](user:7) cek stok **besok** ya", "mentions": [7],
 "created_at": "2026-11-30T03:04:05Z", "edited_at": null, "edited": false, "deleted": false,
 "can_edit": true, "can_delete": true}
```

A tombstone has `"deleted": true`, `"body": ""` and `"mentions": []`. `author.id` is the e-mail, as attachments show
`created_by`. Realtime: none in this contract. The form does not listen to the event stream; the web app reloads the
comments when the page becomes visible again and after the person's own changes.

**MCP** (§5's notice rules apply):

| Tool | Arguments | Result |
| --- | --- | --- |
| `rangka_comments` | `model`, `name`, `before?` | The record's newest 50 comments, as `GET …/comments` |
| `rangka_comment_add` | `model`, `name`, `body` | The new comment, as `POST …/comments`. Called by the embedded assistant, the comment's `author.kind` is `assistant` |

Both are open to the embedded assistant. There is no MCP edit or delete: the assistant's mistakes are deleted by the
person, in the app, within 15 minutes, or by the owner.

### 9. Web app

- **Komentar** is a section of the form's side panel (`DocPanel`, after Lampiran) on a saved record; on a phone the
  panel sits below the form, so the section is full width there.
- The list shows the oldest of the loaded page first, newest at the bottom, with "Muat komentar sebelumnya" for older
  pages. Each comment: initials, name, "Asisten" beside an assistant's comment, the time ("baru saja", "5 mnt lalu",
  "14.05", "27 Okt"), "(diubah)" when edited, and the body drawn as §3 says. A tombstone reads "Komentar ini dihapus".
- **Composer:** a text area ("Tulis komentar… ketik @ untuk menyebut orang") and "Kirim". Typing `@` opens a list of the
  members who may read the record; each query goes to `…/mentionable?q=` (debounced, the newest answer wins), so
  every reader can be found however many there are; the list opens above the box; arrow keys, Enter and Escape work;
  picking one writes `@Name` and remembers the pick. On send, every remembered `@Name` still in the text becomes the
  token of §3. Ctrl/⌘+Enter sends. A hint under the box names the markup: "**tebal**, *miring*, `kode`, - daftar".
- **Edit / Hapus** show on a comment while `can_edit` / `can_delete`; Hapus asks first ("Hapus komentar ini?").
- Errors from §5 show under the composer in the kernel's words; the text stays in the box.
- At 400 px wide the composer and its picker fit the screen, and every button is at least 40 px high.

## Contract changes

**rangka-os**
- Kernel: `rk_comments` (RLS), the engine's comment unit of work, the submit move and the delete in the record's
  transaction, the built-in notice kind `kernel.comment.mentioned` (listed in Pengaturan › Notifikasi), audit kinds of
  §4, the routes of §8, MCP `rangka_comments` and `rangka_comment_add`.
- Web app: `comments.js` (the section, the renderer, the composer and its picker), `api.js` calls, unit tests, a
  Playwright scenario at phone width.
- Docs: REST and MCP references.

**rangka-ai**: may list and add comments through the two tools.

## Not in this contract

- Reactions, threads (replies to a comment), pinning, attachments in a comment.
- Mentioning roles or everyone (§5).
- Realtime comment events on the event stream.
- The record timeline that merges comments, history and approvals (#352).
