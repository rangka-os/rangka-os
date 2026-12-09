/* Rangka end-user app: Pengaturan → Halaman publik (contract 0109 §7).
 *
 * RangkaApp.PublicPagesPage #/pengaturan/publik: for a member who may share an open page (meta.portals). Each page of
 * type catalogue or intake (GET /api/v1/portal) shows its public address(es) (GET /api/v1/portal/{page}/links):
 * a switch (on: POST …/open, off: POST …/open/close after a confirm), the address with "Salin alamat", "Unduh QR" and
 * how often it was opened. A page without an anchor has one address; an anchored page has one per record, and
 * "Tambah alamat" picks the record (and optionally a slug) and opens it. Closing keeps the row and its slug, so a
 * printed QR never points at someone else's page.
 *
 * Pure helpers (test/publik.test.js): openPages, publicRows, qrFileName, viewsText.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];

  function byText(a, b) { var x = String(a).toLowerCase(), y = String(b).toLowerCase(); return x < y ? -1 : x > y ? 1 : 0; }
  function isOn(link) { return !!link && !link.closed_at; }

  /** The pages a member can open to the public (catalogue or intake), sorted by label. */
  function openPages(list) {
    return (list || []).filter(function (p) { return p && (p.type === "catalogue" || p.type === "intake"); })
      .sort(function (a, b) { return byText(a.label || a.name, b.label || b.name); });
  }

  /** Rows to show for one page: an unanchored page has one row ({link|null, on}); an anchored page has one row per
   *  link (closed ones too, so they can be switched back on), sorted by title. */
  function publicRows(page, links) {
    links = links || [];
    if (!page || !page.anchor) {
      var link = links[0] || null;
      return [{ link: link, on: isOn(link) }];
    }
    return links.slice().sort(function (a, b) { return byText(a.title || a.slug || "", b.title || b.slug || ""); })
      .map(function (l) { return { link: l, on: isOn(l) }; });
  }

  /** The file name for a downloaded QR image. */
  function qrFileName(page, link) { return "qr-" + page.name + (link && link.slug ? "-" + link.slug : "") + ".png"; }

  function pad(n) { return (n < 10 ? "0" : "") + n; }

  /** "12 kali dibuka · terakhir 2 Des 10.05", or "Belum pernah dibuka". */
  function viewsText(link) {
    var n = (link && link.views) || 0;
    if (!n) return T("Belum pernah dibuka");
    var t = "";
    var d = link.last_view_at ? new Date(link.last_view_at) : null;
    if (d && !isNaN(d.getTime())) t = global.RangkaI18n ? T(" · terakhir {when}", { when: global.RangkaI18n.dateTime(d, { year: false }) })
      : " · terakhir " + d.getDate() + " " + MONTHS[d.getMonth()] + " " + pad(d.getHours()) + "." + pad(d.getMinutes());
    return T("{n} kali dibuka", { n: n }) + t;
  }

  RA.openPages = openPages;
  RA.publicRows = publicRows;
  RA.qrFileName = qrFileName;
  RA.viewsText = viewsText;

  /* ================================================================ UI */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  var TYPES = { catalogue: T("Katalog"), intake: T("Formulir") };

  function errText(e) { return (e && e.message) || T("Permintaan gagal. Coba lagi."); }
  function modelOf(meta, model) { return ((meta && meta.models) || {})[model] || {}; }
  function hasActive(meta, model) { return (modelOf(meta, model).fields || []).some(function (f) { return f.name === "active" && f.type === "check"; }); }
  function recTitle(meta, model, rec) {
    var tf = modelOf(meta, model).title_field;
    return String((tf && rec[tf]) || rec.title || rec.name);
  }

  function copyText(text) {
    if (global.navigator && global.navigator.clipboard && global.navigator.clipboard.writeText) return global.navigator.clipboard.writeText(text);
    return Promise.reject(new Error("copy"));
  }

  /** The switch is controlled: closing waits for a confirm, so it flips only when the page's state does. */
  function PublicSwitch(p) {
    return h("button", { type: "button", role: "switch", className: "rk-switch", "aria-checked": p.on ? "true" : "false", "aria-label": p.label,
      disabled: p.disabled, onClick: p.onClick });
  }

  function LinkRow(p) {
    var ctx = p.ctx, page = p.page, link = p.row.link, on = p.row.on;
    function copy() {
      copyText(link.url).then(function () { ctx.toast("ok", T("Alamat disalin")); }, function () {
        ctx.toast("warn", T("Tidak bisa menyalin otomatis"), T("Salin alamat dari kolom di samping dengan menahan lalu salin."));
      });
    }
    var anchored = !!page.anchor;
    var name = anchored ? (link.title || link.slug) : page.label;
    return h("li", { className: "ap-pub-row", "data-link": link ? link.id : "" },
      h("div", { className: "ap-pub-head" },
        h("div", { className: "ap-pub-who" }, h("b", null, name), anchored && link ? h("span", { className: "ap-muted" }, "@" + link.slug) : null),
        h(PublicSwitch, { on: on, disabled: p.busy || p.readOnly, label: (on ? "Matikan alamat " : "Nyalakan alamat ") + name, onClick: function () { p.onToggle(p.row); } })),
      link ? h("input", { className: "ap-pub-url", readOnly: true, value: link.url, "aria-label": "Alamat " + name, onFocus: function (e) { e.target.select(); } }) : null,
      link ? h("p", { className: "ap-muted ap-pub-views" }, viewsText(link)) : h("p", { className: "ap-muted" }, T("Belum dinyalakan. Nyalakan supaya halaman ini bisa dibuka lewat alamat dan QR.")),
      link && !on ? h("p", { className: "ap-muted" }, T("Dimatikan. Alamat ini tetap miliknya dan tidak akan dipakai untuk halaman lain, jadi QR yang sudah dicetak tidak pernah menuju tempat yang salah.")) : null,
      link && on ? h("div", { className: "ap-pub-acts" },
        h(R.Button, { size: "sm", icon: "copy", onClick: copy }, T("Salin alamat")),
        link.qr ? h("a", { className: "rk-btn", href: link.qr, download: qrFileName(page, link) }, h(R.Icon, { name: "download" }), T("Unduh QR")) : null) : null);
  }

  function AddDialog(p) {
    var ctx = p.ctx, page = p.page, anchor = page.anchor;
    var rs = useState(null), recs = rs[0], setRecs = rs[1];
    var vs = useState(""), record = vs[0], setRecord = vs[1];
    var ss = useState(""), slug = ss[0], setSlug = ss[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    useEffect(function () {
      var live = true;
      var f = hasActive(ctx.meta, anchor.model) ? "active != false" : undefined;
      ctx.api.list(anchor.model, { filter: f, limit: 200 }).then(function (r) { if (live) setRecs((r && r.data) || []); },
        function (e) { if (live) { setRecs([]); setErr(errText(e)); } });
      return function () { live = false; };
    }, [anchor.model]);
    var taken = {};
    (p.links || []).forEach(function (l) { taken[l.record] = true; });
    var options = [{ value: "", label: recs ? T("Pilih data") : T("Memuat…") }].concat((recs || []).filter(function (r) { return !taken[r.name]; })
      .map(function (r) { return { value: r.name, label: recTitle(ctx.meta, anchor.model, r) }; }).sort(function (a, b) { return byText(a.label, b.label); }));
    function go(e) {
      if (e) e.preventDefault();
      if (busy) return;
      if (!record) { setErr(T("Pilih datanya dulu.")); return; }
      var body = { record: record }, s = slug.trim();
      if (s) body.slug = s;
      setBusy(true); setErr(null);
      ctx.api.portalOpen(page.name, body).then(function (res) { setBusy(false); p.onDone(res); }, function (x) { setBusy(false); setErr(errText(x)); });
    }
    return h(R.Dialog, { title: T("Tambah alamat"), onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy, onClick: go }, T("Nyalakan"))] },
      h("form", { className: "ap-pub-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h(R.NativeSelect, { id: "ap-pub-record", label: anchor.title || T("Data"), value: record, disabled: busy, options: options, onChange: function (e) { setRecord(e.target.value); } }),
        h(R.Field, { id: "ap-pub-slug", label: T("Alamat khusus (boleh dikosongkan)"), value: slug, disabled: busy, autoComplete: "off",
          hint: T("Huruf kecil, angka, dan tanda hubung, paling banyak 40. Kalau kosong, dibuat dari namanya. Alamat yang pernah dipakai tidak bisa dipakai lagi, bahkan setelah dimatikan."),
          onChange: function (e) { setSlug(e.target.value); } }),
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })));
  }

  function PageSection(p) {
    var ctx = p.ctx, page = p.page;
    var st = useState({ loading: true, links: [], error: null }), s = st[0], set = st[1];
    var ns = useState(0), nonce = ns[0], setNonce = ns[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ds = useState(null), dialog = ds[0], setDialog = ds[1]; // {kind: "add"} | {kind: "close", row}
    useEffect(function () {
      var live = true;
      ctx.api.portalOpenLinks(page.name).then(function (r) { if (live) set({ loading: false, links: (r && r.data) || [], error: null }); },
        function (e) { if (live) set({ loading: false, links: [], error: e }); });
      return function () { live = false; };
    }, [nonce, page.name]);
    function reload() { setNonce(nonce + 1); }
    var readOnly = !!ctx.readOnly || !!(ctx.api.previewId && ctx.api.previewId());

    function turnOn(row) {
      setBusy(true);
      var body = page.anchor && row.link ? { record: row.link.record } : {};
      ctx.api.portalOpen(page.name, body).then(function () { setBusy(false); reload(); ctx.toast("ok", T("Alamat dinyalakan")); },
        function (e) { setBusy(false); ctx.toast("bad", T("Tidak bisa menyalakan"), errText(e)); });
    }
    function turnOff(row) {
      setBusy(true);
      ctx.api.portalClose(page.name, row.link.id).then(function () { setBusy(false); setDialog(null); reload(); ctx.toast("ok", T("Alamat dimatikan")); },
        function (e) { setBusy(false); setDialog(null); ctx.toast("bad", T("Tidak bisa mematikan"), errText(e)); });
    }
    function toggle(row) { if (row.on) setDialog({ kind: "close", row: row }); else turnOn(row); }

    var rows = publicRows(page, s.links), body;
    if (s.error) body = h(R.Alert, { tone: "bad", title: T("Alamat tidak bisa dimuat") }, errText(s.error));
    else if (s.loading) body = h(R.Skeleton, { lines: 3 });
    else if (page.anchor && !rows.length) body = h("p", { className: "ap-muted" }, T("Belum ada alamat. Tambah alamat untuk membuka salah satu data lewat QR atau tautan."));
    else body = h("ul", { className: "ap-pub-list" }, rows.map(function (r) {
      return h(LinkRow, { key: r.link ? r.link.id : "single", ctx: ctx, page: page, row: r, busy: busy, readOnly: readOnly, onToggle: toggle });
    }));

    var dlg = null;
    if (dialog && dialog.kind === "add") {
      dlg = h(AddDialog, { ctx: ctx, page: page, links: s.links, onClose: function () { setDialog(null); },
        onDone: function (res) { setDialog(null); reload(); ctx.toast("ok", T("Alamat dinyalakan"), res && res.url ? res.url : undefined); } });
    } else if (dialog && dialog.kind === "close") {
      dlg = h(R.Dialog, { variant: "danger", icon: "warning", title: T("Matikan alamat ini?"), confirmLabel: busy ? T("Mematikan…") : T("Ya, matikan"), cancelLabel: T("Kembali"),
        onClose: function () { if (!busy) setDialog(null); }, onConfirm: function () { turnOff(dialog.row); } },
        T("Orang yang membuka alamat ini atau memindai QR yang sudah dicetak akan melihat bahwa halamannya ditutup. Kamu bisa menyalakannya lagi kapan saja, alamatnya tetap sama."));
    }

    return h("section", { className: "ap-pub-page", "data-page": page.name },
      h("div", { className: "ap-pub-title" },
        h("h2", null, page.label || page.name), h(R.Lozenge, { tone: "default" }, TYPES[page.type] || page.type),
        page.anchor && !readOnly ? h(R.Button, { size: "sm", icon: "add", onClick: function () { setDialog({ kind: "add" }); } }, T("Tambah alamat")) : null),
      body, dlg);
  }

  RA.PublicPagesPage = function PublicPagesPage() {
    var ctx = useContext(RA.Ctx);
    var st = useState({ loading: true, pages: [], error: null }), s = st[0], set = st[1];
    useEffect(function () {
      var live = true;
      ctx.api.portalPages().then(function (r) { if (live) set({ loading: false, pages: openPages((r && r.data) || []), error: null }); },
        function (e) { if (live) set({ loading: false, pages: [], error: e }); });
      return function () { live = false; };
    }, [ctx.meta]);

    if (s.error && s.error.status === 403) return h(React.Fragment, null, h(R.PageHeader, { title: T("Halaman publik") }), h(RA.ForbiddenState || "div", { what: T("Halaman publik") }));
    var body;
    if (s.error) body = h(R.Alert, { tone: "bad", title: T("Halaman publik tidak bisa dimuat") }, errText(s.error));
    else if (s.loading) body = h(R.Skeleton, { lines: 4 });
    else if (!s.pages.length) body = h("p", { className: "ap-muted" }, T("Belum ada halaman yang bisa dibuka untuk umum."));
    else body = s.pages.map(function (pg) { return h(PageSection, { key: pg.name, ctx: ctx, page: pg }); });
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Halaman publik") }),
      h("div", { className: "rk-shell-content" },
        h("p", { className: "ap-muted" }, T("Halaman yang bisa dibuka siapa saja lewat alamat atau QR, tanpa masuk. Matikan alamat kalau tidak dipakai lagi.")),
        body));
  };
})(window);
