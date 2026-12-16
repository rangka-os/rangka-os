"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../process.js");
const A = global.RangkaApp;

// Contract 0156 §5: an extension's row says which unit added it and its place among the extensions of its event.
test("an extension says where it comes from and its place", () => {
  assert.strictEqual(A.processExtText({ unit: "pajak", unit_title: { id: "Pajak" }, order: 2, of: 3 }), "Tambahan dari Pajak · ke-2 dari 3");
  assert.strictEqual(A.processExtText({ unit: "pajak", unit_title: { id: "Pajak" }, order: 1, of: 1 }), "Tambahan dari Pajak");
  assert.strictEqual(A.processExtText({ unit: "x_unit", unit_title: null, order: 1, of: 2 }), "Tambahan dari x_unit · ke-1 dari 2");
  assert.strictEqual(A.processExtText(null), "");
});
