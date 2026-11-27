# 0084: Connector OAuth2 grants: client credentials, JWT bearer, scopes and token request shapes

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors, rangka-ai
(skill text) · Builds on: 0002, 0017 §8 (OAuth2 refresh), 0077 (request signing), 0082 (account hosts, a tenant in
`token_url`)

## Context
- `auth.type: oauth2` (0017 §8) does one thing: before a call whose access token expires within a minute, the kernel
  posts `grant_type=refresh_token` with `refresh_token`, `client_id` and `client_secret` as a form to a fixed
  `auth.token_url`, under an advisory lock per (org, connector), and stores the answer as secrets. It sends no scope,
  never uses HTTP Basic, never sends JSON, never refreshes when the vendor answers 401, and turns every failure
  (a vendor outage included) into `needs_auth`.
- Most machine-to-machine APIs in the catalogue do not hand the owner a refresh token. They want:
  - **client credentials** (RFC 6749 §4.4): PayPal, VIDA, GoFood, GrabFood, GrabExpress, SATUSEHAT, Ninja Xpress,
    iSeller, Pawoon, Ayoconnect, Shopify (client credentials grant), Microsoft app-only access (Outlook, OneDrive,
    Teams, Excel Online, Power BI, Business Central, Dynamics 365) with the tenant in the token URL path, and the SNAP
    BI B2B access token (BCA, BNI, BRI) whose request is signed instead of carrying a client secret (0077 §2);
  - **a JWT bearer assertion** (RFC 7523) signed RS256 with a service-account private key: Google Cloud Storage,
    BigQuery, Google Business Profile (Google service accounts), Box (JWT app auth);
  - a `scope`, `audience` or `resource` parameter; the client authenticated with HTTP Basic instead of the form body;
    a JSON token request; answers whose fields are not `access_token` / `expires_in` (SNAP: `accessToken`,
    `expiresIn`).
- These connectors keep their token step under `experimental:` and cannot run.

## Decision

### 1. `auth` keys for `type: oauth2`
```yaml
auth:
  type: oauth2
  grant: client_credentials           # refresh_token (default) | client_credentials | jwt_bearer
  token_url: https://login.microsoftonline.com/{auth.tenant}/oauth2/v2.0/token
  scope: https://graph.microsoft.com/.default   # optional; sent as scope=
  audience: ...                       # optional; sent as audience=
  resource: ...                       # optional; sent as resource=
  client_auth: post                   # post (default) | basic | none
  token_body: form                    # form (default) | json
  token_params: {}                    # optional extra parameters; null drops a standard one
  token_headers: {}                   # optional headers of the token request
  token_sign: {}                      # optional: sign the token request (the auth.sign shape)
  token_response: {}                  # optional: where the answer keeps the token
  assertion: {}                       # jwt_bearer only
  fields:
    - {name: tenant, label: {id: Tenant ID}}
    - {name: client_id, label: {id: Client ID}}
    - {name: client_secret, label: {id: Client secret}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
```
None of these keys is allowed for another `auth.type` (`oauth2_grant_invalid`).

**`grant`**
| grant | body the kernel sends | the owner sets |
| --- | --- | --- |
| `refresh_token` (default, unchanged) | `grant_type=refresh_token`, `refresh_token` | `refresh_token` (and the client) |
| `client_credentials` | `grant_type=client_credentials` | the client (`client_id`, `client_secret`), or the signing key with `client_auth: none` |
| `jwt_bearer` | `grant_type=urn:ietf:params:oauth:grant-type:jwt-bearer`, `assertion=<JWT>` | the assertion key (§2) |

`scope`, `audience` and `resource` are added when set. They are text with `{auth.<field>}` (a field that is not secret)
and `{settings.<name>}` placeholders: `https://{auth.org}.crm.dynamics.com/.default`.

**`client_auth`**
- `post` (default, the old behaviour): `client_id` (required) and `client_secret` (when set) in the body.
- `basic`: `Authorization: Basic base64(client_id:client_secret)` (RFC 6749 §2.3.1, form-encoded first), nothing in
  the body. Both fields are required.
- `none`: no client credentials; the assertion (Google) or the request signature (SNAP) identifies the client.

**`token_body`**: `form` sends `application/x-www-form-urlencoded`; `json` sends the same parameters as one JSON
object of strings (`application/json`). `Accept: application/json` always.

**`token_params`**: extra body parameters, name → text with `{auth.<field>}` (secret fields too: they go to the token
host, like the client secret) and `{settings.<name>}`; a parameter of the same name replaces the standard one, and
`null` removes it. SNAP sends `{"grantType":"client_credentials"}`:
`token_params: {grant_type: null, grantType: client_credentials}`.

**`token_headers`**: headers of the token request, same placeholders as `token_params`.

**`token_sign`** (the hook for signed token requests): the `auth.sign` block (0002, 0077) applied to the token request
instead of the actions: same keys, same placeholders (`{request.timestamp}`, `{request.id}`, `{request.method}`,
`{request.target}`, `{request.digest}`, `{request.digest_hex}` with 0077), signed over the token body bytes as sent.
Its `key` names a secret auth field (`sign_key_not_secret`). Every algorithm `auth.sign` knows works here: HMAC today,
`rsa-sha256` and `timestamp_offset` once 0077 is in. SNAP BI B2B:
```yaml
auth:
  type: oauth2
  grant: client_credentials
  token_url: https://sandbox.bca.co.id/openapi/v1.0/access-token/b2b
  client_auth: none
  token_body: json
  token_params: {grant_type: null, grantType: client_credentials}
  token_sign:
    alg: rsa-sha256                 # 0077
    key: private_key
    encoding: base64
    header: X-SIGNATURE
    timestamp_offset: '+07:00'      # 0077
    headers: {X-CLIENT-KEY: '{auth.client_id}', X-TIMESTAMP: '{request.timestamp}'}
    lines: ['{auth.client_id}|{request.timestamp}']
  token_response: {access_token: accessToken, expires_in: expiresIn}
```

**`token_response`**: `access_token`, `expires_in`, `expires_at`, `refresh_token`: a dotted path into the JSON answer
(`data.accessToken`). Defaults are the RFC names (`expires_at` has none). `expires_in` (seconds from now) may be a
number or a string of digits (SNAP); `expires_at` is an absolute expiry, Unix seconds or RFC 3339, and wins over
`expires_in`. An answer without an access token at that path is a failed token request.

**`token_url`** may carry `{auth.<field>}` of a field that is not secret, path-escaped (the same rule as 0082's
`tokenURL`):
- in the path: the Microsoft tenant (`/{auth.tenant}/oauth2/v2.0/token`), Ninja Xpress's country
  (`/{auth.country_code}/2.0/oauth/access_token`);
- in the host, to pick one of the connector's fixed hosts, as action URLs already do: PayPal's
  `https://{auth.api_host}/v1/oauth2/token` with `hosts: [api-m.paypal.com, api-m.sandbox.paypal.com]`. Such a
  connector must declare `hosts:` (`oauth2_placeholder`), and the rendered host must be one of them at send time
  (`secret_host_refused` otherwise, 0017 §5). A host per customer account is 0082's pattern;
- a fixed query string stays as written: SATUSEHAT and Ayoconnect send `?grant_type=client_credentials` in the URL
  and the credentials in the body (`token_params: {grant_type: null}`).
An unset field is `connector_needs_auth`. The host is held to `hosts:` as before (0017 §5).

### 2. `assertion` (jwt_bearer)
```yaml
auth:
  type: oauth2
  grant: jwt_bearer
  token_url: https://oauth2.googleapis.com/token
  client_auth: none
  assertion:
    key: service_account_key        # secret auth field: a PEM private key, or the service account's JSON key file
    key_id: private_key_id          # optional auth field: the JWT header's kid
    iss: '{auth.client_email}'      # optional with a JSON key file (its client_email)
    sub: '{auth.subject}'           # optional (domain-wide delegation; Box: the enterprise or user id)
    aud: https://oauth2.googleapis.com/token     # optional; default: the rendered token_url
    ttl: 3600                       # seconds, 1..3600, default 3600 (Box: 60 at most)
    claims: {scope: 'https://www.googleapis.com/auth/devstorage.read_write'}   # more claims (Google's scope, Box's box_sub_type)
```
- The kernel builds a JWT with header `{"alg":"RS256","typ":"JWT"}` (`kid` with `key_id`) and the claims `iss`,
  `sub` (when set), `aud`, `iat` (now), `exp` (now + `ttl`), `jti` (a random UUID) and `claims`, signs it with
  RSASSA-PKCS1-v1_5 over SHA-256 (as 0077 §2: PKCS#1 or PKCS#8 RSA, not encrypted, a PEM pasted with literal `\n`
  read as newlines), and posts it as `assertion`.
- A JSON key file (`{"type": "service_account", "private_key": …, "client_email": …, "private_key_id": …}`) is read
  for its key; `iss` defaults to its `client_email` and `kid` to its `private_key_id`. The owner pastes the file as it
  was downloaded.
- `iss`, `sub`, `aud` and string `claims` take `{auth.<field>}` (not secret) and `{settings.<name>}`. `claims` may
  not set `iss`, `sub`, `aud`, `iat`, `exp` or `jti` (`oauth2_assertion_invalid`).
- The assertion key never leaves the kernel: it may not appear as `{auth.<field>}` in an action, `token_params`,
  `token_headers`, `token_sign` or the assertion's claims (`private_key_sent`, 0077 §4; refused at send time too).
- A key that does not parse is a failed token request (`connector_needs_auth`), reported without its value.
- An encrypted key (Box's downloaded config) is out of scope: the owner decrypts it once (`openssl pkey`) and pastes
  the PEM.

### 3. Where the token lives
- `access_token` and `expires_at` are written by the kernel. A connector with `grant: client_credentials` or
  `jwt_bearer` declares them as `{name: access_token, secret: true, required: false}` and
  `{name: expires_at, required: false}` (`oauth2_token_field`), so they are scrubbed and the Console shows them as
  optional: the owner pastes nothing there. A `refresh_token` connector declares them as before.
- `db` driver: they are secrets of the org (versions, `set_by: system:oauth2`), shared by every kernel instance.
- `env`, `file`, `vault`: they cannot be written, so the kernel keeps them in the memory of the instance, per
  (org, connector), never on disk, in a log or the audit trail; a restart obtains a new one. The scrubber covers them.
- For `client_credentials` and `jwt_bearer` a missing access token does not make the connector `needs_auth`: the kernel
  obtains one before the first call. `needs_auth` lists the owner's fields only.

### 4. When the kernel obtains a token
- Before a call (and a poll, a webhook confirm) when the access token is missing or expires within a minute, as today,
  for every grant.
- **Once on 401.** When a call of an `oauth2` connector is answered `401`, the kernel obtains a new token (unless
  another worker already replaced the refused one), renders the request again and sends it once more. The second
  answer stands, whatever it is. A `401` on the token request itself is a failed token request (below).
- **One at a time.** One token request per (org, connector) on the instance (single flight), under the advisory lock
  of 0017 §8 across instances. A caller that waited reads the token the first one stored and sends nothing.
- **Failures.**
  - The token endpoint refuses (400, 401, 403, or an answer without an access token), a credential does not parse, or
    the address is refused: the access token is dropped, `connector.needs_auth` is audited with code
    `oauth2_token_failed` (refresh_token: `oauth2_refresh_failed`, as before), and the call fails
    `connector_needs_auth` (not retried).
  - The token endpoint cannot be reached, times out, or answers `429` or `5xx`: the call fails `oauth2_token_unavailable`
    and is retried like a `5xx` call. Nothing is dropped.
  - A credential the grant needs is not set: `connector_needs_auth`, nothing is sent and nothing is audited for the
    token.
- Secrets in the token request (client secret, Basic header, refresh token, assertion, signature key) and the token
  answer never reach a log, the audit trail, a job or the dead-letter queue: the vendor's error text is scrubbed with
  every secret of the connector, the Basic credential and the assertion included (0017 §6).

### 5. Validator (Go and `tools/rangka_validate.py`, same codes and messages)
- schema: the keys of §1 and §2 under `auth`; `token_sign` has the shape of `auth.sign`.
- `oauth2_grant_invalid` (error): a key of §1 on an `auth.type` other than `oauth2`; `assertion` without
  `grant: jwt_bearer` or `jwt_bearer` without `assertion`; a field the grant and `client_auth` need is not declared
  (`refresh_token`; `client_id`; `client_secret` for `basic` and for `client_credentials` with `post`).
- `oauth2_token_field` (error): `client_credentials` or `jwt_bearer` without `access_token` declared secret and not
  required, or without `expires_at` declared not required.
- `oauth2_placeholder` (error): a placeholder in `token_url` (only `{auth.<field>}`, not secret; in the host only with
  `hosts:` declared), `scope`,
  `audience`, `resource`, `token_params`, `token_headers` or the assertion that names an unknown field, a secret where
  one is not allowed (§1, §2), or another kind (`{input.x}`).
- `oauth2_assertion_invalid` (error): `assertion.key_id` names no auth field; a reserved claim in `claims`.
- `sign_key_not_secret` (0002): also `assertion.key` and `token_sign.key`.
- `private_key_sent` (0077 §4): also `assertion.key` (§2).

## Merge order with 0077 and 0082
- 0082 (`feat/connector-account-host`) also templates `token_url` (`Runtime.tokenURL`, account hosts in the host), binds
  each stored token to the account the request started with (`SetBound`) and adds `oauth2_field_not_secret`. Merge
  0082 first: this branch's `tokenURL` is then replaced by 0082's (the same rule: non-secret `{auth.x}`,
  path-escaped), the token writes of §3 and the in-memory store go through `SetBound` with the account snapshot, and
  0082's check of a templated `token_url` host (`secret_host_undeclared`) must accept a `{auth.x}` host that renders to
  one of the fixed `hosts:` (§1), as it does for action URLs; `oauth2_placeholder` then leaves account-host patterns
  to 0082. `oauth2_field_not_secret` and `oauth2_token_field` may both report an `access_token` that is not secret;
  that is intended.
- 0077 (`feat/connector-signing`) brings `rsa-sha256`, `timestamp_offset`, `{request.digest_hex}` and its own PEM
  reader. `token_sign` uses whatever `auth.sign` knows, so SNAP's B2B token runs once both are in; the JWT signer of §2
  then uses 0077's PEM reader (one implementation).

## Out of scope
- The authorization code flow in the Console (an owner clicking "connect"): refresh_token connectors still take a
  pasted refresh token.
- Token exchange (RFC 8693), device code, password grants, mTLS client authentication (RFC 8705), `private_key_jwt`
  client authentication, encrypted PEM keys, EC keys (ES256), a token returned in a header.
- Per-action tokens (one connector, two token endpoints).

## Build order
1. Contract (this file).
2. Kernel: grants, token request shapes, JWT assertion, memory store for read-only drivers, single flight, 401 retry,
   failure split; httptest token servers per grant.
3. Schema 0.5 and both validators with identical reports (`make compare-python`).
4. rangka-connectors moves its experimental token steps to these keys after the release that carries this.
