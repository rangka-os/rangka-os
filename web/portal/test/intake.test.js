"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../intake.js");
const I = global.RKIntake;
const plain = (x) => JSON.parse(JSON.stringify(x));

const FIELDS = [
  { name: "subjek", label: "Subjek", type: "select", required: true, options: [{ value: "harga", label: "Harga" }, { value: "lain", label: "Lain" }] },
  { name: "pesan", label: "Pesan", type: "text", required: true },
  { name: "jumlah", label: "Jumlah", type: "int", required: false },
  { name: "setuju", label: "Setuju", type: "check", required: false },
];

test("prefill takes only listed names and valid select values", () => {
  assert.deepStrictEqual(plain(I.prefill(FIELDS, ["subjek"], "?subjek=harga&pesan=x")), { subjek: "harga" });
  assert.deepStrictEqual(plain(I.prefill(FIELDS, ["subjek"], "?subjek=zzz")), {});
  assert.deepStrictEqual(plain(I.prefill(FIELDS, ["nope", "pesan"], "?nope=1&pesan=Halo+dunia%21")), { pesan: "Halo dunia!" });
  assert.deepStrictEqual(plain(I.prefill(FIELDS, ["setuju"], "?setuju=ya")), { setuju: true });
  assert.deepStrictEqual(plain(I.prefill(FIELDS, ["pesan"], "?pesan=%E0%A4%A")), {});
});
test("body drops empties, types numbers and checks, and carries the visitor", () => {
  const v = { name: "Budi" };
  assert.deepStrictEqual(plain(I.body(FIELDS, { subjek: "harga", pesan: " Halo ", jumlah: "3", setuju: true }, v)),
    { visitor: v, fields: { subjek: "harga", pesan: "Halo", jumlah: 3, setuju: true } });
  assert.deepStrictEqual(plain(I.body(FIELDS, { subjek: "", pesan: "  ", jumlah: "abc", setuju: false }, v)), { visitor: v, fields: { jumlah: "abc" } });
});
test("errorTarget sends a field refusal to its field and the rest to the general message", () => {
  const e = (code, key) => ({ error: { code, key, message: "m" } });
  assert.deepStrictEqual(plain(I.errorTarget(e("portal_required", "pesan"), FIELDS)), { where: "field", key: "pesan", message: "m" });
  assert.strictEqual(I.errorTarget(e("portal_field_value", "subjek"), FIELDS).where, "field");
  assert.strictEqual(I.errorTarget(e("portal_field_value", "tidak-ada"), FIELDS).where, "general");
  assert.strictEqual(I.errorTarget(e("intake_refused"), FIELDS).where, "general");
});
test("missing names the first empty required field in the kernel's words", () => {
  assert.deepStrictEqual(plain(I.missing(FIELDS, { subjek: "harga", pesan: " " })), { key: "pesan", message: "Isi pesan dulu ya." });
  assert.strictEqual(I.missing(FIELDS, { subjek: "harga", pesan: "x" }), null);
});

test("number reads Indonesian format", () => {
  assert.strictEqual(I.number("1.000"), 1000);
  assert.strictEqual(I.number("1.000,5"), 1000.5);
  assert.strictEqual(I.number("12,5"), 12.5);
  assert.strictEqual(I.number("12.5"), 12.5);
  assert.strictEqual(I.number("3"), 3);
  assert.strictEqual(I.number("1.000.000"), 1000000);
  assert.strictEqual(I.number("-2"), -2);
  assert.strictEqual(I.number("abc"), null);
  assert.strictEqual(I.number("1,2,3"), null);
  assert.strictEqual(I.number("1.00"), 1);
  assert.strictEqual(I.number(""), null);
  const F = [{ name: "jumlah", type: "int" }];
  assert.deepStrictEqual(plain(I.body(F, { jumlah: "1.000" }, {})).fields, { jumlah: 1000 });
  assert.deepStrictEqual(plain(I.body(F, { jumlah: "x1" }, {})).fields, { jumlah: "x1" });
});
test("body sends a duration as a number and npwp and colour as text", () => {
  const f = [{ name: "lama", type: "duration" }, { name: "npwp", type: "npwp" }, { name: "warna", type: "color" }];
  assert.deepStrictEqual(plain(I.body(f, { lama: "90", npwp: " 01.234.567.8-901.000 ", warna: "#aabbcc" }, {})),
    { visitor: {}, fields: { lama: 90, npwp: "01.234.567.8-901.000", warna: "#aabbcc" } });
});
