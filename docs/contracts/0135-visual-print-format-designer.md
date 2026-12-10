# 0135 Visual print format designer

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (schema 0.5, change sets, docprint,
kernel routes, web app) · Affects: rangka-apps (none: module formats keep working unchanged; a site may now override
one from the app), rangka-ai (Zafdoz may propose a site print format as a change set like any site file) · Builds on:
0008 (print formats), 0015 (Ubah mode and live preview), 0014 §5 (`base` of an op), 0111 §3 (`richtext`, `markdown`
helpers), 0123 (access log of sensitive models) · Issue: rangka-os#390 (part of #338)

## Context

- A print format (0008) is a `print/<name>.rk` and a Go `html/template` file. Owners cannot move a field, add a logo
  or drop a column without someone who writes templates.
- Ubah mode (0015) already turns screen edits of forms, lists, menus, dashboards and messages into change sets. Print
  formats were outside it: the change-set schema had no `print/` path and no op could write a template.
- Pilots print on A4/A5 and on 80 mm receipt printers; the cheapest Bluetooth printers sold here are 58 mm, and
  `printer.js` already lays receipts out for 32 columns (58 mm) but a format could not say so.

## Decision

### 1. Paper `58mm`

`print.json` `paper` gains `58mm`: `@page{size:58mm auto;margin:3mm}`, body class `print-58mm`, base font 7pt. Both
validators read the schema, so both accept it; nothing else changes for existing formats.

### 2. Site print formats in change sets

- The change-set path pattern gains `print/<name>.rk` and `print/<name>.html` (site only, `<name>` `[a-z][a-z0-9_]*`).
  A site format replaces a unit format of the same name (0008 §1), so this is how a business changes a module's
  invoice without touching `apps/`. Unit print files stay outside change sets.
- An `.html` op is `create`, `replace` or `delete`; `patch` on any path that is not `.rk` is refused at propose with
  422 `invalid_changeset` (JSON Patch needs a parsed document).
- Layer 6 (presentation, beside themes and layouts).
- Risk: a template or a format file is **low** ("print format print/x.rk", "print template print/x.html"): the
  record, its links and its related lists are read as the person printing (0008 §5), so a format cannot show what
  its reader could not open. **Medium** when the `.rk` adds or changes `related` (it loads other records into the
  page) or is `output: xml` (a tax export file, contract 0029). A delete is high like every delete.
- Validation is the existing one: the sandbox copy runs `template_missing`, `template_outside`, `template_error`.

### 3. A template may not range over a number literal

`{{range 100000000}}` (Go 1.22 range over an integer) runs before any output and cannot be interrupted. The kernel
reports it as `template_error` ("range over a number is not allowed in a print template") when it validates a
template and refuses it in the designer preview. It is a kernel check, like the rest of `template_error`
(`rangka_validate.py` has no template parser, 0008 Consequences). No shipped template does it.

### 4. The design: kept in the template file

The designer saves to the same template file a person would write. The file starts with the design as a template
comment, followed by the markup generated from it:

```html
{{/* rangka:design 1
{"version":1,"blocks":[{"type":"letterhead"},{"type":"heading","text":"Faktur"}, …]}
*/}}
{{define "style"}}…generated CSS…{{end}}
<div class="rk-d">…generated blocks…</div>
```

- The comment prints nothing; the renderer, PDF and validators treat the file like any other template.
- **HTML stays editable.** When the file text is exactly what the design generates, the designer opens it as blocks.
  When someone edited the HTML by hand (or the file has no design comment, like the reference layouts), the designer
  opens it in **HTML** mode: the template text with the same live preview. Turning it back into blocks starts from the
  stored design (or a new one) and replaces the hand edits, after a confirmation.
- `*/` inside the JSON is written `*\/` so the comment cannot end early.

Design (`version: 1`), at most 100 blocks. Every block has `type`, optional `span` (1–12 columns of the page width,
default 12; consecutive blocks share a row while their spans fit in 12) and `align` (`left`, `center`, `right`).

| `type` | Keys | Prints |
| --- | --- | --- |
| `letterhead` | | the `letterhead` partial |
| `heading` | `text` (≤ 200), `level` 1–3 | `<h1>`–`<h3>` |
| `text` | `text` (≤ 2000, line breaks kept), `style` `normal`, `muted`, `small`, `bold`, `large` | a paragraph |
| `field` | `field`, `label` (absent: the field's label; `""`: none), `format` | label and value |
| `table` | `field` (a `table` field), `columns` (1–12: `field`, `label`, `format`, `align`, `total`), `row_numbers` | the child rows, a total row for columns with `total: true` |
| `image` | `source` `logo`, `upload`, `qr`, `barcode`; `field` (qr, barcode); `data` (upload); `width` mm 5–190 | `<img>` |
| `bank_accounts`, `signature` | | the partials |
| `divider` | | a rule |
| `spacer` | `height` mm 1–100 | empty space |

- `field` is a field of the model, or `<link field>.<field of the linked model>` (printed from `.Links`). A table
  column is a field of the child model. Fields of type `table`, `password`, `heading`, `json`, `attach`, `image`,
  `signature`, `geo` cannot be printed as a value.
- `format`: `auto` (default: `rupiah` for `currency`, `money` with the field's `currency_field`, `number` for numbers,
  `date` for dates, `option` for selects, `check` for checks, `richtext`/`markdown` for those types, else the text),
  `text`, `rupiah`, `money`, `number`, `date`, `date_long`, `terbilang`, `upper`, `option`, `check`. A format that does
  not fit the field's type is refused (`rupiah` on a date).
- `upload` data is a `data:image/png` or `data:image/jpeg` base64 URI whose bytes start with the PNG or JPEG
  signature, at most 300 KB; the page's CSP allows only `data:` images, so no other source would show anyway.

**No script, no markup from the design.** Every text and label is emitted as a Go string literal action
(`{{"Terima kasih"}}`), so `html/template` escapes it; a `{{` in a text is text. Field paths are checked against the
model and match `[a-z][a-z0-9_]*`; classes, CSS and attributes are the generator's own; an upload is checked byte by
byte before it becomes an `<img src>`. The page keeps 0008's CSP (`default-src 'none'; img-src data:; style-src
'unsafe-inline'`). A person in HTML mode can write what a template may already contain and no more: it is validated
like any template and printed under the same CSP.

### 5. Routes

All for a caller with `meta.changesets.propose` (0015 §1) in an organisation; else 403 `permission_denied`.

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/api/v1/print-designer/{format}` | the format as the designer opens it (below); 404 `no_print_format` |
| POST | `/api/v1/print-designer/render` | `{template, html, record, sample}`: the template the design generates and the page rendered with a record |
| GET, HEAD | `/api/v1/preview/{id}/r/{model}/{name}/print` | as `GET /r/{model}/{name}/print`, with the change set applied (0015 §4) |

`GET /print-designer/{format}` → `{name, model, label, paper, default, output, unit, site, raw, template, design,
manual, design_error?, files: {rk: {path, base}|null, html: {path, base}|null}}`. `unit` is the app or module of the
format (`""` for a site format); `site` is true when the site holds it; `raw` is the parsed `.rk`; `template` is
the template text wherever it lives; `design` is the stored design or null; `manual` is true when the text is not
what the design generates (or there is no design); `files` names the site files with their `base` (store.FileHash),
null where the site has no file yet. An `output: xml` format answers 409 `xml_format` (the designer prints pages).

`POST /print-designer/render` body: `model` (required), `record` (a record name; absent: the caller's most recent
readable record; none: an empty sample), `format` (an existing format of `model`, for its `related` lists, label and
paper), `paper`, `label`, and exactly one of `design` or `template` (≤ 1 MB). 400 `bad_request` for a malformed body,
422 `bad_design` with `{block, column?}` for a design the generator refuses, 422 `template_error` for a template that
does not parse or ranges over a number. The record is read as the caller with the `print` action (0008 §5: 404 for
one they cannot see, 403 without `print`); links and related lists as the caller. Nothing is stored and no
`record.print` audit entry is written (it is a preview); a sensitive model's record is an access entry (0123), as for
the message preview. The page is the one `GET …/print?as=html` would serve for that template, byte for byte.

### 6. Web app: Ubah › Desain cetakan

- In Ubah, a record of a model with print formats or any model shows **Desain cetakan**. It opens the designer for
  the model's default format (a select lists the others and **Format baru**).
- Left: **Tambah** (Kop surat, Judul, Teks, Kolom, Tabel, Gambar, Rekening bank, Tanda tangan, Garis, Jarak). Middle:
  the page as blocks on a 12-column grid at the paper's width. Right: the selected block's settings and the live
  preview, rendered by the kernel with the open record (another record name can be typed) in a sandboxed frame
  (`sandbox=""`, `srcdoc`), 400 ms after the last edit. On a phone the three stack.
- Drag a palette item onto the page or a block to another place. Keyboard: every block is a button in a list; Enter
  selects it, Alt+↑ / Alt+↓ moves it, Delete removes it; palette items add after the selected block. Moves are
  announced in a live region. Settings: label, format, span, alignment, table columns (add, remove, reorder, total).
- Paper (A4, A5, 80 mm, 58 mm) and the format's name are header fields. **HTML** shows the template text; **Desain**
  goes back to blocks (with the confirmation of §4 when the text was edited).
- **Simpan** proposes one change set: `print/<name>.html` (`create`, or `replace` with its `base`) and
  `print/<name>.rk` (`create` + `patch` for a new site file, copying a unit format's keys; `patch` with `base`
  otherwise). A low-risk change by an approver is applied at once with **Urungkan**, like other Ubah edits; anything
  else opens the change-set card. In preview mode, **Cetak** on a record prints with the change set applied.

## Decisions made while writing this contract

1. **Design in the template file, not in the `.rk`.** The issue asks to save "to the same template file". Keeping
   the design as a template comment needs no new `.rk` key, so neither validator nor schema changes for it, a module
   can ship a designed format as two plain files, and the renderer does not change. The price is that the design is
   repeated in a comment; the 300 KB upload cap keeps the file small.
2. **Hand edits win over the design.** Detection is exact (regenerate and compare): any edit means HTML mode, so the
   designer never silently drops what a power user wrote.
3. **Flow layout on a 12-column grid, not free positioning.** Absolute positions break when a table runs onto a second
   page and on receipt paper of unknown length; rows of blocks fragment across pages in Chromium and print the same in
   the browser and the PDF. The grid matches the dashboard's Ubah grid (0015 §2).
4. **The kernel generates the markup.** The designer sends the design, the kernel validates and generates it, so the
   escaping rules live in one place and are tested in Go; the web app never builds template text.
5. **Site files only.** A change set writes the site's `print/`; editing a module's format makes a site override of
   the same name (0008 §1), like `custom/<model>.rk` for models. App files stay the app author's.
6. **Low risk.** Print data is read as the reader (0008 §5): a format changes how readable data looks, like a theme.
   `related` and XML formats are medium because they choose what other records or what tax file is produced.
7. **Preview audit.** The designer preview writes no `record.print` entry (it re-renders on every edit); the access
   log of sensitive models still records each preview, as the message preview does.
8. **Range over a number is refused everywhere**, not only in the preview, so a template that previews is a template
   that validates.
9. **58 mm** is added to the schema now because the designer offers the receipt paper sizes the issue lists.
10. **No MCP tool.** Print has none today; Zafdoz proposes `print/` files through `rangka_changeset_propose` (its
    description now names them) and the change set's preview prints them.
11. **The range check is static.** It refuses a number literal, a parenthesised one and a variable ever given one.
    A `range` over a record's own integer field is bounded by the stored value and is left alone: the designer
    never generates one, and refusing it would need a type checker the template language does not have.
12. **System columns print.** `name`, `status`, `created_by`, `created_at` and `modified_at` may be a field block or
    a column even where the model does not declare them; their labels are the kernel's words (Nomor, Status,
    Dibuat oleh, Dibuat, Diubah).

## Limits

- 100 blocks, 12 columns per table, text 2000 characters, label 200, upload 300 KB, template 1 MB.
- No free CSS in the designer; HTML mode is the way to style beyond the generated classes.
- `related` lists are edited in the `.rk` (Console or a change set), not in the designer; the designer keeps them.

## As built (10 Dec 2026)

- A change set's preview registry is loaded from a sandbox that is removed at once. `SandboxRegistry` now keeps each
  print format's template text in memory (`meta.Print.Source`, read by `docprint.Render` when set) and points the
  registry's site folder at the live one, where the letterhead logos are (no change set writes them).
- `docprint.Render` takes `Input.Source` for the designer preview; `docprint.Check` parses a template the way Render
  does without running it.
- Ubah's record tools no longer fit one row on a phone in the Juragan brand; in Ubah they wrap.
- Saving in Desain mode asks the kernel for the template of the design as it is at that moment, so a save right after
  an edit never writes the previous preview's template.

## Consequences

- A business changes its invoice in the app and the change goes through the same propose → approve → apply → revert
  chain as every other edit.
- Approvers see a pending print change in preview mode by printing a record.
- Module authors may ship formats made in the designer; the comment is inert for them.

## Tests

- docprint: generation per block type and format, label defaults, rows by span, money currency from the row or the
  document, escaping of text with `{{`, `<script>` and quotes, refused designs (`bad_design` block and column), upload
  signature and size checks, design round trip (`Generated` gives the design back and reports a hand edit, a plain
  template and a stale design), range over a number refused by `Check` and `Render`, 58 mm paper.
- meta: `template_error` for range over a number (through a variable), 58 mm accepted; the broken-print golden
  regenerated for the new `paper` enum, identical in Python.
- changeset: `print/` paths in the schema (and nothing else under `print/`), layer 6, low for template and format,
  medium for `related` added or changed and for xml, high for a delete; create/replace of `.html` in `result`, patch
  refused.
- server (DB): `TestPrintDesignerRoundTrip` opens a module format (manual, no design), renders a design with a real
  invoice, proposes the site override (low, layer 6), checks the change-set preview print and then the applied print
  are byte for byte the designer preview, a hand edit makes it manual, patch on `.html` is refused at propose, revert
  brings the module format back. `TestPrintDesignerRender` covers the newest record, the empty sample, `bad_design`,
  `template_error`, `render_failed`, 404/400/413, `xml_format`, 403 for a sales rep and no `record.print` entry. The PDF
  is Chromium's print of those same page bytes (`docprint.PDF`), so the HTML equality carries over.
- web app: `test/printdesign.test.js` (field and column choices, formats, default design, titles and moves, ops for a
  new format, a module override that keeps `related`, a site format with bases); Playwright
  `test_ubah_print_designer` at 1280 and 400 px (sandboxed frame, Alt+↓ move announced and focused, an added text
  printed escaped, HTML mode and the confirmation back to blocks, 58 mm, Simpan applies a low-risk change set, the
  record prints with it, revert).

## Beside waves 1-8

Built beside the contracts merged before it:

- **Field types (0111).** `password` is never printable (block, link path, column or image source). A `field` block
  on a `heading` field prints a section title, `<h3>` with the field's label (or the block's `label`), and takes no
  `format`; the designer offers heading fields as "(judul bagian)". `format: auto` prints a `barcode` field as its
  image through the `barcode` or `qr` helper by the field's `symbology` (50 mm and 25 mm wide), `richtext` and
  `markdown` through their helpers.
- **Many-to-many fields (0115).** `format: auto` prints a `multilink` as the linked names, comma separated.
- **Overlay overrides (0126).** A field block's default label is the `label` helper, so it prints the label an
  overlay gave the field.
- **Languages (0125).** The designer's own words go through `T()` with English entries, field labels show in the
  person's language; what goes into the template (the default title, the format's label, the labels the kernel
  prints) stays in the business's words, so a preview by a person who reads English prints what everyone prints.
- **Access log (0123).** A preview of a sensitive model's record is the previewer's `access.view` with `what:
  print_preview`, and no `record.print` (test).
- **Data patches (0134).** A change set may carry a site print format and a module data patch together: its risk is
  the patch's (high), both reasons are listed, the preview rehearses the patch and keeps the print template's text.
- **App tests (0137).** A designed site format validates for `rangka test` as for `serve`; a hand edit that ranges
  over a number is `template_error` and stops the run.

