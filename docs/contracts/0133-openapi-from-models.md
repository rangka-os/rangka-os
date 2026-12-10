# 0133 OpenAPI document generated from the models

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (kernel `api` and two `engine` helpers,
tests, the REST reference) · Affects: third parties that integrate over REST (a complete, accurate document and a docs
page; the path of the document does not change), rangka-apps (none), rangka-ai (none: no MCP tool) · Builds on: 0018
(list aggregates), 0027 (field visibility), 0030 (`_if`, idempotency keys, `_occurred_at`), 0101 (`_rid`), 0102 (saved
views), 0106 §6 (the first document), 0107 (workflows), 0110 (actions), 0111 (field types and checks), 0112 (trees and
single models), 0113 (assignments), 0115 (multilink), 0124 (rename) · Issue: rangka-os/rangka-os#398 (epic #339)

## Context

- Contract 0106 §6 added `GET /api/v1/openapi.json`: an OpenAPI 3.1 document of the record routes, filtered by the
  caller. It was a first slice. Read against what the kernel answers, it was wrong or silent in many places:
  - a `money` field was typed `number`; the kernel answers a decimal text (`"1250.5"`), and its IDR twin an integer;
  - an unset `select` answers `""`, which its `enum` refused; a field's checks (pattern, bounds, lengths, contract 0111
    §5) were missing; the create body's `required` list was also used for `PATCH`, which requires nothing;
  - a single model listed `POST` and the record path; a workflow model listed `submit` and `cancel`, which answer
    `409 transition_required` (0107 §2); `transition`, `transitions`, `rename`, `amend`, `submit` of several drafts,
    `/aggregate` and flows were missing, so were the `Idempotency-Key` header, `_if` and `_occurred_at`;
  - errors were one shape (`{error: {code, message}}`) for 401, 403, 404 and 422 only: the 422 body (`errors`,
    `warnings`), 400, 409 (`linked`, `precondition_failed`), 429 with `Retry-After` and the 202 of a held or queued
    verb were not described; the only security scheme was the bearer token, not the web app's session cookie;
  - nothing checked that the document is valid OpenAPI, nor that answers match it.
- The issue asks for the document per organisation, from the installed models, actions and flows, a served docs page,
  and a spec that validates and matches responses in contract tests.

## Decision

### 1. Routes

| Route | Who | Answer |
| --- | --- | --- |
| `GET /api/v1/openapi.json` | any signed-in caller: a session, an API token, an OIDC access token, an integration key | The OpenAPI 3.1 document for that caller (§2-§4). `Cache-Control: private, no-store` |
| `GET /api/v1/docs` | a session or a token; an integration key gets `403 scope_limited` (its routes stay those of 0106 §4) | The same document as a page people read (§5) |

Both are generated per request from the registry the request runs on, so a change set that installs a model or a flow
changes the next document. The document is deterministic for one caller and one registry (sorted keys, no timestamp,
`info.version` stays `"1"`); `info.x-rangka-contract` is `0133`.

### 2. What the document lists

The data API, for each installed model that is not a child model, when the caller's role reads it or writes it and,
for an integration key, its `api:` scopes allow it:

| Operation | `operationId` | Listed when |
| --- | --- | --- |
| `GET /api/v1/r/{model}` | `<model>.list` | read; not a single model. Parameters `limit`, `offset`, `q`, `filter` (CEL), `sort` (enum of the fields the caller may see, `-field` descending), `view`, `children`, `assigned_to`; on a tree model also `descendants_of`, `ancestors_of` |
| `GET /api/v1/r/{model}/{name}` | `<model>.get` | read; not a single model |
| `POST /api/v1/r/{model}` | `<model>.create` | write scope and the create grant; not a single model. 201 with `Location` |
| `PATCH /api/v1/r/{model}/{name}` | `<model>.update` | the write grant; not a single model |
| `DELETE /api/v1/r/{model}/{name}` | `<model>.delete` | the delete grant; not a single model. 204, 409 `linked` |
| `GET /api/v1/r/{model}` (single) | `<model>.get` | read. The record, `_unsaved: true` before the first save |
| `PUT /api/v1/r/{model}` (single) | `<model>.put` | the create or the write grant. 201 on the first save, 200 after |
| `POST …/{name}/submit`, `…/cancel` | `<model>.submit`, `.cancel` | a submittable model **without** a workflow, the submit or cancel grant; 202 `Held` |
| `POST /api/v1/r/{model}/submit` | `<model>.submit_many` | as submit: `{names (1-100), force}` → `SubmitManyResult` |
| `POST …/{name}/amend` | `<model>.amend` | a submittable model, the amend grant; 201 |
| `POST …/{name}/rename` | `<model>.rename` | the rename grant (only on `allow_rename` models, 0124) |
| `POST …/{name}/transition` | `<model>.transition` | a workflow model with a transition the caller may run as a person: one of its roles, or `creator`. `transition` is an enum of those names; the description lists their labels and target states |
| `GET …/{name}/transitions` | `<model>.transitions` | a workflow model the caller reads; not for an integration key (keys do not reach it) |
| `POST …/{name}/actions/{action}` | `<model>.action.<name>` | the write grant (an action runs under it, then its `if:`, which the description repeats). 200 the hook's result; 202 `Queued` or `Held` |
| `GET /api/v1/aggregate/{model}` | `<model>.aggregate` | read; not a single model. `fn`, `group` (enum), `filter`, `q`, `view`, `assigned_to`, `rollup`, and the subtree parameters on a tree |
| `POST /api/v1/flows/{flow}/run` | `flows.<flow>.run` | every installed flow the caller may start by hand (`engine.MayRunFlow`, the rule `RunFlow` itself applies: no row scope; a flow on a connector event only for the owner). Not for an integration key. A `<model>.<event>` flow started by someone other than the owner takes `{name}` of the stored record, which the body schema says |

Every verb that the kernel wraps in its idempotency layer takes the `Idempotency-Key` header parameter. Each tag is a
model (its label as description), plus `flows`.

### 3. Schemas

For each listed model:

- `<model>`: the record as the caller reads it. System fields `name` (required), `created_by`, `created_at`,
  `modified_at`, `status`, `_warnings` (on a write's answer); `docstatus` (enum 0, 1, 2) and `amended_from` on a
  submittable model; `_unsaved` on a single model. Then every field the caller may see; computed, `read_only` and
  `read_only_for` fields are `readOnly`. Table rows carry `name`, `idx` and, on a write's answer, `parent` and
  `parent_field`.
- `<model>Input`: the create body (a single model: the `PUT` body). The fields the caller may set (not computed, not
  `read_only`, not `read_only_for` the caller, not hidden from it); `required` lists the required fields without a
  default or a `required_if` (a single model requires nothing: the first save's rules answer 422). `_occurred_at`
  (write-only date-time).
- `<model>Update`: the `PATCH` body: the same fields, nothing required, `_if` (write-only object); a `set_once` field
  says that a stored value is kept.

A field hidden from the caller (0027), in the model or in a table's child model, is in none of them; a model the caller
can neither read nor write is not in the document at all.

| Field type | Read | Written (when different) |
| --- | --- | --- |
| `data`, `text`, `phone`, `npwp` | string | |
| `int`, `rating` | integer | |
| `float`, `percent` | number | |
| `currency` | number (rupiah) | |
| IDR twin of a money field | integer, read-only | |
| `money` | string `^-?[0-9]+(\.[0-9]{1,4})?$` | string or number |
| `check` | boolean | |
| `date`, `datetime` | string, `format: date` / `date-time` | |
| `time` | string `HH:MM[:SS]` or `""` | |
| `email`, `url` | string, `format: email` (254) / `uri` (2048) | |
| `password` | string, `const: ""` | string or null, `format: password`, `writeOnly`, at most 72 |
| `richtext` | string, `contentMediaType: text/html`, 100,000 | |
| `markdown` | string, `contentMediaType: text/markdown` | |
| `barcode` | string, printable ASCII up to 80, or up to 1,024 for `symbology: qr` | |
| `duration` | string | string or number |
| `json` | any | |
| `daterange` | object or null | |
| `geo` | object `{lat, lng, accuracy_m, at}` or null | |
| `select` | string, `enum` of the options plus `""` | `""` only when not required |
| `multiselect` | list of strings, `enum` of the options | |
| `link`, `dynamic_link` | string (the description names the target model or the field naming it) | |
| `multilink` | list of names, `maxItems` 100, `uniqueItems` | list or a text of names separated by commas |
| `table` | list of child rows | rows the caller may write; `minItems` from `min_rows` |
| `attach`, `image`, `signature` | string (an attachment) | |
| `heading` | never a property: a heading is no field of the model (0111 §3) | |

Checks (0111 §5) on a written field: `max_length` → `maxLength`; `pattern` and `min_length` →
`anyOf: [{const: ""}, {pattern: "^(?:<pattern>)$", minLength}]`, because the kernel never checks an empty text;
numeric `min`/`max` → `minimum`/`maximum`; the bounds of a date, a time or a money field, `required_if`,
`read_only_if` and the check's message go to the description. A password's pattern and minimum length are described,
not keywords, since a stored password reads as `""`.

### 4. Shared components

- **Schemas:** `Error` (`{error: {code, message, …}}` with `model` and `action` of `permission_denied`, `blockers` and
  `hidden` of `linked`; more keys allowed), `Issue`, `ValidationError` (`errors`, `warnings`, `needs_force`),
  `Approval`, `Held` (`approval`, `approvals`, `record`), `Queued` (`job_id`, `status: queued`), `SubmitManyResult`,
  `AvailableTransition`, `AggResult`, `AggGroup`, `FlowResult`.
- **Responses:** `BadRequest` (400), `Unauthorized` (401), `Forbidden` (403), `NotFound` (404), `Conflict` (409),
  `ValidationFailed` (422: `ValidationError` or `Error`, since a field check and a 422 status error both answer it),
  `RateLimited` (429, `Retry-After`), `Held` (202). Each operation lists the ones it can answer.
- **Parameters:** `Name`, `Limit`, `Offset`, `Q`, `Filter`, `View`, `Children`, `AssignedTo`, `DescendantsOf`,
  `AncestorsOf`, `IdempotencyKey`.
- **Security schemes:** `bearerAuth` (HTTP bearer: an `rk_` API token, an integration key, or an access token of the
  kernel's OpenID provider) and `sessionCookie` (`apiKey` in the cookie `rk_session`); either satisfies every
  operation.

### 5. Docs page

`GET /api/v1/docs` renders the caller's document on the server (Go `html/template`, no script, CSP
`default-src 'none'; style-src 'unsafe-inline'`): how to sign in, a table of contents by tag, each operation as a
disclosure (method, path, summary, `operationId`, description, parameters, request body, responses) and each schema as a
table (field, type, required / read-only / write-only, description), plus a link to download `openapi.json`. The page
chrome is Indonesian (`lang="id"`); the descriptions are the document's, in English. It reflows from phone to desktop,
has a skip link and visible focus, and is in light and dark.

### 6. Validity and contract tests

- `kernel/testdata/openapi/validate_oas.py` checks documents against the published OpenAPI 3.1 schema
  (`oas-3.1/`, the 2022-10-07 `schema-base` with its dialect, copied from spec.openapis.org, Apache 2.0, so every
  Schema Object is also checked against JSON Schema 2020-12), then what that schema does not: every local `$ref`
  resolves, `operationId`s are unique, templated path parameters are declared, patterns compile.
- `schema.CheckIn` (kernel) validates a value against a schema inside a document, resolving local references, with
  the validator the `.rk` schemas use.

## Decisions made for this contract

1. **One generator, no second spec.** The document stays built from the registry per request (as 0106 §6 began);
   there is no hand-written YAML to keep in step.
2. **The data API only.** The document covers records, their verbs, actions, totals and flows: what the issue asks and
   what an integration key reaches. Comments, attachments, views, history, print, export, approvals, imports and the
   settings routes stay in the REST reference; they are screens' routes more than integration surface.
3. **Separate create, update and read schemas** instead of one schema with `readOnly`/`writeOnly`: a create requires
   fields an update does not, a password reads differently from how it is written, and table rows carry columns only on
   answers. `readOnly` and `writeOnly` are still set where they hold.
4. **A password reads as `const: ""` and is written `writeOnly`.** The kernel answers `""` for every caller (0111 §2);
   marking the read property `writeOnly` would say it is never sent, which is false.
5. **Unset values follow the kernel**: `""` for text, date, time and link fields, `0` for numbers, `null` for json,
   daterange and geo; a `select` enum includes `""`. `format: date` and friends describe a set value, which the info
   description says.
6. **Single models are `GET` and `PUT` on the model's path only**, as 0112 §5 designs them; `POST` (first record only)
   and the record path work but are not listed.
7. **Workflow models list `transition` and `transitions`, not `submit` and `cancel`.** The transition enum is what the
   caller may run as a person (`engine.PersonTransitions`: a role it holds, or `creator`, decided per record at run
   time); auto-only transitions are not listed.
8. **Flows the caller may start**, by the same rule `RunFlow` applies (`engine.MayRunFlow`, which `RunFlow` now
   calls), each as its own path so its description and body can say how its event is built.
9. **Two security schemes, alternatives**: the bearer scheme covers API tokens, integration keys and OIDC access
   tokens (all `Authorization: Bearer`); the session cookie covers the web app. No `openIdConnect` scheme: its URL
   must be absolute and would make the document depend on the host.
10. **The docs page is rendered on the server** from the same map as `openapi.json`, with no third-party viewer and no
    script: the kernel serves no CDN assets, the page works under a strict CSP, and it cannot disagree with the JSON.
    No web app screen links it yet; the integration keys screen (0106, later slice) is its natural home.
11. **Contract tests hold every answer to the document twice**: against its schemas (`schema.CheckIn`) and for
    completeness (every key of an answer is a described property). They found that a list of a model without tables,
    hidden fields or passwords answered each row's `_rid`, which 0101 says never leaves the kernel; `Engine.List` now
    redacts every row.
12. **Python validates OpenAPI 3.1, the kernel validator the answers.** The OpenAPI 3.1 schema needs `$dynamicRef` and
    `unevaluatedProperties`, which the kernel's validator (a subset for `.rk` files) does not implement; CI already
    installs `jsonschema` for `make compare-python`. The Go tests skip without it locally and fail on CI.

## Beside waves 1-6 (integration)

- **Overlay overrides (0126).** The document is built from the merged model, so an override's `required`, `read_only`,
  `default` and `label` are what the schemas say: a required override is in `<model>Input.required`, a field with an
  override's default is not, a `read_only` override is `readOnly` and leaves the create and update bodies, and the
  override's label is the property's `title`. `hidden` hides a field in the form only; the API answers it, so the
  document keeps it (visibility per role stays `hidden_for`, 0027).
- **Personal and sensitive (0128, 0123).** A personal field (the app's or an overlay's `personal: true`) carries
  `x-rangka-personal: true` and says in its description that a personal data request copies, corrects and erases it. A
  sensitive model's read schema carries `x-rangka-sensitive: true` and says that every read is in the access log.
- **IP allowlist (0114).** `Forbidden` names `ip_not_allowed` (the caller's address is outside the organisation's
  allowlist) and `Error` describes its `address`.
- **Still the data API only (decision 2).** Imports (0132), scheduled delivery (0121), pivots and reports (0120),
  dashboards (0122), data patches (`GET /api/v1/patches`, 0134), the error log (0131), passkeys (0127) and public web
  forms (0129) stay in the REST reference.
- **`_rid`.** `Engine.List` still redacts every row's `_rid` (decision 11, `list_rid_test.go`).
- The golden documents (`testdata/openapi/kinds.json`, `kopi-senja.json`) are regenerated with `UPDATE_GOLDEN=1` and
  checked with `validate_oas.py`.

## Beside 0108 (integration)

- **api scripts** are not part of the data API. Each `on: api` script the caller holds `call` on is one path
  `POST /api/v1/m/<name>` under the `scripts` tag (`scripts.<name>.call`), with any JSON body and answer and
  `422 script_failed`; event and schedule scripts have no route and are not listed.

## Limits

- One document per caller and registry; nothing is cached, so every request builds it again.
- Link targets, row scope and `if:` grants are not enumerable: a listed operation may still answer 403 or 404 for a
  given record, as the responses say.
- Date, time and money bounds, `required_if` and `read_only_if` are prose in descriptions, not keywords.
- An action's arguments and its hook's result are free objects: actions declare no argument schema (0110).

## Consequences

- Integrators can generate clients from `GET /api/v1/openapi.json` with their own key and get exactly the operations
  that key may call.
- Code that reads the 0106 document sees new paths and schemas (`<model>Update`, shared responses), the money type as
  a string and select enums with `""`; operation ids of existing operations are unchanged except single models
  (`<model>.get_single` → `<model>.get`, `<model>.put_single` → `<model>.put`).
- A new field type fails `TestOpenAPIEveryFieldType` until it is mapped.

## Tests

- `internal/api`: `TestOpenAPIGoldensAreValid` (every committed document against OpenAPI 3.1, no database),
  `TestOpenAPIEveryFieldType` (every type of `schema/0.5/model.json` has its own mapping; password read and write),
  `TestOpenAPIChecks`, `TestDocsPageOf`.
- `internal/schema`: `TestCheckIn`.
- `internal/engine`: `TestPersonTransitions`, `TestMayRunFlow` (and that `RunFlow` refuses what it refuses),
  `TestListDropsRID`.
- `internal/server`: `TestOpenAPIEveryKindAndContract` adds models with every field type, a child table with a
  hidden and a computed field, a tree, a single model and a workflow model; it checks the document's pieces (heading
  absent, password write-only, multilink, money, checks, required lists, tree filters, single `GET`/`PUT`, workflow
  transitions, actions, flows, submit of several drafts), the per-caller documents (a sales rep: no hidden field, no
  `read_only_for` field to set, no connector flow, no model without a grant; an integration key: its scopes only, no
  flows, no transitions list), validates the three documents against OpenAPI 3.1, then holds the kernel's answers to
  them: create, list (with children, sort, filter), get, update with `_if`, totals, rename, the rep's get, 400, 401,
  403, 404, 409, 422, the single model before and after its first save, a subtree list and a roll-up, transitions and a
  transition, a flow run, submit of several drafts, an action, delete, and the list, one record and the totals of
  every model in the document. Golden `testdata/openapi/kinds.json`.
  `TestOpenAPIFilteredAndGolden` (0106) keeps its filters and golden `kopi-senja.json` and validates its documents.
  `TestOpenAPIDocsPage`: the page, its headers, no script, no heading field, the rep's page without a hidden field,
  403 for a key, 401 signed out.
