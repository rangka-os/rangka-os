"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../booking.js");
require("../open.js");
const B = global.RKBooking;
const plain = (x) => JSON.parse(JSON.stringify(x));
const TZ = "Asia/Jakarta";

test("days and times read as the business says them", () => {
  assert.strictEqual(B.dayLabel("2026-10-31"), "Sab, 31 Okt");
  assert.strictEqual(B.dayLabel("2026-11-02"), "Sen, 2 Nov");
  assert.strictEqual(B.dayLabel("x"), "x");
  assert.strictEqual(B.timeLabel("2026-10-30T04:00:00Z", TZ), "11.00");
  assert.strictEqual(B.timeLabel("2026-10-30T23:30:00+07:00", TZ), "23.30");
  assert.strictEqual(B.dateIn("2026-10-30T18:00:00Z", TZ), "2026-10-31");
  assert.strictEqual(B.whenLabel("2026-10-30T04:00:00Z", "2026-10-30T04:30:00Z", TZ), "Jum, 30 Okt · 11.00–11.30");
  assert.strictEqual(B.timeLabel("nanti", TZ), "");
});
test("durations in words", () => {
  assert.strictEqual(B.duration(30), "30 menit");
  assert.strictEqual(B.duration(60), "1 jam");
  assert.strictEqual(B.duration(90), "1 jam 30 menit");
  assert.strictEqual(B.duration(0), "");
  assert.match(B.cancelHint(120), /2 jam sebelum/);
  assert.match(B.cancelHint(0), /sampai jam mulainya/);
});
test("slots group by part of the day in order", () => {
  const s = (t) => ({ start: "2026-10-30T" + t + ":00+07:00", free: true });
  const g = B.groupSlots([s("09:00"), s("10:30"), s("11:00"), s("15:30"), s("19:00")], TZ);
  assert.deepStrictEqual(g.map((x) => [x.label, x.slots.length]), [["Pagi", 2], ["Siang", 1], ["Sore", 1], ["Malam", 1]]);
  assert.deepStrictEqual(B.groupSlots(null, TZ), []);
});
test("the slots query and the book body carry only what the page declares", () => {
  assert.strictEqual(B.slotsQuery({ date: "2026-10-30", service: "LY-001", resource: "" }), "date=2026-10-30&service=LY-001");
  assert.strictEqual(B.slotsQuery({ date: "2026-10-30", resource: "KR 1" }), "date=2026-10-30&resource=KR%201");
  const data = { services: [{}], resources: [{}], fields: { note: true } };
  const c = { service: "LY-001", resource: "KR-001", start: "2026-10-30T11:00:00+07:00", price: 1 };
  assert.deepStrictEqual(plain(B.bookBody(data, c, { phone: "0812" }, " cepat ")),
    { start: c.start, visitor: { phone: "0812" }, service: "LY-001", resource: "KR-001", note: "cepat" });
  assert.deepStrictEqual(plain(B.bookBody({}, c, {}, "x")), { start: c.start, visitor: {} });
  assert.ok(!("resource" in B.bookBody(data, Object.assign({}, c, { resource: "" }), {}, "")));
});
test("a page that asks for consent gets it in the book body, true only when ticked (contract 0129 §3 beside 0130)", () => {
  const c = { start: "2026-10-30T11:00:00+07:00" };
  const data = { consent: "Saya setuju nomor HP saya dipakai untuk reservasi ini." };
  assert.deepStrictEqual(plain(B.bookBody(data, c, {}, "", true)), { start: c.start, visitor: {}, consent: true });
  assert.strictEqual(B.bookBody(data, c, {}, "", false).consent, false);
  assert.strictEqual(B.bookBody(data, c, {}, "").consent, false);
  assert.ok(!("consent" in B.bookBody({}, c, {}, "", true)));
});
test("ready says what is missing before the times can be listed", () => {
  const data = { services: [{}], resources: [{}], any: false };
  assert.match(B.ready(data, {}), /layanan/);
  assert.match(B.ready(data, { service: "a" }), /salah satu/);
  assert.strictEqual(B.ready(Object.assign({}, data, { any: true }), { service: "a", date: "2026-10-30" }), "");
  assert.match(B.ready({}, {}), /tanggal/);
});
test("a gone slot is relisted; only https links show on the receipt", () => {
  assert.ok(B.slotGone({ error: { code: "booking_taken" } }));
  assert.ok(B.slotGone({ error: { code: "booking_slot" } }));
  assert.ok(!B.slotGone({ error: { code: "booking_too_many" } }));
  assert.strictEqual(B.safeURL("https://pay.example/x?a=1"), "https://pay.example/x?a=1");
  assert.strictEqual(B.safeURL("javascript:alert(1)"), "");
  assert.strictEqual(B.safeURL("http://pay.example"), "");
  assert.strictEqual(B.receiptsKey("kopi", "reservasi"), "rk.bookings.kopi/reservasi");
});
test("open.js picks the booking page and its receipt", () => {
  assert.strictEqual(global.RKOpen.pick({ page: { type: "booking" } }), "RKBookingPage");
  assert.strictEqual(global.RKOpen.pick({ page: { type: "booking" }, receipt: {} }), "RKBookingReceipt");
});
