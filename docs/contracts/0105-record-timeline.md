# 0105 Record timeline

Status: implemented in rangka-os (30 Nov 2026) · Owner of the change: rangka-os (kernel store and engine, REST, SSE,
MCP, web app form) · Affects: rangka-apps (none: no `.rk` key changes), rangka-ai (a read tool), rangka-cloud (none)
· Builds on: 0007 (approvals), 0010 (row scope), 0027 (field visibility), 0040 (connections, realtime), 0066
(notices), 0101 (record history and `_rid`), 0103 (comments) · Issue: rangka-os/rangka-os#352

## Context

What happened to a record is spread over five places: its versions (0101), its comments (0103), its approval requests
(0007), its files, and the notices people got about it (0066). The form shows each in its own corner, none of them
live. People want one list, newest first, that updates while they look at it: "who changed the price, who approved
it, what did they say".

The list must not become a way around any of those places' own rules, must stay cheap on a record with a huge
history, and must not broadcast record content.

## Decision

### 1. One list from the existing sources

No new table. `GET /api/v1/r/{model}/{name}/timeline` merges, newest first:

| Kind | Source | Entry payload |
| --- | --- | --- |
| `version` | `rk_record_versions` (0101) | `version`: the 0101 version item |
| `status` | the same versions: a submit, a cancel, or an update of the model's `status` field | `status: {op: submitted \| cancelled \| changed, field?, label?, from?, to?}` and `version` |
| `comment` | `rk_comments` (0103) | `comment`: the 0103 comment object (tombstones included) |
| `approval` | `rk_approvals` (0007), document requests only | `approval: {id, event: requested \| approved \| rejected, state, verb, policy, label, by, reason?}`; a request is one entry at its request time and, once decided, a second at its decision time |
| `attachment` | `rk_attachments` | `attachment: {id, filename, content_type, size, by, url}` |
| `notice` | `rk_notices` (0066), the caller's own rows | `notice: {id, kind, severity, title, text, link, read, mail?}` |

Every entry: `{id, kind, at, <payload>}`. `id` is stable (`v:<version id>`, `c:<comment id>`, `ar:` / `ad:<approval
id>` for request / decision, `a:<attachment id>`, `n:<notice id>`), so a client merges pages and live reloads by it.

A status entry is a version shown differently, never a second row: the version's masking (§3) decides whether it is
there at all.

### 2. Keyed by the record incarnation

The timeline is the record's incarnation (`r_<model>._rid`, 0101 §1a), never every record that once had the name.
The name is only shown.

- Versions: `rid`, as 0101. A record the uid backfill has not reached has no versions yet.
- Comments: `rid` (0103 §7), and rows the backfill has not reached yet by name.
- Approvals: new nullable `rk_approvals.rid`, set on insert from the held record. Rows from before it are read by
  `(model, name)` and only when requested at or after the record's `created_at`: an earlier record of the name is
  another incarnation. Flow approvals carry none.
- Attachments: new nullable `rk_attachments.rid`, set on upload. Rows from before it: by name, created at or after
  the record's `created_at`. A connector's mail attachments carry none.
- Notices: new nullable `rk_notices.rid`, set when the notice names a record (`record:` of the event). Rows written
  before this contract carry none and are not listed (they stay in the inbox and expire after 90 days). The uid is
  never in `data`, so it never reaches the host.

`rid` stays inside the kernel, as 0101 keeps `_rid`. None of these columns is backfilled. Instead the rows without one
get a uid at the two moments a name changes hands:

- **A delete** stamps the deleted record's uid on its approvals and attachments that have none (a random uid when the
  record itself had none yet), in the delete's transaction, before the requests are voided. A later record that takes
  the name, however and whenever it was created (a draft numbered by a submit was created before it held the name),
  never lists them.
- **A submit's rename** gives the draft's approvals and attachments without a uid the record's uid, when they were
  made since the record was created (an older one belongs to an earlier record of the draft name).

After that, rows without a uid exist only for records deleted before this contract; the creation-time guard covers
them except when the reusing record is older than the rows (a draft numbered later), which only legacy data can hit.
Notices without a uid are never listed, so they need no stamp (and finding them by `data` would scan the inbox).

### 3. Each source keeps its own visibility rule

The caller must first pass the read check of `GET /r/{model}/{name}` (permission with its `if:`, row scope, clock
fields refreshed): 403 or 404 as that route answers; child models 404. Then each entry passes its source's rule:

- **version / status**: 0101 §7 exactly. Fields hidden from the caller by the current rules are left out; a version
  left with nothing the caller may see is left out whole (except created, submitted, cancelled, deleted); a model with
  `track_changes: false` contributes nothing. A status entry from a field change exists only when the caller may see
  the `status` field.
- **comment**: 0103 §2, a reader of the record reads all its comments; tombstones show without body.
- **approval**: 0007 / `GET /approvals/{id}`: a document request is visible to whoever may read its record. Flow
  approvals (`model = ''`, visible to their approver roles and the owner) are not in the timeline; finding them per
  record would need the flow event's arguments, which are not indexed. `reason` is a rejection's reason, as the
  approvals inbox shows it.
- **attachment**: `GET /r/{model}/{name}/attachments`, a reader of the record lists them. A deleted file's row is
  gone and is not listed (its audit entry is not a timeline source).
- **notice**: 0066 §4.1, an inbox is its owner's alone. Only rows with `user_id` = the caller's own `rk_users.id`
  are read: never another member's notice, never its recipients, never a count of who else was told, also not for the
  owner. A token minted for the member API or the host's secrets (`members:write`, `secrets:host`), dev-open callers
  and kernel actors hold no inbox and get no notice entries, over REST and MCP alike (one helper decides it for the
  inbox, the timeline and MCP; MCP `rangka_notices` reads nothing for such a token).
- **mail**: a notice entry carries `mail` only for the mail the kernel itself sent that same person for that notice
  (the `notice_mail` job, 0066 §4.2): `queued`, `sent` or `failed`. Mail the host sends is unknown to the kernel and
  not shown. A flow's `notify_email` mail names no record and keeps its addresses in job arguments: it is never a
  timeline entry, so nobody sees another person's address.

### 4. Paging, cursor and bounds

- `?limit=` 1 to 100 (default 30) and `?before=<cursor>`, the `next` of the previous page; answer
  `{data: [entry], next}`, `next` null on the last page. A page can hold fewer than `limit` entries, even none, and
  still have `next` (see below); a client offers "Muat lebih lama" then.
- Order: `(at, source, key)` descending. `source` breaks ties between sources (notice, attachment, comment, approval
  request, approval decision, version); `key` is the source's own sequence (version id, comment seq, notice seq) or
  id (approval, attachment, compared byte-wise).
- **Every source query is one ordered index scan of one incarnation with a LIMIT**: `limit + 1` rows below the cursor
  in `(at, key)` order, two branches merged with `union all` where a by-name fallback exists. Indexes:
  `rk_record_versions (org_id, rid, at desc, id desc)`, `rk_comments (org_id, rid, created_at desc, seq desc)`,
  `rk_approvals (org_id, rid, requested_at desc)` and `(org_id, rid, decided_at desc)` where decided,
  `rk_attachments (org_id, rid, created_at desc)`, `rk_notices (org_id, user_id, rid, at desc)` where `rid` is set.
  At most six sources per page.
- Versions hidden from the caller: the version source reads batches of a fixed 50 versions, as 0101's history reads do (or `limit + 1` when
  larger), whatever the page's limit, until it has `limit + 1` visible versions, or has read 2,000 versions or 2 MiB
  of stored history (each version charged 256 bytes on top), the bounds of 0101 §7. A flood of hidden versions costs
  at most 41 version queries per page, also at `limit=1`, and few pages.
- **The merge.** A source that returned as many rows as it asked for may hold more; the position of the last row it
  read (seen by the caller or not) is its frontier. Only entries at or above the highest frontier are answered, since
  an entry below it could have an unread row before it. `next` is the last answered entry's position on a full page,
  else that frontier. Every page reads at least one row below the cursor, so paging always moves on, also through
  rows the caller may not see.
- **The cursor is sealed**: `1.<µs since epoch>.<source>.<key>.<tag>` encrypted and authenticated with AES-256-GCM
  (random nonce, the org and model as additional data) under the kernel's cursor key, then base64url. The client
  can neither read it (a frontier may be a version hidden from the caller: its time and id stay inside) nor forge or
  move it. The key is a row of `rk_keys` (`kid = timeline-cursor`), made by the first kernel that needs it with
  `insert … on conflict do nothing`, shared by every instance and cached; it is read before the unit of work opens
  its transaction, so no second connection and no session state (0040 §5). A restore starts `rk_keys` empty: old
  cursors are refused and the web app starts over at the newest page.
- Inside the seal, `tag` is 10 hex characters of `sha256(org | model | rid)`, or of the name while the record has no
  uid; a cursor made with the name's tag is still taken after the record got its uid (the backfill or a write may
  give it one between two pages). A cursor of another record or incarnation, a bad seal, version, source, key shape
  (digits, or `apr_` / `att_` and letters and digits) or time is 400 `bad_request`. A cursor is a position, never a
  grant.

### 5. Live updates

Over the existing event stream (`GET /api/v1/events`, `realtime/hub.go`), never a new listener:

- `record` events gain `was`: the name a submit renamed the record from, so a viewer of a draft follows it to its
  number.
- New `timeline` event `{model, name}`: a comment added, edited or deleted; a file attached or removed. It carries no
  content, kind or actor.
- Approval requests and decisions already send `approval` events; notices already send `notice` events to their
  recipient only.
- **One stream per page.** The web app opens one EventSource for the whole page (`events.js`) and every view
  (notices, Linimasa) listens on it, so a browser with several tabs stays far from the six HTTP/1.1 connections per
  site. Views poll only while that stream is not live.
- **Request-only kernels** run no hub: `GET /api/v1/events` answers `409 {"error": {"code": "realtime_poll"}}` at once
  (0040 §4), the browser gives the stream up, and notices and Linimasa reload every 60 s while the page is visible.
- Filtering per viewer as today: a `timeline` event is filtered exactly as its record's `record` event (row-scope
  fields carried in the event and never sent, then read permission on the stored record per subscriber); `approval`
  through `GET /approvals/{id}`'s rule; `notice` to its recipient. The client reads what changed through
  `GET …/timeline`, which applies §3. No record content is ever pushed.
- **Connections (0040 §5).** Events are `pg_notify`'d inside the writing transaction (transaction-scoped, delivered on
  commit; fine behind a transaction pooler). The only `LISTEN` is the hub's existing dedicated connection under
  `rangka serve`; this contract adds none. As before, behind a transaction-mode pooler that connection has to reach
  Postgres directly (or a session-mode pool).

### 6. MCP

`rangka_record_timeline {model, name, limit?, before?}` (read only): the same answer as the REST route for the same
caller, the caller's own notices included.

### 7. Web app

The form of every saved record gets the tab **Linimasa** after its own tabs (before Riwayat when the model is
tracked). Entries: an icon per kind, who and what in Indonesian ("menyetujui · Persetujuan manajer", "mengajukan
dokumen ini", "berkomentar", "melampirkan file", "Notifikasi untukmu"), the time, then the details (field old → new
as Riwayat draws them, the comment body as Komentar draws it, a rejection's reason, the file's link and size, the
notice's text and "Juga dikirim ke emailmu"). While the tab is open it listens to the stream and merges the newest
page in; new entries are marked briefly (no animation under reduced motion) and announced to screen readers. A
`record` event naming this draft as `was` moves the form to the number with the tab kept. At phone width the list is
one column with the icon rail on the left; nothing scrolls sideways.

## Consequences

- Migration: three nullable columns (instant) and seven indexes. `rk_record_versions` and `rk_comments` are new in
  this release, so their indexes cost nothing. The `rk_approvals` and `rk_attachments` indexes scan human-sized
  tables. `rk_notices_rid_idx` is partial (`rid is not null`), but building it still reads the inbox once (at most 90
  days of rows) while the migration holds its lock.
- A timeline page costs up to six indexed queries plus the masking of at most a bounded set of versions.
- Not in the timeline: flow approvals, deleted attachments, the audit log, other members' notices, any outgoing mail
  but the caller's own notice mail.

## Tests

`internal/store/timeline.go` queries, `internal/engine/timeline_test.go` (merge bound, cursor checks, all sources and
paging at limits 1–5, incarnation guards, masking and a 5,000-version hidden flood), `internal/server/timeline_test.go`
(notices are the caller's own, recipients never leak, the record gate, a forged cursor, SSE `was`, `approval` and
content-free `timeline` events, no event to a member who cannot read the record, HTTP paging, MCP),
`web/app/test/timeline.test.js`, `web/app/test/form.test.js` (`withRecordTabs`) and the live scenario
`test_timeline_live_approval` in `web/app/test_app.py` (1280 and 400 px).
