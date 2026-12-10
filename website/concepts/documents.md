# Documents and lifecycle

A model with `is_submittable: true` is a **document**: an invoice, an order, a stock entry. Documents follow one
lifecycle, enforced by the kernel.

| State | `docstatus` | What can happen |
| --- | --- | --- |
| Draft | 0 | Edit freely; named `DRAFT-xxxxx`; rules run on save |
| Submitted | 1 | Gets its final number (`INV-2026-00047`); **immutable** — edits return 409; hooks post stock and ledger moves |
| Cancelled | 2 | Moves are reversed; the record stays for audit |
| Amended | new draft | `amend` copies a cancelled document into a new draft with `amended_from`, numbered `-1`, `-2` |

```bash
POST /api/v1/r/sales_invoice                       # create a draft
POST /api/v1/r/sales_invoice/DRAFT-ML5G8/submit    # rules with level warn need {"force": true}
POST /api/v1/r/sales_invoice/INV-2026-00047/cancel
POST /api/v1/r/sales_invoice/INV-2026-00047/amend
```

Derived statuses for invoices: draft, submitted, partly paid, paid, overdue, cancelled.

## Approvals

A model can ask for a person's approval before a document is submitted, cancelled or runs an action:

```yaml
approvals:
  - name: manager_over_10m
    on: submit                     # submit | cancel | <action name>
    when: grand_total > 10000000   # optional; absent means always
    approvers: [sales_manager]     # roles; the owner may always approve
    label: {id: Persetujuan manajer}
```

When a policy matches, the verb does not run: the kernel answers 202 and creates a pending request bound to the
record as it is now. Editing the record voids the request. When the last request is approved, the verb runs as the
person who asked. Approving needs a person; API and AI tokens cannot. A company can add its own thresholds in an
overlay, and a flow can wait for a decision with an `approve` step. The web app lists open requests under
**Persetujuan**. Full rules: [contract 0007](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0007-document-approvals.md).

**What never depends on an AI:** totals, tax, stock and ledger postings are computed by the kernel from rules and
hooks. An AI may propose a change to the rules through a change set; it never computes money.

## Change history

Every write to a record leaves a version: who, when, through what (the app, an API token, an import, a paired device,
a flow) and the old and new value of each field it changed, child rows included. Open a saved record and choose the
**Riwayat** tab, or read `GET /api/v1/r/{model}/{name}/versions` ([REST](/reference/rest-api#record-history)). Fields a
person may not see are left out of their view, decided by their permissions now.

```yaml
name: stock_balance
track_changes: false              # no history for this model (high volume, its moves are the history)
fields:
  - {name: pin, type: data, track_changes: false}   # history says "changed", never the value
```

Computed fields are not recorded (their inputs are), and `append_only` ledgers keep none (each row is written once).
Versions are kept `history.retention_days` (config.rk, default 3650) and go into backups. Full rules:
[contract 0101](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0101-record-history.md).

## Sampah: restoring a deleted record

Deleting a record (**Hapus** in the form's menu) moves it to **Sampah**, with its child rows and attachments, unless
its model sets `trash: false`. Whoever may delete a record can restore it from the **Sampah** page or with
`POST /api/v1/trash/{model}/{uid}/restore` ([REST](/reference/rest-api#sampah-restore-bin)): it comes back under its
own name, with its history, after the checks a save runs. A restore is refused when another record has taken the name
or a record it links to is gone. People see only the deleted records they could have read, without the fields hidden
from them. Entries are purged after `trash.retention_days` (config.rk, default 30); the owner can purge one sooner.
Submitted documents cannot be deleted (cancel first), and `append_only` ledgers have no bin. Full rules:
[contract 0104](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0104-restore-bin.md).

## Personal data requests (UU PDP)

Fields that hold a person's own data (a name, phone, e-mail, address, NIK, a KTP photo) are marked `personal: true` in
the model. The owner records a person's request on the **Permintaan data pribadi** page, or from the record's menu:

- **Minta salinan**: a ZIP of the person's record, the records that link it, their history, comments, audit entries
  and files, as JSON and a readable summary. UU 27/2022 Pasal 32 ayat (2) gives 3 × 24 hours.
- **Perbaiki data**: the new values are saved to the person's record as an ordinary edit (3 × 24 hours, Pasal 30
  ayat (1)). A submitted document is cancelled and amended instead.
- **Hapus data**: the personal fields are replaced in place, on the person's record and on every record that links it,
  and in their history and Sampah entries. Invoices keep their numbers, dates and amounts, because bookkeeping is kept
  for ten years; the buyer's name reads `Dihapus-…`. Archives made earlier still hold the data until they expire.

Each request shows its deadline, what it reaches and what was done, and stays in the register. Full rules:
[contract 0128](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0128-personal-data-requests.md) and
the [REST routes](/reference/rest-api#personal-data-requests-uu-pdp).
