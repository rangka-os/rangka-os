const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// Contract 0159: amounts in currency fields are whole minor units of the organisation's base currency. IDR (the
// default) formats and parses exactly as before; USD writes cents as dollars; JPY has no decimals.
const plain = (x) => JSON.parse(JSON.stringify(x)); // objects from the vm realm compare by value
const SRC = fs.readFileSync(path.join(__dirname, "..", "api.js"), "utf8");
function load(win) {
  const w = Object.assign({}, win);
  vm.runInNewContext(SRC, { window: w, FormData, Blob, encodeURIComponent, Promise, Object, JSON, Error, Array, RegExp, Math, String, Number, isFinite, isNaN, parseInt, parseFloat }, { filename: "api.js" });
  return w.RangkaAppAPI;
}

test("IDR stays rupiah", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.base()), { code: "IDR", minor: 0 });
  assert.strictEqual(A.rupiah(1250000), "Rp 1.250.000");
  assert.strictEqual(A.parseRupiah("Rp 1.250.000"), 1250000);
  assert.strictEqual(A.parseRupiah("12,5"), 13);
  assert.strictEqual(A.money("1234.5", "USD"), "USD 1.234,50");
  assert.strictEqual(A.money(1250000, "IDR"), "Rp 1.250.000");
});

test("a USD base writes and reads cents", () => {
  let told = null;
  const A = load({ Rangka: { setCurrency: (c) => { told = c; } } });
  assert.deepStrictEqual(plain(A.setBase({ code: "USD", minor_units: 2 })), { code: "USD", minor: 2 });
  assert.deepStrictEqual(plain(told), { code: "USD", minor_units: 2 }); // the design system's amounts follow
  assert.strictEqual(A.rupiah(125050), "USD 1.250,50");
  assert.strictEqual(A.rupiah(-5), "-USD 0,05");
  assert.strictEqual(A.rupiah(0), "USD 0,00");
  for (const [text, want] of [["12,50", 1250], ["12.50", 1250], ["USD 1.250,50", 125050], ["1,250.5", 125050], ["1.250", 125000], ["0,005", 1], ["-3", -300], ["", 0], [12.345, 1235]]) {
    assert.strictEqual(A.parseRupiah(text), want, String(text));
  }
  // a money field keeps its own currency's decimals; an IDR money field in a USD business is plain rupiah
  assert.strictEqual(A.money("1250.5", "USD"), "USD 1.250,50");
  assert.strictEqual(A.money("1250.5", "JPY"), "JPY 1.251");
  assert.strictEqual(A.money("1.2345", "KWD"), "KWD 1,235");
  assert.strictEqual(A.money(1250000, "IDR"), "Rp 1.250.000");
});

test("a JPY base has no decimals; an unknown base falls back to IDR", () => {
  const A = load();
  A.setBase({ code: "JPY", minor_units: 0 });
  assert.strictEqual(A.rupiah(125050), "JPY 125.050");
  assert.strictEqual(A.parseRupiah("1.500"), 1500);
  A.setBase({ code: "usd" });
  assert.deepStrictEqual(plain(A.base()), { code: "IDR", minor: 0 });
  A.setBase(null);
  assert.strictEqual(A.rupiah(5), "Rp 5");
});

test("api.meta sets the base from /api/v1/meta", async () => {
  const A = load({ fetch: () => Promise.resolve({ ok: true, status: 200, headers: { get: () => "application/json" },
    text: () => Promise.resolve(JSON.stringify({ currency: { code: "USD", minor_units: 2, rupiah: false } })) }) });
  const api = A({ fetch: (u, i) => Promise.resolve({ ok: true, status: 200, headers: { get: () => "application/json" },
    text: () => Promise.resolve(JSON.stringify({ currency: { code: "USD", minor_units: 2, rupiah: false } })) }) });
  await api.meta();
  assert.strictEqual(A.base().code, "USD");
  assert.strictEqual(A.rupiah(100), "USD 1,00");
});
