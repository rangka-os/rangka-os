# 0092 Outbound webhooks: signed record events to the systems a business runs

Status: proposed (28 Nov 2026; implemented with this contract on `feat/outbound-webhooks`) · Owner of the change:
rangka-os (schema, validators, kernel, Console) · Affects: rangka-apps (none; modules may add `emit` steps), rangka-ai
(Zafdoz writes `webhooks:` and `emit` only on request, both high risk), rangka-cloud (none; the sandbox rule of 0052 §2
applies) · Builds on: 0002 (jobs, connector egress), 0010 (orgs, RLS), 0017 §2 and §5 (envelope encryption, egress
policy), 0027 (hidden fields), 0052 (sandbox), 0066 (notices) · Refined later by: 0088 (filter evaluation budget, §5)
· Issue: rangka-os#266

Number: 0092 was the next free number in every `rangka-os*` worktree (0077 to 0091 are taken).

## Context

- A business runs other systems next to Rangka: a warehouse system, a delivery app, an accounting package, a data
  warehouse, a script of its own. Today they learn about a sale only by polling `GET /api/v1/r/{model}` or by someone
  writing a connector (0002) whose action posts to them. A connector needs a `connector.rk`, a change set and an action
  per event; most integrators only want "POST me the invoice when it is submitted".
- The kernel already has every part an outbound webhook needs: record events in one place (`engine.op.event`, the
  same point that feeds SSE and the audit trail), a Postgres job queue with retries and dead letters (`rk_jobs`), the
  platform egress guard that checks the dialled address (`connectors/egress.go`), envelope encryption per org
  (`rk_org_keys`, 0017 §2), redaction of hidden fields per role (0027), kernel notices (0066) and the sandbox rule
  "outbound webhooks are not sent" (0052 §2).

## Decision

### 1. Subscriptions

A **subscription** names events, a target URL, a role and a signing secret. There are two sources, with the same
runtime:

1. **Created by the owner** through the API or the Console (**Webhook keluar**). Stored per org in `rk_webhooks`.
   Id `wh_<12 hex>`.
2. **Declared** in `system.rk`, reviewed like any `system.rk` change (high risk, owner approval, 0001 decision 3):

   ```yaml
   webhooks:
     - name: gudang_pusat              # [a-z][a-z0-9_]{0,39}, unique in the file
       label: Gudang pusat             # optional, shown in the Console
       url: https://wms.contoh.id/rangka/events
       events: [sales_invoice.submitted, sales_invoice.cancelled, custom:pesanan_siap]
       filter: "outlet == 'OUT-01'"    # optional (§5)
       role: gudang                    # whose permissions shape the payload (§4); required
       rate_per_minute: 60             # 1..600, default 60 (§8)
   ```

   Id `site.<name>`. A declared subscription is **inactive in every org until that org's owner activates it** by
   creating its secret in the Console (`POST /webhooks/site.<name>/secret`, §3). On a host where several businesses
   share one site, a declaration therefore never sends one business's records anywhere without that business's owner
   choosing to. Removing a declaration stops its deliveries; its log stays for 30 days. Only `enabled` and the secret
   of a declared subscription change through the API; everything else changes through a change set.

   **An activation is bound to the declaration it saw** (security review 18.9 H1). Activating stores, in that org's
   row, a fingerprint of the declaration: sha256 of `url`, the sorted `events`, `filter`, `role` and
   `rate_per_minute`. Whenever the declaration in `system.rk` no longer has that fingerprint (a change set changed any
   of them, on a shared site perhaps approved by another org's owner):
   - the subscription is inactive in that org: no event is offered (`ActiveWebhooks`), the delivery job skips every
     queued or retrying delivery (each delivery also records the fingerprint it was made under), `active` is false and
     `declaration_changed` is true in the API, and test, rotate and redeliver answer 409 `webhook_declaration_changed`;
   - the kernel tells that org's owner once per changed declaration: audit `webhook.declaration_changed` and the
     kernel notice `kernel.webhook.declaration_changed` (high), checked at start, after every metadata reload and by
     the delivery job;
   - only that org's owner turns it back on, after reviewing the settings, with `POST /webhooks/site.<name>/confirm`
     (Console: **Konfirmasi ulang**), which stores the new fingerprint (audit `webhook.confirmed`). Deliveries made
     under the old declaration are not sent to the new one, not even by redelivery.
   - Activation (the first `POST /secret` of a declared subscription in an org) and `POST /confirm` bind to the
     declaration the owner was **viewing**, not to whatever `system.rk` holds when the click arrives (re-review 18.9):
     `GET` returns `declaration_hash` (the current fingerprint), both calls require `{"expect_declaration": "<it>"}`
     (missing: 400 `expect_declaration_required`), and a different fingerprint answers 409 `declaration_changed` with
     the current `declaration_hash` and changes nothing. The Console sends it and reloads on that 409.

`events` items:

| Item | Matches |
| --- | --- |
| `<model>.<op>` | `op` is `created`, `updated`, `submitted`, `cancelled` or `deleted` of that model |
| `<model>.*` | every op of that model |
| `custom:<name>` | an `emit: <name>` step of any installed flow (§6) |

At most 50 items per subscription and 100 subscriptions per org (API: 409 `webhook_limit`).

**URL.** `https://` only, a DNS host name (not an IP literal, not `localhost`), no user info, no fragment, at most 2,048
characters, no `${VAR}`. A query string is allowed (some receivers want a token there), but every answer and log shows
its values as `***`; declared URLs are in a file every member can read through `GET /files`, so the contract says
never to put a secret in a declared URL. The body is signed, so the URL needs no secret. Keep tokens in the query, never
in the path; still, answers mask a path segment that looks like a token (24 characters or more, or 16 or more mixing
letters and digits) as `***`, the log scrubs those segments, and audit entries name only the host.

### 2. Events and payload

Every record write that emits an SSE `record` event (create, update, delete, submit, cancel, including writes made by
flows, hooks and imports) is offered to the org's active subscriptions in the write's own transaction. A rolled-back
write sends nothing. For each subscription whose events, role (§4) and filter (§5) match, the kernel inserts one
delivery (`rk_webhook_deliveries`) and one `webhook` job holding only the delivery id.

The request body (UTF-8 JSON, `Content-Type: application/json`):

```json
{
  "id": "msg_1f0c6d2a9b7e4c3d8a5b6c7d",
  "type": "sales_invoice.submitted",
  "timestamp": "2026-11-28T03:04:05Z",
  "org": "kopi-senja",
  "webhook": "wh_3b1f0a9c2d4e",
  "data": {"model": "sales_invoice", "name": "SI-2026-00012", "op": "submitted", "record": {"name": "SI-2026-00012", "customer": "CUST-0001", "grand_total": 125000, "docstatus": 1}}
}
```

- `id` is the delivery's **idempotency key**. It is the same on every retry and on a redelivery from the Console, and
  equals the `webhook-id` header. Receivers drop an id they have processed.
- `timestamp` is when the event happened (the write), not when this attempt was sent.
- `data.record` is the record as stored after the write (for `deleted`, as it was), with its computed `status`,
  redacted for the subscription's role (§4). Fields of the legacy `password` type are never sent.
- A custom event: `"type": "custom:pesanan_siap"`, `"data": {"event": "pesanan_siap", "flow": "<flow>", "values": {...}}`.
- A test delivery (§9): `"type": "webhook:test"`, `"data": {"test": true}`.
- **Size.** A body over **256 KiB** is sent with `data.record` (or `data.values`) `null` and `"truncated": true`; the
  receiver reads the record through the API.
- **Ordering is not guaranteed.** Deliveries run on several workers and retries reorder them. Receivers order by
  `timestamp`, or read the record when the order matters.

### 3. Signing (Standard Webhooks v1)

The kernel follows the [Standard Webhooks](https://www.standardwebhooks.com/) specification, so its published
verification libraries work unchanged.

- **Secret**: `whsec_` + base64 of 32 random bytes. It is shown **once**: in the answer to the create or rotate call.
  The kernel keeps it sealed with the org's data key (AES-256-GCM, `rk_org_keys`, 0017 §2; additional data
  `rk_webhooks|<org>|<id>|<version>`). Without a key-encryption key (`RANGKA_MASTER_KEY`) creating or rotating a
  secret answers 409 `secrets_key_missing`, and nothing is stored in the clear.
- **Headers** on every attempt:

  | Header | Value |
  | --- | --- |
  | `webhook-id` | the delivery id (`msg_…`) |
  | `webhook-timestamp` | Unix seconds when this attempt was signed |
  | `webhook-signature` | `v1,<base64 HMAC-SHA256>`; during a rotation two, space separated |
  | `User-Agent` | `Rangka-Webhooks/1` |

- **Signed content**: `<webhook-id>.<webhook-timestamp>.<raw body>`, keyed with the base64-decoded bytes after
  `whsec_`. (This is `timestamp.body` with the id in front, as Standard Webhooks signs it: the id is covered too, so a
  captured body cannot be replayed under another idempotency key.)
- **Rotation**: `POST /webhooks/{id}/secret` makes a new secret. For **24 hours** the kernel signs with both, new first,
  so a receiver can switch without dropping a delivery.
- **Receivers** compare in constant time, accept any listed `v1` signature, and refuse a `webhook-timestamp` more than
  **5 minutes** from their clock.

Verification, Python (standard library only):

```python
import base64, hashlib, hmac, time

def verify(secret: str, headers: dict, body: bytes, tolerance: int = 300) -> bool:
    msg_id, ts, sigs = headers["webhook-id"], headers["webhook-timestamp"], headers["webhook-signature"]
    if abs(time.time() - int(ts)) > tolerance:
        return False
    key = base64.b64decode(secret.removeprefix("whsec_"))
    want = base64.b64encode(hmac.new(key, f"{msg_id}.{ts}.".encode() + body, hashlib.sha256).digest()).decode()
    return any(s.startswith("v1,") and hmac.compare_digest(s[3:], want) for s in sigs.split(" "))
```

Node.js:

```js
const crypto = require("node:crypto");
function verify(secret, headers, rawBody, tolerance = 300) {
  const id = headers["webhook-id"], ts = headers["webhook-timestamp"], sigs = headers["webhook-signature"];
  if (Math.abs(Date.now() / 1000 - Number(ts)) > tolerance) return false;
  const key = Buffer.from(secret.replace(/^whsec_/, ""), "base64");
  const want = crypto.createHmac("sha256", key).update(`${id}.${ts}.`).update(rawBody).digest();
  return sigs.split(" ").some((s) => {
    if (!s.startsWith("v1,")) return false;
    const got = Buffer.from(s.slice(3), "base64");
    return got.length === want.length && crypto.timingSafeEqual(got, want);
  });
}
```

Verify the raw bytes received, before any JSON parsing. The kernel's own test receiver (`internal/webhooks`
`Verify`) is the reference.

### 4. Whose permissions shape the payload

A subscription has a `role`: any role of an installed module or app, or `owner`. The kernel treats the subscription
as a member with that one role and no outlet limit:

- an event is offered only when that role may `read` the record (the model's permissions with their `if:`, 0010);
- `data.record` drops every field hidden from that role (`hidden_for`, 0027), in table rows too;
- the filter (§5) sees the record as redacted, so a filter cannot probe a hidden field.

`owner` sends every field. The Console preselects a role other than `owner` and says what `owner` means. Custom events (§6) carry what the flow author put in `values:`; the change set that adds the
step is high risk for that reason (§11).

### 5. Filter

`filter` is CEL over the redacted record's fields (top level), `record`, `op` and `model`. It applies to record events
only: a custom event is named explicitly, and its `emit` step's `if:` decides when it fires. It is a **restricted
subset**: literals, field and member access, lists, `!`, `-`, the comparison and
arithmetic operators, `&&`, `||`, `in`, `? :` and `has()`. No function or method calls and no macros (`all`, `exists`,
`map`, `filter`), at most **1,000 characters**. The cost of such an expression is linear in its length and the record,
so it can run inside every write. A filter that fails at run time (a missing field) does not match.

When 0088 (filter evaluation budget, `fix/cel-filter-budget`) merges, the filter also runs with a budget of 10,000
steps, and the subset may then admit the budgeted functions.

### 6. `emit` flow step

```yaml
- emit: pesanan_siap               # [a-z][a-z0-9_]{0,39}
  if: "event.total > 0"            # optional
  values: {order: event.name, total: event.grand_total, table: event.table}   # field → CEL, like call's with:
```

The step evaluates `values:` and offers `custom:<name>` to the org's subscriptions, in the flow's transaction. It
sends nothing itself, so it is cheap when nobody subscribes. The run log says `emit <name> → <n> deliveries`. A
subscription names custom events explicitly; there is no `custom:*`.

### 7. Delivery

- **Transport**: `POST` with a **10 s** timeout. Redirects are **never followed**: a 3xx is a failed attempt.
- **Egress**: always the platform's public policy (0017 §5), as for company connectors (0033 §2), whatever
  `RANGKA_CONNECTOR_EGRESS` says: the address is checked when the connection is dialled, after DNS, so a name that
  resolves (or later re-resolves, "DNS rebinding") to loopback, a private, carrier-grade NAT or link-local address
  (169.254.169.254 among them), or any other range of the IANA special-purpose registries for IPv4 and IPv6
  (documentation, benchmarking, IPv4-compatible `::/96`, SIIT `::ffff:0:0:0/96`, Teredo and the rest of `2001::/23`, NAT64, 6to4, site-local
  `fec0::/10`, multicast) is refused, as is a proxy. This list is shared with every connector. `RANGKA_CONNECTOR_EGRESS_ALLOW` still opens the CIDRs
  whoever runs the kernel lists (a self-hosted receiver on the LAN). A refused address fails the delivery at once,
  without retries (`egress_refused`).
- **Success** is any 2xx. The answer body is read up to 64 KiB and ignored, apart from the log (§10).
- **Retries**: every other outcome (connection error, timeout, 3xx, 4xx, 5xx) is retried. A delivery has **8
  attempts**; the waits after attempts 1 to 7 are 30 s, 2 min, 10 min, 30 min, 1 h, 3 h and 6 h (each ±10%), about
  11 hours in all. Then the delivery is `failed`. Retries ride the job queue (`jobs.RetryAfter`), so they survive a
  restart and never run twice at once.
- **Sandbox** (0052 §2): in a ruang coba org nothing is sent; the delivery ends `simulated` with its payload in the log.
- **States**: `pending` → `delivered` | `retrying` → … → `failed`; `skipped` (the subscription was disabled, deleted
  or lost its declaration before the attempt); `simulated`.

### 8. Rate limit and automatic disable

- **Rate**: at most `rate_per_minute` attempts per subscription and minute (default 60, 1..600), and at most **1,200**
  per org and minute over all its subscriptions, so one org's backlog cannot hold the shared queue. A delivery over
  either limit is deferred (`jobs.Defer`): it is neither a delivery attempt nor a job attempt and writes no job error.
  It waits for the minute its place in the subscription's backlog can expect (`ceil(ahead / rate)` minutes), plus up to
  30 s of jitter, so a backlog does not wake all at once.
- **Backlog cap**: when more than **10,000** deliveries of one subscription are open (`pending` or `retrying`), the
  next one over the limit pauses the subscription (`disabled_reason: backlog`, audit `webhook.disabled`, notice
  `kernel.webhook.disabled` "dijeda"). Its open deliveries end `skipped` when their turn comes; the owner raises the
  rate or fixes the receiver, turns it on and redelivers.
- **Per write**: one unit of work (a save, a submit, an import row's transaction, a flow with `emit` in `for_each`)
  makes at most **1,000** deliveries. The rest are not made, and one audit entry `webhook.capped` records it; receivers
  that need every row reconcile through the API.
- **Stuck deliveries**: a `pending` or `retrying` delivery whose job is gone (discarded by the queue) can be
  redelivered; every delivery, whatever its state, is removed after 30 days.
- **Automatic disable**: a subscription counts consecutive `failed` deliveries; any `delivered` resets the count. At
  **10** the kernel disables it (`disabled_reason: failures`), audits `webhook.disabled` and raises the kernel notice
  `kernel.webhook.disabled` (severity `high`, to the owner, link `/console/#/webhooks/<id>`, title "Webhook
  `<label>` dimatikan", text "10 pengiriman berturut-turut gagal. Periksa alamat penerima lalu nyalakan lagi."). The
  owner turns it back on with `PATCH {enabled: true}`, which resets the count. Deliveries still queued for a disabled
  subscription end `skipped`; the owner redelivers them from the log.

### 9. API (owner only)

Only the org's owner reaches these routes; Zafdoz and OIDC helpers get 403 `ai_forbidden`, and a PIN session on a
paired device gets 403. Reading takes an owner's session or API token. Writing (create, change, delete, secret,
confirm, test, redeliver) takes an owner's browser session, or an API token with the scope **`webhooks:write`**, which
only an owner can mint (security review 18.9 L2): a webhook keeps sending after the token that made it is revoked, so a
scopeless token must not make one. Every answer is scoped to the caller's org (RLS, 0010 §4).

A redelivery, or a retry still queued, sends the body as it was made (redacted for the role at that time) to the
subscription's current URL. For an owner-made subscription that is the owner's choice when they change `url` or `role`;
for a declared one §1 stops it.

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/api/v1/webhooks` | `{data: [subscription], catalogue: {models: [{name, label, ops}], custom: [{name, event, flows}]}, roles, secrets_ready}`: both sources; `catalogue` is what can be subscribed (installed models with their ops, the `emit` names of installed flows) |
| POST | `/api/v1/webhooks` | `{label?, url, events, filter?, role, rate_per_minute?, enabled?}` → 201 `{…subscription, secret_value}`; the only time the secret is shown |
| GET | `/api/v1/webhooks/{id}` | one subscription |
| PATCH | `/api/v1/webhooks/{id}` | any of `label, url, events, filter, role, rate_per_minute, enabled`; a declared one takes only `enabled` (else 409 `webhook_declared`) |
| DELETE | `/api/v1/webhooks/{id}` | 204; removes its log too, and jobs still queued for it do nothing. A declared one: 409 `webhook_declared` |
| POST | `/api/v1/webhooks/{id}/confirm` | a declared one whose declaration changed since its activation: bind it to the current declaration (§1) |
| POST | `/api/v1/webhooks/{id}/secret` | rotate (or, for a declared one, activate) → `{id, secret_value, previous_valid_until}` |
| POST | `/api/v1/webhooks/{id}/test` | queues a `webhook:test` delivery → 202 `{delivery}`. One attempt, sent even while the subscription is disabled (to check a receiver before turning it on), never counted for §8. Needs a secret (409 `webhook_no_secret`) |
| GET | `/api/v1/webhooks/{id}/deliveries` | newest first, `?status=&limit=` (≤ 200) |
| GET | `/api/v1/webhooks/{id}/deliveries/{msg}` | one delivery with its payload and attempts |
| POST | `/api/v1/webhooks/{id}/deliveries/{msg}/redeliver` | queues the same payload again with the same `id` and 8 fresh attempts → 202; 409 `webhook_delivery_pending` while it still runs, 409 `webhook_inactive` when the subscription is not active |

A subscription: `{id, source: api|site, name, label, url (query values ***), events, filter, role, rate_per_minute,
enabled, active, disabled_reason, consecutive_failures, secret: {set, created_at, previous_valid_until}, last_delivery:
{id, status, at}, created_by, created_at}`, plus `declared`, `declaration_changed` and `declaration_hash` for a `site.<name>` one. `active` is enabled and has a secret (and, for a declared one, still
declared). Validation errors answer 422 `{errors: [{field, code, message}]}` with the codes of §12.

Every change is audited (`webhook.created`, `webhook.updated`, `webhook.deleted`, `webhook.secret_rotated`,
`webhook.disabled`, `webhook.enabled`, `webhook.redelivered`), never with the secret or the URL's query values.

### 10. Delivery log

`rk_webhook_deliveries` keeps, per delivery: id, type, model and record, the payload (redacted as sent), status,
attempts with `{at, status, code, ms, error}` (last 20), the last response code and the first **1 KiB** of the last
answer, created and delivered times. Rows older than **30 days** are removed, whatever their state. Before anything is stored, the
subscription's secrets (`whsec_…` and the raw key in base64), every signature value, the URL's query values and its token-like path segments
are replaced with `[redacted]`, and control characters are removed. Errors name the host, never the full URL. Job rows hold
only the delivery id, so `GET /system/jobs` shows no payload.

### 11. Change sets

- `system.rk` is already high risk; `webhooks:` adds nothing to that rule.
- A change set that creates or edits a flow holding an `emit` step (nested ones included) is **high** ("flow … emits
  webhook event …: its values leave the kernel through the org's outbound webhooks"), for a site flow and a new app or
  module flow alike (an edit of an existing app or module file is high already).

### 12. Validators (Go and `tools/rangka_validate.py`, same codes and messages)

`schema/0.5/system.json` `webhooks` and `flow.json` `emit` carry the shapes. The meaning:

| Code | Level | When |
| --- | --- | --- |
| `webhook_url_invalid` | error | the URL is not `https://`, has user info, a fragment, `${…}`, no host, an IP literal or `localhost` as host |
| `webhook_event_unknown` | error | an event is not `<model>.<op>`, `<model>.*` or `custom:<name>`, or names no model |
| `webhook_role_unknown` | error | the role is not `owner` nor a role of any module or app |
| `webhook_filter_invalid` | error | unbalanced parentheses, a function or method call, or longer than 1,000 characters |
| `webhook_duplicate` | error | two declarations share a name |

The API applies the same rules (and the kernel parses the filter with its CEL parser).

## Security summary

- **SSRF**: https only; DNS names only; dial-time address check on every connection (rebinding-safe); no redirects; no
  proxy; refused addresses are not retried.
- **Secrets**: generated by the kernel, shown once, sealed per org, never in logs, jobs, audit or errors.
- **Integrity and replay**: HMAC-SHA256 over id, timestamp and body; receivers bound the timestamp and dedupe the id.
- **Data**: per-subscription role; hidden and password fields never leave; filter sees only what the payload shows.
- **Isolation**: subscriptions and deliveries are per org under RLS; a declared subscription needs each org's owner to
  activate it.
- **Abuse**: owner only; 100 subscriptions per org, 50 events each; rate limit per subscription; 256 KiB bodies;
  10 s timeout; automatic disable; restricted filter.

## Order of work

1. This contract.
2. Schema and validators (`webhooks`, `emit`), testdata `webhooks/` and `broken-webhooks/` in `make compare-python`.
3. Kernel: tables, matching in `op.event`, `emit`, the `webhook` job, auto-disable notice, API.
4. Change-set risk for `emit`.
5. Console **Webhook keluar**; REST reference, skills.

## Open questions

- `custom:*` and per-event payload shapes (a projection of fields) are left out until someone asks.
- A delivery log export, and alerts before the automatic disable (for example at 5 failures), are follow-ups.
