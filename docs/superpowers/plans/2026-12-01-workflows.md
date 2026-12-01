# Workflows (0107) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** a model can declare `workflow:` (states mapped to docstatus, role-gated and `auto` transitions, per-state
edit rights, an optional 0007 hold). The kernel enforces it across REST, MCP, flows, hooks and the web app.

**Architecture:**
- **Metadata.** `meta` parses and validates the key, in Go and in the Python twin.
- **Engine.** One in-transaction core, `(o *op) transition`, is reused by REST, MCP, the flow step, `HookCtx` and the
  approval resume.
  - Saves get two new gates in `op.update`/`op.create`: the workflow field lock and `state_locked`.
  - Entering a submitted or cancelled state calls the existing `o.submit` / `o.cancel`.
- **Migration.** A load-time step applies `workflow.migrate`.

**Tech stack:** Go (kernel), Postgres, Python 3 (`tools/rangka_validate.py`), plain JS + React (`web/app`), Playwright
(`web/app/test_app.py`).

**Spec:** `docs/contracts/0107-workflows.md`. Read it before every task: the error codes, keys and rules below come
from it.

**Branch:** `feat/workflows`, stacked on `feat/record-timeline` (#426), because record history (0101) is needed for
transition entries. Worktree: `/home/dedekrnwan/Documents/works/rangka/rangka-os-p0-workflow`.

## Global Constraints

- **Error codes**, exactly:
  - `state_field_locked` (422), `state_locked` (403), `transition_forbidden` (403), `state_changed` (409);
  - `transition_condition`, `field_not_allowed`, `unknown_transition` (422);
  - `workflow_state_in_use` (422), `scope_limited` (403).
- **Validator issue codes** start with `workflow_`. The Go and Python validators emit the same codes and messages,
  and `make compare-python` is identical.
- **Pooling (0040).** Row locks and `pg_*_xact_*` advisory locks only, `set_config(…, true)`, no session state. No
  goroutine outlives a request.
- **Copy.** UI strings are Indonesian, e.g. "Terkunci di tahap <label>".
- **Naming.** Never name third-party ERP products in code, comments, commits or PR text.
- **Commits** end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- **Test Postgres.** Use a new unique folder under the session scratchpad, started with
  `-c unix_socket_directories=''` on TCP 127.0.0.1. Set
  `RANGKA_TEST_DATABASE_URL=postgres://rangka@127.0.0.1:PORT/postgres?sslmode=disable` and
  `RANGKA_WORKSPACE=/home/dedekrnwan/Documents/works/rangka`. Stop and remove it when done.
- **Known failures.** `internal/rk TestDumpRoundTrip` is a known failure. Chromium PDF tests and
  `TestScheduledFlowRunsForEveryOrg` are flaky under load.
- **Verification before each commit:**
  - `go vet ./...`, `gofmt -l` (empty), `go mod tidy` (no diff);
  - `make compare-python` in `kernel/`, using a Python with `jsonschema`;
  - `node --test web/app/test/*.test.js` (glob form, not the directory form).

## Review Focus

1. **Concurrent transitions.** Two requests run the same transition at once, and exactly one wins. The other gets
   `409 state_changed`, never two history entries or a double submit. *(Task 4 test
   `TestTransitionConcurrentOneWins`.)*
2. **The field written through a side door.** A bulk import, `CreateMany`, edge sync or a hook's `SetSubmitted`
   writing the workflow field is refused like a REST save. *(Task 3 test `TestStateFieldLockedEverywhere`.)*
3. **A submitted record edited through `editable` with a money field added to the model later.** The runtime
   re-check refuses it, even if the validator ran before the field became sensitive. *(Task 3 test
   `TestSubmittedEditableRuntimeMoneyCheck`.)*
4. **An approval-held transition after the record moved on.** Approving it voids with `state_changed` and does not
   move the record. *(Task 5 test `TestTransitionApprovalVoidsWhenStateMoved`.)*
5. **A `state_locked` refusal on a field hidden from the caller.** It names no field. *(Task 3 test
   `TestStateLockedHiddenFieldUnnamed`.)*

---

### Task 1: The `workflow:` key, parsed and validated (Go and Python)

**Files:**
- Modify: `schema/0.5/model.json` (add `workflow`), then run `make sync-schemas` in `kernel/` to copy it to
  `kernel/internal/schema/0.5/model.json`.
- Modify: `kernel/internal/meta/types.go` (structs; parse in `parseModel` at :336, before `indexFields` at :392).
- Create: `kernel/internal/meta/validate_workflow.go`.
- Modify: `kernel/internal/meta/validate.go` (call it from `(v *validator) model` at :374) and
  `kernel/internal/meta/validate_ext.go` (overlay path at about :1005, for a `workflow` in `custom/`).
- Modify: `tools/rangka_validate.py` (`check_workflow(rep, p, model, fields)`, called beside the approvals checks at
  about :569 and in `check_overlays` at about :2802).
- Create: `kernel/testdata/broken-workflow/apps/...` (a small app with each broken case) and its `.expected.txt`. Add
  the pair to `compare-python` in `kernel/Makefile:51–100`.
- Test: `kernel/internal/meta/validate_workflow_test.go`.

**Interfaces:**
- Produces, in `meta`:

```go
type Workflow struct {
    Field       string
    Initial     string
    States      []WorkflowState
    Transitions []Transition
    Migrate     map[string]string // old value → state
    MigrateDocstatus map[int]string // from `migrate: {docstatus: {...}}`
}
type WorkflowState struct {
    Name, Label string
    Docstatus   int
    EditableBy  []string // nil = no narrowing
    Editable    []string // nil = no narrowing
}
type Transition struct {
    Name, Label string
    From        []string
    To          string
    Roles       []string
    Auto        bool
    If          string
    Fields      []string
    Require     []string
    Primary     bool
    Approve     *TransitionApproval
}
type TransitionApproval struct { When string; Approvers []string; Label string }

func (m *Model) WorkflowState(name string) *WorkflowState
func (w *Workflow) Transition(name string) *Transition
```

- `Model.Workflow *Workflow` is nil when the key is absent.

**Steps:**

- [ ] **Step 1: Write the failing tests.** `TestWorkflowValid` loads an app with the spec §1 example. It asserts
  `m.Workflow.Initial == "draft"`, that the five states carry docstatus `0,0,1,1,2`, and that
  `Transition("setujui").Approve.When == "total > 10000000"`.

  `TestWorkflowBroken` uses the golden. Each code appears on its own line:

  | Code | Case |
  |---|---|
  | `workflow_field_not_select` | `field` is missing or not a select |
  | `workflow_options_mismatch` | the options don't equal the state names |
  | `workflow_initial` | `initial` is unknown or not docstatus 0 |
  | `workflow_unreachable` | a state can't be reached from `initial` |
  | `workflow_unknown_state` | a `from` or `to` names no state |
  | `workflow_unknown_field` | an `editable`, `fields` or `require` entry is not a field |
  | `workflow_require_not_in_fields` | |
  | `workflow_backward` | a move from 1 or 2 to 0, or from 2 to 1 |
  | `workflow_draft_cancel` | a move from 0 to 2 |
  | `workflow_not_submittable` | a docstatus 1 or 2 state without `is_submittable` |
  | `workflow_no_actor` | neither `roles` nor `auto` |
  | `workflow_duplicate` | a duplicate state or transition name |
  | `workflow_migrate` | a key is a current state, or a value is not a state |
  | `workflow_sensitive` | from Task 2, wired here |
  | `workflow_approval_overlap` | a warning: a model `approvals: [{on: submit}]` plus a transition into a docstatus 1 state |

- [ ] **Step 2: Run them.** Run
  `cd kernel && go test ./internal/meta -run 'TestWorkflow' -count=1`. Expected: FAIL (unknown key, then missing
  codes).
- [ ] **Step 3: Implement.**
  - Schema: an object with `additionalProperties: false`, mirroring the struct above in snake_case keys
    (`editable_by`, ...).
  - `parseModel`: fill `Workflow`.
  - `validateWorkflow(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any)`
    implements each code. For reachability, use a breadth-first search from `initial` over the transitions.
  - Python: `check_workflow` emits the same codes and messages in the same order.
- [ ] **Step 4: Verify.** Run the tests above, then `make compare-python`. Expected: PASS and identical.
- [ ] **Step 5: Commit** with message `meta: workflow key, parsed and validated (0107 §1)`.

### Task 2: Workflow-sensitive fields (money and stock rule, §4)

**Files:**
- Create: `kernel/internal/meta/workflow_sensitive.go`.
- Modify: `tools/rangka_validate.py` (`workflow_sensitive(model, fields)`).
- Modify: `kernel/internal/meta/validate_workflow.go` (emit `workflow_sensitive` for `editable` on docstatus 1 states
  and for `fields` of transitions whose `from` includes a docstatus 1 state).
- Test: `kernel/internal/meta/workflow_sensitive_test.go`, plus cases in `broken-workflow`.

**Interfaces:**
- Produces: `func WorkflowSensitive(m *Model) map[string]bool`. The keys are top-level field names; a table field is a
  key when any of its rows' fields is sensitive.

**Steps:**

- [ ] **Step 1: Write the failing test.** `TestWorkflowSensitive` runs on an inline model and expects these fields in
  the set:
  - `total` (currency) and `catatan_harga` (`money: true`);
  - `berat` (`stock: true`);
  - `item`, `qty` and `warehouse`, which a `stock:` block reads, top-level or as `line.` row fields;
  - `baris`, a table holding a currency;
  - `diskon_rp`, whose `compute` reads `total`.

  `catatan`, `tgl_rencana_bayar`, and `x` (whose `compute` reads `catatan`) are not in the set.
- [ ] **Step 2: Run it.** Run `go test ./internal/meta -run TestWorkflowSensitive -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Start from `SensitiveField` (money_touching.go:14).
  - Add the field names read by the `stock:` block. Walk the same keys as `validate_stock.go:85–200`: the move's
    `item` (default `"item"`), `qty`, `lines`, `lot.*`, `serials`, `out`/`in`, `cost.*`, `cogs`, `stock.date`,
    `cogs_total`. Strip the `line.` prefix to the row field, and mark its table field.
  - Add the table fields whose child model has a sensitive field.
  - Then close over `compute`: repeat until no change, adding fields whose `compute` CEL references a sensitive field
    name (use the CEL package's identifier walk, as `validate.go` does for `depends`).
  - Python: the same algorithm and the same order.
- [ ] **Step 4: Verify.** Run the test, `TestWorkflowBroken` and `make compare-python`. Expected: PASS and identical.
- [ ] **Step 5: Commit** with message `meta: workflow-sensitive field set (0107 §4)`.

### Task 3: Save gates — the field lock and `state_locked`

**Files:**
- Modify: `kernel/internal/engine/engine.go:176`. `StatusError` gains `Detail map[string]any`, and `failBody` in
  `kernel/internal/api/http.go:53` merges `Detail` into the JSON body.
- Create: `kernel/internal/engine/workflow_gate.go`.
- Modify:
  - `kernel/internal/engine/lifecycle.go`: in `op.create` (:474), after `normalizeIn`; in `op.update` (:663), beside
    `keepHiddenIn` (:676) and replacing the plain `immutable` at :694 when the model has a workflow.
  - `kernel/internal/engine/hookctx.go`: `setSubmitted` (:148) refuses the workflow field.
  - `kernel/internal/engine/many.go`, as needed so `CreateMany` takes the same path.
- Test: `kernel/internal/engine/workflow_gate_test.go`.

**Interfaces:**
- Produces:
  - `func (o *op) workflowCreateGate(m *meta.Model, rec store.Record) error` sets `initial` when the field is empty,
    and gives 422 `state_field_locked` when it is any other value.
  - `func (o *op) workflowSaveGate(m *meta.Model, cur, next store.Record) error`.
  - An unexported flag `o.inTransition bool`, which the transition core (Task 4) sets so its own write passes both
    gates.

**Steps:**

- [ ] **Step 1: Write the failing tests.** Use an inline app with the §1 example (`writeUnitApp` plus the
  `setupGaps` DB body, see `engine/devicewrite_test.go:441`).

  | Test | Expectation |
  |---|---|
  | `TestCreateSetsInitialState` | `state == "draft"`; sending `"diperiksa"` gives 422 `state_field_locked` |
  | `TestStateFieldLockedEverywhere` | an update with `state`, `CreateMany`, `HookCtx.Update` and `HookCtx.SetSubmitted` each give `state_field_locked` |
  | `TestStateLockedEditableBy` | in `diperiksa`, a `staff` save gives 403 `state_locked` with `Detail{"state":"diperiksa"}`; a `checker` save of `catatan_periksa` passes; a `checker` save of `total` gives 403 `state_locked` with `Detail{"state":"diperiksa","field":"total"}` |
  | `TestStateLockedHiddenFieldUnnamed` | the field is in `hidden_for` the caller's role: `Detail` has `state` and no `field` |
  | `TestSubmittedEditable` | in `disetujui`, saving `tgl_rencana_bayar` passes; saving `catatan` gives 409 `immutable` |
  | `TestSubmittedEditableRuntimeMoneyCheck` | build the registry, then mark `tgl_rencana_bayar` as `money: true` without re-validating: the save is refused 409 `immutable` |

  In the last test, set `meta.Field.Raw["money"]` on the loaded model; the engine checks `meta.WorkflowSensitive` at
  runtime.
- [ ] **Step 2: Run them.** Run `go test ./internal/engine -run 'TestCreateSetsInitialState|TestStateField|TestStateLocked|TestSubmittedEditable' -count=1`.
  Expected: FAIL.
- [ ] **Step 3: Implement the gates per spec §2 and §4.**
  - Narrowing applies after grants.
  - The pseudo-role `creator` is matched against the record's creator (the column the engine already stamps). `owner` is the org owner role and is not exempt.
  - On docstatus 1, only the state's `editable` minus `WorkflowSensitive(m)` may differ. With none, use the existing
    409 `immutable`.
- [ ] **Step 4: Verify.** Run the tests, then all of `go test ./internal/engine ./internal/api -count=1`. Expected:
  PASS.
- [ ] **Step 5: Commit** with message `engine: workflow save gates (0107 §2, §4)`.

### Task 4: The transition core

**Files:**
- Create: `kernel/internal/engine/workflow.go`.
- Modify: `kernel/internal/engine/hookctx.go` (add `Transition`).
- Modify: the history writer on this branch (`engine/history.go:352 version`, `changeSet` at :85), adding a transition
  entry.
- Test: `kernel/internal/engine/workflow_test.go`.

**Interfaces:**
- Consumes: Task 1 types, Task 3 `o.inTransition`, `o.submit` (lifecycle.go:858), `o.cancel` (:1036), `o.lockLoad`
  (:620), `o.recordFlows` (flows.go:1100), `o.version`.
- Produces:

```go
type TransitionResult struct { Record store.Record; Held []store.Approval }
func (e *Engine) Transition(ctx context.Context, a Actor, model, name, transition string, values map[string]any) (*TransitionResult, error)
func (o *op) transition(m *meta.Model, name string, t *meta.Transition, values map[string]any, bySystem bool) (*TransitionResult, error)
func (e *Engine) Transitions(ctx context.Context, a Actor, model, name string) ([]AvailableTransition, error)
type AvailableTransition struct { Name, Label, To string; Fields, Require []string; Held, Primary bool }
func (h *HookCtx) Transition(model, name, transition string, values map[string]any) (store.Record, error) // bySystem=true
```

- History entries carry `changeSet.Transition *transitionChange{Name, From, To string}`, serialised as
  `"transition"`.

**Steps:**

- [ ] **Step 1: Write the failing tests** on the §1 example.

  | Test | Expectation |
  |---|---|
  | `TestTransitionHappyPath` | `ajukan` by the creator moves to `diperiksa`; a history entry has `transition.from=="draft"` |
  | `TestTransitionForbiddenRole` | `setujui` by `staff` gives 403 `transition_forbidden` |
  | `TestTransitionWrongFrom` | `setujui` from `draft` gives 409 `state_changed` with `Detail{"state":"draft"}` |
  | `TestTransitionUnknown` | gives 422 `unknown_transition` |
  | `TestTransitionCondition` | `setujui` with `total == 0` gives 422 `transition_condition` |
  | `TestTransitionRequire` | `tolak` without `alasan_tolak` gives 422 `transition_condition`; with it, the record has `alasan_tolak` set and is in `draft`, in one write |
  | `TestTransitionExtraValues` | `tolak` with `{"total":5}` gives 422 `field_not_allowed` |
  | `TestTransitionSubmits` | `setujui` (total ≤ 10 M) gives `docstatus==1`, a renamed record, `on_submit` hooks run, and the state is `disetujui` |
  | `TestTransitionCancels` | `batalkan` gives `docstatus==2`, `on_cancel` run |
  | `TestTransitionSubmittedNarrow` | 1→1 `lunas` via `HookCtx.Transition` changes only `state` (and `fields`) |
  | `TestTransitionAutoOnly` | `HookCtx.Transition` on `setujui` (not auto) gives 403 `transition_forbidden`; a person on `lunas` (auto, no roles) gives 403 |
  | `TestTransitionConcurrentOneWins` | two goroutines run `ajukan`: exactly one succeeds, the other gets 409 `state_changed`, and there is one history entry |
  | `TestTransitionsAvailable` | `Transitions` for `staff` in `draft` is `[ajukan]`; for `manager` in `diperiksa` it is `[setujui]` with `Held` true when the total is above the threshold |
  | `TestTransitionRowScope` | a record outside the caller's row scope gives 404 |
  | `TestTransitionEmitsEvent` | a flow `on: <model>.transitioned` with `if: event.to == "diperiksa"` runs once, and `event.from == "draft"` |

- [ ] **Step 2: Run them.** Run `go test ./internal/engine -run 'TestTransition' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement `o.transition` in the order of spec §3, steps 1–9.**
  - Under `o.inTransition`, write values and state first, through `o.update(..., authorize=false, guard=false)` for
    docstatus 0, or the narrow write for 1→1.
  - For 0→1, call `o.submit(model, name, false)`. For 1→2, call `o.cancel`.
  - Then call `o.version` with the transition entry, `o.event(m, rec, "transitioned")` and
    `o.recordFlows(m, before, rec, "transitioned")`, with `event.from`, `event.to` and `event.transition` added to the
    event vars where `recordFlows` builds them.
  - When `bySystem` and `o.inFlow`, skip `recordFlows` (spec §5: no chains).
  - Leave the approval hold (step 6) as a stub returning nil; Task 5 fills it.
- [ ] **Step 4: Verify.** Run the tests and the full `./internal/engine`. Expected: PASS.
- [ ] **Step 5: Commit** with message `engine: workflow transitions (0107 §3)`.

### Task 5: Approval holds on transitions

**Files:**
- Modify: `kernel/internal/engine/workflow.go` (step 6) and `kernel/internal/engine/approvals.go` (add a
  `case strings.HasPrefix(ap.Verb, "transition:")` in `runApproved` at :686).
- Test: `kernel/internal/engine/workflow_approval_test.go`.

**Interfaces:**
- Consumes: `o.hold` (approvals.go:287).
- Produces: held requests with `Verb == "transition:<name>"` and `Args == {"values": values}`.

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestTransitionHeldAboveThreshold` | `setujui` with total 20 M by a manager: `Held` has 1 pending request, the state is still `diperiksa`. `Approve` by a `direktur` moves it to `disetujui` with docstatus 1 |
  | `TestTransitionNotHeldBelow` | total 5 M passes at once |
  | `TestTransitionApprovalVoidedByEdit` | an edit by the checker while it is pending voids the request |
  | `TestTransitionApprovalVoidsWhenStateMoved` | a pending `setujui`, then another path moves the record to `draft` (`tolak` by the checker): `Approve` ends `void` with reason `state_changed`, and the record stays in `draft` |
  | `TestModelApprovalsStillHoldSubmit` | the model also has `approvals: [{on: submit, when: "total > 0", approvers:[direktur]}]`: a transition into `disetujui` is held by that policy, as for any submit |

- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement.**
  - Pass a synthetic `meta.Approval{Name: "transition:"+t.Name, On: "transition:"+t.Name, When: t.Approve.When, Approvers: t.Approve.Approvers, Label: t.Approve.Label}`
    to `o.hold`. Add a parameter, or a small `holdWith(policies []meta.Approval, ...)` that `hold` wraps.
  - `runApproved` looks up the transition and calls `ro.transition(..., bySystem=false)`. That runs as the requester,
    as 0007 does. It maps a `state_changed` refusal to voiding the request.
- [ ] **Step 4: Verify.** Run these tests and the existing `go test ./internal/engine -run 'Approv' -count=1`.
  Expected: PASS.
- [ ] **Step 5: Commit** with message `engine: approval holds on transitions (0107 §3.6)`.

### Task 6: Flows — the `transitioned` event and the `transition` step

**Files:**
- Modify:
  - `schema/0.5/flow.json` (a `transition` branch in `definitions.step.oneOf` at :53), then `make sync-schemas`;
  - `kernel/internal/meta/validate_ext.go` (`flowEvents` at :19 gains `transitioned`; `(v *validator) steps` at :267
    validates the step: the model has a workflow, and the transition exists and is `auto: true`);
  - `kernel/internal/changeset/risk.go:690` (`recordEvents`);
  - `tools/rangka_validate.py` (`FLOW_EVENTS` :836, `check_steps` :1624);
  - `kernel/internal/engine/flows.go` (`case "transition"` in `steps` at :589).
- Test: `kernel/internal/engine/workflow_flow_test.go`, plus validator cases in `broken-workflow`.

**Interfaces:**
- Step shape: `{transition: {model, name, to}}` or `{transition: {model, name, transition}}`. `to` resolves to the
  single `auto` transition from the current state to `to`. If there is none, or more than one, it is a flow error.

**Steps:**

- [ ] **Step 1: Write the failing tests.**
  - `TestFlowRunsAutoTransition`: a flow `on: payment_entry.submitted` with
    `transition: {model: purchase_request, name: "{{ record.against }}", to: dibayar}` moves the record from
    `disetujui` to `dibayar`.
  - `TestFlowRefusesManualTransition`: a flow runs `transition: setujui`. The flow errors and the payment submit rolls
    back.
  - `TestFlowTransitionNoChain`: a second flow `on: purchase_request.transitioned` does not run for the
    flow-initiated transition, but does run for a person's `ajukan`.
  - Validator codes `workflow_step_not_auto` and `workflow_step_unknown`.
- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement** the case by calling `r.o.transition(m, name, t, values, true)`. Templates resolve the way
  the `update` step resolves them (flows.go:742).
- [ ] **Step 4: Verify.** Run the tests and `make compare-python`. Expected: PASS and identical.
- [ ] **Step 5: Commit** with message `flows: transitioned event and transition step (0107 §5)`.

### Task 7: REST, meta and MCP

**Files:**
- Modify:
  - `kernel/internal/api/records.go:117` (`lifecycle`: a `transition` case reading `{transition, values}`; 202 via
    `writeHeld`, approvals.go:32);
  - `kernel/internal/api/server.go:213` area (register `GET /api/v1/r/{model}/{name}/transitions` before the
    `{verb}` route);
  - `kernel/internal/api/meta.go:74–110` (strip `workflow.transitions[].if` and `.approve.when` from the served raw);
  - `kernel/internal/mcp/mcp.go` (tools at :288, dispatch at :347; do not add `rangka_transition` to
    `assistantTools` at :263).
- Test: `kernel/internal/server/workflow_test.go` (HTTP level, like the existing server tests) and the MCP test
  beside the existing ones.

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestRESTTransition` | 200 with the record; 202 with the approval; 403 `transition_forbidden`; 409 `state_changed`; 422 `field_not_allowed`; 404 for a record outside the row scope |
  | `TestRESTTransitionsList` | the right names per role |
  | `TestMetaStripsWorkflowCEL` | `/api/v1/meta` has the transitions with no `if` and no `approve.when` |
  | `TestScopedTokenTransition` | a `secrets:host` token gets 403 `scope_limited` |
  | `TestMCPTransition` | both tools work for a person; `rangka_transition` is absent for the assistant |

- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement.** Handlers follow the `runAction` pattern (records.go:152), with errors through `fail`.
- [ ] **Step 4: Verify.** Run `go test ./internal/api ./internal/server ./internal/mcp -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** with message `api, mcp: transitions (0107 §6)`.

### Task 8: Change sets — risk and migration

**Files:**
- Modify: `kernel/internal/changeset/risk.go`. In `assessModel` (:458) and `assessOverlay` (:523), any change to
  `workflow` raises high, with the reason "workflow".
- Create: `kernel/internal/engine/workflow_migrate.go` (the load step) and a call from the reload path,
  `server.Reload` at `kernel/internal/server/server.go:635`, after DDL migrate.
- Modify: `kernel/internal/changeset/actions.go`. On preview and in `Apply` (:825, re-check at :903), count records
  per org whose workflow field (or docstatus, for a newly added workflow) has no state and no `migrate` entry. If any,
  refuse with 422 `workflow_state_in_use`. Also refuse a docstatus change of a state that has records.
- Test: `kernel/internal/changeset/workflow_test.go` and `kernel/internal/engine/workflow_migrate_test.go`.

**Interfaces:**
- Produces: `func (e *Engine) MigrateWorkflows(ctx context.Context) error`. It runs per org, one transaction per org,
  idempotently, and writes history entries `{transition: {from, to}, by: "workflow migration"}` with no events or
  flows.
- Produces: `func StatesInUse(ctx context.Context, q pg.Querier, model, field string) (map[string]int, error)` in
  `kernel/internal/store`. It counts across orgs, because the check guards metadata shared by the site.

**Steps:**

- [ ] **Step 1: Write the failing tests.**

  | Test | Expectation |
  |---|---|
  | `TestWorkflowChangeIsHighRisk` | a label change is assessed high |
  | `TestRemoveStateInUseRefused` | records in `diperiksa`, and a change set dropping it without `migrate`: preview gives 422 `workflow_state_in_use` |
  | `TestRemoveStateWithMigrate` | with `migrate: {diperiksa: draft}` it applies; after reload every such record is `draft` with one history entry each, and no flow ran |
  | `TestMigrateIdempotent` | running `MigrateWorkflows` twice changes nothing the second time |
  | `TestDocstatusChangeRefused` | changing `disetujui` to docstatus 0 while records are in it is refused |
  | `TestAddWorkflowNeedsMapping` | adding `workflow:` to a model with records is refused without `migrate.docstatus`, and fills states with it |

- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement.** The count runs as the system role with RLS bypassed only the way existing cross-org
  maintenance queries do it. Look for the pattern in `store` (e.g. number-scheme or uid backfill helpers) and reuse
  it.
- [ ] **Step 4: Verify.** Run `go test ./internal/changeset ./internal/engine ./internal/server -count=1`. Expected:
  PASS.
- [ ] **Step 5: Commit** with message `changeset: workflow risk, in-use check and migrate (0107 §8)`.

### Task 9: Process canvas

**Files:**
- Modify: `kernel/internal/canvas/graph.go`. When the model has a workflow, `(b *builder) lifecycle` (:421) builds
  nodes from `Workflow.States` and edges from `Transitions`, instead of `lifecycleField` (:411). Mark `label`,
  `roles` and `if` as editable scalar keys, so `canvas.Ops` (ops.go:37) can edit them.
- Test: `kernel/internal/canvas/workflow_test.go`.

**Steps:**

- [ ] **Step 1: Write the failing tests.**
  - `TestCanvasWorkflowGraph`: five state nodes and five transition edges with labels.
  - `TestCanvasWorkflowEditLabel`: an `Edit{Node: <setujui edge>, Key: "label", Value: "ACC"}` yields one op on the
    model file with the right `Base`, and `Assess` rates it high.
- [ ] **Step 2: Run them.** Expected: FAIL.
- [ ] **Step 3: Implement**, following the existing node and edge id scheme.
- [ ] **Step 4: Verify.** Run `go test ./internal/canvas ./internal/api -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** with message `canvas: workflow states and transitions (0107 §7)`.

### Task 10: Web app — form and list

**Files:**
- Create: `web/app/workflow.js`, holding pure helpers:
  - `stateOf(m, rec)`;
  - `lockedFields(m, rec, roles) -> Set`;
  - `transitionDialog(t) -> {fields, require}`.
- Modify:
  - `web/app/form.js`. In the button block at :671–700, when `m.workflow` is present, replace Ajukan/Batalkan with
    one button per entry from `GET …/transitions`. The primary is the first one or the `primary` one; the rest go in
    the ⋯ menu.
  - `web/app/form.js` also gets a state badge in the header, read-only rendering for locked fields with the note
    "Terkunci di tahap <label>", and a dialog for transitions with `fields`, where `require` is required.
  - `web/app/list.js`. In `useQuickFilters` (:320), treat the workflow field as a chip without `chip`/`in_list`, and
    allow it as the board column field (:90–96).
- Test: `web/app/test/workflow.test.js`, plus additions to `form.test.js` and `list.test.js`.

**Steps:**

- [ ] **Step 1: Write the failing tests.**
  - `lockedFields`: in `diperiksa` for `staff`, every field is locked; for `checker`, all but `catatan_periksa`.
  - The form renders the buttons `Setujui` and `Tolak` for a manager-plus-checker. `Tolak` opens a dialog with
    `alasan_tolak` required, and the submit sends `{transition:"tolak", values:{alasan_tolak}}`.
  - A 202 shows the existing waiting-approval note.
  - A 409 `state_changed` reloads the record and shows "Tahapnya sudah berubah, data dimuat ulang."
  - The list offers a state chip.
- [ ] **Step 2: Run them.** Run `node --test web/app/test/*.test.js`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** Run the same command. Expected: all pass.
- [ ] **Step 5: Commit** with message `web: workflow state, transitions and locks on the form; state filter (0107 §7)`.

### Task 11: End to end, and docs

**Files:**
- Modify: the test site used by `web/app/test_app.py`. Add a `purchase_request`-like model with the §1 workflow, a
  `payment_entry` with `against`, and the `lunas` flow. Follow how `test_invoice_needs_manager_approval` (:2485) gets
  its fixtures.
- Modify: `web/app/test_app.py` (add `test_workflow_purchase_request`).
- Modify: `docs/` reference for `.rk` keys (where `approvals:` is documented) and the contract's status line, to
  "implemented in rangka-os (<date>)".

**Steps:**

- [ ] **Step 1: Write the failing scenario.**
  1. The staff member creates and runs `Ajukan`.
  2. The checker runs `Tolak` with a reason; the record is back in Draft and the reason shows.
  3. The staff member runs `Ajukan` again.
  4. The manager runs `Setujui` on a total above 10 M, and it shows as waiting.
  5. The direktur approves; the state is Disetujui, and the record is renamed and submitted.
  6. A payment is submitted; the record shows Dibayar.
  7. The list's state chip filters to Dibayar.
- [ ] **Step 2: Run it.** Run `python3 web/app/test_app.py --width 1280 -k test_workflow_purchase_request`, then
  `--width 400`. Expected: FAIL before the fixtures, PASS after.
- [ ] **Step 3: Full verification.**
  - `go test -count=1 -timeout 30m ./...` in `kernel/`: everything passes except the known failures.
  - `make compare-python`: identical.
  - The web unit tests pass.
  - The full Playwright suite at 1280: compare any failures against the base commit and list them.
- [ ] **Step 4: Commit** with message `workflow e2e and docs (0107)`.

---

## After the plan

- Security review, then fix rounds until APPROVED, then a PR stacked on #426 ("Stacked on #426"), with `Closes #357`.
- rangka-apps adoption is a separate PR there: purchase request first, and moving `procurement.make_po` to
  `HookCtx.Transition`, after this merges.
