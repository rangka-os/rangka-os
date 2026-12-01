# 0107 Workflows: declared state machines on a model

Status: implemented in rangka-os (2026-12-01) · Owner of the change: rangka-os (`.rk` validator and its Python twin, engine, flows,
REST, MCP, web app form and list, process canvas) · Affects: rangka-apps (models may add `workflow:`; hooks that write
a workflow field move to `Transition`), rangka-ai (Zafdoz may list and run transitions over MCP) · Builds on: 0007
(document approvals), 0010 (row scope), 0014 (process canvas), 0027 (field visibility), 0101 (record history), 0105
(record timeline) · Issue: rangka-os/rangka-os#357

## Context

- **No multi-step process.** A document has one lifecycle: `docstatus` 0 (draft), 1 (submitted), 2 (cancelled), with
  amend. Approvals (0007) add a gate in front of submit, cancel or an action. Every matching policy needs one
  approval, in any order. A process such as draft → diperiksa → disetujui → dibayar, with a different role at each
  step, a condition on some steps and different edit rights per step, cannot be declared.
- **Faked today in two ways:**
  - A read-only `state` select that Go hooks write, such as `purchase_request.state` set by `procurement.make_po`.
  - "Guard" models: a flow creates a record whose rule fails, so the writer's transaction rolls back. rangka-apps has
    21 `*_guard.rk` models.

  Neither shows the user which step comes next, who may take it, or why a save was refused.
- **Edits are all or nothing.** A submitted document cannot change at all (`409 immutable`). Before submit, edit
  rights depend on the role and the grant's `if:`, never on where the document is in a process.
- **Only Go can move a submitted document.** Flows cannot submit, cancel or write submitted documents; only Go hooks
  can, through `SetSubmitted`. A real step like "dibayar", reached because a payment was submitted, has no declarative
  path.

## Decision

### 1. The `workflow:` key

A model may declare one workflow:

```yaml
workflow:
  field: state                 # a select field on this model; its options must equal the state names
  initial: draft               # the state of a new record
  states:
    - { name: draft,     label: Draft,     docstatus: 0, editable_by: [creator, staff] }
    - { name: diperiksa, label: Diperiksa, docstatus: 0, editable_by: [checker], editable: [catatan_periksa] }
    - { name: disetujui, label: Disetujui, docstatus: 1, editable: [tgl_rencana_bayar] }
    - { name: dibayar,   label: Dibayar,   docstatus: 1 }
    - { name: batal,     label: Batal,     docstatus: 2 }
  transitions:
    - { name: ajukan,   label: Ajukan,   from: [draft],     to: diperiksa, roles: [creator, staff] }
    - { name: tolak,    label: Tolak,    from: [diperiksa], to: draft,     roles: [checker],
        fields: [alasan_tolak], require: [alasan_tolak] }
    - { name: setujui,  label: Setujui,  from: [diperiksa], to: disetujui, roles: [manager],
        if: "total > 0",
        approve: { when: "total > 10000000", approvers: [direktur], label: "Persetujuan direktur" } }
    - { name: lunas,    label: Lunas,    from: [disetujui], to: dibayar,   auto: true }
    - { name: batalkan, label: Batalkan, from: [disetujui], to: batal,     roles: [manager] }
```

**States**

| Key | Meaning |
|---|---|
| `name`, `label` | The value stored in `field` and its shown label. |
| `docstatus` | 0, 1 or 2. Entering the state runs the matching lifecycle step (§3). |
| `editable_by` | Optional. Roles that may save the record in this state. `creator` means the person who created the record. `owner` is the organisation's owner role, as everywhere else, and gets no exemption: a workflow narrows everyone it names. Omitted means everyone the model's grants already allow. |
| `editable` | Optional before submit: only these fields may change in a save. Omitted means every field the caller may write. On a `docstatus: 1` state, only these fields may change, and they are checked against the money and stock rule (§4). |

**Transitions**

| Key | Meaning |
|---|---|
| `name`, `label` | Identifier and button label. Names are unique per workflow. |
| `from`, `to` | The states it leaves from (one or more) and the state it enters. |
| `roles` | Roles that may run it. `creator` is allowed. |
| `auto` | `true` marks a transition that flows and Go code may run (§5). It needs no `roles`, and it may also have them. |
| `if` | Optional CEL over the record, with the same variables as a rule (`user`, `org`, `docstatus`, and so on). |
| `fields`, `require` | Fields the transition may set in the same request, and the ones that must be non-empty afterwards. `require` must be a subset of `fields`. |
| `approve` | Optional hold through 0007: `when` (CEL, default true), `approvers` (roles), `label`. |

**Validator rules (Go and Python alike, `make compare-python` identical)**

- `field` is a `select` on the model, and its options are exactly the state names. `initial` is a state with
  `docstatus: 0`.
- Every state is reachable from `initial`. Every `from` and `to` names a state. Every `fields`, `require` and
  `editable` entry is a field of the model.
- No transition goes from a `docstatus` 1 or 2 state to a `docstatus` 0 state, and none goes from 2 to 1. A
  transition from 0 to 2 is refused too: a draft is deleted, not cancelled.
- A model with `workflow:` but without `is_submittable: true` may only use `docstatus: 0` states.
- `editable` on a `docstatus: 1` state, and `fields` on a transition whose `from` includes one, must not name a money
  or stock field (§4).
- Every transition has `roles` or `auto: true`.
- The workflow field has no `compute` (`workflow_field_compute`): it changes only through a transition.
- A child model (`is_child: true`) has no `workflow:` (`workflow_child`): its rows are saved with their document.

### 2. One path to change the state

The workflow field changes only through a transition. That rule covers:

- REST and form saves, imports, MCP writes and edge sync: a create may leave it empty (it becomes `initial`) or send
  `initial`; anything else, or any change on update, is `422 state_field_locked`;
- flow `create` and `update` steps: same answer, and the flow's transaction rolls back;
- Go hooks: `Engine.Set`, `SetSubmitted` and their kin refuse a write to the field. Hooks call
  `Engine.Transition(ctx, actor, model, name, transition, values)`, which runs every check in §3.

The lifecycle verbs follow the same rule. On a model with a workflow, a plain submit or cancel (REST verb, bulk
submit, MCP, flow or hook) is `409 transition_required`, because it would move `docstatus` without the state. Amend
is unchanged (§3).

Only models that declare `workflow:` are affected. Models that keep a hook-written `state` and all `*_guard` models keep
working until they move.

### 3. Running a transition

`Transition` runs in one transaction:

1. Load the record with `select … for update`. Row scope (0010) and the read grant apply first; a record the caller
   cannot read is `404`.
2. Check that the current state is in `from`. If it is not, the answer is `409 state_changed` with the current state.
   Two people clicking at once therefore cannot both pass.
3. Check the caller:
   - a person or token needs one of `roles`;
   - a flow or `Transition` from Go needs `auto: true`;
   - both refusals are `403 transition_forbidden`.
   - The model's grants still decide first, because a workflow only narrows. A person needs the `write` grant
     (with its `if:`) for every transition, `submit` for one entering a `docstatus: 1` state, and `cancel` for one
     entering `docstatus: 2`. Missing one is the usual `403 permission_denied`.
4. Apply `values` to the record. Only keys in the transition's `fields` are allowed; any other key is
   `422 field_not_allowed`. The caller's field-level write rights (`read_only`, `read_only_for`, 0027) still apply,
   and so do a client save's checks: `set_once`, image and signature attachments of this record, and `min_rows` of a
   table the values send. The grants of step 3 (`write`, and `submit` or `cancel`) and their row scope are checked
   again on the record with the values applied and its computes run, the workflow field still at `from`.
5. Check every `require` field is non-empty and evaluate `if` on the record with the values applied. A failure is
   `422 transition_condition` with the failing part; a `require` field hidden from the caller (0027) is not named.
6. **Approval.** If `approve` is present and its `when` is true, create a 0007 request bound to the snapshot hash and
   the transition. The answer is `202` with the request, and nothing else changes.
   - When the request is approved, the kernel repeats steps 1–5 as the requester, as 0007 re-runs every held verb,
     and then continues with step 7. The approver's decision is recorded on the request.
   - As in 0007, the requester's roles and outlets are the ones saved on the request. The grants, their `if:` and
     the row-scope rules are evaluated again on the re-run against those saved roles and outlets and the current
     model, so a grant or rule that no longer allows the move gives `403 permission_denied`, the approval rolls back
     and the record does not move. Removing the requester from an outlet after the hold is not re-checked, as in
     0007; a change to the record's own scope field voids the request through the snapshot.
   - Any edit to the record voids a pending request, as 0007 already does.
   - A request whose `from` no longer matches when approved ends `void` with `state_changed`.
7. **Enter the state:**
   - Same `docstatus`: save the record with the new state and the values.
   - 0 → 1: run the real submit, with its validation, number scheme rename, ledger posting and stock (0021). The
     state and the values are written in the same save that submits.
   - 1 → 2: run the real cancel, with ledger and stock reversal.
   - 1 → 1: write only the state, the transition's `fields` and nothing else, through the narrow path described in §4.
8. Record the transition in history (0101) as `{transition, from, to, values}`. It shows on the timeline (0105).
9. Emit `<model>.transitioned` (§5).

**Amend.** Amending a cancelled document makes a new draft in `initial`, as amend does today.

**Existing approvals.** The model's own `approvals:` (0007) keep working. A transition into a `docstatus: 1` state
runs submit, so an `approvals: [{on: submit}]` policy holds it like any submit, and one into a `docstatus: 2` state
runs cancel, held by an `{on: cancel}` policy alike. Authors should use one or the other; the validator warns
(`workflow_approval_overlap`) when both cover the same step.

### 4. Edit rights per state

On every save (not a transition):

- The model's grants decide first, as today. A workflow only **narrows** rights, never widens them.
- If the current state has `editable_by` and the caller holds none of its roles, the save is
  `403 state_locked {state}`.
- If the current state has `editable` and the save changes any other field, the save is
  `403 state_locked {state, field}`. A field hidden from the caller (0027) is reported as `state_locked` without its
  name, so the error cannot reveal it.
- On a `docstatus: 1` state, a save may change only that state's `editable` fields. With no `editable`, the record
  stays `409 immutable` as today.

**Money and stock rule.** A field is a money or stock field when it is any of these:

- `meta.SensitiveField` already says so: `money: true`, type `currency` or `money` (unless `money: false`), or
  `stock: true`. This is the same rule the change-set risk table and 0033 use, and it has a Python twin;
- a field that the model's `stock:` block (0021) reads, such as item, warehouse, qty or rate;
- a `table` whose rows hold any field of the kinds above;
- a field whose `compute` reads a field of the kinds above;
- a field that the `compute` of a field of the kinds above reads (a discount percentage a total computes from),
  except the workflow field itself, since a transition changes it and the 1 → 1 write refuses any money it moves.

The validator computes this set and refuses it in `editable` on submitted states and in `fields` of transitions that
start from a submitted state. The engine checks the same set again at runtime, so a later model edit cannot slip a
money field in. After the save's computes run, no field of the set may differ from the stored record on a
`docstatus: 1` state either (`409 immutable`): a recompute cannot move money that the save did not name.

**Hidden state.** When the workflow field is hidden from the caller (0027), `state_locked`, `state_changed` and
`immutable` name no state, and the transition list leaves out each entry's `to`.

### 5. Events and flows

- **Event.** Every transition that enters a state emits `<model>.transitioned` after the write, in the same
  transaction, with `event.from`, `event.to`, `event.transition` and `event.before`. Flows use it like any other
  event:

  ```yaml
  on: purchase_request.transitioned
  if: event.to == "dibayar"
  steps: [...]
  ```

- **New flow step.** `transition: {model, name, to}` (or `transition: <name>` instead of `to`) runs a transition as the
  flow. It may run only transitions with `auto: true`; any other is a flow error and the transaction rolls back. A
  flow cannot borrow a manager's transition.
- **Example:** a flow on `payment_entry.submitted` finds the invoice it settles and runs `transition: lunas`.
- **No chains.** The rule that a flow does not trigger flows stays: a transition run by a flow does not emit an event
  that starts another flow. Transitions run by people and by Go do emit it.
- **Migrations are silent.** A migration (§8) moves state without emitting any event.

### 6. REST and MCP

- `POST /api/v1/r/{model}/{name}/transition` with `{transition, values?}` answers:
  - `200` with the record, with `_warnings` when the save, submit or cancel it ran raised warn rules;
  - `400 bad_json` when `values` is not an object (REST and MCP alike);
  - `202` with the approval request;
  - `403` `transition_forbidden` or `state_locked`;
  - `404` when the record is unknown or unreadable;
  - `409` `state_changed`;
  - `422` `transition_condition`, `field_not_allowed` or `unknown_transition`.
- `GET /api/v1/r/{model}/{name}/transitions` lists the transitions the caller may run now. It covers state, roles and
  `if`. Each entry has its `fields`, its `require`, and whether it will be held for approval. Transitions the caller
  may not run are left out, not marked disabled.
- `GET /api/v1/meta` carries each model's workflow so clients can draw it: states, labels, docstatus and transitions.
  The transitions' `if` and `approve.when` CEL is stripped there, since today that endpoint serves a model's raw keys
  as they are.
- MCP adds `rangka_transitions` (read) and `rangka_transition` (write), both with the same checks.
  `rangka_transition` is the first MCP record write, and it is left off the assistant's tool list: like approvals,
  moving a document on is a person's act.
- A token acts with its member's grants, as for any record write. A token whose scopes exclude records (such as `members:write`)
  gets `403 scope_limited`.

### 7. Web app

- **Form.**
  - A state badge appears in the header, beside the derived status.
  - One button appears per transition from the list endpoint. The first one is primary unless the author marks
    another with `primary: true`.
  - A transition with `fields` opens a small dialog. `require` fields are required there, and the record and the
    state save in one request.
  - Fields the current state locks are shown read-only, with "Terkunci di tahap <label>".
- **List.** The workflow field filters and groups like any select. Saved views (0102) work unchanged. A board view
  may use it as its column field.
- **Process canvas (0014).** It shows the workflow as states and transitions. Editing existing scalar keys (labels,
  roles, `if`) becomes ops in a change set (§8). Adding or removing states on the canvas waits for canvas node edits,
  which 0014 does not have yet. Until then that is done in the file.

### 8. Changing a workflow

- **Risk.** Any change to `workflow:` is a **high-risk** change set: it decides who may change and submit documents,
  like permissions. That includes edits made on the canvas.
- **Additions** of states or transitions apply freely.
- **Removing or renaming** a state that records are in is refused (`422 workflow_state_in_use`, counted per org at
  preview and again at apply) unless the workflow carries a mapping:

  ```yaml
  workflow:
    migrate: { diperiksa: draft }     # old value → current state
  ```

  Change sets have no data step, so the mapping lives in the model file.
  - After the apply reloads the registry, the kernel moves every record whose value is a `migrate` key, org by org,
    in bounded batches (one transaction per batch). A run cut short by its time budget or by locked rows resumes on
    the next load or on the kernel's periodic pass.
  - Each moved record gets a history entry `{from, to, by: workflow migration}`. No event is emitted and no flow runs.
  - The step is idempotent, so an interrupted run finishes on the next load. The mapping may stay in the file. Removing it later
    is a change to `workflow:`, so it is high risk like any other.
  - The validator requires each key to be no current state and each value to be a current state.
- **Removed states need a mapping even when empty.** Every removed state that the old workflow's transitions can
  reach needs a `migrate` entry, even with zero records at check time, so records that arrive between the check and
  every instance reloading are still moved. A revert runs the same check; a revert that would remove a reachable
  state is refused, and the author ships a new change set with the mapping instead.
- **A record whose value is not a state** (left behind before migration finishes) is locked for people:
  `403 state_locked` until the load step moves it. System, hook and flow writes are unaffected.
- **Changing the `docstatus`** of a state that records are in is refused: moving submitted records to draft would
  unlock posted ledgers.
- **Adding a workflow** to a model that already has records needs a mapping from today's values to states, by
  `docstatus` or by the old field value. Example:

  ```yaml
  workflow:
    migrate: { docstatus: { 0: draft, 1: disetujui, 2: batal } }
  ```

  The same load step fills the field on records whose value is empty or not a state.

  A model with records and no mapping is refused.

### 9. Pooling and request-only mode

- **Pooling (0040).** Locks are row locks and transaction advisory locks only, with no session state. That is the same
  as submit.
- **Request-only mode.** No transition work outlives the request. A held transition resumes in the approver's request.

## Consequences

- Multi-step processes become `.rk` that an author can read and the kernel enforces, instead of Go hooks and guard
  models.
- Submitted documents gain a narrow, checked exception to "immutable": non-money, non-stock fields named per state.
  The engine and the validator both guard it.
- Hooks that write a workflow field must change to `Transition`. That change is limited to models that adopt a
  workflow.
- History gains a transition entry kind. Clients that render history must show it.

## Tests

- **Go:**
  - transitions refused by role, by `from`, by `if` and by `require`;
  - extra `values` keys refused;
  - `state_locked` before and after submit, including that a hidden field is not named;
  - the validator refusing money and stock fields, including derived and table fields;
  - two concurrent transitions, where exactly one wins;
  - `approve` holding, resuming, and voiding on edit and on `state_changed`;
  - a flow running an `auto` transition, and refused on a manual one;
  - no flow chain;
  - state migration, rename and add-workflow mappings;
  - existing 0007 approvals unchanged;
  - row scope.
- **Python twin:** the same validator cases, with `make compare-python` identical.
- **Playwright:** a four-state purchase request at 400 and 1280. It goes draft → diperiksa → tolak (with reason) →
  diperiksa → disetujui (held above the threshold, then approved) → dibayar through a submitted payment.

## Later

- Quorum and sequenced approvers (several approvals for one transition).
- Deadlines and escalation per state.
- Condition-driven transitions (`when:` that the kernel fires on save).
- Several workflows on one model.
