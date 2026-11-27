# 0082: Connector account hosts (a host per customer account)

Status: proposed (27 Nov 2026) · Owner: rangka-os (schema, validators, kernel, Console) · Affects: rangka-connectors
(every connector whose vendor gives each customer its own host), rangka-ai (skill text) · Builds on: 0002, 0017, 0033,
0063, 0068 · Amends: 0017 §3 and §5 (where a secret may be sent, who may change where it goes)

## Context
- 0017 §5 lets a secret go only to a host in `hosts:` (or, without `hosts:`, a host the connector's own URLs name after
  templating with settings). The kernel compares the rendered host exactly and drops a host templated with `{auth.x}`
  or `{input.x}`.
- Many vendors give each customer account its own host: `<subdomain>.zendesk.com`, `<domain>.freshdesk.com`,
  `<my-domain>.my.salesforce.com`, `<account>.snowflakecomputing.com`, `<id>.<region>.<provider>.clickhouse.cloud`,
  `<shop>.myshopify.com`, `<base>.api.infobip.com`, `<org>.crm.dynamics.com`, `<account>.suitetalk.api.netsuite.com`,
  `<account>.blob.core.windows.net`, `<tenant>-api.s4hana.cloud.sap`. A WooCommerce store, a self-hosted ClickHouse
  or an on-premise system is on a domain the customer owns.
- Twelve catalogue connectors are written but blocked on this: they declare no `hosts:`, take the host from an auth
  field, and the kernel refuses to send their keys.
- Two risks shape the design:
  1. **Suffix confusion.** A value such as `evil.com#`, `evil.com/`, `x@evil.com` or `zendesk.com.evil.com` must never
     turn `{auth.subdomain}.zendesk.com` into a host outside `zendesk.com`.
  2. **Re-pointing a stored secret.** Secrets are write-only (0017 §3): not even the owner reads them back. A person
     who may set connector fields (owner or a `connector_auth` role) but who never saw the API token could change the
     host field to an account of their own at the same vendor (their own `x.zendesk.com`) and receive the stored token.
     Account hosts must not open that door.

## Decision

### 1. `hosts:` entries
`hosts:` (0017 §5) takes three kinds of entry:

```yaml
hosts:
  - api.example.com                                   # fixed host, as today
  - '{auth.subdomain}.zendesk.com'                    # account host: one DNS label from an auth field
  - {pattern: '{auth.service}.clickhouse.cloud', labels: 3}   # account host: up to 3 labels
  - {pattern: '{auth.site_host}', any_domain: true}   # owner's domain: riskier, §4
```

- An **account host** is a pattern `{auth.<field>}<tail>.<suffix>`:
  - exactly one placeholder, `{auth.<field>}`, and it starts the pattern;
  - `<tail>` is optional fixed text in the same label (`{auth.tenant}-api.s4hana.cloud.sap`), letters, digits and `-`;
  - `<suffix>` is fixed, lower case, at least two DNS labels, the last one letters only, no all-numeric label, and not
    a public or shared suffix (§3, `account_host_suffix`).
- Patterns count only under `hosts:`. Under `experimental.hosts` (before `hosts:` was released) the kernel takes
  fixed hosts only, so an unvalidated pattern there allows nothing.
- The string form means `labels: 1`. The object form takes `pattern`, `labels` (1 to 4, the most labels the value may
  have) and `any_domain`. Nothing else.
- No wildcards: `*.zendesk.com` is refused (`host_wildcard`). A wildcard would let a secret go to any account at the
  vendor, whoever's it is; the account host lets it go to the one account the org entered.
- The field must be an auth field of the connector that is not secret, not `generate: true` and required (the default).
  The value is a host name, so it is not a secret: the Console shows it, and `GET …/auth` returns it (0017 §3).
- Action URLs write the same pattern as their host: `url: https://{auth.subdomain}.zendesk.com/api/v2/tickets`.
  `auth.token_url` (OAuth2) may use a pattern too:
  `token_url: https://{auth.my_domain}.my.salesforce.com/services/oauth2/token`.

### 2. The value the owner enters
The kernel checks a value against its pattern before anything is sent, and the API checks it when it is set (§5):
- lower-cased first; then only `a-z`, `0-9`, `-` and `.` (so no `@ : / % # ? \`, space, `_` or non-ASCII);
- split on `.` into 1..`labels` labels (one label for the string form); each label is 1 to 63 characters, does not
  start or end with `-`, and no label of the value or of the resolved host starts with `xn--` (punycode is refused: vendor account names are ASCII, and a
  look-alike name is not worth the review burden);
- the resolved host is the pattern with the value in place. It must be at most 253 characters, every label valid, and
  end with `.` + the suffix, with exactly the value's labels before it. So `zendesk.com.evil.com` (three labels) fails
  a one-label pattern, `evil.com#` fails the charset, and no value can end outside the suffix.
- A value that fails is `account_host_invalid` at the API (400) and `secret_host_refused` at send time.

### 3. Validator (Go and Python print identical reports)
| Code | Level | When |
| --- | --- | --- |
| `host_wildcard` | error | a `hosts:` entry has `*` |
| `account_host_pattern` | error | a malformed pattern: not exactly one `{auth.<field>}` placeholder at the start, a placeholder of another kind (`{input.x}`, `{settings.x}`), bad characters, `labels` outside 1..4, `any_domain` with text around the placeholder or with `labels` |
| `account_host_suffix` | error | the suffix has fewer than two labels, does not end in a letters-only top-level label, has an all-numeric label (so no value makes an IP-like host such as `10.0.1.2`), is a private name (`HostPrivate`, 0033 §2), is a public suffix (a two-label suffix whose first label is one of `ac co com edu go gov mil ne net or org sch web` under a two-letter country code: `co.id`, `co.uk`, `com.au`), or ends in a shared registrable domain where anyone gets a name of their own (a short list in `meta.sharedSuffixes`: `github.io`, `gitlab.io`, `pages.dev`, `vercel.app`, `herokuapp.com`, `eu.org`, `ltd.uk`, `com.br`, `nip.io`, ...). It also lists cloud hosting where any customer names a site, bucket or distribution (`s3.amazonaws.com`,
`azurewebsites.net`, `cloudfront.net`, `onrender.com`, `fly.dev`, `trycloudflare.com`, ...); a vendor whose own API
lives under such a suffix (an S3 connector) uses a fixed regional host and the bucket in the path. This is a denylist, not the full Public Suffix List: the suffix is still reviewed like any `hosts:` entry. The value's own labels may be all digits (account numbers such as `1234567.suitetalk.api.netsuite.com`): under a lettered vendor suffix that is never an address |
| `account_host_field` | error | the placeholder names no auth field, a secret field, a `generate: true` field or a field with `required: false` |
| `account_host_company` | error | a company connector (`x_`, 0033) uses `any_domain` |
| `account_host_any_domain` | warning | `any_domain: true` (kept visible in review, like `secret_in_query`) |
| `oauth2_field_not_secret` | error | an `oauth2` connector's `access_token`, `refresh_token` or `client_secret` field without `secret: true` (§5: only secrets are bound to the account) |
| `secret_host_undeclared` | error | (0017, extended) a templated `auth.token_url` whose host is not exactly one of the patterns in `hosts:` (or, for a fixed host with a tenant in the path, not one of the fixed hosts) |

A fixed host in an action URL is matched as before. A templated action host (`{auth.x}`, `{input.x}`) is still left to
the kernel: catalogue connectors already write `https://{auth.api_host}/…` or `{auth.location}-documentai.googleapis.com`
to pick one of several fixed regional hosts, and the kernel sends a secret only when the rendered host is a fixed host
or the org's resolved account host (§6). A URL that writes a pattern exactly is checked against the org's value.

### 4. Owner domains (`any_domain: true`): supported, as a separate and riskier mechanism
For a store on its own domain (WooCommerce), a self-hosted service, or a tenant host with no stable vendor suffix.
- The pattern is exactly `{auth.<field>}`; the value is a whole host name: two or more labels checked as in §2, the
  last label letters only (so no IP literal), and not a private name (`localhost`, `*.local`, `*.internal`,
  `*.localhost`, a name without a dot). No port, no user, no path.
- https only, as every secret (0017 §5).
- The request dials through the public egress policy whatever `RANGKA_CONNECTOR_EGRESS` says, as a company connector
  does (0033 §2): loopback, private, CGNAT, link-local and the other ranges are refused on the connection itself, after
  DNS, so a name that resolves (or re-resolves) to an internal address is refused too. `RANGKA_CONNECTOR_EGRESS_ALLOW`
  still opens a CIDR (a self-hosted kernel whose store is on the LAN).
- Only catalogue connectors (`account_host_company` otherwise), always with the `account_host_any_domain` warning, and
  the catalogue entry carries `host_risk: any_domain` so the Console says the keys go to a domain the owner typed.
- Why not leave these blocked: mail connectors already send a password to a server the owner names (0068 §3), and the
  rule in §5 closes the re-pointing risk that makes an owner-typed host dangerous.

### 5. Changing where a secret goes (amends 0017 §3)
An **account field** is an auth field named by a pattern in `hosts:`, or a non-secret `{auth.x}` in `auth.token_url`
(a tenant in its path: the host is the vendor's, but the tenant decides whose token endpoint gets the client secret).

**Every secret is bound to the account it was entered for.** Under the `db` driver each `rk_secrets` row carries
`account`: a JSON list of `[field, value]` pairs of the account fields, values lower case (host names are
case-insensitive; a `token_url` tenant is compared lower-cased too, so a case-only change of a tenant keeps the
keys, and a vendor whose tenant path is case-sensitive is not distinguished by case).
- **A person's key is bound to the account the person saw.** `GET …/auth` answers `account`, an opaque fingerprint
  (hex SHA-256 of the binding; null for a connector without account fields). `PUT …/auth/<secret field>` of a
  connector with account fields must send it back as `expect_account`:
  - without it, `428 account_expected` (an old client cannot skip the check);
  - when the account changed since the form was read (a person with `connector_auth` re-pointed the host while the
    owner pasted the key), `409 account_host_changed`, and nothing is stored.
  The Console sends it with every secret and reloads the keys on either answer, so the owner sees where a key would
  go now. The check runs under the account lock, against the account read uncached, like the OAuth2 store below.
- At send time the kernel reads the account fields once per request, uncached, and uses that one snapshot for the
  URL, the allowed hosts and the secrets: a secret whose `account` differs from the snapshot counts as unset, so the
  call is `connector_needs_auth` (permanent) and nothing is sent. The same holds for the OAuth2 refresh (its
  `token_url`, client secret and refresh token) and for mail.
- Tokens an OAuth2 refresh stores are bound to the snapshot the refresh started with. The store checks it against
  the current account under the account lock and is refused (`account_host_changed`) when the account changed
  while the refresh was in flight; the refresh then fails like any failed refresh (the owner connects again).
- A row written before this contract has an empty `account` and is not sent for a connector with account fields.

**Writes.** `PUT`/`DELETE …/auth/<field>` and the refresh's token store take one advisory lock per (org, connector)
and read the account fields uncached inside it:
- `PUT …/auth/<account field>` refuses a value that fails §2 or §4 with `400 account_host_invalid`. When the field
  had a value and the new one differs (compared lower-cased), it deletes every version of the connector's secret
  fields for that org (`generate: true` ones included: they belong to the old account too) in the same transaction and audits `secret.delete` for each with
  `reason: account_host_changed`. Whoever points the connector somewhere else enters the new account's keys.
- `DELETE …/auth/<account field>` deletes the secret fields the same way.
- `PUT …/auth/<secret field>` while an account field is unset is `409 account_host_first`.
- The validators require `secret: true` on an `oauth2` connector's `access_token`, `refresh_token` and
  `client_secret` (`oauth2_field_not_secret`): only secret fields are bound and dropped.

**Caches and several instances (0040).** Account fields are never cached. Other values stay in the per-instance
5-minute cache (0017 §6) together with their `account`, and a read that began before a set or delete does not put its
value back after the cache was cleared. The cache is not invalidated across instances: it does not need to be, since
a stale secret on another instance still carries its old `account` and fails the uncached check above. The binding,
not lock or cache timing, is what keeps a secret on its account; the lock keeps the drop and the binding consistent.

Under `env`, `file` and `vault` the values are bound in `system.rk`, by whoever controls the secrets too; the
binding is always the current account there.

### 6. Kernel: one resolution for every path
- For a request, the allowed hosts are the fixed hosts plus each pattern resolved with the org's current value (a
  value that fails §2/§4 adds nothing). A request that carries a secret must use https and its rendered host (lower
  case) must be one of them, else `secret_host_refused` (0017 §5, unchanged). This is the same check for actions,
  polls (and their `next:` pages, same host only), webhook `confirm:` actions, the OAuth2 refresh at a templated
  `token_url` (rendered with non-secret auth fields only) and mail servers (0068).
- A request to an `any_domain` host dials through the public egress policy (§4).
- Redirects of a request that carries a secret stay on the same host (0017 §5, unchanged).
- `connector.call` and `connector.error` audit entries carry `host`, the resolved host the request went to.
- Scrubbing, health and the job record are unchanged: a job stores the action and input, never the host or request.

### 7. Catalogue and Console
- The catalogue (`GET /api/v1/catalogue`) lists `hosts` as text (`{auth.subdomain}.zendesk.com`) and, for an
  `any_domain` connector, `host_risk: any_domain`; the Console shows a note next to the hosts.

## Consequences
- The twelve blocked connectors can declare `hosts:` and run. Each needs a field holding the variable part only (not
  the whole host) and URLs that write the pattern.
- An owner who moves a connector to another account re-enters its keys. That is intended.
- Patterns are reviewed like any `hosts:` entry: the suffix decides which company receives the keys.

## Gate
- Table tests: the adversarial values (`evil.com#`, `evil.com/`, `x@evil`, `a:443`, `%2e`, `zendesk.com.evil.com`,
  `xn--…`, upper case, empty labels, 64-character labels, IP literals and private names for `any_domain`) are refused or
  normalised as §2 says.
- A call with a valid account renders the secret to the resolved host only; a call whose field holds a bad value sends
  nothing and is `secret_host_refused`; the audit entry names the host.
- Changing a host field deletes the secrets; setting a secret before the host is `409 account_host_first`.
- `make compare-python` is identical, with fixtures for every new code.
