# System capabilities

The hard backend parts are ready-made blocks. An admin switches each on once in `system.rk` and picks its driver;
app authors only declare what they need, in one line. By default everything runs on one Postgres and one binary.
Reference: [system.rk](/reference/schema/system).

```yaml
db:        {driver: postgres, url: '${DATABASE_URL}', isolation: shared}
cache:     {driver: memory, max_mb: 64}            # Valkey: RANGKA_CACHE_DRIVER=valkey, contract 0136
queue:     {driver: postgres, workers: 4, retries: 3, dead_letter_after: 24h}
scheduler: {driver: internal, timezone: Asia/Jakarta}
realtime:  {driver: postgres, transports: [sse]}    # LISTEN/NOTIFY; Valkey for many nodes: RANGKA_REALTIME_DRIVER=valkey
files:     {driver: local, path: ./data/files, max_upload_mb: 20}   # S3: RANGKA_FILES_DRIVER=s3, contract 0097
search:    {driver: postgres, vectors: false}
notify:
  email:    {driver: smtp, host: '${SMTP_HOST}', from: Kopi Senja <halo@kopisenja.id>}
  push:     {enabled: true}                         # keys from the server's environment (RANGKA_VAPID_*, RANGKA_FCM_*)
  whatsapp: {enabled: true, call: fonnte.send_text, to: target, text: message}
  sms:      {call: zenziva.send_sms, ref: message_ref}  # through a connector action, contract 0136
auth:
  issuer: https://kopisenja.rangka.cloud
  two_factor: owners
  clients: [{id: omilo, redirect_uris: ['https://omilo.app/auth/callback'], public: true}]
secrets:   {driver: env}
audit:     {enabled: true, retention_days: 365}
```

## Used in one line

| App file says | Kernel does | Needs |
| --- | --- | --- |
| `realtime: true` on a model | Pushes record changes to open screens over SSE (`GET /api/v1/events`). In v0 every model's changes are pushed, with or without the flag | realtime |
| `schedule: "0 8 * * 1-5"` on a flow | Runs it on that cron, once across all nodes | scheduler, queue |
| `queue: {retries: 3}` on an action | Returns 202 and runs it in the background with retries | queue |
| `cache: 5m` on a dashboard | Reuses computed results per organisation and period, dropped on any write | cache |
| `notify:` step in a flow | Puts a notice in the app's notifications of the people it names; mails it with `notify.email` `driver: smtp` (`host`, `port` 587 STARTTLS or 465 TLS, `username`, `password` as `${ENV}`, `from`) when no host runs the kernel; a hosted kernel leaves mail to the host ([contract 0066](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0066-kernel-notices.md)) | notify |
| `notify:` step with `channel: push` | Also pushes the notice to the phones and browsers of the people who get it (Web Push, FCM), when the operator set the push keys ([contract 0098](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0098-push-notifications.md)) | notify |
| `notify:` step with `channel: whatsapp` or `channel: sms` | Sends the text to every phone number among the recipients through the connector action `notify.whatsapp.call` or `notify.sms.call` names, as queued connector calls ([contract 0116](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0116-notification-rules-and-message-files.md) §10, [0136](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0136-valkey-drivers-and-sms.md) §4); with `ref`, each message carries an id the connector sends once | notify, a connector |

## Drivers, transports and connectors

- **Drivers** serve a capability: memory or Valkey for the cache, Postgres or Valkey for realtime, local disk or S3
  for files, SMTP or a log for email.
- **SSE and WebSocket** are transports of `realtime`, not separate capabilities.
- **SMTP, Web Push and FCM** are drivers under `notify`, not connectors. WhatsApp and SMS go out through a connector
  action the site names (`notify.whatsapp.call`, `notify.sms.call`). Connectors integrate the business with outside
  services (WhatsApp, SMS, QRIS, marketplaces) — see [Connectors](/ecosystem/connectors).

## Secrets

### Push notifications

Push credentials are not `system.rk` keys: the operator sets them in the server's environment
(`RANGKA_VAPID_PUBLIC_KEY`, `RANGKA_VAPID_PRIVATE_KEY`, `RANGKA_VAPID_SUBJECT` for browsers and installed apps,
`RANGKA_FCM_CREDENTIALS` for native apps; `rangka push keys` makes a VAPID pair). A site can only switch push off
with `notify.push: {enabled: false}` or `driver: log`; `project` and `credentials` are never read. See
[the CLI reference](/reference/cli#push-notifications).

### Email over SMTP

```yaml
notify:
  email:
    driver: smtp
    host: smtp.example.com          # or '${SMTP_HOST}'
    port: 587                       # 465: TLS from the first byte; any other port (587 by default) requires STARTTLS
    username: '${SMTP_USER}'
    password: '${SMTP_PASSWORD}'    # always a ${VAR}: the validator refuses a literal password
    from: Kopi Senja <halo@kopisenja.id>
```

- A flow's `notify:` step with `channel: email` (the default) queues one mail per address on the job queue, in
  the flow's transaction, so the step never waits on the mail server and a rolled-back run sends nothing. Failed
  sends retry with the queue's backoff (`queue.retries`); a refused recipient or a wrong password stops at once.
- Mail goes to members of the organisation only: `notify: owner` (a role) mails every member with that role, and a
  target that is a member's address or user record mails that member. Other targets are dropped and counted in the
  audit entry (`dropped`).
- The subject is the flow's label, the body is the step's `template`: a UTF-8 text mail.
- Every connection is encrypted (STARTTLS, or TLS on port 465); a server without STARTTLS is refused. AUTH PLAIN
  or LOGIN. It is the same SMTP client mail connectors use (contract 0067).
- Every step still writes the audit entry `notify.email` (with `driver: smtp` and the queued `jobs`). Each mail
  then writes `notify.email.sent`, or `notify.email.failed` once it gives up. `/system/status` reports the driver
  actually used (`log` when `driver: smtp` has no `host` or `enabled: false`, with the reason in `error`) and
  `sent_24h` / `failed_24h`.
- On a hosted kernel the platform's egress policy (`RANGKA_CONNECTOR_EGRESS=public`) applies to the SMTP host as
  it does to connectors.
- Without `notify.email`, or with `driver: log`, email stays on the log driver.

Secrets are always `${VAR}` references, resolved by `secrets.driver` (environment, a file, or a vault). The validator
refuses literal passwords and keys, and `/meta` redacts every secret value.

## v0 status

Working: Postgres, memory cache, Postgres queue and scheduler, SSE over LISTEN/NOTIFY, audit, and record
attachments on local disk ([contract 0011](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0011-attachments.md)).
Email: with `notify.email` `driver: smtp` the kernel sends mail itself (above). Push with the operator's keys
(contract 0098); WhatsApp and SMS through a connector action (contracts 0116, 0136); without them they are logged
only (the log driver writes them to the server log and the audit log). For several replicas the cache and realtime
run on Valkey when the operator sets `RANGKA_CACHE_DRIVER=valkey`, `RANGKA_REALTIME_DRIVER=valkey` and
`RANGKA_VALKEY_URL` ([contract 0136](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0136-valkey-drivers-and-sms.md));
`driver: valkey` in `system.rk` alone keeps the defaults. Not yet: a Valkey queue, OpenSearch, vector search, a
`cache:` on models. Attachments and backups in an S3-compatible bucket are the operator's environment
(`RANGKA_FILES_DRIVER=s3`, `RANGKA_S3_*`), not `system.rk`
([contract 0097](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0097-s3-storage.md));
`files.driver: s3` in `system.rk` only works together with it.
