# Connectors

Plug-and-play integrations with outside services, each declared in one `connector.rk`: authentication, triggers
(webhooks, polling), actions, field mapping, retries and idempotency. Deterministic — no LLM in the data path.
Repository: [rangka-os/rangka-connectors](https://github.com/rangka-os/rangka-connectors).
Reference: [connector.rk](/reference/schema/connector).

| Connector | Triggers | Actions | Status |
| --- | --- | --- | --- |
| WhatsApp Business (Meta Cloud API) | `message_received` (signature checked) | `send_template` | Spec; runtime not built |

Planned: QRIS (Xendit, Midtrans), bank statements, e-Faktur / Coretax, Tokopedia, Shopee, TikTok Shop, GoFood /
GrabFood, Accurate / Jurnal import.

Apps use connectors from flows (`on: whatsapp_business.message_received`, `call:` steps). Secrets come from `${ENV}`
values in the site, never from the connector file.

## A secret in the URL path

A vendor that takes its key only in the URL path, such as the Telegram Bot API, names that one secret on the action
(contract 0161):

```yaml
hosts: [api.telegram.org]
actions:
  - name: send_message
    secret_in_path: auth.bot_token
    request:
      method: POST
      url: https://api.telegram.org/bot{auth.bot_token}/sendMessage
      body: {chat_id: '{input.chat_id}', text: '{input.text}'}
```

The field must be `secret: true`, the URL `https://` with a fixed host listed in `hosts:`, and the placeholder must
appear once, in the path (`secret_in_path_invalid` otherwise). Every other secret still goes in a header. The kernel
writes the URL as `/bot[redacted:bot_token]/sendMessage` wherever it records one: errors, the audit, the job queue,
`rangka connector test`.

## A secret in the request body

A vendor that takes a credential only in the request body, such as Telegram's `setWebhook` (`secret_token`), names
those secrets on the action
([contract 0163](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0163-settings-in-dashboards-and-body-secrets.md)):

```yaml
hosts: [api.telegram.org]
actions:
  - name: set_webhook
    secret_in_path: auth.bot_token
    secret_in_body: [auth.webhook_secret]
    request:
      method: POST
      url: https://api.telegram.org/bot{auth.bot_token}/setWebhook
      body: {url: '{input.url}', secret_token: '{auth.webhook_secret}'}
```

Each named field must be `secret: true` and be the whole value of one key of a JSON or form body, once (never inside
other text); the connector declares `hosts:` (`secret_in_body_invalid` otherwise). A secret the action does not name
is still `secret_misplaced` in the body. The request carries a secret, so it goes only over https to a declared host;
the kernel never stores the rendered body, scrubs the value from errors, outputs and the audit, and
`rangka connector test` shows it as `[redacted:<field>]`.

## Request bodies

An action sends JSON unless its `request.encoding` says otherwise ([contract 0083](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0083-connector-request-bodies.md)).
The kernel sets `Content-Type` from the encoding, and a signed request (`auth.sign`) hashes the exact bytes sent.

| `encoding` | Sent as | Body |
| --- | --- | --- |
| `json` (default) | `application/json` | any value |
| `form` | `application/x-www-form-urlencoded` | a map; nested maps as `a[b]`, lists by `arrays` (`indexed`, `brackets`, `repeat`), `json_fields` as JSON text |
| `multipart` | `multipart/form-data` | the same map; a `type: file` input (an attachment id) becomes a file part |
| `raw` | the file's own type, or the action's `Content-Type` | `'{input.file}'`, or a text template |
| `xml` | `application/xml`, or the action's `Content-Type` | a text template, every value XML-escaped |

```yaml
- name: create_payment_intent
  request:
    method: POST
    url: https://api.stripe.com/v1/payment_intents
    encoding: form
    body:
      amount: '{input.amount}'
      currency: '{input.currency}'
      metadata: {external_id: '{input.external_id}'}   # metadata[external_id]=...
- name: upload
  request:
    method: POST
    url: https://content.dropboxapi.com/2/files/upload
    encoding: raw
    headers:
      Dropbox-API-Arg: {path: '{input.path}', mode: add}  # sent as JSON
    body: '{input.file}'
  input:
    - {name: file, type: file, required: true}
    - {name: path, type: data, required: true}
```

Files come only from the org's attachments, at most 50 MB per request, streamed. Validator codes:
`request_encoding`, `request_content_type`, `file_input_misplaced`.

## Transports beyond JSON

Besides JSON over HTTP, an action can read XML and SOAP answers, send GraphQL, or exchange files over SFTP
([contract 0093](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0093-connector-transports.md)).

| Need | Write | The kernel |
| --- | --- | --- |
| An XML answer | `response: xml`, or `{format: xml, lists: [Root.Items.Item]}` | parses it with DTDs refused (no XXE, no entity expansion): elements to maps, attributes `@name`, repeated elements to lists, `#text` beside children |
| SOAP | `request.soap: {version, action, namespaces, body, security}` | builds the envelope, escapes every value, sets `SOAPAction`, adds a WS-Security UsernameToken, and fails the call on a `Fault` (`soap_fault`) |
| GraphQL | `request.graphql: {query, variables}` | sends the query as written and the variables rendered; `errors` fails the call (`graphql_error`), retried for `retry.codes` |
| SFTP | a top-level `sftp:` block and actions `sftp: put \| get \| list \| move \| delete` | pins the host key (required), dials through the egress policy, opens only the `sftp` subsystem, keeps every path inside `root` |

```yaml
sftp:
  host: '{auth.host}'
  username: '{auth.username}'
  private_key: '{auth.private_key}'
  host_key: '{auth.host_key}'          # SHA256:... from the provider; there is no trust on first use
  root: /h2h
actions:
  - {name: list_statements, sftp: list, input: [{name: dir}, {name: pattern}, {name: cursor}]}
  - {name: get_statement, sftp: get, input: [{name: path, required: true}]}
triggers:
  - {name: statement_arrived, via: poll, every: 5m, action: list_statements,
     input: {dir: "'outbox'", pattern: "'*.csv'", cursor: cursor}, cursor: cursor,
     for_each: 'files[]', emit: {path: item.path, size: item.size, modified: item.modified}}
```

Validator codes: `response_format`, `soap_invalid`, `graphql_invalid`, `sftp_missing`, `sftp_auth`,
`sftp_host_key`, `sftp_root`, and `secret_misplaced` for a secret anywhere but the credential fields.

## EDI: EDIFACT and X12

Retail chains, distributors and 3PLs exchange orders, dispatch advices and invoices as EDI (EDIFACT `ORDERS`,
`DESADV`, `INVOIC`; X12 `850`, `856`, `810`). The kernel reads and writes both standards itself
([contract 0095](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0095-connector-edi.md)): one tree of
segments, elements and components, envelopes checked (UNT/SE counts, every control reference), character sets
UNOA to UNOY, and the renderer computes trailers and escapes values.

```yaml
triggers:
  - name: order_received
    via: webhook
    body: edi                          # the raw interchange, parsed after the signature check
    verify:
      signature: {header: X-Signature, alg: sha256, key: hook_secret}
    for_each: 'messages[]'             # one event per ORDERS / 850
    emit:
      order_ref: edi_value(edi_segments(item, 'BGM')[0], 2)
      buyer_gln: "edi_segments(item, 'NAD').filter(s, edi_value(s, 1) == 'BY').map(s, edi_value(s, 2, 1))[0]"
      lines: "edi_loops(item, 'LIN').map(l, {'gtin': edi_value(edi_segments(l, 'LIN')[0], 3, 1), 'qty': edi_value(edi_segments(l, 'QTY')[0], 1, 2)})"
```

Flows build outbound messages with `edi_render(tree)` and acknowledgements with `edi_ack(tree, control)` (CONTRL,
997). EDI files over SFTP, `response: edi` and EDI request bodies arrive with the SFTP and request-body transports.
Validator codes: `trigger_body`, and `flow_only_function` for an EDI helper in a model.

## Company databases and MQTT

A connector can read rows from a company's own Postgres or MySQL/MariaDB database, and publish and receive MQTT
messages ([contract 0094](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0094-connector-db-and-bus.md)).

| Need | Write | The kernel |
| --- | --- | --- |
| Read rows | a top-level `db:` block and actions `db: {query, max_rows, timeout}` | checks the one `SELECT` again before every call, binds `:name` inputs as parameters, runs it in a read-only transaction over verified TLS, and answers `{rows, count, truncated}` |
| Changed rows | a `poll` trigger over that action with a cursor column (`updated_at > :since ORDER BY updated_at, id`) | stores the last row's cursor, drops events it has seen |
| Publish | a top-level `mqtt:` block and actions `mqtt: {publish, qos, retain}` with `payload:` | MQTT 3.1.1 over TLS; a QoS 1 call succeeds once the broker acknowledged the message; a value cannot add topic levels |
| Subscribe | triggers `via: mqtt` with `topic` (`+`, `#`, `{settings.x}`) | keeps one connection per connector while a flow listens, acknowledges a message only after its event is stored, reconnects with backoff, 256 KiB per message |

```yaml
db:
  driver: postgres
  host: '{auth.host}'
  database: '{auth.database}'
  username: '{auth.username}'
  password: '{auth.password}'
  ca: '{auth.ca_cert}'
actions:
  - name: changed_items
    db: {query: 'SELECT id, sku, price, updated_at FROM items WHERE updated_at > :since ORDER BY updated_at, id', max_rows: 500}
    input: [{name: since, default: "'1970-01-01T00:00:00Z'"}]
triggers:
  - {name: item_changed, via: poll, every: 5m, action: changed_items, input: {since: cursor},
     cursor: 'rows.size() > 0 ? rows[rows.size() - 1].updated_at : null',
     for_each: 'rows[]', emit: {item_id: item.id, price: item.price, updated_at: item.updated_at}}
```

The database user should hold `SELECT` on the needed tables only: the statement checker and the read-only transaction
are two fences, the grants the third. A company connector (`x_`) may reach a database or broker on the company's
network only with `network: private` and when the kernel's operator lists that network in
`RANGKA_CONNECTOR_PRIVATE_NETS`; every such connection is audited, and Rangka Cloud never sets it.

Validator codes: `db_missing`, `db_password_not_secret`, `db_tls`, `db_query`, `db_param`, `db_limits`,
`mqtt_missing`, `mqtt_password_not_secret`, `mqtt_tls`, `mqtt_topic`, `mqtt_payload`, `private_network` (warning),
`private_network_catalogue`, and `secret_misplaced` for a secret anywhere but `password`.

## Device connectors (rangka-edge)

Scanners, scales and other hardware at the outlet are connectors too
([contract 0138](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0138-edge-scanners-scales-and-self-update.md)).
[rangka-edge](https://github.com/rangka-os/rangka-edge) runs them on the outlet's PC and sends each read to the kernel,
which starts the flows with `on: <connector>.<trigger>`:

```yaml
name: barcode_scanner
auth: {type: none}
triggers:
  - name: scanner.scanned
    via: device
    emit: {code: code, symbology: symbology}
```

```yaml
name: catat_scan
on: barcode_scanner.scanner.scanned
steps:
  - {create: scan_log, set: {code: event.code}}
```

| | |
| --- | --- |
| Triggers | `via: device`, named `<device>.<event>`; `emit` over the read's data (by name and as `body`), plus `device`, `outlet` and `edge` from the kernel; no `for_each` |
| The connector | only device triggers, no actions, `auth: {type: none}`: the kernel sends the file to the Edge, which never holds keys |
| Installing | like any connector: a flow on it or `config.connectors`; `/edge/config` then lists it and the Edge runs the device |
| Duplicates | a resent read starts nothing; the same code scanned twice is two reads |

rangka-connectors ships `barcode_scanner` (`scanner.scanned`: `code`, `symbology`) and `weighing_scale`
(`scale.weighed`: `mg`, `value`, `unit`, `stable`, and the sale line's `item`, `qty`, `uom`). Validator codes:
`trigger_name_dotted`, `device_trigger_key`, `device_connector_mixed`, `device_connector_auth`.
