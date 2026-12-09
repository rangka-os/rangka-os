# Open Portal Pages (rangka-os) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship contract 0109's rangka-os part: open links (`/p/<org>/<page>` and `/@<slug>`), declared visitors, the `catalogue` and `intake` page types with receipts, the §5 abuse limits, the portal web pages and the app's "Halaman publik" screen.

**Architecture:** The schema and both validators learn the new slots first. `rk_portal_links` gains `kind`/`slug`/`closed_at`. `portalResolve` takes a third way in (open links), next to token and receipt links. Catalogue and intake handlers reuse the order-page machinery after a refactor with no behaviour change. `web/portal` splits `order.js`'s menu and basket into `menu.js` so `catalogue.js` can use them. `intake.js` and a shared `visitor.js`/`open.js` sit beside it. The member app gets one settings screen, `publik.js`.

**Tech Stack:** Go 1.24+ (kernel, `net/http` ServeMux patterns), PostgreSQL 16 (RLS), JSON Schema 2020-12, Python 3 + `jsonschema` (`tools/rangka_validate.py`), plain ES5 browser JS with `node --test` units, React (UMD) in `web/app`.

**Spec:** `docs/contracts/0109-open-portal-pages.md` (builds on `docs/contracts/0073-portal-pages.md`; read both). Scope here: "Order of work" items 1 to 4. rangka-apps pages, the rangka-cloud router and `pay` (rangka-os#264) are out of scope.

## Global Constraints

- Public repository: no other ERP product is named anywhere (code, comments, fixtures, commits, PR text).
- Both validators print byte-identical reports. Every new check runs in the same order with the same `where` and message in `validate_portal.go` and `rangka_validate.py`.
- `catalogue`, `intake`: open links only. `document`, `order_page`: token links only. There is no `access` key.
- Open address: `/p/<org>/<page>`, or `/p/<org>/<page>/@<slug>` when anchored. An anchored page's bare address answers 404.
- Slug: `^[a-z0-9-]{1,40}$`. It is unique per (org, page) across all open rows, closed ones included. It is `''` for an unanchored page.
- The open actor is `portal:open:<link id>`; the receipt actor is `portal:<receipt id>`. A token link's actor stays `portal:<link id>`.
- Closed open link: `410 portal_link_expired` with `org`, the same answer as a revoked token link.
- Visitor phone: drop spaces, `-`, `.`, `(`, `)`. A leading `0…` or `62…` becomes `+62…`. Any other `+<cc>…` is kept. The result must match `^\+[1-9][0-9]{7,14}$` (`+` and 8 to 15 digits), else `400 visitor_phone`.
- Visitor email: trimmed and lower-cased. It has exactly one `@` and a `.` after it, at most 254 characters, else `400 visitor_email`. Visitor name: trimmed, control characters refused, 2 to 60 characters, else `400 visitor_name`. A missing required key answers `400 visitor_required` with `error.key`.
- §5 limits: creates per address: 5, then 1 every 30 s. Creates per open link per day: intake `daily_max` (default 200, at most 2000) and catalogue 500, answering `429 portal_daily_max` with the message "Halaman ini sedang ramai, coba lagi besok atau hubungi kami". `estimate` per address: 15, then 1/s. Body: 16 KB catalogue, 8 KB intake, `413`. Text: 1,000 characters, `400 portal_text`.
- Form token: `GET {base}/data` answers `form` (signed, valid 10 min). A create without a valid one, or sooner than 2 s after it was issued, is `400 portal_form_stale`. Honeypot body key `website`: a non-empty value answers `201` and creates nothing.
- Catalogue: per-phone cap of 3 open orders per open link in 12 h (`409 order_too_many_open`). §9's per-link bucket and per-anchor caps do not apply.
- Receipt: a `kind = 'receipt'` row with only its token hash stored, 30 days, `created_by = portal:open:<open id>`. It shows a draft order. Holding it allows a cancel while the order is open and at most 120 s old.
- Audit kinds: `portal.open.create` (data: page, link, `addr`, an address hash with a daily salt), `portal.open.switch`, `portal.open.close`. No visitor phone or email in audit data, ever.
- Headers: as 0073 §4. Only the shell of an `index: true` catalogue's open link sends `X-Robots-Tag: index, follow` and gets server-written `<title>`, `description`, `og:title`, `og:description` and `og:image`.
- Copy is Bahasa Indonesia. Fixed strings from the spec are used verbatim: "Halaman publik", "Salin alamat", "Unduh QR", "Tambah alamat", "Salin tautan".
- No third-party captcha. Nothing about a visitor is stored outside the created record (the browser's own `localStorage` aside).

## Review Focus

1. **Many visitors behind one Wi-Fi or carrier NAT** share the create bucket (5, then 1 every 30 s). The sixth visitor must get `429` with `Retry-After`, and the page must say how long to wait instead of failing silently. Pinned in Task 10 (`TestPortalOpenCreateBucket`) and Task 14 (`open.test.js` "429 shows the wait").
2. **A phone that slept past the 10-minute form token** must not lose the visitor's basket or form. The page refetches `/data` once, resends once, and never loops. Pinned in Task 13 (`open.test.js` "stale form token is refreshed once").
3. **A resend after a dropped connection** (same `Idempotency-Key`) must answer the same order with a working receipt URL. No plaintext receipt token may sit in `rk_idempotency`. Pinned in Task 11 (`TestPortalCatalogueIdempotentReceipt`).
4. **A new anchor whose title matches a closed link's slug** must get `-2` and never reuse the old printed address. Pinned in Task 8 (`TestPortalOpenSlugNeverReused`).
5. **An outlet switched off (`active: false`) while customers hold receipts**: the outlet's catalogue answers 404, but receipts still open and still show status. Pinned in Task 12 (`TestPortalReceiptSurvivesAnchorOff`).

---

## File Structure

| File | Responsibility |
| --- | --- |
| `schema/0.5/portal.json` (+ `kernel/internal/schema/0.5/portal.json` via `make sync-schemas`) | New slots and types |
| `kernel/internal/meta/portal.go` | Parse the new slots; `PortalBuilt`; `Open()`, `Anchored()`, `LinkModel()`; guest alias |
| `kernel/internal/meta/validate_portal.go`, `tools/rangka_validate.py` | Slot table per type; catalogue, intake and visitor checks; new codes |
| `kernel/testdata/open-portal/**` | Valid fixture, used by the validators and the server tests |
| `kernel/testdata/broken-open-portal/**`, `kernel/testdata/broken-open-portal.expected.txt` | Every new code once |
| `kernel/internal/store/system.sql` | `rk_portal_links` migration |
| `kernel/internal/api/portal.go`, `portal_order.go`, `portal_order_more.go` | Refactor to shared pieces; resolve dispatch |
| `kernel/internal/api/portal_visitor.go` (new) | Visitor normalisation and writing visitor fields |
| `kernel/internal/api/portal_open.go` (new) | Open-link member routes, open resolve, slugs, shell meta, logo |
| `kernel/internal/api/portal_guard.go` (new) | Form token, honeypot, §5 buckets, daily max, address hash, create audit |
| `kernel/internal/api/portal_intake.go` (new) | Intake data and submit |
| `kernel/internal/api/portal_catalogue.go` (new) | Catalogue data, estimate and order; receipts |
| `kernel/internal/api/meta.go` | `portals` in member meta |
| `web/portal/menu.js` (new, extracted from `order.js`) | Menu list, option sheet and basket helpers |
| `web/portal/visitor.js`, `web/portal/open.js` (new) | Visitor block; form-token and honeypot posting |
| `web/portal/catalogue.js`, `web/portal/intake.js` (new) | The two pages and the receipt view |
| `web/portal/portal.js`, `index.html`, `portal.css` | Dispatch, script tags, styles |
| `web/app/publik.js` (new), `api.js`, `shell.js`, `index.html`, `sw.js` | Halaman publik |

## Commands used throughout

- Go without a DB: `cd kernel && go test -count=1 ./internal/<pkg> -run '<regex>' -v`
- Go with a DB (server and store tests skip without one):
  `cd kernel && URL=$(PGTEMP_STATE=.pgtemp-0109 scripts/pgtemp.sh start) && RANGKA_TEST_DATABASE_URL="$URL" go test -count=1 ./internal/<pkg> -run '<regex>' -v; PGTEMP_STATE=.pgtemp-0109 scripts/pgtemp.sh stop`
- Live Python parity inside Go golden tests (python3 has no `jsonschema` on this machine):
  `cd kernel && uv run --quiet --no-project --with jsonschema -- go test -count=1 ./internal/meta -run '<regex>' -v`. Passing means no "python reference not run" line.
- The Python validator alone: `cd kernel && uv run --quiet --no-project --with jsonschema python3 ../tools/rangka_validate.py <apps> --site <site>`
- Browser JS units: `node --test web/portal/test/*.test.js`, `node --test web/app/test/*.test.js` (from the repo root)

---

### Task 1: Schema for the new slots

**Files:**
- Modify: `schema/0.5/portal.json` (properties; the `type` description; `anchor` description; `fields`; `menu`)
- Modify (generated): `kernel/internal/schema/0.5/portal.json` via `make sync-schemas`
- Test: `kernel/internal/schema/schema05_test.go`

**Interfaces:**
- Produces: the schema keys `index` (boolean), `visitor` {`name`|`phone`|`email`: {`field` (name pattern, required), `required` boolean}, additionalProperties false}, `fulfilment` {`field`, `values` (1..10 names), `address` {`field`, `when`}, required [`field`, `values`]}, `receipt` (names, at most 12), `menu.description` (name), `intro` and `thanks` (label objects, values maxLength 400), `fields` (array of at most 20 items, each `anyOf` a name string or {`field`, `required`?}), `prefill` (unique names), `daily_max` (integer 1..2000). `anchor` keeps `required: [model, field]`.

- [ ] **Step 1: Write the failing test** `TestSchema05OpenPortalExamples` in `schema05_test.go`. It builds the spec's `katalog.rk` (§3, with `options` left out) and `kontak.rk` (§4) examples as `map[string]any` and asserts:

```go
if errs := s.Validate("portal", FromData(katalog)); len(errs) != 0 { t.Errorf("catalogue example: %v", errs) }
if errs := s.Validate("portal", FromData(kontak)); len(errs) != 0 { t.Errorf("intake example: %v", errs) }
for _, n := range []int64{0, 2001} { kontak["daily_max"] = n; if errs := s.Validate("portal", FromData(kontak)); len(errs) != 1 { t.Errorf("daily_max %d: %v", n, errs) } }
kontak["daily_max"] = int64(200)
kontak["visitor"].(map[string]any)["address"] = map[string]any{"field": "x"} // closed set of keys
if errs := s.Validate("portal", FromData(kontak)); len(errs) != 1 { t.Errorf("visitor key: %v", errs) }
```

- [ ] **Step 2: Run it and confirm it fails**

Run: `cd kernel && go test -count=1 ./internal/schema -run TestSchema05OpenPortalExamples -v`
Expected: FAIL (additional properties `index`, `visitor`, …)

- [ ] **Step 3: Edit `schema/0.5/portal.json`** with the keys under Interfaces. The description says "Built types: document, order_page, catalogue, intake". Then run `cd kernel && make sync-schemas`.

- [ ] **Step 4: Run the schema package**

Run: `cd kernel && go test -count=1 ./internal/schema -v 2>&1 | tail -5`
Expected: PASS (this includes the embedded-copy equality test)

- [ ] **Step 5: Commit**

```bash
git add schema/0.5/portal.json kernel/internal/schema/0.5/portal.json kernel/internal/schema/schema05_test.go
git commit -m "schema: portal slots for open pages (contract 0109)"
```

### Task 2: Parse the new slots in `meta`

**Files:**
- Modify: `kernel/internal/meta/portal.go:13-16` (`PortalBuilt`), `:47-78` (`Portal`), `:80-138` (`parsePortal`), `:162-180` (`Registry.Portal`, `LinkModel`)
- Test: `kernel/internal/meta/portal_test.go`

**Interfaces:**
- Produces (exact names, used by Tasks 4-15):

```go
var PortalBuilt = map[string]bool{"document": true, "order_page": true, "catalogue": true, "intake": true}
const PortalIntakeDailyMax, PortalIntakeDailyMaxCap, PortalCatalogueDailyMax = 200, 2000, 500
type PortalVisitorKey struct{ Field string; Required bool }
type PortalVisitor struct{ Name, Phone, Email PortalVisitorKey }
func (v PortalVisitor) Declared() bool // any key has a Field
type PortalFulfilment struct{ Field string; Values []string; AddressField, AddressWhen string }
type PortalInput struct{ Field string; Required, RequiredSet bool } // RequiredSet: declared in the file, else the field's own reqd
// new Portal fields:
//   Index bool; Visitor PortalVisitor; Fulfil PortalFulfilment; Receipt []string; MenuDescription string
//   Intro, Thanks Label; Inputs []PortalInput; Prefill []string; DailyMax int
func (p *Portal) Open() bool     // catalogue or intake
func (p *Portal) Anchored() bool // AnchorModel != ""
func (p *Portal) LinkModel() string // order_page and anchored open pages: AnchorModel; unanchored open pages: ""; document: Model
```

- [ ] **Step 1: Write the failing test** `TestParsePortalOpen` in `portal_test.go`. It loads three docs with `rk.LoadBytes`: the spec's `katalog.rk` and `kontak.rk`, plus an `order_page` with `guest: tamu`. It asserts:

```go
if !k.Open() || !k.Anchored() || k.LinkModel() != "outlet" || !k.Index || k.Visitor.Phone != (PortalVisitorKey{"customer_phone", true}) { t.Fatalf("catalogue = %+v", k) }
if k.Fulfil.Field != "fulfilment" || len(k.Fulfil.Values) != 2 || k.Fulfil.AddressField != "delivery_address" || k.Fulfil.AddressWhen != "delivery" || k.MenuDescription != "web_description" { t.Fatalf("fulfil = %+v", k.Fulfil) }
if c.DailyMax != 200 || len(c.Inputs) != 3 || !c.Inputs[0].RequiredSet || c.Inputs[2].RequiredSet || c.Prefill[0] != "subject" || c.Thanks.Text() == "" { t.Fatalf("intake = %+v", c) }
if c.LinkModel() != "" || c.Anchored() { t.Fatal("unanchored intake names no model") }
if o.Visitor.Name != (PortalVisitorKey{Field: "tamu"}) { t.Fatalf("guest alias = %+v", o.Visitor) } // contract 0109 §2
```

A `daily_max` outside 1..2000 parses as 200.

- [ ] **Step 2: Run it and confirm it fails**

Run: `cd kernel && go test -count=1 ./internal/meta -run TestParsePortalOpen -v`
Expected: FAIL (`undefined: PortalVisitorKey`)

- [ ] **Step 3: Implement the parsing.** `Fields` keeps only string entries (document). `Inputs` keeps only object entries (intake). The guest alias applies when `guest` is set and `visitor.name` is not. `Registry.Portal` also requires a catalogue's `MenuModel` and, for any open page with `Anchored()`, the anchor model.

- [ ] **Step 4: Run the meta package**

Run: `cd kernel && go test -count=1 ./internal/meta -v 2>&1 | tail -3`
Expected: `ok`

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/meta/portal.go kernel/internal/meta/portal_test.go
git commit -m "meta: parse catalogue, intake and visitor slots (contract 0109)"
```

### Task 3: Python validator, fixtures and golden file

**Files:**
- Modify: `tools/rangka_validate.py:2988-2994` (constants), `check_portal` (3052), `portal_slots` (3124), `check_order_page` (3156); new `portal_anchor`, `check_menu_extras`, `check_visitor`, `check_intake`
- Create: `kernel/testdata/open-portal/{apps/toko/app.rk, modules/jual/module.rk, modules/jual/roles/{kasir,kantor}.rk, modules/jual/models/{cabang,barang,pesanan_web,pesanan_web_baris,prospek}.rk, modules/jual/portal/{katalog,katalog_cabang,kontak}.rk, site/{config.rk,features.rk,letterhead.rk,brand/logo.svg}}`
- Create: `kernel/testdata/broken-open-portal/**` (the same models; one page file per code below), `kernel/testdata/broken-open-portal.expected.txt`
- Modify: `kernel/testdata/broken-portal/modules/tagih/portal/reserved.rk` (`type: catalogue` becomes `type: booking`)
- Modify: `kernel/Makefile` (`compare-python`: add both new fixture pairs after the `broken-portal` line)

**Interfaces:**
- Produces: the fixture model and page names that the server tests (Tasks 8-12) rely on:
  - `cabang` {`nama` data, `active` check}
  - `barang` {`nama`, `harga` currency, `grup` data, `habis` check, `dijual` check, `keterangan` text}
  - `pesanan_web` {`cabang` link, `nama_pelanggan` data, `hp` phone, `email` data, `pengiriman` select [`ambil`, `antar`], `alamat` text, `catatan` data, `status` select [`baru`, `proses`, `batal`] with default `'baru'`, `baris` table of `pesanan_web_baris`, `subtotal`, `ongkir` (`pengiriman == 'antar' ? 10000 : 0`), `total` computes}
  - `pesanan_web_baris` {`barang` link, `qty` int, `catatan` data, `harga`, `jumlah` computes}
  - `prospek` {`nama` data, `hp` phone, `email` data, `subjek` select [`harga`, `layanan`, `lain`], `pesan` text required, `anggaran` currency, `tanggal` date}
  - Pages: `katalog` (catalogue, unanchored, `index: true`, visitor name and phone required, fulfilment with address `when: antar`, `receipt: [pengiriman, total]`, `estimate: [subtotal, ongkir, total]`). `katalog_cabang` (catalogue anchored `{model: cabang, field: cabang, title: nama}`). `kontak` (intake, visitor name required, phone, email; fields `subjek` required, `pesan` required, `anggaran`; `prefill: [subjek]`; `daily_max: 3`; `thanks`).
- Produces: these Python names and the check order. Go must mirror them in Task 4.

```python
PORTAL_TYPES = [... unchanged]; PORTAL_BUILT = {"document", "order_page", "catalogue", "intake"}
PORTAL_SLOT_ORDER = ["customer", "amount", "due", "fields", "print", "payment", "anchor", "menu", "guest", "note", "status", "options",
                     "requests", "estimate", "session", "index", "visitor", "fulfilment", "receipt", "intro", "prefill", "thanks",
                     "daily_max", "lifetime_days", "lines"]
PORTAL_SLOTS = {  # allowed per type, beyond type/model/label/share/$schema
  "document":   {"customer", "amount", "due", "fields", "print", "payment", "lines", "lifetime_days"},
  "order_page": {"anchor", "menu", "lines", "guest", "note", "status", "options", "requests", "estimate", "session", "visitor", "lifetime_days"},
  "catalogue":  {"index", "anchor", "menu", "lines", "options", "visitor", "fulfilment", "note", "status", "estimate", "receipt"},
  "intake":     {"anchor", "visitor", "fields", "prefill", "intro", "thanks", "daily_max"}}
PORTAL_NEED = {"document": [], "order_page": ["anchor", "menu", "lines", "status"], "catalogue": ["menu", "lines", "status", "visitor"], "intake": ["fields", "thanks"]}
PORTAL_LINES = {"document": (["columns"], ["item", "qty", "note", "key", "later"]), "order_page": (["item", "qty"], ["columns"]),
                "catalogue": (["item", "qty"], ["columns", "later"])}   # (need, unused); intake has no lines
PORTAL_VISITOR_TYPES = PORTAL_TEXT | {"phone"}
PORTAL_INTAKE_TYPES = PORTAL_TEXT | {"select", "date", "int", "float", "currency", "check", "phone"}
```

- Check order per file, after schema, `portal_type_unbuilt`, share roles and unknown model:
  1. `portal_slots`: unused keys in `PORTAL_SLOT_ORDER`; missing keys in `PORTAL_NEED` order; `lines` unused, then missing; for catalogue and intake with an `anchor` lacking `title`, `portal_slot_missing` at `anchor` (`{t} pages need "anchor.title"`); then `guest` together with `visitor.name`, `portal_slot_conflict` at `guest` (`"guest" and "visitor.name" both name the visitor; keep one`).
  2. `order_page` and `catalogue` share `check_order_page`, now run for both:
     - `portal_anchor` (only when `anchor` is present);
     - the menu checks, then `menu/description` (text);
     - the lines checks;
     - `check_order_page_more`;
     - guest and note;
     - status;
     - `check_visitor`;
     - catalogue only: `portal_visitor_contact` at `visitor` (`catalogue pages need a required visitor.phone: an order is fulfilled away from the counter`) when phone is missing or not required; then the fulfilment checks (`fulfilment/field` must be a select; each `fulfilment/values/<i>` must be an option; `fulfilment/address/field` must be text; `fulfilment/address/when` must be one of the values: `"<v>" is not one of fulfilment.values`, code `portal_unknown_field`); then `receipt/<i>` through `portal_field`.
  3. `intake`: `portal_anchor` (when present), `check_visitor`, then each `fields/<i>`:
     - not a dict: `portal_field_type` (`fields of an intake page are {field, required}`);
     - otherwise `portal_field` on `fields/<i>/field`, then a type outside `PORTAL_INTAKE_TYPES` and not in `PORTAL_REFUSED` gives `type_err(..., "a data, text, select, date, int, float, currency, check or phone field", t)`;
     - then each `prefill/<i>` not among the fields: `portal_prefill_field` (`"<x>" is not one of the page's fields`).
  4. `document`: a non-string `fields/<i>` gives `portal_field_type` (`fields of a document page are field names`).
  5. `check_visitor` runs keys `name`, `phone`, `email` in that order: `portal_field` on `visitor/<k>/field`, then `type_err("visitor/<k>", name, "a text or phone field", t)` when the type is outside `PORTAL_VISITOR_TYPES`.

- [ ] **Step 1: Write the fixtures.** The valid `open-portal` fixture plus `broken-open-portal`, with one page per case:
  - `portal_slot_missing`: catalogue without `visitor`; intake without `thanks`; anchor without `title`
  - `portal_slot_unused`: `session` on catalogue; `menu` on intake; `index` on order_page; `visitor` on document
  - `portal_slot_conflict`
  - `portal_visitor_contact`: phone not required
  - `portal_unknown_field`: visitor, fields, fulfilment value, receipt, `menu.description`
  - `portal_field_type`: visitor `int`; intake `link`; fulfilment field not a select; address not text; description not text
  - `portal_prefill_field`
  - `schema`: `daily_max: 0`

- [ ] **Step 2: Run Python on the valid fixture and confirm it fails**

Run: `cd kernel && uv run --quiet --no-project --with jsonschema python3 ../tools/rangka_validate.py testdata/open-portal/apps --site testdata/open-portal/site | tail -3`
Expected: errors such as `portal_type_unbuilt` (catalogue and intake are still reserved)

- [ ] **Step 3: Implement the Python changes** listed under Interfaces.

- [ ] **Step 4: Run both fixtures and write the golden file**

Run: `cd kernel && uv run --quiet --no-project --with jsonschema python3 ../tools/rangka_validate.py testdata/open-portal/apps --site testdata/open-portal/site | tail -1`
Expected: `0 error(s), 0 warning(s)`

Run: `cd kernel && uv run --quiet --no-project --with jsonschema python3 ../tools/rangka_validate.py testdata/broken-open-portal/apps --site testdata/broken-open-portal/site > testdata/broken-open-portal.expected.txt; grep -c error testdata/broken-open-portal.expected.txt`
Expected: each of the eight codes above appears at least once (`grep -o 'portal_[a-z_]*\|  schema  ' … | sort -u`). Read the file and check every line is the intended finding.

Run: `cd kernel && uv run --quiet --no-project --with jsonschema python3 ../tools/rangka_validate.py testdata/broken-portal/apps --site testdata/broken-portal/site | grep reserved`
Expected: `page type "booking" is reserved and not built yet; use document`

- [ ] **Step 5: Commit**

```bash
git add tools/rangka_validate.py kernel/testdata/open-portal kernel/testdata/broken-open-portal kernel/testdata/broken-open-portal.expected.txt kernel/testdata/broken-portal kernel/Makefile
git commit -m "validate.py: catalogue, intake and visitor checks (contract 0109)"
```

### Task 4: Go validator to parity

**Files:**
- Modify: `kernel/internal/meta/validate_portal.go:161-211` (slot table), `:213-294` (`orderPage` becomes `menuPage`, used for order_page and catalogue), new `portalAnchor`, `portalVisitor`, `openExtras`, `intakePage`
- Test: `kernel/internal/meta/validate_test.go`

**Interfaces:**
- Consumes: Task 2's `Portal` fields; Task 3's check order and messages (the golden file is the spec).
- Produces: `portalSlotOrder []string`, `portalSlots map[string]map[string]bool`, `portalNeed map[string][]string`, `portalLineSlots map[string][2][]string`, mirroring the Python constants.

- [ ] **Step 1: Write the failing tests**

```go
func TestOpenPortalValid(t *testing.T) { // contract 0109: the valid fixture has no finding
	wd, _ := os.Getwd(); os.Chdir("../.."); defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/open-portal/apps", SiteDir: "testdata/open-portal/site"}, nil, schema.Embedded())
	if items := withoutDeprecations(rep); len(items) != 0 { t.Fatalf("%v", items) }
}
func TestBrokenOpenPortalMatchPython(t *testing.T) {
	golden(t, "testdata/broken-open-portal.expected.txt", Options{AppsDir: "testdata/broken-open-portal/apps", SiteDir: "testdata/broken-open-portal/site"})
}
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `cd kernel && go test -count=1 ./internal/meta -run 'TestOpenPortalValid|TestBrokenOpenPortalMatchPython' -v`
Expected: FAIL (output differs)

- [ ] **Step 3: Implement the Go checks** in Task 3's order. Reuse `portalField` and `typeErr`. `orderPageMore` runs unchanged for catalogue.

- [ ] **Step 4: Run parity, including the live Python and the old portal fixtures**

Run: `cd kernel && uv run --quiet --no-project --with jsonschema -- go test -count=1 ./internal/meta -run 'OpenPortal|MatchPython' -v 2>&1 | grep -E 'FAIL|python reference|^ok'`
Expected: `ok`, with no "python reference not run"

Run: `cd kernel && go build -o bin/rangka ./cmd/rangka && for a in portal broken-portal order-page broken-order-page open-portal broken-open-portal; do diff <(uv run --quiet --no-project --with jsonschema python3 ../tools/rangka_validate.py testdata/$a/apps --site testdata/$a/site) <(bin/rangka validate --apps testdata/$a/apps --site testdata/$a/site) && echo "identical: $a"; done`
Expected: six `identical:` lines

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/meta/validate_portal.go kernel/internal/meta/validate_test.go
git commit -m "meta: catalogue, intake and visitor checks match validate.py (contract 0109)"
```

### Task 5: `rk_portal_links` for open and receipt links

**Files:**
- Modify: `kernel/internal/store/system.sql:549-567`
- Test: `kernel/internal/store/portal_links_test.go` (new)

**Interfaces:**
- Produces the columns `kind text not null default 'token'` (`token`|`open`|`receipt`), `slug text`, and `closed_at timestamptz`. `token_hash` and `expires_at` become nullable. Two indexes: `rk_portal_links_open_slug` unique on `(org_id, page, slug) where kind = 'open'`, and `rk_portal_links_open_record` unique on `(org_id, page, record) where kind = 'open'`. Plus the check `rk_portal_links_kind_check`: `kind in ('token','open','receipt') and (kind = 'open') = (token_hash is null)`.

- [ ] **Step 1: Write the failing test** `TestPortalLinksOpenColumns`. It runs `SystemSQL()` twice (idempotent) on a fresh `testdb.New(t)` database. It inserts an open row with `token_hash`, `expires_at` and `slug` set to null, null and `''`. It asserts:
  - a second open row with the same `(org, page, slug='')` fails with a unique violation;
  - a closed open row (`closed_at` set) still blocks its slug;
  - a `token` row without `token_hash` fails the check;
  - a pre-0109 table (created with the old DDL first) gains the columns, and its rows read `kind = 'token'`.

- [ ] **Step 2: Run it and confirm it fails**

Run (DB): `… go test -count=1 ./internal/store -run TestPortalLinksOpenColumns -v …` (the DB command from "Commands used throughout")
Expected: FAIL (`column "kind" does not exist`)

- [ ] **Step 3: Add the migration.** Use `alter table … add column if not exists`, `alter column … drop not null`, `create unique index if not exists … where kind = 'open'`, and a `do $$ … $$` guard so the check constraint is added once. Keep the existing comment style.

- [ ] **Step 4: Run the store package and the existing portal tests**

Run (DB): `./internal/store -run 'PortalLinks|RLS'` and `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/store/system.sql kernel/internal/store/portal_links_test.go
git commit -m "store: open and receipt portal links (contract 0109 §1)"
```

### Task 6: Share the order-page machinery (refactor, no behaviour change)

**Files:**
- Modify: `kernel/internal/api/portal.go:160-186` (`portalNewLink`), `:252-261` (`portalHit`), `:274-323` (`portalResolve`)
- Modify: `kernel/internal/api/portal_order.go:59-72`, `:409-455`, `:457-494`
- Modify: `kernel/internal/api/portal_order_more.go:159-296`, `:514-557`

**Interfaces:**
- Produces (used by Tasks 7-12):

```go
// portalHit gains: kind string ("token" | "open" | "receipt"); slug string; addr string (clientKey of the request)
type portalLinkRow struct{ Org, Kind, Page, Model, Record, Slug, CreatedBy string; Expires *time.Time }
func (s *Server) portalInsertLink(ctx context.Context, l portalLinkRow) (id, token string, err error) // token "" for kind open
func (s *Server) portalLinkPath(org, page, tokenOrSlug string) string // "/p/org/page", "/p/org/page/@slug" or "/p/org/page/<token>"
func (s *Server) portalLineInput(ctx context.Context, hit *portalHit, body map[string]any) (lines, options []any, perr *portalErr)
type portalCount struct{ Field, Value, CreatedBy string; Status []string; Since time.Time }
func (s *Server) portalCountOrders(ctx context.Context, hit *portalHit, c portalCount) (int, error)
func (s *Server) portalTypedHit(w http.ResponseWriter, r *http.Request, types ...string) *portalHit // was portalOrderHit
type portalIdemOpts struct {
	Max   int64                                   // body cap; over it: 413 when Open, else 400 bad_body as today
	Scope string                                  // the idempotency actor: hit.actor.ID, or actor+"|"+addr on open links
	Keep  func(body []byte) []byte                // what is stored for a 2xx; nil = the answer as sent
	Again func(w http.ResponseWriter, ctx context.Context, kept []byte) // a "done" replay; nil = write kept as is
}
func (s *Server) portalIdempotent(w http.ResponseWriter, r *http.Request, hit *portalHit, o portalIdemOpts, run func(http.ResponseWriter, *http.Request))
func (s *Server) portalCancel(w http.ResponseWriter, r *http.Request, hit *portalHit, name string, own func(store.Record) bool)
```

- `portalOrderInput` keeps its signature and is built from `portalLineInput`. `portalOpenOrders` and `portalRecentOrders` become one-line calls to `portalCountOrders`. `portalOrderCancel` calls `portalCancel` with `portalOwnOrder`. `portalNewLink` calls `portalInsertLink`.

- [ ] **Step 1: Confirm the baseline passes**

Run (DB): `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 2: Do the refactor** to the signatures above. `portalResolve`'s token path selects `kind` and adds `and kind <> 'open'` to its lookup. `listPortalLinks`, `revokePortalLinks` and `portalQRSheet`'s revoke get `and kind <> 'open'` too.

- [ ] **Step 3: Run the same tests plus vet**

Run (DB): `./internal/server -run 'TestPortal'`, then `cd kernel && make vet`
Expected: PASS, with no gofmt output

- [ ] **Step 4: Commit**

```bash
git add kernel/internal/api/portal.go kernel/internal/api/portal_order.go kernel/internal/api/portal_order_more.go
git commit -m "api: share portal link, line, count, idempotency and cancel pieces"
```

### Task 7: Visitor normalisation, and `visitor` on order pages

**Files:**
- Create: `kernel/internal/api/portal_visitor.go`, `kernel/internal/api/portal_visitor_test.go`
- Modify: `kernel/internal/api/portal_order_more.go:281-296` (`portalGuestFields` becomes a note-only helper plus `portalVisitorInput`); `portal_order.go` data `limits.guest` becomes 60 and `fields.visitor` is added; `portalOrderView` reads `p.Visitor.Name.Field`
- Modify: `kernel/internal/api/portal_order_more.go:40-46` (`portalErr` gains `key string`; `write` adds `error.key` when set)
- Test: `kernel/internal/server/portal_order_test.go`

**Interfaces:**
- Produces:

```go
func portalPhone(s string) (string, bool)
func portalEmail(s string) (string, bool)
func portalName(s string) (string, bool)
// portalVisitorInput writes the declared visitor keys from body["visitor"] into input. On an order_page,
// body["guest"] stands in for visitor.name. It returns the visitor's normalised phone ("" when none).
func portalVisitorInput(p *meta.Portal, body, input map[string]any) (phone string, perr *portalErr)
func portalVisitorSpec(p *meta.Portal) map[string]any // {"name": {"required": true}, …}: declared keys only
```

- [ ] **Step 1: Write the failing tests**

```go
func TestPortalPhone(t *testing.T) {
	for in, want := range map[string]string{"0812-3456-7890": "+6281234567890", "62 812 3456 7890": "+6281234567890",
		"(021) 555.1234": "+62215551234", "+44 20 7946 0958": "+442079460958", "+12345678": "+12345678"} {
		if got, ok := portalPhone(in); !ok || got != want { t.Errorf("%q = %q %v, want %q", in, got, ok, want) }
	}
	for _, bad := range []string{"", "812345678", "+1234567", "+0812345678", "+1234567890123456", "08x2", "０８１２３４５６７８"} {
		if _, ok := portalPhone(bad); ok { t.Errorf("%q accepted", bad) }
	}
}
func TestPortalEmailName(t *testing.T) {
	// email: " Budi@Contoh.ID " -> "budi@contoh.id"; refused: "a@b", "a@@b.id", "a b@c.id", "@c.id", 255 characters
	// name: "  Budi " -> "Budi"; refused: "B", 61 runes, "Bu\x07di"; 60 runes accepted
}
func TestPortalVisitorInput(t *testing.T) {
	// a page with name and phone required: missing phone -> perr.code "visitor_required", perr.key "phone"
	// bad phone -> "visitor_phone"; ok -> input["customer_phone"] == "+6281234567890" and phone returned
	// order_page with guest alias: body {"guest": "Budi"} -> input["tamu"] == "Budi"; body {} -> no error (not required)
}
```

In `TestPortalOrderPage`, the guest case changes from `strings.Repeat("x", 41)` to `strings.Repeat("x", 61)`. Add an order with `"visitor": {"name": "Sari"}` and assert `rec["tamu"] == "Sari"`.

- [ ] **Step 2: Run them and confirm they fail**

Run: `cd kernel && go test -count=1 ./internal/api -run 'TestPortalPhone|TestPortalEmailName|TestPortalVisitorInput' -v`
Expected: FAIL (`undefined: portalPhone`)

- [ ] **Step 3: Implement** with the exact rules in Global Constraints. Digits are ASCII `0-9` only. The name refuses control characters (unlike `portalText`, which replaces them).

- [ ] **Step 4: Run the unit tests and the order page**

Run: the Step 2 command, then (DB) `./internal/server -run TestPortalOrderPage`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal_visitor.go kernel/internal/api/portal_visitor_test.go kernel/internal/api/portal_order.go kernel/internal/api/portal_order_more.go kernel/internal/server/portal_order_test.go
git commit -m "api: visitor normalisation; order pages take visitor (contract 0109 §2)"
```

### Task 8: Open links for members, and resolving them

**Files:**
- Create: `kernel/internal/api/portal_open.go`, `kernel/internal/api/portal_open_test.go`
- Modify: `kernel/internal/api/portal.go:44-56` (routes), `:78-88` (`listPortalPages` adds `type`, `index`, `anchor {model, title}`), `:92-112` (`sharePage`: on a catalogue, `?record=` names an order of `p.Model`), `:115-158` (`createPortalLink` refuses open pages), `:200-214` (`listPortalLinks` without `record` on an open page lists the open rows), `:274-323` (`portalResolve` dispatches `""` and `@…` to `portalResolveOpen`)
- Modify: `kernel/internal/api/meta.go` (member meta adds `"portals": s.portalNav(a)`)
- Test: `kernel/internal/server/portal_open_test.go` (new) with `openPortalEnv(t)`, which copies `testdata/open-portal` like `orderPageEnv`

**Interfaces:**
- Consumes: `portalInsertLink`, `portalLinkPath` (Task 6); `meta.Portal.Open/Anchored` (Task 2).
- Produces:

```go
// routes: POST /api/v1/portal/{page}/open {record?, slug?}   -> 201 new | 200 reopened, body = portalOpenItem
//         POST /api/v1/portal/{page}/open/close {id}         -> 200 {closed: 1}
//         GET  /p/{org}/{page}  GET /p/{org}/{page}/data      (bare: r.PathValue("token") == "")
func portalSlugify(title string) string // lower-case; runs of non [a-z0-9] become one "-"; trimmed; cut to 40; "" -> "alamat"
func (s *Server) portalFreeSlug(ctx context.Context, org, page, base string) (string, error) // base, base-2, base-3… (cut so it fits 40)
func (s *Server) portalOpenItem(r *http.Request, p *meta.Portal, row map[string]any) map[string]any
//   {id, kind:"open", slug, record, title, url, path, qr (data:image/png), views, last_view_at, closed_at}
func (s *Server) portalResolveOpen(r *http.Request, p *meta.Portal, org, seg string) (*portalHit, int, error)
func (s *Server) portalNav(a engine.Actor) []any // [{name, type, label}] of open pages the caller may share
```

- Refusals: `POST …/links` on an open page gives `409 portal_open_only`. `POST …/open` on a token-only page gives `409 portal_token_only`. An anchored page without `record`, or an unanchored page with `record` or `slug`, gives `400 bad_request`. A slug outside the pattern gives `400 portal_slug`. A slug held by another row gives `409 portal_slug_taken`. A given slug is ignored when the row is reopened. An unknown id on close gives `404 portal_link_unknown`.
- `portalResolveOpen` (after the `/p/` bucket):
  - the page is not open: 404;
  - `seg == ""` on an anchored page, or `seg` starts with `@` on an unanchored one: 404;
  - no `kind = 'open'` row for `(org, page, slug)`: 404;
  - `closed_at` set: 410, with `hit.org` set;
  - anchored: `Engine.Get` of the anchor as `portal:open:<id>`, and `active == false` gives 404.

  The hit carries `kind "open"`, `actor portal:open:<id>`, `addr`, `rec` (the anchor, or nil). Views and the hourly `portal.view` audit work as in 0073, counted on `…/data`.
- Audit: `portal.open.switch` (target `<anchor model>/<record>`, or `portal/<page>` when unanchored; data page, link, slug, reopened) and `portal.open.close`.

- [ ] **Step 1: Write the failing tests**

```go
func TestPortalSlugify(t *testing.T) { // portal_open_test.go (api)
	for in, want := range map[string]string{"Kopi Senja — Blok M": "kopi-senja-blok-m", "  ": "alamat", strings.Repeat("ab ", 30): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-a"} { … }
}
func TestPortalOpenLinks(t *testing.T) { // server
	// before any switch-on: customer GET /p/kopi-senja/katalog/data -> 404 (installing publishes nothing)
	// owner: POST /api/v1/portal/katalog/open {} -> 201, path "/p/kopi-senja/katalog", kind "open", qr data:image/png
	// customer: GET /p/kopi-senja/katalog -> 200 shell; GET …/data -> 200 (Task 11 fills it; here only the status)
	// POST /api/v1/portal/katalog/links {record:"x"} -> 409 portal_open_only
	// close: POST …/open/close {id} -> 200; customer GET …/data -> 410 with org.name; reopen -> 200 with the same id and slug
	// anchored: cabang "Blok M" -> POST /api/v1/portal/katalog_cabang/open {record} -> slug "blok-m", path ".../@blok-m"
	// GET /p/kopi-senja/katalog_cabang -> 404; GET /p/kopi-senja/katalog/@x -> 404; set cabang active=false -> …/@blok-m/data 404
	// GET /api/v1/portal/katalog_cabang/links -> one item with title "Blok M", views counted
	// GET /api/v1/portal items carry type; GET /api/v1/meta has portals [{name: katalog, type: catalogue}, …]
	// audit: one portal.open.switch per POST open, one portal.open.close; rk_portal_links.created_by is the member
}
func TestPortalOpenSlugNeverReused(t *testing.T) { // Review Focus 4
	// cabang A titled "Pusat" -> slug "pusat"; close it; rename A, then a new cabang B titled "Pusat" -> slug "pusat-2"
	// POST open {record: B, slug: "pusat"} -> 409 portal_slug_taken; {slug: "Pusat!"} -> 400 portal_slug
}
```

`TestPortalOrderPage` gains: `e.must(409, "POST", "/api/v1/portal/pesan/open", map[string]any{})` (`portal_token_only`).

- [ ] **Step 2: Run them and confirm they fail**

Run: `cd kernel && go test -count=1 ./internal/api -run TestPortalSlugify -v`, then (DB) `./internal/server -run 'TestPortalOpen|TestPortalOrderPage'`
Expected: FAIL

- [ ] **Step 3: Implement.** Register the bare patterns `GET /p/{org}/{page}` and `GET /p/{org}/{page}/data` next to the token ones. ServeMux prefers a literal segment over `{token}`, so `/p/o/p/data` never reaches the token shell. A 43-character token never equals `data`, `order`, `estimate`, `submit` or `logo`.

- [ ] **Step 4: Run them**

Run: the Step 2 commands, plus (DB) `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal_open.go kernel/internal/api/portal_open_test.go kernel/internal/api/portal.go kernel/internal/api/meta.go kernel/internal/server/portal_open_test.go
git commit -m "api: open portal links for members, resolved under /p/ (contract 0109 §1)"
```

### Task 9: Guards for creates on open pages

**Files:**
- Create: `kernel/internal/api/portal_guard.go`, `kernel/internal/api/portal_guard_test.go`
- Modify: `kernel/internal/api/server.go:72` (Server gains `formKeyMu sync.Mutex; formKey []byte`)

**Interfaces:**
- Consumes: `portalHit.addr` (Task 6), `portalErr` with `key` (Task 7).
- Produces:

```go
var (
	portalOpenCreateRate   = ratelimit.Rate{RPS: 1.0 / 30, Burst: 5} // "poc:"+addr, order and intake together
	portalOpenEstimateRate = ratelimit.Rate{RPS: 1, Burst: 15}       // "poe:"+addr
)
const (portalFormMinAge, portalFormMaxAge = 2 * time.Second, 10 * time.Minute; portalTextMax = 1000
	portalCatalogueBodyMax, portalIntakeBodyMax = 16 << 10, 8 << 10)
func (s *Server) portalFormKey(ctx context.Context) ([]byte, error) // rk_keys kid 'portal-form', alg 'HS256', 32 random bytes base64 in private_pem; made once
func portalFormToken(key []byte, hit *portalHit, issued time.Time) string // "<unix>.<base64url(hmac-sha256(key, org|page|link|unix))>"
func portalFormCheck(key []byte, hit *portalHit, token string, now time.Time) bool
func portalAddrHash(key []byte, day, addr string) string // hex(hmac(key, "addr|"+day+"|"+addr))[:16]; day in the org's timezone
func portalReadBody(w http.ResponseWriter, r *http.Request, max int64) (map[string]any, bool) // 413 portal_body_too_large
// portalOpenGuard runs, in this order: the create bucket (429 rate_limited + Retry-After), the body (413),
// the honeypot (non-empty body["website"] → honey == true, nothing else checked), the form token
// (400 portal_form_stale), and the day's count (429 portal_daily_max). ok == false means the answer was written.
func (s *Server) portalOpenGuard(w http.ResponseWriter, r *http.Request, hit *portalHit, max int64, daily int) (body map[string]any, honey, ok bool)
func (s *Server) portalOpenText(v any, multiline bool) (string, *portalErr) // trimmed; control characters except \n (multiline) become spaces; >1000 → 400 portal_text
func (s *Server) portalOpenAudit(ctx context.Context, r *http.Request, hit *portalHit, target string) // portal.open.create {page, link, addr}
```

- The day's count is `portalCountOrders(ctx, hit, portalCount{CreatedBy: hit.actor.ID, Since: <start of the org's day>})`, refused when it is at least `daily`.

- [ ] **Step 1: Write the failing tests** (unit, no DB)

```go
func TestPortalFormToken(t *testing.T) {
	key, hit, t0 := []byte("k"), &portalHit{id: "pl_1", org: "o", page: &meta.Portal{Name: "kontak"}}, time.Unix(1_800_000_000, 0)
	tok := portalFormToken(key, hit, t0)
	for d, want := range map[time.Duration]bool{time.Second: false, 2 * time.Second: true, 10 * time.Minute: true, 10*time.Minute + time.Second: false} {
		if got := portalFormCheck(key, hit, tok, t0.Add(d)); got != want { t.Errorf("after %v = %v", d, got) }
	}
	other := *hit; other.id = "pl_2"
	if portalFormCheck(key, &other, tok, t0.Add(3*time.Second)) || portalFormCheck(key, hit, tok+"x", t0.Add(3*time.Second)) || portalFormCheck(key, hit, "", t0) { t.Fatal("foreign or broken token accepted") }
}
func TestPortalAddrHash(t *testing.T) { // differs per day and per address; 16 hex characters; never contains the address
}
func TestPortalOpenText(t *testing.T) { // "a\nb" multiline kept; single-line -> "a b"; 1001 runes -> code portal_text
}
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `cd kernel && go test -count=1 ./internal/api -run 'TestPortalFormToken|TestPortalAddrHash|TestPortalOpenText' -v`
Expected: FAIL

- [ ] **Step 3: Implement.** Comparisons use `hmac.Equal`. `portalFormKey` caches the key in `Server` after the first read or insert. On a race, insert with `on conflict (kid) do nothing`, then read again.

- [ ] **Step 4: Run them**

Run: the Step 2 command
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal_guard.go kernel/internal/api/portal_guard_test.go kernel/internal/api/server.go
git commit -m "api: form token, honeypot and abuse limits for open pages (contract 0109 §5)"
```

### Task 10: `intake` routes

**Files:**
- Create: `kernel/internal/api/portal_intake.go`
- Modify: `kernel/internal/api/portal.go` (`portalData` dispatches `intake`; register `POST /p/{org}/{page}/submit` and `POST /p/{org}/{page}/{token}/submit`)
- Test: `kernel/internal/server/portal_intake_test.go`

**Interfaces:**
- Consumes: `portalResolveOpen` (Task 8), `portalOpenGuard`, `portalOpenText`, `portalOpenAudit`, `portalFormToken` (Task 9), `portalVisitorInput`, `portalVisitorSpec`, `portalPhone` (Task 7), `portalIdempotent` (Task 6), `portalRefusal`.
- Produces:

```go
func (s *Server) portalIntakeData(w http.ResponseWriter, r *http.Request, hit *portalHit)
// {org, page{name,label,type}, anchor?{title}, intro, visitor: portalVisitorSpec, form,
//  fields: [{name, label, type, required, options?: [{value, label}]}], prefill: [names], limits {text: 1000, body: 8192}}
func (s *Server) portalIntakeSubmit(w http.ResponseWriter, r *http.Request) // POST {base}/submit {visitor, fields: {name: value}, form, website}
func portalIntakeValue(f *meta.Field, v any) (any, *portalErr) // 400 portal_field_value (key = field) on a bad select, date, number, check or phone
```

- Submit answers `201 {"thanks": "<label text>"}`, and the same body for the honeypot. The record holds the anchor (when declared), the visitor fields and the declared fields, nothing else. A required field that is empty answers `400 portal_required` with `key`, where required is the declared flag, else the field's `Required`. A rule refusal answers `409 intake_refused` with `portalRefusal`'s message, or "Pesan belum bisa dikirim. Coba lagi sebentar." when no rule of the model matched. The daily cap is `p.DailyMax`. Idempotency uses `Scope: actor|addr` and `Max: portalIntakeBodyMax`.

- [ ] **Step 1: Write the failing tests** (set `t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")` before the env, and give each customer env its own `hdr` with `X-Forwarded-For`)

```go
func TestPortalIntake(t *testing.T) {
	// open kontak; d := GET /p/kopi-senja/kontak/data: fields[0] {name: subjek, required: true, options: 3}, visitor.name.required, form != ""
	// e.s.Engine.Now = fixedNow+3s; POST /submit {visitor:{name:"Budi", phone:"0812 3456 7890"}, fields:{subjek:"harga", pesan:"Halo\nharga?"}, form}
	//   -> 201 {thanks}; GET /api/v1/r/prospek list: one record, hp "+6281234567890", pesan keeps "\n", created_by "portal:open:pl_…", docstatus 0
	// refusals (fresh form each): subjek "x" -> 400 portal_field_value key subjek; pesan "" -> 400 portal_required key pesan;
	//   pesan 1001 runes -> 400 portal_text; extra field "nama_internal" ignored (not written); visitor.name "B" -> 400 visitor_name
	// form: missing -> 400 portal_form_stale; same token at fixedNow+1s -> 400 portal_form_stale
	// honeypot: website "x" -> 201 {thanks} and still one record
	// audit: portal.open.create rows carry data.addr (16 hex) and never "0812" or "+62812"
}
func TestPortalIntakeDailyMax(t *testing.T) { // daily_max 3 in the fixture: the 4th submit (new address each) -> 429 portal_daily_max with the spec's message
}
func TestPortalOpenCreateBucket(t *testing.T) { // Review Focus 1: one address, 6 submits -> the 6th 429 rate_limited with Retry-After >= 1; another address still 201
}
func TestPortalIntakeBody(t *testing.T) { // 9 KB body -> 413; Idempotency-Key resend -> same answer, one record
}
```

- [ ] **Step 2: Run them and confirm they fail**

Run (DB): `./internal/server -run 'TestPortalIntake|TestPortalOpenCreateBucket'`
Expected: FAIL

- [ ] **Step 3: Implement** to the interfaces above.

- [ ] **Step 4: Run them**

Run (DB): `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal_intake.go kernel/internal/api/portal.go kernel/internal/server/portal_intake_test.go
git commit -m "api: intake pages (contract 0109 §4)"
```

### Task 11: `catalogue` data, estimate and order, with receipt links

**Files:**
- Create: `kernel/internal/api/portal_catalogue.go`
- Modify: `kernel/internal/api/portal.go` (`portalData` dispatches `catalogue`; routes `POST /p/{org}/{page}/order`, `POST /p/{org}/{page}/estimate`. The token forms already exist, and `portalTypedHit` lets them through for an open hit of type catalogue)
- Modify: `kernel/internal/api/portal_order.go:127-171` (`portalMenu` adds `description`, cut to 280 runes, only when `MenuDescription` is set)
- Test: `kernel/internal/server/portal_catalogue_test.go`

**Interfaces:**
- Consumes: Tasks 6 to 9.
- Produces:

```go
const portalReceiptDays = 30
func (s *Server) portalCatalogueData(w http.ResponseWriter, r *http.Request, hit *portalHit)
// {org, page, anchor?{title}, menu, options?, visitor, fulfilment?: {values: [{value, label}], address?: {when, label}},
//  fields {note, line_note, estimate}, currency, form, limits {lines:30, qty:50, note:140, text:1000, body:16384, cancel_seconds:120}}
func (s *Server) portalCatalogueEstimate(w http.ResponseWriter, r *http.Request) // bucket "poe:"+addr; same body as an order
func (s *Server) portalCatalogueOrder(w http.ResponseWriter, r *http.Request)    // {lines, visitor, fulfilment?, address?, note?, form, website}
func (s *Server) portalCatalogueInput(ctx context.Context, hit *portalHit, body map[string]any) (input map[string]any, phone string, perr *portalErr)
func (s *Server) portalNewReceipt(ctx context.Context, r *http.Request, hit *portalHit, order string) (id, url string, err error)
func (s *Server) portalReceiptReissue(ctx context.Context, r *http.Request, hit *portalHit, id string) (url string, err error) // new token, same row
```

- Fulfilment:
  - declared with one value: that value is used when the body has none;
  - several values and none sent, or a value outside `values`: `400 fulfilment_value`;
  - the chosen value equals `AddressWhen` and the address is empty: `400 fulfilment_address`;
  - the address goes through `portalOpenText(…, true)`.
- Order of checks: `portalOpenGuard(…, portalCatalogueBodyMax, meta.PortalCatalogueDailyMax)`, then visitor, then fulfilment, then lines (`portalLineInput`), then the per-phone cap (`portalCountOrders{Field: Visitor.Phone.Field, Value: phone, CreatedBy: actor, Status: StatusOpen, Since: now-12h}` of at least 3 gives `409 order_too_many_open`), then `Engine.Create`, then `portalNewReceipt`, then `portalOpenAudit`.
- The answer is `201 {name, url}`. The honeypot answers `201 {name: "", url: <a path with a fresh random token that no row holds>}`.
- Idempotency: `Keep` stores `{name, receipt: <receipt id>}`. `Again` answers `201 {name, url: portalReceiptReissue(…)}`.

- [ ] **Step 1: Write the failing tests**

```go
func TestPortalCatalogueOrder(t *testing.T) {
	// open katalog; d := …/data: menu rows have description only when set; fulfilment.values [{value: ambil}, {value: antar}], address.when "antar"; visitor.phone.required
	// POST /estimate {lines:[{item: kopi, qty: 2}], fulfilment: "antar", address: "Jl. A"} -> estimate has ongkir 10000
	// POST /order (Engine.Now +3s): {lines, visitor {name: "Budi", phone: "0812-3456-7890"}, fulfilment: "antar", address: "Jl. A 1", form}
	//   -> 201 {name, url}; url has the shape /p/kopi-senja/katalog/<43 chars>; the record: hp "+6281234567890", pengiriman "antar", created_by portal:open:pl_…, total from the model
	// refusals: fulfilment "antar" with no address -> 400 fulfilment_address; "kirim" -> 400 fulfilment_value; missing phone -> 400 visitor_required key phone;
	//   lines [] -> 400 order_empty; qty 1.5 -> 400 order_qty; sold out -> 409 order_item_sold_out; a "harga" in a line is ignored
	// per phone: 3 open orders with the same phone (different addresses) -> the 4th 409 order_too_many_open; another phone -> 201
	// no per-link 3-then-20s bucket: 5 orders from 5 addresses within one second all 201
	// rk_portal_links: one receipt row per order, kind receipt, model pesanan_web, expires_at = now+30d, created_by portal:open:<id>
}
func TestPortalCatalogueAnchored(t *testing.T) { // katalog_cabang/@blok-m order -> record.cabang == the anchor; anchor.title in data
}
func TestPortalCatalogueIdempotentReceipt(t *testing.T) { // Review Focus 3
	// the same Idempotency-Key and body twice -> the same name, url2 != url1, url2/data 200, url1/data 404; one order
	// select count(*) from rk_idempotency where response::text like '%/p/%' -> 0
}
```

- [ ] **Step 2: Run them and confirm they fail**

Run (DB): `./internal/server -run 'TestPortalCatalogue'`
Expected: FAIL

- [ ] **Step 3: Implement** to the interfaces above.

- [ ] **Step 4: Run them**

Run (DB): `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal_catalogue.go kernel/internal/api/portal.go kernel/internal/api/portal_order.go kernel/internal/server/portal_catalogue_test.go
git commit -m "api: catalogue pages and receipt links (contract 0109 §3)"
```

### Task 12: Receipt view, cancel and member list

**Files:**
- Modify: `kernel/internal/api/portal.go:274-323` (`portalResolve`: a `kind = 'receipt'` row must have `model == p.Model`; it skips the draft 404 and the anchor-active check; actor `portal:<id>`), `portalData` (receipt branch)
- Modify: `kernel/internal/api/portal_catalogue.go`
- Test: `kernel/internal/server/portal_catalogue_test.go`

**Interfaces:**
- Produces:

```go
// GET  /p/{org}/{page}/{token}/data on a receipt: {org, page, anchor?{title}, currency, expires_at,
//      receipt: portalOrderView(...) + fields: portalFields(ctx, actor, m, p.Receipt, rec)}
// POST /p/{org}/{page}/{token}/cancel: portalCancel(w, r, hit, hit.rec["name"], func(rec) bool { return rec["name"] == hit.rec["name"] })
//      bucket: portalOrderLinkRate keyed "po:"+receipt id; audit portal.order.cancel as portal:<receipt id>
func (s *Server) portalReceiptData(w http.ResponseWriter, r *http.Request, hit *portalHit)
```

- Members: on a catalogue page, `GET /api/v1/portal/{page}/links?record=<order>` lists that order's receipt rows, and `POST …/links/revoke {record: <order>, id?}` revokes them.

- [ ] **Step 1: Write the failing tests**

```go
func TestPortalReceipt(t *testing.T) {
	// after an order: GET <url>/data -> receipt.status "baru", can_cancel true, lines titles, fields [pengiriman label "Antar", total]
	// the record is never read in full: the receipt carries no "hp", "email" or "alamat" key
	// POST <url>/cancel -> 200 status "batal"; again -> 409 order_not_cancellable
	// another order, created_at moved back 3 minutes in the DB -> cancel 409 order_not_cancellable
	// close the open link -> the receipt still 200; owner GET /api/v1/portal/katalog/links?record=<order> -> one item, kind receipt
	// owner POST /api/v1/portal/katalog/links/revoke {record: <order>} -> {revoked: 1}; the receipt -> 410
}
func TestPortalReceiptSurvivesAnchorOff(t *testing.T) { // Review Focus 5
	// order on katalog_cabang/@blok-m; set cabang active=false -> …/@blok-m/data 404, receipt /data 200 with status
}
```

- [ ] **Step 2: Run them and confirm they fail**

Run (DB): `./internal/server -run 'TestPortalReceipt'`
Expected: FAIL

- [ ] **Step 3: Implement.** Route `POST /p/{org}/{page}/{token}/cancel`.

- [ ] **Step 4: Run them**

Run (DB): `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal.go kernel/internal/api/portal_catalogue.go kernel/internal/server/portal_catalogue_test.go
git commit -m "api: receipt view and cancel (contract 0109 §3)"
```

### Task 13: Shell for indexable catalogues, and the logo

**Files:**
- Modify: `kernel/internal/api/portal.go:263-272` (`portalHeaders` takes `index bool`), `:355-371` (`portalShell`)
- Modify: `kernel/internal/api/portal_open.go`
- Test: `kernel/internal/api/portal_open_test.go`, `kernel/internal/server/portal_open_test.go`

**Interfaces:**
- Produces:

```go
type portalShellMeta struct{ Title, Description, Image string }
// portalShellHTML replaces <title>…</title> and the robots meta of web/portal/index.html. It inserts
// <meta name="description">, og:title, og:description and og:image (when Image != ""), every value escaped with
// html.EscapeString. A nil m returns page unchanged.
func portalShellHTML(page []byte, m *portalShellMeta) []byte
func (s *Server) portalLogo(w http.ResponseWriter, r *http.Request) // GET /p/{org}/{page}/logo: the letterhead logo file, only for an index:true catalogue; else 404
```

- Title is `"<page label> · <org name>"`. Description is `"<page label> dari <org name>. Pesan langsung dari halaman ini."`. Image is `publicBase + /p/<org>/<page>/logo`, set only when the letterhead has a logo. It applies only to an open hit of an `Index` catalogue. Receipts and every other page keep `noindex, nofollow`.

- [ ] **Step 1: Write the failing tests**

```go
func TestPortalShellHTML(t *testing.T) { // reads web/portal/index.html
	// title "Katalog · Kopi <Senja>" -> "<title>Katalog · Kopi &lt;Senja&gt;</title>"; robots "index, follow"; og:image present only with Image
}
// server: TestPortalOpenLinks gains: GET /p/kopi-senja/katalog -> X-Robots-Tag "index, follow", body contains og:title;
// the receipt shell -> "noindex, nofollow"; GET /p/kopi-senja/katalog/logo -> 200 image/svg+xml; /p/kopi-senja/kontak/logo -> 404
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `cd kernel && go test -count=1 ./internal/api -run TestPortalShellHTML -v`, then (DB) `./internal/server -run TestPortalOpenLinks`
Expected: FAIL

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run them**

Run: the Step 2 commands
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add kernel/internal/api/portal.go kernel/internal/api/portal_open.go kernel/internal/api/portal_open_test.go kernel/internal/server/portal_open_test.go
git commit -m "api: indexable catalogue shell with title, description and og tags (contract 0109 §1)"
```

### Task 14: `web/portal` shared parts: `menu.js`, `visitor.js`, `open.js`

**Files:**
- Create: `web/portal/menu.js` (extracted from `web/portal/order.js:31-83,101-226`), `web/portal/visitor.js`, `web/portal/open.js`
- Modify: `web/portal/order.js` (uses `RKMenu`), `web/portal/index.html` (script tags, in this order: `menu.js`, `visitor.js`, `open.js`, `order.js`, `catalogue.js`, `intake.js`, `portal.js`)
- Create: `web/portal/test/{menu,visitor,open}.test.js`

**Interfaces:**
- Produces (browser globals; pure parts take plain data so `node --test` can load them with `global.window = global`):

```js
window.RKMenu = {
  store(key, fallback),                     // {read(), write(v)}: localStorage, safe in private mode
  lineTitle(data, line), linePrice(data, line), basketLines(data, basket), goneLines(data, basket),
  addLine(data, basket, line), sameLine(a, b), money(v, currency),
  renderMenu(root, ctx), renderSheet(root, ctx) // ctx: {data, basket, onAdd(line), onOpen(row), el, button}
};
window.RKVisitor = {
  phone(s) -> {value, ok},                  // the same rules as the kernel's portalPhone
  storeKey(org, page) -> "rk.visitor." + org + "/" + page,
  block(spec, saved, onInput) -> HTMLElement // inputs for the declared keys, required marks, autocomplete name/tel/email
};
window.RKOpen = {
  post(base, path, body, opts) -> Promise<{status, json}>
  // adds form and website:"" from the latest data; Idempotency-Key opts.key. On 400 portal_form_stale it refetches
  // base+"/data" once, takes its form, waits until 2 s have passed since issue, and resends once.
  // A 429 resolves with retryAfter (seconds) from the header.
  honeypot() -> HTMLElement                 // a "website" input, off screen, tabindex -1, autocomplete off, aria-hidden
};
```

- [ ] **Step 1: Write the failing tests**

```js
// visitor.test.js
test("phone follows the kernel", () => { assert.deepStrictEqual(V.phone("0812-3456-7890"), { value: "+6281234567890", ok: true }); assert.strictEqual(V.phone("812").ok, false); assert.strictEqual(V.phone("+44 20 7946 0958").value, "+442079460958"); });
// menu.test.js
test("basketLines drops items that left the menu; goneLines lists them", …);
test("linePrice adds option prices", …);
// open.test.js (fetch stubbed)
test("stale form token is refreshed once", async () => { /* 400 portal_form_stale, then a /data with a new form, then 201 -> 3 fetches; a second stale -> resolves with the 400, no 4th post */ });
test("429 shows the wait", async () => { /* Retry-After: 25 -> {status: 429, retryAfter: 25} */ });
test("website is always sent empty", …);
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `node --test web/portal/test/*.test.js`
Expected: FAIL (cannot find `../menu.js`)

- [ ] **Step 3: Extract and implement.** `order.js` keeps its behaviour and calls into `RKMenu`. Then check that the order page still loads the shell scripts.

- [ ] **Step 4: Run them**

Run: `node --test web/portal/test/*.test.js`, then (DB) `./internal/server -run TestPortalOrderPage`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add web/portal
git commit -m "portal: share the menu and basket; visitor block and open-page posting"
```

### Task 15: `catalogue.js`, receipt view, `intake.js`

**Files:**
- Create: `web/portal/catalogue.js`, `web/portal/intake.js`, `web/portal/test/{catalogue,intake}.test.js`
- Modify: `web/portal/portal.js:86-88` (dispatch `catalogue` to `RKCataloguePage`, `d.receipt` to `RKReceiptPage`, `intake` to `RKIntakePage`), `web/portal/portal.css` (visitor block, fulfilment choice, receipt, thanks; mobile first, no horizontal scroll at 360 px)
- Test: `kernel/internal/server/portal_open_test.go` (the shell loads `/portal/catalogue.js` and `/portal/intake.js`)

**Interfaces:**
- Consumes: `RKMenu`, `RKVisitor`, `RKOpen` (Task 14); data shapes from Tasks 10 to 12.
- Produces:

```js
window.RKCataloguePage(d)  // menu -> basket -> details (visitor, fulfilment, address when needed, note, estimate) -> send
window.RKReceiptPage(d)    // status, lines, receipt fields, "Salin tautan", "Batalkan" while can_cancel; polls …/data every 10 s while open
window.RKIntakePage(d)     // intro, visitor block, fields by type (select as choices, text as textarea), prefill, thanks on 201
// pure, exported for tests:
RKCatalogue.orderBody(data, basket, visitor, choice) -> {lines, visitor, fulfilment?, address?, note?}
RKCatalogue.receiptsKey(org, page) -> "rk.receipts." + org + "/" + page  // the last 10 receipt URLs, newest first
RKIntake.prefill(fields, prefillNames, search) -> {name: value} // only listed names; a select value must be an option
RKIntake.body(fields, values, visitor) -> {visitor, fields}
```

- Copy: "Kirim pesanan", "Ambil sendiri" and "Diantar" come from the option labels. "Pesanan terkirim". "Salin tautan" ("Simpan tautan ini untuk melihat status pesanan."). "Kirim". The thanks text comes from the server. 429: "Terlalu banyak permintaan. Coba lagi dalam {n} detik." `portal_daily_max`: the server's message.

- [ ] **Step 1: Write the failing tests**

```js
test("orderBody sends no fulfilment when the page has none, and no address unless the choice needs one", …);
test("receipts keep the newest 10", …);
test("prefill takes only listed names and valid select values", () => { assert.deepStrictEqual(plain(I.prefill(FIELDS, ["subjek"], "?subjek=harga&pesan=x")), { subjek: "harga" }); assert.deepStrictEqual(plain(I.prefill(FIELDS, ["subjek"], "?subjek=zzz")), {}); });
```

Server: in `TestPortalOpenLinks`, the shell body contains `/portal/catalogue.js` and `/portal/intake.js`.

- [ ] **Step 2: Run them and confirm they fail**

Run: `node --test web/portal/test/*.test.js`
Expected: FAIL

- [ ] **Step 3: Implement.** Then check by hand at phone width: run `cd kernel && make run-demo APPS=testdata/open-portal/apps SITE=testdata/open-portal/site`, sign in, and switch on `katalog` and `kontak` (with curl or Task 16's screen). Open `/p/kopi-senja/katalog` and `/p/kopi-senja/kontak` at 360 px and place one order and send one form.

- [ ] **Step 4: Run them**

Run: `node --test web/portal/test/*.test.js`, then (DB) `./internal/server -run 'TestPortal'`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add web/portal kernel/internal/server/portal_open_test.go
git commit -m "portal: catalogue, receipt and intake pages (contract 0109 §3, §4)"
```

### Task 16: App "Halaman publik"

**Files:**
- Create: `web/app/publik.js`, `web/app/test/publik.test.js`
- Modify: `web/app/api.js:524-536` (methods, and the preview write-guard list), `web/app/shell.js:54-57` (route), `:310-320` (`featureNav`), `:520-535` (`navId`), `:830` (`VIEWS`), `:843` (settings kinds), `web/app/index.html` (script after `tampilan.js`), `web/app/sw.js:70` (`PRECACHE`)
- Test: `web/app/test/api.test.js`, `web/app/test/shell.test.js`

**Interfaces:**
- Consumes: `GET /api/v1/portal` (items carry `type`, `anchor`), `GET /api/v1/portal/{page}/links`, `POST …/open`, `POST …/open/close`, and meta `portals` (Task 8).
- Produces:

```js
api.portalPages()                 // GET  /api/v1/portal
api.portalOpenLinks(page)         // GET  /api/v1/portal/{page}/links
api.portalOpen(page, body)        // POST /api/v1/portal/{page}/open      (a write: refused in preview)
api.portalClose(page, id)         // POST /api/v1/portal/{page}/open/close (a write)
RA.PublicPagesPage                // #/pengaturan/publik, route kind "publicPages", nav id "pengaturan/publik", icon "globe"
// pure helpers:
RA.openPages(list) -> pages of type catalogue or intake, sorted by label
RA.publicRows(page, links) -> unanchored: one row ({link|null, on}); anchored: one row per link, by title
RA.qrFileName(page, link) -> "qr-" + page.name + (link.slug ? "-" + link.slug : "") + ".png"
RA.viewsText(link) -> "12 kali dibuka · terakhir 2 Des 10.05" | "Belum pernah dibuka"
```

- The nav entry shows when `(meta.portals || []).length > 0`, after Tampilan. Each row has the address, a switch (on: `portalOpen`; off: `portalClose`), the views text, "Salin alamat" and "Unduh QR" (an `<a download>` on `link.qr`). Anchored pages also get "Tambah alamat", which opens a picker of `ctx.api.list(anchor.model, {filter: active != false when the model has active, limit: 200})` and then calls `portalOpen(page, {record})`.

- [ ] **Step 1: Write the failing tests**

```js
// shell.test.js
assert.deepStrictEqual(plain(p("#/pengaturan/publik")), { kind: "publicPages" });
test("Halaman publik: shown when meta.portals has a page", () => { /* sideNav with portals [] -> absent; [{name:"katalog"}] -> id "pengaturan/publik", label "Halaman publik"; navId({kind:"publicPages"}) */ });
// api.test.js
test("Halaman publik calls", async () => { /* the four calls -> GET /api/v1/portal, GET /api/v1/portal/katalog/links, POST …/open, POST …/open/close {id}; preview refuses portalOpen */ });
// publik.test.js
test("publicRows: an unanchored page has one row, off when it has no link or a closed one", …);
test("publicRows: anchored rows sorted by title", …);
test("qrFileName and viewsText", …);
// sw.test.js keeps passing only once publik.js is in PRECACHE
```

- [ ] **Step 2: Run them and confirm they fail**

Run: `node --test web/app/test/*.test.js`
Expected: FAIL

- [ ] **Step 3: Implement**, following `team.js` for the screen shape (pure helpers first, then React parts using `ctx.api`).

- [ ] **Step 4: Run them**

Run: `node --test web/app/test/*.test.js`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add web/app
git commit -m "app: Halaman publik lists, switches and shares open portal pages (contract 0109 §7)"
```

### Task 17: Whole-branch verification

- [ ] **Step 1: Vet and all kernel tests**

Run: `cd kernel && make vet && make test 2>&1 | grep -E '^(FAIL|ok|---)' | grep -v '^ok' ; echo done`
Expected: only `done` (no FAIL lines). Some packages need `rangka-connectors` next to the workspace and skip without it.

- [ ] **Step 2: Validator parity on every portal fixture**

Run: the loop in Task 4 Step 4
Expected: six `identical:` lines

- [ ] **Step 3: Browser units**

Run: `node --test web/portal/test/*.test.js && node --test web/app/test/*.test.js`
Expected: PASS

- [ ] **Step 4: Check the branch for forbidden names**

Run `git diff origin/main` and `git log origin/main..HEAD --format=%B` through a case-insensitive grep for the product names this repository must never carry. The names are left out of this file on purpose; the executor knows them from the project rules.
Expected: no match

---

## Calls this plan makes where the spec is silent or loose (check these)

1. **Phone digits.** The YAML comment says "9 to 15 digits"; the text says "`+` and 8 to 15 digits (E.164)". The plan follows the text. A bare `812…` without `0`, `62` or `+` is refused. So is a `+0…`.
2. **The guest alias carries visitor rules.** An order page's `guest` is now validated as `visitor.name`: 2 to 60 characters, control characters refused. The old cap was 40. The existing test moves from 41 to 61 characters.
3. **Route names the spec does not give:**
   - intake submit: `POST {base}/submit`;
   - receipt cancel: `POST /p/<org>/<page>/<token>/cancel`;
   - og:image: `GET /p/<org>/<page>/logo` (the letterhead logo; omitted when there is none).
4. **New refusal codes the spec does not list:**
   - `portal_open_only`, `portal_token_only`, `portal_slug`, `portal_slug_taken`;
   - `fulfilment_value` (no or unknown fulfilment);
   - `portal_field_value`, `portal_required` (intake fields; `visitor_required` stays for visitor keys);
   - `intake_refused`;
   - `portal_body_too_large` (with 413).
5. **`anchor.title` required** is checked by the validator only for catalogue and intake (`portal_slot_missing`). A missing `anchor.model` or `anchor.field` stays a `schema` error, as today. Order pages keep an optional title.
6. **Slots refused per type.**
   - On catalogue and intake: `lifetime_days`.
   - On catalogue: `guest`, `daily_max`, `intro`, `prefill` and `thanks`.
   - On intake: `note`.

   The spec's unused list is not exhaustive, so the plan uses one allowed set per type.
7. **Intake field types** use the §4 allow list (data, text, select, date, int, float, currency, check, phone). The model schema has no `email` type, so an email field is `data`. Other types the Validation table does not name (multiselect, datetime, duration, rating and so on) are refused too.
8. **Text length** is 1,000 characters for every text field. Model fields declare no length, so "unless the field is shorter" never applies.
9. **Views** are counted on `…/data`, as 0073's code does, not on the shell GET. Counting the shell would count search crawlers of `index: true` pages.
10. **Receipt resend:** an idempotent replay rotates the receipt's token (same row, new hash) instead of storing the URL. The first URL stops working.
11. **The form token key** lives in `rk_keys` (kid `portal-form`), so every kernel instance accepts the others' tokens. The token is reusable within its 10 minutes; the buckets bound reuse.
12. **"A slug pattern break in fixtures"** (`schema` row) has nothing to check: slugs are not declared in any `.rk` file. They are checked at run time (`400 portal_slug`).
13. **Description and title text** of indexable pages: `"<label> · <org>"` and `"<label> dari <org>. Pesan langsung dari halaman ini."`.
