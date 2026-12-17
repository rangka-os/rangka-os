---
name: rangka-connectors
description: "Draft a company connector (x_<name>) for a system the catalogue has no connector for: hosts, secret fields, provenance, poll and upsert flows, the needs_auth / untested / tested states and what to tell the owner at each, and the money-touching rule. Use when an owner names a system or service Rangka does not connect to yet, or asks why a connector does not run."
metadata: {rangka: {version: 0.5.0, writes: [connectors, models, flows, mappings], requires: [rangka-concepts, rangka-changesets]}}
---

# Drafting a company connector

Sending Rangka's own records **out** to a system that accepts HTTP posts (a warehouse, an accounting package, a
script) needs no connector: that is an outbound webhook the owner makes in Console → Webhook keluar (contract 0092;
`rangka-flows` section 5). Draft a connector only to call the other system's API or to bring its data in.

A catalogue connector (from `rangka_catalogue`) is used as is. For a system the catalogue does not cover, you may
draft a **company connector**: a connector whose name starts with `x_`. Research comes first (`rangka-consult`
section 5a: spec, docs, the owner's material); this skill is the drafting and what happens after. Contracts 0033, 0062.

## 1. What you may write

- One new file per connector, path `connectors/x_<slug>.rk` in the change set (the kernel stores it as
  `<site>/connectors/x_<slug>/connector.rk`). Creating is allowed; editing or deleting any existing connector, and any
  name not starting with `x_`, is refused with `ai_forbidden_path`. A change to a connector means a new one, or a
  person's change set.
- `hosts:` is required, every entry a literal name (`api.omilo.app`), never an IP, `localhost`, `.local`, `.internal`,
  or a name without a dot (validator `hosts_required`, `connector_host_private`). When the spec has several servers,
  ask the owner which one and write that one, in `hosts:` and in the action URLs. A vendor with a sandbox and a
  production server gets both as `environments:` (contract 0079 §2): `[{name: sandbox, label, test: true, values:
  {api_host: …}}, {name: production, label, values: {api_host: …}}]`, the action URLs use `{env.api_host}`, and
  `hosts:` lists every host of every environment (`environment_*` codes). Never an `api_host` auth field the owner
  types. A new install runs in the test environment; the owner switches it (`PUT /api/v1/connectors/{c}/environment`).
- When every customer has their own host under the vendor's domain (`<subdomain>.zendesk.com`), declare the account
  part as a required, non-secret auth field and write the pattern in `hosts:` and in the URLs:
  `hosts: ['{auth.subdomain}.zendesk.com']`, `url: https://{auth.subdomain}.zendesk.com/api/v2/...`. More than one
  label: `{pattern: '{auth.service}.clickhouse.cloud', labels: 3}`. Never a wildcard (`host_wildcard`), never a
  pattern without a vendor domain after it (`account_host_suffix`), never a secret field (`account_host_field`). A
  company connector cannot use `any_domain` (a domain the owner types; `account_host_company`). Tell the owner to fill
  the account field first: changing it later deletes the keys (contract 0082).
- Credentials are fields with `secret: true` and no `default:`. Never put a value in the file (`secret_literal`),
  never put a secret anywhere but a declared field (`secret_misplaced`), and use https only (`secret_plain_http`,
  `secret_host_undeclared`). A key in a URL query needs `allow_secret_in: [query]`. A vendor that takes its key only
  in the URL path (Telegram: `/bot{auth.bot_token}/sendMessage`) needs `secret_in_path: auth.bot_token` on that action:
  one secret field, once in the path, https and a fixed host in `hosts:` (`secret_in_path_invalid`, contract 0161).
  A vendor that takes a credential only in the request body (Telegram setWebhook's `secret_token`, Kredivo's
  `server_key`) needs `secret_in_body: [auth.<field>]` on that action: each named secret is the whole value of one key
  of a JSON or form body, once, with `hosts:` declared (`secret_in_body_invalid`, contract 0163).
- Signed requests (contract 0077): `auth.sign` with `alg: aws-sigv4` (`service`, `region`, `key_id`, `key`) for AWS
  APIs, or `alg: rsa-sha256` (a PEM private key, `header`, `lines`, `timestamp_offset: '+07:00'` for SNAP BI); a
  client certificate goes in `auth.tls {client_cert, client_key}`. The signing key and the client key are secret
  fields and are never named in a request (`private_key_sent`). A SNAP BI token request is OAuth2 below with
  `token_sign` (the `auth.sign` shape on the token request), and a Google service account is `grant: jwt_bearer`.
- A signature inside a longer header (Mekari: `Authorization: hmac username="...", ..., signature="..."`, contract
  0085): `auth.sign.value` is the whole header value with `{signature}` once (no `prefix`, no secret field in it).
  An HTTP-date is `{request.date_rfc7231}` (send it too: `headers: {Date: '{request.date_rfc7231}'}`), the path with
  its query is `{request.target_query}`, and a request line's version is `{request.http_version}`, never the
  literal `HTTP/1.1` (`sign_http_version`): only the placeholder makes the kernel send HTTP/1.1.
- More `auth.sign` placeholders (contract 0087): `{request.epoch}` (Unix seconds), `{request.epoch_ms}`,
  `{request.timestamp_compact}` (`YYYYMMDDHHmmss`, in `timestamp_offset`) and `{request.body}` (the body as sent, in
  `lines` only: it is signed, never sent; `sign_invalid` elsewhere). Lines join with `\n`; a vendor that joins with
  `\r\n` gets `\r` at the end of each line. An action the vendor does not sign says `sign: false`.
- Basic with a user name and a password (contract 0087): `auth.type: basic` with
  `basic: {username: '{auth.account_sid}', password: '{auth.auth_token}'}` (literal text and `{settings.x}` too, at
  least one secret field, no `:` in the user name: `basic_invalid`). Without `basic:` the first secret field is the
  user name and the password is empty.
- An action's `output:` reads the answer's status and headers as `http.status`, `http.headers['x-total-pages']`
  (lower-case names) and `http.links.next` (the `Link` header by rel); a poll's `next` reads them through an output.
  Text helpers for outputs and flows: `sha256(s)` (and `sha512`, `sha1`, `md5`; `sha256(s, 'base64')`),
  `base64_encode`, `base64url_encode`, `base64_decode`, `url_encode`, `url_decode`, `url_query(url, name)`,
  `s.split(sep)`, `s.substring(i, j)`, `s.indexOf(t)`.
- Request bodies (contract 0083): JSON by default. When the spec takes another body, say so with
  `request.encoding` and let the kernel set `Content-Type` (do not declare one that contradicts it,
  `request_content_type`):
  - `form` (`application/x-www-form-urlencoded`): body is a map; nested maps go out as `a[b]`, lists by
    `arrays: indexed | brackets | repeat`, keys in `json_fields` as one JSON text (their input must be
    `type: json`; a `data` input holding JSON text is sent as a plain field instead).
  - `multipart`: the same map, plus file parts. A file is an action input with `type: file` (an attachment id of
    the org) used as a whole body value: `file: '{input.file}'`. Anywhere else it is `file_input_misplaced`.
  - `raw`: the body is `'{input.file}'` (the file's bytes, its own Content-Type) or a text template. For a JSON
    or XML document use `json` or `xml` instead.
  - `xml`: a text template; every value is XML-escaped (do not wrap placeholders in CDATA). For SOAP use
    `request.soap` and the answer formats below (contract 0093).
  - Take file inputs from the record the flow is about or from a mail event, never from free input: an attachment
    id sends that file to the vendor without a record permission check.
  - A header may be a map (`Dropbox-API-Arg: {path: '{input.path}', mode: add}`): the kernel sends it as JSON.
  - Never on a GET (`request_encoding`). Secrets stay out of every body (`secret_misplaced`).
- Transports other than JSON (contract 0093):
  - XML answers: `response: xml` (or `{format: xml, lists: [Root.Items.Item]}` so one element still reads as a
    list). Elements become maps, attributes `@name`, repeated elements lists, text beside children `#text`;
    namespaces are dropped and every value is text (`int()`, `double()`).
  - SOAP: `request.soap {version, action, namespaces, body, security}` on a POST, no `request.body`. Write only the
    Body content; the kernel builds the envelope, escapes every value and sets `SOAPAction`. A WS-Security
    password goes in `security.password: '{auth.<secret>}'`, never in `body` (`secret_misplaced`). Faults fail the
    call (`soap_fault`).
  - GraphQL: `request.graphql {query, variables}` on a POST. The query is sent as written: values go in
    `variables`, never `{input.x}` in the query (`graphql_invalid`). `errors` fails the call; list retryable codes
    in `retry.codes` (`THROTTLED`). Page with `next:` over `pageInfo.endCursor` and `input: {after: page}`.
  - SFTP: a top-level `sftp:` block (`host`, `port`, `username`, `password` or `private_key` as
    `'{auth.<secret>}'`, `host_key`, `root`) and actions `sftp: put | get | list | move | delete`. `host_key` is
    required: ask the owner for the fingerprint their provider publishes (`SHA256:...`); never accept whatever the
    server shows. Poll a folder with a `list` action (`for_each: 'files[]'`), then `get` and `move` it away.
- EDI (EDIFACT `ORDERS`/`DESADV`/`INVOIC`, X12 `850`/`856`/`810`, contract 0095): a partner posting the raw
  interchange gets a webhook trigger with `body: edi` and `for_each: 'messages[]'`; `emit` reads each message with
  `edi_segments(item, 'BGM')`, `edi_value(seg, e, c)` (1-based, as the partner's guide numbers them: `BGM02`,
  `DTM01-2`) and `edi_loops(item, 'LIN')` for lines. Sign the raw body with `verify.signature.header` (never a
  `field`: `trigger_body`). Emit the order or document number so a resent interchange is a duplicate. EDI over SFTP,
  AS2 or as an outbound body waits for the transports of 0093/0083: say so to the owner.
- Provenance: `experimental.source {kind: openapi|docs|owner_file, url, sha256, fetched_at}` from the research
  (`connector_source_missing` warns without it). A connector written from a docs page says so in the change-set
  summary.
- Unofficial APIs: `certification: {tier: unofficial, reason: {id, en}}` marks a connector the vendor does not
  sanction (numbers or accounts may be banned; contract 0079 §1). The validator warns `connector_unofficial`,
  `rangka catalogue --json` shows `tier` and `risk`, and a change set that starts using one (config.connectors or a
  flow that calls it) is high (owner only). Tell the
  owner the reason in plain words before installing it. The older `experimental.risk` still works but warns
  `experimental_risk_deprecated`. A company connector is never `tier: verified` (`certification_company`); without
  `certification:` it is community.
- OAuth2 client credentials can be drafted (contract 0084): `auth.type: oauth2`, `grant: client_credentials`,
  `token_url` on a host in `hosts:` (`token_url_host_undeclared` otherwise; a tenant in its path as `{auth.tenant}`, a field that is not secret), `scope` when
  the docs name one, `client_auth: basic` when the docs send the client as HTTP Basic, `token_body: json` when the
  token request is JSON, `token_response: {access_token: data.accessToken}` when the answer uses other names. Declare
  `client_id`, `client_secret` (secret), `access_token` (secret, `required: false`) and `expires_at`
  (`required: false`): the owner enters the client id and secret only; the kernel gets the token, renews it before it
  expires and once on a 401. A service-account key works the same way with `grant: jwt_bearer` and `assertion:`
  (the key field is secret and appears in no request).
- OAuth2 with a consent screen (authorization code, contract 0090) can be drafted: `auth.type: oauth2`,
  `token_url`, and `auth.consent` with `authorize_url` (no query string), `scopes`, and `params` for extras such as
  `access_type: offline`; `revoke_url` and `userinfo: {url, account}` when the spec has them. Every one of these URLs
  is on a host in `hosts:` (`oauth_consent_host`). Declare `client_id`, `client_secret`, `access_token` and
  `refresh_token` with `required: false`, the last three `secret: true` (`oauth_consent_fields`). A company connector
  never writes `consent.app` (`oauth_consent_app`): it uses the owner's own OAuth app. Tell the owner: register an app
  at the vendor with the return address shown in the connector's "Sambungkan akun" section, fill in its Client ID and
  Client secret under Kunci, then press Sambungkan. Never ask for a token or the client secret in chat.
- A mailbox (read or send email) is never a company connector: use the catalogue's mail connectors (contract 0068).
  Gmail, Google Workspace and Microsoft 365 mailboxes that refuse passwords need the catalogue's OAuth2 mailbox
  connectors (`mail.auth: xoauth2`, contract 0091), which an `x_` connector cannot be. A mail error
  `connector_needs_auth` after the server refused a fresh token (audit code `mail_oauth_refused`) means the owner must
  connect the mailbox again with the mail scope, or turn IMAP, POP or SMTP AUTH on for that mailbox.
- From an OpenAPI document, start from the deterministic draft (contract 0078): `rangka connector import-openapi
  <file|https-url> --tags ... --ops ...` writes hosts, secret fields, provenance and one action per operation, and
  lists what it could not do in `experimental.openapi.notes` (`body_not_json`, `secret_in_path`, `server_variables`,
  `auth_unsupported`, `oauth2_first_token`, ...). Read every note before proposing the file: a `server_variables`
  host is a guess. `oauth2_first_token` (authorization code: `auth.type: oauth2`, the owner pastes the first access
  and refresh token, the kernel refreshes them) and `auth_unsupported` fall under the OAuth2 rules above: propose such
  a draft only when the owner's developer can paste those tokens. Do not invent actions for skipped operations.
- Company databases and message buses (contract 0094):
  - Reading the company's own database: a top-level `db:` block (`driver: postgres | mysql`, `host`, `port`,
    `database`, `username`, `password: '{auth.<secret>}'`, `ca`, `tls: verify-full` or `verify-ca` with `ca`) and
    actions `db: {query, max_rows, timeout}`. Write one `SELECT` only: no `;`, comments, writes, `FOR UPDATE` or
    `INTO` (`db_query`). Values only as `:name` parameters, each an input of the action (`db_param`); never build SQL
    from input. Quote a column named like a keyword (`"update"`); do not call functions through quoted names, and
    `pg_*`, `dblink*`, `lo_*`, `*_to_xml` and lock or wait functions are refused. Change capture is a poll over a cursor column:
    `WHERE updated_at > :since ORDER BY updated_at, id` with `input: {since: cursor}` and
    `cursor: 'rows.size() > 0 ? rows[rows.size() - 1].updated_at : null'`. Money (`numeric`/`decimal`) comes as
    text. The database user is the real fence (the statement check is a second one): tell the owner to create a
    user that can read the needed tables and nothing else, and to give you the server's CA certificate when it is
    not from a public CA. Postgres (run by an administrator):
    `CREATE ROLE gudang_reader LOGIN PASSWORD '...'; GRANT CONNECT ON DATABASE gudang TO gudang_reader;`
    `GRANT USAGE ON SCHEMA public TO gudang_reader; GRANT SELECT ON items, prices TO gudang_reader;`
    `REVOKE EXECUTE ON FUNCTION pg_logical_emit_message(boolean, text, text), pg_logical_emit_message(boolean, text, bytea) FROM PUBLIC;`
    `REVOKE EXECUTE ON FUNCTION pg_advisory_lock(bigint), pg_try_advisory_lock(bigint) FROM PUBLIC;`
    `ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;` and no `dblink` or
    `postgres_fdw` extension the role can use. MySQL:
    `CREATE USER 'gudang_reader'@'%' IDENTIFIED BY '...' REQUIRE SSL; GRANT SELECT ON gudang.items TO 'gudang_reader'@'%';`
    with no `EXECUTE` grant and no UDFs such as `sys_exec` installed. Say plainly that these lines are for their
    database administrator, and that revoking from `PUBLIC` affects every user of that database.
  - MQTT: a top-level `mqtt:` block (`broker`, `port`, `username`, `password: '{auth.<secret>}'`, `ca`) over TLS;
    actions `mqtt: {publish: 'plant/{settings.site}/cmd/{input.line}', qos: 1}` with `payload:` (a JSON template),
    and triggers `via: mqtt` with `topic: 'plant/{settings.site}/+/temperature'` and `emit` over `body` and `topic`.
    Emit the reading's id or time: two identical events are one.
  - Devices at the outlet (contract 0138): a device connector has only `via: device` triggers named
    `<device>.<event>` (`scanner.scanned`), `emit` over the read's data (`code`, `body`, plus `device`, `outlet`),
    `auth: {type: none}` and no actions; rangka-edge runs it and flows use `on: <connector>.<device>.<event>`.
  - A database or broker on the company's network: `network: private` in the block and its name in `hosts:` (a
    warning, `private_network`). It works only when whoever runs the kernel allows that network
    (`RANGKA_CONNECTOR_PRIVATE_NETS`); never on Rangka Cloud. Say so to the owner before drafting.
- Do not put `requires:` in the change set (the schema has no such key: 422). The kernel lists the missing keys under
  `preview.requires` once you preview it; name them in the change-set summary so the owner sees what to fill in. Ask
  for the key where the owner enters it (the connector setup form), not in chat: it would sit in the conversation
  history, and a turn with a pasted key is stopped (code `secrets`). Say which kind of key it is and where it goes.
- Always two change sets: (1) the connector with its models and dashboards; (2) the flows that use it. Propose the
  second only after the first is applied: until then a new connector does not exist for validation and the flows fail
  with `unknown_connector`. The flows apply once the owner's test passes. A change set that writes an `x_` connector and also adds or
  changes flows using it fails validation with `connector_untested` on each such flow file: split it, do not retry.

## 2. Bringing data in: poll, then upsert

- One `poll` trigger per kind of record. A flow's `on` names exactly one event, so write one flow per trigger.
- The trigger's `emit` must include the item's change timestamp (`updated_at` or the system's equivalent), next to the
  external id. The kernel drops an event it has seen before; an `emit` without the timestamp makes every later change
  to the same record look like a duplicate and it never arrives.
- Each flow: `find` the record by the external id (a unique field such as `omilo_id` on the company model), then
  `update` when found, otherwise `create`. When the copy is field by field, write it as a mapping instead
  (`mappings/<name>.rk`, contract 0081: `key: omilo_id` does the find-update-or-create, value maps translate vendor
  statuses) and the flow is one `map:` step; the owner can then adjust the fields in the Console. A mapping writes
  only `emit:` keys of the trigger (`mapping_source_field` otherwise), so emit every field you map.
- Company models are `models/x_*.rk`; payments, invoices and stock moves of the business belong to the core modules
  where they fit (`rangka-compose`).
- A `webhook` trigger only when the system pushes and says how it signs (contract 0086). Copy the spec exactly:
  - `body:` `json` (default; an object or a top-level array, walked with `for_each: '[]'`), `form`, `text` or `none`
    (headers only; `emit` reads `headers['x-name']`).
  - `verify.signature`: `header` (or `field:` for a signature in the body), `alg`, `encoding`, `key` (a secret auth
    field), `message:` when the spec signs more than the raw body (`'{timestamp}.{body.raw}'`,
    `'{request.url}{form.sorted}'`), `parse:` for `t=...,v1=...` headers, `timestamp:` + `max_age:` when the spec
    gives a tolerance, `replay:` when it says a token is used once.
  - `verify: {field: <body path>, equals: <secret field>}` when the system echoes a token in the body.
  - `handshake:` when the spec asks for a subscription check (echo a `challenge` or `validationToken`).
  - No verification described in the spec: say so to the owner and prefer a poll trigger. Certificate-based
    signatures (SNS, PayPal) cannot be checked.

## 3. Money-touching

A connector is money-touching when it has `money: true`, a `payment.`, `bank.` or `tax.` port, or when a flow that
triggers on it or calls it creates or updates a model with a money or stock field (an `update:` whose model the flow
cannot resolve counts too). Leaving out `money:` does not drop the label; the validator warns `money_unflagged`, so
set `money: true` when the connector is meant to move money. Say it to the owner in the summary: "ini menyentuh
uang, jadi hanya kamu yang bisa menyetujuinya, dan penulisan ke sistem itu perlu kamu konfirmasi setelah uji."

## 4. Risk and who approves

The kernel decides; read `approvable_by` (see `rangka-changesets`).

| New `x_` connector | Risk |
| --- | --- |
| only `GET` actions, no triggers, not money-touching | medium |
| any other method, any trigger (poll or webhook), or money-touching | high, owner only |

A poll trigger therefore makes it high even when it only reads.

## 5. States and what you tell the owner

Per business, a company connector is in one of these states. The kernel checks them in this order.

| State | Meaning | What to say (examples) |
| --- | --- | --- |
| `needs_auth` | a required key is not set (checked before anything else) | "Sambungan ke Omilo sudah terpasang, tapi belum ada kuncinya. Isi kunci di layar pengaturan sambungan; aku tidak bisa mengisinya." |
| `untested` | keys set, not tested since the file last changed | "Kuncinya sudah terisi. Sekarang jalankan uji di layar yang sama; hasilnya contoh paling banyak 20 baris." |
| `tested` | a person ran a successful test of this exact file | "Ujinya berhasil, sambungan siap dipakai." |

- Any change to the connector file's content resets it to `untested` and drops the write confirmation. A re-test of the
  same file never downgrades `tested`: a failed re-test only records the failure.
- A person runs the test (`POST /api/v1/connectors/{c}/test`, `GET` actions only, answer scrubbed and cut to 20 rows or
  4 KB). It is not an AI action: an `ai: true` token gets `ai_forbidden`. You may read the result with
  `GET /api/v1/connectors/{c}/test` and explain it: what came back, whether it looks like what the owner expected, what
  to fix when it failed. Say "passed" only when the result says so.
- Money-touching connectors: after a successful test the owner confirms writes
  (`POST /api/v1/connectors/{c}/confirm-writes`, within 24 hours of the test, owner only, also refused for AI tokens).
  Until then a write fails with `connector_writes_unconfirmed`.
- Applying a change set whose flows call or trigger on an `x_` connector that is not `tested` is refused with
  `409 connector_untested` (`409 connector_needs_auth` while its keys are missing). Order for a new connector: the owner
  applies the first change set, you propose the flows, the owner sets the keys and runs the test, then applies the flows.
- The ruang coba only simulates calls, so a test there is refused (`409 sandbox_no_test`): the owner tests in the
  real business.
- At send time the kernel answers `connector_needs_auth`, `connector_untested`, `connector_writes_unconfirmed` and
  `connector_host_private` (company connectors reach public addresses only). Polls of an untested or `needs_auth`
  connector are skipped quietly and its webhooks are answered 503 (the vendor retries later) without starting a flow, so "nothing arrives" can simply
  mean the owner has not finished the steps above: read the state before looking for another cause.
- Host connectors (◆, contract 0063 §2): a catalogue connector with `provided_by: host` in `/catalogue` gets its keys
  from Rangka Cloud, never from the owner. Never draft an `x_` connector with `experimental.provided_by: host`
  (`host_connector_company`) and never ask the owner for its keys: while they are missing say "Menunggu Rangka Cloud".
  Never propose installing one yourself. A kernel that does not serve it shows `state: host_unavailable`, and a
  change set that installs it is invalid with `connector_host_unavailable`.

## 6. Telling the owner

- Hosts: name the address it will talk to. Reads or also writes. Money-touching or not. Which keys the owner sets and
  where. These go in the change-set summary and in the offer's `planned_connectors`.
- After apply, point to the connection settings screen: set keys, run the test, confirm writes when it applies. Until
  the state is `tested`, name the step the owner is on; say "tersambung" once it is.
- Prefer the owner's words to the platform's (`x_`, hosts, poll, upsert): say "sambungan ke Omilo", "diperiksa tiap
  beberapa menit", "data yang sama tidak dobel".

## 7. Checking a draft with the connector SDK

Where you can run the `rangka` CLI (a developer's workspace, not a change set; contract 0089):
- `rangka connector new x_<slug> --auth token|oauth2|basic|hmac|none` starts a folder that validates: `connector.rk`
  with one example action and trigger, `README.md`, `fixtures/`. Replace every example; keep `experimental.source`.
- Put payloads from the vendor's documentation in `fixtures/`: `<trigger>.json` (what emit sees; with `for_each:` the
  bound `item` and its scope), `<action>.json` (the answer), `_<case>` for more cases, and pin values in
  `fixtures/expect.json` by file name (`null` for a field a payload may leave out).
- `rangka connector test <dir>` must exit 0 before you propose the file. It evaluates with the kernel's own CEL and
  bindings and prints each request with keys masked: read the URL and headers, they are what the kernel will send. A
  `secret_host_refused` there means the host is not in `hosts:`, fix the file, never the test. Never put a real key in
  `--auth` or in a fixture.
