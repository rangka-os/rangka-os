# 0109 Open portal pages: public URLs, visitors, catalogue and intake

Status: proposed (2 Dec 2026) · Owner of the change: rangka-os (schema, both validators, kernel routes, `web/portal`) ·
Affects: rangka-apps (first `catalogue` and `intake` pages), rangka-cloud (router: per-visitor shaping and log
redaction on `/p/`) · Builds on: 0073 (portal pages, its §2 exposure, §3 links, §6 limits and §9 order pages), 0030 §6
(idempotency keys), 0034 (compute), 0040 §9 · Issues: rangka-os#388 (`catalogue`), rangka-os#387 (`intake`) ·
Leaves to rangka-os#264: the `pay` action and customer accounts (0073 §8)

## Context

- 0073 gives a business pages a customer opens without signing in, but every page is reached by a **token link to one
  record**: an invoice (`document`) or a table (`order_page`, §9). A member makes the link and sends or prints it.
- A business also needs pages anyone may open from a fixed address, with nobody making a link first:
  - a menu or product list in an Instagram bio, a Google Maps listing or a website, from which a customer orders for
    pickup or delivery (rangka-apps#116 online store, #108 toko online);
  - a form for leads, complaints, registrations or service requests, which today arrive by WhatsApp and are retyped
    (rangka-os#387).
- Who the visitor is matters differently per page. A guest at a table needs no name; an order for pickup needs a
  name and a phone number; a complaint form may need neither. The module knows; the kernel must not guess.
- Hosted on Rangka Cloud, every request to a business host spends that business's one shaping bucket
  (rangka-cloud `internal/router` `shape`). A public page lets one visitor slow every member of the business down.

## Decision

The kernel keeps 0073's rules: a module declares a page and fills slots; the kernel renders it and exposes only what
is declared; a visitor is never a member. This contract adds a second way in (open links), a declared visitor, and
two page types that use them.

### 1. Open links

- How a page is reached follows from its type; it is not declared:
  - `document`, `order_page`: token links only (0073 §3). They name one record or one table, and a fixed address
    would open every one of them.
  - `catalogue`, `intake`: open links only (this section). A token-reached catalogue or form is not in this contract.
- An open page's address is `https://<kernel host>/p/<org>/<page>` (the same `/p/` prefix; no fourth segment).
- An optional **anchor** gives one page one address per record instead, with a slug: `/p/<org>/<page>/@<slug>`
  (for example one menu per outlet). The `@` keeps a slug from ever being read as a token.
  - `anchor: {model, field, title}`, all three required: the anchor model, the field of the created record that gets
    it, and the anchor's title field (validator: `portal_slot_missing`).
  - An anchored page has **no** bare address: `/p/<org>/<page>` answers 404, every link names one anchor record.
  - The kernel checks the anchor exists and is readable by the member when the link is made, and that its `active`
    is not false on every request (else 404).
- Open links live in `rk_portal_links` beside token links:
  - new columns `kind text not null default 'token'` (`token`, `open`, `receipt`), `slug text`, `closed_at
    timestamptz`; `token_hash` is null for an open link.
  - `slug` is `[a-z0-9-]{1,40}`, unique per (org, page) over **all** rows including closed ones, so a printed address
    always means the same link. It is empty for an unanchored page's one address. For an anchored link it defaults
    to the anchor's title, lower-cased, non-alphanumerics to `-`, cut to 40 (`-2`, `-3` on a clash); a member may give
    one.
  - **Switching on** (owner or a `share` role): `POST /api/v1/portal/{page}/open {record?, slug?}`. If a row for that
    page and anchor already exists, it is reopened (`closed_at` null) and keeps its id, slug and counts, so the
    actor `portal:open:<id>` that flows and the audit see stays the same. Otherwise a row is made.
    **Switching off**: `POST /api/v1/portal/{page}/open/close {id}` sets `closed_at`.
  - Installing the module publishes nothing: a business decides when its menu or form is public.
  - `GET /api/v1/portal/{page}/links` lists open links too (`kind`, `slug`, `url`, `views`, `last_view_at`,
    `closed_at`); receipt links are listed with the order they name (`?record=`), not here.
  - Open links do not expire (`expires_at` null). A closed one answers `410 portal_link_expired` with the org's name,
    as a revoked token link does, so a printed address says whom to ask.
- The actor of a request on an open link is `portal:open:<link id>` (system actor, as 0073 §3), so rules, flows and the
  audit can tell a public visitor from a table guest (`portal:<link id>`).
- Headers are 0073 §4's, except `X-Robots-Tag`: a `catalogue` page may declare `index: true` to be indexed;
  everything else stays `noindex, nofollow`. `Referrer-Policy: no-referrer` stays. With `index: true` the kernel
  writes the shell's `<title>`, `description` and `og:title`, `og:description`, `og:image` (the org's logo) into the
  HTML it serves, since search engines and link-preview crawlers do not run the page's script.
- `views` counts every GET of `…/data` as in 0073 (the shell alone is not a view, so a crawler that only fetches it is not
  counted); `last_view_at` as in 0073. No per-day history (§7 shows the
  running total).

### 2. Visitors

A page may ask who the visitor is. The kernel validates and writes what the page declares; it stores nothing about
the visitor anywhere else, and the visitor is not a member, has no `rk_users` row and counts toward no plan limit
(0073 §7).

```yaml
visitor:
  name:  {field: customer_name, required: true}       # text, 2 to 60 characters
  phone: {field: customer_phone, required: true}      # normalised to +62…, 9 to 15 digits
  email: {field: customer_email}                      # optional; one address, lower-cased
```

- Keys are a closed set: `name`, `phone`, `email`. Each names a field of the record the page creates (validator:
  `portal_unknown_field`, `portal_field_type` for a field that is not text/data/phone/email). `required` defaults to
  false.
- The kernel normalises a phone: spaces, dashes, dots and brackets dropped; a leading `00` reads as `+`; `0…` and
  `62…` become `+62…`, and one `0` right after `+62` is dropped (`+62 0812…` is `+62812…`); any other
  `+<country>…` is kept as typed (a tourist ordering). The result must be `+` and 8 to 15 digits (E.164), else
  `400 visitor_phone`; an email must have one `@` and a dot after it (`400 visitor_email`); a name is
  trimmed, control characters refused, 2 to 60 characters (`400 visitor_name`). Missing a required key is
  `400 visitor_required` naming the key. These refusals apply where a record is created from the visitor (an order,
  a form). A table's request (call the waiter, ask for the bill) and an estimate never refuse on the visitor: valid
  keys are written, missing or invalid ones are left out.
- Nothing is verified in this contract. A phone is what the visitor typed. Verification by one-time code, and a
  visitor who comes back as a known customer, are the customer accounts of rangka-os#264; when they come, a page adds
  `verify: phone` and this slot does not change shape.
- The page remembers what the visitor typed in the browser's own storage, per page, so a second order does not ask
  again. The kernel keeps no visitor session.
- `order_page` accepts `visitor` too. Its existing `guest: <field>` stays and means `visitor: {name: {field: <field>}}`;
  declaring both is `portal_slot_conflict`.

### 3. `catalogue`

A list of what the business sells; a visitor fills a basket and sends one order for pickup or delivery. It reuses
the order page's machinery (0073 §9: menu, lines, options, estimate, idempotency, refusals) without a table, a
session or requests to staff.

```yaml
# rangka-apps modules/online_order/portal/katalog.rk (example)
type: catalogue
index: true
model: web_order                      # the record a visitor creates
label: {id: Katalog, en: Catalogue}
anchor: {model: outlet, field: outlet, title: outlet_name}   # optional: one address per outlet
menu:                                 # as 0073 §9
  model: item
  filter: "sell_online == true && active != false"
  title: item_name
  price: rate
  group_by: category
  sold_out: sold_out
  description: web_description        # optional, text, at most 280 characters shown
lines: {field: items, item: item, qty: qty, note: note}
options: …                            # optional, as 0073 §9
visitor:
  name:  {field: customer_name, required: true}
  phone: {field: customer_phone, required: true}
fulfilment:                           # optional: how the order reaches the visitor
  field: fulfilment                   # a select of the order model
  values: [pickup, delivery]          # options of that select the page offers
  address: {field: delivery_address, when: delivery}   # text, required when the visitor picks that value
note: note
status: {field: status, open: [new], cancel: cancelled}
estimate: [subtotal, delivery_fee, total]
share: [sales_manager]
```

- **Contact is required.** A catalogue order is fulfilled away from the counter, so `visitor.phone` must be declared
  and required (validator: `portal_visitor_contact`).
- **Routes** (open link; `{base}` is `/p/{org}/{page}` or `/p/{org}/{page}/@{slug}`):
  - `GET {base}` the shell, `GET {base}/data` the page: `org`, `page`, `anchor {title}` when anchored, `menu` (as
    §9, plus `description`), `options`, `visitor` (which keys, which required), `fulfilment` (values with their labels,
    which needs an address), `currency`, `limits`.
  - `POST {base}/estimate` as 0073 §9.
  - `POST {base}/order {lines, visitor, fulfilment?, address?, note?}` creates one record as `portal:open:<link id>`
    with the anchor field set, the visitor fields set, and nothing else from the request. Refusals are §2's visitor
    codes, `400 fulfilment_address` when the chosen value needs an address and none came, and **these of 0073 §9,
    per order**: `order_empty`, `order_too_long` (30 lines), `order_qty` (whole number 1 to 50),
    `order_item_unavailable`, `order_item_sold_out`, the `order_option_*` codes, note and body length,
    `order_refused` (rules of the model or its `_guard` only), and `Idempotency-Key`.
  - **Not** carried over from §9: the per-link bucket (3, then one per 20 s), the 3-open-orders cap per anchor and the
    10-per-10-minutes cap per anchor. On an open link every customer shares the link and the anchor (an outlet), so
    those would cap a whole shop. In their place: §5's per-address and per-link-per-day limits, and at most **3 open
    orders per visitor phone** on the link in the last 12 hours (`409 order_too_many_open`).
- **The visitor's order.** An open page has no "mine" by address: anyone on the same page is anyone. So a created
  order answers `201 {name, url}` where `url` is a **receipt link**:
  - a row of `rk_portal_links` with `kind = 'receipt'`, a token (0073 §3: 32 bytes, only its hash stored), the page,
    `model` = the order model, `record` = the new order, 30 days, `created_by` = `portal:open:<open link id>`;
  - it opens the same page in a read-only **receipt view** at `/p/<org>/<page>/<token>`. A receipt link resolves
    against the page's order model, not its anchor, and a draft order is shown (0073's "draft answers 404" does not
    apply to receipts);
  - the visitor keeps it (the page stores it in the browser and offers "Salin tautan"). Through it, and only through
    it, the visitor sees that order's status and lines, and may cancel it while it is open and at most 2 minutes old:
    holding the receipt token is the authority, the cancel is written as the receipt's actor `portal:<receipt id>`;
  - closing the open link does not revoke receipts (a customer still sees an order made while the shop was open);
    members revoke a receipt like any link of that order;
  - the receipt view shows `receipt: [fields]` of the page, each through 0073 §2, plus lines and status.
- **Payment.** Not in this contract. The response leaves room for it: when rangka-os#264 adds `pay`, a created order
  answers `next: "pay"` and the receipt view shows the pay button. Until then, payment is the business's to arrange
  (on pickup, by transfer, by the static QRIS the receipt may show through 0073 §1 `payment`).
- **Delivery fees** are the order model's compute (a flat fee, a fee per zone, or zero and set by staff later). The
  kernel never reads a price or a fee from the request.

### 4. `intake`

A public form whose answers become one draft record of the module's model.

```yaml
# rangka-apps modules/crm/portal/kontak.rk (example)
type: intake
model: lead
label: {id: Hubungi kami, en: Contact us}
intro: {id: "Ceritakan kebutuhan Anda, kami hubungi dalam 1×24 jam."}   # optional, at most 400 characters
visitor:
  name:  {field: lead_name, required: true}
  phone: {field: phone}
  email: {field: email}
fields:                               # what the visitor fills, in order
  - {field: subject, required: true}
  - {field: message, required: true}
  - {field: budget}
prefill: [subject]                    # optional: fields a link may fill from ?subject=…
thanks: {id: "Terima kasih, pesan Anda sudah kami terima."}
daily_max: 200                        # optional: creates per page per day, default 200, at most 2000
share: [sales_manager]
```

- **Fields** are written, so their rules are stricter than a page that only shows: each must pass 0073 §2 (not
  `hidden_for`, not `hidden: true`) and be one of data, text, long text, select, date, int, float, currency, check,
  phone or email (validator: `portal_field_type`); npwp and color are taken as text, duration as a number. A select
  offers only its options; a link field is not allowed in this contract (it would let a visitor name records), nor
  are multiselect, daterange and money fields (a public form has no control for them). `required` defaults to the field's own `reqd`.
- **The record** is created as `portal:open:<link id>` with the anchor (when declared), the visitor fields and the
  declared fields, nothing else. A submittable model gets a draft (`docstatus` 0); the kernel never submits. The
  module's rules decide what is accepted (refusals shown as 0073 §9: only rules of the model or its `_guard`).
- **Notifying staff is the module's.** A flow on create of the model (`on: create`, `when: created_by startsWith
  'portal:open:'`) sends the bell, email or WhatsApp notice like any other flow. The kernel adds nothing.
- **Answer:** `201 {thanks}`. The visitor gets no link to the record: a form is sent, not tracked. (A module that wants
  tracking declares the record as a `catalogue`-style receipt in a later contract.)
- **Prefill:** `GET {base}?<field>=<value>` fills the listed fields in the form only; the server checks them again on
  submit like typed values. Anything not in `prefill` is ignored.
- **Attachments** are not in this contract (file storage per visitor, scanning and quotas need their own decision).

### 5. Abuse limits for open pages

Open pages have no secret in the URL, so the limits are the only line. On top of 0073 §6 (the `/p/` bucket per
address, 1/s, burst 30):

| What | Limit | Answer |
| --- | --- | --- |
| creates (`order`, `intake`) per address | 5, then one every 30 s | `429 rate_limited`, `Retry-After` |
| creates per open link per day | `daily_max` (intake) or 500 (catalogue) | `429 portal_daily_max` ("Halaman ini sedang ramai, coba lagi besok atau hubungi kami") |
| `estimate` per address | 15, then 1/s | `429` |
| body | 16 KB (catalogue), 8 KB (intake) | `413` |
| text field | 1,000 characters unless the field is shorter | `400 portal_text` |

- **No third-party captcha** (it would send every visitor's address to an outside service). Two cheap checks instead:
  a honeypot field the page hides (filled means `201` with nothing created, so a bot learns nothing), and a form
  token the shell issues (`GET {base}/data` answers `form: <signed, 10 min>`): a create without a fresh one, or sooner
  than 2 seconds after it was issued, is `400 portal_form_stale` and the page fetches a new one silently.
- `Idempotency-Key` as 0073 §9, scoped to the open link and the address.
- Audit: `portal.open.create` (actor `portal:open:<link id>`, target `<model>/<name>`, data: page, link, address hash
  with a daily salt), `portal.open.switch` and `portal.open.close` (actor: the member). Never a visitor's phone or
  email in the audit data: they are in the record, under its row-level security.

### 6. Rangka Cloud

The kernel's buckets live in one process (on Lambda, per instance), so a hosted business also needs the Cloud
router to shape public traffic.

- **Per-visitor shaping before the business bucket.** A request whose path starts with `/p/` first takes a token from
  a bucket per (business, client address): 2/s, burst 40. Past it, `429 rate_limited` with `Retry-After`, and the
  request never reaches the business bucket. Only requests that pass spend the business's package rate. A flood from
  one address then costs that address, not the business's members.
- **Logs.** Today nothing in front of a hosted kernel logs paths: the router keeps no access log (its traffic
  classifier reduces a path to a route group) and the load balancer's access logs are off. That is now a rule, not an
  accident: any access log added later in front of a kernel (load balancer, router, CDN) writes `/p/` paths with every
  segment after `<page>` replaced by `…` (0073 §3).
- **Address.** The router already passes the client address the kernel trusts (`RANGKA_TRUSTED_PROXIES`); nothing
  changes there.
- No new DNS: open pages are paths on the business host (`<slug>.<base>` or its custom domain).

### 7. What the app shows members

- **Halaman publik** under the business's settings lists each installed `catalogue` and `intake` page: its address,
  a switch (open or closed), total views and last view, and "Salin alamat" / "Unduh QR" (a PNG of the address, for a
  counter, a flyer or a bio). An anchored page lists one row per anchor record that has a link, and "Tambah alamat"
  for another record.
- The list comes from `GET /api/v1/portal` (items now carry `type`) and `…/links`.

## Validation

Both validators (Go and `tools/rangka_validate.py`) report the same codes. New ones:

| Code | When |
| --- | --- |
| `portal_slot_missing` | a `catalogue` lacks `menu`, `lines` (with `item`, `qty`), `status` or `visitor`; an `intake` lacks `fields` or `thanks`; an `anchor` lacks `model`, `field` or `title` |
| `portal_slot_unused` | `session` or `requests` on a `catalogue`; `menu`, `lines`, `options`, `fulfilment`, `estimate`, `status`, `receipt` on an `intake`; `index` on anything but a `catalogue`; `visitor` on a `document` |
| `portal_slot_conflict` | `guest` and `visitor.name` both declared |
| `portal_visitor_contact` | a `catalogue` without a required `visitor.phone` |
| `portal_unknown_field` | a `visitor`, `fields`, `prefill`, `fulfilment`, `receipt` or `menu.description` field is not a field of its model; a `fulfilment.values` entry is not an option of its select |
| `portal_field_type` | a `visitor` field is not text, data, phone or email; an `intake` field is a link, table, attachment, image, signature, geo, dynamic link or JSON field; `fulfilment.field` is not a select; `fulfilment.address.field` or `menu.description` is not text |
| `portal_prefill_field` | a `prefill` entry is not in `fields` |
| `schema` | `daily_max` outside 1 to 2000; a `slug` pattern break in fixtures |

`portal_type_unbuilt` keeps refusing `documents` and `booking`.

## Approaches considered

- **Extend 0073 (chosen).** Open links, visitors and two page types inside the existing portal: modules still declare
  slots and never ship HTML or JS, so the public surface stays small and every business's pages look and behave the
  same on a phone. Each new page type costs kernel work; that is the price of the small surface.
- **Free public screens per module** (a module ships its own screens for an anonymous role under row-level security).
  Most flexible, but it opens an anonymous database role and lets any module put any UI in front of the public; 0073
  and 0030 keep customer surfaces apart for exactly that reason.
- **A public API only, the UI built outside the kernel** (for example on the Cloud). Two apps to keep in step per
  business, and self-hosted businesses would get none of it.

## Not in this contract

- `pay` and customer accounts with one-time codes: rangka-os#264 (Zein). §3 leaves `next: "pay"` for it.
- `booking` (slots, calendars, resources): its own contract after this one.
- Attachments on `intake`; link, multiselect, daterange and money fields on `intake`.
- `documents` (a signed-in customer's list): rangka-os#264 v2.
- Custom page themes per business beyond the org's name and logo already shown.

## Order of work

1. This contract, `schema/0.5/portal.json` (`index`, `visitor`, `fulfilment`, `receipt`, `description`,
   `intro`, `fields` objects, `prefill`, `thanks`, `daily_max`), both validators with the codes above.
2. Kernel: `rk_portal_links.kind/slug/closed_at`, open-link member routes, receipt links, open routes for `catalogue` and `intake`, visitor
   normalisation, the receipt link, form token and honeypot, the buckets of §5, audit. Tests per refusal code.
3. `web/portal`: `catalogue.js` (basket, fulfilment, receipt view) and `intake.js`, mobile first, sharing
   `order.js`'s menu and basket parts; the visitor block shared by all three.
4. App: Halaman publik (§7).
5. rangka-apps: one `catalogue` page (online order for pickup and delivery) and one `intake` page (contact form for a
   lead), each with its create flow notifying staff. e2e at phone width per type (rangka-os#388, #387 acceptance).
6. rangka-cloud: the `/p/` per-visitor bucket (§6). It does not wait for the kernel: it protects today's
   `document` and `order_page` traffic too.

## Calls made while writing (check these)

- `catalogue` and `intake` are open-only and `document`/`order_page` token-only; no `access` key.
- An anchored open page has no bare address.
- Slugs are never reused; switching back on reopens the same link.
- Receipt links are their own kind; holding one is enough to cancel within 2 minutes; closing the shop's link keeps
  them.
- §9's per-link and per-anchor caps do not apply to catalogues; 3 open orders per visitor phone instead.
- Foreign phone numbers are accepted in E.164.
- No captcha service; honeypot plus a signed form token.
- Views stay a running total; no per-day history.
- No attachments and no link fields on `intake`.
