/* Rangka end-user app: Halaman publik › Halaman web (contract 0158 §5).
 *
 * RangkaApp.WebPageBuilder: Buat halaman web / Ubah halaman, for a member who may propose change sets (the Ubah gate of
 * contract 0015): the page's name, home and menu place, its search text, and its blocks (hero, text, gallery, menu,
 * map, contact, posts), moved, removed and edited in place, with Pratinjau (the kernel's own rendering of the draft,
 * POST /api/v1/web/preview, in a sandboxed frame). Simpan proposes one change set (portal/<name>.rk), applied at once when
 * it is low risk and the member may approve, as the form builder does (contract 0129 §6).
 *
 * RangkaApp.WebPostsDrawer: Tulisan of a blog page, for a member who may share it: the posts newest first, and an editor
 * (title, category, summary, cover picture, the Markdown body, Pratinjau, Simpan draf, Terbitkan, Tarik dari blog, Hapus).
 *
 * RangkaApp.WebImageField: a picture of the org (GET/POST /api/v1/web/media; a photo is shrunk to 1600 px before upload)
 * or an https address.
 *
 * Pure helpers (test/webpages.test.js): webBlockNew, webPageDraft, webSpecFromFile, webPageKeys, webPageProblem,
 * opsWebPage, webName, hoursText, hoursFromText, shrinkSize, webPostProblem.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); }

  var RA = global.RangkaApp = global.RangkaApp || {};
  var SCHEMA_HEAD = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json\n";
  var DAYS = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];
  var MEDIA_RE = /^wm_[0-9a-f]{32}$/;
  var WINDOW_RE = /^([01][0-9]|2[0-3]):[0-5][0-9]-(([01][0-9]|2[0-3]):[0-5][0-9]|24:00)$/;
  var TEXT_KEYS = { title: 1, text: 1, markdown: 1, label: 1, address: 1 }; // block keys that are {id: …} texts
  var BLOCK_KEYS = { hero: ["title", "text", "image", "button"], text: ["markdown"], gallery: ["title", "images"], menu: ["title", "catalogue", "at", "limit"],
    map: ["lat", "lng", "zoom", "label", "address"], contact: ["title", "form", "whatsapp", "phone", "email", "address", "hours"], posts: ["title", "blog", "category", "limit"] };
  var BLOCK_TYPES = ["hero", "text", "gallery", "menu", "map", "contact", "posts"];

  function lbl(v) { return v && typeof v === "object" ? (v.id || v.en || "") : (v == null ? "" : String(v)); }
  function trim(v) { return String(v == null ? "" : v).trim(); }
  function clone(v) { return v === undefined ? undefined : JSON.parse(JSON.stringify(v)); }

  /** "07:00-21:00, 13:00-22:00" from a day's windows, and back (spaces and "–" allowed; "" is closed). */
  function hoursText(list) { return (list || []).join(", "); }
  function hoursFromText(s) {
    return trim(s) ? trim(s).split(/\s*,\s*/).map(function (w) { return w.replace(/\s+/g, "").replace(/[–—]/g, "-").replace(/\./g, ":"); }).filter(Boolean) : [];
  }

  /** A new block of a type with the keys the editor shows. */
  function webBlockNew(type) {
    switch (type) {
      case "hero": return { type: type, title: "", text: "", image: "", button: { label: "", href: "", page: "" } };
      case "text": return { type: type, markdown: "" };
      case "gallery": return { type: type, title: "", images: [] };
      case "menu": return { type: type, title: "", catalogue: "", at: "", limit: "" };
      case "map": return { type: type, lat: "", lng: "", zoom: "", label: "", address: "" };
      case "contact": return { type: type, title: T("Hubungi kami"), form: "", whatsapp: "", phone: "", email: "", address: "", hours: {} };
      case "posts": return { type: type, title: T("Kabar terbaru"), blog: "", category: "", limit: "" };
    }
    return { type: type };
  }

  /** A block of the file as the editor holds it: texts as strings, numbers as strings. */
  function blockFromFile(b) {
    b = b || {};
    var out = webBlockNew(b.type);
    (BLOCK_KEYS[b.type] || []).forEach(function (k) {
      if (!(k in b)) { if (TEXT_KEYS[k]) out[k] = ""; return; } // a file's block has no default title
      var v = b[k];
      if (TEXT_KEYS[k]) out[k] = lbl(v);
      else if (k === "button") out.button = { label: lbl(v && v.label), href: (v && v.href) || "", page: (v && v.page) || "" };
      else if (k === "images") out.images = (Array.isArray(v) ? v : []).map(function (im) { return { src: (im && im.src) || "", alt: lbl(im && im.alt) }; });
      else if (k === "hours") out.hours = clone(v) || {};
      else out[k] = v == null ? "" : String(v);
    });
    return out;
  }

  /** A block as the file keeps it: empties left out, texts as {id: …}, numbers as numbers. */
  function blockToFile(b) {
    var out = { type: b.type };
    (BLOCK_KEYS[b.type] || []).forEach(function (k) {
      var v = b[k];
      if (TEXT_KEYS[k]) { if (trim(v)) out[k] = { id: k === "markdown" ? String(v) : trim(v) }; return; }
      if (k === "button") {
        if (v && trim(v.label) && (trim(v.href) || trim(v.page))) {
          out.button = { label: { id: trim(v.label) } };
          if (trim(v.page)) out.button.page = trim(v.page); else out.button.href = trim(v.href);
        }
        return;
      }
      if (k === "images") {
        var ims = (v || []).filter(function (im) { return trim(im.src); }).map(function (im) { var o = { src: trim(im.src) }; if (trim(im.alt)) o.alt = { id: trim(im.alt) }; return o; });
        if (ims.length) out.images = ims;
        return;
      }
      if (k === "hours") {
        var hrs = {};
        DAYS.forEach(function (d) { if (v && v[d] && v[d].length) hrs[d] = v[d].slice(); });
        if (Object.keys(hrs).length) out.hours = hrs;
        return;
      }
      if (k === "lat" || k === "lng") { if (trim(v) !== "" && isFinite(Number(v))) out[k] = Number(v); return; }
      if (k === "zoom" || k === "limit") { if (trim(v) !== "" && /^\d+$/.test(trim(v))) out[k] = Number(v); return; }
      if (trim(v)) out[k] = trim(v);
    });
    return out;
  }

  /** A new page: an empty name, one hero to start from. */
  function webPageDraft(org) {
    var hero = webBlockNew("hero");
    hero.title = org || "";
    return { name: "", label: "", home: false, navOn: true, nav: "", seoTitle: "", seoDesc: "", seoImage: "", blocks: [hero], blogOn: false,
      categories: [], perPage: 10 };
  }

  /** The editor's state of a page file on disk. */
  function webSpecFromFile(name, d) {
    d = d || {};
    var seo = d.seo || {}, blog = d.blog;
    return { name: name, label: lbl(d.label), home: d.home === true, navOn: !!d.nav, nav: d.nav ? String(d.nav) : "", seoTitle: lbl(seo.title), seoDesc: lbl(seo.description),
      seoImage: seo.image || "", blocks: (Array.isArray(d.blocks) ? d.blocks : []).map(blockFromFile), blogOn: !!blog,
      categories: ((blog && blog.categories) || []).map(function (c) { return { value: (c && c.value) || "", label: lbl(c && c.label) }; }),
      perPage: (blog && blog.per_page) || 10 };
  }

  /** The keys of portal/<name>.rk the editor owns, from its state (empties left out). */
  function webPageKeys(spec) {
    var seo = {};
    if (trim(spec.seoTitle)) seo.title = { id: trim(spec.seoTitle) };
    if (trim(spec.seoDesc)) seo.description = { id: trim(spec.seoDesc) };
    if (trim(spec.seoImage)) seo.image = trim(spec.seoImage);
    var keys = { label: { id: trim(spec.label) }, home: spec.home ? true : undefined, nav: undefined, seo: Object.keys(seo).length ? seo : undefined,
      blocks: (spec.blocks || []).map(blockToFile), blog: undefined };
    if (spec.navOn) keys.nav = Number(spec.nav) >= 1 && Number(spec.nav) <= 99 ? Math.floor(Number(spec.nav)) : 1;
    if (spec.blogOn) {
      var blog = {};
      var cats = (spec.categories || []).filter(function (c) { return trim(c.value) || trim(c.label); }).map(function (c) {
        return { value: trim(c.value) || slugValue(c.label), label: { id: trim(c.label) || trim(c.value) } };
      });
      if (cats.length) blog.categories = cats;
      if (Number(spec.perPage) && Number(spec.perPage) !== 10) blog.per_page = Number(spec.perPage);
      keys.blog = blog;
    }
    return keys;
  }
  function slugValue(s) {
    var v = String(s || "");
    if (v.normalize) v = v.normalize("NFD").replace(/[̀-ͯ]/g, "");
    return v.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40) || "kategori";
  }

  /** The first thing that keeps the page from being saved, in the editor's words, or "". */
  function webPageProblem(spec) {
    if (!trim(spec.label)) return T("Isi nama halaman dulu.");
    var blocks = spec.blocks || [];
    if (!blocks.length) return T("Tambah paling sedikit satu blok.");
    if (blocks.length > 30) return T("Paling banyak 30 blok.");
    for (var i = 0; i < blocks.length; i++) {
      var b = blocks[i], n = i + 1;
      if (b.type === "hero" && !trim(b.title)) return T("Blok {n}: isi judul sampul.", { n: n });
      if (b.type === "hero" && b.button && trim(b.button.label) && !trim(b.button.href) && !trim(b.button.page)) return T("Blok {n}: tombol perlu tujuan.", { n: n });
      if (b.type === "hero" && b.button && trim(b.button.href) && !/^(https?:\/\/[^\s/@][^\s]*|mailto:[^\s]+@[^\s]+|tel:\+?[0-9]{6,15})$/i.test(trim(b.button.href))) return T("Blok {n}: tujuan tombol harus alamat https, mailto: atau tel:.", { n: n });
      if (b.type === "text" && !trim(b.markdown)) return T("Blok {n}: isi teksnya dulu.", { n: n });
      if (b.type === "gallery" && !(b.images || []).some(function (im) { return trim(im.src); })) return T("Blok {n}: pilih paling sedikit satu gambar.", { n: n });
      if (b.type === "gallery" && (b.images || []).length > 24) return T("Blok {n}: paling banyak 24 gambar.", { n: n });
      if (b.type === "menu" && !trim(b.catalogue)) return T("Blok {n}: pilih katalog.", { n: n });
      if (b.type === "map") {
        var lat = Number(b.lat), lng = Number(b.lng);
        if (trim(b.lat) === "" || trim(b.lng) === "" || !isFinite(lat) || !isFinite(lng) || Math.abs(lat) > 90 || Math.abs(lng) > 180) return T("Blok {n}: isi garis lintang dan bujur.", { n: n });
      }
      if (b.type === "contact") {
        var any = ["form", "whatsapp", "phone", "email", "address"].some(function (k) { return trim(b[k]); }) || DAYS.some(function (d) { return b.hours && b.hours[d] && b.hours[d].length; });
        if (!any) return T("Blok {n}: isi paling sedikit satu cara menghubungi.", { n: n });
        for (var d = 0; d < DAYS.length; d++) {
          var ws = (b.hours && b.hours[DAYS[d]]) || [];
          for (var j = 0; j < ws.length; j++) if (!WINDOW_RE.test(ws[j]) || ws[j].split("-")[1] <= ws[j].split("-")[0] && ws[j].split("-")[1] !== "24:00") return T("Blok {n}: jam buka ditulis seperti 07:00-21:00.", { n: n });
        }
        if (trim(b.email) && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(trim(b.email))) return T("Blok {n}: alamat email tidak valid.", { n: n });
      }
      if (b.type === "posts" && !trim(b.blog)) return T("Blok {n}: pilih blog.", { n: n });
    }
    if (spec.blogOn) {
      var seen = {};
      for (var c = 0; c < (spec.categories || []).length; c++) {
        var cat = spec.categories[c], v = trim(cat.value) || slugValue(cat.label);
        if (!trim(cat.label) && !trim(cat.value)) continue;
        if (!/^[a-z0-9_-]{1,40}$/.test(v)) return T("Kategori {v}: kode hanya huruf kecil, angka, - dan _.", { v: v });
        if (seen[v]) return T("Kategori {v} ditulis dua kali.", { v: v });
        seen[v] = true;
      }
    }
    return "";
  }

  /** The file name of a new page: the label as lower-case ASCII with underscores, _2, _3 on a clash. */
  function webName(label, taken) {
    var s = String(label || "");
    if (s.normalize) s = s.normalize("NFD").replace(/[̀-ͯ]/g, "");
    s = s.toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_+|_+$/g, "").slice(0, 40).replace(/_+$/, "");
    if (!s) s = "halaman";
    if (!/^[a-z]/.test(s)) s = "h_" + s;
    var used = {};
    (taken || []).forEach(function (n) { used[n] = true; });
    var out = s, i = 2;
    while (used[out]) out = s + "_" + (i++);
    return out;
  }

  var PAGE_KEYS = ["label", "home", "nav", "seo", "blocks", "blog"];
  function esc(k) { return "/" + String(k).replace(/~/g, "~0").replace(/\//g, "~1"); }
  function same(a, b) { return JSON.stringify(a) === JSON.stringify(b); }
  /** The change set of a page: a new portal/<name>.rk (create with its type, then a patch with the rest) or a patch of
   *  the existing file (add, replace, remove per key the editor owns; share and the rest stay as written). */
  function opsWebPage(spec, existing) {
    var path = "portal/" + spec.name + ".rk";
    var old = (existing && existing.parsed) || null;
    var keys = webPageKeys(spec);
    var patch = [];
    PAGE_KEYS.forEach(function (k) {
      var v = keys[k], had = !!old && Object.prototype.hasOwnProperty.call(old, k);
      if (v === undefined) { if (had) patch.push({ op: "remove", path: esc(k) }); return; }
      if (!had) patch.push({ op: "add", path: esc(k), value: v });
      else if (!same(old[k], v)) patch.push({ op: "replace", path: esc(k), value: v });
    });
    var ops = [];
    if (!old) ops.push({ op: "create", path: path, content: SCHEMA_HEAD + "type: page\n" });
    if (patch.length) ops.push({ op: "patch", path: path, patch: patch });
    return { title: (old ? "Ubah halaman web " : "Buat halaman web ") + (trim(spec.label) || spec.name), ops: ops };
  }

  /** The size a photo is shrunk to before upload: at most max px on its longer side, never larger. */
  function shrinkSize(w, h, max) {
    max = max || 1600;
    if (!(w > 0 && h > 0)) return { width: 0, height: 0 };
    var f = Math.min(1, max / Math.max(w, h));
    return { width: Math.max(1, Math.round(w * f)), height: Math.max(1, Math.round(h * f)) };
  }

  /** The first thing that keeps a post from being saved, or "". */
  function webPostProblem(post) {
    if (!trim(post.title)) return T("Isi judul tulisan dulu.");
    if (trim(post.title).length > 120) return T("Judul paling banyak 120 karakter.");
    if (trim(post.summary).length > 300) return T("Ringkasan paling banyak 300 karakter.");
    if (String(post.body || "").length > 50000) return T("Isi tulisan paling banyak 50.000 karakter.");
    return "";
  }

  RA.webBlockNew = webBlockNew;
  RA.webPageDraft = webPageDraft;
  RA.webSpecFromFile = webSpecFromFile;
  RA.webPageKeys = webPageKeys;
  RA.webPageProblem = webPageProblem;
  RA.opsWebPage = opsWebPage;
  RA.webName = webName;
  RA.hoursText = hoursText;
  RA.hoursFromText = hoursFromText;
  RA.shrinkSize = shrinkSize;
  RA.webPostProblem = webPostProblem;

  /* ================================================================ UI */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect;

  var BLOCK_LABELS = { hero: T("Sampul"), text: T("Teks"), gallery: T("Galeri"), menu: T("Menu dari katalog"), map: T("Peta"), contact: T("Kontak"), posts: T("Tulisan terbaru") };
  var DAY_LABELS = { mon: T("Senin"), tue: T("Selasa"), wed: T("Rabu"), thu: T("Kamis"), fri: T("Jumat"), sat: T("Sabtu"), sun: T("Minggu") };

  function errText(e) { return (e && e.message) || T("Permintaan gagal. Coba lagi."); }
  function orgOf(ctx) { return (ctx.me && ctx.me.org) || ""; }
  /** The address a picture value shows at in the app. */
  function imageSrc(ctx, v) {
    v = trim(v);
    if (MEDIA_RE.test(v)) return "/p/" + encodeURIComponent(orgOf(ctx)) + "/-/" + v;
    return /^https:\/\//.test(v) ? v : "";
  }

  /** A photo shrunk to 1600 px as JPEG when it is larger or heavier than the kernel takes; small JPEG, PNG and WebP go as they are. */
  function shrink(file) {
    if (!global.createImageBitmap || !global.document) return Promise.resolve(file);
    return global.createImageBitmap(file).then(function (bmp) {
      var size = shrinkSize(bmp.width, bmp.height, 1600);
      if (size.width === bmp.width && file.size <= 900 * 1024 && /^image\/(jpeg|png|webp)$/.test(file.type)) return file;
      var c = global.document.createElement("canvas");
      c.width = size.width; c.height = size.height;
      c.getContext("2d").drawImage(bmp, 0, 0, size.width, size.height);
      return new Promise(function (res) { c.toBlob(function (b) { res(b || file); }, "image/jpeg", 0.82); });
    }, function () { return file; });
  }

  /** Pilih gambar: the org's pictures, an upload, or an https address. */
  function MediaDialog(p) {
    var ctx = p.ctx;
    var ls = useState(null), list = ls[0], setList = ls[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var us = useState(MEDIA_RE.test(p.value || "") ? "" : (p.value || "")), url = us[0], setUrl = us[1];
    function load() {
      ctx.api.webMedia().then(function (r) { setList((r && r.data) || []); }, function (e) { setList([]); setErr(errText(e)); });
    }
    useEffect(load, []);
    function upload(ev) {
      var f = ev.target.files && ev.target.files[0];
      ev.target.value = "";
      if (!f) return;
      setBusy(true); setErr(null);
      shrink(f).then(function (blob) { return ctx.api.webMediaUpload(blob, (f.name || "gambar").replace(/\.[a-z0-9]+$/i, "") + ".jpg"); })
        .then(function (m) { setBusy(false); p.onPick(m.id); }, function (e) { setBusy(false); setErr(errText(e)); });
    }
    return h(R.Dialog, { title: T("Pilih gambar"), onClose: p.onClose, footer: [
      h(R.Button, { key: "c", variant: "quiet", onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "u", variant: "primary", disabled: busy || !/^https:\/\/\S+$/.test(trim(url)), onClick: function () { p.onPick(trim(url)); } }, T("Pakai alamat"))] },
      err ? h(R.Alert, { tone: "bad", title: err }) : null,
      h("label", { className: "rk-btn", style: { display: "inline-flex", gap: "6px", cursor: "pointer", marginBottom: "12px" } },
        h(R.Icon, { name: "image" }), busy ? T("Mengunggah…") : T("Unggah gambar"),
        h("input", { type: "file", accept: "image/jpeg,image/png,image/webp", disabled: busy, onChange: upload, style: { position: "absolute", width: "1px", height: "1px", opacity: 0 } })),
      h("p", { className: "ap-muted" }, T("Foto diperkecil otomatis sampai 1600 piksel supaya halaman cepat dibuka.")),
      list === null ? h(R.Skeleton, { lines: 2 }) : list.length ? h("ul", { className: "ap-web-media", style: { listStyle: "none", padding: 0, margin: "0 0 12px", display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(96px, 1fr))", gap: "8px" } },
        list.map(function (m, i) {
          return h("li", { key: m.id }, h("button", { type: "button", className: "ap-web-pick", "aria-label": T("Pakai gambar {n}", { n: i + 1 }), "aria-pressed": p.value === m.id ? "true" : "false",
            onClick: function () { p.onPick(m.id); }, style: { padding: 0, border: p.value === m.id ? "2px solid var(--focus)" : "1px solid var(--line)", borderRadius: "8px", background: "none", cursor: "pointer", width: "100%" } },
            h("img", { src: m.url, alt: "", loading: "lazy", style: { width: "100%", aspectRatio: "1", objectFit: "cover", borderRadius: "6px", display: "block" } })));
        })) : h("p", { className: "ap-muted" }, T("Belum ada gambar.")),
      h(R.Field, { id: "ap-web-url", label: T("Atau alamat gambar (https)"), value: url, onChange: function (e) { setUrl(e.target.value); }, autoComplete: "off" }));
  }

  /** A picture field: its thumbnail, Pilih gambar and Hapus. */
  function ImageField(p) {
    var ds = useState(false), open = ds[0], setOpen = ds[1];
    var src = imageSrc(p.ctx, p.value);
    return h("div", { className: "rk-field" }, h("label", null, p.label),
      h("div", { style: { display: "flex", gap: "8px", alignItems: "center", flexWrap: "wrap" } },
        src ? h("img", { src: src, alt: "", style: { width: "96px", height: "54px", objectFit: "cover", borderRadius: "6px", border: "1px solid var(--line)" } }) : null,
        h(R.Button, { size: "sm", icon: "image", disabled: p.disabled, onClick: function () { setOpen(true); } }, src ? T("Ganti gambar") : T("Pilih gambar")),
        p.value ? h(R.Button, { size: "sm", variant: "quiet", disabled: p.disabled, onClick: function () { p.onChange(""); } }, T("Hapus gambar")) : null),
      open ? h(MediaDialog, { ctx: p.ctx, value: p.value, onClose: function () { setOpen(false); }, onPick: function (v) { setOpen(false); p.onChange(v); } }) : null);
  }
  RA.WebImageField = ImageField;

  /** The sandboxed frame of a preview: no script runs, links are inert. */
  function PreviewFrame(p) {
    return h("iframe", { title: T("Pratinjau halaman"), sandbox: "", srcDoc: p.html, style: { width: "100%", height: "70vh", border: "1px solid var(--line)", borderRadius: "8px", background: "#fff" } });
  }

  /** The keys of one block, edited in place. */
  function BlockEditor(p) {
    var b = p.block, ctx = p.ctx, id = "ap-web-" + p.index + "-", dis = p.disabled;
    function put(k, v) { var o = clone(b); o[k] = v; p.onChange(o); }
    function field(k, label, extra) {
      return h(R.Field, Object.assign({ id: id + k, label: label, value: b[k] == null ? "" : String(b[k]), disabled: dis, autoComplete: "off", onChange: function (e) { put(k, e.target.value); } }, extra || {}));
    }
    function select(k, label, options) {
      return h(R.NativeSelect, { id: id + k, label: label, value: b[k] || "", disabled: dis, options: [{ value: "", label: T("Pilih") }].concat(options), onChange: function (e) { put(k, e.target.value); } });
    }
    var pages = p.pages || [];
    function pagesOf(type, blogOnly) {
      return pages.filter(function (x) { return x.type === type && (!blogOnly || x.blog); }).map(function (x) { return { value: x.name, label: x.label || x.name }; });
    }
    switch (b.type) {
      case "hero":
        var btn = b.button || { label: "", href: "", page: "" };
        function putBtn(k, v) { var o = Object.assign({}, btn); o[k] = v; if (k === "page" && v) o.href = ""; put("button", o); }
        return h(React.Fragment, null,
          field("title", T("Judul"), { maxLength: 100, required: true }),
          h(R.Textarea, { id: id + "text", label: T("Kalimat di bawah judul"), rows: 2, maxLength: 300, value: b.text || "", disabled: dis, onChange: function (e) { put("text", e.target.value); } }),
          h(ImageField, { ctx: ctx, label: T("Gambar sampul"), value: b.image, disabled: dis, onChange: function (v) { put("image", v); } }),
          h(R.Field, { id: id + "btn-label", label: T("Tulisan tombol (boleh kosong)"), value: btn.label, maxLength: 40, disabled: dis, onChange: function (e) { putBtn("label", e.target.value); } }),
          h(R.NativeSelect, { id: id + "btn-page", label: T("Tombol menuju"), value: btn.page || "", disabled: dis,
            options: [{ value: "", label: T("Alamat lain (WhatsApp, telepon, situs)") }].concat(pagesOf("page")), onChange: function (e) { putBtn("page", e.target.value); } }),
          btn.page ? null : h(R.Field, { id: id + "btn-href", label: T("Alamat tujuan"), value: btn.href, disabled: dis, placeholder: "https://wa.me/6281234567890",
            hint: T("https://wa.me/62… untuk WhatsApp, tel:+62… untuk telepon."), onChange: function (e) { putBtn("href", e.target.value); } }));
      case "text":
        return h(R.Textarea, { id: id + "markdown", label: T("Teks"), rows: 8, maxLength: 20000, value: b.markdown || "", disabled: dis,
          hint: T("# Judul, **tebal**, *miring*, - daftar, [tautan](https://…)."), onChange: function (e) { put("markdown", e.target.value); } });
      case "gallery":
        var ims = b.images || [];
        function putIm(i, k, v) { var l = clone(ims); l[i][k] = v; put("images", l); }
        return h(React.Fragment, null,
          field("title", T("Judul (boleh kosong)"), { maxLength: 100 }),
          ims.map(function (im, i) {
            return h("div", { key: i, style: { borderTop: "1px solid var(--line)", paddingTop: "8px" } },
              h(ImageField, { ctx: ctx, label: T("Gambar {n}", { n: i + 1 }), value: im.src, disabled: dis, onChange: function (v) { putIm(i, "src", v); } }),
              h(R.Field, { id: id + "alt-" + i, label: T("Keterangan gambar"), value: im.alt, maxLength: 160, disabled: dis, hint: T("Dibacakan untuk orang yang tidak bisa melihat gambar."), onChange: function (e) { putIm(i, "alt", e.target.value); } }),
              h(R.Button, { size: "sm", variant: "quiet", disabled: dis, onClick: function () { put("images", ims.filter(function (_, j) { return j !== i; })); } }, T("Hapus dari galeri")));
          }),
          ims.length < 24 ? h(R.Button, { size: "sm", icon: "add", disabled: dis, onClick: function () { put("images", ims.concat([{ src: "", alt: "" }])); } }, T("Tambah gambar")) : null);
      case "menu":
        var cat = pages.filter(function (x) { return x.name === b.catalogue; })[0];
        return h(React.Fragment, null,
          field("title", T("Judul (boleh kosong)"), { maxLength: 100 }),
          select("catalogue", T("Katalog"), pagesOf("catalogue")),
          cat && cat.anchor ? field("at", T("Alamat cabang (slug)"), { maxLength: 40, hint: T("Bagian setelah @ pada alamat cabang, misalnya blok-m.") }) : null,
          field("limit", T("Paling banyak baris (boleh kosong)"), { inputMode: "numeric", hint: T("Kosong berarti 60.") }),
          h("p", { className: "ap-muted" }, T("Menu diambil dari katalog: hanya nama, harga, grup, keterangan, dan tanda habis yang tampil.")));
      case "map":
        return h(React.Fragment, null,
          field("label", T("Nama tempat"), { maxLength: 100 }),
          h(R.Textarea, { id: id + "address", label: T("Alamat"), rows: 2, maxLength: 300, value: b.address || "", disabled: dis, onChange: function (e) { put("address", e.target.value); } }),
          field("lat", T("Garis lintang"), { inputMode: "decimal", placeholder: "-6.9147", required: true }),
          field("lng", T("Garis bujur"), { inputMode: "decimal", placeholder: "107.6098", required: true }),
          h("p", { className: "ap-muted" }, T("Salin angka dari Google Maps atau OpenStreetMap: tekan lama titik lokasi, lalu salin koordinatnya.")),
          field("zoom", T("Perbesaran (3 sampai 19, boleh kosong)"), { inputMode: "numeric" }));
      case "contact":
        var hours = b.hours || {};
        function putDay(d, text) { var o = clone(hours) || {}; var l = hoursFromText(text); if (l.length) o[d] = l; else delete o[d]; put("hours", o); }
        return h(React.Fragment, null,
          field("title", T("Judul"), { maxLength: 100 }),
          field("whatsapp", T("Nomor WhatsApp"), { inputMode: "tel", placeholder: "0812 3456 7890" }),
          field("phone", T("Nomor telepon"), { inputMode: "tel" }),
          field("email", T("Email"), { inputMode: "email" }),
          h(R.Textarea, { id: id + "address", label: T("Alamat"), rows: 2, maxLength: 300, value: b.address || "", disabled: dis, onChange: function (e) { put("address", e.target.value); } }),
          select("form", T("Formulir (boleh kosong)"), pagesOf("intake")),
          h("fieldset", { style: { border: 0, padding: 0, margin: "8px 0 0" } }, h("legend", { style: { fontWeight: 600, marginBottom: "4px" } }, T("Jam buka")),
            h("p", { className: "ap-muted" }, T("Tulis seperti 07:00-21:00; dua waktu dipisah koma. Kosong berarti tutup.")),
            DAYS.map(function (d) {
              return h(DayField, { key: d, id: id + "h-" + d, label: DAY_LABELS[d], value: hoursText(hours[d]), disabled: dis, onCommit: function (t) { putDay(d, t); } });
            })));
      case "posts":
        var blog = pages.filter(function (x) { return x.name === b.blog; })[0];
        return h(React.Fragment, null,
          field("title", T("Judul"), { maxLength: 100 }),
          select("blog", T("Blog"), pagesOf("page", true)),
          blog && blog.blog && (blog.blog.categories || []).length ? select("category", T("Kategori (boleh kosong)"), blog.blog.categories.map(function (c) { return { value: c.value, label: c.label }; })) : null,
          field("limit", T("Berapa tulisan (1 sampai 12)"), { inputMode: "numeric" }));
    }
    return null;
  }

  /** One day's hours: typed freely, written to the block when the field is left. */
  function DayField(p) {
    var ts = useState(p.value), text = ts[0], setText = ts[1];
    useEffect(function () { setText(p.value); }, [p.value]);
    return h(R.Field, { id: p.id, label: p.label, value: text, disabled: p.disabled, placeholder: T("Tutup"), autoComplete: "off",
      onChange: function (e) { setText(e.target.value); }, onBlur: function () { p.onCommit(text); } });
  }

  /** Buat halaman web / Ubah halaman: one drawer, top to bottom on a phone. */
  RA.WebPageBuilder = function WebPageBuilder(p) {
    var ctx = p.ctx, meta = ctx.meta || {};
    var org = (ctx.me && (ctx.me.orgName || ctx.me.org)) || "";
    var ss = useState(function () { return p.spec || webPageDraft(org); }), spec = ss[0], setSpec = ss[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ps = useState(null), preview = ps[0], setPreview = ps[1]; // {html} | {loading} | null
    var ns = useState("text"), next = ns[0], setNext = ns[1];
    var editing = !!p.existing;
    function put(k, v) { setSpec(function (s0) { var o = Object.assign({}, s0); o[k] = v; return o; }); }
    function putBlock(i, b) { put("blocks", spec.blocks.map(function (x, j) { return j === i ? b : x; })); }
    function move(i, d) { if (RA.moveItem) put("blocks", RA.moveItem(spec.blocks, i, i + d)); }
    function draftName() { return spec.name || webName(spec.label, p.taken); }

    function showPreview() {
      var problem = webPageProblem(spec);
      if (problem) { setErr(problem); return; }
      setErr(null); setPreview({ loading: true });
      ctx.api.webPreview({ name: draftName(), page: webPageKeys(spec) }).then(function (html) { setPreview({ html: html }); },
        function (e) { setPreview(null); setErr(errText(e)); });
    }
    function save(e) {
      if (e) e.preventDefault();
      if (busy) return;
      var problem = webPageProblem(spec);
      if (problem) { setErr(problem); return; }
      var s1 = Object.assign({}, spec, { name: draftName() });
      var change = opsWebPage(s1, p.existing);
      if (!change.ops.length) { p.onClose(); return; }
      setBusy(true); setErr(null);
      ctx.api.runChange(change, { canApprove: !!(meta.changesets && meta.changesets.approve) }).then(function (r) {
        setBusy(false);
        var cs = r.cs || {};
        if (cs.status === "invalid") {
          var v = (cs.validation && cs.validation.errors && cs.validation.errors[0]) || {};
          setErr(v.message || T("Halaman tidak bisa disimpan. Periksa isian lalu coba lagi."));
          return;
        }
        p.onDone(r.applied, s1.name);
      }, function (x) { setBusy(false); setErr(errText(x)); });
    }

    var footer = [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "p", icon: "eye", disabled: busy, onClick: preview && preview.html ? function () { setPreview(null); } : showPreview }, preview && preview.html ? T("Tutup pratinjau") : T("Pratinjau")),
      h(R.Button, { key: "s", variant: "primary", loading: busy, disabled: busy, onClick: save }, T("Simpan"))];
    var cats = spec.categories || [];
    return h(R.Drawer, { open: true, wide: true, title: editing ? T("Ubah halaman web") : T("Buat halaman web"), icon: "globe", onClose: function () { if (!busy) p.onClose(); }, footer: footer },
      h("form", { className: "ap-web-builder", onSubmit: save, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        preview ? h(R.DrawerSection, { title: T("Pratinjau") }, preview.html ? h(PreviewFrame, { html: preview.html }) : h(R.Skeleton, { lines: 4 })) : null,
        h(R.DrawerSection, { title: T("Halaman") },
          h(R.Field, { id: "ap-web-label", label: T("Nama halaman"), value: spec.label, disabled: busy, required: true, maxLength: 80, autoComplete: "off",
            hint: editing ? T("Alamatnya tetap /p/{org}/{name}.", { org: ctx.me && ctx.me.org, name: spec.name }) : T("Misalnya Beranda, Tentang kami, atau Kabar. Alamatnya dibuat dari nama ini."),
            onChange: function (e) { put("label", e.target.value); } }),
          h(R.Checkbox, { id: "ap-web-home", label: T("Jadikan beranda"), hint: T("Dibuka di alamat utama /p/{org}.", { org: ctx.me && ctx.me.org }), checked: !!spec.home, disabled: busy, onChange: function (e) { put("home", !!e.target.checked); } }),
          h(R.Checkbox, { id: "ap-web-nav", label: T("Tampil di menu atas"), checked: !!spec.navOn, disabled: busy, onChange: function (e) { put("navOn", !!e.target.checked); } }),
          spec.navOn ? h(R.Field, { id: "ap-web-navpos", label: T("Urutan di menu (1 sampai 99)"), value: String(spec.nav || ""), inputMode: "numeric", disabled: busy, onChange: function (e) { put("nav", e.target.value); } }) : null),
        h(R.DrawerSection, { title: T("Blok") },
          spec.blocks.length ? null : h("p", { className: "ap-muted" }, T("Belum ada blok. Tambah blok di bawah.")),
          h("ol", { className: "ap-web-blocks", style: { listStyle: "none", padding: 0, margin: 0, display: "grid", gap: "12px" } }, spec.blocks.map(function (b, i) {
            return h("li", { key: i, className: "ap-web-block", style: { border: "1px solid var(--line)", borderRadius: "8px", padding: "12px" } },
              h("div", { style: { display: "flex", alignItems: "center", gap: "6px", flexWrap: "wrap", marginBottom: "8px" } },
                h("b", { style: { marginRight: "auto" } }, (i + 1) + ". " + (BLOCK_LABELS[b.type] || b.type)),
                h(R.Button, { size: "sm", variant: "quiet", disabled: busy || i === 0, "aria-label": T("Naikkan blok {n}", { n: i + 1 }), onClick: function () { move(i, -1); } }, "↑"),
                h(R.Button, { size: "sm", variant: "quiet", disabled: busy || i === spec.blocks.length - 1, "aria-label": T("Turunkan blok {n}", { n: i + 1 }), onClick: function () { move(i, 1); } }, "↓"),
                h(R.Button, { size: "sm", variant: "quiet", disabled: busy, "aria-label": T("Hapus blok {n}", { n: i + 1 }), onClick: function () { put("blocks", spec.blocks.filter(function (_, j) { return j !== i; })); } }, T("Hapus"))),
              h(BlockEditor, { ctx: ctx, block: b, index: i, pages: p.pages, disabled: busy, onChange: function (nb) { putBlock(i, nb); } }));
          })),
          spec.blocks.length < 30 ? h("div", { style: { display: "flex", gap: "8px", alignItems: "flex-end", flexWrap: "wrap", marginTop: "12px" } },
            h(R.NativeSelect, { id: "ap-web-next", label: T("Jenis blok"), value: next, disabled: busy, options: BLOCK_TYPES.map(function (t) { return { value: t, label: BLOCK_LABELS[t] }; }), onChange: function (e) { setNext(e.target.value); } }),
            h(R.Button, { icon: "add", disabled: busy, onClick: function () { put("blocks", spec.blocks.concat([webBlockNew(next)])); } }, T("Tambah blok"))) : null),
        h(R.DrawerSection, { title: T("Mesin pencari dan pratinjau tautan") },
          h(R.Field, { id: "ap-web-seo-title", label: T("Judul di hasil pencarian (boleh kosong)"), value: spec.seoTitle, maxLength: 70, disabled: busy, onChange: function (e) { put("seoTitle", e.target.value); } }),
          h(R.Textarea, { id: "ap-web-seo-desc", label: T("Deskripsi singkat (boleh kosong)"), rows: 2, maxLength: 160, value: spec.seoDesc, disabled: busy,
            hint: T("Muncul di Google dan saat tautan dibagikan di WhatsApp. Paling banyak 160 karakter."), onChange: function (e) { put("seoDesc", e.target.value); } }),
          h(ImageField, { ctx: ctx, label: T("Gambar saat tautan dibagikan (boleh kosong)"), value: spec.seoImage, disabled: busy, onChange: function (v) { put("seoImage", v); } })),
        h(R.DrawerSection, { title: T("Blog") },
          h(R.Checkbox, { id: "ap-web-blog", label: T("Halaman ini juga menampilkan tulisan"), hint: T("Tulisan ditulis lewat Tulisan di Halaman publik, masing-masing punya alamat sendiri."),
            checked: !!spec.blogOn, disabled: busy, onChange: function (e) { put("blogOn", !!e.target.checked); } }),
          spec.blogOn ? h(React.Fragment, null,
            cats.map(function (c, i) {
              return h("div", { key: i, style: { display: "flex", gap: "8px", alignItems: "flex-end", flexWrap: "wrap" } },
                h(R.Field, { id: "ap-web-cat-" + i, label: T("Kategori {n}", { n: i + 1 }), value: c.label, maxLength: 40, disabled: busy,
                  onChange: function (e) { put("categories", cats.map(function (x, j) { return j === i ? { value: x.value, label: e.target.value } : x; })); } }),
                h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { put("categories", cats.filter(function (_, j) { return j !== i; })); } }, T("Hapus")));
            }),
            cats.length < 30 ? h(R.Button, { size: "sm", icon: "add", disabled: busy, onClick: function () { put("categories", cats.concat([{ value: "", label: "" }])); } }, T("Tambah kategori")) : null,
            h(R.Field, { id: "ap-web-per", label: T("Tulisan per halaman"), value: String(spec.perPage || 10), inputMode: "numeric", disabled: busy, onChange: function (e) { put("perPage", e.target.value); } })) : null),
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })));
  };

  /* ---------------------------------------------------------------- Tulisan */

  function statusText(post) { return post.status === "published" ? T("Terbit") : T("Draf"); }
  function dateText(v) {
    var d = v ? new Date(v) : null;
    if (!d || isNaN(d.getTime())) return "";
    return global.RangkaI18n && global.RangkaI18n.dateTime ? global.RangkaI18n.dateTime(d, { year: true }) : d.toLocaleDateString("id-ID");
  }

  function PostEditor(p) {
    var ctx = p.ctx, page = p.page, cats = (page.blog && page.blog.categories) || [];
    var ps = useState(function () { return Object.assign({ title: "", summary: "", body: "", category: "", cover: "" }, p.post || {}); }), post = ps[0], setPost = ps[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var vs = useState(null), preview = vs[0], setPreview = vs[1];
    var ds = useState(false), confirmDel = ds[0], setConfirmDel = ds[1];
    function put(k, v) { setPost(function (o) { var n = Object.assign({}, o); n[k] = v; return n; }); }
    function body(status) {
      var b = { title: post.title, summary: post.summary, body: post.body, category: post.category, cover: post.cover };
      if (status) b.status = status;
      return b;
    }
    function save(status) {
      var problem = webPostProblem(post);
      if (problem) { setErr(problem); return; }
      setBusy(true); setErr(null);
      var req = post.id ? ctx.api.webPostUpdate(post.id, body(status)) : ctx.api.webPostCreate(Object.assign({ page: page.name }, body(status)));
      req.then(function (saved) {
        setBusy(false); setPost(saved);
        ctx.toast("ok", saved.status === "published" ? T("Tulisan terbit") : T("Draf disimpan"), saved.status === "published" ? saved.url : undefined);
        p.onSaved();
      }, function (e) { setBusy(false); setErr(errText(e)); });
    }
    function remove() {
      setBusy(true);
      ctx.api.webPostDelete(post.id).then(function () { setBusy(false); ctx.toast("ok", T("Tulisan dihapus")); p.onSaved(); p.onClose(); },
        function (e) { setBusy(false); setConfirmDel(false); setErr(errText(e)); });
    }
    function showPreview() {
      setErr(null); setPreview("");
      ctx.api.webPreview({ name: page.name, post: body() }).then(function (html) { setPreview(html); }, function (e) { setPreview(null); setErr(errText(e)); });
    }
    var published = post.status === "published";
    var footer = [
      post.id ? h(R.Button, { key: "d", variant: "quiet", disabled: busy, onClick: function () { setConfirmDel(true); } }, T("Hapus")) : null,
      h(R.Button, { key: "p", icon: "eye", disabled: busy, onClick: preview !== null ? function () { setPreview(null); } : showPreview }, preview !== null ? T("Tutup pratinjau") : T("Pratinjau")),
      published ? h(R.Button, { key: "u", disabled: busy, onClick: function () { save("draft"); } }, T("Tarik dari blog")) : h(R.Button, { key: "s", disabled: busy, onClick: function () { save("draft"); } }, T("Simpan draf")),
      h(R.Button, { key: "t", variant: "primary", loading: busy, disabled: busy, onClick: function () { save("published"); } }, published ? T("Simpan") : T("Terbitkan"))].filter(Boolean);
    return h(R.Drawer, { open: true, wide: true, title: post.id ? T("Ubah tulisan") : T("Tulis"), subtitle: page.label, icon: "edit", onClose: function () { if (!busy) p.onClose(); }, footer: footer },
      h("form", { className: "ap-web-post", noValidate: true, onSubmit: function (e) { e.preventDefault(); save(); } },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        published && post.url ? h("p", { className: "ap-muted" }, T("Terbit di "), h("a", { href: post.url, target: "_blank", rel: "noopener" }, post.url)) : null,
        preview !== null ? h(R.DrawerSection, { title: T("Pratinjau") }, preview ? h(PreviewFrame, { html: preview }) : h(R.Skeleton, { lines: 4 })) : null,
        h(R.DrawerSection, null,
          h(R.Field, { id: "ap-post-title", label: T("Judul"), value: post.title, required: true, maxLength: 120, disabled: busy, onChange: function (e) { put("title", e.target.value); } }),
          cats.length ? h(R.NativeSelect, { id: "ap-post-cat", label: T("Kategori"), value: post.category || "", disabled: busy,
            options: [{ value: "", label: T("Tanpa kategori") }].concat(cats.map(function (c) { return { value: c.value, label: c.label }; })), onChange: function (e) { put("category", e.target.value); } }) : null,
          h(R.Textarea, { id: "ap-post-sum", label: T("Ringkasan (boleh kosong)"), rows: 2, maxLength: 300, value: post.summary, disabled: busy,
            hint: T("Tampil di daftar tulisan dan saat tautan dibagikan."), onChange: function (e) { put("summary", e.target.value); } }),
          h(ImageField, { ctx: ctx, label: T("Gambar sampul (boleh kosong)"), value: post.cover, disabled: busy, onChange: function (v) { put("cover", v); } }),
          h(R.Textarea, { id: "ap-post-body", label: T("Isi"), rows: 14, maxLength: 50000, value: post.body, disabled: busy,
            hint: T("# Judul, **tebal**, *miring*, - daftar, [tautan](https://…)."), onChange: function (e) { put("body", e.target.value); } })),
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })),
      confirmDel ? h(R.Dialog, { variant: "danger", icon: "warning", title: T("Hapus tulisan ini?"), confirmLabel: busy ? T("Menghapus…") : T("Ya, hapus"), cancelLabel: T("Kembali"),
        onClose: function () { if (!busy) setConfirmDel(false); }, onConfirm: remove }, T("Alamat tulisan ini tidak bisa dibuka lagi.")) : null);
  }

  /** Tulisan of a blog page: the posts, newest change first; Tulis and each post open the editor. */
  RA.WebPostsDrawer = function WebPostsDrawer(p) {
    var ctx = p.ctx, page = p.page;
    var ls = useState({ loading: true, list: [], error: null }), s = ls[0], set = ls[1];
    var es = useState(null), editing = es[0], setEditing = es[1]; // {post?}
    var ns = useState(0), nonce = ns[0], setNonce = ns[1];
    useEffect(function () {
      var live = true;
      ctx.api.webPosts(page.name).then(function (r) { if (live) set({ loading: false, list: (r && r.data) || [], error: null }); },
        function (e) { if (live) set({ loading: false, list: [], error: e }); });
      return function () { live = false; };
    }, [nonce, page.name]);
    var body;
    if (s.error) body = h(R.Alert, { tone: "bad", title: T("Tulisan tidak bisa dimuat") }, errText(s.error));
    else if (s.loading) body = h(R.Skeleton, { lines: 3 });
    else if (!s.list.length) body = h("p", { className: "ap-muted" }, T("Belum ada tulisan. Tulis kabar, promo, atau info libur untuk pelanggan."));
    else body = h("ul", { className: "ap-web-posts", style: { listStyle: "none", padding: 0, margin: 0 } }, s.list.map(function (post) {
      return h("li", { key: post.id, style: { display: "flex", gap: "8px", alignItems: "center", padding: "10px 0", borderBottom: "1px solid var(--line)", flexWrap: "wrap" } },
        h("div", { style: { marginRight: "auto", minWidth: 0 } }, h("b", null, post.title),
          h("div", { className: "ap-muted" }, statusText(post), post.published_at ? " · " + dateText(post.published_at) : "")),
        h(R.Lozenge, { tone: post.status === "published" ? "ok" : "default" }, statusText(post)),
        h(R.Button, { size: "sm", icon: "edit", onClick: function () { setEditing({ post: post }); }, "aria-label": T("Ubah tulisan {t}", { t: post.title }) }, T("Ubah")));
    }));
    return h(React.Fragment, null,
      h(R.Drawer, { open: !editing, wide: true, title: T("Tulisan"), subtitle: page.label, icon: "edit", onClose: p.onClose,
        headerActions: h(R.Button, { variant: "primary", size: "sm", icon: "add", onClick: function () { setEditing({}); } }, T("Tulis")) }, body),
      editing ? h(PostEditor, { ctx: ctx, page: page, post: editing.post, onClose: function () { setEditing(null); }, onSaved: function () { setNonce(nonce + 1); } }) : null);
  };
})(window);
