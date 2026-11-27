# 0086: Connector webhook bodies, signed messages, freshness, replay and handshakes

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors ·
Builds on: 0002 (webhook triggers, canonical-line and body-field signatures, confirmed webhooks), 0017 §7 and §8
(inbound webhooks, key versions)

## Context
- `HandleHook` reads only a JSON object body (a top-level array emits nothing, an empty, form or text body is 400),
  and `verify` checks a header token, an HMAC of the raw body (or of canonical lines) in one header with an optional
  prefix, a body-field plain hash, and a GET challenge echoed as `text/plain` without `nosniff`.
- The catalogue keeps these webhooks under `experimental:` because the kernel cannot read or verify them:
  - **form bodies**: Twilio (all callbacks), Mailchimp, Mailgun routes, SendGrid Inbound Parse (multipart);
  - **a top-level JSON array**: SendGrid events, QuickBooks CloudEvents batches, HubSpot;
  - **no body, headers only**: Google Drive and Google Calendar push notifications (`X-Goog-*`);
  - **a timestamp and several signatures in one header**: Stripe and Calendly (`t=<unix>,v1=<hex>[,v1=...]`),
    Mailchimp; Svix (Resend: `svix-signature: v1,<b64> v1,<b64>`);
  - **a signed message other than the body**: `t + '.' + body` (Stripe, Calendly), `v0:<ts>:<body>` (Slack),
    `ts + body` (Zendesk), `body + ts` (Box), `method + url + body + ts` (HubSpot v3), `id.ts.body` (Svix),
    `url + sorted form params` (Twilio), `timestamp + token` carried in the JSON body (Mailgun), colon-joined body
    fields (Adyen);
  - **keys that are not text**: Adyen's HMAC key is hex, Svix's is base64 after `whsec_`;
  - **freshness and replay**: Stripe 5 min, Calendly 3 min, HubSpot 5 min, Box 10 min, Mailgun 15 min plus "use a
    token once", SendGrid 15 min, Svix 5 min;
  - **a value in the body that must equal a secret**: Microsoft Graph `value[].clientState` (Outlook, OneDrive,
    Teams change notifications), Zoho CRM `token`;
  - **a handshake with its own answer**: Microsoft Graph POSTs `?validationToken=` with no body and needs the token
    back as `text/plain` within 10 s; Dropbox wants its GET `challenge` echoed with `X-Content-Type-Options:
    nosniff`; Slack signs a `url_verification` POST and wants `challenge` back; Lalamove's first connection test is
    an empty POST that must answer 200;
  - **a public-key signature**: SendGrid (ECDSA P-256, a public key the owner pastes), DANA and ShopeePay (SNAP BI
  SHA256withRSA);
  - **certificate fetching**: Amazon SNS (SES events), PayPal; **a verification postback**: PayPal; **JWT**:
    Microsoft Teams bots.

## Decision

### 1. `body:` on a webhook trigger
```yaml
triggers:
  - name: message_status
    via: webhook
    body: form            # json (default) | form | text | none
```
- `json` (default): one JSON value, an object **or an array**. Whitespace-only or empty is 400 (`body is empty`),
  unless a handshake (§6) answered it first. The Content-Type is not checked (SNS sends JSON as `text/plain`).
- `form`: `application/x-www-form-urlencoded`, or `multipart/form-data` when the request says so (its text fields
  only; file parts are dropped, see Out of scope). `body` is a map: a name sent once is a string, a name sent more
  than once a list of strings in the order sent. Names are kept as sent (`data[merges][FNAME]` is one key:
  `body['data[merges][FNAME]']`).
- `text`: `body` is the body as a string (UTF-8; invalid UTF-8 is 400).
- `none`: the body is not data (`body` is null); whatever bytes came are still read under the limit and still signed
  over (`{body.raw}`). Google pushes carry everything in headers.
- The 1 MB limit (0017 §7) holds for every kind, multipart included.

### 2. What emit and for_each see
- `for_each: '[]'` walks a top-level array; `'[].events[]'` walks a list inside each element. `[]` as the first
  segment means the body itself. An array body without `for_each` is one event (`{item: [...]}`, as before for a
  non-object item).
- Next to the body fields, `emit` (CEL) sees: `body` (the whole body), `headers` (each request header, lower-case
  name, first value: `headers['x-goog-resource-state']`), `query` (the query string; a dotted name nests:
  `query.hub.mode`), `received_at` (the time the kernel read the request, RFC 3339 UTC). Bodies, headers and query
  values in an emitted event pass the scrubber as today.
- **Dedupe stays the emitted event** (0002): the same emitted event within 30 days starts nothing again. A
  notification without an id of its own (Dropbox `list_folder.accounts`, a Google push) emits a per-delivery value:
  `headers['x-goog-message-number']`, or `received_at` when the vendor sends nothing unique; a vendor retry is
  then a second event, which a "go and sync" flow tolerates.

### 3. `verify.signature.message`: what is signed
```yaml
verify:
  signature:
    header: Stripe-Signature
    parse: {separator: ',', pair: '=', keys: {t: timestamp, v1: signature}}
    message: '{timestamp}.{body.raw}'
    alg: hmac-sha256
    key: signing_secret
    encoding: hex
    max_age: 5m
```
- `message` is a template; the HMAC (or the public-key signature, §5) is over its bytes. Without `message` (and
  without `lines`) the message is the raw body, as before. `message` and `lines` do not go together; `message`
  does not go with `concat` (a body-field plain hash keeps 0002's rules).
- Placeholders:

  | Placeholder | Value |
  | --- | --- |
  | `{body.raw}` | the raw body bytes exactly as received (empty for an empty body) |
  | `{body.<path>}` | a value of the parsed body: a dotted path (`signature.token`), list items by index (`notificationItems.0.NotificationRequestItem.pspReference`); a string as it is, a number in the exact text sent, `true`/`false`; a missing field or null is empty text (Adyen signs absent fields as empty); an object or a list refuses. For `form`, the whole name (`{body.CallSid}`), first value. Not for `text` or `none` |
  | `{header.<Name>}` | a request header, first value |
  | `{request.method}` | `POST` |
  | `{request.url}` | the public URL the vendor called: the site's public address (`system.rk` `auth.issuer`, else the request's own scheme and host) followed by the path and query exactly as received |
  | `{request.target}` | the path as received (no query) |
  | `{request.body_sha256_hex}` | lower-case hex SHA-256 of the raw body (SNAP BI: DANA, ShopeePay) |
  | `{form.sorted}` | `form` only: every field sorted by name (byte order), each written as name + value, a repeated name once per value with its values sorted; nothing between (Twilio) |
  | `{timestamp}` | the timestamp text as received (§4) |
  | `{auth.<field>}` | an org auth field (any accepted version for the key itself) |

- Any placeholder other than `{body.<path>}` without a value refuses the webhook (401, `signature parts
  incomplete`). Literal text between placeholders is signed as written (`v0:{timestamp}:{body.raw}`); YAML escapes
  give `\n` or `\r\n` where a vendor joins lines.
- **A signed list item must be the list's only item.** A signed body path through a list index
  (`notificationItems.0...`) signs that item and nothing else, so the kernel refuses (401, `signed list holds more
  than one item`) a body whose list at that index has more than one element. Every list on the path is checked;
  a numeric segment on an object is that object's key (as the signing reads it); an index other than `0` is a validator
  error (`verify_message`). Adyen sends one item per delivery. Per-item verification of a `for_each` list is a
  follow-up. Every body field outside the message is the sender's to choose once one genuine delivery is seen: emit
  only what the message signs, or confirm it with the vendor.
- **A signed form field is sent once.** On a `body: form` trigger, a field the signature reads (`{body.<name>}`,
  `field`, `timestamp`, `replay`) that arrives more than once is refused (401, `signed field sent more than once`):
  signing reads the first value, emit would see the list.
- `{request.url}` without `auth.issuer` is built from the request's `Host` header and TLS state: it breaks behind a
  TLS proxy, and a delivery captured for one site can be sent to another site that shares the vendor secret by
  setting `Host`. Set `auth.issuer`; the validators warn on `{request.url}` (`verify_request_url`).
- The signature is found in `header` (and optional `prefix` or `parse`) or, with `field: <body path>`, in the body
  (Mailgun `signature.signature`, Adyen `...additionalData.hmacSignature`). `field` + `message` is an HMAC; `field` +
  `concat` stays the plain hash of 0002.
- `parse` reads a composite header: the value is split on `separator` (default `,`); each item is trimmed and split
  once on `pair` (default `=`); `keys` maps a vendor name to a role, `signature` (required) or `timestamp`. Every
  item with a signature name is a candidate and the request passes when any candidate matches (Stripe sends several
  `v1` while a secret is rolled); names not in `keys` (`v0`) are ignored. Svix: `{separator: ' ', pair: ',', keys:
  {v1: signature}}`. `parse` and `prefix` do not go together. With a public-key alg (§5) at most 5 candidates are
  tried (401 `too many signatures`): each is a public-key verify per key version.
- `key_encoding`: `text` (default), `hex` (Adyen) or `base64` (Svix), applied after `key_prefix` (`whsec_`) is
  removed. A key that does not decode refuses the webhook (401, `key is not hex`), audited.
- `alg`: `hmac-sha256` (default), `hmac-sha1`, `hmac-sha512`, `ecdsa-sha256` or `rsa-sha256` (§5). `encoding` of the signature: `hex`
  (default, either case) or `base64`.
- Every accepted version of the key is tried, and every candidate signature, in constant time (0017 §8).

### 4. Freshness and replay
```yaml
    timestamp: '{header.X-Slack-Request-Timestamp}'   # or the parse role timestamp
    timestamp_format: unix                            # unix (default) | unix_ms | rfc3339
    max_age: 5m
    replay: '{body.signature.token}'
```
- `timestamp` is one placeholder (`{header.X}`, `{body.<path>}`), or comes from `parse` (role `timestamp`); naming
  both is a validator error (`verify_timestamp`) and a 500 at runtime (`verify.signature has two timestamp
  sources`): the window would read one source while the message signs the other. Its text is `{timestamp}` in `message`.
- `max_age` (a duration, at most `24h`): the request is refused (401, `timestamp outside max_age`) when the
  timestamp is missing, unreadable, older than `max_age` or more than `max_age` in the future, judged by the
  kernel's clock. `max_age` needs a timestamp (`verify_timestamp`).
- **The timestamp must be signed.** `max_age` counts only when the signature covers the timestamp: the message
  names `{timestamp}` or the timestamp's own placeholder (`{header.X-Slack-Request-Timestamp}`, header names
  compared without case), or the timestamp is a `{body.<path>}` and the raw body is signed (no `message`, or a
  message with `{body.raw}`). A header timestamp with no `message` is never covered. Otherwise the validator refuses
  it (`verify_timestamp`) and the kernel answers 500 to every request (`verify.signature timestamp is not signed`):
  an unsigned timestamp can be rewritten to "now" on a year-old delivery. The window is checked after the
  signature.
- `replay` names what a genuine delivery uses once (a template over the `message` placeholders and `{signature}`).
  **Each placeholder must be signed** by the same rule (`{signature}` always is), else `verify_timestamp` and a 500.
  `{signature}` is the **canonical** form of the matched signature, not its spelling: lower-case hex of the decoded
  bytes (base64 is decoded strictly, so stray padding bits are refused), and an ECDSA signature as `r || s` with `s`
  in the lower half of the curve order (`s` and `n - s` verify alike). The kernel stores a hash of that value with a
  hash of the raw body (`rk_hook_replays`, per org and **connector**, not per trigger: a token one trigger has seen
  cannot be spent on a sibling trigger that shares the key). The same value with **the same body** is a vendor retry and
  goes on (event dedupe handles it); the same value with **another body** is refused (401, `replayed`). It matters
  where the signature does not cover the body (Mailgun signs `timestamp + token`, not `event-data`). `replay` needs
  `max_age` (`verify_timestamp`): rows older than twice the longest window (48 h) are pruned, and a request older
  than `max_age` is already refused.
- Refusals are audited as `webhook_refused` with the reason only; the raw body, headers and signature are never
  logged or audited.

### 5. Public-key signatures (`alg: ecdsa-sha256`, `alg: rsa-sha256`)
- SendGrid signs `timestamp + body` with ECDSA P-256 / SHA-256 (`X-Twilio-Email-Event-Webhook-Signature`, base64
  ASN.1 DER; `-Timestamp`). SNAP BI notifications (DANA, ShopeePay) sign
  `<METHOD>:<url>:<hex sha256 of the body>:<X-TIMESTAMP>` with SHA256withRSA (PKCS #1 v1.5).
- `key` names the auth field holding the vendor's **public** key (PEM, or base64 DER as SendGrid and DANA show it;
  RSA as PKIX or PKCS #1). A public key need not be a secret field (`sign_key_not_secret` does not apply);
  `key_encoding` and `key_prefix` do not apply. `encoding` is `base64` (default for these algs) or `hex`; no short
  prefix is stripped. A key that does not parse is 401 (`public key does not parse`).
- RSA verification against a certificate fetched at request time (Amazon SNS, PayPal's `PAYPAL-CERT-URL`) is **out
  of scope**: it needs pinned certificate hosts, a certificate cache and chain checks, and a fetch the sender
  controls; a separate contract.

### 6. Handshakes: `handshake:` on a webhook trigger
```yaml
    handshake:
      method: POST                         # GET (default) | POST
      when: "has(query.validationToken)"   # CEL
      respond:
        status: 200                        # 2xx, default 200
        content_type: text/plain           # text/plain (default) | application/json
        body: '{query.validationToken}'
        headers: {Cache-Control: no-store}
```
- A request of `method` for which `when` is true is the handshake: the kernel answers `respond` and starts nothing.
  `when` sees `query` (nested by dots, as `verify.challenge`), `headers`, `empty` (true when the raw body is empty)
  and `auth.<field>` (every accepted version is tried, as the challenge does). With `signed: true` the request is
  verified first (§3, §4) and `when` also sees `body` (Slack's `url_verification`); without it `when` may not read
  `body` (`verify_handshake`).
- A GET that is not a handshake is 405 (no handshake declared) or 401 (`handshake refused`). A POST for which `when`
  is false is an ordinary delivery.
- `respond.body` and `respond.headers` are templates over `{query.<name>}` (the literal name, `{query.hub.challenge}`),
  `{header.<Name>}` and, with `signed: true`, `{body.<path>}`. No `{auth.*}`: a handshake never answers a secret
  (`verify_handshake`). A placeholder without a value, a value with a control character, or a body over 4 KB is 400.
  With `application/json`, each filled value is escaped as a JSON string's content
  (`'{"challenge":"{body.challenge}"}'`).
- Every hook answer carries `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`.
- The kernel enforces the answer's shape whatever the file says: a content type other than `text/plain` or
  `application/json`, or a header the validator would refuse (above: custom `X-` headers only), answers 500.
- Shapes: Microsoft Graph (above); Dropbox `{when: "has(query.challenge)", respond: {body: '{query.challenge}'}}`;
  Meta `{when: "query.hub.mode == 'subscribe' && query.hub.verify_token == auth.verify_token", respond: {body:
  '{query.hub.challenge}'}}`; Slack `{method: POST, signed: true, when: "body.type == 'url_verification'", respond:
  {body: '{body.challenge}'}}`; Lalamove's connection test `{method: POST, when: empty}` (200, empty body).
- `verify.challenge` keeps working (it is the Meta shape); a trigger has one or the other (`verify_handshake`).

### 7. A value in the body equals a secret
```yaml
    verify:
      field: 'value[].clientState'
      equals: client_state
```
- `field` is a body path; `[]` walks a list and **every** item must have the value; none (an empty list, a missing
  field) is 401. Compared in constant time against every accepted version of `equals` (a secret auth field). Graph
  (Outlook, OneDrive, Teams) and Zoho CRM (`field: token`). `header` + `equals` keeps working.
- **Every declared check runs, and `verify:` fails closed.** A `signature` together with `header` + `equals` (or
  `field` + `equals`) must both pass. A `verify:` block that declares no usable check refuses every request (401,
  audited): an empty block, a key other than `signature`, `header`, `equals`, `field`, `challenge` (a typo such as
  `signatur`), `header` or `field` without `equals`, `equals` alone, `challenge` alone (it answers the GET only).
  A trigger without `verify:` at all is unverified, as before (it relies on `confirm:`). Before 0086 the kernel
  accepted every request in these cases (main had the same fail-open); the schema now closes `verify` to its five
  keys (`verify.signature` stays open for parked keys, which fail closed because the signature still runs).

### 8. Hash algorithms of body-field plain hashes
- `md5` joins `sha1`, `sha256`, `sha512` for `field` + `concat` (Shipper: `auth = md5(api key + url + "json")`, a
  per-org constant, so as strong as a shared token and no stronger). `md5` never runs as an HMAC: without `concat`
  the kernel answers 500 and the validator refuses it.

### 9. Validator
Both validators (Go and `tools/rangka_validate.py`), same codes and messages. Schema: trigger `body`, `handshake`;
`verify.field`; `verify.signature.{message, parse, timestamp, timestamp_format, max_age, replay, key_encoding,
key_prefix}`, `alg: ecdsa-sha256 | rsa-sha256`, concat alg `md5`. `verify` is closed to `signature`, `header`,
`equals`, `field`, `challenge`. `verify.signature` stays an open object: catalogue connectors park keys the kernel
does not read there (`payload:`, `public_key:`) and fail closed (401) until they move to `message:`; the listed
keys are typed.
- `verify_message`: an unknown placeholder in `message`, `timestamp` or `replay`; `{form.sorted}` without `body:
  form`; `{body.<path>}` with `body: text` or `none`; `{signature}` outside `replay`; `message` with `lines` or
  `concat`.
- `verify_parse`: `parse` without a `signature` role, a role other than `signature`/`timestamp`, an empty separator
  or pair; `parse` with `prefix` or `field`.
- `verify_timestamp`: `max_age` that is not a duration between 1s and 24h; `max_age` without a timestamp; `timestamp`
  that is not exactly one placeholder; both `timestamp` and a parse timestamp role; `replay` without `max_age`; a
  timestamp under `max_age` the signature does not cover; a `replay` placeholder the signature does not cover.
- `verify_message` also: a signed body path (in `field`, `message`, `timestamp`, `replay`) through a list index other
  than `0`.
- `verify_none`: a `verify:` with no usable check (no `signature`, and no `header` or `field` with `equals`).
- `verify_request_url` (warning): a `message` with `{request.url}` (set `auth.issuer`).
- `verify_handshake`: `handshake` on a poll trigger; no `when`; `respond.status` not 2xx; a `respond` placeholder
  naming `auth.` or (without `signed: true`) `body.`; `when` reading `body` without `signed: true`;
  `handshake` together with `verify.challenge`; a `respond.headers` name that is not a custom `X-` header (or is
  one of `X-Frame-Options`, `X-XSS-Protection`, `X-Content-Type-Options`, `X-Permitted-Cross-Domain-Policies`,
  `X-DNS-Prefetch-Control`, `X-Download-Options`, `X-Real-IP`, `X-Forwarded-*`).
- `verify_field`: `verify.field` without `equals`, or with `header`; `verify.header` without `equals`; `verify.equals`
  without `header` or `field`; `header` + `equals` naming no auth field of the connector.
- `verify_none` also: a `verify.signature` with neither `header` nor `field`. A trigger key the schema does not know
  (`verfy:`) is a schema error: the trigger object is closed.
- `verify_body_signature` also: `alg: md5` without `concat`.
- `sign_key_not_secret` applies to `verify.signature.key` except with `alg: ecdsa-sha256` or `rsa-sha256`, and to
  `verify.equals` with `field`.
- `verify_body_signature` now accepts `field` with `message` (an HMAC or ECDSA), and `md5` for `concat`.

### 10. Answers
| Case | Status |
| --- | --- |
| handshake | `respond` |
| a body that does not parse as declared | 400 |
| signature missing, does not match, parts incomplete, key not decodable | 401 |
| timestamp outside `max_age`, `replayed`, field not equal | 401 |
| `verify:` without a usable check, a signed list with more than one item, a signed form field sent twice, too many public-key signatures | 401 |
| an unsigned timestamp or replay value, `md5` as an HMAC, a handshake content type or header not allowed | 500 |
| verified | as before (200, 503 untested company connector, 502 confirm failed) |

## Test vectors
Kernel tests use the vendors' published examples where they exist (Slack's documented request, Twilio's documented
request, Svix's documented payload, Adyen's documented notification), and request-level tests through `/hooks/` for
form, multipart, empty, array, text, stale and future timestamps, replay with the same and another body, each
handshake shape, `clientState`, ECDSA, and key rotation.

## Out of scope
- Certificate-based verification (Amazon SNS, PayPal) and SNS subscription confirmation; PayPal's
  `verify-webhook-signature` postback (a POST from a webhook, which 0002 forbids); Microsoft Teams Bot Framework JWT.
  These connectors keep `confirm:` (a GET of the event) or stay experimental.
- Files in multipart webhooks (SendGrid Inbound Parse, Mailgun routes with attachments): text fields only; storing
  inbound files is a follow-up with 0068's attachment store.
- XML bodies and SOAP acknowledgements (Salesforce outbound messages).
- Paxel's substring signature parts, Jubelio's unpublished header name, HubSpot's percent-decoding of a hook URL that
  carries escaped characters (a Rangka hook URL has none).
- A custom answer body for ordinary deliveries (every vendor in the catalogue accepts any 2xx).

## Build order
1. Contract (this file).
2. Kernel: body kinds, emit variables, message, parse, keys, freshness, replay table, ECDSA, handshakes, field
   equals; tests with the published vectors and through `/hooks/`.
3. Schema 0.5 (+ embedded copy), both validators, `make compare-python`.
4. Skill `rangka-connectors`, website reference (REST API, contracts list).
5. rangka-connectors: move the listed triggers out of `experimental:` (separate change in that repo).
