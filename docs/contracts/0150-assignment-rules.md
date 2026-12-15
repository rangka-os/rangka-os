# 0150 Assignment rules

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both
validators, engine, store, web app form) · Affects: rangka-apps (models and company overlays may declare `assign:`;
nothing changes for a model without it), rangka-ai (Zafdoz may write `assign:` through change sets) · Builds on: 0010
(row scope), 0049 (company overlays), 0066 (notices), 0107 (workflow transitions), 0113 (assignments and Tugas saya),
0116 (`changed` flows: what a write is) · Issue: rangka-os/rangka-os#355 (epic #333)

## Context

- Leads, complaints and service requests are handed out by hand: someone opens the list each morning and tells each
  person what is theirs. 0113 gave records an assignee and every person a Tugas saya inbox, but only a person (or the
  assistant) can assign.
- A flow could assign if it had an `assign` step, but "the next person in turn" needs state that survives between
  records and must not hand two records to the same person when two arrive at the same moment. Authors would each
  build that with a counter record, and get it wrong under concurrency.
- Outlets matter: a complaint from the Dago outlet must go to someone who works at Dago (0010 §5).

## Decision

### 1. `assign:` on a model

```yaml
assign:
  - name: complaint_cs
    label: {id: Keluhan ke tim CS}      # optional; shown as who assigned it
    if: category == 'complaint'          # optional CEL on the record; absent = always
    role: customer_service               # or members: [...]; exactly one of the two
    strategy: round_robin                # round_robin (default) | least_open
    unassign_if: status == 'closed'      # optional CEL on the record
    due_days: 2                          # optional: the due date is today + due_days (0 = today)
```

| Key | Meaning |
|---|---|
| `name` | Required. Unique among the model's rules (the overlay's included). Keys the round-robin turn (§3). |
| `label` | Optional label. The assignment's "assigned by" reads "Aturan <label>" (else "Aturan <name>"), and its note is the label's text. |
| `if` | Optional CEL over the record's fields, as an approval's `when:` (fields by name, `user`, `org`, `today()`, ...). |
| `role` | A role. The candidates are the organisation's members holding it, in the order they joined (`rk_members` user id). |
| `members` | 1 to 50 e-mail addresses, in turn order. An address that is not a member of the organisation is skipped. |
| `strategy` | `round_robin`: the next candidate after the one this rule picked last. `least_open`: the candidate with the fewest open assignments on this model; a tie goes to the next in turn. |
| `unassign_if` | Optional CEL. When it holds after a write, the open assignments this rule made on the record are cancelled (§2). |
| `due_days` | Optional whole number 0 to 365. Without it the assignment has no due date. |

- **The model is the file's.** A rule lives in the model it assigns (or in the company overlay of that model,
  `custom/<model>.rk`, where its rules are appended after the app's, as `approvals:` are, 0049). A rule therefore never
  names a model of its own.
- A model declares at most 20 rules. Rules are not allowed on a child model (`is_child: true`): its rows are assigned
  with their document.
- An app ships rules with `role:`; a company names its people with `members:` in its overlay or its own models.

### 2. When a rule runs

Rules run in the transaction of every write to a stored record: `created`, `updated`, `submitted`, `cancelled` and
`transitioned` (0107), whoever writes (a person, an import, a flow step, a script, the system). A delete runs none.
Each write evaluates every rule of the model, in declared order (the app's first, then the overlay's):

1. **Unassign.** When `unassign_if` holds on the record after the write, every open assignment this rule made on the
   record is cancelled (`closed_by` `system`). Nothing else happens for that rule on this write.
2. **Assign.** When `if` holds after the write and did not hold before it (a create has no before), and the record has
   no open assignment from this rule, the rule picks a candidate (§3) and assigns the record to them as 0113 §1 stores
   it: `assigned_by` = `rule:<name>`, `by_kind` = `rule`, `due_on` from `due_days`, `note` = the label's text.

- **Edge-triggered.** A rule assigns when a record *starts* matching, not on every save of a matching record: a task
  marked done stays done when the record is edited again. A record that stops matching and matches again (a complaint
  reopened) is assigned again.
- A candidate is a member who may **read** the record: the model's read permission with its `if:` and the member's
  row scope (outlets, 0010 §5), the same check as a person assigning (0113 §2). A member who works only at another
  outlet is never picked. Integration keys' service users are never candidates.
- No candidate may read the record: nothing is assigned, and the rule's turn does not move. An `assignment.rule_skipped`
  audit entry names the rule and the record, so an owner can see why a complaint stayed unassigned.
- A person who already has an open assignment on the record (given by hand) is not picked again by the rule: the
  next candidate is.
- An error in `if` or `unassign_if` (a CEL error at run time) counts as false, is logged and audited as
  `assignment.rule_error` (once per write); the write itself is never refused by a rule.
- The rate limits of 0113 §4 are for people and the assistant. Rule assignments do not count against them.

### 3. Turns are race-safe

```sql
create table rk_assign_turns (
  org_id     text not null,
  model      text not null,
  rule       text not null,
  last_user  bigint,                -- the rk_users id this rule picked last; null before the first pick
  picks      bigint not null default 0,
  updated_at timestamptz not null default now(),
  primary key (org_id, model, rule)
);
```

- Picking takes the rule's row **for update** (inserted first when missing, `on conflict do nothing`), so two records
  created at the same moment by two requests pick one after the other: the second waits for the first transaction and
  sees its pick. A rolled-back write gives its turn back with it.
- `round_robin` takes the first eligible candidate after `last_user` in turn order, wrapping around. When `last_user` is
  no longer a candidate, a role's turn goes on with the first member whose user id is after theirs, and a `members:`
  list starts again at its first address.
- `least_open` counts the eligible candidates' open assignments on the model (any assigner) under the same row lock,
  so concurrent picks see each other's rows.
- Row-level security per org, like `rk_assignments`. `rename_model` moves the rows; a model purge deletes them.

### 4. Notices and audit

- The assignee gets `kernel.assignment.assigned` as for a person's assignment (0113 §5), titled "Aturan <label>
  menugaskanmu di <record>". It counts against its own **auto** budget (60 a minute per organisation, shared with the
  follow notices of 0151), so an import of a thousand complaints never drops a person's mention or an approval request.
- Audit kinds: `assignment.added` (data `kind: rule`, `rule`), `assignment.cancelled` for an unassign, and
  `assignment.rule_skipped`, `assignment.rule_error`.
- Who may close a rule's assignment is 0113 §2 unchanged: the assignee marks it done; only the owner cancels or edits
  it (nobody is "the person who assigned").

### 5. Validator (Go and Python alike, `make compare-python` identical)

| Code | Level | When |
|---|---|---|
| `assign_target` | error | A rule has neither `role` nor `members`, or both |
| `duplicate_assign_rule` | error | Two rules of a model (an overlay's included) share a name |
| `assign_child` | error | `assign:` on a child model |
| `unknown_role` | warn | `role` has no file in `roles/` |
| `unknown_field` and the other CEL codes | error | in `if` and `unassign_if`, as for any record expression |

The schema bounds the rest: the strategy names, `due_days` 0 to 365, 1 to 50 distinct addresses, 20 rules.

### 6. Web app

Nothing new to learn: a rule's assignment shows in the record's Tugas section and in Tugas saya like any other, with
"Aturan Keluhan ke tim CS" as who assigned it.

## Decisions made for this contract

1. **A model key, not a file kind.** The issue lists "model" as part of a rule; a rule sits in its model's file (or the
   company overlay of it), so the model is never misspelled and an app upgrade carries its rules with it.
2. **Built on 0113.** A rule writes ordinary `rk_assignments` rows; Tugas saya, the notices, done and cancel, the
   submit move, the delete step and a leaving member's cancelled tasks all apply without a second mechanism.
3. **Edge-triggered assignment, level-triggered unassignment** (§2), so a task closed by hand is not reopened by the
   next edit, and a record that reaches its end state always drops the rule's open task.
4. **The turn is a locked row, not an advisory lock.** A row lock waits instead of failing, survives connection
   pooling, keeps `last_user` and the pick in one place and is released with the transaction.
5. **Candidates must be able to read the record**, the outlet scope included, which is what "respects outlet scope"
   means for a member with outlets and for a role with a row scope.
6. **Rule assignments have their own notice budget**, shared with follow notices: both are written by the kernel on
   behalf of everyone's writes and can come in bulk.
7. **`due_days`, not a date expression**, keeps the due date out of CEL and inside the 0113 date rules.

## Not in this contract

- Assigning from a flow step; weighting people or capping their open tasks; working hours and leave.
- Reassigning when the assignee loses read access later (their task stays until someone cancels it).

## Consequences

- A business routes leads and complaints by declaring who handles them; nobody hands them out each morning.
- Every write to a model with rules reads its rules' open assignments and, on a match, locks one turn row: a model
  without `assign:` does no extra work.

## Tests

- Validator fixtures (`broken-apps`): `assign_target`, `duplicate_assign_rule`, `assign_child`, `unknown_role`,
  `unknown_field` in `if`; goldens regenerated; `make compare-python`.
- Kernel (DB, `internal/server/assignrules_test.go`): round-robin fairness across three members, sequential and with
  concurrent creates (each gets the same number); `least_open`; outlet scope (a member of another outlet is never
  picked; nothing assigned and audited when nobody may read); edge-triggered on update (no re-assign after done, again
  after leaving and re-entering the condition); `unassign_if` cancels; an `if` that fails at run time is audited; the
  notice, its title and its auto budget slot. Backup (`internal/backup/follow_share_test.go`): archives carry the turns.
