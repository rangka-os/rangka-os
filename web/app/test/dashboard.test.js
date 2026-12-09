"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../dashboard.js");
const { periodOptions } = global.RangkaApp;

test("periodOptions uses the definition's periods", () => {
  assert.deepStrictEqual(periodOptions({ periods: [7, 90] }), [{ value: "7", label: "7 hari" }, { value: "90", label: "90 hari" }]);
});

test("periodOptions defaults to 7, 30 and 90 days", () => {
  assert.deepStrictEqual(periodOptions({}).map((o) => o.value), ["7", "30", "90"]);
  assert.deepStrictEqual(periodOptions({ periods: [] }).map((o) => o.value), ["7", "30", "90"]);
  assert.deepStrictEqual(periodOptions(undefined).map((o) => o.value), ["7", "30", "90"]);
});

// A widget over a model the person may not read comes back as {error: {code, message, model, action}}; rendering
// that object crashed the staff home (React #31). It is hidden, and any other error shows its message as text.
test("widgetError hides permission_denied and turns other errors into text", () => {
  const { widgetError } = global.RangkaApp;
  assert.strictEqual(widgetError(undefined), null);
  assert.strictEqual(widgetError({ value: 3 }), null);
  assert.deepStrictEqual(widgetError({ error: { action: "read", code: "permission_denied", message: "Kamu tidak punya izin", model: "sales_invoice" } }), { hide: true });
  assert.deepStrictEqual(widgetError({ error: { code: "bad_filter", message: "Filter salah" } }), { text: "Filter salah" });
  assert.deepStrictEqual(widgetError({ error: { code: "bad_filter" } }), { text: "bad_filter" });
  assert.deepStrictEqual(widgetError({ error: "Model x tidak terpasang" }), { text: "Model x tidak terpasang" });
  for (const r of [{ error: { code: "bad_filter", message: "Filter salah" } }, { error: "x" }]) {
    assert.strictEqual(typeof widgetError(r).text, "string");
  }
});

test("exceptionWord names a head-office exception kind in Indonesian", () => {
  const { exceptionWord, queueEmpty } = global.RangkaApp;
  assert.strictEqual(exceptionWord("negative_stock"), "Stok minus");
  assert.strictEqual(exceptionWord("edge_price_drift"), "Harga kasir beda");
  assert.strictEqual(exceptionWord("something_new"), "Pengecualian");
  assert.strictEqual(queueEmpty, "Tidak ada yang menunggu.");
});

// Contract 0122: the dashboard filters in the route, drill-down routes and words.
test("dashQuery reads outlet, dari and sampai; a half or malformed range is dropped", () => {
  const { dashQuery } = global.RangkaApp;
  assert.deepStrictEqual(dashQuery("#/d/sales?outlet=OUT-02&dari=2026-10-01&sampai=2026-10-28"), { outlet: "OUT-02", from: "2026-10-01", to: "2026-10-28" });
  assert.deepStrictEqual(dashQuery("#/d/sales?outlet=Kopi%20Senja"), { outlet: "Kopi Senja", from: "", to: "" });
  assert.deepStrictEqual(dashQuery("#/d/sales?dari=2026-10-01"), { outlet: "", from: "", to: "" });
  assert.deepStrictEqual(dashQuery("#/d/sales?dari=1-10-2026&sampai=2026-10-28"), { outlet: "", from: "", to: "" });
  assert.deepStrictEqual(dashQuery("#/d/sales"), { outlet: "", from: "", to: "" });
});

test("withDashQuery sets and clears the filters and keeps other keys", () => {
  const { withDashQuery, dashQuery } = global.RangkaApp;
  assert.strictEqual(withDashQuery("#/d/sales", { outlet: "OUT-02" }), "#/d/sales?outlet=OUT-02");
  assert.strictEqual(withDashQuery("#/d/sales?ubah=1&outlet=OUT-01", { outlet: "OUT 3", from: "2026-10-01", to: "2026-10-02" }), "#/d/sales?ubah=1&outlet=OUT%203&dari=2026-10-01&sampai=2026-10-02");
  assert.strictEqual(withDashQuery("#/d/sales?outlet=OUT-01&dari=2026-10-01&sampai=2026-10-02", {}), "#/d/sales");
  const h = withDashQuery("#/d/x", { outlet: "A&B=C", from: "2026-01-01", to: "2026-01-31" });
  assert.deepStrictEqual(dashQuery(h), { outlet: "A&B=C", from: "2026-01-01", to: "2026-01-31" }, "round trip");
});

test("drillHash opens the list with the drill filter and words, or the whole list", () => {
  const { drillHash, drillWords } = global.RangkaApp;
  assert.strictEqual(drillHash("sales_invoice", ""), "#/r/sales_invoice");
  const h = drillHash("sales_invoice", "(docstatus == 1) && customer == 'CUST-0012'", drillWords("Pelanggan teratas", "CV Maju Jaya", null, "Kemang"));
  assert.strictEqual(h, "#/r/sales_invoice?filter=" + encodeURIComponent("(docstatus == 1) && customer == 'CUST-0012'") + "&ket=" + encodeURIComponent("dihitung di Pelanggan teratas: CV Maju Jaya, outlet Kemang"));
  // the list route reads it back (shell.js parseRoute)
  require("../shell.js");
  const r = global.RangkaApp.parseRoute(h);
  assert.strictEqual(r.filter, "(docstatus == 1) && customer == 'CUST-0012'");
  assert.strictEqual(r.ket, "dihitung di Pelanggan teratas: CV Maju Jaya, outlet Kemang");
  assert.strictEqual(drillWords("Tumpuk", "Okt 2026", "QRIS"), "dihitung di Tumpuk: Okt 2026 · QRIS");
  assert.strictEqual(drillWords("Omzet"), "dihitung di Omzet");
});

test("outletOptions, ignoresNote, rangeError and rangeLabel", () => {
  const { outletOptions, ignoresNote, rangeError, rangeLabel } = global.RangkaApp;
  const meta = { models: { outlet: { title_field: "outlet_name" } } };
  assert.deepStrictEqual(outletOptions(meta, [{ name: "OUT-01", outlet_name: "Kemang" }, { name: "OUT-02" }]),
    [{ value: "", label: "Semua outlet" }, { value: "OUT-01", label: "Kemang" }, { value: "OUT-02", label: "OUT-02" }]);
  assert.strictEqual(ignoresNote({}), "");
  assert.strictEqual(ignoresNote({ ignores: ["outlet"] }), "Tidak mengikuti saringan outlet");
  assert.strictEqual(ignoresNote({ ignores: ["date_range"] }), "Tidak mengikuti rentang tanggal");
  assert.strictEqual(ignoresNote({ ignores: ["date_range", "outlet"] }), "Tidak mengikuti saringan outlet dan rentang tanggal");
  assert.strictEqual(rangeError("", "2026-10-01"), "Isi tanggal Dari dan Sampai.");
  assert.strictEqual(rangeError("2026-10-05", "2026-10-01"), "Tanggal Dari harus sebelum atau sama dengan Sampai.");
  assert.strictEqual(rangeError("2025-01-01", "2026-01-02"), "Rentang paling panjang 366 hari.");
  assert.strictEqual(rangeError("2025-11-01", "2026-11-01"), "");
  assert.strictEqual(rangeError("2026-10-01", "2026-10-01"), "");
  assert.strictEqual(rangeLabel("2026-10-01", "2026-10-28"), "1 Okt – 28 Okt 2026");
  assert.strictEqual(rangeLabel("2025-12-20", "2026-01-05"), "20 Des 2025 – 5 Jan 2026");
  assert.strictEqual(rangeLabel("2026-10-01", "2026-10-01"), "1 Okt 2026");
});
