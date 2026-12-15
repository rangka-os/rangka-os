# 0146 Gallery (image) view

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both validators,
saved views in the engine, web app list screen) · Affects: rangka-apps (models may add `views.gallery`; nothing changes
without it), rangka-ai (Zafdoz may write the key through change sets, and saved views over MCP may have `view_type`
`gallery`) · Builds on: 0011 (attachments), 0027 (field visibility), 0030 §4 (image fields hold an attachment id),
0102 (saved views), 0118 (the list screen's view kinds) · Issue: rangka-os/rangka-os#371 (epic #336)

## Context

- Catalogues (items, menu, rooms, vehicles), assets and people are browsed by their picture. The list screen offers
  Daftar, Papan, Kalender, Gantt, Kelompok and Laporan; a photo shows only inside the record's form.
- An `image` field holds the id of an image attachment of its record (`GET /api/v1/attachments/{id}`); a `url` field
  holds an address. The counter's catalogue (0030 §2) already shows a tile's photo from either.
- A gallery of a few hundred photos must stay usable on a mid-range phone: no jank while scrolling, no download of
  photos nobody scrolled to.

## Decision

### 1. `views.gallery`

```yaml
views:
  default: gallery
  gallery: {image: foto, title: nama, sub: harga}
```

| Key | Meaning |
|---|---|
| `image` | Required. An `image` field (the attachment the card shows) or a `url` field (an `http(s)` address of the photo; the kernel keeps url fields absolute). |
| `title` | Optional. The field on the card's first line. Default: the model's title (`title_field`, else the name). |
| `sub` | Optional. A field on the second line, shown as the list shows that field (a select's label, a link's title, rupiah, a date). |

There is no implicit gallery: a model shows one only when it declares `views.gallery`, so no existing list gains a tab.
`views.default` accepts `gallery` (model, app `home.view`, template `home.view`).

### 2. Validator (Go and Python alike, `make compare-python` identical)

| Code | Where | When |
|---|---|---|
| `unknown_field` | `views/gallery/<key>` | a key names no field of the model (with the usual "did you mean") |
| `not_image` | `views/gallery/image` | the field is not an `image` or `url` field |
| `no_value_field` | `views/gallery/title`, `…/sub` | a `heading` or `password` field (contract 0111: nothing to read) |
| `bad_card_field` | `views/gallery/title`, `…/sub` | a `table` field (rows, not one value for a line) |
| `no_view` (warning) | `views/default` | `default: gallery` without `views.gallery` (the list opens instead) |

The JSON schema requires `image` and allows no other keys.

### 3. Reading: the list request the viewer could send

The gallery loads its cards through `GET /api/v1/r/{model}` with the list's search, quick filters, saved view, route
filter, sort and "Ditugaskan ke saya", so row scope (0010), the read grant's `if:` and field visibility (0027) apply as
on the list. It asks for **48 cards a page** (`limit=48`, `offset` growing) and appends the next page when the end of
the grid comes within 600 px of the screen, and when the person presses "Muat lagi" (keyboard, and browsers without
`IntersectionObserver`). The header says "Menampilkan n dari m data" until every matching record is on screen.

Photos are read with `GET /api/v1/attachments/{id}`, which checks that the reader may read the record holding the
attachment (0011). A field hidden from the viewer is not in their meta: a gallery whose `image` is hidden from them
is not offered; a hidden `title` falls back to the model's title, a hidden `sub` is left out.

### 4. Web app

- The view switcher gets **Galeri** (icon `image`) after Gantt when the model has `views.gallery` and its image field
  is in the viewer's meta. `views.default: gallery` opens there. Search, quick filters, the filter panel (0147),
  "Ditugaskan ke saya", Urutkan and the saved view picker work as on the list; Kolom is not shown.
- **Cards** sit in a grid: two columns at 400 px, as many 180 px columns as fit on wider screens. A card is one link
  to the record (`#/r/<model>/<name>`), so Tab, Enter and a screen reader's link list reach it; its accessible name is
  the title and the sub line. The photo is square (`object-fit: cover`) with an empty `alt`: the link already says
  the title, and a repeated name is noise to a screen reader (decision 4).
- **Lazy images.** Each photo is an `<img loading="lazy" decoding="async">` with its width and height set (no layout
  shift); a card without a photo, with an address that is not `http(s)`, or whose photo fails
  to load shows the title's initials on a tinted square. Cards carry `content-visibility: auto` with an intrinsic size,
  so the browser skips layout and paint of the cards far off screen.
- Ubah mode and a change-set preview show the gallery read only like the list (nothing on a card writes).

### 5. Saved views

`rk_views.view_type` (0102 §3) takes `gallery`; nothing else in the table changes. A gallery view keeps its filter,
sort and sharing; the card fields come from the model. Applying a saved gallery view on a model that no longer has
`views.gallery` (or whose image field the viewer cannot see) opens the list, as for the calendar and Gantt (0118 §7).

## Decisions made while implementing

1. **`image` takes an `image` or a `url` field.** The counter catalogue already accepts both; a catalogue imported from
   a shop often has photo addresses, not uploads. Only `http(s)` addresses are shown (the kernel stores a url field as
   an absolute address); anything else (`data:`, `javascript:`) shows the initials.
2. **No implicit gallery.** Unlike the calendar (0118 §1), a model with an image field does not get a Galeri tab by
   itself: P2 changes must leave sites that do not ask for them as they are.
3. **Pages of 48 appended as you scroll**, not every match at once and not windowed rendering: 48 fills two to six
   columns evenly, the DOM stays a few hundred cards for the catalogues the issue targets, and `content-visibility`
   gives most of what a virtual list would without breaking find-in-page, the browser's scroll restoration or a
   screen reader's reading order.
4. **The photo's `alt` is empty**: the card link's name is the title (and sub line), so the image is decorative inside
   it (WCAG H2: an image in a link next to the same text).
5. **The smoothness budget is measured, not eyeballed** (Tests): a 390 × 844 touch viewport with the CPU slowed four
   times (Chrome DevTools' "mid-tier mobile"), 200 records, scrolled to the end at 90 px a frame. The budget (no long
   task over 200 ms, a 95th percentile frame gap under 50 ms) holds on an unloaded 4-core machine (no long task at all,
   p95 30 ms measured); the suite shares its machine with other runs, so, as `TestPivot100kUnder2s` (contract 0120),
   each of up to three rounds times a calibration in the same throttled page before and after the scroll and scales
   the budget by how much slower it ran than the reference (350 ms), never below 1 and at most 3 times.

## What stays out

- Editing on a card (drag between groups, inline fields), choosing the card fields per person, a masonry layout of
  photos of different shapes, a lightbox.
- Thumbnails made by the kernel: a card loads the stored attachment, which the web app already shrinks on upload
  (media.js, at most 1600 px).

## Consequences

- rangka-apps can declare `views.gallery` on items, menu entries, rooms, vehicles and assets.
- Nothing changes for a model without the key: no new tab, the same requests.

## Tests

- Validators: `testdata/gallery` (an image field, a url field with every key, a default gallery) and
  `testdata/broken-gallery` (every new code) in `make compare-python` and the `meta` golden test.
- REST (`internal/server`, Postgres): saved views of type `gallery` are accepted and listed, an unknown type is still
  refused; meta carries `views.gallery` to a scoped member, and the list request the gallery sends (limit 48, offsets)
  returns only their outlet's records.
- Web: node tests for the gallery helpers (spec as the viewer's meta has it, the image source rules, initials, page
  sizes, availability, saved view bodies); Playwright `test_gallery_200_smooth` (200 records at 390 × 844 with 4×
  CPU throttling through CDP: fewer than 40 photo requests before scrolling, every card reachable by scrolling, no long
  task over 200 ms and a 95th percentile frame gap under 50 ms while scrolling, scaled by the calibration of decision 5;
  pages of 48 at offsets 0, 48, 96, 144, 192; Galeri saved as a view and picked from Tampilan) and
  `test_gallery_wide` (1280 px: a card opens its record, initials for a record without a photo).
