/* Rangka end-user app: dashboard view.
 *
 * RangkaApp.DashboardView({route.dash | name}) renders GET /api/v1/dashboards/<name>?period=N. The definition (label,
 * periods, default_period, widget type/label/span/model/columns) comes from meta.dashboards[name]; the numbers, chart
 * series and list rows come from the kernel and are shown as given. A number card opens its model's list, a list row opens
 * the record, a widget with `error` shows its message as an inline warning (one over a model the person may not read is
 * not rendered), `hidden` widgets are not rendered, a 403 shows the shared
 * "no access" state. The period selector sends the chosen period; "Muat ulang" asks again.
 *
 * Contract 0122: a dashboard that lists filters: [date_range, outlet] shows an outlet picker and a date range (Dari,
 * Sampai) under the header; the choice lives in the route (#/d/<name>?outlet=…&dari=…&sampai=…) and goes to the kernel
 * as outlet, from, to. Every bar, slice, segment, point and row of a chart (not a heatmap cell), every number card and
 * "Lihat daftar" on a chart or list opens the list filtered to the records it counted (#/r/<model>?filter=<drill>&ket=…).
 * A widget that does not follow a filter in effect says so under its title.
 *
 * Pure helpers (unit-tested in test/dashboard.test.js): periodOptions, widgetError, dashQuery, withDashQuery,
 * drillHash, drillWords, outletOptions, ignoresNote, rangeError, rangeLabel.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /** The period choices of a dashboard definition as [{value, label}], default_period (or 30) selected by the caller. */
  function periodOptions(def) {
    var ps = (def && Array.isArray(def.periods) && def.periods.length ? def.periods : [7, 30, 90]);
    return ps.map(function (d) { return { value: String(d), label: d + " hari" }; });
  }
  RA.periodOptions = periodOptions;
  RA.foldCounts = foldCounts; // pure, declared below (hoisted): the home fold's counts and label
  RA.foldParts = foldParts;

  /** What to show for a widget the kernel answered with `error`: null when there is none, {hide: true} for a widget
   *  over a model the person may not read (permission_denied: the kernel's way of saying "not for you", hidden like
   *  a widget over hidden fields, contract 0027 §5), else {text} with the message as a string. The kernel sends the
   *  error as an object {code, message, model, action}; rendering that object crashed the page (React #31). */
  function widgetError(r) {
    var e = r && r.error;
    if (!e) return null;
    if (typeof e === "object") {
      if (e.code === "permission_denied") return { hide: true };
      return { text: String(e.message || e.code || T("Widget ini tidak bisa dimuat.")) };
    }
    return { text: String(e) };
  }
  RA.widgetError = widgetError;

  var ISO = /^\d{4}-\d{2}-\d{2}$/;
  function dec(x) { try { return decodeURIComponent(String(x).replace(/\+/g, " ")); } catch (e) { return String(x); } }

  /** The dashboard filters in a route's query (contract 0122): {outlet, from, to} from outlet, dari and sampai; a date that is
   *  not YYYY-MM-DD, or one of the two missing, gives no range. */
  function dashQuery(hash) {
    var q = String(hash || "").split("?").slice(1).join("?"), out = { outlet: "", from: "", to: "" };
    q.split("&").forEach(function (kv) {
      var i = kv.indexOf("="), k = i < 0 ? kv : kv.slice(0, i), v = i < 0 ? "" : dec(kv.slice(i + 1));
      if (k === "outlet") out.outlet = v;
      if (k === "dari" && ISO.test(v)) out.from = v;
      if (k === "sampai" && ISO.test(v)) out.to = v;
    });
    if (!out.from || !out.to) out.from = out.to = "";
    return out;
  }
  RA.dashQuery = dashQuery;

  /** The same route with the dashboard filters f set (empty values removed); other query keys stay. */
  function withDashQuery(hash, f) {
    var s0 = String(hash || "").replace(/^#/, ""), i = s0.indexOf("?");
    var path = i < 0 ? s0 : s0.slice(0, i), rest = i < 0 ? [] : s0.slice(i + 1).split("&").filter(Boolean);
    var out = rest.filter(function (kv) { return !/^(outlet|dari|sampai)(=|$)/.test(kv); });
    f = f || {};
    if (f.outlet) out.push("outlet=" + encodeURIComponent(f.outlet));
    if (f.from && f.to) out.push("dari=" + f.from, "sampai=" + f.to);
    return "#" + path + (out.length ? "?" + out.join("&") : "");
  }
  RA.withDashQuery = withDashQuery;

  /** The list route that shows what a widget, a point or a stack part counted (0106 §9 route, contract 0122 §3). */
  function drillHash(model, drill, words) {
    var h0 = "#/r/" + encodeURIComponent(model);
    if (!drill) return h0;
    return h0 + "?filter=" + encodeURIComponent(drill) + (words ? "&ket=" + encodeURIComponent(words) : "");
  }
  RA.drillHash = drillHash;

  /** The words after "Menampilkan <model> yang …" on the opened list: "dihitung di Per pelanggan: Kopi Kenangan · Lunas,
   *  outlet Kemang". */
  function drillWords(title, pointLabel, seriesLabel, outletLabel) {
    var w = T("dihitung di {widget}", { widget: title });
    if (pointLabel) w += ": " + pointLabel + (seriesLabel ? " · " + seriesLabel : "");
    if (outletLabel) w += ", " + T("outlet {outlet}", { outlet: outletLabel });
    return w;
  }
  RA.drillWords = drillWords;

  /** The outlet picker's options: "Semua outlet", then each outlet by its title (title_field, else its code). */
  function outletOptions(meta, rows) {
    var tf = (((meta && meta.models) || {}).outlet || {}).title_field;
    return [{ value: "", label: T("Semua outlet") }].concat((rows || []).map(function (r) {
      var t = tf && r[tf] ? String(r[tf]) : "";
      return { value: r.name, label: t || r.name };
    }));
  }
  RA.outletOptions = outletOptions;

  /** The note under a widget that does not follow a filter in effect (the kernel's ignores), or "". */
  function ignoresNote(r) {
    var ig = (r && r.ignores) || [], o = ig.indexOf("outlet") >= 0, d = ig.indexOf("date_range") >= 0;
    if (o && d) return T("Tidak mengikuti saringan outlet dan rentang tanggal");
    if (o) return T("Tidak mengikuti saringan outlet");
    if (d) return T("Tidak mengikuti rentang tanggal");
    return "";
  }
  RA.ignoresNote = ignoresNote;

  /** What is wrong with a range the person typed (the kernel's 400s, said before asking), or "". */
  function rangeError(from, to) {
    if (!from || !to) return T("Isi tanggal Dari dan Sampai.");
    if (!ISO.test(from) || !ISO.test(to)) return T("Tanggal tidak lengkap.");
    if (from > to) return T("Tanggal Dari harus sebelum atau sama dengan Sampai.");
    var days = Math.round((Date.parse(to + "T00:00:00Z") - Date.parse(from + "T00:00:00Z")) / 864e5) + 1;
    if (days > 366) return T("Rentang paling panjang 366 hari.");
    return "";
  }
  RA.rangeError = rangeError;

  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  function shortDate(iso, year) { // month names in the person's language (contract 0125 §6)
    var p = iso.split("-"), M = global.RangkaI18n ? global.RangkaI18n.months(false) : MONTHS;
    return Number(p[2]) + " " + M[Number(p[1]) - 1] + (year ? " " + p[0] : "");
  }
  /** "1 Okt – 28 Okt 2026"; the year on both sides when they differ. */
  function rangeLabel(from, to) {
    if (!from || !to) return "";
    var same = from.slice(0, 4) === to.slice(0, 4);
    return from === to ? shortDate(from, true) : shortDate(from, !same) + " – " + shortDate(to, true);
  }
  RA.rangeLabel = rangeLabel;

  /** The words for a head-office exception kind (contract 0058 §10); an unknown kind reads "Pengecualian". */
  var EXCEPTION_WORDS = { edge_price_drift: T("Harga kasir beda"), negative_stock: T("Stok minus"), device_number_gap: T("Nomor perangkat loncat"), rule_overridden: T("Aturan dilewati"), device_offline: T("Perangkat kasir tidak terhubung") };
  function exceptionWord(kind) { return EXCEPTION_WORDS[kind] || T("Pengecualian"); }
  RA.exceptionWord = exceptionWord;

  /** The sentence an empty queue widget (source: approvals | exceptions) shows. */
  var QUEUE_EMPTY = T("Tidak ada yang menunggu.");
  RA.queueEmpty = QUEUE_EMPTY;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v || ""); }

  function colLabel(ctx, m, f) {
    if (f === "name") return T("Nomor");
    if (f === "status") return T("Status");
    var fd = ctx.eng.field(m, f);
    return fd ? L(fd.label) : f;
  }

  /* A widget with a source reads the kernel's own queue (approvals waiting for this person, open head-office
     exceptions). Number: the count, opening Persetujuan for approvals. List: a card per row, or one compact line. */
  function SourceCard(p) {
    var w = p.w, r = p.r, span = p.span, title = p.title, loading = p.loading;
    var rows = r.rows || [], isApv = w.source === "approvals";
    if (w.type === "number") {
      var n = Number(r.value) || 0;
      return h(R.NumberCard, { key: w.name, span: span, loading: loading, label: title, value: n, compact: false,
        caption: n ? (w.description ? L(w.description) : isApv ? T("menunggu keputusanmu") : T("belum diselesaikan")) : QUEUE_EMPTY,
        onClick: isApv ? function () { p.open("#/approvals"); } : undefined });
    }
    if (!loading && !rows.length) {
      return h(R.Card, { key: w.name, span: span, title: title, extra: h("span", { className: "rk-card-sub" }, "0") },
        h("p", { className: "ap-dash-empty" }, L(w.empty) || QUEUE_EMPTY));
    }
    return h(R.Card, { key: w.name, span: span, title: title, flush: true, extra: h("span", { className: "rk-card-sub" }, String(r.total || rows.length)) },
      h("ul", { className: "ap-lc-list ap-dash-lc", "aria-label": title }, rows.map(function (rec) {
        if (isApv) {
          var sum = rec.summary || {}, amount = RA.summaryAmount ? RA.summaryAmount(sum) : "";
          var doc = ((p.ctx.meta.models || {})[rec.model] ? L(p.ctx.meta.models[rec.model].label) : rec.model) + (rec.name ? " " + rec.name : "");
          return h("li", { key: rec.id, className: "ap-lc-item" },
            h("a", { className: "ap-lc-link", href: "#/approvals" },
              h("span", { className: "ap-lc-top" }, h("span", { className: "ap-lc-title" }, sum.title || doc),
                amount ? h("span", { className: "ap-lc-amt" }, amount) : null),
              h("span", { className: "ap-lc-sub" }, h("span", { className: "ap-lc-meta" },
                h("span", null, sum.title ? doc : (RA.policyLabel ? RA.policyLabel(rec) : T("Persetujuan"))),
                h("span", null, "diajukan oleh " + (rec.requested_by || "-"))))));
        }
        return h("li", { key: rec.id, className: "ap-lc-item" },
          h("span", { className: "ap-lc-link" },
            h("span", { className: "ap-lc-top" }, h("span", { className: "ap-lc-title" }, exceptionWord(rec.kind))),
            h("span", { className: "ap-lc-sub" }, h("span", { className: "ap-lc-meta" },
              rec.outlet ? h("span", null, rec.outlet) : null, rec.ref ? h("span", null, rec.ref) : null,
              rec.created_at ? h("span", null, global.RangkaAppAPI ? global.RangkaAppAPI.tanggal(rec.created_at) : String(rec.created_at).slice(0, 10)) : null))));
      })));
  }

  /* opt (contract 0122): {range: "1 Okt – 28 Okt 2026" when a range is in effect, outletLabel, pick: false in Ubah}. */
  function widgetCard(ctx, w, r, days, loading, open, opt) {
    opt = opt || {};
    var span = w.span || 3, title = L(w.label) || w.name;
    var err = widgetError(r);
    if (err && err.hide) return null;
    if (err) return h(R.Alert, { key: w.name, span: span, tone: "warn", title: title }, err.text);
    r = r || {};
    var note = ignoresNote(r), noteEl = note ? h("span", { key: "ign", className: "ap-dash-ign" }, note) : null;
    if (w.source) return h(SourceCard, { key: w.name, ctx: ctx, w: w, r: r, span: span, title: title, loading: loading, open: open });
    var drillTo = function (d, part, seriesLabel) {
      var dr = part ? part.drill : d ? d.drill : r.drill;
      open(drillHash(w.model, dr || "", drillWords(title, d ? d.label : "", seriesLabel, opt.outletLabel)));
    };
    var listBtn = w.model ? h(R.Button, { key: "dl", size: "sm", variant: "quiet", "aria-label": T("Lihat daftar {widget}", { widget: title }), onClick: function () { drillTo(null); } }, T("Lihat daftar")) : null;
    var when = w.period ? (opt.range || days + " hari") : null;
    if (w.type === "number") {
      return h(R.NumberCard, { key: w.name, span: span, loading: loading, label: title, value: Number(r.value) || 0, rupiah: !!r.rupiah, compact: w.compact, goodWhen: w.good_when,
        delta: r.delta || undefined, trend: r.delta ? r.trend : undefined,
        caption: note || (r.delta ? T("vs {n} hari sebelumnya", { n: days }) : w.description ? L(w.description) : T("{n} data", { n: r.count || 0 })),
        onClick: w.model ? function () { drillTo(null); } : undefined });
    }
    if (w.type === "chart") {
      var series = r.series || [];
      return h(R.ChartCard, { key: w.name, span: span, loading: loading, title: title, subtitle: when, type: w.chart, data: r.data || [], series: series, rupiah: !!r.rupiah,
        height: 200, totalLabel: "data", label: title, extra: [noteEl, opt.pick === false ? null : listBtn],
        onPick: opt.pick === false || w.chart === "heatmap" ? undefined : function (d, part) {
          var sl = null;
          if (part) series.forEach(function (x) { if (x.key === part.key) sl = x.label; });
          drillTo(d, part, sl);
        } });
    }
    if (w.type === "list") {
      return h(DashList, { key: w.name, ctx: ctx, w: w, r: r, open: open, span: span, loading: loading, title: title, extra: [noteEl, opt.pick === false ? null : listBtn] });
    }
    return null;
  }

  /* A dashboard list: the table on a laptop; under 490px (K-A8) a card per row with the same slots as the phone list
     (who on top, the amount right, the number and the rest muted below), so no column is cut off. */
  function DashList(p) {
    var ctx = p.ctx, w = p.w, r = p.r, m = w.model, span = p.span, loading = p.loading, title = p.title, open = p.open;
    var narrow = RA.useNarrow ? RA.useNarrow() : false;
    // an empty list is one line in a compact card (the widget's empty: sentence), not a tall "Tidak ada data" block
    if (!loading && !(r.rows || []).length && !r.error) {
      return h(R.Card, { key: w.name, span: span, title: title, extra: [h("span", { key: "n", className: "rk-card-sub" }, "0 data")].concat(p.extra ? p.extra.slice(0, 1) : []) },
        h("p", { className: "ap-dash-empty" }, L(w.empty) || T("Belum ada data di periode ini.")));
    }
    if (narrow && !loading && RA.cardSlots && (r.rows || []).length) {
      var s = RA.cardSlots(ctx.meta, m, w.columns);
      var cell = function (c, rec) { return c ? RA.cellFor(m, c, rec, ctx) : null; };
      return h(R.Card, { title: title, flush: true, extra: [h("span", { key: "n", className: "rk-card-sub" }, (r.total || 0) + " data")].concat(p.extra || []) },
        h("ul", { className: "ap-lc-list ap-dash-lc", "aria-label": title }, (r.rows || []).map(function (rec) {
          var meta = s.meta.map(function (c) { return cell(c, rec); }).filter(function (x) { return x !== "" && x != null; });
          return h("li", { key: rec.name, className: "ap-lc-item" },
            h("a", { className: "ap-lc-link", href: "#/r/" + m + "/" + encodeURIComponent(rec.name) },
              h("span", { className: "ap-lc-top" }, h("span", { className: "ap-lc-title" }, cell(s.title, rec)),
                s.amount ? h("span", { className: "ap-lc-amt" }, h("span", { className: "rk-sr" }, colLabel(ctx, m, s.amount) + " "), cell(s.amount, rec)) : null),
              meta.length || s.status ? h("span", { className: "ap-lc-sub" },
                h("span", { className: "ap-lc-meta" }, meta.map(function (x, i) { return h("span", { key: i }, x); })),
                s.status ? cell(s.status, rec) : null) : null));
        })));
    }
    return h(R.ListCard, { key: w.name, span: span, loading: loading, title: title, subtitle: (r.total || 0) + " data", extra: p.extra ? h(React.Fragment, null, p.extra) : null,
        columns: (w.columns || []).map(function (c) {
          var fd = ctx.eng.field(m, c);
          return { key: c, label: colLabel(ctx, m, c), numeric: !!(fd && ctx.eng.numeric(fd)), render: function (_, row) { return RA.cellFor(m, c, row.__rec, ctx); } };
        }),
        rows: (r.rows || []).map(function (rec) { return { id: rec.name, __rec: rec }; }),
        onOpen: function (row) { open("#/r/" + m + "/" + encodeURIComponent(row.__rec.name)); } });
  }

  /* ---------------------------------------------------------------- Ubah: one widget with its move and width buttons */
  function UbahWidget(p) {
    var dis = p.busy;
    return h("div", { className: "ap-ubah-w" + (p.dragging ? " dragging" : "") + (p.over ? " over" : ""), "data-widget": p.name, draggable: !dis,
        onDragStart: function (e) { try { e.dataTransfer.setData("text/plain", p.name); e.dataTransfer.effectAllowed = "move"; } catch (x) { /* some browsers refuse */ } p.onDrag(p.index); },
        onDragEnd: function () { p.onDrag(null); },
        onDragOver: function (e) { e.preventDefault(); p.onOver(p.index); },
        onDrop: function (e) { e.preventDefault(); p.onDrop(p.index); } },
      h("div", { className: "ap-ubah-wbar" },
        h("span", { className: "ap-ubah-handle", "aria-hidden": "true" }, h(R.Icon, { name: "drag" })),
        h("span", { className: "ap-ubah-wname" }, p.title, h("small", null, " · lebar " + p.span + "/12")),
        h("span", { className: "ap-ubah-tools" },
          h(R.IconButton, { icon: "left", label: T("Geser kiri"), disabled: dis || p.index === 0, onClick: function () { p.onMove(p.index, p.index - 1); } }),
          h(R.IconButton, { icon: "right", label: T("Geser kanan"), disabled: dis || p.index === p.count - 1, onClick: function () { p.onMove(p.index, p.index + 1); } }),
          h(R.Button, { size: "sm", "aria-label": T("Lebar −"), title: T("Lebar −"), disabled: dis || p.span <= 1, onClick: function () { p.onSpan(p.index, -1); } }, "−"),
          h(R.Button, { size: "sm", "aria-label": T("Lebar +"), title: T("Lebar +"), disabled: dis || p.span >= 12, onClick: function () { p.onSpan(p.index, 1); } }, "+"))),
      p.children);
  }

  /** The source of a schedule made from the dashboard as filtered now (contract 0121 x 0122): its outlet, and its period
   *  unless a date range is applied (a schedule then picks a range relative to each send). */
  function scheduleSource(name, days, filt) {
    var s = { kind: "dashboard", name: name };
    if (!(filt && filt.from && filt.to)) s.period = days;
    if (filt && filt.outlet) s.outlet = filt.outlet;
    return s;
  }

  function DashboardView(p) {
    var ctx = useContext(RA.Ctx);
    var name = p.name || (p.route && p.route.dash);
    return h(DashboardBody, { key: name, ctx: ctx, name: name });
  }

  function DashboardBody(p) {
    var ctx = p.ctx, name = p.name, def = (ctx.meta.dashboards || {})[name] || {};
    var ps = useState(def.default_period || 30), days = ps[0], setDays = ps[1];
    // contract 0122: the filters the dashboard lists, kept in the route
    var offers = Array.isArray(def.filters) ? def.filters : [];
    var fs0 = useState(function () {
      var q = dashQuery(global.location.hash);
      return { outlet: offers.indexOf("outlet") >= 0 ? q.outlet : "", from: offers.indexOf("date_range") >= 0 ? q.from : "", to: offers.indexOf("date_range") >= 0 ? q.to : "" };
    }), filt = fs0[0], setFilt = fs0[1];
    var drs0 = useState({ from: filt.from, to: filt.to }), draft = drs0[0], setDraft = drs0[1];
    var dre = useState(""), draftErr = dre[0], setDraftErr = dre[1];
    var ols = useState([]), outlets = ols[0], setOutlets = ols[1];
    function applyFilt(f) {
      setFilt(f);
      try { global.history.replaceState(null, "", withDashQuery(global.location.hash, f)); } catch (e) { /* a sandboxed frame */ }
    }
    useEffect(function () {
      if (offers.indexOf("outlet") < 0 || !ctx.api.list) return;
      var dead = false;
      ctx.api.list("outlet", { limit: 200, sort: "name" }).then(function (r) { if (!dead) setOutlets((r && r.data) || []); }, function () {});
      return function () { dead = true; };
    }, [name, ctx.me && ctx.me.org]);
    var ds = useState(null), data = ds[0], setData = ds[1];
    var ls = useState(true), loading = ls[0], setLoading = ls[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var rs = useState(0), reload = rs[0], setReload = rs[1];
    var drs = useState(null), drag = drs[0], setDrag = drs[1];
    var ovs = useState(null), over = ovs[0], setOver = ovs[1];
    var seq = useRef(0);
    var u = RA.useUbah ? RA.useUbah() : { on: false };
    var isHome = !!(RA.homeHash && RA.homeHash(ctx.meta) === "#/d/" + name);
    var aps = useState([]), approvals = aps[0], setApprovals = aps[1];
    useEffect(function () {
      if (!isHome || !ctx.features || !ctx.features.approvals) { setApprovals([]); return; }
      var dead = false;
      ctx.api.approvals({ state: "pending", limit: 20 }).then(function (r) {
        if (!dead) setApprovals(((r && r.data) || []).filter(function (x) { return x && x.can_decide; }));
      }, function () {});
      return function () { dead = true; };
    }, [name, reload, ctx.me && ctx.me.org]);

    useEffect(function () {
      var mine = ++seq.current;
      setLoading(true);
      ctx.api.dashboard(name, days, filt).then(function (r) {
        if (mine !== seq.current) return;
        setData(r);
        setErr(null);
        setLoading(false);
      }, function (e) {
        if (mine !== seq.current) return;
        setErr(e);
        setLoading(false);
      });
    }, [name, days, reload, ctx.me, filt.outlet, filt.from, filt.to]);

    var label = L(def.label) || name;
    if (err && err.status === 403) return h(RA.ForbiddenState, { what: label });
    if (err && err.status === 401) return h("div", { className: "ap-splash" }, h(R.Spinner, { size: "lg", label: T("Menunggu masuk") }));

    var ranged = !!(filt.from && filt.to), rl = ranged ? rangeLabel(filt.from, filt.to) : "";
    var header = h(R.PageHeader, { title: isHome ? greeting(ctx.me) : label,
      actions: [ranged ? h("span", { key: "p", className: "ap-dash-rangetag" }, rl)
        : h(R.Segmented, { key: "p", label: T("Periode"), value: String(days), options: periodOptions(def), onChange: function (v) { setDays(Number(v)); } }),
        h(R.Button, { key: "r", icon: "refresh", onClick: function () { setReload(reload + 1); } }, T("Muat ulang")),
        RA.ScheduleButton ? h(RA.ScheduleButton, { key: "s", source: scheduleSource(name, days, filt), dateRange: offers.indexOf("date_range") >= 0, defaultName: label }) : null] });
    var outletLabel = filt.outlet ? ((data && data.outlet === filt.outlet && data.outlet_label) || (outletOptions(ctx.meta, outlets).filter(function (o) { return o.value === filt.outlet; })[0] || {}).label || filt.outlet) : "";
    var filterBar = offers.length && !u.on ? h("div", { className: "ap-dash-filters", role: "group", "aria-label": T("Saringan dasbor") },
      offers.indexOf("outlet") >= 0 ? h(R.NativeSelect, { key: "o", id: "ap-dash-outlet", label: T("Outlet"), className: "ap-dash-outlet", value: filt.outlet,
        options: outletOptions(ctx.meta, outlets).concat(filt.outlet && !outlets.some(function (o) { return o.name === filt.outlet; }) ? [{ value: filt.outlet, label: outletLabel }] : []),
        onChange: function (e) { applyFilt({ outlet: e.target.value, from: filt.from, to: filt.to }); } }) : null,
      offers.indexOf("date_range") >= 0 ? h("form", { key: "d", className: "ap-dash-range", "aria-label": T("Rentang tanggal"), noValidate: true, onSubmit: function (e) {
        e.preventDefault();
        var er = rangeError(draft.from, draft.to);
        setDraftErr(er);
        if (!er) applyFilt({ outlet: filt.outlet, from: draft.from, to: draft.to });
      } },
        h(R.Field, { id: "ap-dash-dari", label: T("Dari"), type: "date", value: draft.from, onChange: function (e) { setDraft({ from: e.target.value, to: draft.to }); setDraftErr(""); } }),
        h(R.Field, { id: "ap-dash-sampai", label: T("Sampai"), type: "date", value: draft.to, error: draftErr || undefined, onChange: function (e) { setDraft({ from: draft.from, to: e.target.value }); setDraftErr(""); } }),
        h("div", { className: "ap-dash-range-act" },
          h(R.Button, { type: "submit" }, T("Terapkan")),
          ranged ? h(R.Button, { variant: "quiet", onClick: function () { setDraft({ from: "", to: "" }); setDraftErr(""); applyFilt({ outlet: filt.outlet, from: "", to: "" }); } }, T("Hapus rentang")) : null)) : null) : null;

    if (err && !loading) {
      return h(React.Fragment, null, header, h("div", { className: "rk-shell-content" }, filterBar, h(R.Alert, { tone: "bad", title: T("Dasbor {name} tidak bisa dimuat", { name: label.toLowerCase() }),
        actions: h(R.Button, { onClick: function () { setReload(reload + 1); } }, T("Coba lagi")) }, (err && err.message) || T("Permintaan gagal"))));
    }

    var defs = (def.widgets || []);
    var results = (data && data.widgets) || [];
    function saveWidgets(list) {
      u.quiet(u.edit("dashboards/" + name + ".rk", function (ex) { return RA.opsDashboard(RA.dashDef(ctx.meta, name), list, ex); }));
    }
    function widgetsNow() { return RA.dashDef(ctx.meta, name).widgets; }
    function onMove(from, to) { if (from !== to && to >= 0 && to < defs.length) saveWidgets(RA.moveItem(widgetsNow(), from, to)); }
    function onSpan(i, d) {
      var list = widgetsNow(), sp = Math.max(1, Math.min(12, (list[i].span || 3) + d));
      if (sp === (list[i].span || 3)) return;
      list[i].span = sp;
      saveWidgets(list);
    }
    var cards = defs.map(function (w, i) {
      var r = results[i];
      if (r && r.hidden) return null;
      if (!u.on && isAttention(w)) return null; // shown in "Perlu diurus" above the grid
      var card = widgetCard(ctx, w, r, ranged && data && data.period ? data.period : days, loading || !data, ctx.navigate, { range: rl, outletLabel: outletLabel, pick: !u.on });
      if (!card || !u.on) return card;
      return h(UbahWidget, { key: w.name, span: w.span || 3, name: w.name, title: L(w.label) || w.name, index: i, count: defs.length, busy: u.busy,
        dragging: drag === i, over: over === i && drag !== null && drag !== i,
        onDrag: function (x) { setDrag(x); if (x === null) setOver(null); }, onOver: setOver,
        onDrop: function (to) { var from = drag; setDrag(null); setOver(null); if (from !== null) onMove(from, to); },
        onMove: onMove, onSpan: onSpan }, card);
    }).filter(Boolean);
    if (!u.on) cards = tileStrips(cards);
    // Perlu diurus: the approvals part only for a person who may decide one (the owner always); without it the panel
    // shows only while the dashboard has "perlu_" lists this person may read
    var approver = RA.canApprove ? RA.canApprove(ctx.meta, ctx.features, approvals.length) : true;
    var attnLists = defs.some(function (w, i) { return isAttention(w) && !(results[i] && results[i].hidden); });
    var attention = !u.on && isHome && (approver || attnLists) ? h(AttentionPanel, { ctx: ctx, defs: defs, results: results, loading: loading || !data, approvals: approvals, approver: approver }) : null;
    var grid = cards.length ? h(R.DashGrid, null, cards) : null;
    // While Mulai di sini guides the owner (desain v3): the steps lead, Perlu diurus and Tim sit beside them, and the
    // numbers and charts fold under "<n> hari ini" (open by default once there is something to read).
    var ms = isHome && !u.on && RA.mulaiSummary ? RA.mulaiSummary(ctx.onboarding && ctx.onboarding.data, ctx.meta) : null;
    // the checklist is the owner's (shell.js canSetUp): staff get their own Beranda without it
    var guided = !!(ms && ms.show && !ms.all && ms.current && RA.MulaiBanner && (!RA.canSetUp || RA.canSetUp(ctx.meta)));
    var body = guided
      ? h("div", { className: "ap-home" },
          h("div", { className: "ap-home-main" }, h(RA.MulaiBanner, { ctx: ctx }),
            grid ? h(PeriodFold, { days: days, defs: defs, results: results, loading: loading || !data }, grid) : null),
          h("aside", { className: "ap-home-side", "aria-label": T("Yang perlu perhatian dan tim") }, attention, RA.HomeTeam ? h(RA.HomeTeam, { ctx: ctx }) : null))
      : h(React.Fragment, null, attention, grid);
    var offer = isHome && !u.on && ctx.tourOffer && RA.TourOffer ? h(RA.TourOffer, { onStart: ctx.tourOffer }) : null;
    return h(React.Fragment, null, header, h("div", { className: "rk-shell-content", "data-period": data ? String(data.period) : undefined, "data-loading": loading ? "true" : "false",
      "data-outlet": data && data.outlet ? data.outlet : "", "data-range": data && data.from ? data.from + ".." + data.to : "" }, offer, filterBar, body));
  }

  /* ---------------------------------------------------------------- "<n> hari ini" (desain v3)
   * The dashboard's numbers and charts behind one fold while Mulai di sini leads the home page. Closed while every
   * widget is still empty (a new business has nothing to read yet), open otherwise; the person's own choice is kept. */
  function widgetEmpty(w, r) {
    r = r || {};
    if (w.type === "number") return !(Number(r.value) || 0) && !(Number(r.count) || 0);
    if (w.type === "chart") return !(r.data || []).length;
    if (w.type === "list") return !((r.rows || r.data || []).length);
    return true;
  }
  function foldCounts(defs, results) {
    var n = 0, c = 0, l = 0, empty = true;
    defs.forEach(function (w, i) {
      var r = results[i];
      if ((r && r.hidden) || isAttention(w)) return;
      if (w.type === "number") n++; else if (w.type === "list") l++; else c++;
      if (!widgetEmpty(w, r)) empty = false;
    });
    return { numbers: n, charts: c, lists: l, empty: empty };
  }
  /** "4 angka, 2 grafik dan 1 daftar"; "ringkasan" when the dashboard has nothing countable. */
  function foldParts(k) {
    var p = [k.numbers ? k.numbers + " angka" : null, k.charts ? k.charts + " grafik" : null, k.lists ? k.lists + " daftar" : null].filter(Boolean);
    if (!p.length) return "ringkasan";
    return p.length > 1 ? p.slice(0, -1).join(", ") + " dan " + p[p.length - 1] : p[0];
  }
  var FOLD_KEY = "rk.home.fold";
  function PeriodFold(p) {
    var k = foldCounts(p.defs, p.results);
    var ps = useState(function () { try { return global.localStorage.getItem(FOLD_KEY); } catch (e) { return null; } }), pick = ps[0], setPick = ps[1];
    var open = pick === "open" || (pick !== "shut" && !p.loading && !k.empty);
    function toggle() { var v = open ? "shut" : "open"; setPick(v); try { global.localStorage.setItem(FOLD_KEY, v); } catch (e) {} }
    var parts = foldParts(k);
    return h("section", { className: "ap-bd-card ap-bd-fold", "aria-labelledby": "bd-fold-h" },
      h("div", { className: "ap-bd-foldhead" },
        h("div", { className: "g" }, h("h2", { id: "bd-fold-h" }, p.days + " hari ini"),
          h("p", { className: "ap-bd-p" }, p.loading ? T("Memuat angka periode ini.") : k.empty ? T("Belum ada angka di periode ini. Angka dan grafik terisi setelah transaksi pertama.") : "Ringkasan " + parts + " untuk periode ini.")),
        h(R.Button, { "aria-expanded": open ? "true" : "false", "aria-controls": "bd-fold-b", onClick: toggle }, open ? "Sembunyikan " + parts : "Lihat " + parts)),
      h("div", { id: "bd-fold-b", className: "ap-bd-foldbody" + (open ? " open" : ""), hidden: !open }, h("div", null, p.children)));
  }

  /* ---------------------------------------------------------------- Perlu diurus (riset desain P2, K-A2)
   * Display only: the home dashboard opens with what waits on the owner. Rows come from data the app already has:
   * pending approvals the user may decide (GET /api/v1/approvals) and the dashboard's list widgets whose name starts
   * with "perlu_" (their label becomes the row badge, their first column the title, their last numeric column the amount). */
  function isAttention(w) { return w && w.type === "list" && /^perlu_/.test(w.name || ""); }

  function greeting(me) {
    var hr = new Date().getHours(), part = hr < 11 ? "pagi" : hr < 15 ? "siang" : hr < 19 ? "sore" : "malam";
    var nm = String((me && (me.name || "")) || "").trim(), first = /@/.test(nm) ? "" : nm.split(/\s+/)[0];
    return "Selamat " + part + (first ? ", " + first : "");
  }

  function AttentionPanel(p) {
    var ctx = p.ctx, rows = [];
    (p.approvals || []).forEach(function (a) {
      var mm = (ctx.meta.models || {})[a.model] || {};
      rows.push({ key: "ap:" + (a.id || a.name), tone: "warn", badge: T("Menunggu persetujuan"),
        title: L(a.label) || (L(mm.label) || a.model || T("Dokumen")) + " " + (a.record || a.doc || ""),
        sub: (L(mm.label) || "") + (a.record || a.doc ? " · " + (a.record || a.doc) : ""),
        action: "Periksa", hash: "#/approvals" });
    });
    p.defs.forEach(function (w, i) {
      if (!isAttention(w)) return;
      var r = p.results[i] || {}, m = w.model, cols = w.columns || [];
      var num = cols.filter(function (c) { var fd = ctx.eng.field(m, c); return fd && ctx.eng.numeric(fd); });
      var amt = num[num.length - 1], first = cols.filter(function (c) { return c !== amt; })[0] || "name";
      (r.rows || []).forEach(function (rec) {
        rows.push({ key: w.name + ":" + rec.name, tone: "bad", badge: L(w.label) || T("Perlu diurus"),
          title: RA.cellFor(m, first, rec, ctx),
          sub: cols.filter(function (c) { return c !== first && c !== amt; }).map(function (c) {
            var v = RA.cellFor(m, c, rec, ctx); return typeof v === "string" || typeof v === "number" ? String(v) : null; }).filter(Boolean).join(" · ") || rec.name,
          amount: amt ? RA.cellFor(m, amt, rec, ctx) : null, action: "Buka", hash: "#/r/" + m + "/" + encodeURIComponent(rec.name) });
      });
    });
    var n = rows.length;
    return h("section", { className: "ap-attn", "aria-labelledby": "ap-attn-h" },
      h("div", { className: "ap-attn-head" },
        h("h2", { id: "ap-attn-h" }, T("Perlu diurus")),
        h("span", { className: "ap-attn-count" }, p.loading ? "" : n ? n + " hal" : T("Semua beres"))),
      p.loading && !n ? h("div", { className: "ap-attn-empty" }, h(R.Spinner, { size: "sm", label: T("Memuat") }))
        : !n ? h("div", { className: "ap-attn-empty" }, p.approver === false ? T("Tidak ada yang perlu diurus hari ini.") : T("Tidak ada yang menunggu keputusanmu hari ini."))
        : rows.map(function (x) {
          return h("div", { key: x.key, className: "ap-attn-row" },
            h("span", { className: "ap-attn-badge " + x.tone }, x.badge),
            h("div", { className: "ap-attn-main" }, h("b", null, x.title), x.sub ? h("small", null, x.sub) : null),
            x.amount != null ? h("span", { className: "ap-attn-amt" }, x.amount) : null,
            h(R.Button, { size: "sm", onClick: function () { ctx.navigate(x.hash); } }, x.action));
        }));
  }

  /** rangka.pen shows a row of number tiles as one card with dividers: consecutive number cards (in Pakai) become one
   * strip whose width is the sum of their spans (at most 12); each tile keeps its own span as its share of the strip. */
  function TileStrip(p) { return h("div", { className: "ap-tiles", style: { "--ap-tiles": p.cols } }, p.children); }
  function tileStrips(cards) {
    var out = [], run = [];
    function flush() {
      if (run.length > 1) {
        var span = Math.min(12, run.reduce(function (s, c) { return s + (c.props.span || 3); }, 0));
        out.push(h(TileStrip, { key: "tiles:" + run[0].key, span: span, cols: run.map(function (c) { return "minmax(0, " + (c.props.span || 3) + "fr)"; }).join(" ") }, run));
      } else out = out.concat(run);
      run = [];
    }
    cards.forEach(function (c) {
      var isNum = c && c.type === R.NumberCard;
      if (isNum && run.length && run.reduce(function (s, x) { return s + (x.props.span || 3); }, 0) + (c.props.span || 3) > 12) flush();
      if (isNum) run.push(c); else { flush(); out.push(c); }
    });
    flush();
    return out;
  }

  RA.DashboardView = DashboardView;
})(window);
