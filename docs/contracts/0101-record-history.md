# 0101 Record history: field-level before and after on every write

Status: implemented in rangka-os (29 Nov 2026) · Owner of the change: rangka-os (kernel store and engine, REST, MCP,
schema 0.5 and both validators, web app form) · Affects: rangka-apps (may set `track_changes: false` on high-volume
models; nothing breaks without it) · Builds on: 0007 (approvals), 0010 (row scope), 0026 (append-only ledgers), 0027
(field visibility), 0030 §6 (idempotency), 0058 (device writes) · Issue: rangka-os/rangka-os#349 (epic #332) · Next:
#350 (soft delete, Sampah), #352 (record timeline)

## Context

- Every record write leaves one audit entry `record.<op>` (`engine/engine.go` `event`) with a summary such as
  `penjualan JUAL-00012 updated`. Nobody can tell who changed a price or a quantity, or what it was before.
- `system.rk` `audit.retention_days` is in the schema, but nothing purges `rk_audit` (it grows forever). Amended:
  contract 0112 (rangka-os#418) now purges it hourly by `audit.retention_days`.
- Records live in `r_<model>` tables under row-level security per org (`rk_org_ok`), and a save rewrites the child rows
  of a document (delete then insert, row `name` kept when the client sends it).

## Decision

### 1. Storage

One table, per org, under the same row-level security policy as the model tables:

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | bigserial | Primary key; the list cursor (§7) |
| `org_id` | text | The organisation |
| `model` | text | The record's model |
| `rid` | uuid | The record's incarnation: `r_<model>._rid` (§1a). The history of a record is its rid's versions |
| `name` | text | The record's name when the version was written (a draft's `DRAFT-xxxx`, then its number) |
| `op` | text | `created`, `updated`, `submitted`, `cancelled` or `deleted`; `restored` when a record comes back from Sampah (0104 §4) |
| `at` | timestamptz | When the write's transaction started |
| `actor` | text | Who: a member's email, or `system` / `flow:<name>` for the kernel |
| `actor_kind` | text | `person`, `token` (API or OIDC token), `assistant`, `device` (a paired device alone), `guest` (an order page, 0073) or `system` |
| `via` | text | The channel: `api`, `mcp`, `import`, `device` (a paired device's outbox, 0058), `portal`, `schedule`, `job`, `connector`, or `''` for kernel-internal work |
| `flow`, `run_id` | text | The flow and the run that wrote it, when a flow did |
| `hook` | text | The hook (an `on_submit` hook, an automation or an action) that wrote it, when one did |
| `token_id` | bigint | The `rk_tokens.id` of an API token, else null |
| `device` | text | The paired device's code, else `''` |
| `changes` | jsonb | The diff (§3) |

Indexes: `(org_id, rid, id desc)` for the record's list, `(org_id, model, name)` to find a deleted record's
incarnations by name (§7a), `(org_id, at)` for the purge. The list orders by
`id`, not `at`: every version of one transaction has the same `at`, and `id` is unique and grows with insert order.
No foreign keys: a version outlives its record (§10), and nothing points at `rk_sessions` or `rk_users` (a restore
loads tables in foreign-key order, and a reference to a session row broke restores before).

#### 1a. The record incarnation (`_rid`)

- Every document table (`r_<model>` of a model that is not a child) has `_rid uuid not null default
  gen_random_uuid()`. The database sets it on insert; nothing updates it. No field can be called `_rid` (field names
  start with a letter).
- **Online upgrade.** A volatile default would rewrite each existing table under an exclusive lock, so the migration
  step adds the column nullable and then sets the default for new rows only (both instant; the step is `medium` risk
  with a note). The existing rows are filled outside the migration: `rangka serve` at start and every minute, the tick
  of a request-only kernel within its budget, and `rangka migrate` and a restore after their work, in runs of at most
  30 seconds (looped up to an hour for `rangka migrate`, ten minutes for a restore; serve finishes the rest).
- **One connection, no session state.** A run first asks the catalog whether any document table still has a nullable
  `_rid` (one cheap query; nothing else happens when none does). Otherwise it takes one pooled connection and does its
  work there in short transactions, so it never needs a second connection (a request-only pool of 2 is enough) and
  holds no snapshot between statements (vacuum keeps working). Nothing it relies on outlives a transaction, so it
  works behind a transaction pooler (contract 0040 §5): every batch and every constraint step first takes the table's
  transaction advisory lock (`hashtextextended('rk_rid_backfill|<table>', 101)`). A constraint step tries it once
  (`pg_try_advisory_xact_lock`) and skips its work when another runner holds it; a batch queues for it
  (`pg_advisory_xact_lock` under a 1 s `lock_timeout`, then it counts as busy). Lock waiters are served in order, so
  two runners take turns batch by batch on a table instead of the one that just committed taking the lock again
  before the other (each also skips the other's locked rows); the step that adds the check re-checks, under the lock, that no row is empty, so a runner never
  tightens a table another is still filling. Each of these transactions first runs `select set_config('rangka.org',
  '', true)`: a pooled server connection may carry another org's session value, and row security must not hide any
  org's empty rows from the fill or the check.
- **Batches** of 1,000 rows per statement, each its own transaction, so a restart goes on where it stopped. Rows a
  writer holds are skipped (`for update skip locked`) and taken by a later batch; a writer that needs a row of a running
  batch waits for that batch only (about 0.1–0.3 s at 1,000 rows on 2M rows; 0.5–0.8 s at 5,000). A table whose last
  rows stay held, or that another runner keeps working, gets 1.5 s, then the run goes on to the next table and comes
  back on a later run.
- **Tightening.** A table counts as filled only when no row is left without a uid (checked after a batch fills
  nothing). Its column is then made `not null` through a check added `not valid` and validated, then dropped. Each of
  these steps runs with `lock_timeout = 2s`, so it never queues the table behind a long reader (a backup's snapshot, a
  report); on a timeout the table waits for the next run. When the add step fails it rolls back whole (nothing to
  drop); when a later step fails the check is dropped at once. A failed run never leaves a constraint that refuses
  writes. Two runners' steps can interleave, so each step decides under the table's lock: the add step finds the work
  done when the column is already `not null`, and keeps a check that exists (an earlier run's or another runner's,
  validated or not) instead of replacing it, so a validated check is never swapped for one that is not; the final step
  runs `set not null` only when the check is validated (`pg_constraint.convalidated`), so it never scans the table
  under its exclusive lock; a check another runner has already dropped (42704) means the work is done or waits for a
  later run, never an error (so `rangka migrate` alongside `rangka serve` exits 0).
- **Very large tables on a request-only kernel.** Validating the check is one scan of the table. On a very large table
  it may not fit in what is left of a tick's budget: the request ends, the step rolls back and is tried again on the
  next tick without finishing there. `rangka serve` (30-second runs) or `rangka migrate` (looped runs) finishes such
  tables.
- **Engine writes** never depend on the backfill: `store.Update` sets `_rid = coalesce(_rid, gen_random_uuid())` with
  every save of a document.
- **Disk.** The backfill writes every old row once, so a table needs room for about twice its size until vacuum reuses
  the space, as a rewrite would; release notes say so.
- **Restore** of an archive taken before the backfill finished: the restore loads every document table with the column
  nullable, verifies the rows as archived, then runs the backfill, which fills the uids and tightens the columns the
  same safe way (a restored kernel finishes it at start if the restore could not). This covers whole and org archives
  and a change set's pre-migration backup.
- **Until a row is filled** its history is empty: the versions route answers no versions (and no uid), never another
  record's by name. A write to such a row gives it its uid in the write's transaction, so no version is lost.
- **Uniqueness** rests on `gen_random_uuid()` and on rows only ever being inserted (no unique index: it would cost
  every write). A future path that copies rows (duplicate a record, clone an org) must leave `_rid` to its default,
  or the copy shares the original's history (`store.Insert` says so).
- **Kept** by a submit's renaming (`DRAFT-xxxx` → its number): the same row, the same history.
- **New** for an amendment (amend inserts a new draft, linked by `amended_from`), for a record created again with a
  deleted record's name (by hand, an import with `name`, a colliding `DRAFT-` name, a v0 counter re-seeded from the
  live names), and for every other insert. So a name used again never shows the old record's versions, and a submit
  never merges another draft's history.
- A deleted record's versions keep its rid: the owner reaches them by uid (§7a), #350 restores by it.
- It stays inside the kernel: records leave without it (`engine.Redact` drops it, also from the record an action's
  hook returns, and from anything else in an action's result); the versions page names it `uid`.
- Versions written by builds of this branch before rid have none and are never listed (the table never shipped).

### 2. Capture point

- **In the engine, inside the write's transaction, after validation, from the values it actually stored.** `before`
  is the record the engine read under its row lock (`lockLoad`), never a value the client sent; `after` is the record
  as written (child rows carry the names the store gave them). A client cannot forge history.
- **One buffer per unit of work.** Every op of the unit shares it, including the op an approval runs the held verb
  in (submit, cancel, an action, a flow's rest) with its hooks, so a verb run by an approval records like one run
  directly.
- **One version per store write** of a document: create, update, submit, cancel, amend (a `created` version of the new
  draft), delete, and a hook's `SetSubmitted` on a submitted record (a payment raising `paid_amount`). The submit's
  version is taken right after its own write, before its `on_submit` hooks run, so a hook's change is its own version
  with `hook` set.
- **Batched.** The versions of a unit of work are kept in memory and written with one multi-row `insert … values`
  just before the transaction commits (kernel queries are planned on every call, and a `jsonb_to_recordset` form cost
  twice as much to plan). A rolled-back unit (a refused rule, a lost race that is
  retried, an import with errors, a dry run) writes none. An import's input rolled back to its savepoint drops its own
  versions.
- **No renames.** A submit keeps the row's `_rid`, so its history follows the number without touching stored
  versions; each version keeps the name it was written under.
- **Not versions:** demo seed data and module defaults (0076), schema migrations and their backfills, the link renames a
  submit makes in other records, and writes to models that opt out (§6).

### 3. The diff

```json
{"fields": {"price": {"old": 18000, "new": 20000}, "pin": {"changed": true}},
 "tables": {"items": {"added":   [{"row": "a1b2c3", "idx": 3, "values": {"menu": "MNU-0004", "qty": 1}}],
                      "removed": [{"row": "d4e5f6", "idx": 2, "values": {"menu": "MNU-0002", "qty": 2}}],
                      "changed": [{"row": "g7h8i9", "idx": 1, "fields": {"qty": {"old": 1, "new": 2}}}]}},
 "truncated": true}
```

- Only changed fields. `updated` holds old and new; `created` holds only `new`, for the fields that are not empty (not
  null and not the type's zero); `deleted` is `{}` (#350 copies the whole record into Sampah); `submitted` and
  `cancelled` hold what their own write changed (a submit's `name` change from the draft name to the number, the
  fields its recompute moved).
- Child rows are matched by row `name`: a row only in `after` is added, only in `before` removed, in both and different
  is changed with its field diffs. `idx` is the row's position (in `after`, or `before` for a removed row). Moving a
  row is not a change.
- Values are compared as JSON, with an empty value read as the field type's zero, so a stored `null` and `""` are the
  same and an untouched field never shows.

### 4. What is left out or cut

| What | Why | Stored |
| --- | --- | --- |
| Computed fields (`compute:`) and money twins (`money_of`) | Derived from fields that are stored; the record recomputes them | Nothing |
| `created_at`, `modified_at`, `created_by`, `docstatus`, `owner` | System columns; `op` and `at` say it | Nothing |
| A field with `track_changes: false` | Secrets (a PIN, a key a connector record keeps) and noisy fields | `{"changed": true}`, never a value |
| `image`, `signature`, `attach` fields | They hold an attachment id, never bytes (0011) | The id |
| A value over 4 KiB of JSON (long text, a big `json` field) | Bound the row | A string is cut at 4 KiB on a character boundary; another value becomes `null`; the entry gets `"truncated": true` |
| A version over 64 KiB of JSON | Bound the row | Every byte counts (rows, keys, markers). Past the cap the tables keep counts only (`added_n`, `removed_n`, `changed_n`); if still over, every field keeps `{"changed": true}`; the version gets `"truncated": true`. The API answers the counts as `tables[].counts` |

The model schema has no password type; a field that holds a secret sets `track_changes: false`.

Known limit (m5): the value budget is spent in field order, so past 64 KiB of hidden values a visible field later in
the order reads "changed" without values, which tells a viewer that something large changed before it. It needs more
than 64 KiB of hidden values in one save; accepted.

### 5. Attribution

- `actor`: the actor's id (the member's email; `system` or `flow:<name>` for kernel work).
- `actor_kind`: `system` for kernel actors (schedules, kernel-started flows, seeds); else from how the request was
  authenticated: `person` (a browser session or a cashier PIN), `token` (an API token or an OIDC access token),
  `assistant` (an assistant token), `device` (a paired device writing as itself), `guest` (an order page's guest,
  whose actor is `portal:<link id>`).
- `via` is the channel the unit of work entered by. The REST router sets `api`, `/mcp` sets `mcp`, an import commit
  `import`, a paired device's outbox `device` (with `device` = its code), an order page `portal`, a scheduled flow job
  `schedule`, any other queued job `job`, a connector event `connector`.
- `flow` and `run_id` are set on every version a flow step writes (`run_id` is the id of that run of the flow's steps,
  the stem of its notices' ids in 0066 §2; a run resumed after `wait:` gets a new one), and `hook` on every version a
  hook writes (an `on_submit`/`on_cancel` hook, an automation's `do`, an action's hook), whatever the channel: a person saving a sale whose
  flow updates a stock row gives that stock row's version `actor` = the person, `via` = `api`, `flow` = the flow.
- `token_id` is the API token's id (not its secret); the token's owner is already `actor`.

### 6. Opt-out

- Model key `track_changes: false` (default `true`): the model's writes leave no versions. A child model has no key of
  its own: its rows are part of the document's versions (validator error `track_changes_child`).
- Field key `track_changes: false`: the field's changes are recorded as `{"changed": true}` (§4). Not on a table field
  (validator error `track_changes_table`; set it on the child model's fields).
- `append_only` models (0026) are never tracked: a ledger row is written once and never changed, so the row is its own
  history.
- Both validators check both keys with the same codes; the JSON schema carries them in `model.json`.
- `GET /meta` gives every document model `track_changes` as the kernel decides it (false for `append_only` too), so
  the web app shows Riwayat only where there is a history.
- Default for the counter: tracked. A sale's lines are child rows of the sale, so they are in its versions; editing a
  price or quantity on a draft sale is exactly what an owner needs to see. The overhead measured on the counter path
  is about 5% (§12), under the 10% bound, so sales stay tracked.
- Suggested opt-outs for rangka-apps (their owner decides): stock and lot balances (`stock_balance`,
  `stock_lot_balance`: kernel-maintained totals that change on every sale line, their moves are the history),
  `stock_move` (written once by the stock hooks, never edited), `kitchen_ticket` (status steps many times a minute;
  the stamps on the ticket already say when), `attendance_summary` (recomputed).

### 7. Reading: `GET /api/v1/r/{model}/{name}/versions`

- **Permission.** The caller must be able to read the record now: the same check as `GET /r/{model}/{name}` (the
  model's `read` grant with its `if:` evaluated on the record as it is now, then the row scope). A record the caller
  may not read answers exactly as that route does (403 `permission_denied`); a record that no longer exists is 404.
  So the list never reveals a record the caller cannot open.
- **Which history.** The record's own incarnation: the versions with its current `_rid` (§1a), whatever names they
  were written under. Another record that once had the name (deleted, then the name used again) is never shown.
- **Masking.** Decided at read time, by the caller's current permissions on each field, with the rules the form uses
  (0027): a field `hidden_for` every role the caller holds is left out of every version, in the document and in child
  rows (the owner and kernel actors see every field). A field the model no longer has is shown only to the owner. A
  `track_changes: false` field shows as changed without values. A version left with nothing the caller may see is
  left out entirely, except `created`, `submitted`, `cancelled` and `deleted`, which the caller can tell happened from
  the record itself; so neither a value nor the existence of a hidden field leaks through the list. Current rules
  rather than the rules at write time: a role that lost a field stops seeing its past values at once, and the rules
  are the ones an owner can read in the model today. A table field `hidden_for` the caller hides all its rows, in
  the record (`Redact`), in what a client save may write, and in the history.
- **The current-permission model, both ways (m7).** The record check is on the record as it is now. A record moved
  to another outlet (or reassigned, under a read `if:` such as `assigned_to == user.name`) shows its whole earlier
  history, written while those viewers could not read it, to its new viewers; the people who lost it no longer see
  any of it. For fields: hidden then and visible now shows the past values; visible then and hidden now hides them.
  A viewer cannot flip a rule to gain access, because writing carries the same `if:`. Keeping the row-scope key per
  version and filtering on it is possible later if a business needs it.
- **Bounded reads.** One request reads at most 2,000 versions and 2 MiB of stored history, each version charged 256
  bytes on top of its size (50 versions per query, so at most 40 queries); when it stops early it answers what it has
  and `next`, even with no version the caller may see, so many versions hidden from the caller cannot make one request
  heavy. The web tab then offers "Muat lebih lama" without the empty-state text. The query's plan does not depend on
  statistics: equality on `org_id` and `rid` (the leading columns of `(org_id, rid, id desc)`), `order by id desc`,
  `id < $cursor` only on later pages, and no other indexed column in the `where` (the model is checked on the rows), so
  even a table autovacuum has not analyzed yet seeks that index.
- **Paging.** Newest first. `?limit=` 1 to 100 (default 50) and `?before=<id>` (the `next` of the previous page).
  `id` and the cursor are the installation-wide sequence of `rk_record_versions` (m6): their increments say roughly how
  much the whole installation writes, and a gap can mean a version left out. Accepted: no values or names leak, and a
  per-org sequence would cost a counter row update on every write. Answer:

```json
{"uid": "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f",
 "data": [{"id": "812", "at": "2026-11-29T03:12:09Z", "op": "updated", "name": "JUAL-00012", "actor": "kasir@kopi.id", "actor_kind": "person",
           "via": "api", "flow": "", "run_id": "", "hook": "", "token_id": null, "device": "",
           "fields":  [{"field": "buyer", "label": "Pembeli", "old": "Budi", "new": "Bu Sari"}],
           "tables":  [{"field": "items", "label": "Barang", "rows": [
                        {"op": "changed", "row": "g7h8i9", "idx": 1, "fields": [{"field": "qty", "label": "Jml", "old": 1, "new": 2}]},
                        {"op": "added", "row": "a1b2c3", "idx": 3, "values": {"menu": "MNU-0004", "qty": 1}}]}],
           "truncated": false}],
 "next": "811"}
```

`fields` follow the model's field order; an entry may carry `changed: true` (no values) or `truncated: true`. A table
too large to keep its rows has `rows: []` and `counts: {added, removed, changed}` (`changed` left out for a caller
with hidden fields in the rows). `next` is null on the last page.

#### 7a. The owner's routes by uid

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/api/v1/versions/{model}?name=<name>` | `{data: [{uid, names, first_at, last_at, versions, deleted}]}`: every incarnation ever called that name, newest first (a deleted customer, the record that took its name later) |
| GET | `/api/v1/versions/{model}/{uid}` | That incarnation's history, live or deleted, as §7 (paging too) |
| DELETE | `/api/v1/versions/{model}/{uid}` | Erases that incarnation's history (§10a) → `{erased: n}` |

The owner only (403 `permission_denied` otherwise); DELETE also needs a browser session (403 `human_required` for an
API or OIDC token, a paired device and a cashier PIN session). A malformed uid is 400. The route is cookie-authenticated
and irreversible: this branch merges after `fix/cors-allow-list` (its origin allow-list refuses cross-origin writes).

### 8. MCP

Tool `rangka_record_versions` (`model`, `name`, `limit?`, `before?`) answers the same body under the same rules. It is
a read tool, so the embedded assistant may use it.

### 9. Web: the Riwayat tab

A saved record of a tracked model gets a tab bar `Rincian | Riwayat` (the form's own tabs, then Riwayat). Riwayat lists
the versions newest first: who (the member, "Sistem", or "Tamu (halaman pesan)"), when, how ("lewat token API", "lewat
asisten", "lewat MCP", "lewat impor", "dari perangkat K1", "terjadwal", "oleh alur <flow label>", "otomatis (<hook>)";
a person in the app writes through the API too, so that says nothing), the action ("membuat", "mengubah", "mengajukan", "membatalkan", "menghapus"), then each field as
label, old → new, and the child rows as "Baris n ditambah / dihapus / diubah" with their fields. A field without values
reads "diubah (nilai tidak disimpan)"; a cut value ends with "…" and a note. Masked fields are not shown at all (§7),
so the tab never says "disembunyikan". "Muat lebih lama" loads the next page. Empty: "Belum ada riwayat perubahan."
Fields with `hidden: true` are left out, as on the form.

### 10. Retention

- `config.rk` `history: {retention_days}` (minimum 30, default 3650), settable per org under `orgs.<id>.config` (0010).
  The kernel purges versions older than that once an hour (`rangka serve` in its own loop, and the tick of a
  request-only kernel), 5,000 rows per statement, for at most 30 seconds per purge (on a request-only kernel no longer
  than what is left of the tick's budget); the rest waits for the next one. The hourly throttle is per process: each
  instance of a request-only kernel purges on its first tick, which only repeats harmless work.
- **Lowering `retention_days` erases history.** The next purges delete every version older than the new value, and
  nothing brings it back but a backup. A change set that lowers the effective value of the site or of an org is
  `high` risk, so only the owner approves it, with the reason "lowers … from N to M days: record history older than
  that is erased at the next purge". Every applied change of the effective value is audited as
  `history.retention_changed` (who, the scope, old → new, the change set). A revert counts the same: reverting a change
  set lowers the retention when it restores a lower value, which makes the revert `high` (the owner only) and audited.
- Not `audit.retention_days`: that key governs the audit log (contract 0112, settable per site and org since then),
  and its 365-day default is too short for business records; Indonesian tax law asks for ten years of bookkeeping,
  hence the default.
- A deleted record keeps its versions (with the final `deleted` one) until the retention purges them: #350 restores
  from Sampah and the history must still be there.

#### 10a. Erasing one record's history

The owner erases one incarnation's versions with `DELETE /api/v1/versions/{model}/{uid}` (§7a), found by name with
`GET /api/v1/versions/{model}?name=`. It is audited as `history.erased` (who, the model, the uid, how many versions)
and cannot be undone. It is the path for a person's data erased on request (UU PDP, #385): delete the record, then
its history. It erases the versions only. Values of the record may also remain in backups made before (until they
expire), in `rk_idempotency` (the stored answers of writes sent with an `Idempotency-Key`, pruned after their time),
in `rk_imports` (an import's preview and record names) and in approval requests' `args`; a full erasure request needs
those handled too (#385).

### 11. Backups

`rk_record_versions` has an `org_id` column, so it is in org archives (its org's rows) and whole-database archives
(without the ruang coba), and restore loads it like any org table; its `id` sequence is reset with the others. The
model tables' `_rid` column is archived and restored with the rows, so restored versions still match their records. It
holds business history, so it is never left out.

### 12. Performance

No extra round trip per record: one insert per unit of work, JSONB, three secondary indexes. The diff is computed in memory from the records the engine already holds (about 11 µs for a
document with three rows). Measured on the counter path of `testdata/screens` (a sale with two lines and a payment:
create with an Idempotency-Key, then submit with another; `TestCounterHistoryOverhead`, `RANGKA_PERF=1`), 150 sales
each way, interleaved: median 9.3 ms with history and 8.9 ms without, about 5% (three runs: 5.1%, 4.8%, 4.9%). After
the incarnation id (fix round 1): 3.8%, 4.2%, 4.8% (the `_rid` default and `returning` cost both sides alike).

## What stays out

- Soft delete and Sampah (#350), the record timeline that merges versions, comments, approvals and notices (#352), an
  "as of date" view, restoring a field to an old value, and history for metadata (change sets have their own).
