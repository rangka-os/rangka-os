/* Rangka end-user app: Permintaan data pribadi, personal data requests under UU PDP (contract 0128 §9).
 *
 * RangkaApp.DataRequestsPage({route}) — the owner's register:
 *   #/permintaan-data                        the requests, newest first, by state, with each deadline
 *   #/permintaan-data/baru[/<model>/<name>]  record a request (the form's menu opens it with the record filled in)
 *   #/permintaan-data/<id>                   one request: deadline and its basis, what it reaches, the actions
 * The kernel decides who may (the owner) and carries requests out; this page asks it and says what will happen.
 *
 * Pure helpers (unit-tested in test/datarequests.test.js): dataRequestSubject, pdrSubjectModels, pdrKindLabel,
 * pdrStateLabel, pdrDeadline, pdrBasisText, pdrError, pdrPayload, pdrReasons.
 */
(function (global) {
  "use strict";

  var RA = global.RangkaApp = global.RangkaApp || {};

  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)
  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }
  function enc(s) { return encodeURIComponent(s); }

  /* ================================================================ pure helpers */

  /** Whether a model can be the subject of a request: a document model with a personal field, of its own or in its
   *  child rows (contract 0128 §1). */
  function dataRequestSubject(meta, model) {
    var models = (meta && meta.models) || {};
    var mm = models[model];
    if (!mm || mm.is_child) return false;
    return (mm.fields || []).some(function (f) {
      if (!f) return false;
      if (f.type === "table") return ((models[f.of] || {}).fields || []).some(function (c) { return c && c.personal === true; });
      return f.personal === true;
    });
  }

  /** The one record of a single (settings) model as a record option, named after the model (contract 0112 §5): the
   *  list route answers its record, not a list, so there is nothing to search. null for any other model. */
  function pdrSingleRecord(meta, model) {
    var mm = ((meta && meta.models) || {})[model];
    return mm && mm.single ? { value: model, label: L(mm.label) || model } : null;
  }

  /** The subject models as select options, by label. */
  function pdrSubjectModels(meta) {
    var models = (meta && meta.models) || {};
    return Object.keys(models).filter(function (k) { return dataRequestSubject(meta, k); })
      .map(function (k) { return { value: k, label: L(models[k].label) || k }; })
      .sort(function (a, b) { return a.label < b.label ? -1 : a.label > b.label ? 1 : 0; });
  }

  var KINDS = { access: T("Minta salinan"), correction: T("Perbaiki data"), erasure: T("Hapus data") };
  var STATES = { open: T("Terbuka"), done: T("Selesai"), rejected: T("Ditolak") };
  function pdrKindLabel(kind) { return KINDS[kind] || kind || ""; }
  function pdrStateLabel(state) { return STATES[state] || state || ""; }

  /** The deadline as a lozenge: {text, tone}. Open: "Sisa 41 jam" / "Lewat 5 jam", "(target)" for an erasure, warn
   *  within 24 hours, bad when past. Closed: the state. */
  function pdrDeadline(req) {
    req = req || {};
    if (req.state === "done") return { text: T("Selesai"), tone: "ok" };
    if (req.state === "rejected") return { text: T("Ditolak"), tone: "default" };
    var h = Number(req.due_in_hours);
    var target = req.due_basis === "target" ? T(" (target)") : "";
    if (req.overdue || h < 0) return { text: T("Lewat {n} jam", { n: Math.max(1, Math.abs(Math.floor(h))) }) + target, tone: "bad" };
    if (h < 1) return { text: T("Kurang dari 1 jam lagi") + target, tone: "bad" };
    return { text: T("Sisa {n} jam", { n: h }) + target, tone: h <= 24 ? "warn" : "default" };
  }

  /** Where the deadline comes from (contract 0128 §4). */
  function pdrBasisText(basis) {
    if (basis === "uu_pdp_32_2") return T("Batas UU PDP Pasal 32 ayat (2): akses diberikan paling lambat 3 × 24 jam sejak permintaan diterima.");
    if (basis === "uu_pdp_30_1") return T("Batas UU PDP Pasal 30 ayat (1): perbaikan dilakukan paling lambat 3 × 24 jam sejak permintaan diterima.");
    if (basis === "target") return T("Target 3 × 24 jam. UU PDP tidak menetapkan batas jam untuk penghapusan (Pasal 43 ayat (2) merujuk peraturan lain).");
    return "";
  }

  /** What to tell the owner when a request fails: the kernel's words for its own refusals, the issues of a 422. */
  function pdrError(e) {
    e = e || {};
    var code = e.code || (e.body && e.body.error && e.body.error.code) || "";
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 422) {
      var errs = (e.body && e.body.errors) || [];
      if (errs.length) return errs.map(function (x) { return x.message; }).join(" · ");
      return e.message || T("Isiannya belum benar.");
    }
    if (code === "human_required") return T("Salinan dan penghapusan hanya bisa dilakukan pemilik lewat aplikasi ini.");
    if (code === "permission_denied") return T("Hanya pemilik usaha yang bisa mengurus permintaan data pribadi.");
    if (e.status === 404) return T("Data atau permintaan ini tidak ditemukan.");
    return e.message || T("Terjadi kesalahan. Coba lagi.");
  }

  /** The body of POST /data-requests from the form: trimmed text, received_at as an ISO time (from a datetime-local
   *  value, read in the browser's time zone), corrections only for a correction and only the filled fields. */
  function pdrPayload(form) {
    form = form || {};
    var body = { kind: form.kind, model: form.model, record: String(form.record || "").trim(), requester: String(form.requester || "").trim() };
    var notes = String(form.notes || "").trim();
    if (notes) body.notes = notes;
    if (form.receivedAt) {
      var t = new Date(form.receivedAt);
      if (!isNaN(t.getTime())) body.received_at = t.toISOString().replace(/\.\d{3}Z$/, "Z");
    }
    if (form.kind === "correction") {
      var c = {};
      Object.keys(form.corrections || {}).forEach(function (k) {
        var v = form.corrections[k];
        if (v != null && String(v).trim() !== "") c[k] = String(v).trim();
      });
      body.corrections = c;
    }
    return body;
  }

  /** Grounds a refusal may rest on, offered as suggestions (UU PDP Pasal 33 and Pasal 15 ayat (1)); the reason is the
   *  owner's own words. */
  function pdrReasons(kind) {
    var out = [
      T("Data ini masih wajib kami simpan untuk pembukuan dan pajak (UU KUP Pasal 28 ayat (11))."),
      T("Identitas pemohon belum bisa kami pastikan sebagai pemilik data.")
    ];
    if (kind === "access") {
      out.push(T("Memberi akses akan mengungkap data pribadi orang lain (UU PDP Pasal 33)."));
      out.push(T("Memberi akses membahayakan keamanan atau kesehatan pemohon atau orang lain (UU PDP Pasal 33)."));
    }
    if (kind === "erasure") out.push(T("Data diperlukan untuk proses hukum yang sedang berjalan."));
    return out;
  }

  RA.dataRequestSubject = dataRequestSubject;
  RA.pdrSubjectModels = pdrSubjectModels;
  RA.pdrSingleRecord = pdrSingleRecord;
  RA.pdrKindLabel = pdrKindLabel;
  RA.pdrStateLabel = pdrStateLabel;
  RA.pdrDeadline = pdrDeadline;
  RA.pdrBasisText = pdrBasisText;
  RA.pdrError = pdrError;
  RA.pdrPayload = pdrPayload;
  RA.pdrReasons = pdrReasons;

  /* ================================================================ the page */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function when(iso) { return RA.historyTime ? RA.historyTime(iso) : iso; }
  function back(ctx) { ctx.navigate("#/permintaan-data"); }

  function Deadline(p) {
    var d = pdrDeadline(p.req);
    return h(R.Lozenge, { tone: d.tone }, d.text);
  }

  function RequestList(p) {
    var ctx = p.ctx;
    var ss = useState(""), state = ss[0], setState = ss[1];
    var ls = useState({ items: null, next: null, counts: null, error: null, busy: false }), s = ls[0], setS = ls[1];
    var ts = useState(0), tick = ts[0], setTick = ts[1];

    function load(before) {
      var dead = false;
      setS(function (cur) { return Object.assign({}, cur, { busy: true, error: null }, before ? {} : { items: null }); });
      ctx.api.dataRequests({ state: state, before: before }).then(function (r) {
        if (dead) return;
        setS(function (cur) { return { items: before ? (cur.items || []).concat(r.data || []) : r.data || [], next: r.next || null, counts: r.counts || null, error: null, busy: false }; });
      }, function (e) { if (!dead) setS(function (cur) { return Object.assign({}, cur, { busy: false, error: e }); }); });
      return function () { dead = true; };
    }
    useEffect(function () { return load(null); }, [state, tick, ctx.me && ctx.me.org]);

    var body;
    if (s.error && s.items === null) {
      body = h(R.Alert, { tone: "bad", title: T("Daftar permintaan tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, pdrError(s.error));
    } else if (s.items === null) {
      body = h(React.Fragment, null, h(R.Skeleton, { variant: "card", height: 120 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat…")));
    } else if (!s.items.length) {
      body = state
        ? h(R.EmptyState, { title: T("Tidak ada permintaan {state}", { state: pdrStateLabel(state).toLowerCase() }) }, T("Pilih status lain untuk melihat permintaan lainnya."))
        : h(R.EmptyState, { title: T("Belum ada permintaan data pribadi"), actions: h(R.Button, { variant: "primary", onClick: function () { ctx.navigate("#/permintaan-data/baru"); } }, T("Catat permintaan")) },
          T("Kalau pelanggan atau karyawan minta salinan datanya, minta datanya diperbaiki, atau minta datanya dihapus, catat di sini supaya batas waktunya terpantau."));
    } else {
      body = h(React.Fragment, null,
        h("ul", { className: "ap-inbox ap-trash-list", "aria-label": T("Permintaan data pribadi") }, s.items.map(function (it) {
          var hash = "#/permintaan-data/" + enc(it.id);
          return h("li", { key: it.id, className: "ap-inbox-row" },
            h("div", { className: "ap-inbox-main" },
              h("div", { className: "ap-inbox-head" }, h("a", { className: "ap-inbox-party", href: hash }, pdrKindLabel(it.kind) + " · " + (it.title || it.record))),
              h("div", { className: "ap-inbox-sub" },
                h("span", { className: "ap-inbox-doc" }, (it.model_label || it.model) + " " + it.record),
                h(Deadline, { req: it })),
              h("span", { className: "ap-muted" }, T("Dari {who} · diterima {when}", { who: it.requester, when: when(it.received_at) }))),
            h(R.Button, { onClick: function () { ctx.navigate(hash); } }, T("Buka")));
        })),
        s.error ? h(R.Alert, { tone: "bad", title: pdrError(s.error) }) : null,
        s.next ? h("div", { className: "ap-hist-more" }, h(R.Button, { variant: "quiet", disabled: s.busy, onClick: function () { load(s.next); } }, s.busy ? T("Memuat…") : T("Muat lebih banyak"))) : null);
    }
    var c = s.counts;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Permintaan data pribadi"), actions: ctx.readOnly ? null : h(R.Button, { variant: "primary", icon: "add", onClick: function () { ctx.navigate("#/permintaan-data/baru"); } }, T("Catat permintaan")) }),
      h("div", { className: "rk-shell-content" },
        h("p", { className: "ap-muted" }, T("Hak orang atas data pribadinya menurut UU 27/2022: minta salinan, memperbaiki, dan menghapus. Salinan dan perbaikan paling lambat 3 × 24 jam sejak permintaan diterima.")),
        c && (c.overdue || c.due_soon) ? h(R.Alert, { tone: c.overdue ? "bad" : "warn", title: c.overdue ? T("{n} permintaan lewat batas waktu", { n: c.overdue }) : T("{n} permintaan jatuh tempo dalam 24 jam", { n: c.due_soon }) },
          T("Selesaikan atau tolak dengan alasan, lalu beri tahu pemohon.")) : null,
        h("div", { className: "ap-cat-tools" },
          h(R.NativeSelect, { id: "ap-pdr-state", label: T("Status"), className: "ap-trash-model", value: state,
            options: [{ value: "", label: T("Semua") }, { value: "open", label: T("Terbuka") }, { value: "done", label: T("Selesai") }, { value: "rejected", label: T("Ditolak") }],
            onChange: function (e) { setState(e.target.value); } })),
        body));
  }

  function nowLocal() {
    var d = new Date(), pad = function (n) { return (n < 10 ? "0" : "") + n; };
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) + "T" + pad(d.getHours()) + ":" + pad(d.getMinutes());
  }

  function NewRequest(p) {
    var ctx = p.ctx, route = p.route || {};
    var models = pdrSubjectModels(ctx.meta);
    var fs = useState({ kind: "access", model: route.model && dataRequestSubject(ctx.meta, route.model) ? route.model : (models[0] || {}).value || "",
      record: route.record || "", requester: "", notes: "", receivedAt: nowLocal(), corrections: {} }), f = fs[0], setF = fs[1];
    var os = useState([]), opts = os[0], setOpts = os[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    function set(k, v) { setF(function (cur) { var n = Object.assign({}, cur); n[k] = v; return n; }); }

    // suggestions for the record: the list route's search, a short pause after typing
    useEffect(function () {
      var dead = false;
      if (!f.model) return undefined;
      var one = pdrSingleRecord(ctx.meta, f.model);
      if (one) {
        setOpts([one]);
        if (!f.record) set("record", one.value);
        return undefined;
      }
      var t = setTimeout(function () {
        ctx.api.list(f.model, { q: f.record.trim(), limit: 8 }).then(function (r) {
          if (dead) return;
          var mm = ctx.meta.models[f.model] || {};
          setOpts((r.data || []).map(function (x) { return { value: x.name, label: mm.title_field && x[mm.title_field] ? String(x[mm.title_field]) : "" }; }));
        }, function () { if (!dead) setOpts([]); });
      }, 250);
      return function () { dead = true; clearTimeout(t); };
    }, [f.model, f.record]);

    var mm = (ctx.meta.models || {})[f.model] || {};
    var personal = (mm.fields || []).filter(function (x) { return x && x.personal === true && x.type !== "table" && !x.hidden; });
    function submit(e) {
      if (e) e.preventDefault();
      if (busy) return;
      setBusy(true);
      setErr(null);
      ctx.api.createDataRequest(pdrPayload(f)).then(function (r) {
        setBusy(false);
        ctx.toast("ok", T("Permintaan dicatat"), T("Batas waktunya {when}.", { when: when(r.due_at) }));
        ctx.navigate("#/permintaan-data/" + enc(r.id));
      }, function (x) { setBusy(false); setErr(pdrError(x)); });
    }
    var crumbs = [{ label: T("Permintaan data pribadi"), onClick: function () { back(ctx); } }];
    if (!models.length) {
      return h(React.Fragment, null, h(R.PageHeader, { breadcrumbs: crumbs, onBack: function () { back(ctx); }, title: T("Catat permintaan") }),
        h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: T("Belum ada isian data pribadi") }, T("Tandai isian seperti nama, nomor HP dan surel pelanggan sebagai data pribadi dulu."))));
    }
    return h(React.Fragment, null,
      h(R.PageHeader, { breadcrumbs: crumbs, onBack: function () { back(ctx); }, title: T("Catat permintaan") }),
      h("form", { className: "rk-shell-content ap-pdr-form", onSubmit: submit, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: T("Belum bisa dicatat") }, err) : null,
        h(R.RadioGroup, { label: T("Jenis permintaan"), name: "ap-pdr-kind", value: f.kind, onChange: function (v) { set("kind", v); }, options: [
          { value: "access", label: T("Minta salinan"), hint: T("Orang itu minta salinan datanya (Pasal 7 dan 32). Batas 3 × 24 jam.") },
          { value: "correction", label: T("Perbaiki data"), hint: T("Datanya salah atau sudah berubah (Pasal 6 dan 30). Batas 3 × 24 jam.") },
          { value: "erasure", label: T("Hapus data"), hint: T("Datanya diminta dihapus (Pasal 8 dan 43). Faktur dan transaksi tetap ada, data pribadinya diganti.") }] }),
        h(R.NativeSelect, { id: "ap-pdr-model", label: T("Jenis data"), value: f.model, options: models, onChange: function (e) { setF(function (cur) { return Object.assign({}, cur, { model: e.target.value, record: "", corrections: {} }); }); } }),
        h(R.Field, { id: "ap-pdr-record", label: T("Data milik siapa"), required: true, value: f.record, list: "ap-pdr-records", autoComplete: "off",
          hint: T("Ketik nama atau nomornya, lalu pilih dari saran."), onChange: function (e) { set("record", e.target.value); } }),
        h("datalist", { id: "ap-pdr-records" }, opts.map(function (o) { return h("option", { key: o.value, value: o.value, label: o.label }); })),
        h(R.Field, { id: "ap-pdr-requester", label: T("Siapa yang meminta, lewat apa"), required: true, value: f.requester, maxLength: 200,
          placeholder: T("Bu Sari lewat WhatsApp"), onChange: function (e) { set("requester", e.target.value); } }),
        h(R.Field, { id: "ap-pdr-received", label: T("Diterima pada"), type: "datetime-local", value: f.receivedAt,
          hint: T("Batas waktunya dihitung dari sini."), onChange: function (e) { set("receivedAt", e.target.value); } }),
        f.kind === "correction" ? h("fieldset", { className: "ap-pdr-corr" }, h("legend", null, T("Data yang benar")),
          personal.length ? personal.map(function (x) {
            return h(R.Field, { key: x.name, id: "ap-pdr-c-" + x.name, label: L(x.label) || x.name, type: x.type === "date" ? "date" : x.type === "email" ? "email" : "text",
              value: f.corrections[x.name] || "", onChange: function (e) { var v = e.target.value; setF(function (cur) { var c = Object.assign({}, cur.corrections); c[x.name] = v; return Object.assign({}, cur, { corrections: c }); }); } });
          }) : h("p", { className: "ap-muted" }, T("Jenis data ini tidak punya isian data pribadi yang bisa diperbaiki langsung.")),
          h("p", { className: "ap-muted" }, T("Isi hanya yang diperbaiki; yang kosong tidak diubah."))) : null,
        h(R.Textarea, { id: "ap-pdr-notes", label: T("Catatan"), value: f.notes, maxLength: 2000, rows: 3, onChange: function (e) { set("notes", e.target.value); } }),
        h("div", { className: "ap-pdr-acts" },
          h(R.Button, { onClick: function () { back(ctx); } }, T("Batal")),
          h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy }, T("Catat permintaan")))));
  }

  function download(blob, filename) {
    var url = URL.createObjectURL(blob);
    var a = global.document.createElement("a");
    a.href = url;
    a.download = filename;
    global.document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
  }

  function RequestDetail(p) {
    var ctx = p.ctx, id = p.id;
    var ss = useState({ req: null, error: null }), s = ss[0], setS = ss[1];
    var ts = useState(0), tick = ts[0], setTick = ts[1];
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var ms = useState(null), msg = ms[0], setMsg = ms[1];
    var cs = useState(false), confirm = cs[0], setConfirm = cs[1];
    var rs = useState(null), reject = rs[0], setReject = rs[1];

    useEffect(function () {
      var dead = false;
      setS({ req: null, error: null });
      ctx.api.dataRequest(id).then(function (r) { if (!dead) setS({ req: r, error: null }); }, function (e) { if (!dead) setS({ req: null, error: e }); });
      return function () { dead = true; };
    }, [id, tick]);

    var crumbs = [{ label: T("Permintaan data pribadi"), onClick: function () { back(ctx); } }];
    if (s.error) {
      return h(React.Fragment, null, h(R.PageHeader, { breadcrumbs: crumbs, onBack: function () { back(ctx); }, title: T("Permintaan") }),
        h("div", { className: "rk-shell-content" }, h(R.Alert, { tone: "bad", title: T("Tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, pdrError(s.error))));
    }
    var r = s.req;
    if (!r) {
      return h(React.Fragment, null, h(R.PageHeader, { breadcrumbs: crumbs, onBack: function () { back(ctx); }, title: T("Permintaan") }),
        h("div", { className: "rk-shell-content" }, h(R.Skeleton, { variant: "card", height: 220 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat…"))));
    }
    function act(name, fn, ok) {
      if (busy) return;
      setBusy(name);
      setMsg(null);
      fn().then(function (x) {
        setBusy(null);
        if (ok) ctx.toast("ok", ok);
        setTick(function (t) { return t + 1; });
        return x;
      }, function (e) { setBusy(null); setMsg(pdrError(e)); });
    }
    function exportZip() {
      act("export", function () { return ctx.api.dataRequestExport(r.id).then(function (f) { download(f.blob, f.filename); }); }, T("Salinan diunduh"));
    }
    var open = r.state === "open" && !ctx.readOnly;
    var scope = r.scope || { linked: [], personal_fields: [], subject: {} };
    var acts = [];
    if (open) {
      acts.push(h(R.Button, { key: "reject", disabled: !!busy, onClick: function () { setReject(""); } }, T("Tolak")));
      if (r.kind === "access") {
        acts.push(h(R.Button, { key: "export", icon: "download", disabled: !!busy || scope.too_large, loading: busy === "export", onClick: exportZip }, T("Unduh salinan (ZIP)")));
        acts.push(h(R.Button, { key: "done", variant: "primary", icon: "check", disabled: !!busy || !r.exported_at, loading: busy === "complete",
          title: r.exported_at ? undefined : T("Unduh salinannya dulu"), onClick: function () { act("complete", function () { return ctx.api.completeDataRequest(r.id); }, T("Ditandai sudah diserahkan")); } }, T("Tandai sudah diserahkan")));
      }
      if (r.kind === "correction") acts.push(h(R.Button, { key: "done", variant: "primary", icon: "check", disabled: !!busy, loading: busy === "complete",
        onClick: function () { act("complete", function () { return ctx.api.completeDataRequest(r.id); }, T("Data diperbaiki")); } }, T("Terapkan perbaikan")));
      if (r.kind === "erasure") acts.push(h(R.Button, { key: "done", variant: "danger", icon: "delete", disabled: !!busy || scope.too_large, loading: busy === "complete",
        onClick: function () { setConfirm(true); } }, T("Hapus data pribadi")));
    } else if (r.state !== "open" && !r.notified_at && !ctx.readOnly) {
      acts.push(h(R.Button, { key: "notified", variant: "primary", icon: "send", disabled: !!busy, loading: busy === "notified",
        onClick: function () { act("notified", function () { return ctx.api.notifiedDataRequest(r.id); }, T("Ditandai sudah diberi tahu")); } }, T("Tandai pemohon sudah diberi tahu")));
    } else if (r.state === "done" && r.kind === "access" && !ctx.readOnly) {
      acts.push(h(R.Button, { key: "export", icon: "download", disabled: !!busy, loading: busy === "export", onClick: exportZip }, T("Unduh salinan lagi")));
    }
    var facts = [
      [T("Jenis"), pdrKindLabel(r.kind)],
      [T("Data"), (r.model_label || r.model) + " " + r.record + (r.title ? " · " + r.title : "")],
      [T("Diminta oleh"), r.requester],
      [T("Diterima"), when(r.received_at)],
      [r.due_basis === "target" ? T("Target selesai") : T("Batas waktu"), when(r.due_at)],
      [T("Status"), pdrStateLabel(r.state) + (r.closed_at ? " · " + when(r.closed_at) : "")]
    ];
    if (r.notes) facts.push([T("Catatan"), r.notes]);
    if (r.reason) facts.push([T("Alasan ditolak"), r.reason]);
    if (r.exported_at) facts.push([T("Salinan diunduh"), when(r.exported_at)]);
    if (r.notified_at) facts.push([T("Pemohon diberi tahu"), when(r.notified_at)]);
    var labels = {};
    ((ctx.meta.models[r.model] || {}).fields || []).forEach(function (x) { labels[x.name] = L(x.label) || x.name; });
    var linkedCount = (scope.linked || []).reduce(function (n, g) { return n + (g.count || 0) + (g.in_trash || 0); }, 0);
    return h(React.Fragment, null,
      h(R.PageHeader, { breadcrumbs: crumbs, onBack: function () { back(ctx); }, title: pdrKindLabel(r.kind) + " · " + (r.title || r.record), status: h(Deadline, { req: r }), actions: acts.length ? acts : null }),
      h("div", { className: "rk-shell-content ap-trash" },
        msg ? h(R.Alert, { tone: "bad", title: T("Tidak bisa dilanjutkan") }, msg) : null,
        r.state === "open" ? h("p", { className: "ap-muted" }, pdrBasisText(r.due_basis)) : null,
        scope.too_large ? h(R.Alert, { tone: "bad", title: T("Terlalu banyak data") }, T("Data orang ini ada di lebih dari 5.000 record. Hubungi kami untuk menyelesaikannya.")) : null,
        r.state === "done" && r.kind === "erasure" ? h(R.Alert, { tone: "info", title: T("Data pribadinya sudah diganti") },
          T("Cadangan (backup) yang dibuat sebelum hari ini masih menyimpan data lama sampai kedaluwarsa. Kalau cadangan lama dipulihkan, ulangi penghapusan ini.")) : null,
        h("dl", { className: "ap-trash-facts" }, facts.map(function (x) { return h(React.Fragment, { key: x[0] }, h("dt", null, x[0]), h("dd", null, x[1])); })),
        r.kind === "correction" ? h("section", { className: "ap-trash-sec", "aria-label": T("Perbaikan") }, h("h2", null, T("Perbaikan")),
          h("ul", { className: "ap-hist-lines" }, Object.keys(r.corrections || {}).map(function (k) {
            return h("li", { key: k, className: "ap-hist-line" }, h("span", { className: "ap-hist-label" }, labels[k] || k), h("span", { className: "ap-hist-val" }, h("b", null, String(r.corrections[k]))));
          }))) : null,
        h("section", { className: "ap-trash-sec", "aria-label": T("Yang tercakup") }, h("h2", null, T("Yang tercakup")),
          h("p", null, (scope.subject && scope.subject.live ? (r.model_label || r.model) + " " + r.record : T("Data di Sampah")) +
            (linkedCount ? T(", dan {n} data lain yang menautkannya:", { n: linkedCount }) : T(", tanpa data lain yang menautkannya."))),
          (scope.linked || []).length ? h("ul", { className: "ap-hist-lines" }, scope.linked.map(function (g) {
            return h("li", { key: g.model + "." + g.field, className: "ap-hist-line" }, h("span", { className: "ap-hist-label" }, g.model_label),
              h("span", { className: "ap-hist-val" }, T("{n} data", { n: g.count }) + (g.in_trash ? T(" + {n} di Sampah", { n: g.in_trash }) : "") +
                (g.personal_fields && g.personal_fields.length ? "" : T(" · tanpa isian data pribadi"))));
          })) : null,
          (scope.personal_fields || []).length ? h("p", { className: "ap-muted" }, T("Isian data pribadi: {fields}.", { fields: scope.personal_fields.map(function (x) { return x.label; }).join(", ") })) : null),
        r.kind === "erasure" && r.state === "open" ? h("section", { className: "ap-trash-sec", "aria-label": T("Yang terjadi") }, h("h2", null, T("Yang terjadi saat dihapus")),
          h("ul", { className: "ap-pdr-what" },
            h("li", null, T("Isian data pribadi di semua data di atas diganti “Dihapus-…” atau dikosongkan, juga di riwayat perubahan dan di Sampah.")),
            h("li", null, T("Faktur dan transaksi tetap ada dengan nomor, tanggal dan nilai yang sama, karena wajib disimpan untuk pajak.")),
            h("li", null, T("Komentar dan lampiran pada {record} dihapus; komentar di data lain dibersihkan dari nama dan kontaknya.", { record: (r.model_label || r.model) + " " + r.record })),
            h("li", null, T("Tidak bisa dibatalkan.")))) : null),
      confirm ? h(R.Dialog, { variant: "danger", icon: "warning", title: T("Hapus data pribadi {name}?", { name: r.title || r.record }), confirmLabel: T("Ya, hapus data pribadinya"), cancelLabel: T("Kembali"),
        onClose: function () { setConfirm(false); }, onConfirm: function () { setConfirm(false); act("complete", function () { return ctx.api.completeDataRequest(r.id); }, T("Data pribadi dihapus")); } },
        T("Data pribadi di {n} data diganti untuk selamanya dan tidak bisa dikembalikan. Cadangan yang dibuat sebelumnya masih menyimpannya sampai kedaluwarsa.", { n: 1 + linkedCount })) : null,
      reject !== null ? h(R.Dialog, { title: T("Tolak permintaan"), confirmLabel: T("Tolak permintaan"), cancelLabel: T("Kembali"), onClose: function () { setReject(null); },
        onConfirm: function () { var why = reject; setReject(null); act("reject", function () { return ctx.api.rejectDataRequest(r.id, why); }, T("Permintaan ditolak")); } },
        h(R.Textarea, { id: "ap-pdr-reason", label: T("Alasan (disampaikan ke pemohon)"), value: reject, maxLength: 1000, rows: 3, onChange: function (e) { setReject(e.target.value); } }),
        h("p", { className: "ap-muted" }, T("Contoh alasan:")),
        h("ul", { className: "ap-pdr-reasons" }, pdrReasons(r.kind).map(function (t) {
          return h("li", { key: t }, h("button", { type: "button", className: "ap-pdr-reason", onClick: function () { setReject(t); } }, t));
        })),
        h("p", { className: "ap-muted" }, T("Soal kewajiban hukumnya secara pasti, sebaiknya tanya konsultan hukum."))) : null);
  }

  RA.DataRequestsPage = function DataRequestsPage(p) {
    var ctx = useContext(RA.Ctx);
    var route = p.route || {};
    if (route.isNew) return h(NewRequest, { key: "new/" + (route.model || "") + "/" + (route.record || ""), ctx: ctx, route: route });
    if (route.id) return h(RequestDetail, { key: route.id, ctx: ctx, id: route.id });
    return h(RequestList, { ctx: ctx });
  };
})(window);
