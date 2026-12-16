# 0156 Extension points between apps

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both validators,
registry, engine, process canvas, catalogue, web app) · Affects: rangka-apps (a module or app may declare `extends:` on
its flows and scripts; nothing changes for a unit without it), rangka-ai (Zafdoz reads extensions in the canvas graph
and the catalogue) · Builds on: 0001 (modules and apps, `requires`/`optional`), 0014 (process canvas), 0032 (free
module composition), 0036 (catalogue in the platform), 0049 (company overlays), 0108 (sandboxed scripts), 0116
(`changed` and `date` flows), 0117 (flow steps, `run_flow`), 0139 (flow actions) · Issue: rangka-os/rangka-os#367
(epic #335)

## Context

- A module adds behaviour to its own models with flows (`on: <model>.<event>`) and scripts (`model:` + `on:`). Nothing
  stops it from writing `on: sales_invoice.submitted` for another module's model, but nothing declares it either: the
  flow runs among that model's own flows by file name, a rename of a flow reorders postings, two apps that both post
  on the same event cannot say which goes first, and the validator does not check that the module depends on the
  model's module at all.
- An overlay (`custom/<model>.rk`, 0049) is the company's tool for one site. It is not how an app ships a tax
  posting on another app's invoice.
- The canvas (0014) and the catalogue (0036) cannot tell "flows of this model" from "behaviour other apps add to it",
  so an owner cannot see what installing a module changes in documents they already use.

## Decision

### 1. `extends:` on a flow or a script

A flow or a script of a module, an app or the site company module names the other unit's model event it extends.
`extends:` replaces `on:` in a flow and `model:` + `on:` in a script:

```yaml
# modules/pajak/flows/ppn_faktur.rk
name: ppn_faktur
label: {id: Catat PPN keluaran}
extends: sales_invoice.submitted     # <model>.<event>
after: [accounting]                  # optional: units whose extensions of this event run first
before: [loyalty]                    # optional: units whose extensions of this event run after this one
steps:
  - {create: tax_entry, set: {invoice: event.name, amount: event.tax_amount}}
```

```yaml
# modules/kredit/scripts/cek_limit.rk
script: cek_limit
extends: sales_order.validate
runs: [form, server]
```

| Key | Meaning |
|---|---|
| `extends` | `<model>.<event>`. A flow extends `created`, `updated`, `submitted`, `cancelled`, `deleted` or `transitioned`; a script extends `before_save`, `validate`, `after_save`, `after_submit` or `after_cancel`. |
| `after` | Up to 20 module or app names. This extension runs after every extension of the same event from those units. |
| `before` | Up to 20 module or app names. This extension runs before every extension of the same event from those units. |

- Everything else is the flow or the script as before: the event shape and `if:` of an `on:` flow, a script's
  handler named after the event (`function validate(doc, ctx)`), `runs:`, `async:`, `limits:`, identity (the writer),
  failure (0108 §6), logs, disable switch.
- `changed` and `date` are not extension points: a `changed` flow runs once per record and write whatever events it
  collapses (0116 §1), and a `date` flow runs from the scheduler outside any write, so neither has an order to keep.
  Form events, `api` and `schedule` scripts are not record events.

### 2. Who may extend what

- **Another unit's model, which the extending unit requires.** A module or a 0.4 app may extend models of the
  units in its `requires:` or `optional:`; an app those in its `modules:` or `optional:`. Not transitively: a unit
  that extends `sales_invoice` names the module that owns it.
- **Not its own model.** A unit uses `on:` for its own models' events.
- **The site company module** may extend any installed unit's model: it already sees them all (0016), and it orders
  itself against the units it names.
- **Only when installed.** An extension runs when its own unit is installed and the model's unit is installed. An
  extension of an `optional:` module's model is inert on a site without that module; the same file works on both.

### 3. Run order

For one write of one record and one event:

1. The event's own flows (`on: <model>.<event>`, whichever unit declares them) by file name, as today; for a script
   event, the model's own scripts (`model:` + `on:`) by name, as today.
2. Then the extensions of that event, in declared order:
   - an extension whose `after:` names unit U runs after every extension of U on this event; one whose `before:`
     names U runs before them;
   - otherwise (no constraint between two extensions) the smaller unit name goes first, then the smaller file name;
   - a unit named in `after:`/`before:` that is not installed, or does not extend this event, adds nothing;
     extensions of one unit are ordered by file name, never by `after:`/`before:`.
3. A `changed` flow runs after them, as before (0116).

Every extension runs in the write's transaction like any flow or synchronous script: a `validate` script that refuses,
a flow step that fails or a script that throws ends the write, and the extensions after it do not run. An `async:`
`after_*` script is queued in its place in the order (0108 §6).

`before_save` extensions see the patches of the scripts before them, so a later extension reads the record as the
earlier ones left it; `validate` extensions see the record as it will be saved. The web form runs the
`runs: [form, server]` extensions after the model's own form scripts, in the same order.

### 4. Validator (Go and Python alike, `make compare-python` identical)

| Code | Level | When |
|---|---|---|
| `extends_target` | error | `extends:` is not `<model>.<event>`, the model is unknown, or it is a child table |
| `extends_event` | error | the event is not one the file's kind may extend (§1), or a flow extends `submitted`/`cancelled` of a model that is not submittable |
| `extends_on` | error | a flow has `extends:` with `on:` or `schedule:`; a script has `extends:` with `model:` or `on:` |
| `extends_own` | error | the model is the extending unit's own |
| `extends_requires` | error | the model's unit is not in the extending unit's `requires:`/`modules:`/`optional:` (the site is exempt) |
| `extends_order` | error | `after:`/`before:` without `extends:`, naming no module or app, naming the file's own unit, or naming one unit on both sides |
| `extends_cycle` | error | the `after:`/`before:` of one event's extensions form a cycle; every extension in it is reported |
| `extends_called` | error | a `run_flow:` step or a flow action (0139) names an extension flow: it runs on its event only |

- The cycle check reads every unit in the catalogue, installed or not: a pair of modules that only form a cycle on a
  site that installs both is refused before any site does.
- A script without `on:` and without `extends:` is still `schema` `'on' is a required property`; the schema lists
  `on` as optional so that `extends:` can stand in for it.
- The script checks (`script_on`, `script_handler`, `script_model`, the form keys) read an extension script with the
  `model:` and `on:` its `extends:` names; the flow checks (`trigger_key_misplaced`, `map:` steps reading their event)
  read an extension flow with its `extends:` as `on:`. So `fields:` on an extension flow is `trigger_key_misplaced`,
  and `extends: customer.after_submit` on a model that is not submittable is `script_on`.

### 5. Process canvas (0014)

- The main or `models:` model of a stage gets the extensions that run on it (installed only, §2), grouped by event in
  write order (`before_save`, `validate`, then the flow events, then `after_*`) and in run order within an event.
- An extension flow is drawn as a flow (trigger, guard, steps; its trigger's detail is `<model>.<event>`). An extension
  script is a trigger node (source `<unit prefix>/scripts/<name>.rk#/`) and one action node (`script <name>`, labelled
  with the script's label or "Pemeriksaan tambahan", "Isian tambahan", "Langkah tambahan").
- The trigger node of each carries `extension`:
  `{unit, unit_title, event, order, of, after, before}` (`order` 1-based in its event, `of` the count).
- Consecutive extensions of one event are joined by an edge of kind `extension`, from one's trigger to the next's.
- The web app's owner view lists an extension among the stage's "Berjalan sendiri" rows with "Tambahan dari
  <unit title> · ke-2 dari 3", and its panel says which unit added it and where it runs in the order.

### 6. Catalogue (0036)

- `GET /api/v1/catalogue` module and app entries gain:
  - `extends`: the unit's extensions, installed or not, `[{kind, name, model, model_label, event, after, before}]`;
  - `extended_by`: the installed extensions of other units on this unit's models, by event in run order,
    `[{unit, kind, name, model, event}]`.
- MCP `rangka_catalogue` (meta `Catalogue`) gains the same `extends` on each app and module entry, empty lists left out.
- The web app's catalogue detail shows "Memperluas" (the model labels and events, in plain words) and "Diperluas
  oleh" (the units' titles) when there are any.

## Decisions made for this contract

1. **A key on the files that already add behaviour, not a new file kind.** Flows already post and scripts already
   validate; an extension is one of them aimed at another unit's event. A new `extensions/` kind would repeat their
   keys and their runtimes.
2. **`extends:` replaces `on:` (and a script's `model:`).** One trigger key per file: a file is either an event of its
   own unit or an extension, and the validator refuses both together (`extends_on`). Inside the kernel the extension
   carries the same `<model>.<event>` as an `on:` flow, so everything that reads a flow's trigger (the event shape,
   the canvas sentence, the OpenAPI description, the refusal of `run_flow` and flow actions) works unchanged.
3. **Order by `after:`/`before:` between units, not a number.** Apps are written by different people at different
   times; a number says nothing about why, collides, and needs renumbering when a third app arrives. Naming the unit
   states the dependency ("post tax after the journal"). Ties fall to unit then file name, so the order never depends
   on load order or a map.
4. **Own flows and scripts first, extensions after.** The model's own module keeps its behaviour and its order exactly
   as today; extensions build on what the owner did (a tax posting after the invoice's own posting). An `on:` flow on
   another unit's model, written before this contract, keeps running where it ran.
5. **Direct dependency, not transitive.** The issue asks for `requires` checks: a module that posts on an invoice must
   say it needs the invoicing module, so installing it installs that module (0001), and an `optional:` dependency is
   the declared way to extend "when it is there".
6. **Cycles are refused across the whole catalogue**, not per site: the kernel would otherwise run a cyclic set in
   name order on one site and refuse it on another. If one slips through (a unit from a package index), the kernel
   runs the extensions in the cycle last, by unit then name, and the validator names them.
7. **`changed` and `date` are not extensible** (§1); an app that needs them writes an `on:` flow, as before.
8. **Extension flows are never called.** `run_flow` and flow actions run only flows without a trigger (0117 §4, 0139
   §5); an extension has one.

## Not in this contract

- Extending connector events (`on: <connector>.<trigger>`), schedules, or another unit's actions and approvals.
- A unit declaring which of its events others may extend (every event of §1 is open to units that require it).
- Ordering an extension between the owner's own flows.

## Consequences

- An app can add a validation or a posting to another app's document, in an order other apps can rely on, without an
  overlay and without a kernel release.
- Installing a module shows, in the catalogue and the canvas, what it adds to documents already in use.
- A site without `extends:` behaves exactly as before: own flows and scripts run in the same order, and the order of
  every write is computed from the same registry lists as before plus an empty extension list.

## Tests

- Validator fixtures `testdata/extends` (valid: two modules ordered by `after:`/`before:`, an `optional:` module, an
  app's glue flow, the site, a `runs: [form, server]` validate script) and `testdata/broken-extends` (every code of §4,
  plus `trigger_key_misplaced`, `script_on` and `script_handler` read through `extends:`); golden
  `testdata/broken-extends.expected.txt`; both in `make compare-python`.
- Meta (`internal/meta/extends_test.go`): parse, order (after, before, a unit's several extensions, absent and own
  units, chains, cycles), only-when-installed, `ScriptsOn` and `FormScripts` order.
- Kernel (DB, `internal/server/extends_test.go`): two apps extending `customer.created` with flows run in declared
  order (crm `after: [sales]` runs after sales although its name sorts first) after the model's own flow; two
  `validate` extensions refuse in declared order (the first refusal is the one returned) and two `before_save`
  extensions chain their patches; an extension of an uninstalled unit does not run; the canvas graph carries the
  extension nodes, their order and the `extension` edge; the catalogue lists `extends` and `extended_by`.
- Web: node tests of the story rows and the catalogue rows; Playwright: the canvas stage panel and the catalogue
  drawer show the extension.
