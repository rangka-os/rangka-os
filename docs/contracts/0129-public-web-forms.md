# 0129 Public web forms: forms a business makes, attachments, consent and notices

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema, both validators, change sets,
kernel routes, store, notices, `web/portal`, web app) · Affects: rangka-apps (an `intake` page may now declare
`attachments`, `consent` and `notify`), rangka-ai (Zafdoz may propose a site form as a change set like any site file)
· Builds on: 0109 (open portal pages: §1 open links, §2 visitors, §4 `intake`, §5 abuse limits), 0073 (portal pages),
0011 (attachments), 0015 (Ubah mode), 0057 §1 (storage limits), 0066 (notices), 0128 (`personal: true`) · Issue:
rangka-os#387 (part of #338)

## Context

- 0109 built the `intake` page: a public form whose answers become one draft record, with a honeypot, a signed form
  token, a bucket per address and a cap per day. Three things kept it from replacing the WhatsApp message that gets
  retyped:
  - **Only a module could make one.** A form is a `portal/<name>.rk` file in a module or app. A business that wants a
    complaint form, a registration form or a service request form next to the module's contact form had to wait for a
    module release. Every other piece a business tailors (models, flows, dashboards, mappings, reports) goes through
    a change set; portal pages did not.
  - **No attachments** (0109 §4 "Not in this contract"). A complaint without a photo of the broken item, a job
    application without a CV or a service request without a picture of the meter is half a message.
  - **Nobody hears about it.** 0109 left the notice to a flow of the module. A business that makes its own form has
    no module to ship that flow.
- 0128 marks personal fields (`personal: true`). A public form is where most personal data of non-members enters the
  system, and UU PDP wants the person to know what is collected and agree to it. A form had no way to say so.

## Decision

The kernel keeps 0109's rules (the page declares slots, the kernel renders it and writes only what is declared, a
visitor is never a member). This contract adds a site path for forms, three slots on `intake`, one route, and the
app screen that writes the file.

### 1. Forms a business makes: `portal/<name>.rk` in the site

- The site directory may hold `portal/<name>.rk` (layer 4, beside `mappings/` and `reports/`). Name: `[a-z0-9_]+`,
  the file's stem, as for module pages.
- **A site page is an `intake` page.** Any other type is error **`portal_site_type`** ("a site portal page must be
  an intake page; catalogues and order pages come with a module"). A catalogue or an order page needs menu, lines and
  status models a module designs; a form needs one model and its fields.
- **A site page replaces a unit page of the same name**, like a site report (0120 §9): the business can add a field
  to the module's contact form without a fork. The open links keep pointing at the page name, so a printed QR keeps
  working. Replacing a unit page that is not an `intake` page is the same `portal_site_type`. Two units shipping one
  name stays `duplicate_portal`; the site never counts as a second unit.
- A site page is checked exactly like a unit page (0109 "Validation") plus §2-§4 below.
- **Change sets.** `changeset.json`'s path pattern gains `portal/[a-z0-9_]+.rk` (site only: unit portal files ship
  with their package). Risk:
  - **low** for a new page whose `share` is empty or only `owner`: nothing is public until an owner switches the
    address on in Halaman publik (0109 §1), and the page can only write the fields it lists, under the model's rules;
  - **medium** for a new page with other `share` roles (they could open it to the public without the owner) and for
    any edit of an existing page (an open address may already be printed);
  - **high** for a delete, as every delete in a change set.

### 2. Attachments on `intake`

```yaml
attachments:                       # optional
  label: {id: Foto atau dokumen}   # optional, default "Lampiran"
  max_files: 3                     # 1 to 5, default 3
  max_mb: 5                        # per file, 1 to 10, default 5 (never above the kernel's upload cap)
  accept: [image, pdf]             # image = JPEG, PNG, WebP; pdf = PDF; default both
  required: false                  # default false
```

- The files become **attachments of the created record** (rk_attachments, 0011), with `created_by` the open link's
  actor. They are not field values: staff see them in the record's Lampiran, an erasure (0128 §6) treats them as the
  subject record's attachments, a copy (0128 §7) includes them.
- **Two steps, so a submit stays a small JSON body with its idempotency key** (0109 §5):
  1. `POST {base}/upload` (multipart: `file`, the form token `form`, the honeypot `website`) stores one file and
     answers `201 {upload, filename, size, content_type}`. `upload` is `pu_` + 32 random hex characters.
  2. `POST {base}/submit` gains `uploads: [upload, …]`. After the record is created the kernel moves those uploads to
     it in one transaction.
- **Pending uploads** live in `rk_portal_uploads` (`id`, `org_id`, `link_id`, `sha256`, `filename`, `content_type`,
  `size`, `created_at`, `expires_at`; row-level security like `rk_attachments`). They expire after **1 hour**; the
  minute chores delete expired rows and drop each blob no other row of the org holds (`CountBlobRefs` counts pending
  uploads too, and so does the plan's `files_mb` usage). The table is in no backup archive (like rk_oauth_states):
  an archive restored an hour later would only hold expired rows.
- **Upload refusals**, in this order:

  | Check | Answer |
  | --- | --- |
  | page has no `attachments`, or files are off on this installation | `404` (as any unknown portal path) |
  | bucket per address `pou:<addr>`: 10, then one every 6 s | `429 rate_limited`, `Retry-After` |
  | body over `max_mb` MB + 64 KB, or a file over `max_mb` | `413 portal_file_too_large` ("Ukuran file paling besar 5 MB.") |
  | no `file` part | `400 portal_upload` |
  | honeypot filled | `201` with a made-up `upload` id; nothing stored |
  | form token stale or too fresh (0109 §5) | `400 portal_form_stale` |
  | uploads of the link today ≥ `daily_max` × `max_files` | `429 portal_daily_max` |
  | the plan's file or database storage is full (0057 §1) | `507 portal_files_full` ("Lampiran belum bisa diterima. Kirim tanpa lampiran atau hubungi kami.") |
  | sniffed type (never the name or the declared type) not in `accept` | `415 portal_file_type` ("Hanya foto (JPG, PNG, WebP) atau PDF.") |

- **Submit refusals** (beside 0109's): `uploads` not a list of strings, more than `max_files`, a repeated id, or an id
  that is not a pending, unexpired upload of this link: `400 portal_upload` with `key: "attachments"` ("Lampiran
  sudah kedaluwarsa. Unggah lagi."). `required: true` and no upload: `400 portal_required`, `key: "attachments"`.
  An upload is claimed by one record only; a second submit naming it (another tab) is refused the same way.
- `GET {base}/data` answers `attachments: {label, max_files, max_mb, accept: [mime types], required}` when the page
  declares the slot and files are on, else no key. With files off the slot is ignored, `required` included: the form
  still works without it.
- The filename is cleaned as for members (`files.SafeFilename`); the audit entry `portal.open.create` gains
  `files: <count>`. Uploads write no audit entry of their own (an upload nobody submits leaves within the hour).

### 3. Personal data: marked fields and consent

- `GET {base}/data` marks every field the page writes that is `personal: true` (0128 §1): `fields[i].personal` and
  `visitor.<key>.personal` are `true`. The page shows "Data pribadi" beside those labels.
- **Consent slot:**

  ```yaml
  consent: {id: "Saya setuju data saya dipakai Toko Sari untuk menghubungi saya soal pesan ini."}   # at most 400 characters
  ```

  - The page shows the text with a checkbox the visitor must tick; the submit carries `consent: true`, else
    `400 portal_consent` ("Centang persetujuan dulu ya.").
  - The audit entry `portal.open.create` gains `consent: <first 16 hex of sha256 of the text shown>`, so the business
    can tell which wording a person agreed to after it changes. Nothing about consent is written to the record (the
    module decides whether it wants a field for it).
- **Warning `portal_personal_consent`**: an `intake` page that writes a personal field (a `visitor` key or a `fields`
  entry) and declares no `consent`. A warning, not an error: existing pages keep loading, and a business may collect
  consent another way (a signed paper form at the counter).

### 4. Notices: `notify`

```yaml
notify: [owner, sales_manager]   # optional, 1 to 10 roles
```

- After a record is created (not for a honeypot hit, not for an idempotent replay), the kernel raises the notice
  kind **`kernel.portal.submitted`** (severity `info`, mailed by default, 0066 §4.2) to members of those roles who may
  read the record (0066 §6). Title "Formulir masuk: <page label>", text "<record name> dari halaman publik", link the
  record. No visitor data in the notice: a name or phone is personal data and stays under the record's row-level
  security.
- `owner` is allowed (the owner, as in `share`). An unknown role is the existing `portal_unknown_role`.
- A flow on create (0109 §4) still works for anything richer (WhatsApp, a round-robin assignment).

### 5. Who the visitor is

Forms stay open to anyone: no account, no sign-in. A member signed in to the app who opens the form is a visitor like
anyone else (the page posts with `credentials: omit`). Customers who sign in with a one-time code are rangka-os#264's
customer accounts; when they come, a page adds `verify` to `visitor` (0109 §2) and the shapes here do not change.

### 6. Web app: Halaman publik › Buat formulir

- Halaman publik (0109 §7) gains **Buat formulir** for a member who may propose change sets, and **Ubah formulir** on
  a site form's row. The builder asks, top to bottom on a phone:
  - Judul formulir (the label; the file name is its slug, `_2`, `_3` on a clash with any page);
  - Data masuk ke (a model: not a child table, not a single record, with at least one field a form may write);
  - Isian (the model's fields a form may write, 0109 §4 types, each with "Wajib"); fields marked personal show
    "Data pribadi";
  - Pengunjung (Nama, Nomor telepon, Email: each a field of a fitting type or "Tidak ditanya", and "Wajib");
  - Pengantar, Pesan terima kasih (default "Terima kasih, pesan kamu sudah kami terima.");
  - Lampiran (off, or up to N files of photos and PDF);
  - Persetujuan data pribadi (on by default when a personal field is chosen, with a default text naming the business);
  - Beri tahu (roles of the business; default the owner);
  - Batas kiriman per hari (default 200).
- "Simpan" proposes one change set (`portal/<name>.rk`, created or patched). A low-risk change applies at once for
  a member who may approve (0015 §3); otherwise the toast says it waits for approval and links Persetujuan › Sistem.
- After it applies, the row appears with its switch off, as any open page (0109 §7: the owner switches it on).
- `GET /api/v1/portal` items carry `site: true` for a site form, so the app offers Ubah formulir on those rows only.
- Halaman publik is in the menu for a member who may share an open page (0109 §7) or may propose change sets.

## Validation

Both validators report the same codes (output byte-identical, `make compare-python`). New ones:

| Code | Level | When |
| --- | --- | --- |
| `portal_site_type` | error | a site `portal/<name>.rk` is not `type: intake`, or replaces a unit page that is not one |
| `portal_personal_consent` | warning | an intake page writes a personal field and declares no `consent` |
| `portal_slot_unused` (existing) | error | `attachments`, `consent` or `notify` on a page that is not `intake` |
| `portal_unknown_role` (existing) | error | a `notify` role is not a role of any module or app (or `owner`) |
| `schema` (existing) | error | `max_files` outside 1 to 5, `max_mb` outside 1 to 10, `accept` not a non-empty unique list of `image`/`pdf`, `consent` over 400 characters, `notify` empty or over 10 |

## Decisions made while writing this contract

1. **Site forms are `intake` only.** A catalogue needs menu, line and status models with the order page's rules; a
   business that wants a shop installs the module. Keeps the site surface to "one model, its fields".
2. **A site form may replace a module's form of the same name**, as reports do, so the business tailors the module's
   form instead of keeping two. The open link follows the name.
3. **Risk low for a new owner-shared form, medium otherwise (high for a delete).** Creating the file publishes nothing; switching the
   address on is a separate owner action. Other share roles, or an edit of a form that may already be open, deserve a
   second pair of eyes.
4. **Attachments are record attachments, not `attach`/`image` field values.** No new field semantics, no
   `checkAttachFields` exception for visitors, and 0128's erasure and copy already cover record attachments. The
   intake field types stay as 0109 §4 (attach and image fields are still refused in `fields`).
5. **Upload first, submit JSON after.** A multipart submit would make the idempotency hash change with every
   boundary and make a large body the unit of retry; a phone on a weak network retries one photo, not the form.
6. **Pending uploads expire after an hour** and are swept by the minute chores; they are not backed up.
7. **Sniffed types only, three image types and PDF.** HEIC, Office files and archives are refused: a browser can
   always send a JPEG, and a public endpoint should not take files staff must open in other programs.
8. **Upload caps:** per address 10 then one per 6 s (a visitor adding three photos never waits); per link per day
   `daily_max × max_files` (no more files than forms could carry); per file at most 10 MB.
9. **Consent is a page slot with a checkbox and an audit hash, not a record field.** The kernel cannot know where a
   module wants it; the audit is the kernel's proof, and the hash keeps the wording without storing it per entry.
10. **`portal_personal_consent` is a warning**, so 0109 pages keep loading and paper consent stays possible.
11. **`notify` raises a kernel notice kind**, not a hidden flow: one kind (`kernel.portal.submitted`) that people can
    turn off in Pengaturan › Notifikasi like any other, and no flow file the business has to keep in step.
12. **No signed-in visitors in this contract**: customer accounts are #264's (§5).

## Limits

- 5 files per form, 10 MB per file, 1 hour to submit after uploading; uploads per link per day `daily_max ×
  max_files`; consent text 400 characters; 10 notify roles.
- Files count toward the plan's `files_mb` like any attachment (0057 §1).

## As built (10 Dec 2026)

- The record and its files are two transactions: the create (with its Idempotency-Key) commits first, then the
  uploads are claimed and become attachments. A crash between them leaves the record without its files, and the
  uploads are swept within the hour; the audit entry's `files` says how many were attached.
- The notice and the record's timeline entry run without the create's Idempotency-Key: the key belongs to the create,
  and a second write under it was refused as "taken over" (found by the phone-width e2e, which sends a key as the page
  does).
- The page checks a chosen file's type and size before uploading (the kernel still sniffs the bytes), uploads files
  one at a time, and holds the submit until every upload has finished.

## Beside waves 1-6 (integration)

- **Overlay overrides (0126) and personal fields (0128).** A form reads the merged model: an overlay's `personal: true`
  marks the field in `/data` and counts for `portal_personal_consent` in both validators (the warning names a field
  only the company's overlay made personal); an overlay's `required` makes the form ask for the field
  (`400 portal_required`) unless the page says otherwise; a field an overlay makes `read_only` is taken off every form
  that lists it, kernel side (`/data` and the submit), as the builder already leaves read-only and computed fields out.
- **Field types (0111).** The builder offers the types the kernel's `portalIntakeValue` takes; `markdown`, `barcode`,
  `money`, `multiselect`, `multilink`, `daterange` and `link` stay refused (`portal_field_type`).
- **Access log (0123).** A visitor's submit into a `sensitive` model is a write, not a read: no `access.*` entry; the
  audit keeps `portal.open.create`.
- **IP allowlist (0114).** Public routes (`/p/...`: `data`, `upload`, `submit`) are not behind the allowlist, which
  limits members' roles: a visitor at any address still sends a form. The owner's builder is: from an address the
  owner's role may not use, Halaman publik (`GET /api/v1/portal`) and the change set that writes the form answer
  `403 ip_not_allowed`.
- **Data patches (0134).** A site has no `patches/`: a folder there is not read, `GET /api/v1/patches` lists none of
  it, and a change set cannot write `patches/<name>.rk` at the site level (the path pattern allows `portal/` only).
- **OpenAPI (0133).** The public form routes are not in the data API's document.
- **Language (0125).** The web portal stays Indonesian (0125 leaves the public portal pages out); the builder's
  strings in the app go through `T()` with English entries (`tools/i18n_report.py --strict`: 0 missing). The change
  set's title stays Indonesian like every Ubah change set title.

## Consequences

- A business makes a complaint, registration or service form in the app and prints its QR the same day.
- rangka-apps may add `attachments`, `consent` and `notify` to its intake pages; nothing breaks without them (pages
  writing personal fields without consent get a warning).
- rangka-cloud: nothing new; the `/p/` per-visitor bucket of 0109 §6 covers `/upload` too.

## Tests

- Validators: `broken-open-portal` gains a site page of another type, a site page replacing a catalogue, a form
  without consent writing a personal field, out-of-range attachments, an unknown notify role and the new slots on a
  catalogue; goldens regenerated, byte-identical.
- Change sets: risk low for a new owner-shared site form, medium with share roles and for an edit, high for a delete;
  layer 4; a form proposed as the builder does (create, then patch) validates, applies, lists and opens; a site
  catalogue is invalid (`portal_site_type`).
- Server (DB): a site form replaces the module's page and serves `/data`; upload happy path and every refusal
  (no slot, bucket, size, type, stale form, honeypot, daily cap); submit with uploads moves them to the record's
  attachments, a reused or foreign upload is refused, a required attachment, consent required and its audit hash,
  personal marks in `/data`, `notify` reaches the role's member and not others; expired uploads swept and their blobs
  dropped; spam and rate limits per address.
- Store: `rk_portal_uploads` under row-level security (another org's uploads can be neither read nor claimed) and
  in no backup archive.
- Web: node tests of the builder's file (`publik.test.js`), the intake page's body with uploads and consent
  (`intake.test.js`); Playwright at phone width: the owner builds a form in Halaman publik, switches it on, a visitor
  fills it with a photo and consent and sees the thanks, the record is a draft with the photo attached.
