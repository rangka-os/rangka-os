"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../menu.js");
const M = global.RKMenu;

const data = {
  currency: "IDR", limits: { qty: 5, lines: 2 },
  menu: [{ name: "m1", title: "Kopi", price: 20000 }, { name: "m2", title: "Teh", price: 10000 }],
  options: { g1: { title: "Gula", options: [{ name: "o1", title: "Less", price: 0 }, { name: "o2", title: "Susu", price: 3000 }] } },
};

test("basketLines drops items that left the menu; goneLines lists them", () => {
  const a = { item: "m1", qty: 1, options: [] }, b = { item: "gone", qty: 1, options: [] }, c = { item: "m2", qty: 1, options: ["o9"] }, z = { item: "m2", qty: 0, options: [] };
  const basket = [a, b, c, z];
  assert.deepStrictEqual(M.basketLines(data, basket), [a]);
  assert.deepStrictEqual(M.goneLines(data, basket), [b, c]);
});
test("linePrice adds option prices per unit", () => {
  assert.strictEqual(M.linePrice(data, { item: "m1", qty: 2, options: ["o2"] }), 46000);
  assert.strictEqual(M.linePrice(data, { item: "nope", qty: 2, options: [] }), 0);
  assert.strictEqual(M.lineTitle(data, { item: "m1", qty: 1, options: ["o1", "o2"] }), "Less, Susu");
});
test("addLine merges same lines up to the qty limit and stops at the line limit", () => {
  const basket = [];
  M.addLine(data, basket, { item: "m1", qty: 3, options: [], note: "", later: false });
  M.addLine(data, basket, { item: "m1", qty: 3, options: [], note: "", later: false });
  assert.deepStrictEqual(basket.map((l) => l.qty), [5]);
  M.addLine(data, basket, { item: "m2", qty: 1, options: [], note: "", later: false });
  M.addLine(data, basket, { item: "m2", qty: 1, options: ["o1"], note: "", later: false });
  assert.strictEqual(basket.length, 2);
});
test("sameLine ignores an unset note", () => {
  assert.ok(M.sameLine({ item: "a", options: [] }, { item: "a", options: [], note: "" }));
  assert.ok(!M.sameLine({ item: "a", options: [], later: true }, { item: "a", options: [] }));
});
test("money formats rupiah without decimals", () => {
  assert.match(M.money(20000, "IDR").replace(/\s/g, " "), /^Rp\s?20\.000$/);
  assert.strictEqual(M.money("x"), "");
});

// Contract 0159: a price is whole minor units of the organisation's currency: cents for USD, none for JPY.
test("money writes another base currency's minor units in major units", () => {
  const norm = (s) => s.replace(/\s/g, " ");
  assert.match(norm(M.money(125050, "USD")), /1\.250,50/);
  assert.match(norm(M.money(125050, "USD")), /US\$|USD/);
  assert.match(norm(M.money(1500, "JPY")), /1\.500$/);
  assert.match(norm(M.money(20000, "IDR")), /^Rp\s?20\.000$/);
});
