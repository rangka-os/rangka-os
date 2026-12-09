# 0094: Connector transports: reading company databases, MQTT messages

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors,
rangka-edge (Task 19.4, device MQTT) · Builds on: 0002 (connector runtime, polls), 0017 (connector secrets),
0033 (company connectors), 0068 (mail connectors), 0093 (connector transports: SFTP)

## Context
- An action is an HTTP request (0002), a mail operation (0068) or, after 0093, an SFTP operation. Each non-HTTP
  transport declares its server once in a top-level block (`mail:`, `sftp:`) and its actions name an operation instead
  of `request:`.
- Larger companies keep their data in their own databases: an old ERP, a warehouse system or a POS back office on
  Postgres, MySQL/MariaDB or SQL Server, usually on the company's own network, without an API. They want Rangka to read
  changed rows (items, prices, stock levels, customers) on a schedule, never to write there.
- Factories, cold chains and fleets exchange events over a message bus: MQTT brokers (sensors, gateways, PLC
  bridges), RabbitMQ, Kafka. They want a reading on a topic to start a flow, and a flow to publish a command or a
  status message.
- rangka-edge (Task 19.4) will speak MQTT on devices. The kernel side here must stay compatible: MQTT 3.1.1 over TLS,
  JSON payloads, plain topic names.

## Decision: scope of this contract

| Part | Now | Why |
| --- | --- | --- |
| Database reads, Postgres | yes | pgx is already the kernel's driver; read-only can be enforced by the server (§1.4) |
| Database reads, MySQL / MariaDB | yes | `github.com/go-sql-driver/mysql` (MPL-2.0, see §5) is small (one dependency, BSD-3) and supports `START TRANSACTION READ ONLY` |
| Database reads, SQL Server | deferred | `microsoft/go-mssqldb` pulls several modules (`golang-sql/civil`, `sqlexp`, Azure auth when enabled); SQL Server has no read-only transaction mode (`ApplicationIntent=ReadOnly` only routes to a replica), so the second read-only layer (§1.4) would be the database user alone; and there is no server to test against in CI |
| Database writes, stored procedures, logical replication (CDC) | deferred | Writes into a company's system of record need their own review (locks, triggers, partial failure); CDC needs replication slots on the company's server |
| MQTT 3.1.1 publish and subscribe | yes | The common denominator of factory gateways and devices (and of rangka-edge); `eclipse/paho.mqtt.golang` is the reference client |
| MQTT 5, QoS 2, MQTT over WebSockets | deferred | No catalogue need yet; paho.mqtt.golang speaks 3.1/3.1.1 only; QoS 1 plus dedupe gives the same effect as QoS 2 for flows |
| RabbitMQ (AMQP 0-9-1), Kafka, NATS, cloud queues (SQS, Pub/Sub) | deferred | One bus per contract keeps the consumer lifecycle (§2.4) reviewable; RabbitMQ is the next candidate, with the same lifecycle; Kafka needs consumer groups and offset storage of its own |
| Plain-text database or broker connections | never in this contract | TLS is required (§1.3, §2.1); a company without TLS on its server runs a TLS proxy in front of it |

### 1. Reading a database: the `db:` block and `db:` actions

```yaml
name: x_gudang_lama
label: {id: Gudang lama (Postgres)}
version: 1.0.0
hosts: [db.gudang.example.co.id]
auth:
  type: basic
  fields:
    - {name: host}
    - {name: port, required: false}
    - {name: database}
    - {name: username}
    - {name: password, secret: true}
    - {name: ca_cert, required: false}          # PEM of the CA that signed the server's certificate
db:
  driver: postgres                              # postgres | mysql (a literal)
  host: '{auth.host}'
  port: '{auth.port}'                           # 5432 / 3306 when empty
  database: '{auth.database}'
  username: '{auth.username}'
  password: '{auth.password}'
  tls: verify-full                              # verify-full (default) | verify-ca
  ca: '{auth.ca_cert}'                          # optional: trust only this CA (else the system roots)
  server_name: ''                               # optional: the name in the server's certificate when host is an address
  network: public                               # public (default) | private (§3)
actions:
  - name: changed_items
    db:
      query: >-
        SELECT id, sku, name, price, stock, updated_at FROM items
        WHERE updated_at > :since ORDER BY updated_at, id
      max_rows: 500                             # 1-5000, default 500
      timeout: 10s                              # 1s-60s, default 10s
    input: [{name: since, default: "'1970-01-01T00:00:00Z'"}]
triggers:
  - {name: item_changed, via: poll, every: 5m, action: changed_items, input: {since: cursor},
     cursor: 'rows.size() > 0 ? rows[rows.size() - 1].updated_at : null',
     for_each: 'rows[]', emit: {item_id: item.id, sku: item.sku, price: item.price, updated_at: item.updated_at}}
```

Every value of `db:` (the block) is a template over `{auth.x}` and `{settings.x}`, or a literal, except `driver`,
`tls` and `network`, which are literals.

**1.1 The statement is fixed in the connector.** `query` is one SQL statement written in the connector file. Nothing
is filled into its text: there are no `{...}` placeholders. Values come only as **bound parameters** `:name`, each
the name of one of the action's inputs, sent to the server separately from the text (Postgres `$n` in the extended
protocol, MySQL `?` in a server-side prepared statement). SQL injection through an input is impossible by
construction; the validator and the kernel both refuse a statement that is not allowed (§1.2).

- A parameter is text, a whole number, a fraction, true/false or null. A map or a list is `db_input` (not retried).
- An input that is not set binds null. `:name` is read outside strings and quoted names only; `::` (a Postgres cast)
  is not a parameter.

**1.2 The statement allowlist** (validator `db_query`, and the kernel again before every call). The statement is read
by a small lexer (single-quoted strings with `''`, double-quoted and backquoted names) and is allowed only when:
- its first word is `SELECT` or `WITH` (a `WITH` is followed by a `SELECT` after its common table expressions);
- it has no `;` (one statement, so nothing can follow it), no comment (`--`, `/*`, `#`: a MySQL `/*! ... */` comment
  is executed), no backslash inside a string (MySQL and Postgres read it differently), no `$` (Postgres dollar quotes
  and `$1` parameters), no `?` (a MySQL parameter marker), no `{` or `}` outside strings;
- none of these words appears outside strings and quoted names: `INSERT UPDATE DELETE MERGE TRUNCATE CREATE
  DROP ALTER RENAME GRANT REVOKE COPY CALL DO EXEC EXECUTE PREPARE DEALLOCATE LOCK UNLOCK SET RESET VACUUM
  REINDEX CLUSTER REFRESH LOAD HANDLER INTO OUTFILE DUMPFILE LISTEN NOTIFY UNLISTEN SHARE COMMIT ROLLBACK SAVEPOINT
  KILL SHUTDOWN`. This refuses data-modifying CTEs (`WITH d AS (DELETE ...)`), `SELECT ... INTO`, `INTO OUTFILE`,
  and locking clauses (`FOR UPDATE`, `FOR SHARE`, `LOCK IN SHARE MODE`), which would block the company's own system;
  (`REPLACE` stays allowed: it is a string function, and `REPLACE INTO` needs `INTO`);
- no call (a name followed by `(`) of these functions: `SLEEP BENCHMARK SET_CONFIG NEXTVAL SETVAL LOAD_FILE TS_STAT
  GET_LOCK RELEASE_LOCK RELEASE_ALL_LOCKS MASTER_POS_WAIT SOURCE_POS_WAIT WAIT_FOR_EXECUTED_GTID_SET
  WAIT_UNTIL_SQL_THREAD_AFTER_GTIDS SYS_EXEC SYS_EVAL`, nor of any function whose name starts with `PG_` (sleeping,
  advisory locks that outlive the transaction, WAL messages, files), `DBLINK` (a second session that is not
  read-only), `LO_`, `QUERY_TO_XML`, `CURSOR_TO_XML`, `TABLE_TO_XML`, `SCHEMA_TO_XML`, `DATABASE_TO_XML` (these run SQL
  from a string the lexer never reads) or `TXID_`; no `NEXT VALUE FOR` (a MariaDB sequence);
- no quoted name directly before `(` (`"pg_sleep"(5)`: a quoted function call is never needed in a read), no number
  glued to a word (`1INTO`), and no `:name` glued to the word before it (`b:c` would be rewritten into the name
  `b$1`);
- it is at most 16 KB, and every `:name` is an input of the action (`db_param`).

A column or table spelled like a refused word is quoted (`"update"`, `` `start` ``).

**The database user's grants are the real fence.** The checker and the read-only transaction are defence in depth:
a database offers more functions than any list can name (extensions, user-defined functions, MySQL UDFs callable by
every user), and some of them act outside the transaction. The checker catches mistakes and the known dangerous
families; it does not make a powerful user safe. The owner gives Rangka a user that can read the needed tables and
nothing else (§1.4).

**1.3 Connection.**
- TLS is required. `verify-full` checks the chain and the server's name (`server_name` when set, else `host`);
  `verify-ca` checks the chain only and needs `ca` (an address-only private server whose certificate names another
  host). Any other value is `db_tls`. `ca` pins the trust to that PEM (one or more certificates); without it the
  system roots are used. Postgres negotiates TLS with `SSLRequest`; MySQL with its TLS capability; a server that does
  not offer TLS is refused (`db_tls_required`, not retried).
- One connection per call, opened through the egress policy (0017 §5, §3 here), 10 s to connect, closed after the
  call: no pool is kept to a company's server. Platform `PG*` variables, `~/.pgpass` and client certificates of the
  kernel's host are never used: every setting comes from the rendered block.
- `password` is exactly `{auth.<secret field>}` (`db_password_not_secret`); a secret field anywhere else in `db:`, in
  `query` or in an input default is `secret_misplaced`.
- `hosts:` is optional for a catalogue connector, as for mail; when declared (a company connector must, 0033 §2) the
  rendered `host` must be in it, else `secret_host_refused`. An empty `host` from an unset auth field is
  `connector_needs_auth`.

**1.4 Read-only in two layers, plus the user.**
1. The statement allowlist (§1.2), in the validator and at send time.
2. The server: Postgres runs the statement in `BEGIN READ ONLY` with `SET LOCAL statement_timeout` and
   `idle_in_transaction_session_timeout` set to the action's timeout (no extra startup parameters, so a pooler such
   as PgBouncer in transaction mode works), through the extended protocol (one statement per Parse); MySQL runs it in `START TRANSACTION READ ONLY` after
   `SET SESSION TRANSACTION READ ONLY` and `max_execution_time` (MariaDB: `max_statement_time`), as a server-side
   prepared statement with `multiStatements` off. The transaction is always rolled back.
3. The user, and this is the fence that holds (§1.2). The skill gives the owner the lines for both servers: a role
   with `SELECT` on the needed tables only; on Postgres, `REVOKE EXECUTE` from `PUBLIC` on the functions that act
   outside a read-only transaction (`pg_logical_emit_message`, the `pg_advisory_*` locks), no `dblink` or
   `postgres_fdw` extension usable by that role, and `ALTER DEFAULT PRIVILEGES ... REVOKE EXECUTE ON FUNCTIONS FROM
   PUBLIC` in its schemas; on MySQL, no `EXECUTE` grant (stored functions need it) and no UDFs such as `sys_exec`
   installed. The kernel cannot check grants.

**1.5 The answer** is `{rows: [{<column>: value}], count, truncated}`:
- At most `max_rows` rows are read; when the server has more, `truncated` is true and the rest come on the next poll
  (the statement orders by its cursor column; the skill shows the pattern `WHERE updated_at > :since ORDER BY
  updated_at, id`).
- Values: whole numbers as numbers; `numeric`/`decimal` as **text** (money keeps every digit; convert with
  `double()` only when that is safe); floats as numbers; booleans; `date` as `YYYY-MM-DD`; `timestamptz` and MySQL
  `TIMESTAMP` as RFC 3339 UTC; `timestamp` without time zone and MySQL `DATETIME` as written, without a zone
  (`2026-11-28T10:00:00`); Postgres `json`/`jsonb` and MySQL `JSON` parsed (MariaDB's `JSON` is `LONGTEXT` on the
  wire and stays text); UUIDs, intervals, arrays and other types as text; bytes as base64 text; SQL null as null.
- Two columns with the same name are `db_columns` (alias one). Sizes are bounded while reading, before a value is
  buffered: Postgres refuses a protocol message over 4 MiB + 64 KiB, MySQL reads the call's answer through a budget
  of 5 MiB, so a `SELECT repeat('x', 900000000)` fails with `db_too_large` instead of filling memory. At most 4 MiB
  of row data is kept (`db_too_large`,
  not retried: lower `max_rows`).
- `output:` maps the answer as for a request.

**1.6 Errors.** `connector_needs_auth`, `db_config` (a port that is not a number, an unknown driver), `db_tls` (also
a `ca` that is not PEM, a certificate that does not verify),
`db_tls_required`, `db_query`, `db_param`, `db_input`, `db_columns`, `db_too_large`, `db_auth` (login refused),
`db_read_only` (the server refused a write: the allowlist missed something, so the call is never retried and the
audit row says so), `egress_refused`, `connector_host_private`, `secret_host_refused`: not retried. A timeout,
a network error or another server error is `call_failed`, retried by `retry:`.

**1.7 Audit and secrets.** `connector.call` records `{action, driver, rows, truncated, ms}` and, for a private
network (§3), `network: private` and the address dialled; never row contents (they go to the flows' events, which are
scrubbed as for webhooks). Server messages are scrubbed (a server that echoes the password leaves
`[redacted:password]`). For 0033 §4 a `db:` action is a read. The ruang coba (0052) reads nothing: calls are
simulated and polls skipped.

### 2. MQTT: the `mqtt:` block, `mqtt:` publish actions and `via: mqtt` triggers

```yaml
auth:
  type: basic
  fields:
    - {name: broker}
    - {name: port, required: false}
    - {name: username}
    - {name: password, secret: true}
    - {name: ca_cert, required: false}
settings:
  - {name: site, default: "'pabrik-1'"}
mqtt:
  broker: '{auth.broker}'
  port: '{auth.port}'                         # 8883 when empty
  username: '{auth.username}'
  password: '{auth.password}'
  ca: '{auth.ca_cert}'                        # optional, as for db:
  server_name: ''
  tls: verify-full                            # verify-full (default) | verify-ca
  network: public                             # public (default) | private (§3)
actions:
  - name: publish_setpoint
    mqtt: {publish: 'rangka/{settings.site}/setpoint/{input.line}', qos: 1, retain: false}
    input: [{name: line, required: true}, {name: celsius, required: true}]
    payload: {line: '{input.line}', celsius: '{input.celsius}'}
triggers:
  - name: reading_received
    via: mqtt
    topic: 'factory/{settings.site}/+/temperature'
    qos: 1
    emit: {line: 'topic.split("/")[2]', celsius: body.celsius, read_at: body.ts}
```

**2.1 Connection.** MQTT 3.1.1 over TLS (`tls` and `ca` as for `db:`; plain `tcp://` is refused), through the egress
policy, 10 s to connect, keep-alive 30 s. `password` is exactly `{auth.<secret field>}` (`mqtt_password_not_secret`),
a secret field elsewhere in `mqtt:` or in a topic or payload is `secret_misplaced`. `hosts:` as for `db:`. A
subscriber's client id is `rk-` and 20 hex of SHA-256 over the installation's random id (made once and kept in
`rk_installation`), the org, the connector, `subscribe`, the broker host and port and the user name: stable, so the
broker keeps its session (and its queued messages) across reconnects, and never the same for two installations or
orgs, even when their org ids are the same (`demo`). A publish uses the same with `publish` plus 6 random hex, so two
calls at once never push each other off the broker.

**2.2 Publish** (`mqtt: {publish, qos, retain}` on an action, `payload:` beside it):
- `publish` is a topic template over `{input.x}` and `{settings.x}`; each filled value is one topic level: a value
  holding `/`, `+`, `#` or a control character is `mqtt_input`, a rendered topic starting with `$` is `mqtt_input`,
  and the rendered topic must be 1-512 bytes. Settings values in a subscription filter follow the same rules. Wildcards in the
  template are `mqtt_topic`.
- `payload` is a JSON template exactly like a JSON request body (a value that is exactly one placeholder keeps its
  type; a placeholder without a value drops its key); a text `payload` is sent as UTF-8 text. At most 256 KiB.
- `qos` is 0 or 1 (default 1; 2 is `mqtt_qos`). QoS 1 waits for the broker's `PUBACK` (10 s), so a call succeeds
  only when the broker holds the message. `retain` is false by default.
- The answer is `{topic, qos, bytes}`. Delivery is at least once: a retried call may publish twice, so receivers
  dedupe on a key in the payload (the skill says so).
- One short connection per call (clean session). For 0033 §4 a publish is a write.

**2.3 Subscribe** (`via: mqtt` triggers):
- `topic` is a filter: literal levels, `+` and a trailing `#`, and `{settings.x}` placeholders (no `{auth.x}`, no
  `{input.x}`): `mqtt_topic`. `qos` 0 or 1 (default 1). A topic starting with `$` (broker system topics) is
  `mqtt_topic`.
- Each message is one event: `body` is the payload parsed as JSON when it parses, else its text; `topic` is the
  message's topic; `retained` is true for a retained message the broker replays on subscribe. `topic` and
  `retained` win over payload keys of the same name, so a sender cannot pose as another topic (in `emit`, a
  kernel variable now always wins over a body key: also an `each:` item and `confirmed`). `for_each` and `emit`
  work as for a webhook body (`for_each` over a list in the payload gives one event per item), with the same
  scrubbing and dedupe (the event key is the emitted event: emit a reading's id or time, or two equal readings are one
  event).
- A payload over 256 KiB is acknowledged, not turned into an event, and audited `mqtt_too_large`, so it cannot block
  the subscription forever. A packet over 256 KiB + 64 KiB (the longest topic) is refused while reading its length,
  before the client allocates it: the connection drops and `mqtt_too_large` is audited. MQTT 3.1.1 cannot tell the
  broker a size limit, so a broker that keeps resending such a message needs its own limit (Mosquitto
  `message_size_limit`).
- **A message the database refuses.** NUL characters and invalid UTF-8, which Postgres refuses in text and `jsonb`,
  are removed from the payload and the topic before storing. A message the database still refuses for its data
  (SQLSTATE class 22, data exception, or 54, program limit) is acknowledged and dead-lettered: a `connector.error`
  audit row with code `mqtt_bad_message`, the topic, the size, the payload's SHA-256 and its first 1 KiB, scrubbed.
  It is never received again and the subscription goes on.

**2.4 Lifecycle of a subscription (kernel-managed).**
- The kernel keeps one MQTT connection per (org, connector) whose `via: mqtt` triggers an installed flow listens to
  (as polls, 0002), subscribed to those triggers' topics. It starts them when the kernel starts and after a metadata
  reload, and stops the ones no flow listens to any more. Not connected: the ruang coba, a connector without its keys
  (`needs_auth`), a company connector not tested since its last edit (0033 §3).
- **Acknowledgement after the event is stored.** Messages are acknowledged by hand: a QoS 1 message gets its `PUBACK`
  only after its events (the `rk_hook_events` key and the flow jobs, one transaction, 0002) are committed, or after
  they were found to be duplicates, or dead-lettered (§2.3). When recording fails for another reason (the database is
  down, a table is missing), the message is not acknowledged and
  the connection is dropped, so the broker sends it again after the reconnect. The session is persistent (clean
  session off), so messages published while the kernel was away are delivered when it comes back (as far as the
  broker keeps them).
- **Backpressure.** Messages of a connection are handled one at a time, in order; the broker holds the rest (its
  in-flight window). At most 50 messages per second per connection are turned into events: above that the handler
  waits, which slows the broker down rather than the kernel's queue filling without bound.
- **Bounds.** At most 10 topic filters per connector; one connection per (org, connector); 256 KiB per message;
  reconnects back off from 1 s to 5 minutes with jitter; a refused login (`CONNACK` 4 or 5) waits 15 minutes and is
  audited once (repeated wrong logins lock accounts on some brokers).
- **Key changes.** Every minute a running subscription renders its block again; when the rendered values changed (a
  key was set or rotated), it reconnects with the new ones.
- **Audit.** `connector.subscribed` when a connection comes up (`{topics}`), `connector.error` with a code on a
  failure, once per change of state, never once per message. Events are audited as `connector.event` (scrubbed), as
  for webhooks.
- A kernel run in several instances connects from each of them; the same client id makes the broker keep one, and
  dedupe drops a message two instances recorded. One instance per site is the supported setup for now.

**2.5 rangka-edge (Task 19.4).** Devices speak the same MQTT 3.1.1 over TLS with JSON payloads. A site that bridges
devices through its own broker reads them with a `via: mqtt` trigger here; the device side (topics, device
credentials, offline queueing) is 19.4's contract and needs nothing new from this one.

### 3. Private networks (company connectors on a self-hosted kernel)
A company's database or broker usually sits on its private network. 0033 §2 lets a company connector reach public
addresses only, whatever the platform's egress policy says. This contract adds an explicit way out, owned by whoever
runs the kernel, never by a company's files:
- `RANGKA_CONNECTOR_PRIVATE_NETS` (set by the kernel's operator) lists CIDRs, comma separated, that `db:` and `mqtt:`
  connections of **company** connectors may reach when their block says `network: private`. Each CIDR must lie inside
  private space (10/8, 172.16/12, 192.168/16, 100.64/10, fc00::/7); loopback, link-local (the cloud metadata
  address), multicast and public ranges stop the start. HTTP, mail and SFTP are not affected.
- A **catalogue** connector never gets the allowance: `network: private` on it is validator error
  `private_network_catalogue`, and the kernel ignores it (it follows the platform's policy). A hosted kernel never sets
  `RANGKA_CONNECTOR_PRIVATE_NETS`, so on shared hosting nothing private is reachable.
- In a company connector with `network: private`, a private name in `hosts:` (an address, a name without a dot,
  `.internal`, `.local`) is warning `private_network` instead of error `connector_host_private` (0033 §2), so the
  review sees it.
- **Never the kernel's own services.** At start the kernel resolves every host of its `DATABASE_URL` and its listening
  address into IP:port pairs; a `db:` or `mqtt:` connection to one of them is refused (`egress_refused`, for a company
  connector `connector_host_private`) under any policy, the private allowance included. So a company connector
  on a network the kernel shares with its own database (one Postgres container for several sites) cannot dial it.
  Operators that list a network shared with other tenants' services should know those stay reachable over TLS with a
  password; list only the company's own network.
- Audited: the kernel logs the allowed networks when it starts; every `connector.call` and `connector.subscribed`
  over a private network records `network: private` and the address dialled. Without the operator's allowance the
  dial is refused (`connector_host_private`, not retried).

### 4. Validator (Go and `tools/rangka_validate.py`, identical reports)
- Schema 0.5: top-level `db` and `mqtt`; action `db` (`{query, max_rows, timeout}`), action `mqtt` (`{publish, qos,
  retain}`) and `payload`; trigger `via: mqtt` with `topic` and `qos`; an action has exactly one of `request`, `mail`,
  `db`, `mqtt`.
- The schema refuses a `driver` other than `postgres` and `mysql`, a `tls` other than `verify-full` and
  `verify-ca`, a `network` other than `public` and `private`, `max_rows` outside 1-5000 and a QoS other than 0
  and 1: these keys are literals, never templates.
- `db_missing` / `mqtt_missing` (error): such an action (or an `mqtt` trigger) in a connector without the block.
- `db_tls` / `mqtt_tls` (error): `verify-ca` without `ca`.
- `db_password_not_secret` / `mqtt_password_not_secret` (error): `password` not exactly `{auth.<secret field>}`.
- `secret_misplaced` (error): a secret field elsewhere in `db:` or `mqtt:`, in `query`, `publish`, `payload` or a
  trigger `topic`.
- `db_query` (error): the statement breaks §1.2 (the message names the rule); `db_param` (error): a `:name` that is not
  an input; `db_limits` (error): `timeout` not a duration within 1s-60s (`30s`, `1m`).
- `mqtt_topic` (error): wildcards or an empty level in `publish`, a placeholder other than `{input.x}`/`{settings.x}`
  in `publish` or other than `{settings.x}` in a trigger `topic`, a `+` that is not a whole level, a `#` not at the
  end, a `$` topic, more than 10 `via: mqtt` triggers; `mqtt_payload` (error): `payload` on an action that is not
  `mqtt`.
- `private_network` (warning) and `private_network_catalogue` (error), §3.
- `meta.WriteActions` (0033 §4): `db:` actions are reads, `mqtt:` actions writes.

### 5. Dependencies and licences
The kernel is distributed under ELv2 as source and binaries.
- `github.com/go-sql-driver/mysql` v1.9: MPL-2.0. MPL is file-level copyleft: the driver's files stay under MPL and
  their source is available (unchanged, from the upstream module); the kernel's own files are not affected and may be
  under any licence, ELv2 included. Distributing binaries that link it is allowed (MPL-2.0 §3.2) with a notice that
  says where the MPL source is. Its one dependency, `filippo.io/edwards25519`, is BSD-3-Clause. Rangka does not
  modify the driver.
- `github.com/eclipse/paho.mqtt.golang` v1.5: dual-licensed EPL-2.0 or EDL-1.0; Rangka uses it under EDL-1.0 (the
  Eclipse Distribution License, a BSD-3-Clause licence). Its dependencies: `github.com/gorilla/websocket` (BSD-2),
  `golang.org/x/net`, `golang.org/x/sync` (BSD-3, already in the kernel's graph).
- Test only (not linked into the kernel binary): `github.com/mochi-mqtt/server/v2` (MIT), an in-process broker.
- `docs/third-party.md` (or the release notes) lists the MPL-2.0 component and its source location.

### 6. Merging with 0093
Merge order: 0093 (`feat/connector-transports`), then this branch, rebased.
- Schema: 0093 changes the action `oneOf` to `request | mail | sftp`; the rebase makes it `request | mail | sftp |
  db | mqtt`. 0093's `response` validator (`response_format` on a mail or sftp action) also covers `db` and `mqtt`
  actions after the rebase (add them to its list).
- `connectors.Call` dispatches `mailOp`, then 0093's `sftpOp`; this branch adds `dbOp` and `mqttOp` the same way;
  `Render` likewise. Both branches add codes to `failMail`-style error maps of their own, so there is no shared table.
- `meta.WriteActions`: 0093 adds `sftp` (`put`, `move`, `delete` are writes); this branch adds `db` (read) and
  `mqtt` (write). Keep both branches.
- Egress: 0093's SFTP dial and this branch's DB/MQTT dial both build a `net.Dialer` from the policy; after the rebase
  they share one helper (`rt.dialer(connector, private)`); SFTP never takes the private allowance.
- Validators: both add `check_<transport>` functions next to `check_mail`; no shared code changes beyond the
  `oneOf` list and `WriteActions`.

### 7. As built (28 Nov 2026)
- Kernel: `internal/sqlcheck` (the statement reader, twinned as `check_db_query` in `tools/rangka_validate.py`),
  `connectors/transport.go` (block rendering, TLS with a pinned CA, the private-network dial, coded errors),
  `connectors/db.go`, `connectors/mqtt.go`; `RANGKA_CONNECTOR_PRIVATE_NETS` in `EgressFromEnv`; the server starts
  the subscriptions with the queue and resets them after every metadata reload.
- MQTT errors: `mqtt_config`, `mqtt_tls`, `mqtt_input` (a value with `/`, `+`, `#` or NUL in a topic level, a
  required input missing), `mqtt_topic`, `mqtt_auth` (a refused login or subscription), `mqtt_too_large` (a payload
  over 256 KiB), `egress_refused`, `connector_host_private`, `secret_host_refused`: not retried; a timeout or a
  network error is `call_failed`, retried by `retry:`.
- Tests: Postgres through a TLS front onto a temporary database with a read-only role and a role that may write (the
  read-only transaction refuses a write through a function: `db_read_only`); MariaDB 11 with TLS when
  `RANGKA_TEST_MYSQL_ADDR`, `RANGKA_TEST_MYSQL_ROOT` and `RANGKA_TEST_MYSQL_CA` are set; MQTT against
  `mochi-mqtt` in process (publish acknowledged, ack only after the event is stored, redelivery after a failed store,
  dedupe, too-large payloads, a refused login after a key rotation).

### 8. Security review, fix round 1 (28 Nov 2026)
M1 poison messages (§2.3), M2 the checker's function families and the grants as the fence (§1.2, §1.4), M3 the
kernel's own services (§3), M4 sizes bounded while reading (§1.5, §2.3), and the lows: per-installation client ids,
control characters and `$` in topic values, `:name` glued to a name, subscriptions stopped before the database pool
closes, dependency bumps, and `docs/third-party.md` in the release archives and the image.

## Out of scope (follow-ups)
- SQL Server, Oracle and DB2 reads; database writes and stored procedures; change data capture (Postgres logical
  replication, MySQL binlog).
- MQTT 5 (user properties, shared subscriptions, message expiry), QoS 2, WebSockets transport, client certificates
  (mutual TLS) for brokers and databases.
- RabbitMQ (AMQP 0-9-1) consume and publish (next, with §2.4's lifecycle), Kafka, NATS, cloud queues.
- Running several kernel instances with one subscription leader.
- A status card per subscription in the Console (connected, last message, errors).

## Build order
1. Contract (this file).
2. Kernel: the statement checker (`internal/sqlcheck`) with table tests (writes, multiple statements, comments,
   strings, casts, parameters); the `db:` transport with Postgres tests against a temporary database through a TLS
   front (a separate database and a read-only role), MySQL tests against a MariaDB container when one is configured;
   the MQTT client, publish and the subscription manager against an in-process broker (acks after commit, redelivery
   when recording fails, dedupe, too-large payloads, reconnect after a key change).
3. Schema 0.5 and both validators (`make compare-python`), the connector skill and the website.
4. rangka-connectors: a `postgres_read` / `mysql_read` template for company connectors, and an MQTT example for
   factory gateways.
