"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "kiriman.js"), "utf8"), { window: w, Intl }, { filename: "kiriman.js" });
const K = w.RangkaApp.kiriman;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("buildCron turns the friendly form into a cron", () => {
  assert.strictEqual(K.buildCron({ freq: "daily", hour: 7, minute: 0 }), "0 7 * * *");
  assert.strictEqual(K.buildCron({ freq: "weekly", hour: 7, minute: 0, dow: 1 }), "0 7 * * 1");
  assert.strictEqual(K.buildCron({ freq: "weekly", hour: 18, minute: 45, dow: 0 }), "45 18 * * 0");
  assert.strictEqual(K.buildCron({ freq: "monthly", hour: 8, minute: 30, dom: 1 }), "30 8 1 * *");
  assert.strictEqual(K.buildCron({ freq: "custom", cron: "  0  6 * * 1-5 " }), "0 6 * * 1-5");
  // out of range values fall back to the defaults instead of sending nonsense
  assert.strictEqual(K.buildCron({ freq: "weekly", hour: 99, minute: -1, dow: 9 }), "0 7 * * 1");
  assert.strictEqual(K.buildCron({}), "0 7 * * *");
});

test("parseCron reads the friendly shapes back, anything else is custom", () => {
  const pick = (f) => [f.freq, f.hour, f.minute, f.dow, f.dom];
  assert.deepStrictEqual(pick(K.parseCron("0 7 * * 1")), ["weekly", 7, 0, 1, 1]);
  assert.deepStrictEqual(pick(K.parseCron("0 7 * * 7")), ["weekly", 7, 0, 0, 1], "7 is Sunday too");
  assert.deepStrictEqual(pick(K.parseCron("15 6 * * *")), ["daily", 6, 15, 1, 1]);
  assert.deepStrictEqual(pick(K.parseCron("30 8 1 * *")), ["monthly", 8, 30, 1, 1]);
  assert.deepStrictEqual(pick(K.parseCron("30 8 28 * *")), ["monthly", 8, 30, 1, 28]);
  assert.deepStrictEqual(pick(K.parseCron("@daily")), ["daily", 0, 0, 1, 1]);
  assert.deepStrictEqual(pick(K.parseCron("@weekly")), ["weekly", 0, 0, 0, 1]);
  assert.deepStrictEqual(pick(K.parseCron("@monthly")), ["monthly", 0, 0, 1, 1]);
  for (const s of ["0 6 * * 1-5", "0 7 1 * 1", "0 7 * 1 *", "0 */2 * * *", "x", "", "0 7 * *"]) {
    const f = K.parseCron(s);
    assert.strictEqual(f.freq, "custom", s);
    assert.strictEqual(f.cron, s.trim(), s);
  }
  // round trip
  for (const s of ["0 7 * * 1", "5 23 * * *", "0 0 31 * *"]) assert.strictEqual(K.buildCron(K.parseCron(s)), s);
});

test("cronWords says the schedule in Indonesian", () => {
  assert.strictEqual(K.cronWords("0 7 * * 1"), "Setiap Senin pukul 07.00");
  assert.strictEqual(K.cronWords("0 7 * * 0"), "Setiap Minggu pukul 07.00");
  assert.strictEqual(K.cronWords("0 7 * * 5"), "Setiap Jumat pukul 07.00");
  assert.strictEqual(K.cronWords("0 7 * * *"), "Setiap hari pukul 07.00");
  assert.strictEqual(K.cronWords("30 8 1 * *"), "Setiap tanggal 1 pukul 08.30");
  assert.strictEqual(K.cronWords("@daily"), "Setiap hari pukul 00.00");
  assert.strictEqual(K.cronWords("0 6 * * 1-5"), "Jadwal cron: 0 6 * * 1-5");
});

test("cronProblem: five fields or a macro, one minute", () => {
  assert.strictEqual(K.cronProblem("0 7 * * 1"), "");
  assert.strictEqual(K.cronProblem("@weekly"), "");
  assert.strictEqual(K.cronProblem("0 6 * * 1-5"), "");
  assert.strictEqual(K.cronProblem("0 */2 * * *"), "");
  assert.match(K.cronProblem(""), /Isi jadwalnya/);
  assert.match(K.cronProblem("0 7 * *"), /lima bagian/);
  for (const m of ["*", "*/5", "0,30", "0-10", "60"]) assert.match(K.cronProblem(m + " 7 * * *"), /Menit harus satu angka/, m);
  assert.match(K.cronProblem("0 7 * * mon"), /tidak bisa dibaca/);
});

test("validateSchedule names every problem with its field", () => {
  const ok = { name: "Penjualan", cron: "0 7 * * 1", channel: "whatsapp", format: "text", recipients: ["a@x.id"] };
  assert.deepStrictEqual(plain(K.validateSchedule(ok)), []);
  const fields = (s) => plain(K.validateSchedule(s).map((x) => x.field));
  assert.deepStrictEqual(fields({ ...ok, name: " " }), ["name"]);
  assert.deepStrictEqual(fields({ ...ok, name: "x".repeat(81) }), ["name"]);
  assert.deepStrictEqual(fields({ ...ok, cron: "*/5 * * * *" }), ["cron"]);
  assert.deepStrictEqual(fields({ ...ok, format: "pdf" }), ["format"], "WhatsApp takes text only");
  assert.match(K.validateSchedule({ ...ok, format: "xlsx" })[0].message, /WhatsApp hanya/);
  assert.deepStrictEqual(fields({ ...ok, channel: "email", format: "pdf" }), []);
  // SMS is a delivery channel too (contract 0121 x 0136), text only like WhatsApp
  assert.deepStrictEqual(fields({ ...ok, channel: "sms" }), []);
  assert.deepStrictEqual(fields({ ...ok, channel: "sms", format: "pdf" }), ["format"]);
  assert.match(K.validateSchedule({ ...ok, channel: "sms", format: "xlsx" })[0].message, /SMS hanya/);
  assert.deepStrictEqual(fields({ ...ok, channel: "telegram" }), ["channel"]);
  assert.deepStrictEqual(fields({ ...ok, channel: "email", format: "doc" }), ["format"]);
  assert.deepStrictEqual(fields({ ...ok, recipients: [] }), ["recipients"]);
  assert.deepStrictEqual(fields({ ...ok, recipients: Array.from({ length: 21 }, (_, i) => i + "@x.id") }), ["recipients"]);
});

test("labels for channels, formats, skip reasons and send states", () => {
  assert.strictEqual(K.channelLabel("email"), "Email");
  assert.strictEqual(K.channelLabel("whatsapp"), "WhatsApp");
  assert.strictEqual(K.formatLabel("pdf"), "PDF");
  assert.strictEqual(K.formatLabel("xlsx"), "Excel");
  assert.strictEqual(K.formatLabel("text"), "Ringkasan teks");
  assert.deepStrictEqual(plain(K.formatsFor("whatsapp")), ["text"]);
  assert.deepStrictEqual(plain(K.formatsFor("email")), ["pdf", "xlsx", "text"]);
  assert.strictEqual(K.reasonLabel("not_member"), "Bukan anggota lagi");
  assert.strictEqual(K.reasonLabel("cannot_open"), "Tidak bisa membuka sumbernya");
  assert.strictEqual(K.reasonLabel("cannot_export"), "Tidak boleh mengunduh");
  assert.strictEqual(K.reasonLabel("no_phone"), "Tidak ada nomor WhatsApp");
  assert.strictEqual(K.reasonLabel("source_gone"), "Sumbernya sudah tidak ada");
  assert.strictEqual(K.reasonLabel("log"), "Dicatat saja (pengiriman belum disetel)");
  assert.ok(K.reasonLabel("view_unusable"));
  assert.ok(K.reasonLabel("pdf_unavailable"));
  assert.strictEqual(K.reasonLabel(""), "");
  assert.strictEqual(K.reasonLabel("new_reason"), "new_reason");
  assert.strictEqual(K.stateLabel("sent"), "Terkirim");
  assert.strictEqual(K.stateLabel("skipped"), "Dilewati");
  assert.strictEqual(K.stateLabel("failed"), "Gagal");
});

test("warningText words the save warnings, with the name when known", () => {
  assert.strictEqual(K.warningText({ code: "recipient_cannot_open", email: "a@x.id" }, "Ayu"), "Ayu belum bisa membuka sumbernya sekarang.");
  assert.strictEqual(K.warningText({ code: "recipient_cannot_export", email: "a@x.id" }), "a@x.id belum boleh mengunduh, jadi berkasnya tidak akan dikirim.");
  assert.strictEqual(K.warningText({ code: "recipient_no_phone", email: "a@x.id" }, "Ayu"), "Ayu belum punya nomor WhatsApp di data anggotanya.");
  assert.strictEqual(K.warningText({ code: "recipient_no_phone", email: "a@x.id" }, "Ayu", "sms"), "Ayu belum punya nomor ponsel di data anggotanya.");
  assert.strictEqual(K.warningText({ code: "other", email: "a@x.id", message: "Pesan server." }), "Pesan server.");
});

test("resultText counts the last run", () => {
  assert.strictEqual(K.resultText({ slot: "x", sent: 3, skipped: 1, failed: 0 }), "3 terkirim, 1 dilewati");
  assert.strictEqual(K.resultText({ sent: 1, skipped: 0, failed: 2 }), "1 terkirim, 2 gagal");
  assert.strictEqual(K.resultText({ sent: 0, skipped: 0, failed: 0 }), "Tidak ada yang dikirim");
  assert.strictEqual(K.resultText({}), "");
  assert.strictEqual(K.resultText(null), "");
});

test("dateTime formats in the schedule's time zone, else the device's", () => {
  assert.strictEqual(K.dateTime("2026-12-14T00:00:00Z", "Asia/Jakarta"), "Sen, 14 Des 2026 07.00");
  assert.strictEqual(K.dateTime("2026-12-31T17:30:00Z", "Asia/Jakarta"), "Jum, 1 Jan 2027 00.30");
  assert.strictEqual(K.dateTime("2026-12-14T00:00:00Z", "Asia/Makassar"), "Sen, 14 Des 2026 08.00");
  const local = new Date(2026, 11, 14, 7, 5);
  assert.strictEqual(K.dateTime(local.toISOString()), "Sen, 14 Des 2026 07.05");
  assert.strictEqual(K.dateTime(local.toISOString(), "Nowhere/Zone"), "Sen, 14 Des 2026 07.05", "an unknown zone uses the device clock");
  assert.strictEqual(K.dateTime(null), "");
  assert.strictEqual(K.dateTime("not a date"), "");
});

test("scheduleBody builds POST /schedules; WhatsApp forces text", () => {
  const src = { kind: "dashboard", name: "ringkasan", period: 30 };
  const f = { name: " Penjualan ", freq: "weekly", hour: 7, minute: 0, dow: 1, channel: "whatsapp", format: "pdf", recipients: ["ceo@x.id"] };
  assert.deepStrictEqual(plain(K.scheduleBody(f, src)), { name: "Penjualan", source: src, cron: "0 7 * * 1", channel: "whatsapp", format: "text", recipients: ["ceo@x.id"], enabled: true });
  const e = K.scheduleBody({ ...f, channel: "email", format: "xlsx", enabled: false, freq: "custom", cron: "0 6 * * 1-5" }, src);
  assert.strictEqual(e.format, "xlsx");
  assert.strictEqual(e.cron, "0 6 * * 1-5");
  assert.strictEqual(e.enabled, false);
  assert.strictEqual(K.scheduleBody({ ...f, channel: "sms" }, src).format, "text", "SMS forces text too");
  assert.strictEqual(K.scheduleBody({ ...f, channel: "telegram" }, src).channel, "email");
});

test("formFromSchedule: defaults for the caller, or the schedule's own values", () => {
  const d = K.formFromSchedule(null, "Ringkasan penjualan", "CEO@X.id");
  assert.deepStrictEqual([d.name, d.freq, d.hour, d.minute, d.dow, d.channel, d.format], ["Ringkasan penjualan", "weekly", 7, 0, 1, "email", "pdf"]);
  assert.deepStrictEqual(plain(d.recipients), ["ceo@x.id"]);
  assert.strictEqual(K.formFromSchedule(null, "x".repeat(100)).name.length, 80);
  const s = K.formFromSchedule({ name: "A", cron: "30 8 1 * *", channel: "whatsapp", format: "text", enabled: false,
    recipients: [{ email: "a@x.id", name: "A", member: true }] });
  assert.deepStrictEqual([s.name, s.freq, s.hour, s.minute, s.dom, s.channel, s.format, s.enabled], ["A", "monthly", 8, 30, 1, "whatsapp", "text", false]);
  assert.deepStrictEqual(plain(s.recipients), ["a@x.id"]);
});

test("sourceHash and sourceParams", () => {
  assert.strictEqual(K.sourceHash({ kind: "dashboard", name: "ringkasan" }), "#/d/ringkasan");
  assert.strictEqual(K.sourceHash({ kind: "report", name: "umur_piutang", params: { per_tanggal: "2026-12-31", kosong: "" } }), "#/laporan/umur_piutang?p.per_tanggal=2026-12-31");
  assert.strictEqual(K.sourceHash({ kind: "report", name: "bulanan" }), "#/laporan/bulanan");
  assert.strictEqual(K.sourceHash({ kind: "view", model: "sales_invoice", view: "v1" }), "#/r/sales_invoice");
  assert.strictEqual(K.sourceHash(null), "");
  assert.deepStrictEqual(plain(K.sourceParams({ a: "x", b: "", c: null, d: 5, e: true })), { a: "x", d: "5", e: "true" });
});

test("toggleRecipient adds and removes, lower case, at most 20", () => {
  let r = K.toggleRecipient([], "Ayu@X.id");
  assert.deepStrictEqual(plain(r), ["ayu@x.id"]);
  r = K.toggleRecipient(r, "ayu@x.id");
  assert.deepStrictEqual(plain(r), []);
  const full = Array.from({ length: 20 }, (_, i) => i + "@x.id");
  assert.strictEqual(K.toggleRecipient(full, "new@x.id").length, 20);
  assert.strictEqual(K.toggleRecipient(full, "3@x.id").length, 19);
  assert.deepStrictEqual(plain(K.toggleRecipient(["a@x.id"], "")), ["a@x.id"]);
});

test("scheduleError uses the kernel's words", () => {
  assert.strictEqual(K.scheduleError({ status: 0 }), "Server tidak terjangkau. Coba lagi.");
  assert.strictEqual(K.scheduleError({ status: 422, body: { errors: [{ code: "cron_too_often", field: "cron", message: "Paling sering sekali sejam." }] } }), "Paling sering sekali sejam.");
  assert.strictEqual(K.scheduleError({ status: 409, body: { error: { code: "schedule_limit", message: "Batas 20 kiriman tercapai." } } }), "Batas 20 kiriman tercapai.");
  assert.strictEqual(K.scheduleError({ status: 403, code: "permission_denied", message: "x" }), "Kamu tidak punya akses untuk ini.");
  assert.strictEqual(K.scheduleError({ status: 404 }), "Kiriman ini sudah tidak ada.");
  assert.strictEqual(K.scheduleError({ status: 500, message: "boom" }), "boom");
  assert.strictEqual(K.scheduleError(null), "");
});

test("a dashboard schedule's range relative to each send replaces its period (contract 0121 x 0122)", () => {
  const src = { kind: "dashboard", name: "sales_overview", period: 30, outlet: "OUT-01" };
  assert.deepStrictEqual(plain(K.withRange(src, "last_month")), { kind: "dashboard", name: "sales_overview", outlet: "OUT-01", range: "last_month" });
  assert.strictEqual(K.withRange(src, ""), src, "no range keeps the period");
  const rep = { kind: "report", name: "umur_piutang" };
  assert.strictEqual(K.withRange(rep, "last_week"), rep, "only a dashboard takes a range");
  assert.deepStrictEqual(plain(K.rangeOptions(30).map((o) => o.value)), ["", "yesterday", "this_week", "last_week", "this_month", "last_month"]);
  assert.strictEqual(K.rangeOptions(30)[0].label, "30 hari terakhir");
});
