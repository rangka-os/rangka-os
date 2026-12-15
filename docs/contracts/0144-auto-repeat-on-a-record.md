# 0144 Auto-repeat on a record

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel store, engine, scheduler, REST,
MCP, web app form and Terjadwal page) · Affects: rangka-apps (none: no `.rk` key changes; a module that wrote a
`schedule:` flow only to copy one document each month can drop it), rangka-ai (Zafdoz may list repeats over MCP; it
cannot create one), rangka-cloud (private: two new built-in notice kinds reach the host as any other, 0066 §3) ·
Builds on: 0031 (recurring documents, `add_months`), 0070 (scheduler pause), 0066 (notices), 0010 (row scope), 0028
(read-only plan), 0104 (delete steps), 0113 (per-record side tables), 0121 (organisation data driven by the scheduler),
0124 (rename and merge) · Issue: rangka-os/rangka-os#361 (epic #334)

## Context

- Recurring documents (0031) give app authors `add_months` and `for_each`, so a module can bill every subscription
  each month. A person who wants "ulangi faktur ini tiap bulan" for one customer still needs an app author to write a
  `schedule:` flow for that one case.
- The pieces exist: the scheduler ticks every 5 seconds on the business clock (`serve --today` moves it) and honours a
  pause (0070); delivery schedules (0121) showed how organisation data, not `.rk`, is driven by that tick with a unique
  key per slot; the record side tables (comments 0103, assignments 0113) follow a record's submit rename, rename,
  merge and delete.

## Decision

### 1. A repeat is organisation data on one record

A repeat makes a copy of one submittable record (the **template**) on a calendar cycle. It is a row people set up from
the record, like an assignment: no `.rk` key, no change set, no validator or schema change. A record has at most one
repeat.

### 2. Storage

```sql
create table if not exists rk_repeats (
  id          text primary key,              -- rpt_<random>
  org_id      text not null,
  model       text not null,                 -- a submittable document model
  record      text not null,                 -- the template's current name
  owner       bigint not null,               -- rk_users id of the member the copies are made as
  frequency   text not null,                 -- daily | weekly | monthly | quarterly | half_yearly | yearly
  start_on    date not null,                 -- the anchor: copy k is made on start_on + k cycles
  end_on      date,                          -- no copy after this day; null = no end
  submit      boolean not null default false,-- submit each copy, else keep it a draft
  notify      boolean not null default true, -- tell the owner when a copy is made
  enabled     boolean not null default true,
  seq         int not null default 1,        -- k of the next copy
  next_on     date,                          -- the day of the next copy; null when ended or off
  next_at     timestamptz,                   -- next_on 00:00 in scheduler.timezone; null when ended or off
  failures    int not null default 0,        -- copies that failed in a row
  last_run_at timestamptz,
  last_result jsonb not null default '{}',   -- {seq, on, state, record, reason}
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
);
create unique index if not exists rk_repeats_record_uq on rk_repeats (org_id, model, record);
create index if not exists rk_repeats_due_idx on rk_repeats (next_at) where enabled;
create index if not exists rk_repeats_owner_idx on rk_repeats (org_id, owner);
create table if not exists rk_repeat_runs (
  org_id  text not null,
  repeat  text not null,
  seq     int not null,
  model   text not null,
  run_on  date not null,                     -- the copy's day
  state   text not null,                     -- made | failed | skipped
  record  text not null default '',          -- the copy, when made
  reason  text not null default '',
  at      timestamptz not null default now(),
  primary key (org_id, repeat, seq)
);
```

- Row-level security per organisation, like `rk_assignments`. Both tables carry `org_id`, so an org archive keeps them;
  the owner column is not called `user_id`, so the archive does not narrow it to current members (0113 §1).
- **The owner is a user id**: a repeat keeps running when its owner changes their e-mail (0043), with no move step.
- Both tables are model-keyed (`model`): `rename_model` moves them and a purge deletes them.
- A run row is the claim of one copy: written in the transaction that makes the copy, so a retried or duplicated job
  makes each copy once. Runs older than 400 days are deleted by the next copy of their repeat.

### 3. Dates

| `frequency` | Copy k is made on |
| --- | --- |
| `daily` | `start_on` + k days |
| `weekly` | `start_on` + 7k days |
| `monthly`, `quarterly`, `half_yearly`, `yearly` | `add_months(start_on, k × 1, 3, 6, 12)` (0031 §1) |

- **Anchored, never chained** (0031 §1): copy k is computed from `start_on`, never from copy k−1, so a template dated
  31 January repeats monthly on 28 February (29 in a leap year), 31 March, 30 April, 31 May.
- `start_on` is the template's own day: the template is copy 0 and the first copy is one cycle later. The web app
  proposes the template's first date field (`posting_date` on a sales invoice), else today.
- `end_on` is the last day a copy may be made on (inclusive); once the next day passes it the repeat ends (`next_on`
  null, `last_result.reason` `ended`). `end_on` before the first copy's day is 422 `end_before_start`.
- **When a repeat is set up or changed** its next copy is the first k ≥ 1 whose day is today or later (the business's
  day, `Engine.Today`): days already past are not made afterwards.
- **A copy's day is a day in `scheduler.timezone`** (the zone of `schedule:` flows and delivery crons, 0031 "Not in
  this contract"); the copy is due at 00:00 of that day there (`next_at`).

### 4. What a copy is

The kernel makes the copy as the owner, in one transaction with its run row:

- every field of the template the owner may see (0027) and write is copied, child table rows included (without their
  row names). Not copied: the name, `docstatus`, `amended_from`, computed fields, `read_only` fields, the workflow
  field (the copy starts in the initial state, 0107 §3), `datetime` fields (their defaults apply) and file and image
  fields (a file belongs to its record, 0011);
- **every `date` field moves by k cycles** from the template's value, in the template and in its rows, with the rule of
  §3 (`add_months(value, k × months)` or `value + k × days`): a template with `posting_date` 31 Jan and `due_date`
  14 Feb gives copy 1 with 28 Feb and 14 Mar;
- the copy is created as a client create would be (normalised, defaults and computed fields, rules on save, numbering
  of drafts), then, with `submit`, submitted. Rules of level `warn` do not stop an automatic submit; they are kept in
  the run's `reason`. A submit held for approval (0007) leaves the copy waiting, and the run says `held`.
- Read permission on the template, create permission (and submit permission with `submit`) are the owner's as they are
  at that moment, with row scope and guards; a read-only plan (0028) refuses the copy as it refuses any create.

### 5. Runs

- **Due.** Each scheduler tick reads the enabled repeats whose `next_at` has passed on the business clock, across the
  organisations it schedules for (sandboxes never run). For each it moves the repeat to its next copy and, in the same
  transaction, enqueues one `repeat` job with the unique key `repeat:<org>:<id>:<seq>`, only if no other instance moved
  it first, so two kernel instances never make a copy twice. The job's due time is the queue's now (its own clock),
  never the business date, so under `serve --today` a copy is made at once instead of waiting for a date the queue's
  clock has long passed or not reached.
- **Missed copies are each made.** A kernel that was down three days enqueues each copy whose day passed, oldest first,
  at most 31 per repeat per tick: each copy is a document for its own period (a month's invoice), unlike a report
  (0121 §6), where a missed run is noise.
- **Paused** (0070): a copy whose day comes due while the scheduler is paused is skipped and never caught up, like a
  flow slot; its run row says `skipped`, `paused`.
- **The job** loads the repeat (gone: nothing to do; turned off after the tick enqueued it: nothing), returns at once
  when its copy already has a run row, and otherwise makes the copy (§4).
- **Outcomes** (`rk_repeat_runs.state`, `reason`):

  | Case | Run | Repeat |
  | --- | --- | --- |
  | Copy made (and submitted when asked) | `made`, the copy's name; `held` when its submit waits for approval; `warnings: …` when warn rules failed | `failures` back to 0 |
  | The owner is no longer a member | `skipped`, `owner_left` | turned off |
  | The template was deleted, or its model is gone | `skipped`, `source_gone` | turned off |
  | The template was cancelled | `skipped`, `source_cancelled` | turned off |
  | The owner may no longer read the template | `skipped`, `cannot_open` | turned off |
  | The create or submit was refused (a rule, a unique value, permission, the plan) | `failed`, the refusal's message | on; turned off after 3 failures in a row (`failing`) |
  | Database or other transient error | none: the job fails and the queue retries it; after its last attempt `failed` | as above |

- **Notices.** With `notify`, each copy made tells the owner (`kernel.repeat.made`, info: "<copy> dibuat otomatis dari
  <template>", link to the copy). A failed or skipped copy always tells the owner (`kernel.repeat.failed`, warn, mail
  on: "Salinan otomatis <template> gagal", the reason in words, link to the template), whatever `notify` says. Both
  go through the record check of 0066 §6 and the system budget (0066 §3).
- Each copy writes one audit entry `repeat.run` as `system` with `{repeat, seq, on, state, record, reason}`.

### 6. Who may do what

| Act | Who |
| --- | --- |
| See a record's repeat | Anyone who may read the record (as `GET /r/{model}/{name}`) |
| Set up a repeat | Anyone who may read the record and create its model, and submit it when `submit` is on; never on a cancelled record (409 `cancelled`) |
| Change, turn off or on, delete | The repeat's owner, or a member with role `owner` |
| List every repeat (`GET /repeats`) | The caller's own; every one for the role `owner` |

- **Saving makes it yours.** Whoever saves a change (an owner fixing a repeat whose owner left) becomes its owner: the
  copies are then made with their rights, never with the rights of someone who no longer set it up.
- At most 50 repeats per owner and 500 per organisation (409 `repeat_limit`).
- A token minted for the member API (`members:write`) or the host's secrets gets 403 `scope_limited`, as assignments.

### 7. Lifecycle

| Event | Repeat |
| --- | --- |
| Submit renames `DRAFT-xxxx` to its number | Moves to the new name in the submit's transaction |
| Rename (0124) | Moves; a merge moves it unless the target already has one, then the source's is deleted |
| Delete | Deleted with its runs in the record delete's transaction (a delete step, 0104 §2); a restored record comes back without it |
| Cancel | Stays; the next copy finds the template cancelled and turns it off (§5) |
| A member leaves the organisation | Their repeats are turned off (`last_result.reason` `owner_left`); an owner can save one to take it over |

Audit kinds: `repeat.created`, `repeat.updated`, `repeat.deleted` (as the person), `repeat.run` (as `system`), target
`<model>/<record>`.

### 8. REST (`/api/v1`)

| Method | Path | Does |
| --- | --- | --- |
| GET | `/r/{model}/{name}/repeat` | `{data: repeat \| null, can_create}` |
| PUT | `/r/{model}/{name}/repeat` | `{frequency, start_on, end_on?, submit?, notify?, enabled?}`: set up (201) or change (200, only the keys sent) |
| DELETE | `/r/{model}/{name}/repeat` | 204 |
| GET | `/r/{model}/{name}/repeat/runs` | `{data: [{seq, on, state, record, reason, at}]}`: the latest 100, newest first |
| GET | `/repeats` | `{data: [repeat]}`: those the caller may list (§6), next copy first |

A repeat answers `{id, model, record, title, owner: {id, name}, frequency, start_on, end_on, submit, notify, enabled,
next_on, upcoming: [day], timezone, last_run_at, last_result, can_edit, mine, created_at, updated_at}`; `upcoming` is
the next three copy days. Errors: 400 `bad_json` for an unknown key; 422 `not_submittable`, `invalid` (frequency or a
date not written `YYYY-MM-DD`), `required`, `end_before_start`; 403 `permission_denied`, `scope_limited`; 404 for a
record the caller cannot see and `repeat_not_found`; 409 `cancelled`, `repeat_limit`. `end_passed` (422) answers a
repeat whose next copy from today would fall after `end_on`; `workflow_submit` (422) answers `submit: true` on a model
with a workflow (0107: only its transitions submit, so copies stay drafts in the initial state).

### 9. MCP

`rangka_repeats` (read only): the repeats the caller may list, as `GET /repeats`. No tool sets up or changes one: a
repeat writes documents on its own later, so a person sets it up in the app (as delivery schedules, 0121 §8).

### 10. Web app

- **Ulangi.** A saved record of a submittable model (draft or submitted, not cancelled) gets "Ulangi…" in the ⋯ menu
  and a "Pengulangan" section in the side panel that shows the repeat in words ("Tiap bulan, mulai 31 Jan 2027 · berikutnya 28 Feb 2027")
  with Ubah, Jeda / Lanjutkan and Hapus for who may. The dialog asks Ulangi (Tiap hari, Tiap minggu, Tiap bulan,
  Tiap 3 bulan, Tiap 6 bulan, Tiap tahun), Mulai dari (the template's day), Sampai (optional), Setelah dibuat (Simpan
  sebagai draf / Langsung ajukan), Beri tahu saya tiap salinan dibuat, and previews the next three days.
- **Terjadwal** (`#/terjadwal`, sidebar Lainnya): tab Pengulangan lists the repeats the caller may list with the record,
  the cycle in words, the next copy and the last outcome; tab Pengingat is contract 0145's.
- Phone to desktop, keyboard and screen reader; the cycle words and the preview are pure helpers with node tests.

## Decisions

Made while implementing, with the option most consistent with the existing contracts:

1. **One repeat per record, on the record.** "Ulangi" is an act on a record (the issue's scope); a second cycle on the
   same template would be a second template. The unique index keeps the panel to one answer.
2. **`start_on` is the template's day and copy 0 is the template.** The acceptance (31 Jan → 28/29 Feb → 31 Mar) needs
   an anchor on the 31st; a "first copy" date of 28 February would lose it. The UI shows the next three days so the
   person sees when copies come.
3. **Date fields move with the cycle, each from its own value** (`add_months` per field, 0031's anchor rule), so a due
   date keeps its distance to the posting date in days of the month, and a 31st stays the 31st.
4. **The copy is made as the owner, with their rights then**, not as the system: a repeat may never write what its
   owner could not (0121 decision 1). Saving a repeat makes the saver its owner (§6), so an owner can take over one
   whose owner left without the kernel acting for a person who is gone.
5. **Missed copies are made, paused ones are not.** Each copy is a period's document, so downtime must not lose one;
   a pause (0070) exists to stop exactly this work (dunning), so it skips without catching up.
6. **No backfill when set up**: a start in the past makes only copies from today on; making last year's twelve
   invoices at once is never what "ulangi" means.
7. **Copies are due at 00:00 of their day in `scheduler.timezone`**, on the business clock; the job is due at once on
   the queue's clock (`serve --today` rule of bbdd3a1e).
8. **Warn rules do not stop an automatic submit**: nobody is there to confirm; the warnings stay in the run. Error
   rules, permissions and approvals apply as for a person.
9. **Turn off on what will fail every time** (owner left, template gone, cancelled, unreadable) and after three failures
   in a row; a single failure (a unique value, a rule) may be fixed before the next copy.
10. **No MCP write tool**: like delivery schedules, a repeat acts later on its own.
11. **A model with a workflow repeats as drafts only** (`workflow_submit`): its submit is a transition (0107 §2) that may
    ask for values; an automatic copy starts in the initial state for a person to move on.
12. **The panel section is titled "Pengulangan"** and the dialog's cycle field "Seberapa sering": the catalogue already
    gives "Ulangi" the meaning "Retry" (a failed request), so the act keeps "Ulangi…" (menu, button) and the nouns differ.
13. **Copy days are days of `scheduler.timezone`; "today" for setting up is the business's day** (`config.timezone`,
    `Engine.Today`), as everywhere else; a site sets both to its zone (0031). The web app's preview counts from the
    browser's day in the person's zone; the kernel's answer (`next_on`, `upcoming`) is the truth.

## Limits

One repeat per record, 50 per owner, 500 per organisation; at most 31 copies enqueued per repeat per tick; 100 runs
listed; runs kept 400 days; three failures in a row turn a repeat off.

## Consequences

- An owner repeats a retainer invoice monthly from the invoice itself; the 31st stays the 31st. Modules that bill many
  subscriptions keep their `schedule:` flows (0031): a repeat is one template, not a batch.
- Copies appear on their day with the template's lines and the owner's rights; failures arrive as a notice.

## Tests

- **Go unit:** copy days for every frequency, month ends across leap and common years, end days, the first copy from
  today; field moves.
- **Store / jobs (Postgres):** a due repeat is enqueued once per copy with two schedulers ticking, moves to its next
  copy, enqueues each missed copy, skips (and claims) while paused, ends after `end_on`, ignores sandboxes; the job is
  due on the queue's clock under a business clock in another month.
- **Server (Postgres):** set up, change, delete with the permission rules of §6 and the codes of §8; the acceptance
  (a sales invoice of 31 Jan 2027, monthly: copies on 28 Feb 2027 and 31 Mar 2027 with posting and due dates moved, a
  2028 template gives 29 Feb); submit and draft; a rerun of a job makes nothing twice; owner left, template cancelled
  and deleted; submit rename; notices; member removal.
- **Backup:** both tables round-trip in an org archive.
- **MCP:** `rangka_repeats` lists the caller's repeats.
- **Web:** node tests for the cycle words and the preview; Playwright sets up a repeat from a sales invoice, sees it in
  Terjadwal, pauses and deletes it, at 400 and 1280 px.
