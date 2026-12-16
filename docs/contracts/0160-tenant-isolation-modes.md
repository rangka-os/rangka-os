# 0160 Tenant isolation modes: an organisation's records in its own schema or database

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel store and migrator, backup,
sandbox, serve, CLI) · Affects: operators (`system.rk` `db.isolation`, `RANGKA_DB_ISOLATION`, `rangka isolation`),
rangka-cloud (nothing: it stays in shared mode, see Consequences) · Builds on: 0004 §6-7 (package data steps, kept
tables), 0005 (backups), 0010 §4 (row-level security), 0052 (sandbox orgs), 0097 (operator settings in the
environment), 0101 (record uids), 0134 (data patches) · Issue: rangka-os/rangka-os#404 (part of #339)

## Context

- `system.rk` has had `db: {isolation: shared | schema | database}` since 0.4 with no code behind it: every
  organisation's rows live in the same `r_<model>` tables, kept apart by `org_id` in every statement and by the
  row-level security policy `rk_org` (0010 §4). Some customers need more: their records in a separate schema they can
  dump on its own, or in a database of their own.
- Every statement the kernel runs names tables without a schema (`r_order`, `rk_audit`) and scopes rows by `org_id`.
  Many run without an organisation on the connection (store functions take `org` as an argument; schedulers scan all
  organisations; the migrator alters tables at run time from change sets). Routing connections by the request's
  organisation (`search_path` per organisation, or a pool per database) would have to find and change every one of
  those call sites, and a missed one would silently read or write the shared tables.
- A record write is one transaction with its version, audit entry, notices and queued jobs (the outbox in `rk_jobs`).
  Splitting that across two databases would lose the atomicity the engine relies on.

## Decision

### 1. Words

- **Mode**: how an installation stores the catalogue's tables (model tables `r_<model>`, child tables, multilink join
  tables, and their soft-deleted `_del_` twins). `shared` (today), `schema` or `database`.
- **Control schema / control database**: the database in `DATABASE_URL`, schema `public`. In every mode it holds all
  kernel tables (`rk_*`: users, orgs, sessions, members, the jobs queue, audit, versions, comments…) and the parent of
  every catalogue table. The statements the kernel runs do not change.
- **Org partition**: where one organisation's rows of one catalogue table live. In `schema` mode a table
  `rk_org_<id>.r_<model>` in the control database; in `database` mode a table `public.r_<model>` in the org database
  `<control db>__<id>`, reached from the control database through a foreign table `rk_org_<id>.r_<model>`
  (`postgres_fdw`).
- **Holding partition**: `rk_control.r_<model>`, the default partition. It holds rows of organisation `''` and of
  organisations not provisioned yet (§5).

### 2. Choosing a mode, and keeping it

1. The requested mode is `RANGKA_DB_ISOLATION` in the operator's environment when set, else `system.rk`
   `db.isolation`, else `shared`. Any other value stops `serve` and `migrate` with a message naming the variable.
2. The mode is recorded in the new kernel table `rk_isolation` (one row: `mode`, `origin`, `chosen_at`) by the first
   migration of the database (`serve`, `migrate`, `seed`, `restore`, `sandbox`):
   - a database without catalogue tables and without recorded metadata files gets the requested mode
     (`origin = first_boot`);
   - a database a kernel without this contract already migrated (it has `r_`/`_del_` tables or `rk_meta_files` rows)
     is recorded `shared` (`origin = existing`) whatever is requested: existing installations need no migration and
     behave exactly as before. When `system.rk` asks for another mode, every start logs a note saying the value is not
     applied and naming `rangka isolation move`.
3. Once recorded, a requested mode that differs from a `first_boot` or `move` record stops `serve` and `migrate`:
   **"db.isolation: this installation stores organisations in <recorded> mode; <requested> needs `rangka isolation
   move --to <requested>` with the kernel stopped"**. Change sets, restores and sandboxes use the recorded mode and
   never change it.
4. `rangka isolation show` prints the mode, its origin and every organisation with its partition location.
   `rangka isolation move --to shared|schema|database` changes the mode offline (§7).

### 3. Schema mode

- Every catalogue table in `public` is a list-partitioned table on `org_id` with its primary key, unique indexes,
  other indexes and row-level security as in shared mode. Its holding partition is `rk_control.r_<model>`.
- A provisioned organisation has one schema `rk_org_<id>` holding a partition of every catalogue table, named like its
  parent. Postgres routes each row by its `org_id`: a statement can only reach an organisation's partition through its
  own `org_id`, and a row with another `org_id` written straight into a partition is refused by the partition bound.
- Row-level security stays as defence in depth: the parent keeps policy `rk_org`, and every partition (holding and
  org) gets the same policy, enabled and forced, so reading a partition directly is bound by `rangka.org` too.
- Indexes of every partition carry the parent index's name in their own schema (Postgres names them
  `<table>_<columns>_idx`; the kernel renames them), so a duplicate reports the constraint the engine knows
  (`r_order_pkey`, `r_customer_email_uniq`, the single-record index) in every mode.

### 4. Database mode

- Each provisioned organisation has its own database `<control db>__<id>` on the same server (or on the host in
  `RANGKA_DB_ISOLATION_HOST`, `host[:port]` as the control database reaches it). It holds the catalogue tables as plain
  tables, migrated exactly like a shared-mode database (primary keys, unique indexes, row-level security, function
  `rk_org_ok`), and nothing else.
- The control database reaches it with `postgres_fdw`: a foreign server `rk_org_<id>` with a user mapping for the
  kernel's role (the user and password of `DATABASE_URL`), and a foreign table `rk_org_<id>.r_<model>` attached as the
  organisation's partition of each parent. Statements, transactions and row locks go through the control database;
  `postgres_fdw` opens the remote transaction with the local one and commits it at the local commit.
- A partitioned table with a foreign partition cannot have a unique index, so in database mode the parents have none.
  Uniqueness is enforced where the rows are: by the org database's primary key and unique indexes (an organisation's
  rows are all in one database and `org_id` is fixed there, so a per-database key is the global key), and on the
  holding partition by unique indexes with the canonical names. A duplicate's error carries the remote constraint name
  in its message only; `internal/pg` reads the name from the message when the server sent none, so the engine's
  messages are the same in every mode.
- **Snapshot.** `postgres_fdw` runs the remote transaction in repeatable read: a transaction reads an organisation's
  records as of its first read of them. Two writers of the same row still conflict (40001, which the engine runs
  again), but a transaction that reads records, then takes a lock, then counts rows to decide whether to insert would
  not see what the previous lock holder committed. The booking page (0130 §4) therefore takes its advisory lock first
  in the create's transaction (`engine.WithInsertLock`, the same lock again in its insert check). Every other
  find-or-create path behind a lock (a hook's `find` with create, a flow's check then write, an employee record sync,
  a tree's re-parent, the outlet limit) is race-safe since contract 0162 §2: a unit of work notes the control
  database's snapshot when it starts, a lock whose last holder committed after that runs it again, and the retry takes
  that lock before its snapshot.
- The kernel role needs `CREATEDB` and the right to create the `postgres_fdw` extension (a superuser, or
  `rds_superuser` on RDS); a non-superuser role connects to the org databases with its password.

### 5. Provisioning organisations

- An organisation is provisioned when the kernel creates its partitions and moves its rows out of the holding
  partition, one catalogue table per transaction (each move locks that table's holding partition for the copy). The
  org schema or database is listed in the new kernel table `rk_isolation_orgs` (`org_id`, `mode`, `location`,
  `provisioned_at`).
- Provisioning runs at the end of every migration (`ReconcileIsolation`: every row of `rk_orgs` without a partition;
  also new catalogue tables for every provisioned organisation), after `serve` and `migrate` sync the site's orgs,
  after a sandbox is made, and every 30 seconds in `serve` for organisations created since (a sign-up). Until then an
  organisation's rows sit in the holding partition and every statement works the same.
- Organisation `''` is never provisioned: its rows stay in the holding partition.

### 6. Migrations, rollbacks, change sets

- The migrator plans the same steps in every mode. In `schema` and `database` mode a new catalogue table is created
  partitioned with its holding partition in the same step; column, type and index changes on a parent reach its
  partitions (Postgres recurses). A reconcile pass before the migration (for a table renamed outside the migrator)
  and after it renames partitions and their indexes to their parent's names (a soft-deleted table's partitions follow
  it), adds partitions for new tables, and in database mode keeps the holding partitions' unique indexes in line with
  the catalogue (one of a renamed model or a removed field is dropped).
- Only the current catalogue's tables are provisioned. A soft-deleted (`_del_`) table keeps the partitions it had
  when it was soft-deleted; rows of an organisation provisioned later stay in its holding partition. A kept table of a
  detached unit (0004 §7) is the same.
- In database mode a statement run by hand on a parent (`alter table r_x add column …`) changes the foreign tables but
  not the org databases: schema changes go through the migrator.
- `database` mode migrates each org database too, with the catalogue desired from the same metadata and the shared
  planner: the package rename steps and the additive steps run in every org database before the control
  transaction (a backfill or a copy in it may write a new column through the foreign tables), the destructive steps
  after the control transaction commits. A rollback runs its reverse statements in every org database as well.
- A change set's preview plans against the same tables (`store.DesiredTables`), so it shows what the reload runs.
- Kernel tables are created by `system.sql` in the control database only, in every mode.

### 7. Moving an installation between modes

`rangka isolation move --to <mode> [--site/--apps/--db]` runs with the kernel stopped and takes the migration lock:

- to `shared`: each organisation's rows move back into the holding partition, the org partitions, schemas, foreign
  servers and org databases are dropped, and each holding partition becomes the plain table `public.r_<model>` again
  with its indexes and primary key under their own names;
- from `shared`: each plain table becomes the holding partition of a new partitioned parent with the same columns,
  defaults, keys and indexes, then every organisation is provisioned;
- between `schema` and `database`: through `shared`, in that order.

The record becomes `origin = move`. A move into the current mode does nothing. Archives are mode-independent (§8), so
restoring a backup into a new database started in another mode moves an installation too.

### 8. Backups, restores, organisation purge

- A backup reads every table of `public` through its parent (`COPY (select …)`), so a whole-database archive and an
  organisation archive (`--org`) have the same content and checksums in every mode. `rk_isolation` and
  `rk_isolation_orgs` describe the database, not its data, and are in no archive (like `rk_installation`).
- A restore migrates the new database in its own mode (from its environment and site), loads every row through the
  parents (they land in the holding partitions), verifies them against the archive and fills missing record uids,
  then provisions every restored organisation, which moves its rows into its schema or database. A column the archive
  has and the catalogue does not (an archived `x_` column) is added to the org database's table first. A row that still
  has no record uid when it moves into an org database gets one on the way (the org database's column is not null).
  Forced row-level security is lifted on partitioned parents for the load like on tables, and the restore keeps the
  mode its migration recorded (`rk_isolation` is not emptied with the other tables).
- Deleting a sandbox org (the only organisation the kernel deletes) drops its storage after its rows: the org schema
  (`drop schema … cascade`), or the foreign server, the foreign tables and the org database (`drop database … with
  (force)`). `store.DropOrgStorage` does the same for an operator's purge and refuses an organisation still in
  `rk_orgs`.

### 9. What does not change

- Every request, job, report, dashboard, import, realtime event (`LISTEN rk_events` on the control database) and queued
  job runs the same SQL on the same pool in every mode. The jobs queue, sessions, users, members, audit (organisation
  `''` rows included) and every other kernel table stay in the control database.
- `shared` mode: no partitioned table, no schema, no foreign server; the only new things are the two empty-of-meaning
  kernel tables and the status field `db.isolation`.

## Decisions made while building (the issue left them open)

1. **Partitioning, not connection routing.** Postgres routes rows by `org_id` (native partitions in schema mode,
   foreign partitions in database mode), so no call site can put an organisation's rows in the wrong place, and the
   kernel's SQL, transactions and outbox stay as they are. `search_path` routing was rejected: change sets alter
   tables at run time on whatever connection they get, the kernel works behind a transaction pooler (0040 §5), and a
   statement without an organisation on its connection would silently use the shared tables.
2. **Kernel tables stay in the control database**, organisation rows included (versions, comments, attachments
   metadata, notices). They share transactions with the jobs queue and the audit trail, and schedulers scan them across
   organisations. What moves is the catalogue's data: the records, their child rows and multilink rows.
3. **A holding partition instead of refusing unknown organisations.** Rows of organisation `''` exist, tests and
   imports write rows for an organisation before its row in `rk_orgs`, and in database mode `CREATE DATABASE` cannot run
   inside the transaction that creates an organisation. The holding partition keeps every statement working; the
   reconcile pass empties it of each organisation as soon as it is provisioned.
4. **Provisioning outside the creating transaction.** Creating partitions takes locks on every catalogue table; doing
   it inside a sign-up transaction would hold them until that commits.
5. **`RANGKA_DB_ISOLATION` wins over `system.rk`**, like the other installation-shape settings (0097, 0136): on a
   hosted kernel the operator decides, and a site's `system.rk` cannot make the operator's server create databases.
6. **An existing installation is `shared` without asking.** Before this contract the value did nothing; refusing to
   start a running shop because its `system.rk` said `schema` would break it. It gets a note instead and keeps working.
7. **Names.** `rk_org_<id>` where `<id>` is the organisation id lower-cased with every character outside `a-z0-9_`
   replaced by `_`, plus `_` and the first 8 hex digits of its SHA-256 when anything was replaced or the name passes
   40 bytes; the org database is `<control db>__` and the same suffix, shortened with a hash past 63 bytes. Both are
   quoted identifiers built by the kernel, never from input other than the organisation id.
8. **Test switch.** `RANGKA_TEST_ISOLATION=shared|schema|database` makes `internal/testdb` export
   `RANGKA_DB_ISOLATION` for the test process, so the same tests run in each mode (`make test-isolation`).

## What stays out

- Kernel tables per organisation (Decision 2). An organisation's versions, comments and audit rows stay in the control
  database behind row-level security.
- Org databases on another server than the one in `RANGKA_DB_ISOLATION_HOST`, and per-organisation credentials: one
  role reaches every org database.
- A move between modes while the kernel runs.
- Read-committed reads of an organisation's records in database mode: a unit of work still reads them as of its first
  read. The race this left in find-or-create paths that lock after reading records (hook `find` with create, employee
  record sync) is fixed by contract 0162 §2 (a start snapshot checked by every such lock, and a retry that takes the
  lock first), in every mode, without running transactions serializable.

## Consequences

- **Operators**: a new installation picks its mode with `system.rk` `db.isolation` or `RANGKA_DB_ISOLATION` before
  its first start. `database` mode needs a role with `CREATEDB` and `postgres_fdw`; `max_connections` must allow for
  `postgres_fdw`'s connections (each control connection that touches an organisation keeps one connection to its
  database until the pool closes it).
- **Performance**: schema mode adds partition pruning to each statement (statements filter on `org_id`, so one
  partition is read). Database mode adds a loopback round trip per statement that touches records; aggregates over
  an organisation's records are computed in the control database.
- **rangka-cloud**: unchanged. Its kernels run in shared mode; to keep a hosted site's `system.rk` from choosing a mode,
  Cloud should set `RANGKA_DB_ISOLATION=shared` in each kernel's environment (follow-up there). Offering schema or
  database mode on Cloud would need: provisioning a role with `CREATEDB`/`postgres_fdw` on RDS, a per-tenant
  `RANGKA_DB_ISOLATION`, and the staff console showing `db.isolation` from `/api/v1/system/status`.
- `GET /api/v1/system/status` reports `capabilities.db.isolation` (the recorded mode).

## Tests

- `internal/store/isolation_test.go`: mode recording (fresh, existing, refusal, note); schema mode rows in the org
  schema, holding partition, provisioning moving rows, partition bound refusing a foreign `org_id`, row-level security
  on partitions, canonical constraint names, soft delete and re-add, new tables reaching provisioned orgs; database
  mode rows in the org database, duplicate errors, migration of org databases, rollback; moves shared → schema →
  database → shared keeping every row; dropping an organisation's storage.
- `internal/backup`: whole and organisation archives in schema and database mode restore into a database of another
  mode with the same checksums.
- The whole `internal/store`, `internal/engine`, `internal/api`, `internal/backup`, `internal/sandbox`,
  `internal/jobs` and `internal/server` suites run in all three modes (`RANGKA_TEST_ISOLATION`, `make
  test-isolation`). Tests that read the catalog by table name now name schema `public` (a partition has its parent's
  name in another schema). In database mode five tests skip, with the reason in the skip: three that check the
  planner's primary-key and unique-index names on the parent table (database mode has none there, §4; the isolation
  tests cover the unique indexes), and the two restores as a plain owner role (an org database needs `CREATEDB` and
  `postgres_fdw`). Three backup tests that turn the source into an older installation by hand use a shared-mode source
  in database mode and restore it into a database-mode one.
