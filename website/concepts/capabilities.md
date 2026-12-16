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
audit:     {retention_days: 365}                    # see "Audit log" below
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

## Tenant isolation

`db.isolation` says where each organisation's records live ([contract
0160](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0160-tenant-isolation-modes.md)):

| Mode | Records of an organisation | Kernel tables (users, sessions, jobs, audit…) |
| --- | --- | --- |
| `shared` (default) | the shared `r_<model>` tables, kept apart by `org_id` and row-level security | the database in `DATABASE_URL` |
| `schema` | a partition of every model table in schema `rk_org_<id>` of the same database | the same database |
| `database` | a database `<db>__<id>` of its own on the same server, reached through `postgres_fdw` | the database in `DATABASE_URL` |

- The first start of a new database records the mode; `RANGKA_DB_ISOLATION` in the operator's environment wins over
  `system.rk`. An installation that ran before this setting existed stays `shared` (a note says so at start).
- A different value on a live installation stops the start. Change it with the kernel stopped:
  `rangka isolation move --to schema` (shared, schema and database in any direction; `rangka isolation show` lists
  where each organisation is).
- Every request, report and job runs the same SQL in every mode, and backups are the same in every mode, so a backup
  restored into a database started in another mode moves an installation too.
- `database` mode needs a role with `CREATEDB` that may create the `postgres_fdw` extension. Set
  `RANGKA_DB_ISOLATION_HOST` (`host[:port]`) when the database server reaches itself at another address than the kernel
  does.
- In `database` mode a unit of work reads an organisation's records as of its first read of them. A find-or-create
  behind a lock (a stock balance, a lot, a flow that checks before it writes, a member's user record) still creates
  once: each unit of work notes the control database's snapshot when it starts, a lock released after that runs it
  again, and the retry takes that lock first ([contract
  0162](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0162-printer-status-and-fresh-locks.md)).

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

## Audit log

Every write, change-set transition, sign-in and connector call is written to the audit log (`rk_audit`, read with
`GET /api/v1/system/audit`). It cannot be turned off: the change-set history, the email counts of
`/system/status` and the connector status read it. `audit.enabled` is kept only so older `system.rk` files stay
valid; the validator accepts `true` and refuses `false`. Leave it out.

Entries are kept for `audit.retention_days` and then deleted
([contract 0140](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0140-audit-retention.md)):

```yaml
# system.rk: the installation's default, and the retention of installation-wide entries
audit: {retention_days: 365}

# config.rk: a site or one org keeps its entries longer or shorter
audit: {retention_days: 730}
orgs:
  kedai:
    name: Kedai Kopi
    config: {audit: {retention_days: 90}}
```

- An org's retention is its own `orgs.<id>.config.audit.retention_days`, else the site's `config.rk`
  `audit.retention_days`, else `system.rk` `audit.retention_days`, else 365 days. Installation-wide entries (no org)
  follow `system.rk` only.
- Nothing younger than 30 days is ever deleted: the validator refuses a smaller value, and the purge applies at least
  30 days whatever it reads. The longest retention is 36500 days (a hundred years); the validator refuses more.
- Changing the effective retention of the site or an org is audited as `audit.retention_changed` (who, old → new).
- Changing `config.audit` (of the site or an org) is a high-risk change set, so only the owner applies it; Zafdoz
  may not propose it (`403 ai_forbidden_path`). `system.rk` is high risk already.
- The scheduler queues one installation-wide `audit_purge` job per hour, once across every kernel instance (a unique
  key per hour). The job deletes the oldest entries first, 5000 rows per statement in its own short transaction
  (rows another transaction holds are skipped), at most 200 statements or 20 seconds per run; a larger backlog goes
  down run after run without holding requests or locking the table. Only orgs with something old take part, and no
  statement runs past the run's budget. The orgs take turns, one statement each, so a large backlog in one org does
  not hold back the others, and a run that stops at its bound is resumed by the next one after the last org it
  reached. Every statement takes a Postgres advisory lock for its own
  transaction: two statements never delete at the same time, and a run whose statement finds the lock taken stops.
  Two runs can still take turns between statements, which is harmless.
- An org whose statement fails is logged and named in the job's result (`failed`); it is tried again next hour, and
  the other orgs go on.
- Each org that lost entries gets one `audit.purged` entry (by `system`) per run in its own log with the count and
  the retention applied. The entry is written in the same transaction as the delete and kept up to date by each later
  batch, so no entry is ever deleted without its trace. The job's own result has the count per org and the errors,
  and it is the operator's: an org's job list and event stream do not show it.
- A kernel that stops in the middle of a run keeps every batch it committed, each counted in its org's entry, and
  leaves no half-deleted batch; the rest waits for the next hour's run.
- A paused scheduler (`rangka scheduler pause`, contract 0070) deletes nothing; the next hour after it resumes
  catches up.
- **Upgrading:** an installation without `audit.retention_days` keeps 365 days, so the first hour after upgrading to a
  kernel with the purge deletes every entry older than 365 days for good. Set `audit.retention_days` before upgrading
  to keep more.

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
