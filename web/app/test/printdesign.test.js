"use strict";
const test = require("node:test");
const assert = require("node:assert");

// Contract 0135 §6: the print designer's pure helpers (printdesign.js).
global.window = global;
require("../ubah.js");
require("../printdesign.js");
const RA = global.RangkaApp;

const meta = { models: {
  sales_invoice: { label: { id: "Faktur" }, title_field: "customer", prints: [{ name: "sales_invoice", label: { id: "Faktur" }, paper: "A4", default: true }], fields: [
    { name: "customer", type: "link", to: "customer", label: { id: "Pelanggan" } },
    { name: "posting_date", type: "date", label: { id: "Tanggal" } },
    { name: "due_date", type: "date", label: { id: "Jatuh tempo" } },
    { name: "status", type: "select", label: { id: "Status" } },
    { name: "items", type: "table", of: "sales_invoice_item", label: { id: "Barang" } },
    { name: "grand_total", type: "currency", label: { id: "Total" } },
    { name: "total", type: "money", label: { id: "Total asing" } },
    { name: "total_idr", type: "currency", money_of: "total" },
    { name: "secret", type: "password" },
    { name: "foto", type: "image" }] },
  sales_invoice_item: { is_child: true, fields: [
    { name: "item", type: "data", label: { id: "Barang" } }, { name: "qty", type: "int", label: { id: "Qty" } }, { name: "uom", type: "data" },
    { name: "rate", type: "currency" }, { name: "discount", type: "percent" }, { name: "amount", type: "currency", label: { id: "Jumlah" } }, { name: "foto", type: "attach" }] },
  customer: { fields: [{ name: "customer_name", type: "data", label: { id: "Nama" } }, { name: "npwp", type: "npwp" }] },
  memo: { fields: [{ name: "title", type: "data" }] }
} };

test("field choices: printable fields with the record number first, then link fields of linked models", () => {
  const c = RA.pdFieldChoices(meta, "sales_invoice").map((x) => x.value);
  assert.deepStrictEqual(c.slice(0, 3), ["name", "created_at", "modified_at"]);
  for (const v of ["customer", "posting_date", "grand_total", "total", "customer.customer_name", "customer.npwp"]) assert.ok(c.includes(v), v);
  for (const v of ["items", "secret", "foto", "total_idr"]) assert.ok(!c.includes(v), v + " is not printable");
  assert.strictEqual(RA.pdFieldChoices(meta, "sales_invoice").find((x) => x.value === "customer.customer_name").label, "Pelanggan › Nama");
  assert.deepStrictEqual(RA.pdColumnChoices(meta, "sales_invoice", "items").map((x) => x.value), ["item", "qty", "uom", "rate", "discount", "amount"]);
  assert.deepStrictEqual(RA.pdColumnChoices(meta, "sales_invoice", "nope"), []);
});

test("formats follow the field type like the kernel's formatFits", () => {
  const f = (t) => RA.pdFormats(t).map((x) => x.value);
  assert.deepStrictEqual(f("data"), ["auto", "text", "upper"]);
  assert.deepStrictEqual(f("currency"), ["auto", "text", "upper", "rupiah", "number", "terbilang", "money"]);
  assert.deepStrictEqual(f("date"), ["auto", "text", "upper", "date", "date_long"]);
  assert.ok(f("select").includes("option") && f("check").includes("check"));
});

test("default design: letterhead, title, number and party, dates, the first table, totals, signature", () => {
  const d = RA.pdDefaultDesign(meta, "sales_invoice");
  assert.strictEqual(d.version, 1);
  assert.deepStrictEqual(d.blocks.map((b) => b.type + (b.field ? ":" + b.field : "")), ["letterhead", "heading", "field:name", "field:customer",
    "field:posting_date", "field:due_date", "table:items", "field:grand_total", "field:total", "signature"]);
  assert.strictEqual(d.blocks[1].text, "Faktur");
  assert.deepStrictEqual(d.blocks[6].columns.map((c) => c.field), ["item", "qty", "uom", "rate", "discount"]);
  // a model without tables or dates
  assert.deepStrictEqual(RA.pdDefaultDesign(meta, "memo").blocks.map((b) => b.type), ["letterhead", "heading", "field", "signature"]);
  assert.strictEqual(RA.pdNewBlock("table", meta, "memo"), null);
});

test("blocks: titles, moves and new blocks", () => {
  const blocks = [{ type: "letterhead" }, { type: "field", field: "customer.customer_name" }, { type: "table", field: "items", columns: [{ field: "item" }, { field: "qty" }] },
    { type: "text", text: "Terima kasih\nbaris dua" }, { type: "image", source: "qr", field: "name" }, { type: "spacer", height: 8 }];
  assert.deepStrictEqual(blocks.map((b) => RA.pdBlockTitle(b, meta, "sales_invoice")),
    ["Kop surat", "Kolom · Pelanggan › Nama", "Tabel · Barang (2 kolom)", "Teks · Terima kasih", "Gambar · kode QR", "Jarak · 8 mm"]);
  assert.deepStrictEqual(RA.pdMove(blocks, 0, 2).map((b) => b.type), ["field", "table", "letterhead", "text", "image", "spacer"]);
  assert.deepStrictEqual(RA.pdNewBlock("field", meta, "sales_invoice"), { type: "field", field: "name", span: 6 });
  assert.deepStrictEqual(RA.pdNewBlock("image", meta, "sales_invoice"), { type: "image", source: "logo" });
  assert.strictEqual(RA.pdName("Nota Kecil", {}), "nota_kecil");
  assert.strictEqual(RA.pdName("Faktur", { faktur: 1, faktur_2: 1 }), "faktur_3");
  assert.strictEqual(RA.pdName("", {}), "format_cetak");
});

/* RFC 6902 add/replace applier, to prove the patch fits the file it targets. */
function apply(doc, patch) {
  doc = JSON.parse(JSON.stringify(doc));
  for (const p of patch) {
    const k = p.path.slice(1).replace(/~1/g, "/").replace(/~0/g, "~");
    if (p.op === "replace") assert.ok(k in doc, "replace of a missing key " + k);
    if (p.op === "add") assert.ok(!(k in doc), "add of a present key " + k);
    doc[k] = p.value;
  }
  return doc;
}

test("ops: a new format is a create + patch for the .rk and a create for the template", () => {
  const c = RA.pdOps(null, { name: "nota", model: "sales_invoice", label: "Nota", paper: "58mm", template: "<p>x</p>" });
  assert.strictEqual(c.title, "Desain format cetak Nota");
  assert.deepStrictEqual(c.ops[0], { op: "create", path: "print/nota.html", content: "<p>x</p>" });
  assert.strictEqual(c.ops[1].op, "create");
  assert.strictEqual(c.ops[1].content, "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/print.json\nname: 'nota'\n");
  assert.deepStrictEqual(apply({ name: "nota" }, c.ops[2].patch), { name: "nota", model: "sales_invoice", label: { id: "Nota" }, paper: "58mm", template: "nota.html" });
});

test("ops: a module's format becomes a site override that keeps its keys", () => {
  const info = { name: "statement", site: false, unit: "core", files: { rk: null, html: null },
    raw: { name: "statement", model: "customer", label: { id: "Laporan tagihan", en: "Statement" }, paper: "A4", template: "statement.html", default: true,
      related: { invoices: { model: "sales_invoice", match: { customer: "name" } } } } };
  const c = RA.pdOps(info, { name: "statement", model: "customer", label: "Laporan tagihan", paper: "A5", template: "T" });
  assert.deepStrictEqual(c.ops.map((o) => o.op + " " + o.path), ["create print/statement.html", "create print/statement.rk", "patch print/statement.rk"]);
  const rk = apply({ name: "statement" }, c.ops[2].patch);
  assert.deepStrictEqual(rk, { name: "statement", model: "customer", label: { id: "Laporan tagihan", en: "Statement" }, paper: "A5", template: "statement.html",
    default: true, related: { invoices: { model: "sales_invoice", match: { customer: "name" } } } });
});

test("ops: a site format is replaced and patched with their bases; nothing to patch leaves the .rk alone", () => {
  const info = { name: "faktur", site: true, files: { rk: { path: "print/faktur.rk", base: "a".repeat(64) }, html: { path: "print/faktur.html", base: "b".repeat(64) } },
    raw: { name: "faktur", model: "sales_invoice", label: { id: "Faktur" }, paper: "A4", template: "templates/faktur.html" } };
  let c = RA.pdOps(info, { name: "faktur", model: "sales_invoice", label: "Faktur pajak", paper: "A5", template: "T" });
  assert.deepStrictEqual(c.ops[0], { op: "replace", path: "print/faktur.html", base: "b".repeat(64), content: "T" });
  assert.strictEqual(c.ops[1].base, "a".repeat(64));
  assert.deepStrictEqual(apply(info.raw, c.ops[1].patch), { name: "faktur", model: "sales_invoice", label: { id: "Faktur pajak" }, paper: "A5", template: "faktur.html" });
  info.raw.template = "faktur.html";
  c = RA.pdOps(info, { name: "faktur", model: "sales_invoice", label: "Faktur", paper: "A4", template: "T" });
  assert.deepStrictEqual(c.ops.map((o) => o.op), ["replace"]);
});
