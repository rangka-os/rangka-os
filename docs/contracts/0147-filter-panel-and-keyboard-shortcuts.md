# 0147 Filter panel with counts, and keyboard shortcuts

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (web app list and form screens) ·
Affects: nothing outside rangka-os (no `.rk` key, no table, no endpoint: the panel reads the list aggregate of
contract 0018) · Builds on: 0010 (row scope), 0018 (list aggregates), 0027 (field visibility), 0102 (saved views),
0118 and 0146 (the list screen's view kinds) · Issue: rangka-os/rangka-os#378 (epic #336)

## Context

- Finding "the unpaid invoices of Budi" takes a quick filter popover per field, and the person does not know how many
  records each value has until they try it. The quick filters cover three fields at most.
- Desktop users have ⌘K and nothing else: saving a form, submitting a draft, opening the next record of a list or
  starting a new one all need the mouse.
- `GET /api/v1/aggregate/{model}?group=<field>&fn=count` (0018) already counts the records per value of a field for
  exactly the rows the list shows: the same `q` and `filter`, the caller's read grant with its `if:`, row scope and
  field visibility, the 50 largest groups plus `other`, and a link's title only when the caller may read that record.

## Decision

### 1. The filter panel ("Saring")

- The list header gets a **Saring** button (icon `filter`, `aria-expanded`, `aria-controls`) beside search, so the
  view row keeps its one line at 1280 px; it shows or hides the panel. Whether it is open is kept per person and model with the list's settings (`side`, localStorage
  `rk.list.<org>.<model>`); it starts closed, so a list looks as before until someone opens it.
- The panel (`<aside aria-label="Saring <model label>">`) sits left of the view from 1024 px and above it below that.
  It is offered on every row view (Daftar, Papan, Kalender, Gantt, Galeri, Kelompok, Laporan, Pivot), not in a
  change-set preview (the aggregate has no preview variant, 0018 §5) and not offline.
- **Fields:** the derived status of a submittable model (`status`), then the model's `select` fields and `link` fields
  to a model in the viewer's meta, in field order, at most **six**. Multiselect and multilink fields are left out (the
  aggregate groups whole values, not their elements). A field hidden from the viewer is not in their meta, so never
  in their panel.
- **Counts:** one `GET /api/v1/aggregate/{model}?group=<field>&fn=count` per field, with the list's `q`,
  `assigned_to` and `filter`, **minus that field's own selection** (the usual facet rule: picking "Lunas" keeps the
  other statuses' counts, so a second value can be added). The filter is the list's whole filter otherwise: the saved
  view's, the route's (Terkait, dashboard drills), the quick filters and the other panel selections. A field shows its
  **five** largest values by count and "Tampilkan semua (n)" opens the rest of the 50; the aggregate's `other` bucket
  shows as "Lainnya" with its count and cannot be picked; the empty group shows as "Kosong" with its count and cannot
  be picked either (a saved view's filter can test `field == null`).
- **Row scope:** the counts are the aggregate's, so they never include a record the viewer cannot read, and a link
  value reads as its title only when the viewer may read the linked record (0018 §3), else its code. The panel adds no
  endpoint and no SQL.
- **Labels:** a select option's label, a link's title from the aggregate, the status words of the list.
- **Picking** a value toggles it in that field's selection (`aria-pressed`), the same selection the quick filter chips
  edit (keys: the field's name; `__status` for the status): the list filter gains `field in ['a', 'b']`, page 1 opens,
  and "Hapus filter" in the filter bar clears both. A field with a selection has "Hapus" to clear it. Selections on
  fields that are not quick filters are saved in a saved view as `in` rows (0102 §3) like the quick filters, and come
  back as panel selections when the view is applied.
- Requests: sent after the list's search debounce (300 ms) and only while the panel is open; an answer that arrives
  after the filter changed again is dropped. A field whose aggregate fails says "Gagal memuat jumlah" with "Coba lagi".

### 2. Keyboard shortcuts

| Keys | Where | Does |
|---|---|---|
| `?` | anywhere in the app | opens "Pintasan keyboard", the map of these shortcuts |
| `/` | a list | puts the cursor in the list's search box |
| `n` | a list, a record's form | opens a new record of that model (`#/r/<model>/new`) when the person may create one |
| `Ctrl` + `S` (`⌘` + `S` on a Mac) | a record's form | Simpan / Simpan draf, when the form offers it |
| `Ctrl` + `Enter` (`⌘` + `Enter`) | a draft's form | Ajukan, when the form offers it |
| `j` / `k` | a record's form | the next / previous record of the list it was opened from |

- **Never inside an input.** The character shortcuts (`?`, `/`, `n`, `j`, `k`) never fire while the focus is in a text
  input, a textarea, a select, or anything editable (`contenteditable`, `role=textbox|combobox|searchbox`), nor with
  `Ctrl`, `⌘` or `Alt` held. The two chords fire in the form's own fields (so `Ctrl+S` saves what is being typed) but
  in no other field (the search box, the comment box, a dialog), and never when the key was already handled (the
  comment box sends with `Ctrl+Enter`).
- **Not under a dialog.** While a modal dialog or ⌘K is open no shortcut fires; Escape closes the dialog as before.
- **Only what the screen offers.** `Ctrl+S` acts only when the form shows Simpan (or Simpan draf) and nothing is in
  flight, `Ctrl+Enter` only when it shows Ajukan, `n` only when the person may create; otherwise the key does what
  the browser would do. The same functions run as the buttons, so every check, warning dialog and approval applies.
- **Next and previous** follow the records of the list the person last saw for that model in this tab (its current
  page, board or gallery, in the order shown; kept in `sessionStorage` `rk.order.<org>.<model>`, at most 500 names).
  At either end, or when the record was not opened from a list, nothing moves and the toast says so ("Ini data
  terakhir di daftar", "Ini data pertama di daftar", "Buka dari daftar dulu"). Unsaved edits are never lost: with
  unsaved edits `j`, `k` and `n` stay on the record and the toast says "Simpan dulu perubahanmu".
- **The map** is a modal dialog (`role=dialog`, `aria-modal`, named by its heading "Pintasan keyboard"); focus moves
  into it when it opens, so a screen reader announces it, and returns to where it was when it closes. Each shortcut is
  a row of a table: the keys in `<kbd>` (with the words "Ctrl plus S" for screen readers) and what they do; rows that
  do not apply on the current screen say "Tidak tersedia di layar ini".
- **Discoverable:** the buttons and fields the shortcuts press carry `aria-keyshortcuts` (`Control+S`, `Meta+S` on
  Simpan; `Control+Enter`, `Meta+Enter` on Ajukan; `N` on Baru; `/` on the list's search box), and ⌘K lists
  "Pintasan keyboard".

## Decisions made while implementing

1. **Counts through the existing aggregate, one request per field.** A facets endpoint would answer six fields in one
   query but needs its own grant, scope and label code; six small aggregates reuse 0018's, which already match the
   list exactly, and the panel opens only when someone wants it.
2. **A field's own selection is left out of its counts** (facet search's usual rule), so every value of a field stays
   pickable; the other fields' counts do narrow.
3. **Five values per field, six fields, select and link only** (the issue's scope). The status of a submittable model
   counts as a select. Check fields are left out: a yes/no is one tap in the quick filters already.
4. **Empty values and "Lainnya" are counted, not picked:** the quick filters' `in` clause cannot match an empty value
   (0018 clarifications: `x in [null]` is plain equality), and "Lainnya" is the rest of the 50 largest groups, which
   no single clause names.
5. **The panel starts closed** and is remembered per person and model, so lists look as they did until it is opened.
6. **`j`/`k` for next and previous**, as in mail clients and code review tools; arrow keys belong to the fields and to
   the tree and calendar views. On a list, the rows already take Tab and Enter, so `j`/`k` act on the form only.
7. **The two chords work inside the form's fields only.** "Must not fire inside inputs" is the rule for every key a
   person types as text; `Ctrl+S` and `Ctrl+Enter` type nothing, and a save that ignored the field being edited would
   push people back to the mouse. Everywhere else (search, comments, dialogs) they are left to the field.
8. **Next and previous follow the page the person saw**, not the whole result: the list does not hold more, and walking
   past the page would need the list's query on the form. At the end of the page the toast says so.
9. **No shortcuts on phones' touch keyboards** need handling: a phone has no `Ctrl`, and its keyboard only opens in an
   input, where no character shortcut fires.

## What stays out

- Rebinding shortcuts, chords of two keys (`g` then `i`), shortcuts for the views or the saved view picker.
- Counts on multilink, multiselect, check, date (by month) or number (by range) fields; a search box inside a field's
  values.

## Consequences

- No new endpoint, table or `.rk` key: the panel's counts are as trustworthy as the list itself, and a site that never
  opens the panel sends the same requests as before.
- Every list remembers one more setting (`side`), and every tab keeps the order of the lists opened in it.

## Tests

- REST (`internal/server`, Postgres): `TestFilterPanelCountsRespectRowScope`: a model with an outlet link, a select and
  a link to a model the outlet staff may not read; the owner's counts per value cover every outlet, the staff member's
  (outlet row scope) only theirs; with another field's selection in the filter the counts narrow, the field's own
  values all stay; a linked record the staff may not read is labelled by its code.
- Web: node tests for the panel helpers (fields per meta, the facet filter without the field's own selection, top
  values, labels, merged filter descriptors and saved view rows) and the shortcut helpers (editable targets, which key
  maps to which action, chords inside the form only, modal suppression, next and previous in the remembered order);
  Playwright `test_filter_panel_counts` (opening the panel, counts that match the records, picking a value filters
  the list and keeps the field's other counts, a sales rep's counts cover only their records, saved with a view) and
  `test_keyboard_shortcuts` (`?` opens a dialog a screen reader names, focus moves in and back; `/` focuses search;
  `n` typed in the search box types an `n`; `n` opens a new record; `Ctrl+S` saves from inside a field; `j`/`k` walk
  the list's order and stop at the end; `Ctrl+Enter` submits a draft).
