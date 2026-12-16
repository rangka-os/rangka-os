# 0162 Printers' real-time status in the heartbeat; find-or-create in database isolation mode

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel heartbeat, device status,
notices, the web app's Perangkat outlet; engine and store locks, plan check, member record sync) · Affects:
rangka-edge (nothing: it already sends the fields, rangka-edge#12, `f173ea8`), operators in database mode (nothing
to do) · Amends: 0058 §11 (heartbeat printers), 0138 §4 (heartbeat), 0160 §4 and What stays out (database-mode
snapshot) · Issue: follow-ups of the P2 roadmap (rangka-edge#12; the race 0160 left open)

## Context

- **rangka-edge reads the printer's own status now.** Since rangka-edge#12 `serve` asks every printer that speaks
  ESC/POS real-time status (DLE EOT 1 to 4) every 30 seconds, and its heartbeat sends, for a printer that answered,
  `paper` (`ok`, `near_end`, `out`), `cover` (`closed`, `open`), `online` (a boolean) and `checked_at` (RFC 3339),
  beside `name`, `status` and `error` (`internal/edgesync/protocol.go` `PrinterStatus`, all four `omitempty`). A
  printer that does not answer is sent as before. The kernel decoded each printer into `{name, status, error}` and
  dropped the rest, so head office never saw paper running low, and a printer out of paper was only `status: error`,
  `error: "printer paper is out"` in a list nobody watches.
- **0160 left a race open.** In database isolation mode an organisation's records are read through `postgres_fdw`,
  whose remote transaction keeps the snapshot of the unit of work's first read of them. Every find-or-create of the
  kernel takes an advisory lock and then looks for the row: in shared and schema mode each statement reads committed
  rows, so the lock is enough; in database mode a unit of work that read any record before the lock (every hook has:
  the record being saved) cannot see what the lock's previous holder committed, and creates a second row. 0160 named
  two paths (a hook's find with create, the employee record sync); building this contract found more, and the
  existing test `TestFlowCheckThenWriteIsSerialized` fails in database mode once its organisation is provisioned.

## Decision

### 1. Printers' real-time status (amends 0058 §11 and 0138 §4)

`POST /api/v1/edge/heartbeat` keeps, on each printer, beside `name`, `status`, `error`:

| Key | Kept when | Stored |
| --- | --- | --- |
| `paper` | `ok`, `near_end` or `out` | as sent |
| `cover` | `closed` or `open` | as sent |
| `online` | a JSON boolean | as sent |
| `checked_at` | an RFC 3339 string of at most 64 bytes, not more than 5 minutes past the kernel's clock | UTC, whole seconds |

- A value that is not one of these (another word, another JSON type, a time in the future) is left out as if not
  sent; an unknown key is ignored. None of them makes the heartbeat `400`. The limits of 0058 §11 stay (16 KB, 8
  printers, name 64 and error 200 bytes).
- A heartbeat without them (a browser, an older rangka-edge) is stored exactly as before: `{name, status, error}`.
- `GET /api/v1/devices` returns them in `status.printers[]`.
- **Paper-out notice.** When a printer's `paper` is `out` and the device's previous heartbeat did not say `out` for a
  printer of that name (or the device had no heartbeat yet), the kernel raises the notice `kernel.devices.paper_out`
  (severity warn, mailed by default like other warn notices; its own row in Pengaturan › Notifikasi as "Kertas printer
  habis"): title "Kertas printer habis di {outlet}", text "Printer {printer} di perangkat {device} kehabisan kertas.
  Ganti gulungan kertasnya agar struk bisa dicetak lagi." (English in the kernel's catalogue), link
  `/app/#/pengaturan/perangkat`, data `{device, device_code, outlet, printer, paper}`. Recipients: the owner, head
  office, and every member assigned to the device's outlet (`rk_members.outlets` names it); members limited to other
  outlets are left out (0010 §5).
- **Once per transition, rate-limited.** The previous status is read under the device row's lock in the statement
  that stores the new one (`store.SwapDeviceStatus`), so heartbeats of one device at once see each change once. The
  notice id is `kernel.devices.paper_out:<device>:<printer hash>:<hour>`, so a printer whose paper flaps out and back
  tells at most once an hour; the per-minute cap of kernel notices (0066 §3) applies too. An older agent's paper out
  (only `status: error` and its message) tells nobody, as before.
- **Web app.** Pengaturan › Perangkat outlet shows, beside a printer's name and status: "Kertas hampir habis" (neutral),
  "Kertas habis", "Tutup printer terbuka", "Offline" (each a red lozenge, in that order), the error, and "Dicek
  {when}". Each is a word on screen inside the printer's list item, so a screen reader reads it with the printer; no
  colour carries meaning alone. English entries in the web catalogue.

### 2. Find-or-create behind a lock, in every mode (amends 0160 §4)

- In database mode, when a unit of work starts (before any record read), the engine reads the control database's
  snapshot (`pg_current_snapshot()`, one statement on the control database, no `postgres_fdw`). The installation's
  mode is read once from `rk_isolation`, in the unit of work's own transaction.
- Every lock taken for a find-or-create then calls `rk_lock_fresh(mark, snapshot)` right after it holds the lock: it
  reads the lock's last holder from `rk_lock_marks` (one row per lock: the hash of its mark, the holder's transaction
  id, a time), raises `40001` when that holder had not committed when the unit of work started, and else records the
  unit of work as the holder. `postgres_fdw` commits the remote transaction before the local one, so a holder
  committed before the snapshot is visible to every remote read that follows it.
- On that `40001` the engine runs the unit of work again (contract 0025) and the new attempt takes the stale locks
  first, sorted by mark, before its snapshot: its reads then include the holder's rows, and a hot key costs one retry,
  not one per waiting writer. A unit of work that still loses after eight attempts answers `409 write_conflict` as
  before.
- Locks that check (every find-or-create path of the kernel, found by reading every advisory and row lock that
  precedes a find, count or create of records):

| Path | Lock | Mark |
| --- | --- | --- |
| Hook `LockKey`: first stock balance (and its lot rows) of an outlet and item, stock lot, serial number, lots wanted by a move, outlet day sales, conversion drafts | `store.LockKey` | `key|<org>|<key>` |
| Hook `Lock` of a record, then rows that point at it (the down payment an invoice deducts, a retention) | an advisory lock on the record before its row lock, database mode only | `key|<org>|row|<model>|<name>` |
| Flow `find`/`find_all` then a write (0025), a mapping's key upsert (0081) | the flow read lock (`store.LockKey`) | `key|flowread:<org>/<model>` |
| Member user record sync (0056) | its advisory lock | `member_record|<org>|<user>` |
| Tree structure changes (0112): the cycle walk | `store.LockTree` | `tree|<org>|<model>` |
| Outlet limit of the plan (0057 §5): the count | its advisory lock | `plan|outlets` |
| Booking page (0130 §4) | already first in its transaction (`WithInsertLock`); unchanged | — |

- Paths that need nothing: locks over kernel tables only (devices, approvals, follows, tags, repeats, webhooks,
  secrets, sessions): kernel tables are always in the control database and read committed. `crm.mark_won`'s "one
  invoice per deal" is serialised by the deal's row, whose concurrent update already fails with `40001` in database
  mode.
- In shared and schema mode nothing changes: no snapshot is read, no mark is written, and every path above already
  takes its lock before its find.
- `rk_lock_marks` is pruned past a day by the minute chores (no unit of work runs that long). It is in no archive
  (`localTables`, like `rk_isolation`): transaction ids mean nothing in another database.

## Decisions made while building

1. **Unknown values are left out, not kept as `unknown`.** 0138 keeps an unknown device status as `unknown` because
   `status` is always sent; `paper`, `cover` and `online` are optional and their absence already means "not known".
   Dropping keeps an old agent's printer byte-for-byte as before and keeps a bad value off the screen.
2. **A heartbeat is never refused for these fields.** They are status only; refusing a heartbeat for a malformed
   `checked_at` would hide the device's queue and shift from head office.
3. **The notice is direct, not an exception.** A printer out of paper stops receipts now; the hourly exception digest
   (0066) would tell an hour late, and the printer's own status already says when it is fixed, so there is nothing for
   head office to resolve. The outlet's members are told because they are the ones who change the roll.
4. **One notice per hour per printer at most**, on top of once per transition, by the notice id: a printer that
   reports out, in, out across a near-empty roll would otherwise tell every 30 seconds.
5. **The previous status is read with the write, not before it.** A read before the write would let two concurrent
   heartbeats both see "not out" and both tell; reading under the row lock in the same statement sees each change once.
6. **Detection instead of reordering.** A hook cannot take its lock before the unit of work's first read (the record
   being saved is read first), and running every database-mode unit of work serializable would retry on kernel tables
   too. Checking the lock's last holder against a start snapshot catches exactly the stale case, and only in database
   mode.
7. **The start snapshot costs one statement per unit of work in database mode**, on the control database. Capturing
   it lazily is not possible: the remote snapshot is taken by whichever statement first reads a record.
8. **A retry takes the stale locks before its snapshot**, so a busy key (one item sold at many tills) costs two
   attempts, not one per waiting writer. Without it, every writer waiting behind a holder would go stale again behind
   the next one and could run out of attempts.
9. **Marks are separate from locks.** Each path keeps its own lock statement (so a rolling upgrade with old and new
   kernels serialises on the same lock); the mark is a second statement after it. A hash collision between two marks
   only costs a spurious retry.
10. **The member record sync takes its lock first in its unit of work**, so it was not racing; it checks anyway (the
    check passes unless the holder committed after its start, then it retries once).

## Limits

- `paper`, `cover`, `online`, `checked_at` are shown only for printers rangka-edge could ask; a browser's printers
  (Web Serial, Bluetooth, the print dialog) have no real-time status.
- The paper-out notice is not sent for `near_end`, an open cover or offline: those show on the page only.
- A transition that happens while the notice cannot be written (the kernel's database fails after the status is
  stored) is logged and not told later.
- Database mode: a find-or-create added later must take its lock through `store.LockKey`, `HookCtx.LockKey` or call
  `store.MarkFresh` after its own lock, or it is racy there as 0160 described.

## Consequences

- Head office sees each outlet printer's paper and cover in Perangkat outlet, and the outlet's people get one notice
  when a roll runs out.
- 0160's race is fixed: in database mode the hooks, flows, mappings, member records, trees and the outlet limit create
  or decide once, as in shared mode. 0160 §4 and its What stays out now say so.
- rangka-edge needs no change. rangka-cloud and the staff console: nothing (they do not read device status).

## Tests

- Go, `internal/api`: `TestPrinterStatusKeepsKnownValues` (known values, other types, a future or over-long
  `checked_at`), `TestPaperRanOut` (transitions per printer name, first heartbeat).
- Go, `internal/store`: `TestSwapDeviceStatusSeesEachChangeOnce` (six concurrent heartbeats, one sees the change).
- Go, `internal/server`: `TestHeartbeatPrinterRealtimeStatus` (stored and listed, bad values dropped, an older
  agent's heartbeat stored as before 0162, cover open and offline); `TestHeartbeatPaperOutNoticeOncePerTransition`
  (six concurrent heartbeats tell the owner and the outlet's kasir once, nothing while still out or within the hour,
  a second transition two hours later, nothing for an older agent's paper out, the notice's words and link).
- Go, `internal/engine` (`freshlock_test.go`, run in shared, schema and database mode with the organisation
  provisioned): `TestFindOrCreateAfterReadSeesLastHolder` (a unit that read records, then waits while another creates
  and commits, creates nothing; two attempts in database mode, one elsewhere), `TestFindOrCreateConcurrentCreatesOnce`
  (six at once, three rounds), `TestLockedRowThenFindSeesLastHolder` (hook `Lock` then find),
  `TestFirstStockBalanceConcurrentCreatesOnce` (four first receipts of an outlet submitted at once: one stock balance
  of the summed quantity), `TestMemberRecordConcurrentSyncCreatesOnce`; `TestFlowCheckThenWriteIsSerialized` now
  provisions its organisation. Without the start snapshot, the first four and the flow test fail in database mode
  (two to six rows, three winners); with it they pass in all three modes.
- Backup: `rk_lock_marks` is in the excluded lists of the organisation archive and the whole-database restore tests
  (`internal/backup/backup_test.go`).
- Web: `test/outletdevices.test.js` `printerFlags`; Playwright `test_printer_paper_and_cover_from_rangka_edge_heartbeat`
  in `web/app/test_screens.py`: a device paired with a code sends heartbeats over its token (paper near its end, then
  out three times with the cover open and offline); the owner's Perangkat outlet on a phone shows each word, and the
  owner has exactly one paper-out notice.
