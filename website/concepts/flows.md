# Flows and automations

A flow is a list of steps that runs on an event or on a schedule, through the queue.
Reference: [flow.rk](/reference/schema/flow).

```yaml
# modules/pipeline/flows/morning_follow_up.rk
name: morning_follow_up
label: {id: Pengingat follow-up pagi}
schedule: 0 8 * * 1-5          # cron, in system.rk scheduler.timezone
steps:
  - {find_all: activity, where: "!done && due_date <= today()", as: due}
  - if: size(due) > 0
    notify: owner
    channel: email
    template: {id: 'Ada {size(due)} aktivitas yang harus di-follow-up hari ini'}
```

```yaml
# modules/pipeline/flows/whatsapp_to_lead.rk
on: whatsapp_business.message_received
steps:
  - {find: lead, where: phone == event.from, as: lead}
  - if: lead == null
    create: lead
    set: {lead_name: event.profile_name, phone: event.from, source: "'whatsapp'"}
idempotency: event.message_id
```

| Step | Does |
| --- | --- |
| `find`, `find_all` | Load one / many records with a CEL `where`, newest first (or `sort:`, `limit:`). Plain conditions joined by `&&` (`field == value`, `field in list` on text fields and `name`, `docstatus == n`/`!= n`, the value read from `event` or flow variables) are read in SQL; the whole `where` is still checked on every row, and a `find` without `sort:` stops at its first match |
| `create`, `update` | Write a record with `set:` values (CEL) |
| `notify` | Tell people ([contract 0066](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0066-kernel-notices.md)): a role (or `owner`) gets a notice in the app's notifications (kind `app.<module>.<flow>`, or `site.<flow>` for a company flow); a target that resolves to field values or a variable tells the members those values name (their email or user record). Also written to the audit log as `notify.<channel>` Email also goes out over SMTP when `notify.email` sets `driver: smtp` (queued, with retries). |
| `map` | Apply a connector field mapping (`mappings/<name>.rk`, [contract 0081](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0081-connector-field-mapping.md)) to `event` (or `from:`): the target record whose `key` field matches is updated, else one is created; value maps translate vendor values (`closedwon` → `won`). Owners see and adjust mappings in the Console under Konektor → Pemetaan data, through change sets |
| `call` | Send a connector action: `call: biteship.create_order`, `with:` (input → CEL). It is queued and sent after the flow's transaction commits; `as:` holds the queued call. With `answer:` the run waits for the answer instead (see [Waiting for an answer](#waiting-for-an-answer)) |
| `emit` | Offer a custom event to the org's outbound webhooks ([contract 0092](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0092-outbound-webhooks.md)): `emit: pesanan_siap` with `values:` (field → CEL). Subscriptions that name `custom:pesanan_siap` get a signed POST; nothing is sent when nobody subscribes. Its values leave the kernel as written, so a change set with an `emit` step is high risk |
| `if` / `then` / `else` | Branch; every step may also carry an `if:` guard |
| `for_each` / `as` / `do` | Run the steps under `do` once per item of a list (a `find_all` variable), at most 2000 items, no `wait` or `approve` inside ([contract 0031](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0031-recurring-documents.md)). A `call` with `answer:` directly under `do` of a top-level `for_each` waits per item, one after the other (at most 200 items) |
| `wait` | Wait for a duration (`wait: 2h`) or until a condition holds (`wait: {until: …}`, checked every minute); the rest of the flow runs later from the queue. `wait: {until: …, timeout: 3d}` gives up at a deadline counted from when the wait starts: the run ends there (audit `flow.timed_out`, the steps after the wait never run), like a rejected approval. Without `timeout` the wait has no end. Top level only |
| `approve` | Stop until a person with one of the `approvers` roles approves; reject ends the flow ([contract 0007](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0007-document-approvals.md)). Top level only |
| `delete` | Delete the record a variable holds (`delete: p`), exactly as a delete by hand: the flow's actor needs the `delete` grant, a submitted document is refused, links apply their `on_delete` (restrict refuses, cascade deletes too, set_null empties) and each removed record goes to Sampah when its model keeps a bin, so it can be restored. The variable is null afterwards. A flow a save started cannot delete the record being saved ([contract 0117](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0117-flow-steps.md)) |
| `set` | Keep values in variables of the run: `set: {total: "a + b", pesan: "'Halo'"}`. Every expression sees the variables as they were before the step; `event` cannot be set. The variables survive a `wait` like `as:` values |
| `run_flow` / `with` / `as` | Run another flow's steps now, in the same transaction and as the same actor: `run_flow: hitung_diskon`, `with:` (key → CEL) is that flow's `event`, `as:` gets what its `return` gives (null when it returns nothing or its `if:` is false). The flow it runs has no `on:` (its event is what the caller wrote, never one the kernel or a connector saw: `run_flow_event`), and may not `wait`, `approve` or have `idempotency:` (`run_flow_pause`, `run_flow_idempotency`). At most 5 levels deep (a flow may run itself while a condition holds; deeper is 422 `flow_depth`) |
| `fx_rate` | Record the organisation's exchange rate of a day: `fx_rate: {currency: r.currency, rate: r.rate, date: r.date}` (CEL; `date` defaults to today). Base-currency units per one unit of the currency; replaces that day's rate; source `flow:<name>`. Feed it from a connector's webhook or an answered `call` ([contract 0159](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0159-base-currencies-and-exchange-rates.md)). A flow that writes rates for a connector touches money |
| `return` | End the flow here: `return: total`, `return: {kode: p.name}` or `return:` alone. In a flow `run_flow` runs, the value goes back to the caller's `as:`; at the top level it is `returned` in the run's answer |

`on:` takes a connector trigger (`whatsapp_business.message_received`) or a model event (`deal.updated`);
`schedule:` takes a cron. A scheduled flow runs once per due time for every organisation on the host (not sandboxes), even with several kernel nodes; with several organisations their runs are spread over `scheduler.stagger_s`, never past the end of the day (contract 0010 §9).

## Waiting for an answer

A `call` with `answer:` waits for the connector action's answer ([contract 0139](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0139-action-calls.md)).
The run commits at the call, the call is sent after the commit, and the steps after it run in a new transaction with
the variable holding the action's declared `output:` fields (scrubbed of secrets, at most 64 KB):

```yaml
# modules/shipping/flows/shipment_rates.rk: the "Cek ongkir" button of a shipment
name: shipment_rates
steps:
  - call: biteship.get_rates
    with:
      destination_postal_code: int(event.destination_postal_code)
      items: "[{'name': 'Paket ' + event.name, 'value': int(event.package_value), 'quantity': 1, 'weight': event.parcel_weight}]"
    answer: rates
    timeout: 10s                     # a person waits at most this long (2s–15s, default 8s)
    on_fail:                         # the call failed for good: rates holds {error: {code, message, status}}
      - {find: shipment, where: name == event.name, as: s}
      - update: s
        set: {rates_error: rates.error.message}
  - {find: shipment, where: name == event.name, as: s}
  - update: s
    set:
      rates: "rates.pricing.map(p, {'courier_company': p.courier_code, 'courier_service': p.courier_service_code, 'price': p.price})"
  - return: "'Ada ' + string(size(rates.pricing)) + ' pilihan kurir'"
```

- The action must declare `output:` (`call_answer_output`); `answer:` does not go with `as:` (`call_answer_keys`).
- The steps after the call read only the fields `output:` declares, and `on_fail` only `<answer>.error`
  (`call_answer_field` with `--connectors`): renaming an output field shows up in the flows that read it.
- A call may wait at the top level, or directly under `do` of a top-level `for_each` (one call per item, in turn); not
  in `then`, `else`, `on_fail` or a flow `run_flow` runs (`call_answer_nested`, `run_flow_pause`).
- When the call fails for good (refused, or its retries ran out), `on_fail` runs in place of the rest of its list:
  the flow ends after it, or, in a `for_each`, the next item goes on. Without `on_fail` the run fails
  (`flow.call_failed` in the audit log, an entry in the error log).
- Written back with `update` or `create`, an answer meets the field's type and rules like any value.
- A run a person started (a flow action's button, `POST /api/v1/flows/{name}/run`) waits for the answer within the
  request, at most `timeout`; a slower vendor answers `waiting_call` and the call goes on in the background. Runs
  started by events and schedules continue on the queue.

## Flow actions

A model action can run a flow instead of a hook, so a module can ship a button that asks a connector and shows the
answer on the record before the person goes on:

```yaml
actions:
  - {name: cek_ongkir, label: {id: Cek ongkir}, icon: truck, flow: shipment_rates, if: "shipment_ref == ''"}
  - {name: pesan_kurir, label: {id: Pesan kurir}, flow: shipment_book, if: "courier_company != '' && shipment_ref == ''"}
```

The flow has no `on:` (`action_flow_event`); its event is the pressed record (as the person may see it) with `model`,
`name`, `op: action` and `action`. It runs as the person, who needs write on the record; `queue:` does not apply
(`action_flow_queue`). The press answers `{record, flow, message}` (`message` is the flow's `return` text), or 202
with `waiting_call` while a call has not answered.

## Notices

A `notify` step puts a notice in the notifications of the people it names (the bell in the app's top bar), and on
a hosted kernel the host also mails them ([contract 0066](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0066-kernel-notices.md)).
A module declares the notices it raises in `module.rk`, so their roles, severity and label live in one place:

```yaml
# modules/payments/module.rk
notices:
  - name: gateway_mismatch
    label: {id: Selisih saldo pembayaran, en: Payment balance mismatch}
    severity: high                 # info | warn | high; default info
    to: [owner, finance]           # roles; owner is always allowed
    can: {model: gateway_mismatch, action: read}   # optional: only roles that hold this permission
    link: record                   # record | approvals | none
```

```yaml
- notify: owner                    # added to the declaration's to:
  notice: gateway_mismatch         # app.payments.gateway_mismatch
  title: {id: 'Selisih saldo {m.date}'}        # at most 80 characters
  template: {id: 'Laporan DOKU {m.closing}, catatan {m.ledger}.'}   # at most 300
  record: m                        # the link, and only people who can read it are told
  outlet: m.outlet                 # CEL: members of other outlets are left out
  id: "'gm:' + m.name"             # CEL: the same id is one notice
```

Without `notice:` a step to a role tells that role with kind `app.<module>.<flow>` (`site.<flow>` for a company
flow). Keep the text to what every recipient may read in the app: numbers, amounts, names; never a customer's phone,
address or bank account (`notice_personal_field`). The validator also reports `unknown_notice`, `duplicate_notice`,
`notice_role_cannot_read` and `notice_too_long`; a change set from Zafdoz whose flow tells someone by email address is
raised to high (`notice_literal_email`).

## Record-event flows

A flow with `on: <model>.created`, `.updated`, `.submitted` or `.cancelled` runs inside the write that raised the
event: in the same transaction and as the person (or token) who wrote. It can do no more than they could by hand.

The `event` holds a copy of the record's fields at top level (`event.negative`, `event.item`), and on top of them:

| Key | Holds |
| --- | --- |
| `model` | the model name (`deal`) |
| `name` | the record's name (`DEAL-00012`) |
| `op` | `created`, `updated`, `submitted`, `cancelled`, `changed` or `date` |
| `record` | the record after the write |
| `before` | the record as stored before the write; `null` on `created` |

The flow also reads `before` as a variable of its own (`before.stage` is `event.before.stage`). `before` lets a flow
act on a change only, for example when a deal becomes won:

```yaml
on: deal.updated
steps:
  - {find: deal, where: "name == event.name", as: record}
  - if: "record.stage == 'won' && (event.before == null || event.before.stage != 'won')"
    update: record
    set: {probability: "100"}
```

A flow step that fails aborts the write: the person sees the error and nothing is stored. What the write answers is
the record as the flows left it. Writes made by a flow, by a connector event flow or by a scheduled flow never start
record-event flows, so a flow cannot trigger itself.
Money and stock never depend on a flow driven by an LLM.

## Extending another app's documents

A module or an app adds behaviour to another unit's model with `extends: <model>.<event>` in place of `on:`
([contract 0156](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0156-extension-points-between-apps.md)).
The flow is a record-event flow in every other way; what `extends:` adds is the declaration and an order:

```yaml
# modules/pajak/flows/ppn_faktur.rk
name: ppn_faktur
label: {id: Catat PPN keluaran}
extends: sales_invoice.submitted
after: [accounting]        # run after accounting's extensions of this event
steps:
  - {create: tax_entry, set: {invoice: event.name, amount: event.tax_amount}}
```

- A flow extends `created`, `updated`, `submitted`, `cancelled`, `deleted` or `transitioned`; a script
  (`extends: sales_order.validate` in place of `model:` and `on:`) extends `before_save`, `validate`, `after_save`,
  `after_submit` or `after_cancel`.
- The model must belong to a unit the extender names in `requires:` or `optional:` (an app: `modules:` or
  `optional:`), never its own. The site company module may extend any installed model.
- It runs only when both units are installed: extending an `optional:` module's model is inert where it is absent.
- Order of one write: the event's own `on:` flows by name, then the extensions. Between extensions, `after: [unit]`
  and `before: [unit]` decide; otherwise unit name, then file name. A cycle is the validator error `extends_cycle`.
- The process canvas lists an extension on its stage as "Tambahan dari <app> · ke-2 dari 3", and the catalogue shows
  what a module extends and who extends it.

## When a value changes

`on: <model>.changed` runs after an update, a submit, a cancel or a workflow transition that gave one of the watched
fields another value. `fields:` lists them; without it every field of the model is watched (never a table field).
A create never runs it, and neither does a save that changes nothing. `event.changed` lists the fields that changed:

```yaml
name: deal_stage_changed
on: deal.changed
fields: [stage]
if: before.stage != 'won' && event.stage == 'won'
steps:
  - {notify: owner, channel: in_app, template: 'Peluang {event.name} menang'}
```

## Days before or after a date

`on: <model>.date` runs once a day for every record whose `field` (a date field) is `offset_days` away from today:
`-3` is three days before the date, `0` the day itself, `5` five days after. The kernel looks at 07:00 in the site's
time zone, or at the time `schedule:` gives. Each record runs in its own transaction, and never twice on one day: a
second run the same day, a retried job or a second kernel skips the records already done, and one failing record does
not stop the others. Cancelled documents are skipped.

```yaml
name: invoice_due_soon
on: sales_invoice.date
field: due_date
offset_days: -3
if: event.docstatus == 1 && event.outstanding > 0
steps:
  - {notify: customer.phone, message: invoice_due_soon}
```

## Who is told

`notify:` names a role (`owner`, `finance`), a field of the trigger record or of the records found (a member field, a
link to `user`, names that member), a variable holding a record, or a link path `<link>.<field>`: `customer.phone`
reads the phone of the customer the record links to. E-mail and the inbox reach members of the organisation only.
`channel: whatsapp` sends to phone numbers through the connector action that `system.rk` `notify.whatsapp.call`
names (`to:` and `text:` name the action's inputs, `to` and `text` by default); without it the step only logs.

## Message files

Texts that owners reword, or that several flows share, live in `messages/<name>.rk` and a `notify` step names them:

```yaml
# messages/invoice_due_soon.rk
name: invoice_due_soon
label: {id: Pengingat jatuh tempo}
model: sales_invoice
channel: whatsapp               # email | whatsapp | push | in_app
subject: {id: 'Tagihan {record.name}'}
body: {id: 'Tagihan {record.name} sebesar {record.outstanding} jatuh tempo {record.due_date}.'}
# attach: {print: sales_invoice}   (email only)
```

Placeholders read the record as `record`, plus `org` and `tax`; the validator checks every `record.<field>` against
the model (`message_unknown_field`). A placeholder that is one money, date, check or select field is written for
people: `Rp 1.500.000`, `27 November 2026`, `Ya`, the option's label. A company changes a module's words in
`custom/message.<name>.rk` (`message`, `subject`, `body`), which an app upgrade leaves alone; in the app that is
Ubah mode → Ubah pesan on the record's form, with a preview on the record that is open. `POST
/api/v1/messages/{name}/preview` renders a message with a record (or a made-up one) without sending it.
