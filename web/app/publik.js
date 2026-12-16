/* Rangka end-user app: Pengaturan → Halaman publik (contract 0109 §7).
 *
 * RangkaApp.PublicPagesPage #/pengaturan/publik: for a member who may share an open page (meta.portals). Each page of
 * type catalogue, intake or booking (contract 0130) (GET /api/v1/portal) shows its public address(es) (GET /api/v1/portal/{page}/links):
 * a switch (on: POST …/open, off: POST …/open/close after a confirm), the address with "Salin alamat", "Unduh QR" and
 * how often it was opened. A page without an anchor has one address; an anchored page has one per record, and
 * "Tambah alamat" picks the record (and optionally a slug) and opens it. Closing keeps the row and its slug, so a
 * printed QR never points at someone else's page.
 *
 * Halaman web (contract 0158 §5): web pages are listed like every open page; Buat halaman web / Ubah halaman open
 * RangkaApp.WebPageBuilder and a blog's Tulisan RangkaApp.WebPostsDrawer (webpages.js).
 *
 * Buat formulir / Ubah formulir (contract 0129 §6): a member who may propose change sets builds an intake page of the
 * site (portal/<name>.rk) from a model's fields, the visitor's name, phone and email, files, consent and notices; one
 * change set, applied at once when it is low risk and the member may approve.
 *
 * Pure helpers (test/publik.test.js): openPages, publicRows, qrFileName, viewsText, formModels, formFields,
 * visitorOptions, formName, formDraft, specFromFile, formProblem, opsIntakeForm.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];

  function byText(a, b) { var x = String(a).toLowerCase(), y = String(b).toLowerCase(); return x < y ? -1 : x > y ? 1 : 0; }
  function isOn(link) { return !!link && !link.closed_at; }

  /** The pages a member can open to the public (catalogue, intake, booking or a web page, contract 0158), sorted by label. */
  function openPages(list) {
    return (list || []).filter(function (p) { return p && (p.type === "catalogue" || p.type === "intake" || p.type === "booking" || p.type === "page"); })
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

  /* ---------------------------------------------------------------- the form builder (contract 0129) */

  // field types a visitor may fill on an intake page (contract 0109 §4, 0111 §10), as the kernel's portalIntakeValue
  var INTAKE_TYPES = { data: 1, text: 1, select: 1, date: 1, datetime: 1, time: 1, int: 1, float: 1, currency: 1, percent: 1, rating: 1,
    check: 1, phone: 1, email: 1, url: 1, npwp: 1, color: 1, duration: 1 };
  // the types each visitor key may name (contract 0109 §2)
  var VISITOR_TYPES = { name: { data: 1, text: 1, small_text: 1 }, phone: { phone: 1, data: 1 }, email: { email: 1, data: 1 } };
  var VISITOR_KEYS = ["name", "phone", "email"];
  var SCHEMA_HEAD = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json\n";

  function lbl(v) { return v && typeof v === "object" ? (v.id || v.en || "") : (v == null ? "" : String(v)); }
  function hidden(f) { return !!f.hidden || (Array.isArray(f.hidden_for) && f.hidden_for.length > 0); }
  /** A field the form may write and show: a fillable type, not hidden, not computed, not read-only, not a money twin. */
  function writable(f) {
    return !!f && !!INTAKE_TYPES[f.type] && !hidden(f) && !f.compute && !f.formula && !f.read_only && !f.money_of && !f.fetch_from;
  }
  /** Models a form may fill: documents (not child tables, not single records) with at least one writable field, by label. */
  function formModels(meta) {
    var ms = (meta && meta.models) || {};
    return Object.keys(ms).filter(function (n) {
      var m = ms[n] || {};
      return !m.is_child && !m.single && (m.fields || []).some(writable);
    }).map(function (n) { return { name: n, label: lbl(ms[n].label) || n }; }).sort(function (a, b) { return byText(a.label, b.label); });
  }
  /** The fields of a model a form may write, in the model's order: {name, label, type, required, personal}. */
  function formFields(meta, model) {
    return (modelOf(meta, model).fields || []).filter(writable).map(function (f) {
      return { name: f.name, label: lbl(f.label) || f.name, type: f.type, required: f.required === true || f.reqd === true, personal: f.personal === true };
    });
  }
  /** The fields a visitor key (name, phone, email) may fill. */
  function visitorOptions(meta, model, key) {
    var ok = VISITOR_TYPES[key] || {};
    return (modelOf(meta, model).fields || []).filter(function (f) { return ok[f.type] && !hidden(f) && !f.compute && !f.read_only; })
      .map(function (f) { return { name: f.name, label: lbl(f.label) || f.name, personal: f.personal === true }; });
  }
  /** The file name of a new form: the label as lower-case ASCII with underscores, starting with a letter, _2, _3 on a clash. */
  function formName(label, taken) {
    var s = String(label || "");
    if (s.normalize) s = s.normalize("NFD").replace(/[\u0300-\u036f]/g, "");
    s = s.toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_+|_+$/g, "").slice(0, 40).replace(/_+$/, "");
    if (!s) s = "formulir";
    if (!/^[a-z]/.test(s)) s = "f_" + s;
    var used = {};
    (taken || []).forEach(function (n) { used[n] = true; });
    var out = s, i = 2;
    while (used[out]) out = s + "_" + (i++);
    return out;
  }
  function defaultConsent(org) {
    return T("Saya setuju data saya dipakai {org} untuk menanggapi formulir ini.", { org: org || T("kami") });
  }
  /** A new form for a model: its required fields chosen, the visitor's keys guessed from field types and names. */
  function formDraft(meta, model, org) {
    var fields = formFields(meta, model);
    var visitor = {};
    VISITOR_KEYS.forEach(function (k) {
      var opts = visitorOptions(meta, model, k);
      var pick = opts.filter(function (f) {
        if (k === "name") return /(^|_)(nama|name)(_|$)/.test(f.name);
        if (k === "phone") return modelOf(meta, model).fields.some(function (x) { return x.name === f.name && x.type === "phone"; });
        return modelOf(meta, model).fields.some(function (x) { return x.name === f.name && x.type === "email"; });
      })[0];
      visitor[k] = { field: pick ? pick.name : "", required: k === "name" && !!pick };
    });
    var taken = {};
    VISITOR_KEYS.forEach(function (k) { if (visitor[k].field) taken[visitor[k].field] = true; });
    var chosen = fields.filter(function (f) { return f.required && !taken[f.name]; }).map(function (f) { return { field: f.name, required: true }; });
    if (!chosen.length) {
      var first = fields.filter(function (f) { return !taken[f.name]; })[0];
      if (first) chosen.push({ field: first.name, required: first.required });
    }
    var personal = fields.some(function (f) { return f.personal && (taken[f.name] || chosen.some(function (c) { return c.field === f.name; })); });
    return { name: "", label: "", model: model, visitor: visitor, fields: chosen, intro: "", thanks: T("Terima kasih, pesan kamu sudah kami terima."),
      consentOn: personal, consent: defaultConsent(org), attachOn: false, attachments: { max_files: 3, accept: ["image", "pdf"], required: false },
      notify: ["owner"], daily_max: 200 };
  }
  /** The builder's state of a site form already on disk (its parsed file). */
  function specFromFile(name, d) {
    d = d || {};
    var vis = d.visitor || {}, visitor = {};
    VISITOR_KEYS.forEach(function (k) { var e = vis[k] || {}; visitor[k] = { field: e.field || "", required: e.required === true }; });
    var a = d.attachments;
    return { name: name, label: lbl(d.label), model: d.model || "", visitor: visitor,
      fields: (d.fields || []).filter(function (x) { return x && x.field; }).map(function (x) { var o = { field: x.field }; if (typeof x.required === "boolean") o.required = x.required; return o; }),
      intro: lbl(d.intro), thanks: lbl(d.thanks), consentOn: !!d.consent, consent: lbl(d.consent) || defaultConsent(""),
      attachOn: !!a, attachments: { max_files: (a && a.max_files) || 3, accept: (a && a.accept) || ["image", "pdf"], required: !!(a && a.required), max_mb: a && a.max_mb, label: a && a.label },
      notify: Array.isArray(d.notify) ? d.notify.slice() : [], daily_max: d.daily_max || 200 };
  }
  /** The first thing that keeps the form from being saved, in the builder's words, or "". */
  function formProblem(spec) {
    if (!String(spec.label || "").trim()) return T("Isi judul formulir dulu.");
    if (!spec.model) return T("Pilih ke mana data masuk.");
    if (!(spec.fields || []).length) return T("Pilih paling sedikit satu isian.");
    if (!String(spec.thanks || "").trim()) return T("Isi pesan terima kasih dulu.");
    if (spec.consentOn && !String(spec.consent || "").trim()) return T("Isi teks persetujuan dulu.");
    var n = Number(spec.daily_max);
    if (!(n >= 1 && n <= 2000 && Math.floor(n) === n)) return T("Batas kiriman per hari 1 sampai 2000.");
    return "";
  }
  /** The keys of portal/<name>.rk the builder writes, from its state (empty ones left out). */
  function formKeys(spec, old) {
    old = old || {};
    function text(v, was) { var t = String(v || "").trim(); if (!t) return undefined; var o = {}; if (was && typeof was === "object") Object.keys(was).forEach(function (k) { o[k] = was[k]; }); o.id = t; return o; }
    var vis = {};
    VISITOR_KEYS.forEach(function (k) {
      var e = spec.visitor && spec.visitor[k];
      if (e && e.field) vis[k] = e.required ? { field: e.field, required: true } : { field: e.field };
    });
    var keys = {
      model: spec.model,
      label: text(spec.label, old.label),
      intro: text(spec.intro, old.intro),
      visitor: Object.keys(vis).length ? vis : undefined,
      fields: (spec.fields || []).map(function (f) { var o = { field: f.field }; if (typeof f.required === "boolean") o.required = f.required; return o; }),
      thanks: text(spec.thanks, old.thanks),
      consent: spec.consentOn ? text(spec.consent, old.consent) : undefined,
      notify: spec.notify && spec.notify.length ? spec.notify.slice() : undefined,
      daily_max: Number(spec.daily_max) === 200 && old.daily_max === undefined ? undefined : Number(spec.daily_max)
    };
    if (spec.attachOn) {
      var a = spec.attachments || {}, att = { max_files: Number(a.max_files) || 3, accept: (a.accept && a.accept.length ? a.accept : ["image", "pdf"]).slice() };
      if (a.required) att.required = true;
      if (a.max_mb) att.max_mb = a.max_mb;
      if (a.label) att.label = a.label;
      keys.attachments = att;
    }
    return keys;
  }
  var FORM_KEYS = ["model", "label", "intro", "visitor", "fields", "thanks", "consent", "attachments", "notify", "daily_max"];
  function esc(k) { return "/" + String(k).replace(/~/g, "~0").replace(/\//g, "~1"); }
  function same(a, b) { return JSON.stringify(a) === JSON.stringify(b); }
  /** The change set of a form: a new portal/<name>.rk (create with its type, then a patch with the rest, as Ubah
   *  writes new files) or a patch of the existing file (add, replace, remove per key the builder owns). */
  function opsIntakeForm(spec, existing) {
    var path = "portal/" + spec.name + ".rk";
    var old = (existing && existing.parsed) || null;
    var keys = formKeys(spec, old || {});
    var patch = [];
    FORM_KEYS.forEach(function (k) {
      var v = keys[k], had = !!old && Object.prototype.hasOwnProperty.call(old, k);
      if (v === undefined) { if (had) patch.push({ op: "remove", path: esc(k) }); return; }
      if (!had) patch.push({ op: "add", path: esc(k), value: v });
      else if (!same(old[k], v)) patch.push({ op: "replace", path: esc(k), value: v });
    });
    var ops = [];
    if (!old) ops.push({ op: "create", path: path, content: SCHEMA_HEAD + "type: intake\n" });
    if (patch.length) ops.push({ op: "patch", path: path, patch: patch });
    var title = (old ? "Ubah formulir publik " : "Buat formulir publik ") + (String(spec.label || "").trim() || spec.name);
    return { title: title, ops: ops };
  }

  RA.formModels = formModels;
  RA.formFields = formFields;
  RA.visitorOptions = visitorOptions;
  RA.formName = formName;
  RA.formDraft = formDraft;
  RA.specFromFile = specFromFile;
  RA.formProblem = formProblem;
  RA.opsIntakeForm = opsIntakeForm;
  RA.openPages = openPages;
  RA.publicRows = publicRows;
  RA.qrFileName = qrFileName;
  RA.viewsText = viewsText;

  /* ================================================================ UI */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  var TYPES = { catalogue: T("Katalog"), intake: T("Formulir"), booking: T("Reservasi"), page: T("Halaman web") };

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

  function roleLabel(meta, r) { return r === "owner" ? T("Pemilik") : lbl((((meta && meta.roles) || {})[r] || {}).label) || r; }

  /** Buat formulir / Ubah formulir (contract 0129 §6): one drawer, top to bottom on a phone. */
  function FormBuilder(p) {
    var ctx = p.ctx, meta = ctx.meta || {};
    var models = formModels(meta);
    var org = (ctx.me && (ctx.me.orgName || ctx.me.org)) || "";
    var ss = useState(function () {
      if (p.spec) return p.spec;
      var d = formDraft(meta, models.length ? models[0].name : "", org);
      return d;
    }), spec = ss[0], setSpec = ss[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var editing = !!p.existing;
    function put(k, v) { setSpec(function (s0) { var o = {}; Object.keys(s0).forEach(function (x) { o[x] = s0[x]; }); o[k] = v; return o; }); }
    function setModel(m) {
      var d = formDraft(meta, m, org);
      setSpec(function (s0) { d.label = s0.label; d.intro = s0.intro; d.thanks = s0.thanks; d.notify = s0.notify; d.daily_max = s0.daily_max; d.name = s0.name; return d; });
    }
    var fields = formFields(meta, spec.model);
    var chosen = {};
    (spec.fields || []).forEach(function (f) { chosen[f.field] = f; });
    var byName = {};
    fields.forEach(function (f) { byName[f.name] = f; });
    function toggleField(f, on) {
      var list = (spec.fields || []).filter(function (x) { return x.field !== f.name; });
      if (on) {
        list.push({ field: f.name, required: f.required });
        var order = fields.map(function (x) { return x.name; });
        list.sort(function (a, b) { return order.indexOf(a.field) - order.indexOf(b.field); });
      }
      put("fields", list);
    }
    function setRequired(f, on) { put("fields", (spec.fields || []).map(function (x) { return x.field === f.name ? { field: x.field, required: on } : x; })); }
    function setVisitor(k, patch) {
      var v = {};
      VISITOR_KEYS.forEach(function (x) { v[x] = Object.assign({}, (spec.visitor || {})[x] || { field: "", required: false }); });
      Object.assign(v[k], patch);
      if (!v[k].field) v[k].required = false;
      put("visitor", v);
    }
    function setAttach(patch) { put("attachments", Object.assign({}, spec.attachments || {}, patch)); }
    var personal = fields.some(function (f) { return f.personal && chosen[f.name]; }) ||
      VISITOR_KEYS.some(function (k) { var e = (spec.visitor || {})[k]; return e && e.field && visitorOptions(meta, spec.model, k).some(function (o) { return o.name === e.field && o.personal; }); });
    var roles = ["owner"].concat(Object.keys(meta.roles || {}).sort());

    function save(e) {
      if (e) e.preventDefault();
      if (busy) return;
      var problem = formProblem(spec);
      if (problem) { setErr(problem); return; }
      var s1 = Object.assign({}, spec);
      if (!s1.name) s1.name = formName(s1.label, p.taken);
      var change = opsIntakeForm(s1, p.existing);
      if (!change.ops.length) { p.onClose(); return; }
      setBusy(true); setErr(null);
      ctx.api.runChange(change, { canApprove: !!(meta.changesets && meta.changesets.approve) }).then(function (r) {
        setBusy(false);
        var cs = r.cs || {};
        if (cs.status === "invalid") {
          var v = (cs.validation && cs.validation.errors && cs.validation.errors[0]) || {};
          setErr(v.message || T("Formulir tidak bisa disimpan. Periksa isian lalu coba lagi."));
          return;
        }
        p.onDone(r.applied, s1.name);
      }, function (x) { setBusy(false); setErr(errText(x)); });
    }

    var visitorBlock = VISITOR_KEYS.map(function (k) {
      var e = (spec.visitor || {})[k] || { field: "", required: false };
      var opts = [{ value: "", label: T("Tidak ditanya") }].concat(visitorOptions(meta, spec.model, k).map(function (o) { return { value: o.name, label: o.label + (o.personal ? " · " + T("Data pribadi") : "") }; }));
      var title = { name: T("Nama"), phone: T("Nomor telepon"), email: T("Email") }[k];
      return h("div", { key: k, className: "ap-form-visitor" },
        h(R.NativeSelect, { id: "ap-form-v-" + k, label: title, value: e.field, disabled: busy, options: opts, onChange: function (ev) { setVisitor(k, { field: ev.target.value }); } }),
        e.field ? h(R.Checkbox, { id: "ap-form-v-" + k + "-req", label: T("Wajib diisi"), checked: !!e.required, disabled: busy, onChange: function (ev) { setVisitor(k, { required: !!ev.target.checked }); } }) : null);
    });
    var fieldRows = fields.length ? h("ul", { className: "ap-form-fields" }, fields.map(function (f) {
      var c = chosen[f.name], req = c ? (typeof c.required === "boolean" ? c.required : f.required) : false;
      var taken = VISITOR_KEYS.some(function (k) { return ((spec.visitor || {})[k] || {}).field === f.name; });
      return h("li", { key: f.name, className: "ap-form-field" },
        h(R.Checkbox, { id: "ap-form-f-" + f.name, label: f.label + (taken ? " (" + T("dipakai untuk pengunjung") + ")" : ""), checked: !!c, disabled: busy || taken,
          onChange: function (ev) { toggleField(f, !!ev.target.checked); } }),
        f.personal ? h(R.Lozenge, { tone: "info" }, T("Data pribadi")) : null,
        c ? h(R.Checkbox, { id: "ap-form-f-" + f.name + "-req", label: T("Wajib"), checked: req, disabled: busy, onChange: function (ev) { setRequired(f, !!ev.target.checked); } }) : null);
    })) : h("p", { className: "ap-muted" }, T("Data ini tidak punya isian yang bisa diisi dari formulir."));
    var att = spec.attachments || {};
    var accept = (att.accept || ["image", "pdf"]).join("+");
    var footer = [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "s", variant: "primary", loading: busy, disabled: busy, onClick: save }, T("Simpan"))];
    return h(R.Drawer, { open: true, wide: true, title: editing ? T("Ubah formulir") : T("Buat formulir"), icon: "edit", onClose: function () { if (!busy) p.onClose(); }, footer: footer },
      h("form", { className: "ap-form-builder", onSubmit: save, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h(R.DrawerSection, { title: T("Formulir") },
          h(R.Field, { id: "ap-form-label", label: T("Judul formulir"), value: spec.label, disabled: busy, required: true, maxLength: 80, autoComplete: "off",
            hint: T("Misalnya Keluhan pelanggan atau Pendaftaran kelas."), onChange: function (ev) { put("label", ev.target.value); } }),
          h(R.NativeSelect, { id: "ap-form-model", label: T("Data masuk ke"), value: spec.model, disabled: busy || editing,
            options: models.map(function (m) { return { value: m.name, label: m.label }; }), onChange: function (ev) { setModel(ev.target.value); } }),
          h(R.Textarea, { id: "ap-form-intro", label: T("Pengantar (boleh kosong)"), rows: 2, maxLength: 400, value: spec.intro, disabled: busy, onChange: function (ev) { put("intro", ev.target.value); } })),
        h(R.DrawerSection, { title: T("Pengunjung") },
          h("p", { className: "ap-muted" }, T("Pengunjung tidak perlu masuk atau punya akun. Pilih isian yang menyimpan nama, nomor telepon, dan email mereka.")),
          visitorBlock),
        h(R.DrawerSection, { title: T("Isian") }, fieldRows),
        h(R.DrawerSection, { title: T("Lampiran") },
          h(R.Checkbox, { id: "ap-form-att", label: T("Pengunjung boleh menambah foto atau dokumen"), checked: !!spec.attachOn, disabled: busy, onChange: function (ev) { put("attachOn", !!ev.target.checked); } }),
          spec.attachOn ? h(React.Fragment, null,
            h(R.NativeSelect, { id: "ap-form-att-n", label: T("Paling banyak"), value: String(att.max_files || 3), disabled: busy,
              options: [1, 2, 3, 4, 5].map(function (n) { return { value: String(n), label: T("{n} file", { n: n }) }; }), onChange: function (ev) { setAttach({ max_files: Number(ev.target.value) }); } }),
            h(R.NativeSelect, { id: "ap-form-att-kind", label: T("Jenis file"), value: accept, disabled: busy,
              options: [{ value: "image+pdf", label: T("Foto dan PDF") }, { value: "image", label: T("Foto saja") }, { value: "pdf", label: T("PDF saja") }],
              onChange: function (ev) { setAttach({ accept: ev.target.value.split("+") }); } }),
            h(R.Checkbox, { id: "ap-form-att-req", label: T("Wajib melampirkan"), checked: !!att.required, disabled: busy, onChange: function (ev) { setAttach({ required: !!ev.target.checked }); } }),
            h("p", { className: "ap-muted" }, T("Setiap file paling besar {mb} MB.", { mb: att.max_mb || 5 }))) : null),
        h(R.DrawerSection, { title: T("Data pribadi") },
          personal ? h("p", { className: "ap-muted" }, T("Formulir ini mengumpulkan data pribadi. Sesuai UU PDP, minta persetujuan pengunjung sebelum mereka mengirim.")) : null,
          h(R.Checkbox, { id: "ap-form-consent", label: T("Minta persetujuan sebelum mengirim"), checked: !!spec.consentOn, disabled: busy, onChange: function (ev) { put("consentOn", !!ev.target.checked); } }),
          spec.consentOn ? h(R.Textarea, { id: "ap-form-consent-text", label: T("Teks persetujuan"), rows: 3, maxLength: 400, value: spec.consent, disabled: busy, onChange: function (ev) { put("consent", ev.target.value); } }) : null),
        h(R.DrawerSection, { title: T("Setelah terkirim") },
          h(R.Textarea, { id: "ap-form-thanks", label: T("Pesan terima kasih"), rows: 2, maxLength: 400, value: spec.thanks, disabled: busy, required: true, onChange: function (ev) { put("thanks", ev.target.value); } }),
          h("fieldset", { className: "ap-form-notify" }, h("legend", null, T("Beri tahu")),
            roles.map(function (r) {
              var on = (spec.notify || []).indexOf(r) >= 0;
              return h(R.Checkbox, { key: r, id: "ap-form-n-" + r, label: roleLabel(meta, r), checked: on, disabled: busy,
                onChange: function (ev) { put("notify", ev.target.checked ? (spec.notify || []).concat([r]) : (spec.notify || []).filter(function (x) { return x !== r; })); } });
            })),
          h(R.Field, { id: "ap-form-max", label: T("Batas kiriman per hari"), type: "number", inputMode: "numeric", min: 1, max: 2000, value: String(spec.daily_max), disabled: busy, numeric: true,
            hint: T("Melindungi dari kiriman berulang. Lewat dari batas, pengunjung diminta mencoba lagi besok."), onChange: function (ev) { put("daily_max", ev.target.value === "" ? "" : Number(ev.target.value)); } })),
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })));
  }

  function PageSection(p) {
    var ctx = p.ctx, page = p.page;
    var st = useState({ loading: true, links: [], error: null }), s = st[0], set = st[1];
    var ns = useState(0), nonce = ns[0], setNonce = ns[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ds = useState(null), dialog = ds[0], setDialog = ds[1]; // {kind: "add"} | {kind: "close", row}
    var ws = useState(false), posts = ws[0], setPosts = ws[1]; // Tulisan of a blog page (contract 0158 §5)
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
        page.anchor && !readOnly ? h(R.Button, { size: "sm", icon: "add", onClick: function () { setDialog({ kind: "add" }); } }, T("Tambah alamat")) : null,
        page.site && page.type === "intake" && p.canPropose && !readOnly ? h(R.Button, { size: "sm", icon: "edit", onClick: p.onEdit }, T("Ubah formulir")) : null,
        page.type === "page" && page.home ? h(R.Lozenge, { tone: "info" }, T("Beranda")) : null,
        page.type === "page" && page.site && p.canPropose && !readOnly && RA.WebPageBuilder ? h(R.Button, { size: "sm", icon: "edit", onClick: p.onEdit }, T("Ubah halaman")) : null,
        page.type === "page" && page.blog && !readOnly && RA.WebPostsDrawer ? h(R.Button, { size: "sm", icon: "draft", onClick: function () { setPosts(true); } }, T("Tulisan")) : null),
      body, dlg, posts ? h(RA.WebPostsDrawer, { ctx: ctx, page: page, onClose: function () { setPosts(false); } }) : null);
  }

  RA.PublicPagesPage = function PublicPagesPage() {
    var ctx = useContext(RA.Ctx);
    var st = useState({ loading: true, pages: [], all: [], error: null }), s = st[0], set = st[1];
    var bs = useState(null), builder = bs[0], setBuilder = bs[1]; // {spec?, existing?}
    var wb = useState(null), webBuilder = wb[0], setWebBuilder = wb[1]; // a web page's editor (contract 0158 §5): {spec?, existing?}
    var ns = useState(0), nonce = ns[0], setNonce = ns[1];
    useEffect(function () {
      var live = true;
      ctx.api.portalPages().then(function (r) { if (live) set({ loading: false, pages: openPages((r && r.data) || []), all: (r && r.data) || [], error: null }); },
        function (e) { if (live) set({ loading: false, pages: [], all: [], error: e }); });
      return function () { live = false; };
    }, [ctx.meta, nonce]);
    var readOnly = !!ctx.readOnly || !!(ctx.api.previewId && ctx.api.previewId());
    var canPropose = !!(ctx.meta && ctx.meta.changesets && ctx.meta.changesets.propose) && !readOnly;
    function edit(page) {
      ctx.api.file("portal/" + page.name + ".rk").then(function (f) {
        if (!f) { ctx.toast("bad", T("Formulir tidak ditemukan")); return; }
        if (page.type === "page") { setWebBuilder({ spec: RA.webSpecFromFile(page.name, f.parsed), existing: f }); return; }
        setBuilder({ spec: specFromFile(page.name, f.parsed), existing: f });
      }, function (e) { ctx.toast("bad", T("Formulir tidak bisa dibuka"), errText(e)); });
    }
    function done(applied, name, kind) {
      setBuilder(null);
      setWebBuilder(null);
      var web = kind === "page";
      if (applied) {
        if (web) ctx.toast("ok", T("Halaman web disimpan"), T("Nyalakan alamatnya supaya halaman bisa dibuka pengunjung. Halaman yang sudah menyala langsung berubah."));
        else ctx.toast("ok", T("Formulir disimpan"), T("Nyalakan alamatnya supaya formulir bisa dibuka pengunjung."));
        Promise.resolve(ctx.reloadMeta && ctx.reloadMeta()).then(null, function () {}).then(function () { setNonce(function (x) { return x + 1; }); });
      } else ctx.toast("ok", web ? T("Halaman web menunggu persetujuan") : T("Formulir menunggu persetujuan"), T("Lihat di Persetujuan › Sistem."));
    }

    if (s.error && s.error.status === 403) return h(React.Fragment, null, h(R.PageHeader, { title: T("Halaman publik") }), h(RA.ForbiddenState || "div", { what: T("Halaman publik") }));
    var body;
    if (s.error) body = h(R.Alert, { tone: "bad", title: T("Halaman publik tidak bisa dimuat") }, errText(s.error));
    else if (s.loading) body = h(R.Skeleton, { lines: 4 });
    else if (!s.pages.length) body = h("p", { className: "ap-muted" }, canPropose
      ? T("Belum ada halaman publik. Buat formulir untuk menerima pesan, keluhan, atau pendaftaran tanpa mengetik ulang dari WhatsApp.")
      : T("Belum ada halaman yang bisa dibuka untuk umum."));
    else body = s.pages.map(function (pg) { return h(PageSection, { key: pg.name, ctx: ctx, page: pg, canPropose: canPropose, onEdit: function () { edit(pg); } }); });
    var newForm = canPropose && formModels(ctx.meta).length ? h(R.Button, { variant: "primary", icon: "add", onClick: function () { setBuilder({}); } }, T("Buat formulir")) : null;
    var newPage = canPropose && RA.WebPageBuilder ? h(R.Button, { icon: "globe", onClick: function () { setWebBuilder({}); } }, T("Buat halaman web")) : null;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Halaman publik"), actions: newPage && newForm ? h(React.Fragment, null, newPage, newForm) : newPage || newForm }),
      h("div", { className: "rk-shell-content" },
        h("p", { className: "ap-muted" }, T("Halaman yang bisa dibuka siapa saja lewat alamat atau QR, tanpa masuk. Matikan alamat kalau tidak dipakai lagi.")),
        body),
      builder ? h(FormBuilder, { ctx: ctx, spec: builder.spec, existing: builder.existing, taken: s.all.map(function (x) { return x.name; }),
        onClose: function () { setBuilder(null); }, onDone: done }) : null,
      webBuilder ? h(RA.WebPageBuilder, { ctx: ctx, spec: webBuilder.spec, existing: webBuilder.existing, taken: s.all.map(function (x) { return x.name; }), pages: s.all,
        onClose: function () { setWebBuilder(null); }, onDone: function (applied, name) { done(applied, name, "page"); } }) : null);
  };
})(window);
