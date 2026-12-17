# 0161 A secret in the URL path, for a vendor that takes its key nowhere else

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `connector.json`, both
validators, connector runtime) · Affects: rangka-connectors (`telegram` gets its send actions) · Builds on: 0017 §5
(where a secret may be sent, `secret_host_refused`), 0017 §6 (scrubbing), 0033 §3 (the owner's test), 0082 (account
hosts), 0087 (follow-ups list: "a secret ... in the URL path (Telegram)"), 0155 (request profiler) · Issue: none (a
follow-up found while building the P2 roadmap, rangka-connectors `telegram`)

## Context

- The Telegram Bot API takes the bot token in the URL path and nowhere else:
  `https://api.telegram.org/bot<token>/sendMessage`. No header, no query parameter.
- 0017 §5 refuses `{auth.<secret field>}` in a request URL (`secret_misplaced`); `allow_secret_in: [query]` covers only
  the query string. So rangka-connectors' `telegram` can only receive updates: its `sendMessage`, `sendPhoto` and
  `sendDocument` wait under `experimental.actions`, and a flow cannot answer a customer on Telegram.
- Faking it with a non-secret field would store the token in clear, show it on the connector screen and leave it out
  of the scrubber. The kernel needs an explicit, narrow way to put one secret in a path, and to keep it out of every
  URL it records.

## Decision

### 1. `secret_in_path` on an action

```yaml
hosts: [api.telegram.org]
auth:
  type: token
  fields:
    - {name: bot_token, label: {id: Bot token}, secret: true}
actions:
  - name: send_message
    secret_in_path: auth.bot_token          # the one secret this action may send in its path
    request:
      method: POST
      url: https://api.telegram.org/bot{auth.bot_token}/sendMessage
      body: {chat_id: '{input.chat_id}', text: '{input.text}'}
```

1. `secret_in_path` names exactly one auth field, written `auth.<field>`, and that field must be `secret: true`.
2. The action's `request.url` starts with `https://`, and its authority (host, port, user info) is literal text: no
   `{...}` placeholder and no `$`. The secret never shapes the host. Account hosts (0082) and `{env.*}` hosts can't be
   combined with it.
3. The connector declares `hosts:` and the URL's host is in it (the existing `secret_host_undeclared` check).
4. `{auth.<field>}` appears **exactly once** in the URL path (after the authority, before `?`).
5. Everything else in 0017 §5 still holds for that action: the same field in the query string still needs
   `allow_secret_in: [query]`, in the body it is `secret_misplaced`, and any **other** secret in the path is
   `secret_misplaced`. The field may also appear in a header.
6. Only the action that says so gets the exception. Every other action of the connector keeps the 0017 rule.

### 2. Validator

| Code | Level | When |
| --- | --- | --- |
| `secret_in_path_invalid` | error | `secret_in_path` is not `auth.<field>` naming a secret auth field (at `actions/<i>/secret_in_path`); the action has no `request.url`; the URL is not `https://` or its authority is templated; the connector has no `hosts:`; `{auth.<field>}` is not exactly once in the path (at `actions/<i>/request/url`) |

- Twins: `kernel/internal/meta/validate_path_secret.go` and `check_path_secrets` in `tools/rangka_validate.py`, with
  byte-identical reports (`make compare-python`). `check_secret_hosts` / `secretHosts` leave the named field out of
  their "secret in the URL" check, and only that field.
- Schema 0.5 `connector.json` (and its kernel copy): `secret_in_path` is a string on an action. The shape is checked
  by the validators, so a wrong value gets one clear message instead of a schema pattern error.
- Fixtures: `kernel/testdata/broken-connectors/path_secret_ok` (nothing to report), `path_secret_bad` (every case
  above), `path_secret_nohosts`.

### 3. At send time

- `Render` checks again what the validators check about the host: a URL whose authority is templated, or not
  `https://`, is refused with `secret_host_refused` before anything is sent. The request carries a secret, so the
  existing 0017 §5 checks (https, a declared host, redirects only to the same host) apply as for a header secret.
- The value is path-escaped (`url.PathEscape`) like any value placed in a URL path: a token with `/` or `?` can't
  change the path or start a query.
- The value is added to the request's scrubber in its plain and encoded forms (0017 §6), whatever version the secrets
  driver keeps.

### 4. Redaction: the path secret is never recorded

Every URL the kernel records goes through `Rendered.SafeURL()`: the escaped value is replaced by
`[redacted:<field>]` **in the path only** (never in the host, so a short token can't damage `api.telegram.org`), then
every active secret value is scrubbed. Where this applies:

| Where a URL could be recorded | What happens |
| --- | --- |
| Transport errors (`Post "https://…/bot<token>/sendMessage": dial tcp …`) | the `*url.Error`'s URL, the request's or a redirect's, is redacted before the error text exists anywhere else, then scrubbed as before |
| The call's error, the job's `errors` and the dead letter, `connector.error` audit rows | the message is built from the redacted error, then scrubbed (0017 §6) |
| A vendor answer that echoes the URL (an error body quoting the path, an output field) | scrubbed by value, as any echoed secret (0017 §6) |
| The `connector.call` audit row and the job's `result` | hold the host, status, duration and the scrubbed output, never the URL (unchanged) |
| The owner's test result (`POST /connectors/{c}/test`, `rk_connector_checks.last_result`) | the scrubbed output or message |
| `rangka connector test` and its JSON (`Rendered.Masked()`) | shows `/bot[redacted:bot_token]/sendMessage` |
| The request profiler (0155) | records the route pattern and redacted statement text, never parameters: neither the owner's `PUT /connectors/{c}/auth/{field}` nor a test call puts the token in `rk_profile_requests` |

## Decisions made while building

1. **An action-level key that names the field, not an auth field flag or `allow_secret_in: [path]`.** A flag on the
   field would open the path for every action of the connector, and `[path]` would not say which secret. Naming it on
   the action keeps the exception visible in review next to the URL it affects, one secret per action.
2. **`auth.<field>`, the same reference form as `verify.equals` and the URL itself**, checked by the validators rather
   than by a schema pattern (one clear `secret_in_path_invalid` instead of a schema error that differs per library).
3. **No warning when it is used.** `allow_secret_in: [query]` warns because a header would usually work and proxies log
   query strings. Here the vendor allows nothing else, the host is fixed and declared, the kernel redacts the path
   itself, and the opt-in is explicit; a warning on every Telegram action would only teach people to ignore warnings.
4. **Exactly once in the path.** Telegram needs one; a second copy has no use and only widens what must be redacted.
5. **Redact by position as well as by value.** The scrubber already removes values of 4 characters or more; the path
   redaction does not depend on length or on the driver listing the value, and touches only the path.
6. **The fixed-host rule is checked at send time too**, as 0017 §5 does for every secret: a registry is validated
   before it loads, but the renderer never trusts that alone.

## Limits

- One secret per action in the path. A vendor that needs two path secrets, or a secret in the host, is not covered.
- A secret in a request body (Telegram `setWebhook`'s `secret_token`, Kredivo, WatZap, Zenziva) stays refused; it is
  still on 0087's follow-up list. `telegram.set_webhook` stays experimental: the owner registers the webhook once.
  (Lifted by contract 0163 §2, `secret_in_body`, 17 Dec 2026.)

## Consequences

- rangka-connectors: `telegram` declares `send_message`, `send_photo`, `send_document` (and `get_me`, a GET the owner's
  test can run) with `secret_in_path: auth.bot_token`, and fixtures for them; `rangka connector test telegram` passes.
- A connector that does not use the key behaves exactly as before: every existing golden is unchanged except for the
  new fixtures.

## Tests

- `kernel/internal/meta`: the golden `testdata/broken-site.expected.txt` with the three fixtures; the Python twin
  prints the same (golden test, `make compare-python`).
- `kernel/internal/connectors/pathsecret_test.go`: rendering (the token in the path, `SafeURL`, `Masked`, an escaped
  token, a token too short for the scrubber, the query untouched), the send-time refusals (templated host, http, an
  undeclared host, an unset token), transport and redirect errors redacted, and a DB test against a mock Telegram on
  loopback TLS: the vendor gets the token in the path; the output that echoes the URL, a 404 that quotes the path, a
  transport error and every audit row hold no form of it.
- `kernel/internal/server/connector_path_secret_test.go`: a company connector against the mock on loopback TLS through
  the public egress policy: the owner sets the token and tests while the request profiler records, a send runs
  through the queue, a refused token is discarded; the audit, `rk_jobs` (args, errors, result),
  `rk_connector_checks` and `rk_profile_requests` hold no form of either token.
