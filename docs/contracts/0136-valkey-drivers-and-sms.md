# 0136 Valkey cache and realtime drivers, and SMS through a connector

Status: implemented in rangka-os (2026-12-10) · Owner of the change: rangka-os (kernel cache, realtime and engine,
schema, status, web app, Console) · Affects: operators (environment), app and site flows (`notify` with
`channel: sms`, message files with `channel: sms`), rangka-connectors (SMS actions such as `zenziva.send_sms` and
`twilio.sms_send` are what `notify.sms.call` names), rangka-cloud (nothing changes unless it runs several replicas
of a kernel) · Builds on: 0002 (connector runtime), 0017 (platform variables, secrets), 0066 (notices), 0097 (operator
configuration in the environment), 0098 (push), 0116 §10 (WhatsApp through a connector action) · Issue:
rangka-os/rangka-os#394 (epic #339)

## Context

- **The Valkey drivers are schema enums with no code.** `system.rk` has had `cache.driver: valkey` (with `url` and
  `fallback`) and `realtime.driver: valkey` since 0.4. The cache's Valkey driver was a stub that cached nothing and
  reported itself not ready; `realtime.driver` was only echoed in the status.
- **Two kernel replicas do not share their cache.** The dashboards cache (`cache: 5m`) lives in each process. A write
  on replica A drops A's entries; replica B keeps serving its own for the dashboard's whole TTL.
- **Realtime already crosses instances, one Postgres connection each.** Every instance holds a `LISTEN rk_events`
  connection, so a write on any instance reaches every stream. With many replicas that is one idle connection per
  replica on the database, and connection poolers in transaction mode (PgBouncer) cannot carry `LISTEN` at all.
- **Push is done** (0098: Web Push and FCM for `channel: push`, per-device subscriptions). Issue #394 item 2 is
  satisfied by it; this contract changes nothing there (see Decisions 9).
- **SMS has a schema block and no code.** `notify.sms` (`driver: log | twilio | zenziva`, `api_key`) is never read;
  `channel: sms` is not even a valid flow channel. A business whose customers do not use WhatsApp cannot reach their
  phones.

## Decision

### 1. Configuration: the operator's environment

As for S3 (0097 §1) and push (0098 §1), which drivers run is the operator's decision, read by `rangka serve` from
its environment, not a `system.rk` setting: how many replicas run and where their shared services are is an
installation's shape, `RANGKA_*` is a platform prefix `system.rk` may never read (0017 §2), and on a hosted kernel the
company that controls `system.rk` must not point the kernel at another server.

| Variable | Meaning |
| --- | --- |
| `RANGKA_CACHE_DRIVER` | `memory` (default) or `valkey` |
| `RANGKA_REALTIME_DRIVER` | `postgres` (default) or `valkey` |
| `RANGKA_VALKEY_URL` | `redis://`, `rediss://`, `valkey://` or `valkeys://` `[user[:password]@]host[:port][/db]`; the `s` schemes use TLS. `RANGKA_VALKEY_URL_FILE` reads it from a file instead |
| `RANGKA_VALKEY_PREFIX` | the start of every key and channel, default `rangka:` (1 to 64 of `A-Za-z0-9_.:-`), so one Valkey can serve several installations or other software |
| `RANGKA_VALKEY_CA_FILE` | PEM certificates trusted besides the system roots (a private Valkey with its own CA) |

- Without the variables nothing changes: memory cache, Postgres `LISTEN` on every instance.
- An unknown driver value, or `valkey` without a usable URL, stops the start with a message that names the variable
  and the problem, never the value (it can hold the password). A Valkey that does not answer at start does not:
  the cache falls back (§2) and realtime keeps reconnecting (§3).
- `RANGKA_VALKEY_URL` without either driver set to `valkey` is logged as unused.
- `system.rk` keeps its keys with a narrower meaning: `cache.driver: valkey` and `realtime.driver: valkey` state that
  the site expects Valkey; without the matching variable the start logs a warning and keeps the default (a lost
  cache or a Postgres fan-out is slower, never wrong, unlike files on the wrong disk in 0097). `cache.url` is never
  read (a warning says so). `cache.fallback` (`memory`, the default, or `none`) and `cache.max_mb` keep their meaning.
- The password is held in a `valkey.Secret` that masks for every fmt verb and JSON, and is registered with the log
  redactor at start. No error carries the URL.

### 2. Cache on Valkey

- One shared cache for every instance, keys under `<prefix>cache:`. A value set on one instance is read by every
  other; `Delete` and `DeletePrefix` on one drop the entries for all.
- **Values keep their Go types.** Each value is stored as typed JSON: every node is `[type, data]`, so `int`,
  `int64` and `float64` stay apart, a named map type (`meta.Label`) stays named, and an empty slice stays empty
  (`[]` and `null` differ in the API). Only registered types are stored: scalars, `time.Time`, and the maps with
  string keys and slices a package names with `cache.Register` (the cache registers the plain JSON-like shapes; the
  engine registers `meta.Label` for dashboards). A value with anything else (a struct, a pointer, a function, NaN)
  is not cached and is counted in `skipped`; the result is computed again next time.
- **Invalidation by generation, not by scanning.** Every key reads the generations of its scopes: the root and its
  first three `:`-terminated prefixes (`dash:`, `dash:<org>:`, `dash:<org>:<name>:`). The stored key is
  `<prefix>cache:c:` + a hash of those generations and the key. `DeletePrefix(p)` increments the generation of the
  longest such prefix of `p` (the root when there is none), so every entry under `p` becomes unreachable in one
  command; a prefix that does not end at a `:` or goes deeper drops a wider scope, never a narrower one. Old entries
  expire with their TTL. A write therefore costs one `INCR`, whatever the size of the cache.
- Entries without a TTL get one hour (`MaxTTL`); an encoded value over 8 MiB is not stored.
- Each operation has 500 ms. A failed one marks Valkey down for 5 s: meanwhile the fallback serves (`memory`: a
  per-instance memory cache, `none`: nothing is cached), and the next operation after the 5 s tries Valkey again.
  When Valkey answers again the memory fallback is cleared, since the other instances' writes did not reach it.
- `/system/status` `capabilities.cache`: `{driver: "valkey", ok, hits, misses, keys, fallback, skipped, error?}`.
  `keys` counts the fallback's entries while it serves (Valkey's keyspace is not counted); `error` is the fixed text
  `unreachable: see the server log`, never an address. The log says what failed.

### 3. Realtime fan-out through Valkey

- Events still start in Postgres: `NOTIFY rk_events` inside the writing transaction (and the session and token
  triggers of 0114 §4), so an event leaves on commit only, as today.
- **One relay per database.** Each instance tries `pg_try_advisory_lock` on a dedicated connection (the key is
  `hashtextextended('rangka:realtime_relay', 136)`); the instance that holds it `LISTEN`s on `rk_events` and
  `PUBLISH`es each payload to the channel `<prefix>events`. The lock is a session lock: when the relay's process or
  connection ends, another instance takes it within 2 seconds.
- **Every instance subscribes** to `<prefix>events` (the relay too) and hands each message to its own SSE streams,
  where the per-event checks of 0066 and 0114 apply unchanged (org, models, record read rights, the stream's
  credential). A message that is not an event or is over 64 KiB is ignored.
- The subscriber connection sends `PING` every 10 s; no answer within three intervals ends it, and both the
  subscription and the relay reconnect every 2 s until the server stops.
- `/system/status` `capabilities.realtime`: `driver` is the driver in use (`valkey` or `postgres`), `ok` whether this
  instance is subscribed (valkey) or listening (postgres), and with valkey `relay`: whether this instance is the relay.
- Request-only kernels (0040) run no hub, as before.

### 4. SMS through a connector action

`system.rk`, next to `notify.whatsapp` (0116 §10):

```yaml
notify:
  sms:
    call: zenziva.send_sms    # a connector action
    to: to                    # the action's input that takes the phone number (default to)
    text: text                # the action's input that takes the text (default text)
    ref: message_ref          # optional: the action's input that takes a message id
```

- Flows and message files get `channel: sms`. A `sms` step puts the notice in the inbox of the members it names, as
  every channel does (0066), and with `notify.sms.call` set (and `enabled` not `false`) queues one `call` job per
  phone number among its recipients: the same job a `call:` step queues (retries, idempotency, environment pinning,
  0017 §6). Recipients resolve as for WhatsApp (0116 §4: a field, a link path, a variable); values that are no phone
  number (8 to 15 digits, `+`, spaces, dots, dashes and brackets allowed) are dropped and counted.
- **`ref`** (also accepted by `notify.whatsapp`): the kernel fills it with a message id, 32 hex characters derived
  from the organisation, the flow, the channel, the step's `id:` (or, without one, the run and the step) and the
  number. The same message to the same number always has the same id; an action whose `idempotency` reads that input
  (as `zenziva.send_sms` does with `message_ref` and `twilio.sms_send` with `idempotency_key`) queues and sends it
  once, also when the flow runs again with the same step `id:`.
- Without `call` the step stays on the log driver: the audit entry `notify.sms` and a log line, as WhatsApp without
  `call`. The audit entry says `driver: connector`, the queued `jobs`, and how many values were dropped.
- A connector the kernel cannot resolve fails the step, as for WhatsApp.
- `notify.sms.driver` (`twilio`, `zenziva`) and `api_key` are never read: the connector holds the provider's
  credentials (0017). `serve` logs a warning when they are set.
- `/system/status` `capabilities.notify.sms` and `whatsapp` (which so far reported `connector:<name>` from the
  `connector` key, also when no `call` sent anything, and `log` when only `call` was set): `{driver: "connector",
  call, connector, enabled}` with `call`, else `{driver: "log", enabled}`.
- The connector `call` names counts as used by the site (the installed-connectors list), as `connector` does.
- Plans may list the capability `notify_sms` (features.json), next to `notify_whatsapp`.
- Scheduled deliveries (0121) take `channel: sms` too, text only like WhatsApp (see "Beside waves 1-8").

## Decisions

Made while implementing, with the option most consistent with the existing contracts:

1. **A minimal RESP2 client in the kernel, no new module** (`internal/valkey`, about 400 lines): the commands used are
   `AUTH`, `SELECT`, `PING`, `GET`, `SET … PX`, `MGET`, `DEL`, `INCR`, `PUBLISH` and `SUBSCRIBE`. The Go clients
   (go-redis, valkey-go) bring cluster, sentinel, RESP3 and client-side caching the kernel does not use, and 0097 and
   0098 set the precedent of small, tested standard-library clients for operator services. The reader bounds what a
   server can make it allocate (64 MiB per bulk string, 2^20 array elements, 8 levels).
2. **The environment chooses, per capability** (`RANGKA_CACHE_DRIVER`, `RANGKA_REALTIME_DRIVER`), following
   `RANGKA_FILES_DRIVER` (0097): an operator can move realtime first, and `RANGKA_VALKEY_URL` alone changes nothing.
3. **`system.rk` `driver: valkey` without the environment warns instead of stopping the start**, unlike `files.driver:
   s3` (0097 §1): a cache in memory or realtime on Postgres is slower, never wrong.
4. **Typed JSON for cached values, not gob or plain JSON.** Plain JSON turns `int64` into `float64` and
   `store.Record` rows into plain maps; gob drops empty slices (an empty `items` list would come back `null`). The
   export and the PDF read cached dashboards with type assertions, so the value must come back exactly as stored; the
   engine test compares a dashboard served from Valkey with the computed one with `reflect.DeepEqual`.
5. **Generations instead of `SCAN` for `DeletePrefix`**: every committed write drops its org's dashboards, so the
   invalidation must not grow with the keyspace. A race that cannot be closed without a server-side script remains
   across instances: an instance that computed a dashboard from rows read before another instance's write and stores
   it after that write's `INCR` serves it until its TTL. The dashboard's `cache:` is the author's freshness tolerance;
   within one instance the engine's generation check (card t_0214482d A1) still closes the race.
6. **Postgres stays the source of events, one relay moves them** (rather than each writer publishing to Valkey):
   events are sent inside transactions and by triggers, and only `NOTIFY` delivers exactly the committed ones. One
   relay keeps their order and sends each once.
7. **Valkey is trusted operator infrastructure**, like the database: messages on the channel are not signed. Anyone
   who can publish on it can send events to open screens (they carry record names and, for notices, the inbox item),
   so the Valkey must be private to the installation (a password, TLS with `rediss://`, a private network). The
   connector egress policy does not apply to the Valkey URL, as it does not to S3 (0097 §2).
8. **SMS reuses the connector call job** of WhatsApp (0116 §10) instead of kernel transports for Twilio and Zenziva:
   rangka-connectors already has `zenziva.send_sms`, `twilio.sms_send`, `vonage`, `infobip` and others, with their
   credentials in the connector vault (0017), so the schema's `driver: twilio | zenziva` and `api_key` would duplicate
   them with a literal-or-`${VAR}` key in `system.rk`. They are kept in the schema (never read) so existing files stay
   valid.
9. **Push needs nothing more.** 0098 delivers `channel: push` with Web Push and FCM to per-device subscriptions
   (`rk_push_subscriptions`), with its status, egress and tests; this contract leaves it as it is.
10. **`ref` is optional and also offered for WhatsApp**: the shared code fills it for both channels, and WhatsApp
    gateways have the same retry problem.
11. **SMS texts get no length check.** Providers split long messages (and bill per part); the step's text is whatever
    the template or the message file renders, as for WhatsApp.
12. **Tests run against an in-repo RESP server** (`internal/valkey/valkeytest`): the development machine and CI have no
    `valkey-server` or `redis-server` binary, and the fake implements exactly the commands above. The client's own
    tests also cover a server that sends malformed or oversized replies and one that stops answering.

## Limits

- Cache: 8 MiB per encoded value, 1 hour without a TTL, 500 ms per operation, 5 s on the fallback after a failure,
  three segments of a key with their own generation.
- Realtime: 64 KiB per message, one relay per database, reconnect every 2 s, `PING` every 10 s.
- Valkey connections: 8 idle connections kept per process, 5 s to connect, 3 s per command.
- SMS: phone numbers of 8 to 15 digits; one call job per distinct number per step.

## Consequences

- Several replicas behind a load balancer share one cache, and their realtime needs one Postgres listener instead of
  one per replica: set `RANGKA_CACHE_DRIVER=valkey`, `RANGKA_REALTIME_DRIVER=valkey` and `RANGKA_VALKEY_URL` on every
  replica.
- Sites that had `cache.driver: valkey` got no cache at all (the stub); they now get the memory cache with a warning
  until the operator sets the environment.
- Flows can write `channel: sms`; an owner sets `notify.sms.call` to the SMS connector they installed. Golden
  validator outputs that list the flow and message channels change (`sms` is now valid, so the broken fixtures use
  another value).

## Tests

- **`internal/valkey`:** URL forms and errors that never quote the URL, `FromEnv` (file, prefix, CA, errors without
  values or paths), commands against the fake (binary values, nil, `INCR`, `MGET`, an error reply that keeps the
  connection, a refused password), reconnecting after the server dropped idle connections, `SUBSCRIBE` (messages,
  other channels ignored, a dropped connection, a cancelled context), a silent server noticed by `PING`, and malformed
  or oversized replies refused.
- **`internal/cache`:** two drivers on one server share values with their types (int, int64, float64, nil, empty and
  nil slices, a registered map type, `time.Time`); `DeletePrefix` by scope, a prefix inside a segment, a deep prefix,
  the root; `Delete`; TTL; unstorable and oversized values skipped; the memory fallback and `none` while down, the
  fallback cleared on recovery; keys only under the prefix and without names in clear.
- **`internal/realtime` (DB):** two hubs on one database and one Valkey: exactly one relays, a `NOTIFY` reaches both
  streams once and is published once, the other hub takes over when the relay stops; resubscription after a drop;
  non-events and oversized messages ignored.
- **`internal/engine` (DB):** a dashboard with every widget kind served from the Valkey cache equals the computed one;
  another instance's `DeletePrefix` and an engine write drop it. SMS: a message file and a template step queue one
  call per number with the rendered text, drop non-numbers, give the `ref` a stable id for a step `id:` across runs
  and a new one otherwise, set the job's unique key from it; `enabled: false` and a site with only the old
  `driver`/`api_key` stay on the log driver.
- **`internal/server` (DB):** the acceptance of #394 item 1: two kernel instances on one database and one Valkey
  (password, prefix): a record created through instance A's API reaches an SSE stream open on instance B through the
  Valkey channel; both statuses say `valkey` with one relay and never the password; the dashboards cache is shared
  and a write on B drops A's entry; every key is under the prefix. `ValkeyDrivers`: defaults, realtime alone, errors
  for unknown drivers and a missing or bad URL, the unused-URL warning, the `system.rk` warnings. SMS end to end: a
  flow's `sms` step reaches the SMS vendor through the mock connector named by `notify.sms.call` with the number,
  the text and the message id; the status says the connector; a rerun with the same step id queues and sends nothing
  more.
- **Validator:** `sms` is a valid flow and message channel in both validators (`make compare-python` identical); the
  broken fixtures that used `sms` as the invalid value use `telegram`.

## Beside waves 1-8

Built after this contract was written, beside it:

- **Scheduled delivery (0121).** `channel: sms` is a third delivery channel shaped like WhatsApp: `text` only
  (`format_channel`), to the member record's phone (`no_phone` skips, `recipient_no_phone` warns), through
  `notify.sms.call`, `sms_available` in `GET /schedules`, offered in Kiriman terjadwal. With `ref`, the message id is
  derived from the schedule, the slot and the number, so a rerun of the slot sends once.
- **Message language (0116, 0125).** A `sms` step's text to a number that is the phone of a current member's member
  record is rendered in that member's language and zone; every other number (a customer's) gets the business's, as
  the audit entry and the log do. WhatsApp keeps the business's text everywhere (template messages are approved in
  one language).
- **Personal data (0128).** Phone numbers are personal data: an erasure scrubs the person's values, and their numbers
  as the step sent them (digits only), from the input of call jobs to `notify.sms.call` and `notify.whatsapp.call`,
  and cancels those not yet run; the outcome counts them as `messages`.
- **Error log (0131).** A failed SMS call is a `call` job failure in the error log, as WhatsApp's is.
- **App tests (0137).** In a test file a flow's `sms` step queues its call job; `run_jobs` runs it in the sandbox
  organisation (simulated, nothing sent) and `notice:` sees the notice to the members the step names.
- **Dashboard filters (0122).** The outlet and date range are part of a dashboard's cache key, so through Valkey each
  filter combination has its own entry on every instance. Pivot and query reports (0120) are not cached.
- **Access log (0123).** A dashboard over a sensitive model served from the Valkey cache writes `access.report` with
  its filters, as a computed one does.
- **Telemetry (0131).** `/metrics` has `rangka_cache_up{driver}`, `rangka_cache_fallback`,
  `rangka_cache_requests_total{driver,result}`, `rangka_realtime_up{driver}` and `rangka_realtime_relay` beside the
  status fields of §2 and §3.
- **Sessions and tokens (0114 §4).** The `session_end` and `token_end` events start as `NOTIFY` from the triggers and
  reach every instance through the relay, so ending a session on instance A closes its event stream on instance B
  (test with two kernels).
