# 0145 Personal reminders on records

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel store, engine, scheduler, REST,
MCP, web app form and Terjadwal page) · Affects: rangka-apps (none), rangka-ai (Zafdoz may list and set the person's
own reminders over MCP), rangka-cloud (private: a new built-in notice kind reaches the host as any other, 0066 §3) ·
Builds on: 0066 (notices), 0098 (push), 0116 §10 (WhatsApp through a connector action), 0056 (member records),
0070 (scheduler pause), 0113 (per-record side tables), 0125 (a person's time zone), 0144 (scheduler-driven record
data) · Issue: rangka-os/rangka-os#362 (epic #334)

## Context

- Staff cannot say "ingatkan saya besok jam 9" on a record. An assignment (0113) has a due day, not a time, and is
  for handing work to someone; a flow is an app author's job.
- The kernel already tells one person things (the inbox, push and mail of 0066 and 0098), sends WhatsApp through the
  connector action `notify.whatsapp.call` (0116 §10) to a member record's phone (0121 §2), knows each person's time
  zone (0125), and has a scheduler that ticks every 5 seconds on the business clock.

## Decision

### 1. A reminder is the person's own

A reminder is a time and a note one member sets on a record for themselves. Nobody else sees it, changes it or is
reminded by it. At its time the member gets a notice (inbox and push, mail by their choice) and, when they ask, a
WhatsApp message to their member record's phone. No `.rk` key, no change set.

### 2. Storage

```sql
create table if not exists rk_reminders (
  id         text primary key,                -- rem_<random>
  org_id     text not null,
  model      text not null,                   -- a document model (not a child model)
  record     text not null,                   -- the record's current name
  member     bigint not null,                 -- rk_users id of the member who set it and is reminded
  remind_at  timestamptz not null,            -- the instant
  timezone   text not null,                   -- the zone the time was given in (the member's, 0125)
  note       text not null default '',        -- plain text, up to 500 characters
  whatsapp   boolean not null default false,
  state      text not null default 'pending', -- pending | queued | sent | skipped | cancelled
  reason     text not null default '',
  job        bigint,                          -- the WhatsApp call job
  created_at timestamptz not null default now(),
  sent_at    timestamptz,
  seq        bigserial
);
create index if not exists rk_reminders_due_idx on rk_reminders (remind_at) where state = 'pending';
create index if not exists rk_reminders_mine_idx on rk_reminders (org_id, member, state, remind_at);
create index if not exists rk_reminders_record_idx on rk_reminders (org_id, model, record);
```

- Row-level security per organisation, like `rk_assignments`; in org archives with the org's rows; the member column
  is not called `user_id` (0113 §1). Model-keyed: `rename_model` moves rows, a purge deletes them.
- Reminders that fired or were cancelled more than 90 days ago are deleted by the notice chores, as the inbox (0066
  §4.1).

### 3. The time, in the member's zone

- `at` is either a wall-clock time `YYYY-MM-DDTHH:MM` read **in the member's time zone** (their saved choice, else the
  business's, 0125 §2), or an RFC 3339 instant with an offset. The kernel stores the instant and the zone it used.
  "Besok jam 9" from a member in Jayapura (WIT) is 09:00 WIT, 07:00 in a business on WIB.
- `at` must be after now (the business clock: `serve --today` moves it) and at most 366 days ahead (422 `in_past`,
  `too_far`, `invalid`). A wall time a zone skips (a daylight-saving gap; no Indonesian zone has one) moves forward as
  Go's `time.Date` normalises it.
- Changing one's zone later does not move reminders already set: each fires at its instant and still shows the time in
  the zone it was set in.

### 4. Input and rules

| Key | Rules |
| --- | --- |
| `at` | §3, required |
| `note` | 0–500 characters after the normalisation of 0103 §3 (422 `too_long`); plain text |
| `whatsapp` | bool, default false. True needs a phone on the member's member record (422 `no_phone`) |

- Setting a reminder needs read permission on the record (row scope included), as `GET /r/{model}/{name}`; a child
  model is 404. A token minted for the member API or the host's secrets is 403 `scope_limited`.
- At most 50 pending reminders per member and 1000 per organisation (409 `reminder_limit`); a request over 16 KB is
  413 `too_long`.
- Only a pending reminder can be cancelled (409 `not_pending`). There is no edit: cancel and set another.

### 5. Firing exactly once

- **Due.** Each scheduler tick reads the pending reminders whose `remind_at` has passed on the business clock, for the
  organisations it schedules for. For each it marks the row `queued` (only if it is still `pending`) and, in the same
  transaction, enqueues one `reminder` job with the unique key `reminder:<org>:<id>`, due at the queue's now. Two
  instances, two ticks or a restart in between therefore queue one job.
- **The job** runs in one transaction: it locks the reminder row and does nothing unless it is `queued`; it writes the
  notice (event id `kernel.reminder.due:<id>`, which the inbox keeps once per person), queues the WhatsApp call with
  the unique key `reminder:<org>:<id>:whatsapp`, and marks the row `sent` with `sent_at`. A crash or error before the
  commit rolls all of it back and the queue retries the job; a retry after the commit finds the row `sent` and does
  nothing. A second worker holding the same job waits on the row lock and then finds it `sent`. Each reminder thus
  gives one notice and at most one WhatsApp message, whatever retries, restarts or workers do.
- **The per-minute notice cap** (0066 §3) never drops a reminder: when the notice was not written for lack of a slot,
  the job fails, rolls back and is retried after its backoff (8 attempts, about 140 seconds in all). After the last
  attempt the reminder is `skipped`, `rate_limited`.
- **Paused** (0070): a reminder that comes due while the scheduler is paused waits and fires when the pause ends, late
  but once. A reminder is a promise to one person, not a periodic slot whose next run makes up for a skipped one.
- **Outcomes** (`state`, `reason`): `sent` (`reason` `no_phone` when WhatsApp was asked but the member record lost
  its phone, `log` when `notify.whatsapp.call` names no action and the text was logged); `skipped` with `not_member`
  (the member left; their reminders are also deleted then, §6), `cannot_open` (they may no longer read the record),
  `rate_limited`.

### 6. Notice and message

- Kind `kernel.reminder.due`, severity info, mail on by default (one person asked for it), listed in Pengaturan ›
  Notifikasi; to the member alone; record = the record, so 0066 §6 checks read access again; push to the member's
  devices when push is on (0098). Title "Pengingat: <record>", text the note (else "Kamu minta diingatkan tentang
  <record>."), link `/app/#/r/<model>/<record>`, data `{model, name, reminder}`. In the member's language (0125).
- WhatsApp: "Pengingat Rangka: <record> — <note>" and the link, in the member's language, through
  `notify.whatsapp.call` (0116 §10), with `notify.whatsapp.ref` carrying `reminder:<org>:<id>` when the action takes a
  message id. The call job's args carry `reminder: <id>`.

### 7. Lifecycle

| Event | Reminders |
| --- | --- |
| Submit renames `DRAFT-xxxx` to its number | Moved to the new name in the submit's transaction |
| Rename or merge (0124) | Moved to the new name or the target |
| Delete | Deleted in the record delete's transaction (a delete step, 0104 §2) |
| A member leaves the organisation | Their reminders there are deleted |

Audit: none per reminder (personal, like a person's notice choices); the job's outcome is in the row.

### 8. REST (`/api/v1`)

| Method | Path | Does |
| --- | --- | --- |
| GET | `/r/{model}/{name}/reminders` | `{data: [reminder]}`: the caller's own on the record, pending first (soonest first), then the last 20 others |
| POST | `/r/{model}/{name}/reminders` | `{at, note?, whatsapp?}` → 201 the reminder |
| GET | `/reminders` | `?state=pending\|done&limit=50&offset=0` → `{data, next, now, timezone, whatsapp_available, has_phone}`: the caller's own |
| DELETE | `/reminders/{id}` | cancel: 204 |

A reminder answers `{id, model, record, title, at, local, timezone, note, whatsapp, state, reason, created_at,
sent_at}`; `at` is UTC RFC 3339 and `local` the wall time `YYYY-MM-DDTHH:MM` in `timezone`. `now` is the kernel's
clock (the web app proposes "besok jam 9" from it, so `serve --today` and a wrong device clock both work). Someone
else's reminder is 404 `reminder_not_found`.

### 9. MCP

`rangka_reminders` (read only, the caller's own, as `GET /reminders`) and `rangka_remind` (`model`, `name`, `at`,
`note?`, `whatsapp?`: sets one for the caller, as `POST …/reminders`). The assistant can only ever remind the person it
acts for.

### 10. Web app

- **Ingatkan saya.** Every saved record gets "Ingatkan saya…" in the ⋯ menu and a "Pengingat" section in the side panel
  listing the person's own reminders on it (time in their zone, note, Batalkan). The dialog offers Nanti sore (16.00
  today, while it is before 15.00), Besok pagi (09.00), Senin depan (09.00) and a date and time, a note and "Kirim
  juga ke WhatsApp" (only when the kernel can send WhatsApp and the person has a phone).
- **Terjadwal** › Pengingat (`#/terjadwal`): the person's pending reminders, soonest first, and the sent ones under
  "Sudah lewat".

## Decisions

1. **Only for oneself.** "Ingatkan saya" is personal; reminding others is an assignment (0113), which has its own
   notice and rate rules. So no member picker, no audit entry, and nobody else may list them.
2. **The time is read in the member's zone**, not the business's: the acceptance says the reminder fires in the
   member's timezone, and 0125 makes each person's zone the one their times are shown in.
3. **The scheduler tick, not delayed jobs.** A job queued at creation with a due time would need cancelling and would
   carry a business-clock time into the queue's clock (wrong under `serve --today`); the tick compares on the business
   clock and queues the job due at once.
4. **Claim then fire in one transaction**: `pending → queued` with the enqueue, `queued → sent` with the notice and the
   WhatsApp enqueue, both under row locks and unique keys, so retries, restarts and several workers cannot repeat it.
5. **The notice cap delays, never drops** a reminder (§5), unlike flow notices: a lost reminder is a broken promise.
6. **A pause holds reminders instead of skipping them** (§5); for repeats (0144) and flows a pause skips.
7. **WhatsApp to the member record's phone only** (0121 §2): never a typed number, so a reminder cannot message
   someone else.
8. **Kept 90 days after it fired**, as the inbox; the notice itself lives on in the inbox.
9. **The assistant may set one** (`rangka_remind`), unlike a repeat or a delivery schedule: it only ever reaches the
   person the assistant acts for, once, so it cannot message anyone else on its own.
10. **Read the member's phone before the job's transaction** (and the zone, the language): no second connection while
    the reminder's row is locked. A phone removed in between makes the message go to the number read a moment before.
11. **The web app proposes times from the kernel's `now`** (GET /reminders), not the device clock, so `serve --today`
    and a device with a wrong clock propose the right "besok".

## Limits

50 pending reminders per member, 1000 per organisation, 500 characters of note, 366 days ahead, 8 job attempts.

## Consequences

- Staff set "besok jam 9" on any record and get it on their phone, and on WhatsApp when they want, at 09:00 where they
  are.
- Notice volume grows by one per reminder; the limits bound it.

## Tests

- **Go unit:** reading `at` in a zone (wall time and RFC 3339), in the past, too far.
- **Jobs (Postgres):** a due reminder is queued once with two schedulers and repeated ticks; a pause holds it and the
  first tick after the pause queues it; a reminder of a sandbox is never queued.
- **Server (Postgres):** set, list, cancel with the rules of §4; the acceptance: a member in Asia/Jayapura on a WIB
  business sets "2026-10-31T09:00", nothing fires at 23:59 UTC, it fires at 00:00 UTC (07:00 WIB) exactly once, with
  the job run twice, two workers at once and a failure after the notice was written; WhatsApp to the member record's
  phone once; a member who lost read access is skipped; submit rename, delete and member removal.
- **MCP:** `rangka_remind` sets one for the caller, `rangka_reminders` lists it.
- **Web:** node tests for the quick choices from the kernel's now in a zone and the time words; Playwright sets a
  reminder from a record, sees it in the panel and in Terjadwal, cancels it, at 400 and 1280 px.
