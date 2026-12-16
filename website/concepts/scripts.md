# Scripts

A script is a small piece of JavaScript the kernel runs when declaring cannot express the logic: one validation, one
computed value, one small endpoint or one nightly job. Declare first: a rule, a flow, a `stock:` block or a workflow
is easier to review and needs no code. Use a script only when none of them fits.

Scripts are contract [0108](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0108-sandboxed-scripts.md).
Server scripts were built with [#364](https://github.com/rangka-os/rangka-os/issues/364), and form scripts, which run
in the web app's form, with [#365](https://github.com/rangka-os/rangka-os/issues/365).

## Two files

A script is a manifest and its code, in an app, a module or the site:

```
scripts/cek_tanggal_kirim.rk
scripts/cek_tanggal_kirim.js
```

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/script.json
script: cek_tanggal_kirim
model: sales_order          # required except for api and schedule
on: validate                # before_save | validate | after_save | after_submit | after_cancel | api | schedule
                            # | form_load | form_change | form_button (the form only)
runs: [form, server]        # validate and before_save only; default [server]
async: false                # after_* only: true runs it from the queue
run_as: script_rekap        # api and schedule only: the role the script runs as
schedule: "0 2 * * *"       # schedule only
fields: [currency]          # form_change only: the fields whose change runs it (absent: any field)
button: {label: {id: Ambil kurs}, call: kurs_hari_ini}   # form_button only: call an api script, or action: an action
limits: { cpu_ms: 100 }     # optional: may only lower the kernel limits
```

The `.js` file defines one function named after `on`:

```js
function validate(doc, ctx) {
  if (doc.tgl_kirim < doc.tgl_pesan && !rk.get("customer", doc.customer).vip) {
    return { error: "Tanggal kirim harus sesudah tanggal pesan.", field: "tgl_kirim" };
  }
}
```

| `on` | When | Gets | Returns |
|---|---|---|---|
| `before_save` | a person saves a record, before the model's checks | the record about to be saved | field values to set, or `{error, field}` |
| `validate` | after the model's checks passed, on save and on submit | the record as it will be saved | nothing, `{error, field}` or a list of them |
| `after_save`, `after_submit`, `after_cancel` | after the write, in the same transaction (or from the queue with `async: true`) | the saved record; `ctx.before` | nothing |
| `api` | `POST /api/v1/m/<name>` | the JSON body | a JSON value |
| `schedule` | on its cron, from the scheduler | nothing | nothing |
| `form_load` | the form opens, in the person's browser | the record on the form | nothing (it acts through `form.*`) |
| `form_change` | the person changes a field (one of `fields:`) | the record; `ctx.field`, `ctx.value` | nothing |
| `form_button` | the person presses the script's button | the record; `ctx.phase`, and after its call `ctx.reply` or `ctx.error` | the body of the button's call, or `false` to stop |

`ctx` carries `run_id` (stable across retries of one queued run, so a script can make itself idempotent), `script`,
`on`, `model`, `before` and, for `api`, `caller`. The form events never run on the server.

An app's script can also check or fill another app's document: `extends: <model>.<event>` replaces `model:` and
`on:` (`before_save`, `validate`, `after_save`, `after_submit` or `after_cancel` of a model of a unit the app
requires). It runs after the model's own scripts of that event, in the order `after:` and `before:` declare between
units ([contract 0156](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0156-extension-points-between-apps.md)).

```yaml
script: cek_limit
extends: sales_order.validate
after: [pajak]
runs: [form, server]
```

## What a script can call

Every call goes through the engine as the script's identity: grants, row scope, field visibility, rules and the
record's transaction.

| Call | Notes |
|---|---|
| `rk.get(model, name)` | The record, or `null` when it does not exist or the identity may not read it |
| `rk.find(model, filter, {fields, limit, order})` | `filter` is CEL; `limit` defaults to 50, at most 200 |
| `rk.create(model, values)`, `rk.update(model, name, values)` | Full engine writes. A refused write ends the run |
| `rk.transition(model, name, transition, values)` | `auto: true` transitions only, never one that submits or cancels |
| `rk.notify(to, title, body)` | `to` is `owner`, a role or a member's e-mail (or a list); at most 20 per run |
| `rk.connector(name, action, args)` | `after_*`, `api` and `schedule` only; the connector's own policy applies |
| `rk.now()`, `rk.user()`, `rk.org()`, `rk.tz()` | `rk.tz()` is `{name, offset_minutes}` of the business's zone; `Date` is UTC |
| `rk.log(...)`, `console.log(...)` | Into the run log (in the form: the browser's developer console) |
| `form.set`, `form.hide`, `form.require`, `form.readonly`, `form.options`, `form.message` | Form events only; see below |

A script never runs SQL, submits, cancels or amends, writes a ledger (an `append_only` model) or a workflow field,
reads another organisation, or builds code at runtime (`eval` and `Function` do not exist). A script that also runs in
the form (`runs: [form, server]`) calls only `rk.get`, `rk.find`, `rk.now`, `rk.user`, `rk.org`, `rk.tz` and `rk.log`.

## In the form

The web app runs a model's form scripts in the person's browser: the form events, and `validate` or `before_save`
scripts with `runs: [form, server]`. They run in a dedicated Web Worker, in a fresh instance of the same engine the
kernel runs (`/app/rkqjs.wasm` is the kernel's own build), so a check gives the same answer in the form and on the
server.

- **A `runs: [form, server]` check** runs a moment after the person stops typing. Its `{error, field}` shows under the
  field, and the save is refused by the server with the same words. Like every hint in the form it never blocks a
  save: form scripts are never trusted, the server checks everything again. A `before_save` patch is applied by the
  server.
- **`form_load`** runs when the form opens, **`form_change`** after the person changes a field, and **`form_button`**
  is a button beside the form's own. A button with `call:` sends the handler's answer to that `api` script (with the
  person's session; the caller still needs the `call` grant) and runs the handler again with `ctx.reply`, or with
  `ctx.error` when it was refused. With `action:` it runs one of the model's actions on the saved record.

```js
function form_button(doc, ctx) {
  if (ctx.reply) { form.set("kurs", ctx.reply.rate); form.message("Kurs diperbarui.", "ok"); return; }
  return { currency: doc.currency };   // the body of POST /api/v1/m/kurs_hari_ini
}
```

`form.*` only narrows what the form already allows:

| Call | Does |
|---|---|
| `form.set(field, value)` | Sets a field the person can change now, as if typed (it does not run `form_change` again) |
| `form.hide(field, on = true)` | Hides a field; `false` undoes a script's hide, never what the form itself hides |
| `form.readonly(field, on = true)` | Makes a field read only in the form |
| `form.require(field, on = true)` | Marks a field the person can change as required (a hint; the server does not enforce it) |
| `form.options(field, values)` | Shows only some of a select field's own options; `null` shows them all again |
| `form.message(text, tone)` | One message per script above the form; `tone` is `info`, `warn`, `bad` or `ok`; `""` clears it |

A field the person cannot see is not on the form for a script either, and a call that is not allowed throws an error
the script may catch.

**What the browser hands a script.** The record as the form holds it (keys in alphabetical order, as on the server;
passwords left out), the records it reads, the person's id, name, roles and outlets, the organisation and its time
zone. `rk.get` and `rk.find` read through the person's own session: the first time a script reads a record or a list,
the form loads it and runs the script again from the start with it. The Worker itself has no network, storage or
session token, and the script's engine sees none of the Worker either.

**Offline.** The engine and the scripts are kept on the device with the app, so a script that only works on the form
(hiding, messages, values from the record itself) runs without a connection. One that needs a record the device has
never seen shows nothing then; the server decides on save.

Form scripts reach the browser of everyone who may read the model, as any code a browser runs does. A script the owner
switched off is not sent to the form.

## Identity

- **Event scripts** run as the person or token whose save triggered them, and only for their saves: the writes of
  flows, Go hooks, the kernel and other scripts start no scripts.
- **`api` and `schedule` scripts** run as their `run_as` role, recorded as `script:<name> (run_as <role>)`. The role
  may not be owner or head office, nor inherit them.
- **Async runs** run as the person who saved, with the roles they have when the run starts; a person removed meanwhile
  fails the run with `actor_gone`.

Who may call an `api` script is granted in `system.rk`:

```yaml
scripts:
  grants:
    - {role: kasir, call: [rekap_penjualan]}
```

## Limits

| Kind | CPU | Memory | `rk.*` calls | Rows read |
|---|---|---|---|---|
| `before_save`, `validate` | 200 ms | 16 MB | 50 | 2,000 |
| `after_*` | 1 s | 32 MB | 200 | 10,000 |
| `api` | 2 s | 32 MB | 200 | 10,000 |
| `schedule` | 10 s, from the tick's budget | 64 MB | 1,000 | 50,000 |
| in the form, per event | 100 ms | 16 MB | 20 | 1,000 |

The form's row applies to the form events and to a `runs: [form, server]` check while it runs in the browser. One
script's runs for one event (including the runs after it loaded what it read) share the 100 ms. Inside the Worker the
engine cuts at the budget; the page stops a Worker that does not answer in time and starts a new one.

CPU counts the script's own time, not time inside `rk.*` calls. One call's arguments are at most 64 KiB, a reply at
most 1 MiB, a script file at most 256 KiB, an `api` request body 256 KiB and its answer 1 MiB. A run past a limit ends
with `script_limit` and its kind.

## Failure

A synchronous script that refuses, throws or hits a limit fails the save: the answer is `422 script_failed` with
`script`, `message`, and `field`, `line` and `errors` when known, and the whole transaction rolls back. The form shows
each error on its field.

An `async: true` run is queued in the save's transaction and runs from the queue (in request-only mode, from
`POST /_rangka/tick`): at least once, retried after 1 minute, 10 minutes and 1 hour, then given up with a notice to the
owner. A `schedule` slot runs once; the next slot is its retry.

The owner can switch a script off from its page in the Console (Skrip), without a change set: it is skipped from the
next call on. Switching it on again takes a change set that touches the script's files. A script that throws or hits a
limit on more than half of its last 20 runs raises a notice to the owner; the kernel never switches it off itself.
A run that throws or hits a limit is also an entry of the error log (source `script`), with the request id of what ran
it; a script's own refusal is an answer, not an error.

## Where scripts run, and where they do not

`before_save` and `validate` run on every save a person (or a token) makes: a form, the REST API, an inline or bulk
edit (a refused record is reported and the others are saved), an import (a refused row is reported on its row and
column, and nothing is written) and a `rangka test` step. They do not run on a flow's write, a data patch, the
kernel's own writes, a script's own writes, a rename or merge (no field value changes) or a personal data erasure.

A script never sees a password: it is `""` in the record, `ctx.before` and every `rk.get` / `rk.find` row. `rk.find`
filters take `descendant_of` and `ancestor_of` on tree models, and `rk.get("settings_model")` answers a single
model's one record (its defaults, with `_unsaved: true`, before it is first saved). A read of a sensitive model is in
the access log as the run's identity, with `what: script`.

## Run log

Form runs are not logged to the server: `rk.log` and `console.log` go to the browser's developer console.

Every server run is logged for 14 days: the script and its version (the hash of both files), what triggered it, who it
ran as, its CPU time, memory and calls, the outcome, the error with its line, and up to 16 KiB of its log. Connector
secrets, credentials and e-mail addresses are scrubbed before anything is written, and a personal data erasure scrubs
the person's values from every run. Owner and head office read it on the script's page and through
`GET /api/v1/scripts/{name}/runs`.

## Change sets

Adding, changing or removing either file of a script is a high-risk change set. The validators check the manifest and
the code's syntax; the change-set preview also compiles each changed script with the kernel's own engine
(`script_compile`). A script's code is replaced whole: a `patch` op does not apply to a `.js` file.
