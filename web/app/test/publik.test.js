"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../publik.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("openPages keeps catalogue and intake pages, by label", () => {
  const list = [{ name: "b", type: "intake", label: "Kontak" }, { name: "o", type: "order_page", label: "Pesan" }, { name: "a", type: "catalogue", label: "Katalog" }, { name: "r", type: "receipt", label: "Struk" }];
  assert.deepStrictEqual(A.openPages(list).map((p) => p.name), ["a", "b"]);
  assert.deepStrictEqual(A.openPages(null), []);
});

test("publicRows: an unanchored page has one row, off when it has no link or a closed one", () => {
  const page = { name: "kontak", type: "intake", anchor: null };
  assert.deepStrictEqual(plain(A.publicRows(page, [])), [{ link: null, on: false }]);
  assert.deepStrictEqual(plain(A.publicRows(page, [{ id: "1", closed_at: "2026-12-01T00:00:00Z" }])), [{ link: { id: "1", closed_at: "2026-12-01T00:00:00Z" }, on: false }]);
  assert.deepStrictEqual(plain(A.publicRows(page, [{ id: "1", closed_at: null }])), [{ link: { id: "1", closed_at: null }, on: true }]);
});

test("publicRows: anchored rows sorted by title", () => {
  const page = { name: "katalog", type: "catalogue", anchor: { model: "outlet", title: "Outlet" } };
  const rows = A.publicRows(page, [{ id: "1", title: "Toko Zeta" }, { id: "2", title: "alfa", closed_at: "2026-12-01T00:00:00Z" }, { id: "3", title: "Beta" }]);
  assert.deepStrictEqual(rows.map((r) => [r.link.id, r.on]), [["2", false], ["3", true], ["1", true]]);
  assert.deepStrictEqual(A.publicRows(page, []), []);
});

test("qrFileName and viewsText", () => {
  assert.strictEqual(A.qrFileName({ name: "kontak" }, { slug: "" }), "qr-kontak.png");
  assert.strictEqual(A.qrFileName({ name: "katalog" }, { slug: "toko-a" }), "qr-katalog-toko-a.png");
  assert.strictEqual(A.viewsText({ views: 0 }), "Belum pernah dibuka");
  assert.strictEqual(A.viewsText({ views: 12, last_view_at: new Date(2026, 11, 2, 10, 5).toISOString() }), "12 kali dibuka · terakhir 2 Des 10.05");
  assert.strictEqual(A.viewsText({ views: 3, last_view_at: null }), "3 kali dibuka");
});
