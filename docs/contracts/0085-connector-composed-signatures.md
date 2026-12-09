# 0085: Connector composed signatures: HTTP-date, query in the target, HTTP version, signature inside a header

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors ·
Builds on: 0002 (refinement of 11 Nov 2026, canonical-line signatures), 0077 (request signing)

## Context
- Mekari's HMAC scheme (Talenta, Qontak CRM, Mekari Sign, Jurnal, Klikpajak: every product behind
  `api.mekari.com`) signs each request this way (Mekari's HMAC guide, public source
  `github.com/mekari-engineering/devcenter-kb`, `docs/hmac-authentication/index.md` at commit `20861240`):
  ```
  Date: Wed, 10 Nov 2021 07:24:29 GMT
  Authorization: hmac username="<client id>", algorithm="hmac-sha256", headers="date request-line", signature="<s>"
  s = base64(HMAC-SHA256(client secret, "date: <the Date value>\n<METHOD> <path?query> HTTP/1.1"))
  Digest: SHA-256=<base64 SHA-256 of the body>       (POST, PUT, PATCH, DELETE)
  ```
  It is the `hmac` credential format of draft-cavage HTTP Signatures as API gateways implement it: the `headers=`
  list names what is signed, `request-line` being the HTTP request line.
- `auth.sign` (0002, 0077) cannot express it:
  1. no HTTP-date placeholder (`{request.timestamp}` is ISO 8601);
  2. `{request.target}` is the path only, and Mekari signs the path with the query string;
  3. the signature can only end the header (`prefix` + signature), not sit inside a quoted parameter;
  4. the request line names the HTTP version, and the kernel's client may speak HTTP/2 to a server that offers it,
     in which case a gateway that rebuilds the request line from the request it received computes `HTTP/2.0`.
- The same header shape (signature inside a longer value) is wanted by other catalogue connectors (Indodana:
  `Bearer <api key>:<nonce>:<signature>`; Lalamove: `hmac <api key>:<epoch ms>:<signature>`), which need other
  placeholders as well.

## Decision

### 1. New placeholders (outgoing `auth.sign` only)
| Placeholder | Value |
| --- | --- |
| `{request.date_rfc7231}` | the call's time as an RFC 7231 HTTP-date, always GMT: `Wed, 10 Nov 2021 07:24:29 GMT` |
| `{request.target_query}` | the path and, when the URL has one, `?` and the query string exactly as sent (same bytes, same order, same encoding); `{request.target}` when there is no query |
| `{request.http_version}` | `HTTP/1.1`; a request whose `auth.sign` names it is sent over HTTP/1.1 only (§3) |

- One time per call: `{request.date_rfc7231}` and `{request.timestamp}` are the same instant, and a header and a
  line naming the same placeholder get the same value. Put it in a header to send it:
  `headers: {Date: '{request.date_rfc7231}'}`. `timestamp_offset` does not apply (an HTTP-date is GMT).
- `{request.target_query}` is the request target the HTTP client writes on the request line (Go's
  `URL.RequestURI()` of the URL that is sent). The query is the one the kernel rendered: a query written in `url:`
  keeps its own bytes; when the action has `request.query` keys, the whole query (with any written in `url:`) is
  sorted by name and encoded with `+` for a space and `%XX` otherwise.
  An URL without a path is `/`. A next-page URL (polling) signs its own query.
- `{request.target}` keeps its meaning (path only): Qontak CRM's published script signs the path only.

### 2. `auth.sign.value`: the signature inside a header
```yaml
auth:
  type: hmac
  fields:
    - {name: client_id, label: {id: Client ID HMAC}}
    - {name: client_secret, label: {id: Client secret HMAC}, secret: true}
  sign:
    alg: hmac-sha256
    key: client_secret
    encoding: base64
    header: Authorization
    value: 'hmac username="{auth.client_id}", algorithm="hmac-sha256", headers="date request-line", signature="{signature}"'
    headers: {Date: '{request.date_rfc7231}'}
    lines: ['date: {request.date_rfc7231}', '{request.method} {request.target_query} {request.http_version}']
```
- `value` is the whole value of `header`: a template over the same placeholders as `headers`, with `{signature}`
  (the encoded signature) exactly once. Without `value` the header is `prefix` + signature, as before.
- `value` and `prefix` do not go together. `{signature}` appears in `value` only (not in `lines` or `headers`).
- `value` names no secret auth field: the signature is the only thing the key produces that goes out. The kernel
  refuses any `{auth.<secret field>}` in `value` at send time (`private_key_sent`, the HMAC key included), as the
  validator does.
- A value filled into `value` (an auth field, a setting, a request value) may not hold `"`, `\` or a control
  character (below U+0020, or U+007F): it could close a quoted parameter and add another
  (`username="id", algorithm="none"`). The kernel refuses the call before it is sent (`sign_value_invalid`, not
  retried).
- `aws-sigv4` takes no `value` (it builds its own Authorization header, 0077 §1).
- `value` works with `alg: rsa-sha256` as well (draft-cavage `algorithm="rsa-sha256"`).

### 3. HTTP/1.1 for a signed request line
A request whose `auth.sign` (`lines`, `headers` or `value`) names `{request.http_version}` goes out on a connection
that offers only HTTP/1.1 (TLS ALPN `http/1.1`), with the same egress policy and client certificate as any other
call. The version is fixed before signing, so what is signed is what is sent. Writing `HTTP/1.1` as literal text in
a line does not pin the protocol: the validator warns (`sign_http_version`) and the kernel may speak HTTP/2.

### 4. draft-cavage HTTP Signatures, generally
With §1 to §3, a `headers="date request-line"` scheme (Mekari) and any scheme whose signed headers are among
`date`, `digest` (`SHA-256={request.digest}`), and headers the connector sets itself are expressible, with HMAC or
RSA. Not yet expressible: the `(request-target)` pseudo-header (it needs the method in lower case) and the `host`
header; they wait for a catalogue connector that needs them.

### 5. Validator
Both validators (Go and `tools/rangka_validate.py`), same codes and messages:
- schema: `auth.sign.value` (string).
- `sign_invalid`: `value` without `{signature}`, or with it more than once; `value` together with `prefix`;
  `{signature}` in `lines` or `headers`; `value` naming a secret auth field; `value` with `alg: aws-sigv4`.
- `sign_http_version` (warning): a `lines` entry, a `headers` value or `value` spells an HTTP version
  (`HTTP/1.1`) instead of `{request.http_version}`.

### 6. Failure codes at send time
0077 §6, plus `sign_value_invalid` (a value filled into `auth.sign.value` holds `"`, `\` or a control character;
not retried). A `value` without exactly one `{signature}` fails the call before it is sent; a secret auth field in
`value` is `private_key_sent`.

## Test vector
Mekari's own example (devcenter-kb `docs/hmac-authentication/php.md` lines 128 and 136 to 140, `ruby.md` lines 80 to
84, commit `20861240d62da99efc5bc69f5d9146df187fddc3`): `POST /v2/klikpajak/v1/efaktur/out?auto_approval=false`,
`Date: Wed, 10 Nov 2021 07:24:29 GMT`, secret `YOUR_MEKARI_API_CLIENT_SECRET` (the placeholder their `.env` names)
gives `6+Ah/UTmbqd+DDqlh6zYZ0HuCwVhtElYDOoucRPCaFg=`. (The Node page prints the same signature but signs a line
with two spaces before `HTTP/1.1` and a different secret name; it does not reproduce, the PHP and Ruby pages do.)
The kernel test signs this request through `auth.sign` and gets the published value.

## Out of scope
- `(request-target)`, `host`, `content-length` placeholders (§4); `{request.body}` and epoch placeholders (other
  contracts).
- Sending `Digest` only on requests with a body: a `headers` entry naming `{request.digest}` goes out on every call,
  the hash of nothing when there is no body. Mekari's guide asks for it on POST, PUT, PATCH and DELETE and says
  nothing about other calls; whether its gateway accepts it on a GET (the hash of nothing) is unconfirmed until a
  sandbox call. A per-header "only with a body" rule is a follow-up if it is refused.
- Inbound verification of these signatures (no Mekari webhook is signed).

## Build order
1. Contract (this file).
2. Kernel: placeholders, `value`, the HTTP/1.1 transport; tests with Mekari's published vector, and an end-to-end
   test where the server recomputes the signature from what it received (method, request URI, protocol, Date).
3. Schema 0.5 and both validators with identical reports (`make compare-python`).
4. rangka-connectors moves `experimental.sign` of `talenta`, `qontak_crm` and `mekari_sign` to `auth.sign` after the
   release that carries this.
