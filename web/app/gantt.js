/* Rangka end-user app: the Gantt (timeline) view of a list (contract 0118 §2, §4-§6).
 *
 * RangkaApp.GanttView({ctx, model, spec, rows, total, loading, lane, scale, readOnly, onScale, onMoved}) draws a bar per
 * record from start to end on a day ruler (scale Hari, Minggu or Bulan), in lanes per value of the lane field (the
 * person's pick, else views.gantt.group_by), with the progress filled, an arrow from the task a record waits for
 * (depends_on) and a mark when it starts before that task ends. Dragging a bar moves it, dragging an edge changes the
 * start or the end, in whole days; "Ubah jadwal" (RangkaApp.ScheduleDialog, calendar.js) types the dates. Both are a
 * PATCH as the form would send (RangkaApp.useReschedule). Read only under 768px and when the list says so.
 *
 * Pure helpers (unit-tested in test/gantt.test.js): ganttSpec, ganttBars, ganttLanes, ganttWindow, ganttShift,
 * ganttLinks, ganttTicks, SCALES.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var DATE_TYPES = { date: 1, datetime: 1 }, GROUP_TYPES = { select: 1, link: 1, check: 1 }, NUM_TYPES = { int: 1, float: 1, percent: 1 };
  var SCALES = { day: 36, week: 20, month: 5 }; // pixels per day
  var MIN_DAYS = { day: 21, week: 56, month: 150 };
  var DAY_MS = 86400000;

  function fieldOf(mm, f) { return f ? (mm.fields || []).filter(function (x) { return x.name === f; })[0] : null; }
  function midnight(d) { return new Date(d.getFullYear(), d.getMonth(), d.getDate()); }
  function addDays(d, n) { return new Date(d.getFullYear(), d.getMonth(), d.getDate() + n, d.getHours(), d.getMinutes(), d.getSeconds()); }
  function dayDiff(a, b) { return Math.round((midnight(b) - midnight(a)) / DAY_MS); }
  function pad(n) { return (n < 10 ? "0" : "") + n; }
  function ymd(d) { return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()); }
  function parseDay(s) { var m = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(s || "")); return m ? new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : null; }
  function isoUTC(d) { return d.toISOString().replace(/\.\d{3}Z$/, "Z"); }
  // a datetime bar on the person's wall clock and back (contract 0125 §6, calendar.js wallOf / instantOf)
  function wallOf(v) { return RA.wallOf ? RA.wallOf(v) : new Date(v); }
  function wallUTC(d) { return isoUTC(RA.instantOf ? RA.instantOf(d) : d); }
  function nowWall() { return RA.nowWall ? RA.nowWall() : new Date(); }
  function cmpText(a, b) { a = String(a || "").toLowerCase(); b = String(b || "").toLowerCase(); return a < b ? -1 : a > b ? 1 : 0; }

  /** The Gantt of a model as this viewer sees it: views.gantt when its start and end are fields in their meta, of one
   *  date type. {start, end, title, progress, dependsOn, groupBy, type} or null (there is no implicit Gantt). */
  function ganttSpec(mm, model) {
    var g = mm && (mm.views || {}).gantt;
    if (!g || typeof g !== "object" || mm.single) return null;
    var sf = fieldOf(mm, g.start), ef = fieldOf(mm, g.end);
    if (!sf || !ef || !DATE_TYPES[sf.type] || sf.type !== ef.type) return null;
    var tf = fieldOf(mm, g.title), pf = fieldOf(mm, g.progress), df = fieldOf(mm, g.depends_on), gf = fieldOf(mm, g.group_by);
    return { start: sf.name, end: ef.name, title: tf ? tf.name : "", progress: pf && NUM_TYPES[pf.type] ? pf.name : "",
      dependsOn: df && (df.type === "link" || df.type === "multilink") && (!model || df.to === model) ? df.name : "", groupBy: gf && GROUP_TYPES[gf.type] ? gf.name : "", type: sf.type };
  }

  /** The days a record's bar covers: {start, end} local midnights (end inclusive), or null without both dates. */
  function barDays(spec, rec) {
    var s = rec[spec.start], e = rec[spec.end];
    if (!s || !e) return null;
    var a = spec.type === "date" ? parseDay(s) : midnight(wallOf(s)), b = spec.type === "date" ? parseDay(e) : midnight(wallOf(e));
    if (!a || !b || isNaN(a) || isNaN(b)) return null;
    return { start: a, end: b < a ? a : b };
  }

  /** Rows → {bars: [{rec, name, start, end, title}], unscheduled: [{rec, name, title}]}; title(rec) names a record. */
  function ganttBars(spec, rows, title) {
    var bars = [], none = [];
    title = title || function (r) { return r.name; };
    (rows || []).forEach(function (r) {
      var d = barDays(spec, r), t = (spec.title ? r[spec.title] : title(r)) || r.name;
      if (d) bars.push({ rec: r, name: r.name, start: d.start, end: d.end, title: t });
      else none.push({ rec: r, name: r.name, title: t });
    });
    return { bars: bars, unscheduled: none };
  }

  /** Bars in lanes on `field` (fd its field): [{key, label, bars}]. Select lanes follow the option order, other lanes
   *  their labels; the lane of records without a value is last. Without a field: one lane, key null. Bars by start,
   *  then title. label(fd, value) names a lane. */
  function ganttLanes(bars, field, fd, label) {
    function order(list) { return list.slice().sort(function (a, b) { return (a.start - b.start) || cmpText(a.title, b.title) || cmpText(a.name, b.name); }); }
    if (!field) return [{ key: null, label: "", bars: order(bars) }];
    var by = {}, keys = [];
    bars.forEach(function (b) {
      var v = b.rec[field], k = v == null || v === "" || (fd && fd.type === "check" && !v) ? (fd && fd.type === "check" ? "false" : "") : String(v);
      if (!by[k]) { by[k] = []; keys.push(k); }
      by[k].push(b);
    });
    var lanes = keys.map(function (k) { return { key: k, label: label ? label(fd, k) : k, bars: order(by[k]) }; });
    var pos = {};
    if (fd && fd.type === "select") (fd.options || []).forEach(function (o, i) { pos[o.value] = i; });
    lanes.sort(function (a, b) {
      if ((a.key === "") !== (b.key === "")) return a.key === "" ? 1 : -1;
      var pa = pos[a.key], pb = pos[b.key];
      if (pa != null || pb != null) return pa == null ? 1 : pb == null ? -1 : pa - pb;
      if (fd && fd.type === "check") return a.key === "true" ? -1 : 1;
      return cmpText(a.label, b.label);
    });
    return lanes;
  }

  /** The days the chart shows: from two days before the first bar to three after the last, at least MIN_DAYS[scale];
   *  today when there are no bars. {from, days}. */
  function ganttWindow(bars, today, scale) {
    var t = midnight(today || nowWall()), lo = null, hi = null;
    (bars || []).forEach(function (b) { if (!lo || b.start < lo) lo = b.start; if (!hi || b.end > hi) hi = b.end; });
    if (!lo) { lo = t; hi = t; }
    var from = addDays(lo, -2), days = Math.max(dayDiff(from, hi) + 4, MIN_DAYS[scale] || MIN_DAYS.week);
    return { from: from, days: days };
  }

  /** The PATCH that moves a bar by `days` (edge "move"), or moves its start or its end (edge "start", "end") without
   *  passing the other edge (contract 0118 §4). A datetime keeps its time of day. null when nothing changes. */
  function ganttShift(spec, rec, days, edge) {
    var s = rec[spec.start], e = rec[spec.end];
    if (!s || !e || !days) return null;
    var date = spec.type === "date";
    var a = date ? parseDay(s) : wallOf(s), b = date ? parseDay(e) : wallOf(e);
    if (!a || !b || isNaN(a) || isNaN(b)) return null;
    var out = date ? ymd : wallUTC, patch = {};
    if (edge === "start") {
      var na = addDays(a, days);
      if (na > b) na = date ? b : new Date(Math.min(addDays(a, days), b));
      if (+na === +a) return null;
      patch[spec.start] = out(na);
    } else if (edge === "end") {
      var nb = addDays(b, days);
      if (nb < a) nb = a;
      if (+nb === +b) return null;
      patch[spec.end] = out(nb);
    } else {
      patch[spec.start] = out(addDays(a, days));
      patch[spec.end] = out(addDays(b, days));
    }
    return patch;
  }

  /** The arrows: [{from, to, late}] for each bar whose depends_on names another bar on the chart; late when it starts
   *  before that task ends (a date end is a whole day, so the next day is the first allowed start). A multilink
   *  depends_on (contract 0115) is a list of names: one arrow per task it waits for. */
  function ganttLinks(spec, bars) {
    if (!spec.dependsOn) return [];
    var by = {}, out = [];
    bars.forEach(function (b) { by[b.name] = b; });
    bars.forEach(function (b) {
      var v = b.rec[spec.dependsOn], seen = {};
      (Array.isArray(v) ? v : [v]).forEach(function (x) {
        var n = x && typeof x === "object" ? x.name : x, p = by[n];
        if (!p || p === b || seen[p.name]) return;
        seen[p.name] = true;
        var late = spec.type === "date" ? b.start <= p.end : new Date(b.rec[spec.start]) < new Date(p.rec[spec.end]);
        out.push({ from: p.name, to: b.name, late: late });
      });
    });
    return out;
  }

  /** Ruler labels: [{day (index from `from`), text, major}]. Hari: every day, the month on its 1st; Minggu: Mondays;
   *  Bulan: the 1st of each month. */
  function ganttTicks(from, days, scale) {
    var M = (RA.calDays && RA.calDays.monthsShort) || ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
    var out = [];
    for (var i = 0; i < days; i++) {
      var d = addDays(from, i), first = d.getDate() === 1;
      if (scale === "day") out.push({ day: i, text: String(d.getDate()), major: first || i === 0, month: first || i === 0 ? M[d.getMonth()] + " " + d.getFullYear() : "" });
      else if (scale === "week") { if (d.getDay() === 1) out.push({ day: i, text: d.getDate() + " " + M[d.getMonth()], major: true }); }
      else if (first || i === 0) out.push({ day: i, text: M[d.getMonth()] + " " + d.getFullYear(), major: true });
    }
    return out;
  }

  RA.ganttSpec = ganttSpec;
  RA.ganttBars = ganttBars;
  RA.ganttLanes = ganttLanes;
  RA.ganttWindow = ganttWindow;
  RA.ganttShift = ganttShift;
  RA.ganttLinks = ganttLinks;
  RA.ganttTicks = ganttTicks;
  RA.ganttScales = SCALES;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useRef = React.useRef;

  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }
  var SCALE_LABEL = [["day", T("Hari")], ["week", RA.weekWord ? RA.weekWord() : "Minggu"], ["month", T("Bulan")]];
  var ROW = 40, LANE = 32, HEAD = 44;

  function dayText(d) { var M = RA.calDays.monthsShort; return d.getDate() + " " + M[d.getMonth()] + " " + d.getFullYear(); }

  function GanttView(p) {
    var ctx = p.ctx, m = p.model, spec = p.spec, eng = ctx.eng, mm = ctx.meta.models[m];
    var narrow = RA.useNarrow ? RA.useNarrow() : false;
    var ro = !!p.readOnly || narrow;
    var scale = SCALES[p.scale] ? p.scale : "week", px = SCALES[scale];
    var rs = RA.useReschedule(ctx, m, p.onMoved);
    var dg = useState(null), drag = dg[0], setDrag = dg[1]; // {name, edge, x0, delta}
    var dragRef = useRef(null);
    var dl = useState(null), dlg = dl[0], setDlg = dl[1];
    var bs = useState(false), dlgBusy = bs[0], setDlgBusy = bs[1];
    var laneF = p.lane || "", lfd = laneF ? eng.field(m, laneF) : null;

    function laneLabel(fd, k) {
      if (!fd) return k;
      if (k === "") return T("Tanpa {field}", { field: L(fd.label).toLowerCase() });
      if (fd.type === "select") { var o = (fd.options || []).filter(function (x) { return x.value === k; })[0]; return o ? L(o.label) : k; }
      if (fd.type === "check") return (k === "true" ? "" : "Bukan ") + L(fd.label).toLowerCase();
      return ctx.cache.title(fd.to, k);
    }
    var shownRows = (p.rows || []).map(function (r) { return rs.shown(r); });
    var all = ganttBars(spec, shownRows, function (r) { return eng.title(m, r); });
    var lanes = ganttLanes(all.bars, laneF, lfd, laneLabel);
    var win = ganttWindow(all.bars, nowWall(), scale);
    var width = win.days * px, today = dayDiff(win.from, nowWall());

    function preview(b) {
      if (!drag || drag.name !== b.name || !drag.delta) return b;
      var s = b.start, e = b.end;
      if (drag.edge !== "end") s = addDays(s, drag.delta);
      if (drag.edge !== "start") e = addDays(e, drag.delta);
      if (drag.edge === "start" && s > e) s = e;
      if (drag.edge === "end" && e < s) e = s;
      return Object.assign({}, b, { start: s, end: e });
    }
    function progressOf(r) { if (!spec.progress) return null; var v = Number(r[spec.progress]); return isNaN(v) ? 0 : Math.max(0, Math.min(100, v)); }
    function open(name) { ctx.navigate("#/r/" + m + "/" + encodeURIComponent(name)); }

    // y positions for the arrows: lane headers and rows in display order
    var y = HEAD, pos = {}, rowsEl = [];
    var links = ganttLinks(spec, all.bars), lateOf = {}, predOf = {};
    links.forEach(function (l) { if (l.late) lateOf[l.to] = true; predOf[l.to] = l.from; });
    var byName = {};
    all.bars.forEach(function (b) { byName[b.name] = b; });

    function pointer(b, edge) {
      if (ro) return edge === "move" ? { onClick: function () { open(b.name); } } : {}; // read only: a tap opens the record
      return {
        onPointerDown: function (e) {
          if (e.button !== undefined && e.button !== 0) return;
          e.stopPropagation();
          var st = { name: b.name, edge: edge, x0: e.clientX, delta: 0, moved: false };
          dragRef.current = st;
          setDrag(st);
          try { e.currentTarget.setPointerCapture(e.pointerId); } catch (x) { /* synthetic events */ }
        },
        onPointerMove: function (e) {
          var st = dragRef.current;
          if (!st || st.name !== b.name || st.edge !== edge) return;
          var d = Math.round((e.clientX - st.x0) / px);
          if (Math.abs(e.clientX - st.x0) > 3) st.moved = true;
          if (d !== st.delta) { st = Object.assign({}, st, { delta: d }); dragRef.current = st; setDrag(st); }
        },
        onPointerUp: function (e) {
          var st = dragRef.current;
          if (!st || st.name !== b.name) return;
          dragRef.current = null;
          setDrag(null);
          e.stopPropagation();
          if (st.delta) rs.save(b.rec, ganttShift(spec, b.rec, st.delta, st.edge));
          else if (!st.moved && edge === "move") open(b.name);
        },
        onPointerCancel: function () { dragRef.current = null; setDrag(null); }
      };
    }

    function barRow(b0) {
      var b = preview(b0), r = b.rec, left = dayDiff(win.from, b.start) * px, w = Math.max(px, (dayDiff(b.start, b.end) + 1) * px);
      var prog = progressOf(r), late = lateOf[b.name], pred = predOf[b.name] && byName[predOf[b.name]];
      pos[b.name] = { y: y + ROW / 2, x0: left, x1: left + w };
      y += ROW;
      var range = dayText(b.start) + " – " + dayText(b.end);
      var label = b.title + ", " + range + (prog != null ? ", " + T("{n}% selesai", { n: Math.round(prog) }) : "") + (pred ? ", " + T("setelah {task}", { task: pred.title }) : "") + (late ? ", " + T("mulai sebelum {task} selesai", { task: pred.title }) : "");
      return h("div", { key: b.name, className: "ap-gantt-row", role: "row" },
        h("div", { className: "ap-gantt-name", role: "rowheader" },
          h("a", { href: "#/r/" + m + "/" + encodeURIComponent(b.name), className: "ap-gantt-link" }, b.title),
          ro ? null : h("button", { type: "button", className: "ap-cal-ev-edit", "aria-label": T("Ubah jadwal {record}", { record: b.title }), title: T("Ubah jadwal"), onClick: function () { setDlg(b.name); } }, h(R.Icon, { name: "calendar" }))),
        h("div", { className: "ap-gantt-track", role: "cell", style: { width: width + "px" } },
          h("div", Object.assign({ className: "ap-gantt-bar" + (late ? " late" : "") + (drag && drag.name === b.name ? " dragging" : "") + (rs.busy(b.name) ? " busy" : "") + (ro ? " ro" : ""),
              style: { left: left + "px", width: w + "px" }, tabIndex: 0, role: "button", "aria-label": label, title: label,
              onKeyDown: function (e) { if (e.key === "Enter") open(b.name); } }, pointer(b0, "move")),
            prog != null ? h("span", { className: "ap-gantt-prog", style: { width: prog + "%" }, "aria-hidden": "true" }) : null,
            h("span", { className: "ap-gantt-bar-t", "aria-hidden": "true" }, b.title),
            late ? h("span", { className: "ap-gantt-late", "aria-hidden": "true" }, "!") : null,
            ro ? null : h("span", Object.assign({ className: "ap-gantt-h start", "aria-hidden": "true", title: T("Geser mulai") }, pointer(b0, "start"))),
            ro ? null : h("span", Object.assign({ className: "ap-gantt-h end", "aria-hidden": "true", title: T("Geser selesai") }, pointer(b0, "end"))))));
    }

    lanes.forEach(function (ln) {
      if (laneF) {
        rowsEl.push(h("div", { key: "lane:" + ln.key, className: "ap-gantt-lane", role: "row" },
          h("div", { className: "ap-gantt-name", role: "rowheader" }, h("b", null, ln.label), h("span", { className: "n" }, ln.bars.length)),
          h("div", { className: "ap-gantt-track", role: "cell", style: { width: width + "px" } })));
        y += LANE;
      }
      ln.bars.forEach(function (b) { rowsEl.push(barRow(b)); });
    });
    if (all.unscheduled.length) {
      rowsEl.push(h("div", { key: "lane:__none", className: "ap-gantt-lane", role: "row" },
        h("div", { className: "ap-gantt-name", role: "rowheader" }, h("b", null, T("Belum dijadwalkan")), h("span", { className: "n" }, all.unscheduled.length)),
        h("div", { className: "ap-gantt-track", role: "cell", style: { width: width + "px" } })));
      all.unscheduled.forEach(function (u) {
        rowsEl.push(h("div", { key: u.name, className: "ap-gantt-row", role: "row" },
          h("div", { className: "ap-gantt-name", role: "rowheader" },
            h("a", { href: "#/r/" + m + "/" + encodeURIComponent(u.name), className: "ap-gantt-link" }, u.title),
            ro ? null : h("button", { type: "button", className: "ap-cal-ev-edit", "aria-label": T("Ubah jadwal {record}", { record: u.title }), title: T("Ubah jadwal"), onClick: function () { setDlg(u.name); } }, h(R.Icon, { name: "calendar" }))),
          h("div", { className: "ap-gantt-track", role: "cell", style: { width: width + "px" } }, h("span", { className: "ap-gantt-nodate" }, T("Belum ada tanggal")))));
      });
    }

    var ticks = ganttTicks(win.from, win.days, scale);
    var ruler = h("div", { className: "ap-gantt-row ap-gantt-head", role: "row" },
      h("div", { className: "ap-gantt-name", role: "columnheader" }, L(mm.label)),
      h("div", { className: "ap-gantt-track ap-gantt-ruler", role: "columnheader", style: { width: width + "px" } },
        ticks.map(function (t) {
          return h("span", { key: t.day, className: "ap-gantt-tick" + (t.major ? " major" : ""), style: { left: t.day * px + "px", width: scale === "day" ? px + "px" : undefined } },
            t.month ? h("b", null, t.month) : null, t.text);
        })));

    var arrows = links.map(function (l, i) {
      var a = pos[l.from], b = pos[l.to];
      if (!a || !b) return null;
      var x0 = a.x1, y0 = a.y, x1 = b.x0, y1 = b.y, mid = Math.max(x0 + 8, Math.min(x1 - 8, x0 + 12));
      var d = x1 - 8 >= x0 + 8 ? "M" + x0 + " " + y0 + " H" + mid + " V" + y1 + " H" + (x1 - 2)
        : "M" + x0 + " " + y0 + " H" + (x0 + 8) + " V" + (y0 + (y1 > y0 ? ROW / 2 : -ROW / 2)) + " H" + (x1 - 8) + " V" + y1 + " H" + (x1 - 2);
      return h("path", { key: i, d: d, className: l.late ? "late" : "", markerEnd: l.late ? "url(#ap-gantt-arrow-late)" : "url(#ap-gantt-arrow)" });
    });

    var rec = null;
    if (dlg) (p.rows || []).forEach(function (r) { if (r.name === dlg) rec = rs.shown(r); });

    var tools = h("div", { className: "ap-gantt-tools" },
      h("div", { className: "rk-seg", role: "group", "aria-label": T("Skala") }, SCALE_LABEL.map(function (x) {
        return h("button", { key: x[0], type: "button", "aria-pressed": scale === x[0] ? "true" : "false", onClick: function () { if (scale !== x[0]) p.onScale(x[0]); } }, x[1]);
      })),
      narrow ? h("span", { className: "ap-gantt-ro" }, T("Hanya lihat di layar kecil. Ubah jadwal dari layar yang lebih lebar atau dari formulirnya.")) : null);

    if (p.loading && !(p.rows || []).length) return h("div", { className: "ap-gantt" }, tools, h(R.Skeleton, { variant: "text", lines: 6 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat jadwal…")));
    if (!(p.rows || []).length) return h("div", { className: "ap-gantt" }, tools, h("div", { className: "rk-cmd-empty" }, T("Tidak ada data yang cocok dengan filter")));

    return h("div", { className: "ap-gantt" + (narrow ? " narrow" : "") },
      tools,
      p.total > (p.rows || []).length ? h(R.Alert, { tone: "info", title: T("Sebagian saja") }, "Menampilkan " + (p.rows || []).length + " dari " + p.total + " data. Persempit dengan filter.") : null,
      h("div", { className: "ap-gantt-scroll" },
        h("div", { className: "ap-gantt-table", role: "table", "aria-label": T("Gantt {model}", { model: L(mm.label).toLowerCase() }) },
          ruler, rowsEl,
          today >= 0 && today < win.days ? h("span", { className: "ap-gantt-today", style: { left: "calc(var(--ap-gantt-name) + " + (today * px + px / 2) + "px)" }, "aria-hidden": "true" }) : null,
          arrows.length ? h("svg", { className: "ap-gantt-links", width: width, height: y, style: { left: "var(--ap-gantt-name)" }, "aria-hidden": "true" },
            h("defs", null,
              h("marker", { id: "ap-gantt-arrow", viewBox: "0 0 8 8", refX: 7, refY: 4, markerWidth: 7, markerHeight: 7, orient: "auto" }, h("path", { d: "M0 0 L8 4 L0 8 z" })),
              h("marker", { id: "ap-gantt-arrow-late", viewBox: "0 0 8 8", refX: 7, refY: 4, markerWidth: 7, markerHeight: 7, orient: "auto", className: "late" }, h("path", { d: "M0 0 L8 4 L0 8 z" }))),
            arrows) : null)),
      rec ? h(RA.ScheduleDialog, { ctx: ctx, model: m, spec: spec, rec: rec, busy: dlgBusy, onClose: function () { setDlg(null); },
        onSave: function (patch) { setDlgBusy(true); rs.save(rec, patch, function () { setDlgBusy(false); setDlg(null); }); } }) : null);
  }

  RA.GanttView = GanttView;
})(typeof window !== "undefined" ? window : globalThis);
