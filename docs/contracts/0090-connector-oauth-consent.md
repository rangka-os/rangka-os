# 0090: Connector OAuth consent: app registry and the authorization code flow

Status: proposed (28 Nov 2026) · Owner: rangka-os (schema, validators, kernel, Console) · Affects: rangka-connectors
(every `auth.type: oauth2` connector whose vendor runs a consent screen), rangka-cloud (host apps, §3.3; private),
rangka-ai (skill text) · Builds on: 0002, 0017 §3 and §8, 0033, 0042 (the kernel as an OAuth client), 0063 (host
services) · Merges with: 0082 (account hosts), 0084 (OAuth2 grants), see "Merge order"

## Context
- `auth.type: oauth2` (0017 §8) refreshes an access token at `auth.token_url` with `refresh_token`, `client_id` and
  `client_secret`, all of them auth fields the owner pastes. The owner registers an OAuth app at the vendor, runs the
  consent somewhere else (a vendor playground, Graph Explorer, a curl script) and copies two tokens into the Console.
  Google Sheets, Gmail, Drive, Calendar, Outlook, OneDrive, Teams, Xero, QuickBooks, Zoho CRM, HubSpot, Box, Dropbox,
  Salesforce and the rest of the catalogue's consent-based connectors say so in their header comment ("the consent
  screen is not run by the kernel").
- A business owner expects one button: "Sambungkan", the vendor's consent screen, back to Rangka, done.
- The kernel already runs one authorization code flow, as a relying party of an upstream sign-in provider (0042):
  state and PKCE verifier stored server-side for 10 minutes and used once, a browser-binding cookie, the redirect
  URI derived from `auth.issuer`. This contract reuses that shape for connectors.
- Three different parties may own the OAuth app (the `client_id` and `client_secret` the vendor issued):
  1. the owner, who registered their own app (today's only option);
  2. whoever runs the installation, with one app per vendor for every org and connector on it (a self-hosted
     company, a partner, a dedicated installation);
  3. the host (0063, today Rangka Cloud), whose verified app the vendor already approved. 0063 §2 sets the rule
     that a host's account-wide credentials never enter a tenant kernel: a company controls its `system.rk`, flows
     and company connectors, so a shared client secret in its kernel is lost to that company.

## Decision

### 1. The connector declares consent: `auth.consent`
```yaml
hosts: [sheets.googleapis.com, oauth2.googleapis.com, accounts.google.com, openidconnect.googleapis.com]
auth:
  type: oauth2
  token_url: https://oauth2.googleapis.com/token
  consent:
    app: google                                   # optional: the shared app this connector may use (§3)
    authorize_url: https://accounts.google.com/o/oauth2/v2/auth
    scopes: [https://www.googleapis.com/auth/spreadsheets, openid, email]
    scope_separator: ' '                          # optional, default ' ' (a vendor that wants commas: ',')
    pkce: true                                    # optional, default true: S256
    params: {access_type: offline, prompt: consent}   # optional extra query parameters, literal text
    issuer: https://accounts.google.com           # optional: the authorization server's issuer (RFC 9207)
    userinfo: {url: https://openidconnect.googleapis.com/v1/userinfo, account: email}   # optional
    revoke_url: https://oauth2.googleapis.com/revoke   # optional
    revoke_token: refresh_token                   # optional: refresh_token (default) | access_token
  fields:
    - {name: client_id, label: {id: Client ID OAuth}, required: false}
    - {name: client_secret, label: {id: Client secret OAuth}, secret: true, required: false}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: refresh_token, label: {id: Refresh token}, secret: true, required: false}
    - {name: expires_at, label: {id: Kedaluwarsa}, required: false}
```
- `authorize_url`: https, no query string or fragment (parameters go in `params`). Its path may carry
  `{auth.<field>}` of a non-secret auth field (a Microsoft tenant: `/{auth.tenant}/oauth2/v2.0/authorize`); the value
  is checked like a 0084 §1 `token_url` value (only letters, digits, `-`, `.` and `_`, not `.` or `..`) and a value
  that fails or is unset refuses the start (`409 consent_field_missing`). No placeholder in the host.
- `scopes`: one or more scopes, joined with `scope_separator` into `scope=`. A scope has no whitespace and no
  separator character. Incremental consent is not part of this contract: a new scope is a new connector version and
  the owner presses "Sambungkan" again.
- `params`: extra authorization parameters (`access_type`, `prompt`, `audience`, `duration`, `token_access_type`),
  literal strings. The kernel's own parameters cannot be set here: `response_type`, `client_id`, `redirect_uri`,
  `state`, `scope`, `code_challenge`, `code_challenge_method`.
- `pkce`: the kernel sends `code_challenge` (S256 of a 43-character random verifier) and `code_challenge_method=S256`
  on every start and `code_verifier` on the exchange. `pkce: false` is for a vendor that refuses the parameters and
  is a validator warning; plain PKCE is never used. A public client (an owner or site app without a client secret)
  never runs without PKCE (RFC 9700 §2.1.1): the start answers `409 pkce_required`.
- `issuer`: when the vendor's authorization response carries `iss` (RFC 9207), it must equal this value. A callback
  that carries `iss` for a connector without `issuer`, or another value, is refused (`issuer_mismatch`). A connector
  that declares `issuer` requires `iss` on every callback (RFC 9207 §2.4, `issuer_mismatch` when it is missing); declare
  it for every vendor that sends `iss`. Without `issuer` a callback without `iss` is accepted; the state still names the
  connector (§4). A host app's callback comes from the host, which checks the vendor's `iss` itself (§3.3).
- `userinfo`: after the exchange the kernel sends `GET url` with the new access token and keeps the text at the
  dotted path `account` (`email`, `user.login`, `data.name`) as the connected account's label, at most 200
  characters. It is shown in the Console; it is not a credential. A failed userinfo call leaves the label empty and
  does not fail the connection.
- `revoke_url`: on "Putuskan" the kernel posts `token=<revoke_token>` (and `token_type_hint`) with the client's
  credentials (RFC 7009). Without it, "Putuskan" only deletes the tokens.
- Every URL in `consent` (and `token_url`) is https and its host is in `hosts:` (`oauth_consent_host`). `hosts:` is
  therefore required for a consent connector.
- `client_id`, `client_secret`, `access_token` and `refresh_token` are declared, `required: false`, and the three
  credentials `secret: true` (`oauth_consent_fields`): with a shared app (§3) the owner sets none of them, so a
  required one would hold the connector in `needs_auth` for no reason.
- `auth.consent` is allowed only with `auth.type: oauth2` and the refresh token grant (0084's `grant`, when merged,
  must be absent or `refresh_token`).

### 2. State: when a consent connector needs auth
- A consent connector needs auth while neither `access_token` nor `refresh_token` is set (or a required field of its
  own is unset, as before). The catalogue entry (0036) gains `consent`:
  `{app: "owner" | "site" | "host" | null, connected: bool}`. `app` is the source a start would use now (§3), null when
  none is available: the Console then asks for the owner's client ID instead of showing "Sambungkan".
- The kernel stores tokens it obtains under the `db` driver only (0017 §2). Under `env`, `file` and `vault` the start
  answers `409 secrets_read_only_driver`: a refresh token kept in memory dies with the instance.
- A host connector (`provided_by: host`, 0063 §2) never takes consent: its tokens come from the host
  (`409 secret_host_provided`).

### 3. Where the OAuth app comes from: the registry
Three sources. The kernel picks the first one available, in this order, at start:

| # | Source | Configured by | Applies to |
| --- | --- | --- | --- |
| 1 | `owner` | the connector's `client_id` (and `client_secret`) set for the org (0017 §3) | any consent connector |
| 2 | `site` | `RANGKA_OAUTH_APP_<APP>_CLIENT_ID` / `_CLIENT_SECRET` (whoever runs the kernel), else `system.rk` `oauth_apps.<app>` | catalogue connectors that name `consent.app` |
| 3 | `host` | `RANGKA_OAUTH_HOST`, `RANGKA_OAUTH_HOST_TOKEN`, `RANGKA_OAUTH_HOST_APPS` (whoever runs the kernel) | catalogue connectors that name `consent.app` |

- **Why owner first.** An owner who registered their own app (their brand on the consent screen, their own quota, a
  compliance rule) chose it explicitly by setting `client_id`; a shared app is the default for everyone else.
- **Company connectors** (`x_`, 0033) use the owner's app only and may not name `consent.app`
  (`oauth_consent_app`): an installation's or host's app must not issue tokens to a connector a company or Zafdoz
  wrote, with hosts of its choosing.

**3.1 Owner.** Today's fields. The redirect URI the owner registers at the vendor is shown by
`GET …/oauth` (`redirect_uri`, §4).

**3.2 Site.** One app per vendor for the whole installation, named by `consent.app` (`google`, `microsoft`,
`zoho`):
```yaml
# system.rk
oauth_apps:
  google:
    client_id: 1234-abc.apps.googleusercontent.com
    client_secret: "${GOOGLE_OAUTH_CLIENT_SECRET}"     # a ${VAR} reference, never a literal (secret_literal)
    connectors: [gmail, google_sheets, google_drive]   # optional: only these connectors may use it
```
- `client_secret` is a `${VAR}` read with the site's secrets driver (0017 §2, the same reading as `notify.email`); a
  literal is `secret_literal` in the validators and reads as unset in the kernel; a platform variable is
  `platform_env`. A public client (PKCE only) leaves `client_secret` out.
- `connectors:` limits the `system.rk` app to those connectors; the environment app has no such list (it serves every
  catalogue connector that names it).
- Whoever runs the kernel may set the app in the environment instead: `RANGKA_OAUTH_APP_<APP>_CLIENT_ID` and
  `RANGKA_OAUTH_APP_<APP>_CLIENT_SECRET` (`<APP>` upper case). It wins over `system.rk`, as `RANGKA_SECRETS_DRIVER`
  does (0017 §2): a company that controls `system.rk` cannot replace the operator's app. These are platform
  variables, so no `${VAR}` in a company file can read them.
- A hosted multi-tenant kernel must not use a site app for an app it shares across companies (0063 §2): it uses the
  host source.

**3.3 Host (0063).** The host's client secret never reaches the kernel. The kernel keeps the state and the PKCE
verifier; the host keeps the client secret and talks to the vendor's token endpoint.
- Configuration (environment, set by the host; a company's files never set it):
  `RANGKA_OAUTH_HOST` (https base URL of the host's OAuth service), `RANGKA_OAUTH_HOST_TOKEN` (bearer token of this
  tenant at the host), `RANGKA_OAUTH_HOST_APPS` (comma-separated app names the host serves, e.g. `google,microsoft`).
- The handoff, all kernel → host calls with `Authorization: Bearer <RANGKA_OAUTH_HOST_TOKEN>`, JSON in and out:
  1. **Start.** `POST {host}/v1/connector-oauth/authorize`
     `{app, org, connector, scopes, params, authorize_url, code_challenge, code_challenge_method: "S256", state,
     return_uri}` → `{authorize_url}`. `return_uri` is the kernel's callback (§4). The host builds the vendor URL with
     its own `client_id`, its own `redirect_uri` and its own state, and keeps a session that maps its state to
     (tenant, org, connector, app, the kernel's `state`, `code_challenge`, `return_uri`). The kernel refuses an answer
     whose URL is not https or whose host is not the connector's `authorize_url` host.
  2. **Vendor → host.** The vendor redirects to the host's callback. The host checks its own state and sends the
     browser to `return_uri?state=<kernel state>&handoff=<one-time code>` (or `&error=<code>`). The vendor's code
     stays at the host.
  3. **Exchange.** The kernel's callback checks its state (§4), then
     `POST {host}/v1/connector-oauth/exchange {handoff, state, code_verifier, org, connector}` → the vendor's token answer
     (`access_token`, `refresh_token`, `expires_in`, `scope`). The host redeems the vendor code with its client secret
     and the verifier. A handoff is single use, lives 5 minutes, and is valid only for the tenant token and the state
     it was issued for, so a handoff copied to another kernel or replayed is refused.
  4. **Refresh.** `POST {host}/v1/connector-oauth/refresh {app, org, connector, refresh_token}` → the token answer.
     The kernel refreshes through the host whenever the connection's source is `host` (§5).
  5. **Revoke.** `POST {host}/v1/connector-oauth/revoke {app, org, connector, token, token_type_hint}` → `204`.
- The host answers `401` to an unknown tenant token, `404 app_unknown` for an app it does not serve, `400` with
  `{error: <code>}` when the vendor refused. The kernel maps a `4xx` to a failed consent or refresh and a `5xx` or a
  network failure to `oauth_unavailable` (consent) or a retried refresh: the tokens are kept, no `connector.needs_auth`
  is audited, the call is retried like a `5xx` and a poll waits for its next slot.
- The tokens are the tenant's own (they act for the business's account only), so they may live in the tenant kernel.
  The host keeps a record per (tenant, org, connector) to answer revocation and the vendor's audits.
- Residual risk, accepted as for any shared app: a tenant can send its authorize URL to someone else, who then
  grants that tenant access to their own account. The consent screen names the account and the state binds the
  result to the person who pressed "Sambungkan" (§4).

### 4. The flow
**Redirect URI.** `auth.issuer` + `/api/v1/connectors/oauth/callback`, one fixed path for every connector and app,
so an owner or operator registers it once per vendor app. `auth.issuer` must be https; otherwise every start
answers `409 issuer_not_https` (a vendor may accept `http://localhost`, but the session cookie and the code would
travel in clear on anything else).

**Start.** `POST /api/v1/connectors/{connector}/oauth/start` `{return_to?}` → `200 {authorize_url, expires_at}`.
- Who: a signed-in person (session) who may set the connector's keys (the org's owner or a `connector_auth` role,
  0017 §3). API tokens, the assistant and OIDC helpers get `403`: consent is a person in a browser.
- The kernel picks the app (§3), makes `state` (32 random bytes) and the PKCE verifier, and stores in
  `rk_oauth_states`: the SHA-256 of the state (never the state), org, connector, the person, the app's source and
  name, a fingerprint of the app's client (SHA-256 of source, name and client id), a fingerprint of the connector's
  non-secret auth fields (the account the consent is for), the verifier, the scopes, `return_to`, and an expiry of
  10 minutes. Expired rows of every org are swept on every start and callback and every minute by the kernel's
  chores; `rk_oauth_states` is never written to a backup archive (org or whole).
- `return_to` is a same-site path that passes the 0042 rule (`auth.SafePath`) and starts with `/console/` or `/app/`;
  anything else becomes `/console/#/connectors`. It is the only place the callback sends the browser (no open
  redirect).
- Rate limit: 10 starts per person and org, refilled one per 30 seconds (`429 rate_limited`, `Retry-After`).
- Refusals: `409 consent_unsupported` (no `auth.consent`), `409 oauth_app_missing` (no source available),
  `409 issuer_not_https`, `409 secrets_read_only_driver`, `409 secrets_key_missing`, `409 secret_host_provided`,
  `409 consent_field_missing`, `409 pkce_required`, `502 oauth_unavailable` (the host's start failed).

**Callback.** `GET /api/v1/connectors/oauth/callback?state=…&code=…` (or `&error=…`, `&iss=…`, `&handoff=…`). It always
answers `302` to the stored `return_to` (or `/console/#/connectors` when the state is unknown) with
`oauth=connected` or `oauth=error&code=<code>` and `connector=<name>` added to its query, `Cache-Control: no-store`
and `Referrer-Policy: no-referrer`. No token, code, state or vendor text is ever put in the redirect.
1. Rate limit: 30 callbacks per client address, refilled one per 6 seconds (`code=rate_limited`).
2. The caller must be signed in with a session (`code=signed_out`; the state is kept, so signing in and pressing the
   link again within 10 minutes still works), and must still be allowed to manage the connector's keys with the roles
   they hold now (owner or `connector_auth`, `code=forbidden`; the state is kept too).
3. The state row is deleted by the statement that reads it, and only when it matches the state's hash, the signed-in
   person and the current org. Another person's callback neither consumes it nor connects anything
   (`code=invalid_state`); a used, unknown or expired state is `invalid_state` too.
4. `error` from the vendor: `code=consent_denied` for `access_denied`, else `code=provider_error`. The vendor's
   `error_description` is never shown or logged; its `error` only when it looks like an OAuth code.
5. `iss` checked against `consent.issuer` (§1, `issuer_mismatch`).
6. The app is resolved again and its fingerprint must equal the stored one (`app_changed`): a code is never redeemed
   with another client. The connector's non-secret auth fields must still match the stored fingerprint
   (`account_changed`).
7. Exchange: `POST token_url` with `grant_type=authorization_code`, `code`, `redirect_uri`, `code_verifier`, and the
   client as the refresh sends it (`client_id`, `client_secret` in the form; 0084's `client_auth` once merged). The
   token URL host must be in `hosts:` (`secret_host_refused`, nothing sent), the request follows redirects only to
   the same host, and it dials through the platform's egress policy (0017 §5). A host app exchanges through the host
   (§3.3). `4xx` or an answer without `access_token` is `code=exchange_failed`; a network error, `429` or `5xx` is
   `code=oauth_unavailable`.
8. Store in one transaction under one advisory lock per (org, connector) (the refresh's lock), so either everything
   or nothing is written: `access_token`, `refresh_token` (deleted
   when the answer has none: it belonged to an earlier grant), `expires_at` (deleted when the answer has none) as
   secrets of the org with `set_by` the person (0017 §2: encrypted, versioned, scrubbed); then the connection row
   (`rk_oauth_connections`: org, connector, app source and name, client fingerprint, account label, scopes granted,
   who, when). The secrets' cache is cleared.
9. `userinfo` when declared (§1).
10. Audit `connector.oauth_connected` `{app_source, app, scopes, account}`. A refused callback whose state was valid
    audits `connector.oauth_failed` `{code}`. Neither carries a token, code, verifier, state or client secret.

**Status.** `GET /api/v1/connectors/{connector}/oauth` → `{supported, app: {source, name} | null, connected,
account, scopes, connected_at, connected_by, redirect_uri, revocable, driver_writable}`. Same guard as
`GET …/auth`. No value is a credential.

**Disconnect.** `DELETE /api/v1/connectors/{connector}/oauth` → `200 {revoked: bool}`. Same guard as start (a person,
owner or `connector_auth`). Revokes at `revoke_url` (or the host, §3.3) when declared, best effort (a vendor
outage still disconnects); then deletes `access_token`, `refresh_token`, `expires_at` and the connection row, and
audits `connector.oauth_disconnected` `{revoked}`.

**Pasted tokens win.** A `PUT` or `DELETE` of `client_id`, `client_secret`, `access_token` or `refresh_token`
through 0017 §3 deletes the connection row: from then on the tokens are the owner's own and the refresh uses the
owner's fields, as today.

### 5. Refresh
- The refresh of 0017 §8 reads the connection row. Without one, it uses the connector's fields, as today.
- With one, it resolves the pinned source: `owner` (the fields), `site` (the app, §3.2) or `host` (§3.3, the refresh
  goes through the host). The app's fingerprint must equal the row's: a token is refreshed only with the client
  that issued it. When the app is gone or changed, the refresh fails like a refused refresh (the access token is
  dropped, `connector.needs_auth`, the owner presses "Sambungkan" again).
- Refresh token rotation: a new `refresh_token` in the answer replaces the stored one (a new version, 0017 §8),
  under the same lock, so two instances never use the old one twice.

### 6. Logs, URLs and errors
- The request log prints the callback without its query string (it carries the code and the state), as it does for
  0042's callback. A reverse proxy in front of the kernel logs it with the query unless its operator drops it; the
  code is single use and bound to the PKCE verifier.
- Nothing the vendor or the host sends is echoed to the browser or the log, except an OAuth error code that matches
  `^[a-z_]{1,64}$`.
- Tokens never appear in a URL: the authorize URL carries the state and the PKCE challenge, the redirect carries the
  result code only.

### 7. Validator (Go and `tools/rangka_validate.py`, identical reports)
| Code | Level | When |
| --- | --- | --- |
| `oauth_consent_invalid` | error | `auth.consent` with an `auth.type` other than `oauth2` or a `grant` other than `refresh_token`; `authorize_url` with a query string or fragment |
| `oauth_consent_host` | error | `authorize_url`, `userinfo.url`, `revoke_url` or `token_url` whose host is not in `hosts:`, or a consent connector without `hosts:` |
| `oauth_consent_scopes` | error | a scope that is empty, has whitespace or the separator, or appears twice |
| `oauth_consent_params` | error | `params` sets a parameter the kernel owns, or has a value with a placeholder |
| `oauth_consent_placeholder` | error | a placeholder in `authorize_url`'s host, or one that is not `{auth.<field>}` of a declared non-secret auth field |
| `oauth_consent_fields` | error | `client_id`, `client_secret`, `access_token` or `refresh_token` not declared, not `required: false`, or (the three credentials) not `secret: true` |
| `oauth_consent_app` | error | a company connector (`x_`) names `consent.app` |
| `oauth_consent_no_pkce` | warning | `pkce: false` |
| `secret_literal` | error | (0017) `system.rk` `oauth_apps.<app>.client_secret` that is not a `${VAR}` reference |
| `platform_env` | error | (0017) `oauth_apps.<app>.client_secret` names a platform variable |

## Merge order with 0082 and 0084
- **This contract merges after 0082 and 0084.** Both are in review on their own branches; this branch is based on
  `main` without them. On the rebase:
  - **0084 `client_auth`.** The code exchange (§4 step 7) and the revoke send the client the way the refresh does:
    0084's `client_auth: basic | post | none`. 0084 adds `grant`; `oauth_consent_invalid` then refuses `consent` with
    a grant other than `refresh_token`. 0084's `token_response` paths apply to the exchange answer too.
  - **0082 account binding.** The fingerprint of §4 (non-secret auth fields at start, compared at the callback)
    becomes 0082's account snapshot: the start refuses `409 account_host_first` while an account field is unset; the
    stored tokens go through `SetBound` with the snapshot the start took, and a callback whose account changed meanwhile
    is `account_changed` (0082's `account_host_changed`). A templated `token_url` (0082, 0084) is rendered with that
    same snapshot for the exchange.
  - **0084 token binding.** 0084 §3's in-memory token fingerprint includes the client fields; a site or host app's
    client id joins it through the connection row's client fingerprint (§5), so a changed app drops the token as a
    changed client field does.
- 0063 is merged: the host source uses its environment pattern (`RANGKA_HOST_CONNECTORS`) and never its
  `secrets:host` write path, which stays for `provided_by: host` connectors.

## Out of scope
- Incremental consent (adding scopes to an existing grant), consent per person (each employee connecting their
  own mailbox: the connector is per org), the device code flow, a vendor without refresh tokens that rotates
  long-lived tokens by other means, OpenID Connect id_token verification of the connected account.
- The host's own service (rangka-cloud): its endpoints are fixed here, its implementation is private.

## Consequences
- A consent connector declares `auth.consent`, `hosts:` covering the authorize, token, userinfo and revoke hosts,
  and its four OAuth fields as optional. Its README drops the "paste your tokens" steps for the Console button.
- An owner on a self-hosted kernel without an installation app still registers an app, but pastes only the
  client ID and secret: the consent runs from the Console.

## Build order
1. Contract (this file).
2. Schema 0.5 (`auth.consent`, `system.rk` `oauth_apps`) and both validators with identical reports
   (`make compare-python`, fixtures for every code).
3. Kernel: the registry (owner, site, host), `rk_oauth_states` and `rk_oauth_connections`, start, callback, status,
   disconnect, refresh through the pinned app, rate limits, log redaction; httptest OAuth provider and host tests.
4. Console: "Sambungkan" and "Putuskan" in the connector drawer.
5. rangka-connectors adds `auth.consent` to its consent connectors after the release that carries this.
6. rangka-cloud serves §3.3.

## Gate
- An httptest provider: a consent run stores encrypted tokens and the connection; a bad, replayed, expired or
  other person's state connects nothing; a PKCE mismatch, a provider error and a token endpoint failure each end in
  their code with nothing stored; no token, code or verifier appears in the redirect, the request log, the audit
  trail or a database dump outside `rk_secrets`.
- A host app run: the kernel never holds a client secret; the exchange, refresh and revoke go through the host.
- `make compare-python` is identical with fixtures for every new code.
