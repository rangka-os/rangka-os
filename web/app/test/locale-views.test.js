"use strict";
// Contract 0125 §5, §6 over the views of waves 3 and 4 (calendar, Gantt, pivot and reports, bulk edit, dashboard
// filters and drill-down, rename and merge): the browser is in Jakarta (UTC+7), the person in Jayapura (UTC+9).
process.env.TZ = "Asia/Jakarta";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function load(files, lang) {
  const w = {};
  const ctx = { window: w, Date, Intl };
  for (const f of ["i18n.js", "i18n/en.js"].concat(files)) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  w.RangkaI18n.set({ language: lang || "id", timezone: "Asia/Jayapura" });
  return w;
}
const CAL = { start: "mulai", end: "selesai", title: "", colorBy: "", type: "datetime" };

test("wall and instant: an instant on the person's clock and back", () => {
  const I = load([]).RangkaI18n;
  const w = I.wall("2026-12-10T01:00:00Z");
  assert.deepStrictEqual([w.getDate(), w.getHours(), w.getMinutes()], [10, 10, 0]); // 10.00 WIT, not 08.00 WIB
  assert.strictEqual(I.instant(w).toISOString(), "2026-12-10T01:00:00.000Z");
  assert.strictEqual(I.instant(new Date(2026, 11, 11, 0, 30)).toISOString(), "2026-12-10T15:30:00.000Z");
  assert.ok(isNaN(I.wall("").getTime()));
});

test("the calendar lays out, moves and edits datetimes on the person's clock", () => {
  const RA = load(["calendar.js"]).RangkaApp;
  const rec = { name: "JT-1", mulai: "2026-12-10T01:00:00Z", selesai: "2026-12-10T02:30:00Z" };
  const t = RA.eventTimes(CAL, rec);
  assert.deepStrictEqual([t.start.getHours(), t.end.getHours(), t.end.getMinutes()], [10, 11, 30]);
  // dropped on 12 Dec at 14.00 (their clock): the length is kept
  assert.deepStrictEqual(JSON.parse(JSON.stringify(RA.movePatch(CAL, rec, new Date(2026, 11, 12), 14))),
    { mulai: "2026-12-12T05:00:00Z", selesai: "2026-12-12T06:30:00Z" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(RA.dialogValues(CAL, rec))), { start: "2026-12-10T10:00", end: "2026-12-10T11:30" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(RA.dialogPatch(CAL, rec, { start: "2026-12-10T09:30", end: "2026-12-10T11:30" }))), { patch: { mulai: "2026-12-10T00:30:00Z" } });
  // 23.30 WIB on the 10th is already the 11th in Jayapura
  const late = RA.eventTimes(CAL, { mulai: "2026-12-10T16:30:00Z" });
  assert.strictEqual(RA.ymd(late.start), "2026-12-11");
  // a date field is a day everywhere
  assert.strictEqual(RA.ymd(RA.eventTimes({ start: "tgl", end: "", type: "date" }, { tgl: "2026-12-10" }).start), "2026-12-10");
});

test("the calendar and the Gantt name months and days in the person's language", () => {
  const RA = load(["calendar.js", "gantt.js"], "en").RangkaApp;
  assert.strictEqual(RA.periodTitle("month", new Date(2026, 11, 10)), "December 2026");
  assert.strictEqual(RA.periodTitle("day", new Date(2026, 11, 10)), "Thursday, 10 December 2026");
  assert.strictEqual(RA.periodTitle("week", new Date(2026, 11, 10)), "7–13 Dec 2026");
  assert.strictEqual(RA.calDays.monthsShort[4], "May");
  assert.strictEqual(RA.weekWord(), "Week");
  const id = load(["calendar.js"]).RangkaApp;
  assert.strictEqual(id.periodTitle("month", new Date(2026, 4, 1)), "Mei 2026");
  assert.strictEqual(id.weekWord(), "Minggu");
});

test("a Gantt datetime bar sits on the person's days and moves on their clock", () => {
  const RA = load(["calendar.js", "gantt.js"]).RangkaApp;
  const spec = { start: "mulai", end: "selesai", title: "", progress: "", dependsOn: "", groupBy: "", type: "datetime" };
  const rec = { name: "T-1", mulai: "2026-12-10T16:30:00Z", selesai: "2026-12-11T16:30:00Z" }; // 01.30 WIT on the 11th and 12th
  const bars = RA.ganttBars(spec, [rec]).bars;
  assert.deepStrictEqual([RA.ymd(bars[0].start), RA.ymd(bars[0].end)], ["2026-12-11", "2026-12-12"]);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(RA.ganttShift(spec, rec, 1, "move"))), { mulai: "2026-12-11T16:30:00Z", selesai: "2026-12-12T16:30:00Z" });
});

test("pivot keys and report cells in the person's language and zone; buckets stay the kernel's", () => {
  const w = load(["api.js", "pivot.js"], "en"), RA = w.RangkaApp;
  assert.strictEqual(RA.pivotKeyLabel("posting_date:month", "2026-05", "Mei 2026"), "May 2026");
  assert.strictEqual(RA.pivotKeyLabel("posting_date:quarter", "2026-Q4", "K4 2026"), "Q4 2026");
  assert.strictEqual(RA.pivotKeyLabel("posting_date:week", "2026-11-30", "30 Nov 2026"), "30 Nov 2026");
  assert.strictEqual(RA.pivotKeyLabel("posting_date:year", "2026", "2026"), "2026");
  assert.strictEqual(RA.pivotKeyLabel("customer", "CUST-1", "Kopi Kenangan"), "Kopi Kenangan");
  assert.strictEqual(RA.pivotKeyLabel("paid", true, "Ya"), "Yes");
  assert.strictEqual(RA.reportCellText({ format: "datetime" }, "2026-12-10T16:30:00Z"), "11 Dec 2026 01:30");
  assert.strictEqual(RA.reportCellText({ format: "date" }, "2026-12-10"), "10 Dec 2026");
  assert.strictEqual(RA.reportCellText({ format: "check" }, true), "Yes");
  const head = RA.pivotHeaders({ fields: [{ name: "posting_date", type: "date", label: { id: "Tanggal" } }] },
    { rows: [], cols: ["posting_date:month"], values: ["count"], col_keys: [{ keys: ["2026-05"], labels: ["Mei 2026"] }] });
  assert.strictEqual(head[0][1].label, "May 2026");
});

test("the strings of waves 3 and 4 read in English", () => {
  const RA = load(["dashboard.js", "form.js", "history.js"], "en").RangkaApp;
  assert.strictEqual(RA.drillWords("Top customers", "Kopi Kenangan", "", "Kemang"), "counted in Top customers: Kopi Kenangan, outlet Kemang");
  assert.strictEqual(RA.renameNote("CUST-2", "CUST-1", true, true), "Every link, comment, task and attachment of CUST-2 moves to CUST-1, then CUST-2 goes to the Trash.");
  assert.strictEqual(RA.renameNote("CUST-2", "", false), "Every link, comment, task and attachment moves to the new name.");
  assert.strictEqual(RA.historyAction("merged", { merge: { from: "CUST-2" } }), "merged CUST-2 into this record");
  assert.strictEqual(RA.ignoresNote({ ignores: ["outlet"] }), "Does not follow the outlet filter");
  assert.strictEqual(RA.rangeError("2026-10-28", "2026-10-01"), "The From date must be on or before the To date.");
  assert.strictEqual(RA.rangeLabel("2026-08-01", "2026-10-31"), "1 Aug – 31 Oct 2026");
  // Indonesian stays the source
  const id = load(["dashboard.js", "form.js"]).RangkaApp;
  assert.strictEqual(id.drillWords("Pelanggan teratas", "Kopi Kenangan", "", "Kemang"), "dihitung di Pelanggan teratas: Kopi Kenangan, outlet Kemang");
  assert.strictEqual(id.renameNote("CUST-2", "CUST-1", true, false), "Semua tautan, komentar, tugas, dan lampiran CUST-2 pindah ke CUST-1, lalu CUST-2 dihapus permanen.");
});

test("Tugas saya counts today on the person's day", () => {
  const RA = load(["assignments.js"]).RangkaApp;
  const want = new Intl.DateTimeFormat("en-CA", { timeZone: "Asia/Jayapura", year: "numeric", month: "2-digit", day: "2-digit" }).format(new Date());
  assert.strictEqual(RA.tasks.todayISO(), want);
  assert.strictEqual(RA.tasks.todayISO(new Date(2026, 0, 5, 23, 59)), "2026-01-05"); // a given Date keeps its own day
});
