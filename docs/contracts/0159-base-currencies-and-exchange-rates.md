# 0159 Base currencies other than IDR, exchange rates and rounding per currency

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (schema 0.5 `config.json`,
`flow.json` and `connector.json`, both validators, kernel money, engine, store, REST, print, exports, imports, portal,
web app, docs and skills) · Affects: nobody has to change anything; an organisation whose config names no other
currency (every site before this contract) behaves exactly as before · Builds on: 0013 (money and currency), 0010
(per-org config), 0008 and 0029 (print and XML files), 0024 (exports), 0012 (imports), 0117 (flow steps), 0139
(answered calls), 0002 and 0033 (connectors and money-touching) · Issue: rangka-os/rangka-os#402 (part of #339)

## Context

- `config.currency` accepts `IDR` only. Contract 0013 gave documents a foreign currency (a `money` field with a rate
  and an IDR twin), but the organisation's own amounts are rupiah everywhere: `currency` fields, the `<field>_idr`
  twins, totals, dashboards, prints, exports and PPN.
- A business abroad, or an Indonesian group with a subsidiary that keeps USD books, cannot run on Rangka.
- Rates are typed into each document by hand. Nothing keeps a rate per day, and no connector can feed one.
- Amounts are integers today (whole rupiah). Most other currencies have cents; a few have none (JPY) or three
  decimals (KWD). Existing IDR data must not move: no migration, no new meaning for a stored number.

## Decision

### 1. `config.currency` names the base currency

```yaml
# config.rk
currency: USD            # the site's organisations keep their amounts in USD
orgs:
  pt_induk:
    name: PT Induk
    config: {currency: IDR, tax: {pkp: true}}   # one org in rupiah with PPN
```

- The schema enum (both copies of `config.json`) lists the codes the kernel takes: `IDR` (default) and `AED AUD BHD
  BND CAD CHF CNY DKK EUR GBP HKD INR JPY KRW KWD MYR NOK NZD OMR PHP QAR SAR SEK SGD THB TWD USD VND`. Any other code
  is a schema error. An org's `orgs.<id>.config.currency` overrides the site's (contract 0010 merging), so one site may
  hold orgs in different currencies on the same tables.
- `Registry.BaseCurrency(org)` is the one source; `/api/v1/meta` gives the caller's org
  `currency: {code, minor_units, rupiah}`.

### 2. Storage: whole minor units, IDR unchanged

- A `currency` field and every `<field>_idr` twin hold **whole minor units of the org's base currency**. IDR's minor
  unit is the rupiah (exponent 0, Indonesian practice; ISO 4217 lists 2), so an IDR org stores exactly the integers it
  stores today. A USD org stores cents (`1250` is USD 12.50), JPY whole yen, KWD fils.
- The columns do not change (`numeric` for `currency`, `bigint` for twins), and the twin keeps its `_idr` name: it is
  now "the amount in the base currency". No data moves.
- Machines see minor units: the REST and MCP JSON, CEL, hooks, change sets, webhooks and the import API take and give
  integers. People see major units: the web app, prints, CSV/XLSX exports, printed lists, pivots and reports, delivery
  e-mails, the portal and spreadsheet imports convert at the edge.
- **The base is locked.** `rk_org_currency` records an org's base the first time the kernel syncs it (migrate,
  serve, a reload after a change set); a later config that names another one stops the sync with
  `base currency changed: org <id> keeps its amounts in IDR, config.rk now says currency USD`. Ruang coba orgs are not
  locked. An operator who sets a currency on an org that holds no amounts yet removes its row first.

### 3. Values and rounding per currency

- **Exponents** (`money.MinorUnits`): IDR, JPY, KRW, VND 0; BHD, KWD, OMR 3; every other listed or valid code 2.
- **A document in the base currency** (its currency field empty or equal to the base): a computed `money` value is
  rounded to the base's decimals as it is computed (half away from zero; IDR whole rupiah as in 0013); an entered one
  with more decimals is refused: `Rupiah tidak memakai desimal` (IDR, unchanged), `JPY tidak memakai desimal`,
  `USD maksimal 2 angka desimal`. The rate is ignored (1).
- **A document in a foreign currency** keeps 4 decimals as in 0013; its twin is
  `round(amount × rate × 10^exponent)` half away from zero, `rate` being base units per one foreign unit. A missing
  rate fails the save (`missing_rate`) as before.
- **A `currency` field of an org whose base is not IDR** is whole minor units: an entered fraction is refused
  (`Deposit ditulis dalam satuan terkecil USD (1/100), tanpa desimal`; `… ditulis tanpa desimal (JPY)`), a computed or
  default value is rounded to a whole minor unit, and a money decimal written into it (an amount in major units,
  `balance: grand_total - paid_amount`) is scaled by 10^exponent first. In an IDR org a `currency` field is stored as
  computed, exactly as before.
- Foreign amounts are shown with their own ISO decimals (`JPY 1.251`, `KWD 1,235`); most stay at two.

### 4. Exchange rates: by hand and from connectors

- `rk_fx_rates (org_id, currency, base, rate_date, rate numeric(24,10) > 0, source, set_by, updated_at)`, one rate per
  org, currency and day, RLS like its neighbours, in backups like every org table.
- **Lookup.** When a document in a foreign currency is saved with its rate field empty (or 0), the kernel fills it with
  the newest rate of that currency, in the org's current base, on or before the document's `posting_date`, else its
  `date`, else today in the org time zone. A rate the document holds is never replaced; without a stored rate the save
  fails with `missing_rate` as before. An org with no rates (every site today) sees no change.
- **By hand.** `GET /api/v1/fx-rates?currency=` (every signed-in member; not a paired device) →
  `{base, minor_units, data: [{currency, base, date, rate, source, set_by, updated_at}]}` newest day first, at most
  500. `POST /api/v1/fx-rates {currency, rate, date?}` and `DELETE /api/v1/fx-rates/{currency}/{date}` are for owners
  (not the embedded assistant); each is audited (`fx_rate.saved`, `fx_rate.deleted`). A rate is a number or decimal
  text above 0 with at most 10 decimals and 14 integer digits; the currency three capital letters other than the base;
  the date `YYYY-MM-DD` (today when absent). Refusals are 422 `invalid_rate` in Indonesian.
- **From a connector: the `fx_rate` flow step.**

  ```yaml
  # a vendor pushes a rate (a webhook trigger)
  name: kurs_masuk
  on: kurs.rate_published
  steps:
    - fx_rate: {currency: event.currency, rate: event.rate, date: event.date}

  # or the kernel asks every morning (an answered call, contract 0139)
  name: kurs_harian
  schedule: "0 8 * * *"
  steps:
    - {call: kurs.latest, with: {base: "'IDR'"}, answer: k}
    - for_each: k.rates
      as: r
      do:
        - fx_rate: {currency: r.currency, rate: r.rate, date: r.date}
  ```

  `currency`, `rate` and `date` (optional) are CEL; the step writes in the flow's transaction (a failed run leaves no
  rate), replaces the rate of that day and records `source: flow:<flow name>`. Its input checks are the API's; a bad
  value fails the run (400). It is a new `oneOf` entry of `flow.json`'s step; both validators check its expressions'
  parentheses. A data patch may not use it (`patch_step`), and a connector whose flow writes rates touches money
  (contract 0033 §4: a rate changes every base amount saved after it).
- **Web app.** Pengaturan → **Kurs mata uang** (`#/pengaturan/kurs`): the base currency in a sentence, the owner's form
  (currency, rate with an Indonesian or English decimal mark, day), the rates with their source ("Diisi manual",
  "Dari alur kurs_harian") and Hapus. The menu entry shows for owners once the business can use rates (a base other
  than IDR, or a model with a `money` field).

### 5. Rupiah-only features

| Feature | IDR org | Other base |
| --- | --- | --- |
| PPN (`tax:`, CEL `tax`, print `.Tax`, `taxrate`, `dppfactor`) | unchanged | **refused in config**: a `tax:` block where the base is not IDR is `tax_needs_idr` (error), on the site and in an org's config; an org that only inherits the site's `tax:` gets **no PPN**: `ppn_rate` 0, `pkp` false, `ppn_fee_only` false |
| `terbilang` in print | "… rupiah", unchanged | **adapted**: Indonesian words with the code, "seribu dua ratus lima puluh koma lima USD" |
| XML files (`output: xml`, the Coretax e-Faktur and BPPU files of contract 0029) | unchanged | **refused**: 409 `currency_not_idr` before anything renders |
| QRIS on a portal's pay block | unchanged | **refused**: the portal sends `qris: null` (a QRIS payload is rupiah, EMVCo currency 360) |
| Connectors that take an amount (DOKU, Xendit, Midtrans …) | unchanged | **refused** per call: an action with an input of type `currency` is sent only when the connector lists the org's base in the new `currencies:` key; absent, it is `[IDR]`. Otherwise the call fails `connector_currency` (permanent, audited) |

`connector.json` gains `currencies: [<ISO code>, …]` (optional, at least one, unique). Connectors without an amount
input (mail, rate feeds, storage) never check it.

### 6. Formatting

- **Print.** A render carries `Currency` (the org's base, `.Currency` in templates): `rupiah` prints a base amount in
  it (`USD 1.250,50` for 125050; IDR `Rp 1.250.000` as before) and `terbilang` as in §5; `money` takes each currency's
  decimals. The reference invoice template (`templates/print/sales_invoice.html`) prints its currency fields with
  `rupiah` when the document is in the base currency, which is the same output as before for IDR.
- **Exports and imports.** CSV and XLSX of a list, a dashboard, a pivot, a report or a delivery write a base amount in
  major units with `.` as the point (`1250.50`); an IDR org writes whole rupiah as before. A spreadsheet import reads a
  `currency` column in major units (`12,50`, `1,250.50`, `USD 3`) with at most the base's decimals and stores minor
  units; IDR keeps "harus rupiah bulat".
- **Printed tables** (list and report PDFs, pivots, delivery pages and KPIs) write `USD 1.250,50`; IDR `Rp 1.250.000`.
- **Web app and design system.** `RangkaAppAPI.rupiah`/`parseRupiah` and `Rangka.formatRupiah`/`compactNumber` follow
  the base `/api/v1/meta` gives (`setBase`): code and decimals with the Indonesian separators the app already uses in
  every language (contract 0125), so inputs parse the same way; IDR is untouched. `money(n, code)` uses the ISO
  decimals. Approval summaries send a base amount as a major-unit decimal with its code.
- **Portal.** Prices and amounts of `currency` fields are divided by 10^exponent and shown with the currency's
  decimals.
- **OpenAPI.** An org whose base is not IDR reads "Whole minor units of USD (2 decimals)" for currency fields and
  twins; IDR keeps "Rupiah" and "whole rupiah".

## Decisions made while writing this contract

1. **Integer minor units, not decimals, for base amounts.** The columns and every integer path (hooks in whole units,
   stock valuation, ledgers, twins as `bigint`) keep working unchanged, IDR's numbers keep their meaning, and no
   column is retyped. Decimals in `currency` fields would have needed a `bigint` → `numeric` migration of every twin.
2. **Minor units on every machine surface, including CEL and the API.** One rule for computes, hooks, the browser's
   preview evaluator and API clients. Only human surfaces convert. The one place CEL needs care is mixing a `money`
   decimal (major units) with a `currency` field (minor units) in a non-IDR org; writing a decimal into a `currency`
   field scales it (§3), and twins are the right input for base totals. The form's live preview (the browser's
   evaluator) does not know a decimal from a number and shows such a compute unscaled until the save; the saved
   record, computed by the kernel, is authoritative, as everywhere in contract 0013.
3. **IDR keeps its exponent 0**, though ISO lists 2: Indonesian invoicing writes whole rupiah and contract 0013 made
   that a rule.
4. **The twin keeps its `_idr` name.** Renaming it would change every app, view and dashboard; its meaning is now "base
   amount", which is rupiah for every existing site.
5. **Foreign documents keep 4 decimals** (contract 0013); rounding per currency applies to the base, so an IDR site's
   USD documents compute exactly as before. Only the display of 0- and 3-decimal foreign currencies changes (JPY no
   longer shows ",00").
6. **The base cannot change once synced.** A change would turn rupiah into cents; refusing at sync time (with the
   offending org named) is safer than a migration nobody can review.
7. **Rates live in a kernel table, not in an app model.** The kernel fills a document's rate itself, under RLS and
   inside the save's transaction; an app model would make the lookup depend on an app being installed. Apps keep their
   own `exchange_rate` model if they want one (rangka-apps `currency`); a flow can copy between them.
8. **A flow step, not a dedicated connector hook, feeds rates.** Any trigger (webhook push, schedule with an answered
   call, a manual run) and any connector shape can feed them, and the canvas, money-touching and patch rules apply.
9. **PPN is refused in config, adapted at run time.** A `tax:` block on a non-IDR scope is a mistake worth an error;
   an org that only inherits an IDR site's `tax:` simply has no PPN, so a site may mix IDR and USD orgs.
10. **XML files are refused, not checked one by one.** Contract 0029 introduced them for Coretax; the kernel cannot tell
    a tax file from another XML, and none of today's are useful outside rupiah.
11. **Connectors default to `[IDR]`.** Every catalogue connector that takes an amount today takes rupiah; defaulting to
    "any" would send cents of a USD org to DOKU. A connector for another market lists its currencies.
12. **The lookup date** is `posting_date`, else `date`, else today: the names the catalogue's documents use. A model
    with another date field can set its rate with a default or a flow.
13. **Separators stay Indonesian in every language** (contract 0125 §6): the base changes code and decimals, not the
    notation, so `parseRupiah` reads what the app writes.
14. **Limits:** 29 base currencies; rates above 0 with at most 14 integer digits and 10 decimals; 500 rates per list;
    a lookup per foreign document saved with an empty rate (one indexed query).

## What an apps-side change would need (rangka-apps, not changed here)

- **`currency` module.** Its `currency` and `exchange_rate` models assume IDR (`Kurs (Rp per 1 unit)`); a non-IDR org
  would label the rate "per 1 unit of the base", and could feed `rk_fx_rates` with a flow (`on: exchange_rate.created`
  → `fx_rate`) or drop the model in favour of the kernel's rates.
- **Accounting FX revaluation (rangka-apps#167).** It revalues open foreign balances into IDR using `*_idr` twins and
  posts rupiah gains and losses. For another base it must read the org's base (`/api/v1/meta` `currency`, or the CEL
  values it already uses through twins), treat twins as base minor units (not rupiah), round gains to the base's minor
  unit, and pick its revaluation rates from `rk_fx_rates` (or its own model) in that base.
- **Invoicing, payments, POS.** Computes written with rupiah literals (`if total > 5000000`), `tax_rate` defaults of
  `'12'`, PPN lines, e-Faktur numbering, QRIS and DOKU flows are Indonesian; a USD org should not install `tax_id`,
  `coretax` or `payments_hosted`, and the invoice templates should print currency fields with `rupiah` (as the kernel's
  reference template now does) and terbilang only for the base.
- **Defaults and fixtures** in rupiah (prices like `25000`) mean USD 250.00 in a USD org; a module meant for both
  ships per-currency defaults.

## Consequences

- An organisation can keep its books in any of 29 currencies; a site can mix orgs in different currencies.
- Every existing site keeps its numbers, prints, exports and API exactly; the only visible change for IDR sites is
  ISO decimals on 0- and 3-decimal foreign amounts, and a Kurs mata uang page for owners of businesses with money
  fields.
- Foreign documents can take their rate from a table kept by hand or fed by a connector.
- Rupiah-only features cannot be used by mistake in another currency.

## Tests

- Kernel money (`internal/money/currency_test.go`): exponents, `ToBase` equal to `ToIDR` at exponent 0, half away
  from zero, overflow, minor/major conversions.
- Validators (`internal/meta/currency_test.go`, both validators byte-identical through `make compare-python`):
  `testdata/currency` (IDR site, USD and JPY orgs, a rate-feed flow and a mock rate connector) is valid;
  `testdata/broken-currency` raises `tax_needs_idr` on the site and an org, an unknown code (schema), an `fx_rate` step
  without `rate` (schema) and unbalanced parentheses; the enum equals the kernel's list in both schema copies;
  `TaxSettings` gives no PPN to non-IDR orgs; a flow that writes rates touches money.
- Engine money tests per base (`internal/engine/currency_test.go`, Postgres; the IDR, USD and JPY orgs of
  `testdata/currency` on one database): base documents (rounding, twins, rate ignored), foreign documents (twins,
  header twin from its own amount), switching to the base, checks (fractions per currency, `missing_rate`, range,
  client twins ignored), money decimals into currency fields, entered currency fields, aggregate totals, rate lookup
  (date, today, explicit rate kept, another org's rates unseen), rate input checks, the `fx_rate` step (recorded,
  used by the next document, a bad rate fails the run and records nothing), the base lock. The contract 0013 tests in
  `money_test.go` run unchanged for the IDR org.
- REST (`internal/server/currency_test.go`, the catalogue's demo business once in IDR and once in USD): `/meta`
  currency, an invoice's whole minor units, the print (`rupiah`, `terbilang`), list export, pivot JSON, pivot CSV and
  printed pivot; XML refused for USD; the rates API (owner writes, member reads, 403, 404, 422, 400, audit); a
  connector-fed rate by webhook push and by the daily answered call to a mock vendor.
- Unit: print (`BaseMoney`, `TerbilangIn`, a render per base), imports (`ConvertIn` per base), exports and printed
  tables (`groupedIn`, `majorLine`, `cellOf`, `kpiCell`, OpenAPI note), connector refusal.
- Web: node tests for `api.js` (IDR unchanged, USD and JPY, `setBase` from `/meta`), the design system's amounts, the
  Kurs page helpers and its menu entry, the portal's prices; Playwright: the owner adds, lists and deletes a rate at
  1280 and 400 px; with `/meta` saying USD a sales invoice shows dollars and cents.
