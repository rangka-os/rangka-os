# 0087: Connector small gaps: text and hash functions, answer headers, epoch and body placeholders, per-action signing, Basic with a password

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors ·
Builds on: 0002 (connector runtime, canonical-line signatures), 0017 (connector secrets), 0077 (request signing),
0085 (composed signatures)

## Context
The "Needs from the kernel" sections of the catalogue (rangka-connectors, 28 Nov 2026) left, after 0077 and 0079 to
0086, a set of small gaps that many connectors share:
- **Hashing and text in expressions.** Meta Conversions API and TikTok Ads want an email or phone hashed with SHA-256
  before it is sent; Mailchimp addresses a member by the MD5 of the lower-case email; Gmail's `send` takes a base64url
  message; Outlook's delta link must be cut into its `$deltatoken`. The dialect has `replace` and `trim`, no hash, no
  base64, no `split`, no `substring`.
- **Answer headers.** WooCommerce pages with `X-WP-TotalPages` and `Link`; Azure Document Intelligence answers
  `202` with an `Operation-Location` to poll; Azure Blob returns the blob's `ETag`; Google resumable uploads return a
  `Location`. `output:` sees the answer's body only.
- **Epoch and body placeholders in `auth.sign`.** Lalamove signs `<epoch ms>\r\n<METHOD>\r\n<path>\r\n\r\n<body>`;
  Indodana `Bearer <key>:<epoch s>:<signature>`; Kirim.Email and BPJS Kesehatan sign an epoch-seconds timestamp they
  also send; Flip signs the body itself (RSA); iPaymu sends a `YYYYMMDDHHmmss` timestamp header. `auth.sign` has an
  ISO timestamp and body digests only.
- **Per-action signing.** `auth.sign` signs every action; Flip signs `create_disbursement` only (0077 Out of scope).
- **Basic with a password.** `auth.type: basic` sends the first secret field as the user name with an empty password.
  Twilio (account SID : auth token), WooCommerce (consumer key : secret), Atome, Finpay and SiteMinder (user :
  password), Mailgun (`api` : key), Zendesk (`<email>/token` : token) and Freshdesk (key : `X`) need a user and a
  password.

## Decision

### 1. Functions of the expression dialect (kernel)
Added to the kernel's CEL (`kernel/internal/cel`), so they work wherever the kernel evaluates an expression: flows,
connector `input` defaults, `output`, `emit`, poll `input`, `next` and `cursor`. The device evaluator (`engine.js`) does
not run them, like `epoch()`: do not use them in a field a paired device computes. They are pure (same input, same
answer; no clock, no randomness, no network) and bounded (below). No expression can read an auth value, so none of
them is a keyed hash: an HMAC in an expression could only be computed over a key put in a flow.

| Function | Gives |
| --- | --- |
| `sha256(s)`, `sha512(s)`, `sha1(s)`, `md5(s)` | the hash of the UTF-8 bytes of `s`, lower-case hex; `sha256(s, 'base64')` gives standard base64 (padded) instead, `'hex'` is the default |
| `base64_encode(s)` | standard base64 (RFC 4648 §4, padded) of the UTF-8 bytes of `s` |
| `base64url_encode(s)` | URL-safe base64 (RFC 4648 §5) without padding (JWT, Gmail `raw`) |
| `base64_decode(s)` | the text whose bytes `s` encodes. Canonical input only: one alphabet (standard or URL-safe, never both), correct padding or none, no line breaks, no stray bits (`aGl=` is refused); bytes that are not UTF-8 are an error |
| `url_encode(s)` | `s` escaped as a query component (`application/x-www-form-urlencoded`: a space is `+`) |
| `url_decode(s)` | the reverse (`+` is a space); a bad `%` escape is an error |
| `url_query(u, name)` | the first value of the query parameter `name` in the URL (or `?query`) `u`, decoded; null when it is absent. Only a malformed pair of that name (a bad `%` escape, a `;`) is an error; other pairs are skipped |

Methods on text (the names and semantics of the CEL strings extension; indexes count code points, not bytes):

| Method | Gives |
| --- | --- |
| `s.split(sep)`, `s.split(sep, n)` | a list of texts; with `n`, at most `n` items, the last holding the rest (`n < 0`: all, `0`: an empty list). An empty `sep` splits into characters |
| `s.substring(start)`, `s.substring(start, end)` | the characters from `start` up to (not including) `end`; an index below 0, past the end, or `start > end` is an error |
| `s.indexOf(t)`, `s.lastIndexOf(t)` | the first (last) index of `t` in `s`, `-1` when absent |

- **Null and empty.** A hash, encode or decode function, `url_query` and `url_encode` return null for null. A hash
  also returns null for `''` (an empty email is not hashed into a value that matches every other empty one). Other
  arguments that are not text are an error (write `string(x)`).
- **Bounds.** Every argument text is at most 1 MiB (1,048,576 bytes); a longer one is an error. `split` gives at
  most 10,000 items.
- An error inside `output:` leaves that output null, as today; in a flow it fails the step, as today.
- **List filters.** A records list filter (`?filter=`, aggregates, the MCP query tool, print-format related lists:
  every filter evaluated per row in the client scope) refuses `split()` (400 `filter: split() is not available in a
  list filter`). The evaluator has no step or size budget yet, and `split` is the one function that turns a scalar
  into a list (`w.split('').exists(a, w.split('').exists(b, false))` costs seconds per row). The other functions are
  allowed there: their outputs are bounded by their 1 MiB inputs. When the allocation-aware evaluation budget of
  contract 0081 (branch `feat/connector-field-mapping`: `cel.Env` `MaxSteps`, `MaxString`, `MaxItems`) merges, it
  applies to client filters and `split` may be allowed again under it. The existing growth of `replace` (a field
  replaced into itself) predates this contract and is tracked separately.
- **Paired devices.** The device evaluator does not run these functions; a field a paired device computes that uses
  one fails there with `Unknown function`. A validator warning for kernel-only functions in such fields (for all of
  them, `epoch()` and `add_months()` included) is a follow-up: the validators do not know today which fields a device
  computes.

Examples:
```yaml
# a flow before Meta CAPI: hash the normalised email
input: {em: "sha256(customer_email.trim().lowerAscii())"}
# Mailchimp member id
input: {subscriber_hash: "md5(email.lowerAscii())"}
# Outlook: keep the delta token of the delta link (contract 0002 poll cursor)
cursor: "url_query(delta_link, '$deltatoken')"
```

### 2. Answer status and headers in `output:`
An action's `output:` expressions see one more variable, `http`:

| Name | Value |
| --- | --- |
| `http.status` | the answer's status code (an integer; only 2xx answers reach `output:`) |
| `http.headers` | a map of the answer's headers, names in lower case; a header sent several times is one text, the values joined with `, ` (RFC 9110 §5.3). `Set-Cookie` is never in it |
| `http.links` | the `Link` header (RFC 8288) as a map from each `rel` to its URL (the first link of a rel wins; a relative URL is resolved against the request URL). Parameters are read outside quoted strings, only a link's first `rel` counts, and a link whose `anchor` is not the request URL is ignored |

```yaml
actions:
  - name: list_orders
    request: {method: GET, url: 'https://{auth.site}/wp-json/wc/v3/orders', query: {page: '{input.page}'}}
    output:
      orders: response
      total_pages: "int(http.headers['x-wp-totalpages'])"
      next_url: "http.links.next"
triggers:
  - name: order_changed
    via: poll
    action: list_orders
    next: next_url
```
- `http` exists in `output:` only. A poll's `next`, `cursor` and `emit` read the mapped output, so a header reaches
  them through an output. Without `output:` the answer body is kept as before, without headers.
- An answer field named `http` is still readable as `response.http`; `http` alone is the answer's metadata.
- Header values pass the scrubber with the rest of the output (a secret echoed in a header is removed).
- The kernel reads at most 100 header fields of 8 KB each into `http.headers` (more are ignored; a longer value is
  cut at a character boundary); the HTTP client's own limit on the whole header block still applies.

### 3. Placeholders in `auth.sign`
Outgoing `auth.sign` (0002, 0077, 0085) takes four more placeholders:

| Placeholder | Value | Where |
| --- | --- | --- |
| `{request.epoch}` | the call's time in whole Unix seconds | `lines`, `headers`, `value` |
| `{request.epoch_ms}` | the call's time in Unix milliseconds | `lines`, `headers`, `value` |
| `{request.timestamp_compact}` | the call's time as `YYYYMMDDHHmmss` (`20261128143005`), in `timestamp_offset` when set, else UTC | `lines`, `headers`, `value` |
| `{request.body}` | the body exactly as sent, as text; `''` when there is no body (its line is kept) | `lines` only |

- One instant per call: `{request.epoch}`, `{request.epoch_ms}`, `{request.timestamp}`,
  `{request.timestamp_compact}` and `{request.date_rfc7231}` name the same time.
- `{request.body}` is signed, never sent: in `headers`, `value`, or an `aws-sigv4` `region` or `service` (they go into
  the Authorization header) it is refused (validator `sign_invalid`; at send time
  the call fails before anything is sent). A body above 1 MiB fails the call before it is sent (`sign_body_too_large`,
  not retried). With 0083 merged, the body is the encoded text (JSON, form, XML, raw text); a multipart or file body
  cannot be signed this way (0083 §8).
- `lines` are joined with `\n` (0002). A vendor joining with `\r\n` writes `\r` at the end of each line
  (YAML double quotes): Lalamove below.

```yaml
# Lalamove: Authorization: hmac <key>:<epoch ms>:<hex HMAC-SHA256 of "<ms>\r\n<METHOD>\r\n<path>\r\n\r\n<body>">
auth:
  sign:
    alg: hmac-sha256
    key: api_secret
    encoding: hex
    header: Authorization
    value: 'hmac {auth.api_key}:{request.epoch_ms}:{signature}'
    headers: {Request-ID: '{request.id}'}
    lines: ["{request.epoch_ms}\r", "{request.method}\r", "{request.target}\r", "\r", "{request.body}"]
# Indodana: Authorization: Bearer <key>:<epoch s>:<hex HMAC-SHA256 of "<key>:<epoch s>">
    value: 'Bearer {auth.api_key}:{request.epoch}:{signature}'
    lines: ['{auth.api_key}:{request.epoch}']
# Flip: X-Signature: base64 SHA256withRSA of the body (create_disbursement only, §4)
    alg: rsa-sha256
    key: private_key
    encoding: base64
    header: X-Signature
    lines: ['{request.body}']
```

### 4. Per-action signing
An action may say `sign: false`: `auth.sign` is not applied to it (no signature header and no `auth.sign.headers`).
Everything else about the action is unchanged: a connector with `auth.sign` still sends every action, signed or not,
over https to a declared host only (0077 §4), its own `{auth.x}` placeholders carry secrets as before, a key that only
signs is still never sent (0077 §4), and `auth.type` (Basic, OAuth2 token) still applies.
- `sign` on an action takes `false` only (schema). `sign: false` on a connector without `auth.sign` is an error
  (`sign_invalid`): it would read as if something were signed.
- Named alternative signatures (one connector, two signing schemes) are out of scope; SNAP BI's token request is
  signed by 0084's `token_sign`, apart from the actions' `auth.sign`.

### 5. Basic with a user name and a password
```yaml
auth:
  type: basic
  fields:
    - {name: account_sid, label: {id: Account SID}}
    - {name: auth_token, label: {id: Auth token}, secret: true}
  basic: {username: '{auth.account_sid}', password: '{auth.auth_token}'}
# Mailgun:  basic: {username: api, password: '{auth.api_key}'}
# Zendesk:  basic: {username: '{auth.email}/token', password: '{auth.api_token}'}
# Freshdesk: basic: {username: '{auth.api_key}', password: X}
```
- `auth.basic` goes with `type: basic` only. `username` and `password` are templates over `{auth.<field>}`,
  `{settings.<field>}` and literal text; at least one of them names a secret auth field. The kernel sends
  `Authorization: Basic base64(username ":" password)` on every action that does not set its own `Authorization`.
- Without `auth.basic`, `type: basic` keeps today's rule (first secret field, empty password).
- A Basic credential always carries a secret (https and a declared host, 0017 §5); the encoded credential and every
  secret field it names are scrubbed.
- An unset field it names is `connector_needs_auth`. A rendered user name holding `:` (RFC 7617 §2) or a control
  character, or a password holding a control character, fails the call before it is sent (`basic_invalid`, not
  retried). A key that only signs (0077 §4) in either template is `private_key_sent`.

### 6. Validator
Both validators (Go and `tools/rangka_validate.py`), same codes and messages:
- schema 0.5: `auth.basic {username, password}` (strings, both required); action `sign` (`false` only).
- The function and method names of §1 are known (`unknown_function` / `unknown_method` no longer fire for them).
- `sign_invalid` (error): `{request.body}` in `auth.sign.headers`, `auth.sign.value`, `region` or `service`; an action `sign: false` on a
  connector without `auth.sign`.
- `basic_invalid` (error): `auth.basic` with a `type` other than `basic`; a placeholder other than `{auth.<field>}`
  or `{settings.<field>}`, an `{auth.x}` that is not an auth field, or a `{settings.x}` that is not a setting; no secret auth field named in either template;
  a literal `:` in `username`.
- `private_key_sent` (error, 0077): `auth.basic` names a key that only signs.

### 7. Failure codes at send time
0077 §6 and 0085 §6, plus `sign_body_too_large` (a body above 1 MiB named by `{request.body}`) and `basic_invalid`
(§5). Neither is retried.

## Out of scope (follow-ups)
- Keyed hashes and computed fields in a request **body** (Duitku, TriPay, Faspay, NICEPAY, Espay: a signature field
  over body values and a secret): a request-side computed field that may read auth values.
- Query-string signing (TikTok Shop, Lazada, Shopee: `sign` as a query parameter over the sorted query).
- Response decryption (BPJS Kesehatan: AES then LZ-String), session cookies (SAP Business One), CSRF fetch-then-post
  (SAP S/4HANA), login calls that store a token (Jubelio, Accurate sessions, Brick's per-request token).
- `confirm:` with a POST status action (Duitku, Espay, Faspay, NICEPAY, Winpay, OY, DANA, ShopeePay).
- A secret in a JSON request body (`allow_secret_in: [body]`: Kredivo, WatZap, Zenziva) and in the URL path
  (Telegram; the path is done by contract 0161, `secret_in_path`; the body by contract 0163, `secret_in_body`).
- Binary answers stored as attachments (DocuSign, VIDA, Mekari Sign, Azure Blob), a file as base64 text (Document AI,
  Azure Document Intelligence).
- A non-2xx answer read as an answer (VIDA `440`), answer headers on a failed call.
- An evaluation budget for every CEL evaluation (steps, string size, list size), then `split` in list filters (§1).
- A validator warning for kernel-only functions in fields a paired device computes (§1).

## Build order
1. Contract (this file).
2. Kernel: the functions and methods with table tests (bounds, null, errors); `http` in `output:` with an httptest
   server (headers, repeated headers, `Link`, `Set-Cookie` left out, scrubbing); the placeholders with Lalamove's and
   Indodana's published recipes recomputed in the test; `sign: false`; `auth.basic` (Twilio shape, `:` refused,
   scrubbed, needs_auth).
3. Schema 0.5 and both validators with identical reports (`make compare-python`).
4. rangka-connectors: lalamove, indodana, kirim_email, bpjs_kesehatan (signature only), flip, ipaymu (timestamp
   header) move their `experimental.sign` to `auth.sign`; twilio, woocommerce, mailgun, zendesk, freshdesk, atome,
   finpay, siteminder move to `auth.basic`; woocommerce paging and Azure Document Intelligence's `Operation-Location`
   read `http`; meta_commerce and tiktok_ads document `sha256()` for flows. `tests/check_fixtures.py` learns the
   functions of §1 it evaluates and an `http` key in action fixtures.
