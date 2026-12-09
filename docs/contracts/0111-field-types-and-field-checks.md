# 0111 More field types, and checks on a field

Status: implemented in rangka-os (9 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators, kernel
meta, store and engine, print helpers, REST and OpenAPI, imports, web app form, list and print, portal) · Affects:
rangka-apps (may use the new types and keys; a `data` field holding a time, an e-mail or a URL can be retyped without a
migration, since every new type keeps a text column) · Builds on: 0008 (print formats), 0015 §3 (overlays), 0027
(field visibility), 0073 §2 (what a portal page shows), 0101 §4 (`track_changes`), 0107 (workflow editability) ·
Issues: rangka-os/rangka-os#345 (field types), rangka-os/rangka-os#346 (field checks), part of #331

## Context

- Times, e-mail addresses, web addresses and secrets are typed as `data` today. The kernel checks nothing, the form
  shows a plain text box with the wrong keyboard, and a list or a print shows the raw text. The modelling skill even
  says "clock times have no type of their own: `data` with a rule on the format".
- Formatted long text exists only as `text` (plain). There is no way to give a form a sub-heading inside a section.
- A simple check needs a whole CEL rule (`size(code) == 6`, `qty >= 1`), its own name and its own message, and the
  form cannot show it on the field before a save.
- A field can be `required` or `read_only`, or `read_only_for` some roles, but never "required when the deal is won"
  or "locked once it is paid". Today that is a rule (required) or nothing at all (read-only).

## Decision

### 1. New field types

| Type | Holds | Column | The kernel on a write |
| --- | --- | --- | --- |
| `time` | a clock time, `HH:MM` or `HH:MM:SS` (24 h) | text | accepts `8:30`, `08.30`, `08:30`, `08:30:15`; stores two-digit `HH:MM`, or `HH:MM:SS` when seconds were given. `24:00` and anything else is `bad_value` ("Jam tidak valid. Contoh: 08:30") |
| `email` | an e-mail address | text | trims; one `@`, no spaces or control characters, a dot in the domain, at most 254 characters; the domain is lower-cased, the local part kept. Otherwise `bad_value` ("Alamat email tidak valid") |
| `url` | a web address | text | trims; `http` or `https` with a host, no spaces, at most 2,048 characters. A value without a scheme gets `https://` (people type `tokoku.id`). Any other scheme (`javascript:`, `data:`, `ftp:`) is `bad_value` ("Alamat web tidak valid") |
| `password` | a secret, write-only | text (a bcrypt hash) | §2 |
| `richtext` | formatted text, a sanitised HTML subset | text | §3 |
| `markdown` | formatted text written as Markdown | text | stored as written; never rendered as raw HTML (§3) |
| `barcode` | the text a barcode or QR code carries | text | trims. `symbology: code128` (the default): 1 to 80 printable ASCII characters (space to `~`). `symbology: qr`: up to 1,024 characters. Otherwise `bad_value` ("Isi barcode hanya huruf, angka dan tanda baca biasa, paling banyak 80" / "Isi kode QR paling banyak 1.024 karakter") |
| `heading` | nothing: a sub-heading in the form | none | §4 |

Every type with a value keeps a text column, so changing a field from `data` to `time`, `email`, `url`, `barcode` or
`markdown` (or back) needs no column change. Existing values are not rewritten; the next save of a record normalises
its value or refuses it.

`symbology` (`code128` | `qr`) is a new field key, for `barcode` only. In CEL every new type reads as a string
(`time` compares correctly as text when both sides have the same form: `start_time < end_time`).

### 2. `password`

- **Write-only.** No answer of the kernel carries the value: `GET`, lists, the result of a write, exports, MCP,
  realtime events, webhooks, flows' outbound calls, device sync, print formats and portal pages all see `""`. It is
  blanked in `engine.Redact` for every caller, the owner and kernel actors included, before any other redaction.
- **Hashed.** A non-empty value is hashed with the kernel's password hash (bcrypt, `auth.HashPassword`) before it is
  stored. The plain text is never stored or logged. Longer than 72 bytes is `bad_value` ("… paling panjang 72 byte").
- **A write.** A missing key or `""` keeps the stored hash, so a form that never received the value can save the rest
  of the record. `null` clears it. A value that is already a bcrypt hash (a restore from Sampah, an import of hashes) is
  stored as it is rather than hashed again; whoever may set the field may set any value, so this grants nothing.
  The checks of §5 that read text (`pattern`, `min_length`, `max_length`) run on the plain text, before hashing.
- **Never read inside the kernel either.** A list filter reads it as `""`; the event a record flow receives (and so
  whatever the flow sends to a connector) has it as `""`; a preview (`POST /compute`) leaves it out instead of hashing.
- **Never in history.** The record history notes that the field changed, never its values (as `track_changes: false`,
  0101 §4).
- **Validator.** A password field may not take `default`, `compute`, `unique`, `index`, `in_list`, `in_filter` or
  `track_changes` (`password_key`), and no expression, list column, `title_field` or `peek` may read it
  (`no_value_field`): every one of those would read a hash. List filters, sorting and search (`q`) refuse it like a
  field hidden from the caller.
- **What it is for.** A secret a person sets and nobody reads back: a kiosk PIN, a locker code. Verifying a value
  against the hash is left to a later contract (§ What stays out).

### 3. `richtext` and `markdown`

**`richtext`** is HTML, sanitised by the kernel on every write against a fixed allow list:

- Elements kept: `p br strong b em i u s ul ol li a h2 h3 h4 blockquote code pre`.
- Attributes kept: `href` on `a` only, when it is an absolute `http:`, `https:` or `mailto:` URL. Every other
  attribute (`on*` handlers, `style`, `class`, `src`, `id`, …) is dropped.
- Dropped **with their content**: `script style iframe object embed template noscript textarea title svg math
  select option form`. Comments, doctype and processing instructions are dropped. Any other element (`div`, `span`,
  `img`, `font`, `table`, …) is dropped but its text stays.
- The result is re-serialised (tags balanced, text escaped). A value whose text is only whitespace is `""`, so
  `required` sees an empty editor as empty. More than 100,000 bytes after sanitising is `bad_value`.
- The web app sanitises again with the same list before it shows a value, and print formats get it through the
  `richtext` helper (§8), which sanitises once more. A value written before this contract, or by raw SQL, is never
  trusted.

**`markdown`** is stored as written. Every renderer escapes HTML first and only then applies the Markdown subset
(headings, emphasis, inline and fenced code, lists, quotes, links that are `http`, `https` or `mailto`), so a value
can never inject markup: the web app draws it with the design system's `RichText` (React elements, never HTML), and
print formats with the `markdown` helper (§8).

### 4. `heading`

A layout-only field: `{name: h_kirim, type: heading, label: {id: Pengiriman}}`. It has no column and no value, so it
is not a field of the kernel's model (`meta.Model.Fields`), records, exports, imports or the OpenAPI schemas. The form
shows its label as a sub-heading across the whole row, where the layout places it (or in field order without a
layout); `help` shows under it, and `depends_on` shows or hides it like any field.

It may take only `name`, `type`, `label`, `help`, `depends_on` and `hidden`; any other key is `heading_key`. No
expression, list column, `title_field` or `peek` may name it (`no_value_field`).

### 5. Checks on a field

| Key | On types | Meaning |
| --- | --- | --- |
| `pattern` | text types* | the whole value matches the regular expression (an empty value is not checked) |
| `min_length`, `max_length` | text types* | the value has at least / at most that many characters (Unicode code points; an empty value is not checked) |
| `min`, `max` | `int float currency percent rating money`, `date`, `time` | the value is at least / at most the bound: a number for the numeric types, `"YYYY-MM-DD"` for `date`, `"HH:MM"` or `"HH:MM:SS"` for `time` (an empty date or time is not checked; a number is always checked, 0 is a value) |
| `message` | with any of the above | the text shown when one of them fails, instead of the kernel's default |
| `required_if` | any type with a value | CEL: when true, the field is required |
| `read_only_if` | any type with a value except `table` | CEL: when true on the stored record, a client may not change the field (§6) |

\* Text types: `data text phone npwp email url password barcode markdown`. Not `richtext` (its length is HTML) and not
`color`.

**Patterns** use a portable subset of regular expressions, the same in Go (RE2), Python and the browser: no
look-around, no back-references, no inline flags or named groups (`(?` may only start `(?:`), no POSIX classes
(`[[:`), no `\A \z \Z \G \K \p \P`, no repeat count above 1,000. The value must match as a whole (the kernel tests
`^(?:pattern)$`, like an HTML `pattern` attribute). A pattern outside the subset, or that does not compile, is
`bad_pattern`.

**The kernel's default messages** (when `message` is not set), with the field's label:
`<label> tidak sesuai format`, `<label> minimal <n> karakter`, `<label> maksimal <n> karakter`,
`<label> minimal <min>`, `<label> maksimal <max>` (numbers as the form writes them, `1.250,5`; dates as
`27 Okt 2026`; times as written).

**A failed check is an error of the save**, like a required field: 422 with an issue per field
(`{"field": "kode", "code": "pattern" | "min_length" | "max_length" | "min" | "max", "message": …}`; a child row's
field is `items.0.kode`, as for `required`). REST create and update, imports (each row's error names its column), flows
and hooks, device writes and the portal's intake all pass through it. A value its type refuses (`bad_value`) and a
password's text checks are found while the input is read, so a save with one of those reports them alone, before the
other checks run (as `bad_value` always has). A computed field is checked too: its formula
broke a stated bound, and the save says so.

**`required_if`** is evaluated with the record (and for a child row, the row with `parent`) after defaults and
computes, on every save, as `required` is (code `required`, "<label> wajib diisi"). An expression that cannot be
evaluated counts as true (fail closed, like a rule).

### 6. `read_only_if`

- It is evaluated on the **stored** record, so it applies to updates: the state the person saw when they opened the
  record decides, not the values they are sending. A new record has no stored state, so the field is writable when
  the record is created.
- A client write (REST, imports, device writes) that changes such a field while the condition holds is refused with
  422 `read_only` ("<label> tidak bisa diubah saat ini"). Sending the stored value back is not a change. This follows
  workflow editability (0107 §1), which refuses, rather than `read_only`, which silently keeps the stored value: a
  condition can change between loading and saving, and a silent drop would lose an edit without a word.
- For a child row, the condition is evaluated on the stored row of the same name (with `parent` the stored document);
  a new row is writable.
- Flows, hooks and automations write the field whatever the condition, as they write `read_only` fields.
- An expression that cannot be evaluated counts as true (the field stays locked).

### 7. Overlays

A company overlay may put checks on the app's fields, by field name, with the new key `checks`:

```yaml
model: customer
checks:
  phone: {pattern: "08[0-9]{8,11}", message: {id: Nomor HP diawali 08}}
  credit_limit: {max: 100000000}
  npwp: {required_if: "customer_type == 'company'"}
  payment_days: {read_only_if: "outstanding > 0"}
```

- Keys: `pattern min max min_length max_length message required_if read_only_if`, with the same rules as on a field
  (types, bounds, patterns). An overlay's own `x_` fields carry these keys directly.
- An overlay **adds** checks, it never replaces one: a key the app field already sets is `check_redefined`. A check
  can only make the company's data stricter than the app's, never looser.
- A name that is not a field of the model is `unknown_field`. The merged field is what the kernel, the meta endpoint
  and the form see, so the form shows the company's check live.

### 8. Print formats

New template helpers (`meta.PrintFuncNames`, contract 0008):

| Helper | Example | Gives |
| --- | --- | --- |
| `richtext v` | `{{richtext .Doc.notes}}` | the value sanitised again (§3), as HTML |
| `markdown v` | `{{markdown .Doc.terms}}` | the Markdown subset as HTML, the text escaped first |
| `barcode v` | `<img src="{{barcode .Doc.sku}}">` | a PNG `data:` URI of the Code 128 barcode (B set), or `""` when the value cannot be encoded |
| `qr v` | `<img src="{{qr .Doc.code}}">` | (existing) the QR code |

A print format always gets password fields as `""`.

### 9. Web app

- **Inputs.** `time`: a time input (`HH:MM`, the phone's clock picker). `email`: `type=email`, the e-mail keyboard,
  `autocomplete=email`. `url`: `type=url`, the URL keyboard; a value without a scheme gets `https://` on blur.
  `password`: `type=password`, `autocomplete=new-password`, and on a saved record the hint "Kosongkan agar tidak
  berubah"; it is sent only when typed into. `richtext`: an editor with a toolbar (Tebal, Miring, Daftar, Daftar
  bernomor, Tautan) over a `contenteditable` region with `role=textbox` and `aria-multiline`; Ctrl/Cmd+B and +I work;
  the toolbar is a `role=toolbar` with arrow-key movement. `markdown`: a text area with a Tulis / Pratinjau switch
  (the preview is `RichText`). `barcode`: a text input with Pindai (the camera scanner of `scan.js`) and the rendered
  barcode or QR code under it. `heading`: an `h3` across the row.
- **Showing a value** (read-only form fields, lists, the side panel): `email` and `url` are links (`mailto:`, or a new
  tab with `rel=noopener`); `password` is "••••••" with the note "Disimpan tersembunyi"; `richtext` is the sanitised
  HTML; `markdown` is `RichText`; `barcode` is the code drawn as SVG (Code 128 or QR) with the text under it; `time` is
  `HH:MM`. A list cell shows richtext and markdown as plain text on one line.
- **Checks, live.** The form evaluates `pattern`, `min_length`, `max_length`, `min` and `max` as the person types and
  shows the field's message under the field it touched (a hint; the kernel decides). `required_if` adds the required
  mark and, after the field was touched or a save was tried, "wajib diisi". `read_only_if` is evaluated on the record
  as the kernel last answered it (none for a new record) and shows the field read-only with a lock note "Tidak bisa
  diubah saat ini". The inputs carry `required`, `aria-invalid`, `minlength`/`maxlength` and `min`/`max` where the
  browser has them.
- Every input works from phone to desktop and by keyboard and screen reader.

### 10. Portal pages

`richtext` and `heading` join the types a portal page never shows (0073 §2: `portal_field_type`); `password` already
is one. An intake page (0109 §4) accepts `email`, `url` and `time` with the kernel's checks, and refuses `markdown` and
`barcode` (`portal_field_type`). A catalogue's visitor details may map the visitor's e-mail to an `email` field.

### 11. Validator codes

Both validators, on a model's fields, on an overlay's own fields and on an overlay's `checks`, with the same messages:

| Code | When |
| --- | --- |
| `check_type` | `pattern`, `min_length` or `max_length` on a type that is not a text type; `min` or `max` on a type without bounds; `read_only_if` on a `table`; `symbology` on a type that is not `barcode` |
| `bad_pattern` | the pattern is outside the portable subset of §5, or does not compile |
| `bad_bound` | `min` or `max` is not of the field's kind (a number for numbers, a valid `YYYY-MM-DD` for a date, a valid `HH:MM[:SS]` for a time); `min` above `max`; `min_length` above `max_length` |
| `heading_key` | a `heading` field with a key other than `name type label help depends_on hidden` |
| `password_key` | a `password` field with `default`, `compute`, `unique`, `index`, `in_list`, `in_filter` or `track_changes` |
| `no_value_field` | an expression (directly, as `link.field`, as `settings.<model>.<field>` of 0112, or as a row field in a macro), a list column, `title_field` or `peek` reads a `heading` or `password` field |
| `check_redefined` | an overlay's `checks` sets a key the app's field already sets |

`required_if` and `read_only_if` are expressions and get the expression checks (`unknown_field`, `cel_syntax`, …).

## Decisions made for this contract

- **Text columns for every new type**, including `time`: a retype from `data` is free and `HH:MM` text sorts and
  compares correctly. A Postgres `time` column would have needed a migration for every such field and a new decoder.
- **`password` is hashed, not stored as a secret.** A secret store keeps something the kernel must use later (a
  connector key); a person's PIN only ever needs comparing. A hash cannot leak the value even through a backup.
- **`""` keeps a password, `null` clears it.** The form never has the value, so its normal save sends nothing or `""`.
- **Reads always give `""` for a password**, never a mask such as `********`: a mask sent back would have to be
  recognised, and an answer that differs when a value is set tells a reader more than it needs.
- **`heading` is not a kernel field.** It is in the model file and the meta endpoint (the form needs it) but not in
  `Model.Fields`, so no part of the kernel that walks fields (store, engine, imports, exports, OpenAPI) needs to skip it.
- **`url` adds `https://`** to a value without a scheme, and refuses every other scheme, so a stored URL is always safe
  to make a link of.
- **`read_only_if` refuses, on updates only, against the stored record**, for the reasons in §6. The form evaluates it on
  the kernel's last answer, so what it locks is exactly what the kernel would refuse.
- **Numbers are always checked against `min`/`max`** (0 is a value, as `set_once` treats it); text, dates and times are
  checked only when not empty, so `required` alone decides emptiness.
- **Overlays only add checks** (`check_redefined`), so a company cannot loosen an app's guarantee.
- **The portable pattern subset** is enforced by both validators with the same scan, then compiled (Go `regexp`,
  Python `re`), so the kernel, the validators and the browser agree on what a pattern means.
- **Barcodes are Code 128 (B set) or QR.** Code 128 covers item codes and SKUs; QR covers long text and URLs. EAN-13 and
  others can be added as `symbology` values later.

## Known limits

- The browser's live checks are a hint: a pattern the browser evaluates differently in some corner case shows no hint,
  and the kernel still decides.
- A `richtext` value written before this contract is sanitised when shown and printed, and on its next save.
- `read_only_if` on a field that a flow also writes does not stop the flow.

## What stays out

- Verifying a value against a `password` hash (a CEL function or an unlock endpoint), and a secret-stored type the
  kernel can read back for connectors.
- Images and tables inside `richtext`, and Markdown tables in the print helper.
- `min`/`max` on `datetime`, `duration` and `daterange`; other barcode symbologies.

## Tests

- Validators: `testdata/broken-apps` carries every new code (fields, overlay `checks`, expressions reading a heading or
  password); a valid site uses every new type and key; `make compare-python` prints identical reports and the goldens
  are regenerated.
- Kernel unit tests: time, e-mail, URL and barcode normalisation; the richtext sanitiser (script and style dropped with
  their content, `on*` and `style` attributes stripped, `javascript:` links dropped, tags balanced); the portable
  pattern scan; Code 128 encoding against known patterns; the print helpers.
- Kernel DB tests: each check over REST (the field and its message), on a child row, on an import row, via an overlay's
  `checks`; `required_if`; `read_only_if` refusing a change and accepting the stored value and a flow's write; a
  password stored hashed, absent from every answer, kept on `""`, cleared on `null`, and not in history.
- Web app: node tests for the live check helpers, the Code 128 encoder and the sanitiser's allow list; Playwright at
  phone width filling and showing every new type, the live hints, `required_if` and `read_only_if`.
