# Field types: which one, and how to write it

Every type below is in `schema/0.5/model.json` (`$defs/field/type`). Storage is the kernel's business; the "stored
as" column only explains behaviour (sorting, filtering, uniqueness). Snippets are fields of a company model; in an
overlay the same field needs an `x_` name.

## Text

| Type | Use for | Snippet |
| --- | --- | --- |
| `data` | one line: names, codes, plate numbers, item codes with leading zeros | `{name: plate_no, type: data, label: {id: Nomor polisi}, in_list: true}` |
| `text` | long notes | `{name: notes, type: text, label: {id: Catatan}}` |
| `phone` | phone or WhatsApp numbers (keeps the leading 0 or +62) | `{name: phone, type: phone, label: {id: Nomor WhatsApp}}` |
| `npwp` | tax number (16 digits) | `{name: npwp, type: npwp, label: {id: NPWP}}` |
| `email` | an e-mail address (trimmed, checked, domain lower-cased) | `{name: email, type: email, label: {id: Email}}` |
| `url` | a web address; `tokoku.id` gets `https://`, other schemes are refused | `{name: website, type: url, label: {id: Situs web}}` |
| `password` | a secret a person sets and nobody reads back (a kiosk PIN, a locker code) | `{name: kiosk_pin, type: password, label: {id: PIN kios}, pattern: "[0-9]{6}"}` |
| `richtext` | formatted text (bold, lists, links), sanitised HTML | `{name: notes, type: richtext, label: {id: Catatan}}` |
| `markdown` | formatted text written as Markdown (terms, instructions) | `{name: terms, type: markdown, label: {id: Syarat}}` |
| `barcode` | the text a barcode carries: Code 128 (default, up to 80 ASCII characters) or `symbology: qr` (up to 1,024) | `{name: sku, type: barcode, label: {id: SKU}}` |
| `color` | a colour the owner picks (labels, tags) | `{name: tag_color, type: color, label: {id: Warna}}` |

- Codes such as `007` or `0812...` are text. In `.rk` a default that looks like a number with a leading zero must be
  quoted: `default: "'007'"`.
- Every type above keeps a text column, so a `data` field holding an e-mail, a URL, a time or a code can be retyped
  to `email`, `url`, `time` or `barcode` without a migration; the next save normalises the value.
- `password` is write-only: stored as a hash, every answer (API, lists, exports, prints, portal pages) gives `""`,
  and history notes only that it changed. Sending `""` keeps it, `null` clears it. It takes no `default`,
  `compute`, `unique`, `index`, `in_list`, `in_filter` or `track_changes` (`password_key`), and no expression, list
  column, `title_field` or `peek` may read it (`no_value_field`).
- `richtext` is for a person writing formatted notes; `markdown` for text written once and printed (`{{markdown
  .Doc.terms}}` in a print format). Plain notes stay `text`.

## Numbers

| Type | Use for | Snippet |
| --- | --- | --- |
| `int` | counts: units, days, sessions | `{name: qty, type: int, label: {id: Jumlah unit}, required: true, default: '1'}` |
| `float` | measures with fractions: kg, litre, score | `{name: score, type: float, label: {id: Nilai}}` |
| `currency` | the business's own amounts: whole rupiah, or whole minor units of `config.currency` (cents for USD, contract 0159); money by default (high risk) | `{name: amount, type: currency, label: {id: Jumlah}, required: true}` |
| `money` | an amount in another currency; needs `currency_field` | see below |
| `percent` | discounts, rates, probability | `{name: discount, type: percent, label: {id: Diskon}, default: '0'}` |
| `rating` | a 1 to 5 score from a person | `{name: satisfaction, type: rating, label: {id: Kepuasan}}` |
| `duration` | a length of time | `{name: shift_length, type: duration, label: {id: Lama shift}}` |

```yaml
  - {name: currency, type: link, to: currency, label: {id: Mata uang}, default: "'IDR'"}
  - {name: rate, type: float, label: {id: Kurs}}
  - {name: total_fx, type: money, currency_field: currency, label: {id: Total (valas)}, compute: "sum(lines.map(l, l.amount_fx))"}
```

The kernel adds a read-only twin (`total_fx_idr`) in the base currency (rupiah, or the minor units of
`config.currency`) for lists and dashboards. Leave `rate` empty to let the kernel take the business's rate of the day
(Pengaturan → Kurs mata uang, or a flow's `fx_rate` step); never write rupiah literals (`total > 5000000`) into a
model meant for a non-IDR business. `money` needs the `currency`
module installed for the `link`; otherwise `currency_field` may be a `data` field.

- A stock quantity (`stock: true`) is high risk and only means something with a model-level `stock:` rule
  (contract 0021). A company rarely needs it: use the stock module's documents.
- `money: true` on a non-currency field (a `float` deposit count, say) marks it money for risk.

## Choice

| Type | Use for | Snippet |
| --- | --- | --- |
| `check` | yes/no | `{name: active, type: check, label: {id: Aktif}, default: 'true'}` |
| `select` | one of a fixed, short list | below |
| `multiselect` | several of a fixed list (tags) | `{name: days, type: multiselect, label: {id: Hari kerja}, options: [{value: mon, label: {id: Senin}}, {value: tue, label: {id: Selasa}}]}` |

```yaml
  - name: status
    type: select
    label: {id: Status}
    default: "'open'"
    options:
      - {value: open, label: {id: Terbuka}, tone: info}
      - {value: won, label: {id: Menang}, tone: ok, closed: true}
      - {value: lost, label: {id: Kalah}, tone: bad, closed: true}
```

- Option values are lower-case `^[a-z0-9_]+$`; the words go in `label`. `tone` colours the chip; `probability`
  feeds `option('stage', 'probability')`.
- Adding options to a catalogue model's select: overlay `options: {<field>: [...]}`. Removing an option is high risk
  (rows may hold it); on a submittable model any option change is high.
- Pick a `link` instead when the list grows with the business or each entry has its own data (a rate, an owner).
- Any visible, writable `select` gives the model a board (Papan) in the web app.

## Dates

| Type | Use for | Snippet |
| --- | --- | --- |
| `date` | a day | `{name: start_date, type: date, label: {id: Mulai}, required: true, default: today()}` |
| `datetime` | a moment (clock-in, handover) | `{name: handed_at, type: datetime, label: {id: Waktu serah terima}, default: now()}` |
| `daterange` | a range edited as one value | `{name: leave, type: daterange, label: {id: Cuti}}` |
| `time` | a clock time alone, `HH:MM` or `HH:MM:SS` (24 h) | `{name: start_time, type: time, label: {id: Jam mulai}}` |

- A `time` accepts `8:30`, `08.30` or `08:30:15` and stores `08:30` (or `08:30:15`); in CEL it is a string and two
  times of the same form compare correctly: `end_time > start_time`.
- Dates are ISO strings and compare as strings. `start_date + duration(days)`, `add_months(d, 1)`,
  `days_between(a, b)` work in CEL.
- A month is a `date` (the first day) plus a rule `period.endsWith('-01')`, never a model per month.
- Two `date` fields (`start_date`, `end_date`) are easier to filter and validate than a `daterange`; the shipped
  modules use two dates.

## Relations

```yaml
  - name: customer
    type: link
    to: customer
    label: {id: Pelanggan}
    required: true
    in_list: true
    peek: [phone, payment_days]
  - {name: lines, type: table, of: x_order_line, label: {id: Rincian}, min_rows: 1}
```

The child model:

```yaml
name: x_order_line
is_child: true
fields:
  - {name: item, type: link, to: item, label: {id: Barang}, required: true}
  - {name: qty, type: int, label: {id: Jumlah}, required: true, default: '1'}
  - {name: price, type: currency, label: {id: Harga}, default: item.rate}
  - {name: amount, type: currency, label: {id: Jumlah harga}, compute: qty * price}
```

Many to many (tags, the outlets a staff member serves): a `multilink`, a list of record names the kernel keeps in a
join table (contract 0115). Filter with `tags.has('kopi')` / `tags.has_any([...])`; an import cell is `kopi, promo`.
Not on a child model, not to a child model, never `unique`; `on_delete` is `restrict` (default) or `set_null`.

```yaml
  - {name: tags, type: multilink, to: x_item_tag, label: {id: Label}, in_list: true, on_delete: set_null}
```

When the relation carries its own data (a quantity, a role, a date), use a child model with a `link` instead.

To one of several models (an attachment for an invoice or a purchase order): a `dynamic_link` whose `model_field` is a
`select` listing the target models (contract 0142). Each row is then a link into the model it picks: checked on save,
peeked, titled and searched there. Prefer one `link` per target when there are only two and both are always shown.

```yaml
  - {name: for_model, type: select, options: [{value: sales_invoice, label: {id: Faktur}}, {value: purchase_order, label: {id: PO}}]}
  - {name: document, type: dynamic_link, model_field: for_model, peek: [grand_total]}
```
(`item.rate` is the catalogue's selling price; read field names from `rangka_meta`, never guess them.)

## Files and proof

| Type | Use for | Snippet |
| --- | --- | --- |
| `attach` | any file (contract PDF) | `{name: contract_file, type: attach, label: {id: Berkas kontrak}}` |
| `image` | a photo of the record | `{name: photo, type: image, label: {id: Foto}, set_once: true}` |
| `signature` | a signature drawn on screen | `{name: signature, type: signature, label: {id: Tanda tangan}}` |
| `geo` | a position `{lat, lng, accuracy_m, at}` | `{name: position, type: geo, label: {id: Lokasi}, set_once: true}` |

## Other

`json` stores free structure. It is for machine data (a connector's raw payload), never for facts an owner reads,
filters or reports on.

`heading` holds nothing: it is a sub-heading inside a form section, placed where the layout names it.

```yaml
  - {name: h_delivery, type: heading, label: {id: Pengiriman}, help: {id: Diisi saat barang dikirim}}
```

A heading takes only `name`, `type`, `label`, `help`, `depends_on` and `hidden` (`heading_key`), and no expression,
list column, `title_field` or `peek` may name it (`no_value_field`).

## Checks on a field

Simple checks belong on the field, not in a rule: the form shows them as the person types, and a failed check is a
422 on that field (contract 0111).

| Key | On types | Means |
| --- | --- | --- |
| `pattern` | `data text phone npwp email url password barcode markdown` | the whole value matches the regular expression (an empty value is not checked) |
| `min_length` / `max_length` | the same text types | at least / at most that many characters |
| `min` / `max` | `int float currency percent rating money` (a number), `date` (`"YYYY-MM-DD"`), `time` (`"HH:MM"`) | the value is at least / at most the bound; a number is always checked, 0 included |
| `message` | with any of the above | the words shown when a check fails, instead of the kernel's default |
| `required_if` | any field with a value | CEL: when true, the field is required |
| `read_only_if` | any field with a value except `table` | CEL, on the stored record: when true, a client may not change the field (flows still may) |

```yaml
  - {name: code, type: data, label: {id: Kode}, pattern: "KJ-[0-9]{4}", message: {id: Kode seperti KJ-0001}}
  - {name: qty, type: int, label: {id: Jumlah}, min: 1, max: 500}
  - {name: npwp, type: npwp, label: {id: NPWP}, required_if: "customer_type == 'company'"}
  - {name: payment_days, type: int, label: {id: Tempo (hari)}, read_only_if: "outstanding > 0"}
```

- Patterns use a portable subset (the same in the kernel, the validator and the browser): no look-around,
  back-references, inline flags or named groups (`(?` only as `(?:`), no `[[:alpha:]]`, no `\A \z \Z \p`, no
  repeat count above 1,000. Outside it is `bad_pattern`.
- A check on a type it does not fit is `check_type`; a bound of the wrong kind, `min` above `max` or `min_length`
  above `max_length` is `bad_bound`.
- A check that compares two fields (`end_date >= start_date`) is still a rule.

An overlay adds checks to the app's fields with `checks`, by field name; its own `x_` fields carry the keys
directly. It may only add: a key the app's field already sets is `check_redefined`, a name that is not a field is
`unknown_field`.

```yaml
model: customer
checks:
  phone: {pattern: "08[0-9]{8,11}", message: {id: Nomor HP diawali 08}}
  credit_limit: {max: 100000000}
```

An overlay changes properties of the app's fields with `overrides`, by field name (contract 0126): `required`,
`hidden`, `read_only`, `default`, `label`, `help`, `in_list`. A locked field (`locked: true`, a money or stock field, an
IDR twin, the currency or rate field of a money field) only gets stricter: turning `required`, `hidden` or `read_only`
off where the app has it on, or any `default`, is `field_locked`. Other codes: `override_key` (a default on a computed
field), `override_conflict` (`labels` and an override's `label` on one field), `heading_key`, `password_key`,
`on_delete_required`, `unknown_field`.

```yaml
model: customer
overrides:
  phone: {required: true, help: {id: Nomor WhatsApp aktif}}
  customer_group: {default: "'eceran'", in_list: true}
  credit_limit: {read_only: true}
```

## Common keys

| Key | Means | Note |
| --- | --- | --- |
| `required` | must be filled to save | |
| `default` | CEL, evaluated when the record is made | snapshot of a linked value; string literals need both quotes `"'open'"` |
| `compute` | CEL, recomputed on save (on every read when it uses `today()`/`now()`) | never together with `default`; cycles fail with `compute_cycle` |
| `read_only` | clients cannot write it | computed fields are read-only by nature |
| `depends_on` | CEL: show only when true | `depends_on: x_jaminan == 'barang'` |
| `in_list` / `in_filter` | shown in the list / offered as a filter | |
| `unique` | no two records share the value (per organisation) | real columns only: no effect on `x_` overlay fields |
| `index` | the kernel indexes it | links are indexed already |
| `set_once` | a client fills it once | proof fields |
| `locked` | an overlay's `overrides` may only make it stricter (contract 0126) | money and stock fields are locked without it |
| `on_delete` | links: what deleting the linked record does here. `restrict` (default) refuses the delete, `cascade` deletes this record too, `set_null` empties the field | `cascade` only on a model that is not a document, a child or a ledger (an address of a customer); `set_null` not on a required field (contract 0106) |
| `read_only_for` / `hidden_for` | per role | adding or changing them is high risk |
| `mask_for` / `mask` | per role | those roles read the value masked (`****7890`; `mask: {first, last}` readable characters, default last 4 of a text, none of a number or date); on data, text, phone, npwp, email, url, barcode, int, float, currency, percent, date, datetime; never a naming token; adding or changing them is high risk (contract 0143) |
| `help` | a sentence under the field | owner's words |
| `pattern`, `min`, `max`, `min_length`, `max_length`, `message`, `required_if`, `read_only_if` | checks on the value | see [Checks on a field](#checks-on-a-field) |
| `symbology` | `barcode` only: `code128` (default) or `qr` | |
