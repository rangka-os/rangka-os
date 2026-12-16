"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../web.js");
const W = global.RKWeb;
const plain = (x) => JSON.parse(JSON.stringify(x));

const ITEMS = [
  { name: "v_name", type: "data", visitor: true, required: true, value: "  Rina " },
  { name: "v_phone", type: "phone", visitor: true, required: false, value: "" },
  { name: "subjek", type: "select", required: true, value: "harga" },
  { name: "anggaran", type: "currency", required: false, value: "1.500.000" },
  { name: "skor", type: "percent", required: false, value: "12,5" },
  { name: "jadwal", type: "datetime", required: false, value: "2026-12-16T10:30" },
  { name: "setuju", type: "check", required: false, value: false },
  { name: "langganan", type: "check", required: false, value: true },
  { name: "pesan", type: "text", required: true, value: "Halo\n" },
];

test("body maps visitor keys, numbers, datetimes and checks as the intake page wants them", () => {
  const b = plain(W.body(ITEMS, "123.abc", "", true));
  assert.deepStrictEqual(b.visitor, { name: "Rina" });
  assert.strictEqual(b.fields.subjek, "harga");
  assert.strictEqual(b.fields.anggaran, 1500000);
  assert.strictEqual(b.fields.skor, 12.5);
  assert.match(b.fields.jadwal, /^2026-12-1\dT\d\d:30:00\.000Z$/);
  assert.strictEqual(b.fields.setuju, undefined);
  assert.strictEqual(b.fields.langganan, true);
  assert.strictEqual(b.fields.pesan, "Halo");
  assert.strictEqual(b.form, "123.abc");
  assert.strictEqual(b.website, "");
  assert.strictEqual(b.consent, true);
  assert.strictEqual("consent" in plain(W.body(ITEMS, "t", "")), false);
  assert.strictEqual(W.body([{ name: "anggaran", type: "int", value: "dua" }]).fields.anggaran, "dua"); // the kernel refuses it with its own words
});

test("number reads Indonesian and plain decimals", () => {
  assert.strictEqual(W.number("25.000"), 25000);
  assert.strictEqual(W.number("12,5"), 12.5);
  assert.strictEqual(W.number("12.5"), 12.5);
  assert.strictEqual(W.number("x"), null);
});

test("firstMissing finds the first empty required item, a required box unticked included", () => {
  assert.strictEqual(W.firstMissing(ITEMS), null);
  assert.strictEqual(W.firstMissing([{ name: "pesan", required: true, value: "  " }]).name, "pesan");
  assert.strictEqual(W.firstMissing([{ name: "consent", required: true, value: false }]).name, "consent");
  assert.strictEqual(W.firstMissing([{ name: "ok", type: "check", required: true, value: true }]), null);
});

test("errorTarget puts a refusal on its field or in the general message", () => {
  assert.deepStrictEqual(W.errorTarget(400, { error: { code: "portal_required", key: "pesan", message: "Isi pesan dulu ya." } }), { name: "pesan", message: "Isi pesan dulu ya." });
  assert.deepStrictEqual(W.errorTarget(400, { error: { code: "visitor_phone", key: "phone", message: "x" } }), { name: "v_phone", message: "x" });
  assert.strictEqual(W.errorTarget(400, { error: { code: "portal_consent" } }).name, "consent");
  assert.strictEqual(W.errorTarget(429, { error: { code: "rate_limited", message: "Sistem sedang ramai." } }).name, "");
  assert.strictEqual(W.errorTarget(500, {}).name, "");
});
