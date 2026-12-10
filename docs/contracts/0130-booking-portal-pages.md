# 0130 Booking portal pages: slots, resources and no double booking

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, engine,
kernel routes, `web/portal`, app Halaman publik) · Affects: rangka-apps (a first `booking` page: a barber, a court or a
clinic; `catalogue` and `order_page` pages need nothing new) · Builds on: 0073 (portal pages; §2 exposure, §6 limits,
§9 order pages), 0109 (open links, visitors, catalogue receipts, §5 abuse limits), 0030 §6 (idempotency keys), 0034
(compute), 0110 (action calls) · Issue: rangka-os/rangka-os#388 (part of #338)

## Context

- #388 asks for the three remaining portal types, `catalogue`, `booking` and `order_page`, each with an end-to-end test
  at phone width. On `main`, `order_page` (0073 §9) and `catalogue` (0109 §3) are built and tested at the API and unit
  level; neither has a browser test. `booking` is reserved: both validators refuse it (`portal_type_unbuilt`).
- A barber, a futsal court, a clinic, a photo studio or a car wash takes bookings by WhatsApp today. The owner reads a
  chat, checks a notebook or a calendar, answers "jam 3 sudah ada, jam 4 bisa", and sometimes gives the same hour to
  two people. 0109 left `booking` for "its own contract after this one" (slots, calendars, resources).
- Two visitors pressing "Pesan" for the last free hour at the same moment is the normal case on a busy evening, not an
  edge case. The kernel must give the hour to one of them, also when it runs as several processes (Lambda instances
  on Rangka Cloud), so an in-process lock is not enough.
- Payment on portal pages is not wired: 0073 §8 and 0109 §3 leave a `pay` action to rangka-os#264. Contract 0110
  added action calls (a member presses "Buat link bayar" on a record and a connector's answer lands on a field), but
  nothing on a portal page calls them.

## Decision

`booking` is an open page (0109 §1): reached by an open link, never by a token link; it may be anchored (one address
per outlet). A visitor picks what to book, when and, when the page declares resources, with whom or where; gives the
visitor details of 0109 §2; and gets one booking record and a receipt link, as a catalogue order does. `catalogue`
and `order_page` keep their contracts; this contract adds their browser tests (§8).

### 1. The page

```yaml
# rangka-apps modules/booking/portal/reservasi.rk (example)
type: booking
model: reservasi                      # the record a visitor creates
label: {id: Reservasi, en: Booking}
anchor: {model: cabang, field: cabang, title: nama}   # optional, as 0109 §1: one address per outlet
service:                              # optional: what is booked; its duration is the booking's length
  model: layanan
  field: layanan                      # the booking's link to it
  title: nama
  duration: durasi                    # int field of the service: minutes
  price: harga                        # optional number field shown beside the title (the booking computes its own)
  filter: "active != false"           # optional CEL over the service model, run as the link's actor
resource:                             # optional: who or what is booked (a court, a stylist, a room)
  model: lapangan
  field: lapangan                     # the booking's link to it
  title: nama
  filter: "active != false"
  anchor: cabang                      # optional: the resource's link to the page's anchor; only that anchor's are offered
  any: true                           # optional: the visitor may leave the choice to the kernel
slots:
  start: mulai                        # datetime field of the booking
  end: selesai                        # datetime field of the booking; the kernel writes start + length
  length: 60                          # minutes, when there is no service (default 60, 5 to 720)
  step: 30                            # minutes between two starts (default: length, 5 to 720)
  hours:                              # opening hours per weekday in the organisation's time zone; a day left out is closed
    mon: ["09:00-12:00", "13:00-21:00"]
    tue: ["09:00-21:00"]
    sat: ["08:00-22:00"]
  days: 30                            # how far ahead a visitor may book (default 30, 1 to 180)
  lead: 60                            # minutes from now to the earliest start (default 60, 0 to 10080)
  capacity: 1                         # bookings at once per resource, or per page/anchor without resources (1 to 100)
closed: {model: hari_libur, date: tanggal}   # optional: rows of this model close their date
visitor:
  name:  {field: nama, required: true}
  phone: {field: hp, required: true}
note: catatan
status: {field: status, open: [baru, terkonfirmasi], cancel: batal}
cancel_before: 120                    # minutes before the start a receipt may still cancel (default 120, 0 to 10080)
receipt: [harga]
daily_max: 200                        # creates per open link per day (default 200, 1 to 2000), as intake
share: [kasir]
```

- **Slots of the file.** `slots`, `status` and `visitor` are required (`portal_slot_missing`), and `visitor.phone`
  must be required (`portal_visitor_contact`): a booking is kept or moved over the phone. Not slots of a booking:
  `menu`, `lines`, `options`, `fulfilment`, `estimate`, `requests`, `session`, `guest`, `fields`, `prefill`, `intro`,
  `thanks`, `index`, `customer`, `amount`, `due`, `print`, `payment`, `lifetime_days` (`portal_slot_unused`); `service`,
  `resource`, `slots`, `closed` and `cancel_before` are slots of a booking only.
- **Field types** (`portal_field_type`): `slots.start` and `slots.end` datetime fields of the booking model;
  `service.field` and `resource.field` links of the booking model to their models; `service.title`, `resource.title`
  text; `service.duration` an int; `service.price` a number; `resource.anchor` a link of the resource model to the
  anchor model; `closed.date` a date. Unknown models and fields: `portal_unknown_model`, `portal_unknown_field`;
  hidden fields (0073 §2): `portal_field_hidden`. `resource.anchor` without a page `anchor` is `portal_slot_missing`.
- **Hours** (`portal_booking_hours`): each window is `HH:MM-HH:MM` with the end after the start (`24:00` closes at
  midnight), windows of one day do not overlap, and on a page without a service at least one window is as long as
  `slots.length` (a service's length is data, so a slot that does not fit is simply not offered, §3).
- `status.open` are the statuses in which a receipt may cancel; `status.cancel` frees the slot. Both must be options of
  `status.field` (`portal_unknown_field`).

### 2. Which bookings hold a slot

- A booking holds `[start, end)` unless its status is `status.cancel` or it is a cancelled submitted document
  (`docstatus` 2). A draft and every other status hold: staff move a booking on by status; letting a slot go is a
  cancel.
- The thing that is booked is the resource when the page has one, else the page's anchor (an outlet with one chair),
  else the whole business. Bookings count across every booking page of the same model, so two pages (one per service
  group) never sell one court twice.
- At most `capacity` bookings may hold overlapping times on one resource (a class of 10 seats is `capacity: 10`).
- Members' own writes in the app are not checked: a member may book two customers at once on purpose (a module rule on
  the model can refuse it). A visitor's booking counts every held booking, members' included.

### 3. Routes (open link; `{base}` is `/p/{org}/{page}` or `/p/{org}/{page}/@{slug}`)

- `GET {base}` the shell; `GET {base}/data` the page: `org`, `page`, `anchor {title}` when anchored, `services
  [{name, title, duration, price?}]` (at most 100 that pass `filter`, sorted by title, a duration outside 5 to 720
  minutes left out), `resources [{name, title}]`, `any` and `resource_label` (the resource model's label) (at most 100, sorted by title, only the anchor's when
  `resource.anchor` is declared), `slots {length, step, days: [YYYY-MM-DD], timezone}` (`days` are the dates of the
  window with opening hours and not closed), `visitor`, `fields {note}`, `cancel_before`, `currency`, `form`, `limits`.
- `GET {base}/slots?date=YYYY-MM-DD&service=&resource=` the starts of one day: `{date, length, slots: [{start, end,
  free}]}` with `start` and `end` in RFC 3339 with the organisation's offset. `free` is false when the slot is taken
  (on every resource when `resource` is empty and `any` is set) or starts before now + `lead`. A date outside the
  window or closed answers `slots: []`. Bucket `poe:<address>` (0109 §5's estimate bucket: 15, then 1 a second).
- `POST {base}/book {start, service?, resource?, visitor, note?, form, website}` creates one record as
  `portal:open:<link id>` with the anchor, the service, the resource, `slots.start`, `slots.end`, the visitor fields
  and the note, nothing else from the request; never a price. Refusals:

  | Answer | When |
  | --- | --- |
  | `400 booking_service` | the page has services and none or an unknown one was sent |
  | `409 booking_service_unavailable` | the service no longer passes `filter`, or its duration is not 5 to 720 minutes |
  | `400 booking_resource` | the page has resources and none was sent without `any`, or one not offered |
  | `400 booking_slot` | `start` is no RFC 3339 time, or not a start of §3's grid on its day (outside the hours, not on a step, the slot runs past the window, a closed date, before now + `lead`, past `days`) |
  | `409 booking_taken` | the slot was free when the visitor looked and is held now (with `any`: on every resource) |
  | `409 booking_too_many` | the visitor's phone already holds 3 bookings of this link that start in the future |
  | `409 booking_refused` | a rule of the model or of `<model>_guard` refused (its message; any other message stays in the log) |

  plus 0109 §2's visitor codes, `order_note` (a note over 140 characters, as an order's), `portal_form_stale`, `portal_daily_max`, `rate_limited`, `413` over 8 KB,
  and `Idempotency-Key` (0109 §5, scoped to the open link and the address). The honeypot answers a `201` with a fake
  name and receipt, as a catalogue does.
- Created: `201 {name, url}` where `url` is a receipt link (0109 §3: kind `receipt`, a token, 30 days, made by the open
  link). A booking further ahead than 30 days still gets a 30-day receipt; the visitor asks the business after that.

### 4. No double booking

- The visitor's create runs in one database transaction with a check placed right before the record's insert: it takes
  a transaction-level advisory lock on the thing it holds (§2): `rk_booking|<org>|<model>|r:<resource>`, else
  `…|a:<anchor>`, else `rk_booking|<org>|<model>` (`pg_advisory_xact_lock(hashtextextended(key, 130))`), then counts
  the held bookings that overlap `[start, end)` on that thing. At
  `capacity` it refuses (`409 booking_taken`) and nothing is written. The lock is held until the transaction ends, so
  a second visitor's check for the same resource waits and then sees the first booking (read committed: each
  statement reads what committed before it). The lock lives in Postgres, so it holds across processes and hosts.
- With `any`, the kernel tries the offered resources in title order, each in its own attempt, and books the first one
  whose check passes; when every one is held, `409 booking_taken`.
- The engine gives this a narrow seam: `engine.WithInsertCheck(ctx, model, fn)` makes the next `Engine.Create` of
  `model` in that context call `fn(ctx, tx)` after its rules pass and before its insert. A refusal from `fn` rolls the
  unit back. Nothing else uses it.

### 5. The receipt

- `GET /p/{org}/{page}/{token}/data` of a booking's receipt: `org`, `page`, `anchor` (by title, even if switched off
  since), `currency`, `expires_at` and `receipt {name, status, label, open, cancelled, can_cancel, start, end, service,
  resource, fields, created_at}`; `service` and `resource` are titles, `fields` the page's `receipt` list through 0073
  §2. Never the visitor's contact.
- `POST /p/{org}/{page}/{token}/cancel`: the holder cancels while the status is in `status.open` and now is at least
  `cancel_before` minutes before the start: a conditional update of the status to `status.cancel` as the receipt's
  actor `portal:<receipt id>` (a member's change in between answers `409 booking_not_cancellable`). Audited as
  `portal.booking.cancel`. Bucket `po:<receipt id>` as a catalogue receipt.
- A `url` field (0111) listed in `receipt` is shown as a link that opens in a new tab without a referrer.

### 6. Payment

- Not in this contract: the portal has no `pay` action yet (0073 §8, rangka-os#264), and an action call (0110) is a
  member's button. A booking or an order made from a portal page is paid the way the business already arranges it:
  at the counter, by transfer, or by a staff member pressing an action call such as "Buat link bayar" on the record.
  When that action writes the payment address to a `url` field, listing the field in `receipt` puts it on the
  visitor's receipt (§5), so the customer pays from the same link they already hold.

### 7. Members

- `GET /api/v1/portal` lists booking pages with `type: "booking"`; the open-link routes of 0109 §1 (switch on, close,
  list) take them as they take catalogues. Halaman publik (0109 §7) lists them as "Reservasi".
- Audit: `portal.open.create` for a booking (0109 §5), `portal.booking.cancel` for a receipt's cancel.

### 8. End-to-end at phone width

`web/portal/test_portal.py` builds the kernel, starts a throwaway Postgres, and serves three fixture sites (the
catalogue fixture `open-portal`, the table fixture `order-page`, the booking fixture `booking-portal`). In Chromium at
390 × 844 with touch, for each type it switches the page on as the owner, opens it as a visitor without cookies and:

- **catalogue**: adds two items, picks delivery, types an address and contact, sends, lands on the receipt, sees the
  kernel's total, cancels;
- **order_page**: opens a table's QR link, adds an item, sends, sees the order waiting for the cashier, cancels;
- **booking**: picks a service, a resource and a day, books the first free hour, lands on the receipt, sees the hour
  taken for the next visitor, cancels and sees it free again.

Each scenario fails on a console error, an unexpected HTTP error or failed request, a horizontal scroll at that width,
or a visible control smaller than 24 × 24 px (WCAG 2.5.8; a radio is measured by its label row).

## Decisions

Made while writing and building this contract, with the option most consistent with the existing ones:

1. **Open links only.** A booking page is found from a bio or a map listing like a catalogue; a token per customer
   would need a member first. It reuses 0109's open links, visitor block, form token, honeypot, buckets and receipts.
2. **An advisory lock around a count, not a constraint.** Model tables are generic (0005): the kernel cannot put an
   exclusion constraint on one module's columns, and a `btree_gist` constraint would need an extension the kernel does
   not install. A transaction-level advisory lock taken right before the insert, in the insert's own transaction, gives
   the same guarantee for visitors across processes and also counts members' bookings. A claims table with one row per
   step-cell was considered: it needs cleanup when staff cancel or delete a booking and gets stale after a crash.
3. **The lock key names the model, not the page**, so two pages over one model share a court's hours.
4. **Members are not checked** (§2): a business sometimes double-books on purpose, and the app is where staff fix the
   day. A module that wants a hard rule writes one on the model.
5. **Cancel frees, everything else holds.** No list of "freeing" statuses: a no-show is in the past, and a status that
   should free a slot is a cancel by another name.
6. **A visitor cancels until `cancel_before`** instead of the catalogue's 2 minutes: a booking is made days ahead, and
   the business wants the hour back early enough to sell it again.
7. **Three upcoming bookings per phone per link**, replacing a catalogue's three open orders in 12 hours: a booking
   stays open until its day.
8. **`any` tries resources in title order**: predictable for the business (the first chair fills first) and the same
   order for every request, so concurrent attempts take locks in one order.
9. **Opening hours live in the page file** (a site overrides the page like any unit file), closed dates in a model the
   business edits. Per-resource hours are not in this contract.
10. **`index` stays a catalogue's**, as 0109 decided; a booking page is shared by its address.
11. **No payment wiring** (§6): the portal has no `pay` action, and calling a member's action call from a public page
    would let anyone spend the business's gateway calls. The receipt can show a payment link a member's action call
    wrote.
12. **Times are the organisation's zone** (`config.timezone`): the visitor's device zone is not asked for, the page
    shows times as the business says them ("jam 15.00").

## As built (10 Dec 2026)

- `meta/portal_booking.go` parses the slots, `meta/validate_portal_booking.go` and `check_booking` in
  `tools/rangka_validate.py` validate them, `engine/insertcheck.go` is the seam of §4, `api/portal_booking.go` the routes,
  `web/portal/booking.js` the page and its receipt, `web/portal/test_portal.py` the suite of §8 (`--cluster URL` or
  `$RANGKA_TEST_DATABASE_URL` reuses a running Postgres instead of starting one).
- No new table and no backup change: bookings are module records, receipts are `rk_portal_links` rows (0109).
- No MCP tool and no skill change: no portal page type has either; a page is a module file the existing `.rk` skills
  cover through the schema.
- A model numbered by a counter (`naming: RS-{#####}`) already serialises its creates on the counter row, which hides a
  missing lock in a concurrency test. The server tests therefore hold the booking lock themselves and check that no
  visitor's booking is written until they let go (a removed lock fails them), and the capacity test books a submittable
  model, whose drafts take no counter.
- The test fixture `booking-portal` has an anchored page (services, chairs per outlet, `any`, closed dates) and an
  unanchored class page with `capacity: 2`; `broken-booking-portal` carries every code of §1.
- `broken-portal`'s reserved page now uses `documents`, the one type still refused as `portal_type_unbuilt`.

## Beside waves 1-7 (integration)

- **Public web forms (0129).** A booking page takes `consent` and `notify` as an intake page does (the slots join the
  booking set in both validators and the schema): `/data` carries the consent text and marks a visitor key whose field
  is personal (`personal: true`, the "Data pribadi" mark), `/book` refuses a booking without the ticked box (400
  `portal_consent`, key `consent`) before any slot check, the `portal.open.create` audit entry keeps the consent's hash
  (never the visitor's data), and the `notify` roles get `kernel.portal.submitted` titled "Reservasi masuk: <page>"
  ("Booking received" in English) with the record's name only. The validators warn `portal_personal_consent` when a
  booking page writes a personal field (the visitor's name, phone or e-mail, or the note; an overlay's `personal`
  counts) without `consent`. Attachments stay an intake slot: a booking takes no files.
- **IP allowlist (0114).** `/p/…/slots` and `/p/…/book` are public routes and not behind the allowlist: a visitor at any
  address books. The owner's side (Pengaturan → Halaman publik, `/api/v1/portal`, opening links, change sets) is behind
  it as before.
- **Access log (0123).** A visitor's booking and the slot lists are public reads, never a member's: no `access.*` entry
  is written, even on a `sensitive: true` booking model; the page views stay `portal.view` (0109).
- **OpenAPI (0133).** The document describes the data API under `/api/v1`; the `/p/` routes of booking pages are not in
  it.
- **Locale (0125).** The portal page speaks Indonesian (as every public page); the web app's "Reservasi" type label and
  the notice title go through the translation tables (`T()` in the web app, the kernel's English table).

## Limits

100 services and 100 resources listed; 5 to 720 minutes per slot and per step; 180 days ahead; 10080 minutes of lead and
of `cancel_before`; capacity 1 to 100; 8 windows a day; 8 KB body; 3 upcoming bookings per phone per link; `daily_max`
at most 2000; receipts 30 days.

## Consequences

- A barber or a court puts one address in its Instagram bio; customers see the free hours and book without a chat, and
  two customers can no longer get the same hour from the page.
- Booking records are the module's own: calendars (0118), notifications on create (0116), reports and action calls
  work on them as on any record.
- Every visitor's booking takes one advisory lock and one count over the booking table; a busy court page does a few
  of those a minute.

## Tests

- **Validators (Go and Python, byte-identical):** `kernel/testdata/booking-portal` validates clean;
  `kernel/testdata/broken-booking-portal` has every code of §1 (golden `broken-booking-portal.expected.txt`);
  `make compare-python` covers both sites.
- **API unit (Go):** the slot grid (hours, steps, windows, lead, days, closed dates, a service's length), hours parsing.
- **Server (Postgres):** data, slots and booking end to end; every refusal code; the receipt view and cancel (open,
  late, a member's change in between); idempotent resend; honeypot; the per-phone cap; `any`; capacity; and the
  concurrency test: 12 visitors book one slot at once and exactly one gets `201`, the others `409 booking_taken`, and
  the table holds one booking.
- **Engine (Postgres):** `WithInsertCheck` runs inside the create's transaction and its refusal writes nothing.
- **Web:** node tests of `booking.js` (body, day labels, slot grouping, receipt helpers) and `publik.js`; the
  Playwright suite of §8 at 390 px.
- **Beside waves 1-7:** `TestPortalBookingConsentAndNotify` (consent text and personal mark in `/data`, a booking
  refused without the box and written with it, the consent hash in the audit, the notify role's "Reservasi masuk"
  notice without visitor data); `TestPortalBookingIPAllowlistAccessOpenAPI` (a visitor outside the allowlist books
  while the owner's Halaman publik answers 403, no access entry on a sensitive booking model, no `/p/` route in
  `openapi.json`); `portal_personal_consent` and a `notify` role in `testdata/broken-booking-portal`; `bookBody` with
  consent in `web/portal/test/booking.test.js`; the e2e scenario `booking_consent` (`web/portal/test_portal.py`: the
  class page's "Data pribadi" mark, a booking held on the page until the box is ticked, then made). The fixture's class
  page (`kelas`) asks for consent and notifies `kasir`; its phone is personal.
