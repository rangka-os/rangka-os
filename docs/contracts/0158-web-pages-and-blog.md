# 0158 Web pages and a blog: `page` portal pages, blocks, posts, sitemap

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (schema 0.5 and both validators,
store, kernel routes, `web/portal/web.js`, web app Halaman publik) · Affects: rangka-apps (a module may ship a `page`;
none has to), rangka-cloud (nothing new: the `/p/` per-visitor bucket of 0109 §6 covers the new paths) · Builds on:
0073 (portal pages, §2 exposure, §6 limits), 0109 (open links, §1 addresses and `index`, §4 `intake`, §5 abuse limits,
§7 Halaman publik), 0129 (site portal pages and change sets, the form builder), 0130 (opening hours), 0015 (Ubah and
live preview), 0072 (maps), 0111 §3 (the Markdown subset) · Issue: rangka-os/rangka-os#389 (part of #338)

## Context

- A small business wants one page that says who it is, its hours, its menu and a WhatsApp button, and a few posts
  ("Menu baru bulan ini", "Libur Lebaran"). Today it pays for a separate site builder and types its menu twice.
- The kernel already serves public pages from a fixed address (0109): a catalogue with an order basket, an intake form,
  a booking page. Each is a JavaScript shell that reads `…/data`. None of them is a page a search engine reads, and none
  carries text, pictures or a map the business writes.
- 0129 lets a business make its own `intake` page as a site file written by a change set from Halaman publik. A web page
  is the same kind of thing: one file the business edits, nothing public until the owner switches its address on.

## Decision

A new portal page type, **`page`**: a page of blocks (Markdown text, hero, gallery, a menu read from a catalogue, a
map, contact) with its search and link-preview text, rendered by the kernel as **plain HTML on the server**, cacheable,
with no application script. A `page` may also be a **blog**: posts the business writes in the app, with categories, each
at its own address. Pages are site files written by change sets from Halaman publik (the Ubah path of 0015 and 0129);
posts and pictures are rows the business writes directly.

### 1. The page file

```yaml
# site portal/beranda.rk (written by Halaman publik › Buat halaman web)
type: page
label: {id: Beranda}                      # the page's name in menus and titles
home: true                                # optional: /p/<org> opens this page (one page per site)
nav: 1                                    # optional 1..99: listed in the header menu of every web page, in this order
seo:                                      # optional
  title: {id: Kopi Senja, kopi dan roti di Bandung}      # at most 70 characters; default "<label> · <org name>"
  description: {id: Kopi susu gula aren dan roti hangat.} # at most 160; default the first text block's first line
  image: wm_3f9a…                         # optional og:image; default the hero image, else the org's logo
blocks:                                   # 1 to 30, shown in this order
  - type: hero
    title: {id: Kopi Senja}               # at most 100
    text: {id: Buka setiap hari dari jam 7 pagi.}   # optional, at most 300
    image: wm_3f9a…                       # optional
    button: {label: {id: Pesan lewat WhatsApp}, href: "https://wa.me/6281234567890"}   # or {label, page: katalog}
  - type: text
    markdown: {id: "# Tentang kami\nKami menyangrai sendiri…"}   # at most 20000, the Markdown subset of 0111 §3
  - type: gallery
    title: {id: Suasana}                  # optional
    images: [{src: wm_3f9a…, alt: {id: Ruang depan}}]   # 1 to 24
  - type: menu
    title: {id: Menu}                     # optional
    catalogue: katalog                    # a catalogue page (0109 §3); its menu slot says what is shown
    at: blok-m                            # an anchored catalogue's address slug; not allowed on an unanchored one
    limit: 60                             # optional 1 to 200, default 60
  - type: map
    lat: -6.9147
    lng: 107.6098
    zoom: 16                              # optional 3 to 19, default 16
    label: {id: Kopi Senja}               # optional
    address: {id: "Jl. Senja No. 1, Bandung"}   # optional
  - type: contact
    title: {id: Hubungi kami}             # optional
    form: kontak                          # optional: an intake page (0109 §4) whose form is shown here
    whatsapp: "+6281234567890"            # optional
    phone: "+62 22 000 0000"              # optional
    email: halo@kopisenja.test            # optional
    address: {id: "Jl. Senja No. 1, Bandung"}   # optional
    hours: {mon: ["07:00-21:00"], sat: ["08:00-22:00"]}   # optional, the shape of 0130 §1; a day left out is closed
  - type: posts
    blog: kabar                           # a page with a `blog` slot
    category: promo                       # optional: one of its categories
    limit: 3                              # default 3; shows at most 12
blog:                                     # optional: this page lists posts, newest first
  categories: [{value: promo, label: {id: Promo}}, {value: kabar, label: {id: Kabar}}]   # 0 to 30
  per_page: 10                            # 1 to 50, default 10
share: [kasir]                            # optional: who may switch the address on and write posts, besides the owner
```

- **Slots.** `blocks` is required (`portal_slot_missing`); `home`, `nav`, `seo`, `blocks` and `blog` are slots of a
  `page` only. A `page` has no `model` and takes none of the other page types' slots (`portal_slot_unused`), so it
  writes nothing and reads only what its blocks name.
- **Blocks** have a closed set of keys per type. A key of another type is `web_block_unused`; a missing one is
  `web_block_missing` (hero: `title`; text: `markdown`; gallery: `images`; menu: `catalogue`, and `at` for an anchored
  catalogue; map: `lat` and `lng`; contact: at least one of `form`, `whatsapp`, `phone`, `email`, `address`, `hours`;
  posts: `blog`). A block type outside the set is a `schema` error.
- **Names of other pages** (`web_page_ref`): `menu.catalogue` must be a `catalogue`, `contact.form` an `intake`,
  `posts.blog` and `button.page` a `page` (the former with `blog`), all of this site; `at` on an unanchored catalogue is
  `web_block_unused`. A `posts.category` that is not a category of that blog is `web_category`, so is a category value
  given twice.
- **Pictures** are a media id `wm_` + 32 hex (§4) or an absolute `https://` address. **Links** (`button.href`) are
  `https://`, `http://`, `mailto:` or `tel:` (`web_link`); a link to another page of the business is `button.page`.
  `whatsapp` and `phone` are phone numbers as 0109 §2 normalises them (`web_link` when they cannot be).
- **Hours** follow 0130 §1's windows (`web_hours`: not `HH:MM-HH:MM` ending after it starts, or overlapping windows).
- **`home`** may be true on one page (`web_home_twice` on every other one).
- **Site and module pages.** A site may hold `type: page` files beside its intake forms: 0129's `portal_site_type` now
  allows `intake` and `page` (a site page still replaces only a unit page of its own type). A module may ship a `page`
  too; the site's copy of the same name replaces it, so a business edits the module's page without a fork.

### 2. Addresses and what a visitor gets

An open link (0109 §1) of a `page`: the owner or a `share` role switches it on in Halaman publik; nothing is public
before. All addresses are on the business host, under `/p/` like every portal page:

| Address | Answer |
| --- | --- |
| `GET /p/<org>` (and `/p/<org>/`) | the `home` page, when it is switched on; else 404 |
| `GET /p/<org>/<page>` | the page; a blog lists its posts after the blocks, `?kategori=<value>` and `?hal=<n>` filter and page them |
| `GET /p/<org>/<page>/@<slug>` | one published post of a blog page |
| `GET /p/<org>/-/<media id>` | a picture (§4) |
| `GET /p/<org>/sitemap.xml` | every switched-on page, the home address, and the published posts (at most 5000) with `lastmod` |
| `GET /robots.txt` | allows `/p/`, disallows the rest of the host, and names the sitemap of every organisation with a switched-on page |

- **HTML on the server.** The answer is one HTML document with its CSS inline (a hash in the CSP, no inline script).
  The only script is `/portal/web.js` (deferred, a few kilobytes), loaded only when the page has a contact form or a
  map. Text goes through the HTML escaper; Markdown goes through the kernel's subset renderer (0111 §3), which escapes
  every character before it adds its own tags and keeps only `http`, `https` and `mailto` links. No value a business or
  a visitor types ever reaches the page as markup or as a URL scheme the renderer did not choose.
- **Search and link previews.** `<title>`, `description`, `og:title`, `og:description`, `og:type`, `og:image`,
  `twitter:card`; a post adds `article:published_time` and a JSON-LD `BlogPosting`. A `canonical` link and `og:url`
  are written when the kernel has a configured public address (`auth.issuer`), never from the request's `Host` (a
  cached page must not carry a forged host). `X-Robots-Tag: index, follow`: a web page is made to be found.
- **Caching.** `Cache-Control: public, max-age=60, stale-while-revalidate=600` and an `ETag` (a `304` on a match):
  nothing in the page depends on who asks. Gzip when the browser asks for it (`Vary: Accept-Encoding`, its own ETag). A picture is `public, max-age=31536000, immutable` (its id names its
  bytes). Without a configured public address the sitemap and robots answer `no-cache`, since they then carry the
  request's host.
- **Closed and unknown.** A page switched off answers `410` with a small HTML page naming the business (0109 §1); an
  unknown org, page, post or picture `404`; both `noindex`. A post that is a draft is a `404`.
- **Header and footer.** The org's name (and its letterhead logo, at `/p/<org>/<page>/logo`, now served for a switched
  on `page` too), the `nav` pages that are switched on, in order; the footer has the name and the letterhead address.
- **Views** count every GET of the page (not HEAD, not a `304`), on the open link as 0109; the audit's `portal.view`
  stays throttled per link. A cached copy served by a proxy is not counted.
- **Rate limits.** Pages, posts, sitemap and robots take the portal bucket per address (0073 §6, 1/s, burst 30).
  Pictures take their own bucket per address (`pm:`, 5/s, burst 60) so a gallery never starves its page.

### 3. Blocks as a visitor sees them

- **hero**: a heading (`h1`), the text, the button, the picture (eager, `fetchpriority=high`, a fixed 16:9 box so
  nothing moves when it arrives).
- **text**: the Markdown subset; headings start at `h2`.
- **gallery**: square tiles, lazy-loaded, each with its `alt`.
- **menu**: the rows of the catalogue's menu slot exactly as 0109 §3 reads them (the catalogue's model, filter, title,
  price, group, sold out, description; read as the catalogue's own open-link actor, so its rules and row scope apply),
  grouped, with prices in the org's currency and "Habis" for a sold-out row. Nothing else of a row leaves the kernel:
  no field the catalogue does not list, so a hidden, masked or personal field is never on a web page (0073 §2 is
  checked when the catalogue validates). When the catalogue's address is switched on, the block ends with "Pesan
  sekarang" to it. A catalogue switched off, or an anchor slug that is unknown or switched off, shows no rows.
- **map**: the address and coordinates as text with "Buka di peta" (an OpenStreetMap link), and a "Tampilkan peta"
  button. The map itself (Leaflet from `/app/vendor`, tiles from system.rk `maps`, 0072) loads only when pressed: the
  page makes no third-party request on its own, and the CSP's `img-src` names only the configured tile origins.
- **contact**: WhatsApp (`https://wa.me/<digits>`), a phone link, an e-mail link, the address, opening hours per day
  in the org's words ("Senin 07.00–21.00", "Minggu tutup"), and the `form`'s fields rendered as a plain HTML form.
  The form posts to the intake page's own `POST /p/<org>/<form>/submit` (0109 §4): its form token (fetched from the
  intake's `…/data` when the visitor first touches the form, so the cached page holds none), honeypot, `Idempotency-Key`,
  the per-address bucket, the daily cap, consent and notices all apply unchanged. The form is shown only while the
  intake page's address is switched on, not for an anchored form (it has one address per record), and not when it
  requires attachments (the block then links to the form).
- **posts**: the newest published posts of the blog (title, date, summary, cover), each linking to its address.

### 4. Posts and pictures

- **Posts** live in `rk_web_posts` (org, page, slug, title, summary, body, category, cover, status, published_at,
  created/updated by and at), row-level security per org like `rk_comments`, in every backup.
  - A post is `draft` or `published`. Publishing sets `published_at` once (a later unpublish and republish keeps it).
  - `slug` is `[a-z0-9]+(-[a-z0-9]+)*`, at most 80, unique per (org, page); it defaults to the title slugified. It may
    change while the post is a draft and is fixed once the post has been published, so a shared post link never breaks.
  - Limits: title 120 characters, summary 300, body 50,000 (the Markdown subset), category one of the page's, cover a
    picture as §1; 2,000 posts per blog page.
- **Pictures** live in `rk_web_media` (id `wm_` + 32 hex, org, content type, size, width, height, the bytes, created by
  and at), row-level security per org, in every backup. JPEG, PNG or WebP by sniffed type, at most 1 MB and 4000 px a
  side, 500 per org. The app shrinks a photo to at most 1600 px before it uploads, so a phone picture fits. A picture
  is public by design: anyone who has its address sees it, and nothing else of the org is reachable from it.
  - A page file is the site's; a picture is an org's. In an installation with several orgs, a page shows a `wm_`
    picture only on the pages of the org that uploaded it (another org's page leaves the image out).
- **Member routes** (session or token; refusals as JSON):

  | Route | Who | Answer |
  | --- | --- | --- |
  | `GET /api/v1/web/posts?page=` | may share the page | `{data: [post…]}` newest first, every status |
  | `POST /api/v1/web/posts` `{page, title, slug?, summary?, body?, category?, cover?, status?}` | may share the page | `201` the post |
  | `GET`, `PATCH`, `DELETE /api/v1/web/posts/{id}` | may share its page | the post; `204` on delete |
  | `GET /api/v1/web/media` | may share a `page`, or may propose change sets | `{data: [{id, url, content_type, size, width, height, created_at}]}` |
  | `POST /api/v1/web/media` (multipart `file`) | as above | `201 {id, url, width, height, …}` |
  | `DELETE /api/v1/web/media/{id}` | as above | `204` |
  | `POST /api/v1/web/preview` `{name?, page: <the page file as JSON>, post?}` | as above | `text/html`: the page as it would render, nothing saved |

  Refusals: `400 web_post_title`, `web_post_slug`, `web_post_category`, `web_post_text`, `web_image`, `409
  web_post_slug_taken`, `409 web_post_slug_fixed`, `413 web_media_too_large`, `415 web_media_type`, `409
  web_media_full`, `404 web_page_unknown` (not a `page`, or no blog for posts), `403 portal_share_forbidden`.
  Audit: `web.post.create`, `web.post.update`, `web.post.publish`, `web.post.unpublish`, `web.post.delete`,
  `web.media.upload`, `web.media.delete` (target `web_post/<id>` or `web_media/<id>`; never the body).
- **Preview** renders the draft file through the validators' rules for blocks (a broken draft answers `422
  web_preview` with the first problem) and the same renderer as the public page, for the caller's org, with `noindex`
  and links disabled. It reads the catalogue's menu as the caller.

### 5. The app: Halaman publik › Halaman web (Ubah)

- Halaman publik (0109 §7) lists `page` pages as "Halaman web", with the address switch, views and QR like every open
  page. The home page is marked "Beranda".
- **Buat halaman web / Ubah halaman** for a member who may propose change sets (the Ubah gate of 0015): a drawer with
  the page's name, "Jadikan beranda", "Tampil di menu", the search text, and the blocks: add one of the seven types,
  move up and down, remove, and edit each one's keys (pictures from "Pilih gambar", which uploads and lists the org's
  pictures; a catalogue, form or blog from the site's pages of that type). "Pratinjau" shows the page as it would
  render (§4 preview) beside the editor on a wide screen and over it on a phone. "Simpan" proposes one change set
  (`portal/<name>.rk`, created or patched) exactly as the form builder does (0129 §6): applied at once when it is low
  risk and the member may approve, else waiting in Persetujuan › Sistem.
- **Tulisan** on a blog page's row, for a member who may share it: the posts newest first with their status; "Tulis"
  and each post open an editor (title, category, summary, cover, the Markdown body with "Pratinjau", "Simpan draf",
  "Terbitkan" / "Tarik dari blog", "Hapus" after a confirm).
- **Risk** of a page change set: **low** while its `share` is empty or only `owner`, whether the file is new or edited
  (a page writes no record and reads only what a catalogue already publishes; nothing is public until the owner
  switches it on), **medium** when it names other `share` roles (they may switch it on and publish posts), **high** for a
  delete, as every delete. A site `intake` form keeps 0129's rule (an edit is medium).

## Validation

Both validators (Go and `tools/rangka_validate.py`) report the same codes; output is byte-identical (`make
compare-python`). New codes:

| Code | Level | When |
| --- | --- | --- |
| `web_block_missing` | error | a block lacks a key its type needs (§1) |
| `web_block_unused` | error | a block has a key of another type, or `at` on an unanchored catalogue |
| `web_page_ref` | error | `menu.catalogue`, `contact.form`, `posts.blog` or `button.page` does not name a page of the right type |
| `web_category` | error | a blog category value given twice, or `posts.category` not a category of its blog |
| `web_link` | error | `button.href` not http(s), mailto or tel; `whatsapp` or `phone` not a phone number |
| `web_hours` | error | a contact `hours` window is not `HH:MM-HH:MM` ending after it starts, or windows of a day overlap |
| `web_home_twice` | error | `home: true` on more than one page |
| `portal_site_type` (existing) | error | a site page that is neither `intake` nor `page`, or that replaces a unit page of another type |
| `portal_slot_missing` / `portal_slot_unused` (existing) | error | a `page` without `blocks`; `model` or another type's slot on a `page`; `home`, `nav`, `seo`, `blocks`, `blog` on another type |
| `schema` (existing) | error | a block type outside the set, a picture that is neither `wm_…` nor `https://…`, lengths and counts of §1 |

## Decisions

Made while writing and building this contract, with the option most consistent with the existing ones:

1. **A portal page type, not a new file kind.** `page` sits beside `catalogue` and `intake` in `portal/`, uses their open
   links, switch, views, QR, share roles, site override and change sets, and keeps every public address under `/p/`.
2. **Server-rendered HTML, not the portal shell.** The other types are interactive and render in the browser; a web page
   is read, by people on slow phones and by crawlers and link previews that run no script. One document with inline CSS
   is the fastest first paint and needs no JSON round trip; the portal shell would also have needed every value twice.
3. **Pages are files, posts are rows.** A page's blocks change rarely and are the business's design, so they go through
   change sets like every other site file (and can be reviewed, approved and reverted). Posts are content written often
   by staff with a `share` role; a change set per post would flood Persetujuan. Pictures follow posts.
4. **Who writes posts: the page's sharers.** The same people who may switch the page's address on (owner or `share`)
   may publish on it. Editing the page itself needs the Ubah right (propose), like a form.
5. **Pictures in the database, not the files store.** At most 1 MB each and 500 per org, in a table with row-level
   security that every backup already carries; no blob reference counting across tables, no S3 dependency for a public
   picture, and an id that is the only way in. The app shrinks photos before upload, which is also what makes the page
   fast.
6. **The menu block reuses the catalogue's menu**, not its own model and fields: the business keeps one menu, the
   exposure rules of 0073 §2 are checked once (on the catalogue), and "Pesan sekarang" leads to the same basket.
7. **The contact form posts to the intake page**, not to a new route: one set of abuse limits, consent, notices and
   audit (0109 §5, 0129). The form token is fetched on first touch, so the cached page holds no per-visitor secret.
8. **The map loads on a press.** No tile request leaves the visitor's browser until they ask for the map; the address and
   an OpenStreetMap link are there without it. It also keeps the page's first load free of the map's 150 KB.
9. **Indexable by default.** A web page exists to be found; `index` stays a catalogue's own switch (0109) and does not
   apply here. Closed, unknown and preview answers are `noindex`.
10. **Canonical only from the configured public address**, as 0109 does for `og:image`: a shared cache must never hold a
    page that points crawlers at a host an attacker typed.
11. **Slugs fixed once published**, as open-link slugs are never reused (0109): a post link shared in a chat keeps
    working.
12. **Pages speak Indonesian**, as every public portal page (0125): dates, days and the few fixed words ("Pesan
    sekarang", "Habis", "Tutup") are Indonesian; the business's own text is whatever it writes.
13. **Categories live in the page file**, not in a table: a blog has a handful, they shape the page, and changing them is
    a page edit; posts store the value.
14. **A page edit is low risk** (unlike a form edit, 0129 §1): a form writes records into a model, a page writes nothing
    and shows only blocks the validators checked, so the owner edits text and pictures in Ubah and sees them at once.
    Other `share` roles still make it medium, since they could publish.

## As built (16 Dec 2026)

- `meta/portal_web.go` parses the page slots, `meta/validate_portal_web.go` and `check_web_page` in
  `tools/rangka_validate.py` validate them (output byte-identical, both fixtures in `make compare-python`);
  `api/web_render.go` is the document and its CSS, `api/web_blocks.go` the blocks, `api/web_pages.go` the public routes,
  `api/web_posts.go` the member routes; `store/web.go` and the two tables in `system.sql`; `web/portal/web.js` the
  contact form and the map; `web/app/webpages.js` the editor and Tulisan.
- `portalShell` hands `GET /p/{org}/{page}[/{token}]` to the web renderer when `{page}` is a web page or `-` (a
  picture); every other page keeps its shell. `/p/{org}/{page}/data` of a web page is a plain 404.
- The menu block reads the catalogue through `portalMenu`, the same code the catalogue's own `/data` uses, as the
  catalogue's open-link actor; the contact form's fields are the intake page's `portalIntakeShown` set, so a field an
  overlay made read-only leaves the web page's form too.
- The app's preview fetches the HTML and shows it in an `<iframe sandbox srcdoc>`: no script runs and the app's own
  CSP (images from the kernel and the map tiles) applies, so an `https` picture of another host shows in the public page
  but not in the preview.
- `GET /api/v1/portal` items of a web page carry `home` and `blog` (`{categories, per_page}` or null) for Halaman publik.
- **Performance (acceptance).** `web/portal/perf_web.py` (Lighthouse 13.6.0, default mobile preset: simulated slow 4G,
  4x CPU, Moto G Power viewport) on the demo home page of `testdata/web-pages` with a 1280 × 720 JPEG hero, twelve menu
  rows, a map, the contact form and three posts. Last batch, with gzip: **performance 93** (median of five runs: 31, 95,
  93, 94, 82), FCP 0.62 s, LCP 1.2 s, TBT 33 ms, CLS 0, 65 KB transferred. Earlier batches without gzip gave medians of
  89 to 91 (74 KB). The host is a 4-core machine shared with other test runs (load average 10 to 32): the first run of
  every batch is CPU-starved (31 to 57, with TBT over 1.4 s on a page that runs no script at load), and Speed Index,
  which Lighthouse takes from the observed filmstrip, swings with the load (the observed first paint of a 20 KB page
  from localhost was 4 to 12 s), so one batch in four also ended without a result when Chrome timed out. The same page
  under Playwright/CDP with the same throttling (412 × 823, 150 ms RTT, 1.6 Mbps, CPU 4x): FCP 0.22 s, LCP 0.65 s,
  TBT 0, CLS 0, 74 KB in 4 requests. The page has no render-blocking request and no script on load.
- The e2e scenario `web_page` (`web/portal/test_portal.py`) and `test_web_page_builder` (`web/app/test_app.py`, 400
  and 1280 px) pass; so do the node tests (`web/portal/test/web.test.js`, `web/app/test/webpages.test.js`).

## Limits

30 blocks a page, 24 pictures a gallery, 200 menu rows, 12 posts in a `posts` block, 20,000 characters of Markdown in a
text block; 30 categories, 50 posts a page of a blog, 2,000 posts a blog; post title 120, summary 300, body 50,000;
pictures 1 MB, 4000 px, 500 per org; sitemap 5000 posts.

## Consequences

- A business puts `/p/<org>` in its Instagram bio and Google Maps listing: hours, menu (the same rows its catalogue
  sells), a WhatsApp button, a map and a contact form, without a second tool.
- Search engines get a sitemap and plain HTML; a link pasted in WhatsApp shows the title, text and picture.
- The kernel now serves HTML a shared cache may keep for a minute; everything in it is declared public by the business.

## Tests

- **Validators (Go and Python, byte-identical):** `kernel/testdata/web-pages` validates clean (a home page with every
  block, a blog, a module page replaced by the site); `kernel/testdata/broken-web-pages` has every code above (golden
  `broken-web-pages.expected.txt`); both in `make compare-python`.
- **Unit (Go):** the renderer escapes every business value (script, attribute and URL injection through labels,
  Markdown, alt text, links, phone numbers), the hours text, prices, the sitemap XML, the ETag and the CSP hash.
- **Server (Postgres):** nothing public before the switch; page, home, post, category, paging, sitemap and robots;
  closed `410`, draft `404`, `304` on the ETag; caching headers; the menu block shows only the catalogue's menu fields
  (a personal field and a hidden field of the item model never appear); the contact form posts through the intake page
  with its token, and its bucket and cap apply; posts CRUD with every refusal and the share gate; media upload (types,
  size, count), serving and other-org isolation; preview; site page replacing a module page; change set risk.
- **Store:** `rk_web_posts` and `rk_web_media` under row-level security and in the org backup.
- **Web:** node tests of `web.js` (the form body, the hours) and of the app's page editor helpers (`webpages.test.js`);
  Playwright at phone width: the owner builds a page in Halaman publik, switches it on, writes and publishes a post, and
  a visitor opens the page, the post and sends the contact form.
- **Performance:** `web/portal/perf_web.py` serves the demo page of `testdata/web-pages` and measures it with Lighthouse's
  mobile preset, or Playwright/CDP under the same throttling when no Lighthouse is found (As built records the numbers).
