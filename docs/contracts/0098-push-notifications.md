# 0098: Push notifications (Web Push and FCM) with per-device subscriptions

Status: proposed, built (28 Nov 2026, fix rounds 1 to 3; see "As built") · Owner: rangka-os (kernel, web app) · Affects: operators (environment), app and site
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
| `RANGKA_FCM_PAYLOAD` | `minimal` (default): FCM messages carry the title and the link only; `full` adds the text (§3) |

- Web Push is available when the three VAPID variables are set and the key pair matches; FCM when the credentials
  parse (`client_email`, an RSA `private_key`, a project). Either can be on alone.
- Values are cleaned of surrounding whitespace, one pair of quotes (env files that keep them) and a byte order mark;
  `RANGKA_FCM_CREDENTIALS` may also be base64 of the JSON. A bad value (a key that is not on the curve, a public key
  that does not match the private key, unparseable credentials, an unreadable file) is logged at start and only that
  transport stays off; the other one keeps working and the kernel still starts. **No message ever quotes a value or a
  path**: it names the variable and the kind of problem ("RANGKA_FCM_CREDENTIALS: not a readable file and not
  JSON"). `/system/status` (read by every member and by the assistant's `rangka_system_status`) shows only `not
  configured` or `misconfigured: see the server log`. Nothing crashes on a
  missing configuration: `notify` steps with `channel: push` stay on the log driver and the status says why.
- `rangka push keys` prints a new VAPID key pair as the two `RANGKA_VAPID_*` lines (the operator's terminal, the
  same as `rangka keygen`). Rotating the pair invalidates every Web Push subscription (push services refuse the new
  key for old subscriptions). Each subscription records a fingerprint of the key it was made with (`vapid_key`), so
  the kernel never sends to one made with another key: it deletes it before a send and at the browser's next check,
  which answers `stale`, and the menu offers "Nyalakan notifikasi" again. Every replica of a kernel must run with
  the same pair: restart them together when rotating, because a replica with the other key deletes the
  subscriptions made with its neighbour's key at the next check or send. Rolling a rotation back does not bring
  back the rows deleted in between: those browsers subscribe again too.
- Secrets never print: the private key and the service account key are held in a `push.Secret` that masks for
  every fmt verb, `%#v`, nesting and JSON (the model is 0097's `s3.Secret`); errors carry only status codes and the
  push service's error code; the log redactor knows the private key, the credentials JSON and its PEM, also when
  they were read from a file.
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
  failing_since timestamptz,                   -- the first of them
  last_error   text not null default '',
  session_id   text references rk_sessions (id) on delete cascade,  -- the credential that registered or
  token_id     bigint references rk_tokens (id) on delete cascade,  -- last confirmed it (exactly one is set)
  vapid_key    text not null default '',       -- webpush: fingerprint of the VAPID key it was made with
  foreign key (org_id, user_id) references rk_members (org_id, user_id) on delete cascade,
  unique (org_id, key_hash),
  constraint rk_push_subscriptions_credential check ((session_id is null) <> (token_id is null))
);
```

- **A device follows its credential.** Only a person's own browser session or an unscoped personal API token
  registers a device; PIN sessions and sessions on a paired (shared) device, system sessions, OIDC access tokens
  (no revocable row in the kernel), the assistant and dev-open get `403 push_credential`. Signing out of that
  session, deleting that token, and revoking the member's sessions and tokens (0043 §4) delete the device. A role,
  outlet or membership change revokes them, so it removes the person's devices too: they turn push on again. A new
  password removes the person's devices in every organisation: `rangka user add --reset-password` (which leaves
  the sessions and tokens themselves alone) and a password set with a sign-in link (which sets only the first
  password of an account no other organisation holds, so there is rarely a device to remove). A password change
  (0099 §6) removes them too, except the device of the session that made the change, which stays signed in. A
  two-factor reset (0100 §7, by an owner or `rangka user`) removes every device of the account, those of personal
  tokens included. Each of these audits `push.unsubscribed` (target `push/password`, data `{removed, user}`) in
  each organisation that had devices; the actor is `system` for the CLI, the owner for a reset and the person for
  the link and the change.
- **Grace after expiry.** A session lasts a fixed `auth.session_ttl` (24 hours by default), so a device keeps
  receiving for a while after its credential expires: a Web Push subscription for 3 days, an FCM device for 7.
  Past that it gets nothing (and no job is queued for it). The web app re-attaches its subscription to the
  current session each time it opens (`…/devices/check`), so a person who uses the app keeps getting pushes.
- **A shared browser.** A browser holds one subscription for the kernel's origin. When someone else's check
  presents that endpoint, the browser is now theirs, and the previous person's notices stop at the next person's
  sign-in, also when the previous session expired without "Keluar". Only a caller that may register a device
  (above) ends other people's rows:
  - in the caller's organisation, every other person's row for that endpoint or token (`POST …/devices` would move
    it to the caller anyway);
  - in other organisations, only Web Push rows whose stored `auth` secret equals the `auth` the check sends
    (compared in constant time). The secret is 16 random bytes that only that browser and the kernel know, so it
    proves the caller holds the same browser; the endpoint alone does not end another organisation's row.
  - An FCM token never ends another organisation's row: an app instance registers its token with every backend it
    talks to, and SDKs and crash logs record it, so holding one proves little. A phone is rarely shared anyway.
  - Each removal is audited as `push.unsubscribed` (target `push/shared`; actor the caller in the caller's
    organisation, `system` in the others), and the server log names the caller's user id and organisation with
    the per-organisation counts.

- Scoped to the member: removing the membership (`rangka user remove`, 0043 revocation) or the user deletes the
  rows by the foreign key. RLS like the model tables (0010 §4).
- `(org_id, key_hash)` is unique: the same browser subscribing again in the same organisation updates its row, and
  when another member of that organisation subscribes the same browser (a shared tablet) the row moves to them, so
  one device never gets two people's notices. A person who is a member of two organisations has one row per
  organisation.
- Push devices are in no backup archive, org or whole database (0060). Only this kernel's VAPID keys can send to
  them, and their session may have switched to another organisation (or the ruang coba, 0052), so a restore could
  not load them. After a restore browsers subscribe again from the menu. An archive written before this rule that
  holds them is restored without them.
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
- `POST /api/v1/me/push/devices/check` `{endpoint, auth?}` or `{token}` → `{mine, expired, stale}`. `auth` is the
  subscription's `keys.auth` (base64url), the proof for the shared-browser rule above. Other people's rows are
  ended as that rule says. When the row is the caller's (and the caller may register), it is re-attached to the
  caller's credential; an unscoped token's check re-attaches only a device already tied to a token, never a
  session's device. `mine`: the caller's row exists and a push goes to it now (its credential within its grace,
  its transport on, made with the current key). `expired`: the row exists but nothing goes to it (a token or PIN
  client must not show "on" then). `stale`: the caller's row was made with another VAPID key and was deleted.
- A subscribe or a check whose session or token goes away during the request (a sign-out racing it) gets `401
  unauthenticated`.
- `POST /api/v1/me/push/devices/remove` `{endpoint}` or `{token}` → `{removed: n}`: the browser forgets its own
  subscription without knowing the id (sign-out, "Matikan notifikasi").
- Subscribing a new device is rate limited per member: a burst of 10, then one a minute; past it `429` with
  `Retry-After`. Re-registering a device the member already holds is free.
- Every refused endpoint gets the same `bad_endpoint` message (no DNS oracle).
- Audit: `push.subscribed` and `push.unsubscribed` with the device id and kind, never the endpoint or token.

### 3. Delivery
- A `notify` step with `channel: push` puts the notice in the inbox as before (0066). Each member who gets the
  notice (the same recipients: owner, roles, member addresses, outlet narrowing, the record read check, the dedupe
  id and the 60 per minute cap of 0066) also gets one `notice_push` job, queued in the flow's transaction (unique
  key `notice_push:<org>:<event id>:<user>`), when push is enabled (§1). A rerun with the same `id` pushes nobody
  twice. At most 50 members are pushed per notice; the rest still have the inbox, and the step's audit entry counts
  them (`push_skipped`).
- The step's `notifications[]` entry says `driver: push` with the queued `jobs`, or `driver: log` when push is off.
- The job loads that member's deliverable devices in that organisation at send time (at most 10) and sends to each:
  credential within its grace (§2), transport on, and for Web Push made with the current VAPID key. Devices of a
  transport that is off are skipped (neither retried nor counted); Web Push rows made with another key are
  deleted first.
- **Web Push** (RFC 8030): `POST <endpoint>` with `TTL: 86400`, `Urgency: high` for a `high` notice else `normal`,
  `Topic` (the event id hashed to 32 base64url characters, so a newer push of the same notice replaces an
  undelivered one), `Content-Encoding: aes128gcm` and the payload encrypted per RFC 8291 (ECDH P-256 + HKDF-SHA256,
  AES-128-GCM, one record, a fresh key and salt per message), `Authorization: vapid t=<JWT>, k=<public key>` (RFC
  8292: ES256, `aud` the endpoint's origin, `exp` 12 hours, `sub` the subject).
- **FCM** (HTTP v1): FCM messages are readable by Google (unlike Web Push, which is encrypted end to end), so by
  default they carry the title and the link only (`RANGKA_FCM_PAYLOAD=minimal`); `full` adds the text. The link
  names the record (`/app/#/r/<model>/<name>`). A service-account JWT (RS256, scope `https://www.googleapis.com/auth/firebase.messaging`)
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
| FCM `UNREGISTERED`, `SENDER_ID_MISMATCH`, or `INVALID_ARGUMENT` naming the token | the token is dead: the row is deleted |
| 429, 5xx, timeout, connection error | retried in the job: at most 3 tries per device, backoff 1 s then 2 s (with jitter), or the `Retry-After` seconds or date when given; a `Retry-After` over 30 s ends the tries |
| Web Push 401 or 403 (code `vapid_refused`) | refused, as the next row, with one rule more (below): several members seeing it is the kernel's fault |
| Web Push 400, 413 and other 4xx about the endpoint; bad keys; egress refused with `RANGKA_PUSH_ENDPOINT_HOSTS=any` (§4, never dialled) | refused: `failures` + 1 and `last_error`, once per notice (on the job's first attempt, not on its retries); the row is deleted at 5 consecutive refusals once they span at least 24 hours since the first |
| the kernel's side: the transport is off, the host was taken off the list, the egress policy refuses a listed push service or FCM (its DNS answer or the policy changed), the FCM token endpoint refuses the service account, FCM 401 twice, 403, a bare 404 (a wrong project), `INVALID_ARGUMENT` about the payload | **unavailable**: the device is not touched; the transport is marked unhealthy in the status until a delivery on it succeeds (a Web Push 4xx never does: it is one subscription's answer), and the server log says why |

- **Refused VAPID authorization.** RFC 8292 (§2, §4.2) lets a push service answer 403 for any invalid VAPID JWT:
  a bad signature, an expired `exp` or one more than 24 hours ahead, a wrong `aud`, or a subscription made with
  another key. Mozilla answers 401 for the same. Rows made with an older key of this kernel are never sent to (§1),
  so a 401 or 403 is either a client that registered someone else's subscription or the kernel's own JWT (a clock
  off by hours, a subject a service rejects, a signing fault). The device cannot tell which, so:
  - it is a refusal, never `gone`;
  - it is counted per push service, by the endpoint's host: when subscriptions of 2 distinct members on one host
    answer 401 or 403 within an hour, that host is down. A JWT fault can be one service's (Apple rejects a subject
    that Google and Mozilla accept), so another host delivering changes nothing for it. While any host is down,
    `webpush_healthy` is false; which hosts are down is said only in the server log (with what to check: the
    server clock and `RANGKA_VAPID_SUBJECT`), never to members. A host's log lines are at most one per 10 minutes.
  - While a host is down, these answers count against no device on it. The first delivery that succeeds to that
    host clears it and starts its count over. One member, whatever subscriptions they register, can never mark a
    host down. Distinct members, not organisations: most kernels hold one organisation, so two members of it are
    the smallest sign that is not one person; two accounts can therefore flip one host's health (no device is lost).
  - With fewer than 2 members on a host getting notices, the 24-hour span of the five refusals keeps the devices
    for at least a day.
- The job ends `completed` with counts `{devices, sent, removed, refused, failed, unavailable}`. When nothing was
  delivered and some device failed retryably or was unavailable, the job fails and the queue retries it (with the
  push service's longest `Retry-After` when one was given): nobody can get the same push twice from a retry. A
  member without a deliverable device gets no job. It audits `notify.push.sent` when anything was delivered and `notify.push.failed` when nothing was, with
  the counts, never an endpoint, token or payload.
- `/system/status` `capabilities.notify.push`: `{driver: "push" | "log", ok, webpush, fcm, webpush_healthy,
  fcm_healthy, enabled, error?, endpoint_hosts, sent_24h, failed_24h, devices}` (`devices` counts the org's
  subscriptions). Without configuration `driver` is `log`, `ok` false and `error` is `not configured` or
  `misconfigured: see the server log`.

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
  it is checked on subscribe and again at send time. The port must be 443 (or absent) unless an entry names
  `host:port` exactly, `any` included. Why default on: a subscription is the only user-supplied URL
  the kernel POSTs to on its own schedule, every real browser uses one of these few services, and the list turns
  "public address" (still checked) into "a push service". A browser with another push service needs the operator to
  add it. With `any`, members can make the kernel POST (encrypted bodies) to any public host on port 443, and to the
  private ranges the operator put in `RANGKA_CONNECTOR_EGRESS_ALLOW`: keep that list narrow on a kernel with `any`.
- The VAPID `aud` is the endpoint's serialized origin (lower-case host, no default port).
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
- The menu shows "on" only when `…/devices/check` says the browser's subscription is this person's in this
  organisation (a shared browser someone else subscribed shows "off").
- Signing out removes the subscription from the kernel and unsubscribes the browser before the session ends.
- Pengaturan › Notifikasi lists the person's devices (label, push service or app, last delivery, failing) with
  "Hapus".
- `sw.js` keeps its `push` and `notificationclick` handlers (the kernel sends the shape they read); the kernel also
  resolves links in Go, so only `/app/` paths after dot segments are sent.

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
  "registration token"; other `INVALID_ARGUMENT` answers (a bad payload) are `unavailable` (the table in §3).
- `connectors.Egress.Strict()` (the company-connector policy: public only, the platform allow-list kept) and
  `Egress.Guard(client)`. Web Push uses `Strict().Guard` with redirects off; FCM uses the platform policy. An egress
  refusal is final (no retry). It counts as a refusal of the device only for Web Push with
  `RANGKA_PUSH_ENDPOINT_HOSTS=any`; with the host list, and always for FCM, it is `unavailable` (fix round 2, N2).
- `rk_push_subscriptions` (§2) in `store/system.sql`; `store.SavePushSubscription` serialises a member's saves
  with an advisory lock so two at once cannot pass the cap. The table is in no backup archive (§2; fix round 2, N1).
- Engine: `notify` with `channel: push` and push on (`Notices.Push` from the environment, `engine.PushSiteOn` from
  `system.rk`) passes a tally to the notice; `op.notice` queues `notice_push` per newly told member (so the
  0066 dedupe, read check, outlet narrowing and rate cap apply), at most `engine.PushMaxRecipients` = 50, the rest
  counted in the step's `push_skipped`. A step whose notice has no valid kind or nobody to tell queues nothing
  (`driver: push`, no `jobs`). Job attempts: 4.
- Server: `newPush` builds the service at start and logs a transport that stays off and why; `runNoticePushJob`
  sends to at most 4 devices at once; results update `last_used_at`, delete gone rows, count refusals
  (`store.PushRemoveAfter` = 5). The job result is `{devices, sent, removed, refused, failed, unavailable}`; audit data adds
  `codes` (outcome:status-or-code counts) and never an endpoint, token, title or text. An all-gone job is not
  audited (only cleanup happened).
- API as §2, plus `ResetPushLimiter` for tests. The subscribe bucket is in process memory (as the portal's): under
  several processes each has its own. The bucket is taken before the endpoint checks, so probing costs the same as
  subscribing; the kind and label checks come first.
- Status: `capabilities.notify.push` `{driver, ok, webpush, fcm, webpush_healthy, fcm_healthy, enabled, error?,
  endpoint_hosts ("any" or the list), devices, sent_24h, failed_24h}`.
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

### Fix round 1 (security review, 28 Nov 2026)

- H1: `FromEnv` never echoes a value or a path (quoted, BOM-prefixed and base64 values accepted; a non-path value is
  "not a readable file and not JSON"); `/system/status` shows a fixed text; tested for every misparse path against
  `FromEnv`, `Problem`, the status JSON and MCP `rangka_system_status`.
- M1, M2: the `unavailable` outcome for the kernel's own failures (table in §3); a bare FCM 404 is one of them.
  Per-transport health in the status, detail in the log.
- M3: devices tied to `rk_sessions` / `rk_tokens` by foreign keys with cascade; the 30-day grace after expiry (3 and 7 days since fix round 2);
  sign-in link passwords delete a person's devices (under row-level security, those of the link's organisation);
  `push_credential` for PIN, paired-device, system, OIDC and scoped principals; the devices list in Pengaturan ›
  Notifikasi.
- M4: sign-out removes and unsubscribes; `…/devices/check` before showing "on".
- L1 per-transport problems; L2 retry while anything may still be delivered, `Retry-After` at queue level; L3 no
  job without a device; L4 serialized `aud`, port 443 unless listed; L5 file-read keys registered with the redactor.
- I1 `RANGKA_FCM_PAYLOAD` (default minimal); I2 documented next to `any`; I3 one `bad_endpoint` message; I4 links
  resolved in Go (`/app/%2e%2e/x` becomes `/app/`).
- Not changed (pre-existing on main, listed in the report): `/api/v1/system/jobs` shows job args (the notice title
  and text of `notice_mail` and `notice_push` jobs) to members; `Egress.Allowed` misses a few special ranges.

### Fix round 2 (re-review, 29 Nov 2026)

- N1: push devices are in no backup archive (`backup.neverTables`, listed in the manifest's `excluded`); restore
  skips them in an older archive. Tests: a device whose session switched into a sandbox org, in an org and a whole
  archive; an older archive holding such a device.
- N2: an egress refusal of FCM or of a listed push service is `unavailable`; a refusal counts once per notice.
- N3: `vapid_key` fingerprint (stale rows deleted at the check and before a send, `stale` in the check answer); Web
  Push 403 is gone and 401 refused, neither marks the transport unhealthy (both refused since fix round 3, R1); devices of a transport that is off are
  skipped; the grace, the transports and the key apply to the "no job without a device" test too.
- N4: the check deletes other people's rows for the browser in every organisation; the grace is 3 days for Web Push
  and 7 for FCM (was 30).
- N5: `rangka user add --reset-password` deletes the person's devices (sessions and tokens stay, as before). The
  sign-in link path is tested too.
- N6: a token's check never moves a session's device; a subscribe racing a sign-out is `401`; the credential check
  constraint is named and added on older databases (rows without a credential are deleted); the FCM credentials'
  `type` is never echoed; role and outlet changes removing devices is written in §2.
- N7: this contract's answers, egress, backup and job-result text match the code.

### Fix round 3 (re-review 2, 29 Nov 2026)

- R1: Web Push 401 and 403 are `refused` (`vapid_refused`), never `gone`. `Service.NoteVAPIDRefused` marks Web Push
  unhealthy at 2 distinct members within an hour and logs what to check; while that holds, those refusals strike
  no device. Five refusals delete a row only once they span 24 hours (`failing_since`).
- R2: the check takes `auth`; other organisations' rows end only for Web Push with a matching `auth` (constant
  time), never for FCM; only callers that may register end rows; the server log names the caller.
- R3: `mine` uses the deliverable condition; `expired` when the row exists but nothing goes to it.
- R4: a check racing a sign-out is `401`, like subscribe; both tested at the API.
- R5: replicas rotate keys together; a rollback does not restore deleted rows (§1).
- R6: password resets audit `push.unsubscribed` per organisation (§2).
- R7: the credential check is still dropped and re-added at each start (the start already locks the table).

### Minors after re-review 3 (29 Nov 2026)

- S1: refused-VAPID health is per push-service host (`push.HostKey`): counted, marked down and cleared per host;
  strikes pause only for devices on a down host; `webpush_healthy` is false while any host is down; the hosts are
  named in the server log only.
- S2: those log lines are at most one per host per 10 minutes; the count stays distinct members (§3 says why).
- S3: the down state is set in the same lock section as the counting.
