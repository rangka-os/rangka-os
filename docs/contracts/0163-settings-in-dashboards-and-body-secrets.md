# 0163 Settings in dashboard and screen expressions; a secret in the request body

Status: implemented in rangka-os (17 Dec 2026) · Owner of the change: rangka-os (both validators, schema 0.5
`dashboard.json`, `screen.json` and `connector.json`, the engine's dashboard and screen environments, the connector
runtime) · Affects: rangka-connectors (`telegram` gets `set_webhook`), rangka-apps (none required) · Builds on: 0112 §6
(`settings.<model>` in CEL), 0027 and 0030 (dashboards and work screens), 0017 §5 and §6 (where a secret may be sent,
scrubbing), 0083 (request bodies), 0087 (follow-ups list: "a secret in a JSON request body"), 0089 (`rangka connector
test`), 0161 (`secret_in_path`) · Issue: none (two leftovers of contract 0161 and of the 0112 §6 flow fix)

## Context

- **Settings.** Contract 0112 §6 makes `settings.<model>.<field>` a global of every expression and lists dashboards
  among them. The flow runtime lacked it until 16 Dec 2026 (fixed under 0112 §6). Dashboards and work screens had the
  same gap: a widget's `if:` and a screen's `if:` and `set:` are evaluated with only `user`, `org`, `tax` (and a
  screen's `stop` and `doc`), so `if: settings.pengaturan_toko.batas_nilai > 0` failed with "undeclared reference to
  'settings'". A failing `if:` hides, so the widget and the screen were always hidden, silently. The validators did
  not check those expressions at all, so a misspelt `settings.<model>` passed too.
- **A secret in the body.** 0017 §5 refuses `{auth.<secret field>}` in a request body (`secret_misplaced`). 0161 opened
  the URL path for Telegram's bot token and left the body on 0087's follow-up list. Telegram's `setWebhook` takes the
  webhook secret only as `secret_token` in its body, so rangka-connectors' `telegram` kept `set_webhook` under
  `experimental:` and the owner registered the webhook by hand with curl, pasting the bot token into a shell.
- Is the body refusal a rule to keep? 0017 §5 lists it with the URL and the query as places a secret must not go
  *unless* opted in, and its open questions ask "whether `allow_secret_in` should also cover `body`". The rendered body
  is never stored (0017 §6); errors and outputs are scrubbed by value. What the refusal really guards is a secret
  dropped into a body by accident, and a secret written into a field that the vendor relays to other people (a
  message `text`, an e-mail body). An explicit, narrow opt-in that keeps both out is consistent with 0017; a blanket
  `[body]` would not be.

## Decision

### 1. `settings.<model>` in a dashboard widget's `if:` and a work screen's `if:` and `set:`

```yaml
# dashboards/ringkas_gudang.rk
widgets:
  - {name: di_atas_batas, type: number, model: barang, filter: "nilai_stok > settings.pengaturan_toko.batas_nilai",
     if: "settings.pengaturan_toko.batas_nilai > 0"}
# screens/catat_barang.rk
if: "settings.pengaturan_toko.nama_toko != ''"
entry:
  model: barang
  set: {diskon: settings.pengaturan_toko.diskon_standar}
```

1. `settings.<model>` is the **viewer's** organisation's record of that single model, its defaults while it is not
   saved, read when the expression uses it (0112 §6). A widget's `if:` reads it with the dashboard's links cache; a
   screen's environment builds it once per evaluation.
2. It is read as rules and computes read it, not through the viewer's grants: the expressions are the app's, not the
   caller's (a list filter, which is the caller's, still reads a record the caller cannot see as missing).
3. Saving a settings record is a write of that model, so it drops the organisation's cached dashboards like any other
   write (the dashboard cache key carries the organisation).
4. **Validators** (twins: `settingsRefs` and `check_settings_refs`): a widget's `if:` (at `widgets/<i>/if`, also on a
   `source:` widget) and a screen's `if:` (at `if`) report `unknown_settings` when `settings.<model>` is not a single
   model of the app or its dependencies, `unknown_field` for a field it does not have, and `no_value_field` for a heading
   or a password, exactly as in a rule. A screen's `set:` values stay checked for parentheses only, as before.
5. Schema 0.5 `dashboard.json` (widget `if`) and `screen.json` (`if`, `set`) describe the global; both copies identical.
6. The web app does not evaluate these: dashboards come computed from `GET /dashboards/{name}` and the work list from
   the kernel. Its offline engine (`engine.js`) is unchanged.

### 2. `secret_in_body` on an action

```yaml
hosts: [api.telegram.org]
auth:
  type: token
  fields:
    - {name: webhook_secret, label: {id: Secret token webhook}, secret: true}
    - {name: bot_token, label: {id: Bot token}, secret: true}
actions:
  - name: set_webhook
    secret_in_path: auth.bot_token            # contract 0161
    secret_in_body: [auth.webhook_secret]     # the secrets this action sends in its body
    request:
      method: POST
      url: https://api.telegram.org/bot{auth.bot_token}/setWebhook
      body: {url: '{input.url}', secret_token: '{auth.webhook_secret}'}
```

1. `secret_in_body` is a non-empty list of `auth.<field>`, each naming a `secret: true` auth field, no field twice.
2. The action has a `request.url` and a `request.body` **map** with `encoding` `json` (the default) or `form`: no raw
   text, XML, multipart or file body, where a secret would sit inside text.
3. Each named `{auth.<field>}` is the **whole value of one key** of the body, at any depth, exactly once. Never inside
   other text (`text: 'my key {auth.key}'`), so a secret cannot be relayed in a message or concatenated with input.
4. The connector declares `hosts:`. The request carries a secret, so 0017 §5 applies as for a header: https only
   (`secret_plain_http`), a host in `hosts:` (`secret_host_undeclared`), and at send time the same checks again
   (`secret_host_refused`) and redirects to the same host only. Account hosts (0082) work as for any secret.
5. A secret the action does not name is still `secret_misplaced` in the body; a named one in the URL or the query is
   judged by the URL rules (0017 §5, 0161) as before. Only the action that says so gets the exception.

### 3. Validator

| Code | Level | When |
| --- | --- | --- |
| `secret_in_body_invalid` | error | `secret_in_body` is not a non-empty list (at `actions/<i>/secret_in_body`); an entry is not `auth.<field>` of a secret auth field, or repeats one (at `actions/<i>/secret_in_body/<j>`); no `request.url`, or the body is not a map; the encoding is not `json` or `form` (at `actions/<i>/request/encoding`); no `hosts:`; a named placeholder is not exactly once as a whole value (at `actions/<i>/request/body`) |

- Twins: `kernel/internal/meta/validate_body_secret.go` and `check_body_secrets` in `tools/rangka_validate.py`, with
  byte-identical reports (`make compare-python`). `secretHosts` / `check_secret_hosts` leave the named fields out of
  their "secret in the body" check, and only those.
- Schema 0.5 `connector.json` (and its kernel copy): `secret_in_body` is an array of strings on an action; the shape is
  checked by the validators.
- Fixtures: `kernel/testdata/broken-connectors/body_secret_ok` (nothing to report: Telegram's shape, and a form body
  with two keys), `body_secret_bad` (every case above, and the 0017 §5 codes still raised), `body_secret_nohosts`.

### 4. At send time

- `Render` checks the template again before anything is sent: a body that is not a json or form map, a named
  placeholder that is not once as a whole value, or another secret field in the body is refused with `request_body`
  (not retried). The renderer does not trust the registry's validation alone (0017 §5, 0161 decision 6).
- Each named value is added to the request's scrubber in all its forms (0017 §6), whatever version the secrets driver
  keeps, so a vendor's answer or error that echoes the body is scrubbed in the output, the job's `errors`, the dead
  letter and `connector.error` / `connector.call` audit rows.
- The rendered body is never stored (0017 §6, unchanged). `rangka connector test` (`Rendered.Masked()`) replaces a named
  value wherever it is the whole value of a key, in the rendered map and in the encoded JSON or form bytes, **whatever
  its length**, and scrubs the rest as before.

## Decisions made while building

1. **Settings are read as the app's, not through the viewer's grants** (§1.2). A widget's or screen's `if:` and a
   screen's `set:` are written by the app author like a rule or a `default:` (which already prefill forms from
   settings, 0112 §6); only the caller's own expressions (list filters) are bound by the caller's grants.
2. **A screen's `set:` reads settings too.** It shares the screen's environment; refusing it there would be a second
   rule for no gain. Its values stay unchecked beyond parentheses, as every `set:` value is today.
3. **A list of fields, not one** (unlike 0161's one path secret). Body credentials come in pairs (Zenziva's `userkey`
   and `passkey`, WatZap's `api_key` and `number_key`); each is still named, and each must appear once.
4. **Whole values only, json and form only.** The two ways a body secret leaks without anyone noticing are text that
   is relayed (a message, an e-mail) and a raw template concatenating it with input. Whole values of a map rule out
   both and make the position known, so `rangka connector test` masks a value of any length.
5. **No fixed-host rule** (0161 needs one because the secret sits in the URL). In a body the secret cannot shape the
   host, so the 0017 §5 host rules for any secret apply, and account hosts (Kredivo, Zenziva) can use it.
6. **No warning when used**, for 0161's reason: the vendor accepts nothing else, the opt-in is explicit and reviewed
   next to the body, and a warning on every such action would teach people to ignore warnings.
7. **`hosts:` required**, as for `secret_in_path`: the opt-in is only accepted where the host list makes the
   destination reviewable.
8. **No new runtime refusal for actions without `secret_in_body`.** Their body secrets stay a validator error, as
   they always were (0017 §5); adding a send-time refusal there is outside this contract's opt-in and would change
   the runtime of connectors that do not use the key.

## Limits

- A secret under 4 characters is masked in `rangka connector test` but not scrubbed from a vendor's echo (the
  scrubber's floor, 0017 §6); the Telegram README asks for a long secret.
- A secret inside text, in an XML, raw or multipart body, or in a GraphQL variable stays refused.
- Keyed hashes in a body (Duitku, TriPay: a signature over body values and a secret) are a different follow-up (0087).

## Consequences

- rangka-connectors: `telegram` 0.3.0 moves `set_webhook` from `experimental:` to `actions:` with
  `secret_in_path: auth.bot_token` and `secret_in_body: [auth.webhook_secret]`, a fixture, and its README; the owner
  no longer pastes the bot token into curl. Kredivo, WatZap and Zenziva can now move their body-secret actions out of
  `experimental:` (not done here).
- rangka-apps: no workaround depends on either gap; an app may now guard a widget or a work screen on a setting.
- A site, connector or kernel that uses neither key behaves exactly as before: every golden is unchanged except for the
  new fixtures.

## Tests

- `kernel/internal/meta`: the goldens `testdata/broken-tree-single.expected.txt` (a dashboard and a screen naming a
  model that is not single, a missing field, a password, a heading) and `testdata/broken-site.expected.txt` (the three
  body secret fixtures), with the Python twin printing the same (golden tests, `make compare-python`);
  `testdata/tree-single` gains a dashboard and a work screen reading settings and stays clean.
- `kernel/internal/engine/settings_dash_screen_test.go` (DB): a widget's `if:` is hidden over the defaults, shown once
  the organisation saves its settings, and another organisation still reads its own; a screen is offered only once its
  setting is set, per organisation, and its `set:` prefills from the organisation's settings or their defaults. Both
  fail without the engine change.
- `kernel/internal/connectors/bodysecret_test.go`: rendering (the value in the body, `Masked` on the map, JSON and form
  bytes, a 2-character secret masked, the scrubber), the send-time refusals (inside text, twice, absent, an unnamed
  secret, a text body, XML, http, an undeclared host, an unset secret), and a DB test against a mock Telegram on
  loopback TLS: the vendor gets the secret in the body; an answer echoing the body, a 400 quoting it and every audit
  row hold no form of it.
- rangka-connectors: `rangka connector test telegram` (the request printed with `[redacted:webhook_secret]`) and
  `tests/check_fixtures.py telegram`.
