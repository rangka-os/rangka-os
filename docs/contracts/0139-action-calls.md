# 0139 Action calls: a flow waits for a connector action's answer, also from a button

Status: implemented in rangka-os (11 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `flow.json` and
`model.json`, both validators, flow engine, job queue, connector call job, REST, `web/app` form, docs and the
`rangka-flows` skill) · Affects: rangka-apps (`shipping`, `payouts`: may use answers; nothing existing changes
meaning), rangka-connectors (`biteship`, `flip`: actions whose `output:` a flow reads) · Builds on: 0002 §A
(connector runtime, `call` jobs), 0017 §6 (scrubbing, no rendered request in a job), 0025 (results built per
attempt), 0026 (manual runs), 0031 (`for_each`, flows in the write's transaction), 0040 §3 (request-only kernels),
0079 §2 (pinned environment), 0110 (call actions, proposed), 0117 (`run_flow`, `return`), 0131 (error log) · Issue:
none yet (a kernel gap found while building rangka-apps and rangka-connectors for rangka-os#330)

## Context

- A flow's `call` step queues a `call` job in the flow's transaction and sets its `as:` to
  `{status: "queued", connector, action, job}` (`kernel/internal/engine/flows.go`, call step). The job runs after the
  commit (`server.runCallJob`) and its mapped output is kept only in `rk_jobs.result`. **No step ever sees the
  answer.** 0110 found the same gap and left "flows that wait for a call's answer" out of its scope.
- rangka-apps works around it. `shipping/flows/shipment_book_biteship.rk` says "The answer of the call never comes
  back to a flow": the order id, waybill and cost wait for Biteship's first webhook. The courier and service are typed
  by hand on the delivery note, because nobody can see Biteship's rates before booking. `payouts/flows/
  payout_batch_send.rk` calls `flip.bank_account_inquiry` for every line and says "The answer is in the Flip
  connector's log: a flow's call does not write its answer back yet (rangka-os contract 0110, proposed)", so finance
  never sees the holder name Flip found next to the name they expect.
- A model action runs only a Go hook (`meta.Action{Name, Hook, If, Label, Queue}`), and modules cannot ship hooks, so
  there is no button a module can declare that asks a vendor anything.
- 0110 designs a richer button (call actions with an attempt record, `rk_action_calls`, a show panel, the counter's
  QRIS) for payments. It is proposed, not built. This contract is the general piece underneath: a flow step that
  waits for an answer, and a button that runs a flow while the person waits.

## Decision

### 1. `call` with `answer:`

```yaml
- call: biteship.get_rates             # connector.action, or a port (0002 §B)
  with: {destination_postal_code: "int(s.destination_postal_code)", items: "[...]"}
  answer: rates                        # wait for the answer; later steps read rates.pricing
  timeout: 10s                         # how long a person's run waits (2s–15s, default 8s)
  on_fail:                             # optional: the steps to run when the call fails for good
    - update: s
      set: {rates_error: rates.error.message}
```

| Key | Meaning |
| --- | --- |
| `answer` | A variable name (not `event`). The run waits for the action's answer; the steps after this one see the variable holding the action's **declared** `output:` fields, every one of them (null when the vendor left it out). |
| `on_fail` | With `answer`: steps that run when the call fails for good, in place of the rest of the list the call is in (§4). The variable then holds `{error: {code, message, status}}`. |
| `timeout` | With `answer`: how long a run a person started waits for the answer before answering `waiting_call` (§2). `2s` to `15s` (schema pattern), default `8s`. |

`as:` keeps its meaning (the queued call) and does not go with `answer:`. A `call` without `answer:` is exactly what
it was. The schema (`flow.json`, the `call` step) carries the three keys.

### 2. How a run waits

The vendor is never called inside a database transaction, and nothing is held open while it answers:

1. **The step.** The run evaluates `with:`, queues a `call` job in its transaction (as today, environment pinned per
   0079 §2) whose `answer` arg holds what resumes the run: the flow, the step's position, the variable, the run's
   event and variables, its actor, `manual` (0026), its idempotency key (0002 §A.2), the declared output fields,
   whether `on_fail` exists, and where to go on (the next step, or this step on failure). The run stops there and its
   transaction commits. The run's answer has `waiting_call: <job>`.
2. **The call job** sends the action (retries, scrubbing, audit `connector.call`/`connector.error` as any call).
   With the answer it queues a `flow` job that resumes the run at the next step with the variable set, unique per
   call job (`answer:<org>:<job>`), and audits `flow.call_answered`. Its result names it (`resume_job`).
3. **The flow job** runs the rest of the flow in a new transaction, as the run's actor, like a run resumed after
   `wait:`. It may wait again at a later call.

**Where a call may wait:** at the top level of a flow, or **directly in the `do:` of a top-level `for_each`**. In a
loop the calls go one after the other: the run resumes at the loop with the item, the step after the call and the
loop's items saved in the job (at most 200 items when a call in the loop waits, else 422). Not in `then:`, `else:`,
`on_fail:`, a nested `for_each`, or a flow `run_flow` runs (those run in their caller's transaction).

**Runs a person waits for.** A run started by hand (`POST /api/v1/flows/{name}/run`) or by a flow action's button
(§5) goes on within the request: once its first part commits, the request runs the call job itself, waiting at
most the step's `timeout`, then the flow job that resumes the run, and so on while the run waits on calls, at most
30 s for all of them. The jobs it queues are due for the workers only after its wait plus 5 s, so the request runs
them first, and the workers take over when the request is gone. When the vendor is slower than `timeout`, the call
is cut short as a retryable failure, the request answers what the run did so far with `waiting_call`, and the queue
goes on with it (retry, answer, resume) in the background. Runs the kernel starts (events, schedules) never wait in
a request: their jobs run on the workers, or at the next tick on a request-only kernel (0040 §3).

### 3. The answer's rules

- **Declared fields only.** `answer:` needs an action with `output:` (validator `call_answer_output`; the engine
  refuses it too, 400). The variable holds exactly those keys, never the raw response.
- **No secrets.** The connector runtime scrubs the mapped output by value before anything sees it (0017 §6): an API
  key the vendor echoes reaches neither the variable, the resuming job's args, the audit nor a record.
- **Size.** At most 64 KB as JSON (it travels in the resuming job's args). A larger answer counts as a failed call
  with code `answer_too_large`.
- **Typed fields.** The answer is a flow value like any other: written back through `create`/`update`, it meets the
  field's type, checks and rules as any value does (a price that is no number fails the step: `price needs a number`).
- **Org scope.** The jobs carry the org; the resumed run writes in that org as the run's actor, with that actor's
  grants (0010).
- **Deterministic retries (0025).** The call job is queued in the run's transaction: an attempt that rolls back
  queues nothing, and the committed attempt queues one call. A retried call job resends the same input (no rendered
  request, 0017 §6); the vendor's own idempotency (the action's `idempotency:` input: Biteship's `reference_id`,
  Flip's `idempotency-key`) guards a resend. A call job's handler that runs twice resumes the run once (the unique
  key). A resumed part that fails is retried by the queue as any flow job, with the answer in its args, so the vendor
  is not asked again.
- **Audit.** `connector.queued` (with `answer` and the step), the call's own `connector.call` or `connector.error`,
  then `flow.call_answered` or `flow.call_failed` (flow, step, call, job, resume_job, code, status).

### 4. When the call fails

A call fails for good when the runtime refuses it at once (a status the action does not retry, missing keys, a
refused host: a `Permanent` error) or its last attempt fails. Then:

- **With `on_fail`:** the run resumes at the call. Its `on_fail` steps run with the variable holding
  `{error: {code, message, status}}` (the message scrubbed, without its code), in place of the rest of the list the
  call is in: at the top level the run ends after them; in a `for_each` the item ends and the next item goes on.
  `flow.call_failed` is audited with the resuming job. The run's answer has `call_failed: true`.
- **Without `on_fail`:** the run fails: `flow.call_failed` ("run dihentikan"), a flow entry in the error log (0131,
  code the call's), and the run's idempotency key released as for a dead-lettered flow job. A person waiting gets
  `502 call_failed` with the message. What the run committed before the call stays (as before a `wait:`).
- `on_fail` steps cannot `wait`, `approve` or hold another call with `answer:` (`call_answer_nested`).

### 5. Flow actions: a button that runs a flow

A model action may run a flow instead of a hook:

```yaml
actions:
  - {name: cek_ongkir, label: {id: Cek ongkir}, icon: truck, flow: shipment_rates, if: "shipment_ref == ''"}
```

- **Exactly one body**, `hook` or `flow` (`model.json`, `oneOf`). `queue:` does not apply (`action_flow_queue`); the
  flow exists (`action_flow_unknown`) and has no `on:` (`action_flow_event`: a press is never taken for an event
  the kernel or a connector saw). A flow only a flow action runs needs no `on:` or `schedule:` (not `never_runs`).
- **Pressing** (`POST /api/v1/r/{model}/{name}/actions/{action}`, unchanged) checks what any action checks (write
  grant, the model's guard, `if:`, an approval policy on the action), then runs the flow by hand as the person
  (manual, 0026) in the same unit of work. Its event is the record as the person may see it (passwords empty), plus
  `model`, `name`, `op: action` and `action`. A member with a row scope is refused (403), as for any flow run by
  hand, since flow steps are not row-scoped (0010 §5). Audit `action.run` ("<action> (flow <flow>)").
- **The answer** is `{record, flow, message, waiting_call?}`: the record as it is after the run (so the form shows
  the rates or the holder name at once), the run, and `message` when the flow's `return` gave text. `200`, or `202`
  with `Location` while a call has not answered (§2). A failed call without `on_fail` is `502 call_failed`; a resumed
  part that failed is `422 flow_failed` with its message (its job retries in the background).
- **The form** offers flow actions in the `⋯` menu of a saved non-submittable record (as hook actions) and of a
  draft. "Masih menunggu jawaban" tells the person when the answer is still on its way; it lands on the record.
- OpenAPI (0133) describes a flow action's route with its flow; `GET /api/v1/meta` carries `flow` in the model's
  actions as written.

### 6. The two cases this enables

**Biteship: rates first, then book the chosen courier.** "Cek ongkir" runs a flow that calls `get_rates` with
`answer: rates` and writes `rates.pricing` as rows of a child table; the person picks a courier and service; "Pesan
kurir" checks the pick is one of the rates, calls `create_order` with `answer: order`, and writes the order id,
waybill, price and status back. The webhooks still update the shipment later.

**Flip: account inquiry written back.** A batch flow loops over its lines and calls `bank_account_inquiry` with
`answer: inq` for each, one after the other, writing `inq.account_holder` and `inq.status` onto the line; a line Flip
refuses gets the reason through `on_fail` and the loop goes on. A "Cek rekening" button does the same for one line.

## Decisions

1. **Wait by splitting the run, not by holding a transaction.** The run commits at the call and a queued flow job
   goes on with the answer. Waiting inside the flow's transaction would hold row locks for the vendor's latency (the
   reason 0110 rejected flows that wait); a synchronous call inside a record event's transaction would also put the
   vendor inside the save.
2. **Opt in with `answer:`; `as:` keeps its meaning.** rangka-apps reads `req.job` from a queued call's `as:`
   (`shipment_book_biteship`); changing `as:` would break it.
3. **Only declared `output:` fields.** The connector spec is the contract with the vendor; a flow never reads the raw
   response, so what it may write back is reviewable in one file.
4. **On failure: `on_fail` when given, else the run fails.** A silent null answer would let a flow write empty values
   over real ones; failing loudly (error log, 502 to a waiting person) is the default, and `on_fail` is the explicit
   branch. `on_fail` replaces the rest of its list, so in a loop one refused line does not stop the batch.
5. **Calls in a top-level `for_each` wait one after the other.** Flip's inquiry is per line; a person or a batch needs
   all lines checked. Sequential calls keep one resume position (`loop: {k, do, items}`); parallel fan-out would need
   a join across jobs. Other nested positions stay refused, as for `wait:`.
6. **A person's run waits within the request, bounded by `timeout` (default 8 s, 2 s to 15 s) and 30 s in all, then
   falls back to the queue.** The same numbers 0110 chose for call actions. The request runs the queued jobs itself
   (`Queue.RunNow`), so a request-only kernel answers without waiting for its next tick, and a crash mid-request
   leaves jobs the workers run 5 s after the wait.
7. **No kernel-side unique key on the answered call job.** The resume position and run token are per attempt and the
   enqueue rolls back with its attempt, so duplicates cannot arise from retries; reusing the action's `idempotency:`
   key as the job's unique key (as plain calls do) would attach a second run (Biteship booking again after a
   cancel) to the first run's job and leave it waiting forever. The vendor-side idempotency still guards resends.
8. **A button is a flow action, not a new action kind.** The flow engine already authorizes every step as the actor,
   so a flow action can do no more than the person could by hand; 0110's call actions (attempt records, the show
   panel) remain the richer payments design and can build on this.
9. **Flow actions refuse members with a row scope and take no `queue:`.** Same rule as `POST /flows/{name}/run`
   (0010 §5); `queue:` would hide the answer the person pressed for.
10. **Answers up to 64 KB.** Biteship's pricing for a dozen couriers is a few KB; the limit keeps job args small.
11. **On a draft too.** The form offers flow actions on drafts of submittable models (asking before submitting, like
    rates before booking); hook actions keep showing only on non-submittable models.

## Validation

Both validators report the same lines (`make compare-python` identical):

| Code | When |
| --- | --- |
| `call_answer_keys` | `on_fail` or `timeout` without `answer`; `answer` with `as`; `answer: event` |
| `call_answer_nested` | an answered call anywhere but the top level or directly in a top-level `for_each`'s `do:`; `wait` or `approve` in `on_fail` |
| `call_answer_output` | the action declares no `output:` (needs `--connectors`) |
| `call_answer_field` | a step after the call (in its list, until a step binds the name again with `as:` or `answer:`) reads `<answer>.<field>` for a field the action's `output:` does not declare, or an `on_fail` step reads anything but `<answer>.error` (needs `--connectors`; quoted text is not read) |
| `run_flow_pause` | now also a `run_flow` of a flow with an answered call (message names the answer) |
| `action_flow_unknown` | a flow action's flow does not exist (with a suggestion) |
| `action_flow_event` | a flow action's flow has `on:` |
| `action_flow_queue` | `queue:` on a flow action |
| `schema` | `timeout` outside 2s–15s; an action with both `hook` and `flow`, or neither |

Every walker of nested steps (money-touching, change-set risk and notices, data patches, the process canvas and its
owner sentences, notices, mappings, webhooks, module composition) reads `on_fail` like `then`/`else`/`do`.

## Limits

| What | Limit |
| --- | --- |
| A person's wait per call | `timeout`, 2s–15s, default 8s |
| A person's wait in all (chained calls) | 30 s |
| Answer size | 64 KB as JSON (`answer_too_large`) |
| Items of a `for_each` whose calls wait | 200 |
| Retries of the call | the action's `retry.max` (as any call) |

## Consequences

- rangka-apps can show Biteship rates before booking and write the booking back at once, and write Flip's holder name
  onto payout lines, without waiting for webhooks or reading the connector log.
- A run with an answered call is a run in parts: what it wrote before the call is committed whether or not the call
  succeeds (as before a `wait:`); authors put checks before the call.
- The connector's `output:` becomes load-bearing: renaming an output field breaks flows that read it; the validator
  reports such a read (`call_answer_field`) when it runs with `--connectors`.
- Released kernels without this contract refuse `answer:` (schema). rangka-apps adopts it on the release that carries
  it (0000 §4).

## Tests

- `kernel/internal/meta/validate_actioncalls_test.go`, fixtures `testdata/broken-apps/crm/flows/answer_*.rk` (`answer_fields.rk`: `call_answer_field`),
  `sub_answers.rk`, `models/kiriman_cek.rk`; goldens `broken-apps.expected.txt`, `broken-site.expected.txt`.
- `kernel/internal/server/action_calls_test.go` with `testdata/action-calls` (mock `biteship_mock` and `flip_mock`
  connectors, shipment, payout line and batch models and flows): rates then booking through flow actions (rows typed,
  vendor bodies, API key scrubbed from jobs and audit), a refused rates call with `on_fail`, a refused booking without
  it (502, `flow.call_failed`, error log, shipment untouched), an answer above 64 KB, a value that does not fit its
  field (422 `flow_failed`), a slow vendor (202 `waiting_call`, finished in the background), the Flip batch loop with
  one refused line, the "Cek rekening" button and a run by hand, a member without write (403), a call handler run
  twice resuming once, each part of a run losing a race once (0025: the vendor asked once, the run resumed once), and
  a run under `serve --today` (jobs due on the database's clock, the resumed part writing the business date).
- `kernel/internal/jobs/runnow_test.go` (`Queue.RunNow`), `kernel/internal/engine/flowcalls_test.go`.
