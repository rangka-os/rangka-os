/* Rangka end-user app: the calendar view of a list (contract 0118 §1, §4-§6).
 *
 * RangkaApp.CalendarView({ctx, model, spec, rows, total, loading, mode, at, readOnly, onMode, onAt, onMoved}) shows
 * the records on a month grid (Bulan), a week or a day (Minggu, Hari: a time grid for datetime events). The list screen
 * (list.js) loads the rows of the visible range with rangeClause and keeps mode (prefs.cal) and the anchor day. A drop
 * on another day or hour slot, or "Ubah jadwal", PATCHes start (and end) as the form would: the event moves at once and
 * goes back when the kernel refuses.
 * RangkaApp.ScheduleDialog({ctx, model, spec, rec, busy, onSave, onClose}) is the "Ubah jadwal" dialog (also the Gantt's).
 * RangkaApp.useReschedule(ctx, model, onMoved) → {shown(rec), save(rec, patch, done)}: the optimistic PATCH both views use.
 *
 * Pure helpers (unit-tested in test/calendar.test.js): calendarSpec, ymd, parseDay, addDays, startOfWeek, dayDiff,
 * calendarRange, rangeClause, eventTimes, eventsOnDay, movePatch, dialogValues, dialogPatch, colorOf, periodTitle,
 * layoutTimed, fmtTime, isoUTC.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var DATE_TYPES = { date: 1, datetime: 1 }, GROUP_TYPES = { select: 1, link: 1, check: 1 };
  var MONTHS = ["Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"];
  var MONTHS_SHORT = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  var DAYS = ["Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"]; // Date.getDay() order
  var DAYS_SHORT = ["Min", "Sen", "Sel", "Rab", "Kam", "Jum", "Sab"];
  var HOUR_MS = 3600000, DAY_MS = 86400000, PALETTE = 8;
  // the person's language and zone (contract 0125 §6): names of months and days, and datetimes shown on their wall clock
  function I18N() { return global.RangkaI18n || null; }
  function monthNames(long) { var I = I18N(); return I ? I.months(long) : long ? MONTHS : MONTHS_SHORT; }
  function dayNames() { var I = I18N(); return I ? I.days() : DAYS; }
  function dayShort() { var I = I18N(); return I ? I.days().map(function (x) { return x.slice(0, 3); }) : DAYS_SHORT; }
  /** A stored datetime on the person's wall clock (a Date whose local fields are their zone's time). */
  function wallOf(v) { var I = I18N(); return I && I.wall ? I.wall(v) : new Date(v); }
  /** A wall-clock Date back to the instant it stands for. */
  function instantOf(d) { var I = I18N(); return I && I.instant ? I.instant(d) : d; }
  /** "Minggu" as a week: the catalogue's "Minggu" is the day (Sunday), so the week is written here. */
  function weekWord() { var I = I18N(); return I && I.language() === "en" ? "Week" : "Minggu"; }
  /** Now on the person's wall clock. */
  function nowWall() { return wallOf(new Date()); }
  var TONES = { ok: 1, warn: 1, bad: 1, info: 1, muted: 1 };

  /* ================================================================ pure helpers */

  function fieldOf(mm, f) { return f ? (mm.fields || []).filter(function (x) { return x.name === f; })[0] : null; }

  /** The calendar of a model as this viewer sees it: views.calendar when its start is a field in their meta (a field
   *  hidden from them is not), else the first visible date or datetime field of a model that is not submittable (the
   *  implicit calendar, contract 0118 §1; meta/validate_calgantt.go ImplicitCalendarField). {start, end, title,
   *  colorBy, type, implicit} or null. */
  function calendarSpec(mm) {
    if (!mm || mm.single) return null;
    var cv = (mm.views || {}).calendar;
    if (cv && typeof cv === "object" && cv.start) {
      var sf = fieldOf(mm, cv.start);
      if (!sf || !DATE_TYPES[sf.type]) return null;
      var ef = fieldOf(mm, cv.end), tf = fieldOf(mm, cv.title), cf = fieldOf(mm, cv.color_by);
      return { start: sf.name, end: ef && ef.type === sf.type ? ef.name : "", title: tf ? tf.name : "", colorBy: cf && GROUP_TYPES[cf.type] ? cf.name : "",
        type: sf.type, implicit: false };
    }
    if (mm.is_submittable) return null; // a document's dates are for the books: a calendar only with views.calendar
    var first = (mm.fields || []).filter(function (f) { return !f.hidden && DATE_TYPES[f.type]; })[0];
    return first ? { start: first.name, end: "", title: "", colorBy: "", type: first.type, implicit: true } : null;
  }

  function pad(n) { return (n < 10 ? "0" : "") + n; }
  /** A local day as YYYY-MM-DD. */
  function ymd(d) { return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()); }
  /** YYYY-MM-DD (or the date part of a longer text) → local midnight; null when it is not a date. */
  function parseDay(s) {
    var m = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(s || ""));
    return m ? new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])) : null;
  }
  function midnight(d) { return new Date(d.getFullYear(), d.getMonth(), d.getDate()); }
  /** d plus n calendar days, at the same local time (daylight saving does not shift it). */
  function addDays(d, n) { return new Date(d.getFullYear(), d.getMonth(), d.getDate() + n, d.getHours(), d.getMinutes(), d.getSeconds()); }
  /** The Monday on or before d (contract 0118 decision 11). */
  function startOfWeek(d) { var x = midnight(d); return addDays(x, -((x.getDay() + 6) % 7)); }
  /** Whole calendar days from a to b (local days). */
  function dayDiff(a, b) { return Math.round((midnight(b) - midnight(a)) / DAY_MS); }

  /** The visible days of a mode around `at`: {from, to (exclusive), days: [Date]}. Bulan: six weeks from the Monday on
   *  or before the 1st; Minggu: Monday to Sunday; Hari: the day. */
  function calendarRange(mode, at) {
    var from, n;
    if (mode === "day") { from = midnight(at); n = 1; }
    else if (mode === "week") { from = startOfWeek(at); n = 7; }
    else { from = startOfWeek(new Date(at.getFullYear(), at.getMonth(), 1)); n = 42; }
    var days = [];
    for (var i = 0; i < n; i++) days.push(addDays(from, i));
    return { from: from, to: addDays(from, n), days: days };
  }

  /** The CEL clause for the records of [from, to) (contract 0118 §5): start set, starting before `to`, and starting or
   *  (with an end) ending on or after `from`. Dates compare as ISO texts; a datetime's bounds are a day wider each side
   *  (stored values are UTC) and the browser keeps what falls in the local days. */
  function rangeClause(spec, from, to) {
    var a = spec.type === "datetime" ? addDays(from, -1) : from, b = spec.type === "datetime" ? addDays(to, 1) : to;
    var lo = "'" + ymd(a) + "'", hi = "'" + ymd(b) + "'";
    return spec.start + " != '' && " + spec.start + " < " + hi + " && (" + spec.start + " >= " + lo + (spec.end ? " || " + spec.end + " >= " + lo : "") + ")";
  }

  /** When a record happens: {start, end, allDay} (Dates), or null without a start. A date event spans whole days (end is
   *  its last day); a datetime event without an end (or ending before it starts) lasts an hour. */
  function eventTimes(spec, rec) {
    var v = rec && rec[spec.start];
    if (!v) return null;
    if (spec.type === "date") {
      var s = parseDay(v);
      if (!s) return null;
      var e = spec.end ? parseDay(rec[spec.end]) : null;
      return { start: s, end: e && e >= s ? e : s, allDay: true };
    }
    var st = wallOf(v); // shown in the person's zone (contract 0125 §6)
    if (isNaN(st)) return null;
    var en = spec.end && rec[spec.end] ? wallOf(rec[spec.end]) : null;
    return { start: st, end: en && !isNaN(en) && en > st ? en : new Date(st.getTime() + HOUR_MS), allDay: false };
  }

  /** Whether an event touches the local day `day`. */
  function onDay(t, day) {
    var d0 = midnight(day), d1 = addDays(d0, 1);
    if (t.allDay) return t.start < d1 && t.end >= d0;
    return t.start < d1 && t.end > d0;
  }

  /** The events of one day in display order: whole-day ones first, then by start, then by title. events: [{rec, t, title}]. */
  function eventsOnDay(events, day) {
    return (events || []).filter(function (e) { return onDay(e.t, day); }).sort(function (a, b) {
      if (a.t.allDay !== b.t.allDay) return a.t.allDay ? -1 : 1;
      if (a.t.start - b.t.start) return a.t.start - b.t.start;
      var x = String(a.title || "").toLowerCase(), y = String(b.title || "").toLowerCase();
      return x < y ? -1 : x > y ? 1 : 0;
    });
  }

  /** A datetime as the kernel stores it: RFC 3339 UTC to the second. */
  function isoUTC(d) { return d.toISOString().replace(/\.\d{3}Z$/, "Z"); }

  /** The PATCH that moves rec to `day` (contract 0118 §4): the length is kept; a datetime keeps its time of day, or
   *  takes `hour` (a slot of the time grid) and keeps its minutes. null when nothing changes. */
  function movePatch(spec, rec, day, hour) {
    var t = eventTimes(spec, rec);
    if (!t) return null;
    var patch = {};
    if (spec.type === "date") {
      var dd = dayDiff(t.start, day);
      if (!dd) return null;
      patch[spec.start] = ymd(addDays(t.start, dd));
      if (spec.end && rec[spec.end]) patch[spec.end] = ymd(addDays(t.end, dd));
      return patch;
    }
    var ns = new Date(day.getFullYear(), day.getMonth(), day.getDate(), hour == null ? t.start.getHours() : hour, t.start.getMinutes(), t.start.getSeconds());
    var delta = ns - t.start;
    if (!delta) return null;
    patch[spec.start] = isoUTC(instantOf(ns));
    if (spec.end && rec[spec.end]) patch[spec.end] = isoUTC(instantOf(new Date(wallOf(rec[spec.end]).getTime() + delta)));
    return patch;
  }

  /** The inputs of "Ubah jadwal": {start, end} as <input type=date> or datetime-local values (the person's zone). */
  function dialogValues(spec, rec) {
    function one(v) {
      if (!v) return "";
      if (spec.type === "date") return String(v).slice(0, 10);
      var d = wallOf(v);
      return isNaN(d) ? "" : ymd(d) + "T" + pad(d.getHours()) + ":" + pad(d.getMinutes());
    }
    return { start: one(rec[spec.start]), end: spec.end ? one(rec[spec.end]) : "" };
  }

  /** The dialog's values → {patch} or {error}: start required, end not before start; only changed keys are sent. */
  function dialogPatch(spec, rec, vals) {
    function conv(v) {
      if (!v) return "";
      if (spec.type === "date") return v;
      var d = new Date(v); // a datetime-local value is the person's wall clock
      return isNaN(d) ? null : isoUTC(instantOf(d));
    }
    var s = conv(vals.start), e = spec.end ? conv(vals.end) : "";
    if (s === null || e === null) return { error: T("Tanggal tidak dikenali.") };
    if (!s) return { error: T("Isi tanggal mulai.") };
    if (e && (spec.type === "date" ? e < s : new Date(e) < new Date(s))) return { error: T("Selesai tidak boleh sebelum mulai.") };
    var patch = {}, cur = dialogValues(spec, rec);
    if (vals.start !== cur.start) patch[spec.start] = s;
    if (spec.end && vals.end !== cur.end) patch[spec.end] = e || null;
    return { patch: patch };
  }

  function hash(s) { var x = 0; s = String(s); for (var i = 0; i < s.length; i++) x = (x * 31 + s.charCodeAt(i)) | 0; return Math.abs(x); }

  /** The colour class of a value of the color_by field (contract 0118 decision 10): "tone-<tone>" for a select option
   *  with a tone, else "c<n>" (n < 8) by the option's position or a hash of the value; "" without a value. */
  function colorOf(fd, v) {
    if (v == null || v === "" || !fd) return "";
    if (fd.type === "select") {
      var opts = fd.options || [];
      for (var i = 0; i < opts.length; i++) if (opts[i].value === v) return opts[i].tone && TONES[opts[i].tone] ? "tone-" + opts[i].tone : "c" + (i % PALETTE);
    }
    return "c" + (hash(v) % PALETTE);
  }

  /** The heading of the visible period: "Desember 2026", "30 Nov – 6 Des 2026", "Kamis, 10 Desember 2026". */
  function periodTitle(mode, at) {
    var ML = monthNames(true), MS = monthNames(false);
    if (mode === "day") return dayNames()[at.getDay()] + ", " + at.getDate() + " " + ML[at.getMonth()] + " " + at.getFullYear();
    if (mode === "week") {
      var a = startOfWeek(at), b = addDays(a, 6);
      if (a.getMonth() === b.getMonth()) return a.getDate() + "–" + b.getDate() + " " + MS[b.getMonth()] + " " + b.getFullYear();
      return a.getDate() + " " + MS[a.getMonth()] + (a.getFullYear() !== b.getFullYear() ? " " + a.getFullYear() : "") + " – " + b.getDate() + " " + MS[b.getMonth()] + " " + b.getFullYear();
    }
    return ML[at.getMonth()] + " " + at.getFullYear();
  }

  /** The anchor of the next (dir 1) or previous (dir -1) period. */
  function stepAt(mode, at, dir) {
    if (mode === "day") return addDays(at, dir);
    if (mode === "week") return addDays(at, 7 * dir);
    return new Date(at.getFullYear(), at.getMonth() + dir, 1);
  }

  function fmtTime(d) { return pad(d.getHours()) + ":" + pad(d.getMinutes()); }

  /** Timed events of one day on the hour grid: [{e, top, height, col, cols}] in minutes from midnight (clamped to the
   *  day, at least 30 minutes tall); overlapping events share the width in columns. */
  function layoutTimed(events, day) {
    var d0 = midnight(day), d1 = addDays(d0, 1);
    var items = events.filter(function (e) { return !e.t.allDay && onDay(e.t, day); }).map(function (e) {
      var s = Math.max(e.t.start, d0), en = Math.min(e.t.end, d1);
      var top = Math.round((s - d0) / 60000), h = Math.max(30, Math.round((en - s) / 60000));
      return { e: e, top: top, height: Math.min(h, 1440 - top), col: 0, cols: 1 };
    }).sort(function (a, b) { return a.top - b.top || b.height - a.height; });
    var cluster = [], end = -1;
    function close() { var n = 0; cluster.forEach(function (x) { n = Math.max(n, x.col + 1); }); cluster.forEach(function (x) { x.cols = n; }); cluster = []; }
    items.forEach(function (it) {
      if (it.top >= end) { close(); end = -1; }
      var used = cluster.filter(function (x) { return x.top + x.height > it.top; }).map(function (x) { return x.col; });
      while (used.indexOf(it.col) >= 0) it.col++;
      cluster.push(it);
      end = Math.max(end, it.top + it.height);
    });
    close();
    return items;
  }

  RA.calendarSpec = calendarSpec;
  RA.ymd = ymd;
  RA.parseDay = parseDay;
  RA.addDays = addDays;
  RA.startOfWeek = startOfWeek;
  RA.dayDiff = dayDiff;
  RA.calendarRange = calendarRange;
  RA.rangeClause = rangeClause;
  RA.eventTimes = eventTimes;
  RA.eventsOnDay = eventsOnDay;
  RA.movePatch = movePatch;
  RA.dialogValues = dialogValues;
  RA.dialogPatch = dialogPatch;
  RA.colorOf = colorOf;
  RA.periodTitle = periodTitle;
  RA.stepAt = stepAt;
  RA.layoutTimed = layoutTimed;
  RA.fmtTime = fmtTime;
  RA.isoUTC = isoUTC;
  RA.wallOf = wallOf;
  RA.instantOf = instantOf;
  RA.nowWall = nowWall;
  RA.weekWord = weekWord;
  // the names in the person's language, read when used (the Gantt's scale)
  RA.calDays = {};
  Object.defineProperty(RA.calDays, "long", { get: dayNames });
  Object.defineProperty(RA.calDays, "short", { get: dayShort });
  Object.defineProperty(RA.calDays, "months", { get: function () { return monthNames(true); } });
  Object.defineProperty(RA.calDays, "monthsShort", { get: function () { return monthNames(false); } });

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useRef = React.useRef, useEffect = React.useEffect;

  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }
  function errorMessage(e) {
    var first = e && e.body && Array.isArray(e.body.errors) && e.body.errors[0];
    return (first && first.message) || (e && e.message) || T("Permintaan gagal");
  }
  function dayLabel(d) { return dayNames()[d.getDay()] + ", " + d.getDate() + " " + monthNames(true)[d.getMonth()]; }

  /** The optimistic PATCH of a move: the record shows its new dates at once; a refusal puts it back and toasts the
   *  kernel's words (a 403 says the person may not change it). */
  function useReschedule(ctx, m, onMoved) {
    var ps = useState({}), pending = ps[0], setPending = ps[1];
    var inflight = useRef({});
    function set(name, rec) { setPending(function (cur) { var n = Object.assign({}, cur); if (rec) n[name] = rec; else delete n[name]; return n; }); }
    return {
      shown: function (rec) { return pending[rec.name] || rec; },
      busy: function (name) { return !!inflight.current[name]; },
      save: function (rec, patch, done) {
        if (!patch || !Object.keys(patch).length || inflight.current[rec.name]) { if (done) done(false); return; }
        inflight.current[rec.name] = true;
        set(rec.name, Object.assign({}, rec, patch));
        ctx.api.update(m, rec.name, patch).then(function (saved) {
          delete inflight.current[rec.name];
          set(rec.name, null);
          var next = Object.assign({}, rec, patch, saved && saved.name != null ? saved : {});
          if (saved && saved.name != null) ctx.cache.put(m, saved);
          if (onMoved) onMoved(next);
          ctx.toast("ok", T("Jadwal {record} diubah", { record: ctx.eng.title(m, next) || rec.name }));
          if (done) done(true);
        }, function (e) {
          delete inflight.current[rec.name];
          set(rec.name, null);
          if (e && e.status === 403) ctx.toast("bad", T("Kamu tidak boleh mengubah jadwal ini"), errorMessage(e));
          else ctx.toast(e && e.status === 422 ? "warn" : "bad", errorMessage(e));
          if (done) done(false);
        });
      }
    };
  }

  /** "Ubah jadwal": the start and end as date (or date and time) inputs. */
  function ScheduleDialog(p) {
    var spec = p.spec, ctx = p.ctx, eng = ctx.eng, m = p.model;
    var vs = useState(function () { return dialogValues(spec, p.rec); }), vals = vs[0], setVals = vs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var type = spec.type === "date" ? "date" : "datetime-local";
    var title = (spec.title ? p.rec[spec.title] : eng.title(m, p.rec)) || p.rec.name;
    function label(f, fallback) { var fd = eng.field(m, f); return fd ? L(fd.label) : fallback; }
    function save() {
      var r = dialogPatch(spec, p.rec, vals);
      if (r.error) { setErr(r.error); return; }
      if (!Object.keys(r.patch).length) { p.onClose(); return; }
      p.onSave(r.patch);
    }
    return h(R.Dialog, { title: T("Ubah jadwal {record}", { record: title }), onClose: function () { if (!p.busy) p.onClose(); },
      footer: [h(R.Button, { key: "c", variant: "quiet", disabled: p.busy, onClick: p.onClose }, T("Batal")),
        h(R.Button, { key: "o", variant: "primary", loading: p.busy, disabled: p.busy, onClick: save }, T("Simpan jadwal"))] },
      h("div", { className: "ap-sched-form" },
        h(R.Field, { id: "ap-sched-start", label: label(spec.start, T("Mulai")), type: type, value: vals.start, required: true, autoFocus: true,
          onChange: function (e) { setErr(""); setVals(Object.assign({}, vals, { start: e.target.value })); } }),
        spec.end ? h(R.Field, { id: "ap-sched-end", label: label(spec.end, T("Selesai")), type: type, value: vals.end, error: err || undefined,
          onChange: function (e) { setErr(""); setVals(Object.assign({}, vals, { end: e.target.value })); } }) : null,
        err && !spec.end ? h("p", { className: "ap-sched-err", role: "alert" }, err) : null,
        spec.type === "datetime" ? h("p", { className: "ap-sched-hint" }, T("Waktu mengikuti zona waktumu: {zone}.", { zone: I18N() ? I18N().timeZone() : "" })) : null));
  }

  var MODES = [["month", T("Bulan")], ["week", weekWord()], ["day", T("Hari")]];
  var HOUR_PX = 44, MONTH_SHOWN = 3, FIRST_HOUR = 7;

  function CalendarView(p) {
    var ctx = p.ctx, m = p.model, spec = p.spec, eng = ctx.eng, mm = ctx.meta.models[m];
    var narrow = RA.useNarrow ? RA.useNarrow() : false;
    var mode = p.mode || "month", at = p.at;
    var rs = useReschedule(ctx, m, p.onMoved);
    var ds = useState(null), drag = ds[0], setDrag = ds[1];
    var os = useState(null), over = os[0], setOver = os[1];
    var dl = useState(null), dlg = dl[0], setDlg = dl[1];
    var bs = useState(false), dlgBusy = bs[0], setDlgBusy = bs[1];
    var grid = useRef(null);
    var range = calendarRange(mode, at), today = midnight(nowWall());
    var cf = spec.colorBy ? eng.field(m, spec.colorBy) : null;
    var ro = !!p.readOnly;

    useEffect(function () { if (grid.current) grid.current.scrollTop = FIRST_HOUR * HOUR_PX; }, [mode, spec.type, narrow]);

    function titleOf(r) { return (spec.title ? r[spec.title] : eng.title(m, r)) || r.name; }
    function colorText(r) {
      var v = r[spec.colorBy];
      if (!cf || v == null || v === "") return "";
      if (cf.type === "select") { var o = (cf.options || []).filter(function (x) { return x.value === v; })[0]; return o ? L(o.label) : String(v); }
      if (cf.type === "check") return v ? T("Ya") : T("Tidak");
      return ctx.cache.title(cf.to, v);
    }
    var events = (p.rows || []).map(function (r0) {
      var r = rs.shown(r0), t = eventTimes(spec, r);
      return t ? { rec: r, t: t, title: titleOf(r) } : null;
    }).filter(Boolean);
    var byName = {};
    events.forEach(function (e) { byName[e.rec.name] = e; });

    function when(e) {
      var t = e.t;
      if (t.allDay) return dayDiff(t.start, t.end) ? t.start.getDate() + " " + monthNames(false)[t.start.getMonth()] + " – " + t.end.getDate() + " " + monthNames(false)[t.end.getMonth()] : T("Sepanjang hari");
      return fmtTime(t.start) + "–" + fmtTime(t.end);
    }
    function open(e) { ctx.navigate("#/r/" + m + "/" + encodeURIComponent(e.rec.name)); }
    function drop(day, hour) {
      return function (ev) {
        ev.preventDefault();
        setOver(null);
        var n = drag || (ev.dataTransfer && ev.dataTransfer.getData("text/plain"));
        setDrag(null);
        var e = n && byName[n];
        if (!e || ro) return;
        rs.save(e.rec, movePatch(spec, e.rec, day, hour));
      };
    }
    function target(key, day, hour) {
      if (ro) return {};
      return { onDragOver: function (ev) { ev.preventDefault(); if (over !== key) setOver(key); }, onDragLeave: function () { if (over === key) setOver(null); }, onDrop: drop(day, hour) };
    }
    function eventEl(e, opts) {
      opts = opts || {};
      var r = e.rec, ct = colorText(r), cls = colorOf(cf, r[spec.colorBy]);
      var label = e.title + ", " + when(e) + (ct ? ", " + ct : "");
      return h("article", { key: r.name + (opts.k || ""), className: "ap-cal-ev" + (cls ? " " + cls : "") + (e.t.allDay ? " allday" : "") + (drag === r.name ? " dragging" : "") + (rs.busy(r.name) ? " busy" : ""),
          style: opts.style, tabIndex: 0, role: "button", "aria-label": label, title: label, draggable: !ro,
          onDragStart: function (ev) { setDrag(r.name); try { ev.dataTransfer.setData("text/plain", r.name); ev.dataTransfer.effectAllowed = "move"; } catch (x) { /* some browsers refuse */ } },
          onDragEnd: function () { setDrag(null); setOver(null); },
          onClick: function () { open(e); }, onKeyDown: function (ev) { if (ev.key === "Enter" && ev.target === ev.currentTarget) open(e); } },
        h("span", { className: "ap-cal-ev-t" }, !e.t.allDay && !opts.noTime ? h("span", { className: "ap-cal-ev-time" }, fmtTime(e.t.start) + " ") : null, e.title),
        opts.detail && ct ? h("span", { className: "ap-cal-ev-sub" }, ct) : null,
        ro ? null : h("button", { type: "button", className: "ap-cal-ev-edit", "aria-label": T("Ubah jadwal {record}", { record: e.title }), title: T("Ubah jadwal"),
          onClick: function (ev) { ev.stopPropagation(); setDlg(r.name); }, onKeyDown: function (ev) { ev.stopPropagation(); } }, h(R.Icon, { name: "calendar" })));
    }

    /* ---- header: Sebelumnya, Hari ini, Berikutnya, the period, the mode */
    var head = h("div", { className: "ap-cal-head" },
      h("div", { className: "ap-cal-nav" },
        h(R.Button, { size: "sm", icon: "left", "aria-label": T("Sebelumnya"), title: T("Sebelumnya"), onClick: function () { p.onAt(stepAt(mode, at, -1)); } }),
        h(R.Button, { size: "sm", onClick: function () { p.onAt(nowWall()); } }, T("Hari ini")),
        h(R.Button, { size: "sm", icon: "right", "aria-label": T("Berikutnya"), title: T("Berikutnya"), onClick: function () { p.onAt(stepAt(mode, at, 1)); } })),
      h("h2", { className: "ap-cal-title", "aria-live": "polite" }, periodTitle(mode, at)),
      h("div", { className: "rk-seg ap-cal-modes", role: "group", "aria-label": T("Rentang kalender") }, MODES.map(function (x) {
        return h("button", { key: x[0], type: "button", "aria-pressed": mode === x[0] ? "true" : "false", onClick: function () { if (mode !== x[0]) p.onMode(x[0]); } }, x[1]);
      })));

    var legend = null;
    if (cf && cf.type === "select" && (cf.options || []).length) {
      legend = h("ul", { className: "ap-cal-legend", "aria-label": T("Warna menurut {field}", { field: L(cf.label) }) }, (cf.options || []).map(function (o) {
        return h("li", { key: o.value }, h("span", { className: "ap-cal-dot " + colorOf(cf, o.value), "aria-hidden": "true" }), L(o.label));
      }));
    }

    var body;
    if (mode === "month") {
      var month = at.getMonth();
      body = h("div", { className: "ap-cal-month" + (narrow ? " narrow" : "") },
        h("div", { className: "ap-cal-wd", "aria-hidden": "true" }, [1, 2, 3, 4, 5, 6, 0].map(function (d) { return h("span", { key: d }, narrow ? dayShort()[d].charAt(0) : dayShort()[d]); })),
        h("ol", { className: "ap-cal-days", "aria-label": T("Kalender {period}", { period: periodTitle(mode, at) }) }, range.days.map(function (d) {
          var list = eventsOnDay(events, d), key = ymd(d);
          var cls = "ap-cal-day" + (d.getMonth() !== month ? " out" : "") + (+d === +today ? " today" : "") + (over === key ? " over" : "");
          var aria = dayLabel(d) + (list.length ? ", " + T("{n} jadwal", { n: list.length }) : ", " + T("kosong"));
          var dayBtn = h("button", { type: "button", className: "ap-cal-dnum", "aria-label": aria + ". " + T("Buka hari ini"), onClick: function () { p.onAt(d); p.onMode("day"); } }, d.getDate());
          if (narrow) {
            return h("li", Object.assign({ key: key, className: cls }, target(key, d)), dayBtn,
              list.length ? h("span", { className: "ap-cal-count", "aria-hidden": "true" }, list.length) : null);
          }
          var shown = list.slice(0, MONTH_SHOWN), more = list.length - shown.length;
          return h("li", Object.assign({ key: key, className: cls }, target(key, d)), dayBtn,
            h("div", { className: "ap-cal-evs" }, shown.map(function (e) { return eventEl(e, { k: key }); })),
            more > 0 ? h("button", { type: "button", className: "ap-cal-more", onClick: function () { p.onAt(d); p.onMode("day"); } }, "+" + more + " lainnya") : null);
        })));
    } else if (narrow && mode === "week") {
      // a phone: the week as a list of days
      body = h("ol", { className: "ap-cal-agenda", "aria-label": T("Jadwal {period}", { period: periodTitle(mode, at) }) }, range.days.map(function (d) {
        var list = eventsOnDay(events, d), key = ymd(d);
        return h("li", Object.assign({ key: key, className: "ap-cal-aday" + (+d === +today ? " today" : "") + (over === key ? " over" : "") }, target(key, d)),
          h("h3", null, dayLabel(d)),
          list.length ? h("div", { className: "ap-cal-evs" }, list.map(function (e) { return eventEl(e, { k: key, detail: true }); }))
            : h("p", { className: "ap-cal-none" }, T("Tidak ada jadwal")));
      }));
    } else {
      var days = range.days, timed = spec.type === "datetime";
      var cols = { gridTemplateColumns: (timed ? "56px " : "") + "repeat(" + days.length + ", minmax(0, 1fr))" };
      var heads = h("div", { className: "ap-cal-cols ap-cal-colhead", style: cols }, timed ? h("span", { "aria-hidden": "true" }) : null, days.map(function (d) {
        return h("div", { key: ymd(d), className: "ap-cal-colname" + (+d === +today ? " today" : "") }, dayShort()[d.getDay()] + " " + d.getDate());
      }));
      var allday = h("div", { className: "ap-cal-cols ap-cal-allday", style: cols },
        timed ? h("span", { className: "ap-cal-hourlabel" }, T("Sepanjang hari")) : null,
        days.map(function (d) {
          var key = "a" + ymd(d), list = eventsOnDay(events, d).filter(function (e) { return !timed || e.t.allDay; });
          return h("div", Object.assign({ key: key, className: "ap-cal-cell" + (over === key ? " over" : ""), role: "group", "aria-label": dayLabel(d) + (timed ? ", " + T("sepanjang hari") : "") }, target(key, d)),
            list.map(function (e) { return eventEl(e, { k: key, detail: !timed }); }),
            !timed && !list.length ? h("p", { className: "ap-cal-none" }, T("Tidak ada jadwal")) : null);
        }));
      var hours = null;
      if (timed) {
        var hourRows = [];
        for (var hr = 0; hr < 24; hr++) hourRows.push(hr);
        hours = h("div", { className: "ap-cal-grid", ref: grid },
          h("div", { className: "ap-cal-cols", style: Object.assign({ height: 24 * HOUR_PX + "px" }, cols) },
            h("div", { className: "ap-cal-hours", "aria-hidden": "true" }, hourRows.map(function (x) { return h("span", { key: x, style: { height: HOUR_PX + "px" } }, pad(x) + ":00"); })),
            days.map(function (d) {
              var placed = layoutTimed(events, d);
              return h("div", { key: ymd(d), className: "ap-cal-daycol" + (+d === +today ? " today" : ""), role: "group", "aria-label": dayLabel(d) },
                hourRows.map(function (x) {
                  var key = ymd(d) + "T" + x;
                  return h("div", Object.assign({ key: key, className: "ap-cal-slot" + (over === key ? " over" : ""), style: { height: HOUR_PX + "px" } }, target(key, d, x)));
                }),
                placed.map(function (it) {
                  return eventEl(it.e, { k: "t" + ymd(d), detail: it.height >= 60, style: { top: it.top * HOUR_PX / 60 + "px", height: it.height * HOUR_PX / 60 - 2 + "px",
                    left: "calc(" + (100 * it.col / it.cols) + "% + 2px)", width: "calc(" + (100 / it.cols) + "% - 4px)" } });
                }));
            })));
      }
      body = h("div", { className: "ap-cal-week" + (mode === "day" ? " day" : "") }, heads, allday, hours);
    }

    // the rows of a datetime range include a day either side (rangeClause): count what falls in the visible days
    var visible = events.filter(function (e) { return range.days.some(function (d) { return onDay(e.t, d); }); }).length;
    var rec = dlg && byName[dlg] ? byName[dlg].rec : null;
    var cap = p.total > (p.rows || []).length ? h(R.Alert, { tone: "info", title: T("Sebagian saja") }, T("Menampilkan {n} dari {total} data. Persempit dengan filter.", { n: (p.rows || []).length, total: p.total })) : null;
    return h("div", { className: "ap-cal", "aria-busy": p.loading ? "true" : undefined },
      head, cap, legend,
      p.loading && !(p.rows || []).length ? h("span", { className: "rk-sr", role: "status" }, T("Memuat jadwal…")) : null,
      body,
      !p.loading && !visible ? h("p", { className: "ap-cal-empty", role: "status" }, (function (v) { return mode === "day" ? T("Tidak ada {model} di hari ini.", v) : mode === "week" ? T("Tidak ada {model} di minggu ini.", v) : T("Tidak ada {model} di bulan ini.", v); })({ model: String(L(mm.label) || T("data")).toLowerCase() })) : null,
      rec ? h(ScheduleDialog, { ctx: ctx, model: m, spec: spec, rec: rec, busy: dlgBusy, onClose: function () { setDlg(null); },
        onSave: function (patch) { setDlgBusy(true); rs.save(rec, patch, function () { setDlgBusy(false); setDlg(null); }); } }) : null);
  }

  RA.useReschedule = useReschedule;
  RA.ScheduleDialog = ScheduleDialog;
  RA.CalendarView = CalendarView;
})(typeof window !== "undefined" ? window : globalThis);
