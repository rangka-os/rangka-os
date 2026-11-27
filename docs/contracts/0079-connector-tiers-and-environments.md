# 0079 Connector certification tiers and sandbox/production environments

Status: proposed (27 Nov 2026) · Owner of the change: rangka-os (schema, validators, kernel, web app) · Affects:
rangka-connectors (marks tiers, moves `api_host`-style fields to `environments:`), rangka-ai (reads `tier` and
`environment` from the catalogue), rangka-cloud (switches the environment of a host connector) · Builds on: 0002,
0017, 0033, 0036, 0052, 0063 · Supersedes: `experimental.risk` (kept, deprecated)

## Context

- The catalogue (`rangka-connectors`, about 190 connectors) mixes three kinds of connector that look the same to an
  owner: a few the Rangka team has run against the live vendor, most written from a spec or a docs page and never run
  live, and six WhatsApp gateways that drive a personal session through an API the vendor does not sanction.
  `experimental.risk {level: unofficial, reason}` (added on the branch before this one) marks only the last kind, and
  under `experimental:`.
- Many vendors have a sandbox and a production host with different keys: Midtrans (`api.sandbox.midtrans.com` /
  `api.midtrans.com`, and the Snap pair), DOKU, Lalamove, BCA, DocuSign (`demo.docusign.net`), and about forty more.
  Today each connector declares every host in `hosts:` and adds a plain auth field (`api_host`, `snap_host`,
  `base_host`) the owner types by hand; Xendit tells the two apart by the key prefix only. Nothing in the kernel knows
  which one is live, the audit trail does not say which one a call went to, and a typo in `api_host` sends a test
  charge to production.

## Decision

### 1. Certification tier

A connector declares its tier in a new top-level block:

```yaml
certification:
  tier: verified          # verified | community | unofficial
  verified_at: 2026-11-20 # verified only, required: the day the team last ran it against the live vendor
  verified_by: rangka     # verified only, optional: who ran it
  reason: {id: …, en: …}  # unofficial only, required: why the vendor may ban numbers or accounts
```

- **verified**: the Rangka team ran its actions against the live vendor (sandbox or production) on `verified_at`.
- **community**: written from a spec, a docs page or a contribution; never run live by the team. This is the
  **default**: a connector without `certification:` is community. The kernel computes it; nothing has to be written.
- **unofficial**: the vendor does not sanction the API (a WhatsApp gateway driving a personal session). The owner may
  lose the number or the account.

Validator (Go and Python print identical reports):

| Code | Level | When |
| --- | --- | --- |
| `certification_verified_date` | error | tier `verified` without `verified_at`, or `verified_at` / `verified_by` on another tier |
| `certification_reason_missing` | error | tier `unofficial` without `reason` |
| `certification_company` | error | a company connector (`x_`, 0033) with tier `verified`: only the Rangka team verifies |
| `certification_conflict` | error | `experimental.risk` says unofficial and `certification.tier` says something else |
| `connector_unofficial` | warn | tier `unofficial` (path `certification/tier`), or `experimental.risk` (path `experimental/risk`); once |
| `experimental_risk_deprecated` | warn | `experimental.risk` is set: move it to `certification: {tier: unofficial, reason}` |

**Backward compatibility.** `experimental.risk {level: unofficial, reason}` is still read: the tier is then
`unofficial` and its reason is the risk's reason. The catalogue keeps its `risk: {level, reason}` entry for every
unofficial connector (from either key), so clients that read `risk` keep working.

**Catalogue.** `GET /api/v1/catalogue` connector entries and `rangka catalogue --json` gain `tier` (always set) and,
for a verified connector, `verified_at`. The web app's "Modul dan sambungan" shows a marker on the card and a row in
the detail panel: "Diuji tim Rangka" (verified, with the date), nothing extra for community on the card ("Belum diuji
langsung oleh tim Rangka" in the detail), and "Tidak resmi" with the reason for unofficial.

**Installing an unofficial connector is the owner's call.** A change set after which the site uses an unofficial
connector it did not use before is risk **high**, with the reason
`installs unofficial connector <name> (the vendor may ban numbers or accounts)`, so only the owner approves it, and the
change-set card shows the reason in plain words. That approval is the acknowledgement. "Uses" is what the kernel counts
as installed: the site's or an org's `config.connectors` names it, or a flow triggers on or calls it (a flow the change
set adds or edits; `system.rk notify` is high anyway). The manifest is read from the change set itself when it writes
`connectors/<name>.rk`, else from the live connector. A connector the site already uses is not reported again.

### 2. Environments

A connector with a sandbox and a production host declares them as named environments:

```yaml
hosts: [api.sandbox.midtrans.com, api.midtrans.com, app.sandbox.midtrans.com, app.midtrans.com]
environments:
  - name: sandbox
    label: {id: Uji coba, en: Sandbox}
    test: true
    values: {api_host: api.sandbox.midtrans.com, snap_host: app.sandbox.midtrans.com}
  - name: production
    label: {id: Transaksi nyata, en: Production}
    values: {api_host: api.midtrans.com, snap_host: app.midtrans.com}
actions:
  - name: create_qris
    request: {method: POST, url: 'https://{env.api_host}/v2/charge'}
```

- `values` are plain text the connector file fixes (hosts, base URLs, a vendor's region code). They are not secrets
  and the owner never types them. An action reads them as `{env.<key>}` in its request (url, headers, query, body).
  In a URL an `{env.x}` value is inserted as it is (not escaped), so a value may be a host or a base URL.
- `test: true` marks an environment that moves no real money or messages.

**Which one is active.**
- Per org and per installed connector, stored in `rk_connector_environments (org_id, connector, environment, set_by,
  set_at)`. Without a row the active environment is the **first `test: true` environment**, else the first one listed:
  a new install talks to the sandbox until someone switches it.
- `GET /api/v1/connectors/{c}/environment` → `{connector, environments: [{name, label, test}], active, default,
  set_by, set_at}`. `PUT` with `{"environment": "<name>"}` switches it. Who: the same callers as a secret write (0017
  §3: the owner or a `connector_auth` role, a `secrets:write` token); a host connector (0063 §2) is switched only by a
  `secrets:host` token, everyone else gets `409 secret_host_provided`. An unknown name is `422 unknown_environment`,
  a connector without environments is `404 no_environments`.
- A switch is audited `connector.environment` `{connector, from, to}`. For a company connector (0033 §3) it also drops
  the test state: the connector is `untested` again and its write confirmation is gone, because a test against the
  sandbox says nothing about production.
- A stored name the connector no longer declares falls back to the default.
- **Upgrade seeding.** Every registry load (the start and the reload after a change set is applied, before the new
  registry runs) records each connector in `rk_connector_env_seen` with whether it declares environments. When a
  connector is seen with environments after being seen without them (it gained them), or on the very first load (an
  empty table: keys set before environments existed), each org that holds its keys in `rk_secrets` (the `db` driver)
  and has no stored choice gets the environment whose host one of its stored plain values names (the old `api_host`),
  else the first environment that is not `test: true`, audited `connector.environment` with `by: migration`. A
  connector first seen with environments on a later load is new (a change set or a release created it with them): it
  is recorded and never seeded, so its orgs start in the test environment like any new install. One connector that
  fails to seed is logged and the others go on. Sites on the `env`, `file` or `vault` driver are not seeded: their
  operator switches with the API after the upgrade (the release note says so).
- `Render` fills `{env.x}` from the active environment. The rendered request's host must not be a host that only
  another environment names (`URLHost` of each of its values): otherwise the call is refused with
  `connector_environment_host_refused` (permanent, dead-lettered, never retried). This holds for every request,
  with or without a secret, so a run while the sandbox is active never reaches a production host, even through an
  input or a hard-coded URL.
- The 0017 §5 rules apply unchanged: `hosts:` must list every host of every environment.
- **A switch mid-flight.** A flow's `call` job is pinned to the environment active when the flow ran: the job's args
  carry `environment`, read in the flow's transaction, and every attempt (retries and a replay of that job included)
  sends there even after a switch, so a call queued in the sandbox never becomes a production call. An OAuth2 refresh
  that such a job makes uses the pinned environment too. A job pinned to an environment the connector no longer
  declares (renamed, removed, or the connector dropped its environments) is refused with `connector_environment_gone`
  (permanent, never retried): it is never sent to another environment instead. A multi-step flow is pinned step by
  step: each `call` takes the environment active when its step ran. Polls, webhook confirms, the owner's connector
  test and the OAuth2 refreshes they make use the environment active at send time. An OAuth2 refresh that cannot read
  the environment (a database error) fails transiently and is retried; the access token is kept.
- A redirect to a host only another environment names is refused the same way, with or without a secret. Hosts
  compare without case and without a trailing dot.
- `connector.call`, `connector.error`, `connector.simulated` and `connector.event` audit rows carry `environment`
  (the active one), so flow logs and the audit trail say where a call went. The ruang coba (0052) still simulates every call.
- The catalogue's connector entries carry `environments: [{name, label, test}]` and `environment` (the active one,
  null without environments). The web app's detail panel shows the active environment's label.

**Validator** (Go and Python, identical):

| Code | Level | When |
| --- | --- | --- |
| `environment_duplicate` | error | two environments with the same name |
| `environment_values_mismatch` | error | an environment's `values` keys differ from the first environment's |
| `environment_value_unknown` | error | an action uses `{env.x}` and no environment declares `x` (or the connector has no `environments`) |
| `environment_host_undeclared` | error | an action URL, filled with one environment's values, names a host that is not in `hosts:`; or the connector declares `environments` without `hosts:` |
| `environment_no_test` | warn | no environment is `test: true`, so a new install talks to the first one listed |
| `environment_mail` | error | a mail connector (`mail:`, 0068) declares environments: its servers come from `mail:`, which `{env.x}` does not reach |

### 3. Secrets per environment: phase 2 (not in this change)

This change ships the declaration, the active-environment switch, host switching and the audit. The keys stay one set
per (org, connector) as in 0017: switching from sandbox to production means the owner sets the production keys (they
replace the sandbox ones). A sandbox key sent to a production host, or the other way round, is refused by the vendor,
so the gap costs a re-entry, not a wrong charge. Phase 2:

- `rk_secrets` gains `environment text not null default ''` in its primary key; the AAD becomes
  `org|connector|environment|field|version` for rows with an environment (rows without one keep today's AAD, so
  nothing is re-encrypted).
- `PUT|DELETE /api/v1/connectors/{c}/auth/{field}?environment=<name>` and `GET …/auth?environment=<name>`; without
  the parameter, the active environment.
- `system.rk` `connector_auth: {<connector>: {environments: {sandbox: {…}, production: {…}}}}` for the env, file and
  vault drivers.
- The scrubber, the 5-minute cache and inbound verification (0017 §6–§8) key on the environment as well; a webhook is
  verified with the active environment's keys.
- OAuth2 `token_url` and `authorize_url` accept `{env.x}` (DocuSign's `account-d` / `account` pair).

## Migration for rangka-connectors

- Six connectors with `experimental.risk` (evolution_api, fonnte, starsender, wablas, waha, watzap) move to
  `certification: {tier: unofficial, reason}`; until then they warn `experimental_risk_deprecated`.
- Connectors the team has run live get `certification: {tier: verified, verified_at}`. Everything else stays
  community without a change.
- Connectors with a sandbox/production host field (`api_host`, `snap_host`, `base_host`, …) move it to
  `environments:` and `{env.x}`, and drop the auth field. The owner's typed host is then ignored; on the `db` driver
  the upgrade seeding (§2) keeps an org that held keys in the environment its stored host names. Other drivers, and
  orgs the seeding cannot place, start on the test environment, so an owner who ran production switches it once
  (the release note says so).

## Open

- Re-verification: whether a verified tier should go stale after N months or on a `version` change, and show so.
- Whether `test: true` should also gate money-touching flows (no ledger entries from a sandbox payment).
