# Rangka end-user web app

The browser app people use every day: dashboards, lists, kanban, forms with child tables, approvals, print,
attachments and CSV imports. It is plain React (UMD) plus the design system, with no build step, and it talks only to
a Rangka kernel over `/api/v1`. The kernel serves this folder at `/app/` (`/` redirects there). Routes are hash routes,
so deep links survive a reload and the kernel needs no SPA fallback:

`#/d/<dashboard>` · `#/r/<model>` · `#/r/<model>/new` · `#/r/<model>/<name>` · `#/approvals` · `#/import/<import>` · `#/proses` · `#/proses/<process>` · `#/w/<screen>` · `#/sampah` · `#/sampah/<model>/<uid>` · `#/kiriman` · `#/permintaan-data` · `#/permintaan-data/baru[/<model>/<name>]` · `#/permintaan-data/<id>` · `#/pengaturan/katalog` · `#/pengaturan/tim` · `#/masuk/tautan?t=<token>`

The UI is Bahasa Indonesia first and works from 400px (phone) to desktop.

### Shell

`layout.shell` from `GET /api/v1/meta` picks the frame (contract 0019):

- **`side-only`** (the default; also `side`, `pos` and `portal` until those exist): the Frappe sidebar. On top the
  business switcher (Sendi tile, company, your role); it opens a menu with the apps, the org switch (when you belong to
  more than one org), theme, help, profile and sign-out. Then search (⌘K), the pinned entries (Beranda, Persetujuan with
  its count, Proses bisnis, Impor data) and the layout's `nav.side` groups (else each app's menu). The footer holds the
  collapse button; collapsed state is kept in `localStorage["rk.sidebar.collapsed"]`.
  From 768px up a top bar sits above the page, beside the sidebar (contract 0065). It is the TopNav without the product
  tile: the app switcher when apps are installed, the menu (`nav.top`, else one item per sidebar group, from 1024px),
  search, notifications, help and the account menu (which also has Tema dan tampilan, Notifikasi and Ulangi tur).
  While the bar shows, the sidebar's switcher opens the companies only; the full menu above is for a phone, a drawer
  tablet and the work shell's rail, where there is no bar (contract 0065 amendment).
  At 600px and below the sidebar is a drawer opened from a 48px bar (menu, company, search).
  With `layout.responsive.phone: tabs` (contract 0038) a phone gets bottom tabs from `responsive.tabs` plus a last Menu
  tab that opens the drawer; the top-nav shell then drops its own menu button, and toasts sit above the tabs. Escape
  closes the drawer.
- **`top-nav`**: the TopNav (app switcher, search, account menu) with the sidebar below it. From 1024px the bar shows
  the layout's `nav.top` links (`model:` and `dashboard:` targets the site has, at most 6), else one item per sidebar
  group. A layout with `nav.top` and no `shell` gets this shell.

⌘K or Ctrl+K opens the command menu in both: Halaman (every sidebar entry), Buat baru (`layout.nav.create`) and Data
(the first 5 matches per model in the sidebar, from `GET /api/v1/r/<model>?q=`). `theme.density` sets
`data-density` on `<html>` (`compact`, `standard`, `comfortable`).

### Work screens (contract 0030)

- **Home per role.** `meta.work` lists the screens the user may open, in the apps' `work:` order. The first one with
  `home: true` is where they land (`homeHash`); the owner has none and keeps the dashboard home. Without a home
  screen a user lands on the first dashboard that names one of their roles, else the first one they may open.
- **Kerja group.** Everyone with screens gets a "Kerja" group at the top of the sidebar.
- **Work shell.** A user whose every role is `desk: false` and who has a home screen gets no sidebar: a 48px bar
  (company, account menu), the screen full width, and a bottom bar with up to 5 screens plus "Lainnya" (the lists and
  approvals they may open, as a sheet). Ubah and previews always use the desk shell.
- **Renderers** (`screens.js`): `#/w/<screen>` loads `GET /api/v1/screens/<name>` (the screen plus `set:` evaluated by
  the kernel for the user) and renders `RangkaApp.workRenderers[type]`. Built: `entry` (a short form: the listed
  fields, "Simpan" or "Simpan & ajukan", then an empty form again with "Baru disimpan") and `counter` (`counter.js`:
  open the caller's session or ask for one, catalogue tiles with groups, search and barcode Enter, cart with qty and
  notes, Tahan, tender with Uang pas / round notes / QRIS full or part and the change, receipt print through the
  browser dialog, blind session close) and `queue` (`queue.js`: columns by status, cards with rows and age, the first matching step as the button, Urungkan for 3 s, refresh every few seconds). Other types show a notice until their renderer ships.
- **Safe writes** (`outbox.js`): every press sends `Idempotency-Key`s, so a double tap or pressing again after a lost
  answer writes once. A screen with `offline: queue` keeps unsent presses in IndexedDB ("N antre" in the header, sent
  on reconnect, every 15 s or with "Kirim sekarang"); a write the server refuses later stays on screen until dismissed.
  The screen is cached and shown with "data terakhir <jam>" offline.

### Kiriman terjadwal (contract 0121)

- **Jadwalkan kiriman.** The dashboard page, a report on Laporan (with the parameters it ran with) and a saved view (the
  Tampilan picker, for the view that is picked) open the dialog: Nama, Kapan (Setiap hari, Setiap minggu with the day,
  Setiap bulan with the date, and the hour; "Lainnya (cron)" takes a cron text whose minute is one number), Kirim lewat
  (Email or WhatsApp), Bentuk (PDF, Excel or Ringkasan teks; WhatsApp offers only Ringkasan teks) and Penerima. Penerima
  is the person; when `GET /api/v1/schedules` answers `can_send_to_others` (owner, head office) it is a member picker
  (up to 20, from `GET /api/v1/orgs/<org>/members`). "Pratinjau ringkasan" shows `POST /api/v1/schedules/preview`. A
  save that answers `warnings` keeps the dialog open with them and a "Tutup" button.
- **`#/kiriman`** (account menu and the sidebar entry beside Laporan): the schedules the person sees, with what, when in
  words and the time zone, how, to whom, the next and last run with its counts. Ubah, Jeda / Lanjutkan, Kirim sekarang,
  Riwayat (the latest sends) and Hapus where `can_edit`; "Berhenti menerima" where `receiving`.
- **Feature detection.** The entry, the buttons and the page are on when `GET /api/v1/schedules` exists.

### Install as an app (PWA)

- **Installable.** `manifest.webmanifest` (Sendi icons in `icons/`, standalone, shortcut "Setujui") and `sw.js` make
  `/app/` installable: Chrome and Edge offer it, and the account menu shows "Pasang aplikasi". iPhone and iPad have no
  prompt, so the menu shows "Pasang di layar utama" with the Share-sheet steps. Once installed, neither entry shows.
- **Network first.** `sw.js` asks the kernel first for every app file and uses its cache only when the network fails
  or takes over 4 s. A cached file is therefore never older than a reachable kernel, and upgrades need no
  cache-busting. Google Fonts are cached on first use.
- **Never cached:** `/api/`, `/auth/`, `/oauth/`, `/mcp` and `/.well-known/`. Record data stays out of Cache Storage
  (shared phones, org switch); work screens keep their own per-user copy (`outbox.js`).
- **Offline: last-seen pages** (`readcache.js`).
  - Every answer the person already got for the session, meta, dashboards, lists, list sums, records (with their
    attachment lists), approvals and processes is kept on the device (IndexedDB `rangka-read`). Nothing is
    prefetched; change-set previews, the event stream, AI and work screens are not kept here.
  - Without a connection, `api.js` answers those GETs from the device copy. The app opens on the page it was on,
    read only (like a preview): no create, save, submit, kanban moves or Ubah. A record shows "Simpan saat online".
  - The strip under the top bar says "Menampilkan data terakhir dilihat <hari ini 14.05>". A page never opened on
    this device says so.
  - When the server answers again, the strip goes and the view loads afresh.
  - The copy belongs to one person in one org. A different person or org on `/auth/me` empties it first, and so do
    sign-out, an org switch and any 401. At most 400 answers and 8 MB, least recently used out first.
  - With no copy at all (another phone, cleared data), the app says "Belum ada koneksi" and opens by itself once
    back online.
- **Updates.** When `sw.js` changes (a new `PRECACHE` list or `VERSION`), the new worker waits. A "Versi baru tersedia"
  toast, or "Muat versi baru" in the account menu, switches over and reloads.
- **When the worker is off.** `pwa.js` does not register the worker inside a frame (Rangka Cloud embeds the app), on
  plain HTTP other than localhost (a LAN address), or with `?sw=0`. The app then works as a normal website.
- **Brand of the installed app.** A deployment can install the app under its own name and icon: `rangka serve
  --brand-dir <dir>` (or `$RANGKA_BRAND_DIR`) serves `<dir>/manifest.webmanifest` and `<dir>/icons/*` in place of the
  bundled ones (only those paths). `pwa.js` reads the manifest's `short_name` for iOS's home-screen name
  (`apple-mobile-web-app-title`) and the install and offline messages. Without it the app is "Rangka". A brand
  directory should hold all five icons the page and manifest name (`icons/icon-192.png`, `icon-512.png`,
  `maskable-512.png`, `apple-touch-icon.png`, `favicon.svg`): a missing one falls back to Rangka's, so Android and
  iOS would show different brands.
- **Push notifications.** Framed by Rangka Cloud, the account menu's "Nyalakan notifikasi" asks the parent (contract
  0074 §6). Not framed, it uses the kernel (contract 0098 §5) when the operator set the `RANGKA_VAPID_*` variables:
  the browser asks permission, the worker subscribes with the kernel's key (`GET /api/v1/me/push`), and the device is
  registered with `POST /api/v1/me/push/devices`; "Matikan notifikasi" unsubscribes and removes it. The menu says
  "on" only when the kernel confirms the subscription is this person's here (`…/devices/check`; that check also ends
  a previous person's subscription of the same browser, and one made with an older key), and signing out removes
  and unsubscribes it. Pengaturan › Notifikasi lists the person's devices with "Hapus". `sw.js` shows the
  push and opens its link on click. Without push on the kernel, the menu shows nothing.
- **Kernel headers.** The kernel serves `sw.js`, the manifest and the page with `Cache-Control: no-cache`.
- **Adding a file.** A new local file in `index.html` must also go into `PRECACHE` in `sw.js`. `test/sw.test.js`
  fails until it does.

### Ubah (change and preview)

- **Who sees it.** Only people with `meta.changesets.propose` (a browser session and the owner, or a role in
  `config.ai.approvers` / `config.ai.proposers`) get a "Mode" section (Pakai / Ubah tampilan dan data) in the account menu: the avatar menu
  in the top-nav shell and in the side shell's top bar, the business switcher's menu where the side shell has no bar. The Ubah bar has "Selesai" to go back to Pakai.
  Everyone else gets no Mode section, and `?ubah=1` does nothing. The mode is off while offline (it writes change sets).
- **What it does.** In Ubah people rearrange dashboards, forms, list and kanban columns and the menu, and add fields,
  stages, approvals, automations and tables. Every edit is a change set (contract 0015). A low-risk edit by an approver is
  applied at once with an "Urungkan" toast (undo is the change set's `revert`). Medium and high risk edits stop at
  `previewed` and open a card with the risk and the dry run; "Setujui & terapkan" is for approvers (the owner for high risk).
- **Deep links.** `/app/?mode=ubah#/d/<dashboard>` or `#/d/<dashboard>?ubah=1` opens in Ubah.
  `#/<route>?preview=<change set id>` opens a read-only preview of a pending change set (reads go to `/api/v1/preview/{id}/…`,
  writes are refused); "Keluar pratinjau" leaves it.
- **Embedding (Rangka Cloud).** In a frame the app posts to `window.parent`, with target origin `*` and no record data,
  for every change set it creates, applies or reverts:
  `{type: "rangka:changeset", event: "created" | "applied" | "reverted", changeset: {id, title, status, risk}}`.
  `created` comes right after the proposal; an edit that is applied in the same step posts `applied` next.

## Files

| File | What |
| --- | --- |
| `index.html` | Loads React, the design system, `tokens.css`, then the files below; app CSS (`ap-*`, incl. the ≤ 600px rules) |
| `tokens.css` | Design tokens (Ink, Bata, Kapur), light and dark |
| `app.css` | The app's look from Dede's Pencil design `rangka.pen`: app-only token values (light from the pen's app preview, dark from its `jg-*` dark theme), the white sidebar with Kapur selection, outlined buttons, the Bata "Buat …" button, status pills, table cards, board columns, dashboard cards, the green approve button and sign-in. Loaded after the inline CSS, so the Console and `tokens.json` stay as they are |
| `engine.js` | CEL subset, defaults, computed fields, rules and status; `RangkaEngine.create(meta, lookup)`. Reference semantics for the kernel |
| `api.js` | `RangkaAppAPI`: every kernel call, `ApiError`, feature detection, `parseRupiah` / `rupiah` |
| `shell.js` | Router, sign-in, the shell from `layout.shell` (sidebar or top nav), ⌘K, density, org switcher, 401 handling, Ubah state and the menu editor; mounts last |
| `ubah.js` | Change-set op builders (pure), Ubah helpers, and the shared Ubah UI: mode toggle, bar, preview banner, change-set card, add dialogs |
| `list.js` | List (server search, quick filters, sort, pages), kanban, Kalender and Gantt (calendar.js, gantt.js), Galeri (gallery.js), the Saring panel (filterpanel.js), Kelompok (rolled up a tree when the group field links to one) and report; a single (settings) model opens its form instead (contract 0112) |
| `tree.js` | The Pohon view of a tree model (contract 0112 §7): fold and unfold, Tambah anak, drag or Pindahkan to move a node; ARIA tree with arrow keys |
| `calendar.js` | The Kalender view (contract 0118): Bulan, Minggu and Hari over `views.calendar` or the first visible date field, the visible range as a clause on the list request, drag or "Ubah jadwal" to reschedule (a PATCH); the shared "Ubah jadwal" dialog |
| `gantt.js` | The Gantt view (contract 0118): bars over `views.gantt` in lanes, progress, dependency arrows and late marks, drag to move or stretch a bar (a PATCH); read only under 768px |
| `gallery.js` | The Galeri view (contract 0146): cards over `views.gallery` with lazy photos (an image field's attachment or a url field's address), pages of 48 appended as the end comes near |
| `filterpanel.js` | Saring, the list's filter panel (contract 0147 §1): top values and counts of select and link fields from the list aggregate, a click filters |
| `shortcuts.js` | Keyboard shortcuts and the `?` map (contract 0147 §2): one document listener, screens register handlers with `useShortcuts`; never inside fields |
| `views.js` | Saved views in lists (contract 0102): the Tampilan picker, Simpan tampilan, rename, share, role defaults, delete |
| `form.js` | Form, field editors, link search, child grid, live preview, lifecycle bar, actions, server errors; a single model's record through `GET`/`PUT /r/<model>` |
| `formscripts-core.js` | Form scripts (contract 0108): the browser host of the kernel's `rkqjs.wasm` (`/app/rkqjs.wasm`): the same calls and limits as the server, `form.*` narrowing, records with sorted keys; loaded by the page and by the Worker |
| `formscripts.js` | Form scripts on the page: one Worker per page, the watchdog (budget + 50 ms), one budget per event, loading what a script reads through the person's session and running it again |
| `formscripts-worker.js` | The form scripts' Worker: no fetch, storage or channels (and a CSP with no connection), compiles the engine once, checks its thread's stack, runs each script in a fresh instance |
| `fields.js` | Field editors and read-only renderers |
| `fieldtypes.js` | Contract 0111 types: the richtext editor and its browser sanitiser (the kernel's allow list), Markdown Tulis / Pratinjau, barcodes drawn as SVG (Code 128 B encoded here, QR by the vendored ZXing) |
| `dashboard.js` | Dashboard view from `GET /dashboards/{name}` |
| `approvals.js` | Approval inbox and the "Menunggu persetujuan" banner |
| `docs.js` | Print menu and attachments panel |
| `events.js` | The page's one event stream (`/api/v1/events`), shared by notices and Linimasa; `state()` says when views must poll instead (contract 0040 §4) |
| `timeline.js` | The form's Linimasa tab: versions, status changes, comments, approvals, attachments and the viewer's own notices in one list, live from the event stream (contract 0105) |
| `history.js` | The form's Riwayat tab: who changed what, when and how, old → new per field and per child row (contract 0101) |
| `outletdevices.js` | Pengaturan › Perangkat outlet `#/pengaturan/perangkat`: paired devices per outlet with their last heartbeat and the rangka-edge update setting (contracts 0058 §11, 0138) |
| `trash.js` | Sampah (contract 0104): the deleted records the person may see, search and a model filter, days left before the purge; an entry read only with its rows and files, Pulihkan and, for the owner, Hapus permanen |
| `comments.js` | Komentar on a record: the list, the safe markdown renderer, the composer and its @ picker (contract 0103) |
| `kiriman.js` | Kiriman terjadwal (contract 0121): the "Jadwalkan kiriman" dialog and button, `#/kiriman`, and the cron builder and its words |
| `assignments.js` | Tugas on a record (assign to people with a due date and note, done, cancel) and the Tugas saya inbox at `#/tugas` (contract 0113) |
| `follow.js` | Follow a record (Ikuti), its tags as chips with Ubah label, Bagikan (share one record with one person, read or write) and the Dibagikan denganku page at `#/dibagikan` (contract 0151) |
| `bulkedit.js` | Ubah langsung (inline cells of Daftar and Laporan, saved with the form's PATCH), the Ubah kolom bulk edit dialog with its progress and result, and `#/ubah-massal/<id>` (contract 0119) |
| `laporanlatar.js` | Background reports: "Siapkan di latar" on a report page with "Sedang disiapkan" and "Laporan siap", `#/laporan-latar/<id>` (the result in pages, Unduh, Jalankan ulang) and "Laporan di latar" on Laporan (contract 0154) |
| `readcache.js` | The device copy of the pages a person saw, for reading without a connection (per user and org, LRU) |
| `pwa.js` | Installable app on the page side: registers `sw.js`, install prompt, update toast, online state, status-bar colour, push subscription |
| `sw.js` | Service worker: network-first app shell, Google Fonts cache, never API data |
| `manifest.webmanifest`, `icons/` | Web app manifest and the Sendi icons (192, 512, maskable, Apple touch) |
| `outbox.js` | Safe writes for work screens: idempotency keys, the IndexedDB outbox and the read cache (contract 0030 §6, §7) |
| `deviceoutbox.js` | The paired device's event queue to `/api/v1/edge/events`: seq order, resend, sync pill state (contract 0058 §4, §5, §9); also imported by `sw.js` for Background Sync |
| `pair.js` | `#/pasang` pairing and cashier unlock (14-day offline PIN verifiers), `#/perangkat` device page (contract 0058 §2, §5, §8) |
| `printer-escpos.js` | ESC/POS receipt bytes, byte for byte rangka-edge's `printdoc.Receipt` (contract 0058 §8) |
| `printer.js` | Printer transports: browser print dialog, rangka-edge on loopback, Web Serial, WebUSB, Web Bluetooth; queues `print.done` / `print.failed` (contract 0058 §8) |
| `devices.js` | Scanners and scales through rangka-edge on loopback: the long poll of `/v1/devices/events`, weighing an item sold by weight, the device page's settings (contract 0138 §5) |
| `syncpill.js` | The sync pill and queue panel of a paired device (contract 0058 §9) |
| `device.css` | Styles of the device screens and the sync pill |
| `counter.js` | The `counter` work screen (cashier): catalogue, cart, hold, tender, session, receipt (contract 0030 §2) |
| `queue.js` | The `queue` work screen (kitchen, today's jobs): columns of cards, steps, undo, polling (contract 0030 §2) |
| `screens.js` | Work screens (`#/w/<screen>`, contract 0030): the route view and the type renderers (`entry`) |
| `import.js` | Import wizard: upload, preview or row errors, commit |
| `ai.js` | Zafdoz (contract 0020): `AssistantRoot` with the ⌘J ask bar and the chat drawer, streamed over `api.aiChat`; shown only when `meta.features.ai`. The Console loads it too |
| `team.js` | Pengaturan → Tim (contract 0056 §4): the owner's team list, Undang (with the one-time sign-in link: Salin, Kirim lewat WhatsApp), Ubah, Hapus; read only with "Atur tim di Rangka Cloud." when `managed_by` is `host`. Also the sign-in link page (`#/masuk/tautan`), which the shell opens before asking who is signed in |
| `tampilan.js` | Pengaturan → Tampilan (contract 0067): everyone's own mode and theme (`PUT /me/appearance`); for the owner the theme gallery (try on the page, Terapkan as a change set) and "Buat tema sendiri" (one colour, logo colours, button, neutral, font; gated by the plan's `custom_theme`). The shell paints the effective theme as inline custom properties on `<html>` (`RA.paintTheme`) |
| `map.js` | Maps (contract 0072, rangka-os#248): `RA.loadLeaflet()` (vendored Leaflet + markercluster on first use), `RA.MapView` (tiles from `/meta` `maps`, token pins, clusters, circle, "Posisi saya", `onMove(bbox)`, `onPick`) and `RA.MapThumb` (static tile preview, used by read-only `geo` fields) |
| `process.js` | "Proses bisnis": the process list and the read-only canvas (`../canvas`, `RangkaCanvas.Mounted` with `readOnly: true`) |
| `test/*.test.js` | `node --test` units for the pure parts of each file |
| `test_app.py` | Live Playwright suite against a real kernel |

## Feature detection

Each pilot feature is on only when the kernel has it; a missing route (`404 not_found "no such endpoint …"`) or an
absent meta key turns it off and its buttons disappear.

| Feature | On when |
| --- | --- |
| Org switcher | `GET /auth/me` returns more than one entry in `orgs` |
| Approvals | `GET /api/v1/approvals` exists |
| Print | `meta.models[m].prints` (or a top-level `meta.prints`) lists formats and `can.print` is not `false`. Cetak checks with `HEAD …/print?as=html` (403/404 become a message), then opens the HTML view in a new tab; on `501 pdf_unavailable` Unduh PDF offers "Cetak dari browser" (HTML view + `window.print()`) |
| Attachments | `GET /api/v1/r/<model>/<name>/attachments` exists and is not `501 files_disabled` |
| Riwayat tab | A saved record whose model does not set `track_changes: false`; it reads `GET /api/v1/r/<model>/<name>/versions` |
| Sampah | `meta.models[m].trash` is `true` for some model (the kernel keeps a bin); the form's Hapus says whether the record goes to Sampah or is deleted for good |
| Hapus on the form | A saved record that is not submitted, when `can.delete` is not `false`; the record goes to Sampah when its model keeps a bin |
| Imports | `meta.imports` is not empty |
| Processes | `GET /api/v1/processes` answers 200 with at least one process; 404, 403 or any failure turns the "Proses bisnis" entry and `#/proses` off. The canvas is read only: no edit form, no layout save |
| Buttons per action | `meta.models[m].can[action]` when present |
| Ubah | `meta.changesets.propose`; "Setujui & terapkan" needs `approve` (and `approve_high` for high risk) |
| Tim | `meta.user.roles` includes `owner` (the kernel answers `/api/v1/team` to the owner's browser session alone) |
| Zafdoz (⌘J, sidebar "Tanya Zafdoz", ⌘K) | `meta.features.ai` is `true`: the kernel runs with `--ai-url`, the sidecar answered `GET /healthz` within 30 s and `config.ai.enabled` is not `false` (contract 0020). Answers stream from `POST /api/v1/ai/chat`; a change set card opens `?preview=<id>` or Ubah. Zafdoz never approves or applies. History stays in the tab under `rk.ai.<org>.<email>` and is removed on sign-out |

## Run

```bash
make -C kernel run-demo        # temp Postgres + Kopi Senja on :8080
open http://localhost:8080/app/
```

When `rangka-ai` is built next to `rangka-os` (`npm run build` there; or point `RANGKA_AI_DIR` at a checkout),
`run-demo` also starts its scripted sidecar (`serve --demo`, no LLM key) and Zafdoz answers on ⌘J.

Sign in with `ceo@saga.co.id` / `rangka-demo`. Add more people with
`RANGKA_USER_PASSWORD=… rangka user add <email> --org kopi-senja --role sales_rep` (`--db` defaults to `$DATABASE_URL`).

## Test

```bash
node --test web/app/test/*.test.js
python3 web/app/test_app.py [--width 1280|400] [--require-all] [--shots DIR] [--keep] [-k NAME]
```

`test_app.py` builds the kernel, starts a throwaway Postgres, migrates and seeds the kernel's v0 catalogue
(`kernel/testdata/catalogue-v0`, the one `make test` uses; only `rangka-connectors` is read from next to this repo), adds a `sales_manager` and a
`sales_rep`, serves, and runs every scenario in a fresh Chromium context. A scenario fails on an exception, a console
error or an unexpected HTTP error. `--width 400` runs the same scenarios as a phone (400px, mobile viewport and touch);
`test_no_horizontal_scroll` is the scenario that checks the main screens do not scroll sideways and that controls are
at least 40px tall. React 18.3.1 is vendored in `vendor/` (see `vendor/README.md`); the suite fails on any request to a script CDN.

Features another stream builds run live when the kernel has them and otherwise against `page.route` mocks that answer
exactly the Fixed-interface shapes. When the kernel has the approvals, imports or print kinds, the harness writes a real
definition into the temp site copy (approval overlay, import definitions, `print/*.rk` + `letterhead.rk` for the demo
company) before migrate. The run ends with `live: … · mocked: …`. `--require-all` fails when anything ran
on a mock: the integrator's gate once the approvals, print, attachments, imports and multi-org streams are merged. Without
Go, Playwright or the PostgreSQL binaries the suite prints SKIP and exits 0, but with `--require-all` it exits 1.

`RANGKA_AI_DIR=<built rangka-ai> python3 web/app/test_app.py -k test_ai_live` runs the assistant end to end: the
harness starts the real sidecar (`serve --demo`) with a random secret and the kernel with `--ai-url`; the scenario asks
"berapa faktur jatuh tempo bulan ini?" and "tambah field Nomor PO di faktur" and opens the previewed change set. Without
`RANGKA_AI_DIR` it returns at once; the other Zafdoz scenarios mock `POST /api/v1/ai/chat`.
