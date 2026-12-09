# 0077: Connector request signing: AWS SigV4, RSA-SHA256 and mTLS client certificates

Status: proposed (27 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors ·
Builds on: 0002 (refinement of 11 Nov 2026, canonical-line signatures), 0017 (connector secrets)

## Context
- `auth.sign` (0002) signs every outgoing request with an HMAC over canonical lines. That covers DOKU Non-SNAP and
  nothing else.
- Catalogue connectors keep three other schemes under `experimental:` because the kernel cannot run them:
  - **AWS Signature Version 4**: `amazon_ses` (`experimental.sign: {alg: aws-sigv4, service: ses, ...}`), `redshift`
    (`experimental.sigv4`), and the S3-compatible storage and AWS model APIs planned next.
  - **RSA-SHA256 (SHA256withRSA)**: the SNAP BI B2B access-token request (`bca`, `bri`, `bni`: `X-SIGNATURE` =
    base64 of SHA256withRSA over `client_id|X-TIMESTAMP`, the timestamp ISO 8601 with `+07:00`), DANA's transaction
    signature (`dana`), Flip's disbursement signature (`flip`), and Google service-account JWT assertions
    (`google_cloud_storage`).
  - **mTLS client certificates**: some Indonesian bank APIs require the partner's client certificate on the TLS
    connection.
- A private key is a secret like any other (0017): bound per org, never in a file, scrubbed, never logged.

## Decision

### 1. `auth.sign.alg: aws-sigv4`
```yaml
auth:
  type: hmac
  fields:
    - {name: access_key_id, label: {id: Access key ID}}
    - {name: secret_access_key, label: {id: Secret access key}, secret: true}
    - {name: session_token, label: {id: Session token}, secret: true, required: false}
    - {name: region, label: {id: Region}}
  sign:
    alg: aws-sigv4
    service: ses                    # the signing name (ses, s3, redshift-data, bedrock, ...)
    region: '{auth.region}'         # a literal or a template over {auth.x} and {settings.x}
    key_id: access_key_id           # auth field of the access key id (auth. prefix optional)
    key: secret_access_key          # secret auth field of the secret access key
    session_token: session_token    # optional secret auth field; sent as X-Amz-Security-Token when set
```
- The kernel builds the canonical request (method, canonical URI, canonical query, canonical headers, signed headers,
  hex SHA-256 of the body bytes as sent), the string to sign (`AWS4-HMAC-SHA256`, `X-Amz-Date`, the credential scope
  `<yyyymmdd>/<region>/<service>/aws4_request`) and the signing key (four HMAC-SHA256 steps from
  `AWS4<secret>`), then sets `X-Amz-Date` and
  `Authorization: AWS4-HMAC-SHA256 Credential=<key id>/<scope>, SignedHeaders=<names>, Signature=<hex>`.
- Signed headers: `host`, `x-amz-date`, and every `X-Amz-*` header of the request (`X-Amz-Target` of the Redshift
  Data API, `X-Amz-Security-Token`). `Content-Type` and `Accept` are not signed: the kernel sets them after rendering.
  Two request headers that differ only in case (`X-Amz-Target` and `x-amz-target`) are refused before signing: which
  one is signed and which one is sent would otherwise depend on map order.
- The host is lower-cased in the URL that is sent, and signed the same way.
- Canonical URI: for `service: s3` each path segment is decoded and encoded once with the AWS rules (unreserved
  characters `A-Z a-z 0-9 - _ . ~` stay, everything else is `%XX`), and the path is not normalised (an S3 key may
  contain `//` or `.`). For every other service the path as sent is normalised first (empty and `.` segments removed,
  `..` drops the segment before it, a trailing slash kept), then encoded once more (AWS's rule for non-S3 services).
  An URL without a path signs `/`.
- Canonical query: every name and value encoded with the same rules, sorted by name then value. The URL is sent with
  exactly that query string, so the vendor reads what was signed (a space goes out as `%20`, not `+`).
- `service: s3` also sends `X-Amz-Content-Sha256` (the body's hex SHA-256), which S3 and S3-compatible stores require.
- `header`, `lines`, `prefix`, `encoding` and `headers` do not apply (validator `sign_invalid`). Query-string
  presigning (presigned URLs) is out of scope.

### 2. `auth.sign.alg: rsa-sha256`
Same shape as the HMAC signature: `header`, `lines`, `headers`, `prefix`, `encoding` (base64 or hex, default hex).
`key` names a secret auth field holding a PEM private key: PKCS#1 (`RSA PRIVATE KEY`) or PKCS#8 (`PRIVATE KEY`, RSA
only), not encrypted. The kernel signs the joined lines with RSASSA-PKCS1-v1_5 over SHA-256 (SHA256withRSA, JWT RS256).
A PEM pasted into one line with literal `\n` (an environment variable) is read as if the newlines were real.

SNAP BI B2B access token:
```yaml
auth:
  sign:
    alg: rsa-sha256
    key: private_key
    encoding: base64
    header: X-SIGNATURE
    timestamp_offset: '+07:00'
    headers: {X-CLIENT-KEY: '{auth.client_id}', X-TIMESTAMP: '{request.timestamp}'}
    lines: ['{auth.client_id}|{request.timestamp}']
```
Two additions apply to every `auth.sign` (HMAC too):
- `timestamp_offset` (`+07:00`, `-05:00`): `{request.timestamp}` is the call's time in that offset,
  `2026-11-27T17:00:00+07:00`, instead of UTC with `Z`. One value per call: a header and a line naming it agree.
- `{request.digest_hex}`: lowercase hex of the SHA-256 of the body bytes as sent; without a body it is the hash of
  the empty string (SNAP, DANA). Unlike `{request.digest}`, its line is never left out. The body the kernel sends is
  compact JSON already, so "the minified body" of SNAP is the body as sent.

### 3. `auth.tls`: mTLS client certificate
```yaml
auth:
  fields:
    - {name: client_cert, label: {id: Sertifikat klien (PEM)}}
    - {name: client_key, label: {id: Kunci privat sertifikat (PEM)}, secret: true}
  tls: {client_cert: client_cert, client_key: client_key}
```
- Every action of the connector presents the certificate (with any intermediates in the same PEM) on its TLS
  connection. `client_key` must name a secret auth field; `client_cert` may be a plain field (a certificate is public).
- An unset field is `connector_needs_auth`. A pair that does not parse or does not match is `connector_key_invalid`.
- A request with a client certificate carries a secret: it uses https, goes to a declared host only, and follows
  redirects to the same host only (0017 §5).
- Pooling: the egress policy's transport comes first and the certificate is layered on it, so the certificate's
  connections dial through the policy (a private address is still `egress_refused`). The kernel keeps one transport
  per (catalogue or company policy, org, connector). When that slot's certificate changes (a rotation) its old
  transport is dropped and its idle connections closed; past 256 slots every transport is dropped the same way. No
  other cache holds a certificate. The TLS configuration has no session cache (a resumed session never carries
  another slot's identity) and a minimum of TLS 1.2.
- The OAuth2 refresh (0017 §8) and mail connections (0068) do not present it.

### 4. Secrets (0017)
- `auth.sign.key` (every alg), `auth.sign.session_token` and `auth.tls.client_key` name secret auth fields (validator
  `sign_key_not_secret`, `tls_key_not_secret`). They are scrubbed like every secret value (0017 §6); a key that does
  not parse is reported without its value.
- **A private key is never sent.** The `key` of `rsa-sha256` and `aws-sigv4` and the `client_key` of `auth.tls` may
  not appear as `{auth.<field>}` in an action's request, in `auth.sign` (`headers`, `lines`, `region`) or anywhere in
  `mail:` (the password, user name, sender or server fields), and may not be the first secret field of `auth.type: basic` (which the kernel sends as
  the Basic user name): validator `private_key_sent`, and the kernel refuses such a request at send time with
  `private_key_sent`. (An HMAC key keeps 0002's rules.)
- Every signed request (any `auth.sign` alg, HMAC included) and every `auth.tls` connector carries a secret, whether
  or not the key field is marked secret: https only, declared hosts only (`secret_host_refused`, 0017 §5). The
  validator already refuses a key that is not secret; the kernel holds the rule at send time anyway. An AWS
  URL templated by region (`https://email.{auth.region}.amazonaws.com`) therefore needs each regional host listed in
  `hosts:`; a host the list lacks is refused at send time.

### 5. Validator
Both validators (Go and `tools/rangka_validate.py`), same codes and messages:
- schema: `alg` adds `aws-sigv4` and `rsa-sha256`; `aws-sigv4` requires `service`, `region` and `key_id`; the other
  algs still require `header` and `lines`; `timestamp_offset` is `±HH:MM`; `auth.tls` requires both fields.
- `sign_invalid`: `aws-sigv4` with `header`, `lines`, `prefix`, `encoding` or `headers`; `key_id` naming no auth
  field; a `region` placeholder other than `{auth.<field>}` / `{settings.<field>}`.
- `sign_key_not_secret`: as before, plus `auth.sign.session_token`.
- `tls_key_not_secret`: `auth.tls.client_key` is not a secret auth field. `tls_invalid`: `auth.tls.client_cert`
  names no auth field.
- `private_key_sent`: §4.

### 6. Failure codes at send time
| Code | When | Retried |
| --- | --- | --- |
| `connector_needs_auth` | a key, key id, certificate or region field is unset | no |
| `connector_key_invalid` | a PEM that does not parse, is encrypted, is not RSA, or a certificate that does not match its key | no |
| `private_key_sent` | a request would carry a signing-only key (§4) | no |
| `secret_host_refused` | plain http, or a host not in `hosts:` | no |

The audit entry (`connector.error`) carries the code and a scrubbed message, never key material.

### 7. Behaviour changes to the existing HMAC signature (0002)
- A signing key field that is set but empty is now `connector_needs_auth`; before, the request was signed with an
  empty HMAC key.
- An HMAC-signed request now always needs https and a declared host (§4); before, it did only when its key field was
  marked secret (which the validator has required since 0002).

## Out of scope (follow-ups)
- **Signed token requests.** SNAP BI needs the B2B access token fetched with the RSA signature above, stored as a
  secret and refreshed before `expiresIn`, then an HMAC-SHA512 transaction signature that names it. Google service
  accounts need an RS256 JWT assertion posted to the token URL (`grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer`).
  Both are a token-acquisition step in front of the call (an `auth.token` block reusing this signer, JWT encoding
  `base64url`), not a request signature; they come in their own contract. Until then the SNAP token and Google
  service accounts stay under `experimental:`.
- **Per-action signing.** `auth.sign` signs every action. SNAP signs the token request one way and the transaction
  calls another; Flip signs only `create_disbursement`. An action-level `sign:` (override or off) is a follow-up.
- `{request.body}` (Flip signs the compact body itself) and query-in-target (`{request.target}` stays the path only).
- **Inbound** RSA verification (DANA notifications, Amazon SNS with its certificate URL, Google Pub/Sub OIDC JWT).
- AWS presigned URLs, GCS `GOOG4-RSA-SHA256` signed URLs, wildcard or region-derived `hosts:`.
- Encrypted PEM keys, EC keys (ES256), PSS padding.

## Build order
1. Contract (this file).
2. Kernel: SigV4 signer with AWS's published test-suite vectors; RSA signer with a fixed test key cross-checked by
   OpenSSL; `auth.tls` with an httptest TLS server that requires a client certificate.
3. Schema 0.5 and both validators with identical reports (`make compare-python`).
4. rangka-connectors moves the experimental blocks to the real keys after the release that carries this.
