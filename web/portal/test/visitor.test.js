"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../visitor.js");
const V = global.RKVisitor;

test("phone follows the kernel", () => {
  assert.deepStrictEqual(V.phone("0812-3456-7890"), { value: "+6281234567890", ok: true });
  assert.strictEqual(V.phone("812").ok, false);
  assert.strictEqual(V.phone("+44 20 7946 0958").value, "+442079460958");
  assert.strictEqual(V.phone("62 812 3456 7890").value, "+6281234567890");
  assert.strictEqual(V.phone("(0812) 345.678").value, "+62812345678");
});
test("phone: one trunk 0 after 62 is dropped, a leading 00 is +", () => {
  const cases = {
    "+62 0812 3456 7890": "+6281234567890", "62 0812 3456 7890": "+6281234567890", "0062 812 3456 7890": "+6281234567890",
    "0062 0812 3456 7890": "+6281234567890", "0065 6123 4567": "+6561234567", "+62 00812 3456 7890": "+62081234567890",
  };
  for (const [inp, want] of Object.entries(cases)) assert.deepStrictEqual(V.phone(inp), { value: want, ok: true }, inp);
  for (const bad of ["00", "000812345678"]) assert.strictEqual(V.phone(bad).ok, false, bad);
});
test("phone limits: 8 to 15 digits, first not 0, digits only", () => {
  assert.strictEqual(V.phone("+1234567").ok, false);
  assert.strictEqual(V.phone("+12345678").ok, true);
  assert.strictEqual(V.phone("+1234567890123456").ok, false);
  assert.strictEqual(V.phone("+0123456789").ok, false);
  assert.strictEqual(V.phone("0812abc4567").ok, false);
  assert.strictEqual(V.phone("").ok, false);
});
test("name keeps 2 to 60 characters, no control characters", () => {
  assert.deepStrictEqual(V.name("  Ani "), { value: "Ani", ok: true });
  assert.strictEqual(V.name("A").ok, false);
  assert.strictEqual(V.name("x".repeat(61)).ok, false);
  assert.strictEqual(V.name("x".repeat(60)).ok, true);
  assert.strictEqual(V.name("An\u0007i").ok, false);
});
test("email trims, lower-cases and wants one @ and a dotted domain", () => {
  assert.deepStrictEqual(V.email(" Ani@Mail.COM "), { value: "ani@mail.com", ok: true });
  assert.strictEqual(V.email("ani@mail").ok, false);
  assert.strictEqual(V.email("@mail.com").ok, false);
  assert.strictEqual(V.email("a@b@c.com").ok, false);
  assert.strictEqual(V.email("a b@c.com").ok, false);
  assert.strictEqual(V.email("a@c.com.").ok, false);
});
test("storeKey and errorOf", () => {
  assert.strictEqual(V.storeKey("org1", "toko"), "rk.visitor.org1/toko");
  assert.deepStrictEqual(V.errorOf({ error: { code: "visitor_required", key: "phone", message: "Isi nomor telepon dulu ya." } }), { key: "phone", message: "Isi nomor telepon dulu ya." });
  assert.strictEqual(V.errorOf({ error: { code: "visitor_name", message: "m" } }).key, "name");
  assert.strictEqual(V.errorOf({ error: { code: "rate_limited" } }), null);
  assert.strictEqual(V.errorOf({ error: { code: "visitor_required", key: "x" } }), null);
});
test("personalTag is exported for the intake page's marks (contract 0129 §3)", () => {
  assert.strictEqual(typeof global.RKVisitor.personalTag, "function");
});
