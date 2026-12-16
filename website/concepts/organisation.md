# Organisation and overlays

An organisation's choices live in a few site files. Its people and records live in the database and are managed in
[Rangka Console](/tools/console) and with `rangka user` ([CLI](/reference/cli)).

## config.rk

```yaml
apps: [crm]                       # installed apps, in menu order; must be allowed by the plan
plan: tumbuh
locale: id-ID
currency: IDR
timezone: Asia/Jakarta
tax: {ppn_rate: 12, dpp_ratio: 11/12, pkp: true}
numbering:
  invoice: {pattern: "INV-{YYYY}-{#####}", reset: yearly}
theme: kopi_senja
layout: crm_first
sso: {domains: [kopisenja.id], required: false}
ai: {enabled: true, auto_apply: never, approvers: [owner, sales_manager]}
```

The kernel installs the modules each app lists. Reference: [config.rk](/reference/schema/config).

### Base currency

`currency` is the currency the organisation keeps its own amounts in: IDR by default, or one of AED, AUD, BHD, BND,
CAD, CHF, CNY, DKK, EUR, GBP, HKD, INR, JPY, KRW, KWD, MYR, NOK, NZD, OMR, PHP, QAR, SAR, SEK, SGD, THB, TWD, USD and
VND. An org in `orgs:` may set its own. `currency` fields and the twins of money fields hold whole minor units of it:
rupiah for IDR (exactly as before), cents for USD (`1250` is USD 12.50), whole yen for JPY. The API, CEL and hooks
see those integers; the app, prints, exports, imports and the portal show and read major units (`USD 1.250,50`).

- Pick it before the organisation records amounts: the kernel records it on the first sync and refuses a later change
  (rupiah would read as cents).
- PPN is for rupiah: `tax:` where the currency is not IDR is an error (`tax_needs_idr`); an org that only inherits an
  IDR site's `tax:` has no PPN. Terbilang names the currency instead of "rupiah"; XML tax files, QRIS and connectors
  that take rupiah (DOKU, Xendit, …) are refused for such an org unless the connector lists the currency in
  `currencies:`.
- Exchange rates: Pengaturan → Kurs mata uang (the owner), `POST /api/v1/fx-rates`, or a flow's `fx_rate` step fed by
  a connector. A foreign-currency document saved with an empty rate takes the newest rate on or before its date.

Full rules: [contract 0159](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0159-base-currencies-and-exchange-rates.md).

### Several organisations in one site

One site can hold several legal entities, for example two PTs that share a team. `orgs:` lists them; each one's
`config:` overrides the site's keys for that organisation ([contract 0010](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0010-multi-org-and-row-scope.md)):

```yaml
# examples/sites/demo-jasa/config.rk (shortened)
orgs:
  pt_contoh_inspeksi:
    name: PT Contoh Inspeksi
    code: CIN                      # {ORG} in number patterns
    config:
      org: {legal_name: PT Contoh Inspeksi, npwp: '00.000.000.0-000.001'}
      tax: {pkp: true}
  cv_contoh_pelatihan:
    name: CV Contoh Pelatihan
    code: CPL
    config:
      org: {legal_name: CV Contoh Pelatihan, npwp: '00.000.000.0-000.002'}
      tax: {pkp: false}
```

Records are kept per organisation (Postgres row-level security). A person who belongs to several switches between
them in the app. A role with `scope:` limits its members to the records of their own outlets.

## features.rk

Plans and what each allows: apps, capabilities and limits. Plans can `extends` another. Rangka Cloud maps plans to
prices; a self-hosted installation can list one plan with everything. Reference: [features.rk](/reference/schema/features).

```yaml
plans:
  - name: mulai
    label: {id: Mulai}
    apps: [crm]
    capabilities: [realtime, queue, scheduler, files, search, notify_email, api]
    limits: {users: 3, outlets: 1, storage_mb: 1024, ai_credits_month: 200}
  - name: tumbuh
    label: {id: Tumbuh}
    extends: mulai
    apps: [crm]
    capabilities: [realtime, queue, scheduler, files, search, notify_email, notify_whatsapp, api, mcp, ai, sso]
    limits: {users: 15, outlets: 5, storage_mb: 10240, ai_credits_month: 2000}
```

## Overlays: the company layer

An organisation's own fields, rules, approvals and form placements live in `custom/<model>.rk`, on top of the module's
model, without touching the module's files. Reference: [overlay.rk](/reference/schema/overlay).

```yaml
# custom/sales_invoice.rk
model: sales_invoice
fields:
  - {name: x_po_number, type: data, label: {id: Nomor PO}}
rules:
  - name: po_for_wholesale
    on: submit
    check: customer.x_customer_group != 'grosir' || x_po_number != ''
    message: {id: Nomor PO wajib untuk pelanggan grosir}
views: {form: {add: [{field: x_po_number, after: customer}]}}
```

- Overlay field names always start with `x_`.
- The kernel merges overlays onto module models at load, including through links (`customer.x_customer_group` reads the
  customer's overlay field).
- Overlay values are stored in the record's `x` JSONB column, so adding one needs no table change.
- Module and app upgrades never touch overlays, so customisations survive every upgrade.

### Changing an app's fields

An overlay changes properties of the app's own fields with `overrides`, by field name: `required`, `hidden`,
`read_only`, `default`, `label`, `help` and `in_list`
([contract 0126](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0126-overlay-field-overrides.md)).
In the app, Ubah mode's **Atur kolom** on a form writes them.

```yaml
# custom/customer.rk
model: customer
overrides:
  phone: {required: true, help: {id: Nomor WhatsApp aktif}}
  customer_group: {default: "'eceran'", in_list: true}
  payment_terms: {read_only: false}
```

- A **locked** field only gets stricter: a field the app marks `locked: true`, every money and stock field, the IDR
  twin of a money field and its currency and rate fields. An override may make it required, hidden or read-only, and
  change its label, note or list place, but never turn one of those off where the app has it on, nor give it a starting
  value (`field_locked`).
- Who may change or see a field (`read_only_for`, `hidden_for`) is never an override.
- On an app upgrade, an override that no longer fits (the field is gone, or the new version locks it) is a conflict the
  owner fixes before the upgrade can be approved; one on a field the app changed but that still fits is a warning,
  and it keeps applying after the upgrade.

## The company's own tables and automations

A table or automation the company owns outright lives in the site itself: `models/x_<name>.rk` and
`flows/<name>.rk` ([contract 0016](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0016-site-company-module.md)).
The kernel loads them as one unit named `site`. A company model's name starts with `x_`, so a module upgrade can never
clash with it, and its fields are ordinary columns of its own table. Ubah's "Tambah tabel" and "Tambah otomasi" write
here, through a change set.
