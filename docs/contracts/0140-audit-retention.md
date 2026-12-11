# 0140 Audit log retention and purge

Status: implemented in rangka-os (9 Dec 2026) · Owner of the change: rangka-os (kernel store, engine, scheduler,
change sets, REST job list and event stream, schema 0.5 and both validators) · Affects: every installation (the
first hourly run after the upgrade deletes audit entries older than the retention, §7); rangka-apps sites may set
`audit.retention_days` (nothing breaks without it) · Builds on: 0010 (orgs), 0045 (risk and what Zafdoz may change),
0070 (scheduler pause), 0101 §10 and 0104 §7 (the retention pattern this follows) · Issue: rangka-os/rangka-os#418

## Context

- Every record write, change-set transition, sign-in, email and connector call is written to `rk_audit` (one table
  per installation, `org_id` per row, `''` for installation-wide entries). Nothing deleted from it: the table grew
  without bound.
- `system.rk` had `audit: {enabled, retention_days}` in the schema and the docs, but no kernel code read either key.
- The record history (0101 §10) and Sampah (0104 §7) already purge hourly, in batches, with a per-org retention,
  a high-risk change set to lower it and a `<section>.retention_changed` audit entry. The audit log follows the same
  pattern.

## Decision

### 1. Settings and the retention of an org

```yaml
# system.rk: the installation's default, and the retention of installation-wide entries
audit: {retention_days: 365}

# config.rk: the site, and one org under orgs.<id>.config (0010)
audit: {retention_days: 730}
orgs:
  kedai:
    name: Kedai Kopi
    config: {audit: {retention_days: 90}}
```

The retention of an org's entries is, in order: `orgs.<id>.config.audit.retention_days`, else the site's `config.rk`
`audit.retention_days`, else `system.rk` `audit.retention_days`, else **365** days. Installation-wide entries (`org_id
= ''`) follow `system.rk` only: they belong to the operator, not to a business.

### 2. Bounds

- **Floor 30 days.** Nothing younger than 30 days is ever deleted. The validators refuse a smaller value, the kernel
  applies at least 30 whatever it reads, and the delete statement enforces 30 again in SQL.
- **Maximum 36,500 days** (a hundred years). The validators refuse a larger value at every level; the kernel and the
  delete statement cap at 36,500. A larger value would overflow the cutoff timestamp and fail the delete.
- An unset, zero or negative value (the validators refuse the last two) means the default.

### 3. `audit.enabled`

The audit log cannot be turned off: change-set history, the email counts of `/system/status`, connector health (0080)
and the connector needs-auth notice read it. `audit.enabled` stays in the `system.rk` schema as `const: true`, so older
files that say `true` stay valid; `false` is refused by both validators. Leave the key out.

### 4. The purge

- The scheduler enqueues one installation-wide job `audit_purge` (org `''`, one attempt) per hour, with the unique key
  `audit_purge:<hour>`: several kernel instances and restarts enqueue it once. A paused scheduler (0070) enqueues
  nothing for the paused hour; the next hour after it resumes catches up.
- The job deletes, for every org with audit entries (and `''`), the entries older than that org's retention, oldest
  first, by the database clock. Only orgs with at least one entry older than their retention take part: one statement
  probes each org through the `(org_id, at)` index, so an org with nothing to delete costs no batch, however many
  orgs the installation has.
- **Batches.** One statement deletes at most 5,000 rows, in its own short transaction (`lock_timeout` 2 s,
  `statement_timeout` 15 s), and skips rows another transaction holds (`for update skip locked`). Writers and readers
  of `rk_audit` are never held. A run stops after 200 statements or 20 seconds (or the job's own deadline, whichever
  comes first); the rest waits for the next hour. No delete runs past that budget either: its `statement_timeout`
  is what is left of the budget (at most 15 s), so a slow org cannot stretch a run.
- **Every statement is bounded.** Choosing the orgs (the org list and the probe for old entries) ends at the run's
  deadline too: a lock on `rk_audit` (an `ACCESS EXCLUSIVE` lock only comes from DDL) ends the run at its budget with
  an error naming the step, and nothing is deleted. Reading the resume point (below) gets at most 2 s; past that the
  run starts from the first org. The `audit.purged` entry (§5) is written inside each batch's transaction, under the
  same timeouts. A run therefore takes at most its budget, plus 2 s for the resume point before it.
- **Turns.** The orgs take turns, one statement each per round, so a large backlog in one org never holds back the
  others within a run.
- **Resume.** A run that stops at its bound names the last org it reached (`resume_after` in the job's result). The
  next run starts with the orgs sorted after it and wraps around, so orgs late in the order, or after a slow or
  failing org, are reached within a bounded number of runs even when every run stops at its bound.
  - The order is byte order of the org ids (`collate "C"`), whatever collation the database uses: org ids may hold
    `-`, `_` and digits, which a linguistic collation (ICU, glibc `en_US`) sorts differently.
  - The resume point comes from the last *completed* `audit_purge` job. Every run that ends completes (below); a
    run that stopped on an error keeps the resume point it started with, or names the last org it reached. Cancelled
    and killed runs never move it; the next run uses the one before them.
  - A run that is `skipped` (another purge held the lock) completes with no `resume_after`, so the run after it
    starts from the first org. That costs at most one rotation for the orgs late in the order.
  - A run that finished (`more` false) leaves no `resume_after` either: the next run starts from the first org.
- **One batch at a time.** Every statement takes a Postgres advisory lock for its own transaction
  (`pg_try_advisory_xact_lock`). A run whose statement finds the lock taken stops at once (`skipped`). The lock is per
  statement, not per run: two runs that start close together can take turns between statements, which is harmless
  (each statement deletes only old rows and skips locked ones), and the hourly unique key makes it rare.
- **Errors.** A failed statement for one org (other than the run stopping), a timeout included, is logged with the
  org, named in the job's result under `failed`, and that org waits for the next run; the other orgs go on. An org
  that fails every run is retried every hour; nothing escalates it beyond the log line. A run that stops on an error
  (choosing the orgs timed out, the kernel stopping) still completes: the error goes to the log and to `error` in the
  job's result, next to the counts of what it deleted before.
- **Stopping.** Each batch commits on its own, with its trace. A kernel that stops in the middle of a run keeps every
  batch it committed, each counted in its org's `audit.purged` entry, and leaves no half-deleted batch; the rest waits
  for the next run.
- The job's result: `{"deleted", "orgs", "batches", "more", "skipped", "failed", "resume_after"}`, plus `"error"`
  when the run stopped on one. `orgs` maps each org that lost entries to its count, `failed` each failed org to its
  error. It is installation-wide and names orgs, which is why no org sees the job (§6).

### 5. Traces

- **`audit.purged`.** Each org that lost entries in a run gets one entry, actor `system`, in its own log (never an
  installation-wide entry naming other orgs), with `{"deleted": n, "retention_days": d}`, where `d` is the retention
  the run applied (read once per org at the start of the run). The entry is inserted in the transaction of the org's
  first batch that deletes, and each later batch of the run updates `n` (and the summary) in its own transaction, so a
  delete never commits without its trace and `n` is always exactly what the run has deleted so far, however the run
  ends. Its `at` is the time of that first batch. It ages out with the org's own retention like any entry.
- **`audit.retention_changed`.** Changing `config.audit` (of the site or of an org) is a `high`-risk change set
  (0045): only the owner applies it, and Zafdoz may not propose it (`403 ai_forbidden_path`). Every applied change of
  an effective value is audited as `audit.retention_changed` (who, the scope, old → new, the change set), as
  `history.retention_changed` and `trash.retention_changed` are (0101 §10, 0104 §7). The old and new values count the
  `system.rk` default, in the audit entry, in the risk reason ("lowers config.audit.retention_days from 3650 to 400
  days: …") and in the check that makes a revert high risk. A revert counts the same. `system.rk` is a high-risk file
  already.

### 6. Who sees the job

The `audit_purge` job is the operator's. An org's job list (`GET /api/v1/system/jobs`, `GET /api/v1/system/jobs/{id}`)
shows only the org's own jobs, and an org's event stream (`GET /api/v1/events`) carries no `job` events of org `''`.
The count per org is in each org's `audit.purged` entry.

### 7. Upgrade

An installation upgraded to this kernel with no `audit.retention_days` set keeps 365 days. **In the first hour after
the upgrade, entries older than 365 days (or older than the retention it set) are deleted for good.** An installation
that must keep more sets `system.rk` `audit.retention_days` (or `config.rk` per site or org) before it upgrades. A
large backlog goes down run after run (up to a million rows per hourly run), with no lock held on the table. Release
notes repeat this.

### 8. What a shorter log changes

- Connector health (0080) counts windows of 24 hours and 7 days, unaffected by any retention of 30 days or more; the
  last success or error it shows is at most the retention old.
- The connector needs-auth notice is sent only for a connector that worked before, decided from its
  `connector.call` / `connector.event` entries. A connector idle longer than the retention no longer has them and
  gets no needs-auth notice.
- The change-set history and email counts show what the retention keeps.

## What stays out

- An export or archive of entries before they are deleted: a backup keeps them.
- Honouring `audit.enabled: false`: the log is not optional (§3).
- A reaper for jobs left `running` by a killed kernel: a killed `audit_purge` keeps its row `running`; the next hour's
  job has its own key and runs. The queue has no reaper for any kind of job (separate issue).
