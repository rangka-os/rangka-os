# 0142 Dynamic links with a select model field

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (both validators, schema 0.5
description, kernel engine and store, export and print, web app form, list and grid, docs and the modelling skill)
· Affects: rangka-apps (may model an attachment, a note or a task for several document models with one
`dynamic_link`; nothing changes for apps that do not), rangka-ai (none: no MCP tool; Zafdoz reads `model_field` and
the select's options from `rangka_meta`) · Builds on: 0005 (permissions), 0010 (row scope), 0027 (hidden fields),
0106 (what links to a record), 0119 (list and bulk edit), 0124 (rename and merge, where `model_field` was added) ·
Issue: rangka-os/rangka-os#344 (epic #331)

## Context

What existed before this contract (from 0124, commit 81d0def5 and its follow-ups):

- `model_field` on a `dynamic_link` field, in `schema/0.5/model.json` and its kernel copy: the `select` or `data`
  field of the same model that holds the name of the model the link points at.
- Validator code `dynamic_model_field` in both validators: `model_field` on a field that is not a `dynamic_link`, or
  naming something that is not a `select` or `data` field of the model.
- `meta.Field.ModelField()`, `store.DynamicLinks`: a rename or a merge rewrites a dynamic link whose model field
  names the renamed record's model (0124 §4); a submit's `DRAFT-` rename does the same.
- The OpenAPI document describes a dynamic link with the field naming its model (0133).

What was missing, and is the issue: nothing checked that the select lists real models, and at run time a dynamic link
was still a text column. A save accepted any value, the form showed a plain text input, the list showed the code,
search and exports never resolved a title, and the target's Terkait never showed it. No shipped module could use it.

## Decision

### 1. The `.rk` shape and the validator

```yaml
name: lampiran
fields:
  - {name: jenis, type: select, options: [{value: sales_invoice, label: {id: Faktur penjualan}},
                                          {value: purchase_order, label: {id: Pesanan pembelian}}]}
  - {name: dokumen, type: dynamic_link, model_field: jenis, peek: [posting_date, grand_total, supplier]}
```

No new key: `model_field` naming a `select` is the form this contract gives meaning to. Validator rules, in both
validators (`validate_dynlink.go` `validateDynamicLink`, `rangka_validate.py` `check_dynamic_link`), run after the
0124 checks on every `dynamic_link` whose `model_field` is a select of the model:

| Code | When |
| --- | --- |
| `dynamic_model_option` | an option value of the select is not a model the app can see (`; did you mean …` as for `unknown_model`), or is a child model (its rows belong to their document) |
| `unknown_field` (existing code) | a `peek` entry is neither a system field nor a field of any listed model |
| `no_value_field` (existing code) | a `peek` entry is a heading or password field of a listed model (the first such, in option order) |

A `data` model field (any model name) raises nothing new and is never followed at run time; it stays what 0124 made
it: a value a rename or merge rewrites. A `dynamic_link` without `model_field` stays a text column.

The schema's `model_field` description says so; the schema itself is unchanged (a select already needs one option).

### 2. Run time: the target per row

The target of a row is the value of its select when that value is one of the select's options
(`meta.Model.DynamicTo`); the kernel follows it only into an installed document model.

- **Save** (`checkValues`, every create, update, bulk edit and restore): a value with no model picked is 422
  `dynamic_model_missing` ("Dokumen: pilih untuk dulu"); a picked model that is not installed (an optional module) is
  `dynamic_model_unknown`; a name that does not exist in the picked model is `link_not_found`, as for a link. The
  target is held for key share like a link's (0106 §6), so a concurrent delete waits. A value the select does not
  list is the select's own `bad_option`. Hook writes hold the target the same way (`holdLinks`). Child rows follow the
  same rules with their own select.
- **Titles and search**: a record's title through a `title_field` that is such a link, list search by the linked
  record's title (`?q=`), and export cells resolve the title in the row's model, only from a record the caller could
  read with `GET /r/{model}/{name}` (read grant and its `if:`, row scope); otherwise the stored code shows and a
  search never matches it.
- **Print**: the format's `links.<field>` holds the target record read as the caller, as for a link.
- **Terkait** (`GET /r/{model}/{name}/links`, 0106 §7): a dynamic link whose select lists the model is a group, counted
  only on rows whose select picks the model, with the filter `jenis == 'sales_invoice' && dokumen == 'SINV-0001'`.
  The group has no `on_delete`.
- **List and bulk edit** (0119): the select model field is not editable from a list or by a bulk edit (changing it
  alone always leaves a link that does not exist in the new model); the dynamic link was never list-editable.

### 3. Web app

- The form edits the field as a link picker into the row's model (search, "Buat … baru" when the person may create
  there, open the record) with the field's peek card; each target shows only the peek fields it has. With no model
  picked the input is disabled with "Pilih {untuk} dulu"; with a model the person's meta does not hold (no read
  grant), "Kamu tidak punya akses ke {model}".
- Changing the select empties the dynamic link (the old record is in another model). The same in child-table rows.
- Read-only views, the folded section summary and list cells show the target's title, an anchor to the record when
  the person may read the model, plain text otherwise (0074 §4).
- The pure helpers (`dynSelect`, `dynLink`, `dynStale` in `fields.js`) are what every place calls; `bulkedit.js`
  mirrors the kernel's list-edit rule.

## Decisions made here

- **Only a select model field is followed.** The issue names `model_field: <select field>`. A select is a closed list
  the validator can check against the app's models; a data field holds anything, so following it would let a person
  probe any model (system or not) by name. Keeping data model fields as 0124 left them also keeps 0124's tests and
  any site using them unchanged.
- **No read check on save**, as for a link: the select already limits the models to those the app author chose, and
  the existence answer is the one a link gives. Reads (titles, search, print, Terkait) apply the caller's grants per
  row.
- **Peek is valid when at least one target has the field**: an attachment for an invoice and a purchase order peeks at
  `customer` and `supplier`; each target shows its own. A typo still matches no target and is refused.
- **Child models are refused as options**: their rows are opened through their document and have no page of their own.
- **Deletes do not follow dynamic links** (0106's limit stands): a dynamic link from attachments to invoices would
  otherwise make every attached invoice undeletable by default (`restrict`), which no app asked for. The Terkait group
  says the link is there; the group carries no `on_delete`.
- **The select is not list-editable** rather than clearing the link on a list edit: a silent clear from a list cell
  loses data the person never saw.
- **Expressions do not walk a dynamic link** (`dokumen.grand_total`): the browser's formula engine and the kernel's would
  have to agree on the per-row model; not asked for, left out.

## Limits

- No `on_delete` on a `dynamic_link`; a delete leaves the name in place (as before).
- Company overlay fields (`x_*`) are not followed as dynamic links (the validator does not check `model_field` on an
  overlay, as in 0124).
- No quick filter on the list for a dynamic link (the target model differs per row).

## Consequences

- Apps can model one attachment, note or checklist model for several documents with a checked, followable link.
- A site whose select model field already holds a value the select lists now gets its links checked on the next save
  of each record; a link to a missing record must be corrected then. No shipped module used `dynamic_link`.

## Tests

- Validators: `testdata/dynamic-link` (valid: an attachment for an invoice or a purchase order, peeking fields of each)
  and `testdata/broken-dynamic-link` (a typo option, a child model option, a peek no target has, a password peek; a
  data model field raising nothing); golden `broken-dynamic-link.expected.txt`; both join `make compare-python`.
  `internal/meta/validate_dynlink_test.go`: the codes and counts, `DynamicTargets` for select, data and no model field.
- Kernel engine (`internal/engine/dynamic_link_test.go`, DB): attachments point at an invoice and at a purchase order;
  an invoice name under the PO model is `link_not_found`; a value with no model is `dynamic_model_missing`; an unlisted
  model is `bad_option`; changing the select alone is refused and changing both is saved; the select is not list or
  bulk editable. Titles per row as owner, sales_rep (no read on purchase orders: no title) and manager; list search by
  the target's title only for those who may read it; Terkait groups and their filters for both targets; a delete of
  the invoice is not blocked and leaves the name.
- 0124's rename tests (dynamic links with a data model field) pass unchanged.
- Web (`test/fields.test.js`, `test/bulkedit.test.js`): `dynSelect`, `dynLink` (picked, none, unknown, unlisted,
  child, data model field), `dynStale`; the select is left out of list and bulk edit.
