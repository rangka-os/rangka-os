# 0121 Scheduled report and dashboard delivery

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (kernel store, engine, scheduler, REST,
MCP, web app) · Affects: rangka-apps (none: no `.rk` key changes), rangka-ai (Zafdoz may list schedules over MCP;
it cannot create one) · Builds on: 0024 (export), 0027 (field visibility, dashboard roles), 0010 (row scope), 0056
(member records), 0066 (only members get mail), 0068 (SMTP), 0070 (scheduler pause), 0102 (saved views), 0116 §10
(WhatsApp through a connector action), 0120 (pivots and reports) · Issue: rangka-os/rangka-os#375 (epic #336)

## Context

- Owners want the numbers to arrive, not to open the app. "Kirim ringkasan penjualan ke WhatsApp saya tiap Senin
  jam 7" today needs a `schedule:` flow with a `find_all`, a sum and a `notify` template: an app author's job, and it
  cannot send a dashboard, a report or a saved view at all.
- Everything to render already exists: dashboards (`DashboardWith`), pivots and reports (0120) and saved views (0102)
  compute as a caller, with their read grants, row scope and field visibility. Exports turn them into CSV, XLSX,
  HTML and PDF (0024, 0120 §6).
- Mail leaves the kernel through `notify.email` (SMTP, 0068), only to members of the organisation (0066 §2). WhatsApp
  leaves through the connector action `notify.whatsapp.call` (0116 §10). The scheduler (`jobs.Scheduler`) enqueues
  periodic jobs with unique keys and honours a pause (0070).

## Decision

### 1. A schedule is organisation data

A delivery schedule is a row people create from the app or the API, like a saved view (0102 §1): not a `.rk` file,
no change set. It names what to send (a dashboard, a report or a saved view), when (cron), to whom (members), how
(e-mail or WhatsApp) and in what form (PDF, XLSX or a summary text).

### 2. Every recipient gets what they may see, computed when it is sent

- At each run the kernel resolves each recipient's membership **as it is then** (role, outlets, member record) and
  renders the source **as that recipient**: their read grants, the dashboard's or report's `roles`, row scope (0010
  §5), field visibility (0027) and, for a saved view, whether the view is theirs or shared with them (0102 §4). Never
  as the schedule's owner, never as the system.
- A recipient who cannot open the source then is skipped with a reason (`cannot_open`); one who is no longer a member
  is skipped (`not_member`). The others still get theirs. One schedule may therefore send different numbers to an
  owner and to an outlet head: each sees their own outlets.
- A file (PDF or XLSX) is an export: it needs what the export route needs (0024 §2, 0120 §6), the `export` grant
  without `if:` on every model it reads. Without it the recipient is skipped (`cannot_export`). A summary text needs
  only what opening the source needs, as a notice does (0066 §6).
- Recipients are members of the organisation only, addressed by their e-mail (0066 §2): never an outside address and
  never a phone number typed in. WhatsApp goes to the phone of the recipient's member record (`user.phone`, 0056 §2);
  a member with none is skipped (`no_phone`).

### 3. Storage

```sql
create table if not exists rk_delivery_schedules (
  id          text primary key,              -- dlv_<random>
  org_id      text not null,
  owner       text not null,                 -- the creator's e-mail (the actor id), as rk_views
  name        text not null,
  kind        text not null,                 -- dashboard | report | view
  source      text not null,                 -- the dashboard, report or view id
  model       text not null default '',      -- a view's model ('' otherwise): moves with rename_model
  params      jsonb not null default '{}',   -- a query report's parameters; {"period": n} for a dashboard
  cron        text not null,
  channel     text not null,                 -- email | whatsapp
  format      text not null,                 -- pdf | xlsx | text
  recipients  text[] not null default '{}',  -- member e-mails, lower case
  enabled     boolean not null default true,
  next_run_at timestamptz,                   -- null while disabled
  last_run_at timestamptz,
  last_result jsonb not null default '{}',   -- {slot, sent, skipped, failed}
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
);
create index if not exists rk_delivery_schedules_due_idx on rk_delivery_schedules (next_run_at) where enabled;
create table if not exists rk_delivery_sends (
  org_id    text not null,
  schedule  text not null,
  slot      timestamptz not null,            -- the run the send belongs to
  recipient text not null,                   -- member e-mail
  state     text not null,                   -- sent | skipped | failed
  reason    text not null default '',
  job       bigint,                          -- the call job of a WhatsApp send
  at        timestamptz not null default now(),
  primary key (org_id, schedule, slot, recipient)
);
```

- Row-level security per organisation, like `rk_views`. Both tables are in organisation archives with the org's
  other rows (they have `org_id`), so a restore the same day does not send a run again.
- No foreign key to people (0102 §2): owner and recipients are e-mails. An e-mail change (member API) moves them; a
  member who leaves (`RemoveMember`) loses the schedules they own and is taken out of every recipient list, and a
  schedule left with nobody is disabled.
- `rk_delivery_schedules` is model-keyed (`model`): `rename_model` moves a view schedule with its view, a purge deletes it.
- Sends older than 30 days are deleted by the next run of their schedule.

### 4. A schedule

| Key | Rules |
| --- | --- |
| `name` | 1–80 characters, shown in the list and as the mail subject |
| `source` | `{kind: dashboard, name, period?, outlet?, range?}` (period 1–366 days, the dashboard's default when absent; `outlet` and `range` only when the dashboard declares the `outlet` and `date_range` filters (0122), `range` one of `yesterday`, `this_week`, `last_week`, `this_month`, `last_month`, resolved on the business's day of each send, never with `period`), `{kind: report, name, params?}` (params: a query report's parameters as text, each a declared parameter, at most 20; a pivot report takes none), `{kind: view, model, view}` (a saved view id) |
| `cron` | five fields or `@daily`, `@weekly`, `@monthly`, as `schedule:` in flows, in `system.rk` `scheduler.timezone`. The minute field must name one minute (`cron_too_often` otherwise): at most one run an hour |
| `channel` | `email`, `whatsapp` or `sms` (0136 §4) |
| `format` | `pdf`, `xlsx` or `text`. WhatsApp and SMS take `text` only (`format_channel`) |
| `recipients` | 1–20 member e-mails, unique. An address that is no member is `recipient_not_member` |
| `enabled` | default true |

- **What each source renders.** A dashboard: its widgets as the export lays them out (0024 §4; queue widgets left
  out). A report: the pivot or query report with its parameters (0120 §6). A saved view: a list view's records with
  the view's columns, as `GET /export/{model}?view=` (0102 §6), and a pivot view's pivot (0120 §4). Kanban, calendar,
  Gantt, group, report and tree views send their records as a list.
- **Summary text** (the WhatsApp message, and the body of every mail): the schedule's name and the date, then
  - a dashboard's KPI widgets as `Label: value` (with the previous period when the widget compares), chart widgets
    as their first 5 points and list widgets as their count and first 5 rows;
  - a report's or view's first 10 lines and its totals line, and how many lines there are;
  - the link to the source in the app.

  Money as `Rp 1.250.000`, numbers grouped the Indonesian way. At most 3,500 characters: lines past it are cut and
  counted ("… 12 baris lagi"), so the text fits one WhatsApp message.
- **Files.** `xlsx` is the export's workbook; `pdf` is the export's printable page through the kernel's Chromium (0008).
  A server without Chromium sends the printable page as an `.html` attachment instead and records
  `pdf_unavailable`. A file over 10 MB is not attached; the mail says so.

### 5. Who may do what

- **Create.** Any member who may open the source now (as themselves) may schedule it **to themselves**. Sending to
  other members needs a view manager's role (`owner`, `head_office`, 0102 §5), the people who already share views to
  the team.
- **See.** A member sees the schedules they own and those they receive; a view manager sees every schedule.
- **Change, pause, delete, send now.** The schedule's owner and the view managers.
- **Stop receiving.** Any recipient may take themselves out of a schedule (`unsubscribe`), whoever owns it. Every mail
  ends with the link to do so.
- At most 20 schedules per owner and 200 per organisation.
- On save the answer carries `warnings` for recipients who could not receive it right now (`recipient_cannot_open`,
  `recipient_cannot_export`, `recipient_no_phone`): grants may change before the run, so these are warnings, not
  errors, and the run decides (§2).

### 6. Runs

- **Due.** Each scheduler tick reads the enabled schedules whose `next_run_at` has passed, across the organisations
  it schedules for (sandboxes never run). For each it moves `next_run_at` to the next cron time after now and, in the
  same transaction, enqueues one `delivery` job with the unique key `delivery:<org>:<id>:<slot>`, so two kernel
  instances never send a run twice. Slots missed while the kernel was down collapse into one run for the latest slot.
- **Paused** (0070): a slot that comes due while paused is skipped and logged, never caught up, like a flow.
- **The job** renders and sends per recipient. Each recipient's outcome is claimed in `rk_delivery_sends` (`sent`,
  `skipped` with a reason); a retried job sends only to recipients without a row. A transient failure (SMTP
  unavailable, a database error) leaves that recipient's row unwritten and fails the job, which the queue retries;
  after the last attempt the recipient's row is `failed`. A permanent SMTP refusal is `failed` at once.
- **E-mail** uses `notify.email` (0068): one mail per recipient with the summary text, the link to stop receiving and
  the file. With the `log` driver the mail is logged and the send is `sent` with reason `log`.
- **WhatsApp** queues one `call` job per recipient through `notify.whatsapp.call` (0116 §10: the action, its `to` and
  `text` inputs, retries and environment pinning). Without it the text is logged and the send is `sent` with reason
  `log`. A connector the kernel cannot resolve fails the run (a misconfigured channel is an error the owner must see).
- After the run the schedule keeps `last_run_at` and `last_result` (`{slot, sent, skipped, failed}`), and one audit
  entry `delivery.run` lists the counts and every skip with its reason.
- A schedule whose source is gone (a dashboard or report uninstalled, a view deleted) skips every recipient with
  `source_gone`; it stays until someone deletes it.
- **Send now** enqueues a run for the current minute (`POST …/run`), with the same unique key rule.

### 7. REST (`/api/v1`)

| Method | Path | Does |
| --- | --- | --- |
| GET | `/schedules` | `{data: [schedule], can_send_to_others}`: what the caller sees (§5), newest first |
| POST | `/schedules` | create (201) |
| GET | `/schedules/{id}` | one schedule |
| PATCH | `/schedules/{id}` | change (only the keys sent) |
| DELETE | `/schedules/{id}` | delete (204) |
| POST | `/schedules/{id}/run` | send now (202 `{job}`) |
| POST | `/schedules/{id}/unsubscribe` | the caller leaves the recipients (204) |
| GET | `/schedules/{id}/sends` | the latest 100 sends, newest first: `{data: [{slot, recipient, state, reason, at}]}` |
| POST | `/schedules/preview` | `{source, format?}` → `{subject, text}`: the summary text as the caller would receive it now |

A schedule answers `{id, name, owner, source, source_label, cron, timezone, channel, format, recipients: [{email,
name, member}], enabled, next_run_at, last_run_at, last_result, mine, receiving, can_edit, created_at, updated_at,
warnings?}`. Errors: 400 `bad_json` for an unknown key; 422 with the codes of §4; 403 `permission_denied`; 404
`schedule_not_found` for an id the caller cannot see; 409 `schedule_limit` past §5's limits.

### 8. MCP

`rangka_schedules` (read only): the caller's schedules as `GET /schedules` answers them. No tool creates, changes or
runs a schedule: a schedule sends mail and messages to people on its own, so a person sets it up in the app.

### 9. Web app

- **Jadwalkan kiriman.** The dashboard page, a report on Laporan and a saved view (the view picker) get "Jadwalkan
  kiriman". The dialog asks Nama, Kapan (Setiap hari / Setiap minggu with the day / Setiap bulan with the date, and
  the hour; or a cron text under "Lainnya"), Kirim lewat (Email / WhatsApp), Bentuk (PDF / Excel / Ringkasan teks;
  WhatsApp shows only Ringkasan teks), Penerima (the caller; a view manager picks members) and shows "Pratinjau
  ringkasan" from `POST /schedules/preview`. Warnings of the answer are shown before the dialog closes.
- **Kiriman terjadwal** (`#/kiriman`, account menu and the sidebar's Lainnya): the schedules the caller sees, with
  what, when (in words), how, to whom, the next and last run and its counts; Ubah, Jeda / Lanjutkan, Kirim sekarang,
  Hapus for those they may edit, and "Berhenti menerima" for those they receive. Phone to desktop, keyboard and
  screen reader.

## Decisions

Made while implementing, with the option most consistent with the existing contracts:

1. **Recipient's rights, not the owner's.** The issue says a schedule "runs as the owner of the schedule with their
   permissions". A file mailed to a team would then show each recipient what only the owner may see, which 0066 §6
   forbids for notices and 0102 §4 for views. Each recipient's copy is computed as that recipient at send time (§2);
   the owner's rights decide only what they may schedule (§5).
2. **Organisation data, no `.rk` kind.** Schedules are a person's or a team's routine, made and changed often, like
   saved views. No validator or schema change, no change set.
3. **Members only, for both channels.** E-mail follows 0066 §2. WhatsApp goes to the member record's phone instead of
   a typed number, so every recipient is a member whose rights can be evaluated (§2).
4. **Files are exports.** PDF and XLSX need the export grant without `if:` (0024 §2); a summary text needs read only.
5. **WhatsApp is text only.** The connector action of 0116 §10 sends text; a document action is connector-specific.
6. **At most one run an hour** (one minute in the cron's minute field): a schedule mails people; per-minute schedules
   would be spam, not a report.
7. **Missed slots collapse into one run**, and a paused scheduler skips slots (0070): a week-old Monday report sent
   five times is noise.
8. **Per-recipient claims** (`rk_delivery_sends`) make a retried or duplicated job safe, as `rk_flow_date_runs` does for
   date flows (0116 §3).
9. **Sending to others needs a view manager** (`owner`, `head_office`): the same people who may share views to roles
   (0102 §5). Anyone may stop receiving.
10. **Without Chromium a PDF goes as the printable HTML page**, as the export's own fallback (0120 §6), rather than
    sending nothing.
11. **The dashboard is rendered through one call** (`api.Server.deliveryDashboard`, which wraps
    `engine.DashboardWith`) with the schedule's dashboard filters (0122): its outlet, and its range resolved by
    `engine.ScheduleFilter` on the business's day of the send (Monday-to-Sunday weeks), else its period. The web app's
    Jadwalkan kiriman on a dashboard keeps the outlet it is filtered to and offers the range as "Rentang data".
12. **No MCP write tool**: a schedule acts on its own later; the assistant may read schedules, not make them (like
    saved views, 0102 §7).
13. **The member-leaves rule deletes the schedules they own** (their personal routine, like personal views) and takes
    them out of recipient lists; a team schedule a view manager made for others survives a recipient leaving.

### Beside waves 1-5

- **Language and zone (0125).** Each copy is rendered in its recipient's language and time zone (their saved choice
  over the business's): the day in the subject in their zone and words, the summary's and the file's own words from
  the kernel catalogue, the labels of the dashboard, report, widgets and columns through their `en:` or the
  translation files, and the e-mail's footer. The data's numbers and dates, and "today" of a period, stay the
  business's. A preview is in the caller's language.
- **Access log (0123).** A copy of a sensitive source (a dashboard whose shown widgets read one, a report reading one,
  a saved view of one) is an `access.export` of its recipient, written before it leaves, with `format`, `via:
  delivery`, `delivery: send`, `schedule`, `channel` and a dashboard's filters; a preview writes one with `delivery:
  preview`. When the entry cannot be written the recipient is not sent to and the run retries (fail closed).
- **IP allowlist (0114).** A run is a system job, not a request from an address: a recipient whose role is limited to
  other addresses still gets their copy. What they may see still follows their role and outlets.
- **Personal data (0128).** A recipient's address and member-record phone are member data: an erasure of a member
  record takes that member out of every recipient list and deletes their sends (outcome `schedules`); the schedules
  they own stay with the account.

## As built (10 Dec 2026)

- `store/delivery.go` holds the tables' reads and writes, `engine/delivery.go` the rules of §2, §4 and §5 and the
  recipient actor (`MemberActor`, `MemberPhone`, `SourceSkip`), `jobs/delivery.go` the due runs of §6 in the
  scheduler's tick, `api/delivery.go` the routes and the rendering (`RenderDelivery`, one `deliveryDashboard` call),
  `server/delivery.go` the `delivery` job, `web/app/kiriman.js` the dialog and Kiriman terjadwal.
- `GET /schedules` also answers `timezone`, `email_available` (`notify.email` is `smtp`) and `whatsapp_available`
  (`notify.whatsapp.call` is set), so the dialog can say when a channel only logs. `POST /schedules/preview` takes an
  optional `name` (the subject's first part) and, for `pdf` or `xlsx`, answers `warning` when the caller could not
  receive the file.
- A WhatsApp `call` job carries `delivery: <schedule id>` in its args, where a notify step's carries `flow`.
- **SMS (0136 §4)** is a third channel shaped like WhatsApp: text only, to the member record's phone (`no_phone`
  skips), through `notify.sms.call`, with `sms_available` in `GET /schedules`. When `notify.<channel>.ref` names the
  action's message id input, it carries an id derived from the schedule, the slot and the number, so a rerun of the
  slot sends the message once.
- Audit kinds: `delivery.created`, `delivery.updated`, `delivery.deleted`, `delivery.unsubscribed`, `delivery.run_now`
  (as the person) and `delivery.run` (as `system`, once per run when every recipient has an outcome).
- A run whose report parameters no longer fit the report (422 from the report) claims the recipient `failed` with the
  report's message; retrying would not help.
- The cron's time zone and the scheduler's are read at start (`system.rk` `scheduler.timezone`), as for flows.

## Limits

20 recipients, 20 schedules per owner, 200 per organisation, 80 characters of name, one run an hour, 3,500 characters
of summary text, 10 MB per attached file, 100 sends listed, sends kept 30 days.

## Consequences

- An owner gets "Ringkasan penjualan" on WhatsApp every Monday at 07:00 from a dashboard they already have, and each
  outlet head can get the same dashboard by e-mail with only their outlet's numbers.
- Mail and WhatsApp volume grows with schedules; the per-hour rule and the limits bound it.
- A schedule whose recipients lose their rights keeps running and skips them; `last_result` and the sends list show it.

## Tests

- **Store / engine / server (Postgres):** create, list, change and delete with the permission rules of §5 and the
  422 codes of §4; next run in the scheduler's time zone; a tick enqueues one job per due schedule (twice → once),
  skips while paused, collapses missed slots; the job renders as each recipient (row scope: two outlet heads get
  different numbers; a recipient without read is skipped; a non-member is skipped; a file without the export grant
  is skipped); claims make a rerun send nothing twice; unsubscribe; member removal and e-mail change.
- **Acceptance:** a schedule `0 7 * * 1` on WhatsApp with format `text`: at Monday 07:00 the tick enqueues the run,
  the job queues a `call` to the mock connector with the member's phone and the summary text, and the vendor receives
  it; a tick at 07:00 the next Monday sends again, a second tick the same Monday does not.
- **E-mail:** a PDF (or HTML without Chromium) and an XLSX attachment reach the test SMTP server with the summary text.
- **Backup:** both tables round-trip in an org archive.
- **MCP:** `rangka_schedules` lists the caller's schedules.
- **Web:** node tests for the cron builder and its words; Playwright creates a schedule from a dashboard, sees it in
  Kiriman terjadwal, pauses and deletes it, at 400 and 1280 px.
