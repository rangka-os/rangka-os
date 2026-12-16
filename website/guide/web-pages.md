# Web pages and a blog

A web page is a page of blocks the business writes itself: a cover with a WhatsApp button, some text, photos, the
menu it already sells in its catalogue, a map, opening hours and a contact form. A page may also be a blog whose posts
staff write in the app. The kernel serves it as plain HTML on the business's own address, fast on a cheap phone and
readable by search engines and link previews. The rules are in
[contract 0158](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0158-web-pages-and-blog.md); this page
is the short version.

## Make one in the app

**Pengaturan › Halaman publik › Buat halaman web** (for a member who may propose changes, the Ubah right) asks for a
name, whether it is the home page and sits in the top menu, the text search engines show, and the blocks: add, move,
remove and fill each one. Pictures are uploaded from "Pilih gambar" (a photo is shrunk to 1600 px first) or given as
an `https` address. "Pratinjau" shows the page exactly as the kernel will serve it. "Simpan" proposes one change set
that writes `portal/<name>.rk` in the site; a page that only the owner may share is low risk, new or edited, and
applies at once for someone who may approve.

A saved page is closed. The owner switches its address on in the same screen. The home page then opens at
`/p/<org>`, every page at `/p/<org>/<page>`.

**Tulisan** on a blog page's row lists its posts. "Tulis" opens the editor: title, category, summary, cover picture
and the text in Markdown, "Pratinjau", "Simpan draf" and "Terbitkan". A published post opens at
`/p/<org>/<page>/@<slug>`; its address is fixed from then on. Anyone the page's `share` names (and the owner) may write
posts.

## The file

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json
type: page
label: {id: Beranda}
home: true                        # /p/<org> opens this page
nav: 1                            # in the header menu, first
seo:
  title: {id: "Kopi Senja, kopi dan roti di Bandung"}
  description: {id: Kopi susu gula aren dan roti hangat setiap pagi.}
blocks:
  - type: hero
    title: {id: Kopi Senja}
    text: {id: Buka setiap hari dari jam 7 pagi.}
    image: wm_3f9a…               # a picture uploaded in the app, or an https address
    button: {label: {id: Pesan lewat WhatsApp}, href: "https://wa.me/6281234567890"}
  - type: text
    markdown: {id: "# Tentang kami\nKami menyangrai sendiri setiap **Senin**."}
  - type: menu
    catalogue: katalog            # a catalogue page: its menu slot says what shows
  - type: map
    lat: -6.9147
    lng: 107.6098
    address: {id: "Jl. Senja No. 1, Bandung"}
  - type: contact
    form: kontak                  # an intake page: its form is shown here and posts to it
    whatsapp: "0812 3456 7890"
    hours: {mon: ["07:00-21:00"], sat: ["08:00-22:00"]}
  - type: posts
    blog: kabar                   # a page with a blog
    limit: 3
```

A blog page adds `blog: {categories: [{value: promo, label: {id: Promo}}], per_page: 10}`.

## What a visitor gets, and what never leaves

- One HTML document with its CSS inline and no application script; `/portal/web.js` (a few kilobytes) is loaded only
  for a contact form or a map. The map itself loads when the visitor presses "Tampilkan peta", so no tile server sees a
  visitor who did not ask.
- The menu block shows exactly what the catalogue shows (name, price, group, sold out, description); a hidden,
  masked or personal field of the item never reaches a web page. The contact form sends through the intake page, with
  its form token, honeypot, rate limits, daily cap, consent and notices.
- Every text the business types is escaped; Markdown keeps only `http`, `https` and `mailto` links.
- `GET /p/<org>/sitemap.xml` lists the switched-on pages and published posts; `/robots.txt` points crawlers at it.
  Pages are cacheable for a minute (`ETag`, `304`); pictures for a year.

## Speed

`web/portal/perf_web.py` serves the fixture's demo page with a hero photo, a twelve-row menu, a map, a contact form and
three posts, and runs Lighthouse's mobile preset against it. See the contract's "As built" for the score.
