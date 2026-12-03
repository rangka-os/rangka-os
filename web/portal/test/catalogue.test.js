"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../menu.js");
require("../catalogue.js");
const C = global.RKCatalogue;
const plain = (x) => JSON.parse(JSON.stringify(x));

const data = {
  currency: "IDR", limits: { qty: 5, lines: 5 }, fields: { note: true, line_note: true },
  menu: [{ name: "m1", title: "Kopi", price: 20000 }],
  options: {},
  fulfilment: { values: [{ value: "ambil", label: "Ambil sendiri" }, { value: "antar", label: "Diantar" }], address: { when: "antar", label: "Alamat" } },
};
const basket = [{ item: "m1", qty: 2, options: [], note: " tanpa gula ", later: false }, { item: "gone", qty: 1, options: [] }];
const visitor = { name: "Budi", phone: "0812" };

test("orderBody sends no fulfilment when the page has none, and no address unless the choice needs one", () => {
  const none = Object.assign({}, data, { fulfilment: undefined });
  assert.deepStrictEqual(plain(C.orderBody(none, basket, visitor, { fulfilment: "antar", address: "Jl. A" })),
    { lines: [{ item: "m1", qty: 2, note: "tanpa gula" }], visitor });
  const pick = plain(C.orderBody(data, basket, visitor, { fulfilment: "ambil", address: "Jl. A", note: "cepat" }));
  assert.strictEqual(pick.fulfilment, "ambil");
  assert.ok(!("address" in pick));
  assert.strictEqual(pick.note, "cepat");
  const send = plain(C.orderBody(data, basket, visitor, { fulfilment: "antar", address: " Jl. A 1 " }));
  assert.strictEqual(send.address, "Jl. A 1");
  assert.ok(!("note" in send));
});
test("orderBody leaves a choice out until one is made and drops notes the page does not take", () => {
  const b = plain(C.orderBody(Object.assign({}, data, { fields: {} }), basket, visitor, {}));
  assert.ok(!("fulfilment" in b) && !("note" in b) && !("note" in b.lines[0]));
});
test("receipts keep the newest 10", () => {
  let list = [];
  for (let i = 0; i < 12; i++) list = C.remember(list, "/p/a/b/t" + i);
  assert.strictEqual(list.length, 10);
  assert.strictEqual(list[0], "/p/a/b/t11");
  assert.strictEqual(list[9], "/p/a/b/t2");
  assert.deepStrictEqual(C.remember(["/p/a/b/x", "/p/a/b/y"], "/p/a/b/y"), ["/p/a/b/y", "/p/a/b/x"]);
  assert.strictEqual(C.receiptsKey("kopi-senja", "katalog"), "rk.receipts.kopi-senja/katalog");
});
test("receiptPath opens only a /p/ path, even from an absolute url", () => {
  const t = "a".repeat(43);
  assert.strictEqual(C.receiptPath("https://x.id/p/kopi-senja/katalog/" + t), "/p/kopi-senja/katalog/" + t);
  assert.strictEqual(C.receiptPath("/p/o/k/" + t + "?x=1"), "/p/o/k/" + t);
  assert.strictEqual(C.receiptPath("https://evil.example/login"), "");
  assert.strictEqual(C.receiptPath("/p/o/k/<script>"), "");
  assert.strictEqual(C.receiptPath(undefined), "");
});
test("errorTarget maps fulfilment and address refusals to their fields", () => {
  const e = (code, key, message) => ({ error: { code, key, message } });
  assert.deepStrictEqual(plain(C.errorTarget(e("fulfilment_value", undefined, "Pilih"))), { where: "fulfilment", message: "Pilih" });
  assert.strictEqual(C.errorTarget(e("fulfilment_address", undefined, "Isi")).where, "address");
  assert.strictEqual(C.errorTarget(e("portal_text", "address", "Panjang")).where, "address");
  assert.strictEqual(C.errorTarget(e("order_too_many_open", undefined, "Tunggu")).where, "general");
  assert.strictEqual(C.errorTarget({}).where, "general");
  assert.ok(C.menuChanged(e("order_item_sold_out")));
  assert.ok(!C.menuChanged(e("order_empty")));
});
test("estimateRows hides a zero fee between the first line and the total", () => {
  const rows = C.estimateRows([{ label: "Subtotal", value: 40000 }, { label: "Ongkir", value: 0 }, { label: "Total", value: 40000 }]);
  assert.deepStrictEqual(rows.map((r) => r.label), ["Subtotal", "Total"]);
  assert.ok(rows[1].total);
  assert.deepStrictEqual(C.estimateRows("loading"), []);
});
test("fieldValue words booleans and money", () => {
  assert.strictEqual(C.fieldValue("check", true), "Ya");
  assert.strictEqual(C.fieldValue("data", ""), "");
  assert.match(C.fieldValue("currency", 50000, "IDR"), /50\.000/);
  assert.strictEqual(C.fieldValue("data", "Diantar"), "Diantar");
});
