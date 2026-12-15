# 0143 Field masking (mask_for)

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
engine and REST/MCP, prints, change-set risk, web app, skills) · Affects: apps that want a role to see that a value
exists without seeing it (a phone, a NIK, an account number, a salary); nothing changes for a field without `mask_for`
· Builds on: 0027 (field visibility, `hidden_for`), 0073 (portal pages), 0092 (outbound webhooks), 0101 (record
history), 0133 (OpenAPI) · Issue: rangka-os/rangka-os#386 (epic #337)

## Context

- `hidden_for` (0027) removes a field from a role entirely: the role cannot tell whether a customer has a phone on
  file, whether a NIK was recorded, or whether a salary was entered.
- Staff often need exactly that much: a cashier confirms "the number ending 7890?" with the customer, an outlet head
  sees that an employee's NIK and account are filled in, a supervisor sees a salary row exists. Showing the value to
  them is more than their work needs (UU PDP: personal data beyond need, `rangka-review` red flags).
- The kernel already has one place where a field's value leaves the server for a caller and one rule for keeping it
  back (`Engine.Redact`, `FieldHidden` and the oracle rules of 0027 §3). Masking follows those points.

## Decision

### 1. `.rk`: `mask_for` and `mask` on a field

```yaml
fields:
  - {name: phone, type: phone, label: {id: Nomor WhatsApp}, mask_for: [cashier]}           # ****7890
  - {name: nik, type: data, label: {id: NIK}, mask_for: [cashier, outlet_staff], mask: {first: 2, last: 2}}  # 31****01
  - {name: salary, type: currency, label: {id: Gaji}, mask_for: [outlet_staff]}             # ****
```

- `mask_for: [roles]`: the roles that see the field masked, with the rule of `hidden_for`: an actor whose every role
  is listed sees it masked; one role that is not listed is enough to see the value (grants add up); the owner and
  kernel actors (seed, hooks, schedules, flows) always see the value. A money field's IDR twin follows its field.
- `mask: {first, last}` (each 0 to 8): how many characters stay readable at the start and the end. Default `first: 0`;
  `last: 4` on text types, `last: 0` on numbers and dates (a salary, a birth date shows as `****`).
- Types: `data`, `text`, `phone`, `npwp`, `email`, `url`, `barcode`, `int`, `float`, `currency`, `percent`, `date`,
  `datetime`: one-line values. Anything else (select, link, table, file, rich text, json, geo, password, ...) is
  refused (`mask_type`): use `hidden_for`.
- A role in both `hidden_for` and `mask_for` is hidden from, not masked for (`mask_hidden_overlap`, warning).
- Not overridable by an overlay (contract 0126 overrides list stays as it is); changing `mask_for` or `mask` in a change
  set is high risk, like `hidden_for`.

### 2. The masked form

`MaskValue`: the value as text (a number without exponent or trailing zeros), then the first `first` and last `last`
characters (characters, not bytes) around a fixed `****`. The number of stars never depends on the value, so its length
is not told either. A value no longer than `first + last` is `****` alone. `null` and `""` stay as they are: a masked
field still says whether it holds a value. Masking a masked value again gives the same text.

The masked form is always a string: a masked `currency` arrives as `"****"`, not a number. `GET /api/v1/meta` marks the
field `masked: true` for that caller, and the OpenAPI document (0133) describes it to them as a string.

### 3. Reads: where a masked field is masked

Everywhere `Redact` runs (0027 §2), a masked field's value is replaced by its masked form instead of being removed:
`GET` of a record, list rows, the result of every write (create, update, submit, cancel, amend, rename, a held action,
an approval's record), `CreateMany`/import results, MCP reads (`rangka_get_record`, `rangka_query`, `rangka_record_versions`, `rangka_record_timeline`, `rangka_trash`), prints
(HTML and PDF, the document, its links and related lists; a print format's `rupiah`, `number`, `money`, `date` and
`terbilang` print the masked text as it is), exports and scheduled deliveries (CSV, XLSX, the e-mailed tables),
dashboard list widgets, form scripts' and server scripts' record reads, Sampah entries, personal data request copies,
outbound webhooks (`data.record` for the subscription's role, 0092), the rows an edge device receives (masked for
any of its staff roles, like hidden for any), and rows of table fields (with the child model's `mask_for`).

Record history (0101): an old and a new value of a masked field show their masked forms, in the document and in
child rows. Realtime events carry no field values and are unchanged.

### 4. No oracle

Wherever 0027 §3 keeps a hidden value from a caller, it keeps a masked one too, because the masked text is all the
caller may learn:

- A filter the caller writes reads a masked field as its zero value (also in table rows and `option()`); a saved view
  whose filter or row filter reads one is refused for that role (`field_hidden_for_role`), as for a hidden field.
- `q` does not search it; a sort by it is ignored (List, the list widget, server scripts' `find`); a link whose title
  field is masked shows the stored code; Sampah does not show or search such a title; an assignment does not name it.
- An aggregate, rollup or pivot that groups or totals it is refused with 403 `field_hidden`; a dashboard widget that
  totals, groups, stacks or sorts by it is `{"hidden": true}`; a SQL report view (0120) has the column as null.
- A precondition (`_if`, 0077) on it is refused, as on a hidden field; a device's pins of it are not taken.
- A list column of a masked field is allowed: it shows the masked form.

### 5. Writes: a masked form never overwrites the value

For an actor for whom the field is masked:

- **Create** (form, REST, MCP, import, a new table row): a value is accepted, so a cashier can still enter a new
  customer's phone, except a string that holds `****`, which is dropped: it is the masked form of another record's
  value (a copied record, a form that sent back what it showed).
- **Update** (form, REST, MCP, import update, a table row matched by row name): the stored value is kept whatever the
  patch says, as for a hidden field (0027 §4). An empty stored value may be filled, as on create, except with a string
  that holds `****`.
- The field is not editable from a list or by Ubah kolom (0119).
- Flows, hooks, computes and the owner write it as before (metadata is trusted).

### 6. Portal pages

A customer holds no role, and a page has no masked form to offer: a field with any `mask_for` is treated as a field
with any `hidden_for` (0073 §2): never shown on a page, left out of the print the page serves and of the linked
customer record, and refused by the validator on a page (`portal_field_hidden`).

### 7. Validator

| Code | Level | When |
|---|---|---|
| `mask_type` | error | `mask_for` on a type that is not masked (§1) |
| `mask_without_roles` | error | `mask` without `mask_for` |
| `mask_hidden_overlap` | warn | a role in both `hidden_for` and `mask_for` |
| `naming_field` | error | a naming token names a masked field, or a masked field of a linked record (a document name shows it whole) |
| `portal_field_hidden` | error | a portal page lists a masked field (§6) |

Both validators print the same (`make compare-python`); fixtures `kernel/testdata/field-masking` (valid) and
`kernel/testdata/broken-field-masking` (every code).

### 8. Web app

- A masked value is shown as it arrives (`****7890`), with "Disamarkan" for screen readers and the readable part
  ("Disamarkan, terlihat 7890"); the stars are not read out.
- On a form, a masked field that holds a value is read-only; an empty one stays an input. The form never sends a
  masked form back (`writableBody`).
- Lists show the masked text in its cell; Urutkan does not offer a masked column; the history panel shows the masked
  old and new values.

## Decisions made while writing this contract

- **A fixed `****`, not one star per character.** The issue's example `****1234` reads as "the last four"; a star per
  character would tell a salary's digits or a name's length.
- **`mask: {first, last}` instead of a pattern string.** A pattern such as `****####` would have to handle values of
  every length and a literal `*`; two counts cover phone, NIK, account and card numbers and are easy to validate.
- **Masked is also "concealed" for filters, search, sort, groups and totals.** Otherwise a filter `salary > 5000000` or
  a sort would read the value back one bit at a time; the masked text is the only thing the role learns.
- **Writes: create yes, change no.** Making the field read-only would stop a cashier from entering a new customer's
  phone; letting them change a stored value would let them replace a number they cannot see. A string holding `****`
  is never a value, so a form or a copy that sends a masked form back cannot overwrite anything.
- **Portal: treated as hidden.** A portal customer holds no role; showing a masked form to an outsider has no use, and
  0073 already treats every role-limited field as never shown.
- **Edge devices: masked for any staff role.** As with `hidden_for` (0058), the device is shared.
- **Print format helpers print the masked text.** `rupiah("****")` would otherwise print nothing, which reads as zero.
- **The masked form is a string for every type.** A masked number as a number would have to invent a value.

## Limits

- Notices, messages and e-mail texts that a flow or notice step composes from fields (0066, 0116) are metadata and are
  not masked, like computes and flows in 0027; an app should not put a masked field in them.
- A unique masked field still answers "already exists" on a create with the same value, and an import whose `match`
  is a masked field still finds the record with that value, as for a hidden field: an app should not make a masked
  field unique or an import key for the roles it masks.
- An edge device searches its copy of a model offline: a field masked for one of its staff roles cannot be searched
  there either.
- A related list in a print that matches on a masked document field matches nothing for a masked caller (the match
  reads the masked text).
- A calendar or map view on a masked date has nothing to place for that role.
- Known gaps of 0027 apply unchanged (a print's or attachment's record guard and an export grant's `if:` are evaluated
  on the redacted record; an import preview shows the uploaded file).

## Consequences

- Apps can show a role that a value exists without showing it, instead of choosing between all and nothing.
- `system/audit` keeps full values; it is owner-only.
- A computed or copied field that takes a masked value into a field the masked roles see whole leaks it: the change-set
  risk counts `mask_for` like `hidden_for` when it looks for such copies (high).

## Tests

- `kernel/internal/engine/mask_test.go`: `MaskValue` (defaults per type, `first`/`last`, characters, short values,
  masking twice); reads (Get, List, table rows, the IDR twin, hidden over masked, a second role that sees the value),
  oracles (sort, `q`, filters through fields and rows, aggregates, dashboard total and list widget), history; writes
  (a form saved back, a copied masked row, a plain value on a stored field, filling an empty field, create with a
  value and with a masked form, an import, `_if`).
- `kernel/internal/meta/validate_mask_test.go`: the valid fixture loads with no problem; the broken fixture raises every
  code (golden `kernel/testdata/broken-field-masking.expected.txt`, Python identical).
- `web/app/test/form.test.js`, `fields.test.js`, `bulkedit.test.js`: a masked form is not sent back, `maskedValue`, no
  list or bulk edit.
- `web/app/test_app.py::test_field_masking`: a sales rep's form, list and save, and no answer the browser receives holds
  the masked values.
