# Rangka Console v0

The source-available control pane of Rangka OS: what an owner or operator opens to see and maintain every mapping of the
installation, layer by layer (0 deploy · 1 kernel · 2 system capabilities · 3 connectors · 4 organisation · 5 apps ·
6 presentation), and to move change sets through their lifecycle.

Plain JS on React 18 UMD and the Rangka design system (`../design-system/bundle.js`, `window.Rangka`). No build step.

| File | What it is |
| --- | --- |
| `index.html` | Loads React (cdnjs), the DS bundle, `tokens.css`, the canvas (`../canvas/canvas.js` and `.css`), `demo-data.js`, the app's `../app/api.js` and `../app/ai.js` (Zafdoz), `api.js`, `profiler.js`, `console.js`; local `cn-*` styles on DS tokens |
| `console.js` | Screens, shell (the Frappe-style Sidebar: switcher with theme and account, ⌘K search, Ringkasan/Change set/Audit log pinned, screens grouped by layer, collapse kept in `localStorage`, drawer on phones), ⌘K command menu |
| `api.js` | `RangkaConsoleAPI({baseUrl})`: the data adapter for `docs/contracts.md` `/api/v1`, with an in-memory demo backend |
| `profiler.js` | The Profil permintaan screen (contract 0155) and its helpers (`RangkaConsoleProfiler`), mounted by `console.js` |
| `build_demo.py` | Builds `demo-data.js` and `tokens.css` from the real `.rk` files and `tokens.json` |
| `demo-data.js`, `tokens.css` | Generated. Do not edit by hand |
| `test_console.py` | Headless Playwright check in demo mode (every screen, 1440/390, light/dark, lifecycle, contract rules, sidebar collapse, phone drawer) |
| `test_live.py` | Optional: the same against a real kernel (temp Postgres, temp copy of the site); prints SKIP when Go/Postgres/the build are unavailable |

## Run

Serve `rangka-os/web` (the Console reads `../design-system/`):

```sh
cd rangka-os/web/console && python3 build_demo.py      # after any .rk change
cd .. && python3 -m http.server 8000
# demo:   http://localhost:8000/console/?demo=1
```

**Against a kernel.** Serve the Console from the kernel's origin (so the `rk_session` cookie applies), or set the base
URL before `console.js` loads:

```html
<script>window.RANGKA_CONSOLE_CONFIG = { baseUrl: "http://localhost:8080" }</script>
```

A Console on another origin needs that origin in the kernel's `RANGKA_CORS_ORIGINS` (for the example above,
`RANGKA_CORS_ORIGINS=http://localhost:8000`); otherwise the kernel sends no CORS headers and refuses its writes.

The adapter probes `GET /api/v1/system/status` (2.5 s). 200 + JSON → kernel mode; 401/403 → kernel mode with a sign-in
form (`POST /auth/login`); network error, timeout, 404 or a non-JSON answer → demo mode. `?demo=1` forces demo.
The sidebar footer shows **Mode demo** (purple) or **Terhubung** (green) and says why.

**Zafdoz.** On a kernel whose `meta.features.ai` is `true` (started with `--ai-url`, contract 0020) the Console mounts
the app's assistant (`../app/ai.js`): **Tanya Zafdoz** in the sidebar footer, ⌘J and the ⌘K "Tanya Zafdoz" item open the
ask bar; "Halaman ini" is the Console screen (plus the model on a model page). A change set card opens
`#/changesets/<id>`, where a person approves it. History is kept in `sessionStorage` under `rk.console.ai.<email>`, one per person, and
removed on sign-out. Never in demo mode.

## Screens (UI in Bahasa Indonesia)

- **Ringkasan**: number cards; the layer stack 6→0 with OK / warn / off lozenges per capability, app, connector and
  deploy target; recent change sets; recent audit; live SSE events.
- **Kapabilitas sistem** (`#/system`, `#/system/<cap>`, `#/system/source`): kernel and deploy, database, cache (hit
  rate, memory), realtime (connections per model), Rangka ID (issuer, OIDC clients from `system.rk`), queue (counts
  per state, jobs table with state/kind filters), scheduler (cron, next/last run, failures), notify channels, files,
  search, secrets, audit. `system.rk` as text with line numbers or parsed JSON.
- **App & model** (`#/apps`, `#/apps/model/<m>/<tab>`, `#/apps/{dashboard,flow,role,app}/<name>`): apps → models,
  company overlays, dashboards, flows, roles; per model: the app's fields and rules, and separately the
  **Lapisan perusahaan** (fields/rules/view additions from `custom/<model>.rk`, split back out of the merged model the
  kernel serves, with the overlay source), views with overlay additions marked, permissions, capabilities used, source.
- **Proses** (`#/processes`, `#/processes/<name>`, `#/processes/<name>/source/<file>`; Lapis 5, under App & model):
  the processes the user may see (`GET /api/v1/processes`: label, number of stages, **Disimpulkan** when inferred), and
  per process the shared canvas (`../canvas`, `RangkaCanvas.Mounted`) full width. Stages open in place; a node opens a
  side panel whose edits go to `POST /processes/<name>/ops` and then `POST /changesets` and link to
  `#/changesets/<id>`; the source link opens the file in a drawer. Layout (open stages) is saved with the owner's
  `PUT …/layout`; a 403 keeps the local state quietly. Demo mode lists `lead_to_cash` and `quote_to_cash` from
  `../canvas/testdata/` and answers an edit with a fake change set `cs_demo`. Adapter: `api.processes / process /
  processOps / saveProcessLayout`.
- **Paket** (`#/packages`; Lapis 5, next to Katalog; contract 0004 §9): tables Terpasang (source, signing key, check),
  Pembaruan (changelog, "major" when a range change is needed) and Dilepas (rows kept per model, read-only rows and CSV for
  the owner), plus the index line and Muat ulang indeks. Pasang lagi, Perbarui, Lepas and Hapus data each open a change
  set. Hapus data is owner only: the owner types the unit name, a backup is taken first, and an operator applies it on the
  host (`rangka purge --changeset <id>`; apply from the Console answers 409 `purge_needs_operator`). On a request-only
  kernel Muat ulang indeks and Hapus data are disabled with the reason. The change-set page shows **Rencana paket**
  (`preview.packages`). Katalog gains a source column and "Versi baru tersedia". Demo mode: `?demo=1&request_only=1` shows
  the request-only gates.
- **Change set** (`#/changesets`, `#/changesets/<id>`): filterable list; detail with lifecycle Steps, ops (readable
  JSON Patch before preview, line diff of the `.rk` text after), validation findings, preview SQL + affected counts,
  risk and layers, history timeline. Buttons Validasi / Pratinjau / Tolak / Setujui / Terapkan / Kembalikan follow
  `RangkaConsoleAPI.TRANSITIONS`. Setujui asks for confirmation; it is disabled with an explanation when the risk is
  high and the user is not the owner, or the user's role is not in `config.ai.approvers`. **Usulkan perubahan**
  (top bar) proposes a `replace` of any layer 2–6 file.
- **Konektor**: installed connectors, health, triggers/actions, credentials (secret flags only), used by, recent events.
  Health comes from `GET /api/v1/connectors/health` and `/connectors/<c>/health` (contract 0080): the Kesehatan column
  says the state in a word (Sehat, Terganggu, Gagal, Perlu disambung ulang, Belum diatur, Nonaktif), and the drawer's
  Kesehatan section gives the reason, last success and error, 24-hour and 7-day windows with latency, webhooks, polls,
  the provider's limit with the 24-hour peak, the queue and the recent errors. A 403 or a 404 (older kernel) falls back to
  the `/system/status` counts; other failures are said above the table.

- **Webhook keluar** (`#/webhooks`, `#/webhooks/<id>`; Lapis 3, contract 0092): owner only. The subscriptions (made
  here or declared in `system.rk` `webhooks:`) with status (Aktif, Mati, Dimatikan otomatis, Belum diaktifkan) and the
  last delivery. **Buat webhook**: name, https URL, events (searchable list of model × op and the flows' `emit`
  events), the role whose permissions shape the payload, an optional filter and a rate; the signing secret is shown
  once, with Salin. Per subscription: settings, Kirim uji, Nyalakan/Matikan, Ganti rahasia (or Aktifkan for a declared
  one), Konfirmasi ulang when a declaration changed since this org activated it, Hapus, the delivery log (attempts, codes, the body sent, the scrubbed answer, Kirim ulang) and a Python
  verification snippet. Demo mode simulates two subscriptions and a receiver. Adapter: `api.webhooks / createWebhook /
  patchWebhook / deleteWebhook / rotateWebhookSecret / testWebhook / webhookDeliveries / webhookDelivery /
  redeliverWebhook`.
- **Organisasi & member** (`#/orgs/<id>`): plan from `features.rk` (with `extends`), limit usage bars, capabilities,
  `config.rk` defaults, members with roles and 2FA.
- **Masuk dengan SSO** (`#/sso`, owner; contract 0096): the SP values to give the identity provider (entityID, ACS
  URL, metadata URL, certificate, each with Salin), provider metadata by URL, pasted XML or file, the provider fields,
  attribute names, group → role rows, e-mail domains, "Buat anggota otomatis", "Peran bawaan SCIM", "Aktifkan" and
  "Wajibkan SSO" (owners keep their password as the way in), "Coba masuk", "Hubungkan akun SSO saya", and **Token SCIM**
  (base URL, create with the value shown once, list, revoke). When the kernel regenerated the SP key pair (an
  organisation restored from its archive) a "Sertifikat SP berubah" notice asks the owner to update the provider and
  confirm ("Sudah diperbarui di penyedia", `POST /api/v1/sso/sp-key/ack`). Demo mode keeps the settings in memory.
- **Tampilan**: resolved theme tokens (light + dark swatches, overridden tokens marked, derived dark values noted),
  layout settings and a shell preview painted with the theme's tokens.
- **Profil permintaan** (`#/profiler`, `#/profiler/<id>`, `#/profiler/<id>/<request>`; Lapis 0–2, contract 0155): owner
  only. Start a recording (5 to 30 minutes) or stop the running one; per recording the routes (count, average, p95,
  slowest, SQL per request), the statements with the most total time across requests, and the requests (sort by
  slowest, statement time or newest; filter by route). A request's drawer shows the share of time in the database, the
  statements that ran more than once (the N+1 sign) and every kept statement in order with the slowest marked.
- **Audit log**: filter by kind, actor, organisation; paginated.
- **Sampah** (`#/sampah`, Lapis 4, contract 0104): deleted records waiting in the restore bin, newest first, with who deleted each, when, and when it is purged. A row opens the entry in the app (`/app/#/sampah/<model>/<uid>`), where it is restored or purged; demo mode shows two sample entries.

Demo mode adds a role switch (Pemilik / Manajer sales) in the side panel to show the owner-only rule.

## Demo data

`build_demo.py` reads `rangka-apps/apps/*`, `rangka-apps/sites/kopi-senja/*`, `rangka-connectors/*` with
`tools/rkfile.py`. Metadata and file texts are real. Change sets are computed: each op is applied to a copy, the
reference validator `tools/rangka_validate.py` runs on the copy (the "delete deal.source" change set really fails with
`unknown_field`), and before/after texts become the preview diff. Status numbers, schedules' run times (computed from
the real cron expressions), jobs, audit entries, orgs and members are simulated. Timestamps are rebased onto the
viewer's clock. The demo backend implements every transition, applies/reverts file texts and metadata, writes audit
entries, and emits `record` / `job` / `changeset` events every 3.5 s.

## Test

```sh
npm pack react@18.3.1 react-dom@18.3.1 && for f in *.tgz; do tar xzf $f; done   # in a temp dir
python3 test_console.py --react-dir <dir with react(-dom).production.min.js> [--shots <dir>]
python3 test_live.py --react-dir <same dir> [--shots <dir>]      # optional, needs Go + PostgreSQL 16
```

## Contract (v0.1)

The adapter follows `docs/contracts.md` "Kernel v0 additions" and "v0.1 decisions": `/meta` with `flows`, `roles`,
`connectors`, `site{config, features, themes, layouts, system}`, `installed`, models carrying `app` and `overlay`;
`GET /files` and `GET /files/{path}` (falling back to the `/files/meta` aliases); `/system/status` with `deploy`,
`schema_version`, `connectors[]`, `auth.clients[]` objects; change sets with `created_at`/`updated_at`,
`preview.files[{path, before, after}]` and validator items `{level, file, pos, path, code, message}`; approve only from
`previewed`, high risk owner-only (403 `owner_required` is shown as such); audit `?kind=&actor=&org=`; errors
`{error:{code,message}}` and 422 `{errors, warnings}`. Theme dark values use decision 12 (`api.js` `deriveDark` is a
port of `rangka_validate.derive_dark` and matches it). Status numbers the kernel does not report (cache memory,
secrets, audit counts …) show as "Tidak dilaporkan" or "—".

The demo has one simulated, already-applied overlay (`custom/customer.rk`, change set `cs_ai5ig3wq`), generated by
`build_demo.py` and never written to the site. The Rangka AI demo change set "Tambah nomor PO di faktur" creates
`custom/sales_invoice.rk`; nothing under `apps/` changes.
