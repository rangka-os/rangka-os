# 0091: Mail connectors over OAuth2 (SASL XOAUTH2 and OAUTHBEARER)

Status: proposed (28 Nov 2026) · Owner: rangka-os (schema, validators, kernel) · Affects: rangka-connectors (new
Google and Microsoft mailbox connectors, §6), rangka-ai (skill text) · Builds on: 0002, 0017 §6 and §8, 0068 ·
Merges with: 0084 (OAuth2 grants), 0090 (OAuth consent), see "Merge order"

## Context
- A mail connector (0068) logs in to its IMAP, POP3 and SMTP servers with a user name and a password: IMAP `LOGIN`,
  POP3 `USER`/`PASS`, SMTP `AUTH PLAIN` or `LOGIN`.
- Google and Microsoft have turned off password logins for most mailboxes. Gmail and Google Workspace accept an app
  password only with 2-step verification and only where the Workspace admin allows it; Microsoft 365 has removed basic
  authentication from Exchange Online IMAP and POP, and SMTP AUTH with a password is going too. Both want the SASL
  mechanism `XOAUTH2` (Microsoft also documents `OAUTHBEARER`, RFC 7628) carrying an OAuth2 access token:
  - Google: scope `https://mail.google.com/`, token endpoint `https://oauth2.googleapis.com/token`, servers
    `imap.gmail.com:993`, `pop.gmail.com:995`, `smtp.gmail.com:465`.
  - Microsoft: scopes `https://outlook.office.com/IMAP.AccessAsUser.All`, `https://outlook.office.com/POP.AccessAsUser.All`,
    `https://outlook.office.com/SMTP.Send` and `offline_access`, token endpoint
    `https://login.microsoftonline.com/<tenant>/oauth2/v2.0/token`, servers `outlook.office365.com:993`,
    `outlook.office365.com:995`, `smtp.office365.com:587` (STARTTLS). The token's audience is `outlook.office.com`,
    so it cannot be the Graph token of the `outlook` API connector.
- The kernel already keeps and refreshes OAuth2 tokens for HTTP connectors (`auth.type: oauth2`, 0017 §8):
  `access_token`, `refresh_token` and `expires_at` are secrets of the org, refreshed before a call under an advisory
  lock, and a failed refresh drops the access token (`needs_auth`).

## Decision

### 1. `mail.auth`
```yaml
hosts: [imap.gmail.com, smtp.gmail.com, oauth2.googleapis.com]
auth:
  type: oauth2
  token_url: https://oauth2.googleapis.com/token
  fields:
    - {name: username, label: {id: Alamat email}}
    - {name: client_id, label: {id: Client ID}}
    - {name: client_secret, label: {id: Client secret}, secret: true}
    - {name: refresh_token, label: {id: Refresh token}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Kedaluwarsa}, required: false}
mail:
  auth: xoauth2                    # password (default) | xoauth2 | oauthbearer
  receive: {protocol: imap, host: imap.gmail.com}
  send: {host: smtp.gmail.com}
  username: '{auth.username}'
  from: '{auth.username}'
```
- `mail.auth` is a literal, not a template: `password` (the default, 0068 unchanged), `xoauth2` or `oauthbearer`.
- With `xoauth2` or `oauthbearer`:
  - the connector's `auth.type` is `oauth2` and it declares `access_token` as a secret auth field;
  - `mail.username` is set (the mailbox address the token belongs to);
  - `mail.password` is absent: the bearer token is always the connector's `access_token`, the one secret the kernel
    refreshes (0017 §8). A connector cannot point the token at another field.
  Anything else is validator error `mail_oauth_invalid`, and the kernel refuses it as `mail_config` (not retried).
- With `password`, `mail.password` is required (`mail_password_not_secret`, which the schema's `required` reported
  before) and 0068 §1 holds unchanged.
- `access_token` stays a secret field, so `secret_misplaced` still keeps it out of every other value in `mail:`.

### 2. The SASL exchange
The kernel builds the initial response from the rendered `mail.username` and the current access token, and sends it
base64-encoded:

| mechanism | initial response (before base64) |
| --- | --- |
| `XOAUTH2` | `user=<username>\x01auth=Bearer <token>\x01\x01` |
| `OAUTHBEARER` | `n,a=<username>,\x01host=<server host>\x01port=<server port>\x01auth=Bearer <token>\x01\x01` (RFC 7628; `,` and `=` in the user name sent as `=2C` and `=3D`) |

- **IMAP**: `AUTHENTICATE XOAUTH2 <base64>` when the server offers `SASL-IR`, else `AUTHENTICATE XOAUTH2` and the
  response after the server's `+`. The server must offer `AUTH=XOAUTH2` (or `AUTH=OAUTHBEARER`); otherwise the login
  fails `mail_config` without sending the token (not retried, the token is kept: the server, not the token, is wrong).
- **POP3**: `AUTH XOAUTH2`, then the response after the server's `+` (RFC 5034; no initial response on the command
  line, which Microsoft wants and the 255-octet line limit needs). A `-ERR` to the bare `AUTH` command, before
  any token is sent, is `mail_config`, like a mechanism IMAP or SMTP does not offer.
- **SMTP**: `AUTH XOAUTH2 <base64>`. The `EHLO` answer must list the mechanism in `AUTH`; otherwise `mail_config`
  without sending the token.
- A refusal comes as a continuation carrying a base64 JSON status (Google:
  `{"status":"400","schemes":"Bearer","scope":"https://mail.google.com/"}`) followed by a final refusal. The kernel
  answers the continuation with an empty response (`XOAUTH2`) or `\x01` (`OAUTHBEARER`, RFC 7628 §3.2.3) and reads the
  refusal: IMAP `NO`, POP3 `-ERR`, SMTP `535` (any `5xx`). That is `mail_auth`. An SMTP `4xx` stays a temporary reply
  and is retried (0068 §3). The continuation's JSON is neither kept nor shown.
- Everything after the login (EXAMINE, UIDL, MAIL FROM, ...) is 0068 unchanged.

### 3. Tokens: refresh before, refresh once on refusal
- Before connecting, the kernel refreshes the access token when it is missing or expires within a minute: the same
  `refreshIfDue` of 0017 §8 that runs before an HTTP call and a poll, with the same lock and failure handling (a failed
  refresh drops the access token, audits `connector.needs_auth` `oauth2_refresh_failed`, and the call fails
  `connector_needs_auth`).
- An access token that is still unset after that is `connector_needs_auth`, nothing sent.
- **Once on refusal.** When the server refuses the login (`mail_auth`), the kernel refreshes the token now, unless
  another worker already replaced the refused one (checked under the lock, as 0084 §4 does for a `401`), and runs the
  whole fetch or send again with the new token, once. A refusal of the second login is `connector_needs_auth` (not
  retried): the access token is dropped and `connector.needs_auth` is audited with code `mail_oauth_refused`, so the
  owner connects again (a token without the mail scope, a mailbox with IMAP, POP or SMTP AUTH turned off, a revoked
  grant). A failed refresh at that point is handled as in the first bullet.
- A send is not delivered twice by the retry: the first login was refused, so nothing was sent.

### 4. Secrets and TLS
- The token travels only inside the SASL response, and only after TLS: implicit TLS or STARTTLS that the server must
  offer (0068 §1). There is no plain-text mode and no fallback to an unencrypted login; the SMTP mechanism refuses an
  unencrypted connection itself as a second guard.
- The token, the SASL string and its base64 form never reach a log, an error, an audit row, a job or the dead-letter
  queue: `access_token` is a secret field, so the scrubber (0017 §6) replaces its plain, base64 and URL forms, and the
  kernel adds the base64 SASL responses of the call to that call's scrubber. The `mail` package never logs; its errors
  carry the server's final reply, which is scrubbed before it is written.
- The token goes only to the connector's receive and send servers, held to `hosts:` when declared (0068 §4), and the
  refresh only to `auth.token_url` (0017 §5).
- Egress (0017 §5, 0068 §4) applies unchanged.

### 5. Errors
0068 §5 plus: `mail_config` for a `mail.auth` the kernel cannot use (§1) or a server that does not offer the
mechanism (§2), and `connector_needs_auth` for an unset
access token or user name, a failed refresh, and a second refusal (§3). Audit codes: `oauth2_refresh_failed` (0017),
`mail_oauth_refused` (new).

### 6. Catalogue (rangka-connectors, after the release that carries this)
- A Google mailbox connector (IMAP, SMTP; POP3 when the owner turns it on in Gmail) and a Microsoft 365 mailbox
  connector (IMAP, POP3, SMTP), each `auth.type: oauth2` with `mail.auth: xoauth2`. They are separate from the `gmail`
  and `outlook` API connectors: Google's mail scope is a restricted scope of its own, and Microsoft's mail token has
  another audience than Graph.
- The `email` connector stays `mail.auth: password` for every other host and for Google or Microsoft mailboxes that
  still allow an app password.

### 7. Validator (Go and `tools/rangka_validate.py`, same codes and messages)
| Code | Level | When |
| --- | --- | --- |
| `mail_oauth_invalid` | error | `mail.auth` `xoauth2` or `oauthbearer` with an `auth.type` other than `oauth2`, without `access_token` declared secret, without `mail.username`, or with `mail.password` |
| `mail_password_not_secret` | error | (0068) also: `mail.auth` `password` (or absent) without `mail.password` |

Schema 0.5: `mail.auth` (enum), and `mail.password` no longer required by the schema (the validator checks it).

## Merge order with 0084 and 0090
- This branch is based on `main`, without 0082, 0084 or 0090. It needs none of them: it uses `main`'s `refreshIfDue`
  and adds `refreshNow` (refresh under the same lock unless the refused token was already replaced).
- **0084** brings grants, single flight and the refresh once on `401`. Whichever of 0084 and this contract merges
  second folds `refreshNow` into 0084's forced refresh (one function for a `401` and a mail refusal, with 0084's
  failure split: an unreachable token endpoint is `oauth2_token_unavailable` and retried, not `needs_auth`). With
  0084, a mail connector may use any grant: Microsoft's app-only IMAP, POP and SMTP access is
  `grant: client_credentials` with scope `https://outlook.office365.com/.default`.
- **0090** merges after 0082 and 0084. It writes `access_token`, `refresh_token` and `expires_at` where this contract
  reads them, so a mailbox connector with `auth.consent` (Google `scopes: [https://mail.google.com/]`,
  `params: {access_type: offline, prompt: consent}`; Microsoft the three `outlook.office.com` scopes and
  `offline_access`) is connected with "Sambungkan" and nothing here changes. 0090's `oauth_consent_fields` makes
  `client_id`, `client_secret` and `refresh_token` `required: false`; §1 needs only `access_token`. The refresh through
  a pinned app (0090 §5) is what `refreshIfDue` and `refreshNow` call.

## Build order
1. Contract (this file).
2. `kernel/internal/mail`: XOAUTH2 and OAUTHBEARER for IMAP, POP3 and SMTP; the in-process test servers accept them.
3. The connector runtime: `mail.auth`, the token, refresh once on refusal, `mail_oauth_refused`.
4. Schema 0.5 and both validators (`make compare-python`), skill and reference text.
5. rangka-connectors adds the Google and Microsoft mailbox connectors (§6).

## Gate
- Against in-process IMAP, POP3 and SMTP servers: the exact base64 initial response arrives; a refused token is
  refreshed once and the second login succeeds; a second refusal ends `connector_needs_auth` with the access token
  dropped and `mail_oauth_refused` audited; the token and the SASL string appear nowhere in the audit trail, the jobs
  or the logs.
- A STARTTLS server that does not offer STARTTLS gets no token.

## Open questions
- A token the server keeps refusing is refreshed again on every poll (each poll audits `mail_oauth_refused`): a
  back-off for a connector whose last refusal had a fresh token.
- Per-person mailboxes (each employee's own inbox) need consent per person (0090 out of scope).
