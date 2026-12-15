# Relations

Models connect to each other, inside one module and across modules.

| Relation | How you write it | Example |
| --- | --- | --- |
| Many to one | `type: link, to: customer` | Invoice → customer, deal → customer |
| Many to many | `type: multilink, to: item_tag` | A product's tags, the outlets a staff member serves |
| One to many, owned by the parent | `type: table, of: sales_invoice_item` (the child has `is_child: true`) | Invoice → its line items |
| To one of several models | `type: dynamic_link, model_field: ref_model` | An attachment for an invoice or a purchase order: `model_field` names the `select` whose options are the target models (see below) |
| Read through a relation | CEL `customer.payment_days` | Due date from the customer's payment terms |
| Peek at the related record | `peek: [outstanding, payment_days]` on the link field | Customer card on the invoice form |

```yaml
fields:
  - name: customer
    type: link
    to: customer
    required: true
    peek: [outstanding, payment_days]
  - name: due_date
    type: date
    default: posting_date + duration(customer.payment_days)
  - {name: items, type: table, of: sales_invoice_item}
```

## To one of several models

A `dynamic_link` points at a record of one of several models. Its `model_field` names a `select` of the same model
whose option values are the models it may point at (contract 0142):

```yaml
name: attachment
fields:
  - name: for_model
    type: select
    options: [{value: sales_invoice, label: {id: Faktur penjualan}}, {value: purchase_order, label: {id: Pesanan pembelian}}]
  - {name: document, type: dynamic_link, model_field: for_model, peek: [posting_date, grand_total]}
```

- The validator checks that every option is a model the app can see and not a child model, and that each `peek`
  field belongs to at least one of them (each target shows the ones it has).
- Per row, the link behaves as a `link` into the model the row picks: the save checks the record exists there
  (`link_not_found`), a value without a picked model is `dynamic_model_missing`, and the form's picker, peek card,
  titles, list search, exports and printouts follow it, only into records the person may read.
- Changing the model in the form empties the link; the select is not edited from a list or a bulk edit.
- The target's **Terkait** shows the records that point at it. A delete does not follow dynamic links: the link
  keeps the old name.
- A `data` field as `model_field` (any model name) is only followed by a rename or a merge (contract 0124).

## Across modules

Relations follow module dependencies:

- A module may link to its own models and to models of modules it `requires` (`pipeline` → `contacts`).
- Models from an `optional` module need a guard: `if: app_installed('invoicing')`.
- Never the other way: `contacts` does not link to `pipeline`, so the shared modules install on their own.
- An app's menu and dashboards see the models of the modules it lists.
- Company overlays may add link fields, and overlay fields are readable through links
  (`customer.x_customer_group`).

The validator checks all of this, with suggestions for typos.

## What links to a record, and deleting it

Every record knows what links to it. The form's **Terkait** panel counts, per model and field, the records that point
at it (only those the person can see), and each count opens that list filtered to them
(`GET /api/v1/r/{model}/{name}/links`).

A link field's `on_delete` says what deleting the record it points at does here (contract 0106; a multilink takes
`restrict` or `set_null`, see below):

| `on_delete` | Deleting the linked record | Fits |
| --- | --- | --- |
| `restrict` (default) | is refused while such a record exists, and the refusal lists them | invoices of a customer, sales of an item |
| `cascade` | deletes this record too, into Sampah; restoring the linked record brings it back | a customer's addresses, a contact's phone numbers |
| `set_null` | empties this field, with a version in its history | a lead's sales rep, a task's assignee |

`cascade` is never allowed on a submittable model, a child model or an `append_only` ledger, and `set_null` never on
a required field. A refused delete names counts, never records the person cannot see. Cancelled documents never block.

## Many to many

A `multilink` field holds several records of one model (contract 0115): the tags of a product, the outlets a staff
member serves.

```yaml
fields:
  - {name: tags, type: multilink, to: item_tag, label: {id: Label}, in_list: true, on_delete: set_null}
```

- The value is a list of record names, `["kopi", "promo"]`, kept in the order it was given, without repeats, at most
  100. Every name must exist when the record is saved (`link_not_found`).
- The kernel keeps the values in a join table it makes and migrates, `r_<model>__<field>`, with row-level security
  like every table. Removing the field soft-deletes the table, as a removed column is.
- Filter with `has` and `has_any`, in a list filter (`GET /api/v1/r/item?filter=tags.has('kopi')`), a saved view, a
  rule or a flow: `tags.has('kopi')`, `tags.has_any(['kopi', 'promo'])`, `size(tags) == 0`.
- An import cell is a comma-separated list of names (`kopi, promo`), each found as a link's cell is (with `match:`
  too); an export writes the names the same way.
- The list shows the records as tags; with `in_list` or `in_filter` the field is also a quick filter.
- `on_delete`: `restrict` (default) refuses deleting a record some list holds; `set_null` takes it out of each list.
  `cascade` is refused: a tag never deletes the records it is on.
- Not on a child model (a table row holds no multilink), not to a child model, never `unique`. When the relation
  carries its own data (quantity, role), use a child model with a `link` instead.

## Planned

These are designed but not built yet (see [roadmap](/roadmap)):

- **Trees**: a link to the same model, with cycle checks, for categories and chart of accounts.
- **Relations through events**: "invoice paid → update the deal" as a flow instead of a direct link.

## Renaming and merging a record

A model with `allow_rename: true` lets people with the `rename` permission give a record a new name, or merge a
duplicate into the record it duplicates (contract 0124). Every model is numbered, so a model opts in explicitly:

```yaml
name: customer
allow_rename: true
permissions:
  - {role: admin, read: true, write: true, delete: true, rename: true}
```

- **Rename** (`POST /api/v1/r/customer/CUST-0012/rename` `{"name": "PT-SINAR"}`, or **Ganti nama** in the form's ⋯
  menu): the record keeps its uid, history and timeline; link fields of every model, child rows, multilinks, dynamic
  links with a `model_field`, comments, assignments, attachments, approval requests, notices, portal links and the
  links stored in Sampah all follow in one transaction. The history shows "mengganti nama dari A menjadi B" and the
  audit `record.renamed` with both names.
- **Merge** (`{"name": "CUST-0003", "merge": true}`, or Gabungkan in the dialog): everything that pointed at the
  duplicate now points at the survivor, and the duplicate goes to Sampah. It needs `rename` on both records and
  `delete` on the duplicate. When a submitted or cancelled document links the duplicate, a merge by anyone but the
  owner waits for the owner's approval in Persetujuan. Documents themselves (submittable models) are never merged. In
  a tree the duplicate's children move under the survivor.
- Number series are not touched, and a dynamic link without `model_field` is never rewritten.

