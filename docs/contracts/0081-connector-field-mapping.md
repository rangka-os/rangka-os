# 0081 Connector field mapping

Status: proposed (27 Nov 2026) · Owner of the change: rangka-os (schema, validators, kernel, Console) · Affects:
rangka-apps (modules may ship `mappings/`; flows may use `map:`), rangka-connectors (nothing: emit and output keys are
the source fields), rangka-ai (may propose `mappings/<name>.rk` like a company flow) · Builds on: 0002 (connector
runtime), 0015 (change sets from a screen), 0016 (site company files), 0033 (connector risk)

## Context

- A connector's trigger emits named fields (`emit:`) and its actions answer named fields (`output:`). A flow then
  copies them into a model: HubSpot `deal_modified` → `deal`, Moka `transaction_created` → `moka_transaction`. The
  copying is written by hand in `set:` blocks of flow `.rk` files, with value maps as CEL ternaries
  (`event.stage == 'closedwon' ? 'won' : ...`) and the upsert as `find` + `if` + `create` / `update`.
- The connector READMEs carry the same mapping as a table ("Mapping to the pipeline module"), which is what an owner
  or an implementer actually wants to read and adjust: which vendor field goes into which Rangka field, and which
  vendor stage or status becomes which Rangka option.
- Nobody but a flow author can change it today, and only by editing YAML. The Console and Zafdoz may write layers 4–6
  only through change sets (contracts.md "Layers"), so an adjustable mapping must be a file a change set can write.

## Decision

### 1. A mapping file (kind `mapping`, schema 0.5 `mapping.json`)

A module, an app or the site ships `mappings/<name>.rk`:

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/mapping.json
name: hubspot_deal
label: {id: Deal HubSpot ke peluang}
source: {connector: hubspot, trigger: deal_modified}   # or {connector: <c>, action: <a>}: the action's output
target: deal
key: x_hubspot_id                 # optional: the target field that finds the record again (upsert)
fields:
  x_hubspot_id: source.hubspot_id # target field: CEL over source (the event, or the action's output)
  deal_name: source.deal_name
  value: source.amount
  expected_close: source.close_date
  stage:                          # a value map: vendor value -> Rangka option
    from: source.stage
    values: {closedwon: won, closedlost: lost, appointmentscheduled: qualified}
    default: qualified
```

- **`source`**: exactly one of `trigger` (its `emit:` keys are the source fields) or `action` (its `output:` keys).
- **`target`**: a model. **`fields`**: target field → a CEL expression (a string), a literal number or true/false, or a
  value map `{from, values, default?}`. `from` is CEL; `values` keys are the vendor's values as text and their values
  are literal Rangka values (option values for a `select` field); `default` is literal too.
- **CEL scope**: `source` (the source object) and the usual globals (`today()`, `now()`, `user`, `org`, …), never a
  flow's variables (`event`, `doc`, earlier `as:`), so a mapping gives the same record in a flow and in a preview.
  An expression is at most 2,000 characters (schema). A source
  field the payload lacks is null (the kernel fills every declared source field and every `source.<f>` the pairs
  name), so a mapping needs no `'x' in event ? … : …` guards.
- **`key`**: a field the mapping fills; the record whose key field equals the mapped value is updated, else a new one
  is created. Without `key` every application creates a record.
- Where it lives: `modules/<m>/mappings/`, `apps/<a>/mappings/` and the site's `mappings/` (layer 4, like site
  `flows/`, contract 0016). A site mapping replaces a unit's mapping of the same name, so a company adjusts a module's
  mapping without editing the module (an upgrade never touches the site file). Two units shipping one name:
  `duplicate_mapping`, the first (modules first, by name) keeps it.

### 2. Applying a mapping: flow step `map:`

```yaml
on: hubspot.deal_modified
steps:
  - map: hubspot_deal   # a mapping name
    from: event         # optional, CEL: the source object (default event)
    as: deal            # optional: the record created or updated
```

1. Every expression is evaluated over `source` = the value of `from` (declared source fields missing from it are
   null). A failing expression fails the step, as a `set:` does.
2. A value map turns its `from` value to text and looks it up in `values`; no match gives `default`, and without
   `default` the field is left out (the step's line in the run says which value had no match). A null `from` is
   left out the same way.
3. A null value is left out (create: the field's default; update: the stored value stays).
4. With `key`: an empty key value fails the step (422 `mapping_key_empty`, fail closed like an empty idempotency
   key). Otherwise the target is read like a flow `find` (read permission, row scope, the flow read lock of
   contract 0025) for a record whose key field equals the value: found → `update` with the mapped fields (a
   submitted record refuses it, 409, as an `update:` step would); none → `create`.
5. Without `key`: `create`.
6. `as` holds the record, like `create`/`update`. The step line reads `map <name>: create|update <model> <name>`.

### 3. Validators (Go `rangka validate` and `tools/rangka_validate.py`, identical reports)

Per mapping file, modules and apps first (unit order, then name), then the site:

| Code | Level | When |
| --- | --- | --- |
| `schema` | error | `mapping.json` refuses the file |
| `name_mismatch` | error | `name` is not the file name |
| `duplicate_mapping` | error | a second unit ships the name |
| `unknown_connector`, `unknown_trigger`, `unknown_action` | error | the source does not exist (checked when connectors are loaded, like flows) |
| `unknown_model` | error | the target is not a model |
| `unknown_field` | error | a `fields` key or `key` that is not a field of the target (company overlay fields included) |
| `mapping_field_type` | error | the target field is a `table` or computed field, or a literal does not fit its type (text into a number field, a number or text into a check field, a number or true/false into a text, date, select or link field) |
| `mapping_source_field` | error | `source.<f>` names no `emit:` key of the trigger (no `output:` key of the action); not checked when the trigger has no `emit:` (the action no `output:`) |
| `mapping_option` | error | a value-map value, a `default` or a literal is not an option of a `select` target (overlay `options:` included) |
| `mapping_key` | error | `key` is not one of the mapping's `fields` |
| `mapping_key_unique` | warn | the key field is not `unique: true`: two records may share it, the first found is updated |
| `mapping_required` | error | a required target field with no `default` and no `compute` is not mapped (a create would fail) |
| `cel_syntax` | error | the usual paren and method checks on every expression |

In flows: a `map:` step naming no mapping is `unknown_mapping`; a `map:` step without `from:` in a flow whose `on:` is
not the mapping's trigger is `mapping_source_mismatch` (the event is not the source the mapping reads).

### 4. Change sets

- Path `mappings/<name>.rk` (site, layer 4) and `modules/<m>/mappings/<name>.rk`, `apps/<a>/mappings/<name>.rk`
  (layer 5, app authors). `changeset.json` path pattern extended.
- Risk: a mapping is rated as the `create:` it runs (contract 0045 §2b): **medium**, and **high** when it maps a
  money, stock, `set_once` or role-limited field of the target (company overlay fields included), when its target is
  a draft in invoicing, payments or stock, when its target cannot be resolved (fail closed), and when a site file
  replaces a unit's mapping with another `target`. Deleting is high (as any delete). Unit files follow the existing
  rule (a new one medium, editing one high).
- A flow's `map:` step is rated the same way in the flow's own risk (the change set's `mappings/<name>.rk` first, then
  the installed mapping; an unknown mapping is high; a `from:` that reads a field hidden from some roles is high, as a
  `set:` copying it would be), its `as:` holds the target, and it counts for the
  money-touching rule of contract 0033 §4 (Go and Python).

### 5. API

All under `/api/v1`, for callers with `meta.changesets.propose` (contract 0015 §1), else 403 `permission_denied`.

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/mappings` | `{data: [{name, label, file, app, source:{connector, trigger?, action?}, target, key, fields, used_by:[flow]}]}` of installed targets, sorted by name; `?connector=` filters |
| GET | `/mappings/{name}` | the entry plus `source_fields` (declared names, in file order), `target_fields` (`[{name, label, type, required, options?, money?}]`, writable fields only), `text` and `sha` (the file the Console bases a change on), `site_path` (`mappings/<name>.rk`) and `sample` (`{event, at}` of the newest `connector.event` audit entry of that trigger in the caller's org, or null) |
| POST | `/mappings/preview` | `{name?, mapping?, sample?}` → see below |

**Preview** runs a mapping without writing. `mapping` is a draft (the parsed file the Console is editing; `name`
otherwise picks an installed one). `sample` is the source object; without it the newest received event of the source
trigger is used (`sample_from: "last_event"`), else `{}` (`"none"`). The answer:

```json
{"sample": {...}, "sample_from": "body|last_event|none", "problems": [validator items for a draft],
 "values": {"stage": "won"}, "unmapped": [{"field": "stage", "value": "closedwon2"}],
 "action": "create|update", "match": "DEAL-00012|null", "record": {...}|null,
 "errors": [{field, code, message}], "warnings": [...]}
```

The kernel evaluates the values, finds the match by key and runs the create or update as the caller in a
transaction it always rolls back (as an import's dry run, contract 0012): `record` is what would be saved (computed
fields, naming of a draft), `errors` the 422 issues that would refuse it (rules, required, options). The key lookup
reads only records the caller may read, the record is checked against the caller's row scope like a client save, and
`record` leaves out the fields hidden from the caller (contract 0027). Like the records API's create, a link field may
name a record outside the caller's row scope (links are checked for existence in the organisation only), and computed
fields derived from it are returned; a preview shows no more than a create by the same caller would.

Limits: the request body is at most 256 KB (413 `body_too_large`); a sample list holds at most 1,000 items and a sample
text at most 64 KB, nested at most 32 levels (422 `sample_too_large`). All the expressions of one preview share one
work budget of 1,000,000 steps, charged one per node evaluated plus the size of every value built (a text's length / 64,
a list's or map's items); no value may exceed 1 MB of text or 100,000 items; past either, or once the request is
cancelled, the field fails with `mapping_eval`. The CEL parser refuses, for every caller, expressions over 100,000
characters and nesting deeper than 256 levels, a level being each nested expression (a parenthesis, a list or map
element, a call or method argument, an index, a conditional's branch, the whole expression) and each unary operator. An expression
that fails is an error item with code `mapping_eval` and no record. A draft with validator errors answers
`problems` and runs nothing. Nothing is audited; no flow, job or notification survives the rollback, and a notice a
record flow would send takes no rate slot.

### 6. Console (Lapis 3 · Konektor)

- The connector drawer lists the mappings whose source is that connector ("Pemetaan data"), each opening
  `#/mappings/<name>`.
- The mapping screen shows the source and target, the field pairs (Rangka field ← vendor field, or the expression),
  the value maps (vendor value → Rangka option, plus "Lainnya" for the default) and the key.
- **Ubah pemetaan** (for callers with `propose`): per pair choose a vendor field from the source's declared fields or
  write an expression; edit value-map rows (vendor value, Rangka option picked from the target's options) and the
  default; add or remove a pair from the target's writable fields.
- **Coba dengan contoh**: the preview of §5 on the last event or a pasted JSON sample, showing the record that would be
  saved and the problems in plain Indonesian.
- **Usulkan perubahan** writes the whole file to `mappings/<name>.rk` in the site (create, or replace with `base`) as a
  change set, then opens `#/changesets/<id>` for the normal validate → preview → approve → apply path.
- Demo mode: the same screen over a demo mapping; its preview evaluates plain `source.<f>` pairs and value maps only.

## Phase 2 (not in this contract)

- Creating a new mapping from the Console, and generating one from a connector README's mapping table.
- Child rows (`table` targets: a line per vendor item, the Moka checkouts) and links resolved by lookup
  (`customer` from a vendor email: a `lookup: {model, where}` pair).
- Mapping the other way (Rangka record → action `input:`), for outbound sync such as HubSpot upserts.
- Action outputs reaching flows: `call:` is queued (0002 §A.3), so today an action source is applied only where a flow
  holds such an object (`from:`) or in a preview.
- Moving the rangka-apps flows that copy connector fields by hand onto mappings (owner: rangka-apps).

## Tests

- `internal/meta/mapping_test.go`: load from units and site (site replaces), every validator code, flow `map:` codes.
- `testdata/mappings` and `testdata/broken-mappings` in `make compare-python` (Go = Python).
- `internal/engine/mapping_test.go`: create, update by key, value maps and default, null left out, empty key refused,
  preview rolls back and reports issues.
- `internal/changeset`: layer and risk of `mappings/` paths.
- `internal/server/mappings_test.go`: list, detail with sample from the last event, preview (draft problems, record,
  no write), 403 without propose.
- `web/console/test_console.py`: the connector drawer lists the mapping, the screen renders, editing a value map and
  proposing creates a change set (demo).
