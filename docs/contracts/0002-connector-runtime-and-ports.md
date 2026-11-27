# 0002: Connector runtime and ports

Status: proposed (1 Nov 2026) · Owner: rangka-os (kernel) · Affects: rangka-connectors, rangka-apps · Priority: next after the library swap

## Context
- `connector.rk` files exist, with WhatsApp Business first. In v0 the kernel does not run them: a flow's `call` step is only written to the audit log.
- CRM's core flow, WhatsApp message → lead, therefore doesn't work yet. This is the kernel task that blocks the apps owner.
- Flows also call a connector by name (`call: whatsapp_business.send_template`), which ties a module to one vendor.

## Decision

### A. Runtime (kernel)
1. **Inbound triggers.**
   - `via: webhook`: the kernel serves `POST /hooks/<connector>/<trigger>` per site, checks the declared signature (e.g. `X-Hub-Signature-256`) against the site secret, and maps the payload with `emit`.
   - It writes an event to the outbox, deduplicated by the trigger's idempotency key.
   - `via: poll`: a scheduled job per installed connector, with a cursor stored per site.
2. **Flows run from events** through the existing queue.
   - `idempotency:` on a flow means the same event never runs the flow twice.
     The kernel evaluates it (CEL over `event`) when a run starts, after the flow's `if:`, and records the key in
     `rk_flow_keys (org, flow, key)` in the run's transaction: a run whose key a committed run holds is skipped
     (`skipped: true`, audit `flow.duplicate`) while a document that run made is alive, a failed run frees its key, and a key that cannot be
     evaluated, or is not a text or a whole number (a list, a map, a fraction, true/false), fails the run with 422
     `idempotency_key` (fail closed). An empty text or null means the event has no key: the run goes on without dedupe
     and the flow handles it (`payment_from_doku` tells the owner and records nothing). Keys are typed (`5` and `"5"` differ). It holds for every way a flow starts (events,
     record events, schedules, `POST /api/v1/flows/<name>/run`); a run resumed after `wait:` or `approve:` is the same
     run. The documents a run made are kept with its key (the submittable records it created, else all it created; a
     submit's rename follows; a run resumed after `wait:` or `approve:` adds its own, and a run still waiting holds its key):
     once every one is deleted, or cancelled without a live amended copy, the key is free again and the next run with
     it records the event again (audit `flow.key_reused`), still one at a time (the key's row is locked). A run that
     made nothing keeps its key, and so does a document of a model the site no longer has. A waiting run that will never
     finish (its `approve:` request rejected, its resumed job dead-lettered) releases its key: the documents it made
     before it stopped still hold it while alive, a run that updated records or made calls before it waited holds it for
     good, and a key with none of these left is removed (audit `flow.key_released`); a
     replay of the dead job is then skipped. The key travels in the job's or request's `flow_key` arg, never as a flow
     variable. Keys are kept; longer than 200 characters they are stored as their SHA-256, apart from short keys.
   - A flow whose `on:` is a connector trigger may be run by hand (`/flows/<name>/run`) only by the owner: its event
     says what a vendor reported (a payment, a sale), so other roles get 403. A flow on `<model>.<event>` run by hand by
     anyone but the owner gets its event rebuilt from the stored record `event.name` names (read with the caller's
     rights; `before` is null, other keys are dropped; for `.submitted`/`.cancelled` the document must be submitted or
     cancelled, else 409 `event_state`); an empty event stays empty, a non-empty one without `name` is 422 `event_name`.
3. **Outbound actions.**
   - A `call` step enqueues a job that renders the request from the action's mapping, sends it, maps the response, and retries per `retry`.
   - When retries run out it goes to the dead-letter queue. Every call is logged in the audit trail, with secrets redacted.
4. **Secrets** come only from `${ENV}` or the `secrets` driver in `system.rk`, never from `.rk` files.
5. **Status:** fill `/system/status.connectors` (`events_24h`, `calls_24h`, `errors_24h`, `last_event_at`). Add a replay endpoint for dead-lettered events.
6. **Deterministic only.** No LLM in the data path. Rangka AI and Omilo may trigger flows, but never edit payloads.

### B. Ports (`provides`), so modules don't name vendors
```yaml
# rangka-connectors/midtrans/connector.rk
provides: {payment.qris.create: create_qris, payment.qris.status: get_status}

# a module flow names the port, not the vendor
- call: payment.qris.create

# site system.rk picks the vendor per port (the pattern notify.whatsapp already uses)
ports: {payment.qris: midtrans, messaging.whatsapp: whatsapp_business}
```
- Port names and their input/output shapes are listed in `schema/0.5/ports.json`. A connector that `provides` a port must match its shape (validator code `port_shape_mismatch`).
- Calling a connector by name stays allowed for one-off integrations. Modules in `rangka-apps` should use ports.

## Build order
1. Webhook triggers and the outbox, then WhatsApp `message_received` → the `whatsapp_to_lead` flow end to end.
2. Outbound `call` jobs with retry and dead-letter, then `send_template`.
3. Ports and `ports.json`, then move the CRM flows to `messaging.whatsapp`.
4. Polling triggers.

Gate: in the Kopi Senja demo site, a real WhatsApp message creates a lead within 5 seconds, and a duplicate webhook creates nothing.

## Refinements (9 Nov 2026, as built)
- **Poll triggers** (§A.1) name one of the connector's actions: `action:`, with `input:` (each value CEL over `cursor`
  and `settings`) and `cursor:` (CEL over the answer, the next cursor). The answer goes through `for_each` and `emit`
  like a webhook body, with the same dedupe. The cursor is stored per org (`rk_poll_cursors`). Only triggers that an
  installed flow listens to are polled. A poll trigger without `action:` is
  not polled, and a flow listening to it gets the warning `poll_action_missing`; an unknown action is `unknown_action`. A connector without its keys is skipped, not dead-lettered.
- **Per-item polls** (§A.1): `each: {action, items, as, key}` calls a list action first and sends the poll action once
  per item (an outlet), each with its own cursor; the item is visible to `input:` and `emit` under `as`.
- **Replay** (§A.5) is `POST /api/v1/system/jobs/{id}/replay` for any dead-lettered job. It makes a new job, and the
  dead-letter row stays. A connector call is rendered again with the org's current keys.

## Refinements (11 Nov 2026): pages, cursors in seconds, events kept with their flows
- **Pages** (`next:` on a poll trigger): CEL over each answer giving the next page. An absolute URL (Moka's
  `next_url`), or a path starting with `/` (resolved against the action's URL), is sent as it is, with the action's headers and auth, only to the host of the rendered action URL (another
  host is `ErrHostRefused`; the scheme stays the action's, so an `http://` link from the vendor goes out on https). Any
  other value is bound as `page` for `input:` (null on the first page). null, `""` or a value seen before in the same
  poll stops; at most 50 pages per target, after which the poll stops, audits `poll_pages_truncated` and keeps the old cursor (the next poll reads the pages again; dedupe drops what was seen). Every page
  goes through `for_each`/`emit` and dedupe as it arrives. `cursor:` is evaluated once over all pages: list fields of
  the answers joined in page order, other fields from the last page.
- **Seconds** for vendors that take Unix time: CEL `epoch(t)` (RFC 3339 datetime or `YYYY-MM-DD`, to whole seconds) and
  `timestamp(n)` (seconds to an RFC 3339 UTC datetime); both keep null. A cursor stays a datetime
  (`timestamp(max(payments.map(p, epoch(p.created_at))))`) and `input:` sends `epoch(cursor)`.
- **Dedupe and queue in one transaction**: the event key (`rk_hook_events`), the `connector.event` audit row and the
  flow jobs of an event commit together. A flow that cannot be queued rolls the key back, so the vendor's retry or the
  next poll brings the event again instead of it being dropped as a duplicate.
- **Empty idempotency keys**: a flow that books money or stock from connector events must refuse an event whose key
  field is empty (flow `idempotency:` does not dedupe an empty key), e.g. a Moka transaction without `id`.

## Refinements (11 Nov 2026): canonical-line signatures
Some gateways (DOKU Non-SNAP, used for QRIS and payment links) sign a request with an HMAC over a few lines made from
headers, the path and a digest of the body, instead of over the raw body. Both directions use the same line templates.
- **Outgoing** (`auth.sign`): after the request is rendered, the kernel marshals the JSON body once, fills the lines,
  signs them and sends exactly those bytes.
  ```yaml
  auth:
    type: hmac
    fields: [{name: client_id}, {name: secret_key, secret: true}]
    sign:
      alg: hmac-sha256          # hmac-sha1 | hmac-sha256 | hmac-sha512
      key: secret_key           # the auth field holding the key
      encoding: base64          # base64 | hex (default hex)
      header: Signature
      prefix: HMACSHA256=
      headers: {Client-Id: '{auth.client_id}', Request-Id: '{request.id}', Request-Timestamp: '{request.timestamp}'}
      lines: ['Client-Id:{auth.client_id}', 'Request-Id:{request.id}', 'Request-Timestamp:{request.timestamp}',
              'Request-Target:{request.target}', 'Digest:{request.digest}']
  ```
  Placeholders: `{auth.x}`, `{settings.x}`, `{request.id}` (a fresh UUID v4 per call), `{request.timestamp}` (UTC,
  `2006-01-02T15:04:05Z`), `{request.method}`, `{request.target}` (the URL's path, no host or query) and
  `{request.digest}` (base64 of the SHA-256 of the body bytes). A line that names `{request.digest}` is left out when
  the request has no body (a GET). Lines are joined with `\n`, no trailing newline. A placeholder without a value
  stops the call (`connector_needs_auth` for an unset auth field). A signed request carries a secret, so the https and
  declared-host rules of 0017 §5 apply.
- **Incoming** (`verify.signature`): `lines:` (placeholders `{auth.x}`, `{request.method}`, `{request.target}`,
  `{request.digest}` and `{header.<Name>}` of the incoming request; no `{settings.x}`, `{request.id}` or
  `{request.timestamp}`, which only an outgoing call makes;
  `{request.target}` is the hook's path as received, so a proxy must not rewrite it), `encoding:` and `prefix:` (the
  exact text to strip; a header without it is 401). Without `lines:` the HMAC is over the raw body, as before. The
  digest is taken over the raw body before it is parsed. Every accepted version of the key is tried, in constant time.
- The key named by `auth.sign.key` and `verify.signature.key` (with or without `auth.`) must be a secret auth field
  (validator `sign_key_not_secret`): a plain field is neither scrubbed nor host-checked, and anyone who reads it could
  sign a webhook. An unset field in a line is `connector_needs_auth`. A sign header replaces an action header of the
  same name in any case. An URL without a path signs `/`. The query string is not signed (DOKU signs the path only).
- No timestamp window yet: a gateway may resend a notification hours later with its first timestamp (DOKU retries at
  +30 min, +6 h, +12 h). Event dedupe (the same emitted event, 30 days) stops a byte-identical replay inside that
  window; a flow's `idempotency:` (§A.2) stops a later replay with the same key, but a replay with a changed field
  or a flow without the key starts the flows again. A flow that records money must therefore hold its gateway id in a unique
  record (rangka-apps `gateway_ref_claim`), and the connector must emit an id that is stable per payment.

## Refinements (19 Nov 2026): body-field signatures
Some gateways put the signature in the JSON body, not in a header, as a plain hash of a few body fields and the secret
joined without a separator. Midtrans signs a payment notification with
`signature_key = hex(SHA-512(order_id + status_code + gross_amount + server key))`.
- **Incoming** (`verify.signature` with `field:` and `concat:`):
  ```yaml
  verify:
    signature:
      field: signature_key      # where the signature is in the body (a dotted path)
      alg: sha512               # sha1 | sha256 | sha512: a plain hash of the parts, not an HMAC
      key: server_key           # the secret auth field; every accepted version is tried (0017 §8)
      concat: ['{body.order_id}', '{body.status_code}', '{body.gross_amount}', '{auth.server_key}']
  ```
  The parts are filled and joined with nothing, hashed, and compared in constant time with the body's signature
  (`encoding:` hex by default, upper or lower case; `prefix:` as for a header). A part is literal text with
  `{body.<path>}` and `{auth.<field>}` placeholders. A body value is a string, or a number in the exact text the vendor
  sent (`750000.00` stays `750000.00`); a missing field, an empty string, an object, a list, a boolean or null is no
  value, and a part without a value refuses the webhook (401, audited as `webhook_refused`). A body that is not one
  JSON object is refused the same way. `header:` and `lines:` do not apply.
- **Validator**: `field`, `concat` and `key` come together, without `header` or `lines`, with alg `sha1`, `sha256` or
  `sha512` and encoding `hex` or `base64`, and a part takes only the two placeholders (`verify_body_signature`);
  `concat` must use `{auth.<key>}` (`verify_concat_no_key`), since a hash without the secret can be computed by anyone.
  The key is a secret auth field (`sign_key_not_secret`, as above).
- **Only the fields in `concat` are authentic.** Someone who holds one genuine notification can resend it with every
  other field changed: a Midtrans `cancel` or `refund` carries status code 200 like a `settlement`, so a status read
  from the notification can be relabelled. A connector therefore never takes "paid", a status or an amount that is not
  signed from the body: it confirms them with the vendor (`confirm:`, below) and keys on a signed id. Fields joined
  without a separator can also be read with another split (`A1` + `200` and `A12` + `00` hash alike); confirming with
  the vendor by the id and comparing the amount the vendor reports closes that too.
- **Confirmed webhooks** (`confirm:` on a webhook trigger):
  ```yaml
  confirm:
    action: get_status                # a GET action of this connector
    input: {gateway_ref: order_id}    # CEL over the verified body
  ```
  After the signature matched, the kernel sends that action with the org's keys (over https to a declared host, like
  any call, audited and scrubbed) and emit sees its mapped output as `confirmed`, next to the body. Midtrans:
  `paid: confirmed.paid == true && confirmed.gateway_ref == order_id && confirmed.paid_amount == gross_amount`.
  A confirm that fails (network, a vendor error, an unknown transaction, an input without a value) starts no flow,
  is audited as `webhook_unconfirmed` and answers 502 (400 for a missing input), so the vendor sends the notification
  again later. The validator refuses a confirm on a poll trigger, with `for_each`, naming an unknown action or an action
  that is not a GET (`confirm_invalid`, `unknown_action`): a webhook never makes the kernel write to the vendor. A
  flow that records money still holds the signed id in a unique record (rangka-apps `gateway_ref_claim`).
- Outgoing calls are not signed this way (Midtrans uses Basic auth). No timestamp window, as above.

## Refinements (28 Nov 2026): verify fails closed

- **A `verify:` block that declares no usable check refuses every request.** Before, a block the kernel did not
  recognise (empty, null, an unknown key such as a typo `signatur:`, `header` without `equals`, `equals` alone,
  `challenge` alone, a `signature` that is not a map) fell through and every unauthenticated POST was accepted. Now the
  kernel answers 401 and audits the refusal as `webhook_refused`, like any other refusal. A `signature` that is not a
  map, or a `header` / `equals` pair with either half missing or empty, is refused even next to another check.
- A trigger with **no `verify:` key at all** stays unverified, as before: the `confirm:` connectors rely on it.
- An empty secret value is never accepted: it cannot match an empty header, and it is never used as an HMAC key.
- **Validator** (Go and `rangka_validate.py`): `verify_none` for a block with no usable check, `verify_field` for
  `header` without `equals` or `equals` without `header`. The schema closes `verify` to `signature` (an object),
  `header`, `equals` and `challenge`.
