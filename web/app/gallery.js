/* Rangka end-user app: the gallery view of a list (contract 0146).
 *
 * RangkaApp.GalleryView({ctx, model, spec, rows, total, loading, query}) shows the records as cards with a photo: a
 * grid of links (two columns at 400px, 180px columns on wider screens), each with the photo of views.gallery.image
 * (an image field's attachment, or a url field's address), the title and the sub line. The list screen (list.js)
 * loads the first GALLERY_PAGE cards with the list's own request; the gallery appends the next pages itself with the
 * same query (query: {q, filter, sort, assignedTo}) when the end of the grid comes near (IntersectionObserver, 600px
 * ahead) or on "Muat lagi". Photos are <img loading="lazy" decoding="async"> with a fixed size, and cards are
 * content-visibility: auto, so cards far off screen cost neither downloads nor layout.
 *
 * Pure helpers (unit-tested in test/gallery.test.js): gallerySpec, galleryImageSrc, galleryInitials, galleryTint,
 * mergePage, GALLERY_PAGE.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var GALLERY_PAGE = 48; // fills 2, 3, 4 or 6 columns evenly (contract 0146 decision 3)
  var IMAGE_TYPES = { image: 1, url: 1 }, NO_LINE = { table: 1, heading: 1, password: 1 };

  /* ================================================================ pure helpers */

  function fieldOf(mm, f) { return f ? (mm.fields || []).filter(function (x) { return x.name === f; })[0] : null; }

  /** The gallery of a model as this viewer sees it (contract 0146 §1, §3): views.gallery when its image is an image or
   *  url field in their meta (a field hidden from them is not), with the title and sub they may see; else null. There
   *  is no implicit gallery. {image, imageType, title, sub}. */
  function gallerySpec(mm) {
    if (!mm || mm.single) return null;
    var g = (mm.views || {}).gallery;
    if (!g || typeof g !== "object" || !g.image) return null;
    var img = fieldOf(mm, g.image);
    if (!img || !IMAGE_TYPES[img.type]) return null;
    var tf = fieldOf(mm, g.title), sf = fieldOf(mm, g.sub);
    return { image: img.name, imageType: img.type, title: tf && !NO_LINE[tf.type] ? tf.name : "", sub: sf && !NO_LINE[sf.type] ? sf.name : "" };
  }

  /** The src of a card's photo, or "" for the initials: an image field's attachment id through attachmentUrl(id); a url
   *  field's address when it is http(s) (the kernel stores url fields as absolute addresses; any other scheme shows the
   *  initials, decision 1). */
  function galleryImageSrc(type, v, attachmentUrl) {
    var s = v == null ? "" : String(v).trim();
    if (!s) return "";
    if (type === "image") return attachmentUrl ? attachmentUrl(s) : "/api/v1/attachments/" + encodeURIComponent(s);
    if (type === "url") return /^https?:\/\/[^\s]+$/i.test(s) ? s : "";
    return "";
  }

  /** Up to two initials of a title, for a card without a photo. */
  function galleryInitials(t) {
    var w = String(t == null ? "" : t).split(/\s+/).filter(Boolean);
    return w.length ? w.slice(0, 2).map(function (x) { return x.charAt(0); }).join("").toUpperCase() : "?";
  }

  /** One of six tints chosen by the title, so a card keeps its colour between visits. */
  function galleryTint(t) {
    var n = 0;
    String(t || "").split("").forEach(function (ch) { n = (n * 31 + ch.charCodeAt(0)) % 6; });
    return "t" + n;
  }

  /** rows plus the records of a later page that are not on screen yet (a record can move pages between requests). */
  function mergePage(rows, page) {
    var seen = {}, out = rows.slice();
    rows.forEach(function (r) { seen[r.name] = true; });
    (page || []).forEach(function (r) { if (r && !seen[r.name]) { seen[r.name] = true; out.push(r); } });
    return out;
  }

  RA.GALLERY_PAGE = GALLERY_PAGE;
  RA.gallerySpec = gallerySpec;
  RA.galleryImageSrc = galleryImageSrc;
  RA.galleryInitials = galleryInitials;
  RA.galleryTint = galleryTint;
  RA.mergePage = mergePage;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;

  /** A card's photo: the initials when it fails to load. */
  function GalleryImage(p) {
    var fs = useState(false), failed = fs[0], setFailed = fs[1];
    if (failed) return h("i", { "aria-hidden": "true" }, p.initials);
    return h("img", { src: p.src, alt: "", loading: "lazy", decoding: "async", width: 240, height: 240, draggable: false,
      onError: function () { setFailed(true); } });
  }

  var Card = React.memo(function Card(p) {
    var ctx = p.ctx, m = p.model, r = p.rec, sp = p.spec;
    var title = (sp.title ? r[sp.title] : ctx.eng.title(m, r)) || r.name;
    var src = galleryImageSrc(sp.imageType, r[sp.image], ctx.api.attachmentUrl);
    var sub = sp.sub && RA.cellFor ? RA.cellFor(m, sp.sub, r, ctx) : null;
    return h("li", { className: "ap-gal-item" },
      h("a", { className: "ap-gal-card", href: "#/r/" + m + "/" + encodeURIComponent(r.name) },
        h("span", { className: "ap-gal-ph " + galleryTint(String(title)) },
          src ? h(GalleryImage, { key: src, src: src, initials: galleryInitials(title) }) : h("i", { "aria-hidden": "true" }, galleryInitials(title))),
        h("span", { className: "ap-gal-t" }, String(title)),
        sub !== null && sub !== "" ? h("span", { className: "ap-gal-s" }, sub) : null));
  });

  function GalleryView(p) {
    var ctx = p.ctx, m = p.model, sp = p.spec, q = p.query || {};
    var ms = useState({ base: null, rows: [] }), more = ms[0], setMore = ms[1]; // pages after the first, for these rows
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var sentinel = useRef(null), seq = useRef(0);
    var extra = more.base === p.rows ? more.rows : [];
    var rows = extra.length ? mergePage(p.rows, extra) : p.rows;
    var left = !p.loading && rows.length < (p.total || 0);

    // a new first page (another search, filter or sort) drops the pages loaded after the old one
    useEffect(function () { seq.current++; setBusy(false); setErr(null); }, [p.rows]);
    useEffect(function () { if (RA.rememberOrder) RA.rememberOrder(ctx, m, rows.map(function (r) { return r.name; })); }, [rows.length, p.rows]);

    function loadMore() {
      if (busy || !left) return;
      var mine = ++seq.current, base = p.rows, have = rows;
      setBusy(true); setErr(null);
      ctx.api.list(m, { q: q.q || undefined, filter: q.filter || undefined, sort: q.sort || undefined, assignedTo: q.assignedTo,
        limit: GALLERY_PAGE, offset: have.length }).then(function (res) {
        if (mine !== seq.current) return;
        (res.data || []).forEach(function (rec) { ctx.cache.put(m, rec); });
        setMore({ base: base, rows: mergePage(have, res.data || []).slice(base.length) });
        setBusy(false);
      }, function (e) {
        if (mine !== seq.current) return;
        setErr(e); setBusy(false);
      });
    }
    var loadRef = useRef(loadMore);
    loadRef.current = loadMore;

    // the next page as the end of the grid comes within 600px of the screen
    useEffect(function () {
      var el = sentinel.current;
      if (!el || !left || !global.IntersectionObserver) return undefined;
      var io = new global.IntersectionObserver(function (ents) { if (ents.some(function (x) { return x.isIntersecting; })) loadRef.current(); }, { rootMargin: "600px 0px" });
      io.observe(el);
      return function () { io.disconnect(); };
    }, [left, rows.length, busy]);

    if (p.loading && !p.rows.length) {
      return h("ul", { className: "ap-gal", "aria-busy": "true", "aria-label": T("Memuat galeri") }, [0, 1, 2, 3, 4, 5].map(function (i) {
        return h("li", { key: i, className: "ap-gal-item" }, h(R.Skeleton, { variant: "card", height: 220 }));
      }));
    }
    if (!rows.length) return h(R.EmptyState, { title: T("Tidak ada data yang cocok") });
    return h("div", { className: "ap-gal-wrap" },
      h("ul", { className: "ap-gal", "aria-busy": p.loading || busy ? "true" : undefined, "aria-label": T("Galeri") },
        rows.map(function (r) { return h(Card, { key: r.name, ctx: ctx, model: m, rec: r, spec: sp }); })),
      h("div", { className: "ap-gal-foot" },
        h("span", { className: "ap-gal-count", role: "status", "aria-live": "polite" },
          left ? T("Menampilkan {n} dari {total} data", { n: rows.length.toLocaleString("id-ID"), total: (p.total || 0).toLocaleString("id-ID") }) : ""),
        err ? h("span", { className: "ap-gal-err" }, (err && err.message) || T("Gagal memuat")) : null,
        left ? h(R.Button, { size: "sm", loading: busy, disabled: busy, onClick: loadMore }, err ? T("Coba lagi") : T("Muat lagi")) : null),
      left ? h("div", { ref: sentinel, className: "ap-gal-sentinel", "aria-hidden": "true" }) : null);
  }

  RA.GalleryView = GalleryView;
})(window);
