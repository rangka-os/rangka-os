# 0110 Action calls: a button that asks a connector and writes the answer back

Status: proposed (9 Dec 2026) · Owner of the change: rangka-os (schema, both validators, engine, connector runtime,
REST, `web/app` form and counter) · Affects: rangka-apps (`payments`, `payments_hosted`, `pos`), rangka-connectors
(`doku_hosted`, `doku`: output dates only) · Builds on: 0002 §A (connector runtime), 0017 §6 (queue, scrubbing), 0020
§4 (assistant tokens), 0030 §7 (Idempotency-Key), 0033 §4 (money-touching connectors), 0040 §3 (tick), 0058 (offline
counter), 0063 §5–§6 (payments from Rangka Cloud), 0107 §4 (submitted documents)

## Context

Two things a business asks for and cannot have today:

- **"Buat link bayar" on a sales invoice.** Staff press a button on a submitted invoice and see the DOKU payment page
  address to send the customer.
- **"Bayar QRIS" at the counter.** The cashier presses a button, the customer sees the QRIS to scan, and the sale
  turns paid when the money arrives. Today the cashier types a QRIS amount and checks the outlet's phone for the
  notification (`web/app/counter.js:1230-1234`); nothing confirms it.

Both need the same kernel piece: a person presses a button on a record, the kernel asks a connector, and the answer
lands on a record the person can see. The `feat/doku-hosted` branches already have the connector
(`doku_hosted.create_payment` answers `payment_url` and `expires_at`; `get_payment` answers `status`) and a `pay_link`
model. They work around three gaps. Each was checked on `main` (db90ca12):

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

Two more facts shape the design:

- The web form offers model actions only on models that are not submittable: the action menu is built in the final
  `else` branch, after the `sub` branch that handles drafts and submitted documents (`web/app/form.js:854-875`).
- The connector runtime already makes one synchronous call inside a request: a webhook's `confirm:` sends a GET and
  waits for it (`kernel/internal/connectors/confirm.go:65`). `Runtime.Call` scrubs secrets from the mapped output
  before returning it (`kernel/internal/connectors/call.go:143`). Its HTTP client gives up after 30 s (`call.go:66`).
- A draft's name is `DRAFT-` plus a random part (`lifecycle.go:547`) and changes at submit, so it cannot be the
  reference a gateway sends back.

## Decision

A model action may run a **connector call** instead of a hook. The kernel creates an **attempt record** first, sends
the call while the person waits a few seconds, and writes the mapped answer onto the attempt record. If the vendor is
slow, the same call finishes as a job and the screen polls. Nothing about flows changes.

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
confirm: {id: 'Minta halaman bayar QRIS DOKU untuk sisa tagihan faktur ini?'}
attempt:                              # one record per press, made before the call
  model: pay_link
  link: sales_invoice                 # the attempt's link field to the pressed record
  set: {amount: outstanding, connector: "'doku_hosted'"}
  reuse: "attempt.amount == outstanding && attempt.expires_at > now()"
call:
  action: doku_hosted.create_payment  # connector.action, or a port (0002 §B)
  with: {external_id: attempt.name, amount: attempt.amount, method: "'QRIS'"}
  timeout: 8s
answer:                               # attempt field ← CEL over the call's mapped output
  payment_url: output.payment_url
  expires_at: output.expires_at
show: {url: payment_url, until: expires_at}
```

| Key | Meaning |
| --- | --- |
| `docstatus` | Required on a submittable model: the docstatus values the button shows on (`[0]`, `[1]` or both). Never 2. |
| `if` | As today: CEL over the pressed record. |
| `roles` | Required, non-empty. Who may press (§2). |
| `confirm` | Optional label shown in a confirm dialog before the press. Required when the call is a write (not GET) of a money-touching connector (0033 §4). |
| `attempt` | Optional. `model`: a model that is not submittable and not a child. `link`: its link field to the pressed model. `set`: CEL values for the new record (pressed record's fields bare, as in rules). `reuse`: CEL with `attempt` = the latest answered attempt of this action on this record; when true, the press returns that attempt and sends nothing. Without `attempt`, the answer goes onto the pressed record itself, which must then be a draft or a model that is not submittable. |
| `call.action` | A connector action or a port. `call.with`: CEL per input; the pressed record's fields bare, `attempt` (the new record, its name assigned), `user`, `org`. |
| `call.timeout` | How long the person waits. Default `8s`, from `2s` to `15s`. |
| `answer` | Map from a field of the answer's target (the attempt, else the pressed record) to CEL over `output` (the call's mapped, scrubbed output) and `now()`. Every target field must be `read_only`. |
| `show` | What the screen presents: `url` (an https address), `qr` (a raw QR payload such as a QRIS string), `until` (a datetime), `status` (text), `check` (the name of a call action on the attempt model, shown as a button in the panel). Each names a field of the target. |

`queue:` and `approvals: [{on: <action>}]` do not apply to call actions (validator). A business that wants a second
person in the loop puts the approval on the document's submit.

### 2. Who may press

- The person needs one of `roles`, the read grant on the pressed record with its row scope (0010), and nothing on the
  attempt model. The kernel writes the attempt record for the action, as it does for a hook. People get no
  `create` on an attempt model, so an attempt cannot be made or edited by hand.
- `docstatus` and `if` are checked on the locked record. A failure is the existing `409 action_not_allowed`.
- An `ai: true` token is already refused every non-GET REST call (`kernel/internal/api/server.go:231-233`, 0020 §4).
  Call actions get no MCP tool.
- When the call is a write action of a money-touching connector (0033 §4; `doku_hosted` has `money: true`), only a
  person's session may press: an API token or integration key (0106) gets `403 action_person_only`. A GET call
  (`get_payment`) is open to any caller with the roles except `ai: true`.
- The connector's own gates still run at send time: a company connector untested or with writes unconfirmed (0033
  §3–§4), missing keys, a ◆ service switched off (`service_stopped`, 0063 §4).
- **Rate.** At most 10 presses per hour per (record, action), and one call in flight per (record, action). Past
  either: `429 action_rate_limited` or `409 action_call_in_progress` with the running call.

### 3. Running a press: wait a few seconds, then fall back to a job

The person waits for the answer, bounded by `call.timeout`. The vendor is never called inside a database transaction.

1. **Transaction 1.** Lock the pressed record. Check §2. Evaluate `reuse` against the latest answered attempt; if
   true, answer `200` with it (`reused: true`) and stop. Otherwise create the attempt record (`set`), insert a row in
   `rk_action_calls` (state `sending`), audit `action.call`. Commit. The attempt exists before anything is sent, so a
   crash leaves a visible, empty attempt and never an invisible call.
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
   with its own reference, and a late payment of an old page still finds its document through its attempt (§7).

`rk_action_calls`: `id, org_id, model, record, action, attempt_model, attempt_name, n` (the attempt number per record
and action), `state` (`sending`, `pending`, `answered`, `failed`), `code, actor, job_id, started_at, finished_at`.
`record` follows a submit rename like a link. Rows older than 90 days are pruned, except the latest per record and
action.

### 4. Where the answer is stored

- **On the attempt record**, one per press. The pressed document is never written, so the immutability of a
  submitted document stays as 0107 left it. A draft's own fields can still be an answer target when there is no
  `attempt` (used by "Cek status" on `pay_link`, §6).
- **Only mapped fields.** `answer` names each field. The raw vendor answer is never stored on a record. The audit
  keeps the mapped output, scrubbed and cut to 4 KB, as `connector.call` does today.
- **No secrets.** The output is scrubbed by value (0017 §6) before any field sees it. A target field may not be a
  field the module marks `hidden` for everyone, so nothing can be parked out of sight.
- **Limits and checks at write time.** Each text value at most 2,000 characters, the whole answer at most 8 KB. A
  `show.url` value must be an `https://` address; anything else (`javascript:`, `http:`) fails the answer with
  `answer_bad_url`. A value that does not fit its field type fails it with `answer_type`.
- **Who sees it.** The attempt model's read grants and field visibility (0027), as for any record. The press reply and
  the call endpoint return the `show` fields only, so a cashier sees the QR without a read grant on `pay_link`.

### 5. REST and the screen contract

- `POST /api/v1/r/{model}/{name}/actions/{action}` (the existing route, `Idempotency-Key` as 0030 §7) answers a call
  action with `{call: {id, n, state, code?}, record: <show fields>, show, reused}`: `200` answered or reused, `202`
  pending (with `Location`), `403 action_forbidden` / `action_person_only` / `ai_forbidden`, `409 action_not_allowed`
  / `action_call_in_progress`, `429 action_rate_limited`, `502 action_call_failed`. Hook actions answer as today.
- `GET …/actions/{action}/calls/{id}` and `GET …/actions/{action}/calls/latest` return the same shape. The screen
  polls the first every 2 s while a call is `pending`. A kernel with a hub may also push the attempt's record event;
  request-only kernels poll (`RealtimePoll`, 0040 §4).
- When `show.url` is set, the reply also carries `qr_image`: the kernel's QR of that address (`docprint.QR`, as open
  portal links already do), so no client draws QR codes.
- `GET /api/v1/meta` lists call actions with `docstatus`, `roles`, `confirm`, `show`, and the connector's label. The
  CEL of `if`, `set`, `with`, `reuse` and `answer` is stripped, as 0107 strips transition CEL.
- Audit: `action.call` (actor the person, target `<model>/<name>`, data: action, attempt, `connector.action`, n),
  `action.call.answered` / `.failed` / `.pending` with the code and duration. The vendor call keeps its own
  `connector.call` row. The document's timeline (0105) shows the press.

### 6. Web app: the record form

- Call actions show on drafts and submitted documents per their `docstatus`, in the `⋯` menu beside hook actions
  (today's form shows none on a submittable model).
- Pressing opens `confirm` when set, then a panel: "Menghubungi DOKU…" until the reply, at most `timeout` plus a
  second.
- **Answered:** the `qr_image`, the address with "Salin link" and "Buka halaman bayar", and "Berlaku sampai 10.45"
  from `until`, counting down. A `check` button runs that action on the attempt and shows its `status`.
- **Pending:** "Masih menunggu jawaban DOKU", polling; the panel can be closed and the answer shows on the attempt
  record when it comes.
- **Failed:** the message and "Coba lagi" (a new press).
- **Expired** (`until` passed): "Link ini sudah kedaluwarsa" and "Buat link baru". `reuse` is then false, so the press
  makes a new attempt.

### 7. The counter: "Bayar QRIS"

QRIS at the counter is online only (0058, Not in this contract; 0063 §6). The counter's screen names the action:
`payments: {…, gateway: {action: bayar_qris, paid: qris_paid}}` in `kasir.rk` (new `gateway` key in
`schema/0.5/screen.json`).

1. **Offline:** the button is disabled with "QRIS butuh internet". Nothing is queued on the device.
2. **Press.** The counter saves the sale as a server draft (as a table bill is today, `counter.js:795-818`, on a
   paired device too) with one payment row `{method: qris_online, amount: amount_due}`, then presses `bayar_qris`
   with a fresh `Idempotency-Key`. The action (payments_hosted `actions/bayar_qris.rk`) is the invoice one with
   `model: pos_sale`, `docstatus: [0]`, `roles: [cashier, head_office]`, `attempt.link: pos_sale`, `set: {amount:
   amount_due}`, `with.expires_in: '10'`, and `show: {url: payment_url, until: expires_at, check: cek_status}`.
3. **What the customer sees.** DOKU Checkout shows the QRIS on its own page. The panel therefore shows that page: in
   the panel when DOKU allows it to be framed, else in a new window the cashier turns toward the customer or puts on
   a second display (Open 2). The QR of the address is shown too, for a customer who prefers to open the page on
   their phone, but a QRIS shown on the phone that must scan it is awkward, and the panel says "Tunjukkan layar ini
   ke pembeli". A raw QRIS string the panel can draw itself needs DOKU's SNAP QRIS generate API: a later connector
   action that maps a `qr_content` output to a field named in `show.qr`. No kernel change is needed then.
4. **Waiting.** The counter polls the draft every 3 s while the panel is open. "Cek status" runs `cek_status` on the
   attempt (`doku_hosted.get_payment` with `external_id: name`), and the panel shows DOKU's word (Menunggu, Lunas,
   Kedaluwarsa). It never completes the sale.
5. **Paid. One writer.** Only the `entry_posted` capture marks the sale paid (0063 §5). `payment_from_doku_hosted`
   resolves `external_id` to the `pay_link`, follows its `pos_sale` link, and on a draft adds the amount to the
   sale's read-only `qris_paid` and sets `qris_ref` (and the attempt's `paid_amount`, `gateway_ref`, `paid_at`). The
   counter sees `qris_paid` cover the `qris_online` rows and submits the draft at once, as `billPay` does, then
   prints. A rule on `pos_sale` refuses submitting while `qris_online` rows exceed `qris_paid`, so no client can
   finish an unpaid online QRIS.
6. **DOKU says paid, no capture yet.** After 60 s of "Lunas" from Cek status with no capture, the panel says "DOKU
   mencatat lunas, kabar resminya belum sampai". The cashier may wait, or finish the sale as manual QRIS (today's
   `qris` row with a reference). The late capture then finds a submitted sale: ledger row, owner told, as the branch
   already does for receipts.
7. **Expiry.** At `until`, "QRIS kedaluwarsa · Buat QRIS baru": a new press, a new attempt, a new reference. A page
   paid after its sale moved on (paid in cash, voided) lands in the ledger and the owner is told to refund.
8. **Switching to cash** while an attempt is live asks first: "QRIS masih berlaku sampai 10.45. Kalau pembeli tetap
   membayar, uangnya masuk DOKU dan pemilik diberi tahu untuk mengembalikan."
9. **Losing the connection mid-wait:** the panel says "Menunggu koneksi". The capture reaches the kernel anyway; the
   draft shows paid when the counter is back.

### 8. The reference sent to the gateway

`external_id` is the **attempt record's name** (`LB-2026-00012`), for invoices and receipts alike. It is unique per
attempt, so a new page never repeats an earlier reference; it never changes (a draft's `DRAFT-…` name does); and
`get_payment` on it asks about exactly one page. Capture flows look up `pay_link` by name first and fall back to a
document name, so links made before this contract still resolve. The customer sees `LB-…` on DOKU's page; the
invoice number can go in DOKU's order description later.

## Validation

Both validators report the same codes (`make compare-python` identical).

| Code | When |
| --- | --- |
| `action_body` | an action has both `hook` and `call`, or neither |
| `action_call_target` | `call.action` is not an action of a known connector or a declared port |
| `action_docstatus` | a call action on a submittable model without `docstatus`, or with 2 in it |
| `action_roles` | a call action without `roles` |
| `action_confirm` | a write call of a money-touching connector without `confirm` |
| `action_attempt` | `attempt.model` unknown, submittable or a child; `attempt.link` not a link from it to the pressed model |
| `action_answer_field` | an `answer` or `show` key is not a field of the target, or a `show.url` / `show.qr` field is not text |
| `action_answer_writable` | an `answer` field is not `read_only` |
| `action_self_answer` | no `attempt` and the pressed model is submittable with `1` in `docstatus` |
| `action_call_option` | `queue:` on a call action, or an approval policy `on:` a call action |
| `action_model_foreign` | `actions/*.rk` names a model of a module the file's module neither requires nor lists as optional |
| `schema` | `timeout` outside 2s–15s |

Until a rangka-os release carries this, rangka-apps keeps the record-as-button workaround (0000 §4); action files are
not loaded by released kernels.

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
- **Only the kernel table holds the answer.** Flows, prints and lists could not read it. The kernel keeps its
  bookkeeping there; the answer goes to a record.

## Changes per repo

**rangka-os**
- `schema/0.5/model.json`: action `oneOf` `hook` / `call`, with `docstatus`, `roles`, `confirm`, `attempt`, `call`,
  `answer`, `show`. New `schema/0.5/action.json` for `actions/*.rk` (the same item plus `model`). `screen.json`:
  counter `payments.gateway {action, paid}`. `connector.json`: an output entry may be `{from, datetime, zone}` (below).
- Validators (Go and `tools/rangka_validate.py`): the codes above; testdata in `make compare-python`.
- `meta`: `Action.Call`; the registry loads `actions/` and attaches them to their model.
- Engine: the press of §3, `rk_action_calls` (migration; rename follows), the `action_call` job handler, the rate
  limits, `action_person_only`.
- Connector runtime: `mapOutput` turns `{from: response.payment.expired_date, datetime: 'YYYYMMDDHHmmss', zone:
  Asia/Jakarta}` into an RFC 3339 time. DOKU's `expired_date` is `20261208103000`; a datetime field cannot take it
  as is.
- REST: the reply shape and the two `calls` routes; `meta` lists call actions with CEL stripped.
- `web/app`: `form.js` call actions on submittable models and the panel of §6; `counter.js` "Bayar QRIS" (§7);
  `api.js` the new reply and polling.
- `website/reference/contracts.md`: this contract's row.

**rangka-apps**
- `payments`: `pay_link` gains `pos_sale` (optional link, with `optional: {pos}`), `sales_invoice` no longer required
  (a rule wants exactly one), `paid_amount`, `gateway_ref`, `paid_at`, `gateway_status`, `checked_at`, all read-only;
  `create` and `write` leave the people's grants. Flow `pay_link_doku` goes; `actions/buat_link_bayar_doku.rk` takes
  its place for the business's own keys (`if: "!app_installed('payments_hosted')"`). `payment_from_doku` resolves
  `pay_link` first.
- `payments_hosted`: `actions/buat_link_bayar.rk`, `actions/bayar_qris.rk` (model `pos_sale`), `actions/cek_status.rk`
  (model `pay_link`, `get_payment`, answer `gateway_status` and `checked_at`). Flow `pay_link_doku_hosted` goes.
  `payment_from_doku_hosted` resolves `external_id` to the `pay_link`, then to the invoice (payment as now) or the
  receipt (§7.5); a receipt already submitted or cancelled stays ledger only, owner told.
- `pos`: `pos_payment.method` option `qris_online` (label "QRIS DOKU"); `pos_sale` gains `qris_paid` and `qris_ref`
  (read-only) and the rule of §7.5; `qris_amount` counts `qris_online`; the shift close refuses while a draft of the
  shift has `qris_paid > 0`; the journal side of `qris_online` (Open 4); `kasir.rk` `payments.gateway`.

**rangka-connectors**
- `doku_hosted` and `doku`: `expires_at` in the `{from, datetime, zone}` form; README: `external_id` is the attempt's
  name. Later: a SNAP `create_qris` action with a `qr_content` output.

## Order of work

1. This contract; `model.json`, `action.json`, `screen.json`, `connector.json`; both validators with the codes.
2. Kernel: call actions, `rk_action_calls`, the `action_call` job, REST, rate limits, output datetimes. Tests per code
   and per outcome against a local mock vendor (answer, 4xx, timeout then job, timeout then dead-letter, reuse,
   concurrent presses, rename).
3. rangka-os release tag.
4. rangka-connectors: output datetimes on `doku_hosted` and `doku`.
5. `web/app` form panel. Playwright at 400 and 1280 against the `doku_hosted` mock.
6. rangka-apps `payments` and `payments_hosted` on the pinned tag: `pay_link`, the action files, the capture flows.
   `tests/day_one_doku_hosted.py` gains a press, a reuse, an expiry and a late capture.
7. `pos` changes and the counter's "Bayar QRIS"; e2e: press, capture, auto-submit, expiry, cash switch, offline.

## Calls made while writing (check these)

- Wait for `call.timeout` (default 8 s), then a job. Not job-only, not wait-only.
- The answer goes to a new attempt record per press; the document is never written.
- The gateway reference is the attempt's name, not the document's.
- Only the capture marks a receipt paid; the counter submits once it sees that. Flows still cannot submit.
- Write calls of money-touching connectors need a person's session; API tokens and integration keys are refused.
- No approvals and no `queue:` on call actions.
- Modules add buttons to other modules' models through `actions/*.rk`.

## Open

1. **DOKU and a repeated `invoice_number`.** Does Checkout return the same page or refuse the second request? This
   decides whether the fallback job can recover a timed-out page or only fail cleanly.
2. **Framing DOKU Checkout.** Whether its page may be shown inside the panel (frame headers), or must open in a
   window.
3. **SNAP QRIS per brand.** Whether a brand's keys cover the QRIS MPM generate API (extends 0063 Open 2), so the
   counter can draw the QRIS itself.
4. **Accounting of `qris_online`.** It is money at DOKU, not in the outlet's QRIS account: which account the shift
   close debits, and how shift totals show it. rangka-apps owner.
5. **Part QRIS, part cash, and split bills** with `qris_online`. v1 is the whole `amount_due` only.
6. **Integration keys** (0106) for creating pay links from another system: refused now.
7. **Finishing a paid receipt without the counter.** If the counter's tab closed, the paid draft waits for the
   cashier. Letting the capture submit it needs a flow submit step or a `pos_sale` workflow with an `auto`
   transition (0107 §5).
8. **DOKU's `expired_date` zone.** Assumed Asia/Jakarta; to confirm in the sandbox.

## Not in this contract

- Flows that wait for a call's answer, and hooks started by a call.
- Cancelling a DOKU page (no such action), refunds (0063 §5), payouts.
- Sending the link by WhatsApp or email from the panel.
- A customer paying from the portal (rangka-os#264).
- QRIS or card offline, and card terminals (0058, 0063 §6).
