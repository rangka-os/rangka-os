"use strict";
// Contracts 0144 §10 and 0145 §10: the pure helpers of terjadwal.js (Ulangi, Ingatkan saya, Terjadwal).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "terjadwal.js"), "utf8"), { window: w, Intl, Date }, { filename: "terjadwal.js" });
const J = w.RangkaApp.terjadwal;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("addMonths takes a day past the month's end to its last day, as the kernel's add_months", () => {
  assert.strictEqual(J.addMonths("2027-01-31", 1), "2027-02-28");
  assert.strictEqual(J.addMonths("2028-01-31", 1), "2028-02-29");
  assert.strictEqual(J.addMonths("2027-01-31", 2), "2027-03-31");
  assert.strictEqual(J.addMonths("2027-03-31", -1), "2027-02-28");
  assert.strictEqual(J.addMonths("2026-12-15", 1), "2027-01-15");
  assert.strictEqual(J.addMonths("2027-02-30", 1), "");
});

test("copy days are anchored to the start, never chained (31 Jan, 28 Feb, 31 Mar)", () => {
  assert.deepStrictEqual(plain(J.repeatDays("2027-01-31", "monthly", "", 4)), ["2027-02-28", "2027-03-31", "2027-04-30", "2027-05-31"]);
  assert.deepStrictEqual(plain(J.repeatDays("2028-01-31", "monthly", "", 2)), ["2028-02-29", "2028-03-31"]);
  assert.deepStrictEqual(plain(J.repeatDays("2027-01-31", "quarterly", "", 2)), ["2027-04-30", "2027-07-31"]);
  assert.deepStrictEqual(plain(J.repeatDays("2028-02-29", "yearly", "", 2)), ["2029-02-28", "2030-02-28"]);
  assert.deepStrictEqual(plain(J.repeatDays("2026-12-30", "weekly", "", 2)), ["2027-01-06", "2027-01-13"]);
  assert.deepStrictEqual(plain(J.repeatDays("2026-12-30", "daily", "", 2)), ["2026-12-31", "2027-01-01"]);
  // from today on, and none past the end day
  assert.deepStrictEqual(plain(J.repeatDays("2027-01-31", "monthly", "2027-03-01", 3, "2027-04-30")), ["2027-03-31", "2027-04-30"]);
  assert.deepStrictEqual(plain(J.repeatDays("2027-01-31", "fortnightly", "", 3)), []);
});

test("a repeat in words, and its last outcome", () => {
  const r = { frequency: "monthly", start_on: "2027-01-31", end_on: null, enabled: true, next_on: "2027-02-28" };
  assert.strictEqual(J.repeatWords(r), "Tiap bulan, mulai 31 Jan 2027 · berikutnya 28 Feb 2027");
  assert.strictEqual(J.repeatWords(Object.assign({}, r, { end_on: "2027-12-31" })), "Tiap bulan, mulai 31 Jan 2027 sampai 31 Des 2027 · berikutnya 28 Feb 2027");
  assert.strictEqual(J.repeatWords(Object.assign({}, r, { enabled: false })), "Tiap bulan, mulai 31 Jan 2027 · dijeda");
  assert.strictEqual(J.repeatWords(Object.assign({}, r, { next_on: null })), "Tiap bulan, mulai 31 Jan 2027 · selesai");
  assert.strictEqual(J.freqLabel("half_yearly"), "Tiap 6 bulan");
  assert.strictEqual(J.repeatResult({}), "");
  assert.strictEqual(J.repeatResult({ state: "made", record: "INV-2027-00002", on: "2027-02-28" }), "INV-2027-00002 dibuat 28 Feb 2027");
  assert.strictEqual(J.repeatResult({ state: "made", record: "DRAFT-X", on: "2027-02-28", reason: "held" }), "DRAFT-X dibuat 28 Feb 2027 · Menunggu persetujuan");
  assert.strictEqual(J.repeatResult({ state: "skipped", on: "2027-04-30", reason: "paused" }), "Dilewati 30 Apr 2027 · Jadwal usaha sedang dijeda");
  assert.strictEqual(J.repeatResult({ state: "failed", on: "2027-02-04", reason: "failing", error: "x" }), "Gagal 4 Feb 2027 · Gagal tiga kali berturut-turut");
  assert.strictEqual(J.repeatResult({ state: "failed", on: "2027-02-02", reason: "Pelanggan tidak ditemukan" }), "Gagal 2 Feb 2027 · Pelanggan tidak ditemukan");
});

test("the template's day is its first date field with a value, else today", () => {
  const model = { fields: [{ name: "customer", type: "link" }, { name: "posting_date", type: "date" }, { name: "due_date", type: "date" }] };
  assert.strictEqual(J.templateDay(model, { posting_date: "2027-01-31", due_date: "2027-02-14" }, "2026-12-16"), "2027-01-31");
  assert.strictEqual(J.templateDay(model, { due_date: "2027-02-14" }, "2026-12-16"), "2027-02-14");
  assert.strictEqual(J.templateDay(model, {}, "2026-12-16"), "2026-12-16");
});

test("quick times come from the kernel's now in the person's zone", () => {
  // 30 Oct 2026 01:00 UTC is a Friday 10:00 in Jayapura (UTC+9): this afternoon, tomorrow, the coming Monday
  assert.deepStrictEqual(plain(J.quickTimes("2026-10-30T01:00:00Z", "Asia/Jayapura").map((q) => q.key + " " + q.local)),
    ["sore 2026-10-30T16:00", "besok 2026-10-31T09:00", "senin 2026-11-02T09:00"]);
  // the same instant is 08:00 in Jakarta; at 15:00 or later there is no "this afternoon"
  assert.deepStrictEqual(plain(J.quickTimes("2026-10-30T08:30:00Z", "Asia/Jakarta").map((q) => q.key)), ["besok", "senin"]);
  // on a Monday, Senin depan is a week ahead; late on Sunday in UTC is already Monday in Jayapura
  const monday = (now, tz) => J.quickTimes(now, tz).find((q) => q.key === "senin").local;
  assert.strictEqual(monday("2026-11-01T16:00:00Z", "Asia/Jayapura"), "2026-11-09T09:00");
  assert.strictEqual(monday("2026-11-01T16:00:00Z", "UTC"), "2026-11-02T09:00");
});

test("a reminder's time in words, the zone named when it is not the person's", () => {
  const r = { local: "2026-10-31T09:00", timezone: "Asia/Jayapura" };
  assert.strictEqual(J.reminderWhen(r, "Asia/Jayapura"), "31 Okt 2026 09.00");
  assert.strictEqual(J.reminderWhen(r, "Asia/Jakarta"), "31 Okt 2026 09.00 (Asia/Jayapura)");
  assert.deepStrictEqual(plain(J.splitLocal("2026-10-31T09:00")), { date: "2026-10-31", time: "09:00" });
  assert.strictEqual(J.reminderReason({ reason: "no_phone" }), "WhatsApp tidak terkirim: data anggotamu tidak punya nomor HP");
  assert.strictEqual(J.reminderReason({ reason: "" }), "");
});

test("the request bodies, and their refusals", () => {
  assert.deepStrictEqual(plain(J.reminderBody({ date: "2026-10-31", time: "09:00", note: "  telepon  ", whatsapp: true })),
    { at: "2026-10-31T09:00", note: "telepon", whatsapp: true });
  assert.ok(J.reminderBody({ date: "", time: "09:00" }).error);
  assert.ok(J.reminderBody({ date: "2026-10-31", time: "9" }).error);
  assert.ok(J.reminderBody({ date: "2026-10-31", time: "09:00", note: "a".repeat(501) }).error);
  assert.deepStrictEqual(plain(J.repeatBody({ frequency: "monthly", start_on: "2027-01-31", end_on: "", submit: true })),
    { frequency: "monthly", start_on: "2027-01-31", end_on: null, submit: true, notify: true });
  assert.ok(J.repeatBody({ frequency: "x", start_on: "2027-01-31" }).error);
  assert.ok(J.repeatBody({ frequency: "monthly", start_on: "" }).error);
  assert.ok(J.repeatBody({ frequency: "monthly", start_on: "2027-01-31", end_on: "31/12/2027" }).error);
});

test("refusals in the kernel's words", () => {
  assert.strictEqual(J.scheduledError({ status: 422, body: { errors: [{ message: "Waktunya sudah lewat." }] } }), "Waktunya sudah lewat.");
  assert.strictEqual(J.scheduledError({ status: 409, body: { error: { message: "Batas tercapai" } } }), "Batas tercapai");
  assert.strictEqual(J.scheduledError({ status: 0 }), "Server tidak terjangkau. Coba lagi.");
  assert.strictEqual(J.scheduledError({ status: 403, code: "permission_denied" }), "Kamu tidak punya akses untuk ini.");
});
