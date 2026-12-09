"use strict";
process.env.TZ = "Asia/Jakarta";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function load() {
  const w = {};
  for (const f of ["calendar.js", "gantt.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w, Date }, { filename: f });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
const D = (y, m, d) => new Date(y, m - 1, d);

const PROYEK = { name: "proyek", type: "select", options: [{ value: "renovasi", label: { id: "Renovasi" } }, { value: "cabang", label: { id: "Cabang baru" } }] };
const TASK = {
  fields: [{ name: "tugas", type: "data" }, PROYEK, { name: "mulai", type: "date" }, { name: "selesai", type: "date" }, { name: "kemajuan", type: "percent" },
    { name: "setelah", type: "link", to: "tugas_proyek" }, { name: "selesai_jam", type: "datetime" }, { name: "catatan", type: "text" }],
  views: { gantt: { start: "mulai", end: "selesai", title: "tugas", progress: "kemajuan", depends_on: "setelah", group_by: "proyek" } }
};
const SPEC = { start: "mulai", end: "selesai", title: "tugas", progress: "kemajuan", dependsOn: "setelah", groupBy: "proyek", type: "date" };
const ROWS = [
  { name: "T1", tugas: "Bongkar", proyek: "renovasi", mulai: "2026-12-01", selesai: "2026-12-04", kemajuan: 100 },
  { name: "T2", tugas: "Cat ulang", proyek: "renovasi", mulai: "2026-12-04", selesai: "2026-12-09", kemajuan: 20, setelah: "T1" },
  { name: "T3", tugas: "Sewa ruko", proyek: "cabang", mulai: "2026-12-02", selesai: "2026-12-02" },
  { name: "T4", tugas: "Pasang listrik", proyek: "", mulai: "2026-12-10", selesai: "2026-12-12", setelah: "T2" },
  { name: "T5", tugas: "Izin", proyek: "cabang", mulai: "", selesai: "" }
];

test("ganttSpec needs a start and an end of one date type the viewer sees; bad optional keys are dropped", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.ganttSpec(TASK, "tugas_proyek")), SPEC);
  const odd = Object.assign({}, TASK, { views: { gantt: { start: "mulai", end: "selesai", progress: "catatan", depends_on: "tugas", group_by: "catatan", title: "hilang" } } });
  assert.deepStrictEqual(plain(A.ganttSpec(odd, "tugas_proyek")), { start: "mulai", end: "selesai", title: "", progress: "", dependsOn: "", groupBy: "", type: "date" });
  assert.strictEqual(A.ganttSpec(Object.assign({}, TASK, { views: { gantt: { start: "mulai", end: "selesai_jam" } } })), null, "mixed types");
  assert.strictEqual(A.ganttSpec(Object.assign({}, TASK, { views: { gantt: { start: "mulai", end: "tidak_ada" } } })), null, "an end hidden from the viewer");
  assert.strictEqual(A.ganttSpec({ fields: TASK.fields }), null, "no implicit Gantt");
  assert.strictEqual(A.ganttSpec(TASK, "lain").dependsOn, "", "depends_on links to this same model");
  const multi = Object.assign({}, TASK, { fields: TASK.fields.concat([{ name: "menunggu", type: "multilink", to: "tugas_proyek" }]), views: { gantt: Object.assign({}, TASK.views.gantt, { depends_on: "menunggu" }) } });
  assert.strictEqual(A.ganttSpec(multi, "tugas_proyek").dependsOn, "menunggu", "a multilink to this same model waits for several tasks");
  assert.strictEqual(A.ganttSpec(multi, "lain").dependsOn, "", "a multilink to another model is dropped");
});

test("ganttBars and ganttLanes: option order, the empty lane last, bars by start then title, no dates set apart", () => {
  const A = load();
  const all = A.ganttBars(SPEC, ROWS);
  assert.deepStrictEqual(plain(all.unscheduled.map((u) => u.title)), ["Izin"]);
  const lanes = A.ganttLanes(all.bars, "proyek", PROYEK, (fd, k) => k ? k.toUpperCase() : "Tanpa proyek");
  assert.deepStrictEqual(plain(lanes.map((l) => [l.key, l.label, l.bars.map((b) => b.name)])), [["renovasi", "RENOVASI", ["T1", "T2"]], ["cabang", "CABANG", ["T3"]], ["", "Tanpa proyek", ["T4"]]]);
  assert.deepStrictEqual(plain(A.ganttLanes(all.bars, "", null).map((l) => l.bars.map((b) => b.name))), [["T1", "T3", "T2", "T4"]]);
  const chk = { name: "penting", type: "check" };
  const c = A.ganttLanes(A.ganttBars(SPEC, [{ name: "a", mulai: "2026-12-01", selesai: "2026-12-01", penting: false }, { name: "b", mulai: "2026-12-01", selesai: "2026-12-01", penting: true }]).bars, "penting", chk);
  assert.deepStrictEqual(plain(c.map((l) => l.key)), ["true", "false"]);
  // datetime bars cover the local days of their start and end
  const st = { start: "a", end: "b", type: "datetime" };
  const b = A.ganttBars(st, [{ name: "x", a: "2026-12-09T20:00:00Z", b: "2026-12-10T01:00:00Z" }]).bars[0];
  assert.deepStrictEqual([A.ymd(b.start), A.ymd(b.end)], ["2026-12-10", "2026-12-10"]);
});

test("ganttWindow pads the bars and keeps a minimum per scale", () => {
  const A = load();
  const bars = A.ganttBars(SPEC, ROWS).bars;
  const w = A.ganttWindow(bars, D(2026, 12, 10), "day");
  assert.deepStrictEqual([A.ymd(w.from), w.days], ["2026-11-29", 21]);
  assert.strictEqual(A.ganttWindow(bars, D(2026, 12, 10), "month").days, 150);
  const empty = A.ganttWindow([], D(2026, 12, 10), "week");
  assert.deepStrictEqual([A.ymd(empty.from), empty.days], ["2026-12-08", 56]);
  const long = A.ganttWindow(A.ganttBars(SPEC, [{ name: "y", mulai: "2026-01-01", selesai: "2026-12-31" }]).bars, D(2026, 12, 10), "day");
  assert.strictEqual(long.days, 370, "two days before and three after a whole year");
});

test("ganttShift moves both edges or one, never past the other (contract 0118 §4)", () => {
  const A = load();
  const r = ROWS[1];
  assert.deepStrictEqual(plain(A.ganttShift(SPEC, r, 3, "move")), { mulai: "2026-12-07", selesai: "2026-12-12" });
  assert.deepStrictEqual(plain(A.ganttShift(SPEC, r, -2, "start")), { mulai: "2026-12-02" });
  assert.deepStrictEqual(plain(A.ganttShift(SPEC, r, 9, "start")), { mulai: "2026-12-09" }, "the start stops at the end");
  assert.deepStrictEqual(plain(A.ganttShift(SPEC, r, -9, "end")), { selesai: "2026-12-04" }, "the end stops at the start");
  assert.strictEqual(A.ganttShift(SPEC, r, 0, "move"), null);
  assert.strictEqual(A.ganttShift(SPEC, ROWS[4], 2, "move"), null, "no dates, nothing to move");
  const st = { start: "a", end: "b", type: "datetime" };
  assert.deepStrictEqual(plain(A.ganttShift(st, { a: "2026-12-10T02:15:00Z", b: "2026-12-11T09:00:00Z" }, 2, "move")), { a: "2026-12-12T02:15:00Z", b: "2026-12-13T09:00:00Z" });
  assert.deepStrictEqual(plain(A.ganttShift(st, { a: "2026-12-10T02:15:00Z", b: "2026-12-11T01:00:00Z" }, 3, "start")), { a: "2026-12-11T01:00:00Z" });
});

test("ganttLinks: an arrow per predecessor on the chart, late when a task starts before the one it waits for ends", () => {
  const A = load();
  const bars = A.ganttBars(SPEC, ROWS).bars;
  assert.deepStrictEqual(plain(A.ganttLinks(SPEC, bars)), [{ from: "T1", to: "T2", late: true }, { from: "T2", to: "T4", late: false }]);
  assert.deepStrictEqual(plain(A.ganttLinks(Object.assign({}, SPEC, { dependsOn: "" }), bars)), []);
  const st = { start: "a", end: "b", dependsOn: "p", type: "datetime" };
  const tb = A.ganttBars(st, [{ name: "x", a: "2026-12-10T01:00:00Z", b: "2026-12-10T03:00:00Z" }, { name: "y", a: "2026-12-10T03:00:00Z", b: "2026-12-10T05:00:00Z", p: "x" }]).bars;
  assert.deepStrictEqual(plain(A.ganttLinks(st, tb)), [{ from: "x", to: "y", late: false }], "a datetime may start the moment the other ends");
  // a multilink depends_on (contract 0115): an arrow from each task it waits for, repeats and unknown names dropped
  const ms = Object.assign({}, SPEC, { dependsOn: "menunggu" });
  const mrows = ROWS.map((r) => Object.assign({}, r, { menunggu: r.name === "T4" ? ["T2", "T3", "T2", "T9", "T4"] : r.name === "T2" ? ["T1"] : [] }));
  assert.deepStrictEqual(plain(A.ganttLinks(ms, A.ganttBars(ms, mrows).bars)),
    [{ from: "T1", to: "T2", late: true }, { from: "T2", to: "T4", late: false }, { from: "T3", to: "T4", late: false }]);
});

test("ganttTicks: every day on Hari, Mondays on Minggu, months on Bulan", () => {
  const A = load();
  const day = A.ganttTicks(D(2026, 11, 29), 5, "day");
  assert.deepStrictEqual(plain(day.map((t) => [t.day, t.text, t.month])), [[0, "29", "Nov 2026"], [1, "30", ""], [2, "1", "Des 2026"], [3, "2", ""], [4, "3", ""]]);
  assert.deepStrictEqual(plain(A.ganttTicks(D(2026, 11, 29), 15, "week").map((t) => t.text)), ["30 Nov", "7 Des"]);
  assert.deepStrictEqual(plain(A.ganttTicks(D(2026, 11, 29), 40, "month").map((t) => t.text)), ["Nov 2026", "Des 2026", "Jan 2027"]);
});
