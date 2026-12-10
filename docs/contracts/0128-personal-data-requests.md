# 0128 Personal data requests (UU PDP): access, correction and erasure

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
store and engine, REST, backups, web app, skills) · Affects: rangka-apps (should mark the fields that hold a person's
own data `personal: true`, starting with customers, suppliers and employees; nothing breaks without it, but a model
with no personal field cannot be the subject of a request) · Builds on: 0010 (orgs, row-level security), 0011
(attachments), 0066 (notices), 0101 (record history, §10a erasing a history), 0103 (comments), 0104 (Sampah), 0106
(relations, `LinkRefs`) · Issue: rangka-os/rangka-os#385 (epic #337)

Not legal advice. The articles cited below were read in the text of UU 27/2022 as published; what they require in a
particular case is a question for a lawyer, and the web app says so.

## Context

- UU 27/2022 on Personal Data Protection ("UU PDP") gives a person (the *subjek data pribadi*) rights over data about
  them, and gives the business that holds it (the *pengendali data pribadi*) duties with deadlines:
  - Pasal 6: to complete, update and correct their data. Pasal 30 ayat (1): the controller corrects it at the latest
    3 x 24 hours after receiving the request; ayat (2): and tells the person the result.
  - Pasal 7: to access and get a copy of their data. Pasal 32 ayat (1): access to the data processed together with
    the record of its processing (*rekam jejak pemrosesan*); ayat (2): at the latest 3 x 24 hours after receiving the
    request. Pasal 13 ayat (1): in a structure or format that is commonly used or machine readable.
  - Pasal 8: to end processing, and to have their data deleted or destroyed, "sesuai dengan ketentuan peraturan
    perundang-undangan". Pasal 43 ayat (1) huruf c: the controller deletes on the person's request; ayat (2): in line
    with the laws and regulations. The law sets no hour limit for a deletion. Pasal 45: the controller tells the person
    about the deletion.
  - Pasal 33: access is refused when it would endanger someone, disclose another person's data, or go against
    national defence and security. Pasal 15 ayat (1): some rights (Pasal 8 among them) do not apply for listed public
    interests.
  - Pasal 47: the controller is accountable and must be able to show what it did.
  - Pasal 46 ayat (1): a data breach is notified in writing within 3 x 24 hours to the people affected and to the
    authority. That is breach handling, not a request; this contract only keeps the hour count in one constant (§4).
- Bookkeeping and the documents behind it are kept for ten years under the general tax law (UU KUP, Pasal 28 ayat
  (11)), which is why 0101 keeps history for 3650 days by default. An invoice cannot be deleted because its buyer asks:
  the personal data on it is replaced, the amounts stay.
- Today nothing marks which fields are personal. 0101 §10a erases one record's history and lists what it leaves
  behind (backups, `rk_idempotency`, `rk_imports`, approval `args`), naming #385 for the rest. A delete moves a record
  to Sampah (0104) with its attachments; comments (0103) sit beside records.

## Decision

### 1. `.rk`: `personal: true` on a field

- Field key `personal` (boolean, default false): the field holds data about a person (a name, phone, e-mail, address,
  NIK or NPWP of a person, a KTP photo, a birth date). Both validators and `model.json` carry it; `/meta` passes it
  through with the field.
- It may be set on fields of these types only: `data`, `text`, `phone`, `npwp`, `email`, `url`, `date`, `datetime`,
  `daterange`, `select`, `multiselect`, `attach`, `image`, `signature`, `geo`, `json`, `richtext`, `markdown`,
  `barcode`, `password` (0111: an erasure clears its hash, and a copy never holds it). Anything else is error **`personal_type`**: numbers and money are the business's records, a link points at
  another record (which is a subject of its own), a table's rows are marked on the child model's fields, a heading
  has no value.
- A `required` personal field must be `data`, `text`, `email`, `markdown` or `richtext` (error
  **`personal_required`**): an erasure has to leave a value that the field accepts (§6.2).
- A personal field may not be a token of the model's naming pattern (or of a `config.numbering` override): the
  existing **`naming_field`** check says "field "x" is personal; a document name keeps it after an erasure". A name
  is how other records link the record, so it never changes.
- A company overlay may mark an app's field personal with `overrides.<field>.personal: true` (0126), with the same
  `personal_type` and `personal_required` checks; it can never unmark one (`personal: false` is a schema error and the
  merge keeps the app's `true`), as `sensitive` (0123) only turns on.
- **Subject models.** A document model (not a child) with a personal field of its own or in its child rows can be the
  subject of a request. **Linked records** of a subject are the records of every other installed document model that
  link it (`LinkRefs`, 0106: a link field, a multilink, or a link field of a child row), one level deep, whatever their
  docstatus: the invoices, orders and bookings the person is a party to. Records of the subject's own model that link it
  (a customer referred by another) are left out: they are other people. A multilink (0115) links through its join
  table, so a project whose members list holds the person is a linked record. In a tree model (0112) the children of a
  subject link it through the parent field of the same model and are therefore other records, not reached; the tree's
  paths do not change. A single model (0112 §5) is a subject too: its one record, named after the model.

### 2. Storage: `rk_data_requests`

One table, org rows under the same forced row-level security as the model tables, no foreign keys:

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | text | `pdr_<random>` |
| `org_id` | text | The organisation |
| `kind` | text | `access`, `correction` or `erasure` |
| `state` | text | `open`, `done` or `rejected` |
| `model`, `record` | text | The subject record: its model and name |
| `rid` | uuid | The subject's incarnation when the request was made: the live record's `_rid` (0101 §1a), or the uid of its newest Sampah entry when only Sampah holds it. A live record under that name with another uid later is another record (409 `subject_changed`) |
| `requester` | text | Who asked and how, as the owner wrote it ("Bu Sari lewat WhatsApp"), 1 to 200 characters |
| `notes` | text | Up to 2000 characters |
| `corrections` | jsonb | `correction` only: `{field: new value}` for personal fields of the subject model |
| `received_at` | timestamptz | When the business received the request (the clock of every deadline) |
| `due_at` | timestamptz | `received_at` + 72 hours (§4) |
| `due_basis` | text | `uu_pdp_32_2`, `uu_pdp_30_1` or `target` (§4) |
| `created_by`, `created_at` | | Who recorded it and when |
| `exported_at` | timestamptz | `access`: the last time the copy was downloaded |
| `closed_by`, `closed_at` | | Who completed or rejected it, when |
| `outcome` | jsonb | What completing did: counts per kind of data (§6.4), never values |
| `reason` | text | A rejection's reason, 1 to 1000 characters |
| `notified_at` | timestamptz | When the owner marked that the person was told the result (Pasal 30 ayat (2), Pasal 45) |
| `seq` | bigserial | Arrival order: the list's sort and cursor |

Indexes: `(org_id, seq desc)` for the list, `(org_id, state, due_at)` for the counts, `(org_id, model, record)`.

The register is kept for good (Pasal 47); there is no retention purge. After an erasure the register still names the
subject by model and name only: `requester` and `notes` are replaced by `Dihapus` in the erasure's transaction, so the
register holds no value of the person.

### 3. Who

Every route is the **owner's** (403 `permission_denied` for anyone else, the answer a member gets for any owner-only
route): a request reaches every record of a person, whatever row scope or field visibility would hide. A token minted
for the member API or the host's secrets is refused (403 `scope_limited`), as for comments. **Download** and
**complete** also need a browser session (403 `human_required` for an API or OIDC token, a paired device and a cashier
PIN session), like a purge from Sampah (0104 §6): a copy of someone's data and an erasure are done by a person.

No MCP tool: the assistant never handles customers' or employees' personal data (the `rangka-compliance-id` skill),
and MCP has no writes of this kind.

### 4. Deadlines

- `due_at` is always `received_at` + **72 hours** (3 x 24 hours, one constant in the kernel, shared with the breach
  count of Pasal 46 ayat (1) for any later use):
  - `access`: `due_basis` `uu_pdp_32_2` (Pasal 32 ayat (2));
  - `correction`: `uu_pdp_30_1` (Pasal 30 ayat (1));
  - `erasure`: `target`. The law gives no hour limit for a deletion (Pasal 43 ayat (2) defers to other laws); the
    kernel uses the same 72 hours as a working target and the app labels it "target", not "batas UU".
- `received_at` defaults to now; the owner may set an earlier time (a request that came in by WhatsApp last night),
  at most 365 days back and never more than 5 minutes ahead. It is fixed after creation.
- Every answer carries `overdue` (open and past `due_at`) and `due_in_hours` (whole hours left, negative when past).
  The list answers `counts: {open, due_soon, overdue}` (`due_soon`: open, not overdue, due within 24 hours), so the
  sidebar shows a badge without loading the list.

### 5. REST

All under `/api/v1`, JSON, request bodies at most 64 KiB (413 `too_long`).

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/data-requests` | `?state=open\|done\|rejected&limit=1..100(50)&before=<seq>` → `{data: [request], next, counts}`, newest first |
| POST | `/data-requests` | `{kind, model, record, requester, notes?, received_at?, corrections?}` → 201 request |
| GET | `/data-requests/{id}` | The request plus `scope` (§5.1) |
| GET | `/data-requests/{id}/export` | `access`: the copy as `application/zip` (§7); sets `exported_at` |
| POST | `/data-requests/{id}/complete` | Carries the request out (§6) → the request, `state: done`, `outcome` |
| POST | `/data-requests/{id}/reject` | `{reason}` → the request, `state: rejected` |
| POST | `/data-requests/{id}/notified` | Marks that the person was told → the request with `notified_at` |

- **Create** checks: `kind` known (422 `validation`, field `kind`); `model` is a subject model (422 `not_personal`:
  "Pelanggan tidak punya isian data pribadi. Tandai isiannya dengan personal: true dulu."); `record` exists live or in
  Sampah (404 `not_found`); `requester` 1 to 200 characters, `notes` up to 2000; `received_at` RFC 3339 within the
  window of §4. `corrections` is required for `correction` and refused for other kinds: 1 to 50 entries, each a
  personal field of the subject model itself (422, one issue per field: `unknown_field`, `not_personal`), values
  checked when applied. A subject only in Sampah cannot be corrected (409 `in_trash`): restore it first.
- **The request** answers `{id, kind, state, model, model_label, record, title, requester, notes, corrections,
  received_at, due_at, due_basis, overdue, due_in_hours, created_by, created_at, exported_at, closed_by, closed_at,
  outcome, reason, notified_at}`. `title` is the subject's title field now (its marker once erased; empty when the
  subject is not live).
- **Reject**: an open request only (409 `not_open`); `reason` 1 to 1000 characters. The app lists the grounds of
  Pasal 33 and Pasal 15 ayat (1) as suggestions; the reason is the owner's words.
- **Notified**: a closed request only (409 `still_open`); once (a second call answers the stored time).
- Errors on a closed request: complete, reject and export of a `done` or `rejected` request answer 409 `not_open`,
  except export of a `done` access request (the owner downloads the copy again). Export of a correction or an erasure
  is 409 `not_access`. A subject model the site no longer has answers 409 `model_gone` on complete and export.

#### 5.1 Scope

`GET /data-requests/{id}` adds what the request reaches now, computed at read time and bounded like §6.1:

```json
{"scope": {"subject": {"model": "customer", "name": "CUST-0003", "title": "Bu Sari", "live": true, "in_trash": 0},
           "linked": [{"model": "sales_invoice", "model_label": "Faktur penjualan", "field": "customer", "count": 12,
                       "names": ["INV-2026-00031", "…"], "personal_fields": ["buyer_name"]}],
           "personal_fields": [{"model": "customer", "field": "customer_name", "label": "Nama pelanggan"}],
           "records": 13, "too_large": false}}
```

`names` lists at most 50 per group. `too_large` is true past the bound of §6.1, and complete and export then answer
409 `request_too_large`.

### 6. Completing a request

One transaction per request, under the request's row lock (`for update`), so a second complete waits and then sees
`done` (409 `not_open`).

#### 6.1 What a request reaches

The subject record (live, with its child rows) and its Sampah entries by model and name; the linked records (§1) and
the Sampah entries of linking models whose stored record links the subject (the same link rules, read from the
entry's JSON). At most **5,000 records** in all (live and in Sampah): past that, 409 `request_too_large`, "Data orang
ini ada di lebih dari 5.000 record; hubungi kami". The subject's row is locked `for update` first, then each linked
row, in model then name order.

#### 6.2 Erasure

For the subject, each linked record and each of their child rows, every personal field is replaced:

- `data`, `text`, `markdown`, `richtext`: the marker `Dihapus-<8 hex>`, where the hex is the start of a SHA-256 over
  the request id, the model, the record name, the row name and the field: a value the field accepts, the same for a
  retry of the same request, and different per record, so a `unique` field stays unique;
- `email` when required: `dihapus-<8 hex>@dihapus.invalid` (`.invalid` is reserved by RFC 2606 and never delivers);
- everything else: empty (null). The files an `attach`, `image` or `signature` field pointed at lose their attachment
  rows in the same transaction, and their blobs go after the commit when nothing else points at them (0104 §3's
  reference count).

An empty personal field stays empty. In the record's other text fields (`data`, `text`, `markdown`, `richtext` without
`personal`: a note "antar ke rumah Bu Sari"), every occurrence of an erased value (step 5 defines them) becomes
`[dihapus]`. Everything else on the record stays: its name, links, dates, quantities, money, tax amounts, docstatus. A submitted
or cancelled document keeps its docstatus and stays valid: an erasure is a kernel write that changes only personal
columns (and `modified_at`), never a save, so no rule, computed field, flow, hook or webhook runs and nothing is
recomputed. Field checks (pattern, length) are not applied to the marker.

Then, in the same transaction:

1. **History (0101).** In every version of the subject's and the linked records' incarnations (live or in Sampah), a
   personal field's change becomes `{"changed": true}` (the form 0101 §4 uses for a field whose values are not kept);
   in a child row's `values` the personal fields are removed; a changed row's personal fields become `{"changed":
   true}`; an erased value left in any other string of a version (a note's old and new text) becomes `[dihapus]`. The
   rest of the history stays: who changed a price and when is the business's record, and it no longer says to whom.
   Each record that changed gets one version `anonymised`, its changed fields listed as changed only.
2. **Sampah (0104).** The subject's entries are purged (the whole record is the person's), with their attachments.
   The linked records' entries have their personal fields replaced as above, in `record` and its child rows, and
   their personal file fields' attachment rows dropped from `attachments`.
3. **Comments (0103).** The comments on the subject record are deleted outright (rows, not tombstones). On linked
   records, comments stay (they are the business's discussion of the document), with every occurrence of an erased
   value (below) replaced by `[dihapus]`.
4. **Attachments (0011).** The subject record's own attachments are removed. A linked record keeps attachments that
   are not in a personal field: a scanned invoice is a tax document; the owner removes one by hand when it is not.
5. **What else the kernel keeps.** The *erased values* are the distinct text values (4 characters or more, at most 500,
   longest first) that the personal fields held before anything was replaced, on the subject, the linked records and
   their Sampah entries; they are gathered first, so every record is cleaned of every value. Every occurrence of one is
   replaced by `[dihapus]` in the `title` and `text` of notices linking one of the records, in the `args` of approval
   requests on one of them, in the `preview`, `errors`, `records`, `plan`, `review` and `targets` of the org's import runs (0132: a review holds each record's values before and after; a previewed entry's plan then writes `[dihapus]`, and its update commit is stale), in the `value` and
   `errors` of bulk edit runs (0119) over one of the live records, and in the `data` of access entries (0123,
   `access.*`) about the reached models (a search or filter typed over their lists): the entries keep their kind,
   target, summary and counts; and in the messages of the error log (0131: a group's latest message, each
   occurrence's message and record), whose groups keep their fingerprint. Date-flow claims (`rk_flow_date_runs`, 0116) hold a record name and a day only and
   stay. A richtext field's words count as a value too (its text without tags), and in a richtext field a value is
   also matched as stored, HTML-escaped. Stored answers of
   writes sent with an `Idempotency-Key` whose target is one of the records are deleted (they are a replay cache).
6. **The register.** `requester` and `notes` become `Dihapus`; `state` `done`; `outcome` holds the counts.
7. **Audit.** `data_request.completed` with `{kind, model, record, uid, records, fields, versions, comments,
   attachments, trash, notices}`: counts and names, never values. Earlier audit entries stay: they hold record names
   and kinds of event, not field values (0103 already keeps comment bodies out of the audit), and they are how the
   business shows what happened (Pasal 47); only access entries' data is cleaned (step 5).

The realtime event `record` with op `anonymised` goes out for each changed live record, and the dashboards' caches of
the touched models are dropped, as after any write.

#### 6.3 Correction and access

- **Correction** applies `corrections` to the subject record as one update by the owner through the engine: every
  save check, computed field, rule, version and flow runs as for an edit in the app. A failure answers as a save does
  (422 with the issues, 409 for a submitted document, which cannot be edited: cancel and amend it), and the request
  stays open. Copies of the old value on linked documents are not changed: a document records what was true when it
  was made (the skill's "a submitted document is cancelled and amended").
- **Access** completes only after the copy was downloaded (409 `not_exported`: "Unduh salinannya dulu"); completing
  records that it was handed over.

#### 6.4 Outcome

`{records, fields, versions, comments, attachments, trash, notices, access_log, error_log, schedules, messages}` for an erasure (live records changed, field values
replaced or cleaned, versions rewritten, comments deleted or cleaned, attachment rows removed, Sampah entries purged or changed,
notices cleaned, access entries cleaned, error log rows cleaned, delivery schedules the erased member left (0121), queued SMS and WhatsApp messages whose input held the person's values,
scrubbed and cancelled when not yet sent (0136 §4)); `{fields}` for a correction; `{files, records}` for an access.

### 7. The copy (export)

`GET /data-requests/{id}/export` answers a ZIP (`data-pribadi-<model>-<name>-<yyyymmdd>.zip`, `Cache-Control:
no-store`), audited as `data_request.exported`, and for each sensitive model (0123) among its records and Sampah
entries as `access.export` (`what: data_request`, `format: zip`, `rows`, `data_request`, `subject`), written before
the file is sent:

| Path | Content |
| --- | --- |
| `permintaan.json` | The request (id, kind, received, due), the business, when the copy was made, what it holds, the files left out |
| `data/<model>/<name>.json` | Each record (subject and linked, live), as the API answers it to the owner: every field, child rows, system fields; never a password hash |
| `sampah/<model>/<name>.json` | The subject's and linked records' Sampah entries, as stored, without password fields |
| `riwayat/<model>/<name>.json` | The versions of each record's incarnation (who, when, how, what changed), at most the newest 2,000 per record: the record of processing of Pasal 32 ayat (1) |
| `komentar/<model>/<name>.json` | The comments on the subject record (not on linked records: they are about the business's documents and may name other people, Pasal 33 huruf b) |
| `audit.json` | The audit entries whose target is one of the records, newest first, at most 5,000 |
| `lampiran/<model>/<name>/<id>-<file>` | The subject record's attachments and the files of personal file fields on linked records |
| `ringkasan.html` | The same, readable: the person's data with field labels, then the linked records |
| `ringkasan.pdf` | `ringkasan.html` printed, when the server has Chromium (0028); left out otherwise |

JSON is the machine-readable format of Pasal 13 ayat (1). Files total at most **200 MiB**; files past that are listed
in `permintaan.json` `files_left_out` with their names and sizes, and the owner hands them over separately. A missing
blob is listed the same way. The ZIP is built in memory up to that bound, never written to disk.

### 8. Backups

`rk_data_requests` has an `org_id` column, so it is in org archives and whole-database archives like any org table,
and a restore loads it. An archive keeps what the database held when it was made: one made **before** an erasure still
holds the person's data until it expires, and restoring it brings that data back together with a register in which the
erasure has not happened. The kernel cannot rewrite archives; the web app says, on a completed erasure, that archives
made before it still hold the data, and after a restore of such an archive the owner carries the erasure out again
(the request can be recorded again from the same subject). Archives made after it hold the anonymised records only.

### 9. Web app: Permintaan data pribadi

- `#/permintaan-data` (sidebar entry **Permintaan data pribadi** under Lainnya, for the owner when some model has a
  personal field; the badge counts requests due within 24 hours or overdue): the requests, newest first, filtered by
  state, each with its kind, subject, requester and the deadline ("sisa 41 jam", "lewat 5 jam", "target" for an
  erasure).
- **Catat permintaan** opens a form: jenis (Minta salinan, Perbaiki data, Hapus data), jenis data (the subject
  models), the record (searched by name or title through the list route), who asked and how, when it came in
  (default now), notes, and for a correction the new value per personal field.
- `#/permintaan-data/<id>`: the deadline and its basis (Pasal 32 ayat (2), Pasal 30 ayat (1), or "target, UU PDP tidak
  menetapkan batas jam untuk penghapusan"), the scope (§5.1), and the actions:
  - access: **Unduh salinan (ZIP)**, then **Tandai sudah diserahkan**;
  - correction: the changes, **Terapkan perbaikan**;
  - erasure: what will be replaced, kept and removed, **Hapus data pribadi** behind a confirmation that names the
    record count and says it cannot be undone and that archives made earlier still hold the data;
  - **Tolak** with a reason (the grounds of Pasal 33 and Pasal 15 ayat (1) offered as suggestions);
  - on a closed request, **Tandai pemohon sudah diberi tahu** (Pasal 30 ayat (2), Pasal 45).
- A subject record's form menu has **Catat permintaan data pribadi** for the owner, which opens the form with the
  record filled in.
- Riwayat (0101 §9) reads an `anonymised` version as "menghapus data pribadi atas permintaan".

## Decisions made while writing this contract

1. **Anonymise in place, never delete records.** An erasure replaces personal values on the subject and on every
   linked record, and keeps the records. Deleting the subject would be refused while invoices link it (0106 restrict),
   and the invoices must stay for ten years (UU KUP Pasal 28 ayat (11)). One rule for both keeps links, numbers and
   reports intact. The owner can delete the anonymised subject afterwards like any record.
2. **A linked record's personal fields are all the subject's.** The kernel cannot tell whose name sits in a second
   personal field of an invoice. A model that holds two people's data should keep the other person behind a link of
   their own; the skill says so.
3. **One level of links.** The invoices of a customer, not the payments of those invoices: a payment holds money, not
   the person, and its personal fields (if any) would be another person's.
4. **Text fields get a marker, other fields become empty.** "Dihapus-1a2b3c4d" on a printed invoice says why the
   buyer's name is gone; an empty phone says nothing wrong. The hash keeps unique fields unique.
5. **The deadline is fixed at 72 hours for every kind**, with its basis named. The law sets one for access and
   correction; for erasure the same number serves as a target, labelled as such, rather than inventing a statutory one.
6. **Owner only, and in person for the copy and the erasure.** A request reaches across row scope and hidden fields.
7. **No MCP tool and no assistant involvement**, per the skill's rule on personal data in chat.
8. **History is rewritten, not erased.** 0101 §10a's erase-by-uid stays for whole records; for a request, the who/when
   of a price change is kept and only the person's values go.
9. **Comments on the subject go, comments on documents are cleaned.** The subject's comments are about the person;
   a document's are about the business, cleaned of the erased values.
10. **Residual copies are cleaned by value, bounded to the records' own notices and approvals, and to import runs.**
    Values under 4 characters are skipped so that a short value ("Ani") does not rewrite unrelated text.
11. **The register keeps model and name, drops the requester's words** after an erasure, so it can still show the
    request was handled (Pasal 47) without holding the person's data.
12. **Backups are documented, not rewritten** (§8).

## Limits

- 5,000 records per request; 200 MiB of files per copy; 2,000 versions per record and 5,000 audit entries in a copy;
  500 erased values per erasure; 50 corrections per request; bodies 64 KiB.
- What an erasure does not reach: archives made before it (§8); copies in people's mail (notices sent by e-mail),
  in WhatsApp, on paper; a paired device's or browser's offline copy until it syncs; the server's logs; values typed
  into records that are not linked (a note on another customer naming this one); bulk edit runs over records the
  erasure does not reach (pruned 90 days after they end); files that are not in a personal field of a linked record.

## As built (10 Dec 2026)

- The rid rule of §2 (a live record or its Sampah entry) and the 409 `subject_changed` check were settled while building:
  without them a name typed again after a delete could make a request reach another person's record.
- The free-text cleaning of the reached records' non-personal text fields and of every string in their versions was
  added once the server test showed an invoice note still naming the person.
- Records of the subject's own model are not linked records (§1).
- The deadline badge counts open requests due within 24 hours or overdue; there is no notice or mail when a deadline
  nears: the register and its badge are the tracking.

### Integrated with waves 1-5 (10 Dec 2026)

- **Rename and merge (0124).** An open request follows its subject: a rename (or the name a submit gives a draft)
  points it at the new name, its uid unchanged; a merge points it at the target and the target's uid, so the request
  reaches the record that now holds the person's data. Done and rejected requests keep the name they were handled
  under: the register records what was.
- **Locale (0125).** The page's words go through the web app's catalogue (`T()`, English in `web/app/i18n/en.js`);
  the kernel's refusals stay in the business's language, as every API message.

## Consequences

- rangka-apps marks personal fields; until then no model is a subject and the page stays hidden.
- An erased invoice prints with "Dihapus-…" as the buyer. E-Faktur already submitted to the tax office is not affected.
- Owners get a register that shows each request, its deadline, what was done and when the person was told.

## Tests

- Validators: `personal_type`, `personal_required` and the personal `naming_field` in `broken-apps`/`broken-site`
  goldens, byte-identical (`make compare-python`).
- Server (DB): create checks and limits, owner only, `human_required`, scope, deadlines and counts; erasure of a
  customer with a submitted invoice (the invoice keeps its total and docstatus, its personal fields carry the marker,
  the customer's phone is empty), history scrubbed and an `anonymised` version written, the subject's comments
  deleted and a linked record's comment cleaned, the subject's attachment and Sampah entry gone, a notice and an import
  run cleaned, an idempotency answer dropped, the register's requester replaced, the audit entry; correction through
  the engine and its refusal on a submitted document; access needs the download first; the ZIP's files (subject and
  linked records, history, comments, audit, attachment, summary); reject and notified states.
- Backup: `rk_data_requests` round-trips in an org archive.
- Web: node tests of the pure helpers (deadline text, kind labels, error words, payload building); Playwright opens
  the page, records an erasure request for a customer and completes it.
