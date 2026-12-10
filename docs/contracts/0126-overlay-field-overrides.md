# 0126 Overlays override properties of the app's fields

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
meta, change-set risk and the upgrade plan, web app Ubah mode) · Affects: rangka-apps (an app may mark a field
`locked: true`; nothing else changes for apps) · Builds on: 0004 §6 (upgrade plan, overlay conflicts and
`overlay_field_changed`), 0013 (money fields and their IDR twins), 0015 §3 (overlays), 0027 (field visibility), 0049 §5
(`labels`), 0106 (`on_delete`), 0111 §7 (an overlay's `checks`) · Issue: rangka-os/rangka-os#366, part of #335

## Context

- An overlay (`custom/<model>.rk`) can add fields, rules, approvals, options, checks and words, but it cannot make an
  app field required, hidden or read-only, or give it a starting value. A business that needs one of these small
  changes forks the app, and then loses every upgrade.
- 0111 §7 let an overlay add checks, and only add them: a company may make its data stricter, never looser. Making a
  field optional or writable is a loosening, so it needs a rule for when it is allowed.
- Money and stock fields carry the books. A company must never be able to turn off what an app requires of them, nor
  slip in a starting amount nobody types.

## Decision

### 1. `overrides` in an overlay

```yaml
# custom/customer.rk
model: customer
overrides:
  phone: {required: true, help: {id: Nomor WhatsApp aktif}}
  npwp: {hidden: true}
  customer_group: {default: "'eceran'", in_list: true}
  payment_terms: {read_only: false}
  credit_limit: {read_only: true, label: {id: Plafon}}
```

`overrides` maps a field name to the properties the company sets on it. The keys are the field's own keys, with the
same meaning:

| Key | Type | Meaning |
| --- | --- | --- |
| `required` | boolean | must be filled to save |
| `hidden` | boolean | not shown in the form (a required field without a default still is) nor on a portal page |
| `read_only` | boolean | clients cannot write it; flows and hooks still do |
| `default` | CEL | evaluated when the record is made |
| `label` | label | the company's word for the field |
| `help` | label | the note under the field in the form |
| `in_list` | boolean | a list column when the list names no columns, and exported |
| `personal` | `true` only | the field holds the person's own data (0128): a personal data request copies, corrects and erases it. An overlay may turn it on, never off (`personal: false` is a schema error, and the merge never drops an app's `personal: true`), as it may turn `sensitive` on a model on and never off (0123) |

A name may be a field of the app model or one of the overlay's own `x_` fields (as for `checks`). Who may write or see
a field (`read_only_for`, `hidden_for`), its type, links, computes and every other key stay the app's: an overlay
cannot override them.

### 2. Merging

The kernel merges the overrides onto the model at load, after `labels` and before `checks` (0111 §7). The merged field
is what the kernel enforces on every write (REST, imports, device writes, the portal's intake), and what the meta
endpoint, the form, the list, exports and print formats see. The app's files are never changed.

- An override's `label` counts as a word of `labels`, so a money field's IDR twin follows it ("<label> (IDR)",
  0013), as with `labels`.
- A `default` applies when the record is made, as an app's default does; a stored record is not rewritten.
- `read_only: false` on a field the app makes read-only lets clients write it. `hidden: false` shows a field the app
  hides.

### 3. Locked fields only get stricter

A field is **locked** when the app marks it `locked: true` (a new field key), or when it is:

- a money or stock field: `money: true`, a `currency` or `money` field unless `money: false`, or `stock: true`
  (`meta.SensitiveField`, the rule that already makes their changes high risk);
- an IDR twin (a `currency` field, so a money field);
- the `currency_field` or rate field (`rate_field`, else `rate`) of a `money` field: the amount means nothing without
  them.

An override **loosens** a field when it sets `required`, `hidden` or `read_only` to `false` where the app's field has
`true`, or sets a `default` at all. On a locked field every loosening override is refused (`field_locked`). Making a
locked field stricter is allowed: `required: true`, `hidden: true`, `read_only: true`, and `label`, `help` and
`in_list`, which only change how it is shown.

The comparison is with the app's field, not with the overlay's earlier version: a company that made a locked field
required may make it optional again.

The kernel's merge applies the same rule as a backstop: an override that would loosen a locked field, or give a
computed field a default, is skipped, so a site loaded despite its errors still never loosens one.

### 4. Validation

Both validators, on `custom/<model>.rk`, with the same messages:

| Code | When |
| --- | --- |
| `unknown_field` | the name is not a field of the model or of the overlay |
| `field_locked` | an override loosens a locked field (§3) |
| `override_key` | a `default` on a computed field (a computed field never takes a default, as on a model) |
| `override_conflict` | `labels/<field>` and `overrides/<field>/label` both give the field a word |
| `heading_key` | an override of a `heading` other than `label`, `help` or `hidden` (0111 §4) |
| `password_key` | `default` or `in_list` on a `password` field (0111 §2) |
| `on_delete_required` | `required: true` on a link with `on_delete: set_null` (0106) |
| `personal_type` | `personal: true` on a type an erasure cannot clear (0128 §1) |
| `personal_required` | a field personal and required once the overrides apply whose type takes no erasure marker (0128 §1), whether the override adds `personal` or `required` |

A `default` gets the expression checks (`unknown_field`, `cel_syntax`, …) against the merged model. The schema refuses
any other key (`overrides.<field>` has `additionalProperties: false`).

### 5. Change-set risk

Per field whose overrides change between the overlay's old and new version:

| What changes | Risk |
| --- | --- |
| only `label`, `help`, `in_list` | low: `changes how field <f> of <model> is shown (<keys>)` |
| `required`, `hidden`, `read_only` or `default` on a locked field | high: `overrides locked field <f> of <model> (<keys>) [<why locked>]` |
| … on a field some roles may not change or see (`read_only_for`, `hidden_for`) | high |
| … on a field of a submittable model | high |
| … elsewhere | medium: `overrides field <f> of <model> (<keys>)` |

A `default` that reads a field hidden from some roles into a field those roles see is high, as for a field's own
default (audit flow-locked F2). The web app says every reason in Bahasa Indonesia.

### 6. App upgrades

An upgrade plan (0004 §6) re-validates the overlay against the new version, so every way an override stops fitting is
caught before anything is applied:

- the field is gone: `unknown_field`, a conflict;
- the new version locks the field (`locked: true`, or it becomes a money field) and the override loosens it:
  `field_locked`, a conflict;
- the field became computed and the override gives it a default: `override_key`, a conflict.

A conflict makes the plan invalid; the owner changes the overlay and plans again. When the overlay still validates but
the app changed a field it overrides, the plan carries `overlay_field_changed` (a warning the owner may approve), naming
what changed: `type`, `options`, `to`, `required`, `locked`, `compute`, and each key the override sets. The same now
holds for a field named by `checks` (0111 §7), which the warning did not cover before.

### 7. Web app

In Ubah mode a form has **Atur kolom**: pick a field, then its name (Nama kolom), its note (Keterangan), Wajib diisi,
Sembunyikan di formulir, Hanya bisa dibaca, Tampil di daftar, and Nilai awal (a formula). Saving proposes a change set
on `custom/<model>.rk` with only what changed; turning back a value the overlay set removes that override, so the app's
value returns. A field the overlay already words in `labels` keeps its word there.

A locked field is marked "(terkunci)" in the list and shows "Kolom ini dikunci app": the controls that would loosen it
are disabled with the reason, and Nilai awal is not offered. The dialog works from phone to desktop and by keyboard and
screen reader (native select, labelled checkboxes in a fieldset with a legend).

### Beside waves 1-5 and 0132

- **Imports (0132).** Imports save through the same path as the form, so an override's `required`, `read_only` and
  `default` apply to them: a row without a required value is a row error, a read-only column is not written (create or
  update), a new record gets the company's default, and the template marks the required column.
- **Dashboards and pivots (0122, 0120).** They read the merged model: an overridden label is the word a widget's empty
  link group uses (`Tanpa <label>`), and the axis headers the app shows.
- **Language (0125).** An override's `label` and `help` are labels like the app's: their `en:`, else the translation
  files' text for their `id`, and `GET /translations/missing` lists an untranslated one under `custom/<model>.rk`.
- **Risk.** `personal` counts like `required` (medium; high on a locked, role-limited or submittable field).

| `on_delete_required` | `required: true` on a link with `on_delete: set_null` (0106) |
| `personal_type` | `personal: true` on a type an erasure cannot clear (0128 §1) |
| `personal_required` | a field personal and required once the overrides apply whose type takes no erasure marker (0128 §1), whether the override adds `personal` or `required` |


- **The key is `overrides`, not `fields.<name>`.** An overlay's `fields` is already the list of its own `x_` fields;
  making it a map as well would give one key two shapes. `overrides` sits beside `labels`, `checks` and `options`, which
  are all maps by field name.
- **`help`, not `description`.** The issue says "description"; a field's note is `help` everywhere else (model.json,
  the form, 0111 §4), so the override uses the field's own key.
- **Money and stock fields are locked without `locked: true`.** The issue names them as what locking is for, and they
  are already high risk to change; an app would otherwise have to remember the flag on every amount. Their currency and
  rate fields go with them, since an amount without its currency is not an amount.
- **Any `default` on a locked field is refused**, not only one that differs from the app's: a starting amount nobody
  types is how money moves unnoticed.
- **Loosening is judged against the app's field.** The overlay's own earlier value is the company's to take back.
- **Unlocked fields may be loosened.** That is the point of the issue; the change set is medium or high risk and an
  approver sees it. Permissions (`read_only_for`, `hidden_for`) are not overridable at all.
- **`labels` and an override's `label` may not both name a field** (`override_conflict`) rather than one silently
  winning; in the kernel `labels` wins if a site is loaded despite the error.
- **The kernel's merge also refuses loosening**, so the rule holds even where validation errors are only warnings (a
  restore with missing packages, 0004 §5).

## Known limits

- `required` on a number, a check box or a rating asks nothing more of a save: those are never empty (0 and false are
  values).
- `required: true` with `read_only: true` and no default makes a field that clients cannot fill; only flows can. The
  validator does not refuse it, as it does not on an app's own field.
- `hidden: false` does not put a field on a portal page the app hides it from: portal pages are validated against the
  app's model (`portal_field_hidden`).

## What stays out

- Overriding `read_only_for`, `hidden_for`, `type`, `options` (an overlay appends options with `options`), `compute`,
  `depends_on`, `unique` or `set_once`.
- An override of a field of another app's model through a link.

## Tests

- Validators: `testdata/broken-site/custom/field_overrides.rk` (over `testdata/broken-apps/crm/models/field_overrides.rk`)
  carries every code of §4; `testdata/field-types/site/custom/pesanan.rk` uses every key, loosening unlocked fields and
  tightening locked ones, with no problem. `make compare-python` prints identical reports and the goldens are
  regenerated.
- Kernel unit tests (`meta/overrides_test.go`): `LockReason` for every kind of lock; the merged fields of the valid
  fixture (the twin follows the label, the app file unchanged); the merge skipping loosening and a computed default.
- Change-set tests: the risk of each row of §5 (`TestAssessOverrides`); `overlay_field_changed` for an override and a
  check on a changed field (`TestOverlayOverridesFieldChanged`).
- Kernel DB tests (`server/overrides_test.go`): the overrides in `/meta`, required and no longer required on a save,
  the default, `read_only` true and false over REST, and a change set loosening a locked field refused. The upgrade
  acceptance (`TestUpgradeOverlayOverridesOnChangedFields`): pipeline 1.1.0 locks a field the overlay made writable, so
  the plan is invalid with `field_locked`; with that override dropped, the retyped field the overlay hides is
  `overlay_field_changed`, and after the upgrade the overrides still apply and the record keeps its value.
- Web app: node tests for `fieldLocked`, `overrideOptions`, `opsFieldOverrides` and the risk reasons; Playwright
  (`test_ubah_field_overrides`) shows a locked field and applies a note and a list column.
