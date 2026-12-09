"use strict";
// the calendar's helpers in Jakarta time (UTC+7, no daylight saving), as the kernel's demo org
process.env.TZ = "Asia/Jakarta";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// calendar.js, gantt.js, list.js and views.js in one window, as index.html loads them (contract 0118)
function load() {
  const w = {};
  for (const f of ["tree.js", "calendar.js", "gantt.js", "list.js", "views.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w, Date }, { filename: f });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
const D = (y, m, d, hh, mm) => new Date(y, m - 1, d, hh || 0, mm || 0);

const APPT = {
  label: { id: "Janji temu" }, title_field: "pelanggan",
  fields: [
    { name: "pelanggan", type: "data" },
    { name: "layanan", type: "select", options: [{ value: "potong", label: { id: "Potong" } }, { value: "warna", label: { id: "Warna" }, tone: "info" }, { value: "cuci" }] },
    { name: "staf", type: "link", to: "user" },
    { name: "mulai", type: "datetime" },
    { name: "selesai", type: "datetime" },
    { name: "tanggal", type: "date" }
  ],
  views: { calendar: { start: "mulai", end: "selesai", title: "pelanggan", color_by: "layanan" } }
};
const VISIT = { fields: [{ name: "dibuat", type: "date", hidden: true }, { name: "tujuan", type: "data" }, { name: "tanggal", type: "date" }, { name: "jam", type: "datetime" }] };

test("calendarSpec reads views.calendar, falls back to the first visible date field, and checks the viewer's fields", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.calendarSpec(APPT)), { start: "mulai", end: "selesai", title: "pelanggan", colorBy: "layanan", type: "datetime", implicit: false });
  assert.deepStrictEqual(plain(A.calendarSpec(VISIT)), { start: "tanggal", end: "", title: "", colorBy: "", type: "date", implicit: true }, "the hidden date is skipped");
  // an end of another type, a colour on a text field and a missing title are dropped; a start the viewer cannot see hides the calendar
  const odd = { fields: APPT.fields.concat([{ name: "catatan", type: "text" }]), views: { calendar: { start: "mulai", end: "tanggal", title: "hilang", color_by: "catatan" } } };
  assert.deepStrictEqual(plain(A.calendarSpec(odd)), { start: "mulai", end: "", title: "", colorBy: "", type: "datetime", implicit: false });
  assert.strictEqual(A.calendarSpec({ fields: [{ name: "a", type: "data" }], views: { calendar: { start: "mulai" } } }), null);
  assert.strictEqual(A.calendarSpec({ fields: [{ name: "a", type: "data" }] }), null, "no date field, no calendar");
  assert.strictEqual(A.calendarSpec({ single: true, fields: [{ name: "d", type: "date" }] }), null, "a settings model opens its form");
  assert.strictEqual(A.calendarSpec({ is_submittable: true, fields: [{ name: "posting_date", type: "date" }] }), null, "a document's dates are for the books");
  assert.strictEqual(A.calendarSpec({ is_submittable: true, fields: [{ name: "kirim", type: "date" }], views: { calendar: { start: "kirim" } } }).start, "kirim", "unless it declares views.calendar");
});

test("calendarRange: Bulan is six weeks from a Monday, Minggu Monday to Sunday, Hari one day", () => {
  const A = load();
  const m = A.calendarRange("month", D(2026, 12, 10));
  assert.strictEqual(A.ymd(m.from), "2026-11-30");
  assert.strictEqual(A.ymd(m.to), "2027-01-11");
  assert.strictEqual(m.days.length, 42);
  const w = A.calendarRange("week", D(2026, 12, 13)); // a Sunday belongs to the week before it
  assert.deepStrictEqual([A.ymd(w.from), A.ymd(w.to), w.days.length], ["2026-12-07", "2026-12-14", 7]);
  const d = A.calendarRange("day", D(2026, 12, 10, 15));
  assert.deepStrictEqual([A.ymd(d.from), A.ymd(d.to), d.days.length], ["2026-12-10", "2026-12-11", 1]);
  assert.strictEqual(A.ymd(A.startOfWeek(D(2026, 3, 1))), "2026-02-23");
});

test("rangeClause: dates as ISO texts, an end catches what started earlier, a datetime range is a day wider", () => {
  const A = load();
  const r = A.calendarRange("month", D(2026, 12, 1));
  assert.strictEqual(A.rangeClause({ start: "tanggal", end: "", type: "date" }, r.from, r.to), "tanggal != '' && tanggal < '2027-01-11' && (tanggal >= '2026-11-30')");
  assert.strictEqual(A.rangeClause({ start: "mulai", end: "selesai", type: "datetime" }, r.from, r.to),
    "mulai != '' && mulai < '2027-01-12' && (mulai >= '2026-11-29' || selesai >= '2026-11-29')");
});

test("eventTimes: date events span whole days, a datetime without an end lasts an hour", () => {
  const A = load();
  const sd = { start: "tanggal", end: "akhir", type: "date" }, st = { start: "mulai", end: "selesai", type: "datetime" };
  const a = A.eventTimes(sd, { tanggal: "2026-12-10", akhir: "2026-12-12" });
  assert.deepStrictEqual([A.ymd(a.start), A.ymd(a.end), a.allDay], ["2026-12-10", "2026-12-12", true]);
  assert.strictEqual(A.ymd(A.eventTimes(sd, { tanggal: "2026-12-10", akhir: "2026-12-01" }).end), "2026-12-10", "an end before the start is the start");
  const b = A.eventTimes(st, { mulai: "2026-12-10T02:00:00Z" });
  assert.deepStrictEqual([b.start.getHours(), b.end.getHours(), b.allDay], [9, 10, false]);
  assert.strictEqual(A.eventTimes(st, { mulai: "" }), null);
  assert.strictEqual(A.eventTimes(sd, { tanggal: "bukan" }), null);
});

test("eventsOnDay: whole-day events first, then by time and title; a span shows on every day it covers", () => {
  const A = load();
  const st = { start: "mulai", end: "selesai", type: "datetime" };
  const ev = (rec, title) => ({ rec, title, t: A.eventTimes(rec.tanggal ? { start: "tanggal", end: "akhir", type: "date" } : st, rec) });
  const evs = [ev({ mulai: "2026-12-10T05:00:00Z" }, "Budi"), ev({ mulai: "2026-12-10T02:00:00Z" }, "Ani"), ev({ tanggal: "2026-12-09", akhir: "2026-12-11" }, "Libur"),
    ev({ mulai: "2026-12-09T16:30:00Z", selesai: "2026-12-09T18:00:00Z" }, "Malam"), ev({ mulai: "2026-12-11T02:00:00Z" }, "Besok")];
  assert.deepStrictEqual(A.eventsOnDay(evs, D(2026, 12, 10)).map((e) => e.title), ["Libur", "Malam", "Ani", "Budi"]);
  assert.deepStrictEqual(A.eventsOnDay(evs, D(2026, 12, 12)).map((e) => e.title), []);
});

test("movePatch keeps the length: a date moves both days, a datetime keeps its time or takes the slot's hour", () => {
  const A = load();
  const sd = { start: "tanggal", end: "akhir", type: "date" }, st = { start: "mulai", end: "selesai", type: "datetime" };
  assert.deepStrictEqual(plain(A.movePatch(sd, { tanggal: "2026-12-10", akhir: "2026-12-12" }, D(2026, 12, 14))), { tanggal: "2026-12-14", akhir: "2026-12-16" });
  assert.deepStrictEqual(plain(A.movePatch(sd, { tanggal: "2026-12-10", akhir: "" }, D(2026, 12, 9))), { tanggal: "2026-12-09" }, "no end, no end sent");
  assert.strictEqual(A.movePatch(sd, { tanggal: "2026-12-10" }, D(2026, 12, 10)), null, "the same day changes nothing");
  // 09:15 to 10:45 Jakarta on the 10th → the 12th keeps 09:15; the 12th at the 14:00 slot → 14:15
  const rec = { mulai: "2026-12-10T02:15:00Z", selesai: "2026-12-10T03:45:00Z" };
  assert.deepStrictEqual(plain(A.movePatch(st, rec, D(2026, 12, 12))), { mulai: "2026-12-12T02:15:00Z", selesai: "2026-12-12T03:45:00Z" });
  assert.deepStrictEqual(plain(A.movePatch(st, rec, D(2026, 12, 12), 14)), { mulai: "2026-12-12T07:15:00Z", selesai: "2026-12-12T08:45:00Z" });
  assert.strictEqual(A.movePatch(st, rec, D(2026, 12, 10), 9), null);
});

test("dialogValues and dialogPatch: local inputs, only changed keys, end not before start", () => {
  const A = load();
  const st = { start: "mulai", end: "selesai", type: "datetime" }, sd = { start: "tanggal", end: "akhir", type: "date" };
  const rec = { mulai: "2026-12-10T02:15:00Z", selesai: "2026-12-10T03:45:00Z" };
  assert.deepStrictEqual(plain(A.dialogValues(st, rec)), { start: "2026-12-10T09:15", end: "2026-12-10T10:45" });
  assert.deepStrictEqual(plain(A.dialogPatch(st, rec, { start: "2026-12-11T08:00", end: "2026-12-10T10:45" })), { error: "Selesai tidak boleh sebelum mulai." });
  assert.deepStrictEqual(plain(A.dialogPatch(st, rec, { start: "2026-12-10T08:00", end: "2026-12-10T10:45" })), { patch: { mulai: "2026-12-10T01:00:00Z" } });
  assert.deepStrictEqual(plain(A.dialogPatch(sd, { tanggal: "2026-12-10", akhir: "2026-12-11" }, { start: "", end: "" })), { error: "Isi tanggal mulai." });
  assert.deepStrictEqual(plain(A.dialogPatch(sd, { tanggal: "2026-12-10", akhir: "2026-12-11" }, { start: "2026-12-10", end: "" })), { patch: { akhir: null } }, "clearing the end");
  assert.deepStrictEqual(plain(A.dialogPatch({ start: "tanggal", end: "", type: "date" }, { tanggal: "2026-12-10" }, { start: "2026-12-10", end: "" })), { patch: {} });
});

test("colorOf: a select option's tone, else the option's place, else a stable hash", () => {
  const A = load();
  const sel = APPT.fields[1], link = APPT.fields[2];
  assert.strictEqual(A.colorOf(sel, "potong"), "c0");
  assert.strictEqual(A.colorOf(sel, "warna"), "tone-info");
  assert.strictEqual(A.colorOf(sel, "cuci"), "c2");
  assert.strictEqual(A.colorOf(sel, ""), "");
  assert.match(A.colorOf(link, "USR-001"), /^c[0-7]$/);
  assert.strictEqual(A.colorOf(link, "USR-001"), A.colorOf(link, "USR-001"));
  assert.strictEqual(A.colorOf(null, "x"), "");
});

test("periodTitle and stepAt in Indonesian", () => {
  const A = load();
  assert.strictEqual(A.periodTitle("month", D(2026, 12, 10)), "Desember 2026");
  assert.strictEqual(A.periodTitle("week", D(2026, 12, 10)), "7–13 Des 2026");
  assert.strictEqual(A.periodTitle("week", D(2026, 12, 2)), "30 Nov – 6 Des 2026");
  assert.strictEqual(A.periodTitle("week", D(2026, 12, 30)), "28 Des 2026 – 3 Jan 2027");
  assert.strictEqual(A.periodTitle("day", D(2026, 12, 10)), "Kamis, 10 Desember 2026");
  assert.strictEqual(A.ymd(A.stepAt("month", D(2026, 12, 31), 1)), "2027-01-01");
  assert.strictEqual(A.ymd(A.stepAt("week", D(2026, 12, 10), -1)), "2026-12-03");
  assert.strictEqual(A.ymd(A.stepAt("day", D(2026, 12, 31), 1)), "2027-01-01");
});

test("layoutTimed: minutes from midnight, at least 30 tall, overlaps side by side, clamped to the day", () => {
  const A = load();
  const st = { start: "mulai", end: "selesai", type: "datetime" };
  const ev = (s, e, t) => ({ title: t, rec: {}, t: A.eventTimes(st, { mulai: s, selesai: e }) });
  const out = A.layoutTimed([ev("2026-12-10T02:00:00Z", "2026-12-10T04:00:00Z", "a"), ev("2026-12-10T03:00:00Z", "2026-12-10T03:10:00Z", "b"),
    ev("2026-12-10T06:00:00Z", "2026-12-10T07:00:00Z", "c"), ev("2026-12-10T16:00:00Z", "2026-12-10T18:00:00Z", "late")], D(2026, 12, 10));
  assert.deepStrictEqual(out.map((x) => [x.e.title, x.top, x.height, x.col, x.cols]), [["a", 540, 120, 0, 2], ["b", 600, 30, 1, 2], ["c", 780, 60, 0, 1], ["late", 1380, 60, 0, 1]]);
});

test("the list offers Kalender and Gantt and opens on views.default; prefs keep the mode, scale and lane", () => {
  const A = load();
  const TASK = { fields: [{ name: "tugas", type: "data" }, { name: "proyek", type: "select", options: [{ value: "a" }] }, { name: "mulai", type: "date" }, { name: "selesai", type: "date" }],
    views: { default: "gantt", gantt: { start: "mulai", end: "selesai", group_by: "proyek" } } };
  const META = { models: { janji_temu: Object.assign({}, APPT, { views: Object.assign({ default: "calendar" }, APPT.views) }), kunjungan: VISIT, tugas: TASK, catatan: { fields: [{ name: "isi", type: "text" }], views: { default: "calendar" } } } };
  assert.deepStrictEqual(plain(A.availableViews(META, "janji_temu")), ["list", "kanban", "calendar", "group", "report"]);
  assert.deepStrictEqual(plain(A.availableViews(META, "tugas")), ["list", "kanban", "calendar", "gantt", "group", "report"]);
  assert.deepStrictEqual(plain(A.availableViews(META, "catatan")), ["list", "group", "report"]);
  const empty = { getItem: () => null };
  assert.strictEqual(A.loadListPrefs(empty, "o", "janji_temu", META).view, "calendar");
  assert.strictEqual(A.loadListPrefs(empty, "o", "tugas", META).view, "gantt");
  assert.strictEqual(A.loadListPrefs(empty, "o", "catatan", META).view, "list", "default calendar without a date field opens the list");
  const p = A.loadListPrefs(empty, "o", "tugas", META);
  assert.deepStrictEqual([p.cal, p.scale, p.lane], ["month", "week", null]);
  const kept = { getItem: () => JSON.stringify({ view: "gantt", cal: "week", scale: "day", lane: "" }) };
  const q = A.loadListPrefs(kept, "o", "tugas", META);
  assert.deepStrictEqual([q.view, q.cal, q.scale, q.lane], ["gantt", "week", "day", ""]);
  const bad = { getItem: () => JSON.stringify({ cal: "year", scale: "hour", lane: "tugas" }) };
  const b = A.loadListPrefs(bad, "o", "tugas", META);
  assert.deepStrictEqual([b.cal, b.scale, b.lane], ["month", "week", null], "a data field is no lane");
  let stored = null;
  A.saveListPrefs({ setItem: (k, v) => { stored = JSON.parse(v); } }, "o", "tugas", Object.assign({}, q, { lane: "proyek" }));
  assert.deepStrictEqual([stored.cal, stored.scale, stored.lane], ["week", "day", "proyek"]);
  assert.deepStrictEqual(plain(A.laneFields(META, "tugas")), ["proyek"]);
});

test("saved views: a Gantt view keeps its lane in group_by, a calendar view keeps nothing more (contract 0118 §7)", () => {
  const A = load();
  const g = A.viewState({ view_type: "gantt", group_by: "proyek", filter_rows: [], columns: [] }, [], { columns: ["name"] });
  assert.deepStrictEqual([g.prefs.view, g.prefs.lane, g.prefs.group], ["gantt", "proyek", null]);
  assert.strictEqual(A.viewState({ view_type: "gantt", group_by: "", filter_rows: [] }, [], {}).prefs.lane, null, "empty: the model's lane");
  assert.strictEqual("lane" in A.viewState({ view_type: "list", filter_rows: [] }, [], {}).prefs, false);
  const body = A.viewBody(Object.assign({}, g.prefs), {}, [], g);
  assert.deepStrictEqual([body.view_type, body.group_by, body.board], ["gantt", "proyek", ""]);
  assert.ok(A.sameView(body, A.viewBody(Object.assign({}, g.prefs), {}, [], g)));
  assert.ok(!A.sameView(body, A.viewBody(Object.assign({}, g.prefs, { lane: "" }), {}, [], g)), "another lane is a change");
  const c = A.viewBody({ view: "calendar", columns: [], group: "status", lane: "proyek" }, {}, [], null);
  assert.deepStrictEqual([c.view_type, c.group_by, c.board], ["calendar", "", ""]);
});
