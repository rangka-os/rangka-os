# 0098: Push notifications (Web Push and FCM) with per-device subscriptions

Status: proposed, built (28 Nov 2026; see "As built") · Owner: rangka-os (kernel, web app) · Affects: operators (environment), app and site
flows (`notify` with `channel: push`), rangka-cloud (nothing changes: hosted push through the frame stays, 0074 §6),
Omilo / native apps (FCM tokens) · Builds on: 0017 (platform variables, egress), 0066 (notices), 0074 §6 (the
service worker's `push` view), 0010 (row-level security)

## Context
- Flows have had `channel: push` since 0.4 (`flow.json`); the step writes the audit entry `notify.push`, a log line
  and, since 0066, an inbox notice. Nothing reaches a phone.
- `system.rk` has `notify.push` (`driver: fcm | log`, `project`, `credentials`) in the schema. No kernel reads it.
- The web app's service worker (`web/app/sw.js`) already shows a push (`{title, body, url, tag, severity}`, 0074 §6)
  and opens the app on click. The account menu already has "Nyalakan notifikasi" / "Matikan notifikasi", fed by a
  relay to Rangka Cloud's frame. A self-hosted kernel answers nothing, so the menu stays empty.
- Issue rangka-os#394 item 2: real push for self-hosted and hosted kernels, Web Push for browsers and installed PWAs,
  FCM for native apps.

## Decision

### 1. Configuration: the operator's environment, one per installation
Push credentials are environment variables of the process, read by `rangka serve`. They are not per-org settings,
not `system.rk` keys, never in the database and so never in a backup archive. `RANGKA_*` is a platform prefix that
`system.rk` may never read (0017 §2), so a company cannot point push elsewhere or read the keys.

| Variable | Meaning |
| --- | --- |
| `RANGKA_VAPID_PUBLIC_KEY` | Web Push application server key: base64url of the uncompressed P-256 point (65 bytes) |
| `RANGKA_VAPID_PRIVATE_KEY` | the private scalar, base64url of 32 bytes; `RANGKA_VAPID_PRIVATE_KEY_FILE` reads it from a file instead |
| `RANGKA_VAPID_SUBJECT` | `mailto:` address or `https:` URL push services may contact (RFC 8292 §2.1); required with the keys |
| `RANGKA_FCM_CREDENTIALS` | a Google service account: a path to its JSON file, or the JSON itself (starts with `{`) |
| `RANGKA_FCM_PROJECT` | the Firebase project id; default the credentials' `project_id` |
| `RANGKA_PUSH_ENDPOINT_HOSTS` | which Web Push hosts subscriptions may name (§4); default the known push services, `any` for no list |

- Web Push is available when the three VAPID variables are set and the key pair matches; FCM when the credentials
  parse (`client_email`, an RSA `private_key`, a project). Either can be on alone.
- A bad value (a key that is not on the curve, a public key that does not match the private key, unparseable
  credentials) is logged at start and that transport stays off; the kernel still starts. Nothing crashes on a
  missing configuration: `notify` steps with `channel: push` stay on the log driver and the status says why.
- `rangka push keys` prints a new VAPID key pair as the two `RANGKA_VAPID_*` lines (the operator's terminal, the
  same as `rangka keygen`). Rotating the pair invalidates every Web Push subscription (push services refuse the new
  key for old subscriptions); browsers subscribe again from the menu.
- Secrets never print: the private key and the service account key are held in a `push.Secret` that masks for
  every fmt verb, `%#v`, nesting and JSON (the model is 0097's `s3.Secret`); errors carry only status codes and the
  push service's error code; the JSON log redacts `RANGKA_VAPID_PRIVATE_KEY` and `RANGKA_FCM_CREDENTIALS` values.
- `system.rk` `notify.push` keeps a narrower meaning: `enabled: false` or `driver: log` turns push delivery off for
  the site (steps log only); `driver: fcm` or no `notify.push` delivers with whatever the environment configures.
  `project` and `credentials` are never read; `serve` logs a warning when they are set.

### 2. Device subscriptions

```sql
create table if not exists rk_push_subscriptions (
  id           text primary key,               -- psh_<random>
  org_id       text not null,
  user_id      bigint not null,
  kind         text not null,                  -- webpush | fcm
  endpoint     text not null,                  -- webpush: the push service URL; fcm: the registration token
  key_hash     text not null,                  -- sha256 hex of endpoint: the dedupe key
  p256dh       bytea,                          -- webpush: the browser's P-256 public key (65 bytes)
  auth         bytea,                          -- webpush: the 16-byte auth secret
  platform     text not null default 'web',    -- web | android | ios
  label        text not null default '',       -- what the person sees ("Chrome di Android")
  created_at   timestamptz not null default now(),
  last_used_at timestamptz,                    -- last successful delivery
  failures     int not null default 0,         -- consecutive refused deliveries
  last_error   text not null default '',
  foreign key (org_id, user_id) references rk_members (org_id, user_id) on delete cascade,
  unique (org_id, key_hash)
);
```

- Scoped to the member: removing the membership (`rangka user remove`, 0043 revocation) or the user deletes the
  rows by the foreign key. RLS like the model tables (0010 §4).
- `(org_id, key_hash)` is unique: the same browser subscribing again in the same organisation updates its row, and
  when another member of that organisation subscribes the same browser (a shared tablet) the row moves to them, so
  one device never gets two people's notices. A person who is a member of two organisations has one row per
  organisation.
- At most 10 devices per member per organisation: a new one past the cap replaces the least recently used.

**API** (the person's session or token; a `members:write` or `secrets:host` token gets `403 scope_limited`, a
dev-open session without a user `409 no_user`). Every query is bounded by the caller's org and user id: no route
takes a user id, so nobody can target or read another person's devices.

- `GET /api/v1/me/push` → `{enabled, webpush: {available, public_key}, fcm: {available}, max_devices, devices:
  [{id, kind, platform, label, host, created_at, last_used_at, failing}]}`. `public_key` is the VAPID key the
  browser passes as `applicationServerKey`; `host` is the push service host (never the endpoint or token).
  `enabled` is false when the site turned push off or neither transport is configured.
- `POST /api/v1/me/push/devices` `{kind: "webpush", endpoint, keys: {p256dh, auth}, label?}` or `{kind: "fcm",
  token, platform: "android" | "ios" | "web", label?}` → `201` (new) or `200` (known) with the device. `409
  push_unavailable` when that transport is not configured; `400 bad_subscription` / `bad_endpoint` with the reason.
- `DELETE /api/v1/me/push/devices/{id}` → `204`; another person's or org's id is `404`.
- `POST /api/v1/me/push/devices/remove` `{endpoint}` or `{token}` → `{removed: n}`: the browser forgets its own
  subscription without knowing the id (sign-out, "Matikan notifikasi").
- Subscribing is rate limited per member: a burst of 10, then one a minute; past it `429` with `Retry-After`.
- Audit: `push.subscribed` and `push.unsubscribed` with the device id and kind, never the endpoint or token.

### 3. Delivery
- A `notify` step with `channel: push` puts the notice in the inbox as before (0066). Each member who gets the
  notice (the same recipients: owner, roles, member addresses, outlet narrowing, the record read check, the dedupe
  id and the 60 per minute cap of 0066) also gets one `notice_push` job, queued in the flow's transaction (unique
  key `notice_push:<org>:<event id>:<user>`), when push is enabled (§1). A rerun with the same `id` pushes nobody
  twice. At most 50 members are pushed per notice; the rest still have the inbox, and the step's audit entry counts
  them (`push_skipped`).
- The step's `notifications[]` entry says `driver: push` with the queued `jobs`, or `driver: log` when push is off.
- The job loads that member's devices in that organisation at send time (at most 10) and sends to each.
- **Web Push** (RFC 8030): `POST <endpoint>` with `TTL: 86400`, `Urgency: high` for a `high` notice else `normal`,
  `Topic` (the event id hashed to 32 base64url characters, so a newer push of the same notice replaces an
  undelivered one), `Content-Encoding: aes128gcm` and the payload encrypted per RFC 8291 (ECDH P-256 + HKDF-SHA256,
  AES-128-GCM, one record, a fresh key and salt per message), `Authorization: vapid t=<JWT>, k=<public key>` (RFC
  8292: ES256, `aud` the endpoint's origin, `exp` 12 hours, `sub` the subject).
- **FCM** (HTTP v1): a service-account JWT (RS256, scope `https://www.googleapis.com/auth/firebase.messaging`)
  exchanged at the credentials' `token_uri` for an OAuth2 access token, cached until a minute before it expires and
  shared by every job; `POST https://fcm.googleapis.com/v1/projects/<project>/messages:send` with `notification:
  {title, body}`, `data: {url, tag, severity}` and `android.priority: high` for a `high` notice. A 401 drops the
  cached token and tries once more.
- **Payload** (both): `{title, body, url, tag, severity}`, the shape `sw.js` reads. `title` is the notice title
  (≤ 80 runes), `body` its text cut to 300 runes, `url` the notice link when it is an `/app/` path else `/app/`,
  `tag` the event id (≤ 64 characters). Web Push messages must fit 4096 bytes encrypted (RFC 8030 §7.2), so the JSON
  is at most 3993 bytes (4096 − 86 header − 1 delimiter − 16 tag); FCM's limit is 4 KB. Truncation, in order: cut
  `body` (on a rune boundary, ending in "…") until it fits, then `title`; `url`, `tag` and `severity` are never cut.
  A notice's own limits (80 / 300 runes) make this rare: it matters for long multibyte texts.
- **Answers.**

| Answer | Kernel does |
| --- | --- |
| 2xx | delivered; `last_used_at` set, `failures` reset |
| Web Push 404 or 410 | the subscription is gone: the row is deleted |
| FCM `UNREGISTERED`, `SENDER_ID_MISMATCH`, or `INVALID_ARGUMENT` about the token | the token is dead: the row is deleted |
| 429, 5xx, timeout, connection error | retried in the job: at most 3 tries per device, backoff 1 s then 2 s (with jitter), or the `Retry-After` seconds or date when given; a `Retry-After` over 30 s ends the tries |
| any other 4xx (a bad VAPID key, 413) | refused: `failures` + 1 and `last_error` (the status and the service's code); the row is deleted at 5 consecutive refusals |
| egress refused (§4) | refused as above; the address is never dialled |

- The job ends `completed` with counts `{devices, sent, removed, failed}`. Only when every device failed with a
  retryable error does it fail and the queue retries it (`queue.retries`): nobody can get the same push twice from a
  retry. It audits `notify.push.sent` when anything was delivered and `notify.push.failed` when nothing was, with
  the counts, never an endpoint, token or payload.
- `/system/status` `capabilities.notify.push`: `{driver: "push" | "log", ok, webpush, fcm, enabled, error?,
  endpoint_hosts, sent_24h, failed_24h, devices}` (`devices` counts the org's subscriptions). Without configuration
  `driver` is `log`, `ok` false and `error` says which variables are missing.

### 4. Egress
- Web Push endpoints come from browsers, so from people: they are treated like a company connector's URLs (0033
  §2): **public addresses only**, whatever `RANGKA_CONNECTOR_EGRESS` says, with `RANGKA_CONNECTOR_EGRESS_ALLOW`
  still honoured. The check runs on the connection itself after DNS (a name that resolves to an internal address,
  or a redirect to one, is refused) and redirects are not followed.
- On subscribe the kernel also refuses up front: a scheme other than `https`, user info, a fragment, spaces or a
  backslash, an endpoint over 1024 bytes, a host not in the push-service list, and a host with any address the
  policy refuses (an IP literal is checked as its own address).
- The list (`RANGKA_PUSH_ENDPOINT_HOSTS`): by default the browsers' push services, matched as the host or a
  subdomain: `fcm.googleapis.com`, `updates.push.services.mozilla.com`, `push.services.mozilla.com`,
  `notify.windows.com`, `push.apple.com`. An operator can replace it (comma separated) or switch it off with `any`;
  it is checked on subscribe and again at send time. Why default on: a subscription is the only user-supplied URL
  the kernel POSTs to on its own schedule, every real browser uses one of these few services, and the list turns
  "public address" (still checked) into "a push service". A browser with another push service needs the operator to
  add it.
- FCM (`oauth2.googleapis.com` or the credentials' `token_uri`, `fcm.googleapis.com`) is operator configuration:
  it goes through the platform egress policy (`RANGKA_CONNECTOR_EGRESS`) like the OIDC upstream issuers.
- `p256dh` must be a valid uncompressed P-256 point, `auth` exactly 16 bytes; an FCM token 1–4096 printable ASCII
  characters; `label` at most 80 runes.

### 5. Web app
- `pwa.js` keeps the Rangka Cloud relay (0074 §6) for framed pages. A page that is not framed, has a registered
  worker, `PushManager` and `Notification`, and whose kernel answers `GET /api/v1/me/push` with `enabled` and
  `webpush.available`, uses the kernel instead: "off" → `requestPermission`, `pushManager.subscribe({userVisibleOnly:
  true, applicationServerKey})`, `POST /api/v1/me/push/devices` → "on"; "on" → `subscription.unsubscribe()` and
  `POST …/remove` → "off"; a denied permission is "blocked". The existing account-menu entries and toasts are used
  as they are.
- `sw.js` keeps its `push` and `notificationclick` handlers (the kernel sends the shape they read).
- Signing out does not unsubscribe (the browser keeps the subscription); the next person who subscribes that browser
  in that organisation takes it over (§2).

## Not in this contract
- Push for the built-in approval notices (`kernel.approval.*`) and for notices raised outside flows: they keep the
  inbox and mail. A later change can push by severity or by the person's choice per kind.
- Per-person push preferences per kind (as mail has in 0066 §4.2).
- APNs directly (iOS native apps use FCM; installed PWAs on iOS 16.4+ use Web Push through `push.apple.com`).
- Valkey and SMS (issue #394 items 1 and 3).

## Consequences
- Operators who want push run `rangka push keys`, set the `RANGKA_VAPID_*` variables (and `RANGKA_FCM_CREDENTIALS`
  for native apps) and restart. Nothing changes for kernels without them.
- App authors keep writing `channel: push`; it starts reaching phones where the operator configured push.
- rangka-cloud may keep its own push through the frame; a hosted kernel with the variables set would also push
  directly to browsers that subscribe outside the frame.

## As built (28 Nov 2026, branch feat/push-notifications)

- `kernel/internal/push`: `Config`/`FromEnv` (the variables of §1), `Secret` (masks for every verb, `%#v`, JSON and
  nesting; `Config`, `Service` and the VAPID and FCM holders print without keys), `Encrypt` (RFC 8291, tested
  against the RFC's Appendix A vector: header, ciphertext and the user agent's decryption), the VAPID JWT (ES256,
  r||s), the FCM service-account flow (RS256 assertion, token cached until a minute before expiry, one retry on
  401), `Payload` (the truncation of §3, measured on the JSON so escaped characters count), `CheckEndpoint`,
  `CheckToken` and `Service.Send` (the answers table of §3; 3 tries, 1 s and 2 s backoff with up to 25 % jitter,
  `Retry-After` as seconds or an HTTP date, over 30 s ends the tries). Standard library only: no Web Push library
  was added (`webpush-go` is MIT but sporadically maintained, and the code it would replace is small and now
  vector-tested).
- FCM `INVALID_ARGUMENT` deletes the token only when a field violation names `message.token` or the message mentions
  "registration token"; other `INVALID_ARGUMENT` answers (a bad payload) count as refusals.
- `connectors.Egress.Strict()` (the company-connector policy: public only, the platform allow-list kept) and
  `Egress.Guard(client)`. Web Push uses `Strict().Guard` with redirects off; FCM uses the platform policy. An egress
  refusal is final (no retry) and counts as a refusal of that device.
- `rk_push_subscriptions` (§2) in `store/system.sql`; `store.SavePushSubscription` serialises a member's saves
  with an advisory lock so two at once cannot pass the cap. The table has `org_id`, so it is in org and
  whole-database backups like the other member tables: endpoints and browser keys are the browser's, not the
  operator's credentials, and a restore on a kernel with other VAPID keys loses them after five refused sends.
- Engine: `notify` with `channel: push` and push on (`Notices.Push` from the environment, `engine.PushSiteOn` from
  `system.rk`) passes a tally to the notice; `op.notice` queues `notice_push` per newly told member (so the
  0066 dedupe, read check, outlet narrowing and rate cap apply), at most `engine.PushMaxRecipients` = 50, the rest
  counted in the step's `push_skipped`. A step whose notice has no valid kind or nobody to tell queues nothing
  (`driver: push`, no `jobs`). Job attempts: 4.
- Server: `newPush` builds the service at start and logs a transport that stays off and why; `runNoticePushJob`
  sends to at most 4 devices at once; results update `last_used_at`, delete gone rows, count refusals
  (`store.PushRemoveAfter` = 5). The job result is `{devices, sent, removed, refused, failed}`; audit data adds
  `codes` (outcome:status-or-code counts) and never an endpoint, token, title or text. An all-gone job is not
  audited (only cleanup happened).
- API as §2, plus `ResetPushLimiter` for tests. The subscribe bucket is in process memory (as the portal's): under
  several processes each has its own. The bucket is taken before the endpoint checks, so probing costs the same as
  subscribing; the kind and label checks come first.
- Status: `capabilities.notify.push` `{driver, ok, webpush, fcm, enabled, error?, endpoint_hosts ("any" or the
  list), devices, sent_24h, failed_24h}`.
- CLI: `rangka push keys`; `serve` registers `RANGKA_VAPID_PRIVATE_KEY` and `RANGKA_FCM_CREDENTIALS` values with the
  log redactor (a credentials file's content is never logged; its path is redacted as a precaution).
- Web: `pwa.js` native path (§5) with `vapidKey`, `subscriptionBody`, `deviceLabel` unit-tested; `api.js`
  `pushInfo`, `pushSubscribe`, `pushRemove`; `shell.js` passes the api to `pwa.start`. A framed page keeps the
  relay. `sw.js` unchanged apart from comments.
- Not changed: `schema/0.5/system.json` (`notify.push` keeps `driver: fcm | log`, `project`, `credentials`; the last
  two are never read and `serve` logs a warning when set), so the Go and Python validators are untouched.
- Tests: `internal/push` (vector, round trip, VAPID verify, masking for every verb, config, truncation, endpoint
  checks, Web Push and FCM against TLS fakes: retries, Retry-After, dead tokens, 401 refresh, egress refusal),
  `internal/connectors` (`TestEgressStrictGuard`), `cmd/rangka` (`TestPushKeys`), `internal/server`
  (`TestNotifyPushReachesDevices`, `TestPushDeviceIsolation`, `TestPushSubscribeChecks`, `TestPushNotConfigured`).
