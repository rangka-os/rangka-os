# 0116 Notification rules and message files

Status: implemented in rangka-os (2026-12-10) · Owner of the change: rangka-os (schema, `.rk` validator and its Python
twin, engine, scheduler, store, REST, MCP, change sets, web app form) · Affects: rangka-apps (flows may use
`on: <model>.changed`, `on: <model>.date`, `message:`; modules may ship `messages/<name>.rk`), rangka-ai (Zafdoz edits a
message's text as a change set and previews it over MCP) · Builds on: 0008 (print formats), 0015 (Ubah mode), 0016
(site company module), 0025 (flow read locks), 0049 (company overlays outside models), 0066 (notices), 0098 (push),
0107 (workflows) · Issues: rangka-os/rangka-os#358, rangka-os/rangka-os#359 (epic #334)

## Context

- **Reminders need a cron flow.** "Tell the customer three days before the invoice is due" is a `schedule:` flow with a
  `find_all` on `due_date == today() + 3`, a `for_each` and a `notify`. Every author writes the same date arithmetic, a
  missed day is never caught up, and one failing record rolls back every other record of the day.
- **No previous value.** A record event carries `event.before`, but nothing says *which* fields changed, and a flow on
  `updated` runs on every save. "Tell the sales rep when the deal's stage changes" runs on every comment-free edit and
  must compare by hand.
- **Recipients are a role, a variable or a field of the records found.** A flow cannot reach the phone of the customer
  an invoice links to without a `find` step first.
- **Texts are inline.** `notify` steps carry `template:` strings. An owner cannot change the wording of a reminder
  without editing a flow (medium risk, a change of behaviour), the same text is copied into every flow that sends it,
  and nobody can see what a text looks like with real data before it goes out.
- **WhatsApp is log only.** `channel: whatsapp` writes an audit entry and a log line; nothing is sent.

## Decision

### 1. `on: <model>.changed`

```yaml
name: deal_stage_changed
on: deal.changed
fields: [stage]               # optional; every field of the model when absent
if: before.stage != 'won' && event.stage == 'won'
steps:
  - notify: sales_rep         # a role
    template: {id: 'Deal {event.name} menang'}
```

- The flow runs after a write to a stored record (`updated`, `submitted`, `cancelled`, `transitioned`) when at least one
  watched field holds another value than before the write. Values are compared as JSON after normalisation, so `1` and
  `1.0` are equal, datetimes compare as instants, and an absent value, `null` and an empty text are the same (no
  change). A computed field changes when its inputs do (`weighted_value` with `value`). A create never fires it (nothing was
  there before), nor a delete.
- `fields:` lists the watched fields (1 to 50, unique). Without it every field the model declares (overlay `x_` fields
  included) is watched, never the system columns (`modified_at`, `created_by`, ...). A table field cannot be watched:
  child rows carry their own timestamps, so a save would always "change" them.
- The event is the record event of 0002 §A.2 (fields at top level, `model`, `name`, `record`, `before`) with
  `op: changed` and `changed`: the sorted list of watched fields that changed.
- One unit of work fires a `changed` flow at most once per record: a transition that also submits (0107 §3) writes the
  record twice, and the flow sees the first write that changed a watched field.
- Writes made by a flow start no flow, as for every record event.

### 2. `before` in CEL

Every flow started by a record event reads the stored record before the write as the variable `before` (the same value
as `event.before`; `null` on `created` and on a date run). `before.<field>` is the previous value, `event.<field>` the new
one. A step's `as: before` shadows it, as any variable.

### 3. `on: <model>.date`

```yaml
name: invoice_due_soon
on: invoice.date
field: due_date               # a date field of the model
offset_days: -3               # negative = before the date; 0 = on the day; 5 = five days after
schedule: '0 8 * * *'         # optional: when in the day the kernel looks (default 07:00)
if: event.docstatus == 1 && event.outstanding > 0
steps:
  - notify: customer.phone
    message: invoice_due_soon
```

- Once a day (at `schedule:`, default `0 7 * * *`, in `system.scheduler.timezone`) the kernel finds every record of the
  model whose `field` equals `today() - offset_days` and runs the flow once for each, as the system.
- **Once per record per day.** Each record runs in its own transaction, which first claims
  `(org, flow, record, day)` in `rk_flow_date_runs` (§11). A claim that exists skips the record: a second tick, a retried
  job, a manual run or a second kernel instance never sends the same reminder twice that day. A record whose run fails
  rolls back its own claim only; the others of the day stay done, and the job's retry runs the failed ones again.
- Cancelled documents (`docstatus` 2) are skipped. Drafts are not: a flow that wants submitted documents says so in
  `if:`.
- The event is the record event with `op: date` and `before: null`.
- A missed day (the kernel was down, the scheduler paused, 0070) is not caught up beyond the scheduler's own catch-up:
  a reminder for a date that has passed is no longer a reminder.
- Run by hand (`POST /api/v1/flows/{name}/run`) without an event, the flow does the day's sweep with the same claims.
  Only the owner and the system may run a sweep; with an event naming a record, the flow runs once for that record and
  claims nothing (a test run).
- `field` must be a `date` field. A computed date that is not a column is compared record by record (slower, same
  answer).
- `offset_days` is a whole number from -366 to 366, default 0.

### 4. Recipients

`notify:` keeps every target it had (0066 §1.2) and gains one:

| Target | Example | Resolves to |
| --- | --- | --- |
| a role | `owner`, `finance` | every member holding it (notice `to.roles`) |
| a field | `sales_rep`, `email` | the values of that field on the trigger record and the records found; a member field (a link to `user`, 0056) names the member |
| a variable | `inv` | the record(s) it holds, by name |
| **a link path** | `customer.phone` | the field after the dot, read from the record that the link field before the dot names |
| an address | `budi@toko.id` | that address |

- `<a>.<b>`: when `a` is a flow variable holding a record or a list of records, `b` is read from each. Otherwise `a` is
  a link field of the trigger record (`event`); the linked record is loaded and `b` read from it. One hop only. A flow
  run as a person reads the linked record with that person's rights (a hidden field resolves to nothing); a flow run as
  the system reads it as stored.
- What each channel does with the values is unchanged for e-mail, push and in-app (0066 §1.3, §2): only members of the
  organisation are told; other values are dropped and counted. **WhatsApp** sends to phone numbers (§10).

### 5. Message files

A message is a file `messages/<name>.rk` in a module, an app (legacy kind) or the site company module (0016):

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: invoice_due_soon
label: {id: Pengingat jatuh tempo, en: Due date reminder}
model: invoice                # the record the placeholders read
channel: whatsapp             # email | whatsapp | push | in_app
subject: {id: 'Tagihan {record.name}'}                 # e-mail subject, notice title; optional
body:
  id: 'Halo {record.customer}, tagihan {record.name} sebesar {record.outstanding} jatuh tempo {record.due_date}.'
attach: {print: invoice_standard}                       # e-mail only: the record's print format as a PDF
```

- `name` matches the file name. Names are one namespace across units and the site: a second unit's message of the same
  name is `duplicate_message`; a site message named like a unit's is `message_shadowed` (the company changes a unit's
  text with an overlay, §7).
- `subject` and `body` are a text or a label (`{id, en}`), with `{expr}` placeholders as notice texts have.
- **Placeholders read the record as `record`**, plus `org` and `tax` (0010 §8) and the CEL functions. A whole
  placeholder that is one field of the record is formatted by the field's type: `currency` and `money` as rupiah
  (`Rp 1.500.000`), `date` as `10 Desember 2026`, `check` as `Ya` / `Tidak`, `select` as the option's label, `richtext`
  as plain text (paragraphs and list items on their own lines, `- ` before an item; 0111 §3), `time` as stored (`08:30`).
  Anything else is formatted as notice texts are. A `password` or `heading` field (0111) is never rendered: a placeholder
  reading one is `no_value_field`, and the record a message, a changed flow's `event` and `before`, a flow variable and a
  link-path recipient read always has a password as `""` (0111 §2). A `changed` flow watching a password still sees its
  name in `changed` when a new one is set. A placeholder that cannot be evaluated is left as written.
- `push` and `in_app` messages follow the notice limits: `subject` at most 80 characters, `body` at most 300, counted
  without the placeholders (0066 §2).
- `attach.print` names a print format (0008) of the message's model; only `email` messages may attach.

### 6. The `notify` step names a message

```yaml
- notify: customer.phone
  message: invoice_due_soon   # instead of template:
  record: inv                 # optional: the variable holding the record; the trigger record by default
```

- The step renders the message with `record` = the record `record:` names, else the trigger record (`event.record`).
- `channel:` may be left out: the message's channel is used. A step channel that differs from the message's is
  `message_channel_mismatch`.
- `message:` and `template:` on one step is `message_and_template`.
- The message's model must be the record's model when the validator can tell (the trigger model, or a variable from
  `find`, `find_all`, `create` or a `for_each` over one): `message_model_mismatch`.
- The rendered subject is the e-mail subject (the flow's label before) and the notice title (unless the step has
  `title:`); the body is the text. An `attach` renders the PDF when the mail job runs (§9).

### 7. The company overlay: `custom/message.<name>.rk`

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message-overlay.json
message: invoice_due_soon
subject: {id: 'Tagihan {record.name} dari Toko Budi'}
body: {id: 'Halo kak, tagihan {record.name} jatuh tempo {record.due_date}. Terima kasih!'}
```

- Like `custom/app.<app>.rk` (0049), the stem's dot keeps it apart from model overlays. It changes the text only:
  `subject` and/or `body`. The channel, the model and the attachment stay the unit's, so an app upgrade keeps working
  with the company's words. A message the overlay names that does not exist is `unknown_message`; its placeholders
  are checked against the message's model like the message's own.
- A unit upgrade that changes the text does not touch the overlay; the company keeps its words until it removes the
  file.

### 8. Ubah mode

- On a record's form in Ubah mode, **Ubah pesan** lists the messages of that model. Picking one shows its subject and
  body in text boxes and a live preview (§9) beside them.
- Saving proposes a change set: for a unit's message, a `create` or `patch` of `custom/message.<name>.rk`; for a site
  message, a `patch` of `messages/<name>.rk`. The usual Ubah flow follows (validate, preview, approve, apply, 0015).
- **Risk.** An overlay that changes only words is **low**. An overlay, or a site message edit, whose placeholders read a
  field the message did not read before is **medium** ("reads more of the record": the text leaves the kernel). A new
  or changed site message is **medium**, like a site flow. A unit message file is an app file (high, as every unit
  file).

### 9. Preview

`POST /api/v1/messages/{name}/preview`

```json
{"record": "INV-0012", "subject": {"id": "..."}, "body": {"id": "..."}}
```

- Every key is optional. `subject` and `body` replace the message's texts for this preview only (Ubah's unsaved text).
- The sample record: the one `record` names, read with the caller's rights; else the newest record of the model the
  caller can read; else a made-up record built from the model's fields (`sample: true`).
- Answer: `{"message", "channel", "model", "record", "sample", "subject", "body", "problems": [{"part", "expr",
  "error"}]}`. A placeholder that fails is listed in `problems` and left as written in the text.
- The caller needs read permission on the message's model (403 otherwise). Nothing is sent, stored or audited.
- `GET /api/v1/messages` lists the installed messages the caller may preview: name, label, model, channel, the
  effective subject and body (overlay applied), attach, `overridden` and `path` (the file Ubah writes). `/meta` carries
  the same list as `messages`.
- MCP: `rangka_message_preview` (read only) takes `name`, optional `record`, `subject`, `body` and answers the same.

### 10. WhatsApp delivery

`system.rk` (next to the `enabled` and `connector` keys `notify.whatsapp` already had):

```yaml
notify:
  whatsapp:
    call: fonnte.send_text    # a connector action
    to: target                # the action's input that takes the phone number (default to)
    text: message             # the action's input that takes the text (default text)
```

- With `notify.whatsapp.call` set (and `enabled` not `false`), a `whatsapp` step queues one `call` job per phone number among its recipients, the
  same job a `call:` step queues (retries, idempotency, environment pinning, 0017 §6). Values that are not phone numbers
  (at least 8 digits, with `+`, spaces, dots and dashes allowed) are dropped and counted.
- Without it the step stays on the log driver, as today. The audit entry `notify.whatsapp` says `driver: connector`,
  the queued jobs, and how many values were dropped.
- A connector the kernel cannot resolve fails the step: a misconfigured channel is an error the owner must see, not a
  silent drop.

### 11. Store

```sql
create table if not exists rk_flow_date_runs (
  org_id text not null,
  flow   text not null,
  model  text not null,
  record text not null,
  day    date not null,
  at     timestamptz not null default now(),
  primary key (org_id, flow, record, day)
);
```

- Row-level security per org, like `rk_flow_keys`. In org archives with the org's other rows, so a restore the same day
  does not send the day's reminders again.
- A sweep deletes its flow's claims older than 7 days.

### 12. Validator codes

| Code | Level | When |
| --- | --- | --- |
| `unknown_event` | error | now lists `changed` and `date` among the model events |
| `trigger_key_misplaced` | error | `fields:` without `on: <model>.changed`; `field:` or `offset_days:` without `on: <model>.date` |
| `date_field_missing` | error | `on: <model>.date` without `field:` |
| `trigger_field_unknown` | error | a `fields:` entry or `field:` is not a field of the model |
| `trigger_field_kind` | error | `fields:` names a table field; `field:` is not a `date` field |
| `duplicate_message` | error | two units declare a message of one name |
| `message_shadowed` | error | a site message is named like a unit's |
| `unknown_message` | error | a step's `message:` or an overlay's `message:` names no message |
| `message_unknown_field` | error | a placeholder reads `record.<x>` and `x` is not a field of the model |
| `message_unknown_name` | error | a placeholder reads a name other than `record`, `org` and `tax` |
| `message_too_long` | error | a `push` or `in_app` message's subject over 80 or body over 300 characters |
| `message_attach_channel` | error | `attach` on a message that is not `email` |
| `message_print_model` | error | `attach.print` is not a print format of the message's model (`unknown_print` when it is no print format at all) |
| `message_and_template` | error | a step has both |
| `message_channel_mismatch` | error | the step's channel differs from the message's |
| `message_model_mismatch` | error | the record's model differs from the message's |
| `no_value_field` | error | a placeholder reads `record.<x>` and `x` is a `password` or `heading` field (0111) |

`name_mismatch`, `unknown_model`, `schema`, `cel_syntax` and `unknown_method` apply to message files as to others.

## Decisions

Made while implementing, with the option most consistent with the existing contracts:

1. **The kind is `message`, not `template`.** `template` is already the install template kind (`template.json`,
   `templates/`). Files live in `messages/`.
2. **The text override is an overlay, not a replacing file.** Prints and mappings let a site file of the same name
   replace a unit's; for messages that would let the company change the channel or the model and break the unit's flows
   on upgrade. `custom/message.<name>.rk` changes words only, like `custom/app.<app>.rk` (0049).
3. **`changed` fires on updated, submitted, cancelled and transitioned writes**, once per record per unit of work, never
   on create or delete; table fields cannot be watched.
4. **`before` is a variable for every record-event flow**, not only `changed`: the cost is nil and `before.<field>` reads
   better than `event.before.<field>`.
5. **Date runs default to 07:00** and take `schedule:` to move that; drafts are included, cancelled documents are not.
6. **Each record of a date sweep is its own transaction.** One failing record must not cancel the day's other
   reminders, and the claim table makes the retry safe.
7. **Link paths are one hop**, read with the actor's rights when a person runs the flow.
8. **E-mail still goes only to members** (0066 §2). A customer is reached on WhatsApp (§10), which this contract makes
   real through a connector action instead of a new kernel transport.
9. **Placeholders read `record`, `org` and `tax` only.** A message is reused by several flows whose variables differ;
   only the record is common to all of them.
10. **Field-typed formatting of whole placeholders** (rupiah, dates, options): an owner writing `{record.outstanding}`
    expects `Rp 1.500.000`, not `1500000`. Expressions are formatted as notice texts are.
11. **Preview never writes** and needs only read permission on the model: it shows nothing the caller could not open.
12. **WhatsApp reuses the call job** of a `call:` step through `notify.whatsapp.call` (with `to`/`text` input names)
    rather than a new kernel transport; the existing `enabled` and `connector` keys stay as they were.
13. **A failed attachment does not stop the mail**: without Chromium, or when the record fails its print format's
    require checks, the mail goes without the PDF and `notify.email.sent` records `attachment_skipped`.

## Limits

- `fields:` at most 50; `offset_days` -366 to 366; one hop in a link path.
- A date sweep reads the matching records 200 at a time; each runs in its own transaction.
- Preview texts are at most 4000 characters each.

## Consequences

- Reminder and change-alert flows are a trigger and a step: no `find_all`, no `for_each`, no date arithmetic.
- Owners change what a reminder says from Ubah mode at low risk, and see it with real data first.
- Apps can ship messages next to their flows; companies keep their wording across upgrades.
- Golden validator outputs that list the model events change (`unknown_event` names `changed` and `date`).

## Tests

- **Go engine (DB):** a `changed` flow fires on a watched field change and not on an unwatched one, not on create; it
  sees `before.<field>` and `event.changed`; fires once for a transition that also submits; a date flow fires once per
  record per day across two sweeps and a second run, skips cancelled documents, honours negative and positive offsets,
  keeps the other records when one fails, and prunes old claims; link-path and member-field recipients; a step with
  `message:` renders the subject and body with field formatting and the overlay's text; WhatsApp queues one call per
  phone number; the e-mail job carries the attachment.
- **Go meta:** messages, overlays and the resolution order; the scheduler gives a date flow its default schedule.
- **Validator:** every code above in `testdata/broken-messages`, with `make compare-python` identical, and a valid site
  in `testdata/messages`.
- **Change sets:** risk of an overlay with words only (low), with a new field read (medium), a site message (medium).
- **REST / MCP:** preview with a named record, the newest record, a made-up record, overrides and a failing placeholder;
  403 without read permission; the list.
- **Web:** node tests for the overlay op builder; Playwright opens Ubah pesan, edits the body, sees the preview change and
  proposes the change set, at 400 and 1280 px.
