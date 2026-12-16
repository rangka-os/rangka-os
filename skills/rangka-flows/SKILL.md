---
name: rangka-flows
description: "Design automation on a Rangka site the way a workflow engineer would: pick the lightest tool (a CEL rule, an approval policy, or a site flow on an event or a schedule, with wait and approve steps), write it so it runs once, survives retries and tells the right people, and give it an owner sentence. Use when an owner wants something to happen by itself or to need someone's OK: reminders, alerts, approvals above an amount, scheduled jobs, reacting to a record change, multi-step processes with waits. Example owner phrases: \"ingatkan aku kalau ada faktur telat\", \"PO di atas 5 juta harus aku setujui dulu\", \"kabari kantor pusat kalau stok menipis\", \"tiap pagi kirim rekap\", \"kalau deal menang langsung bikin faktur\", \"jangan bisa diajukan kalau tanggal kirimnya kosong\"."
metadata: {rangka: {version: 0.5.0, writes: [flows, mappings, custom, models], requires: [rangka-concepts, rangka-changesets]}}
---

# Rangka flows and automation

Everything here reaches the site through a change set (`rangka-changesets`): Zafdoz proposes, validates and previews,
a person approves. Snippets use schema 0.5 (`schema/0.5/flow.json`, `model.json`, `overlay.json`); every one in
[references/worked-flows.md](references/worked-flows.md) passes `rangka validate`.

## Before you draft: ask or state

- A money threshold: the amount (the owner's number) and whether it includes PPN (`grand_total`) or not
  (`net_total`). Say which one you use in the reply.
- A fine, fee or penalty: the rule (per day, per item, a cap), or show the rule a module already applies and ask
  whether it fits.
- An existing approval or flow for the same case: change it, never add a second one.
- Customers to be messaged: notices reach members only; customer phone numbers never go in a notice.

## 1. Look before you build

Most things owners ask for already run in a shipped module. Writing a second one makes people hear things twice.

- Read what runs: MCP `rangka_meta` (flows, models, `approvals`, roles), `rangka_get_file {path}` for one file; in a
  checkout read `modules/*/flows/*.rk` and the site's `flows/` and `custom/`.
- Examples of shipped flows (check they are installed, do not assume): `invoicing/invoice_due_digest` (morning list
  of invoices due and overdue to owner and finance), `stock/stock_low_alert` (morning low-stock notice to head
  office, driven by `item.reorder_level`), `procurement/reorder_draft_po` (draft POs from low stock, never
  submitted), `stock/stock_negative_alert`, `users/summary_daily`.
- If a shipped flow covers it, say where it is and what data drives it ("isi batas minimum di tiap barang"). Data is
  entered by people in the app; it is not a change set. Say it "sudah ada" (exists), never "sudah jalan" or "sudah
  aktif": whether it runs for this business depends on that data and the scheduler, which you have not seen.
- Check the notification capability before promising a channel: MCP `rangka_system_status`
  (`capabilities.notify`, scheduler and queue state).

## 2. Pick the lightest tool

| Owner wants | Use | Where |
| --- | --- | --- |
| "Tidak boleh disimpan/diajukan kalau ..." (a check on one record) | rule, `level: error` (or `warn` to only remind) | `custom/<model>.rk` `rules:` |
| "Di atas Rp X harus aku setujui dulu", "batal harus izin manajer" | approval policy on `submit`, `cancel` or an action | `custom/<model>.rk` `approvals:` |
| "Lead/keluhan baru langsung dibagi ke tim, bergiliran" (or to whoever has the fewest open) | assignment rule `assign:` with `role:` or `members:` | `custom/<model>.rk` `assign:` (contract 0150; §4a) |
| "Kalau [dokumen] diajukan/dibuat/berubah, lakukan Y" | flow `on: <model>.<event>` | `flows/<name>.rk` |
| "Kalau [kolom] berubah, kabari Z" (tahap, status, penanggung jawab) | flow `on: <model>.changed` with `fields: [kolom]`; `before.<kolom>` is the old value | `flows/<name>.rk` (contract 0116) |
| "3 hari sebelum / pada hari / 5 hari setelah [tanggal], kabari Z" | flow `on: <model>.date` with `field:` and `offset_days:` (negative = before); once per record per day | `flows/<name>.rk` (contract 0116) |
| "Tiap pagi / tiap Senin / tiap tanggal 1 ..." | flow `schedule:` (cron, site timezone) | `flows/<name>.rk` |
| "Ulangi faktur ini tiap bulan" (one document copied on a cycle) | no flow: "Ulangi" on the record, set up by a person in the app (`PUT /r/<model>/<name>/repeat`, contract 0144); a flow with `for_each` is for billing many records | app |
| "Ingatkan saya besok jam 9" (one person, one record, one time) | no flow: "Ingatkan saya" on the record (`rangka_remind`, contract 0145); a flow is for reminders driven by data | app |
| "3 hari setelah X, kalau belum Y, kabari Z" | event flow with one `wait: 3d`, then re-read the record | `flows/<name>.rk` |
| "Ganti kata-kata pesan pengingat" | the message file's company overlay `custom/message.<name>.rk` (`subject`, `body`); never edit the flow | contract 0116 §7 |
| a step that needs a person's OK before the flow goes on, not tied to one document | flow `approve:` step | `flows/<name>.rk` |
| "Data dari [konektor] masuk ke [tabel]", which vendor field goes where, vendor status → Rangka status | a mapping + a flow with one `map:` step | `mappings/<name>.rk` (contract 0081) |
| a new kind of record to track the process (requests, reminders sent) | company model `models/x_<name>.rk` + its rules, approvals | site `models/` |
| a field that changes, a hook that posts stock or ledger | model `automations:` / `actions:` with a kernel hook | module authors only; a site cannot add them to app models |
| a check, a value, a small endpoint or a nightly job that none of the above can declare | a script (the last way out; 7b) | `scripts/<name>.rk` + `scripts/<name>.js` (contract 0108) |

Rules of thumb:

- A rule says no; it never changes data. Computing a value is a field `compute`, not a flow.
- An approval on a document is a model policy, not a flow `approve:` step: the policy binds to the document's
  snapshot (an edit while pending voids it), the flow step binds only to the flow's variables (contract 0007 §4).
- Event over schedule: if something happens to a record, react to the event. A date relative to a record's own date
  ("3 hari sebelum jatuh tempo", "14 hari setelah jatuh tempo") is `on: <model>.date`, not a cron flow with
  `find_all` and `for_each`. A schedule is for clock time ("tiap pagi") or for a digest of many records.
- A change of one field is `on: <model>.changed` with `fields:`, not `on: <model>.updated` with a `before` check: it
  runs only when the field's value really changed.
- One fact, one place. Do not put the same threshold in a rule and in a flow.

## 3. Writing a site flow

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: x_stok_bahan_menipis          # = file name; x_ so it never replaces a module flow of the same name (0016)
label: {id: Stok turun di bawah batas minimum}
description: {id: 'Begitu stok sebuah barang di outlet turun melewati batas minimumnya, kantor pusat langsung dikabari.'}
on: stock_move.created              # or schedule: '30 6 * * *'
if: event.qty < 0                   # cheap filter before any step
steps: [...]
```

- **Trigger**: `on: <model>.created|updated|submitted|cancelled|deleted|transitioned|changed|date` (else
  `unknown_event`), `on: <connector>.<trigger>`, or `schedule:` (5-field cron or `@daily`, in
  `system.scheduler.timezone`). Neither: `never_runs`.
  - `on: <model>.changed` takes `fields: [..]` (default: every field; never a table field, `trigger_field_kind`). It
    runs after an update, submit, cancel or transition that changed a watched field, never on create.
    `event.changed` lists the fields that changed.
  - `on: <model>.date` takes `field:` (a `date` field, required: `date_field_missing`, `trigger_field_kind`) and
    `offset_days:` (`-3` = three days before, `0` = on the day, `2` = two days after; -366..366). The kernel looks
    once a day at `schedule:` (default 07:00) and runs the flow once per matching record, each in its own
    transaction, never twice for one record on one day. Cancelled documents are skipped; drafts are not, so add
    `if: event.docstatus == 1` when only submitted documents count.
  - `fields:` without `.changed`, or `field:` / `offset_days:` without `.date`: `trigger_key_misplaced`.
- **`before`**: every flow on a record event reads the stored record before the write as `before` (`null` on
  `created` and on a date run): `if: before.stage != 'won' && event.stage == 'won'`.
- **Steps**: `find` / `find_all` (`where`, `sort`, `limit`, `as`), `create` / `update` (`set:` field → CEL),
  `notify`, `call` (`<connector>.<action>`), `emit` (a custom outbound webhook event), `if`/`then`/`else`,
  `for_each` (`as`, `do`, at most 2000 items),
  `wait` (`'3d'` or `{until: ...}`), `approve`, `delete` (a variable's record, into Sampah with its links'
  `on_delete`), `set` (variables: `{name: CEL}`), `run_flow` (`with:` is the other flow's `event`, `as:` its `return`),
  `fx_rate` (`{currency, rate, date?}`: the org's exchange rate of a day, base units per one unit, contract 0159; feed
  it from a connector's webhook or an answered `call`) and `return` (ends the flow). Every step takes `if:`. `wait` and `approve` only at the top level;
  inside `for_each` they are `for_each_pause`.
- **A connector's answer: `call` with `answer:`** (contract 0139). `call: biteship.get_rates`, `with:`, `answer:
  rates` makes the run wait: the steps after it read `rates.<field>`, only the fields the action declares in
  `output:` (`call_answer_output` otherwise; a field it does not declare is `call_answer_field`, and in `on_fail`
  only `rates.error` is there), and write them back with `update`/`create` like any value. Put it at the
  top level or directly under `do` of a top-level `for_each` (one call per item, in turn), never in `then`/`else`/
  `on_fail` (`call_answer_nested`); not with `as:` (`call_answer_keys`). Add `on_fail:` (the variable is then
  `{error: {code, message, status}}`) to record why it failed; without it a failed call fails the run. What the flow
  wrote before the call is committed either way, so check first, call after. `timeout:` (2s–15s, default 8s) is how
  long a person waits.
- **A button that asks a connector: a flow action** (contract 0139). On the model, `actions: [{name: cek_ongkir,
  label: {id: Cek ongkir}, flow: shipment_rates}]` runs a flow without `on:` with the pressed record as `event`
  (`event.name` finds it again), as the person, who sees the answer on the record (and the flow's `return` text) when
  the press returns. Not with `hook:` or `queue:` (`action_flow_queue`), never a flow with `on:` (`action_flow_event`).
  Rates before booking, an account holder check before paying: one flow action each.
- **Reuse with `run_flow`, not copies** (contract 0117). Steps two flows share go into a flow without `on:` (no
  `never_runs` once something runs it) that reads `event.<key>` and ends with `return`. It runs in the caller's
  transaction: no `on:`, `wait`, `approve` or `idempotency:` in it (`run_flow_event`, `run_flow_pause`,
  `run_flow_idempotency`), and at most 5 levels deep at run time. A triggered flow that shares steps runs the shared
  flow; it is never the one being run. A flow that runs itself needs an `if:` on its `run_flow` step that turns false.
- **`delete` is a delete by hand**: the actor's `delete` grant, submitted documents refused (cancel first), restrict
  links refuse, cascade and set_null apply, the record lands in Sampah. Never delete the record whose save started the
  flow (`flow_delete_event_record`); change its status instead.
- **Connector data into a model: a mapping, not `set:`** (contract 0081). Write `mappings/<name>.rk` (source
  `{connector, trigger}`, `target`, `key` for create-or-update, `fields:` target field → CEL over `source`, or a value
  map `{from: source.stage, values: {closedwon: won}, default: prospect}`) and apply it with `- {map: <name>, as: x}`
  in the flow on that trigger. Source fields the event lacks are null, so no `'x' in event` guards. The owner and
  implementers then see and adjust it in the Console (Pemetaan data). To change a module's mapping, write the site
  file `mappings/<name>.rk` with the same name (it replaces the module's). Lookups (`customer` from an email), child
  rows and outbound `call:` inputs still need `find`/`set`/`with`.
- **`set:` values are CEL**: text needs inner quotes (`"'Dibuat otomatis'"`), `'false'` is the boolean false.
  CEL dialect, functions and traps: [references/cel.md](references/cel.md).
- **`description: {id: ...}` is required from Zafdoz** (contract 0060 §1): one or two owner sentences, conditions
  included, at most 280 characters. Proses bisnis shows it to everyone who can see the process, so never name a
  document some readers may not open. Also give it to any approval you write a `label` for.
- **Who it runs as.** An event flow runs inside the writer's save or submit, as the writer: a `find` on a model that
  person may not read, or any step error, fails their save. Keep event flows small and read only what every writer
  may read. A scheduled flow runs as the system.
- **Flows do not start flows.** Writes made by a flow fire no other flow. Do not design chains that rely on it.

## 4. Approvals and segregation of duties

```yaml
# custom/purchase_order.rk
model: purchase_order
approvals:
  - name: x_po_above_5m
    on: submit
    when: "grand_total > 5000000 || (currency != '' && currency != 'IDR')"
    approvers: [purchasing_manager]
    label: {id: 'Persetujuan pembelian di atas Rp 5.000.000'}
```

- The threshold is the owner's number. Ask it; never pick one. Write rupiah as whole numbers in CEL (`5000000`).
- Ask, or state in the reply, whether the amount includes PPN: `grand_total` includes it, `net_total` does not. Never
  pick one silently.
- An approval policy that already covers the case (a discount limit, a PO limit) is changed, not doubled: patch its
  `when` in the overlay that holds it, or the owner's overlay of that model; never add a second policy beside it.
- **An approver who submits approves themself** (recorded, contract 0007). For four eyes, list approver roles the
  preparer does not hold. `owner` can always approve. If nobody holds the role, every request waits for the owner:
  say so.
- A foreign-currency document waits too: its rate is typed by the maker.
- Two policies that match both need approval; there is no order between them.
- Zafdoz never decides an approval and never approves a change set. MCP `rangka_approvals_list` is read-only; deciding
  needs a person in the app (`403 human_required` for tokens).
- Approvers are roles, not names. Who holds a role is set in the Console by the owner; Zafdoz cannot change roles
  (`ai_forbidden_path`).

## 4a. Handing records out: assignment rules

```yaml
# custom/complaint.rk
model: complaint
assign:
  - name: x_keluhan_cs
    label: {id: Keluhan ke tim CS}
    if: "status == 'open'"            # assigns when this starts holding (on create, or an edit that makes it true)
    role: customer_service            # or members: [budi@toko.id, sari@toko.id] in turn order
    strategy: round_robin             # or least_open
    unassign_if: "status == 'closed'" # cancels the rule's open task
    due_days: 1
```

- A rule writes an ordinary assignment (Tugas saya, the assignee's notice, done by the assignee). Prefer it to a flow
  that picks people: the turn is kept race-safe by the kernel, and only people who may **read** the record are picked,
  so a member limited to other outlets is never given a record of this one.
- Ask who handles it and whether in turn or by workload. Names go in `members:` only from the owner's own words;
  otherwise use a role.
- `if` is edge-triggered: a task marked done is not handed out again on the next edit. A record nobody may read stays
  unassigned and is audited (`assignment.rule_skipped`): say so when the role has a row scope.

## 5. Telling people

| Want | What exists | Notes |
| --- | --- | --- |
| In-app inbox | `notify:` step to a role, `owner`, a user record variable | always; the bell in the top bar (contract 0066) |
| Email to members | same step; mailed when `notify.email` is `smtp` or the host mails | `channel: email` turns mail on by default for that notice; people change it in Pengaturan → Notifikasi |
| Push to phones and browsers | same step with `channel: push`: the inbox notice, plus a push to every device of each person who gets it | only where the operator set push up (`/system/status` `capabilities.notify.push.ok`); people turn it on per device in the account menu. Not configured: the step stays on the log, the inbox still works (contract 0098) |
| WhatsApp | `channel: whatsapp` to phone numbers (`notify: customer.phone`) | sent through the connector action `system.rk` `notify.whatsapp.call` names (contract 0116 §10); without it the step only logs. Setting that key is the operator's (`system.rk` is high risk) |
| SMS | `channel: sms` to phone numbers, as WhatsApp | sent through the connector action `system.rk` `notify.sms.call` names (an SMS connector such as `zenziva` or `twilio`, contract 0136 §4); without it the step only logs. With `notify.sms.ref` a step with `id:` sends each message once, also on a rerun |
| Customer messages | `channel: whatsapp` or `channel: sms` with a link path to the customer's phone, or a person sends (print "Pesan tagihan WA") | never a notice: notices and e-mail go to members only |
| Another system the business runs (warehouse, accounting, a script) | an outbound webhook the owner makes in Console → Webhook keluar, or `webhooks:` in `system.rk`; a flow adds a custom event with `emit:` | contract 0092; see below |

- When the owner wants customers messaged (WA reminders, tagihan), say plainly: a notice and an e-mail reach the
  business's own members only, never customers; customers get WhatsApp or SMS through the site's connector, or a
  message a person sends. Customer phone numbers never go in a notice's text. Check `capabilities` and `system.rk`
  `notify.whatsapp` / `notify.sms` first (`capabilities.notify.<channel>.driver` is `connector` when it sends); when
  it is not set, say the step will only log until the operator sets it.
- **Who** (`notify:`): a role (`owner`, `finance`); a field of the trigger record or the records found (a member field,
  a link to `user`, names that member); a variable holding a record; or a **link path** `<link>.<field>`
  (`customer.phone`): the field read from the record the trigger record's link names, one hop, with the flow actor's
  rights.
- **Message files** (contract 0116 §5, §6): texts the owner may reword live in `messages/<name>.rk` (`model`,
  `channel`, `subject`, `body` with `{record.<field>}` placeholders, `attach: {print: ...}` for email), and the step
  names it: `- {notify: customer.phone, message: invoice_due}` (no `template:` beside it: `message_and_template`).
  Placeholders read only `record`, `org` and `tax` (`message_unknown_name`, `message_unknown_field`); a whole
  `{record.<field>}` of a money, date, check or select field is formatted for people (`Rp 1.500.000`, `2 November
  2026`, `Ya`, the option's label). To reword a module's message, write `custom/message.<name>.rk` with `message:`,
  `subject:` and/or `body:` (low risk when it reads no new field). Preview a wording with `rangka_message_preview`
  (`subject`/`body` to try, optional `record`) before you propose it.
- Tell **roles**, not addresses: a literal email in a Zafdoz change set is raised to high (`notice_literal_email`).
- Give a stable `id:` (`"'telat14:' + inv.name"`) so a retry or a rerun tells nobody twice; `record:` (link and read
  check: `notice_role_cannot_read` if a role may not open it); `outlet:` when it is about one outlet.
- Title at most 80 characters, text 300 (`notice_too_long`). No phone, address, NIK or notes in the text
  (`notice_personal_field`): details stay behind the link.
- Prefer `channel: in_app` on frequent or per-record notices: on an SMTP kernel `channel: email` also queues an
  older direct mail on every run, without the dedupe id.
- `channel: push` is for what someone must act on soon (an approval, a stuck payment, stock gone negative), not for
  digests: it buzzes a phone. The push carries the title and text (cut to 80 and 300 characters) and opens the
  notice's link; the same `id:` never pushes twice. Keys are the operator's, never in `system.rk`: do not add
  `notify.push` credentials to a change set.

**Outbound webhooks (contract 0092).** When the owner wants another system told about records ("kirim faktur yang
diajukan ke sistem gudang"), no connector and no flow is needed: the owner makes a webhook in Console → Webhook keluar
(URL, events such as `sales_invoice.submitted`, the role whose permissions shape the payload). It is signed, retried
and logged by the kernel. Write a flow only for an event that is not a record write:

```yaml
- emit: pesanan_siap                 # subscriptions name it custom:pesanan_siap
  if: "event.status == 'Siap'"
  values: {order: event.name, table: event.table, total: event.grand_total}
```

- `values:` are CEL like `with:`; they leave the kernel as written, so never put a field there that some members may
  not see (the role redaction of record events does not apply to them). A flow with `emit` is a high-risk change set.
- Never write `webhooks:` in `system.rk` unless the owner asks for a site-wide declaration; it is high risk, and each
  org's owner still has to activate it (create its secret) in the Console. Changing a declaration later stops it in
  every org that activated it until that org's owner confirms again (Konfirmasi ulang). Never put a token in its URL.

## 6. Runs once, survives failure

- **One run, one transaction.** If any step fails, nothing of that run stays (records, notices, queued calls). A
  scheduled run is a queue job: retried (`system.queue.retries`, default 3), then dead-lettered; the owner can replay
  it. An event flow's failure fails the person's save instead.
- **Idempotency.** For flows started by a connector or anything that may arrive twice, set
  `idempotency: event.<stable id>` (`event.message_id`, the gateway's id). A duplicate key skips the run.
- **Scheduled flows are rerun-safe by design**: mark what was done (a `drafted` flag, a row in an `x_` log model, a
  notice `id`) and filter on it, and use a window (`>= 14 && <= 20` days) rather than an exact day, so a missed
  morning is caught up and nothing is told twice.
- **Ordering.** A `find` locks that model for the run (contract 0025), so two runs that check then write the same
  model go one after the other. Do not depend on the order of different flows on the same event.
- **Long waits.** `wait: 3d` puts the rest of the run on the queue; re-read the record after it (it may be paid or
  cancelled). `wait: {until: ...}` re-checks every minute and the kernel does not act on `timeout` today: prefer an
  event flow over waiting for a condition.

## 7. Money and stock

- Money and stock never depend on an LLM: flows are deterministic CEL, and Zafdoz never sits inside a run.
- A flow may prepare **drafts** (a PO, an invoice) for a person to check and submit; it never submits, approves or
  pays. Creating drafts in invoicing, payments or stock, or writing a money or stock field, makes the change set
  high risk (owner only).
- A submitted document is immutable. Record follow-ups (reminders sent, notes) in another record, not on it.
- A fine, fee or penalty is a rule the owner sets (per day, per item, a cap), in CEL over stored dates. If a module
  already computes it, show that rule and where the rate is set, then ask whether it fits; otherwise ask the rule
  before you draft. Never let the agent or a model decide an amount.

## 7a. Data patches in a module (app authors)

When a module version needs its old records changed, ship `patches/<name>.rk` in the module, not an operator note
(contract 0134): `name` (the file name), `since` (the version that ships it, at most the module's `version`), `label`,
and `steps` (flow steps).

- It runs once per organisation inside the migration of the upgrade; a failure rolls the upgrade back. Never ask a
  person to run SQL instead.
- Only `find`, `find_all`, `create`, `update`, `delete`, `set`, `for_each`, `if`/`then`/`else`, `map` and `return`.
  `notify`, `call`, `emit`, `wait`, `approve`, `run_flow`, `transition` and `fx_rate` are refused (`patch_step`).
- Write only the module's own models (an app: its modules'); `create` of another unit's model is `patch_model`, and
  an `update`, `delete` or `map` onto one fails the patch at run time (422 `patch_model`).
  Ledger and stock rows are never created by a patch, and submitted documents stay as they are.
- Make it idempotent: `find_all ... where:` selects only records not fixed yet. The change-set preview runs it twice
  and warns (`patch_not_idempotent`) when the second run still writes.
- Organisations never write patches: their data changes are flows, imports or people.

## 7a2. Extending another app's documents (app authors)

When a module or app must add a check or a posting to a model of another unit, declare it (contract 0156) instead
of an `on:` flow on that model or an overlay:

- A flow: `extends: <model>.<event>` replaces `on:` (`created`, `updated`, `submitted`, `cancelled`, `deleted`,
  `transitioned`). A script: `extends: <model>.<event>` replaces `model:` and `on:` (`before_save`, `validate`,
  `after_save`, `after_submit`, `after_cancel`).
- Only models of units the manifest names in `requires:` or `optional:` (an app: `modules:` or `optional:`), never
  the unit's own model (`extends_own`, `extends_requires`). `optional:` makes it inert where that module is absent.
- Order with `after: [unit]` / `before: [unit]` when it matters (tax after the journal); otherwise extensions run by
  unit, then file name, always after the event's own flows and scripts. Never create a cycle (`extends_cycle`).
- An extension flow is never run by `run_flow` or a flow action (`extends_called`). `changed` and `date` are not
  extension points: use `on:` for them.
- Organisations do not need it: a site flow with `on:` already sees every model.

## 7b. Scripts: the last way out

A script (contract 0108) is JavaScript the kernel runs in a sandbox: `scripts/<name>.rk` (`script`, `model`, `on`,
`runs`, `async`, `run_as`, `schedule`, `fields`, `button`, `limits`) beside `scripts/<name>.js`, which defines one
function named after `on` (`before_save`, `validate`, `after_save`, `after_submit`, `after_cancel`, `api`,
`schedule`, `form_load`, `form_change`, `form_button`).

- Only when a rule, `compute`, flow, approval, `stock:` or workflow cannot do it. Say why in the change set's reason.
- Drafting one takes paid credits. Read the site's scripts first with `rangka_scripts` and `rangka_get_file`.
- Calls go through the engine as the script's identity: `rk.get`, `rk.find` (CEL filter, at most 200 rows),
  `rk.create`, `rk.update` (drafts only), `rk.transition` (`auto: true`, never one that submits or cancels),
  `rk.notify`, `rk.connector` (`after_*`, `api`, `schedule`), `rk.now`, `rk.user`, `rk.org`, `rk.tz`, `rk.log`.
  No SQL, no submit, cancel or amend, no ledger or workflow field, no `eval`.
- `validate` returns `{error, field}` (or a list) to refuse a save; `before_save` returns the fields to set. Keep each
  under a few milliseconds: the limits are 200 ms CPU and 50 calls for both.
- `api` and `schedule` run as `run_as`, a role without owner or head-office standing; grant callers in `system.rk`
  `scripts.grants`, which only the owner may change.
- An async `after_*` runs at least once: make it idempotent with `ctx.run_id`.
- Form scripts run in the web app's form, never on the server: `form_load`, `form_change` (`fields:` narrows which
  fields) and `form_button` (`button: {label, call: <api script> | action: <model action>}`; the handler returns the
  call's body and runs again with `ctx.reply`). They call the shared reads plus `form.set`, `form.hide`,
  `form.require`, `form.readonly`, `form.options` and `form.message`, which only narrow the form, within 100 ms and 20
  calls per event. A `validate` with `runs: [form, server]` shows its error while the person types and the server
  refuses the save with the same words. Prefer `depends_on`, `required_if` and `read_only_if` when they can say it.
- Every script change set is high risk; the owner approves it. The validators' codes start with `script_`.

## 8. Propose it

1. MCP `rangka_changeset_propose {title, reason, ops}` with `create` ops on `flows/x_<name>.rk` or
   `custom/<model>.rk` (`patch` if the overlay exists: read it first with `rangka_get_file`). In a checkout: write
   the file and run `rangka validate --apps <apps> --modules <modules> --site <site>`. A flow a module ships gets a
   test beside it (`modules/<m>/tests/<name>.rk`: create, submit, then check the record, the ledger lines or the
   notice) that `rangka test --apps <apps> --site <site>` runs on a throwaway database (contract 0137).
2. `rangka_changeset_validate {id}`, fix codes such as `unknown_field`, `unknown_function`, `cel_syntax`,
   `for_each_pause`, `unknown_event`; then `rangka_changeset_preview {id}` and `rangka_changeset_status {id}` for
   `risk` and `approvable_by`.
3. Tell the owner what will happen in their words, who gets told, and what they do next:
   "Aku sudah siapkan usulan: tiap pagi jam 08.30 salesman dikabari faktur pelanggannya yang telat 14 hari. Cek
   pratinjaunya lalu setujui kalau sudah pas." Never "sudah jalan" before it is applied.

Risk, as the kernel usually rates it: a new or changed flow, a rule or an approval policy is medium; a flow that
writes money or stock fields or drafts core documents is high; deleting a flow is high.

## Never

- Never a flow that edits or re-submits a submitted document, or that polls (`wait until` loops, a cron every few
  minutes for something an event already tells).
- Never the same rule in a flow and in `rules:`; never a flow `approve:` where a model `approvals:` policy fits.
- Never send to a customer through a notice, or put personal data in a notice text.
- Never let an LLM decide an amount, a stock quantity or an approval.
- Never claim it runs before the change set is applied; never approve or apply.

More: [references/anti-patterns.md](references/anti-patterns.md) (each with the Rangka fix),
[references/worked-flows.md](references/worked-flows.md), [references/cel.md](references/cel.md).

## Sources

Adapted from workflow-pattern thinking (BPMN events, gateways, timers and user tasks; the van der Aalst workflow
patterns), the saga pattern (local transactions with compensation instead of distributed rollback), the idempotent
consumer and transactional outbox patterns, and the segregation-of-duties / four-eyes control from internal audit
practice. Restated in Rangka terms; no text copied.
