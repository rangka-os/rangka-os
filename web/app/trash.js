/* Rangka end-user app: Sampah, the restore bin of deleted records (contract 0104 §10).
 *
 * RangkaApp.TrashPage({route}) — #/sampah lists the deleted records the person may see, newest first (GET
 * /api/v1/trash): search over the name and title, a filter per model, who deleted each and when, and how many days are
 * left before it is purged. #/sampah/<model>/<uid> shows one entry (GET /api/v1/trash/<model>/<uid>): its fields and
 * child rows read only, its files, Pulihkan (can_restore) and, for the owner, Hapus permanen. The owner also has
 * Kosongkan Sampah on the list (every entry, or the filtered model's). The kernel already left
 * out every field hidden from the viewer; fields with hidden: true are left out here as on the form.
 *
 * Pure helpers (unit-tested in test/trash.test.js): trashDaysLeft, trashPurgeText, trashError, trashFields,
 * trashTitle, trashHash.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }
  function enc(s) { return encodeURIComponent(s); }
  function text(f, v) { return RA.historyText ? RA.historyText(f, v) : v == null || v === "" ? "kosong" : String(v); }

  /* ================================================================ pure helpers */

  /** Whole days from now until purgeAt (0 on the last day, never below 0); null when purgeAt is not a date. */
  function trashDaysLeft(purgeAt, now) {
    var t = new Date(purgeAt).getTime();
    if (!purgeAt || isNaN(t)) return null;
    var d = Math.floor((t - (now == null ? Date.now() : now)) / 86400000);
    return d < 0 ? 0 : d;
  }

  /** "Terhapus permanen dalam 12 hari" / "… besok" / "… hari ini". */
  function trashPurgeText(purgeAt, now) {
    var d = trashDaysLeft(purgeAt, now);
    if (d == null) return "";
    if (d === 0) return T("Terhapus permanen hari ini");
    if (d === 1) return T("Terhapus permanen besok");
    return "Terhapus permanen dalam " + d + " hari";
  }

  /** What to tell the person when a restore or purge fails: the kernel's own words for name_taken and link_gone, the
   *  checks of a save for a validation error, and plain words for access and connection problems. */
  function trashError(e) {
    e = e || {};
    var code = e.code || (e.body && e.body.error && e.body.error.code) || "";
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 422) {
      var errs = (e.body && e.body.errors) || [];
      return errs.length ? "Tidak bisa dipulihkan: " + errs.map(function (x) { return x.message; }).join(" · ") : e.message || T("Tidak bisa dipulihkan.");
    }
    if (code === "name_taken" || code === "link_gone") return e.message;
    if (code === "human_required") return T("Menghapus permanen hanya bisa dilakukan pemilik lewat aplikasi.");
    if (e.status === 403) return T("Kamu tidak punya akses untuk ini.");
    if (e.status === 404) return T("Data ini sudah tidak ada di Sampah.");
    return e.message || T("Terjadi kesalahan. Coba lagi.");
  }

  /** The heading of an entry: its title, else its name. */
  function trashTitle(item) {
    item = item || {};
    return item.title || item.name || "";
  }

  function trashHash(item) {
    return "#/sampah/" + enc(item.model) + "/" + enc(item.uid);
  }

  /** An entry's record as lines to show, in the model's field order: {fields: [{label, value}], tables: [{label, rows:
   *  [[{label, value}]]}]}. Empty fields and fields with hidden: true are left out; a model the site no longer has
   *  (owner only) shows its keys as they are. */
  function trashFields(record, models, model) {
    record = record || {};
    var mm = (models || {})[model];
    var skip = { name: 1, docstatus: 1, amended_from: 1, created_by: 1, created_at: 1, modified_at: 1, status: 1, idx: 1, parent: 1, parent_field: 1 };
    function empty(v) { return v == null || v === "" || (Array.isArray(v) && !v.length); }
    function lines(m, rec) {
      var out = [];
      var fs = m ? (m.fields || []) : Object.keys(rec).map(function (k) { return { name: k }; });
      fs.forEach(function (f) {
        if (skip[f.name] || f.hidden || f.type === "table" || !(f.name in rec) || empty(rec[f.name])) return;
        out.push({ label: L(f.label) || f.name, value: text(m ? f : null, rec[f.name]) });
      });
      return out;
    }
    var tables = [];
    ((mm && mm.fields) || []).forEach(function (f) {
      if (f.type !== "table" || f.hidden || !Array.isArray(record[f.name]) || !record[f.name].length) return;
      var cm = (models || {})[f.of];
      tables.push({ label: L(f.label) || f.name, rows: record[f.name].map(function (r) { return lines(cm, r || {}); }) });
    });
    return { fields: lines(mm, record), tables: tables };
  }

  RA.trashDaysLeft = trashDaysLeft;
  RA.trashPurgeText = trashPurgeText;
  RA.trashError = trashError;
  RA.trashTitle = trashTitle;
  RA.trashHash = trashHash;
  RA.trashFields = trashFields;

  /* ================================================================ the page */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function who(item) { return RA.historyWho ? RA.historyWho({ actor: item.deleted_by, actor_kind: item.actor_kind }) : item.deleted_by; }
  function when(iso) { return RA.historyTime ? RA.historyTime(iso) : iso; }
  function modelOptions(meta) {
    var models = (meta && meta.models) || {};
    return Object.keys(models).filter(function (k) { return models[k].trash === true; })
      .map(function (k) { return { value: k, label: L(models[k].label) || k }; })
      .sort(function (a, b) { return a.label < b.label ? -1 : a.label > b.label ? 1 : 0; });
  }

  function TrashList(p) {
    var ctx = p.ctx;
    var qs = useState(""), q = qs[0], setQ = qs[1];
    var dq = useState(""), query = dq[0], setQuery = dq[1];
    var ms = useState(""), model = ms[0], setModel = ms[1];
    var ss = useState({ items: null, next: null, days: null, error: null, busy: false }), s = ss[0], setS = ss[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var es = useState(false), confirmEmpty = es[0], setConfirmEmpty = es[1];
    var bs = useState(false), emptying = bs[0], setEmptying = bs[1];
    var owner = (((ctx.meta && ctx.meta.user) || {}).roles || []).indexOf("owner") >= 0;

    // Kosongkan Sampah: the kernel empties for a bounded time per request and answers more; ask again until done.
    function empty() {
      setConfirmEmpty(false);
      setEmptying(true);
      var total = 0;
      function round(left) {
        return ctx.api.purgeTrashMany(model ? { all: true, model: model } : { all: true }).then(function (r) {
          total += (r && r.purged) || 0;
          return r && r.more && left > 1 ? round(left - 1) : r;
        });
      }
      round(50).then(function (r) {
        setEmptying(false);
        if (r && r.more) ctx.toast("warn", T("Sampah belum kosong"), total + " data dihapus permanen; sisanya bisa dikosongkan lagi.");
        else ctx.toast("info", T("Sampah dikosongkan"), total + " data dihapus permanen.");
        setTick(function (x) { return x + 1; });
      }, function (e) { setEmptying(false); setTick(function (x) { return x + 1; }); ctx.toast("bad", T("Sampah tidak bisa dikosongkan"), trashError(e)); });
    }

    useEffect(function () { // a short pause after typing, so each key does not ask the server
      var t = setTimeout(function () { setQuery(q.trim()); }, 250);
      return function () { clearTimeout(t); };
    }, [q]);

    // A page may come back empty with next: the kernel scans a bounded slice of Sampah per request and matches the
    // search only on what this person can see. Ask on (up to 10 slices) until something shows or Sampah ends.
    function load(before) {
      var dead = false;
      setS(function (cur) { return Object.assign({}, cur, { busy: true, error: null }, before ? {} : { items: null }); });
      function step(cursor, got, left) {
        return ctx.api.trash({ model: model, q: query, before: cursor }).then(function (r) {
          var items = got.concat(r.data || []);
          if (!dead && !items.length && r.next && left > 1) return step(r.next, items, left - 1);
          return { items: items, next: r.next || null, days: r.retention_days || null };
        });
      }
      step(before, [], 10).then(function (r) {
        if (dead) return;
        setS(function (cur) {
          return { items: before ? (cur.items || []).concat(r.items) : r.items, next: r.next, days: r.days, error: null, busy: false };
        });
      }, function (e) { if (!dead) setS(function (cur) { return Object.assign({}, cur, { busy: false, error: e }); }); });
      return function () { dead = true; };
    }
    useEffect(function () { return load(null); }, [model, query, tick, ctx.me && ctx.me.org]);

    var opts = [{ value: "", label: T("Semua jenis data") }].concat(modelOptions(ctx.meta));
    var body;
    if (s.error && s.items === null) {
      body = h(R.Alert, { tone: "bad", title: T("Sampah tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) },
        s.error.status === 0 ? T("Server tidak terjangkau.") : s.error.message);
    } else if (s.items === null) {
      body = h(React.Fragment, null, h(R.Skeleton, { variant: "card", height: 120 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat…")));
    } else if (!s.items.length && !s.next) {
      body = query || model
        ? h(R.EmptyState, { title: T("Tidak ada yang cocok") }, T("Coba kata lain, atau pilih semua jenis data."))
        : h(R.EmptyState, { title: T("Sampah kosong") }, T("Data yang dihapus muncul di sini dan bisa dipulihkan sebelum terhapus permanen."));
    } else {
      body = h(React.Fragment, null,
        s.items.length ? h("ul", { className: "ap-inbox ap-trash-list", "aria-label": T("Data di Sampah") }, s.items.map(function (it) {
          return h("li", { key: it.id, className: "ap-inbox-row" },
            h("div", { className: "ap-inbox-main" },
              h("div", { className: "ap-inbox-head" }, h("a", { className: "ap-inbox-party", href: trashHash(it) }, trashTitle(it))),
              h("div", { className: "ap-inbox-sub" },
                h("span", { className: "ap-inbox-doc" }, it.model_label || it.model, it.title ? " · " + it.name : ""),
                h(R.Lozenge, { tone: trashDaysLeft(it.purge_at) <= 3 ? "warn" : "default" }, trashPurgeText(it.purge_at))),
              h("span", { className: "ap-muted" }, "Dihapus oleh " + who(it) + " · " + when(it.deleted_at) + (it.attachments ? " · " + it.attachments + " lampiran" : ""))),
            h(R.Button, { onClick: function () { ctx.navigate(trashHash(it)); } }, T("Buka")));
        })) : h("p", { className: "ap-muted" }, T("Belum ada yang bisa kamu lihat di bagian ini.")),
        s.error ? h(R.Alert, { tone: "bad", title: trashError(s.error) }) : null,
        s.next ? h("div", { className: "ap-hist-more" }, h(R.Button, { variant: "quiet", disabled: s.busy, onClick: function () { load(s.next); } }, s.busy ? T("Memuat…") : T("Muat lebih banyak"))) : null);
    }
    var modelLabel = model ? (opts.filter(function (o) { return o.value === model; })[0] || {}).label || model : "";
    var canEmpty = owner && !ctx.readOnly && s.items && s.items.length > 0;
    return h(React.Fragment, null,
      // Kosongkan follows the model filter, never the search: it is off while a search is typed, so it never seems to
      // purge only the results on screen
      h(R.PageHeader, { title: T("Sampah"), actions: canEmpty ? h(R.Button, { variant: "danger", disabled: emptying || !!q.trim(), loading: emptying,
        title: q.trim() ? T("Hapus dulu pencarian untuk mengosongkan Sampah") : undefined, onClick: function () { setConfirmEmpty(true); } },
        model ? "Kosongkan " + modelLabel : T("Kosongkan Sampah")) : null }),
      confirmEmpty ? h(R.Dialog, { variant: "danger", icon: "warning", title: model ? "Hapus permanen semua " + modelLabel + " di Sampah?" : T("Kosongkan Sampah?"),
        confirmLabel: T("Ya, hapus permanen"), cancelLabel: T("Kembali"), onClose: function () { setConfirmEmpty(false); }, onConfirm: empty },
        (model ? "Semua " + modelLabel + " di Sampah, termasuk yang belum tampil di daftar," : T("Semua data di Sampah, dari semua jenis data,")) +
        " dihapus untuk selamanya beserta lampirannya dan tidak bisa dipulihkan lagi. Ruang penyimpanannya kembali bisa dipakai.") : null,
      h("div", { className: "rk-shell-content" },
        h("p", { className: "ap-muted" }, "Data yang dihapus disimpan di sini" + (s.days ? " selama " + s.days + " hari" : "") + ", lalu terhapus permanen. Pulihkan bila terhapus tidak sengaja."),
        h("div", { className: "ap-cat-tools" },
          h("input", { type: "search", className: "ap-cat-search", placeholder: T("Cari nama atau nomor"), "aria-label": T("Cari di Sampah"), value: q,
            onChange: function (e) { setQ(e.target.value); } }),
          opts.length > 2 ? h(R.NativeSelect, { id: "ap-trash-model", label: T("Jenis data"), className: "ap-trash-model", value: model, options: opts,
            onChange: function (e) { setModel(e.target.value); } }) : null),
        body));
  }

  function TrashDetail(p) {
    var ctx = p.ctx, model = p.model, uid = p.uid;
    var ss = useState({ item: null, error: null }), s = ss[0], setS = ss[1];
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var ms = useState(null), msg = ms[0], setMsg = ms[1];
    var cs = useState(false), confirm = cs[0], setConfirm = cs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];

    useEffect(function () {
      var dead = false;
      setS({ item: null, error: null });
      ctx.api.trashEntry(model, uid).then(function (it) { if (!dead) setS({ item: it, error: null }); },
        function (e) { if (!dead) setS({ item: null, error: e }); });
      return function () { dead = true; };
    }, [model, uid, tick]);

    function back() { ctx.navigate("#/sampah"); }
    var crumbs = [{ label: T("Sampah"), onClick: back }];
    if (s.error) {
      return h(React.Fragment, null, h(R.PageHeader, { breadcrumbs: crumbs, onBack: back, title: T("Data di Sampah") }),
        h("div", { className: "rk-shell-content" }, s.error.status === 404
          ? h(R.EmptyState, { title: T("Tidak ada di Sampah"), actions: h(R.Button, { onClick: back }, T("Ke Sampah")) }, T("Mungkin sudah dipulihkan atau dihapus permanen."))
          : h(R.Alert, { tone: "bad", title: T("Tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, trashError(s.error))));
    }
    var it = s.item;
    if (!it) {
      return h(React.Fragment, null, h(R.PageHeader, { breadcrumbs: crumbs, onBack: back, title: T("Data di Sampah") }),
        h("div", { className: "rk-shell-content" }, h(R.Skeleton, { variant: "card", height: 220 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat…"))));
    }

    function restore() {
      if (busy) return;
      setBusy("restore");
      setMsg(null);
      ctx.api.restoreTrash(model, uid).then(function (r) {
        setBusy(null);
        ctx.toast("ok", (it.model_label || model) + " " + (r.name || it.name) + " dipulihkan", T("Datanya kembali seperti saat dihapus, lengkap dengan riwayatnya."));
        ctx.navigate("#/r/" + enc(model) + "/" + enc(r.name || it.name));
      }, function (e) { setBusy(null); setMsg(trashError(e)); });
    }
    function purge() {
      setConfirm(false);
      if (busy) return;
      setBusy("purge");
      setMsg(null);
      ctx.api.purgeTrash(model, uid).then(function () {
        setBusy(null);
        ctx.toast("info", trashTitle(it) + " dihapus permanen");
        back();
      }, function (e) { setBusy(null); setMsg(trashError(e)); });
    }

    var view = trashFields(it.record, ctx.meta && ctx.meta.models, model);
    var acts = [];
    if (it.can_purge && !ctx.readOnly) acts.push(h(R.Button, { key: "purge", variant: "danger", disabled: !!busy, loading: busy === "purge", onClick: function () { setConfirm(true); } }, T("Hapus permanen")));
    if (it.can_restore && !ctx.readOnly) acts.push(h(R.Button, { key: "restore", variant: "primary", icon: "undo", disabled: !!busy, loading: busy === "restore", onClick: restore }, T("Pulihkan")));
    var facts = [
      [T("Jenis data"), it.model_label || it.model],
      [T("Nomor"), it.name],
      [T("Dihapus oleh"), who(it)],
      [T("Dihapus pada"), when(it.deleted_at)],
      [T("Terhapus permanen"), when(it.purge_at)]
    ];
    return h(React.Fragment, null,
      h(R.PageHeader, { breadcrumbs: crumbs, onBack: back, title: trashTitle(it), status: h(R.Lozenge, { tone: "warn" }, T("Di Sampah")), actions: acts.length ? acts : null }),
      h("div", { className: "rk-shell-content ap-trash" },
        msg ? h(R.Alert, { tone: "bad", title: T("Tidak bisa dilanjutkan") }, msg) : null,
        !it.can_restore ? h("p", { className: "ap-muted" }, T("Hanya yang boleh menghapus data ini yang bisa memulihkannya.")) : null,
        h("dl", { className: "ap-trash-facts" }, facts.map(function (f) {
          return h(React.Fragment, { key: f[0] }, h("dt", null, f[0]), h("dd", null, f[1]));
        })),
        view.fields.length ? h("section", { className: "ap-trash-sec", "aria-label": T("Isi data") },
          h("h2", null, T("Isi data")),
          h("ul", { className: "ap-hist-lines" }, view.fields.map(function (x, i) {
            return h("li", { key: i, className: "ap-hist-line" }, h("span", { className: "ap-hist-label" }, x.label), h("span", { className: "ap-hist-val" }, h("b", null, x.value)));
          }))) : null,
        view.tables.map(function (t, ti) {
          return h("section", { key: "t" + ti, className: "ap-trash-sec", "aria-label": t.label },
            h("h2", null, t.label + " (" + t.rows.length + " baris)"),
            t.rows.map(function (r, ri) {
              return h("div", { key: ri, className: "ap-hist-row" }, h("div", { className: "ap-hist-rowtitle" }, "Baris " + (ri + 1)),
                h("ul", { className: "ap-hist-lines" }, r.map(function (x, i) {
                  return h("li", { key: i, className: "ap-hist-line" }, h("span", { className: "ap-hist-label" }, x.label), h("span", { className: "ap-hist-val" }, h("b", null, x.value)));
                })));
            }));
        }),
        (it.files || []).length ? h("section", { className: "ap-trash-sec", "aria-label": T("Lampiran") },
          h("h2", null, T("Lampiran")),
          h("ul", { className: "ap-trash-files" }, it.files.map(function (f) {
            return h("li", { key: f.id }, h(R.Icon, { name: "attach" }), " ", f.filename,
              h("span", { className: "ap-muted" }, " · " + (global.RangkaAppAPI && global.RangkaAppAPI.formatSize ? global.RangkaAppAPI.formatSize(f.size) : f.size + " B")));
          })),
          h("p", { className: "ap-muted" }, T("Lampiran ikut kembali saat data dipulihkan."))) : null),
      confirm ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Hapus permanen " + trashTitle(it) + "?", confirmLabel: T("Ya, hapus permanen"), cancelLabel: T("Kembali"),
        onClose: function () { setConfirm(false); }, onConfirm: purge },
        T("Data ini dan lampirannya dihapus untuk selamanya dan tidak bisa dipulihkan lagi.")) : null);
  }

  RA.TrashPage = function TrashPage(p) {
    var ctx = useContext(RA.Ctx);
    var route = p.route || {};
    if (route.uid) return h(TrashDetail, { key: route.model + "/" + route.uid, ctx: ctx, model: route.model, uid: route.uid });
    return h(TrashList, { ctx: ctx });
  };
})(window);
