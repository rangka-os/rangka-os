# 0110 Action calls: a button that asks a connector and writes the answer back

Status: proposed (9 Dec 2026; revised the same day with the owner's decisions, decided by Dede) · Owner of the change:
rangka-os (schema, both validators, engine, connector runtime, REST, `web/app` form and counter) · Affects:
rangka-apps (`payments`, `payments_hosted`, `pos`, `accounting`), rangka-connectors (`doku_hosted`, `doku`: output
dates, `money_out`) · Builds on: 0002 §A (connector runtime), 0017 §6 (queue, scrubbing), 0020 §4 (assistant
tokens), 0030 §7 (Idempotency-Key), 0033 §4 (money-touching connectors), 0040 §3 (tick), 0058 (offline counter),
0063 §5–§6 (payments from Rangka Cloud), 0106 (integration keys), 0107 §4–§5 (submitted documents, flows)

## Context

Two things a business asks for and cannot have today:

- **"Buat link bayar" on a sales invoice.** Staff press a button on a submitted invoice and see the DOKU payment page
  address to send the customer.
- **"Bayar QRIS" at the counter.** The cashier presses a button, the customer sees the QRIS to scan, and the sale
  turns paid when the money arrives, also when part of the bill is cash or the bill is split between people. Today
  the cashier types a QRIS amount and checks the outlet's phone for the notification (`web/app/counter.js:1230-1234`);
  nothing confirms it.

Both need the same kernel piece: a person (or another system) presses a button on a record, the kernel asks a
connector, and the answer lands on a record people can see. The `feat/doku-hosted` branches already have the
connector (`doku_hosted.create_payment` answers `payment_url` and `expires_at`; `get_payment` answers `status`) and a
`pay_link` model. They work around three gaps. Each was checked on `main` (db90ca12):

1. **A model action runs only a Go hook.** The schema requires `hook` on every action
   (`schema/0.5/model.json:329-384`); `meta.Action` holds `Name, Hook, If, Label, Queue` and nothing else
   (`kernel/internal/meta/types.go:110-114`); `runAction` looks the hook up in `e.Hooks` and answers
   `501 hook_not_implemented` otherwise (`kernel/internal/engine/hooks.go:221-224`). A module cannot ship a hook, so
   it cannot ship a button that calls anything. **Confirmed.**
2. **A flow's `call` step never gets its answer.** The step enqueues a `call` job in the flow's transaction and sets
   the step's variable to `{status: "queued", job}` (`kernel/internal/engine/flows.go:802-840`). The job runs after
   commit (`kernel/internal/server/server.go:494`, `971-974`) and its result is stored only in `rk_jobs.result`
   (`kernel/internal/jobs/queue.go:190`). No flow and no record sees it. **Confirmed.** In request-only mode the job
   runs at the next tick, about a minute later (0040 §3).
3. **A submitted document cannot hold the answer.** An update of a submitted record is `409 immutable`
   (`kernel/internal/engine/lifecycle.go:712-714`), and a flow's `update` goes through that path
   (`flows.go:758`). **Partly true.** Two narrow exceptions exist: a workflow state's `editable` fields (0107 §4, the
   same lines), and Go hooks writing `read_only` fields with `SetSubmitted` (`kernel/internal/engine/hookctx.go:141-148`).
   Neither helps: `sales_invoice` has no workflow, and modules cannot write hooks.

More facts that shape the design:

- A flow cannot submit a document. Its steps are `find`, `find_all`, `create`, `update`, `transition`, `notify`,
  `call`, `for_each`, `wait` and `approve` (`flows.go:623-939`); only an `auto` transition of a workflow moves a
  document on (0107 §5), and `pos_sale` has no workflow.
- The web form offers model actions only on models that are not submittable: the action menu is built in the final
  `else` branch, after the `sub` branch that handles drafts and submitted documents (`web/app/form.js:854-875`).
- The connector runtime already makes one synchronous call inside a request: a webhook's `confirm:` sends a GET and
  waits for it (`kernel/internal/connectors/confirm.go:65`). `Runtime.Call` scrubs secrets from the mapped output
  before returning it (`kernel/internal/connectors/call.go:143`). Its HTTP client gives up after 30 s (`call.go:66`).
- A draft's name is `DRAFT-` plus a random part (`lifecycle.go:547`) and changes at submit, so it cannot be the
  reference a gateway sends back.
- A cashier sale is paid by rows of `pos_payment` (`method` cash or qris, `amount`, `party`); a bill split between
  people keeps one receipt with `parties` parts (rangka-apps pos 1.9.0, #121); a bill split by line becomes a second
  draft (`split_of`, flow `pos_sale_split`, #122). Sales post to 1-1150 Kas outlet belum disetor, and the shift close
  moves cash to 1-1100 Kas and QRIS to 1-1200 Bank (`gl_pos_shift_close_post`).

## Decision

A model action may run a **connector call** instead of a hook. The kernel creates an **attempt record** first, sends
the call while the caller waits a few seconds, and writes the mapped answer onto the attempt record. If the vendor is
slow, the same call finishes as a job and the screen polls. A flow gains one narrow **submit** step, so a cashier
sale paid online completes by itself.

### 1. Declaring a call action

An action has exactly one body: `hook` (as today) or `call` (new). A call action may live in the model's `actions:`
list, or in a module file `actions/<name>.rk` that names the model. The file form lets a module add a button to a
model of a module it `requires` or lists as `optional` (as print formats do with `model:`). An action file for an
optional module's model loads only when that module is installed.

```yaml
# rangka-apps modules/payments_hosted/actions/buat_link_bayar.rk
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/action.json
name: buat_link_bayar
model: sales_invoice
label: {id: Buat link bayar, en: Create payment link}
icon: link
docstatus: [1]                        # submitted invoices only
if: "outstanding > 0"
roles: [finance_manager, sales_manager]
confirm: {id: 'Minta halaman bayar QRIS DOKU untuk faktur ini?'}
args:
  - {name: amount, type: currency, default: outstanding}
check: "args.amount > 0 && args.amount <= outstanding"
attempt:                              # one record per press, made before the call
  model: pay_link
  link: sales_invoice                 # the attempt's link field to the pressed record
  set: {amount: args.amount, connector: "'doku_hosted'"}
  reuse: "attempt.amount == args.amount && attempt.expires_at > now() && attempt.paid_amount == 0"
call:
  action: doku_hosted.create_payment  # connector.action, or a port (0002 §B)
  with: {external_id: attempt.name, amount: attempt.amount, method: "'QRIS'"}
  timeout: 8s
answer:                               # attempt field ← CEL over the call's mapped output
  payment_url: output.payment_url
  expires_at: output.expires_at
show: {url: payment_url, until: expires_at, check: cek_status}
```

| Key | Meaning |
| --- | --- |
| `docstatus` | Required on a submittable model: the docstatus values the button shows on (`[0]`, `[1]` or both). Never 2. |
| `if` | As today: CEL over the pressed record. |
| `roles` | Required, non-empty. Who may press (§2). |
| `confirm` | Optional label shown in a confirm dialog before the press. Required when the call is a write (not GET) of a money-touching connector (0033 §4). |
| `args` | Optional inputs the caller sends in the press body: `{name, type, default}` with `type` int, currency, data or select (`options`). Unknown keys are `422 field_not_allowed`. In CEL as `args.<name>`. |
| `check` | Optional CEL over the record and `args`; false is `422 action_check`. |
| `attempt` | Optional. `model`: a model that is not submittable and not a child. `link`: its link field to the pressed model. `set`: CEL values for the new record (record fields bare, as in rules, plus `args`). `key`: CEL naming the slot an attempt belongs to (default `''`, one slot per record); §2's in-flight lock and rate count per slot. `reuse`: CEL with `attempt` = the latest answered attempt of the same slot; when true, the press returns that attempt and sends nothing. Without `attempt`, the answer goes onto the pressed record itself, which must then be a draft or a model that is not submittable. |
| `call.action` | A connector action or a port. `call.with`: CEL per input; record fields bare, `args`, `attempt` (the new record, its name assigned), `user`, `org`. |
| `call.timeout` | How long the caller waits. Default `8s`, from `2s` to `15s`. |
| `answer` | Map from a field of the answer's target (the attempt, else the pressed record) to CEL over `output` (the call's mapped, scrubbed output) and `now()`. Every target field must be `read_only`. |
| `show` | What the screen presents: `url` (an https address), `qr` (a raw QR payload such as a QRIS string), `until` (a datetime), `status` (text), `check` (the name of a call action on the attempt model, shown as a button in the panel). Each names a field of the target. |

`queue:` and `approvals: [{on: <action>}]` do not apply to call actions (validator). A business that wants a second
person in the loop puts the approval on the document's submit.

### 2. Who may press

**The line: a call action may ask for money to come in; nothing that sends money out is ever a call action.**
Creating a payment page or checking its status moves no money out, and the money always lands in the business's
own DOKU account. A refund sends money out: it stays a refund document that only the owner and the `supervisor` role
submit (0063 §5), never a button that calls the vendor. A connector marks such actions `money_out: true` (`refund`,
and any later payout-like action), and the validator refuses a call action that targets one
(`action_money_out`).

- **Callers.** A person's session, an API token whose scopes include record writes, or an integration key (0106),
  holding one of `roles`. An `ai: true` token is refused, as for every non-GET REST call
  (`kernel/internal/api/server.go:231-233`, 0020 §4); call actions get no MCP tool. A token whose scopes exclude
  records gets `403 scope_limited`, as for any record write.
- The caller also needs the read grant on the pressed record with its row scope (0010), and nothing on the attempt
  model. The kernel writes the attempt record for the action, as it does for a hook. People get no `create` on an
  attempt model, so an attempt cannot be made or edited by hand.
- `docstatus` and `if` are checked on the locked record. A failure is the existing `409 action_not_allowed`.
- The connector's own gates still run at send time: a company connector untested or with writes unconfirmed (0033
  §3–§4), missing keys, a ◆ service switched off (`service_stopped`, 0063 §4).
- **Rate.** At most 10 presses per hour per (record, action, slot), and one call in flight per (record, action,
  slot). Past either: `429 action_rate_limited` or `409 action_call_in_progress` with the running call. An
  integration key's own limits (0106) apply on top.
- **Audit** names the caller kind (person, token, integration key) on every `action.call` row (§5).

### 3. Running a press: wait a few seconds, then fall back to a job

The caller waits for the answer, bounded by `call.timeout`. The vendor is never called inside a database transaction.

1. **Transaction 1.** Lock the pressed record. Check §2, `args` and `check`. Evaluate `reuse` against the slot's
   latest answered attempt; if true, answer `200` with it (`reused: true`) and stop. Otherwise create the attempt
   record (`set`), insert a row in `rk_action_calls` (state `sending`), audit `action.call`. Commit. The attempt
   exists before anything is sent, so a crash leaves a visible, empty attempt and never an invisible call.
2. **The call.** `Runtime.Call` with a context that ends at `call.timeout`. One send, no retry inside the request.
3. **Transaction 2**, by outcome:
   - **Answer.** Write `answer` onto the target through the system path (read-only fields allowed, no rules, history
     and the record event as for a hook write). State `answered`. Reply `200`.
   - **Refused for good** (a 4xx other than 429, `connector_writes_unconfirmed`, `connector_needs_auth`,
     `service_stopped`, an answer that fails §4's checks). State `failed` with the code. Reply
     `502 action_call_failed` with a scrubbed, person-facing message. The attempt stays, empty.
   - **Slow or retryable** (timeout, network error, 429, 5xx). State `pending`. Enqueue an `action_call` job with the
     call row's id, the connector, action and input (never a rendered request, 0017 §6), the connector's retries,
     and its `idempotency` key as the unique key. Reply `202` with the call. The job writes the answer as in the
     first case, or sets `failed` when it dead-letters.
4. A timeout does not mean nothing happened at the vendor. The job resends the same input. Whether the vendor then
   returns the same page or refuses the repeat is the vendor's (Open 1). Either way the next press is a new attempt
   with its own reference, and a late payment of an old page still finds its document through its attempt (§8).

`rk_action_calls`: `id, org_id, model, record, action, slot, attempt_model, attempt_name, n` (the attempt number per
record, action and slot), `state` (`sending`, `pending`, `answered`, `failed`), `code, actor, actor_kind, job_id,
started_at, finished_at`. `record` follows a submit rename like a link. Rows older than 90 days are pruned, except the
latest per record, action and slot.

### 4. Where the answer is stored

- **On the attempt record**, one per press. The pressed document is never written by the action, so the
  immutability of a submitted document stays as 0107 left it. A draft's own fields can still be an answer target
  when there is no `attempt` (used by "Cek status" on `pay_link`).
- **Only mapped fields.** `answer` names each field. The raw vendor answer is never stored on a record. The audit
  keeps the mapped output, scrubbed and cut to 4 KB, as `connector.call` does today.
- **No secrets.** The output is scrubbed by value (0017 §6) before any field sees it.
- **Limits and checks at write time.** Each text value at most 2,000 characters, the whole answer at most 8 KB. A
  `show.url` value must be an `https://` address; anything else (`javascript:`, `http:`) fails the answer with
  `answer_bad_url`. A value that does not fit its field type fails it with `answer_type`.
- **Who sees it.** The attempt model's read grants and field visibility (0027), as for any record. The press reply and
  the call endpoint return the `show` fields only, so a cashier sees the QR without a read grant on `pay_link`.

### 5. REST and the screen contract

- `POST /api/v1/r/{model}/{name}/actions/{action}` (the existing route, `Idempotency-Key` as 0030 §7, body = `args`)
  answers a call action with `{call: {id, n, slot, state, code?}, record: <show fields>, show, reused}`: `200`
  answered or reused, `202` pending (with `Location`), `403 action_forbidden` / `ai_forbidden` / `scope_limited`,
  `409 action_not_allowed` / `action_call_in_progress`, `422 action_check` / `field_not_allowed`,
  `429 action_rate_limited`, `502 action_call_failed`. Hook actions answer as today.
- `GET …/actions/{action}/calls/{id}` and `GET …/actions/{action}/calls/latest?slot=` return the same shape. The
  screen polls the first every 2 s while a call is `pending`. A kernel with a hub may also push the attempt's record
  event; request-only kernels poll (`RealtimePoll`, 0040 §4).
- When `show.url` is set, the reply also carries `qr_image`: the kernel's QR of that address (`docprint.QR`, as open
  portal links already do), so no client draws QR codes.
- `GET /api/v1/meta` lists call actions with `docstatus`, `roles`, `confirm`, `args`, `show`, and the connector's
  label. The CEL of `if`, `check`, `set`, `key`, `with`, `reuse` and `answer` is stripped, as 0107 strips transition
  CEL.
- Audit: `action.call` (actor, actor kind, target `<model>/<name>`, data: action, slot, attempt, `connector.action`,
  n), `action.call.answered` / `.failed` / `.pending` with the code and duration. The vendor call keeps its own
  `connector.call` row. The document's timeline (0105) shows the press.

### 6. Web app: the record form

- Call actions show on drafts and submitted documents per their `docstatus`, in the `⋯` menu beside hook actions
  (today's form shows none on a submittable model). `args` open as a small form, prefilled from `default`.
- Pressing opens `confirm` when set, then a panel: "Menghubungi DOKU…" until the reply, at most `timeout` plus a
  second.
- **Answered:** the `qr_image`, the address with "Salin link" and "Buka halaman bayar", and "Berlaku sampai 10.45"
  from `until`, counting down. A `check` button runs that action on the attempt and shows its `status`.
- **Pending:** "Masih menunggu jawaban DOKU", polling; the panel can be closed and the answer shows on the attempt
  record when it comes.
- **Failed:** the message and "Coba lagi" (a new press).
- **Expired** (`until` passed): "Link ini sudah kedaluwarsa" and "Buat link baru". `reuse` is then false, so the press
  makes a new attempt.

### 7. The counter: "Bayar QRIS", whole, part or per person

QRIS at the counter is online only (0058, Not in this contract; 0063 §6). The counter's screen names the action:
`payments: {…, methods: [cash, qris, qris_online], gateway: {action: bayar_qris, paid: qris_online_unpaid}}` in
`kasir.rk` (new `gateway` key in `schema/0.5/screen.json`).

**Payment rows.** A sale's `payments` rows may mix `cash`, `qris` (the outlet's static QRIS, typed and checked by eye
as today) and `qris_online` (new, "QRIS DOKU"), next to `deposit_used` (module loyalty). Each row keeps its `party`.
An online QRIS row is one amount for one party; a sale not split has one party.

**The action.** payments_hosted `actions/bayar_qris.rk`: `model: pos_sale`, `docstatus: [0]`, `roles: [cashier,
head_office]`, `args: [{party: int, default 1}, {amount: currency}]`, `check: args.amount > 0 && args.amount <=
amount_due` (and, on a split bill, at most that party's share), `attempt: {model: pay_link, link: pos_sale, key:
string(args.party), set: {amount: args.amount, party: args.party}}`, `with.expires_in: '10'`, and `show: {url:
payment_url, until: expires_at, check: cek_status}`. So each QRIS part has its own `pay_link` with its own amount,
and one live attempt per party.

1. **Offline:** the QRIS DOKU button is disabled with "QRIS butuh internet". Nothing is queued on the device.
2. **Press.** The counter saves the sale as a server draft (as a table bill is today, `counter.js:795-818`, on a
   paired device too) with every row the cashier set (the cash part, the static QRIS part, one `qris_online` row per
   online part), then presses `bayar_qris` once per online part with that part's `party` and `amount`. A bill split
   by line (#122) is two drafts; each is paid on its own the same way.
3. **What the customer sees.** DOKU Checkout shows the QRIS on its own page. The panel therefore shows that page: in
   the panel when DOKU allows it to be framed, else in a new window the cashier turns toward the customer or puts on
   a second display (Open 2). The QR of the address is shown too, for a customer who prefers to open the page on
   their phone, but a QRIS shown on the phone that must scan it is awkward, and the panel says "Tunjukkan layar ini
   ke pembeli". A raw QRIS string the panel can draw itself needs DOKU's SNAP QRIS generate API: a later connector
   action that maps a `qr_content` output to a field named in `show.qr`. No kernel change is needed then. On a split
   bill the panel has one tab per online part, each with its own page, countdown and state.
4. **Waiting.** The counter polls the draft every 3 s while the panel is open. "Cek status" runs `cek_status` on the
   part's attempt (`doku_hosted.get_payment` with `external_id: name`), and the panel shows DOKU's word (Menunggu,
   Lunas, Kedaluwarsa). It never marks anything paid.
5. **Paid. One writer.** Only the `entry_posted` capture records online money (0063 §5). `payment_from_doku_hosted`
   resolves `external_id` to the `pay_link`, sets the attempt's `paid_amount`, `gateway_ref` and `paid_at`, follows
   its `pos_sale` link, and on a draft appends `{pay_link, party, amount, gateway_ref}` to the sale's read-only
   `qris_captures` (once per `gateway_ref`). The sale computes, per party, the online rows owed against the captures
   received: `qris_online_unpaid` = Σ max(0, online rows of k − captures of k) and `qris_online_over` = Σ max(0,
   captures of k − online rows of k). Captures of one party never pay another party's part.
6. **When the sale is paid.** `qris_online_unpaid == 0` and the other rows already cover the rest (`change_amount >=
   0`, each party its share on an equal split, as today's rules say). The sale then completes by itself (§9). A rule
   refuses any submit while `qris_online_unpaid > 0`, so no client can finish an unpaid online QRIS.
7. **DOKU says paid, no capture yet.** After 60 s of "Lunas" from Cek status with no capture, the panel says "DOKU
   mencatat lunas, kabar resminya belum sampai". The cashier may wait, or change that part to static QRIS (`qris`,
   with a reference) and finish. The late capture is then an over-capture (point 9).
8. **One part expires.** Only that part: its tab shows "QRIS kedaluwarsa" with "Buat QRIS baru" (a new attempt for the
   same party, a new reference) or "Ganti ke tunai" (the row becomes cash). The other parts' pages and captures are
   untouched. Switching a part with a live page asks first: "QRIS bagian ini masih berlaku sampai 10.45. Kalau
   pembeli tetap membayar, uangnya masuk DOKU dan pemilik diberi tahu untuk mengembalikan."
9. **A late capture after cash took over.** The capture still finds its sale through its `pay_link`.
   - Sale still a draft: the capture is appended; it raises `qris_online_over` for its party and pays nobody else's
     part. The sale completes when the rest is paid. The owner is told to refund the over amount.
   - Sale already submitted or cancelled: it cannot be written. The capture is in the ledger only, and the owner is
     told to refund it.
   - Either way the money waits at DOKU as owed to the customer (§10), and the refund is a person's document (§2).
10. **Losing the connection mid-wait:** the panel says "Menunggu koneksi". The captures reach the kernel anyway, and
    the sale completes without the counter (§9).

### 8. The reference sent to the gateway

`external_id` is the **attempt record's name** (`LB-2026-00012`), for invoices and receipts alike. It is unique per
attempt, so a new page never repeats an earlier reference; it never changes (a draft's `DRAFT-…` name does); and
`get_payment` on it asks about exactly one page. Capture flows look up `pay_link` by name first and fall back to a
document name, so links made before this contract still resolve. The customer sees `LB-…` on DOKU's page; the
invoice or receipt number can go in DOKU's order description later.

### 9. A paid sale completes by itself: the flow `submit` step

A flow gains one step, `submit: <var>` (a variable holding a record found earlier), allowed only on a model that
declares it:

```yaml
# rangka-apps modules/pos/models/pos_sale.rk
flow_submit:
  if: "qris_online_amount > 0 && qris_online_unpaid == 0 && change_amount >= 0 && !merged"
```

- **In the flow's transaction** the step only checks the model declares `flow_submit` (else the flow fails with
  `flow_submit_undeclared`) and enqueues a `flow_submit` job, unique key `submit:<org>:<model>:<name>`, after
  commit. A second capture's step finds the job queued or done and adds nothing. A record already submitted makes
  the step a no-op.
- **The job** locks the record and stops quietly if it is no longer a draft (the counter or a person finished it)
  or `flow_submit.if` is false on the locked record (amounts no longer match: a row changed, a capture is missing).
  Otherwise it runs the real submit: rules, numbering, stock, `on_submit` hooks, the `.submitted` event and the
  flows on it (`pos_sale_on_submit` grows the shift's totals), exactly as a person's submit. It is a fresh
  transaction, so 0107 §5's no-chain rule does not hide the event, and a refused submit never rolls back the
  capture's ledger row.
- **As whom.** The person whose call action produced the latest answered attempt on that record (the cashier who
  pressed Bayar QRIS), with that person's current roles and grants; for an integration key, the key's member. With
  no such call the job fails `flow_submit_actor`. A refused submit (a rule such as `shift_open` or `paid_today`, a
  lost grant) dead-letters the job, audits `flow_submit.failed` with the reason, and tells the cashier and the
  owner. The draft stays paid, and the counter shows "Sudah dibayar · Selesaikan" for a person to finish it.
- **Idempotent.** The job's unique key, the docstatus check under the lock, and the counter's own submit all meet at
  the same lock: exactly one submit wins; the counter's later attempt gets `409` for a submitted draft and shows the
  receipt.
- **The counter**, if still open, only watches: it sees the draft turn submitted, shows "Pembayaran diterima" and
  prints. It does not submit an online-QRIS sale itself unless the job failed.
- **Paired devices (0058).** Online QRIS uses only the server-draft path. A device's own sales (`screen.write`
  events) never carry `qris_online` rows; the kernel refuses such an event (`qris_online_offline`), so the device's
  totals stay binding for what it sold offline (0058 §10) and never meet a capture. A server draft finished by the
  job gets its number from the kernel's submit like any server draft. A device that comes back online and finds the
  draft submitted shows it as done; it never queues an offline submit of a server draft.
- **Shift close.** The close refuses while a draft of the shift has `qris_online` rows (paid, waiting or expired); the
  cashier finishes or removes them first. A capture for a removed draft is over-capture (§7.9).

### 10. Accounting of online QRIS (owner decision)

Online QRIS through DOKU is **not cash in the bank**: it is money held at DOKU until DOKU settles it. A new clearing
account **1-1250 Saldo DOKU (belum cair)** sits between 1-1200 Bank and 1-1300 Piutang usaha (the code is free in
`gl_entry.account` on rangka-apps `main`), and a second one, **2-1450 Dana DOKU belum dicocokkan**, clears a capture
until the document that takes it posts. Fees go on the existing **6-1200 Biaya admin pembayaran**, not on a new
6-1250 expense. 1-1250 is driven by the `payments` ledger: every `doku_hosted` ledger row of kind capture, refund or
fee is booked in the same transaction (capture Dr 1-1250 / Cr 2-1450; refund the reverse; fee Dr 6-1200 / Cr 1-1250),
dated by the WIB date of `occurred_at`, or the day after the lock when the period is closed. A `doku_hosted`
receive payment debits 2-1450 instead of Bank. Fees arrive as estimates from Zafdoz's rates (`fee` entries, connector
README); the owner confirms each payout with a "Pencairan DOKU" document (`gateway_payout`): expected is the ledger
sum for the period, received is typed by the owner, and submit books Dr 1-1200 received / Cr 1-1250 expected with the
difference on 6-1200. Overlapping periods are refused on save and on submit. Chargeback, adjustment and payout
ledger kinds post nothing to the GL yet. This applies to money through Rangka Cloud (`gateway:
doku_hosted`); DOKU with the business's own keys keeps posting to 1-1200 Bank as today, since its fees and payouts do
not reach the kernel.

| Movement | Debit | Credit | Posted by |
| --- | --- | --- | --- |
| Cashier sale, online QRIS part | 1-1250 | 1-1150 (the sale posted it there) | the shift close (or the late-sale lines after close) |
| Invoice payment from a capture | 1-1250 | 1-1300 Piutang usaha | the payment's posting, `gateway: doku_hosted` |
| Capture no sale or invoice takes (over-capture, unknown, cancelled document) | 1-1250 | 2-1900 Utang lain-lain (owed to the customer) | the `gateway_entry` posting |
| Fee (estimated from Zafdoz's rates) | 6-1200 | 1-1250 | the `gateway_entry` posting |
| Payout (DOKU settles to the bank) | 1-1200 Bank (received; difference on 6-1200) | 1-1250 (expected) | the owner's "Pencairan DOKU" submit |
| Payout returned | 1-1250 | 1-1200 Bank | the `gateway_entry` posting |
| Refund | the refund document's side (4-1200 Retur penjualan, or 2-1900 for an over-capture) | 1-1250 | the refund document |
| Chargeback | 2-1900 Utang lain-lain until the owner decides | 1-1250 | the `gateway_entry` posting |
| Adjustment | 6-1200 or 4-9100 by sign | 1-1250 | the `gateway_entry` posting |

- A capture that a sale or payment takes posts nothing from its `gateway_entry` row: the sale or payment posts it,
  so it is never counted twice. The 1-1250 balance then equals the ledger's unsettled balance (0063 §5) at the same
  cut-off, which the daily reconciliation can compare.
- **Shift close.** Static QRIS stays on 1-1200 Bank as today. Online QRIS moves from 1-1150 to 1-1250 on its own line,
  and the close shows it on its own row ("QRIS DOKU, belum cair"), apart from "QRIS" and cash. The cashier's blind
  count is unchanged: neither QRIS is in the drawer.

## Validation

Both validators report the same codes (`make compare-python` identical).

| Code | When |
| --- | --- |
| `action_body` | an action has both `hook` and `call`, or neither |
| `action_call_target` | `call.action` is not an action of a known connector or a declared port |
| `action_money_out` | `call.action` is an action marked `money_out: true` |
| `action_docstatus` | a call action on a submittable model without `docstatus`, or with 2 in it |
| `action_roles` | a call action without `roles` |
| `action_confirm` | a write call of a money-touching connector without `confirm` |
| `action_args` | an `args` entry without `name` or with an unknown `type`; a CEL reference to an undeclared `args.<name>` |
| `action_attempt` | `attempt.model` unknown, submittable or a child; `attempt.link` not a link from it to the pressed model |
| `action_answer_field` | an `answer` or `show` key is not a field of the target, or a `show.url` / `show.qr` field is not text |
| `action_answer_writable` | an `answer` field is not `read_only` |
| `action_self_answer` | no `attempt` and the pressed model is submittable with `1` in `docstatus` |
| `action_call_option` | `queue:` on a call action, or an approval policy `on:` a call action |
| `action_model_foreign` | `actions/*.rk` names a model of a module the file's module neither requires nor lists as optional |
| `flow_submit_undeclared` | a flow's `submit:` step on a model without `flow_submit` (where the validator can tell the model) |
| `flow_submit_model` | `flow_submit` on a model that is not submittable, or that has a `workflow:` (it moves by transitions) |
| `schema` | `timeout` outside 2s–15s |

Until a rangka-os release carries this, rangka-apps keeps the record-as-button workaround (0000 §4); action files and
`flow_submit` are not loaded by released kernels.

## Approaches considered

- **Call actions with an attempt record, wait then fall back (chosen).** One generic kernel piece; modules declare
  buttons; the vendor call is outside any transaction; the answer has a home that needs no exception to
  immutability.
- **Let an action run a flow, and make a flow's `call` return its answer.** Flows run in one transaction; waiting on
  a vendor inside it holds row locks for the vendor's latency, and every existing flow's `call` semantics would
  change. Rejected.
- **A Go hook per vendor** (`payments.create_link`). Kernel code per connector, which modules cannot ship. Rejected.
- **Keep the record-as-button** (`pay_link.created` → queued call). The answer never comes back (gap 2). Rejected.
- **Always a job, and the screen polls.** On request-only kernels a job runs at the next tick, about a minute (0040
  §3); a cashier and a customer cannot stand there that long. Kept only as the fallback.
- **Always synchronous, no fallback.** A slow vendor leaves the press with nothing, though the page may exist.
  Rejected.
- **"Call result" fields on the document, writable after submit.** Widens 0107 §4's narrow exception to every
  submittable model, keeps one value where there are several attempts, and the invoice belongs to another module
  than the one making the button. Rejected.
- **Completing a paid sale: a `pos` hook** (`pos.complete_paid`). Kernel Go code for one module, and every other
  paid-online document (a web order, a booking deposit) would need its own. Rejected for the declared
  `flow_submit` plus a flow step, which any module can use under the same guards.
- **Completing a paid sale: a workflow with an `auto` transition** (0107 §5). Every plain submit of `pos_sale`
  would become `409 transition_required`, and the counter, devices and table bills would all change. Rejected.
- **Completing a paid sale: the counter submits.** Leaves the sale open when the tab is closed or the connection
  drops. Kept only as the fallback when the job fails.
- **One `qris_paid` total for the sale.** A late capture for a part that switched to cash would pay another party's
  part. Rejected for captures counted per party.

## Changes per repo

**rangka-os**
- `schema/0.5/model.json`: action `oneOf` `hook` / `call`, with `docstatus`, `roles`, `confirm`, `args`, `check`,
  `attempt` (with `key`), `call`, `answer`, `show`; model key `flow_submit`. New `schema/0.5/action.json` for
  `actions/*.rk` (the same item plus `model`). `flow.json`: the `submit` step. `screen.json`: counter
  `payments.gateway {action, paid}`. `connector.json`: an output entry may be `{from, datetime, zone}`; an action
  may carry `money_out: true`.
- Validators (Go and `tools/rangka_validate.py`): the codes above; testdata in `make compare-python`.
- `meta`: `Action.Call`, `Model.FlowSubmit`; the registry loads `actions/` and attaches them to their model.
- Engine: the press of §3, `rk_action_calls` (migration; rename follows), the `action_call` job, the rate limits; the
  flow `submit` step and the `flow_submit` job (§9).
- Connector runtime: `mapOutput` turns `{from: response.payment.expired_date, datetime: 'YYYYMMDDHHmmss', zone:
  Asia/Jakarta}` into an RFC 3339 time. DOKU's `expired_date` is `20261208103000`; a datetime field cannot take it
  as is.
- REST: the reply shape and the two `calls` routes; `meta` lists call actions with CEL stripped.
- `web/app`: `form.js` call actions on submittable models, `args` and the panel of §6; `counter.js` "QRIS DOKU" rows,
  the per-part panel and watching the draft (§7, §9); `api.js` the new reply and polling.
- `website/reference/contracts.md`: this contract's row.

**rangka-apps**
- `payments`: `pay_link` gains `pos_sale` (optional link, with `optional: {pos}`) and `party`; `sales_invoice` is no
  longer required (a rule wants exactly one); `paid_amount`, `gateway_ref`, `paid_at`, `gateway_status`,
  `checked_at`, all read-only; `create` and `write` leave the people's grants. `payment.gateway` and
  `gateway_entry.gateway` gain `doku_hosted`. Flow `pay_link_doku` goes; `actions/buat_link_bayar_doku.rk` takes its
  place for the business's own keys (`if: "!app_installed('payments_hosted')"`). `payment_from_doku` resolves
  `pay_link` first.
- `payments_hosted`: `actions/buat_link_bayar.rk`, `actions/bayar_qris.rk` (model `pos_sale`), `actions/cek_status.rk`
  (model `pay_link`, `get_payment`, answer `gateway_status` and `checked_at`). Flow `pay_link_doku_hosted` goes.
  `payment_from_doku_hosted` resolves `external_id` to the `pay_link`, then to the invoice (payment as now, gateway
  `doku_hosted`) or the receipt (§7.5, then `submit: sale`); over-captures and captures for a submitted or cancelled
  receipt stay ledger only, owner told; `gateway_entry` rows a document does not take are marked so their posting
  credits 2-1900.
- `pos`: `pos_payment.method` option `qris_online` ("QRIS DOKU"); `pos_sale` gains `qris_captures` (json,
  read-only), the computes `qris_online_amount`, `qris_online_unpaid`, `qris_online_over`, the submit rule of
  §7.6, `flow_submit` (§9), and the rule refusing `qris_online` on device events; `qris_amount` stays the static
  QRIS, `cash_amount` and `change_amount` count online rows as paid; `pos_shift` and `pos_shift_close` gain
  `qris_online_total`; the shift close refuses while a draft of the shift has `qris_online` rows; `kasir.rk`
  `payments.methods` and `payments.gateway`.
- `accounting` (`scripts/gen_accounting_flows.py`, then the generated flows and `gl_entry.account`): accounts
  `11250` 1-1250 Saldo DOKU (belum cair) and `21450` 2-1450 Dana DOKU belum dicocokkan (fees use `61200`); `gl_pos_shift_close_post` and the
  late-sale lines of `gl_pos_sale_post` move online QRIS from 1-1150 to 1-1250; `gl_payment_post` debits 1-1250 for
  `gateway: doku_hosted`; a new `gl_gateway_entry_post` for fee, payout, payout returned, chargeback, adjustment and
  captures no document takes (§10); the refund document's posting credits 1-1250. Reports that list bank and cash
  (cash flow, balance sheet) show 1-1250 under current assets.

**rangka-connectors**
- `doku_hosted` and `doku`: `expires_at` in the `{from, datetime, zone}` form; README: `external_id` is the attempt's
  name. Any refund or payout action carries `money_out: true` when it is added. Later: a SNAP `create_qris` action
  with a `qr_content` output.

## Order of work

1. This contract; `model.json`, `action.json`, `flow.json`, `screen.json`, `connector.json`; both validators with the
   codes.
2. Kernel: call actions, `rk_action_calls`, the `action_call` job, REST, rate limits, output datetimes; the `submit`
   flow step and the `flow_submit` job. Tests per code and per outcome against a local mock vendor (answer, 4xx,
   timeout then job, timeout then dead-letter, reuse, slots, concurrent presses, rename; flow submit: amounts match,
   no longer a draft, a rule refuses, two captures, counter and job racing).
3. rangka-os release tag.
4. rangka-connectors: output datetimes and `money_out` on `doku_hosted` and `doku`.
5. `web/app` form panel. Playwright at 400 and 1280 against the `doku_hosted` mock.
6. rangka-apps `payments`, `payments_hosted` and `accounting` on the pinned tag: `pay_link`, the action files, the
   capture flows, the accounts and postings. `tests/day_one_doku_hosted.py` gains a press, a reuse, an expiry, a late
   capture, and the 1-1250 balance against the ledger.
7. `pos` changes and the counter: e2e for whole QRIS, QRIS plus cash, a split bill with two online parts, one part
   expired then cash then a late capture, completion with the tab closed, offline refusal, shift close.

## Calls made while writing (check these)

- Wait for `call.timeout` (default 8 s), then a job. Not job-only, not wait-only.
- The answer goes to a new attempt record per press; the document is never written by the action.
- The gateway reference is the attempt's name, not the document's.
- One attempt slot per party; captures count per party.
- The paid sale is submitted by a queued job, as the cashier who pressed, under `flow_submit.if`; the counter only
  watches.
- Integration keys and record-scoped tokens may create pay links; the boundary is `money_out`.
- Online QRIS through Rangka Cloud posts to 1-1250; DOKU with the business's own keys stays on 1-1200.
- No approvals and no `queue:` on call actions.
- Modules add buttons to other modules' models through `actions/*.rk`.

## Open

1. **DOKU and a repeated `invoice_number`.** Does Checkout return the same page or refuse the second request? This
   decides whether the fallback job can recover a timed-out page or only fail cleanly.
2. **Framing DOKU Checkout.** Whether its page may be shown inside the panel (frame headers), or must open in a
   window.
3. **SNAP QRIS per brand.** Whether a brand's keys cover the QRIS MPM generate API (extends 0063 Open 2), so the
   counter can draw the QRIS itself.
4. **DOKU's `expired_date` zone.** Assumed Asia/Jakarta; to confirm in the sandbox.
5. **Capture latency on request-only kernels.** The capture's flow and the submit job run at the next tick (0040 §3;
   the tick drains jobs queued during it, so both run in one tick). Whether Rangka Cloud should tick a tenant when it
   forwards `entry_posted`, so the customer is not kept waiting up to a minute. rangka-cloud.

## Not in this contract

- Flows that wait for a call's answer, and hooks started by a call.
- Cancelling a DOKU page (no such action), refunds (0063 §5), payouts.
- Sending the link by WhatsApp or email from the panel.
- A customer paying from the portal (rangka-os#264).
- QRIS or card offline, and card terminals (0058, 0063 §6).
- A flow `submit` step on models other than those that declare `flow_submit`, and flow cancel or amend.
