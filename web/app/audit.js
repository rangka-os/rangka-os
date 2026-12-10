/* Rangka end-user app: Log audit, the owner's audit log with the access log of sensitive models (contract 0123 §4).
 *
 * RangkaApp.AuditPage — #/pengaturan/audit lists the organisation's audit entries newest first (GET /api/v1/audit):
 * filters by who (Pengguna), the model (Jenis data), the action (Aksi) and a date range (Dari, Sampai); "Muat lebih
 * banyak" pages back; Unduh CSV downloads the filtered log (GET /api/v1/audit/export), which the kernel records as
 * audit.exported, so the list reloads to show it at the top. The kernel answers 403 to anyone but the owner.
 *
 * Pure helpers (unit-tested in test/audit.test.js): AUDIT_ACTIONS, auditActionText, auditQuery, auditTarget, auditHow,
 * auditError.
 */
(function (global) {
  "use strict";

  var RA = global.RangkaApp = global.RangkaApp || {};

  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)
  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }
  function enc(s) { return encodeURIComponent(s); }

  /* ================================================================ pure helpers */

  /** The Aksi filter: a value per option and the kinds (or kind prefixes) it asks the kernel for. */
  var AUDIT_ACTIONS = [
    { value: "", label: T("Semua aksi"), kind: "" },
    { value: "view", label: T("Membuka data"), kind: "access.view" },
    { value: "list", label: T("Melihat daftar"), kind: "access.list" },
    { value: "export", label: T("Mengekspor"), kind: "access.export" },
    { value: "print", label: T("Mencetak"), kind: "access.print,record.print" },
    { value: "report", label: T("Menjalankan laporan"), kind: "access.report" },
    { value: "change", label: T("Mengubah data"), kind: "record.created,record.updated,record.submitted,record.cancelled,record.deleted,record.restored" },
    { value: "auth", label: T("Masuk dan keamanan"), kind: "auth." },
    { value: "audit", label: T("Mengunduh log audit"), kind: "audit.exported" }
  ];

  var KIND_WORDS = {
    "access.view": T("Membuka data"), "access.list": T("Melihat daftar"), "access.export": T("Mengekspor"), "access.print": T("Mencetak"),
    "access.report": T("Menjalankan laporan"), "record.print": T("Mencetak"), "audit.exported": T("Mengunduh log audit"),
    "record.created": T("Membuat data"), "record.updated": T("Mengubah data"), "record.submitted": T("Mengajukan data"),
    "record.cancelled": T("Membatalkan data"), "record.deleted": T("Menghapus data"), "record.restored": T("Memulihkan data"),
    "auth.login": T("Masuk"), "auth.logout": T("Keluar"), "auth.login_failed": T("Gagal masuk")
  };

  /** An entry's action in words; an unknown kind shows as it is. */
  function auditActionText(kind) {
    if (KIND_WORDS[kind]) return KIND_WORDS[kind];
    if (/^auth\./.test(kind || "")) return T("Keamanan akun ({what})", { what: kind.slice(5).replace(/_/g, " ") });
    return kind || "";
  }

  /** The API filters of the screen's state {actor, model, action, from, to}: blanks left out, the action as its kinds. */
  function auditQuery(f) {
    f = f || {};
    var out = {};
    if ((f.actor || "").trim()) out.actor = f.actor.trim();
    if (f.model) out.model = f.model;
    var a = AUDIT_ACTIONS.filter(function (x) { return x.value === f.action; })[0];
    if (a && a.kind) out.kind = a.kind;
    if (f.from) out.from = f.from;
    if (f.to) out.to = f.to;
    return out;
  }

  /** What an entry is about: {label, href}. A record of a model the app knows links to its form (not for a delete or
   *  a Sampah entry, whose record is gone); a model links to its list; a dashboard to its page; else the target as it
   *  is, without a link. */
  function auditTarget(e, meta) {
    e = e || {};
    var models = (meta && meta.models) || {}, dashboards = (meta && meta.dashboards) || {};
    var t = e.target || "", i = t.indexOf("/");
    var head = i < 0 ? t : t.slice(0, i), rest = i < 0 ? "" : t.slice(i + 1);
    if (head === "dashboard" && rest) {
      var d = dashboards[rest];
      return { label: T("Dasbor {name}", { name: d ? L(d.label) || rest : rest }), href: d ? "#/d/" + enc(rest) : null };
    }
    if (head === "report" && rest) { // a report (contract 0120): its page
      var rp = ((meta && meta.reports) || {})[rest];
      return { label: T("Laporan {name}", { name: rp ? L(rp.label) || rest : rest }), href: rp ? "#/laporan/" + enc(rest) : null };
    }
    var m = e.model && models[e.model];
    if (m) {
      var ml = L(m.label) || e.model;
      if (!rest) return { label: ml, href: "#/r/" + enc(e.model) };
      var gone = e.kind === "record.deleted" || (e.data && e.data.what === "trash");
      return { label: ml + " " + rest, href: gone ? null : "#/r/" + enc(e.model) + "/" + enc(rest) };
    }
    return { label: t, href: null };
  }

  /** How it came in: "lewat aplikasi", "lewat token API", "lewat MCP", "lewat asisten", and the address. */
  function auditHow(e) {
    var d = (e && e.data) || {};
    var out = [];
    if (d.via === "device") out.push(d.device ? T("salinan ke perangkat {device}", { device: d.device }) : T("salinan ke perangkat"));
    else if (d.via === "mcp") out.push(T("lewat MCP"));
    else if (d.via === "notify_email") out.push(T("terlampir di e-mail"));
    else if (d.actor_kind === "token") out.push(T("lewat token API"));
    else if (d.actor_kind === "assistant") out.push(T("lewat asisten"));
    else if (d.via === "api") out.push(T("lewat aplikasi"));
    if (d.device && d.via !== "device") out.push(T("di perangkat {device}", { device: d.device }));
    if (d.ip) out.push(T("dari {ip}", { ip: d.ip }));
    return out.join(" · ");
  }

  /** What to tell the owner when the log does not load or download. */
  function auditError(e) {
    e = e || {};
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 403) return T("Log audit hanya bisa dibuka pemilik usaha.");
    return e.message || T("Terjadi kesalahan. Coba lagi.");
  }

  RA.AUDIT_ACTIONS = AUDIT_ACTIONS;
  RA.auditActionText = auditActionText;
  RA.auditQuery = auditQuery;
  RA.auditTarget = auditTarget;
  RA.auditHow = auditHow;
  RA.auditError = auditError;

  /* ================================================================ the page */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function when(iso) { return RA.historyTime ? RA.historyTime(iso) : iso; }

  function modelOptions(meta) {
    var models = (meta && meta.models) || {};
    var opts = Object.keys(models).filter(function (k) { return !models[k].is_child; }).map(function (k) {
      var m = models[k];
      return { value: k, label: (L(m.label) || k) + (m.sensitive ? T(" (sensitif)") : ""), sensitive: !!m.sensitive };
    });
    // sensitive models first: they are what the access log is about
    opts.sort(function (a, b) {
      if (a.sensitive !== b.sensitive) return a.sensitive ? -1 : 1;
      return a.label < b.label ? -1 : a.label > b.label ? 1 : 0;
    });
    return [{ value: "", label: T("Semua jenis data") }].concat(opts.map(function (o) { return { value: o.value, label: o.label }; }));
  }

  function AuditList(p) {
    var ctx = p.ctx;
    var fs = useState({ actor: "", model: "", action: "", from: "", to: "" }), f = fs[0], setF = fs[1];
    var as = useState(""), actorDraft = as[0], setActorDraft = as[1];
    var ss = useState({ items: null, next: null, error: null, busy: false }), s = ss[0], setS = ss[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var ds = useState(false), downloading = ds[0], setDownloading = ds[1];
    var ms = useState([]), members = ms[0], setMembers = ms[1];

    useEffect(function () { // the team's emails for the Pengguna box; any text still works without them
      var dead = false;
      if (ctx.api.team) ctx.api.team().then(function (r) {
        if (!dead) setMembers(((r && r.members) || []).map(function (m) { return m.email; }).filter(Boolean));
      }, function () {});
      return function () { dead = true; };
    }, []);
    useEffect(function () { // a short pause after typing an email, so each key does not ask the server
      var t = setTimeout(function () { setF(function (cur) { return cur.actor === actorDraft ? cur : Object.assign({}, cur, { actor: actorDraft }); }); }, 300);
      return function () { clearTimeout(t); };
    }, [actorDraft]);

    function load(before) {
      var dead = false;
      setS(function (cur) { return Object.assign({}, cur, { busy: true, error: null }, before ? {} : { items: null }); });
      ctx.api.audit(Object.assign(auditQuery(f), { before: before || undefined, limit: 50 })).then(function (r) {
        if (dead) return;
        setS(function (cur) { return { items: before ? (cur.items || []).concat(r.data || []) : (r.data || []), next: r.next || null, error: null, busy: false }; });
      }, function (e) { if (!dead) setS(function (cur) { return Object.assign({}, cur, { busy: false, error: e }); }); });
      return function () { dead = true; };
    }
    useEffect(function () { return load(null); }, [f.actor, f.model, f.action, f.from, f.to, tick, ctx.me && ctx.me.org]);

    function set(k) { return function (e) { var v = e.target.value; setF(function (cur) { var o = Object.assign({}, cur); o[k] = v; return o; }); }; }

    function download() {
      if (downloading) return;
      setDownloading(true);
      ctx.api.auditExport(auditQuery(f)).then(function (r) {
        setDownloading(false);
        var href = global.URL.createObjectURL(r.blob);
        var a = global.document.createElement("a");
        a.href = href;
        a.download = r.filename;
        global.document.body.appendChild(a);
        a.click();
        global.document.body.removeChild(a);
        setTimeout(function () { global.URL.revokeObjectURL(href); }, 1000);
        ctx.toast("ok", T("Log audit diunduh"), T("Unduhan ini juga tercatat di log."));
        setTick(function (x) { return x + 1; });
      }, function (e) { setDownloading(false); ctx.toast("bad", T("Log audit tidak bisa diunduh"), auditError(e)); });
    }

    var filtered = !!(f.actor || f.model || f.action || f.from || f.to);
    var body;
    if (s.error && s.items === null) {
      body = s.error.status === 403
        ? h(R.EmptyState, { title: T("Khusus pemilik usaha") }, T("Log audit hanya bisa dibuka pemilik usaha."))
        : h(R.Alert, { tone: "bad", title: T("Log audit tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, auditError(s.error));
    } else if (s.items === null) {
      body = h(React.Fragment, null, h(R.Skeleton, { variant: "card", height: 160 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat…")));
    } else if (!s.items.length) {
      body = filtered
        ? h(R.EmptyState, { title: T("Tidak ada yang cocok") }, T("Ubah atau hapus filternya."))
        : h(R.EmptyState, { title: T("Log audit masih kosong") }, T("Perubahan data, masuk, dan akses ke data sensitif tercatat di sini."));
    } else {
      body = h(React.Fragment, null,
        h("p", { className: "rk-sr", role: "status" }, T("{n} catatan ditampilkan", { n: s.items.length })),
        h("ul", { className: "ap-inbox ap-audit-list", "aria-label": T("Catatan log audit") }, s.items.map(function (e) {
          var tg = auditTarget(e, ctx.meta), how = auditHow(e);
          var sensitive = /^access\./.test(e.kind);
          return h("li", { key: e.id, className: "ap-inbox-row ap-audit-row" },
            h("div", { className: "ap-inbox-main" },
              h("div", { className: "ap-inbox-head" },
                h("span", { className: "ap-inbox-party" }, auditActionText(e.kind)),
                sensitive ? h(R.Lozenge, { tone: "warn" }, T("Data sensitif")) : null),
              h("div", { className: "ap-inbox-sub" },
                tg.href ? h("a", { href: tg.href, className: "ap-inbox-doc" }, tg.label) : h("span", { className: "ap-inbox-doc" }, tg.label)),
              e.summary && e.summary !== tg.label ? h("span", { className: "ap-audit-summary" }, e.summary) : null,
              h("span", { className: "ap-muted" }, (RA.historyWho ? RA.historyWho({ actor: e.actor, actor_kind: e.data && e.data.actor_kind }) : e.actor) +
                " · " + when(e.at) + (how ? " · " + how : ""))));
        })),
        s.error ? h(R.Alert, { tone: "bad", title: auditError(s.error) }) : null,
        s.next ? h("div", { className: "ap-hist-more" }, h(R.Button, { variant: "quiet", disabled: s.busy, onClick: function () { load(s.next); } }, s.busy ? T("Memuat…") : T("Muat lebih banyak"))) : null);
    }

    var noAccess = s.error && s.error.status === 403;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Log audit"), actions: noAccess ? null : h(R.Button, { icon: "download", disabled: downloading, loading: downloading, onClick: download }, T("Unduh CSV")) }),
      h("div", { className: "rk-shell-content" },
        h("p", { className: "ap-muted" }, T("Siapa melakukan apa, kapan, dan dari mana. Akses ke data sensitif (dibuka, dicetak, diekspor, dilaporkan) ikut tercatat.")),
        noAccess ? null : h("div", { className: "ap-cat-tools ap-audit-tools", role: "group", "aria-label": T("Filter log audit") },
          h(R.Field, { id: "ap-audit-actor", className: "ap-audit-actor", label: T("Pengguna"), type: "search", placeholder: T("Semua pengguna"), value: actorDraft, autoComplete: "off",
            list: members.length ? "ap-audit-members" : undefined, onChange: function (e) { setActorDraft(e.target.value); } }),
          members.length ? h("datalist", { id: "ap-audit-members" }, members.map(function (m) { return h("option", { key: m, value: m }); })) : null,
          h(R.NativeSelect, { id: "ap-audit-model", className: "ap-audit-select", label: T("Jenis data"), value: f.model, options: modelOptions(ctx.meta), onChange: set("model") }),
          h(R.NativeSelect, { id: "ap-audit-action", className: "ap-audit-select", label: T("Aksi"), value: f.action,
            options: AUDIT_ACTIONS.map(function (a) { return { value: a.value, label: a.label }; }), onChange: set("action") }),
          h(R.Field, { id: "ap-audit-from", className: "ap-audit-date", label: T("Dari"), type: "date", value: f.from, max: f.to || undefined, onChange: set("from") }),
          h(R.Field, { id: "ap-audit-to", className: "ap-audit-date", label: T("Sampai"), type: "date", value: f.to, min: f.from || undefined, onChange: set("to") }),
          filtered ? h(R.Button, { variant: "quiet", onClick: function () { setActorDraft(""); setF({ actor: "", model: "", action: "", from: "", to: "" }); } }, T("Hapus filter")) : null),
        body));
  }

  RA.AuditPage = function AuditPage() {
    var ctx = useContext(RA.Ctx);
    return h(AuditList, { ctx: ctx });
  };
})(window);
