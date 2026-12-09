"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// pivot.js helpers alone (no React), and its routes in shell.js (contract 0120 §10)
function load() {
  const w = {};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "api.js"), "utf8"), { window: w }, { filename: "api.js" });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "pivot.js"), "utf8"), { window: w }, { filename: "pivot.js" });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
const A = load();

const MM = {
  is_submittable: true,
  fields: [
    { name: "customer", type: "link", to: "customer", label: { id: "Pelanggan" } },
    { name: "posting_date", type: "date", label: { id: "Tanggal" } },
    { name: "items", type: "table" },
    { name: "notes", type: "text" },
    { name: "grand_total", type: "currency", label: { id: "Total" } },
    { name: "tax_rate", type: "percent", label: { id: "Tarif" } },
    { name: "lunas", type: "check", label: { id: "Lunas" } }
  ]
};

test("pivotAxisFields: groupable fields, status first, created_at last", () => {
  const names = plain(A.pivotAxisFields(MM).map((f) => f.name));
  assert.deepStrictEqual(names, ["status", "customer", "posting_date", "lunas", "created_at"]);
  assert.strictEqual(A.pivotAxisFields(MM)[2].date, true);
});

test("pivotValueOptions: count, then sum/avg/min/max of number fields", () => {
  const v = plain(A.pivotValueOptions(MM).map((o) => o.value));
  assert.deepStrictEqual(v.slice(0, 3), ["count", "sum:grand_total", "avg:grand_total"]);
  assert.ok(v.includes("max:tax_rate"));
  assert.strictEqual(A.pivotValueOptions(MM)[1].label, "Jumlah Total");
});

test("pivotDefaults and cleanPivot", () => {
  assert.deepStrictEqual(plain(A.pivotDefaults(MM)), { rows: ["customer"], cols: ["posting_date:month"], values: ["count", "sum:grand_total"] });
  assert.deepStrictEqual(plain(A.cleanPivot(MM, { rows: ["customer", "items", "customer", "notes", "posting_date"], cols: ["customer", "posting_date:decade", "lunas"], values: ["median:x", "sum:grand_total"] })),
    { rows: ["customer", "posting_date:month"], cols: ["lunas"], values: ["sum:grand_total"] });
  assert.deepStrictEqual(plain(A.cleanPivot(MM, {})), { rows: [], cols: [], values: ["count"] });
  assert.deepStrictEqual(plain(A.cleanPivot(MM, { rows: ["status", "customer", "lunas", "posting_date:year"] })).rows, ["status", "customer", "lunas"]);
});

test("pivotValueText: rupiah, percent, counts grouped the Indonesian way", () => {
  assert.strictEqual(A.pivotValueText(MM, "sum:grand_total", 1250000), "Rp 1.250.000");
  assert.strictEqual(A.pivotValueText(MM, "avg:tax_rate", 11.5), "11,5%");
  assert.strictEqual(A.pivotValueText(MM, "count", 12345), "12.345");
  assert.strictEqual(A.pivotValueText(MM, "count", null), "");
});

test("pivotHeaders: one row with one value, two rows with several", () => {
  const res = { rows: ["customer"], cols: ["posting_date:month"], values: ["count"], col_keys: [{ keys: ["2026-11"], labels: ["Nov 2026"] }] };
  assert.deepStrictEqual(plain(A.pivotHeaders(MM, res)).map((r) => r.map((c) => c.label)), [["Pelanggan", "Nov 2026", "Total"]]);
  const two = Object.assign({}, res, { values: ["count", "sum:grand_total"] });
  const h = plain(A.pivotHeaders(MM, two));
  assert.strictEqual(h.length, 2);
  assert.strictEqual(h[0][0].rowSpan, 2);
  assert.strictEqual(h[0][1].colSpan, 2);
  assert.deepStrictEqual(h[1].map((c) => c.label), ["Jumlah data", "Jumlah Total", "Jumlah data", "Jumlah Total"]);
  assert.deepStrictEqual(plain(A.pivotHeaders(MM, { rows: [], cols: [], values: ["count"] }))[0].map((c) => c.label), ["", "Jumlah data"]);
});

test("reportCellText by column format", () => {
  assert.strictEqual(A.reportCellText({ format: "currency" }, 1250000.4), "Rp 1.250.000");
  assert.strictEqual(A.reportCellText({ format: "date" }, "2026-12-03"), "3 Des 2026");
  assert.strictEqual(A.reportCellText({ format: "check" }, true), "Ya");
  assert.strictEqual(A.reportCellText({ format: "link" }, "CUST-1", { "CUST-1": "CV Maju" }), "CV Maju");
  assert.strictEqual(A.reportCellText({ format: "link" }, "CUST-2", {}), "CUST-2");
  assert.strictEqual(A.reportCellText({ format: "text" }, null), "");
});

test("reportParamValues and reportHash", () => {
  const r = { params: [{ name: "per_tanggal", default: "2026-12-10" }, { name: "pelanggan" }] };
  assert.deepStrictEqual(plain(A.reportParamValues(r, {})), { per_tanggal: "2026-12-10", pelanggan: "" });
  assert.deepStrictEqual(plain(A.reportParamValues(r, { pelanggan: "CUST-1" })), { per_tanggal: "2026-12-10", pelanggan: "CUST-1" });
  assert.strictEqual(A.reportHash("umur_piutang", { per_tanggal: "2026-12-10", pelanggan: "" }), "#/laporan/umur_piutang?p.per_tanggal=2026-12-10");
});

test("shell: #/laporan routes, nav entry and known routes", () => {
  const w = { React: { createElement() {}, useState() {}, useEffect() {}, useRef() {}, useContext() {}, useLayoutEffect() {} }, Rangka: {} };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "mulai.js"), "utf8"), { window: w }, { filename: "mulai.js" });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "shell.js"), "utf8"), { window: w }, { filename: "shell.js" });
  const S = w.RangkaApp;
  assert.deepStrictEqual(plain(S.parseRoute("#/laporan")), { kind: "reports" });
  assert.deepStrictEqual(plain(S.parseRoute("#/laporan/umur_piutang?p.per_tanggal=2026-12-10&p.pelanggan=CUST%201")),
    { kind: "reports", report: "umur_piutang", params: { per_tanggal: "2026-12-10", pelanggan: "CUST 1" } });
  const meta = { reports: { umur_piutang: { label: "Umur piutang", type: "query" } }, apps: [], models: {} };
  const items = plain(S.navGroups(meta, {})).flatMap((g) => g.items);
  assert.ok(items.some((i) => i.id === "laporan" && i.label === "Laporan"));
  assert.ok(!plain(S.navGroups({ apps: [], models: {} }, {})).flatMap((g) => g.items).some((i) => i.id === "laporan"));
});
