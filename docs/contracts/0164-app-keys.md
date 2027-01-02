# 0164 App keys: an integration key limited per installed app

Status: proposed (2 Jan 2027); built and tested on a branch · Owner of the change: rangka-os (kernel auth, API, MCP) ·
Affects: none (existing keys are unchanged) · Builds on: 0106 (integration keys), 0027 (hidden fields), 0010 (row
scope), 0036 (catalogue) · Issue: none

## Context

Another program of the owner's, such as an assistant that works with their records, connects to a Rangka whose apps
change over time. None of today's credentials fits it:

- An integration key (0106) lists models one by one, so each newly installed app needs a new key. It reaches neither
  `/meta` nor the catalogue, so the program cannot learn what is installed or propose to install something.
- It holds one role. On most sites no role but `owner` writes both invoices and stock, and a key is never an owner.
- A plain token of the owner has every right the owner has, including those nobody meant to hand over.

## Decision

### 1. An app key

An app key is an integration key (0106) whose scopes name apps. Everything 0106 says about the service member, minting,
revoking, rate limits and plan limits applies. Keys with model scopes work exactly as before.

### 2. Scopes

| Scope | Allows, on the models in the app's menu |
| --- | --- |
| `api:read:app:<app>` | List, get and aggregate |
| `api:write:app:<app>` | Create, change and compute. Does not imply read or submit |
| `api:submit:app:<app>` | `submit`, `cancel` and submit of several drafts |
| `api:changes:propose` | Section 5 |

- `<app>` is an installed app, or `*` for every installed app, those installed later included.
- The models of an app are those in its `menu:`, read per request. A model the app only brings along stays closed. A
  model in two apps' menus is open through either.
- App scopes and model scopes do not mix in one key (`422 unknown_scope`). `role` and `outlets` are refused with app
  scopes (`422 bad_request`); the key routes answer `role: null`.

### 3. What the engine sees

The key acts with all the site's ordinary roles together: every role except `owner` and those with a row scope. (A
role with a row scope narrows what the other roles see, so holding it would take records away.) The scopes narrow that
further.

- The key never does what no ordinary role may do. The owner's bypass of permissions, approvals and hidden fields does
  not apply to it, and it is not a person, so it decides no approval.
- A field is hidden or masked for the key when it is for every one of those roles. A field that one ordinary role may
  see is visible to the key.
- A site without an ordinary role refuses the key (`403 scope_limited`).
- Work the kernel does because of a write (flows, jobs) runs with those roles, as for a person, and is not limited by
  the key's scopes.
- An address allowlist set on a role (0114) does not apply to the key.

### 4. Routes

Besides the record routes above: `GET /api/v1/meta`, holding only `apps`, `models`, `org`, `today` and `currency`, with
only the key's apps and models and `can` narrowed to its scopes. Everything else answers `403 scope_limited`, also
deleting, renaming, amending, workflow steps, a model's actions and `openapi.json`.

### 5. Proposing a change of the installed apps

With `api:changes:propose` the key reaches `POST /mcp` with six tools: `rangka_catalogue`, `rangka_get_file`
(`apps/<app>/app.rk` only), and `rangka_changeset_propose`, `_validate`, `_preview` and `_status`. A proposal may only add to or
remove from `apps` in `config.rk`, always names the key as its author, and the key opens only its own. Approving and
applying need a signed-in person, as for every token.

### 6. Pay and personal data of staff

- A model marked `sensitive` (0123), and a field marked `sensitive: true` (new), are closed to an app key unless it also
  has `api:sensitive:app:<app>`. The right is given per app, never with `*`, and gives no read or write by itself.
- Closed covers records, lists, totals, groups, compute, filters, searches and looking past a link. What a key sends for a
  closed field is dropped. `/meta` names a closed field with `no_access: true`, never its value.
- Each app in `/meta` lists the sensitive models this key does not get in `no_access: [{name, label}]`.
- A filter or search does not look past a link to any model the key may not read, sensitive or not.
- `rangka_catalogue` gives an app `sensitive`, and `sensitive_closed` when this key lacks the right.
- `sensitive_marked: true` in `module.rk` says the module's private staff data is marked, or that it has none. `/meta` and
  `rangka_catalogue` give it per app, true only when every module behind the app's menu says so, so a program can keep an
  app closed that nobody checked. It closes nothing in Rangka itself.
- Roles, people and keys with model scopes are not affected.

### 7. A figure kept in another model

`kept_in: <model>` on a field says that model holds the real figure. An app key never gets the field's own value: `/meta`
names the field with `kept_in`, and `no_access: true` when the key may not read that model. In rangka-apps this is the
item's `stock`, which nothing writes, so it read 0 for everyone.

## Rejected

- **Give the key the owner role and rely on its scopes.** One missed route would then hand over everything.
- **A new role the site writes for the key.** It would need a grant on every model of every app, again for each new app.
- **Permissions of its own in the engine.** More exact, but it touches every place that asks for a role. Worth doing if
  section 3's shared roles turn out too wide.

## Open

- Totals that include pay stay readable: the project ledger and the general ledger hold wage cost, and for one
  timesheet the ledger amount can show one person's cost.
- People still see 0 in the item's stock field on the form.
- No management screen for app keys yet; they are created through the key route.
