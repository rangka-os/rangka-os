const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "counter.js"), "utf8"), { window: w, Date, Math, JSON }, { filename: "counter.js" });
const A = w.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));
const kopi = { item: "MNU-1", title: "Kopi", price: 18000 };
const roti = { item: "MNU-2", title: "Roti", price: 12000 };

test("cartAdd: a new line, then qty + 1 on the same item; a line with a note stays apart", () => {
  let c = A.cartAdd([], kopi);
  c = A.cartAdd(c, kopi);
  c = A.cartAdd(c, roti);
  assert.deepStrictEqual(plain(c).map((l) => [l.item, l.qty]), [["MNU-1", 2], ["MNU-2", 1]]);
  c = A.cartSet(c, 0, { note: "kurang manis" });
  c = A.cartAdd(c, kopi);
  assert.deepStrictEqual(plain(c).map((l) => [l.item, l.qty, l.note]), [["MNU-1", 2, "kurang manis"], ["MNU-2", 1, ""], ["MNU-1", 1, ""]]);
});

test("cartSet: qty 0 removes the line; cartTotal sums qty × price", () => {
  let c = A.cartAdd(A.cartAdd([], kopi), roti);
  assert.strictEqual(A.cartTotal(c), 30000);
  c = A.cartSet(c, 1, { qty: 0 });
  assert.deepStrictEqual(plain(c).map((l) => l.item), ["MNU-1"]);
  assert.strictEqual(A.cartTotal(c), 18000);
});

test("quickCash: exact first, then round notes, at most 5", () => {
  assert.deepStrictEqual(plain(A.quickCash(36000)), [36000, 40000, 50000, 100000]);
  assert.deepStrictEqual(plain(A.quickCash(50000)), [50000, 60000, 100000]);
  assert.deepStrictEqual(plain(A.quickCash(18500)), [18500, 20000, 50000, 100000]);
});

test("changeOf: cash minus what QRIS left; null when short", () => {
  assert.strictEqual(A.changeOf(36000, 50000, 0), 14000);
  assert.strictEqual(A.changeOf(36000, 30000, 10000), 4000);
  assert.strictEqual(A.changeOf(36000, 0, 36000), 0);
  assert.strictEqual(A.changeOf(36000, 20000, 10000), null);
});

test("saleBody: set values, session link, lines and payment rows by slot names", () => {
  const slots = { document: { model: "penjualan", lines: "items", line: { item: "menu", qty: "qty", note: "note" } },
    payments: { table: "payments", method: "method", amount: "amount" }, session: { link: "shift" }, customer: { field: "buyer" } };
  const cart = [{ item: "MNU-1", qty: 2, note: "" }, { item: "MNU-2", qty: 1, note: "hangat" }];
  assert.deepStrictEqual(plain(A.saleBody(slots, cart, { cash: 50000, qris: 10000 }, "SESI-1", { date: "2026-11-08" }, "Meja 4")), {
    date: "2026-11-08", shift: "SESI-1", buyer: "Meja 4",
    items: [{ menu: "MNU-1", qty: 2 }, { menu: "MNU-2", qty: 1, note: "hangat" }],
    payments: [{ method: "qris", amount: 10000 }, { method: "cash", amount: 50000 }] });
  assert.deepStrictEqual(plain(A.saleBody({ document: slots.document }, cart.slice(0, 1), null, null, null, "")), { items: [{ menu: "MNU-1", qty: 2 }] });
});

test("openFilter: the slot filter and state == open", () => {
  assert.strictEqual(A.openFilter({ filter: "cashier == user.email", state: { field: "state", open: "open" } }), "(cashier == user.email) && state == 'open'");
  assert.strictEqual(A.openFilter({ state: { field: "state", open: "buka" } }), "state == 'buka'");
});

test("findByBarcode and catalogueMatch", () => {
  const items = [{ item: "a", title: "Kopi susu", search: "kopi susu 899", barcode: "899", group: "Minuman" }, { item: "b", title: "Roti bakar", search: "", group: "Makanan" }];
  assert.strictEqual(A.findByBarcode(items, " 899 ").item, "a");
  assert.strictEqual(A.findByBarcode(items, "1"), null);
  assert.deepStrictEqual(plain(A.catalogueMatch(items, "kopi", "")).map((x) => x.item), ["a"]);
  assert.deepStrictEqual(plain(A.catalogueMatch(items, "", "Makanan")).map((x) => x.item), ["b"]);
  assert.deepStrictEqual(plain(A.catalogueMatch(items, "roti bak", "")).map((x) => x.item), ["b"]);
});

test("summaryRows: the summary fields in order, labels from meta, fields the record lacks skipped (contract 0034)", () => {
  const fields = [{ name: "subtotal", label: { id: "Subtotal" } }, { name: "grand_total", label: { id: "Total" } }];
  const rows = plain(A.summaryRows(["subtotal", "tax", "grand_total"], fields, { subtotal: 30000, grand_total: "33000" }));
  assert.deepStrictEqual(rows, [{ name: "subtotal", label: { id: "Subtotal" }, value: 30000 }, { name: "grand_total", label: { id: "Total" }, value: 33000 }]);
  assert.deepStrictEqual(plain(A.summaryRows(["x"], [], null)), []);
});

test("padPress: digits and 000 append, leading zeros drop, ⌫ and C, at most 12 digits", () => {
  assert.strictEqual(A.padPress("", "0"), "");
  assert.strictEqual(A.padPress("5", "000"), "5000");
  assert.strictEqual(A.padPress("5000", "⌫"), "500");
  assert.strictEqual(A.padPress("Rp 5.000", "0"), "50000");
  assert.strictEqual(A.padPress("123", "C"), "");
  assert.strictEqual(A.padPress("999999999999", "9"), "999999999999");
});

test("denomTotal and cartCount", () => {
  assert.strictEqual(A.denomTotal({ 100000: "3", 2000: 1, coins: "1500", 5000: "" }), 303500);
  assert.strictEqual(A.cartCount([{ qty: 2 }, { qty: 1 }]), 3);
});

test("balanceFilter: one equality per match pair, quoted; null without a session or with an empty value (contract 0039)", () => {
  const av = { model: "stock_balance", item: "item", qty: "qty", match: { outlet: "outlet" } };
  assert.strictEqual(A.balanceFilter(av, { outlet: "OUT-02" }), "outlet == 'OUT-02'");
  assert.strictEqual(A.balanceFilter(av, { outlet: "Toko O'Neil" }), "outlet == 'Toko O\\'Neil'");
  assert.strictEqual(A.balanceFilter(av, { outlet: "" }), null);
  assert.strictEqual(A.balanceFilter(av, null), null);
  assert.strictEqual(A.balanceFilter({ model: "m", item: "i", qty: "q" }, null), "");
  assert.strictEqual(A.balanceFilter({ match: { b: "y", a: "x" } }, { x: 1, y: 2 }), "a == '1' && b == '2'");
});

test("sumBalances: qty summed per item, rows without an item skipped", () => {
  const av = { item: "item", qty: "qty" };
  assert.deepStrictEqual(plain(A.sumBalances([{ item: "A", qty: 2 }, { item: "A", qty: "1.5" }, { item: "B", qty: 0 }, { qty: 9 }], av)), { A: 3.5, B: 0 });
});

test("checkout slot (0069 §1): names and {field, filter}; saleBody sends filled values, drops empty and unticked", () => {
  const slots = { document: { model: "pos_sale", lines: "items", line: { item: "item", qty: "qty", flag: "is_gift" },
    checkout: ["customer", { field: "promotion", filter: "kind == 'bill_pct'" }, "promo_code", "member"] } };
  assert.deepStrictEqual(plain(A.checkoutSlots(slots.document)), [{ field: "customer" }, { field: "promotion", filter: "kind == 'bill_pct'" }, { field: "promo_code" }, { field: "member" }]);
  let c = A.cartAdd([], kopi);
  c = A.cartAdd(c, roti);
  c = A.cartSet(c, 1, { flag: true });
  const body = A.saleBody(slots, c, null, null, { date: "2026-11-19" }, "", { customer: "CUST-1", promotion: "PRM-0002", promo_code: "", member: false });
  assert.deepStrictEqual(plain(body), { date: "2026-11-19", customer: "CUST-1", promotion: "PRM-0002",
    items: [{ item: "MNU-1", qty: 1 }, { item: "MNU-2", qty: 1, is_gift: true }] });
  // without a checkout slot the body is as before
  const old = A.saleBody({ document: { lines: "items", line: { item: "item", qty: "qty" } } }, c, null, null, {}, "", { customer: "X" });
  assert.deepStrictEqual(plain(old), { items: [{ item: "MNU-1", qty: 1 }, { item: "MNU-2", qty: 1 }] });
});

test("cartAdd never merges into a flagged line (a free gift stays its own line)", () => {
  let c = A.cartSet(A.cartAdd([], roti), 0, { flag: true });
  c = A.cartAdd(c, roti);
  assert.deepStrictEqual(plain(c).map((l) => [l.item, l.qty, !!l.flag]), [["MNU-2", 1, true], ["MNU-2", 1, false]]);
});

test("line.assignee (rangka-apps#110): saleBody sends the line's staff, a line with its own staff is never merged", () => {
  const slots = { document: { model: "pos_sale", lines: "items", line: { item: "item", qty: "qty", assignee: "staff" }, checkout: ["staff"] } };
  let c = A.cartSet(A.cartAdd([], kopi), 0, { assignee: "USR-001" });
  c = A.cartAdd(c, kopi);
  assert.deepStrictEqual(plain(c).map((l) => [l.item, l.qty, l.assignee || ""]), [["MNU-1", 1, "USR-001"], ["MNU-1", 1, ""]]);
  const body = A.saleBody(slots, c, null, null, {}, "", { staff: "USR-002" });
  assert.deepStrictEqual(plain(body), { staff: "USR-002", items: [{ item: "MNU-1", qty: 1, staff: "USR-001" }, { item: "MNU-1", qty: 1 }] });
});

test("lineAmount: the model's amount of a line from the computed record, null without the slot or the row", () => {
  const doc = { lines: "items", line: { item: "item", qty: "qty", amount: "amount" } };
  const rec = { items: [{ amount: 28800 }, { amount: 0 }] };
  assert.strictEqual(A.lineAmount(doc, rec, 0), 28800);
  assert.strictEqual(A.lineAmount(doc, rec, 1), 0);
  assert.strictEqual(A.lineAmount(doc, rec, 2), null);
  assert.strictEqual(A.lineAmount({ lines: "items", line: {} }, rec, 0), null);
  assert.strictEqual(A.lineAmount(doc, null, 0), null);
});

test("commonTitle: the shortest common prefix cut to a whole word", () => {
  assert.strictEqual(A.commonTitle(["Kaos Polos - M", "Kaos Polos - L"]), "Kaos Polos");
  assert.strictEqual(A.commonTitle(["Teh Botol 250 ml", "Teh Botol 600 ml"]), "Teh Botol");
  assert.strictEqual(A.commonTitle(["Kopi Susu Besar", "Kopi Susu Kecil", "Kopi Susu Sedang"]), "Kopi Susu");
  assert.strictEqual(A.commonTitle(["Beras Pandan", "Berkah"]), "");
  assert.strictEqual(A.commonTitle([]), "");
});

test("variantTiles: one tile per group, lowest price, summed stock; a lone row and a row without group stay plain", () => {
  const rows = [
    { item: "A-S", title: "Kopi Susu Kecil", price: 15000, vgroup: "KOPI-SUSU", vlabel: "Kecil", left: 3 },
    { item: "X", title: "Roti", price: 12000, vgroup: "" },
    { item: "A-M", title: "Kopi Susu Sedang", price: 18000, vgroup: "KOPI-SUSU", vlabel: "Sedang", left: 4 },
    { item: "A-L", title: "Kopi Susu Besar", price: 22000, vgroup: "KOPI-SUSU", vlabel: "Besar", left: null },
    { item: "T", title: "Teh", price: 8000, vgroup: "TEH", vlabel: "Hangat" },
  ];
  const t = plain(A.variantTiles(rows));
  assert.deepStrictEqual(t.map((x) => x.item || x.key), ["group:KOPI-SUSU", "X", "T"]);
  assert.strictEqual(t[0].title, "Kopi Susu");
  assert.strictEqual(t[0].price, 15000);
  assert.strictEqual(t[0].from, true);
  assert.strictEqual(t[0].left, 7);
  assert.strictEqual(t[0].variants.length, 3);
  assert.strictEqual(t[2].title, "Teh");
});

test("variantTiles: the title field wins; stock comes from left(); equal prices are not 'mulai'; no figure stays null", () => {
  const rows = [
    { item: "S", title: "Es Teh S", price: 5000, vgroup: "ES-TEH", vtitle: "Es Teh Manis" },
    { item: "L", title: "Es Teh L", price: 5000, vgroup: "ES-TEH" },
  ];
  let t = plain(A.variantTiles(rows, (v) => ({ S: 0, L: 2 })[v.item]))[0];
  assert.strictEqual(t.title, "Es Teh Manis");
  assert.strictEqual(t.from, false);
  assert.strictEqual(t.left, 2);
  t = plain(A.variantTiles(rows))[0];
  assert.strictEqual(t.left, null);
  const noCommon = plain(A.variantTiles([{ item: "1", title: "Alfa", price: 1, vgroup: "G" }, { item: "2", title: "Beta", price: 2, vgroup: "G" }]))[0];
  assert.strictEqual(noCommon.title, "G");
});

test("variantLabel: the label field, else the title minus the product title", () => {
  assert.strictEqual(A.variantLabel({ title: "Kaos Polos - M", vlabel: "M / Hitam" }, "Kaos Polos"), "M / Hitam");
  assert.strictEqual(A.variantLabel({ title: "Kaos Polos - M" }, "Kaos Polos"), "M");
  assert.strictEqual(A.variantLabel({ title: "Kaos Polos" }, "Kaos Polos"), "Kaos Polos");
});

test("a barcode scan still finds the exact variant (the tile collapse does not touch the row list)", () => {
  const rows = [{ item: "A", title: "X S", barcode: "111", vgroup: "X" }, { item: "B", title: "X L", barcode: "222", vgroup: "X" }];
  A.variantTiles(rows);
  assert.strictEqual(A.findByBarcode(rows, "222").item, "B");
});

test("cartAddWeighed: the scale's qty in its unit, its own line, never merged; cartTotal rounds to whole rupiah (contract 0138 §5)", () => {
  const tahu = { item: "TAHU", title: "Tahu putih", price: 12000, uom: "Kg" };
  let c = A.cartAddWeighed([], tahu, 1.234, "Kg");
  c = A.cartAdd(c, tahu); // a tap without the scale is a line of its own: the weighed one is never stepped
  c = A.cartAddWeighed(c, tahu, 0.5, "Kg");
  assert.deepStrictEqual(plain(c).map((l) => [l.item, l.qty, l.uom || "", !!l.weighed]), [["TAHU", 1.234, "Kg", true], ["TAHU", 1, "", false], ["TAHU", 0.5, "Kg", true]]);
  assert.strictEqual(A.cartTotal([c[0]]), 14808, "1,234 kg × Rp 12.000");
  assert.strictEqual(A.cartTotal(A.cartAddWeighed([], { item: "CABAI", title: "Cabai", price: 85 }, 250, "Gram")), 21250);
  assert.strictEqual(A.cartSet(c, 0, { qty: 0 }).length, 2, "removing a weighed line");
});
