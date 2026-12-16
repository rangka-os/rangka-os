"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
global.React = { createElement() {}, useState() {}, useEffect() {}, useRef() {}, useContext() {}, useLayoutEffect() {} };
require("../mulai.js");
require("../kurs.js");
require("../shell.js");
const A = global.RangkaApp;
const K = A.kursPure;
const plain = (x) => JSON.parse(JSON.stringify(x));

// Contract 0159 §6: the Kurs mata uang page's helpers.
test("kursSource and kursRateText", () => {
  assert.strictEqual(K.kursSource("manual"), "Diisi manual");
  assert.strictEqual(K.kursSource("flow:kurs_harian"), "Dari alur kurs_harian");
  assert.strictEqual(K.kursRateText("15873.5"), "15.873,5");
  assert.strictEqual(K.kursRateText("1.08"), "1,08");
  assert.strictEqual(K.kursRateText("1234567"), "1.234.567");
});

test("kursCheck reads the owner's form", () => {
  assert.deepStrictEqual(plain(K.kursCheck({ currency: " usd ", rate: "15873,5", date: "" }, "IDR")), { body: { currency: "USD", rate: "15873.5" } });
  assert.deepStrictEqual(plain(K.kursCheck({ currency: "EUR", rate: "1.08", date: "2026-12-16" }, "USD")), { body: { currency: "EUR", rate: "1.08", date: "2026-12-16" } });
  assert.deepStrictEqual(plain(K.kursCheck({ currency: "SGD", rate: "12.101,25" }, "IDR")), { body: { currency: "SGD", rate: "12101.25" } });
  assert.ok(K.kursCheck({ currency: "US", rate: "1" }, "IDR").error.includes("tiga huruf"));
  assert.ok(K.kursCheck({ currency: "IDR", rate: "1" }, "IDR").error.includes("mata uang dasar"));
  for (const r of ["0", "-1", "abc", "1.12345678901"]) assert.ok(K.kursCheck({ currency: "USD", rate: r }, "IDR").error, r);
});

test("kursError words", () => {
  assert.strictEqual(K.kursError({ status: 403 }), "Hanya pemilik usaha yang bisa mengubah kurs.");
  assert.strictEqual(K.kursError({ status: 422, message: "Kurs harus angka lebih dari 0" }), "Kurs harus angka lebih dari 0");
  assert.strictEqual(K.kursError({ status: 0 }), "Tidak bisa terhubung ke server. Coba lagi.");
});

test("the owner gets Kurs mata uang once the business can use rates", () => {
  const has = (meta) => plain(A.sideNav(Object.assign({ apps: [], models: {} }, meta), {})).pinned.some((i) => i.id === "pengaturan/kurs");
  const owner = { user: { roles: ["owner"] } };
  assert.strictEqual(has(owner), false); // an IDR business without money fields: no rates to keep
  assert.strictEqual(has(Object.assign({ currency: { code: "USD", minor_units: 2, rupiah: false } }, owner)), true);
  assert.strictEqual(has(Object.assign({ models: { bill: { fields: [{ name: "total", type: "money" }] } } }, owner)), true);
  assert.strictEqual(has({ user: { roles: ["sales_manager"] }, currency: { code: "USD", rupiah: false } }), false);
  assert.deepStrictEqual(plain(A.parseRoute("#/pengaturan/kurs")), { kind: "fxRates" });
  assert.strictEqual(A.navId({ kind: "fxRates" }), "pengaturan/kurs");
});
