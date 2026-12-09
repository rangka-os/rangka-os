# 0117 Flow steps: `delete`, `set`, `run_flow` and early `return`

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `flow.json`, both
validators, flow engine, money-touching and change-set risk rules, process canvas and its owner view, web app owner
phrases, docs and the `rangka-flows` skill) · Affects: rangka-apps and company flows (may use the four steps; nothing
existing changes meaning), rangka-ai (Zafdoz drafts flows with them through the skill) · Builds on: 0014 (process
canvas), 0025 (flow read locks), 0026 (manual runs), 0031 (`for_each`, flows in the write's transaction), 0033 §4
(money-touching connectors), 0045 (change-set risk), 0060 (owner view), 0101 (record history), 0104 (Sampah), 0106
(`on_delete`) · Issue: rangka-os/rangka-os#360 (part of #334)

## Context

- A flow can find, create and update records, notify, call, emit, branch, loop, wait and ask for approval. It cannot:
  - **delete** a record. A cleanup ("drafts older than 30 days", "the reservation of a cancelled order") needs a Go
    hook or a person;
  - **keep a value** for later steps. A computed total is written into a field, or the expression is repeated in every
    step that needs it;
  - **reuse** another flow. Two flows that both "create a customer and its first address" carry two copies of the steps,
    which drift;
  - **stop early**. "Nothing to do" is an `if:` around every later step, or a `then:` holding the rest of the flow.
- Deletes by hand already go through Sampah (0104) and the links' `on_delete` (0106): restrict refuses, cascade deletes
  into Sampah tied to the root, set_null empties. A delete a flow makes must keep every one of those guarantees.

## Decision

### 1. Four steps

```yaml
# flows/pelanggan_baru.rk: one flow reused by others
name: pelanggan_baru
if: event.nama != ''
steps:
  - {find: pelanggan, where: "nama == event.nama", as: ada}
  - {return: {kode: ada.name, sapaan: "'Halo lagi ' + ada.nama"}, if: "ada != null"}   # early return
  - {create: pelanggan, set: {nama: event.nama}, as: p}
  - {set: {kode: p.name, sapaan: "'Halo ' + p.nama"}}
  - {return: {kode: kode, sapaan: sapaan}}

# flows/order_masuk.rk
name: order_masuk
on: shop.order_created
steps:
  - {run_flow: pelanggan_baru, with: {nama: event.buyer}, as: pel}
  - {create: pesanan, set: {pelanggan: pel.kode}}
  - {find: pesanan_draf, where: "kode_toko == event.id", as: lama}
  - {delete: lama, if: "lama != null"}
```

| Step | Keys | Does |
| --- | --- | --- |
| `delete` | `delete: <variable>`, `if:` | Deletes the record the variable holds (§2) |
| `set` | `set: {<variable>: <CEL>}` (1 to 50), `if:` | Keeps values in variables of the run (§3) |
| `run_flow` | `run_flow: <flow>`, `with: {<key>: <CEL>}` (at most 100), `as:`, `if:` | Runs another flow's steps now (§4) |
| `return` | `return: <CEL>` or `{<key>: <CEL>}` (at most 100) or nothing, `if:` | Ends the flow, giving a value back (§5) |

A `with:`, `set:` or `return:` value is CEL text; a number, `true`/`false` or null is kept as written. The schema
(`schema/0.5/flow.json`, `$defs/step`, four new `oneOf` entries) sets the shapes: variable and key names are
`^[a-z][a-z0-9_]{0,62}$`, and `set:` may not name `event`. A `set` step is told apart from a `create`/`update` (whose
`set:` is their fields) by having neither key.

### 2. `delete`

`delete: p` deletes the record in `p`, a variable a `find`, `create`, `map`, `transition`, `for_each` or `set` filled
with a record (`{_model, name}`, as `update:` needs). It is the same delete as `DELETE /r/{model}/{name}` by the
flow's actor, run in the flow's transaction (`op.deleteRecord`, extracted from `Engine.DeleteRecord`):

- the actor's `delete` grant (with its `if:`) and write row scope, the model's guard; a submitted document is refused
  (`immutable`), a cancelled one with an amended copy too (`has_amendments`), an `append_only` model too;
- the links (0106): `restrict` refuses with 409 `linked` (with the same blockers and `hidden` flag), `cascade` deletes
  the referrers, `set_null` empties their link, within the same depth, count and payload bounds; the final link check
  runs before the step ends;
- each removed record goes to Sampah when its model keeps a bin (0104), cascaded entries tied to the root, so a
  restore of the root brings them back; its history gets a `deleted` version attributed to the flow run (0101 §5); its
  pending approvals are voided;
- `deleteLockTimeout` bounds the lock waits of the delete; the step puts the transaction's previous `lock_timeout`
  back after it, so later steps wait as they did before.

Then:

- the variable is null, so a later `update:` or `delete:` of it fails like one of an unbound variable;
- the run's answer lists the record in `deleted` (`<model>/<name>`), and the steps as `N: delete <model> <name>`;
- a run that waits or asks for approval after a delete holds its idempotency key for good, as after an update
  (`flow:acted`), so a released run never deletes twice.

**Writes made by a flow start no record flows** (0031): the `<model>.deleted` flows of what a delete step removes do
not run, as the `.updated` flows of what an `update` step writes do not.

**Not the record being saved.** A flow a save started (a `<model>.created|updated|submitted|cancelled|transitioned`
flow, in the save's transaction) may not delete that record: the save answers with its record once its flows end.
The step fails with 409 `flow_delete_event_record` and the save rolls back. After a `wait` the save has committed and
the delete is allowed.

**Without a bin.** A model with `trash: false` deletes for good. A delete by hand removes the attachment rows and
blobs in its handler; a flow has no handler, so the step deletes the attachment rows of every record it removed for
good inside the transaction and hands them to `Engine.DropAttachments` after the commit, which removes the blobs no
attachment row or Sampah entry points at (the server wires it to the same clean-up a Sampah purge uses).

### 3. `set`

`set: {a: "x + 1", b: "'teks'"}` evaluates every expression against the variables as they are **before** the step
(in name order), then assigns them: `set: {a: b, b: a}` swaps. The variables are the run's, beside `as:` values: a
later step reads them by name, they are saved with the run when it waits (`vars` of the flow job) and they come back
after an approval. `event` cannot be set (schema; the engine refuses a registry built otherwise). The step shows as
`N: set <k> variable(s)`.

### 4. `run_flow`

`run_flow: f` runs flow `f`'s steps in the caller's run:

- **the same unit of work and actor**: the caller's transaction, locks and permissions; a failure in `f` rolls the
  whole run back. The record history names `f` as the flow behind its writes, with the caller's run id;
- **`f`'s own variables**: it sees only `event`, which is the `with:` values (an empty object without `with:`), and
  none of the caller's variables. The caller sees none of `f`'s, only what `f` returns;
- **`f`'s `if:`** is checked first against that event; false (or an error) skips it, and `as:` is null. `f`'s
  `schedule:` and `queue:` do not apply: a flow without `on:` and `schedule:` that some flow runs is not `never_runs`;
- **`as:`** holds what `f`'s `return` gave, or null;
- **the result**: what `f` creates, updates, deletes, calls and notifies is in the caller's answer; its steps are
  numbered under the run_flow step (`3: run_flow f`, then `3.f.1: create …`), and its notices' default ids stay unique
  per position.

Limits:

- **No `on:`.** `f` has no `on:`. A flow on `<model>.<event>` or `<connector>.<trigger>` trusts its `event` as what the
  kernel saw happen to a record or what a gateway said; a member may not run a connector flow by hand, and a hand run
  of a model-event flow rebuilds its event from the stored record (`RunFlow`). Through `run_flow` its event would be
  whatever the caller's author wrote, fed from whatever the caller's own event holds. Shared steps therefore live in a
  flow without `on:` that triggered flows run. The validator reports `run_flow_event`; the engine refuses it (400).
- **Depth.** The flow an event or caller starts is level 0. A `run_flow` step at level 5 (`MaxFlowDepth`) fails the run
  with 422 `flow_depth` (`detail: {flow, max_depth}`), and everything rolls back. A flow may run itself while a
  condition holds; one that never stops ends at the limit.
- **No pause.** `wait` and `approve` are allowed only at the top level of the flow a run started (they queue the rest
  of *that* flow). In `f` they fail the run as they do inside `then:` or `do:`. The validator reports a `run_flow` of a
  flow that waits or asks for approval anywhere, itself or through a flow it runs, as `run_flow_pause`.
- **No idempotency.** A run claims its key when it starts (0002 §A.2). `f` running inside another run never claims
  one, so a key on `f` would silently not dedupe. The validator reports `run_flow_idempotency`; the engine refuses it.
- **Installed.** `f` must be a flow of an installed unit (else the step fails, 400); the validator reports a name that
  is no flow as `run_flow_unknown` (with a suggestion).

### 5. `return`

`return: <CEL>`, `return: {k: <CEL>}` or `return:` alone ends the flow where it stands: the steps after it, in its list
and in every list around it (`then:`, `do:` of a `for_each`), do not run. In a flow `run_flow` ran, the value goes to
the caller's `as:` and the caller goes on. At the top level the run ends: its answer (`POST /flows/{name}/run`) adds
`returned` with the value, and the run is recorded as any finished run (`flow.run`, its idempotency documents). A
`return` with `if:` false is skipped like any guarded step.

### 6. Validators

Both validators (kernel `meta` and `tools/rangka_validate.py`) print the same lines:

| Code | Level | When |
| --- | --- | --- |
| `run_flow_unknown` | error | `run_flow:` names no flow |
| `run_flow_event` | error | the flow it runs has `on:` |
| `run_flow_idempotency` | error | the flow it runs has `idempotency:` |
| `run_flow_pause` | error | the flow it runs has `wait` or `approve` anywhere, itself or through a flow it runs |
| `cel_syntax` | error | unbalanced parentheses in a `with:`, `set:` or `return:` value (the existing check) |
| `schema` | error | a step that fits no shape, such as `set: {event: …}` |

`never_runs` is no longer reported for a flow that some flow's `run_flow` names. A flow that runs itself is not an
error: the kernel bounds it.

### 7. Money, risk and the canvas

- **Money-touching connectors (0033 §4).** A `delete` counts as a write of the models its variable may hold, as an
  `update` does (an unbound variable fails closed). `set: {v: w}` with a bare variable `w` makes `v` hold what `w`
  holds; any other value leaves `v` unbound. A `run_flow` step fails closed: the other flow's writes are not followed.
- **Change-set risk (0045).** In a company flow, a `delete` step is high (what it removes and cascades to is the flow's
  choice), and so is a `run_flow` step (the other flow is not assessed with it; its `as:` is unknown, so an update of it
  is high too). A `set` value computed from a field hidden from some roles is high ("copies … into variable …"); a bare
  alias of a record variable keeps later steps judged against that record.
- **Process canvas (0014).** Each step is an action node in its flow's chain, its `if:` a condition node: details
  `delete <variable>`, `set <names>`, `run_flow <flow>`, and `return` (the CEL of `set:`, `with:` and `return:` stays in
  the editable values, never in a label). A delete of a record the caller cannot read is "Langkah tersembunyi", as an
  update of it.
- **Owner view (0060).** `set` and `return` are plumbing (detail cut, like `find`). The owner sentence names a delete
  ("data terkait dihapus") and reads through a `run_flow` into what the other flow does (once, for a flow that runs
  itself). The web app's fallback phrases match ("data terkait dihapus", "alur lain ikut berjalan").

## Decisions made while building (owner unavailable)

1. **`set` as the step key**, as the issue names it, though `create`/`update` already have a `set:` map of fields.
   They are told apart by the `create`/`update` key; the alternative (`let`) would read better but was not asked for.
2. **`set` assigns in parallel**, every expression against the variables before the step, so the result does not
   depend on key order (YAML maps have none an author can rely on).
3. **Delete keeps the by-hand delete whole** rather than a lighter flow delete: the same grant, guards, Sampah,
   on_delete, bounds and final check, by extracting `op.deleteRecord` from `Engine.DeleteRecord`. A flow can do no
   more than its actor by hand, as for `create` and `update`.
4. **No `<model>.deleted` flows from a flow's delete**, keeping the rule "writes made by a flow do not start flows"
   (0031). A cleanup flow that must run per-record logic does it in its own steps.
5. **Refuse deleting the record being saved** (409 `flow_delete_event_record`) instead of letting the save fail later
   with a 404 when it reloads its record.
6. **Attachments of records without a bin** are cleaned by the step (rows in the transaction, blobs after commit
   through a new `Engine.DropAttachments` hook), since no HTTP handler follows a flow.
7. **`run_flow` runs only flows without `on:`** (`run_flow_event`), so it can never become a way around the owner-only
   hand run of connector flows or the rebuilt event of model-event flows (found in self-review: a member running a
   plain flow that ran a payment flow with `with:` values from the member's own event).
8. **The sub-flow sees only `with:`**, not the caller's variables: a reused flow's inputs are explicit, and a caller's
   variable cannot change what a shared flow does by having the same name.
9. **Depth 5**, counted in nested `run_flow` steps: enough for real reuse (a flow that reuses a flow that reuses one),
   small enough that a runaway recursion fails in milliseconds inside one transaction.
10. **Recursion is allowed** (bounded at run time), not a validator error: a flow that walks a parent chain or retries
   with a smaller input is legitimate, and a static cycle check cannot tell it from a runaway one.
11. **`run_flow` targets may not have `idempotency:`** (error, not ignored): silently skipping a dedupe that a flow
    author wrote for money is worse than refusing.
12. **A top-level `return` value is in the run's answer** (`returned`), so a flow run over REST can answer a caller.
13. **Change-set risk: `delete` and `run_flow` are high in company flows**; money-touching treats `run_flow` as
    unresolved. Following the other flow statically would be more precise but needs both rules to walk flows by name
    across the change set; failing closed is the existing pattern (unbound `update`, unknown mapping).
14. **The validator does not report a `run_flow` of a flow in a module the site does not install** (as
    `uses_uninstalled_model` does for models): the run fails with a clear 400 instead. Left for a later change.

## Limits

- At most 5 nested `run_flow` levels; `set:` at most 50 variables; `with:` and `return:` at most 100 keys.
- A flow `run_flow` runs has no trigger and cannot wait, ask for approval or dedupe; put those in the flow that starts
  the run.
- Deleting records still needs their model's `delete` grant for the flow's actor; a scheduled or event flow runs as
  the system.

## Consequences

- Shared steps live in one flow; cleanup and early exits need no Go hook and no deep `then:` nesting.
- Every record a flow deletes can be restored from Sampah when its model keeps a bin, with what it cascaded to.
- A company flow with `delete` or `run_flow` always needs the owner's approval in a change set (high risk).
- A connector flow with `run_flow` is labelled money-touching (fails closed).
- `FlowResult` gains `deleted` and `returned` (both omitted when empty); existing clients are unaffected.

## Tests

- **Go, engine (DB):** a delete into Sampah with cascade (tied entry, restore brings both back) and set_null; a
  restrict refusal rolling back; the actor's delete grant (denied for staf, allowed for the owner); a model without a
  bin (attachment rows gone, blobs handed over after commit); the record being saved refused; `set` (parallel swap,
  literals) with a nested early `return` skipping later steps; `run_flow` with `with:`, `as:`, the sub-flow's `if:`
  false and the merged result; **the recursion limit** (3 levels and exactly 5 succeed, 6 and an endless self-call fail
  with 422 `flow_depth` and keep nothing); run-time refusal of a target with `on:`, idempotency, wait or approve.
- **Go, meta:** the codes on `testdata/broken-apps` (goldens regenerated), the pause search through a cycle,
  money-touching for delete, set aliases and run_flow.
- **Go, changeset:** risk of delete, run_flow, set alias, computed and hidden-field variables in a company flow.
- **Go, canvas:** **each new step drawn** as an action node in the chain with its detail and editable values, the
  owner view cutting `set` and `return`, a delete of a hidden model hidden, the owner sentence through `run_flow`.
- **Python twin:** `make compare-python` identical, including the new fixtures.
