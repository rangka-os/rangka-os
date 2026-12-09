"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "assignments.js"), "utf8"), { window: w }, { filename: "assignments.js" });
const T = w.RangkaApp.tasks;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("todayISO is the device's local date", () => {
  assert.strictEqual(T.todayISO(new Date(2026, 0, 5, 23, 59)), "2026-01-05");
  assert.strictEqual(T.todayISO(new Date(2026, 11, 31, 0, 1)), "2026-12-31");
});

test("dueText says the due date in words, overdue as the kernel flags it", () => {
  assert.strictEqual(T.dueText(null, "2026-12-09"), "Tanpa tenggat");
  assert.strictEqual(T.dueText("", "2026-12-09"), "Tanpa tenggat");
  assert.strictEqual(T.dueText("2026-12-09", "2026-12-09"), "Tenggat hari ini");
  assert.strictEqual(T.dueText("2026-12-10", "2026-12-09"), "Tenggat besok");
  assert.strictEqual(T.dueText("2026-12-12", "2026-12-09"), "Tenggat 12 Des");
  assert.strictEqual(T.dueText("2027-01-03", "2026-12-09"), "Tenggat 3 Jan 2027");
  assert.strictEqual(T.dueText("2026-12-01", "2026-12-09", true), "Lewat tenggat · 1 Des");
  assert.strictEqual(T.dueText("2026-12-31", "2027-01-02", true), "Lewat tenggat · 31 Des 2026");
});

test("taskError uses the kernel's words for refusals", () => {
  assert.strictEqual(T.taskError({ status: 0 }), "Server tidak terjangkau. Coba lagi.");
  assert.strictEqual(T.taskError({ status: 422, body: { errors: [{ code: "due_in_past", message: "Tenggat tidak boleh sebelum hari ini." }] } }),
    "Tenggat tidak boleh sebelum hari ini.");
  assert.strictEqual(T.taskError({ status: 403, code: "permission_denied", message: "x" }), "Kamu tidak punya akses ke dokumen ini.");
  assert.strictEqual(T.taskError({ status: 403, code: "not_assigner", message: "Hanya yang menugaskan atau pemilik yang bisa membatalkan tugas ini." }),
    "Hanya yang menugaskan atau pemilik yang bisa membatalkan tugas ini.");
  assert.strictEqual(T.taskError({ status: 404 }), "Tugas atau dokumen ini sudah tidak ada.");
  assert.strictEqual(T.taskError(null), "");
});

test("taskHash links the record, encoded", () => {
  assert.strictEqual(T.taskHash({ model: "sales_invoice", record: "INV/2026 01" }), "#/r/sales_invoice/INV%2F2026%2001");
});

test("splitTasks keeps the kernel's order within open and closed", () => {
  const got = T.splitTasks([{ id: "a", state: "open" }, { id: "b", state: "done" }, { id: "c", state: "open" }, { id: "d", state: "cancelled" }]);
  assert.deepStrictEqual(plain(got), { open: [{ id: "a", state: "open" }, { id: "c", state: "open" }], closed: [{ id: "b", state: "done" }, { id: "d", state: "cancelled" }] });
  assert.deepStrictEqual(plain(T.splitTasks(null)), { open: [], closed: [] });
});

test("taskModelLabel and tasksBadge", () => {
  const meta = { models: { deal: { label: { id: "Peluang", en: "Deal" } } } };
  assert.strictEqual(T.taskModelLabel(meta, "deal"), "Peluang");
  assert.strictEqual(T.taskModelLabel(meta, "gone"), "gone");
  assert.strictEqual(T.tasksBadge(3), 3);
  assert.strictEqual(T.tasksBadge(0), undefined);
});

test("pickToggle adds and removes, at most ten people", () => {
  let p = T.pickToggle([], { id: 7, name: "Budi", extra: 1 });
  assert.deepStrictEqual(plain(p), [{ id: 7, name: "Budi" }]);
  p = T.pickToggle(p, { id: 7, name: "Budi" });
  assert.deepStrictEqual(plain(p), []);
  let ten = [];
  for (let i = 0; i < 10; i++) ten = T.pickToggle(ten, { id: i, name: "n" + i });
  assert.strictEqual(T.pickToggle(ten, { id: 99, name: "x" }).length, 10);
  assert.strictEqual(T.MAX_PEOPLE, 10);
  assert.strictEqual(T.NOTE_MAX, 500);
});
