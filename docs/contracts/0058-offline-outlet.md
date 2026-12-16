# 0058 Offline outlet: paired PWA devices and the kernel side of edge-sync

Status: accepted (15 Nov 2026) · Owner of the change: rangka-os (kernel, web app) · Affects: rangka-apps
(`modules/pos`), rangka-edge (later, same protocol) · Amends 0006, 0030 §7 and §8, 0048 §5 · Builds on 0003, 0009,
0025, 0027, 0056

## Context
- An outlet must keep selling when the internet drops: take cash, print the receipt, open the drawer, switch cashier,
  close the shift. When the connection is back every transaction reaches the kernel once, on its own or from a
  button, and the cashier can see that it did. (Dede, 14 Nov 2026.)
- Targets: PC and Android tablets and phones now; iPhone and iPad later. The app is the installed PWA, not a native
  app.
- What exists (rangka-os `main` 0f78f9c, rangka-apps `main` 0850f30):
  - The web app is an installable PWA (`pwa.js`, `sw.js`: network first, app shell cached, `/api/` never cached).
  - Work screens with `offline: queue` (the cashier `kasir.rk` has it) keep unsent presses in IndexedDB
    (`outbox.js`), scoped to org and user, replayed in order every 15 s while the tab is open, each with
    Idempotency-Keys (0030 §7). Lost when the browser's data is cleared; another cashier's queue waits.
  - The cashier sale is `pos/pos_sale`: submit = paid; the kernel names it at submit
    (`STRK-{outlet.code}-{YY}{MM}-{#####}`), posts the stock moves and adds to the shift's totals under the read lock
    (0025). A shift is `pos_shift`, named at create (`SESI-…`); its close is `pos_shift_close` (blind, 0027).
  - Kernel: nothing of 0006 (no `rk_edge_*`, no `/edge/*`) and nothing of 0048 §5 (no `rk_devices`, pairing or PIN).
  - rangka-edge: queue, push client and a stub kernel; no device drivers.
  - Barcode scanners already work (they type, `scan.js`). Receipt printers and drawers do not: a browser can only
    reach them through Web Bluetooth, WebUSB or Web Serial, which Chrome and Edge have on Android and desktop and
    Safari does not.

## Decision

### 1. Scope
- **Now:** the PWA on a **paired device** (§2) in Chrome or Edge, on Android and on Windows, macOS or Linux, is a full
  offline cashier. No native app, no extra box.
- **Later, not here:** iPhone/iPad (an outlet hub per 0006, or rangka-edge on a PC as print server); rangka-edge
  device drivers. They use the same protocol (§4), so nothing here is thrown away.
- Money and stock never depend on an LLM. Everything below is deterministic.

### 2. Paired devices (0048 §5, adopted with these changes)
- One table `rk_devices` for browsers and rangka-edge: `id` (`dev_` + 20 hex), `org_id`, `outlet`, `code`, `name`,
  `kind` (`browser` | `edge`), `token_hash`, `created_by`, `created_at`, `last_seen_at`, `revoked_at`. 0006 §2's
  `rk_edge_devices` is this table.
- **Device code.** Each device gets a short code, unique within its outlet, assigned at pairing: `K1`, `K2`, … in
  order, never reused after revoke. It goes into document numbers (§3).
- **Pairing** as 0048 §5 (`#/pasang`, 8-character code, 15 minutes, single use). A browser gets the `rk_device` cookie;
  rangka-edge gets a bearer token (0006 §2). Same table, same revoke.
- **Cashier PIN and unlock** as 0048 §5, with one change for offline: the device keeps the PIN verifier of every
  person who unlocked **online on this device in the last 14 days** (not only the current one), so cashiers can
  switch while offline among people who have worked on this device recently. Someone who never unlocked here online
  cannot start offline. A verifier is dropped on lock-out, on revoke of the device, and when the person is removed
  from the outlet (seen at the next sync).

### 3. Document numbers made on the device
- A document created on a paired device carries a name the device makes, so a printed receipt is final online or
  offline:
  - receipt: `STRK-{outlet.code}-{device.code}-{YY}{MM}-{#####}`, e.g. `STRK-BTR-K1-2611-00042`
  - shift: `SESI-{outlet.code}-{device.code}-{YY}{MM}-{###}`
  - the counter resets each month and runs per device. (Dede chose this over temporary offline numbers.)
- New number scheme token for 0009: `{device.code}`, and a model key `naming_on: device` (schema 0.5) meaning "the
  name comes with the write from a paired device; the kernel checks it instead of making it". The kernel refuses a
  name that does not match the scheme for that device and outlet (`422 device_name_invalid`) or already exists
  (`409 duplicate_name`, unless it is the same idempotency key, then `duplicate`). A gap in a device's sequence is
  not an error; it is shown to head office (exception `device_number_gap`).
- A document of such a model created **without** a device (head office in the browser) keeps the kernel's own
  numbering (0009) under the outlet's normal series, e.g. `STRK-BTR-2611-00007`.
- rangka-apps `pos_sale` and `pos_shift` move to `naming_on: device` with the schemes above.

### 4. One protocol for the browser and rangka-edge (kernel side of 0006 §3–§6)
- The browser's queue sends **events**, not REST replays: `POST /api/v1/edge/events` (0006 §3), authenticated by the
  device cookie (browser) or token (Edge). A REST write from a paired device while online also goes through events,
  so there is one path.
- **Event kinds** (amends 0006 §3):
  - `screen.write` `{screen, model, op: create | submit | cancel | action, name?, body, actor, occurred_at}` (0030 §8): the
    kernel replays it as the `actor`'s write under the device, through the same engine path as the REST API, so module
    code never sees the difference. `sale.recorded` and `sale.voided` are dropped from v1 (never built anywhere); the
    cashier's sale is a `screen.write` of `pos_sale`.
  - `shift.opened`, `shift.closed`: `screen.write` of `pos_shift` / `pos_shift_close` (§6), named for clarity in the
    status list only; same handling.
  - `print.done`, `print.failed`, `device.read` as 0006.
- **`screen.write` payloads by op** (each event carries `key`, `kind`, `seq`, `occurred_at`, `actor`):
  - `create` `{screen, model, body, name?, submit?}`: `submit: true` creates and submits in one unit of work (the paid
    sale); `name` is the device name, taken at submit (at create for a model that is not submittable).
  - `submit` `{model, name, draft, body?}`: `draft` is the key of an earlier `create` event of the same device (its
    stored `ref`) or a draft name the device got online; anything else is `rejected` / `payload_invalid`.
  - `cancel` `{model, name}`: `name` is the submitted document's (device) name.
  - `action` `{model, name, action, args?}`.
  - The answer per event is `{key, status, code?, message?, ref?, record?}`; `record` is the record as REST returns
    it. `ref` is the document name (amends 0006's `model/name`). Rejected outcomes are stored with their code and
    message, so a replay answers the same; a transient kernel failure (lost race, database unreachable, timeout)
    answers the whole request `503` and the device resends the batch (done events come back `duplicate`); any other
    kernel fault is that event's `rejected` / `internal_error`, so one event never blocks the queue.
- `actor` is a member of the device's outlet; the kernel refuses an event whose actor is not (`rejected`,
  `actor_not_allowed`). The actor's roles and row scope apply as if they pressed the button online.
- Rejected codes: `unknown_kind`, `payload_invalid`, `key_conflict`, `actor_not_allowed`, `occurred_at_too_old`,
  `shift_other_device` (§6), `other_device` (§6, a void of a document another device or head office made),
  `approval_needed_offline` (§10), `internal_error`, plus engine refusals that stay refusals (permission,
  `device_name_invalid`, `duplicate_name`, a rule that is not overridden).
- Idempotency, statuses (`accepted` / `duplicate` / `rejected`), order by `(device, seq)`, backoff, and 400-day key
  storage (`rk_edge_events`) as 0006 §3.
- `occurred_at` is when the button was pressed (replaces 0030 §7's `_occurred_at`); the kernel stores it in the audit
  entries and uses it for business dates. The 30-days-back limit of 0030 §7 holds; beyond it `rejected`
  (`occurred_at_too_old`) and head office decides.

### 5. Durable queue on the device (amends 0030 §7)
- The outbox belongs to the **device**, not to a user: one queue per paired device in IndexedDB, each event carrying
  its `actor`. A cashier switch, a closed tab or a reboot keeps it; another cashier's events are sent by the device
  like any other.
- The app asks for persistent storage (`navigator.storage.persist()`) at pairing and shows a warning when the browser
  refuses ("Penyimpanan belum permanen: jangan hapus data browser").
- The service worker sends the queue too (Background Sync where the browser has it), so it drains after the tab is
  closed. Every 15 s while open, at reconnect, and from "Kirim sekarang".
- Unpaired browsers keep 0030 §7 as it is (per-user queue, REST replay).

### 6. Shift open and close offline
- Opening a shift offline: `pos_shift` with a device name (§3) and the opening float; the sales link it by that name.
- Closing offline: the cashier counts the drawer; `pos_shift_close` is queued like a sale. Because events of a device
  arrive in `seq` order, every sale of that shift reaches the kernel before its close, so the kernel's figures are
  complete when it handles the close. The close stays blind (0027): the device shows the cashier nothing it would
  not show online.
- **A shift belongs to one cashier on one device** (Dede, 14 Nov 2026). When another cashier unlocks the device, they
  open their own shift with their own float; the drawer is counted per person, as `own_shift` already requires. A
  device may hold several open shifts (one per cashier); the counter shows the unlocked cashier's own. A sale on
  another device cannot link a shift (`rejected`, `shift_other_device`).
- **Voids offline** (author's call, open to correction): cancelling a receipt on the same day while its shift is
  open works offline, as `screen.write` op `cancel` referencing the sale's device name; the receipt prints "BATAL".
  Only the device that made the receipt voids it (`rejected`, `other_device` otherwise), and its cancel rules (e.g.
  `same_day_void`) still refuse: a void is not a sale already paid, so §10's override does not apply. A receipt
  without `created_device` (made before this change, or by head office) cannot be voided from a device.
- A close the kernel refuses (shift already closed by head office) is `rejected` and listed for head office; the
  counted cash is kept in the event.

### 7. Reference data on the device (kernel side of 0006 §4)
- `GET /api/v1/edge/config` and `GET /api/v1/edge/data/<set>` (0006 §4) for browsers and Edge.
- Data sets = the reference data of the screens bound to the outlet's roles (0030 §8): catalogue items, prices,
  options and option groups (0048 §1), stock available per outlet (0039), tables (0048), tax; plus `staff`: members
  of the outlet with name and role only (no e-mail, no PIN material; verifiers stay per §2).
- Kept in IndexedDB per device, swapped only when a set is complete. Replaces the work screens' "data terakhir"
  cache on paired devices; the screen shows the time of the last complete pull.
- Read-only at the outlet; the kernel wins (0006 §5.3).

### 8. Printing and the drawer from the browser
- The web app gets a printer layer with three transports: **Web Bluetooth** (BLE printers), **Web Serial**
  (Bluetooth SPP/RFCOMM printers and USB-serial, where the browser offers it), **WebUSB** (USB printers the OS
  lets the browser claim). Output is ESC/POS from the receipt print format (0008); the drawer opens with the printer's
  kick command.
- The printer is chosen once per device (Pengaturan → Perangkat → Printer) and remembered; printing works offline.
- A receipt is printed from the local sale, with its device number (§3), before the event is sent.
- **Spike first:** before building, test the pilot outlets' actual printer models on an Android tablet and a Windows
  PC through each transport, and keep only the transports that work. A model no transport reaches is listed as
  "pakai rangka-edge" (later).

### 9. What the cashier sees (the sync pill of 0048 §7)
- Top bar: "Online · semua terkirim", "Offline sejak 12.31 · 8 antre", "Mengirim 3 dari 8…", or "2 ditolak".
- Tapping it opens the queue: each event with time, cashier, what it is (Struk STRK-BTR-K1-2611-00042, Rp 45.000),
  state (antre, terkirim, ditolak with the kernel's reason), "Kirim sekarang", and the time of the last complete
  data pull.
- Sending starts on its own at reconnect; the pill turns to "semua terkirim" only when the kernel answered
  `accepted`/`duplicate` for every event.

### 10. Details settled
- **Totals on the device are binding.** The device computes a document's computed fields (prices, options,
  discounts, PPN, totals, change) with the model's own computes over the pulled data sets, using the web app's CEL
  evaluator (`engine.js`, extended to the dialect `pos_sale` uses; same results as the kernel's on a shared fixture
  set, checked in CI). For a `screen.write` from a paired device the kernel stores the computed money fields the
  device sent, recomputes in shadow, and records `edge_price_drift` when they differ. (Author's call.)
- **Rules on replay.** For device writes `today()` and `now()` evaluate at `occurred_at`. A save or submit rule that
  would refuse the write's own document of a `naming_on: device` model, a document already paid at the outlet (e.g.
  `shift_open` after head office closed the shift), becomes an exception for head office (`rule_overridden`
  `{model, rule, message}`), and the write is accepted. Cancel rules, rules of records a flow writes and rules of
  other models still refuse, as do permissions, the actor check (§4) and `device_name_invalid`. Only computed money
  fields the actor may see (0027) are taken from the device. Approval `when` guards read the device's totals, which
  are binding (sales win). (Author's call.) On a device submit that carries money, the approval guard reads the
  draft's stored totals; the device normally sends create and submit together, so the totals are pinned at create.
- **Approvals offline are blocked** (Dede, 14 Nov 2026). An action that needs an approval online (e.g. a discount
  above `big_discount`'s threshold) is not offered while offline; the screen says "Perlu persetujuan, tunggu online".
- **Actor trust.** The kernel trusts the actor a paired device names (the device is paired by an owner and revocable,
  and the PIN gate is on the device); every write is audited "via device K1". (Author's call.) A stolen device
  cookie or token can therefore act as any PIN-eligible member of that outlet until the device is revoked.
- **Exceptions.** A kernel table `rk_exceptions` (`org`, `outlet`, `device`, `kind`, `ref`, `detail`, `created_at`,
  `resolved_by`, `resolved_at`) with `GET /api/v1/exceptions` for head office and owners, and a list under the sync
  panel for them. Kinds here: `edge_price_drift`, `negative_stock`, `device_number_gap`, `rule_overridden`. (Author's
  call.)
- **Online writes from a paired device** go through `/edge/events` synchronously: the answer carries the per-event
  status and the resulting record, so the cashier still sees a refusal and the kernel's numbers at once. (Author's
  call.)
- **When the number is taken.** The basket stays local on the device until payment; the device name is taken at
  payment (submit). An abandoned basket uses no number. (Author's call.)

### 11. Heartbeat and device status (amendment, 30 Nov 2026, rangka-edge#8)
- `POST /api/v1/edge/heartbeat` (device cookie, PIN session on a device, or Edge token; header `Rangka-Edge-Sync: v1`),
  sent by every paired device about once a minute while it runs:
  `{version, platform, queue: {pending, rejected, oldest_pending_at}, last_push_at, last_pull_at, shift_open,
  printers: [{name, status: ok | error | unknown, error}]}` (at most 16 KB, 8 printers, counts 0 to 1 000 000; text is
  cut to 64 / 200 bytes on a character boundary). Answer `200 {ok, server_time, offline_after_s}`; a malformed body
  (null, trailing data, out of range) is `400 payload_invalid`. `shift_open` is true while a cashier has a shift open on
  the device (the browser keeps it from the counter's session, and stops counting a shift marked more than 16 hours
  ago); being unlocked is not a shift.
- The kernel keeps the last heartbeat on the device (`rk_devices.status`, `status_at`, and `last_seen_at`) and
  `GET /api/v1/devices` returns them (`status`, `status_at`), so head office sees per device how many events wait, when
  it last pulled, and which printer failed.
- **Offline notice.** Every minute the kernel raises a `device_offline` exception (§10, `ref` the device code, detail
  `{name, last_heartbeat_at, pending, shift_open}`) for a device whose last heartbeat is older than 15 minutes **and**
  said a shift was open or events were queued; at most one open per device (a partial unique index, so several kernel
  processes sweeping at once insert one), and one per silence: after head office resolves it, it comes back only after
  a newer heartbeat. Revoking the device resolves it (`resolved_by: revoked`). A device that goes quiet with its shift
  closed and its queue empty (the outlet closed for the night) raises nothing. The next heartbeat resolves it
  (`resolved_by: device`, `back_at` added to detail). The hourly exception notice (0066 as built) tells owner and head
  office. A device that never sent a heartbeat (an older app) raises nothing.
- Nothing in a heartbeat changes money, stock or numbering; it is status only.
- rangka-edge also sends its scanners and scales (`devices`) and its self-update (`update`); the kernel keeps both
  (contract 0138 §4).
- rangka-edge also sends a printer's real-time status (`paper`, `cover`, `online`, `checked_at`); the kernel keeps
  known values, shows them, and tells the outlet and head office once when a printer's paper runs out (contract 0162 §1).

## Conflict rules (0006 §5, restated for this path)
1. Sales win: the kernel accepts the prices and discounts the device charged; a difference with the current price
   list is an exception (`edge_price_drift`), not a correction.
2. Stock follows sales: stock may go negative; exception for head office. Never refuse a sale for stock.
3. Kernel wins for reference data.
4. A void references the sale by its device name; a void whose sale the kernel has not received is `rejected`
   (`not_found`). The device keeps events in `seq` order and sends a void only after its sale was accepted (Plan 2),
   so this is rare.
5. Numbers: §3. No LLM decides any of it.

## Not in this contract
- iPhone/iPad, rangka-edge drivers and the outlet hub (later; same protocol).
- QRIS and card payments offline (they need the network; the screen says so).
- Editing reference data at the outlet.

## Work, in order
| # | What | Repo |
| --- | --- | --- |
| 0 | Printer spike: pilot printer models × (Web Bluetooth, Web Serial, WebUSB) on Android and Windows | rangka-os (throwaway) |
| 1 | `rk_devices`, device codes, pairing, PIN and unlock (§2); partial: the offline verifiers are in Plan 2 | rangka-os |
| 2 | `{device.code}` token, `naming_on: device`, name checks, gap exception; both validators and schema (§3) | rangka-os |
| 3 | `POST /edge/events` with `screen.write`, dedup, actor checks, `occurred_at`; `rk_edge_events` (§4) | rangka-os |
| 4 | `GET /edge/config`, `/edge/data/<set>` incl. `staff` (§7) | rangka-os |
| 4b | Device-side computes: extend `engine.js` to the `pos_sale` dialect, shared fixtures checked against the kernel (§10) | rangka-os |
| 4c | Replay rules for device writes, `rk_exceptions` and its list (§10) | rangka-os |
| 5 | Device outbox, persistent storage, service worker sending, events instead of REST (§5) | rangka-os web app |
| 6 | Offline shift open and close (§6) | rangka-os, rangka-apps |
| 7 | Printer layer and Pengaturan → Perangkat (§8, after the spike) | rangka-os web app |
| 8 | Sync pill and queue panel (§9) | rangka-os web app |
| 9 | `pos_sale`, `pos_shift` to `naming_on: device` | rangka-apps |
| 10 | Heartbeat, device status, `device_offline` (§11) | rangka-os (kernel, web app), rangka-edge |

## Implementation notes (web device layer, rangka-os#262 slice a)
- **Where it lives.** `web/app/deviceoutbox.js` (the device queue, §4–§5), `pair.js` (`#/pasang` pairing and unlock,
  `#/perangkat` device page, §2), `printer-escpos.js` + `printer.js` (§8), `syncpill.js` (§9), `device.css`. The
  device screens are an overlay over the app, so they work before anyone is signed in on the device. `sw.js` imports
  `deviceoutbox.js` and sends the queue on the Background Sync tag `rangka-device-outbox`.
- **Queue.** IndexedDB `rangka-device` (stores `events`, `meta`); `seq` comes from a per-device counter taken in the
  same transaction that stores the event. Sent in `seq` order, at most 100 per request; `accepted`/`duplicate` → sent
  (kept a day for the panel), `rejected` → kept with code and message (only a refused `print.*` / `device.read` can be
  hidden; a queued event or a refused `screen.write` never); no connection, 5xx, 408 or 429 → the same keys go again
  later (2 s doubling to 60 s); `401 device_revoked`, `401 unauthenticated` and `400 unsupported_sync_version` stop
  sending and keep the queue. A repeated key returns the stored event. Events of an earlier device id (a browser
  paired again) are never sent with the new device's cookie; they stay listed. Without IndexedDB the queue lives in
  memory and the pill says so.
- **Offline verifiers (§2).** A good online unlock stores PBKDF2-SHA-256 (100 000 rounds, 16-byte salt) of the PIN for
  that person, kept 14 days. Offline, only people on the outlet's PIN staff list as last pulled online can unlock.
  A verifier is dropped after five wrong offline PINs in a row, on any kernel refusal of that person's online unlock
  (the kernel answers `pin_wrong` alike for a wrong PIN, a cleared PIN, a removed member and a role without PIN), and
  when an online staff list no longer has them; `device_revoked` (from the queue, the staff list or an unlock) drops
  all of them and the unlocked cashier, and the device screens offer pairing again with the queue kept. A proxy
  answering 502/503/504 counts as offline. A 4 to 6 digit PIN is guessable from a stolen device's storage
  whatever the hash; the device cookie (revocable) is the boundary, as §10 "Actor trust" says.
- **Printer (§8).** Five transports: the browser print dialog (default, no drawer), rangka-edge `serve` on loopback
  (`http://127.0.0.1:9180/v1/print`, contract 0045 §1, with its print token), Web Serial, WebUSB and Web Bluetooth.
  The ESC/POS bytes are byte for byte rangka-edge's `printdoc.Receipt` (a shared fixture in
  `web/app/test/fixtures/receipt-escpos.json`, odd values included). The drawer opens only for a paid receipt with a
  `cash` payment, once per receipt on the device (job ids kept in localStorage, as rangka-edge's first-try rule),
  never for a copy, a void, card, transfer, e-wallet or QRIS.
  Each try queues `print.done` or `print.failed` on a paired device. No transport has been certified on real
  hardware yet: the spike (Work row 0) waits for the pilot printers.
- **Receipt content (F&B pilot G1, G2).** The thermal receipt follows module pos's HTML `pos_receipt` (it adds each line's options, whose
  price extras are already inside the line's rate): options and promos under each line, subtotal, bill promo, member and points discounts, bill discount, service charge, PBJT,
  rounding, TOTAL, deposit, split payments, change. The print job carries `cashier` (the unlocked person's name),
  `time` (the sale's "HH.MM" in the outlet's zone; else the wall clock written in `sold_at`) and `table` (the open
  bill's table name when the device prints one; else the record's link value: device sales do not carry table bills
  yet, so a device receipt prints the link value). `/edge/config` carries `receipt_header` (the org letterhead's `legal_name`, `address`,
  `phone`, `npwp`; never the logo path, bank accounts or signatory) so a device receipt has the same head as the
  browser's. Emoji in names are dropped (escpos.Clean). Checked on paper on a Panda PRJ-58B (Rongta RPP210A) over USB;
  over macOS Bluetooth serial a write to a printer that is off still "succeeds", so `print.done` there is not proof of
  paper (pilot finding F-P1).
- **Not wired yet (slice a).** Superseded by the slice b notes below.

## Implementation notes (paired counter, rangka-os#262 slice b)
- **Device-side computes (Work row 4b).** `engine.js` `prepare(model, rec)` is the kernel's create path for a new
  record: inputs kept as their field types keep them (`store.Coerce`), typed defaults, every field filled with its
  type's zero, then the computes in the kernel's dependency order (`computeOrder`), each result coerced (a failing
  compute stores the zero value; a date the kernel could not compute is `""`). A link reads its record with the linked
  model's zero values (a missing record is its name), the globals `tax`, `user`, `device`, `org` come from
  `META.globals`, and the dialect grew lists, `in`, `true`/`false`, quoted text with escapes, `replace`, `matches`,
  `string()`, `double()`, `days_between`, `round(x, places)` and text + text. `int / int` (integer division in the
  kernel) stays outside the dialect a device computes. Currency fields are float64 in the kernel (`store.Coerce`), so
  the device's IEEE arithmetic is the kernel's.
- **Shared fixtures, checked in CI.** `web/app/test/fixtures/cel-parity.json` (expressions) and
  `pos-sale-parity.json` (the rangka-apps `pos_sale` with promotions and loyalty, 21 cases: packs, item promos,
  bill promos with caps and codes, a free gift, member discount against the bill promo, points and their cap,
  deposit, split payment, WhatsApp numbers, a non-PKP org, half-rupiah lines). The kernel computes each case through
  its own `normalize` + `prepare` with the linked records loaded as a scope loads them
  (`kernel/internal/engine/pos_parity_test.go`; `-update` writes the wants) and `engine.js` must reach the same values
  (`web/app/test/engine.test.js`). The kernel workflow runs the web unit tests and `tools/pos_parity_models.py
  --check`, which warns when rangka-apps' models moved away from the fixture's snapshot (regenerate, rerun `-update`,
  review the diff: a changed want is a changed price at the counter).
- **Reference data (Work row 4).** `web/app/devicedata.js` pulls `/edge/config` and every data set but `staff`
  (pair.js keeps that) by cursor and stores them as one IndexedDB value (`edge_data`, plus `data_pulled_at`) only
  after all arrived. `/edge/config` now also answers `naming: {model: pattern}`: the pattern of every `naming_on:
  device` model after the org's `config.numbering` override (`Engine.DevicePattern`), so device and kernel render the
  same scheme.
- **Numbers (§3).** `deviceData.takeName(model)` renders the pattern with the device code, the outlet's fields
  (`code`) and the date in the outlet's time zone, and counts per rendered prefix (so per device, model and month) in
  IndexedDB meta `numbers` under a Web Lock. `/edge/config` carries `numbers`
  ({model: {period: last}}, this device's series only, for the periods it may still name in: this one and the one
  before, or "" without a reset), and the next number is max(local counter, kernel's last) + 1. That covers a counter
  that fell behind the kernel while the pairing stayed (storage restored from an older copy, the counter lost alone).
  Clearing the browser's storage also clears the pairing: the device pairs again with a new id and code and its
  series starts at 1 without clashing; sales still queued on it are lost with the storage (F&B pilot G8).
- **The counter on a paired device (Work rows 5, 6).** With a paired device, an unlocked cashier and a pulled config
  that names the document model, the counter computes the cart with `prepare()` over the pulled records (no
  "perkiraan": the totals are binding), shows rule errors except those that read `user.` or a link whose records the
  device does not pull (outlet, session: the kernel checks those), takes the number at payment and queues one
  `screen.write` `create` + `submit` carrying the computed record. Online the queue sends at once and the answer
  shows (a refusal keeps the cart and stays in the queue panel); offline the receipt is final ("Tersimpan di
  perangkat", printable from the device's own record through `RA.printer`). A session of a model named on the device
  opens the same way with the device's number (kept locally while its event waits) and closes as a `create` +
  `submit` of the close model. Browsers that are not paired keep 0030 §7.
- **Audit round 1 (same slice).** Online, a paired counter takes the kernel's preview (`POST /compute`: every rule,
  and fields the device never receives, such as a shared voucher code hidden from the cashier) and sends those
  numbers; offline it computes with `prepare()` and refuses checkout values that are not pulled records (a voucher or
  coupon code, points, a deposit: "... perlu koneksi internet"), which the kernel would refuse after the receipt was
  printed. A set: value whose field defaults to the clock (the sale's date) is left out of the device's body, so it is
  the day of the press. The number's month and `occurred_at` are one moment, and `clock()` on the device is in the
  outlet's zone. `/edge/config` leaves out a pattern with `{outlet.code}` while the outlet has no code (the device
  writes through REST until head office sets it). The CEL `device` global has `event`: true only while the unit of work
  is a device event write (a live request from a paired browser carries `device.id` but `event` false), so modules
  relax a guard for what already happened at the outlet without relaxing it for live writes.
- **rangka-apps (Work row 9).** pos 1.8.0: `pos_sale` and `pos_shift` with `naming_on: device`
  (`STRK-{outlet.code}-{device.code}-{YY}{MM}-{#####}`, `SESI-{outlet.code}-{device.code}-{YY}{MM}-{####}`: the
  shift keeps four digits so head office's series is unchanged), `pos_sale.sold_at` (default `now()`, so the press
  time on a device), flow `pos_sale_on_submit` no longer refuses a device event's sale on a shift closed meanwhile (§10),
  flow `pos_shift_on_create` accepts a device event's shift though the cashier has another open one (§6), and the
  store-only rule of rangka-apps#104 repeated as guard `not_a_store` in `pos_shift_on_create` and, for device events, in `pos_sale_on_submit`, because a device
  write turns the shift's own rules into exceptions. Day-one scenarios `tests/day_one_offline.py` cover a named
  device sale, price drift, a number gap, a sale after the close, a second shift and a warehouse device.
- **rangka-apps, late receipts (pos 1.13.0, card t_d7335f28).** A sale a device sends after head office closed its
  shift is settled by its own journal, so head office no longer corrects the cash or the surplus by hand (doing so now
  would book it twice). The close writes `pos_shift.closed_at` (its submit time; a device's close: `occurred_at`) and
  `close_date`. A receipt with `sold_at <= closed_at` was in the counted drawer: `gl_pos_sale_post` lines 12 to 14 post
  cash Dr 6-1300 / QRIS Dr 1-1200, Cr 1-1150 on the close's `close_date`, the shift keeps `late_count`,
  `late_cash_total` and `late_qris_total`, and its `cash_difference` (the one `kasir_ringkas` shows) leaves that cash
  out. A receipt with `sold_at > closed_at` (or on a shift closed before `closed_at` existed) was not in the count: it
  stays in 1-1150 and head office gets a second `rule_overridden` exception, rule `sold_after_count`; head office
  settles it by cancelling the close and counting again. Each late receipt has a tracker `pos_late_sale` (kind
  `settled`, `after_count`, or `counted` once its shift is reopened). Cancelling the close (reopen) moves the shift's
  live late receipts into its sales totals and reverses their settlement lines on their own date, so the next close
  settles them with the rest on its own date. A void reverses only the journal lines still standing and never takes a
  late receipt off sales totals that never held it; head office may void a late receipt while its shift stays
  closed. A period locked by Tutup buku refuses a late receipt like any other posting of that date. Known limit: the
  comparison trusts the till clock against the time head office submits the close (the till may run up to 5 minutes
  ahead; drift is visible through `occurred_at`).

## Consequences
- A paired PC or Android device sells, prints, switches cashier and closes the shift without internet, and nothing it
  recorded is lost or doubled.
- Receipts carry their final number from the moment they are printed.
- rangka-edge and a future iOS hub plug into the same events and data sets.
